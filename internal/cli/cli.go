// Package cli wires together the CLI commands.
package cli

import (
	"context"
	"errors"
	"fmt"
	"go/build"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ozgurcd/gograph"
	"github.com/ozgurcd/gograph/internal/baseline"
	"github.com/ozgurcd/gograph/internal/buildctx"
	"github.com/ozgurcd/gograph/internal/gitenv"
	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/graphstate"
	"github.com/ozgurcd/gograph/internal/mcp"
	"github.com/ozgurcd/gograph/internal/memorylimit"
	"github.com/ozgurcd/gograph/internal/moduleinventory"
	"github.com/ozgurcd/gograph/internal/parser"
	"github.com/ozgurcd/gograph/internal/precise"
	"github.com/ozgurcd/gograph/internal/projectfile"
	"github.com/ozgurcd/gograph/internal/releasenotes"
	"github.com/ozgurcd/gograph/internal/repositoryfingerprint"
	"github.com/ozgurcd/gograph/internal/rootfind"
	"github.com/ozgurcd/gograph/internal/scanner"
	"github.com/ozgurcd/gograph/internal/search"
	"github.com/ozgurcd/gograph/internal/session"
	"github.com/ozgurcd/gograph/internal/sourcefs"
	"github.com/ozgurcd/gograph/internal/validation"
	"github.com/ozgurcd/gograph/internal/wiki"
)

const outputDir = ".gograph"
const graphFile = ".gograph/graph.json"
const reportFile = ".gograph/GRAPH_REPORT.md"
const symFile = ".gograph/graph-symbols.md"
const depsFile = ".gograph/graph-deps.md"
const routesFile = ".gograph/graph-routes.md"
const sqlFile = ".gograph/graph-sql.md"
const errorsFile = ".gograph/graph-errors.md"
const configFile = ".gograph/graph-config.md"
const concFile = ".gograph/graph-concurrency.md"
const testsFile = ".gograph/graph-tests.md"

const (
	exitSuccess = 0
	exitError   = 1
	exitStale   = 2
)

// Version is set at build time via -ldflags; defaults to "dev" for local builds.
var Version = "dev"

// Run is the entrypoint called from main.
func Run(args []string) int {
	invocationError = false
	options, args, err := parseProcessOptions(args)
	if err == nil {
		var restore func()
		restore, err = options.apply()
		defer restore()
	}
	if err != nil {
		if requestsJSON(args) {
			jsonMode = true
			defer resetOutputModes()
			return failCommand(commandFromArgs(args), err.Error())
		}
		fmt.Fprintf(os.Stderr, "gograph: %v\n", err)
		return 2
	}
	callerSessionID = os.Getenv("GOGRAPH_SESSION")
	originalArgs := append([]string(nil), args...)
	logged := false
	defer func() {
		if invocationError && !logged {
			_ = session.LogCallerCommandAt("", callerSessionID, commandFromArgs(originalArgs), nil, "", 0, "invocation_error")
		}
	}()
	// The output modes belong to this invocation. Clear them on return so a
	// later in-process caller of a run* function (tests run many commands in
	// one process) never inherits an earlier --json, --files-only or --mermaid.
	defer func() {
		resetOutputModes()
		queryRev, queryBuildTags = "", nil
	}()
	resetOutputGraph()
	resetAutoRefresh()
	defer resetAutoRefresh()
	commandIntention = ""
	noRefresh := false
	if len(args) == 0 {
		printHelp()
		return 0
	}

	// Strip global flags before dispatch; set the package-level flags.
	// Pre-scan JSON so failures raised while parsing an earlier global flag
	// still honor a --json that appears later in the invocation.
	jsonMode = requestsJSON(args)
	filesOnlyMode = false
	mermaidMode = false
	queryBuildTags = nil
	queryRev = ""
	revisionRoots = map[string]string{}
	takesQueryTags := commandTakesQueryTags(commandFromArgs(args))
	var intention string
	filtered := args[:0]
	for i := 0; i < len(args); i++ {
		a := args[i]
		if takesQueryTags && (a == "--tags" || strings.HasPrefix(a, "--tags=")) {
			var values []string
			_, next, err := parseBuildTagsOption(args, i, &values)
			if err == nil {
				queryBuildTags, err = buildctx.NormalizeBuildTags(append(queryBuildTags, values...))
			}
			if err != nil {
				return failCommand(commandFromArgs(args), "invalid --tags: "+err.Error())
			}
			i = next
			continue
		}
		if takesQueryTags && (a == "--rev" || strings.HasPrefix(a, "--rev=")) {
			value := strings.TrimPrefix(a, "--rev=")
			if a == "--rev" {
				if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
					return failCommand(commandFromArgs(args), "--rev requires a git ref")
				}
				value = args[i+1]
				i++
			}
			if value == "" {
				return failCommand(commandFromArgs(args), "--rev requires a git ref")
			}
			queryRev = value
			continue
		}
		switch a {
		case "--help", "-h":
			if len(args) > 1 && args[0] != "--help" && args[0] != "-h" {
				if args[0] == "session" && len(args) > 2 && printSessionVerbHelp(args[1]) {
					return 0
				} else if args[0] == "workspace" {
					printWorkspaceHelp()
				} else if args[0] == "hook" {
					printHookHelp(os.Stdout)
				} else {
					printCommandHelp(args[0])
				}
			} else {
				printHelp()
			}
			return 0
		case "--":
			// Arguments after "--" belong to the command verbatim, so a
			// search term such as --json is not taken as a global flag.
			filtered = append(filtered, args[i:]...)
			i = len(args)
		case "--json":
			jsonMode = true
		case "--no-refresh":
			noRefresh = true
		case "--files-only":
			filesOnlyMode = true
		case "--mermaid":
			mermaidMode = true
		case "-i", "--intention":
			if i+1 < len(args) {
				intention = args[i+1]
				i++ // skip the value
			} else {
				return failCommand(commandFromArgs(args), "Error: --intention/-i flag requires a value")
			}
		case "--session-id":
			if i+1 >= len(args) || args[i+1] == "" {
				return failCommand(commandFromArgs(args), "--session-id requires a value")
			}
			callerSessionID = args[i+1]
			i++
		default:
			if strings.HasPrefix(a, "--session-id=") {
				callerSessionID = strings.TrimPrefix(a, "--session-id=")
				if callerSessionID == "" {
					return failCommand(commandFromArgs(args), "--session-id requires a value")
				}
			} else if strings.HasPrefix(a, "-i=") {
				intention = strings.TrimPrefix(a, "-i=")
			} else if strings.HasPrefix(a, "--intention=") {
				intention = strings.TrimPrefix(a, "--intention=")
			} else {
				filtered = append(filtered, a)
			}
		}
	}
	args = filtered
	if queryRev != "" {
		if err := commandTakesRev(args); err != nil {
			return failCommand(commandFromArgs(args), err.Error())
		}
	}
	var paginationErr error
	args, paginationErr = stripListPagination(args)
	if paginationErr != nil {
		return failCommand(commandFromArgs(filtered), paginationErr.Error())
	}
	if len(args) > 0 && args[0] == "validate" && (filesOnlyMode || mermaidMode) {
		root, _, _ := parseValidationArgs(args[1:])
		return writeValidationResult(validation.InvalidRequestResult(Version, root, "validate supports only --json"))
	}

	if err := validateOutputModes(args); err != nil {
		return failCommand(commandFromArgs(args), err.Error())
	}

	// Bare `gograph --mermaid` (no subcommand) → architecture overview diagram.
	if len(args) == 0 {
		if mermaidMode {
			return runDiagram(nil)
		}
		printHelp()
		return 0
	}

	// A forgotten session must not block or absorb later callers. End other
	// callers' abandoned sessions before any session is adopted or enforced;
	// the explicitly selected session is never ended.
	if args[0] != "mcp" && args[0] != "hook-guard" && args[0] != "hook" {
		expired, _ := session.ExpireAbandonedSessionsAt(callerCommandRoot(args), callerSessionID)
		for _, ended := range expired {
			fmt.Fprintf(os.Stderr, "gograph: ended abandoned session %q: %s\n", ended.ID, ended.Reason)
		}
	}

	// Agent shells do not keep GOGRAPH_SESSION between commands. Without an
	// explicit selector, adopt the repository's only active session when this
	// host's CLI created it; ambiguous or foreign sessions adopt nothing.
	// The same read decides what an unselected plan/review is credited to, so
	// sessions that begin or end while the command runs cannot change it. A
	// failed read credits nothing.
	var started *session.UnselectedStart
	if callerSessionID == "" && callerAdoptsImplicitSession(args) {
		decided, err := session.UnselectedStartAt(callerCommandRoot(args))
		if err != nil {
			decided = session.UnselectedStart{}
		}
		started, callerSessionID = &decided, decided.Adoptable
	}

	// Enforce active session constraints
	nonAnalytical := map[string]bool{
		"session":           true,
		"--session":         true,
		"mcp":               true,
		"build":             true,
		"add-claude-plugin": true,
		"hook-guard":        true,
		"hook":              true,
		"version":           true,
		"doctor":            true,
		"validate":          true,
		"help":              true,
		"-h":                true,
		"--help":            true,
		"-v":                true,
		"--version":         true,
		"stale":             true,
		"stats":             true,
		"capabilities":      true,
		"wiki":              true,
		"doc":               true,
	}

	if args[0] != "session" && args[0] != "--session" {
		root := callerCommandRoot(args)
		if callerCommandMutates(args) {
			if err := session.GuardCallerMutationAt(root, callerSessionID); err != nil {
				return failCommand(args[0], err.Error())
			}
		}
		activeID, err := session.ActiveCallerSessionAt(root, callerSessionID)
		if err != nil {
			return failCommandf(args[0], "Error reading active session metadata: %v", err)
		}
		if activeID != "" && !nonAnalytical[args[0]] {
			if intention == "" {
				// A session created with -i gives every call its default.
				intention = session.SessionIntentionAt(root, activeID)
			}
			if intention == "" {
				return failCommandf(args[0], "Error: Active session %q requires an intention. Please supply the --intention (-i) flag stating your technical rationale, or create the session with `gograph session create <word> -i \"<task>\"` to give every call a default.", activeID)
			}
		}
	}

	if options.timings && (args[0] == "mcp" || args[0] == "workspace" && len(args) > 1 && args[1] == "mcp") {
		return failCommand(args[0], "--timings reports one command; an MCP server answers many")
	}

	commandIntention = intention
	autoRefresh.enabled = !noRefresh && !autoRefreshDisabledByEnv() && queryRev == "" && commandAutoRefreshes(args[0])
	startTime := time.Now()
	exitCode := dispatch(args)
	elapsed := time.Since(startTime)
	warnIfStaleGraph(args[0])
	finishTimings()

	// Log command telemetry
	if args[0] != "session" && args[0] != "--session" && args[0] != "mcp" && args[0] != "hook" {
		status := commandTelemetryStatus(args[0], exitCode)
		if invocationError {
			status = "invocation_error"
		}
		_ = session.LogCallerCommandStartedAt(callerCommandRoot(args), callerSessionID, started, args[0], args[1:], intention, elapsed, status)
		logged = true
	}

	return exitCode
}

func commandTelemetryStatus(command string, exitCode int) string {
	if exitCode == exitSuccess || (command == "stale" && exitCode == exitStale) {
		return "success"
	}
	return "failure"
}

// dispatch routes subcommands to their implementation.
func dispatch(args []string) int {
	if err := search.FileSelectorLimit(args[0], args[1:]...); err != nil {
		return failCommand(args[0], err.Error())
	}
	switch args[0] {
	case "session", "--session":
		return runSessionWithJSONErrors(args[1:])
	case "build":
		return runBuild(args[1:])
	case "workspace":
		return runWorkspace(args[1:])
	case "validate":
		return runValidate(args[1:])
	case "doctor":
		return runDoctor(args[1:])
	case "query":
		return runQuery(args[1:])
	case "strings":
		return runStrings(args[1:])
	case "explore":
		return runExplore(args[1:])
	case "focus":
		return runFocus(args[1:])
	case "node":
		return runNode(args[1:])
	case "source":
		return runSource(args[1:])
	case "public":
		return runPublic(args[1:])
	case "fields":
		return runFields(args[1:])
	case "embeds":
		return runEmbeds(args[1:])
	case "imports":
		return runImports(args[1:])
	case "callers":
		return runCallers(args[1:])
	case "callees":
		return runCallees(args[1:])
	case "impact":
		return runImpact(args[1:])
	case "implementers":
		return runImplementers(args[1:])
	case "envs":
		return runEnvs(args[1:])
	case "interfaces":
		return runInterfaces(args[1:])
	case "concurrency":
		return runConcurrency(args[1:])
	case "tests":
		return runTests(args[1:])
	case "coverage":
		return runCoverage(args[1:])
	case "uncovered":
		return runUncovered(args[1:])
	case "identity":
		return runIdentity(args[1:])
	case "routes":
		return runRoutes(args[1:])
	case "sql":
		return runSQL(args[1:])
	case "errors":
		return runErrors(args[1:])
	case "errorflow":
		return runErrorFlow(args[1:])
	case "flow":
		return runFlow(args[1:])
	case "path":
		return runPath(args[1:])
	case "stale":
		return runStale(args[1:])
	case "stats":
		return runStats()
	case "summary":
		return runSummary()
	case "untested":
		return runUntested(args[1:])
	case "doc":
		return runDoc(args[1:])
	case "wiki":
		return runWiki(args[1:])
	case "orphans":
		return runOrphans()
	case "godobj":
		return runGodObj(args[1:])
	case "skeleton":
		return runSkeleton(args[1:])
	case "mutate":
		return runMutate(args[1:])
	case "trace":
		return runTrace(args[1:])
	case "arity":
		return runArity(args[1:])
	case "complexity":
		return runComplexity(args[1:])
	case "diagram":
		return runDiagram(args[1:])
	case "coupling":
		return runCoupling(args[1:])
	case "context":
		return runContext(args[1:])
	case "hotspot":
		return runHotspot(args[1:])
	case "deps":
		return runDeps(args[1:])
	case "dependents":
		return runDependents(args[1:])
	case "changes":
		return runChanges(args[1:])
	case "capabilities":
		return runCapabilities()
	case "mcp":
		return runMCP(args[1:])
	case "constructors":
		return runConstructors(args[1:])
	case "literals":
		return runLiterals(args[1:])
	case "usages":
		return runUsages(args[1:])
	case "returnusage":
		return runReturnUsage(args[1:])
	case "schema":
		return runSchema(args[1:])
	case "globals":
		return runGlobals(args[1:])
	case "mocks":
		return runMocks(args[1:])
	case "fixtures":
		return runFixtures(args[1:])
	case "boundaries":
		return runBoundaries(args[1:])
	case "endpoint":
		return runEndpoint(args[1:])
	case "explain":
		return runExplain(args[1:])
	case "plan":
		return runPlan(args[1:])
	case "review":
		return runReview(args[1:])
	case "risk":
		return runRisk(args[1:])
	case "api", "contract":
		return runAPI(args[1:])
	case "check":
		return runCheck(args[1:])
	case "gate":
		return runGate(args[1:])
	case "snapshot":
		return runSnapshot(args[1:])
	case "add-claude-plugin":
		if err := installPlugin(); err != nil {
			fmt.Fprintf(os.Stderr, "failed to install plugin: %v\n", err)
			return 1
		}
		return 0
	case "hook-guard":
		return runHookGuard(args[1:])
	case "hook":
		return runHook(args[1:])
	case "httpcalls":
		return runHTTPCalls(args[1:])
	case "help", "--help", "-h":
		if len(args) > 1 {
			if topic, ok := helpTopics[args[1]]; ok {
				fmt.Print(topic)
				return 0
			}
		}
		printHelp()
		return 0
	case "version", "--version", "-v":
		return runVersion()
	case "whatsnew":
		return runWhatsnew(args[1:])
	default:
		if jsonMode {
			return failCommandf(args[0], "unknown command: %s", args[0])
		}
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", args[0])
		printHelp()
		return 1
	}
}

func runCapabilities() int {
	fmt.Print(search.TaskIndexText())
	fmt.Println("freshness_context: " + graphstate.FreshnessContextDescription)
	fmt.Println("file_selector_limits: " + search.FileSelectorLimitDescription)
	fmt.Println("mutation_resolution: " + search.MutationResolutionDescription)
	fmt.Println(`gograph: AST-aware Repository Navigation Tool for AI Agents

━━━ READ FIRST ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
If this repository contains llm-wiki/, read its curated context pages before
writing code or running analysis:

  llm-wiki/index.md         → index of all wiki pages
  llm-wiki/project.md       → project identity, non-goals, correctness model
  llm-wiki/agent-rules.md   → binding wiki workflow and governance rules
  llm-wiki/agent-contract.md → session lifecycle and tool selection contract

If generated pages are missing: gograph build . --precise && gograph wiki
Wiki regeneration removes obsolete generator-owned packages/*.md pages while
preserving custom pages and packages/README.md.

━━━ PREREQUISITE ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
Repository analysis commands read from .gograph/graph.json. Build it once before
using them. The capabilities, help, version, doctor, and external 'doc' commands do not
need an index:

  gograph build .            fast, tolerates broken code — use during development
  gograph build . --precise  type-checked CHA/SSA; records precise or precise_fallback
                               using repository SSA bodies (not dependency bodies),
                               unless a failed retry can retain a fresh precise artifact
  gograph build . --precise --strict
                             same publication semantics, but exits non-zero when precise
                             enrichment fails so CI cannot miss a fallback
  gograph build . --precise --memory-mode=low --max-memory=1GiB
                             same graph semantics with aggressive reclamation and a
                             soft Go runtime memory target; may use more GC CPU and is not a hard RSS cap

After build: graph.json + Markdown reports are written to .gograph/.
Common queries decode only the parts of graph.json they need; gograph source
is the cheapest read. Details: gograph help caches
The checkout uses compact JSON. New shared precise cache entries use gzip.
The .gograph/ ignore entry is appended to the Git repository root .gitignore
when available; outside Git, the build target .gitignore is used.
If no Go files are found, or none can be parsed, build exits before replacing artifacts.
Partial builds record parse failures and selection/security warnings in graph.json.
  gograph stats   → counts plus complete/partial build and ast/precise/fallback status
  gograph stale   → checks source selection, build context, and content digests;
                    exits 0 (up to date), 1 (error), or 2 (stale)
  gograph validate --repo PATH --binding-json JSON --json
                  → one exact structural predicate against the persisted snapshot;
                    exits 0 (pass), 1 (evaluated fail), or 2 (cannot evaluate)

CLI graph-backed analysis uses the last trusted persisted graph, written by a manual build or an
opt-in MCP publication; a query that finds it stale rebuilds it first with its recorded precision,
tags and excluded dirs (--no-refresh or GOGRAPH_NO_REFRESH=1 turns this off).
The project is the nearest directory with go.mod or .git; a text query answered from a
parent directory's project names it on stderr. --root <dir> uses exactly that project.
--timings reports each phase on stderr as it starts and ends; use it when a command
is slow or times out. Repository graph-backed --json envelopes add
gograph.graph-state.v1 so source, freshness, completeness, precision, refresh,
and persistence are explicit. Text stats/stale show the persisted state.
The MCP server checks source freshness and newer persisted graphs per call.
After edits it rebuilds in the current requested mode, so precise analysis is
recomputed. Refresh-backed MCP results retain their compatibility text and add
gograph.mcp-result.v1 structured content plus _meta.gograph_graph_state. Failed
precise enrichment may serve a marked in-memory fallback; an operational
refresh failure may serve the last trusted stale artifact. Degraded states are
not silently published, and build-context mismatches still fail closed.

Repository source and persisted-index reads are confined beneath the selected
authority: linked directories and linked or special recognized Go build inputs are excluded, linked or
non-regular go.mod/go.sum/go.work/go.work.sum/vendor/modules.txt metadata is
rejected before toolchain use. Unrelated regular-file or dangling links with
non-Go extensions are not cmd/go inputs and do not block precision. Excluded
directory symlinks beneath explicit --exclude-dirs are masked from precise Go
loading without following their targets. Linked Go inputs/metadata remain errors;
an existing Go -overlay conflicts with this masking. See docs/build-selection.md.
Applicable
go.work members may be sibling modules beneath the nearest real Git checkout;
without that boundary they remain confined beneath the workspace directory.
Every member directory and metadata file is validated before toolchain use.
Precise analysis and doc reject source-tree links the Go toolchain may inspect
across the selected root plus its effective module root, or the workspace root
and member trees; .git and .gograph are excluded from that preflight;
graph.json must be a regular file beneath a real .gograph directory, and
graphs with a missing or unsupported source-policy marker are rebuild-required.
Whole graph, saved-baseline, validation, MCP-reload, and workspace-overlay JSON
reads reject artifacts larger than ` + graph.ArtifactLimitPhrase() + ` before allocation. Set GOGRAPH_MAX_ARTIFACT_BYTES to a size from 1 MiB to 8 GiB (default 1 GiB); --max-artifact-size sets it for one command; that ceiling is not the soft --max-memory target. A manual build
treats oversized previous graph state as unusable and reconstructs it from source.
Serialized graph roots are ignored. Use the current binary when analyzing
untrusted repositories; older binaries do not enforce this source-confinement contract.

Repository-controlled session, snapshot, boundary, gate-init, and generated
wiki destinations use rooted regular-file operations and refuse descendant
links that could redirect reads, writes, or cleanup outside their selected root.

MCP refreshes stay in memory by default. Starting
  gograph mcp [path] --persist-refresh [--tags=integration] [--memory-mode=low] [--max-memory=1GiB]
publishes each confirmed-fresh startup build or refresh as graph.json plus nine
reports. It keeps one latest state (not a branch cache), does not edit .gitignore,
and reports later publication failures as persistence=failed while serving the
fresh in-memory result and retrying publication on a later call. MCP
refresh uses the same low-memory policy as CLI builds when those options are set.
An explicit --tags selection replaces GOFLAGS -tags and is retained by startup,
incremental/precise refreshes, and baselines; gograph_capabilities reports both
requested and effective build tags under analysis_build_context.
Use --exclude-dirs=legacy,examples/broken with build or mcp to omit literal,
repository-relative directory subtrees from AST and precise analysis targets.
This selection is fingerprinted and retained by MCP refreshes; capabilities
reports exclude_dirs under analysis_build_context. Imported dependencies still
must type-check, and source safety checks are never disabled by exclusions.
Workspace members declare exclude_dirs: [legacy, examples/broken] in the manifest.
The persisted graph is bound to that effective Go environment and selection;
starting MCP under a different GOWORK/build context treats it as stale and must
refresh successfully or return a diagnostic instead of serving mismatched facts.
Run doctor --json for the diagnostic.

━━━ FEDERATED WORKSPACES ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
A regular .gograph-workspace.yml establishes a workspace root and confines
every member beneath it. Member graph.json artifacts remain authoritative and
independently fingerprinted; .gograph/workspace.json is a deterministic,
scope-specific cross-repository overlay rather than a merged fleet graph.

  gograph workspace build                 read members; write only the overlay
  gograph workspace build --refresh-members [--tags=integration]
                                            explicitly permit member graph writes
                                            (accepts the same low-memory build options)
  gograph workspace status --json         member and overlay health/fingerprints
  gograph workspace query [--scope ID] [--tags=integration] TERM --json
  gograph workspace path [--scope ID] [--tags=integration] FROM TO --json
  gograph workspace impact [--scope ID] [--tags=integration] TARGET --json

Path and impact traverse exact facts by default. Add --include-possible only
for exploratory traversal of ambiguous/possible evidence. The workspace MCP
server is read-only and exposes gograph_workspace_status,
gograph_workspace_query, gograph_workspace_path, and gograph_workspace_impact.
For those four operations, MCP JSON text is exactly the CLI results object;
the CLI only adds its generic command envelope. Workspace changes are not part
of workspace v1. Advisory Git status disables member-configured fsmonitor hooks
and optional index writes.

Repository and workspace path queries rank competing routes by exact before
ambiguous/possible, then shorter, production before tests, typed resolution
before heuristics, and fewer cross-repository transitions when otherwise
equivalent. A canonical edge key makes the selected path deterministic.

━━━ CLI / MCP TRANSPORT COVERAGE ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
Every repository query, analysis, and workflow capability has a project MCP
equivalent. The normal mapping is CLI '<command>' → MCP 'gograph_<command>'.
Special mappings are 'contract' → gograph_api, 'boundaries --create' →
gograph_boundaries_create, and the four 'session' actions →
gograph_session_create/end/audit/cleanup. That project server exposes 70 tools:
66 CLI-equivalent capabilities plus four session lifecycle tools.

Workspace status, query, path, and impact use the separate four-tool workspace
MCP server described above. CLI-only process, host, CI, and artifact operations
are build, validate, doctor, gate, snapshot, add-claude-plugin, hook-guard,
hook, project/workspace MCP startup, workspace build/member refresh, and help. The
standalone version and whatsnew commands remain CLI-only, while gograph_capabilities
exposes the running MCP server version directly.
These boundaries describe callable functionality; output presentation remains
transport-specific (CLI flags/envelopes versus typed MCP arguments/content).

━━━ COMMON WORKFLOWS ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
  Start of any session         → doctor --json, stale, summary  (installation + graph health + briefing)
  Explore an unfamiliar term   → explore <term> [--compact|--deep]  (bounded discovery at the needed detail)
  Onboard to unfamiliar repo   → hotspot, skeleton, focus <pkg>
  Find where X is defined      → query <term>  then  source <sym> to read body
  Understand a symbol (raw)    → context <sym>  (callers+callees+source+tests in one call)
  Understand all changed syms  → context --uncommitted  (all contexts bundled — use after plan --uncommitted)
  Understand a symbol (deep)   → explain <sym>  (role, complexity, SQL, env, routes, interfaces)
  Before editing any symbol    → plan <sym>     (callers, tests, SQL/env/route risk)
  After editing, before commit → build . --precise  then  review --uncommitted
  Before a package refactor    → dependents <pkg>  (every consumer of this package)
  Full blast radius of change  → impact <sym>  or  impact --uncommitted  or  impact --since <ref>
  PR / branch scope review     → changes --git main
  HTTP route census            → routes [term] [--module MODULE] [--include-tests]
  HTTP endpoint deep-dive      → endpoint <handler>  (route + call chain + SQL + env)
  Error root-cause trace       → errorflow <err_str>
  Security source/sink scan    → flow [term] [--source kind] [--sink kind]
  Dead code sweep              → orphans
  Test coverage gaps (codebase) → untested  (exact/possible test attribution in one risk-sorted sweep)
  Product reach of one test     → coverage <TestFunc>  (transitive exact/possible static attribution)
  Tests reaching one product    → tests <sym> --transitive  (reverse exact/possible paths in one call)
  Durable symbol reference      → identity <sym>  (print or re-resolve a canonical stable ID)
  Diagnose install/graph health → doctor --json  (PATH, freshness, analysis capabilities, diagnostic)
  External symbol signature    → doc <pkg.Symbol>  (stdlib/third-party — no graph required)
  API breaking-change check    → api --since <ref>
  Read code at another commit   → --rev <ref> <query>  (e.g. --rev 3b37747 source file.go; cached per commit)
  CI enforcement               → gate, check --since <ref>

━━━ WHEN TO USE WHAT ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
FINDING THINGS — four different scopes:
  explore <term>    bounded first call; add --compact for counts/identity or --deep for depth-3 evidence
  query <term> [--no-tests] broad: searches symbols, struct fields, files, packages, imports, call sites, routes
  strings <term>    literal: Go string literals (raw route strings, URLs, messages) with enclosing function
  node <sym>...    exact: AST metadata for named symbols (kind, file, line, signature, doc)
  source <sym>      body: extracts the actual source code block — use instead of reading the file (--package P picks one)

CALL GRAPH — two different depths:
  callers/callees <sym> [--depth N]   bounded: 1 hop (default) up to 10 — use for focused exploration
  impact <sym>                         unbounded: full BFS to ALL transitive callers — can be large on hotspots
  Call-graph symbol selectors accept short names ("Validate"), pkg.Name (package-level
    symbols only), Recv.Method or (*Recv).Method, file selectors (dir/file.go:Name,
    dir/file.go:Recv.Method, or file.go:Name by file name alone), package-path selectors
    (internal/app::Name, internal/app.Name), and fully-qualified IDs; path accepts them too.
    Exact spellings win: callers/callees never also select longer names (Validate is not
    ValidateAll); a short name matching nothing exactly falls back to a substring match.
    Selectors work on AST graphs too; --precise also resolves chained calls
    (NewX().Method()) and interface dispatch. callers also accepts an interface method
    ("Repository.Delete"), expanding every recorded precise implementer and returning a
    shared source site once. A file selector that matches nothing prints the real ones.

SYMBOL UNDERSTANDING — three different outputs:
  explore <term>   discovery plus bounded symbol context; compact/default/deep control response detail
  context <sym>   structured data: node + source + callers + callees + tests — fast, token-efficient
  explain <sym>   narrative: role classification, prod vs test split, complexity, SQL, env, routes, interfaces
                  → use context when you need lists to act on; use explain when you need to understand purpose

PACKAGE RELATIONS — three different questions:
  deps <pkg>           what does this package import? (outgoing)
  dependents <pkg>     what imports this package? (incoming) — essential before refactoring a package
  imports <path>       which files import this specific import path? — for tracing one external dependency

STRUCT / TYPE — five different angles:
  fields <struct>        what fields does this struct have?
  embeds <struct>        which structs embed this struct?
  constructors <struct>  which functions return this struct? (New*, factory functions)
  literals <struct>      where is this struct initialized as Foo{...}? (run before adding a required field; --no-tests)
  implementers <iface>   which structs satisfy this interface? Precise production results
                         merge AST-discovered test-file fakes; add --test-only for only fakes.
  interfaces <struct>    which interfaces does this struct satisfy? (inverse of implementers)
  usages <type>          where is this type used? (param/return types, struct fields,
                         iface methods, and composite Foo{...} construction)
                         Use literals <type> for only the construction subset.
                         usages Type.Field (or a bare field name) lists field reads,
                         writes, address-of and literal sites (typed with --precise).
                         → use before changing any interface or type — shows the full blast radius

PACKAGE vs SYMBOL scope:
  focus <pkg>    everything in a package: files, all symbols, internal calls, imports
  public <pkg>   exported symbols only: the package's API surface
  context <sym>  one symbol only: deep slice of a single function/struct/interface

ERRORS — two different questions:
  errors              where are all errors defined and returned in the codebase?
  errorflow <term>    how does this specific error reach the HTTP layer? (definition → return/reference sites → entry point)

SECURITY FLOW — potential untrusted data paths:
  flow [term]         HTTP request / decoded JSON / environment → SQL query text,
                      process execution, filesystem path, or outbound HTTP target
  --source / --sink   restrict to one documented or policy-defined source or sink kind
  --no-tests          production-only scan (tests are included by default)
  --package <path>    analyze only these import paths (prefix/... for descendants; repeatable)
  --config <path>     policy: return or argument sanitizers, custom sources and sinks;
                      defaults to gograph/flow.json, else .gograph/flow.json

━━━ OUTPUT FORMAT ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
Query and composed-analysis commands document JSON individually. Files-only is
implemented by query, focus, node, public, fields, embeds, imports, callers,
callees, impact, implementers, envs, interfaces, concurrency, tests, routes,
sql, errors, flow, orphans, mutate, constructors, literals, usages,
returnusage, schema, globals, mocks, fixtures, boundaries, httpcalls, and
dependents. Empty files-only results write zero lines. Mermaid is limited to
the graph-oriented commands listed below. Request only one output mode at a time:

  (default)       [kind] Name — detail  (file:line)  — one result per line
  --json          {"schema_version":"1","command":"...","status":"ok",
                   "query":"...","count":N,"results":[...],
                   "graph_state":{"schema_version":"gograph.graph-state.v1",...}}
  --files-only    flat deduplicated list of file paths — use for checklists
  --mermaid       visual dependency/call diagrams in Mermaid format
                  (supported by deps, dependents, coupling, callers, callees, path, impact, endpoint)

For supported commands, use --json for structured pipelines and --files-only
when you only need involved file paths. Other mutation/administration commands
remain text; doctor accepts --json with its own versioned document, and session
audit accepts --json and returns its native audit object.
Workspace build, status, query, path, and impact also accept --json;
workspace status/query/path/impact results are identical to their MCP JSON.
Machine validation uses gograph.validation.v1 instead of the generic envelope.

━━━ STATIC ANALYSIS LIMITATIONS ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
Know these before trusting results:

  Getter parameters     precise builds report constant keys passed to function parameters
                        with an observed os.Getenv fallback, including one same-package helper.
                        These are conditional reads, not proof of the injected function's behavior.
                        Arbitrary getter propagation and dynamic keys are not resolved.
  Variable usages       package-level variable references require a precise build; local
                        shadowing is excluded. AST-only graphs do not contain these references.
  Route factories       precise builds name the factory and follow a statically known
                        returned function or closure, through at most eight factory calls.
                        The returned handler is not resolved for dynamic or multiple returns.
  Route receivers       AST builds check supported router import provenance; precise
                        builds check router types and local path/function-handler adapters.
                        Unresolved local types remain explicit route candidates in AST mode.
                        Rebuild with --precise to check them; unsupported types are excluded.
  Empty AST answers     tests, envs and usages warn that an empty answer may be incomplete
                        and recommend gograph build . --precise (text, JSON and MCP).

  Interface dispatch    default AST graphs may miss dynamic targets. Precise SSA devirtualizes
                        only receivers proven to contain one concrete dynamic type; a single
                        visible implementation is not proof. Open invokes retain every named
                        in-repository CHA target as possible and can over-approximate runtime
                        reachability. Reflection, unsafe, plugins, unresolved function values,
                        test-only packages, unnamed types, and external implementations can remain incomplete.
  Test attribution      AST graphs use selector-name heuristics. Precise builds type-resolve
                        compiling tests: direct calls, local method values, and single-assignment
                        non-escaping concrete interface locals can be exact. Open interface paths
                        remain possible and propagate through transitive tests/untested results.
                        typed_partial means some tests stayed heuristic. Static attribution is not runtime coverage.
  errorflow             heuristic AST traversal — NOT SSA/data-flow. Useful for navigation,
                        not proof. Confidence rating (HIGH/MEDIUM) is a heuristic estimate.
  flow                  interprocedural, path-insensitive AST taint analysis with call/return
                        context for the 3 most recent call sites (--context-depth, max 16).
                        Deeper chains are still followed; returns past a dropped call site
                        are low confidence. A size-derived --max-work budget bounds the run;
                        an exhausted budget is reported as INCOMPLETE (exit 2). Findings are review
                        leads, not proof; globals, reflection, arbitrary heap aliases, and some
                        dynamic calls are not modeled. Use a precise build for stronger method/
                        interface targets. External calls lower confidence.
                        Sanitizers apply to return values only.
  endpoint              constant Gin/Echo/Fiber Group() and Chi Route() prefixes are
                        composed. Dynamic prefixes remain best-effort; search those by
                        known suffix or handler symbol.
  impact / skeleton     can produce very large output on hotspot symbols or large repos.
                        Use callers --depth N for bounded traversal instead of impact.
  CLI snapshot results  reflect the last trusted persisted graph. JSON graph-backed commands
                        report graph_state; text users can run stats/stale. stale exit status
                        encodes result (0 = up to date, 1 = error, 2 = stale).
  MCP analysis          checks source freshness and newer graph.json artifacts per call;
                        edits preserve/retry the requested precision. Each refresh-backed result
                        reports persisted/in-memory, current/stale, complete/partial, and
                        ast/precise/fallback state. Degraded trusted results remain usable and
                        explicit; mismatched Go build contexts fail closed. stale/default
                        changes/stats inspect trusted persisted graph.json, or the startup
                        auto-build fallback when no usable artifact exists. --persist-refresh
                        can publish successful refreshes for later CLI/server processes.
  Subdirectory safe     graph-backed query commands auto-discover the repository root
                        from Go/Git analysis inputs or a supported graph.json. A
                        workspace-only .gograph/ directory is not repository authority. No need to cd
                        back to the repo root before running plan or review.

━━━ COMMANDS ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
AGENT WORKFLOW RULES (CRITICAL):
1. BEFORE editing: run 'gograph plan <symbol>' — callers, tests, SQL/env/route risk in one call
2. AFTER editing:  run 'gograph build . --precise' then 'gograph review --uncommitted'

INDEXING:
build . [--precise] [--strict] [--tags=integration] [--memory-mode=low] [--max-memory=1GiB]
                     : parse AST, stage graph.json + reports, commit graph.json last
                       Honors Go build constraints and cmd/go package-directory rules;
                       skips generated, module-ignored, and Git-ignored sources.
                       --tags selects a comma-separated tagged build context and
                       overrides any GOFLAGS -tags value. Without it, GOFLAGS applies.
                       --strict requires --precise and makes enrichment fallback
                       non-zero after the diagnostic artifact is published/retained.
                       Low mode (--optimize=memory for any command, or GOGRAPH_OPTIMIZE) preserves
                       precision and may use more CPU. max-memory is a soft Go runtime memory target, not RSS.
workspace <command>  : federated cross-repository overlay. Commands: build, status,
                       query, path, impact, mcp. Member refresh is opt-in through
                       'workspace build --refresh-members'. CLI and MCP status,
                       query, path, and impact share the same result contracts.
stale [--tags=integration]
                     : check source selection, build context, and content digests
                       exit 0 = up to date, 1 = error, 2 = stale
stats                : schema/build/precision health, parse failures, and symbol/call/route counts
                       including ast_heuristic/typed_complete/typed_partial test resolution
validate --repo PATH --binding-json JSON --json
                     : exact symbol/import/call/implementation predicate against one
                       current persisted graph; never builds or refreshes

QUERY COMMANDS:
boundaries [--config PATH] : verify the persisted graph against gograph/boundaries.json (committable), else .gograph/boundaries.json by default;
                       run stale/build first, or select another confined policy with --config PATH
boundaries --create [--config PATH] : auto-generate a baseline boundaries config from the current graph
callees <fn> [--no-tests] [--depth N]: what fn calls (depth=1 direct; --depth 2+ expands N hops, max 10)
callers <fn> [--no-tests] [--depth N] [--exact]: who calls fn (depth=1 direct; max 10)
  complexity [sym]     : cyclomatic complexity estimate per function (highest first;
                         source unreadable/unparseable is retained as UNKNOWN/-1)
concurrency [str]    : goroutine spawns (incl. WaitGroup.Go), channel sends, typed sync calls
concurrency --locks <function>
                     : each Lock/RLock/TryLock or lock helper, its release (unlock lines or helpers,
                       deferred, or none) and the calls under the lock (lexical)
coupling [pkg] [--include-stdlib] [--internal-only]
                     : fan-in, fan-out, and instability per package
diagram [--group-by package|module|service|file] [--max-depth N] [--include-stdlib]
                     : Mermaid architecture diagram of package dependency graph
embeds <struct>      : structs embedding this struct
envs [str]           : os.Getenv/os.LookupEnv/supported Viper Get* reads
errors [term] [--no-tests] : error constructors, sentinels, and panic sites
fields <struct>      : fields/types of struct
focus <pkg>          : all files, symbols, calls, imports for one package
godobj               : god-object struct candidates (--methods N --fields N --calls N --top N)
impact <sym>         : full transitive blast radius — WARNING: can be large on hotspot symbols
impact --uncommitted : blast radius of all uncommitted changes
impact --since <ref> : blast radius of all symbols changed since a git ref (e.g. main, HEAD~5)
implementers <iface> [--test-only] : structs implementing iface (--test-only = test/mock files only)
imports <path>       : files importing a specific import path
interfaces <struct>  : interfaces satisfied by this struct (inverse of implementers)
node <sym>           : AST metadata for one symbol (kind, file, line, signature, doc)
orphans              : symbols unreachable via BFS from main/init, test, route, and eligible public roots
path <from> <to>     : best ranked call chain between two symbols
public <pkg>         : exported symbols only
query <term...> [--no-tests] [--path DIR|FILE] [--package P] : broad OR search — symbols, struct fields, files, packages, imports, call sites, routes; scope alone lists its declarations
strings <term...> [--no-tests] [--path DIR|FILE] [--package P] : Go string literals containing a term, with enclosing function
routes [term] [--module MODULE] [--include-tests] [--limit N] [--cursor CURSOR]
                     : deterministic HTTP route pages. Production only by default;
                       term matches method/path, handler, or file; module accepts
                       an exact module path/directory, unique nested basename, or
                       the repository directory name for a root module.
                       Defaults to 100 rows, maximum 200, with a 64 KiB page budget.
                       Continue a truncated result with its cursor and the same filters.
                       JSON mirrors total/returned/truncated/next_cursor on its envelope.
                       --files-only follows all pages and emits the complete file set,
                       not a complete route-row dump.
source <sym...>      : confined exact source for function/method/struct/interface/
                       type/variable/constant — USE THIS instead of reading files;
                       several selectors in one call; --lines A-B for a region of
                       a declaration or of path/file.go (imports included)
sql [term] [--table T] [--verb V] [--access read|write|ddl] [--function F]
                     [--module M] [--no-tests] [--limit N] [--cursor C]
                     : bounded gograph.sql.v1 PostgreSQL static SQL census. Direct literals plus
                       statically resolvable local or same-file package const/var declarations,
                       straight-line assignments,
                       and bounded concatenations are indexed. Table/verb/access flags repeat
                       with OR semantics; different filter categories AND-compose. Tests
                       remain included unless --no-tests is set. Pages default to 100,
                       allow at most 200, and expose total/returned/truncated/next_cursor.
tests [sym] [--transitive] [--exact-only] [--package <name>]
tests <sym...> --format go-test
                     : tests to run for one or several symbols; one index load, one merged
                       selection, unresolved symbols listed as unselected. Status partial
                       or unfollowed_places above 0: tests may be missing, run the package
                     : direct attributed test calls by default; Receiver.Method and stable IDs
                       are accepted. --transitive returns every
                       test with an exact/possible stable-ID path to one product symbol.

TOKEN SAVERS (COMPOSED COMMANDS — each replaces 3-8 separate calls):
api --since <ref|graph.json>
                     : breaking API/contract changes since a Git ref or saved graph;
                       saved graphs must be regular files inside the project root,
                       have no linked path component, and carry the exact current
                       source-policy marker; their serialized root is ignored
arity [--min 5]      : functions with too many arguments
changes              : symbols modified/new/deleted since the trusted persisted graph;
                       deleted includes files absent from the safe selected inventory
changes --git <ref>  : symbols in files changed since a git ref (e.g. main, HEAD~5, v1.4.50)
constructors <struct>: factory functions returning this struct
explore <term...> [--compact|--deep] [--limit N] [--exact]
                     : bounded ranked lexical matches plus an explicitly selected symbol's
                       source, callers, callees, tests, and exact identity-resolved transitive impact. Question-like
                       text is lexical, not model-interpreted; selection_basis, ambiguity,
                       totals, and truncation are explicit. Standard defaults to 10 rows;
                       compact defaults to 5 and returns identity/role plus complete counts;
                       deep defaults to 25 and adds depth-3 exact evidence, package context,
                       and explanation. Explicit limits override those defaults (maximum 100).
literals <struct>    : composite literal sites Foo{...} — run before adding/removing a required field
usages <type>        : where a type appears in signatures, fields, interface methods,
                       or composite literals; use literals <type> for only Foo{...} sites
usages <Type.Field>  : every read/write/address/literal use of a struct field (precise build)
returnusage <fn>     : how each caller uses the return value of fn (discarded/assigned/returned/passed)
risk <sym>           : risk evaluation — blast radius, complexity, tests, SQL/env (0-100 score + verdict)
risk --uncommitted   : risk evaluation for all uncommitted changes
context <sym> [--limit N] [--exact]: node+source+callers+callees+tests — raw structured data
context --uncommitted    : context for ALL uncommitted symbols in one call (replaces 5-8 sequential context calls)
                           NOTE: every context response now includes 'role' (architectural classification)
dependents <pkg>     : packages that import this package (run before any package refactor)
deps <pkg> [--transitive]: import dependency tree (add --transitive for full BFS closure)
endpoint <handler>   : route + handler + full call chain + SQL + env reads
                       INPUT: handler symbol name (always works) or flat route string (flat routers only)
errorflow <term> [--no-tests]: error definition → return sites → likely HTTP entry point path
flow [term] [--source kind] [--sink kind] [--config path] [--no-tests] [--max-work N] [--context-depth N]
                     : potential HTTP/JSON/env input paths to SQL, process, file, or HTTP sinks
                       source: http_request | decoded_json | environment
                       sink: sql_query | process_execution | filesystem | outbound_http
                       tests are included by default; sanitizer policy is evaluated at query time
                       flow.json: {"sanitizers":[{"function":"pkg.Clean","for":["filesystem"]}]}
explain <sym>        : narrative summary — role, complexity, SQL, env, routes, interfaces, tests
                       (use explain for understanding; use context for raw data to act on)
fixtures <pkg>       : test helper structs and functions in test files
globals <pkg|dir>    : package-level vars, consts, and functions mutating them
hotspot [--top N] [--include-tests] [--possible]
                     : functions ranked by incoming call count — study these first
mocks <iface>        : alias for 'implementers --test-only' (kept for compatibility)
mutate <field>       : functions that mutate a struct field. Use Type.Field to avoid same-name
                       fields on other structs. Covers assignments; ++/+= and indirect method,
                       atomic/sync/channel mutations require --precise. Indirect rows show via=<method>.
plan <sym> [--with-context]
                     : change plan — callers, tests, SQL/env/route risk, public API impact
plan --uncommitted [--with-context]
                     : change plan for all currently uncommitted modified symbols
review <sym>         : post-edit review — test coverage, complexity, risk profile
review --uncommitted : post-edit review for all uncommitted changes
review --since <ref> : review everything changed after a Git ref (commits + edits)
risk <sym>           : change risk profile — blast radius, complexity, test coverage, SQL/env dependencies
risk --uncommitted   : change risk profile for all uncommitted changes
schema <table>       : structs mapped to a DB table via struct tags
skeleton [file]      : one indexed file's API signatures, or the full repository when omitted
trace <err_str>      : alias for errorflow (kept for compatibility)
doc <pkg[.Symbol]>  : "go doc <query>" — signature + doc comment for any stdlib or third-party symbol.
                       No graph required. Examples: doc fmt.Errorf  doc net/http.HandleFunc  doc io.Reader
                       doc github.com/jackc/pgx/v5.Conn.QueryRow
                       Filesystem-shaped queries are rejected. Runs the local Go toolchain after
                       rejecting source-tree links across the selected root plus its effective
                       module root, or the workspace root and member trees (.git/.gograph excluded),
                       and validating Go tool metadata plus confined workspace members;
                       dependency resolution remains open-world.
httpcalls [term]     : net/http Get/Post/PostForm/Head calls and possible NewRequest/WithContext construction.
                       Filter by method, URL/base expression, or function. Includes bounded static suffixes;
                       workspace http_clients maps lexical bases or env:KEY to logical authorities.
                       No runtime environment reads; unresolved URLs remain diagnostics in workspace query.
                       Client receiver methods and arbitrary URL-building functions are not inferred.
summary              : hotspots + worst instability + top complexity + reachability-orphan/god-object counts
coverage <test> [--exact-only] [--package <name>] : transitive product symbols statically reached by one unambiguous test.
identity <sym> [--package <name>] : print or re-resolve canonical stable symbol identity.
untested [--pkg <n>] [--top N] [--exclude <glob>] [--wide]
                     : called production functions without an exact transitive test path.
                       Proven concrete interface receivers are exact; open CHA dispatch remains
                       visible as test_resolution=possible. --wide prints full stable symbol IDs.
                       Sorted by caller count. Replaces N 'tests <sym>' calls.
doctor [--json]      : inspect installations plus the current repository graph's
                       freshness, analysis mode/capabilities, and build-context diagnostic.
check [--config p] [--uncommitted] [--since ref|graph.json]
                     : static policy checks (boundaries, API drift, changed-route/export tests,
                       test coverage, orphans, globals, arity, and complexity);
                       relative/default config paths are project-confined; absolute
                       config is an explicit regular local file; saved baselines
                       must be regular non-linked in-project files with the exact
                       current source-policy marker and cannot supply the trusted root
gate                 : CI/CD enforcement against regular, non-linked project-root
                       .gograph.yml; delta gates use the previous persisted graph
gate init            : exclusively create a regular .gograph.yml; refuses links/overwrite
snapshot <subcmd>    : confined architectural metric snapshots (save, diff, list, drop)
mcp [path] [--persist-refresh] [--tags=integration] [--memory-mode=low] [--max-memory=1GiB] [--tools core]
                     : start MCP server over stdio; refreshes stay in memory by default;
                       opt-in publishes one latest graph/report set without editing .gitignore;
                       a different startup Go context makes the artifact stale, not silently trusted
gograph session <action>     : start/end audit sessions (create [word], end, audit, cleanup)
                               storage is confined to regular .gograph session entries
                               create returns a caller selector: --session-id ID or
                               GOGRAPH_SESSION=ID. Independent callers may each create.
                               Only selected owner calls require intentions and log telemetry;
                               unselected readers never affect another caller's audit.
                               Foreign writes/end/cleanup refuse and name the active session.
                               NOTE: MCP tool calls (gograph_plan, gograph_review) are
                               now correctly recorded in session audit counters.
add-claude-plugin    : install Claude Desktop MCP config + shared rules + gograph hook --agent claude;
                       Claude Code MCP registration uses the printed 'claude mcp add' command
hook-guard [rules]   : PreToolUse hook for Claude Code, Codex and Antigravity — redirects
                       indexed-repository Go symbol greps to gograph. Opt-in rules:
                       --deny-go-writes, --deny-region-reads, --require-reason,
                       --require-session (--strict = all); --ask prompts instead of denying
hook --agent A       : PreToolUse hook steering Go navigation (symbol searches, .go region
                       reads, unexplained Go text searches) for claude (default), codex,
                       opencode and agy; opt-in --deny-go-writes, --require-session;
                       --record DIR, --selftest DIR; --help prints registrations`)
	fmt.Println("\nCHANGE SELECTION\n" + search.CurrentChangeSelectionContract)
	return 0
}

type buildOptions struct {
	ExcludeDirs []string
	Root        string
	Precise     bool
	Strict      bool
	Force       bool // rebuild and rewrite even when the graph is current
	Tags        []string
	Memory      memorylimit.Policy
}

func parseBuildTagsOption(args []string, index int, tags *[]string) (bool, int, error) {
	argument := args[index]
	value := ""
	switch {
	case argument == "--tags":
		if index+1 >= len(args) {
			return true, index, fmt.Errorf("--tags requires a comma-separated value")
		}
		value = args[index+1]
		index++
	case strings.HasPrefix(argument, "--tags="):
		value = strings.TrimPrefix(argument, "--tags=")
	default:
		return false, index, nil
	}
	*tags = append(*tags, value)
	return true, index, nil
}

func parseBuildArgs(args []string) (buildOptions, error) {
	options := buildOptions{Root: ".", Memory: defaultMemoryPolicy()}
	rootSet := false
	positionalOnly := false
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if !positionalOnly {
			if argument == "--" {
				positionalOnly = true
				continue
			}
			if argument == "--precise" {
				options.Precise = true
				continue
			}
			if argument == "--strict" {
				options.Strict = true
				continue
			}
			if argument == "--force" {
				options.Force = true
				continue
			}
			handled, consumedThrough, err := parseExcludeDirsOption(args, index, &options.ExcludeDirs)
			if err != nil {
				return buildOptions{}, err
			}
			if handled {
				index = consumedThrough
				continue
			}
			handled, consumedThrough, err = parseBuildTagsOption(args, index, &options.Tags)
			if err != nil {
				return buildOptions{}, err
			}
			if handled {
				index = consumedThrough
				continue
			}
			handled, consumedThrough, err = parseMemoryOption(args, index, &options.Memory)
			if err != nil {
				return buildOptions{}, err
			}
			if handled {
				index = consumedThrough
				continue
			}
			if strings.HasPrefix(argument, "-") {
				return buildOptions{}, fmt.Errorf("unknown build option %q", argument)
			}
		}
		if rootSet {
			return buildOptions{}, fmt.Errorf("build accepts at most one project path")
		}
		options.Root = argument
		rootSet = true
	}
	if err := options.Memory.Validate(); err != nil {
		return buildOptions{}, err
	}
	if options.Strict && !options.Precise {
		return buildOptions{}, fmt.Errorf("--strict requires --precise")
	}
	normalizedTags, err := buildctx.NormalizeBuildTags(options.Tags)
	if err != nil {
		return buildOptions{}, fmt.Errorf("invalid --tags: %w", err)
	}
	options.Tags = normalizedTags
	return options, nil
}

// projectRoot applies the shared project-root rule to a build or MCP path, so
// guards, graph loading, sessions, queries and cleanup use one root.
func projectRoot(path string) string {
	return rootfind.ResolveProjectRoot(path)
}

func runBuild(args []string) int {
	return runBuildWithPrevious(args, graphSnapshot{})
}

func runBuildWithPrevious(args []string, snapshot graphSnapshot) int {
	options, err := parseBuildArgs(args)
	if err != nil {
		return failCommandf("build", "invalid build arguments: %v", err)
	}
	options.Root = projectRoot(options.Root)
	controller, err := memorylimit.Apply(options.Memory)
	if err != nil {
		return failCommandf("build", "invalid memory policy: %v", err)
	}
	defer controller.Restore()

	absRoot, err := filepath.Abs(options.Root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error resolving path: %v\n", err)
		return 1
	}

	unlockBuild, waitedForBuild, err := acquireBuildLock(absRoot)
	if err != nil {
		return failCommandf("build", "%v", err)
	}
	defer unlockBuild()

	fmt.Printf("gograph build: scanning %s\n", absRoot)
	if err := buildctx.ValidateExcludeDirs(absRoot, options.ExcludeDirs); err != nil {
		return failCommandf("build", "invalid --exclude-dirs: %v", err)
	}
	if len(options.Tags) > 0 {
		fmt.Printf("  build tags: %s\n", strings.Join(options.Tags, ","))
	}
	if options.Memory.Mode != memorylimit.ModeStandard {
		fmt.Printf("  memory mode: %s\n", memoryPolicySummary(options.Memory))
	}

	buildConfig, configErr := resolveBuildConfigWithTags(absRoot, options.Tags, options.ExcludeDirs)
	if len(options.ExcludeDirs) > 0 {
		fmt.Printf("  excluded directories: %s\n", strings.Join(options.ExcludeDirs, ","))
	}
	// The sidecar answers "nothing changed" without decoding graph.json.
	if !options.Force && !waitedForBuild && configErr == nil {
		if meta := loadGraphMeta(absRoot); meta != nil && unchangedGraphFits(absRoot, meta, options.Precise) &&
			!search.StaleWithConfig(meta, absRoot, buildConfig).IsStale {
			addMissingSections(absRoot)
			fmt.Printf("  graph is current for this source and build context; nothing written (--force rebuilds): %s\n", filepath.Join(absRoot, graphFile))
			lastBuildReusedGraph = true
			return 0
		}
	}
	snapshot = snapshot.current(absRoot)
	previous := snapshot.g
	// The snapshot is summarized below: its records must not outlive the parse.
	if waitedForBuild && configErr == nil && previous != nil &&
		concurrentBuildFits(previous, options.Precise, search.StaleWithConfig(previous, absRoot, buildConfig).IsStale) {
		fmt.Printf("  reused the graph the concurrent build just published: %s\n", filepath.Join(absRoot, graphFile))
		lastBuildReusedGraph = true
		return 0
	}
	if !options.Force && configErr == nil && unchangedGraphFits(absRoot, previous, options.Precise) &&
		!search.StaleWithConfig(previous, absRoot, buildConfig).IsStale {
		fmt.Printf("  graph is current for this source and build context; nothing written (--force rebuilds): %s\n", filepath.Join(absRoot, graphFile))
		lastBuildReusedGraph = true
		return 0
	}
	if note := droppedTagsNote(previous, options.Tags); note != "" {
		fmt.Fprintln(os.Stderr, note)
	}
	parsed := startPhase("source parse", "")
	g, err := buildGraphWithConfig(absRoot, buildConfig, configErr, previous)
	parsed()
	snapshot = snapshot.summary()
	resetOutputGraph() // an automatic refresh has remembered the graph it replaces
	if err != nil {
		fmt.Fprintf(os.Stderr, "error building graph: %v\n", err)
		return 1
	}
	var preciseErr error
	if options.Precise {
		controller.Reclaim()
		var reused bool
		analyzed := startPhase("type-checked analysis", "")
		g, reused, preciseErr = preciseFromStore(absRoot, g, buildConfig, configErr, func() error {
			fmt.Println("  running type-checked precision analysis (this may take a moment)...")
			return enrichGraphPreciselyWithMemory(absRoot, g, buildConfig, configErr, options.Memory)
		})
		analyzed()
		if reused {
			fmt.Println("  reused the precise graph stored for this exact source and build context")
		}
		if preciseErr != nil {
			fmt.Fprintf(os.Stderr, "warning: precise enrichment failed: %v\n", preciseErr)
		}
		controller.Reclaim()
	}
	sortGraph(g)

	if err := writeGitignore(absRoot); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not update .gitignore: %v\n", err)
	}
	if err := refreshCompleteGraphSourceFingerprint(absRoot, g, buildConfig); err != nil {
		fmt.Fprintf(os.Stderr, "error finalizing graph source fingerprint: %v\n", err)
		return 1
	}

	jsonPath := filepath.Join(absRoot, graphFile)
	published := startPhase("index write", "")
	publication, err := publishWithPrevious(context.Background(), absRoot, g, manualArtifactPublication, func(candidate *graph.Graph, root string) search.StaleResult {
		return search.StaleWithConfig(candidate, root, buildConfig)
	}, snapshot)
	published()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error publishing graph artifacts: %v\n", err)
		return 1
	}
	g = publication.Graph

	fmt.Printf("  packages: %d  files: %d  symbols: %d  calls: %d\n",
		len(g.Packages), len(g.Files), len(g.Symbols), len(g.Calls))
	if publication.Published {
		fmt.Printf("  wrote %s\n", jsonPath)
		fmt.Printf("  wrote %d markdown reports to %s/\n", graphReportCount, outputDir)
	} else {
		fmt.Printf("  kept existing richer artifact %s\n", jsonPath)
	}
	if options.Strict && preciseErr != nil {
		fmt.Fprintln(os.Stderr, "error: strict precise build failed; the published or retained diagnostic artifact remains available")
		return 1
	}
	return 0
}

func BuildGraph(absRoot string) (*graph.Graph, error) {
	return buildGraphWithTags(absRoot, nil)
}

func buildGraphWithTags(absRoot string, tags []string) (*graph.Graph, error) {
	return buildGraphWithTagsContext(context.Background(), absRoot, tags)
}

func buildGraphWithTagsContext(ctx context.Context, absRoot string, tags []string, exclusions ...[]string) (*graph.Graph, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	buildConfig, configErr := buildctx.ResolveOrDefaultWithOptions(ctx, absRoot, buildSelectionOptions(tags, exclusions...))
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	previous, _ := loadPreviousGraph(absRoot)
	return buildGraphWithConfigContext(ctx, absRoot, buildConfig, configErr, previous)
}

func buildGraphWithConfig(absRoot string, buildConfig buildctx.Config, configErr error, previousGraphs ...*graph.Graph) (*graph.Graph, error) {
	return buildGraphWithConfigContext(context.Background(), absRoot, buildConfig, configErr, previousGraphs...)
}

func buildGraphWithConfigContext(ctx context.Context, absRoot string, buildConfig buildctx.Config, configErr error, previousGraphs ...*graph.Graph) (*graph.Graph, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	walk := scanner.WalkSelection(absRoot, buildConfig)
	files, selectionFingerprint, walkErrs := walk.Paths, walk.Fingerprint, walk.Errs
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sourceIdentity, fingerprintErr := repositoryfingerprint.Compute(ctx, absRoot, buildConfig, files)
	if fingerprintErr != nil {
		walkErrs = append(walkErrs, fmt.Errorf("compute repository source fingerprint: %w", fingerprintErr))
	}
	if configErr != nil {
		walkErrs = append([]error{fmt.Errorf("using default Go build context: %w", configErr)}, walkErrs...)
	}
	buildMetadata := &graph.BuildMetadata{
		ScannedFiles:            len(files),
		Precision:               graph.PrecisionAST,
		TestCallResolution:      graph.TestCallResolutionAST,
		SourcePolicyVersion:     graph.CurrentSourcePolicyVersion,
		AnalysisCacheVersion:    graph.CurrentAnalysisCacheVersion,
		BuildContextFingerprint: selectionFingerprint,
		BuildContextInputs:      buildConfig.FingerprintInputs(),
		SourceFingerprint:       sourceIdentity.Fingerprint,
		Selection:               graph.CaptureBuildSelection(buildConfig.BuildContext()),
	}
	buildMetadata.Selection.ExcludeDirs = buildConfig.ExcludeDirs()
	for _, e := range walkErrs {
		fmt.Fprintf(os.Stderr, "  warning: %v\n", e)
		buildMetadata.Warnings = append(buildMetadata.Warnings, e.Error())
	}
	if !quietBuildProgress {
		fmt.Fprintf(os.Stderr, "  found %d Go files to parse\n", len(files))
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no Go files in %s%s", absRoot, func() string {
			if len(buildMetadata.Warnings) == 0 {
				return ""
			}
			return ": " + strings.Join(buildMetadata.Warnings, "; ")
		}())
	}

	g := &graph.Graph{
		Version:     graph.Version,
		GeneratedAt: time.Now().UTC(),
		Root:        absRoot,
		Build:       buildMetadata,
	}

	if deps, err := parseDependencies(absRoot); err == nil {
		g.Dependencies = deps
	}

	// Pre-compute the module-rooted import path for each package directory.
	// This is read from go.mod once per unique directory and cached so that
	// the import path is available when generating stable symbol IDs below.
	dirToImportPath := make(map[string]string)
	for _, path := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(absRoot, path)
		if err != nil {
			continue
		}
		dir := filepath.Dir(rel)
		if _, seen := dirToImportPath[dir]; !seen {
			dirToImportPath[dir] = bestEffortImportPath(absRoot, dir, buildConfig)
		}
	}

	pkgMap := make(map[string]*graph.PackageNode)
	sourceReader, err := sourcefs.Open(absRoot)
	if err != nil {
		return nil, fmt.Errorf("opening repository source root: %w", err)
	}
	defer func() { _ = sourceReader.Close() }()

	type selectedSource struct {
		path   string
		rel    string
		dir    string
		digest string
	}
	selected := make([]selectedSource, 0, len(files))
	currentFiles := make(map[string]selectedSource, len(files))
	for _, path := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(absRoot, path)
		if err != nil {
			rel = path
		}
		rel = filepath.Clean(rel)
		dir := filepath.Dir(rel)
		source, err := sourceReader.ReadFile(rel)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  warning: read %s: %v\n", rel, err)
			buildMetadata.Failures = append(buildMetadata.Failures, graph.BuildFailure{File: rel, Error: err.Error()})
			continue
		}
		item := selectedSource{path: path, rel: rel, dir: dir, digest: graph.SourceDigest(source)}
		selected = append(selected, item)
		currentFiles[rel] = item
	}

	var previous *graph.Graph
	if len(previousGraphs) > 0 {
		previous = previousGraphs[0]
	}
	reuseEligible := previous != nil && previous.UsesCurrentSourcePolicy() &&
		previous.Build.AnalysisCacheVersion == graph.CurrentAnalysisCacheVersion &&
		previous.Build.BuildContextFingerprint == selectionFingerprint
	previousFiles := make(map[string]graph.FileNode)
	changedDirs := make(map[string]bool)
	if reuseEligible {
		for _, file := range previous.Files {
			rel := graphFileRelative(absRoot, file.Path)
			previousFiles[rel] = file
			if _, exists := currentFiles[rel]; !exists || file.ContentDigest == "" {
				changedDirs[filepath.Dir(rel)] = true
			}
		}
		for _, failure := range previous.Build.Failures {
			changedDirs[filepath.Dir(graphFileRelative(absRoot, failure.File))] = true
		}
		for rel, item := range currentFiles {
			old, exists := previousFiles[rel]
			if !exists || old.ContentDigest != item.digest {
				changedDirs[item.dir] = true
			}
		}
	} else {
		for _, item := range selected {
			changedDirs[item.dir] = true
		}
	}
	for dir := range changedDirs {
		if _, exists := dirToImportPath[dir]; exists {
			buildMetadata.RebuiltPackages++
		}
	}

	var changed []selectedSource
	reused := make(map[string]bool)
	for _, item := range selected {
		if _, known := previousFiles[item.rel]; known && !changedDirs[item.dir] {
			reused[item.rel] = true
		} else {
			changed = append(changed, item)
		}
	}
	if len(reused) > 0 {
		appendFileRecords(g, reuseFileAnalysis(previous, reused))
	}
	parseCtx, stopParsing := context.WithCancel(ctx)
	defer stopParsing()
	nextParsed := parseFiles(parseCtx, len(changed), func(index int) (*parser.FileResult, error) {
		item := changed[index]
		source, err := sourceReader.ReadFile(item.rel)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", item.rel, err)
		}
		result, err := parser.ParseSource(token.NewFileSet(), item.path, source, item.rel, dirToImportPath[item.dir])
		if err == nil {
			result.PackedFlow, result.FlowFunctions = graph.PackFlow(result.FlowFunctions), nil
		}
		return result, err
	})
	for _, item := range selected {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pkgImportPath := dirToImportPath[item.dir]
		if reused[item.rel] {
			file := previousFiles[item.rel]
			file.ID, file.Path, file.ContentDigest = item.rel, item.rel, item.digest
			g.Files = append(g.Files, file)
			buildMetadata.ParsedFiles++
			buildMetadata.ReusedFiles++
			addPackageFile(pkgMap, item.dir, pkgImportPath, file.PackageName, item.rel)
			continue
		}
		result, err := nextParsed()
		if err != nil {
			fmt.Fprintf(os.Stderr, "  warning: %v\n", err)
			buildMetadata.Failures = append(buildMetadata.Failures, graph.BuildFailure{File: item.rel, Error: err.Error()})
			continue
		}
		result.File.ContentDigest = item.digest
		buildMetadata.ParsedFiles++
		appendFileResult(g, result)
		addPackageFile(pkgMap, item.dir, pkgImportPath, result.File.PackageName, item.rel)
	}
	if buildMetadata.ParsedFiles == 0 {
		firstFailure := "unknown parse failure"
		if len(buildMetadata.Failures) > 0 {
			firstFailure = buildMetadata.Failures[0].Error
		}
		return nil, fmt.Errorf("none of %d Go files parsed successfully: %s", len(files), firstFailure)
	}
	buildMetadata.Complete = len(buildMetadata.Failures) == 0 && len(buildMetadata.Warnings) == 0
	indexInactiveFiles(g, absRoot, sourceReader, buildConfig, walk.Inactive, previous)
	recordNestedModules(g, absRoot, walk.NestedModules)

	pkgKeys := make([]string, 0, len(pkgMap))
	for k := range pkgMap {
		pkgKeys = append(pkgKeys, k)
	}
	sort.Strings(pkgKeys)
	for _, k := range pkgKeys {
		g.Packages = append(g.Packages, *pkgMap[k])
	}

	filterPotentialCalls(g)
	modules, moduleErr := moduleinventory.Discover(absRoot, g.Packages)
	if moduleErr != nil {
		fmt.Fprintf(os.Stderr, "  warning: %v\n", moduleErr)
		buildMetadata.Complete = false
		buildMetadata.Warnings = append(buildMetadata.Warnings, moduleErr.Error())
	} else {
		g.Modules = modules
		buildMetadata.WorkspaceFactsVersion = graph.CurrentWorkspaceFactsVersion
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sortGraph(g)
	return g, nil
}

func appendFileResult(g *graph.Graph, result *parser.FileResult) {
	g.Files = append(g.Files, result.File)
	appendFileRecords(g, result)
}

func appendFileRecords(g *graph.Graph, result *parser.FileResult) {
	g.Symbols = joinRecords(g.Symbols, result.Symbols)
	g.Imports = joinRecords(g.Imports, result.Imports)
	g.Calls = joinRecords(g.Calls, result.Calls)
	g.EnvReads = joinRecords(g.EnvReads, result.Env)
	for _, route := range result.Routes {
		if route.ReceiverVerified || route.ReceiverUnresolved {
			g.Routes = append(g.Routes, route)
		}
	}
	g.RouteCandidates = joinRecords(g.RouteCandidates, result.Routes)
	g.SQLs = joinRecords(g.SQLs, result.SQLs)
	g.Errors = joinRecords(g.Errors, result.Errors)
	g.Concurrency = joinRecords(g.Concurrency, result.Concurrency)
	g.TestEdges = joinRecords(g.TestEdges, result.TestEdges)
	g.Mutations = joinRecords(g.Mutations, result.Mutations)
	g.Literals = joinRecords(g.Literals, result.Literals)
	g.TypeRefs = joinRecords(g.TypeRefs, result.TypeRefs)
	g.Subtests = joinRecords(g.Subtests, result.Subtests)
	g.MakeCalls = joinRecords(g.MakeCalls, result.MakeCalls)
	g.HTTPCalls = joinRecords(g.HTTPCalls, result.HTTPCalls)
	g.FlowFunctions = joinRecords(g.FlowFunctions, result.PackedFlow)
}

// joinRecords appends further to records, and takes it over when there are
// none yet.
func joinRecords[S ~[]T, T any](records, further S) S {
	if len(records) == 0 && len(further) > 0 {
		return further
	}
	return append(records, further...)
}

func addPackageFile(packages map[string]*graph.PackageNode, dir, importPath, packageName, rel string) {
	if _, ok := packages[dir]; !ok {
		packages[dir] = &graph.PackageNode{
			ID:                   dir,
			Name:                 packageName,
			ImportPathBestEffort: importPath,
			Dir:                  dir,
		}
	}
	packages[dir].Files = append(packages[dir].Files, rel)
}

func graphFileRelative(root, path string) string {
	if filepath.IsAbs(path) {
		if rel, err := filepath.Rel(root, path); err == nil {
			return filepath.Clean(rel)
		}
	}
	return filepath.Clean(path)
}

// reuseFileAnalysis reconstructs the parser-owned records of the reused files,
// by clean path, in one linear pass. Repeated per-file scans would make
// incremental builds quadratic on large repositories.
func reuseFileAnalysis(previous *graph.Graph, reused map[string]bool) *parser.FileResult {
	calls, testEdges := 0, 0
	for index := range previous.Calls {
		if edge := &previous.Calls[index]; !edge.Precise && reused[filepath.Clean(edge.File)] {
			calls++
		}
	}
	for index := range previous.TestEdges {
		if edge := &previous.TestEdges[index]; !edge.Precise && reused[filepath.Clean(edge.File)] {
			testEdges++
		}
	}
	// A little room for the records of the changed files.
	result := &parser.FileResult{Calls: make([]graph.CallEdge, 0, calls+calls/16), TestEdges: make([]graph.TestEdge, 0, testEdges+testEdges/16)}
	for _, symbol := range previous.Symbols {
		if !reused[filepath.Clean(symbol.File)] {
			continue
		}
		symbol.InterfaceMethods = cloneStringMap(symbol.DeclaredInterfaceMethods)
		symbol.DeclaredInterfaceMethods = cloneStringMap(symbol.DeclaredInterfaceMethods)
		result.Symbols = append(result.Symbols, symbol)
	}
	for _, edge := range previous.Imports {
		if reused[filepath.Clean(edge.FromFile)] {
			result.Imports = append(result.Imports, edge)
		}
	}
	for _, edge := range previous.Calls {
		if reused[filepath.Clean(edge.File)] && !edge.Precise {
			edge.CalleeSymbolID = ""
			edge.Synthetic = false
			edge.Resolution = 0
			result.Calls = append(result.Calls, edge)
		}
	}
	for _, edge := range previous.EnvReads {
		if reused[filepath.Clean(edge.File)] && !edge.Precise {
			result.Env = append(result.Env, edge)
		}
	}
	routes := previous.RouteCandidates
	if routes == nil {
		routes = previous.Routes
	}
	for _, edge := range routes {
		if reused[filepath.Clean(edge.File)] {
			if edge.ReturnedHandler != nil {
				edge.ReturnedHandler = nil
				edge.DynamicHandler = true
			}
			result.Routes = append(result.Routes, edge)
		}
	}
	for _, edge := range previous.SQLs {
		if reused[filepath.Clean(edge.File)] {
			result.SQLs = append(result.SQLs, edge)
		}
	}
	for _, edge := range previous.Errors {
		if reused[filepath.Clean(edge.File)] {
			result.Errors = append(result.Errors, edge)
		}
	}
	for _, edge := range previous.Concurrency {
		if reused[filepath.Clean(edge.File)] {
			result.Concurrency = append(result.Concurrency, edge)
		}
	}
	type parserTestEdgeKey struct {
		testFunc string
		target   string
		file     string
		line     int
		column   int
	}
	seenParserTestEdges := make(map[parserTestEdgeKey]struct{}, len(previous.TestEdges))
	for _, edge := range previous.TestEdges {
		if reused[filepath.Clean(edge.File)] && !edge.Precise {
			edge.TargetSymbolID = ""
			edge.Resolution = 0
			key := parserTestEdgeKey{edge.TestFunc, edge.Target, filepath.Clean(edge.File), edge.Line, edge.Column}
			if _, duplicate := seenParserTestEdges[key]; duplicate {
				// Legacy precise graphs did not record typed-only test edge
				// provenance. Collapse their expanded targets back to the one
				// parser call site before precise enrichment is recomputed.
				continue
			}
			seenParserTestEdges[key] = struct{}{}
			result.TestEdges = append(result.TestEdges, edge)
		}
	}
	for _, edge := range previous.Mutations {
		if reused[filepath.Clean(edge.File)] && !edge.Precise {
			result.Mutations = append(result.Mutations, edge)
		}
	}
	for _, edge := range previous.Literals {
		if reused[filepath.Clean(edge.File)] {
			result.Literals = append(result.Literals, edge)
		}
	}
	for _, ref := range previous.TypeRefs {
		if reused[filepath.Clean(ref.File)] {
			result.TypeRefs = append(result.TypeRefs, ref)
		}
	}
	for _, subtest := range previous.Subtests {
		if reused[filepath.Clean(subtest.File)] {
			result.Subtests = append(result.Subtests, subtest)
		}
	}
	for _, call := range previous.MakeCalls {
		if reused[filepath.Clean(call.File)] {
			result.MakeCalls = append(result.MakeCalls, call)
		}
	}
	for _, edge := range previous.HTTPCalls {
		if reused[filepath.Clean(edge.SourceFile)] {
			result.HTTPCalls = append(result.HTTPCalls, edge)
		}
	}
	for file, records := range previous.FlowFunctions.ByFile() {
		if reused[filepath.Clean(file)] {
			result.PackedFlow = append(result.PackedFlow, records...)
		}
	}
	return result
}

func cloneStringMap(source map[string]string) map[string]string {
	if len(source) == 0 {
		return nil
	}
	clone := make(map[string]string, len(source))
	for key, value := range source {
		clone[key] = value
	}
	return clone
}

// enrichGraphPreciselyWithConfig records the outcome in the graph even when
// enrichment fails. Callers may continue using the AST graph, but the durable
// fallback state makes that downgrade visible and preserves the request to
// retry precise analysis after a future source edit.
func enrichGraphPreciselyWithConfig(absRoot string, g *graph.Graph, buildConfig buildctx.Config, configErr error) error {
	return enrichGraphPreciselyWithMemory(absRoot, g, buildConfig, configErr, defaultMemoryPolicy())
}

func enrichGraphPreciselyWithMemory(absRoot string, g *graph.Graph, buildConfig buildctx.Config, configErr error, policy memorylimit.Policy) error {
	return enrichGraphPreciselyWithMemoryContext(context.Background(), absRoot, g, buildConfig, configErr, policy)
}

func enrichGraphPreciselyWithMemoryContext(ctx context.Context, absRoot string, g *graph.Graph, buildConfig buildctx.Config, configErr error, policy memorylimit.Policy) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if g.Build == nil {
		g.Build = &graph.BuildMetadata{}
	}
	var err error
	if configErr != nil {
		err = fmt.Errorf("build context resolution failed: %w", configErr)
	} else {
		if len(g.Files) >= slotMinFiles {
			release, slotErr := acquireBuildSlot(ctx)
			if slotErr != nil {
				return slotErr
			}
			defer release()
		}
		err = precise.EnrichWithOptions(absRoot, g, buildConfig, precise.Options{Context: ctx, LowMemory: policy.Mode == memorylimit.ModeLow})
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		g.Build.Precision = graph.PrecisionFallback
		g.Build.Warnings = append(g.Build.Warnings, "precise enrichment failed: "+err.Error())
		return err
	}
	g.Build.Precision = graph.PrecisionPrecise
	return nil
}

// buildPreciseGraph is the in-memory MCP builder for a graph whose persisted
// policy requested precise analysis. A failed enrichment retains the marked
// fallback graph for diagnostics but returns an error so MCP analysis cannot
// silently serve AST-only results.
func buildPreciseGraph(absRoot string) (*graph.Graph, error) {
	return buildPreciseGraphWithMemory(absRoot, defaultMemoryPolicy())
}

func buildPreciseGraphWithMemory(absRoot string, policy memorylimit.Policy) (*graph.Graph, error) {
	return buildPreciseGraphWithMemoryAndTags(absRoot, policy, nil)
}

func buildPreciseGraphWithMemoryAndTags(absRoot string, policy memorylimit.Policy, tags []string) (*graph.Graph, error) {
	return buildPreciseGraphWithMemoryAndTagsContext(context.Background(), absRoot, policy, tags)
}

func buildPreciseGraphWithMemoryAndTagsContext(ctx context.Context, absRoot string, policy memorylimit.Policy, tags []string, exclusions ...[]string) (*graph.Graph, error) {
	buildConfig, configErr := buildctx.ResolveOrDefaultWithOptions(ctx, absRoot, buildSelectionOptions(tags, exclusions...))
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	previous, _ := loadPreviousGraph(absRoot)
	g, err := buildGraphWithConfigContext(ctx, absRoot, buildConfig, configErr, previous)
	if err != nil {
		return nil, err
	}
	if err := enrichGraphPreciselyWithMemoryContext(ctx, absRoot, g, buildConfig, configErr, policy); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		fmt.Fprintf(os.Stderr, "warning: precise MCP refresh fell back to AST analysis: %v\n", err)
		return g, fmt.Errorf("precise MCP refresh failed; graph is precise_fallback: %w", err)
	}
	sortGraph(g)
	return g, nil
}

func resolveBuildConfig(absRoot string) (buildctx.Config, error) {
	return resolveBuildConfigWithTags(absRoot, nil)
}

func resolveBuildConfigWithTags(absRoot string, tags []string, exclusions ...[]string) (buildctx.Config, error) {
	return buildctx.ResolveOrDefaultWithOptions(context.Background(), absRoot, buildSelectionOptions(tags, exclusions...))
}

func precisionFallbackError(g *graph.Graph) error {
	if g == nil || g.Build.EffectivePrecision() != graph.PrecisionFallback {
		return nil
	}
	reason := "type-checked enrichment did not complete"
	for i := len(g.Build.Warnings) - 1; i >= 0; i-- {
		const prefix = "precise enrichment failed: "
		if strings.HasPrefix(g.Build.Warnings[i], prefix) {
			reason = strings.TrimPrefix(g.Build.Warnings[i], prefix)
			break
		}
	}
	return fmt.Errorf("precise analysis unavailable (graph is precise_fallback): %s", reason)
}

func filterPotentialCalls(g *graph.Graph) {
	callables := make(map[string]bool)
	for _, symbol := range g.Symbols {
		if symbol.Kind == graph.KindFunction || symbol.Kind == graph.KindMethod {
			callables[symbol.Name] = true
		}
	}

	filtered := g.Calls[:0]
	for _, call := range g.Calls {
		if call.Potential && !callables[potentialCallName(call.CalleeRaw)] {
			continue
		}
		call.FunctionValue = call.FunctionValue || call.Potential
		call.Potential = false
		filtered = append(filtered, call)
	}
	g.Calls = filtered
}

func potentialCallName(raw string) string {
	if idx := strings.LastIndex(raw, "."); idx >= 0 {
		raw = raw[idx+1:]
	}
	if idx := strings.Index(raw, "["); idx >= 0 {
		raw = raw[:idx]
	}
	return raw
}

// printResults prints []Result in text or JSON mode.
// cmd is the command name; query is the search term (may be empty).
// emptyMsg is printed when results are empty in text mode.
// Returns the exit code (always 0 for empty results).
func printResults(cmd, query string, results []search.Result, emptyMsg string) int {
	if filesOnlyMode {
		seenFiles := make(map[string]bool)
		for _, r := range results {
			if r.File != "" && !seenFiles[r.File] {
				fmt.Println(r.File)
				seenFiles[r.File] = true
			}
		}
		return 0
	}
	// Legacy list commands share the same bounded row contract with MCP.
	// Specialized commands (for example tests) retain their native schema.
	var page *search.ResultPage
	if search.SupportsListPagination(cmd) {
		value, err := listPage(cmd, results)
		if err != nil {
			return failCommand(cmd, err.Error())
		}
		page = &value
		results = results[value.Offset : value.Offset+value.Returned]
	}
	if len(results) == 0 {
		printRevisionGraphNote()
	}
	if jsonMode {
		envelope := okEnvelope(cmd, query, results, len(results))
		if page != nil {
			envelope.Total = &page.Total
			envelope.Returned = &page.Returned
			envelope.Truncated = &page.Truncated
			envelope.NextCursor = &page.NextCursor
			envelope.Limit = page.Limit
			envelope.Offset = &page.Offset
		}
		return PrintJSON(envelope)
	}
	if len(results) == 0 {
		fmt.Println(emptyMsg)
		outputGraph.RLock()
		loaded := outputGraph.graph
		outputGraph.RUnlock()
		if hint := search.FileSelectorHint(loaded, query); hint != "" {
			fmt.Println("hint: " + hint)
		} else if cmd == "query" && !strings.Contains(query, ".go:") {
			fmt.Println("hint: query matches declarations; for text inside string literals (messages, keys, SQL) run gograph strings " + query)
		}
		for _, hint := range outsideGraphHints(loaded, query) {
			fmt.Println("hint: " + hint)
		}
		if cmd == "tests" || cmd == "envs" || cmd == "usages" {
			if state := currentOutputGraphState(); state != nil {
				if warning := search.EmptyAnswerWarning(cmd, string(state.Precision), 0); warning != "" {
					fmt.Println(warning)
				}
			}
		}
		return 0
	}
	for _, r := range results {
		fmt.Println(r.String())
	}
	if page != nil && page.Truncated {
		fmt.Printf("\nReturned %d of %d results. Continue with the same filters and --cursor %s\n", page.Returned, page.Total, page.NextCursor)
	}
	return 0
}

// termsAndPath splits search arguments into terms and an optional repository
// path. The path is given with --path DIR, or as a trailing argument after at
// least one term when it names an existing directory and is spelled as a path
// (".", "..", or containing a path separator), as in `query org-link .`.
// termsAndScope parses the shared query/strings arguments. With
// allowScopeOnly, an explicit --path or --package may stand in for the
// search term (query then lists every declaration in that scope).
func termsAndScope(command string, args []string, allowScopeOnly bool) (terms []string, path, pkg string, noTests bool, err error) {
	path = "."
	explicit := false
	termsOnly := false
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch {
		case termsOnly:
			// After "--" every argument is a term, so a term may start
			// with "-" (gograph strings -- --log-file).
			terms = append(terms, arg)
		case arg == "--":
			termsOnly = true
		case arg == "--no-tests":
			noTests = true
		case arg == "--path":
			if index+1 >= len(args) || args[index+1] == "" {
				return nil, "", "", false, fmt.Errorf("--path requires a directory or file")
			}
			index++
			path, explicit = args[index], true
		case strings.HasPrefix(arg, "--path="):
			path, explicit = strings.TrimPrefix(arg, "--path="), true
			if path == "" {
				return nil, "", "", false, fmt.Errorf("--path requires a directory or file")
			}
		case arg == "--package":
			if index+1 >= len(args) || strings.HasPrefix(args[index+1], "-") {
				return nil, "", "", false, fmt.Errorf("--package requires a package name, directory or import path")
			}
			index++
			pkg = args[index]
		case arg == "--pkg" || strings.HasPrefix(arg, "--pkg="):
			return nil, "", "", false, fmt.Errorf("unknown flag: %s (use --package)", arg)
		case strings.HasPrefix(arg, "-"):
			return nil, "", "", false, fmt.Errorf("unknown flag: %s", arg)
		default:
			terms = append(terms, arg)
		}
	}
	if !explicit && len(terms) > 1 {
		last := terms[len(terms)-1]
		if last == "." || last == ".." || strings.ContainsRune(last, filepath.Separator) || strings.Contains(last, "/") {
			if info, statErr := os.Stat(last); statErr == nil && info.IsDir() {
				path, terms = last, terms[:len(terms)-1]
			}
		}
	}
	if len(terms) == 0 && (!allowScopeOnly || !explicit && pkg == "") {
		return nil, "", "", false, fmt.Errorf("usage: gograph %s [--path DIR|FILE] [--package P] [--no-tests] [--] <term...>", command)
	}
	if explicit {
		info, statErr := os.Stat(path)
		switch {
		case statErr != nil && queryRev != "":
			// The path may exist only at the revision; requirePathAtRevision
			// checks it against that revision's graph once it is loaded.
		case statErr != nil || (!info.IsDir() && !info.Mode().IsRegular()):
			return nil, "", "", false, fmt.Errorf("--path %q is not a directory or file", path)
		}
	}
	return terms, path, pkg, noTests, nil
}

// packageScoped narrows results to --package when one was given; the note
// says when a package name matched several directories.
func packageScoped(command string, g *graph.Graph, pkg string, results []search.Result) ([]search.Result, error) {
	if pkg == "" {
		return results, nil
	}
	scope, err := search.ResolvePackageScope(g, pkg)
	if err != nil {
		return nil, err
	}
	kept, note := scope.FilterWithNote(results)
	if note != "" {
		fmt.Fprintf(os.Stderr, "%s: %s\n", command, note)
	}
	return kept, nil
}

// pathScope resolves a query/strings --path. The graph comes from the project
// that contains path; a path below that project's root also limits results to
// that file or directory subtree, returned as a slash-separated
// repository-relative scope ("" for the whole project).
func pathScope(path string) (root, scope string) {
	if path == "." {
		return ".", ""
	}
	root = projectRoot(path)
	if _, err := os.Stat(path); err != nil {
		// A --rev path absent from the working tree is scoped from the
		// current project root.
		root = projectRoot(".")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return root, ""
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return root, ""
	}
	return root, filepath.ToSlash(rel)
}

// requirePathAtRevision refuses a --path that exists neither in the working
// tree nor among the Go files of the --rev graph, so a mistyped path is not
// answered with an empty result.
func requirePathAtRevision(g *graph.Graph, path, scope string) error {
	if queryRev == "" || path == "." {
		return nil
	}
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if scope != "" {
		for _, file := range g.Files {
			name := filepath.ToSlash(file.Path)
			if name == scope || strings.HasPrefix(name, scope+"/") {
				return nil
			}
		}
	}
	return fmt.Errorf("--path %q is not in the working tree and names no Go file or directory of the --rev %s graph", path, queryRev)
}

// resultsUnder keeps results whose file is scope or lies below it.
func resultsUnder(results []search.Result, scope string) []search.Result {
	if scope == "" {
		return results
	}
	kept := results[:0:0]
	for _, result := range results {
		file := filepath.ToSlash(result.File)
		if file == scope || strings.HasPrefix(file, scope+"/") {
			kept = append(kept, result)
		}
	}
	return kept
}

func loadGraphAt(path string, omit ...string) (*graph.Graph, error) {
	if path == "." {
		return loadGraphWithout(".", omit...)
	}
	return loadGraphWithout(projectRoot(path), omit...)
}

func runQuery(args []string) int {
	terms, path, pkg, noTests, err := termsAndScope("query", args, true)
	if err != nil {
		return failCommand("query", err.Error())
	}
	root, scope := pathScope(path)
	g, err := loadGraphAt(root, sectionFlowFunctions, sectionFieldUses, sectionTestEdges)
	if err != nil {
		return failCommand("query", err.Error())
	}
	if err := requirePathAtRevision(g, path, scope); err != nil {
		return failCommand("query", err.Error())
	}
	var results []search.Result
	if len(terms) == 0 {
		// No term: list every declaration in the --path / --package scope.
		results = search.Declarations(g, func(string) bool { return true })
	} else {
		results = search.Query(g, terms)
	}
	results = resultsUnder(results, scope)
	if results, err = packageScoped("query", g, pkg, results); err != nil {
		return failCommand("query", err.Error())
	}
	if noTests {
		results = search.WithoutTestResults(results)
	}
	return printResults("query", strings.Join(terms, " "), results, "no results")
}

func runStrings(args []string) int {
	terms, path, pkg, noTests, err := termsAndScope("strings", args, false)
	if err != nil {
		return failCommand("strings", err.Error())
	}
	root, scope := pathScope(path)
	g, err := loadGraphAt(root, sectionFlowFunctions, sectionFieldUses, sectionTestEdges, sectionVariableUses, sectionCalls)
	if err != nil {
		return failCommand("strings", err.Error())
	}
	if err := requirePathAtRevision(g, path, scope); err != nil {
		return failCommand("strings", err.Error())
	}
	// A stale graph does not list Go files added since the build; search
	// them too so a new literal is not silently missed. The stale warning
	// printed after the command still asks for a rebuild.
	var added []string
	if stale := loadedGraphStale(g); stale.IsStale {
		added = stale.ChangedFiles
	}
	results, diagnostic, err := search.StringLiteralsIn(g, terms, !noTests, added)
	if err != nil {
		return failCommand("strings", err.Error())
	}
	results = resultsUnder(results, scope)
	if results, err = packageScoped("strings", g, pkg, results); err != nil {
		return failCommand("strings", err.Error())
	}
	if diagnostic != "" {
		fmt.Fprintln(os.Stderr, "WARNING: "+diagnostic)
	}
	return printResults("strings", strings.Join(terms, " "), results, "No string literals matched.")
}

func runFocus(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("focus", "usage: gograph focus <package>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("focus", err.Error())
	}
	results := search.Focus(g, args[0])
	return printResults("focus", args[0], results, fmt.Sprintf("no focus data found for package %q", args[0]))
}

func runNode(args []string) int {
	if len(args) == 0 {
		return failCommand("node", "usage: gograph node <name>...")
	}
	g, err := loadGraphWithout(".", sectionFlowFunctions, sectionFieldUses, sectionTestEdges, sectionVariableUses, sectionCalls)
	if err != nil {
		return failCommand("node", err.Error())
	}
	// Each argument is its own selector; names never contain spaces.
	var results []search.Result
	var missing []string
	for _, name := range args {
		found := search.Node(g, name)
		if len(found) == 0 {
			missing = append(missing, name)
		}
		results = append(results, found...)
	}
	if len(missing) > 0 && len(missing) < len(args) {
		fmt.Fprintf(os.Stderr, "node: no results for %s\n", strings.Join(missing, ", "))
	}
	return printResults("node", strings.Join(args, " "), results, "no results")
}

func runCallers(args []string) int {
	if len(args) == 0 {
		return failCommand("callers", "usage: gograph callers <function-or-method-name> [--no-tests] [--depth N] [--exact]")
	}
	includeTests := true
	depth := 1
	exactMatch := false
	var termParts []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--no-tests":
			includeTests = false
		case "--exact":
			exactMatch = true
		case "--depth", "--max-depth":
			value, err := parseIntegerFlag(args, &i)
			if err != nil {
				return failCommand("callers", err.Error())
			}
			depth = value
			if depth < 1 {
				depth = 1
			} else if depth > 10 {
				depth = 10
			}
		default:
			if strings.HasPrefix(args[i], "-") {
				return failCommandf("callers", "unknown flag: %s", args[i])
			}
			termParts = append(termParts, args[i])
		}
	}
	if !hasSingleTarget(termParts) {
		return failCommand("callers", "usage: gograph callers <function-or-method-name> [--no-tests] [--depth N] [--exact]")
	}
	term := strings.Join(termParts, " ")
	g, err := loadGraphWithout(".", sectionFlowFunctions, sectionFieldUses, sectionTestEdges, sectionVariableUses)
	if err != nil {
		return failCommand("callers", err.Error())
	}
	noteMergedTargets("callers", g, term)
	if mermaidMode {
		fmt.Println(search.CallersToMermaid(g, term, depth, includeTests, exactMatch))
		return 0
	}
	var results []search.Result
	if depth > 1 {
		results = search.CallersDepth(g, term, depth, includeTests, exactMatch)
	} else {
		results = search.Callers(g, term, includeTests, exactMatch)
	}
	return printResults("callers", term, results, emptyCallGraphMessage(g, term, "no callers found"))
}

func runCallees(args []string) int {
	if len(args) == 0 {
		return failCommand("callees", "usage: gograph callees <function-or-method-name> [--no-tests] [--depth N]")
	}
	includeTests := true
	depth := 1
	var termParts []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--no-tests":
			includeTests = false
		case "--depth", "--max-depth":
			value, err := parseIntegerFlag(args, &i)
			if err != nil {
				return failCommand("callees", err.Error())
			}
			depth = value
			if depth < 1 {
				depth = 1
			} else if depth > 10 {
				depth = 10
			}
		default:
			if strings.HasPrefix(args[i], "-") {
				return failCommandf("callees", "unknown flag: %s", args[i])
			}
			termParts = append(termParts, args[i])
		}
	}
	if !hasSingleTarget(termParts) {
		return failCommand("callees", "usage: gograph callees <function-or-method-name> [--no-tests] [--depth N]")
	}
	term := strings.Join(termParts, " ")
	g, err := loadGraphWithout(".", sectionFlowFunctions, sectionFieldUses, sectionTestEdges, sectionVariableUses)
	if err != nil {
		return failCommand("callees", err.Error())
	}
	noteMergedTargets("callees", g, term)
	if mermaidMode {
		fmt.Println(search.CalleesToMermaid(g, term, depth, includeTests))
		return 0
	}
	var results []search.Result
	if depth > 1 {
		results = search.CalleesDepth(g, term, depth, includeTests)
	} else {
		results = search.Callees(g, term, includeTests, false)
	}
	return printResults("callees", term, results, emptyCallGraphMessage(g, term, "no callees found"))
}

func runImplementers(args []string) int {
	return runImplementersCommand("implementers", args)
}

func runImplementersCommand(command string, args []string) int {
	testOnly := false
	var termParts []string
	for _, a := range args {
		if a == "--test-only" {
			testOnly = true
		} else if strings.HasPrefix(a, "-") {
			return failCommandf(command, "unknown flag: %s", a)
		} else {
			termParts = append(termParts, a)
		}
	}
	if !hasSingleTarget(termParts) {
		return failCommand(command, "Usage: gograph implementers <interface> [--test-only]")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommandf(command, "failed to load graph: %v", err)
	}
	iface := termParts[0]
	if testOnly {
		results := search.Mocks(g, iface)
		return printResults(command, iface, results, fmt.Sprintf("No test/mock structs found implementing '%s'.", iface))
	}
	results := search.Implementers(g, iface)
	return printResults(command, iface, results, fmt.Sprintf("No structs found implementing '%s'.", iface))
}

func runEnvs(args []string) int {
	if !hasOptionalTarget(args) {
		return failCommand("envs", "usage: gograph envs [term]")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommandf("envs", "failed to load graph: %v", err)
	}
	term := ""
	if len(args) > 0 {
		term = args[0]
	}
	results := search.Envs(g, term)
	return printResults("envs", term, results, "No environment variable reads found.")
}

func runInterfaces(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("interfaces", "Usage: gograph interfaces <struct>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommandf("interfaces", "failed to load graph: %v", err)
	}
	results := search.Interfaces(g, args[0])
	return printResults("interfaces", args[0], results, fmt.Sprintf("No interfaces found satisfied by '%s'.", args[0]))
}

func runConcurrency(args []string) int {
	const usage = "usage: gograph concurrency [term] [--no-tests] | gograph concurrency --locks <function>"
	if len(args) > 0 && (args[0] == "--locks" || strings.HasPrefix(args[0], "--locks=")) {
		function := strings.TrimPrefix(args[0], "--locks=")
		rest := args[1:]
		if args[0] == "--locks" {
			if len(rest) == 0 {
				return failCommand("concurrency", usage)
			}
			function, rest = rest[0], rest[1:]
		}
		if len(rest) > 0 || strings.TrimSpace(function) == "" {
			return failCommand("concurrency", usage)
		}
		g, err := loadQueryGraph()
		if err != nil {
			return failCommandf("concurrency", "failed to load graph: %v", err)
		}
		report, err := search.LockScopes(g, graphRoot(g), function)
		if err != nil {
			return failCommandf("concurrency", "concurrency: %v", err)
		}
		if jsonMode {
			return PrintJSON(okEnvelope("concurrency", function, report, len(report.Locks)))
		}
		fmt.Print(search.FormatLockScopes(report))
		return 0
	}
	noTests := false
	var targets []string
	for _, arg := range args {
		switch {
		case arg == "--no-tests":
			noTests = true
		case strings.HasPrefix(arg, "-"):
			return failCommandf("concurrency", "unknown flag: %s (%s)", arg, usage)
		default:
			targets = append(targets, arg)
		}
	}
	if !hasOptionalTarget(targets) {
		return failCommand("concurrency", usage)
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommandf("concurrency", "failed to load graph: %v", err)
	}
	term := ""
	if len(targets) > 0 {
		term = targets[0]
	}
	results := search.Concurrency(g, term)
	if noTests {
		results = search.WithoutTestResults(results)
	}
	return printResults("concurrency", term, results, "No concurrency primitives found.")
}

const testsUsage = "usage: gograph tests [symbol] [--transitive [--package name] [--exact-only]]\n" +
	"       gograph tests <symbol...> --format run|go-test [--package name] [--exact-only]\n" +
	"       gograph tests <TestName>/<subtest> --format run|go-test   (one literal t.Run subtest)\n" +
	"       gograph tests --uncommitted|--since <ref> [--format run|go-test] [--exact-only] [--path F]\n" +
	"       add --skip-passed [--go-flags '<flags>'] [--input <path>] [--trust-env] to leave out tests that passed on identical inputs\n" +
	"       add --run [--max-time <duration>] [--stop-on-fail] to run the selection with go test and record each package as it finishes\n" +
	"       gograph tests --record <go-test-json-file|-> [--go-flags '<flags>'] [--input <path>] [--trust-env]"

func runTests(args []string) int {
	transitive := false
	exactOnly := false
	uncommitted := false
	sinceRef := ""
	format := ""
	packageName := ""
	changePath := ""
	pageOptions := search.TestsPageOptions{}
	pageFlags := false
	var targets []string
	memory := testMemoryRequest{}
	testMemory = nil
	for index := 0; index < len(args); index++ {
		if consumed, err := memory.parse(args, &index); consumed || err != nil {
			if err != nil {
				return failCommand("tests", err.Error())
			}
			continue
		}
		switch argument := args[index]; argument {
		case "--max-depth", "--limit":
			value, err := parseIntegerFlag(args, &index)
			if err != nil {
				return failCommand("tests", err.Error())
			}
			if value < 0 {
				return failCommandf("tests", "%s must not be negative", argument)
			}
			if argument == "--max-depth" {
				pageOptions.MaxDepth = value
			} else {
				pageOptions.Limit = value
				if value == 0 {
					pageOptions.Limit = -1 // --limit 0 returns every test
				}
				pageFlags = true
			}
		case "--cursor":
			if index+1 >= len(args) || args[index+1] == "" || strings.HasPrefix(args[index+1], "-") {
				return failCommand("tests", "--cursor requires the opaque next_cursor from a previous tests result")
			}
			pageOptions.Cursor = args[index+1]
			pageFlags = true
			index++
		case "--transitive":
			transitive = true
		case "--exact-only":
			exactOnly = true
		case "--uncommitted":
			uncommitted = true
		case "--since":
			if index+1 >= len(args) || strings.HasPrefix(args[index+1], "-") {
				return failCommand("tests", "--since requires a git ref")
			}
			sinceRef = args[index+1]
			index++
		case "--format":
			if index+1 >= len(args) || (args[index+1] != "run" && args[index+1] != "go-test") {
				return failCommand("tests", "--format requires run or go-test")
			}
			format = args[index+1]
			index++
		case "--path":
			if index+1 >= len(args) || strings.HasPrefix(args[index+1], "-") {
				return failCommand("tests", "--path requires a file or directory")
			}
			changePath = args[index+1]
			index++
		case "--package":
			if index+1 >= len(args) || strings.HasPrefix(args[index+1], "-") {
				return failCommand("tests", "--package requires a Go package name or import path")
			}
			packageName = args[index+1]
			index++
		default:
			if strings.HasPrefix(argument, "-") {
				return failCommandf("tests", "unknown flag: %s", argument)
			}
			targets = append(targets, argument)
		}
	}
	changeMode := uncommitted || sinceRef != ""
	if err := validateGoFlags(memory.goFlags); err != nil {
		return failCommand("tests", err.Error())
	}
	if memory.record != "" {
		if changeMode || transitive || format != "" || len(targets) > 0 || packageName != "" || memory.skipPassed || memory.run {
			return failCommand("tests", "--record takes only --go-flags, --input and --trust-env: gograph tests --record <go-test-json-file|->")
		}
		g, err := loadQueryGraph()
		if err != nil {
			return failCommandf("tests", "failed to load graph: %v", err)
		}
		return runTestRecord(g, memory)
	}
	if (memory.maxTime > 0 || memory.stopOnFail) && !memory.run {
		return failCommand("tests", "--max-time and --stop-on-fail stop a --run execution: add --run")
	}
	if memory.run {
		if transitive || jsonMode || filesOnlyMode || mermaidMode {
			return failCommand("tests", "--run executes a selection: use it with a symbol, --uncommitted or --since, without --transitive, --json or --files-only")
		}
		if format == "" {
			format = "go-test"
		}
	}
	if memory.skipPassed || memory.run {
		if format == "" || filesOnlyMode {
			return failCommand("tests", "--skip-passed filters a selection: add --format go-test (or run), or --json")
		}
		testMemory = &memory
	} else if memory.goFlags != "" || len(memory.inputs) > 0 || memory.trustEnv {
		return failCommand("tests", "--go-flags, --input and --trust-env key test memory: use them with --skip-passed, --run or --record")
	}
	switch {
	case changePath != "" && !changeMode:
		return failCommand("tests", "--path keeps the changes in one file or directory: use it with --uncommitted or --since <ref>")
	case uncommitted && sinceRef != "":
		return failCommand("tests", "use either --uncommitted or --since <ref>, not both")
	case changeMode && len(targets) > 0:
		return failCommand("tests", "--uncommitted and --since select symbols from the diff; do not pass a symbol (--package narrows the selected test packages)\n"+testsUsage)
	case len(targets) > 1 && (format == "" || transitive):
		return failCommand("tests", "several symbols select tests to run: add --format go-test (or run)\n"+testsUsage)
	case format != "" && !changeMode && len(targets) == 0:
		return failCommand("tests", "--format requires a symbol, --uncommitted, or --since <ref>\n"+testsUsage)
	case transitive && !changeMode && len(targets) != 1:
		return failCommand("tests", testsUsage)
	case !transitive && !changeMode && format == "" && (exactOnly || packageName != "" || pageOptions.MaxDepth > 0):
		return failCommand("tests", "--package, --exact-only and --max-depth require --transitive, --format, --uncommitted, or --since")
	case pageFlags && (!transitive || format != "" || changeMode):
		return failCommand("tests", "--limit and --cursor page --transitive results")
	}
	g, err := loadGraphWithout(".", sectionFlowFunctions)
	if err != nil {
		return failCommandf("tests", "failed to load graph: %v", err)
	}
	if testMemory != nil {
		testMemory.graph = g
	}
	if changeMode {
		return runTestSelectionForChanges(g, uncommitted, sinceRef, packageName, changePath, format, exactOnly, pageOptions.MaxDepth)
	}
	if len(targets) > 1 {
		selection, err := search.NewSnapshot(g).SelectTestsForTerms(targets, packageName, exactOnly, pageOptions.MaxDepth)
		if err != nil {
			return failCommand("tests", err.Error())
		}
		return printTestSelection(selection, format)
	}
	term := ""
	if len(targets) > 0 {
		term = targets[0]
	}
	if format != "" {
		return runTestSelectionForSymbol(g, term, packageName, format, exactOnly, pageOptions.MaxDepth)
	}
	if transitive {
		report := search.TransitiveTestsInPackage(g, term, packageName, exactOnly)
		if !filesOnlyMode {
			command := "gograph tests " + shellQuoteArg(term) + " --transitive"
			if packageName != "" {
				command += " --package " + shellQuoteArg(packageName)
			}
			if exactOnly {
				command += " --exact-only"
			}
			if pageOptions.MaxDepth > 0 {
				command += fmt.Sprintf(" --max-depth %d", pageOptions.MaxDepth)
			}
			if pageOptions.Limit > 0 {
				command += fmt.Sprintf(" --limit %d", pageOptions.Limit)
			}
			pageOptions.Command = command
			paged, err := search.NewSnapshot(g).TransitiveTestsPage(term, packageName, exactOnly, pageOptions)
			if err != nil {
				return failCommand("tests", err.Error())
			}
			report = paged
		}
		if filesOnlyMode {
			if report.Status == "not_found" || report.Status == "ambiguous" {
				return failCommandf("tests", "product selector %q: %s", term, report.Status)
			}
			seen := make(map[string]bool)
			var files []string
			for _, test := range report.Tests {
				if !seen[test.File] {
					seen[test.File] = true
					files = append(files, test.File)
				}
			}
			sort.Strings(files)
			for _, file := range files {
				fmt.Println(file)
			}
			return 0
		}
		if jsonMode {
			return PrintJSON(okEnvelope("tests", term, report, len(report.Tests)))
		}
		switch report.Status {
		case "not_found":
			// Name what the selector is when it is not a function or method,
			// instead of reporting it as missing.
			switch {
			case len(search.ResolveTestEntries(g, term)) > 0:
				fmt.Printf("%s is a test function, not a product symbol: gograph tests %s --format go-test prints its run command; gograph coverage %s lists what it exercises.\n", term, term, term)
			case len(search.ResolveTestHelpers(g, term, packageName)) > 0:
				fmt.Printf("%s is a test helper, not a product symbol: gograph tests %s --format go-test selects the tests that call it; gograph callers %s lists them.\n", term, term, term)
			case len(search.ResolveDeclarations(g, term, packageName)) > 0:
				printDeclarationTestsHint(g, term, packageName)
			default:
				fmt.Printf("Product symbol %q was not found. Use gograph identity <name> to resolve its stable ID.\n", term)
			}
			return 0
		case "ambiguous":
			fmt.Printf("Product symbol %q is ambiguous; retry with a stable ID and, when IDs collide, --package:\n", term)
			for _, match := range report.MatchedSymbols {
				fmt.Printf("  %s  [%s package=%s] %s:%d  selector %s\n", match.StableID, match.Kind, match.Package, match.File, match.Line, match.Selector)
			}
			return 0
		}
		if len(report.Tests) == 0 && report.Summary.Total == 0 && report.Summary.BeyondDepth == 0 {
			fmt.Printf("No test function statically reaches %q.\n", term)
			return 0
		}
		summary := report.Summary
		fmt.Printf("Tests statically reaching %s: %d (exact %d, possible %d)\n", report.MatchedSymbols[0].StableID, summary.Total, summary.Exact, summary.Possible)
		for _, depth := range summary.ByDepth {
			fmt.Printf("  depth %d: %d exact, %d possible\n", depth.Depth, depth.Exact, depth.Possible)
		}
		if summary.BeyondDepth > 0 {
			fmt.Printf("  beyond --max-depth %d: %d (not listed)\n", report.MaxDepth, summary.BeyondDepth)
		}
		if len(report.Tests) == 0 {
			if summary.Total == 0 {
				fmt.Printf("No test function within --max-depth %d reaches %q.\n", report.MaxDepth, term)
			}
			return 0
		}
		fmt.Printf("\nShowing %d-%d of %d, nearest first:\n", *report.Offset+1, *report.Offset+*report.Returned, *report.Total)
		for _, test := range report.Tests {
			fmt.Printf("  [%s d%d] %s  (%s:%d)\n", test.Resolution, test.Depth, test.StableID, test.File, test.Line)
			fmt.Printf("    path: %s\n", strings.Join(test.Path, " -> "))
		}
		if summary.NextCommand != "" {
			fmt.Printf("\nnext: %s\n", summary.NextCommand)
		}
		return 0
	}
	results := search.Tests(g, term)
	emptyMsg := "No test edges found."
	if term != "" {
		emptyMsg = fmt.Sprintf("No test functions found exercising '%s'.", term)
	}
	code := printResults("tests", term, results, emptyMsg)
	if len(results) == 0 && term != "" && !jsonMode && !filesOnlyMode {
		printDeclarationTestsHint(g, term, "")
		// Direct lookup lists only tests that call the symbol themselves;
		// say how many reach it through other functions.
		if report := search.NewSnapshot(g).TransitiveTests(term, "", false); report.Status != "not_found" && len(report.Tests) > 0 {
			fmt.Printf("hint: no test calls %s directly; %d test(s) reach it through other functions: gograph tests %s --transitive (or --format go-test)\n", term, len(report.Tests), shellQuoteArg(term))
		}
	}
	return code
}

// printDeclarationTestsHint points a call-based tests answer for a type,
// variable or constant at the selection that follows its uses.
// unselectedLabel names an unselected root, with its change kind (new,
// modified, deleted) when it has one; a symbol selection has none.
func unselectedLabel(unselected search.UnselectedRoot) string {
	label := firstNonEmpty(unselected.StableID, unselected.Name)
	if unselected.Change != "" {
		label += " (" + unselected.Change + ")"
	}
	return label
}

func printDeclarationTestsHint(g *graph.Graph, term, packageName string) {
	declarations := search.ResolveDeclarations(g, term, packageName)
	if len(declarations) == 0 {
		return
	}
	// AST graphs record no variable or constant uses, so "no uses" is only
	// known for those on a precise graph; the hint below covers AST graphs.
	symbol := declarations[0]
	usesRecorded := (g.Build != nil && g.Build.PreciseRequested()) || (symbol.Kind != graph.KindVar && symbol.Kind != graph.KindConst)
	if len(declarations) == 1 && usesRecorded && search.NewSnapshot(g).DeclarationUseCount(symbol) == 0 {
		fmt.Printf("%s is a %s with no recorded uses yet, so no test reaches it.\n", term, symbol.Kind)
		return
	}
	fmt.Printf("%s is a %s: direct and --transitive answers follow calls; gograph tests %s --format go-test selects the tests of the functions that use it.\n", term, declarations[0].Kind, shellQuoteArg(term))
}

func runTestSelectionForSymbol(g *graph.Graph, term, packageName, format string, exactOnly bool, maxDepth int) int {
	// TestName/sub/path selects one literal subtest.
	if test, subtest, ok, err := search.ResolveSubtest(g, term); ok {
		if err != nil {
			return failCommand("tests", err.Error())
		}
		importPath := strings.SplitN(test.ID, "::", 2)[0]
		command := fmt.Sprintf("go test %s -run '%s'", importPath, search.SubtestRunPattern(subtest.TestName, subtest.Path))
		if format == "run" {
			fmt.Printf("Subtest %s/%s (%s:%d) of %s:\n  %s\n", subtest.TestName, subtest.Path, subtest.File, subtest.Line, test.ID, command)
			return 0
		}
		fmt.Println(command)
		return 0
	}
	selection, err := search.NewSnapshot(g).SelectTestsForTerms([]string{term}, packageName, exactOnly, maxDepth)
	if err != nil {
		return failCommand("tests", err.Error())
	}
	return printTestSelection(selection, format)
}

func runTestSelectionForChanges(g *graph.Graph, uncommitted bool, sinceRef, packageName, changePath, format string, exactOnly bool, maxDepth int) int {
	ref, selector := sinceRef, "--since "+sinceRef
	if uncommitted {
		ref, selector = "HEAD", "--uncommitted"
	}
	compared := startPhase("comparison with "+ref, "")
	changes, err := search.ChangesByGitRef(g, graphRoot(g), ref)
	compared()
	if err != nil {
		return failCommand("tests", err.Error())
	}
	if changes.Evaluation != "complete" {
		return failCommand("tests", "cannot select tests from incomplete changes: "+strings.Join(changes.Diagnostics, "; "))
	}
	inputs := search.SelectionInputsFromChanges(changes)
	if changePath != "" {
		_, scope := pathScope(changePath)
		if scope == "" {
			return failCommandf("tests", "--path %q is not a file or directory inside the repository", changePath)
		}
		kept := search.SelectionInputsUnder(inputs, scope)
		if len(kept) == 0 {
			return failCommandf("tests", "no changed declaration is in %s; changed files: %s", scope, strings.Join(changes.ChangedFiles, ", "))
		}
		inputs = kept
		selector += " --path " + scope
	}
	var base *graph.Graph
	for _, input := range inputs {
		if input.Change == string(search.ChangeDeleted) && !strings.HasSuffix(input.File, "_test.go") {
			// The current graph no longer holds a deleted declaration; read
			// its former callers from the compared revision's graph.
			base, err = loadRevisionGraph(graphRoot(g), ref, g)
			if err != nil {
				fmt.Fprintf(os.Stderr, "gograph tests: the graph of %s is unavailable (%v); tests of deleted declarations are not selected\n", ref, err)
				base = nil
			}
			break
		}
	}
	selection := search.NewSnapshot(g).SelectTestsWithBase(selector, inputs, exactOnly, maxDepth, base)
	if packageName != "" {
		if err := selection.NarrowToPackage(g, packageName); err != nil {
			return failCommand("tests", "--"+err.Error())
		}
	}
	return printTestSelection(selection, format)
}

// printTestSelection prints a runnable selection. "go-test" prints only
// commands so the output can be executed line by line.
func printTestSelection(selection search.TestSelection, format string) int {
	if testMemory != nil {
		if testMemory.skipPassed {
			if code := skipPassedTests(&selection, testMemory); code != 0 {
				return code
			}
		}
		if testMemory.run {
			printUnfollowedNotes(selection)
			return runSelectedTests(selection, testMemory)
		}
	}
	if filesOnlyMode {
		printUnfollowedNotes(selection)
		seen := make(map[string]bool)
		var files []string
		for _, pkg := range selection.Packages {
			for _, test := range pkg.Tests {
				if !seen[test.File] {
					seen[test.File] = true
					files = append(files, test.File)
				}
			}
		}
		sort.Strings(files)
		for _, file := range files {
			fmt.Println(file)
		}
		return 0
	}
	if jsonMode {
		return PrintJSON(okEnvelope("tests", selection.Selector, selection, selection.TestCount))
	}
	if format == "go-test" {
		for _, pkg := range selection.Packages {
			for _, command := range pkg.Commands {
				fmt.Println(command)
			}
		}
		printDistantSelectionHint(selection)
		printPossibleSelectionHint(selection)
		for _, unselected := range selection.Unselected {
			fmt.Fprintf(os.Stderr, "unselected: %s: %s\n", unselectedLabel(unselected), unselected.Reason)
		}
		printUnfollowedNotes(selection)
		if len(selection.Packages) == 0 && len(selection.Unselected) == 0 && len(selection.PreviouslyPassed) == 0 {
			if selection.MaxDepth > 0 {
				fmt.Fprintf(os.Stderr, "gograph tests: no test reaches %s within --max-depth %d; drop --max-depth to search every caller\n", selection.Selector, selection.MaxDepth)
			} else {
				fmt.Fprintf(os.Stderr, "gograph tests: no test reaches %s\n", selection.Selector)
			}
		}
		return 0
	}
	if len(selection.Roots) == 0 && len(selection.Unselected) == 0 {
		fmt.Printf("No changed Go declarations for %s.\n", selection.Selector)
		return 0
	}
	fmt.Printf("Tests for %s: %d tests in %d packages (exact %d, possible %d) from %d symbols.\n",
		selection.Selector, selection.TestCount, len(selection.Packages), selection.ExactCount, selection.PossibleCount, len(selection.Roots))
	fmt.Printf("Status: %s.\n", selectionStatusText(selection))
	for _, pkg := range selection.Packages {
		fmt.Printf("\n%s\n", pkg.ImportPath)
		if pkg.RunAll {
			fmt.Println("  every test in the package is selected (no -run filter)")
		}
		printTestResolutions(pkg)
		for _, pattern := range pkg.RunPatterns {
			fmt.Printf("  -run '%s'\n", pattern)
		}
		if pkg.BenchPattern != "" {
			fmt.Printf("  -bench '%s'\n", pkg.BenchPattern)
		}
	}
	if len(selection.Unselected) > 0 {
		fmt.Printf("\nUnselected (%d):\n", len(selection.Unselected))
		for _, unselected := range selection.Unselected {
			fmt.Printf("  %s: %s\n", unselectedLabel(unselected), unselected.Reason)
		}
	}
	if len(selection.Unfollowed) > 0 {
		fmt.Printf("\nNot followed (%d), so tests may be missing:\n", len(selection.Unfollowed))
		for _, line := range unfollowedLines(selection.Unfollowed) {
			fmt.Printf("  %s\n", line)
		}
	}
	if len(selection.UnfollowedNotes) > 0 {
		fmt.Printf("\nCould not be followed (%s), and might reach the change:\n", countedPlaces(selection.UnfollowedPlaces))
		for _, line := range unfollowedLines(selection.UnfollowedNotes) {
			fmt.Printf("  %s\n", line)
		}
	}
	if len(selection.Packages) > 0 {
		fmt.Println("\nnext: add --format go-test to print runnable go test commands")
	}
	printDistantSelectionHint(selection)
	printPossibleSelectionHint(selection)
	return 0
}

// maxNamedTests bounds the names printed for the larger of a package's two
// groups of tests; the -run pattern beside it holds every name.
const maxNamedTests = 20

// printTestResolutions tells which selected tests of a package are exact and
// which only possible.
func printTestResolutions(pkg search.TestPackageSelection) {
	names := map[string][]string{}
	for _, test := range pkg.Tests {
		names[test.Resolution] = append(names[test.Resolution], test.Name)
	}
	for _, resolution := range []string{"exact", "possible"} {
		group := names[resolution]
		if len(group) == 0 {
			continue
		}
		listed := strings.Join(group, ", ")
		others := len(pkg.Tests) - len(group)
		if others == 0 {
			listed = "all"
		} else if len(group) > maxNamedTests && len(group) >= others {
			listed = "the others"
		}
		fmt.Printf("  %s (%d): %s\n", resolution, len(group), listed)
	}
}

// maxUnfollowedLines bounds the unfollowed calls printed as text; JSON output
// lists all of them.
const maxUnfollowedLines = 10

// selectionStatusText is the status as text. A selection with places gograph
// could not follow never reads as simply complete.
func selectionStatusText(selection search.TestSelection) string {
	if selection.UnfollowedPlaces == 0 {
		return selection.Status
	}
	status := selection.Status
	if status == "complete" {
		status = "complete for the calls gograph can follow"
	}
	return status + "; " + countedPlaces(selection.UnfollowedPlaces) + " could not be followed"
}

func countedPlaces(count int) string {
	if count == 1 {
		return "1 place"
	}
	return fmt.Sprintf("%d places", count)
}

func unfollowedLines(paths []search.UnfollowedPath) []string {
	var lines []string
	for i, path := range paths {
		if i == maxUnfollowedLines {
			lines = append(lines, fmt.Sprintf("%d more: --json lists them", len(paths)-i))
			break
		}
		place := fmt.Sprintf("%s:%d", path.File, path.Line)
		if path.Places > 1 {
			place += fmt.Sprintf(" and %d more", path.Places-1)
		}
		lines = append(lines, fmt.Sprintf("%s: %s (%s); %d unselected test(s) reach that place",
			path.StableID[strings.LastIndex(path.StableID, "/")+1:], path.Reason, place, path.UnselectedTests))
	}
	return lines
}

// printUnfollowedNotes keeps the warnings off stdout, which holds only
// commands, files or go test output in the formats that call it.
func printUnfollowedNotes(selection search.TestSelection) {
	for _, line := range unfollowedLines(selection.Unfollowed) {
		fmt.Fprintf(os.Stderr, "not followed: %s\n", line)
	}
	if len(selection.UnfollowedNotes) > 0 {
		fmt.Fprintf(os.Stderr, "note: %s; --format run lists them\n", selectionStatusText(selection))
	}
}

// printPossibleSelectionHint tells how much of a selection rests only on
// possible paths (interface dispatch, a signature or literal naming a type)
// and what --exact-only would keep.
func printPossibleSelectionHint(selection search.TestSelection) {
	if selection.ExactOnly || selection.PossibleCount == 0 {
		return
	}
	exactPackages := 0
	for _, pkg := range selection.Packages {
		for _, test := range pkg.Tests {
			if test.Resolution == "exact" {
				exactPackages++
				break
			}
		}
	}
	keeps := fmt.Sprintf("--exact-only keeps %d test(s) in %d package(s)", selection.ExactCount, exactPackages)
	if selection.ExactCount == 0 {
		keeps = "--exact-only keeps none"
	}
	fmt.Fprintf(os.Stderr, "note: %d of %d selected test(s) in %d package(s) are possible matches only (interface dispatch, a signature or literal naming a type, or a package variable holding the function); %s\n",
		selection.PossibleCount, selection.TestCount, len(selection.Packages), keeps)
}

// nearSelectionDepth is the call depth printDistantSelectionHint suggests.
const nearSelectionDepth = 3

// printDistantSelectionHint names, on stderr, how much of an unbounded
// selection reaches the change only through long caller chains (a shared
// dispatcher can pull in most of the repository's tests) and the --max-depth
// that keeps the nearest tests.
func printDistantSelectionHint(selection search.TestSelection) {
	if selection.MaxDepth > 0 {
		return
	}
	distantTests := 0
	distantPackages, nearPackages := 0, 0
	for _, pkg := range selection.Packages {
		near := false
		far := false
		for _, test := range pkg.Tests {
			if strings.HasPrefix(test.Name, "Benchmark") {
				continue
			}
			if test.Depth > nearSelectionDepth {
				distantTests++
				far = true
			} else {
				near = true
			}
		}
		if near {
			nearPackages++
		} else if far {
			distantPackages++
		}
	}
	if distantTests == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "note: %d of %d selected test(s) reach it only through more than %d call levels; %d of %d package(s) are selected only by those; --max-depth %d keeps the %d nearest package(s)\n",
		distantTests, selection.TestCount, nearSelectionDepth, distantPackages, len(selection.Packages), nearSelectionDepth, nearPackages)
}

func runCoverage(args []string) int {
	exactOnly := false
	packageName := ""
	var targets []string
	for index := 0; index < len(args); index++ {
		argument := args[index]
		switch argument {
		case "--exact-only":
			exactOnly = true
		case "--package":
			if index+1 >= len(args) || strings.HasPrefix(args[index+1], "-") {
				return failCommand("coverage", "--package requires an exact Go package name")
			}
			packageName = args[index+1]
			index++
		default:
			if strings.HasPrefix(argument, "-") {
				return failCommandf("coverage", "unknown flag: %s", argument)
			}
			targets = append(targets, argument)
		}
	}
	if !hasSingleTarget(targets) {
		return failCommand("coverage", "usage: gograph coverage <test-function-or-stable-id> [--package name] [--exact-only]")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommandf("coverage", "failed to load graph: %v", err)
	}
	report := search.CoverageInPackage(g, targets[0], packageName, exactOnly)
	if jsonMode {
		return PrintJSON(okEnvelope("coverage", targets[0], report, len(report.Symbols)))
	}
	switch report.Status {
	case "not_found":
		fmt.Printf("Test function %q was not found. Use gograph identity <name> to resolve its stable ID.\n", targets[0])
		return 0
	case "ambiguous":
		fmt.Printf("Test function %q is ambiguous; retry with a stable ID and, when IDs collide across test packages, --package:\n", targets[0])
		for _, match := range report.MatchedTests {
			fmt.Printf("  %s  [package=%s] (%s:%d)  selector %s\n", match.StableID, match.Package, match.File, match.Line, match.Selector)
		}
		return 0
	}
	if len(report.Symbols) == 0 {
		fmt.Printf("No product symbols were statically attributed to %s.\n", report.MatchedTests[0].StableID)
		return 0
	}
	fmt.Printf("Static product reachability for %s (%s, test calls: %s):\n\n", report.MatchedTests[0].StableID, report.AnalysisPrecision, report.TestCallResolution)
	fmt.Printf("%-10s  %-5s  %-56s  %s\n", "RESOLUTION", "DEPTH", "STABLE ID", "LOCATION")
	fmt.Println(strings.Repeat("-", 112))
	for _, symbol := range report.Symbols {
		fmt.Printf("%-10s  %-5d  %-56s  %s:%d\n", symbol.Resolution, symbol.Depth, symbol.StableID, symbol.File, symbol.Line)
	}
	fmt.Println("\nStatic attribution is not runtime or branch coverage proof.")
	return 0
}

func runIdentity(args []string) int {
	packageName := ""
	var targets []string
	for index := 0; index < len(args); index++ {
		switch args[index] {
		case "--package":
			if index+1 >= len(args) || strings.HasPrefix(args[index+1], "-") {
				return failCommand("identity", "--package requires a Go package name or import path")
			}
			packageName = args[index+1]
			index++
		default:
			if strings.HasPrefix(args[index], "-") {
				return failCommandf("identity", "unknown flag: %s", args[index])
			}
			targets = append(targets, args[index])
		}
	}
	if !hasSingleTarget(targets) {
		return failCommand("identity", "usage: gograph identity <symbol-or-stable-id> [--package name]")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommandf("identity", "failed to load graph: %v", err)
	}
	report := search.IdentityInPackage(g, targets[0], packageName)
	if jsonMode {
		return PrintJSON(okEnvelope("identity", targets[0], report, len(report.Matches)))
	}
	if report.Status == "not_found" {
		fmt.Printf("Symbol %q was not found.\n", targets[0])
		return 0
	}
	if report.Status == "ambiguous" {
		fmt.Printf("Symbol %q is ambiguous; retry with a stable ID and, when IDs collide across test packages, --package:\n", targets[0])
	}
	for _, match := range report.Matches {
		fmt.Printf("%s  [%s package=%s] %s:%d  selector %s\n", match.StableID, match.Kind, match.Package, match.File, match.Line, match.Selector)
	}
	return 0
}

// graphRefresher keeps MCP analysis fresh without losing the analysis mode the
// user selected. Precise and precise_fallback graphs both carry a durable
// precise request, while explicit current-policy AST graphs refresh as
// AST-only. Missing/unsupported-policy persisted graphs are rejected before a
// refresher is constructed.
//
// A manual `gograph build --precise` may publish a newer graph while an MCP
// server is already running. The artifact is checked by file metadata before
// it is parsed, then a successfully loaded replacement is treated as the later
// publication even when overlapping builds make its build-start GeneratedAt
// earlier. A precise-requested server never adopts an AST-only artifact: it
// keeps the richer graph when source is unchanged, or recomputes precise
// analysis in memory when source changed.
func graphRefresher(
	initial *graph.Graph,
	root string,
	buildAST func(string) (*graph.Graph, error),
	buildPrecise func(string) (*graph.Graph, error),
	publishers ...func(*graph.Graph) (graphPublication, error),
) func() (*graph.Graph, error) {
	return graphRefresherWithFreshness(initial, root, buildAST, buildPrecise, search.Stale, publishers...)
}

func graphRefresherWithFreshness(
	initial *graph.Graph,
	root string,
	buildAST func(string) (*graph.Graph, error),
	buildPrecise func(string) (*graph.Graph, error),
	freshness func(*graph.Graph, string) search.StaleResult,
	publishers ...func(*graph.Graph) (graphPublication, error),
) func() (*graph.Graph, error) {
	initialFreshness := graphstate.FreshnessUnknown
	if initial != nil {
		initialFreshness = graphstate.FreshnessCurrent
		if freshness(initial, root).IsStale {
			initialFreshness = graphstate.FreshnessStale
		}
	}
	initialState := graphstate.New(initial, graphstate.SourceInMemory, initialFreshness, graphstate.Refresh{
		Policy:    "automatic",
		Attempted: false,
		Outcome:   "not_attempted",
	}, graphstate.Persistence{Requested: len(publishers) > 0, Outcome: "not_requested"})
	refresh, _ := graphRefresherWithServingState(initial, initialState, root, buildAST, buildPrecise, freshness, false, publishers...)
	return refresh
}

type servingStateTracker struct {
	mu    sync.RWMutex
	state graphstate.State
}

func (tracker *servingStateTracker) set(state graphstate.State) {
	tracker.mu.Lock()
	tracker.state = state
	tracker.mu.Unlock()
}

func (tracker *servingStateTracker) get() graphstate.State {
	tracker.mu.RLock()
	defer tracker.mu.RUnlock()
	return tracker.state
}

func graphRefresherWithServingState(
	initial *graph.Graph,
	initialState graphstate.State,
	root string,
	buildAST func(string) (*graph.Graph, error),
	buildPrecise func(string) (*graph.Graph, error),
	freshness func(*graph.Graph, string) search.StaleResult,
	serveDegraded bool,
	publishers ...func(*graph.Graph) (graphPublication, error),
) (func() (*graph.Graph, error), func() graphstate.State) {
	var contextPublishers []func(context.Context, *graph.Graph) (graphPublication, error)
	for _, publisher := range publishers {
		contextPublishers = append(contextPublishers, func(_ context.Context, g *graph.Graph) (graphPublication, error) { return publisher(g) })
	}
	refresh, state := graphRefresherWithServingStateContext(initial, initialState, root,
		func(_ context.Context, root string) (*graph.Graph, error) { return buildAST(root) },
		func(_ context.Context, root string) (*graph.Graph, error) { return buildPrecise(root) },
		func(_ context.Context, g *graph.Graph, root string) search.StaleResult { return freshness(g, root) },
		serveDegraded, contextPublishers...)
	return func() (*graph.Graph, error) { return refresh(context.Background()) }, state
}

func graphRefresherWithServingStateContext(
	initial *graph.Graph,
	initialState graphstate.State,
	root string,
	buildAST func(context.Context, string) (*graph.Graph, error),
	buildPrecise func(context.Context, string) (*graph.Graph, error),
	freshness func(context.Context, *graph.Graph, string) search.StaleResult,
	serveDegraded bool,
	publishers ...func(context.Context, *graph.Graph) (graphPublication, error),
) (func(context.Context) (*graph.Graph, error), func() graphstate.State) {
	latest := initial
	latestSource := initialState.Source
	artifactPath := filepath.Join(root, graphFile)
	artifactInfo := graphArtifactInfo(artifactPath)
	var publisher func(context.Context, *graph.Graph) (graphPublication, error)
	if len(publishers) > 0 {
		publisher = publishers[0]
	}
	pendingPublication := false
	tracker := &servingStateTracker{state: initialState}
	persistence := func(source graphstate.Source, outcome, diagnostic string) graphstate.Persistence {
		if outcome == "" {
			switch {
			case source == graphstate.SourcePersisted:
				outcome = "persisted"
			case publisher == nil:
				outcome = "not_requested"
			default:
				outcome = "pending"
			}
		}
		return graphstate.Persistence{Requested: publisher != nil, Outcome: outcome, Diagnostic: diagnostic}
	}
	stateFor := func(candidate *graph.Graph, source graphstate.Source, stale bool, refresh graphstate.Refresh, persistenceOutcome, persistenceDiagnostic string) graphstate.State {
		freshnessState := graphstate.FreshnessCurrent
		if stale {
			freshnessState = graphstate.FreshnessStale
		}
		return graphstate.New(candidate, source, freshnessState, refresh, persistence(source, persistenceOutcome, persistenceDiagnostic))
	}

	publishLatest := func(ctx context.Context, refreshOutcome string, refreshAttempted bool) (*graph.Graph, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if publisher == nil {
			tracker.set(stateFor(latest, latestSource, false, graphstate.Refresh{Policy: "automatic", Attempted: refreshAttempted, Outcome: refreshOutcome}, "", ""))
			return latest, nil
		}
		publication, err := publisher(ctx, latest)
		if err != nil {
			pendingPublication = true
			tracker.set(stateFor(latest, latestSource, false, graphstate.Refresh{Policy: "automatic", Attempted: refreshAttempted, Outcome: refreshOutcome}, "failed", err.Error()))
			return nil, fmt.Errorf("persisting refreshed graph: %w", err)
		}
		if publication.Graph == nil {
			pendingPublication = true
			err := errors.New("persisting refreshed graph returned no graph")
			tracker.set(stateFor(latest, latestSource, false, graphstate.Refresh{Policy: "automatic", Attempted: refreshAttempted, Outcome: refreshOutcome}, "failed", err.Error()))
			return nil, err
		}
		latest = publication.Graph
		latestSource = graphstate.SourcePersisted
		pendingPublication = false
		// Do not treat our own same-directory replacement as a later external build on
		// the next tool call.
		artifactInfo = graphArtifactInfo(artifactPath)
		tracker.set(stateFor(latest, latestSource, false, graphstate.Refresh{Policy: "automatic", Attempted: refreshAttempted, Outcome: refreshOutcome}, "persisted", ""))
		return latest, nil
	}

	refresh := func(ctx context.Context) (*graph.Graph, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		currentArtifactInfo := graphArtifactInfo(artifactPath)
		if graphArtifactChanged(artifactInfo, currentArtifactInfo) {
			if persisted, err := loadGraph(root); err == nil {
				// Advance the observed artifact only after a successful load. A
				// transient read or decode failure remains retryable on the next call.
				artifactInfo = currentArtifactInfo
				if shouldAdoptPersistedGraph(latest, persisted) {
					compactForServing(persisted)
					latest = persisted
					latestSource = graphstate.SourcePersisted
					pendingPublication = false
					stale := freshness(ctx, latest, root).IsStale
					tracker.set(stateFor(latest, latestSource, stale, graphstate.Refresh{Policy: "automatic", Attempted: true, Outcome: "adopted"}, "persisted", ""))
				}
			}
		}

		if latest != nil && !freshness(ctx, latest, root).IsStale {
			if err := precisionFallbackError(latest); err != nil {
				tracker.set(stateFor(latest, latestSource, false, graphstate.Refresh{Policy: "automatic", Attempted: false, Outcome: "fallback", Diagnostic: err.Error()}, "skipped_degraded", ""))
				if serveDegraded {
					return latest, nil
				}
				return nil, err
			}
			if pendingPublication {
				published, err := publishLatest(ctx, "not_needed", false)
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if err != nil && serveDegraded {
					return latest, nil
				}
				return published, err
			}
			tracker.set(stateFor(latest, latestSource, false, graphstate.Refresh{Policy: "automatic", Attempted: false, Outcome: "not_needed"}, "", ""))
			return latest, nil
		}

		// Source can move while AST/CHA analysis is running. Recheck the graph
		// before serving it and retry once; a continuously changing tree fails
		// visibly instead of returning a known-stale result.
		const maxAttempts = 2
		var stale search.StaleResult
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			build := buildAST
			if latest != nil && latest.Build.PreciseRequested() {
				build = buildPrecise
			}
			refreshed, err := build(ctx, root)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if refreshed != nil {
				compactForServing(refreshed)
				latest = refreshed
				latestSource = graphstate.SourceInMemory
			}
			if err != nil {
				if latest != nil {
					stale = freshness(ctx, latest, root)
					outcome := "failed"
					persistenceOutcome := ""
					if latest.Build != nil && latest.Build.EffectivePrecision() == graph.PrecisionFallback {
						outcome = "fallback"
						persistenceOutcome = "skipped_degraded"
					}
					tracker.set(stateFor(latest, latestSource, stale.IsStale, graphstate.Refresh{Policy: "automatic", Attempted: true, Outcome: outcome, Diagnostic: err.Error()}, persistenceOutcome, ""))
					if serveDegraded && !stale.BuildContextChanged {
						return latest, nil
					}
				}
				return nil, err
			}
			if latest == nil {
				return nil, errors.New("graph refresh returned no graph")
			}
			stale = freshness(ctx, latest, root)
			if !stale.IsStale {
				if err := precisionFallbackError(latest); err != nil {
					tracker.set(stateFor(latest, latestSource, false, graphstate.Refresh{Policy: "automatic", Attempted: true, Outcome: "fallback", Diagnostic: err.Error()}, "skipped_degraded", ""))
					if serveDegraded {
						return latest, nil
					}
					return nil, err
				}
				published, err := publishLatest(ctx, "refreshed", true)
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if err != nil && serveDegraded {
					return latest, nil
				}
				return published, err
			}
		}
		err := fmt.Errorf("graph remained stale after %d refresh attempts (%d freshness changes)", maxAttempts, stale.ChangeCount())
		tracker.set(stateFor(latest, latestSource, true, graphstate.Refresh{Policy: "automatic", Attempted: true, Outcome: "failed", Diagnostic: err.Error()}, "", ""))
		if serveDegraded && latest != nil && !stale.BuildContextChanged {
			return latest, nil
		}
		return nil, err
	}
	return refresh, tracker.get
}

func graphArtifactInfo(path string) os.FileInfo {
	// The repository root itself may have been explicitly supplied through a
	// symlink, but .gograph and graph.json must be real descendant entries.
	parent, err := os.Lstat(filepath.Dir(path))
	if err != nil || parent.Mode()&os.ModeSymlink != 0 || !parent.IsDir() {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil
	}
	return info
}

func graphArtifactChanged(previous, current os.FileInfo) bool {
	if previous == nil || current == nil {
		return previous != current
	}
	// writeJSON publishes by same-directory rename. SameFile detects that replacement
	// even on filesystems whose timestamp granularity and equal-sized payloads
	// would make a modtime+size check ambiguous.
	return !os.SameFile(previous, current) ||
		!previous.ModTime().Equal(current.ModTime()) ||
		previous.Size() != current.Size()
}

func shouldAdoptPersistedGraph(current, persisted *graph.Graph) bool {
	if persisted == nil {
		return false
	}
	if current == nil {
		return true
	}
	if current.Build.PreciseRequested() && !persisted.Build.PreciseRequested() {
		return false
	}
	// This predicate is called only after graphArtifactChanged observed a new
	// publication. GeneratedAt is assigned at build start, so it cannot order
	// overlapping builds: one may start first and publish last. Trust the
	// successfully decoded replacement here, then let the caller's source
	// staleness check decide whether it needs another in-memory rebuild.
	return true
}

type mcpOptions struct {
	ExcludeDirs    []string
	Root           string
	PersistRefresh bool
	Tags           []string
	Memory         memorylimit.Policy
	MaxScopes      int           // 0 selects mcp.DefaultMaxScopes
	ScopeIdleTTL   time.Duration // 0 selects mcp.DefaultScopeIdleTTL
	Tools          string        // --tools: mcp.ToolSetAll (default) or mcp.ToolSetCore
}

// parseMCPScopeOption reads --max-scopes and --scope-idle-ttl.
func parseMCPScopeOption(args []string, index int, options *mcpOptions) (bool, int, error) {
	argument := args[index]
	name, value, hasValue := strings.Cut(argument, "=")
	if name != "--max-scopes" && name != "--scope-idle-ttl" {
		return false, index, nil
	}
	if !hasValue {
		if index+1 >= len(args) {
			return true, index, fmt.Errorf("%s requires a value", name)
		}
		index++
		value = args[index]
	}
	if name == "--max-scopes" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > 64 {
			return true, index, fmt.Errorf("invalid --max-scopes %q: want an integer from 1 to 64", value)
		}
		options.MaxScopes = parsed
		return true, index, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed < time.Second {
		return true, index, fmt.Errorf("invalid --scope-idle-ttl %q: want a duration of at least 1s such as 10m", value)
	}
	options.ScopeIdleTTL = parsed
	return true, index, nil
}

func parseMCPArgs(args []string) (mcpOptions, error) {
	options := mcpOptions{Root: ".", Memory: defaultMemoryPolicy()}
	rootSet := false
	positionalOnly := false
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if !positionalOnly {
			switch {
			case argument == "--":
				positionalOnly = true
				continue
			case argument == "--persist-refresh":
				options.PersistRefresh = true
				continue
			case strings.HasPrefix(argument, "--persist-refresh="):
				value := strings.TrimPrefix(argument, "--persist-refresh=")
				parsed, err := strconv.ParseBool(value)
				if err != nil {
					return mcpOptions{}, fmt.Errorf("invalid --persist-refresh value %q: %w", value, err)
				}
				options.PersistRefresh = parsed
				continue
			case argument == "--tools" || strings.HasPrefix(argument, "--tools="):
				value := strings.TrimPrefix(argument, "--tools=")
				if argument == "--tools" {
					if index+1 >= len(args) {
						return mcpOptions{}, fmt.Errorf("--tools requires core or all")
					}
					index++
					value = args[index]
				}
				if !mcp.ValidToolSet(value) {
					return mcpOptions{}, fmt.Errorf("invalid --tools value %q: use core or all", value)
				}
				options.Tools = value
				continue
			}
			handled, consumedThrough, err := parseExcludeDirsOption(args, index, &options.ExcludeDirs)
			if err != nil {
				return mcpOptions{}, err
			}
			if handled {
				index = consumedThrough
				continue
			}
			handled, consumedThrough, err = parseBuildTagsOption(args, index, &options.Tags)
			if err != nil {
				return mcpOptions{}, err
			}
			if handled {
				index = consumedThrough
				continue
			}
			handled, consumedThrough, err = parseMemoryOption(args, index, &options.Memory)
			if err != nil {
				return mcpOptions{}, err
			}
			if handled {
				index = consumedThrough
				continue
			}
			handled, consumedThrough, err = parseMCPScopeOption(args, index, &options)
			if err != nil {
				return mcpOptions{}, err
			}
			if handled {
				index = consumedThrough
				continue
			}
			if strings.HasPrefix(argument, "-") {
				return mcpOptions{}, fmt.Errorf("unknown mcp option %q", argument)
			}
		}
		if rootSet {
			return mcpOptions{}, fmt.Errorf("mcp accepts at most one project path")
		}
		options.Root = argument
		rootSet = true
	}
	if err := options.Memory.Validate(); err != nil {
		return mcpOptions{}, err
	}
	normalizedTags, err := buildctx.NormalizeBuildTags(options.Tags)
	if err != nil {
		return mcpOptions{}, fmt.Errorf("invalid --tags: %w", err)
	}
	options.Tags = normalizedTags
	return options, nil
}

func prepareMCPGraph(options mcpOptions) (*graph.Graph, string, error) {
	g, root, _, err := prepareMCPGraphWithState(&options)
	return g, root, err
}

func prepareMCPGraphWithState(options *mcpOptions) (*graph.Graph, string, graphstate.State, error) {
	absRoot, err := filepath.Abs(projectRoot(options.Root))
	if err != nil {
		return nil, "", graphstate.State{}, fmt.Errorf("resolving path: %w", err)
	}
	if err := buildctx.ValidateExcludeDirs(absRoot, options.ExcludeDirs); err != nil {
		return nil, "", graphstate.State{}, fmt.Errorf("invalid --exclude-dirs: %w", err)
	}

	source := graphstate.SourcePersisted
	refresh := graphstate.Refresh{Policy: "automatic", Attempted: false, Outcome: "not_attempted"}
	persistence := graphstate.Persistence{Requested: options.PersistRefresh, Outcome: "persisted"}
	g, err := loadGraph(absRoot)
	if err == nil {
		// Use the very same snapshot for tag selection, freshness and serving.
		*options = adoptRecordedMCPSelection(*options, g)
	} else {
		// Graph does not exist yet — build it automatically so Claude Desktop
		// works without requiring a manual "gograph build ." step first.
		fmt.Fprintf(os.Stderr, "graph unavailable or rebuild required, building automatically for %s...\n", absRoot)
		g, err = buildGraphWithTagsContext(context.Background(), absRoot, options.Tags, options.ExcludeDirs)
		if err != nil {
			return nil, "", graphstate.State{}, fmt.Errorf("auto-building graph: %w", err)
		}
		source = graphstate.SourceInMemory
		refresh = graphstate.Refresh{Policy: "automatic", Attempted: true, Outcome: "startup_build"}
		persistence.Outcome = "not_requested"
		if options.PersistRefresh {
			buildConfig, _ := resolveBuildConfigWithTags(absRoot, options.Tags, options.ExcludeDirs)
			publication, publishErr := publishGraphArtifactsWithFreshness(absRoot, g, refreshArtifactPublication, func(candidate *graph.Graph, root string) search.StaleResult {
				return search.StaleWithConfig(candidate, root, buildConfig)
			})
			if publishErr != nil {
				return nil, "", graphstate.State{}, fmt.Errorf("persisting auto-built graph: %w", publishErr)
			}
			g = publication.Graph
			source = graphstate.SourcePersisted
			persistence.Outcome = "persisted"
		}
	}
	absRoot = graphRoot(g)
	config, _ := resolveBuildConfigWithTags(absRoot, options.Tags, options.ExcludeDirs)
	stale := search.StaleWithConfig(g, absRoot, config).IsStale
	freshness := graphstate.FreshnessCurrent
	if stale {
		freshness = graphstate.FreshnessStale
	}
	state := graphstate.New(g, source, freshness, refresh, persistence)
	return g, absRoot, state, nil
}

func runMCP(args []string) int {
	options, err := parseMCPArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid mcp arguments: %v\n", err)
		return 1
	}
	mcpServing.Store(true)
	defer mcpServing.Store(false)
	serving := options.Memory
	serving.Query = true
	controller, err := memorylimit.Apply(serving)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid MCP memory policy: %v\n", err)
		return 1
	}
	defer controller.Restore()
	// Nothing is loaded here: an idle server holds no graph. Each checkout's graph
	// is built on its first request by newMCPScopeHandlers.
	configuredRoot, err := filepath.Abs(projectRoot(options.Root))
	if err == nil {
		err = buildctx.ValidateExcludeDirs(configuredRoot, options.ExcludeDirs)
	}
	var router *mcp.ScopeRouter
	if err == nil {
		router, err = mcp.NewScopeRouter(mcp.ScopeConfig{
			Root:      configuredRoot,
			MaxScopes: options.MaxScopes,
			IdleTTL:   options.ScopeIdleTTL,
			Load: func(root string) (mcp.ScopeHandlers, error) {
				scoped := options
				scoped.Root = root
				return newMCPScopeHandlers(scoped, controller)
			},
		})
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to prepare MCP server: %v\n", err)
		return 1
	}
	unloaded := func() error { return errors.New("gograph MCP router has no graph of its own") }
	if err := mcp.Serve(&graph.Graph{Root: router.Primary()},
		func() (*graph.Graph, error) { return nil, unloaded() },
		func(string) (*graph.Graph, error) { return nil, unloaded() },
		func(context.Context, string) (*graph.Graph, error) { return nil, unloaded() },
		Version, mcp.ServerOptions{
			PersistRefresh:          options.PersistRefresh,
			MemoryMode:              string(options.Memory.Mode),
			RequestedMaxMemoryBytes: options.Memory.MaxBytes,
			EffectiveMaxMemoryBytes: controller.BoundedEffectiveLimit(),
			RequestedBuildTags:      append([]string(nil), options.Tags...),
			ExcludeDirs:             append([]string(nil), options.ExcludeDirs...),
			EffectiveBuildTags:      append([]string(nil), options.Tags...),
			Scopes:                  router,
			ToolSet:                 options.Tools,
		}); err != nil {
		fmt.Fprintf(os.Stderr, "MCP server error: %v\n", err)
		return 1
	}
	return 0
}

// newMCPScopeHandlers loads or builds the graph for options.Root and returns a
// complete single-graph tool set bound to that checkout.
// compactForServing prepares a graph that a server keeps between calls.
func compactForServing(g *graph.Graph) {
	g.ShareStrings()
	g.FlowFunctions = g.FlowFunctions.OnDisk() // only flow reads them
}

func newMCPScopeHandlers(options mcpOptions, controller *memorylimit.Controller) (mcp.ScopeHandlers, error) {
	g, absRoot, initialState, err := prepareMCPGraphWithState(&options)
	if err != nil {
		return nil, fmt.Errorf("preparing MCP graph: %w", err)
	}
	compactForServing(g)
	debug.FreeOSMemory() // the server keeps what is left for hours
	buildConfig, configErr := resolveBuildConfigWithTags(absRoot, options.Tags, options.ExcludeDirs)
	if configErr != nil {
		fmt.Fprintf(os.Stderr, "warning: MCP build context resolution failed: %v\n", configErr)
	}
	buildASTContext := func(ctx context.Context, root string) (*graph.Graph, error) {
		return buildGraphWithTagsContext(ctx, root, options.Tags, options.ExcludeDirs)
	}
	buildAST := func(root string) (*graph.Graph, error) {
		return buildASTContext(context.Background(), root)
	}
	freshness := func(ctx context.Context, candidate *graph.Graph, root string) search.StaleResult {
		config, _ := buildctx.ResolveOrDefaultWithOptions(ctx, root, buildSelectionOptions(options.Tags, options.ExcludeDirs))
		return search.StaleWithConfig(candidate, root, config)
	}

	var publishers []func(context.Context, *graph.Graph) (graphPublication, error)
	if options.PersistRefresh {
		publishers = append(publishers, func(ctx context.Context, candidate *graph.Graph) (graphPublication, error) {
			return publishGraphArtifactsWithFreshnessContext(ctx, absRoot, candidate, refreshArtifactPublication, func(g *graph.Graph, root string) search.StaleResult { return freshness(ctx, g, root) })
		})
	}
	preciseBuilder := func(ctx context.Context, root string) (*graph.Graph, error) {
		controller.Reclaim()
		building, err := memorylimit.Apply(options.Memory)
		if err != nil {
			return nil, err
		}
		defer controller.Reclaim()
		defer building.Restore()
		return buildPreciseGraphWithMemoryAndTagsContext(ctx, root, options.Memory, options.Tags, options.ExcludeDirs)
	}
	refreshContext, graphState := graphRefresherWithServingStateContext(g, initialState, absRoot, buildASTContext, preciseBuilder, freshness, true, publishers...)
	buildBaseline := func(ctx context.Context, ref string) (*graph.Graph, error) {
		return baseline.Build(ctx, absRoot, ref, func(root string) (*graph.Graph, error) { return buildASTContext(ctx, root) })
	}

	rebuild := func() (*graph.Graph, error) { return refreshContext(context.Background()) }
	return mcp.NewHandlers(g, rebuild, buildAST, buildBaseline, Version, mcp.ServerOptions{
		PersistRefresh:          options.PersistRefresh,
		MemoryMode:              string(options.Memory.Mode),
		RequestedMaxMemoryBytes: options.Memory.MaxBytes,
		EffectiveMaxMemoryBytes: controller.BoundedEffectiveLimit(),
		RequestedBuildTags:      append([]string(nil), options.Tags...),
		ExcludeDirs:             append([]string(nil), options.ExcludeDirs...),
		EffectiveBuildTags:      buildConfig.BuildContext().BuildTags,
		GraphState:              graphState,
		RefreshContext:          refreshContext,
	}), nil
}

func loadGraph(root string) (*graph.Graph, error) {
	// When root is "." (the default for graph-backed query commands), discover
	// the actual gograph project root by walking upward. This lets commands such
	// as plan and review work from subdirectories.
	if root == "." {
		root = workingProjectRoot()
	}
	if queryRev != "" {
		absRoot, err := filepath.Abs(root)
		if err != nil {
			return nil, fmt.Errorf("resolving path: %w", err)
		}
		revision, err := loadRevisionGraph(absRoot, queryRev, nil)
		if err != nil {
			return nil, fmt.Errorf("--rev %s: %w", queryRev, err)
		}
		return revision, nil
	}
	var info os.FileInfo
	if autoRefresh.enabled && !autoRefresh.done {
		info = graphArtifactInfo(filepath.Join(root, graphFile))
	}
	g, err := loadGraphIgnoringRev(root)
	if err != nil {
		return nil, err
	}
	return refreshStaleLoadedGraph(g, info)
}

// loadGraphIgnoringRev loads the persisted graph of root without applying --rev.
func loadGraphIgnoringRev(root string) (*graph.Graph, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolving path: %w", err)
	}
	jsonPath := filepath.Join(absRoot, graphFile)
	reader, err := sourcefs.Open(absRoot)
	if err != nil {
		return nil, fmt.Errorf("cannot open repository root %s: %w", absRoot, err)
	}
	defer func() { _ = reader.Close() }()
	defer startPhase("index load", indexDetail(absRoot))()
	// Knowing how many records each member holds saves the memory of growing it.
	if _, recorded := loadGraphMetaSections(absRoot); recorded != nil && len(recorded.Sections) > 0 {
		if g := decodeRecordedSections(absRoot, recorded, func(string) bool { return true }); g != nil {
			rememberOutputGraph(g)
			return g, nil
		}
	}
	var g graph.Graph
	var parseErr error
	decode := func(input io.Reader) error {
		// Only filesystem errors should wait for a concurrent build.
		parseErr = g.Decode(input)
		return nil
	}
	err = reader.StreamRegularFileLimit(graphFile, graph.MaxArtifactBytes, decode)
	if err != nil && waitForRunningBuild(absRoot) {
		g = graph.Graph{}
		err = reader.StreamRegularFileLimit(graphFile, graph.MaxArtifactBytes, decode)
	}
	if err != nil && errors.Is(err, fs.ErrNotExist) {
		// A --rev tree keeps its graph compressed.
		if packedErr := reader.StreamRegularFileLimit(compressedGraphFile, graph.MaxArtifactBytes, g.DecodeGzip); packedErr == nil {
			err = nil
		} else if !errors.Is(packedErr, fs.ErrNotExist) {
			err = fmt.Errorf("read %s: %w", compressedGraphFile, packedErr)
		}
	}
	if errors.Is(err, sourcefs.ErrFileTooLarge) {
		return nil, fmt.Errorf("cannot read %s: %w; %s", jsonPath, err, artifactLimitHint())
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read %s — run `gograph build` first: %w", jsonPath, err)
	}
	if parseErr != nil {
		return nil, fmt.Errorf("parsing graph.json: %w", parseErr)
	}
	if !g.UsesCurrentSourcePolicy() {
		return nil, fmt.Errorf("graph.json has a missing or unsupported repository source policy — run `gograph build` to rebuild it safely")
	}
	// The caller-selected load location is the trust boundary. Even a persisted
	// Root value that names the same directory (for example ".") must not remain
	// relative, because later MCP operations may run from another working
	// directory and would otherwise re-anchor graph-derived source reads there.
	g.Root = absRoot
	rememberOutputGraph(&g)
	return &g, nil
}

func sameDirectory(recordedRoot, loadedRoot string) bool {
	if !filepath.IsAbs(recordedRoot) {
		recordedRoot = filepath.Join(loadedRoot, recordedRoot)
	}
	recordedInfo, err := os.Stat(recordedRoot)
	if err != nil || !recordedInfo.IsDir() {
		return false
	}
	loadedInfo, err := os.Stat(loadedRoot)
	return err == nil && loadedInfo.IsDir() && os.SameFile(recordedInfo, loadedInfo)
}

// graphRoot returns the trusted repository root assigned when graph.json was
// loaded or the graph was built. A serialized Root field is never filesystem
// authority. Query commands can be invoked from any descendant directory, so
// filesystem and Git operations must not re-anchor to the process working
// directory.
func graphRoot(g *graph.Graph) string {
	if g != nil && g.Root != "" {
		if root, err := filepath.Abs(g.Root); err == nil {
			return filepath.Clean(root)
		}
		return filepath.Clean(g.Root)
	}
	root := rootfind.FindRepositoryRoot()
	if absRoot, err := filepath.Abs(root); err == nil {
		return absRoot
	}
	return filepath.Clean(root)
}

func writeGitignore(root string) error {
	worktreeRoot := gitWorktreeRoot(root)
	giPath := filepath.Join(worktreeRoot, ".gitignore")
	const entry = ".gograph/"
	reader, err := sourcefs.Open(worktreeRoot)
	if err != nil {
		return fmt.Errorf("open Git worktree root: %w", err)
	}
	existing, err := reader.ReadRegularFile(".gitignore")
	_ = reader.Close()
	exists := true
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read .gitignore safely: %w", err)
		}
		exists = false
		existing = nil
	}
	for _, line := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(line) == entry {
			return nil
		}
	}
	flags := os.O_APPEND | os.O_WRONLY
	if !exists {
		flags |= os.O_CREATE | os.O_EXCL
	}
	expected, lstatErr := os.Lstat(giPath)
	if lstatErr != nil && !os.IsNotExist(lstatErr) {
		return fmt.Errorf("inspect .gitignore before append: %w", lstatErr)
	}
	if lstatErr == nil && !expected.Mode().IsRegular() {
		return fmt.Errorf("refusing unsafe .gitignore %s: mode %s is not a regular file", giPath, expected.Mode())
	}
	f, err := os.OpenFile(giPath, flags, 0o640)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	actual, err := f.Stat()
	if err != nil {
		return err
	}
	if !actual.Mode().IsRegular() || expected != nil && !os.SameFile(expected, actual) {
		return fmt.Errorf("refusing .gitignore that changed during open: %s", giPath)
	}
	prefix := "\n"
	if len(existing) == 0 {
		prefix = ""
	}
	_, err = fmt.Fprintf(f, "%s%s\n", prefix, entry)
	return err
}

func gitWorktreeRoot(root string) string {
	cmd := exec.Command("git", "-C", root, "rev-parse", "--show-toplevel")
	cmd.Env = gitenv.Clean(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return root
	}
	gitRoot := strings.TrimSpace(string(out))
	if gitRoot == "" {
		return root
	}
	return gitRoot
}

func parseDependencies(absRoot string) ([]graph.Dependency, error) {
	moduleFiles, err := sourcefs.Open(absRoot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = moduleFiles.Close() }()
	data, err := moduleFiles.ReadRegularFile("go.mod")
	if err != nil {
		return nil, err
	}

	var deps []graph.Dependency
	lines := strings.Split(string(data), "\n")
	inRequire := false

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}

		if line == "require (" {
			inRequire = true
			continue
		}

		if inRequire && line == ")" {
			inRequire = false
			continue
		}

		if inRequire || strings.HasPrefix(line, "require ") {
			line = strings.TrimPrefix(line, "require ")
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				deps = append(deps, graph.Dependency{
					Module:  parts[0],
					Version: parts[1],
				})
			}
		}
	}

	sort.Slice(deps, func(i, j int) bool {
		return deps[i].Module < deps[j].Module
	})

	return deps, nil
}

func bestEffortImportPath(absRoot, relDir string, config buildctx.Config) string {
	absDir := absRoot
	if relDir != "." && relDir != "" {
		absDir = filepath.Join(absRoot, relDir)
	}
	if config.ModulesEnabled() && config.ModuleRoot() != "" {
		modulePath := config.ModulePath()
		moduleRoot := canonicalExistingPath(config.ModuleRoot())
		packageDir := canonicalExistingPath(absDir)
		if modulePath != "" {
			if relative, relErr := filepath.Rel(moduleRoot, packageDir); relErr == nil && pathWithinRoot(relative) {
				if relative == "." {
					return modulePath
				}
				return pathpkg.Join(modulePath, filepath.ToSlash(relative))
			}
		}
	}

	buildContext := config.BuildContext()
	if pkg, _ := buildContext.ImportDir(absDir, build.FindOnly); pkg != nil && pkg.ImportPath != "" && pkg.ImportPath != "." {
		return pkg.ImportPath
	}
	return pseudoImportPath(absDir)
}

func canonicalExistingPath(path string) string {
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return filepath.Clean(path)
}

func pathWithinRoot(relative string) bool {
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func pseudoImportPath(dir string) string {
	if absolute, err := filepath.Abs(dir); err == nil {
		dir = absolute
	}
	valid := strings.Map(func(char rune) rune {
		const illegal = `!"#$%&'()*,:;<=>?[\]^{|}` + "`\uFFFD"
		if !unicode.IsGraphic(char) || unicode.IsSpace(char) || strings.ContainsRune(illegal, char) {
			return '_'
		}
		return char
	}, filepath.ToSlash(filepath.Clean(dir)))
	return pathpkg.Join("_", valid)
}

func sortGraph(g *graph.Graph) {
	g.Calls = dedupeCalls(g.Calls)
	sort.Slice(g.Modules, func(i, j int) bool {
		if g.Modules[i].Path != g.Modules[j].Path {
			return g.Modules[i].Path < g.Modules[j].Path
		}
		return g.Modules[i].Dir < g.Modules[j].Dir
	})
	sort.Slice(g.Files, func(i, j int) bool { return g.Files[i].Path < g.Files[j].Path })
	sort.Slice(g.Packages, func(i, j int) bool { return g.Packages[i].ID < g.Packages[j].ID })
	sort.Slice(g.Symbols, func(i, j int) bool {
		if g.Symbols[i].ID != g.Symbols[j].ID {
			return g.Symbols[i].ID < g.Symbols[j].ID
		}
		if g.Symbols[i].File != g.Symbols[j].File {
			return g.Symbols[i].File < g.Symbols[j].File
		}
		return g.Symbols[i].Line < g.Symbols[j].Line
	})
	sort.Slice(g.Imports, func(i, j int) bool {
		if g.Imports[i].FromFile != g.Imports[j].FromFile {
			return g.Imports[i].FromFile < g.Imports[j].FromFile
		}
		if g.Imports[i].ImportPath != g.Imports[j].ImportPath {
			return g.Imports[i].ImportPath < g.Imports[j].ImportPath
		}
		return g.Imports[i].Alias < g.Imports[j].Alias
	})
	sort.Slice(g.Calls, func(i, j int) bool {
		if g.Calls[i].File != g.Calls[j].File {
			return g.Calls[i].File < g.Calls[j].File
		}
		if g.Calls[i].Line != g.Calls[j].Line {
			return g.Calls[i].Line < g.Calls[j].Line
		}
		if g.Calls[i].Column != g.Calls[j].Column {
			return g.Calls[i].Column < g.Calls[j].Column
		}
		if g.Calls[i].CallerSymbolID != g.Calls[j].CallerSymbolID {
			return g.Calls[i].CallerSymbolID < g.Calls[j].CallerSymbolID
		}
		if g.Calls[i].CalleeRaw != g.Calls[j].CalleeRaw {
			return g.Calls[i].CalleeRaw < g.Calls[j].CalleeRaw
		}
		if g.Calls[i].CalleeSymbolID != g.Calls[j].CalleeSymbolID {
			return g.Calls[i].CalleeSymbolID < g.Calls[j].CalleeSymbolID
		}
		if g.Calls[i].Synthetic != g.Calls[j].Synthetic {
			return !g.Calls[i].Synthetic
		}
		if g.Calls[i].Resolution != g.Calls[j].Resolution {
			return g.Calls[i].Resolution < g.Calls[j].Resolution
		}
		if g.Calls[i].Precise != g.Calls[j].Precise {
			return !g.Calls[i].Precise
		}
		return g.Calls[i].ReturnUsage < g.Calls[j].ReturnUsage
	})
	sort.Slice(g.EnvReads, func(i, j int) bool {
		if g.EnvReads[i].Key != g.EnvReads[j].Key {
			return g.EnvReads[i].Key < g.EnvReads[j].Key
		}
		if g.EnvReads[i].File != g.EnvReads[j].File {
			return g.EnvReads[i].File < g.EnvReads[j].File
		}
		return g.EnvReads[i].Line < g.EnvReads[j].Line
	})
	sort.Slice(g.Dependencies, func(i, j int) bool {
		if g.Dependencies[i].Module != g.Dependencies[j].Module {
			return g.Dependencies[i].Module < g.Dependencies[j].Module
		}
		return g.Dependencies[i].Version < g.Dependencies[j].Version
	})
	sort.Slice(g.Routes, func(i, j int) bool {
		if g.Routes[i].File != g.Routes[j].File {
			return g.Routes[i].File < g.Routes[j].File
		}
		if g.Routes[i].Line != g.Routes[j].Line {
			return g.Routes[i].Line < g.Routes[j].Line
		}
		if g.Routes[i].Method != g.Routes[j].Method {
			return g.Routes[i].Method < g.Routes[j].Method
		}
		return g.Routes[i].Path < g.Routes[j].Path
	})
	sort.Slice(g.SQLs, func(i, j int) bool {
		if g.SQLs[i].File != g.SQLs[j].File {
			return g.SQLs[i].File < g.SQLs[j].File
		}
		if g.SQLs[i].Line != g.SQLs[j].Line {
			return g.SQLs[i].Line < g.SQLs[j].Line
		}
		return g.SQLs[i].Query < g.SQLs[j].Query
	})
	sort.Slice(g.Errors, func(i, j int) bool {
		if g.Errors[i].File != g.Errors[j].File {
			return g.Errors[i].File < g.Errors[j].File
		}
		if g.Errors[i].Line != g.Errors[j].Line {
			return g.Errors[i].Line < g.Errors[j].Line
		}
		return g.Errors[i].Message < g.Errors[j].Message
	})
	sort.Slice(g.Concurrency, func(i, j int) bool {
		if g.Concurrency[i].File != g.Concurrency[j].File {
			return g.Concurrency[i].File < g.Concurrency[j].File
		}
		if g.Concurrency[i].Line != g.Concurrency[j].Line {
			return g.Concurrency[i].Line < g.Concurrency[j].Line
		}
		return g.Concurrency[i].Kind < g.Concurrency[j].Kind
	})
	sort.Slice(g.TestEdges, func(i, j int) bool {
		if g.TestEdges[i].File != g.TestEdges[j].File {
			return g.TestEdges[i].File < g.TestEdges[j].File
		}
		if g.TestEdges[i].Line != g.TestEdges[j].Line {
			return g.TestEdges[i].Line < g.TestEdges[j].Line
		}
		if g.TestEdges[i].Column != g.TestEdges[j].Column {
			return g.TestEdges[i].Column < g.TestEdges[j].Column
		}
		if g.TestEdges[i].TestFunc != g.TestEdges[j].TestFunc {
			return g.TestEdges[i].TestFunc < g.TestEdges[j].TestFunc
		}
		if g.TestEdges[i].Target != g.TestEdges[j].Target {
			return g.TestEdges[i].Target < g.TestEdges[j].Target
		}
		if g.TestEdges[i].TargetSymbolID != g.TestEdges[j].TargetSymbolID {
			return g.TestEdges[i].TargetSymbolID < g.TestEdges[j].TargetSymbolID
		}
		if g.TestEdges[i].Resolution != g.TestEdges[j].Resolution {
			return g.TestEdges[i].Resolution < g.TestEdges[j].Resolution
		}
		return !g.TestEdges[i].Precise && g.TestEdges[j].Precise
	})
	sort.Slice(g.Implements, func(i, j int) bool {
		if g.Implements[i].InterfaceID != g.Implements[j].InterfaceID {
			return g.Implements[i].InterfaceID < g.Implements[j].InterfaceID
		}
		if g.Implements[i].ConcreteID != g.Implements[j].ConcreteID {
			return g.Implements[i].ConcreteID < g.Implements[j].ConcreteID
		}
		if g.Implements[i].Interface != g.Implements[j].Interface {
			return g.Implements[i].Interface < g.Implements[j].Interface
		}
		return g.Implements[i].Concrete < g.Implements[j].Concrete
	})
	sort.Slice(g.Mutations, func(i, j int) bool {
		if g.Mutations[i].File != g.Mutations[j].File {
			return g.Mutations[i].File < g.Mutations[j].File
		}
		if g.Mutations[i].Line != g.Mutations[j].Line {
			return g.Mutations[i].Line < g.Mutations[j].Line
		}
		if g.Mutations[i].Function != g.Mutations[j].Function {
			return g.Mutations[i].Function < g.Mutations[j].Function
		}
		if g.Mutations[i].Field != g.Mutations[j].Field {
			return g.Mutations[i].Field < g.Mutations[j].Field
		}
		if g.Mutations[i].Via != g.Mutations[j].Via {
			return g.Mutations[i].Via < g.Mutations[j].Via
		}
		if g.Mutations[i].TypeName != g.Mutations[j].TypeName {
			return g.Mutations[i].TypeName < g.Mutations[j].TypeName
		}
		return !g.Mutations[i].Precise && g.Mutations[j].Precise
	})
	sort.Slice(g.Literals, func(i, j int) bool {
		if g.Literals[i].File != g.Literals[j].File {
			return g.Literals[i].File < g.Literals[j].File
		}
		if g.Literals[i].Line != g.Literals[j].Line {
			return g.Literals[i].Line < g.Literals[j].Line
		}
		return g.Literals[i].TypeName < g.Literals[j].TypeName
	})
	sort.Slice(g.HTTPCalls, func(i, j int) bool {
		if g.HTTPCalls[i].SourceFile != g.HTTPCalls[j].SourceFile {
			return g.HTTPCalls[i].SourceFile < g.HTTPCalls[j].SourceFile
		}
		if g.HTTPCalls[i].SourceLine != g.HTTPCalls[j].SourceLine {
			return g.HTTPCalls[i].SourceLine < g.HTTPCalls[j].SourceLine
		}
		if g.HTTPCalls[i].Method != g.HTTPCalls[j].Method {
			return g.HTTPCalls[i].Method < g.HTTPCalls[j].Method
		}
		return g.HTTPCalls[i].URL < g.HTTPCalls[j].URL
	})
}

func dedupeCalls(calls []graph.CallEdge) []graph.CallEdge {
	type key struct {
		callerID, callerName, calleeRaw, calleeID, file string
		line, column                                    int
		synthetic, precise                              bool
		resolution                                      graph.CallResolution
		usage                                           graph.ReturnUsage
	}
	seen := make(map[key]bool, len(calls))
	deduped := calls[:0]
	for _, call := range calls {
		k := key{
			callerID:   call.CallerSymbolID,
			callerName: call.CallerName,
			calleeRaw:  call.CalleeRaw,
			calleeID:   call.CalleeSymbolID,
			file:       call.File,
			usage:      call.ReturnUsage,
			line:       call.Line,
			column:     call.Column,
			synthetic:  call.Synthetic,
			precise:    call.Precise,
			resolution: call.Resolution,
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		deduped = append(deduped, call)
	}
	return deduped
}

const helpText = `gograph — local AST-based Go repository context indexer for AI agents

USAGE
  gograph <command> [arguments] [output flags]

OUTPUT FLAGS
  --json                     Structured JSON for query, validation, version, doctor, and composed-analysis commands.
                             Workspace build/status/query/path/impact also support it.
                             Repository build, wiki, gate, snapshot, plugin installation and
                             help stay text; session audit returns its native JSON object.
  --files-only               Flat, deduplicated paths for supported result-list commands;
                             empty results write zero lines.
  --mermaid                  Output visual dependency/call diagrams in Mermaid format.
                             Supported by: deps, dependents, coupling, callers, callees,
                             path, impact, and endpoint.
                             Bare form (no subcommand): gograph --mermaid → architecture
                             overview diagram (shorthand for 'diagram').
  Stale-graph warning        With --no-refresh, or for another build context (never refreshed
                             automatically), a query of a stale graph prints a WARNING
                             on stderr (JSON: warning, graph_state.freshness "stale").
  --tags <a,b>               Build tags for a query command's freshness check. Without it
                             (and without GOFLAGS -tags) the graph's recorded build tags
                             are used, so a --tags=integration build stays current.
  --rev <ref>                Read a Git commit, branch or tag instead of the working tree,
                             extracted once into a cache shared by every worktree (AST graph,
                             recorded tags unless --tags/GOFLAGS). Not with --uncommitted or
                             --since. CLI only. Details: gograph help caches
  --no-refresh              Answer from a stale graph (with a warning) instead of
                             rebuilding it first (changed packages; recorded precision, tags
                             and excluded dirs). GOGRAPH_NO_REFRESH=1 sets this for every call.
                             Request only one of --json, --files-only, or --mermaid.
  --root <dir>               Use exactly this project (holds go.mod or .git; no parent search).
                             Other relative paths resolve from it.
  --optimize <mode>          speed, balanced (default) or memory; same answers;
                             GOGRAPH_OPTIMIZE. See gograph help memory
  --max-artifact-size <size> graph.json limit, 1MiB to 8GiB; also GOGRAPH_MAX_ARTIFACT_BYTES
  --timings                  Report each phase on stderr.
  -i, --intention <msg>      Explain the technical rationale for executing the command.
                             MANDATORY for all analytical commands when a session is active,
                             unless the session was created with -i (its default intention).

INDEXING
  build [path] [--precise] [--strict] [--force] [--tags=<tag[,tag...]>] [--exclude-dirs=<dir1,dir2>] [--memory-mode=low] [--max-memory=<size>]
                             Walk and parse a Go repository. Generates graph.json
                             and 9 targeted Markdown reports in .gograph/.
                             Adds .gograph/ to the Git repository root .gitignore
                             when available; outside Git, uses the target .gitignore.
                             If no files parse successfully, exits without replacing artifacts.
                             Parse failures and selection/security warnings are recorded
                             in graph.json build metadata and make status partial.
                             Run after any major code change. Default path: .
                             An unchanged graph (same source, build context and
                             precision) is kept without rewriting; --force rebuilds.
                             --precise adds type-checked CHA/SSA enrichment of repository
                             package bodies, without dependency-body call graphs. If enrichment fails, warns,
                             publishes the AST graph and records precise_fallback, unless
                             a fresh precise artifact from the same sources is retained.
                             Test resolution stays independent. Broken tests record
                             typed_partial without downgrading production precision.
                             Typed-only test targets are recomputed during reuse.
                             --strict requires --precise and exits non-zero when
                             enrichment fails, after safely publishing or retaining
                             the diagnostic artifact for inspection.
                             --tags selects a comma-separated tagged build context,
                             replacing GOFLAGS -tags; omission preserves GOFLAGS
                             and notes tags the replaced graph had.
                             --memory-mode=low is --optimize=memory; --max-memory=<size>
                             (e.g. 1GiB) sets a soft Go runtime memory target in it, not
                             an RSS cap: subprocesses can exceed it.
                             Artifacts over {{artifact-limit}} are rejected before allocation.
                             Inactive build-constrained files, cmd/go wildcard-excluded
                             directories, nested modules (even go.work members), generated
                             sources, go.mod ignore paths, AI worktrees, and Git-ignored
                             paths are automatically skipped. The path resolves to its
                             project root (nearest go.mod or non-empty .git).
                             Concurrent builds and shared caches: gograph help caches.
  stale [--tags=<tag[,tag...]>] [--exclude-dirs=<dir1,dir2>]
                             Check selected files, build context, and content digests.
                             Exit 0 when current, 2 when stale, and 1 on error;
                             text and --json report persisted/current, complete/partial,
                             and ast/precise/fallback graph state; --json uses the same exit contract.
                             Agents should run this before structural analysis.
                             Context changes name the differing inputs.
  stats                      Compact index health summary: schema version, build
                             timestamp, and counts of packages, files, symbols,
                             calls, imports, routes, SQL queries, env reads, and
                             test edges, flow functions, build completeness, analysis
                             precision (ast/precise/precise_fallback), test-call resolution
                             (ast_heuristic/typed_complete/typed_partial), parser reuse,
                             rebuilt-package count, parse failures, persisted source, and
                             freshness. JSON includes gograph.graph-state.v1. Zero
                             re-parsing — reads graph.json only.

WORKSPACES
  workspace build [path] [--refresh-members] [--tags=<tag[,tag...]>] [--memory-mode=low] [--max-memory=<size>]
                             Build the deterministic cross-repository overlay. By
                             default member repositories are read-only and must
                             already have complete, current graphs. The explicit
                             --refresh-members option may update member artifacts;
                             JSON reports planned, attempted, succeeded, and failed
                             mutations without implying cross-repository rollback.
                             Memory options match repository build and apply to each
                             refreshed member; max-memory remains a soft runtime memory target.
  workspace status [path] [--tags=<tag[,tag...]>]
                            Report member availability/freshness/capabilities and
                             overlay input/artifact fingerprints and verified per-scope
                             unresolved HTTP counts (not a freshness failure).
  workspace query [--scope id] [--workspace path] [--tags=<tag[,tag...]>] <term...>
                             Search symbols, packages, modules, HTTP contracts, and
                             unresolved HTTP diagnostics. Manifest http_clients maps
                             base expressions or env:KEY to logical authority_id.
  workspace path [--scope id] [--workspace path] [--tags=<tag[,tag...]>] [--include-possible] <from> <to>
                             Find the best ranked path in the virtual federated graph.
  workspace impact [--scope id] [--workspace path] [--tags=<tag[,tag...]>] [--include-possible] <target>
                             Find transitive cross-repository dependents.
                             Ambiguous/possible facts are excluded unless explicitly
                             included. Multiple scopes require --scope unless the
                             manifest defines default_scope.
  workspace mcp [path] [--tags=<tag[,tag...]>]
                            Serve workspace status, query, path, and impact tools.
                             These tools are read-only. Their JSON values exactly
                             match the corresponding CLI --json results object;
                             the CLI adds only its generic command envelope.
                             MCP tools: gograph_workspace_status,
                             gograph_workspace_query, gograph_workspace_path,
                             and gograph_workspace_impact.
                             CLI --json and MCP JSON have identical native values.

MACHINE VALIDATION
  version --json             Emit exactly one gograph.version.v1 JSON document.
  validate --repo PATH --binding-json JSON --json
                             Evaluate one strict gograph.binding.v1 structural predicate
                             against the existing persisted graph. Never rebuilds. Emits
                             one gograph.validation.v1 document and exits 0=pass,
                             1=evaluated fail, or 2=cannot_evaluate/invalid request.
                             V1 predicates: symbol_exists, package_imports,
                             call_edge_exists, type_implements, and the policy
                             predicates imports_only_from (package subject + allow),
                             callers_only_from (symbol subject + allow; precise) and
                             call_arg_constant (symbol subject + argument N, optional
                             forbidden_values; precise). allow lists package import
                             paths (prefix/... patterns) or repository files; tests are
                             skipped unless include_tests. Fails list every violating
                             file:line in evidence.matched_relations.

INSTALL DIAGNOSTICS
  doctor [--json]            Report installations plus the current repository graph's
                             freshness, analysis mode, capabilities, and diagnostic.
                             Reads executable versions from Go build metadata (never runs
                             them); --json emits gograph.doctor.v1; warnings do not fail it.

CLI / MCP TRANSPORT COVERAGE
  Project server             Every repository query, analysis, and workflow command
                             maps to gograph_<command>; contract maps to gograph_api,
                             boundaries --create to gograph_boundaries_create, and
                             session actions to gograph_session_create/end/audit/cleanup.
                             Total: 66 CLI-equivalent capabilities + 4 session tools.
  Workspace server           status, query, path, and impact map exactly to the four
                             gograph_workspace_* tools listed under WORKSPACES.
  CLI-only operations        build, validate, doctor, gate, snapshot,
                             add-claude-plugin, hook-guard, hook, project/workspace
                             MCP startup, workspace build/member refresh, and help.
                             The standalone version and whatsnew commands have no MCP tool;
                             gograph_capabilities reports the running server version.
                             CLI envelopes/flags and MCP typed content may differ, but
                             paired operations share their functional implementation.

AGENT WORKFLOW RULES (CRITICAL)
  1. BEFORE editing: ALWAYS run 'gograph plan <symbol>' to understand the impact,
     mapped tests, and execution risks (SQL/Env/Routes) of your target.
  2. AFTER editing: ALWAYS run 'gograph build . --precise' followed by 'gograph review --uncommitted'
     to verify test coverage, complexity, and that no unintended risks were introduced.

SEARCH & NAVIGATION
  explore <term...> [--compact|--deep] [--limit N] [--exact]
                             Bounded first-call discovery: ranked lexical matches plus
                             selected symbol node/source/callers/callees/tests and
                             exact identity-resolved transitive impact. Possible dispatch is excluded.
                             Reports selection basis, ambiguity,
                             complete totals, and truncated sections. Question-like
                             input is lexical, not model-interpreted. Standard defaults to
                             10 rows. --compact defaults to 5 and omits evidence bodies;
                             --deep defaults to 25 and adds bounded depth-3 exact callers/
                             callees, package context, and explanation. Explicit --limit
                             overrides mode defaults and clamps to 1-100; response modes
                             are mutually exclusive. --exact disables promotion
                             of a fuzzy lexical match into selected-symbol context.
  query <term...> [--no-tests] [--path DIR|FILE] [--package P]
                             Search across symbols, struct fields, packages, files, imports,
                             call sites, and HTTP route patterns. Case-insensitive, OR logic
                             across terms. Route paths match any parameter spelling
                             (:id, {id}, *id). A trailing directory argument (., .., or a
                             path with /) or --path selects another repository; a
                             --path file or subdirectory also keeps only results in it.
                             --package P (name, directory or import path) keeps results
                             in it. With --path or --package and no term, lists every
                             declaration there. Terms after -- may start with "-".
                             Receiver.Method matches those methods.
  strings <term...> [--no-tests] [--path DIR|FILE] [--package P]
                             Search Go string literals in indexed source files, with the
                             enclosing function. Use for raw route strings, URLs, SQL
                             fragments, and messages that are not symbols. Route-shaped
                             terms match any parameter spelling. On a stale graph it also
                             searches Go files added since the build and names indexed
                             files that were deleted or unreadable. --path FILE or a
                             subdirectory keeps only literals in it. Put -- before a
                             term that starts with "-" (strings -- --log-file).
                             Supports --json and --files-only.
  focus <package>           Show all symbols, imports, and call edges for one
                             package instead of reading its files.
  node <name>...             Show indexed AST metadata for symbols, packages, or files.
                             Constants show their declared value. An exact,
                             case-sensitive name selects only that declaration;
                             substring matching applies only when nothing matches.
  source <name> [name...]    Extract confined raw source for functions, methods,
                             structs, interfaces, types, variables, and constants.
                             Several selectors print each block; any selector that
                             fails makes the command fail with its reason.
                             Type.Field prints one struct field. path/file.go (or a bare
                             file.go one indexed file has) prints its outline with line
                             ranges; path/file.go:START-END a region, :LINE its declaration.
                             --lines START-END limits each declaration (or path/file.go) to
                             those lines; --head N prints the first N and names the rest.
                             Stale files are refused. An ambiguous name lists
                             each candidate's exact selector; --package P picks one.
                             An exact-case name wins over names differing only by case
                             (a case-only match gets a // note:); oversize refusals name a
                             range that fits. A method asked on the wrong receiver names
                             the receivers that declare it. A .go file build constraints
                             exclude is printed from disk; query and source find its
                             declarations, labelled inactive (no call graph).
                             Nested modules are named at build, not indexed.
  public <package>           List only the exported (public) API of a package.
  fields <struct>            List all fields and types of a struct.
  embeds <struct>            Find which structs embed the given struct.
  imports <pkg>              Find all files importing a given package path.
  mutate <field>             Find functions that mutate a specific struct field.
                             Use Type.Field to disambiguate fields with the same name.
                             Catches assignments, s.f++/s.f += 1, channel sends, and
                             mutating calls (atomic.*, sync.*, receiver-writing wrapper
                             methods; rows show "via <method>"). ++/+= and indirect
                             mutations need a --precise build.
  arity [--min 5]            Find functions with many arguments.
  skeleton [file...]         Each indexed file's (--file F = F) imports and API signatures;
                             omit file for the whole repository (signatures only).

CALL GRAPH
  callers <function> [--no-tests] [--depth N] [--exact]
                             Find functions that call a target function or interface
                             method; precise interface queries expand every recorded
                             implementation and return a shared source site once.
                             Matches whole identifiers (Validate never selects
                             ValidateAll); file selectors and IDs work on AST graphs.
                             An exact-case spelling selects only those declarations
                             (Memory.key never selects Memory.Key).
                             --depth 2-10 expands N hops up (callers-of-callers).
  callees <function> [--no-tests] [--depth N]    functions a target calls; --depth 2-10 expands N hops down
                             (callers and callees accept --max-depth as --depth).
  impact <name> [--exact-only] Full upstream blast radius (all transitive callers).
  impact --uncommitted [--exact-only]
                             Blast radius of all uncommitted modified symbols.
  impact --since <ref> [--exact-only]
                             Blast radius of all symbols changed since a git ref (e.g. main, HEAD~5).
                             --exact-only excludes every path depending on possible evidence.
                             <name> --calls F keeps the upstream functions that call F.
                             Mermaid uses dotted edges for possible paths; no silent hop cutoff.
  path <from> <to>           Best ranked call chain between two symbols.
                             For callers/callees/impact/path: the symbol argument can be a short
                             name ("Validate"), pkg.Name (package-level symbols only),
                             Recv.Method or (*Recv).Method, a file selector (dir/file.go:Name,
                             dir/file.go:Recv.Method, or file.go:Name by file name alone),
                             interface notation ("Repository.Delete" for callers), or a fully-qualified ID
                             ("pkg/path::(*S).Validate" — exact match, no same-name conflation).
                             callers/callees match exact spellings first and never also select
                             longer names; a short name with no exact match falls back to substring.
                             AST graphs also record each method call's lexically known receiver
                             type (receiver, typed params/vars, composite literals, struct fields,
                             T{}.M(), new(T).M(), x.(T).M()) and skip same-name methods of a known
                             other type or of a package outside the graph (bytes.Buffer); callers,
                             tests, plan and coverage use it. Unknown receivers stay candidates.
                             --precise improves resolution (chained calls, interface dispatch)
                             and drops func-field calls (d.start()) from method callers.
  trace <err_str>            Find the origin of an error and trace backwards to entry points.
  orphans                    Functions unreachable from runtime/test/route/public entry
                             points via BFS, including dead chains with internal callers.
                             Precise reachability traverses every interface target edge.

INTERFACES & TYPES
  implementers <interface> [--test-only]
                             Structs that implement the named interface (duck-typing).
                             Precise production results are merged with AST-discovered
                             test-file fakes because typed production loading excludes tests.
                             --test-only limits results to structs defined in test/mock files.
  interfaces <struct>        Interfaces satisfied by the named struct (duck-typing).
  constructors <struct>      Find factory functions returning the named struct.
  literals <struct> [--no-tests]  Find composite-literal sites (Foo{...}) for a struct.
                             Run before adding a required field to know every site that will break.
  returnusage <function>     Show how each caller uses the return value of a function.
                             Labels: discarded, assigned, partially_ignored, returned, passed.
                             Run before changing a return signature.
  usages <type> [--no-tests] Find every place a type is referenced in a function signature
                             (param or return type), struct field, interface method signature,
                             composite literal, type assertion or type switch case.
                             Run before changing an interface (full consumption blast radius).
                             A function or method has no usage rows; the empty answer says so
                             and names the gograph callers query that lists its calls.
  usages <Type.Field|Field>  Struct-field uses: declaration plus every read, write, address-of,
                             and keyed-literal site (field_read/field_write/field_address/
                             field_literal), attributed to the declaring struct, so promoted
                             fields resolve. A bare name covers every struct declaring it.
                             Typed rows need a precise build (production packages); AST graphs
                             return labelled name-only possible_field_use rows.
  schema <table>            Find structs mapped to a database table/schema via tags.
  globals <pkg|dir>          Find pkg-level vars, consts, and mutators. A term
                             with "/" (internal/app) selects that package path;
                             otherwise it matches package names.
  mocks <interface>          Alias for 'implementers --test-only'. Kept for compatibility.
  fixtures <pkg|dir>         Find test helper structs and functions in test files.

CODE QUALITY
  check [--config]           Run static policy checks using gograph/checks.json (committable),
                             else .gograph/checks.json; prints the policy files used.
  check --uncommitted        Run checks, including uncommitted code.
  check --since <ref|graph.json>
                             Run checks against a Git ref or saved graph baseline.
                             Saved graphs must be regular files inside the project
                             root, have no linked component, and carry the exact
                             current source-policy marker; serialized roots are ignored.
  gate                       Run CI/CD enforcement checks against a regular,
                             non-linked project-root .gograph.yml.
                             Fails before evaluation when graph.json is stale, then fails
                             if any configured threshold is violated.
                             Orphan/coupling deltas use the immediately preceding persisted
                             graph embedded automatically by publication; first build skips them.
  gate init                  Exclusively create a regular .gograph.yml template;
                             refuses links and existing entries.
  snapshot <subcmd>          Capture and diff architectural metrics (save, diff, list, drop).
                             Subcommands: save <name>, diff <name>, list, drop <name>.
                             Snapshot files/directories must be real repository entries.
  boundaries [--config PATH]  Verify package architecture constraints. The default policy file is
                             the committable gograph/boundaries.json, else the git-ignored
                             .gograph/boundaries.json; use --config PATH for another
                             repository-confined policy file. Prints the policy file used.
                             Reads the persisted graph; run stale/build before enforcement.
  boundaries --create [--config PATH]
                             Auto-generate a baseline gograph/boundaries.json from the current
                             repo; refuses linked output paths and overwrite.
  flow [term] [--source kind] [--sink kind] [--config path] [--no-tests] [--package path]... [--max-work N] [--context-depth N]
                             Find potential untrusted-data paths to SQL query text,
                             process execution, filesystem access, or outbound HTTP.
                             Sources: http_request, decoded_json, environment.
                             Sinks: sql_query, process_execution, filesystem, outbound_http.
                             A constant non-shell program (git, not sh) marks process
                             findings parameter_only, at most medium severity.
                             Tests are included by default; --no-tests excludes them.
                             --package limits analysis to import paths (prefix/... too).
                             Optional policy: gograph/flow.json, else .gograph/flow.json; changes apply without
                             rebuilding graph.json. Schema: {"sanitizers":[{"function":
                               "pkg.Clean","for":["filesystem"]},{"function":"pkg.Check",
                               "argument":0}],"sources":[{"function":"pkg.Read","kind":
                               "agent_output"}],"sinks":[{"function":"pkg.Write","kind":
                               "mcp_response","argument":1}]}; omit "for" for all sinks.
                             --context-depth N (default 3, max 16) call-site frames per value;
                             --max-work N overrides the size-derived work budget. An exhausted
                             budget prints INCOMPLETE with the functions that used the most
                             work, adds JSON completeness.top_functions, and exits 2.
  complexity [symbol] [--no-tests] [--top N] [--path DIR]
                             Cyclomatic complexity per function, highest first.
                             --no-tests drops _test.go functions, --path keeps one
                             directory subtree, --top keeps the N highest.
                             Filter by symbol name substring. Labels: LOW / MEDIUM /
                             HIGH / VERY HIGH (McCabe thresholds: 5 / 10 / 20), or
                             UNKNOWN with score -1 when source cannot be read or parsed safely.
  diagram [--group-by package|module|service|file] [--max-depth N] [--include-stdlib]
                             Architecture overview diagram in Mermaid format.
                             --group-by package (default): one node per import path.
                             --group-by module: collapse to top-level dir group
                               (internal, cmd, pkg…); external deps → module root.
                             --group-by service: two-segment groups (internal/auth,
                               cmd/server…) — between package and module granularity.
                             --group-by file: file → imported package edges.
                             --max-depth N: BFS N levels from entry packages (those
                               nothing else imports). 0 = unlimited (default).
                             Shorthand: gograph --mermaid (no subcommand).
  coupling [package] [--include-stdlib] [--internal-only]
                             Fan-in, fan-out, and instability per package.
                             Instability = FanOut / (FanIn + FanOut). Range [0,1].
                             By default excludes stdlib packages; --internal-only also
                             excludes third-party dependencies.
  context <symbol> [--limit N] [--exact]
                             Bundle node+source+callers+callees+tests+role in one call.
                             'role' is a lightweight architectural classification (HTTP handler,
                             data access, orchestrator, coordinator, utility, entry point, internal).
  context --uncommitted      Context for all uncommitted modified symbols in one call.
                             Replaces 5-8 sequential 'context <sym>' calls after 'plan --uncommitted'.
  explain <symbol>           LLM-ready architectural narrative for a symbol.
                             Combines callers (prod vs test), callees, complexity,
                             SQL, env, routes, concurrency, tests, interfaces and
                             a role classification in one text block.
                             Ambiguous names return sorted candidates, not an arbitrary narrative.
                             Select a canonical ID to request gograph.explain.v1 for one symbol.
  hotspot [--top N] [--include-tests] [--possible]
                             Rank functions by incoming call count (fan-in).
                             Default: --top 10, tests excluded; a dynamic call with
                             several possible targets (err.Error()) counts only with
                             --possible (stderr notes how many were skipped).
  summary                    Single-call codebase briefing: hotspots, coupling,
                             complexity, reachability-orphan count, and god objects.
  coverage <test> [--exact-only] [--package name]
                             Transitive product symbols statically attributed to one test.
                             Exact paths contain only resolved static calls; any parser/CHA
                             uncertainty degrades that symbol and its descendants to possible.
                             Ambiguous same-named tests require a stable ID. This is not
                             runtime or branch coverage proof.
  identity <symbol-or-stable-id> [--package name]
                             Print/re-resolve canonical module/package/receiver/name identity.
                             Stable across line shifts and file moves inside one package;
                             renames, receiver changes, and package/module moves change it.
  untested [--pkg name] [--top N] [--exclude glob]... [--wide] [--exclude-interface-methods] [--coverprofile file]
                             Called production functions with no exact transitive test path,
                             ranked none before possible, then by callers.
                             Excludes match repository-relative paths; prefix/** matches descendants.
                             --wide prints complete canonical stable IDs instead of truncating names.
                             --exclude-interface-methods skips Error/String/MarshalJSON-style
                             interface methods and reports the count. --coverprofile lists
                             functions a go test -coverprofile run never executed instead.
  endpoint <route>           Full vertical slice for one HTTP endpoint (depth 1-20; supports --mermaid).
                             Composes: route resolution + handler symbol +
                             full callee chain (BFS, default depth 5) + SQL
                             emitted + env vars read. [--depth N] [--json|--mermaid]
                             [--include-tests]
                             Input: route pattern ("POST /api/users"), path
                             fragment ("/users"), or handler symbol name.
                             Constant Gin/Echo/Fiber Group prefixes and Chi Route
                             closure prefixes are composed. Dynamic prefix expressions
                             remain unresolved; use the handler symbol in that case.
                             To find handler names: gograph routes [term] [--module MODULE]
  deps <pkg> [--transitive]  Direct import dependencies of a package.
                             Add --transitive for the full closure (BFS).
  dependents <pkg>           Packages that import the named package (inverse of deps).
                             Essential before any package-level refactor.
  changes                    Declaration-level changes since the trusted persisted graph.
                             Compares declaration fingerprints, not every symbol in an edited file.
                             Reuses recorded platform/build tags and rediscovers current
                             module ownership. Missing legacy selection is partial.
                             Package names distinguish test twins; repeated init declarations
                             and initialization-order changes are retained. Racing source
                             invalidates the result; retry on a stable checkout.
                             Removed declarations are deleted; existing but deselected files
                             are excluded. Unsafe paths and parse failures are diagnostics,
                             never proof of deletion. Legacy missing digests produce unknown.
  changes --git <ref>        Added, modified, and deleted declarations against a Git reference.
                             Builds a confined declaration baseline without compiling Go code.
                             With --rev R it compares <ref> with R's tree.
                             gograph.changes.v1 reports complete/partial/cannot_evaluate;
                             incomplete CLI evaluations exit 2. Ref must match [A-Za-z0-9._/\-~^]+.
                             Examples: --git main  --git HEAD~5  --git v1.4.50
  godobj [flags]             God-object struct candidates scored by method count,
                             field count, and outgoing calls.
                             Flags: --methods N  --fields N  --calls N  --top N
                             Defaults: --methods 5  --fields 8  --calls 15  --top 10
  plan <symbol> [--with-context]
                             Generate an operational change plan (callers, tests, risk profile)
                             before editing a symbol. --with-context bundles each inspect-first symbol.
                             A .go path plans its declarations; tests follow resolved IDs.
  plan --uncommitted [--with-context]
                             Generate a change plan for all currently uncommitted modified symbols.
  review <symbol>            Generate a post-edit final review report for a modified symbol.
  review --uncommitted       Generate a post-edit final review report for all uncommitted changes.
  review --since <ref>       Review every declaration changed after a Git ref (commits plus
                             uncommitted edits), e.g. review --since HEAD~1.
  risk <symbol>              Evaluate change risk profile (blast radius, complexity, test coverage, SQL/env).
  risk --uncommitted         Evaluate risk profile for all uncommitted changes.
  api --since <ref|graph.json>
                             Identify API/contract changes since a Git ref or saved graph baseline.
                             Saved graphs must be regular files inside the project
                             root, have no linked component, and carry the exact
                             current source-policy marker; serialized roots are ignored.
                             Run 'gograph build . --precise' before this for best results.

EXTRACTION
  routes [term] [--module MODULE] [--include-tests] [--limit N] [--cursor CURSOR]
                             Deterministic gograph.routes.v1 pages. Production routes
                             only by default; term matches method/path, handler, or file.
                             Module accepts an exact path/directory or unique basename.
                             The repository directory name selects a root module.
                             Defaults to 100 rows, maximum 200, with a 64 KiB result
                             budget. Reuse the same snapshot and filters with next_cursor to continue.
                             A refresh invalidates old cursors; restart without --cursor.
                             JSON mirrors pagination fields on the outer envelope.
                             --files-only follows all pages for a complete file census,
                             not a complete route-row dump.
                             Gin/Fiber use the final variadic argument as handler;
                             Echo uses the handler immediately after the path.
                             Unresolved factories remain marked dynamic.
  sql [term] [--table TABLE] [--verb VERB] [--access read|write|ddl] [--function NAME] [--module MODULE] [--no-tests] [--limit N] [--cursor CURSOR]
                             Deterministic gograph.sql.v1 pages of static PostgreSQL
                             statements. The positional term remains a case-insensitive
                             raw SQL substring. Repeat --table, --verb, or --access to
                             OR values within that category; categories AND-compose.
                             Table accepts table or schema.table. Verbs: SELECT, INSERT,
                             UPDATE, DELETE, MERGE, CREATE, ALTER, DROP, TRUNCATE.
                             Access: read, write, ddl. Rows classify as exact, partial, or
                             unknown. --function is a case-insensitive
                             enclosing-function substring. --module uses the same exact
                             path/directory and unique/root basename rules as routes.
                             Tests remain included for compatibility; --no-tests excludes
                             *_test.go. Defaults to 100 rows, maximum 200, within 64 KiB.
                             Reuse the same snapshot and filters with next_cursor to continue.
                             A refresh invalidates old cursors; restart without --cursor. JSON
                             mirrors total/returned/truncated/next_cursor on its envelope;
                             --files-only follows every page. Direct literals and statically
                             resolvable local or same-file package const/var declarations,
                             straight-line assignments,
                             and bounded string concatenations are indexed. PostgreSQL CTEs resolve to
                             their actual operation; data-modifying CTEs elevate access and
                             retain write tables; ON CONFLICT remains INSERT. Dynamic
                             or unsupported SQL is not invented and classification status
                             is exact, partial, or unknown.
  httpcalls [term]           net/http Get/Post/PostForm/Head and possible request construction
                             (NewRequest/NewRequestWithContext). Filter by method, URL,
                             base expression, or function. Static constants and bounded
                             base + suffix expressions are recorded. Runtime environment
                             values are never read; workspace http_clients supplies explicit
                             authority mappings. Client receiver methods and arbitrary
                             URL builders are not inferred. Construction is not dispatch proof.
  errorflow <term> [--no-tests]
                             Trace likely error paths up to entry points (AST heuristic, NO SSA).
                             --no-tests excludes test-file references from related-test collection.
                             Precise: lists functions referencing an error constant.
  trace <term> [--no-tests]  Alias for errorflow. Kept for compatibility.
  errors [term] [--no-tests] errors.New/fmt.Errorf/sentinel/panic sites mapped to source.
  envs [term]                Every os.Getenv / os.LookupEnv / supported Viper Get* read.
  concurrency [term]         Goroutines (go, WaitGroup.Go), channel sends, typed Mutex/
                             RWMutex/WaitGroup/Once calls (TryLock too; no receives or
                             selects); --no-tests drops test files.
  concurrency --locks <function>
                             Lock scopes in one function, parsed now: each Lock, RLock,
                             TryLock or one-level indexed helper (lock(&m.mu), m.lock()),
                             its release (unlock lines or helper, deferred, or none) and
                             the calls in between (lexical; not after an unlock in its block).
  tests [symbol] [--transitive] [--exact-only] [--package name] [--max-depth N] [--limit N] [--cursor T] [--uncommitted|--since <ref>] [--format run|go-test] [--skip-passed] [--run [--max-time D] [--stop-on-fail]]
  tests --record <go-test-json-file|-> [--go-flags '<flags>'] [--input <path>]... [--trust-env]
                             Which tests to run for a symbol or a change. Direct attributed
                             test calls by default. --transitive requires one product symbol
                             and returns gograph.tests.v1: a summary of every reaching test
                             by depth and exact/possible resolution, then one page (default
                             50, --limit 0 for all, --cursor for the next) sorted nearest
                             first, with depth and stable-ID path. --max-depth N keeps tests
                             whose shortest path is at most N calls (also for selections).
                             --uncommitted, --since <ref>, or --format select every test that
                             reaches the changed (or named) symbols (several may be named:
                             one graph load, one merged selection) and print, per package,
                             an anchored -run pattern (gograph.test_selection.v1 with --json);
                             --format go-test prints one runnable go test line per package,
                             with the graph's -tags. A test function name selects that
                             test, Test/sub one t.Run subtest; a _test.go helper selects
                             the tests reaching it. A type, variable or constant selects the tests of the
                             functions that use it (methods, signatures, literals, precise
                             field/variable uses; variables and constants need --precise).
                             A change reaching a main package's main adds its tests that
                             start a process (exec.Command), as possible.
                             --exact-only drops possible paths. --package takes a Go package
                             name or import path; with --uncommitted or --since it keeps the
                             selected tests of that package; --path F only the changes in F.
                             A declaration the change deleted selects the tests that reached
                             it in the compared revision.
                             Notes on stderr count tests reached only through over 3 calls
                             or possible paths, and places gograph cannot follow. Status
                             partial: code outside the repository may call a changed
                             method, so tests may be missing.
                             Direct lookup accepts Receiver.Method, (*T).M, stable IDs and
                             pkg::Name; when it finds none, it counts the reaching tests.
                             Test memory (skip tests that passed on identical inputs, in
                             any worktree): gograph tests --uncommitted --skip-passed --run
                             --skip-passed drops passed tests; --run runs the rest with go
                             test -json, records each package as it finishes, exits 1 when
                             go test fails; --max-time D and --stop-on-fail stop it early.
                             --go-flags '-race' --input <path> --trust-env are part of the
                             key: use the same values every time. --record <file|-> stores
                             a go test -json run gograph did not start. Each refusal line
                             names its fix. Full reference: gograph help test-memory
  coverage <test> [--exact-only] [--package name]
                             Reverse test attribution with exact/possible transitive paths.
  uncovered --uncommitted|--since <ref> --coverprofile <file>
                             Changed lines of non-test Go files that a go test
                             -coverprofile run (merged profiles allowed) never
                             executed, as exact line ranges (gograph.uncovered.v1).
  identity <symbol-or-stable-id> [--package name]
                             Resolve canonical stable symbol identity and current location.

AGENT INTEGRATION
  capabilities               Token-optimized cheat sheet for AI agents. Run this
                             first so the agent knows how to use gograph. Its MCP
                             counterpart also reports the running server version.
  wiki [--output <dir>]      Generate llm-wiki/ — machine-first markdown pages
                             from the static graph. Covers: overview, architecture,
                             hotspots, routes, env, errors, concurrency, api-surface,
                             and one file per internal package. Run once per session
                             for zero-cost orientation. Default: ./llm-wiki/.
                             Relative output is anchored to the graph root and rejects
                             linked components. Absolute output explicitly selects a
                             real local directory; generated paths stay beneath it.
                             Add llm-wiki/ to .gitignore.
                             Obsolete generator-owned package pages are removed;
                             custom pages and packages/README.md are preserved.
  doc <pkg[.Symbol]>         Run 'go doc' for a stdlib or third-party package/symbol.
                             No graph required. Rejects filesystem-shaped queries and
                             source-tree links across the selected root plus its effective module
                             root, or the workspace root and member trees (.git/.gograph excluded);
                             validates regular Go tool metadata and workspace members confined
                             beneath the workspace; dependency
                             resolution follows the user's Go environment.
  mcp [path] [--persist-refresh] [--tags=<tag[,tag...]>] [--exclude-dirs=<dir1,dir2>] [--memory-mode=low] [--max-memory=<size>] [--tools core|all]
                             Start a Model Context Protocol server over stdio.
                             --tools core lists 17 tools plus gograph_call, which lists,
                             describes and runs the rest (about a third of the schema).
                             Exposes graph queries as native tools for AI clients;
                             adopts newer precise graphs and reports every served graph as
                             persisted/in-memory, current/stale, complete/partial, and
                             ast/precise/fallback in MCP metadata and structured content.
                             Failed enrichment may serve a marked in-memory fallback; an
                             ordinary refresh failure may serve the last trusted stale graph.
                             Build-context mismatches still fail closed.
                             Requests pin immutable graph snapshots; only refresh is serialized
                             (details: docs/query-contracts.md).
                             --persist-refresh is opt-in and publishes the latest successful
                             refresh to .gograph; it is not a multi-branch graph cache.
                             Memory options apply the same low-memory policy to startup
                             analysis and later MCP refreshes; capabilities reports it.
                             Refresh remains bound to the startup Go environment;
                             a graph built under a different GOWORK/build context is
                             diagnosed as stale instead of silently served.
  session <action> [word]    Manage telemetry & audit sessions. Actions:
                             - create [unique_word] [-i "<task>"]: Starts an audit session;
                               -i sets the default intention. The word keeps [A-Za-z0-9_].
                             - end: Ends the active session.
                             - audit [session_id|word]: Audits and scores agent compliance &
                               success; a creation word grades all its sessions together.
                             - cleanup: Ends stale sessions of other callers, then moves
                               inactive session logs into .gograph/_to_delete/<time>/.
                             Session IDs and regular files are confined beneath the
                             project's real .gograph/sessions directory. The project
                             root is the nearest directory with .git or go.mod; an
                             ancestor .gograph above it is never used.
                             Select your session with --session-id ID or GOGRAPH_SESSION=ID.
                             Owners keep intention and audit rules; unselected readers
                             neither require intentions nor enter another caller's audit.
                             Other callers' writes/end/cleanup refuse, naming the session.
                             Independent callers may each create a session concurrently.
                             NOTE: MCP gograph_plan/gograph_review calls are now
                             counted correctly in audit totals.
  add-claude-plugin          Install gograph as a Claude MCP plugin. Also injects
                             CLAUDE.md steering rules and registers the PreToolUse
                             hook "gograph hook --agent claude" for Bash in
                             settings.json, replacing the former gograph-guard.sh
                             entry.
                             Claude Code MCP registration still requires the printed
                             'claude mcp add' command. Partial installation exits non-zero.
  hook-guard [rules] [--ask] PreToolUse hook for Claude Code, Codex and Antigravity.
                             Reads the agent's tool-call JSON from stdin (format is
                             detected); blocks grep/rg on Go symbols only when a
                             searched path belongs to a repository with a .gograph
                             index, then suggests the equivalent gograph command.
                             Opt-in rules, each applied only inside such a repository:
                               --deny-go-writes     text tools editing .go files
                                                    (sed -i, perl -i, awk -i inplace,
                                                    redirect/tee from echo, printf,
                                                    cat, heredoc, sed, awk ...); mv,
                                                    cp and program output allowed;
                                                    "# gograph-cannot: <reason>" allows
                               --deny-region-reads  cat/head/tail/sed/awk/perl -n of
                                                    .go files; counts, checksums,
                                                    git show/diff and a reason
                                                    comment stay allowed; not
                                                    applied to Codex (no read tool)
                               --require-reason     Go text searches need a
                                                    "# gograph-cannot: <reason>" comment
                               --require-session    .go edits need an open gograph
                                                    session
                               --strict             all four
                             --ask: ask the user instead of denying (Claude Code,
                             Antigravity); Codex cannot ask, so it still denies.
                             Claude Code/Codex: exit 0 = allow, exit 2 = block
                             (reason on stderr); ask = JSON on stdout. Antigravity:
                             exit 0 with {"decision":"allow"|"deny"|"ask"} on stdout.
                             Not intended for direct human use.
  hook [--agent A] [rules]   PreToolUse hook that steers Go navigation to gograph
                             for Claude Code (claude, default), Codex (codex),
                             opencode (opencode) and Antigravity (agy). Reads the
                             agent's tool-call JSON from stdin. Inside a repository
                             with a .gograph index it denies Go symbol searches,
                             and region reads of .go files (cat/head/sed/awk ...)
                             and Go text searches without a
                             "# gograph-cannot: <reason>" comment. It also judges
                             commands inside loops, sh -c, eval, xargs, find -exec,
                             shell heredocs and python/perl/ruby shell calls. Editing
                             is not checked unless asked:
                               --deny-go-writes   text tools editing .go files
                                                  (sed -i, redirects from echo/cat;
                                                  mv, cp and program output are
                                                  allowed; a reason comment allows)
                               --require-session  .go edits/writes/patches need an
                                                  open gograph session
                             A shell call whose input cannot be read is denied (a
                             write call too, under an editing rule); an unknown
                             read-only tool is allowed. An unknown --agent exits 2.
                             --record DIR: write the raw input to
                             DIR/<agent>-<time>.json (dir 0700, file 0600, strings
                             cut to 4 KiB) and allow the call.
                             --selftest DIR: replay DIR/verdicts.tsv
                             (<agent>/<file>, allow|deny, optional reason text).
                             --help prints each agent's registration.
                             Not intended for direct human use.

OTHER
  doctor [--json]            Diagnose duplicate or shadowed gograph installations.
  version, -v                Print version; add --json for gograph.version.v1.
  whatsnew [--since vX.Y.Z]  Release notes shipped with this binary: the running release,
                             or for a development build the unreleased changes and the
                             latest release; --since lists every newer release
                             (gograph.whatsnew.v1 with --json).
  help, -h                   Show this help.

OUTPUTS (after 'build')
  .gograph/graph.json        Machine-readable graph (JSON), committed by rename, plus graph.meta.json
  .gograph/GRAPH_REPORT.md   Master index report.
  .gograph/graph-symbols.md  .gograph/graph-routes.md
  .gograph/graph-sql.md      .gograph/graph-concurrency.md
  .gograph/graph-tests.md    .gograph/graph-deps.md
  .gograph/graph-errors.md   .gograph/graph-config.md
  .gitignore                 Appends .gograph/ at Git repository root when available.
`

func printHelp() {
	// The task index comes right after the title so readers that stop after
	// the first screen still see which command answers which job.
	title, rest, _ := strings.Cut(renderedHelpText(), "\n\n")
	fmt.Print(title + "\n\n" + search.TaskIndexText() + rest)
	printExcludeDirsHelp("")
	printListPaginationHelp("")
	fmt.Println("\nCHANGE SELECTION\n  " + search.CurrentChangeSelectionContract)
}

func renderedHelpText() string {
	return strings.ReplaceAll(helpText, "{{artifact-limit}}", graph.ArtifactLimitPhrase())
}

// helpDescColumn is where descriptions start in helpText command entries.
const helpDescColumn = 29

func printCommandHelp(cmd string) {
	defer fmt.Println("\nCALLER SESSION\n  --session-id ID or GOGRAPH_SESSION selects the session printed by create.\n  Without a selector, the repository's only active session is used when this host's CLI created it.\n  Sessions idle past GOGRAPH_SESSION_IDLE_LIMIT (default 2h) are ended as abandoned by the next command.\n  Selected analytical calls require --intention; unselected readers are not logged.\n  Writes refuse while another caller owns an active session.")
	defer printExcludeDirsHelp(cmd)
	lines := strings.Split(renderedHelpText(), "\n")
	found := false
	entry := func(line string) bool {
		return strings.HasPrefix(line, "  "+cmd) && (len(line) == len("  "+cmd) || line[len("  "+cmd)] == ' ' || line[len("  "+cmd)] == '[')
	}
	// usageOpen: a usage line was printed and its description has not
	// started, so a following form of the command joins the same USAGE.
	usageOpen := false
	for _, line := range lines {
		if found && entry(line) {
			if usageOpen && !strings.Contains(strings.TrimSpace(line), "   ") {
				fmt.Printf("  gograph %s\n", strings.TrimSpace(line))
				continue
			}
			// A second form of the same command, such as
			// "concurrency --locks <function>", gets its own usage block.
			if usageOpen {
				fmt.Println("\nDESCRIPTION")
			}
			fmt.Println()
			found, usageOpen = false, false
		}
		if !found && entry(line) {
			found = true
			fmt.Println("USAGE")
			descStart := strings.Index(line[2:], "  ")
			if descStart == -1 && len(line) > helpDescColumn && line[helpDescColumn-1] == ' ' && !strings.ContainsRune(" [-<", rune(line[helpDescColumn])) {
				// A long usage separated from its description by one space.
				descStart = helpDescColumn - 3
			}
			if descStart != -1 {
				usagePart := line[2 : 2+descStart]
				descPart := strings.TrimSpace(line[2+descStart:])
				fmt.Printf("  gograph %s\n\nDESCRIPTION\n  %s\n", strings.TrimSpace(usagePart), descPart)
			} else {
				fmt.Printf("  gograph %s\n", strings.TrimSpace(line))
				usageOpen = true
			}
		} else if found {
			if usageOpen {
				fmt.Println("\nDESCRIPTION")
				usageOpen = false
			}
			if strings.HasPrefix(line, strings.Repeat(" ", helpDescColumn)) {
				// Keep nested option lists indented relative to the description.
				fmt.Printf("  %s\n", strings.TrimRight(line[helpDescColumn:], " "))
			} else if strings.HasPrefix(line, "    ") {
				fmt.Printf("  %s\n", strings.TrimSpace(line))
			} else {
				break
			}
		}
	}
	if !found {
		printHelp()
	} else {
		printListPaginationHelp(cmd)
		switch cmd {
		case "impact", "context", "plan", "review", "risk", "check", "changes":
			fmt.Println("\nCHANGE SELECTION\n  " + search.CurrentChangeSelectionContract)
		}
	}
}

func setFlowOption(options *search.FlowOptions, name, value string) error {
	switch name {
	case "--source":
		options.Source = value
	case "--sink":
		options.Sink = value
	case "--config":
		options.ConfigPath = value
	case "--max-work", "--context-depth":
		number, err := strconv.Atoi(value)
		if err != nil || number < 1 {
			return fmt.Errorf("%s requires a positive integer", name)
		}
		if name == "--max-work" {
			options.MaxWork = number
		} else {
			options.ContextDepth = number
		}
	}
	return nil
}

func runFlow(args []string) int {
	options := search.FlowOptions{IncludeTests: true}
	usage := "usage: gograph flow [term] [--source http_request|decoded_json|environment|<custom>] [--sink sql_query|process_execution|filesystem|outbound_http|<custom>] [--config path] [--no-tests] [--package path[/...]]... [--max-work N] [--context-depth N]"
	fail := func(message string) int {
		return failCommand("flow", message)
	}

	for index := 0; index < len(args); index++ {
		argument := args[index]
		switch argument {
		case "--no-tests":
			options.IncludeTests = false
		case "--package":
			if index+1 >= len(args) || args[index+1] == "" || strings.HasPrefix(args[index+1], "-") {
				return fail("--package requires an import path or prefix/...\n" + usage)
			}
			index++
			options.Packages = append(options.Packages, args[index])
		case "--source", "--sink", "--config", "--max-work", "--context-depth":
			if index+1 >= len(args) {
				return fail(fmt.Sprintf("%s requires a value\n%s", argument, usage))
			}
			index++
			if err := setFlowOption(&options, argument, args[index]); err != nil {
				return fail(err.Error() + "\n" + usage)
			}
		default:
			if name, value, ok := strings.Cut(argument, "="); ok && (name == "--max-work" || name == "--context-depth") {
				if err := setFlowOption(&options, name, value); err != nil {
					return fail(err.Error() + "\n" + usage)
				}
				continue
			}
			switch {
			case strings.HasPrefix(argument, "--source="):
				options.Source = strings.TrimPrefix(argument, "--source=")
			case strings.HasPrefix(argument, "--sink="):
				options.Sink = strings.TrimPrefix(argument, "--sink=")
			case strings.HasPrefix(argument, "--config="):
				options.ConfigPath = strings.TrimPrefix(argument, "--config=")
			case strings.HasPrefix(argument, "-"):
				return fail(fmt.Sprintf("unknown flow flag: %s\n%s", argument, usage))
			case options.Term == "":
				options.Term = argument
			default:
				return fail(usage)
			}
		}
	}

	g, err := loadGraph(".")
	if err != nil {
		return fail(err.Error())
	}
	report, err := search.FlowWithReport(g, options)
	if err != nil {
		return fail(err.Error())
	}
	results := report.Results
	incomplete := !report.Completeness.Complete
	if jsonMode {
		envelope := okEnvelope("flow", options.Term, results, len(results))
		envelope.Completeness = report.Completeness
		envelope.Summary = map[string]string{"policy_path": report.PolicyPath}
		code := PrintJSON(envelope)
		if code == 0 && incomplete {
			return exitStale
		}
		return code
	}
	if incomplete {
		fmt.Fprintln(os.Stderr, "WARNING: "+report.Completeness.Reason)
		if !filesOnlyMode {
			defer func() {
				fmt.Println("INCOMPLETE: " + report.Completeness.Reason)
				if len(report.Completeness.TopFunctions) > 0 {
					fmt.Println("Most propagation work:")
					for _, share := range report.Completeness.TopFunctions {
						fmt.Printf("  %10d  %s  (%s)\n", share.Work, share.Function, share.File)
					}
				}
			}()
		}
	}
	exit := func() int {
		if incomplete {
			return exitStale
		}
		return 0
	}
	if filesOnlyMode {
		seen := make(map[string]bool)
		for _, result := range results {
			for _, path := range []string{result.Source.File, result.Sink.File} {
				if path != "" && !seen[path] {
					fmt.Println(path)
					seen[path] = true
				}
			}
		}
		return exit()
	}
	if report.PolicyPath != "" {
		fmt.Printf("policy: %s\n", report.PolicyPath)
	}
	if len(results) == 0 {
		fmt.Println("No potential untrusted-data flows found.")
		return exit()
	}

	fmt.Printf("Potential security flows (%d):\n\n", len(results))
	for _, result := range results {
		fmt.Println(result.String())
		for _, step := range result.Path {
			fmt.Printf("  %-13s %s: %s  (%s:%d)\n", step.Kind, step.Function, step.Detail, step.File, step.Line)
		}
		fmt.Println()
	}
	return exit()
}

// runPath finds the best ranked call chain between two symbols.
func runPath(args []string) int {
	if len(args) != 2 || args[0] == "" || args[1] == "" || strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[1], "-") {
		return failCommand("path", "usage: gograph path <from-symbol> <to-symbol>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("path", err.Error())
	}
	chain := search.Path(g, args[0], args[1], true)
	if len(chain) == 0 {
		if jsonMode {
			return PrintJSON(okEnvelope("path", args[0]+" -> "+args[1], nil, 0))
		}
		if filesOnlyMode {
			return 0
		}
		fmt.Printf("No call path found from %q to %q.\n", args[0], args[1])
		return 0
	}
	if jsonMode {
		return PrintJSON(okEnvelope("path", args[0]+" -> "+args[1], chain, len(chain)))
	}
	if mermaidMode {
		fmt.Println(search.PathToMermaid(chain))
		return 0
	}
	fmt.Printf("Call path: %s → %s\n", args[0], args[1])
	for i, step := range chain {
		fmt.Printf("  %d. %s\n", i+1, step.String())
	}
	return 0
}

// runStale checks whether graph.json is out of date relative to source files.
func runStale(rawArgs []string) int {
	var buildTags []string
	var excludeDirs []string
	for index := 0; index < len(rawArgs); index++ {
		if handled, end, err := parseExcludeDirsOption(rawArgs, index, &excludeDirs); handled {
			if err != nil {
				return failCommandf("stale", "invalid exclusions: %v", err)
			}
			index = end
			continue
		}
		handled, consumedThrough, err := parseBuildTagsOption(rawArgs, index, &buildTags)
		if err != nil {
			return failCommandf("stale", "invalid build tags: %v", err)
		}
		if !handled {
			return failCommand("stale", "usage: gograph stale [--tags=integration] [--exclude-dirs=dir1,dir2]")
		}
		index = consumedThrough
	}
	normalizedTags, err := buildctx.NormalizeBuildTags(buildTags)
	if err != nil {
		return failCommandf("stale", "invalid --tags: %v", err)
	}
	g := loadGraphFiles(".")
	if g == nil {
		if g, err = loadQueryGraph(); err != nil {
			return failCommand("stale", err.Error())
		}
	}
	sr := loadedGraphStale(g)
	if len(normalizedTags) > 0 || len(excludeDirs) > 0 {
		if len(excludeDirs) == 0 && g.Build != nil && g.Build.Selection != nil {
			excludeDirs = g.Build.Selection.ExcludeDirs
		}
		config, _ := resolveBuildConfigWithTags(graphRoot(g), normalizedTags, excludeDirs)
		sr = search.StaleWithConfig(g, graphRoot(g), config)
	}
	state := graphstate.ManualPersisted(g, sr.IsStale)
	if jsonMode {
		envelope := okEnvelope("stale", "", sr, sr.ChangeCount())
		envelope.GraphState = &state
		return staleJSONExitCode(
			PrintJSON(envelope),
			sr.IsStale,
		)
	}
	fmt.Printf("Graph state: source=%s freshness=%s completeness=%s precision=%s.\n", state.Source, state.Freshness, state.Completeness, state.Precision)
	if !sr.IsStale {
		fmt.Printf("Graph is up to date (generated: %s).\n", sr.GraphAge)
		return exitSuccess
	}
	fmt.Printf("Graph is STALE (generated: %s).\n", sr.GraphAge)
	if sr.BuildContextChanged {
		fmt.Println("  effective Go build context changed" + contextChangesSuffix(sr.BuildContextChanges))
	}
	if len(sr.ChangedFiles) > 0 {
		fmt.Printf("  %d selected file(s) changed:\n", len(sr.ChangedFiles))
		for _, f := range sr.ChangedFiles {
			fmt.Printf("    %s\n", f)
		}
	}
	if len(sr.InactiveFilesChanged) > 0 {
		fmt.Printf("  %d file(s) excluded by build constraints changed (their declarations are indexed by name):\n", len(sr.InactiveFilesChanged))
		for _, f := range sr.InactiveFilesChanged {
			fmt.Printf("    %s\n", f)
		}
	}
	fmt.Println("Run `gograph build .` to refresh.")
	return exitStale
}

func staleJSONExitCode(printCode int, isStale bool) int {
	if printCode != exitSuccess {
		return exitError
	}
	if isStale {
		return exitStale
	}
	return exitSuccess
}

func runStats() int {
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("stats", err.Error())
	}
	st := search.Stats(g)
	freshness := search.StaleForQuery(g, graphRoot(g), queryBuildTags)
	state := graphstate.ManualPersisted(g, freshness.IsStale)
	if jsonMode {
		envelope := okEnvelope("stats", "", st, 1)
		envelope.GraphState = &state
		return PrintJSON(envelope)
	}
	fmt.Printf("schema_version : %s\n", st.SchemaVersion)
	fmt.Printf("artifact_source: %s\n", state.Source)
	fmt.Printf("freshness      : %s\n", state.Freshness)
	fmt.Printf("generated_at   : %s\n", st.GeneratedAt)
	fmt.Printf("precision      : %s\n", st.Precision)
	fmt.Printf("test_resolution: %s\n", st.TestCallResolution)
	fmt.Printf("packages       : %d\n", st.Packages)
	fmt.Printf("files          : %d\n", st.Files)
	fmt.Printf("symbols        : %d\n", st.Symbols)
	fmt.Printf("calls          : %d\n", st.Calls)
	fmt.Printf("imports        : %d\n", st.Imports)
	fmt.Printf("routes         : %d\n", st.Routes)
	fmt.Printf("sqls           : %d\n", st.SQLs)
	fmt.Printf("env_reads      : %d\n", st.EnvReads)
	fmt.Printf("test_edges     : %d\n", st.TestEdges)
	fmt.Printf("flow_functions : %d\n", st.FlowFunctions)
	fmt.Printf("build_status   : %s\n", st.BuildStatus)
	if st.BuildStatus != "unknown" {
		fmt.Printf("parsed_files   : %d/%d\n", st.ParsedFiles, st.ScannedFiles)
		fmt.Printf("reused_files   : %d\n", st.ReusedFiles)
		fmt.Printf("rebuilt_pkgs   : %d\n", st.RebuiltPackages)
		fmt.Printf("parse_failures : %d\n", st.ParseFailures)
	}
	return 0
}

// runOrphans uses reachability analysis to find truly unreachable symbols.
func runOrphans() int {
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("orphans", err.Error())
	}
	results := search.ReachableOrphans(g)
	return printResults("orphans", "", results, "No unreachable symbols found.")
}

// runGodObj detects god-object struct candidates using configurable thresholds.
// Flags: --methods N, --fields N, --calls N, --top N
func runGodObj(args []string) int {
	p := search.DefaultGodObjectParams()

	// Parse --key value pairs manually (no external flag lib).
	for i := 0; i < len(args); i++ {
		flag := args[i]
		switch flag {
		case "--methods":
		case "--fields":
		case "--calls":
		case "--top":
		default:
			return failCommandf("godobj", "unknown flag: %s", flag)
		}
		value, err := parseIntegerFlag(args, &i)
		if err != nil {
			return failCommand("godobj", err.Error())
		}
		switch flag {
		case "--methods":
			p.MinMethods = value
		case "--fields":
			p.MinFields = value
		case "--calls":
			p.MinCalls = value
		case "--top":
			p.Top = value
		}
	}

	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("godobj", err.Error())
	}

	candidates := search.GodObjects(g, p)
	if jsonMode {
		return PrintJSON(okEnvelope("godobj", "", candidates, len(candidates)))
	}
	if len(candidates) == 0 {
		fmt.Printf("No god-object candidates found (methods>%d, fields>%d, calls>%d).\n",
			p.MinMethods, p.MinFields, p.MinCalls)
		return 0
	}

	fmt.Printf("God Object Candidates (methods>%d, fields>%d, calls>%d):\n\n",
		p.MinMethods, p.MinFields, p.MinCalls)
	for _, c := range candidates {
		fmt.Printf("[%-8s] %s — %d methods, %d fields, %d outgoing calls  (%s:%d)\n",
			c.Severity, c.Name, c.MethodCount, c.FieldCount, c.OutgoingCalls, c.File, c.Line)
	}
	return 0
}

func runArity(args []string) int {
	minArgs := 5
	for i := 0; i < len(args); i++ {
		if args[i] != "--min" {
			return failCommandf("arity", "unknown argument: %s", args[i])
		}
		value, err := parseIntegerFlag(args, &i)
		if err != nil {
			return failCommand("arity", err.Error())
		}
		minArgs = value
	}

	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("arity", err.Error())
	}
	results := search.Arity(g, minArgs)
	if jsonMode {
		return PrintJSON(okEnvelope("arity", "", results, len(results)))
	}

	if len(results) == 0 {
		fmt.Printf("No functions found with >= %d arguments.\n", minArgs)
		return 0
	}

	fmt.Printf("Functions with %d+ arguments:\n", minArgs)
	for _, r := range results {
		fmt.Printf("  %s (%s:%d) - %s\n", r.Name, r.File, r.Line, r.Detail)
	}
	return 0
}

// runComplexity estimates cyclomatic complexity for matching functions.
func runComplexity(args []string) int {
	usage := "usage: gograph complexity [symbol] [--no-tests] [--top N] [--path DIR]"
	filter := search.ComplexityFilter{}
	var targets []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--no-tests":
			filter.NoTests = true
		case "--top":
			value, err := parseIntegerFlag(args, &i)
			if err != nil || value < 0 {
				return failCommand("complexity", "--top requires a non-negative integer\n"+usage)
			}
			filter.Top = value
		case "--path":
			if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
				return failCommand("complexity", "--path requires a repository-relative directory\n"+usage)
			}
			i++
			filter.Path = args[i]
		default:
			if strings.HasPrefix(args[i], "-") {
				return failCommandf("complexity", "unknown flag: %s\n%s", args[i], usage)
			}
			targets = append(targets, args[i])
		}
	}
	if len(targets) > 1 {
		return failCommand("complexity", usage)
	}
	term := ""
	if len(targets) > 0 {
		term = targets[0]
	}
	g, err := loadGraphWithout(".", sectionFlowFunctions, sectionFieldUses, sectionTestEdges, sectionVariableUses, sectionCalls)
	if err != nil {
		return failCommand("complexity", err.Error())
	}
	results := search.FilterComplexity(search.Complexity(g, term), filter)
	if jsonMode {
		return PrintJSON(okEnvelope("complexity", term, results, len(results)))
	}
	if len(results) == 0 {
		if term != "" {
			fmt.Printf("No functions found matching %q.\n", term)
		} else {
			fmt.Println("No functions found in graph.")
		}
		return 0
	}
	fmt.Printf("Cyclomatic Complexity (sorted highest first):\n\n")
	for _, r := range results {
		fmt.Printf("[%-9s] score=%-4d %s  (%s:%d)\n",
			r.Label, r.Score, r.Symbol, r.File, r.Line)
	}
	return 0
}

// runCoupling shows package fan-in, fan-out, and instability metrics.
func runCoupling(args []string) int {
	term := ""
	opts := search.CouplingOptions{}
	internalOnly := false
	for _, a := range args {
		switch a {
		case "--include-stdlib":
			// Keep stdlib packages in the report. Default is to exclude
			// them — users asking about *their* code's coupling almost
			// never care about fmt/strings/etc. coupling.
			opts.IncludeStdlib = true
		case "--internal-only":
			internalOnly = true
		default:
			if strings.HasPrefix(a, "-") {
				return failCommandf("coupling", "unknown flag: %s", a)
			}
			if term != "" {
				return failCommandf("coupling", "unexpected argument: %s", a)
			}
			term = a
		}
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("coupling", err.Error())
	}
	if internalOnly {
		opts.ModuleOnly = search.ReadModulePath(graphRoot(g))
	}
	results := search.Coupling(g, term, opts)
	if jsonMode {
		return PrintJSON(okEnvelope("coupling", term, results, len(results)))
	}
	if mermaidMode {
		fmt.Println(search.CouplingToMermaid(g, term, opts))
		return 0
	}
	if len(results) == 0 {
		if term != "" {
			fmt.Printf("No packages found matching %q.\n", term)
		} else {
			fmt.Println("No package import edges found in graph.")
		}
		return 0
	}
	fmt.Printf("Package Coupling (sorted by instability, highest first):\n\n")
	fmt.Printf("%-55s  %6s  %6s  %s\n", "Package", "FanOut", "FanIn", "Instability")
	fmt.Printf("%s\n", strings.Repeat("-", 82))
	for _, r := range results {
		instStr := fmt.Sprintf("%.2f", r.Instability)
		if r.Instability < 0 {
			instStr = "n/a"
		}
		fmt.Printf("%-55s  %6d  %6d  %s\n", r.Package, r.FanOut, r.FanIn, instStr)
	}
	return 0
}

// runDiagram generates a high-level architecture overview diagram of the repository.
func runDiagram(args []string) int {
	groupBy := "package"
	maxDepth := 0
	includeStdlib := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--include-stdlib":
			includeStdlib = true
		case a == "--group-by" && i+1 < len(args):
			i++
			groupBy = args[i]
		case strings.HasPrefix(a, "--group-by="):
			groupBy = strings.TrimPrefix(a, "--group-by=")
		case a == "--max-depth" && i+1 < len(args):
			i++
			maxDepth, _ = strconv.Atoi(args[i])
		case strings.HasPrefix(a, "--max-depth="):
			maxDepth, _ = strconv.Atoi(strings.TrimPrefix(a, "--max-depth="))
		}
	}
	g, err := loadQueryGraph()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	diagram := search.DiagramToMermaid(g, groupBy, maxDepth, includeStdlib)
	// Count nodes by counting label definitions (lines containing `["`).
	nodeCount := strings.Count(diagram, "[\"")
	if nodeCount > 30 {
		fmt.Fprintf(os.Stderr, "warning: diagram has %d nodes — may be hard to read.\n", nodeCount)
		fmt.Fprintf(os.Stderr, "  Try --max-depth 2, a coarser --group-by level, or:\n")
		fmt.Fprintf(os.Stderr, "  gograph focus <package>   for a per-package file view\n")
	}
	fmt.Println(diagram)
	return 0
}

// runContext bundles node+source+callers+callees+tests for a symbol in one call.
func runContext(args []string) int {
	if len(args) == 0 {
		return failCommand("context", "usage: gograph context <symbol> [--limit N] [--exact]\n       gograph context --uncommitted [--limit N]")
	}

	uncommitted := false
	limit := 0
	exactMatch := false
	var termParts []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--uncommitted":
			uncommitted = true
		case "--exact":
			exactMatch = true
		case "--limit", "-n":
			value, err := parseIntegerFlag(args, &i)
			if err != nil {
				return failCommand("context", err.Error())
			}
			limit = value
		default:
			if strings.HasPrefix(a, "-") {
				return failCommandf("context", "unknown flag: %s", a)
			}
			termParts = append(termParts, a)
		}
	}
	if uncommitted && len(termParts) > 0 {
		return failCommand("context", "context --uncommitted cannot be combined with a symbol")
	}
	if !uncommitted && !hasSingleTarget(termParts) {
		return failCommand("context", "usage: gograph context <symbol> [--limit N] [--exact]\n       gograph context --uncommitted [--limit N]")
	}

	g, err := loadGraphWithout(".", sectionFlowFunctions, sectionFieldUses)
	if err != nil {
		return failCommand("context", err.Error())
	}
	root := graphRoot(g)

	if uncommitted {
		syms, err := search.UncommittedSymbols(g)
		if err != nil {
			return failCommand("context", err.Error())
		}
		if len(syms) == 0 {
			if jsonMode {
				return PrintJSON(okEnvelope("context", "--uncommitted", nil, 0))
			}
			fmt.Println("No uncommitted modified symbols found.")
			return 0
		}
		var results []*search.ContextResult
		var payloads []search.ContextPayload
		for _, sym := range syms {
			if r := search.Context(g, root, sym, false); r != nil {
				results = append(results, r)
				payloads = append(payloads, search.NewContextPayload(sym, r))
			}
		}
		if jsonMode {
			return PrintJSON(okEnvelope("context", "--uncommitted", payloads, len(payloads)))
		}
		fmt.Printf("=== CONTEXT: %d uncommitted symbol(s) ===\n\n", len(results))
		for _, r := range results {
			printContextResult(r, limit)
		}
		return 0
	}

	if len(termParts) == 0 {
		return failCommand("context", "usage: gograph context <symbol> [--limit N] [--exact]\n       gograph context --uncommitted [--limit N]")
	}
	term := strings.Join(termParts, " ")
	result := search.Context(g, root, term, exactMatch)
	if result == nil {
		if hint := search.FileSelectorHint(g, term); hint != "" {
			return failCommandf("context", "symbol '%s' not found; %s", term, hint)
		}
		return failCommandf("context", "symbol '%s' not found", term)
	}
	if jsonMode {
		return PrintJSON(okEnvelope("context", term, search.NewContextPayload(term, result), 1))
	}
	fmt.Printf("=== CONTEXT: %s ===\n\n", term)
	printContextResult(result, limit)
	return 0
}

func printContextResult(result *search.ContextResult, limit int) {
	if len(result.Node) > 0 {
		fmt.Println("--- NODE ---")
		for _, r := range result.Node {
			fmt.Println(r.String())
		}
		if result.Role != "" {
			fmt.Printf("role: %s\n", result.Role)
		}
		fmt.Println()
	}

	if result.Source != "" {
		fmt.Println("--- SOURCE ---")
		fmt.Println(result.Source)
	} else if result.SourceErr != nil {
		fmt.Printf("(source unavailable: %v)\n\n", result.SourceErr)
	}

	if limit > 0 && len(result.Callers) > limit {
		fmt.Printf("--- CALLERS (showing %d of %d) ---\n", limit, len(result.Callers))
		for _, r := range result.Callers[:limit] {
			fmt.Println(r.String())
		}
		fmt.Printf("... and %d more callers.\n\n", len(result.Callers)-limit)
	} else if len(result.Callers) > 0 {
		fmt.Printf("--- CALLERS (%d) ---\n", len(result.Callers))
		for _, r := range result.Callers {
			fmt.Println(r.String())
		}
		fmt.Println()
	}

	if limit > 0 && len(result.Callees) > limit {
		fmt.Printf("--- CALLEES (showing %d of %d) ---\n", limit, len(result.Callees))
		for _, r := range result.Callees[:limit] {
			fmt.Println(r.String())
		}
		fmt.Printf("... and %d more callees.\n\n", len(result.Callees)-limit)
	} else if len(result.Callees) > 0 {
		fmt.Printf("--- CALLEES (%d) ---\n", len(result.Callees))
		for _, r := range result.Callees {
			fmt.Println(r.String())
		}
		fmt.Println()
	}

	if len(result.Tests) > 0 {
		fmt.Printf("--- TESTS (%d) ---\n", len(result.Tests))
		for _, r := range result.Tests {
			fmt.Println(r.String())
		}
		fmt.Println()
	}
}

// runHotspot ranks functions by incoming call count.
func runHotspot(args []string) int {
	top := 10
	includeTests, possible := false, false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--top":
			value, err := parseIntegerFlag(args, &i)
			if err != nil {
				return failCommand("hotspot", err.Error())
			}
			top = value
		case "--include-tests":
			// Count call edges from *_test.go files. Default-off because
			// test infrastructure tends to dominate hotspot rankings in
			// test-heavy codebases (e.g. baseReq with 100+ callers from
			// table-driven tests). Production-fan-in is more useful for
			// "where is this codebase concentrated" questions.
			includeTests = true
		case "--possible":
			possible = true
		default:
			return failCommandf("hotspot", "unknown argument: %s", args[i])
		}
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("hotspot", err.Error())
	}
	results, skipped := search.HotspotWith(g, top, includeTests, possible)
	if jsonMode {
		envelope := okEnvelope("hotspot", "", results, len(results))
		envelope.Summary = map[string]int{"multi_target_sites_skipped": skipped}
		return PrintJSON(envelope)
	}
	if skipped > 0 {
		fmt.Fprintf(os.Stderr, "note: %d dynamic call site(s) with several possible targets (such as err.Error()) are not counted; --possible counts them for every target\n", skipped)
	}
	if len(results) == 0 {
		fmt.Println("No hotspot data found (no call edges in graph).")
		return 0
	}
	label := fmt.Sprintf("top %d", top)
	if top == 0 {
		label = "all"
	}
	fmt.Printf("Hotspot Functions (%s, sorted by incoming calls):\n\n", label)
	for i, r := range results {
		fmt.Printf("%3d.  %-6d calls  %s  (%s:%d)\n", i+1, r.IncomingCalls, r.Name, r.File, r.Line)
	}
	return 0
}

// runDeps shows direct (and optionally transitive) imports for a package.
func runDeps(args []string) int {
	if len(args) == 0 {
		return failCommand("deps", "usage: gograph deps <package> [--transitive]")
	}
	pkg := args[0]
	if pkg == "" || strings.HasPrefix(pkg, "-") {
		return failCommand("deps", "usage: gograph deps <package> [--transitive]")
	}
	transitive := false
	for _, a := range args[1:] {
		switch a {
		case "--transitive":
			transitive = true
		default:
			return failCommandf("deps", "unknown argument: %s", a)
		}
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("deps", err.Error())
	}
	result := search.Deps(g, pkg, transitive)
	if result == nil {
		if jsonMode {
			return PrintJSON(okEnvelope("deps", pkg, nil, 0))
		}
		fmt.Printf("No package found matching %q.\n", pkg)
		return 0
	}
	if jsonMode {
		return PrintJSON(okEnvelope("deps", pkg, result, len(result.Direct)+len(result.Transitive)))
	}
	if mermaidMode {
		fmt.Println(search.DepsToMermaid(g, result))
		return 0
	}
	fmt.Printf("Package: %s\n\nDirect imports (%d):\n", result.Package, len(result.Direct))
	for _, imp := range result.Direct {
		fmt.Printf("  %s\n", imp)
	}
	if transitive {
		fmt.Printf("\nTransitive imports (%d):\n", len(result.Transitive))
		for _, imp := range result.Transitive {
			fmt.Printf("  %s\n", imp)
		}
	}
	return 0
}

// runDependents lists all packages that import the named package.
func runDependents(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("dependents", "usage: gograph dependents <package>")
	}
	pkg := args[0]
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("dependents", err.Error())
	}
	results := search.Dependents(g, pkg)
	if jsonMode {
		return PrintJSON(okEnvelope("dependents", pkg, results, len(results)))
	}
	if mermaidMode {
		fmt.Println(search.DependentsToMermaid(pkg, results))
		return 0
	}
	return printResults("dependents", pkg, results, fmt.Sprintf("No packages found that import %q.", pkg))
}

// runChanges reports symbols modified/added/deleted since the persisted graph,
// or — when --git <ref> is provided — symbols in files changed since that git ref.
func runChanges(args []string) int {
	var gitRef string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--git":
			if i+1 >= len(args) {
				return failCommand("changes", "--git requires a value")
			}
			i++
			gitRef = args[i]
		default:
			return failCommandf("changes", "unknown argument: %s", args[i])
		}
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("changes", err.Error())
	}
	var result *search.ChangesResult
	if gitRef != "" {
		repoRoot := graphRoot(g)
		if queryRev != "" {
			// The --rev tree has no history; --git names a commit of the
			// checkout, compared with the --rev tree.
			repoRoot = projectRoot(".")
		}
		result, err = search.ChangesFromRepositoryContext(context.Background(), g, repoRoot, graphRoot(g), gitRef)
		if err != nil {
			return failCommand("changes", err.Error())
		}
	} else {
		result = search.Changes(g, graphRoot(g))
	}
	exitCode := 0
	if result.Evaluation != "complete" {
		exitCode = 2
	}
	if jsonMode {
		envelope := okEnvelope("changes", gitRef, result, len(result.ChangedFiles)+len(result.Symbols))
		if exitCode != 0 {
			envelope.Status = result.Evaluation
		}
		if code := PrintJSON(envelope); code != 0 {
			return code
		}
		return exitCode
	}
	label := "persisted graph"
	if gitRef != "" {
		label = gitRef
	}
	fmt.Printf("Changes since %s — evaluation: %s\n", label, result.Evaluation)
	for _, diagnostic := range result.Diagnostics {
		fmt.Printf("  warning: %s\n", diagnostic)
	}
	if len(result.ChangedFiles) == 0 && len(result.Symbols) == 0 {
		if exitCode == 0 {
			fmt.Println("No changes detected.")
		} else {
			fmt.Println("No definitive changes available; evaluation is incomplete.")
		}
		return exitCode
	}
	fmt.Printf("\nChanged files (%d):\n", len(result.ChangedFiles))
	for _, file := range result.ChangedFiles {
		fmt.Printf("  %s\n", file)
	}
	counts := map[search.ChangeStatus]int{}
	for _, symbol := range result.Symbols {
		counts[symbol.Status]++
	}
	fmt.Printf("\nAffected symbols: %d modified, %d new, %d moved, %d deleted, %d excluded, %d unknown\n\n",
		counts[search.ChangeModified], counts[search.ChangeNew], counts[search.ChangeMoved], counts[search.ChangeDeleted], counts[search.ChangeExcluded], counts[search.ChangeUnknown])
	for _, symbol := range result.Symbols {
		name := symbol.StableID
		if name == "" {
			name = symbol.Name
		}
		from := ""
		if symbol.Status == search.ChangeMoved {
			from = fmt.Sprintf(", from %s:%d", symbol.FromFile, symbol.FromLine)
		}
		fmt.Printf("[%-8s] %s  (%s:%d%s)\n", strings.ToUpper(string(symbol.Status)), name, symbol.File, symbol.Line, from)
	}
	return exitCode
}

// runSource extracts the raw source code of a named symbol.
func runSource(args []string) int {
	const usage = "usage: gograph source <name|file.go|file.go:LINE|file.go:START-END> [...] [--lines START-END] [--head N] [--package P]"
	args, lines, err := sourceLineRange(args)
	if err != nil {
		return failCommand("source", err.Error()+"\n"+usage)
	}
	args, head, err := sourceHeadLimit(args)
	if err != nil {
		return failCommand("source", err.Error()+"\n"+usage)
	}
	pkg := ""
	for index := 0; index < len(args); index++ {
		if args[index] != "--package" {
			continue
		}
		if index+1 >= len(args) || strings.HasPrefix(args[index+1], "-") {
			return failCommand("source", "--package requires a package name, directory or import path\n"+usage)
		}
		pkg = args[index+1]
		args = append(args[:index:index], args[index+2:]...)
		break
	}
	if pkg != "" && lines != nil {
		return failCommand("source", "--package selects among same-named declarations; do not combine it with --lines (use file.go:START-END)")
	}
	terms, ok := sourceTargets(args)
	if !ok {
		return failCommand("source", usage)
	}
	var g *graph.Graph
	if pkg == "" {
		g = loadSourceGraph(!readsFileLines(terms, lines))
	}
	partial := g != nil
	if !partial {
		if g, err = loadQueryGraph(); err != nil {
			return failCommand("source", err.Error())
		}
	}
	var pkgScope search.PackageScope
	if pkg != "" {
		if pkgScope, err = search.ResolvePackageScope(g, pkg); err != nil {
			return failCommand("source", err.Error())
		}
		if note := pkgScope.Note(); note != "" {
			fmt.Fprintln(os.Stderr, "source: "+note)
		}
	}
	root := graphRoot(g)
	read := func(term string) (string, error) {
		if pkg != "" {
			// --package narrows a symbol name; a file or line selector
			// already names one place.
			if strings.HasSuffix(term, ".go") || strings.Contains(term, ".go:") {
				return "", fmt.Errorf("--package applies to symbol names, not file selectors such as %q", term)
			}
			return search.SourceInPackage(g, root, term, pkgScope)
		}
		term, err := search.ResolveFileBasename(g, term)
		if err != nil {
			return "", err
		}
		if strings.Contains(term, ".go:") && lines == nil {
			if src, ok, err := search.InactiveSource(g, root, term); ok {
				return src, err
			}
		}
		if src, ok, err := excludedGoFileSource(g, root, term, lines); ok {
			return src, err
		}
		if file, start, end, ok := search.FileLineSelector(term); ok {
			return search.SourceLines(g, root, file, start, end)
		}
		if file, line, ok := search.FileLineAt(term); ok {
			return search.SourceAtLine(g, root, file, line)
		}
		if err := unindexedGoFile(g, root, term); err != nil {
			return "", err
		}
		if lines != nil {
			return search.SourceLines(g, root, term, lines[0], lines[1])
		}
		return search.Source(g, root, term)
	}
	if partial {
		// Only a successful answer may come from the partial graph; a failure
		// is decided, and its hints are written, from the full one.
		readPartial := read
		read = func(term string) (string, error) {
			src, err := readPartial(term)
			if err == nil || !partial {
				return src, err
			}
			full, loadErr := loadQueryGraph()
			if loadErr != nil {
				return "", loadErr
			}
			g, root, partial = full, graphRoot(full), false
			return readPartial(term)
		}
	}
	if head > 0 {
		readAll := read
		read = func(term string) (string, error) {
			src, err := readAll(term)
			if err != nil {
				return "", err
			}
			return search.HeadSource(src, head), nil
		}
	}
	if len(terms) == 1 {
		src, err := read(terms[0])
		if err != nil {
			message := fmt.Sprintf("source: %v", err)
			if strings.Contains(err.Error(), "not found") {
				for _, hint := range outsideGraphHints(g, terms[0]) {
					message += "\nhint: " + hint
				}
			}
			return failCommand("source", message)
		}
		if jsonMode {
			return PrintJSON(okEnvelope("source", terms[0], src, 1))
		}
		fmt.Println(src)
		return 0
	}

	// Several selectors: each is resolved on its own (one --lines range
	// applies to each, clamped to its declaration; file.go:START-END carries
	// its own). Text output prints every block that resolved; any selector
	// that failed makes the command fail with its reason, so a partial answer
	// is never mistaken for a full one.
	var blocks []sourceBlock
	var failures []string
	for _, term := range terms {
		src, err := read(term)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", term, err))
			continue
		}
		blocks = append(blocks, sourceBlock{Selector: term, Source: src})
	}
	query := strings.Join(terms, " ")
	if len(failures) > 0 {
		if !jsonMode {
			printSourceBlocks(blocks)
		}
		return failCommandf("source", "source: %d of %d selectors failed: %s", len(failures), len(terms), strings.Join(failures, "; "))
	}
	if jsonMode {
		return PrintJSON(okEnvelope("source", query, blocks, len(blocks)))
	}
	printSourceBlocks(blocks)
	return 0
}

// sourceBlock is one selector's answer when source is given several.
type sourceBlock struct {
	Selector string `json:"selector"`
	Source   string `json:"source"`
}

func printSourceBlocks(blocks []sourceBlock) {
	for i, block := range blocks {
		if i > 0 {
			fmt.Print("\n---\n\n")
		}
		fmt.Println(block.Source)
	}
}

// sourceLineRange removes --lines START-END (or --lines=START-END) from args.
// sourceHeadLimit removes --head N (or --head=N) from args and returns N, or
// 0 when the flag is absent.
func sourceHeadLimit(args []string) ([]string, int, error) {
	var rest []string
	head := 0
	for i := 0; i < len(args); i++ {
		value, found := "", false
		switch {
		case args[i] == "--head":
			if i+1 >= len(args) {
				return nil, 0, fmt.Errorf("--head requires a line count")
			}
			value, found = args[i+1], true
			i++
		case strings.HasPrefix(args[i], "--head="):
			value, found = strings.TrimPrefix(args[i], "--head="), true
		}
		if !found {
			rest = append(rest, args[i])
			continue
		}
		if head != 0 {
			return nil, 0, fmt.Errorf("--head may only be supplied once")
		}
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 {
			return nil, 0, fmt.Errorf("--head takes a positive line count, got %q", value)
		}
		head = n
	}
	return rest, head, nil
}

func sourceLineRange(args []string) ([]string, *[2]int, error) {
	var rest []string
	var lines *[2]int
	for i := 0; i < len(args); i++ {
		value, found := "", false
		switch {
		case args[i] == "--lines":
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("--lines requires START-END")
			}
			value, found = args[i+1], true
			i++
		case strings.HasPrefix(args[i], "--lines="):
			value, found = strings.TrimPrefix(args[i], "--lines="), true
		}
		if !found {
			rest = append(rest, args[i])
			continue
		}
		if lines != nil {
			return nil, nil, fmt.Errorf("--lines may only be supplied once")
		}
		start, end, err := search.ParseLineRange(value)
		if err != nil {
			return nil, nil, fmt.Errorf("--lines: %w", err)
		}
		lines = &[2]int{start, end}
	}
	return rest, lines, nil
}

// sourceTargets returns the distinct selectors given to source, refusing
// flags and empty arguments.
func sourceTargets(args []string) ([]string, bool) {
	if len(args) == 0 {
		return nil, false
	}
	seen := make(map[string]bool, len(args))
	var terms []string
	for _, arg := range args {
		if arg == "" || strings.HasPrefix(arg, "-") {
			return nil, false
		}
		if !seen[arg] {
			seen[arg] = true
			terms = append(terms, arg)
		}
	}
	return terms, true
}

// runPublic lists only the exported (public) API of a package.
func runPublic(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("public", "usage: gograph public <package>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("public", err.Error())
	}
	results := search.Public(g, args[0])
	return printResults("public", args[0], results, fmt.Sprintf("No exported symbols found for package %q.", args[0]))
}

// runFields lists all fields and types of a struct.
func runFields(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("fields", "usage: gograph fields <struct>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("fields", err.Error())
	}
	results := search.Fields(g, args[0])
	return printResults("fields", args[0], results, fmt.Sprintf("No fields found for struct %q.", args[0]))
}

// runEmbeds finds which structs embed the given struct.
func runEmbeds(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("embeds", "usage: gograph embeds <struct>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("embeds", err.Error())
	}
	results := search.Embeds(g, args[0])
	return printResults("embeds", args[0], results, fmt.Sprintf("No structs found embedding %q.", args[0]))
}

// runImports finds all files importing a given package path.
func runImports(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("imports", "usage: gograph imports <pkg>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("imports", err.Error())
	}
	results := search.ExternalImports(g, args[0])
	return printResults("imports", args[0], results, fmt.Sprintf("No files found importing %q.", args[0]))
}

// runImpact traverses the call graph backwards to find all symbols that eventually call the target.
func runImpact(args []string) int {
	options := search.ImpactOptions{IncludeTests: true}
	filtered := make([]string, 0, len(args))
	callsTarget := ""
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--calls" {
			if index+1 >= len(args) || strings.HasPrefix(args[index+1], "-") {
				return failCommand("impact", "--calls requires a function or method")
			}
			callsTarget = args[index+1]
			index++
			continue
		}
		if arg == "--exact-only" {
			if options.ExactOnly {
				return failCommand("impact", "--exact-only must not be repeated")
			}
			options.ExactOnly = true
		} else {
			filtered = append(filtered, arg)
		}
	}
	args = filtered
	if len(args) == 0 {
		return failCommand("impact", "usage: gograph impact <symbol>\n       gograph impact --uncommitted\n       gograph impact --since <ref>")
	}
	if callsTarget != "" && (mermaidMode || args[0] == "--uncommitted" || args[0] == "--since") {
		return failCommand("impact", "--calls filters the upstream callers of one symbol: gograph impact <symbol> --calls <function>")
	}
	if args[0] == "--uncommitted" && len(args) != 1 {
		return failCommand("impact", "impact --uncommitted does not accept additional arguments")
	}
	if args[0] == "--since" && len(args) != 2 {
		return failCommand("impact", "usage: gograph impact --since <ref>")
	}
	if strings.HasPrefix(args[0], "-") && args[0] != "--uncommitted" && args[0] != "--since" {
		return failCommandf("impact", "unknown flag: %s", args[0])
	}
	if args[0] != "--uncommitted" && args[0] != "--since" && !hasSingleTarget(args) {
		return failCommand("impact", "usage: gograph impact <symbol>\n       gograph impact --uncommitted\n       gograph impact --since <ref>")
	}

	g, err := loadGraphWithout(".", sectionFlowFunctions, sectionFieldUses, sectionTestEdges, sectionVariableUses)
	if err != nil {
		return failCommand("impact", err.Error())
	}

	if args[0] == "--uncommitted" {
		return runImpactUncommittedWithOptions(g, options)
	}

	if args[0] == "--since" {
		return runImpactSinceWithOptions(g, args[1], options)
	}

	term := args[0]
	noteMergedTargets("impact", g, term)
	if mermaidMode {
		fmt.Println(search.NewSnapshot(g).ImpactMermaid([]string{term}, options))
		return 0
	}
	results := search.ImpactWithOptions(g, []string{term}, "downstream impact of "+term, options)
	if callsTarget != "" {
		// Which functions above term in its call chain also call
		// callsTarget directly: the intersection of term's upstream set
		// with callsTarget's direct callers, by declaration.
		kept := search.UpstreamCallersOf(g, results, callsTarget, term, options.IncludeTests)
		return printResults("impact", term+" --calls "+callsTarget, kept, fmt.Sprintf("No function upstream of %q calls %q directly.", term, callsTarget))
	}
	return printResults("impact", term, results, fmt.Sprintf("No callers found in blast radius of %q.", args[0]))
}

// runImpactUncommitted parses git diff to find modified symbols, then computes their blast radius.
func runImpactUncommittedWithOptions(g *graph.Graph, options search.ImpactOptions) int {
	modifiedSymbolNames, err := search.UncommittedSymbols(g)
	if err != nil {
		return failCommand("impact", err.Error())
	}

	if len(modifiedSymbolNames) == 0 {
		return printResults("impact", "--uncommitted", nil, "No uncommitted modified symbols found in the graph.")
	}

	if mermaidMode {
		fmt.Println(search.NewSnapshot(g).ImpactMermaid(modifiedSymbolNames, options))
		return 0
	}
	reason := fmt.Sprintf("downstream impact of uncommitted changes (%d symbols)", len(modifiedSymbolNames))
	results := search.ImpactWithOptions(g, modifiedSymbolNames, reason, options)
	return printResults("impact", "--uncommitted", results, "No callers found in blast radius of uncommitted changes.")
}

// runImpactSince computes the blast radius of all symbols changed since a git ref.
func runImpactSinceWithOptions(g *graph.Graph, ref string, options search.ImpactOptions) int {
	root := graphRoot(g)
	compared := startPhase("comparison with "+ref, "")
	changes, err := search.ChangesByGitRef(g, root, ref)
	compared()
	if err != nil {
		return failCommand("impact", err.Error())
	}
	if changes.Evaluation != "complete" {
		return failCommand("impact", "cannot evaluate impact from incomplete changes: "+strings.Join(changes.Diagnostics, "; "))
	}
	if len(changes.Symbols) == 0 {
		return printResults("impact", "--since "+ref, nil, fmt.Sprintf("No Go symbol changes found since %q.", ref))
	}
	names, err := search.CurrentChangedSymbolIDs(g, changes)
	if err != nil {
		return failCommand("impact", err.Error())
	}
	if mermaidMode {
		fmt.Println(search.NewSnapshot(g).ImpactMermaid(names, options))
		return 0
	}
	reason := fmt.Sprintf("downstream impact of changes since %s (%d symbols)", ref, len(names))
	results := search.ImpactWithOptions(g, names, reason, options)
	return printResults("impact", "--since "+ref, results, fmt.Sprintf("No callers found in blast radius of changes since %q.", ref))
}

// runRoutes lists a bounded page of HTTP REST API routes and their handlers.
func runRoutes(args []string) int {
	query := search.RouteQuery{Limit: search.DefaultRoutesLimit}
	var positionals []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--include-tests":
			query.IncludeTests = true
		case "--module":
			if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
				return failCommand("routes", "--module requires a module path, directory, or unique directory basename")
			}
			i++
			query.Module = args[i]
		case "--limit":
			value, err := parseIntegerFlag(args, &i)
			if err != nil {
				return failCommand("routes", err.Error())
			}
			query.Limit = value
		case "--cursor":
			if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
				return failCommand("routes", "--cursor requires the opaque next_cursor from a previous routes result")
			}
			i++
			query.Cursor = args[i]
		default:
			if strings.HasPrefix(args[i], "-") {
				return failCommandf("routes", "unknown flag: %s", args[i])
			}
			positionals = append(positionals, args[i])
		}
	}
	if len(positionals) > 1 {
		return failCommand("routes", "usage: gograph routes [term] [--module MODULE] [--include-tests] [--limit N] [--cursor CURSOR]")
	}
	if len(positionals) == 1 {
		query.Term = positionals[0]
	}

	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("routes", err.Error())
	}
	snapshot := search.NewSnapshot(g)
	page, err := snapshot.QueryRoutes(query)
	if err != nil {
		return failCommand("routes", err.Error())
	}
	if jsonMode {
		envelope := okEnvelope("routes", query.Term, page, page.Returned)
		envelope.Total = &page.Total
		envelope.Returned = &page.Returned
		envelope.Truncated = &page.Truncated
		envelope.NextCursor = &page.NextCursor
		return PrintJSON(envelope)
	}
	if filesOnlyMode {
		seenFiles := make(map[string]bool)
		for {
			for _, result := range page.Routes {
				if result.File != "" && !seenFiles[result.File] {
					fmt.Println(result.File)
					seenFiles[result.File] = true
				}
			}
			if !page.Truncated {
				break
			}
			query.Cursor = page.NextCursor
			page, err = snapshot.QueryRoutes(query)
			if err != nil {
				return failCommand("routes", err.Error())
			}
		}
		return 0
	}
	if len(page.Routes) == 0 {
		fmt.Println("No HTTP routes found.")
		return 0
	}
	for _, result := range page.Routes {
		fmt.Println(result.String())
	}
	if page.Truncated {
		fmt.Printf("\nShowing %d of %d matching routes. Continue with --cursor %s and the same filters.\n", page.Returned, page.Total, page.NextCursor)
	}
	return 0
}

// runSQL lists raw SQL queries mapped to the functions that run them.
func runSQL(args []string) int {
	query := search.SQLQuery{Limit: search.DefaultSQLLimit}
	var positionals []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--table":
			value, ok := sqlStringFlag(args, &i)
			if !ok {
				return failCommand("sql", "--table requires a PostgreSQL table or schema.table selector")
			}
			query.Tables = append(query.Tables, value)
		case "--verb":
			value, ok := sqlStringFlag(args, &i)
			if !ok {
				return failCommand("sql", "--verb requires SELECT, INSERT, UPDATE, DELETE, MERGE, CREATE, ALTER, DROP, or TRUNCATE")
			}
			query.Verbs = append(query.Verbs, value)
		case "--access":
			value, ok := sqlStringFlag(args, &i)
			if !ok {
				return failCommand("sql", "--access requires read, write, or ddl")
			}
			query.Accesses = append(query.Accesses, value)
		case "--function":
			value, ok := sqlStringFlag(args, &i)
			if !ok {
				return failCommand("sql", "--function requires an enclosing-function substring")
			}
			query.Function = value
		case "--module":
			value, ok := sqlStringFlag(args, &i)
			if !ok {
				return failCommand("sql", "--module requires a module path, directory, or unique directory basename")
			}
			query.Module = value
		case "--no-tests":
			query.NoTests = true
		case "--limit":
			value, err := parseIntegerFlag(args, &i)
			if err != nil {
				return failCommand("sql", err.Error())
			}
			query.Limit = value
		case "--cursor":
			value, ok := sqlStringFlag(args, &i)
			if !ok {
				return failCommand("sql", "--cursor requires the opaque next_cursor from a previous sql result")
			}
			query.Cursor = value
		default:
			if strings.HasPrefix(args[i], "-") {
				return failCommandf("sql", "unknown flag: %s", args[i])
			}
			positionals = append(positionals, args[i])
		}
	}
	if len(positionals) > 1 {
		return failCommand("sql", "usage: gograph sql [term] [--table TABLE] [--verb VERB] [--access read|write|ddl] [--function NAME] [--module MODULE] [--no-tests] [--limit N] [--cursor CURSOR]")
	}
	if len(positionals) == 1 {
		query.Term = positionals[0]
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("sql", err.Error())
	}
	snapshot := search.NewSnapshot(g)
	page, err := snapshot.QuerySQL(query)
	if err != nil {
		return failCommand("sql", err.Error())
	}
	if jsonMode {
		envelope := okEnvelope("sql", query.Term, page, page.Returned)
		envelope.Total = &page.Total
		envelope.Returned = &page.Returned
		envelope.Truncated = &page.Truncated
		envelope.NextCursor = &page.NextCursor
		return PrintJSON(envelope)
	}
	if filesOnlyMode {
		seenFiles := make(map[string]bool)
		for {
			for _, result := range page.Queries {
				if result.File != "" && !seenFiles[result.File] {
					fmt.Println(result.File)
					seenFiles[result.File] = true
				}
			}
			if !page.Truncated {
				break
			}
			query.Cursor = page.NextCursor
			page, err = snapshot.QuerySQL(query)
			if err != nil {
				return failCommand("sql", err.Error())
			}
		}
		return 0
	}
	if len(page.Queries) == 0 {
		fmt.Println("No SQL queries found.")
		return 0
	}
	for _, result := range page.Queries {
		fmt.Println(result.String())
	}
	if page.Truncated {
		fmt.Printf("\nShowing %d of %d matching SQL queries. Continue with --cursor %s and the same filters.\n", page.Returned, page.Total, page.NextCursor)
	}
	return 0
}

func sqlStringFlag(args []string, index *int) (string, bool) {
	if *index+1 >= len(args) || args[*index+1] == "" || strings.HasPrefix(args[*index+1], "-") {
		return "", false
	}
	*index++
	return args[*index], true
}

// runErrors lists custom error variables and panics mapped to their source.
func runErrors(args []string) int {
	term := ""
	includeTests := true
	filtered := args[:0]
	for _, a := range args {
		if a == "--no-tests" {
			includeTests = false
		} else if strings.HasPrefix(a, "-") {
			return failCommandf("errors", "unknown flag: %s", a)
		} else {
			filtered = append(filtered, a)
		}
	}
	if len(filtered) > 0 && !hasSingleTarget(filtered) {
		return failCommand("errors", "usage: gograph errors [term] [--no-tests]")
	}
	if len(filtered) > 0 {
		term = filtered[0]
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("errors", err.Error())
	}
	results := search.Errors(g, term, includeTests)
	return printResults("errors", term, results, "No custom errors or panics found.")
}

// runHTTPCalls lists all detected HTTP client calls in the graph.
func runHTTPCalls(args []string) int {
	if !hasOptionalTarget(args) {
		return failCommand("httpcalls", "usage: gograph httpcalls [term]")
	}
	term := ""
	if len(args) > 0 {
		term = args[0]
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("httpcalls", err.Error())
	}
	results := search.HTTPCalls(g, term)
	return printResults("httpcalls", term, results, "No HTTP client calls found.")
}

// runSkeleton prints a stripped skeleton of the repository structure.
func runSkeleton(args []string) int {
	const usage = "usage: gograph skeleton [file...] (--file F is the same as F)"
	// --file F matches the MCP file= argument; it is the same as a path.
	var files []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--file" && i+1 < len(args):
			i++
			arg = args[i]
		case strings.HasPrefix(arg, "--file="):
			arg = strings.TrimPrefix(arg, "--file=")
		}
		if strings.HasPrefix(arg, "-") || strings.TrimSpace(arg) == "" {
			return failCommand("skeleton", usage)
		}
		files = append(files, arg)
	}
	args = files
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("skeleton", err.Error())
	}
	if len(args) > 1 {
		// Several files: print each one that resolves; any that fails makes
		// the command fail naming it, so a partial answer is not mistaken
		// for a full one.
		type fileSkeleton struct {
			File     string `json:"file"`
			Skeleton string `json:"skeleton"`
		}
		var blocks []fileSkeleton
		var failures []string
		for _, file := range args {
			text, err := search.SkeletonFile(g, file)
			if err != nil {
				failures = append(failures, fmt.Sprintf("%s: %v", file, err))
				continue
			}
			blocks = append(blocks, fileSkeleton{File: file, Skeleton: text})
		}
		if jsonMode && len(failures) == 0 {
			return PrintJSON(okEnvelope("skeleton", strings.Join(args, " "), blocks, len(blocks)))
		}
		if !jsonMode {
			for i, block := range blocks {
				if i > 0 {
					fmt.Println("---")
				}
				fmt.Printf("// %s\n%s\n", block.File, block.Skeleton)
			}
		}
		if len(failures) > 0 {
			return failCommandf("skeleton", "%d of %d files failed: %s", len(failures), len(args), strings.Join(failures, "; "))
		}
		return 0
	}
	var skeleton, target string
	if len(args) == 1 {
		target = args[0]
		skeleton, err = search.SkeletonFile(g, target)
		if err != nil {
			return failCommand("skeleton", err.Error())
		}
	} else {
		skeleton = search.Skeleton(g)
	}
	if jsonMode {
		return PrintJSON(okEnvelope("skeleton", target, skeleton, 1))
	}
	fmt.Println(skeleton)
	return 0
}

// runMutate finds functions that mutate the given struct field.
func runMutate(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("mutate", "usage: gograph mutate <Field>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("mutate", err.Error())
	}
	results := search.Mutate(g, args[0])
	return printResults("mutate", args[0], results, "No mutations found for that field.")
}

// runTrace traces an error string backwards from entry points.
func runTrace(args []string) int {
	return runErrorFlowCommand("trace", args)
}

func runErrorFlow(args []string) int {
	return runErrorFlowCommand("errorflow", args)
}

func runErrorFlowCommand(command string, args []string) int {
	noTests := false
	var termParts []string
	for _, a := range args {
		if a == "--no-tests" {
			noTests = true
		} else {
			termParts = append(termParts, a)
		}
	}
	if len(termParts) == 0 {
		return failCommand(command, "Usage: gograph errorflow <error-string|ErrSymbol> [--no-tests]")
	}

	g, err := loadQueryGraph()
	if err != nil {
		return failCommand(command, err.Error())
	}

	term := strings.Join(termParts, " ")
	report := search.ErrorFlow(g, term, !noTests)

	if jsonMode {
		payload := search.NewErrorFlowPayload(report)
		return PrintJSON(okEnvelope(command, term, payload, payload.Count()))
	}

	fmt.Print(report.String())
	return 0
}

func runConstructors(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("constructors", "Usage: gograph constructors <struct>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommandf("constructors", "Error loading graph: %v", err)
	}
	results := search.Constructors(g, args[0])
	return printResults("constructors", args[0], results, fmt.Sprintf("No constructors found for struct '%s'.", args[0]))
}

func runUsages(args []string) int {
	includeTests := true
	var terms []string
	for _, a := range args {
		if a == "--no-tests" {
			includeTests = false
		} else if strings.HasPrefix(a, "-") {
			return failCommandf("usages", "unknown flag: %s (usage: gograph usages <TypeName> [--no-tests])", a)
		} else {
			terms = append(terms, a)
		}
	}
	args = terms
	if !hasSingleTarget(args) {
		return failCommand("usages", "usage: gograph usages <TypeName> [--no-tests]")
	}
	g, err := loadGraphWithout(".", sectionFlowFunctions, sectionTestEdges)
	if err != nil {
		return failCommand("usages", err.Error())
	}
	results := search.Usages(g, args[0])
	if !includeTests {
		results = search.WithoutTestFiles(results)
	}
	if jsonMode {
		return PrintJSON(okEnvelope("usages", args[0], results, len(results)))
	}
	return printResults("usages", args[0], results, usagesEmptyMessage(g, args[0]))
}

// usagesEmptyMessage names what the selector resolved to when usages found
// nothing: usages lists uses of types, fields, variables and constants, so a
// function or method selector is pointed at callers instead.
func usagesEmptyMessage(g *graph.Graph, term string) string {
	kinds := map[graph.SymbolKind]bool{}
	for _, symbol := range search.FindSymbols(g, term) {
		kinds[symbol.Kind] = true
	}
	quoted := shellQuoteArg(term)
	switch {
	case kinds[graph.KindFunction] || kinds[graph.KindMethod]:
		if spelled, ok := calledFunctionSpelling(g, term); ok {
			quoted = shellQuoteArg(spelled)
		}
		return fmt.Sprintf("No usage sites found: %q is a function or method, and usages lists uses of types, fields, variables and constants. gograph callers %s lists its call sites and function-value references.", term, quoted)
	case kinds[graph.KindConst]:
		return fmt.Sprintf("No recorded uses of constant %q.", term)
	case kinds[graph.KindVar]:
		return fmt.Sprintf("No recorded uses of variable %q.", term)
	case len(kinds) > 0:
		return fmt.Sprintf("No usage sites found for type %q.", term)
	}
	if spelled, ok := calledFunctionSpelling(g, term); ok {
		return fmt.Sprintf("No usage sites found: %q is a called function, not a type. gograph callers %s lists its call sites.", term, shellQuoteArg(spelled))
	}
	return fmt.Sprintf("No usage sites found: no declaration matches %q; gograph query %s finds similar names.", term, quoted)
}

// unindexedGoFile explains a .go file selector (optionally with :LINE or
// :START-END) that exists in the repository but not in the graph: build
// constraints for the graph's GOOS/GOARCH and tags, or an exclusion, left it
// out.
func unindexedGoFile(g *graph.Graph, root, term string) error {
	file := term
	if position := strings.LastIndex(term, ".go:"); position >= 0 {
		file = term[:position+3]
	}
	if !strings.HasSuffix(file, ".go") {
		return nil
	}
	clean := filepath.ToSlash(filepath.Clean(file))
	for _, f := range g.Files {
		if f.Path == clean {
			return nil
		}
	}
	if clean == ".." || strings.HasPrefix(clean, "../") || filepath.IsAbs(file) {
		return nil
	}
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(clean)))
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	context := ""
	if g.Build != nil && g.Build.Selection != nil {
		selection := g.Build.Selection
		context = fmt.Sprintf(" (GOOS=%s GOARCH=%s", selection.GOOS, selection.GOARCH)
		if len(selection.BuildTags) > 0 {
			context += " tags=" + strings.Join(selection.BuildTags, ",")
		}
		context += ")"
	}
	if dir := nestedModuleOf(g, clean); dir != "" {
		return fmt.Errorf("%s is in nested module %s (its own go.mod), which this graph does not contain; gograph source %s prints it from disk; %s", clean, dir, clean, nestedModuleHint(dir))
	}
	example := "GOOS=windows gograph build . or gograph build . --tags=<tag>"
	if goos := fileNameGOOS(clean); goos != "" {
		example = "GOOS=" + goos + " gograph build ."
	}
	return fmt.Errorf("%s exists but is not in the graph: its build constraints exclude it from the graph's build context%s, or it is in an excluded directory; gograph source %s prints it from disk; to index it, build a graph for its platform or tags, for example %s", clean, context, clean, example)
}

// printRevisionGraphNote names, on stderr, the graph an empty --rev answer
// came from, so a missing result can be told apart from a missing tree.
func printRevisionGraphNote() {
	if queryRev == "" {
		return
	}
	outputGraph.RLock()
	loaded := outputGraph.graph
	outputGraph.RUnlock()
	if loaded == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "gograph: --rev %s answered from the graph of %s (%d files, %d symbols, built %s)\n",
		queryRev, loaded.Root, len(loaded.Files), len(loaded.Symbols), loaded.GeneratedAt.UTC().Format("2006-01-02 15:04:05 UTC"))
}

// knownGOOS lists the GOOS values a file name suffix can name.
var knownGOOS = map[string]bool{
	"aix": true, "android": true, "darwin": true, "dragonfly": true, "freebsd": true, "hurd": true,
	"illumos": true, "ios": true, "js": true, "linux": true, "netbsd": true, "openbsd": true,
	"plan9": true, "solaris": true, "wasip1": true, "windows": true, "zos": true,
}

// fileNameGOOS returns the GOOS a Go file name restricts the file to
// (name_GOOS.go, name_GOOS_GOARCH.go, with an optional _test), or "".
func fileNameGOOS(file string) string {
	name := strings.TrimSuffix(filepath.Base(filepath.FromSlash(file)), ".go")
	name = strings.TrimSuffix(name, "_test")
	parts := strings.Split(name, "_")
	for i := len(parts) - 1; i >= 1 && i >= len(parts)-2; i-- {
		if knownGOOS[parts[i]] {
			return parts[i]
		}
	}
	return ""
}

// excludedGoFileSource prints a repository Go file the graph does not hold
// (its build constraints exclude it from the graph's build context) from
// disk: the whole file, file.go:START-END, or the file with --lines. ok is
// false when term is not such a file; a name inside it cannot be resolved
// and reports why.
func excludedGoFileSource(g *graph.Graph, root, term string, lines *[2]int) (string, bool, error) {
	reason := unindexedGoFile(g, root, term)
	if reason == nil {
		return "", false, nil
	}
	file, start, end := term, 0, 0
	if f, s, e, ok := search.FileLineSelector(term); ok {
		file, start, end = f, s, e
	} else if strings.Contains(term, ".go:") {
		return "", true, reason
	} else if lines != nil {
		start, end = lines[0], lines[1]
	}
	clean := filepath.ToSlash(filepath.Clean(file))
	files, err := sourcefs.Open(root)
	if err != nil {
		return "", true, err
	}
	defer func() { _ = files.Close() }()
	data, err := files.ReadRegularFile(clean)
	if err != nil {
		return "", true, err
	}
	text := strings.TrimSuffix(string(data), "\n")
	all := strings.Split(text, "\n")
	if start == 0 {
		start, end = 1, len(all)
	}
	if start < 1 || start > len(all) || end < start {
		return "", true, fmt.Errorf("%s has %d lines; the range %d-%d lies outside it", clean, len(all), start, end)
	}
	if end > len(all) {
		end = len(all)
	}
	context := "the graph's build context"
	if g.Build != nil && g.Build.Selection != nil {
		context += fmt.Sprintf(" (GOOS=%s GOARCH=%s)", g.Build.Selection.GOOS, g.Build.Selection.GOARCH)
	}
	header := fmt.Sprintf("// %s:%d-%d: not in the graph (build constraints exclude it from %s, or its directory is excluded). Printed from disk: its declarations are not indexed, so callers, tests and selectors do not see them.", clean, start, end, context)
	if dir := nestedModuleOf(g, clean); dir != "" {
		header = fmt.Sprintf("// %s:%d-%d: in nested module %s (its own go.mod), which this graph does not contain. Printed from disk; %s.", clean, start, end, dir, nestedModuleHint(dir))
	} else if constraint := inactiveConstraint(g, clean); constraint != "" {
		header = fmt.Sprintf("// %s:%d-%d: inactive (%s): build constraints exclude it from %s. Printed from disk; its declarations are indexed by name only (gograph query --path %s lists them), with no callers, tests or impact.", clean, start, end, constraint, context, clean)
	}
	return header + "\n" + strings.Join(all[start-1:end], "\n"), true, nil
}

// calledFunctionSpelling reports whether term names a function with recorded
// call sites ("os/exec::Command", "exec.Command", or a repository stable ID)
// and returns the spelling callers matches.
func calledFunctionSpelling(g *graph.Graph, term string) (string, bool) {
	spelled := term
	if importPath, name, ok := strings.Cut(term, "::"); ok {
		spelled = importPath[strings.LastIndex(importPath, "/")+1:] + "." + name
	}
	for _, call := range g.Calls {
		if call.CalleeSymbolID == term {
			return term, true
		}
		if call.CalleeRaw == spelled {
			return spelled, true
		}
	}
	return "", false
}

func runReturnUsage(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("returnusage", "usage: gograph returnusage <function>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("returnusage", err.Error())
	}
	results := search.ReturnUsages(g, args[0])
	if jsonMode {
		return PrintJSON(okEnvelope("returnusage", args[0], results, len(results)))
	}
	return printResults("returnusage", args[0], results, fmt.Sprintf("No call sites found for %q.", args[0]))
}

func runLiterals(args []string) int {
	noTests := false
	var targets []string
	for _, arg := range args {
		switch {
		case arg == "--no-tests":
			noTests = true
		case strings.HasPrefix(arg, "-"):
			return failCommandf("literals", "unknown flag: %s (usage: gograph literals <struct> [--no-tests])", arg)
		default:
			targets = append(targets, arg)
		}
	}
	args = targets
	if !hasSingleTarget(args) {
		return failCommand("literals", "usage: gograph literals <struct> [--no-tests]")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("literals", err.Error())
	}
	results := search.Literals(g, args[0])
	if noTests {
		results = search.WithoutTestResults(results)
	}
	if jsonMode {
		return PrintJSON(okEnvelope("literals", args[0], results, len(results)))
	}
	return printResults("literals", args[0], results, fmt.Sprintf("No literal sites found for struct %q.", args[0]))
}

func runSchema(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("schema", "Usage: gograph schema <table>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommandf("schema", "Error loading graph: %v", err)
	}
	results := search.Schema(g, args[0])
	return printResults("schema", args[0], results, fmt.Sprintf("No struct found mapped to table '%s'.", args[0]))
}

func runGlobals(args []string) int {
	term := ""
	if hasSingleTarget(args) {
		term = args[0]
	} else {
		return failCommand("globals", "Usage: gograph globals <package|dir>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommandf("globals", "Error loading graph: %v", err)
	}
	results := search.Globals(g, term)
	return printResults("globals", term, results, "No globals or mutators found.")
}

func runMocks(args []string) int {
	return runImplementersCommand("mocks", append([]string{"--test-only"}, args...))
}

func runFixtures(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("fixtures", "Usage: gograph fixtures <package>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommandf("fixtures", "Error loading graph: %v", err)
	}
	results := search.Fixtures(g, args[0])
	return printResults("fixtures", args[0], results, fmt.Sprintf("No fixtures found for package '%s'.", args[0]))
}

func runBoundaries(args []string) int {
	configPath := ""
	createMode := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--config":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return failCommand("boundaries", "--config requires a value")
			}
			i++
			configPath = args[i]
		case "--create":
			createMode = true
		default:
			return failCommandf("boundaries", "unknown argument: %s", args[i])
		}
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommandf("boundaries", "Error loading graph: %v", err)
	}
	if configPath == "" {
		// Committed gograph/boundaries.json first, then legacy .gograph/;
		// --create writes the committed location.
		configPath, _ = projectfile.PolicyPath(graphRoot(g), "boundaries.json")
		if createMode {
			configPath = pathpkg.Join(projectfile.CommittedPolicyDir, "boundaries.json")
		}
	}

	if createMode {
		if err := search.CreateBoundaries(g, configPath); err != nil {
			return failCommandf("boundaries", "Failed to create boundaries: %v", err)
		}
		fmt.Printf("Successfully created baseline boundaries at %s\n", configPath)
		return 0
	}

	results, err := search.Boundaries(g, configPath)
	if err != nil {
		return failCommandf("boundaries", "Boundaries error for %q: %v (default: gograph/boundaries.json, then .gograph/boundaries.json; create one with --create or override with --config PATH)", configPath, err)
	}
	if !jsonMode && !filesOnlyMode {
		fmt.Printf("policy: %s\n", configPath)
	}
	code := printResults("boundaries", configPath, results, "No boundary violations found. Architecture is clean!")
	if len(results) > 0 {
		// Exit with non-zero if violations exist (useful for CI/CD)
		return 1
	}
	return code
}

func runEndpoint(args []string) int {
	if len(args) == 0 {
		return failCommand("endpoint", `Usage: gograph endpoint <route-pattern|handler-symbol> [--depth N] [--json|--mermaid] [--include-tests]

Examples:
  gograph endpoint "POST /api/users"   # route pattern (flat routers only)
  gograph endpoint "/users"             # path fragment
  gograph endpoint "CreateUser"         # handler symbol (works with ALL routing styles)

Flags:
  --depth N         BFS depth for call chain, clamped to 1-20 (default: 5)
  --include-tests   include routes registered in *_test.go files (excluded by default)
  --json            machine-readable JSON output`)
	}

	depth := 5
	query := args[0]
	includeTests := false // tests excluded by default, consistent with other commands
	if query == "" || strings.HasPrefix(query, "-") {
		return failCommandf("endpoint", "missing endpoint query before flag %s", query)
	}
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--include-tests":
			includeTests = true
		case "--depth":
			value, err := parseIntegerFlag(args, &i)
			if err != nil {
				return failCommand("endpoint", err.Error())
			}
			depth = value
		default:
			return failCommandf("endpoint", "unknown argument: %s", args[i])
		}
	}
	if depth < 1 {
		depth = 1
	} else if depth > 20 {
		depth = 20
	}

	g, err := loadQueryGraph()
	if err != nil {
		return failCommandf("endpoint", "failed to load graph: %v", err)
	}

	slices := search.Endpoint(g, query, depth, includeTests)
	if len(slices) == 0 {
		if jsonMode {
			return PrintJSON(okEnvelope("endpoint", query, slices, 0))
		}
		fmt.Printf("No matching HTTP routes found for %q\n\n", query)
		fmt.Println("Possible reasons:")
		fmt.Println("  1. The route does not exist — run 'gograph routes' to see all registered routes.")
		fmt.Println("  2. The route uses a dynamically computed group prefix that static analysis cannot resolve.")
		fmt.Println("     Constant Gin/Echo/Fiber Group() and Chi Route() prefixes are composed automatically.")
		fmt.Println("")
		fmt.Println("Fix: search by handler symbol name instead of route pattern:")
		fmt.Printf("  gograph endpoint \"<HandlerFunctionName>\"\n")
		fmt.Println("")
		fmt.Println("To find the handler name for a route, run: gograph routes")
		return 0
	}

	if mermaidMode {
		fmt.Println(search.EndpointToMermaid(slices))
		return 0
	}

	if jsonMode {
		return PrintJSON(okEnvelope("endpoint", query, slices, len(slices)))
	}

	for _, s := range slices {
		fmt.Printf("ROUTE    %s\n", s.Route)
		fmt.Printf("HANDLER  %s  (%s:%d)\n", s.Handler, s.HandlerFile, s.HandlerLine)

		if s.IsInline {
			fmt.Println()
			if s.InlineBody != "" {
				fmt.Println("HANDLER SOURCE (inline closure)")
				fmt.Println()
				// Indent each line for readability
				for _, line := range strings.Split(s.InlineBody, "\n") {
					fmt.Printf("  %s\n", line)
				}
				fmt.Println()
			} else {
				// InlineBody is empty only if the graph was built before this feature.
				// Direct the user to rebuild.
				fmt.Println("NOTE: Handler is an inline closure (anonymous function).")
				fmt.Printf("      Source not available — run 'gograph build .' to capture it.\n")
				fmt.Printf("      Navigate manually: %s  line %d\n", s.HandlerFile, s.HandlerLine)
				fmt.Println()
			}
			fmt.Println("LIMITATIONS")
			for _, l := range s.Limitations {
				fmt.Printf("  ⚠  %s\n", l)
			}
			fmt.Println()
			continue
		}

		fmt.Println()

		if len(s.CallChain) > 0 {
			fmt.Println("CALL CHAIN")
			for _, step := range s.CallChain {
				location := ""
				if step.File != "" {
					location = fmt.Sprintf("  (%s:%d)", step.File, step.Line)
				}
				calleeStr := ""
				if len(step.Callees) > 0 {
					calleeStr = "  → " + strings.Join(step.Callees, ", ")
				}
				fmt.Printf("  %d  %-40s%s%s\n", step.Depth, step.Symbol, calleeStr, location)
			}
			fmt.Println()
		}

		if len(s.SQL) > 0 {
			fmt.Println("SQL")
			for _, sq := range s.SQL {
				fmt.Printf("  [%s:%d] %s\n", sq.File, sq.Line, sq.Query)
			}
			fmt.Println()
		}

		if len(s.EnvReads) > 0 {
			fmt.Println("ENV READS")
			for _, e := range s.EnvReads {
				fmt.Printf("  %s\n", e)
			}
			fmt.Println()
		}

		fmt.Println("LIMITATIONS")
		for _, l := range s.Limitations {
			fmt.Printf("  ⚠  %s\n", l)
		}
		fmt.Println()
	}
	return 0
}

type planContextJSON = search.ContextPayload

func newPlanContextJSON(symbol string, result *search.ContextResult) planContextJSON {
	return search.NewContextPayload(symbol, result)
}

// runPlan generates an operational change plan for one or more symbols or for uncommitted changes.
func runPlan(args []string) int {
	if len(args) == 0 {
		return failCommand("plan", "usage: gograph plan <symbol> [--with-context]\n       gograph plan --uncommitted [--with-context]")
	}

	withContext := false
	var filtered []string
	for _, a := range args {
		if a == "--with-context" {
			withContext = true
		} else {
			filtered = append(filtered, a)
		}
	}
	args = filtered
	if len(args) != 1 || args[0] == "" || (strings.HasPrefix(args[0], "-") && args[0] != "--uncommitted") {
		return failCommand("plan", "usage: gograph plan <symbol> [--with-context]\n       gograph plan --uncommitted [--with-context]")
	}

	g, err := loadGraphWithout(".", sectionFlowFunctions, sectionFieldUses)
	if err != nil {
		return failCommand("plan", err.Error())
	}

	var symbolNames []string
	var title string

	if args[0] == "--uncommitted" {
		symbolNames, err = search.UncommittedSymbols(g)
		if err != nil {
			return failCommand("plan", err.Error())
		}
		if len(symbolNames) == 0 {
			if jsonMode {
				return PrintJSON(okEnvelope("plan", "Uncommitted Changes", nil, 0))
			}
			fmt.Println("No uncommitted modified symbols found in the graph.")
			return 0
		}
		title = "Uncommitted Changes"
	} else {
		symbolNames = []string{args[0]}
		title = symbolNames[0]
	}

	plan := search.Plan(g, symbolNames, title)
	if args[0] == "--uncommitted" {
		plan.NextCommands = search.PlanNextCommands("")
	} else {
		plan.NextCommands = search.PlanNextCommands(args[0])
	}
	root := ""
	var rawContexts []*search.ContextResult
	var contexts []planContextJSON
	if withContext && len(plan.ReadFirst) > 0 {
		root = graphRoot(g)
		for _, sym := range plan.ReadFirst {
			_, result := search.ContextForPlanResult(g, root, sym)
			if result == nil {
				continue
			}
			rawContexts = append(rawContexts, result)
			contexts = append(contexts, newPlanContextJSON(sym.Name, result))
		}
	}

	if jsonMode {
		if withContext {
			return PrintJSON(okEnvelope("plan", title, map[string]any{
				"plan":             plan,
				"inspect_contexts": contexts,
			}, 1))
		}
		return PrintJSON(okEnvelope("plan", title, plan, 1))
	}

	fmt.Print(plan.String())

	if withContext && len(rawContexts) > 0 {
		fmt.Println("\n=== INSPECT_FIRST CONTEXTS ===")
		for i, result := range rawContexts {
			fmt.Printf("\n=== CONTEXT: %s ===\n\n", contexts[i].Symbol)
			printContextResult(result, 0)
		}
	}
	return 0
}

// runReview generates a post-edit checklist for modified symbols.
func runReview(args []string) int {
	const usage = "usage: gograph review <symbol> OR gograph review --uncommitted OR gograph review --since <ref>"
	sinceRef := ""
	switch {
	case len(args) == 2 && args[0] == "--since" && args[1] != "" && !strings.HasPrefix(args[1], "-"):
		sinceRef = args[1]
	case len(args) == 1 && strings.HasPrefix(args[0], "--since="):
		sinceRef = strings.TrimPrefix(args[0], "--since=")
		if sinceRef == "" || strings.HasPrefix(sinceRef, "-") {
			return failCommand("review", usage)
		}
	case len(args) != 1 || args[0] == "" || (strings.HasPrefix(args[0], "-") && args[0] != "--uncommitted"):
		return failCommand("review", usage)
	}

	g, err := loadGraphWithout(".", sectionFlowFunctions)
	if err != nil {
		return failCommand("review", err.Error())
	}

	var symbolNames []string
	var title string

	if sinceRef != "" || args[0] == "--uncommitted" {
		title, ref, empty := "Uncommitted Changes", "HEAD", "No uncommitted modified symbols found in the graph."
		if sinceRef != "" {
			title, ref, empty = "Changes since "+sinceRef, sinceRef, "No modified symbols since "+sinceRef+" found in the graph."
		}
		loadBase := func(_ context.Context, ref string) (*graph.Graph, error) {
			// Deleted declarations' former callers live in the compared
			// revision's graph (a cached --rev tree).
			return loadRevisionGraph(graphRoot(g), ref, g)
		}
		report, reviewErr := search.ReviewSinceWithBaseContext(context.Background(), g, ref, title, loadBase)
		if reviewErr != nil {
			return failCommand("review", reviewErr.Error())
		}
		if report.Message != "" && report.DeclarationEvidence == nil {
			if jsonMode {
				return PrintJSON(okEnvelope("review", title, nil, 0))
			}
			fmt.Println(empty)
			return 0
		}
		if jsonMode {
			return PrintJSON(okEnvelope("review", title, report, 1))
		}
		fmt.Print(report.String())
		return 0
	} else {
		symbolNames = []string{args[0]}
		title = args[0]
	}

	report := search.Review(g, symbolNames, title)

	if jsonMode {
		return PrintJSON(okEnvelope("review", title, report, 1))
	}

	fmt.Print(report.String())
	return 0
}

func runRisk(args []string) int {
	if len(args) != 1 || args[0] == "" || (strings.HasPrefix(args[0], "-") && args[0] != "--uncommitted") {
		return failCommand("risk", "usage: gograph risk <symbol> OR gograph risk --uncommitted")
	}

	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("risk", err.Error())
	}

	var symbolNames []string
	var title string

	if args[0] == "--uncommitted" {
		symbolNames, err = search.UncommittedSymbols(g)
		if err != nil {
			return failCommand("risk", err.Error())
		}
		if len(symbolNames) == 0 {
			if jsonMode {
				return PrintJSON(okEnvelope("risk", "Uncommitted Changes", &search.RiskReport{
					Title:   "Uncommitted Changes",
					Message: "No uncommitted modified symbols found in the graph.",
				}, 0))
			}
			fmt.Println("No uncommitted modified symbols found in the graph.")
			return 0
		}
		title = "Uncommitted Changes"
	} else {
		symbolNames = []string{args[0]}
		title = symbolNames[0]
	}

	report := search.Risk(g, symbolNames, title)

	if jsonMode {
		return PrintJSON(okEnvelope("risk", title, report, len(report.Results)))
	}

	fmt.Print(report.String())
	return 0
}

func runExplain(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("explain", "usage: gograph explain <symbol>")
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("explain", err.Error())
	}
	term := args[0]
	result := search.Explain(g, term)
	if result == nil {
		if jsonMode {
			return PrintJSON(okEnvelope("explain", term, nil, 0))
		}
		fmt.Printf("No symbol found matching %q.\n", term)
		if hint := search.FileSelectorHint(g, term); hint != "" {
			fmt.Printf("hint: %s\n", hint)
		}
		return 0
	}
	if jsonMode {
		envelope := okEnvelope("explain", term, result, 1)
		if result.Status == "ambiguous" {
			envelope.Status = "ambiguous"
			envelope.Count = len(result.Candidates)
		}
		return PrintJSON(envelope)
	}
	if result.Status == "ambiguous" {
		fmt.Println(result.Narrative)
		for _, candidate := range result.Candidates {
			fmt.Printf("  %s (%s:%d)  selector %s\n", candidate.StableID, candidate.File, candidate.Line, candidate.Selector)
		}
		return 0
	}
	fmt.Printf("=== EXPLAIN: %s ===\n\n%s\n", result.Symbol, result.Narrative)
	return 0
}

// runWiki generates the llm-wiki/ directory from the static graph.
// Usage: gograph wiki [--output <dir>]
func runWiki(args []string) int {
	outputDir := "llm-wiki"
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--output" {
			outputDir = args[i+1]
		}
	}

	g, err := loadQueryGraph()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	gen := wiki.New(g)
	pages, err := gen.Generate(outputDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "wiki:", err)
		return 1
	}

	written := 0
	for _, p := range pages {
		if p.Content != "" {
			fmt.Printf("  wrote  %s/%s\n", outputDir, p.Filename)
			written++
		}
	}
	fmt.Printf("\nDone. %d page(s) written to %s/\n", written, outputDir)
	return 0
}

// runSummary prints a dense, single-call codebase briefing combining the five
// most useful orientation queries: top hotspots, worst instability package,
// highest-complexity function, orphan count, and god-object count.
// Replaces: hotspot + coupling + orphans + complexity + godobj (5 tool calls → 1).
func runSummary() int {
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("summary", err.Error())
	}

	hotspots := search.Hotspot(g, 3, false)
	coupling := search.Coupling(g, "", search.CouplingOptions{})
	complexity := search.Complexity(g, "")
	orphanList := search.ReachableOrphans(g)
	godObjs := search.GodObjects(g, search.DefaultGodObjectParams())
	stats := search.Stats(g)

	if jsonMode {
		type summaryResult struct {
			Symbols    int                      `json:"symbols"`
			Packages   int                      `json:"packages"`
			Hotspots   []search.HotspotResult   `json:"hotspots"`
			WorstPkg   *search.PackageCoupling  `json:"worst_instability,omitempty"`
			TopComplex *search.ComplexityResult `json:"top_complexity,omitempty"`
			Orphans    int                      `json:"orphan_count"`
			GodObjects int                      `json:"god_object_count"`
		}
		res := summaryResult{
			Symbols:    stats.Symbols,
			Packages:   stats.Packages,
			Hotspots:   hotspots,
			Orphans:    len(orphanList),
			GodObjects: len(godObjs),
		}
		if len(coupling) > 0 {
			res.WorstPkg = &coupling[0]
		}
		if len(complexity) > 0 {
			res.TopComplex = &complexity[0]
		}
		return PrintJSON(okEnvelope("summary", "", res, 1))
	}

	fmt.Printf("CODEBASE SUMMARY  (%d symbols, %d packages)\n", stats.Symbols, stats.Packages)
	fmt.Println()

	// Hotspots
	if len(hotspots) == 0 {
		fmt.Println("Hotspots:           (no call edges)")
	} else {
		names := make([]string, len(hotspots))
		for i, h := range hotspots {
			names[i] = fmt.Sprintf("%s (%dx)", h.Name, h.IncomingCalls)
		}
		fmt.Printf("Hotspots:           %s\n", strings.Join(names, ", "))
	}

	// Worst instability
	if len(coupling) == 0 {
		fmt.Println("Worst instability:  (no coupling data)")
	} else {
		c := coupling[0]
		fmt.Printf("Worst instability:  %s (%.2f)\n", c.Package, c.Instability)
	}

	// Highest complexity
	if len(complexity) == 0 {
		fmt.Println("Highest complexity: (no data)")
	} else {
		c := complexity[0]
		fmt.Printf("Highest complexity: %s (score=%d, %s)\n", c.Symbol, c.Score, c.Label)
	}

	// Orphans and God Objects
	fmt.Printf("Orphans:            %d unreachable symbols\n", len(orphanList))
	fmt.Printf("God objects:        %d\n", len(godObjs))

	return 0
}

// runUntested finds production functions and methods that have at least one
// non-test caller but no exact transitive static path from any test.
// Conservative parser/CHA paths remain visible rather than silently satisfying
// the coverage signal.
//
// Usage: gograph untested [--pkg <name>] [--top N] [--exclude <glob>]... [--wide]
func runUntested(args []string) int {
	pkg := ""
	top := 0
	wide := false
	coverProfile := ""
	options := search.UntestedOptions{}
	var excludes []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--exclude-interface-methods":
			options.ExcludeInterfaceMethods = true
		case "--coverprofile":
			if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
				return failCommand("untested", "--coverprofile requires a go test -coverprofile file")
			}
			coverProfile = args[i+1]
			i++
		case "--pkg":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return failCommand("untested", "--pkg requires a value")
			}
			pkg = args[i+1]
			i++
		case "--top":
			value, err := parseIntegerFlag(args, &i)
			if err != nil {
				return failCommand("untested", err.Error())
			}
			top = value
		case "--exclude":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return failCommand("untested", "--exclude requires a repository-relative glob")
			}
			excludes = append(excludes, args[i+1])
			i++
		case "--wide":
			wide = true
		default:
			return failCommandf("untested", "unknown argument: %s", args[i])
		}
	}

	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("untested", err.Error())
	}

	if coverProfile != "" {
		profile, err := readCoverProfile(coverProfile, g)
		if err != nil {
			return failCommand("untested", err.Error())
		}
		options.Coverage = profile
	}
	results, summary := search.NewSnapshot(g).UntestedWith(options)
	results, err = search.FilterUntested(results, excludes)
	if err != nil {
		return failCommandf("untested", "invalid --exclude glob: %v", err)
	}

	// Filter by package if requested.
	if pkg != "" {
		pkgLower := strings.ToLower(pkg)
		var filtered []search.UntestedResult
		for _, r := range results {
			if strings.Contains(strings.ToLower(r.PackageName), pkgLower) ||
				strings.Contains(strings.ToLower(r.File), pkgLower) {
				filtered = append(filtered, r)
			}
		}
		results = filtered
	}

	// Apply --top limit.
	if top > 0 && len(results) > top {
		results = results[:top]
	}

	if jsonMode {
		envelope := okEnvelope("untested", "", results, len(results))
		if options.ExcludeInterfaceMethods || options.Coverage != nil {
			envelope.Summary = summary
		}
		return PrintJSON(envelope)
	}

	notes := untestedSummaryNotes(summary, options)
	if len(results) == 0 {
		if options.Coverage != nil {
			fmt.Println("No unexecuted production functions found in the coverage profile.")
		} else {
			fmt.Println("No untested candidates found — every called symbol has an exact/static or parser-attributed test edge.")
		}
		for _, note := range notes {
			fmt.Println(note)
		}
		return 0
	}

	label := "all"
	if top > 0 {
		label = fmt.Sprintf("top %d", top)
	}
	order := "no static test path first, then possible-only, by caller count"
	if options.Coverage != nil {
		order = "not executed in the coverage profile; static evidence: none, possible, exact"
	}
	fmt.Printf("Untested Candidates (%s, %s):\n\n", label, order)
	defer func() {
		for _, note := range notes {
			fmt.Println(note)
		}
	}()
	nameHeader := "FUNCTION"
	nameWidth := 38
	if wide {
		nameHeader = "STABLE SYMBOL ID"
		nameWidth = 72
	}
	fmt.Printf("%-*s  %-12s  %6s  %-12s  %s\n", nameWidth, nameHeader, "PACKAGE", "CALLERS", "TEST MATCH", "FILE")
	fmt.Println(strings.Repeat("-", nameWidth+66))
	for _, r := range results {
		name := r.Name
		if wide && r.StableID != "" {
			name = r.StableID
		} else if len(name) > 36 {
			name = name[:33] + "..."
		}
		pkg := r.PackageName
		if len(pkg) > 10 {
			// Show just the last segment for readability.
			if i := strings.LastIndex(pkg, "/"); i >= 0 {
				pkg = pkg[i+1:]
			}
		}
		testMatch := r.TestResolution
		if r.PossibleTestCount > 0 {
			testMatch = fmt.Sprintf("possible(%d)", r.PossibleTestCount)
		}
		fmt.Printf("%-*s  %-12s  %6d  %-12s  %s:%d\n", nameWidth, name, pkg, r.CallerCount, testMatch, r.File, r.Line)
	}
	return 0
}

// runDoc runs `go doc <query>` and surfaces the output — provides signatures,
// doc comments, and method listings for any stdlib or third-party symbol that
// gograph's graph does not index (external packages).
//
// Usage: gograph doc <pkg.Symbol>
// Examples:
//
//	gograph doc fmt.Errorf
//	gograph doc net/http.HandleFunc
//	gograph doc github.com/jackc/pgx/v5.Conn.QueryRow
//	gograph doc io.Reader
func runDoc(args []string) int {
	if !hasSingleTarget(args) {
		return failCommand("doc", `usage: gograph doc <pkg[.Symbol]>
examples:
  gograph doc fmt.Errorf
  gograph doc net/http.HandleFunc
  gograph doc github.com/jackc/pgx/v5.Conn.QueryRow`)
	}

	query := args[0]
	if err := scanner.ValidateGoDocQuery(query); err != nil {
		return failCommandf("doc", "%v", err)
	}
	docRoot, err := scanner.SourceValidationRoot(".")
	if err != nil {
		return failCommandf("doc", "cannot determine repository validation root: %v", err)
	}
	if err := scanner.ValidateToolchainSourceInputs(docRoot); err != nil {
		return failCommandf("doc", "refusing to run the Go toolchain with unsafe repository source or metadata: %v", err)
	}

	cmd := exec.Command("go", "doc", query)
	cmd.Dir = docRoot
	out, err := cmd.Output()

	type docResult struct {
		Query  string `json:"query"`
		Output string `json:"output"`
	}

	if err != nil {
		// `go doc` writes helpful errors to stderr; surface them.
		var exitErr *exec.ExitError
		errMsg := err.Error()
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			errMsg = strings.TrimSpace(string(exitErr.Stderr))
		}
		return failCommand("doc", errMsg)
	}

	text := strings.TrimSpace(string(out))
	if jsonMode {
		return PrintJSON(okEnvelope("doc", "", []docResult{{Query: query, Output: text}}, 1))
	}
	fmt.Println(text)
	return 0
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// shellQuoteArg quotes a value for a copy-pasteable command line.
func shellQuoteArg(value string) string {
	if value != "" && strings.IndexFunc(value, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("._/:-", r)
	}) < 0 {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

// maxCoverProfileBytes bounds a coverage profile read.
const maxCoverProfileBytes = 512 << 20

func readCoverProfile(name string, g *graph.Graph) (*search.CoverageProfile, error) {
	info, err := os.Stat(name)
	if err != nil {
		return nil, fmt.Errorf("read coverage profile: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxCoverProfileBytes {
		return nil, fmt.Errorf("coverage profile %s must be a regular file of at most 512 MiB", name)
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("read coverage profile: %w", err)
	}
	return search.ParseCoverProfile(data, g)
}

func untestedSummaryNotes(summary search.UntestedSummary, options search.UntestedOptions) []string {
	var notes []string
	if options.ExcludeInterfaceMethods {
		notes = append(notes, fmt.Sprintf("\nSkipped %d interface methods (--exclude-interface-methods).", summary.SkippedInterfaceMethods))
	}
	if options.Coverage != nil {
		notes = append(notes, fmt.Sprintf("Coverage profile: %d functions executed (not listed); %d files without profile data; %d profile files outside this graph.",
			summary.ExecutedFunctions, summary.FilesWithoutProfileData, summary.UnmappedProfileFiles))
	}
	return notes
}

func runUncovered(args []string) int {
	usage := "usage: gograph uncovered --uncommitted|--since <ref> --coverprofile <file>"
	uncommitted, sinceRef, coverProfile := false, "", ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--uncommitted":
			uncommitted = true
		case "--since", "--coverprofile":
			if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
				return failCommandf("uncovered", "%s requires a value\n%s", args[i], usage)
			}
			if args[i] == "--since" {
				sinceRef = args[i+1]
			} else {
				coverProfile = args[i+1]
			}
			i++
		default:
			return failCommandf("uncovered", "unknown argument: %s\n%s", args[i], usage)
		}
	}
	if uncommitted == (sinceRef != "") || coverProfile == "" {
		return failCommand("uncovered", usage)
	}
	g, err := loadQueryGraph()
	if err != nil {
		return failCommand("uncovered", err.Error())
	}
	profile, err := readCoverProfile(coverProfile, g)
	if err != nil {
		return failCommand("uncovered", err.Error())
	}
	selector := "--since " + sinceRef
	if uncommitted {
		selector = "--uncommitted"
	}
	changed, err := search.ChangedGoLines(context.Background(), graphRoot(g), sinceRef)
	if err != nil {
		return failCommand("uncovered", err.Error())
	}
	report := search.Uncovered(selector, graphRoot(g), changed, profile)
	if jsonMode {
		return PrintJSON(okEnvelope("uncovered", selector, report, report.UncoveredLines))
	}
	fmt.Printf("Changed lines not executed by the coverage profile (%s): %d of %d changed lines in %d files.\n",
		selector, report.UncoveredLines, report.ChangedLines, report.ChangedFiles)
	for _, file := range report.Files {
		var ranges []string
		for _, r := range file.Ranges {
			if r.Start == r.End {
				ranges = append(ranges, strconv.Itoa(r.Start))
			} else {
				ranges = append(ranges, fmt.Sprintf("%d-%d", r.Start, r.End))
			}
		}
		fmt.Printf("  %s: %s\n", file.File, strings.Join(ranges, ", "))
	}
	if len(report.FilesWithoutProfileData) > 0 {
		fmt.Printf("No profile data for %d changed files (untested package or outside the build; use -coverpkg): %s\n",
			len(report.FilesWithoutProfileData), strings.Join(report.FilesWithoutProfileData, ", "))
	}
	return 0
}

func runWhatsnew(args []string) int {
	since := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--since":
			if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
				return failCommand("whatsnew", "--since requires a version such as v1.7.18")
			}
			i++
			since = args[i]
		default:
			return failCommandf("whatsnew", "unknown argument: %s\nusage: gograph whatsnew [--since vX.Y.Z]", args[i])
		}
	}
	report := releasenotes.Select(releasenotes.Parse(gograph.ReleaseNotes), Version, since)
	if jsonMode {
		return PrintJSON(okEnvelope("whatsnew", since, report, len(report.Sections)))
	}
	fmt.Printf("gograph %s — %s\n", strings.TrimPrefix(report.RunningVersion, "v"), report.Selection)
	if report.Note != "" {
		fmt.Println(report.Note)
	}
	for _, section := range report.Sections {
		header := section.Version
		if section.Date != "" {
			header += " — " + section.Date
		}
		fmt.Printf("\n## %s\n\n%s\n", header, section.Body)
	}
	if len(report.Sections) == 0 && report.Note == "" {
		fmt.Println("No release notes in this range.")
	}
	return 0
}

// emptyCallGraphMessage tells an absent declaration apart from one with no
// edges, and suggests close declarations for the former.
func emptyCallGraphMessage(g *graph.Graph, term, empty string) string {
	if term == "" || search.DeclarationKnown(g, term) {
		return empty
	}
	message := fmt.Sprintf("%s; no indexed declaration matches %q", empty, term)
	if hint := search.NotFoundHint(g, term); hint != "" {
		message += "; " + hint
	}
	return message
}

// queryBuildTags holds a query command's --tags: the build context its
// freshness check uses instead of the graph's recorded tags.
var queryBuildTags []string

// commandTakesQueryTags reports whether --tags is the global query option for
// command. build, mcp, stale and workspace parse their own --tags.
func commandTakesQueryTags(command string) bool {
	switch command {
	case "build", "mcp", "stale", "workspace", "gograph", "--":
		return false
	}
	return true
}
