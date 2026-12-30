package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/ozgurcd/gograph/internal/buildctx"
	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/graphstate"
	"github.com/ozgurcd/gograph/internal/installation"
	"github.com/ozgurcd/gograph/internal/projectfile"
	"github.com/ozgurcd/gograph/internal/scanner"
	"github.com/ozgurcd/gograph/internal/search"
	"github.com/ozgurcd/gograph/internal/session"
	"github.com/ozgurcd/gograph/internal/sourcefs"
	"github.com/ozgurcd/gograph/internal/wiki"
)

var safeGitRef = regexp.MustCompile(`^[A-Za-z0-9._/\-~^]+$`)

func graphRoot(g *graph.Graph) string {
	if g != nil && g.Root != "" {
		return filepath.Clean(g.Root)
	}
	return "."
}

func persistedGraph(fallback *graph.Graph) *graph.Graph {
	g, _ := persistedGraphWithSource(fallback)
	return g
}

func persistedGraphWithSource(fallback *graph.Graph) (*graph.Graph, graphstate.Source) {
	root := graphRoot(fallback)
	reader, err := sourcefs.Open(root)
	if err != nil {
		return fallback, graphstate.SourceInMemory
	}
	defer func() { _ = reader.Close() }()
	var loaded graph.Graph
	if err := reader.StreamRegularFileLimit(filepath.Join(".gograph", "graph.json"), graph.MaxArtifactBytes, loaded.Decode); err != nil {
		return fallback, graphstate.SourceInMemory
	}
	if !loaded.UsesCurrentSourcePolicy() {
		return fallback, graphstate.SourceInMemory
	}
	// The startup graph determines the trusted repository. Never allow a
	// persisted JSON Root value to redirect later source reads.
	loaded.Root = root
	return &loaded, graphstate.SourcePersisted
}

func boolArg(args map[string]any, name string) bool {
	value, _ := args[name].(bool)
	return value
}

func stringSliceArg(args map[string]any, name string) ([]string, error) {
	raw, exists := args[name]
	if !exists {
		return nil, nil
	}
	switch values := raw.(type) {
	case []string:
		return values, nil
	case []any:
		result := make([]string, 0, len(values))
		for _, value := range values {
			item, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("%s must contain only strings", name)
			}
			result = append(result, item)
		}
		return result, nil
	default:
		return nil, fmt.Errorf("%s must be an array of strings", name)
	}
}

func integerArg(args map[string]any, name string, fallback int) (int, error) {
	raw, exists := args[name]
	if !exists {
		return fallback, nil
	}
	var value int
	switch raw := raw.(type) {
	case float64:
		maxExclusive := float64(math.MaxInt) + 1
		minInclusive := float64(math.MinInt)
		if math.IsNaN(raw) || math.IsInf(raw, 0) || math.Trunc(raw) != raw || raw < minInclusive || raw >= maxExclusive {
			return 0, fmt.Errorf("%s must be an integer", name)
		}
		value = int(raw)
	case int:
		value = raw
	case int64:
		if raw < int64(math.MinInt) || raw > int64(math.MaxInt) {
			return 0, fmt.Errorf("%s must be an integer", name)
		}
		value = int(raw)
	default:
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	return value, nil
}

func intArg(args map[string]any, name string, fallback, min, max int) (int, error) {
	value, err := integerArg(args, name, fallback)
	if err != nil {
		return 0, err
	}
	if value < min {
		return min, nil
	}
	if max > 0 && value > max {
		return max, nil
	}
	return value, nil
}

// MCPResponse is the stable structured data payload returned by complex tools.
type MCPResponse struct {
	DeclarationEvidence *search.ChangesResult `json:"declaration_evidence,omitempty"`
	Query               string                `json:"query,omitempty"`
	Summary             string                `json:"summary,omitempty"`
	Source              string                `json:"source,omitempty"`
	SourceError         string                `json:"source_error,omitempty"`
	Node                *search.Result        `json:"node,omitempty"`
	Nodes               []search.Result       `json:"nodes,omitempty"`
	Role                string                `json:"role,omitempty"`
	Callers             []search.Result       `json:"callers,omitempty"`
	Callees             []search.Result       `json:"callees,omitempty"`
	Findings            []search.Result       `json:"findings,omitempty"`
	InspectFirst        []search.Result       `json:"inspect_first,omitempty"`
	ChangedSymbols      []search.Result       `json:"changed_symbols,omitempty"`
	Definitions         []search.Result       `json:"definitions,omitempty"`
	Sites               []search.Result       `json:"sites,omitempty"`
	Paths               []search.TraceResult  `json:"paths,omitempty"`
	Files               []string              `json:"files,omitempty"`
	Symbols             []string              `json:"symbols,omitempty"`
	Routes              []string              `json:"routes,omitempty"`
	Tests               []string              `json:"tests,omitempty"`
	TestResults         []search.Result       `json:"test_results,omitempty"`
	SQL                 []string              `json:"sql,omitempty"`
	Env                 []string              `json:"env,omitempty"`
	Errors              []string              `json:"errors,omitempty"`
	Globals             []string              `json:"globals,omitempty"`
	Risk                map[string]any        `json:"risk,omitempty"`
	Limitations         []string              `json:"limitations,omitempty"`
	// Deleted carries review's deleted declarations with their former
	// callers and tests from the compared revision's graph.
	Deleted []search.DeletedDeclaration `json:"deleted,omitempty"`
}

type symbolContext = search.ContextPayload

func newSymbolContext(symbol string, result *search.ContextResult) symbolContext {
	return search.NewContextPayload(symbol, result)
}

// ExposeToolsForTesting allows tests to access internal tool handlers. Set to a non-nil map before calling NewServer.
var ExposeToolsForTesting map[string]func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)

// ServerOptions configures behavior that affects the MCP server's advertised
// contract. PersistRefresh is opt-in because source-analysis tools can replace
// generated artifacts under .gograph when it is enabled. Memory fields report
// the process-wide analysis policy selected by the CLI startup command.
type ServerOptions struct {
	PersistRefresh          bool
	MemoryMode              string
	RequestedMaxMemoryBytes int64
	EffectiveMaxMemoryBytes int64
	RequestedBuildTags      []string
	ExcludeDirs             []string
	EffectiveBuildTags      []string
	GraphState              func() graphstate.State
	// RefreshContext supersedes the legacy rebuild callback when provided.
	// A published graph must never be mutated in place by a later refresh.
	RefreshContext func(context.Context) (*graph.Graph, error)
	// Scopes turns the server into a router: every tool call is answered by a
	// lazily built server for the checkout the caller names (tool argument
	// root/cwd, or the client's MCP roots), which must be the configured
	// repository or one of its git worktrees. The graph passed to NewServer then
	// only supplies the root and tool schemas; it is never queried.
	Scopes *ScopeRouter
	// ToolSet is "all" (default, every tool listed) or "core": Serve lists the
	// core tools plus gograph_call, which reaches every other tool; "read-only"
	// lists only a fixed non-mutating analysis set without session telemetry.
	ToolSet string
}

func resolveServerOptions(options []ServerOptions) ServerOptions {
	selected := ServerOptions{MemoryMode: "standard"}
	if len(options) == 0 {
		return selected
	}
	selected = options[len(options)-1]
	selected.RequestedBuildTags = append([]string(nil), selected.RequestedBuildTags...)
	selected.EffectiveBuildTags = append([]string(nil), selected.EffectiveBuildTags...)
	if selected.MemoryMode == "" {
		selected.MemoryMode = "standard"
	}
	return selected
}

func toolRefreshesGraph(name string) bool {
	switch name {
	case "gograph_capabilities",
		"gograph_stale",
		"gograph_stats",
		"gograph_doc",
		"gograph_session_create",
		"gograph_session_end",
		"gograph_session_audit",
		"gograph_session_cleanup":
		return false
	default:
		return true
	}
}

// defaultFlowFindings bounds a gograph_flow answer: a large repository has
// thousands of findings with dozens of steps each.
const defaultFlowFindings = 100

// defaultReportTop bounds whole-repository MCP reports (complexity, untested)
// unless the caller asks for more; top=0 returns every row.
const defaultReportTop = 20

// serverInstructions states once what every tool description used to repeat.
func serverInstructions(options ServerOptions) string {
	var b strings.Builder
	b.WriteString("gograph answers from a static Go call graph of this repository. ")
	readOnlyProfile := options.ToolSet == ToolSetReadOnly
	unrefreshed, changeTools := "gograph_capabilities, gograph_stale, gograph_stats, gograph_doc and the session tools", "impact, context, plan, review, risk, check, changes"
	if readOnlyProfile {
		unrefreshed, changeTools = "gograph_capabilities, gograph_stale and gograph_stats", "impact, context, plan, review"
	}
	b.WriteString("Before answering, every tool except " + unrefreshed + " checks source freshness and refreshes changed packages in the current analysis mode; precise graphs retry CHA/SSA after edits. ")
	b.WriteString("Tools are read-only unless their annotations say otherwise. ")
	if options.ToolSet == ToolSetCore {
		b.WriteString("This server lists only core tools (--tools core); gograph_call lists, describes and runs every other tool. ")
	}
	if readOnlyProfile {
		b.WriteString("This server exposes a fixed read-only analysis allowlist (--tools read-only), without sessions or persistent refresh; other gograph tools that a description names are not available here, and intention is accepted and ignored. This is not an OS sandbox; Go toolchain/cache/network policy still applies. ")
	}
	if options.PersistRefresh {
		b.WriteString("This server was started with --persist-refresh: a refresh may replace generated artifacts under .gograph. ")
	}
	if options.Scopes != nil {
		b.WriteString("Pass root (your absolute checkout path) when working in a git worktree; a path outside this repository and its worktrees is refused. ")
	}
	b.WriteString("Paged lists set next_cursor when truncated; pass it back as cursor. ")
	b.WriteString("Change selections (" + changeTools + "): ")
	b.WriteString(search.CurrentChangeSelectionContract)
	b.WriteString(" Results are JSON text; graph state is in _meta.gograph_graph_state, and a stale or degraded graph is also named in the text.")
	return b.String()
}

func persistRefreshDescription(description string) string {
	replacer := strings.NewReplacer(
		"Read-only; no persistent side effects.", "",
		"Read-only; no side effects.", "",
		"Read-only apart from temporary baseline extraction.", "Git baseline extraction uses a temporary directory that is removed after the call.",
		"Read-only; archives only a temp directory that is removed after the call.", "Git baseline extraction uses a temporary directory that is removed after the call.",
	)
	description = strings.Join(strings.Fields(replacer.Replace(description)), " ")
	return description + " Because this server was started with --persist-refresh, a successful stale-graph refresh may replace generated artifacts under .gograph before this tool runs."
}

// degradedGraphWarning names a served graph that is stale or whose refresh
// failed. The state is also attached as metadata, but agents read the text, so
// a degraded answer must say so where it is read.
func degradedGraphWarning(state graphstate.State, g *graph.Graph) string {
	failed := state.Refresh.Outcome == "failed"
	if state.Freshness != graphstate.FreshnessStale && !failed {
		return ""
	}
	root := ""
	if g != nil {
		root = " for " + g.Root
	}
	warning := fmt.Sprintf("WARNING: this answer comes from a stale graph%s (refresh %s", root, state.Refresh.Outcome)
	if state.Refresh.Diagnostic != "" {
		warning += ": " + state.Refresh.Diagnostic
	}
	return warning + "). Recent source changes may be missing and an empty result is not proof of absence; fix the refresh error or run `gograph build .`, then repeat the call."
}

func attachGraphState(result *mcp.CallToolResult, state graphstate.State) {
	if result == nil {
		return
	}
	if fields, ok := result.StructuredContent.(map[string]any); ok && fields["schema_version"] == "gograph.read.v1" {
		state.ReadDiagnostic, _ = fields["reason"].(string)
	}
	if result.Meta == nil {
		result.Meta = mcp.NewMetaFromMap(map[string]any{"gograph_graph_state": state})
	} else {
		if result.Meta.AdditionalFields == nil {
			result.Meta.AdditionalFields = make(map[string]any)
		}
		result.Meta.AdditionalFields["gograph_graph_state"] = state
	}

}

func inspectedGraphState(ctx context.Context, g *graph.Graph, source graphstate.Source, options ServerOptions) graphstate.State {
	config, _ := buildctx.ResolveOrDefaultWithOptions(ctx, graphRoot(g), buildctx.ResolveOptions{BuildTags: options.RequestedBuildTags, ExcludeDirs: options.ExcludeDirs})
	stale := search.StaleWithConfig(g, graphRoot(g), config)
	persistenceOutcome := "not_requested"
	if source == graphstate.SourcePersisted {
		persistenceOutcome = "persisted"
	}
	return graphstate.New(g, source, func() graphstate.Freshness {
		if stale.IsStale {
			return graphstate.FreshnessStale
		}
		return graphstate.FreshnessCurrent
	}(), graphstate.Refresh{Policy: "manual", Attempted: false, Outcome: "not_attempted"}, graphstate.Persistence{
		Requested: false,
		Outcome:   persistenceOutcome,
	})
}

// NewServer creates and returns the MCP server with all tools registered.
// version is passed in by the caller (cli.Version) so this package does not
// import internal/cli, which would create an import cycle.
func NewServer(
	g *graph.Graph,
	rebuild func() (*graph.Graph, error),
	buildGraph func(string) (*graph.Graph, error),
	buildBaseline func(context.Context, string) (*graph.Graph, error),
	version string,
	options ...ServerOptions,
) *server.MCPServer {
	selectedOptions := resolveServerOptions(options)
	readOnlyProfile := selectedOptions.ToolSet == ToolSetReadOnly
	graphState := selectedOptions.GraphState
	if graphState == nil {
		initialState := graphstate.New(g, graphstate.SourceInMemory, graphstate.FreshnessCurrent, graphstate.Refresh{
			Policy:    "automatic",
			Attempted: false,
			Outcome:   "not_attempted",
		}, graphstate.Persistence{Requested: selectedOptions.PersistRefresh, Outcome: "not_requested"})
		graphState = func() graphstate.State { return initialState }
	}
	serverOptions := []server.ServerOption{server.WithToolCapabilities(true), server.WithInstructions(serverInstructions(selectedOptions))}
	if selectedOptions.Scopes != nil {
		serverOptions = append(serverOptions, server.WithRoots())
	}
	s := server.NewMCPServer("gograph", version, serverOptions...)
	serverRoot := graphRoot(g)

	// sessionTools lists the tool names that manage the session lifecycle itself.
	// These are excluded from telemetry recording to avoid noise in the audit log.
	sessionTools := map[string]bool{
		"gograph_session_create":  true,
		"gograph_session_end":     true,
		"gograph_session_audit":   true,
		"gograph_session_cleanup": true,
	}
	type toolBehavior struct {
		readOnly    bool
		destructive bool
		idempotent  bool
		openWorld   bool
	}
	toolBehaviors := map[string]toolBehavior{
		"gograph_boundaries_create": {readOnly: false, destructive: false, idempotent: false},
		"gograph_doc":               {readOnly: true, destructive: false, idempotent: true, openWorld: true},
		"gograph_session_create":    {readOnly: false, destructive: false, idempotent: false},
		"gograph_session_end":       {readOnly: false, destructive: false, idempotent: false},
		"gograph_session_cleanup":   {readOnly: false, destructive: true, idempotent: true},
		"gograph_wiki":              {readOnly: false, destructive: true, idempotent: true},
	}
	refreshContext := selectedOptions.RefreshContext
	if refreshContext == nil {
		refreshContext = func(ctx context.Context) (*graph.Graph, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return rebuild()
		}
	}
	snapshots := newSnapshotManager(refreshContext, graphState)
	writeGate := make(chan struct{}, 1)
	var telemetryMu sync.Mutex

	addTool := func(tool mcp.Tool, handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)) {
		if readOnlyProfile && !readOnlyToolAllowed(tool.Name) {
			return
		}
		if tool.InputSchema.Properties == nil {
			tool.InputSchema.Properties = make(map[string]any)
		}
		if !readOnlyProfile && tool.Name != "gograph_session_audit" {
			tool.InputSchema.Properties["session_id"] = map[string]any{"type": "string", "description": "Session from session_create; omit for none."}
		}
		if !readOnlyProfile {
			tool.InputSchema.Properties["intention"] = map[string]any{"type": "string", "description": "Rationale; required with an active session."}
		}
		if selectedOptions.Scopes != nil {
			tool.InputSchema.Properties["root"] = map[string]any{"type": "string", "description": "Absolute path of your checkout or worktree (alias cwd)."}
		}
		if search.SupportsListPagination(strings.TrimPrefix(tool.Name, "gograph_")) {
			if tool.InputSchema.Properties == nil {
				tool.InputSchema.Properties = make(map[string]any)
			}
			tool.InputSchema.Properties["limit"] = map[string]any{"type": "integer", "default": search.DefaultResultsLimit, "minimum": 1, "maximum": search.MaxResultsLimit, "description": "Rows per page."}
			tool.InputSchema.Properties["cursor"] = map[string]any{"type": "string", "maxLength": 128, "description": "next_cursor from the previous page."}
		}
		behavior, ok := toolBehaviors[tool.Name]
		if !ok {
			behavior = toolBehavior{readOnly: true, idempotent: true}
		}
		// If a currently allowed tool ever becomes mutating, fail closed.
		if readOnlyProfile && !behavior.readOnly {
			return
		}
		readOnly := behavior.readOnly
		destructive := behavior.destructive
		idempotent := behavior.idempotent
		openWorld := behavior.openWorld
		if selectedOptions.PersistRefresh && toolRefreshesGraph(tool.Name) {
			readOnly = false
			destructive = true
			tool.Description = persistRefreshDescription(tool.Description)
		}

		tool.Annotations.ReadOnlyHint = &readOnly
		tool.Annotations.DestructiveHint = &destructive
		tool.Annotations.IdempotentHint = &idempotent
		tool.Annotations.OpenWorldHint = &openWorld

		// Scope attribution to each request, never to process-global environment.
		// Omit arguments/results from telemetry; preserve the owner's rationale.
		toolName := tool.Name
		instrumentedHandler := func(ctx context.Context, req mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
			if readOnlyProfile {
				if selectedOptions.PersistRefresh {
					return mcp.NewToolResultError("read-only tools cannot be combined with persistent refresh"), nil
				}
				args, _ := req.Params.Arguments.(map[string]any)
				if _, exists := args["session_id"]; exists {
					return mcp.NewToolResultError("session_id is not available in the read-only tool set"), nil
				}
				// Clients that always state a rationale stay usable; nothing records it.
				if _, exists := args["intention"]; exists {
					args = maps.Clone(args)
					delete(args, "intention")
					req.Params.Arguments = args
				}
			}
			if router := selectedOptions.Scopes; router != nil {
				routed, local, routeErr := router.route(ctx, s, toolName, req)
				if !local {
					return routed, routeErr
				}
			}
			args, _ := req.Params.Arguments.(map[string]any)
			callerID, _ := args["session_id"].(string)
			intention, _ := args["intention"].(string)
			for _, key := range []string{"session_id", "intention"} {
				if value, exists := args[key]; exists {
					if _, ok := value.(string); !ok {
						return mcp.NewToolResultError(key + " must be a string"), nil
					}
				}
			}
			if !readOnlyProfile {
				// End other callers' abandoned sessions first, as the CLI does,
				// so a forgotten session cannot refuse or absorb this call.
				_, _ = session.ExpireAbandonedSessionsAt(serverRoot, callerID)
				if !sessionTools[toolName] {
					if !readOnly {
						if err := session.GuardCallerMutationAt(serverRoot, callerID); err != nil {
							return mcp.NewToolResultError(err.Error()), nil
						}
					}
					activeID, err := session.ActiveCallerSessionAt(serverRoot, callerID)
					if err != nil {
						return mcp.NewToolResultError(err.Error()), nil
					}
					if activeID != "" && intention == "" {
						// A session created with an intention gives every call its default.
						intention = session.SessionIntentionAt(serverRoot, activeID)
					}
					if activeID != "" && intention == "" && toolName != "gograph_capabilities" && toolName != "gograph_stats" && toolName != "gograph_stale" && toolName != "gograph_wiki" && toolName != "gograph_doc" {
						return mcp.NewToolResultError(fmt.Sprintf("Active session %q requires an intention; supply intention with your technical rationale", activeID)), nil
					}
				}
			}
			if args, ok := req.Params.Arguments.(map[string]any); ok {
				for _, value := range args {
					if text, ok := value.(string); ok {
						if err := search.FileSelectorLimit(strings.TrimPrefix(toolName, "gograph_"), text); err != nil {
							return mcp.NewToolResultError(err.Error()), nil
						}
					}
				}
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if search.SupportsListPagination(strings.TrimPrefix(toolName, "gograph_")) {
				args, _ := req.Params.Arguments.(map[string]any)
				if boolArg(args, "mermaid") {
					if _, ok := args["limit"]; ok {
						return mcp.NewToolResultError("limit pages result rows, not Mermaid diagrams"), nil
					}
					if _, ok := args["cursor"]; ok {
						return mcp.NewToolResultError("cursor pages result rows, not Mermaid diagrams"), nil
					}
				}
			}
			// Serialize mutating tool bodies without making independent readers
			// wait for wiki generation or session operations.
			if !behavior.readOnly {
				select {
				case writeGate <- struct{}{}:
					defer func() { <-writeGate }()
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			start := time.Now()
			// An unselected plan/review is credited by the sessions active now,
			// not by those active when the call ends.
			var decided *session.UnselectedStart
			if !readOnlyProfile && callerID == "" && (toolName == "gograph_plan" || toolName == "gograph_review") {
				d, derr := session.UnselectedStartAt(serverRoot)
				if derr != nil {
					d = session.UnselectedStart{}
				}
				decided = &d
			}
			if !readOnlyProfile && !sessionTools[toolName] {
				defer func() {
					status := "success"
					if err != nil || ctx.Err() != nil || (result != nil && result.IsError) {
						status = "failure"
					}
					if err == nil && ctx.Err() == nil && result != nil && result.IsError {
						for _, content := range result.Content {
							if text, ok := content.(mcp.TextContent); ok && session.IsInvocationError(text.Text) {
								status = "invocation_error"
							}
						}
					}
					telemetryMu.Lock()
					_ = session.LogCallerCommandStartedAt(serverRoot, callerID, decided, strings.TrimPrefix(toolName, "gograph_"), mcpArgsAsCommandLine(req), intention, time.Since(start), status)
					telemetryMu.Unlock()
				}()
			}
			if requestRefreshesGraph(toolName, req) {
				snapshot, err := snapshots.acquire(ctx)
				if err != nil {
					return mcp.NewToolResultError(fmt.Sprintf("failed to refresh graph: %v", err)), nil
				}
				ctx = context.WithValue(ctx, requestSnapshotKey{}, snapshot)
			}
			result, err = handler(ctx, req)
			attachReadResult(toolName, result)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if result != nil {
				if pending, ok := result.StructuredContent.(pendingResults); ok {
					result = finishListResult(strings.TrimPrefix(toolName, "gograph_"), req, pending, queriesForRequest(ctx))
				}
			}
			if result != nil && requestRefreshesGraph(toolName, req) && (result.Meta == nil || result.Meta.AdditionalFields["gograph_graph_state"] == nil) {
				attachGraphState(result, ctx.Value(requestSnapshotKey{}).(requestSnapshot).state)
			}
			if result != nil && !result.IsError && requestRefreshesGraph(toolName, req) {
				snapshot := ctx.Value(requestSnapshotKey{}).(requestSnapshot)
				if warning := degradedGraphWarning(snapshot.state, snapshot.graph); warning != "" {
					result.Content = append([]mcp.Content{mcp.NewTextContent(warning)}, result.Content...)
				}
			}
			// Every answer is already its JSON text; a structuredContent copy
			// would send the same payload twice. Graph state stays in _meta.
			if result != nil {
				result.StructuredContent = nil
			}
			return result, err
		}

		s.AddTool(tool, instrumentedHandler)
		if ExposeToolsForTesting != nil {
			ExposeToolsForTesting[tool.Name] = instrumentedHandler
		}
	}

	// Tool: gograph_capabilities
	capabilitiesTool := mcp.NewTool("gograph_capabilities",
		mcp.WithDescription("List the running gograph server version, all available MCP tool names, and recommended agent workflows. Once the project-scoped MCP server has started, this tool has no additional graph-state prerequisite. WHEN TO USE: Call once per session to record the analysis instrument and orient before issuing analytical queries. NOT TO USE: Do not repeat after capabilities are cached in context. RETURNS: JSON with version, every registered tool name, recommended workflow sequences, and known static-analysis limitations; tool descriptions are in tools/list."),
	)
	addTool(capabilitiesTool, func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		startupGraph := "auto-builds an in-memory graph when it is missing, unreadable, unsafe, or uses an unsupported source policy"
		if selectedOptions.PersistRefresh {
			startupGraph = "auto-builds and publishes graph.json plus nine reports when the artifact is missing, unreadable, unsafe, or uses an unsupported source policy"
		}
		resp := map[string]any{
			"freshness_context":    graphstate.FreshnessContextDescription,
			"file_selector_limits": search.FileSelectorLimitDescription,
			"mutation_resolution":  search.MutationResolutionDescription,
			"summary":              "gograph MCP capabilities",
			"task_index":           search.TaskIndex,
			"version":              version,
			"tool_set":             toolSetCapabilities(selectedOptions.ToolSet),
			"installation":         installation.Inspect(version),
			"prerequisite":         "The MCP server loads only a regular, repository-confined .gograph/graph.json with the current source-policy marker and " + startupGraph + ". Whole graph, saved-baseline, validation, MCP-reload, and workspace-overlay JSON reads reject artifacts larger than " + graph.ArtifactLimitPhrase() + " before allocation; set " + graph.EnvMaxArtifactBytes + " to a size from 1 MiB to 8 GiB (default 1 GiB), or start the server with --max-artifact-size, which overrides it. That ceiling is not the soft --max-memory target. Startup recovery rebuilds an oversized graph from source. Its serialized root is ignored. Source-analysis tools compare selected-file content digests and the build/module fingerprint per call, then incrementally rebuild changed package ASTs after edits using the latest requested analysis mode and build tags selected at MCP startup; precise CHA/SSA enrichment remains repository-wide for selected project packages but does not build dependency SSA bodies, and separately attempts typed test-call attribution without making test compilation a prerequisite for production precision. Typed-only test targets are recomputed rather than restored as parser facts. Every refresh-backed result attaches gograph.graph-state.v1 provenance in _meta.gograph_graph_state. Each result is sent once, as compact JSON text without structuredContent: bounded row lists use gograph.results.v1, and native explain/changes retain their own schemas. A failed precise enrichment can therefore serve an explicitly marked in-memory fallback, and an operational refresh failure can serve the last trusted stale graph. Neither degraded state is silently published. A persisted graph from a different effective GOWORK or build selection is never served after a failed refresh. gograph_stale, gograph_changes without git_ref, and gograph_stats inspect that trusted persisted index, or the startup auto-build fallback when no usable artifact exists. Linked directories and linked or special files recognized as Go build inputs are excluded, while unrelated regular-file or dangling links with non-Go extensions do not block precision. Linked/non-regular Go tool metadata (go.mod, go.sum, go.work, go.work.sum, and vendor/modules.txt) is rejected before toolchain use. Applicable go.work members may be sibling modules beneath the nearest real Git checkout; without that boundary they remain confined beneath the workspace directory. Each member directory, go.mod, and optional go.sum is validated before cmd/go. Use the current binary for untrusted repositories because older binaries do not enforce this contract. Run `gograph build . --precise --tags=integration` for type-checked CHA/SSA enrichment of an explicitly tagged selection; MCP accepts the same --tags selector, adopts a newer precise graph, and re-runs precision after source changes without silently changing that context. `gograph doctor --json` reports persisted-artifact diagnostics. On constrained hosts, project MCP startup accepts `--memory-mode=low --max-memory=1GiB`; analysis_memory reports the requested/effective soft Go runtime memory target, which is not a hard RSS cap. Session lifecycle tools write local telemetry, gograph_session_cleanup deletes stale logs, gograph_boundaries_create writes configuration, and gograph_wiki writes documentation; wiki regeneration prunes only obsolete generator-owned package pages and preserves custom pages plus packages/README.md. Their repository-controlled paths use rooted regular-file operations that reject descendant links. Only calls explicitly selecting session_id append owner telemetry. Selected analytical calls require intention; unselected readers never require intentions or change another audit. Other callers' mutations/end/cleanup refuse naming the active session, while independent callers may create concurrently. MCP never inherits GOGRAPH_SESSION. Saved graph baselines must be regular files inside the project root, have no linked path component, and carry the exact current source-policy marker; their serialized root is ignored. gograph_doc rejects filesystem-shaped queries and source-tree links the Go toolchain may inspect across the selected root plus its effective module root, or the workspace root and member trees; .git and .gograph are excluded from that preflight. It invokes the local Go toolchain after repository source/metadata validation and is annotated open-world because dependency resolution follows the user's Go environment.",
			"transport_contract": map[string]any{
				"project_server_tools": 70,
				"cli_equivalent_tools": 66,
				"session_tools":        []string{"gograph_session_create", "gograph_session_end", "gograph_session_audit", "gograph_session_cleanup"},
				"standard_mapping":     "CLI <command> maps to MCP gograph_<command>",
				"special_mappings": map[string]string{
					"contract":            "gograph_api",
					"boundaries --create": "gograph_boundaries_create",
					"session create":      "gograph_session_create",
					"session end":         "gograph_session_end",
					"session audit":       "gograph_session_audit",
					"session cleanup":     "gograph_session_cleanup",
				},
				"workspace_server_tools": []string{"gograph_workspace_status", "gograph_workspace_query", "gograph_workspace_path", "gograph_workspace_impact"},
				"workspace_server_note":  "The four workspace tools are exposed by `gograph workspace mcp`, not this project-scoped server; they share native result implementations with CLI workspace status/query/path/impact.",
				"cli_only_operations":    []string{"build", "validate", "doctor", "gate", "snapshot", "add-claude-plugin", "hook-guard", "hook", "mcp startup", "workspace build/member refresh", "workspace mcp startup", "whatsnew", "help"},
				"version_source":         "The top-level version field records the running MCP server binary; the standalone CLI version command has no separate MCP tool.",
				"presentation":           "CLI flags/envelopes and typed MCP arguments/content may differ; paired operations share functional semantics.",
			},
			"result_pagination": map[string]any{
				"schema":             search.ResultsSchemaVersion,
				"commands":           append([]string{}, search.ListPaginationCommands...),
				"default_limit":      search.DefaultResultsLimit,
				"max_limit":          search.MaxResultsLimit,
				"native_byte_budget": search.MaxResultsBytes,
				"fields":             []string{"schema_version", "command", "status", "limit", "offset", "count", "total", "returned", "truncated", "next_cursor", "results"},
				"cursor":             "opaque token bound to graph content, command, and filtered result identities; changing page size is allowed; changed content or results require restarting",
				"transport":          "MCP sends the native page once as JSON text; CLI retains its standard envelope/results array and exposes the same pagination fields",
				"oversized_row":      "refused with narrowing/source guidance; no field truncation",
				"presentation":       "--files-only keeps a full deduplicated file census; do not combine row pagination with files-only or Mermaid",
			},
			"query_lifecycle": map[string]any{
				"concurrency":            "refresh/publication is serialized; query handlers retain immutable per-request graph and provenance snapshots",
				"cancellation":           "request cancellation reaches Go context resolution and package loading plus checks between parsing/enrichment stages and before artifact commit; cancellation is cooperative",
				"commit_boundary":        "a started artifact commit finishes its set; cancellation does not promise rollback",
				"indexes":                "current fingerprint owns lazy SQL classification, sorted routes, reverse calls, and test attribution/reachability; old snapshots live only while retained by active queries",
				"workspace_verification": "16-entry positive receipt cache keyed by root, input fingerprint, and artifact bytes; member source/path/ownership/freshness checks always run",
				"binary_upgrade":         "restart a running MCP server after installation; verify this payload's version",
			},
			"http_resolution": map[string]any{
				"extraction":   "net_http_v2: package Get/Post/PostForm/Head and possible NewRequest/NewRequestWithContext construction; client receiver methods and arbitrary URL builders are not inferred",
				"dynamic_urls": "bounded lexical base + static suffix; workspace repository.http_clients maps base or env:KEY to authority_id with optional path_prefix",
				"trust":        "no runtime environment reads or hostname guesses; authority ownership is selected-scope only; request construction remains possible",
				"diagnostics":  "workspace query returns filtered http_unresolved evidence; verified workspace status reports http_unresolved_by_scope counts; unresolved facts never traverse",
			},
			"change_evaluation": map[string]any{
				"current_graph_selection": search.CurrentChangeSelectionContract,
				"schema":                  "gograph.changes.v1",
				"evaluation":              []string{"complete", "partial", "cannot_evaluate"},
				"declaration_statuses":    []string{"new", "modified", "deleted", "excluded", "unknown"},
				"comparison":              "declaration fingerprints include bodies and ignore formatting/comments; recorded platform/build tags are reused, current module ownership is rediscovered, package names and repeated initializers are retained; Git mode extracts a confined declaration baseline without compilation",
				"failure":                 "unsafe sources and parsing failures are diagnostics, never deletion proof; missing legacy digests are unknown; incomplete CLI evaluation exits 2",
			},
			"impact_certainty": map[string]any{
				"default":    "conservative repository impact includes explicitly labeled exact and possible paths",
				"exact_only": "CLI --exact-only / MCP exact_only=true excludes paths depending on possible evidence",
				"identity":   "resolved call identities never fall back to conflicting display names",
				"mermaid":    "dotted possible edges; complete transitive reachability without a silent hop cutoff",
			},
			"explore_response_modes": map[string]any{
				"standard":  "default limit 10; ranked matches plus selected source, direct callers/callees/tests, and exact identity impact",
				"compact":   "compact=true; default limit 5; ranked matches, selected node/role, complete totals, and explicit omissions without evidence bodies",
				"deep":      "deep=true; default limit 25; standard response plus bounded depth-3 exact callers/callees with stable identity and provenance, selected package context, and explanation",
				"selection": "compact and deep are mutually exclusive; an explicit 1-100 limit overrides the selected mode default; ambiguous selections omit deep expansion until an exact identity is supplied",
				"precision": "possible dispatch is excluded from exact impact and deep traversal; synthetic forwarders are crossed transparently",
				"parity":    "CLI explore and MCP gograph_explore return the same native gograph.explore.v1 value for equivalent mode, exact, query, and limit inputs",
			},
			"sql_static_classification": map[string]any{
				"schema":             search.SQLSchemaVersion,
				"dialect":            "PostgreSQL static SQL literals; not runtime-generated SQL and not full syntax validation",
				"extraction":         "direct literals plus statically resolvable local or same-file package const/var declarations, straight-line assignments, and bounded string concatenations; runtime-generated SQL remains excluded",
				"filters":            []string{"raw term substring", "repeatable tables", "repeatable verbs", "repeatable accesses", "function substring", "module", "no_tests"},
				"composition":        "different categories AND-compose; repeated tables, verbs, and accesses OR-compose",
				"classification":     "operation/access/table metadata reports exact, partial, or unknown instead of inventing unsupported facts; CTEs resolve to the actual operation, data-modifying CTEs elevate access and retain write tables, and ON CONFLICT remains INSERT",
				"compatibility":      "tests remain included unless no_tests=true; legacy artifacts are classified at query time",
				"pagination":         "default 100, maximum 200, 64 KiB page budget, opaque next_cursor bound to graph content and normalized filters; restart after a snapshot change",
				"transport_parity":   "CLI sql and MCP gograph_sql execute QuerySQL and return the same gograph.sql.v1 native page; CLI JSON adds its generic envelope and mirrors pagination fields",
				"supported_verbs":    []string{"SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "CREATE", "ALTER", "DROP", "TRUNCATE"},
				"supported_accesses": []string{"read", "write", "ddl"},
			},
			"path_ranking": map[string]any{
				"order":       []string{"exact before ambiguous/possible", "shorter paths", "production before tests", "typed resolution before heuristics", "fewer cross-repository transitions"},
				"tie_breaker": "canonical relationship identity and provenance",
				"scope":       "shared by CLI path, gograph_path, workspace path, and gograph_workspace_path",
			},
			"refresh_persistence": map[string]any{
				"enabled":            selectedOptions.PersistRefresh,
				"artifact_directory": ".gograph",
				"scope":              "latest successful refresh only; not a multi-branch cache",
				"artifact_set":       "graph.json plus nine Markdown reports; .artifacts.lock remains as operational coordination state",
				"updates_gitignore":  false,
				"failure_behavior":   "startup publication failure prevents serving; later failures serve the fresh in-memory graph with persistence=failed and retry publication without rebuilding",
				"tool_annotations":   "refresh-capable tools are non-read-only only when persistence is enabled",
			},
			"graph_state": map[string]any{
				"schema":             graphstate.SchemaVersion,
				"axes":               []string{"source: persisted|in_memory|unknown", "freshness: current|stale|unknown", "completeness: complete|partial|unknown", "precision: ast|precise|fallback|unknown"},
				"refresh_reporting":  "refresh policy, attempted flag, outcome, and bounded diagnostic are independent from graph health",
				"persistence":        "requested flag, outcome, and bounded diagnostic are independent; fallback and stale graphs are never silently published",
				"transport":          "refresh-backed tools attach per-request provenance in _meta.gograph_graph_state; results are compact JSON text without structuredContent; stale, default changes, and stats attach the state they inspected",
				"degraded_serving":   "failed precise enrichment may serve current in-memory fallback; ordinary refresh failure may serve the last trusted stale graph; a mismatched Go build context still fails closed",
				"cli_correspondence": "repository graph-backed CLI --json envelopes expose the same graph_state schema; CLI text stats/stale report the persisted state",
			},
			"scope": scopeCapabilities(selectedOptions.Scopes),
			"analysis_memory": map[string]any{
				"mode":                       selectedOptions.MemoryMode,
				"requested_max_memory_bytes": selectedOptions.RequestedMaxMemoryBytes,
				"effective_max_memory_bytes": selectedOptions.EffectiveMaxMemoryBytes,
				"limit_semantics":            "soft Go runtime memory target; RSS, toolchain subprocesses, and memory-mapped files can exceed it",
				"result_semantics":           "low mode changes GC and phase scheduling only; it does not reduce graph precision",
			},
			"analysis_build_context": map[string]any{
				"requested_build_tags": append([]string{}, selectedOptions.RequestedBuildTags...),
				"effective_build_tags": append([]string{}, selectedOptions.EffectiveBuildTags...),
				"exclude_dirs":         append([]string{}, selectedOptions.ExcludeDirs...),
				"exclusion_semantics":  "literal repository-relative directory subtrees excluded from AST and precise targets; imported dependencies and source safety checks remain enforced",
				"excluded_symlinks":    "directory symlinks beneath excluded real directories are masked from precise production/test loading with a temporary deletion overlay; linked Go inputs and metadata remain errors; an existing Go overlay conflicts; standalone doc keeps its strict preflight",
				"selection_semantics":  "explicit --tags replaces GOFLAGS -tags; without --tags, cmd/go resolves inherited GOFLAGS normally",
				"refresh_semantics":    "all MCP in-memory and persisted refreshes retain this startup build-tag and directory-exclusion selection",
				"artifact_semantics":   "a persisted graph from a different effective GOWORK or build selection is stale and is not silently served",
			},
			"mermaid": map[string]any{
				"parameter": "set mermaid=true to return Markdown-fenced Mermaid instead of structured JSON",
				"tools":     []string{"gograph_callers", "gograph_callees", "gograph_impact", "gograph_endpoint", "gograph_dependents", "gograph_deps", "gograph_path", "gograph_coupling"},
			},
			"tools": []string{
				"gograph_capabilities",
				"gograph_stale",
				"gograph_session_create",
				"gograph_session_end",
				"gograph_session_audit",
				"gograph_session_cleanup",
				"gograph_query",
				"gograph_strings",
				"gograph_explore",
				"gograph_focus",
				"gograph_context",
				"gograph_plan",
				"gograph_review",
				"gograph_risk",
				"gograph_callers",
				"gograph_callees",
				"gograph_impact",
				"gograph_implementers",
				"gograph_interfaces",
				"gograph_fields",
				"gograph_source",
				"gograph_node",
				"gograph_orphans",
				"gograph_boundaries",
				"gograph_boundaries_create",
				"gograph_endpoint",
				"gograph_api",
				"gograph_routes",
				"gograph_flow",
				"gograph_errorflow",
				"gograph_imports",
				"gograph_dependents",
				"gograph_deps",
				"gograph_envs",
				"gograph_tests",
				"gograph_coverage",
				"gograph_uncovered",
				"gograph_identity",
				"gograph_hotspot",
				"gograph_httpcalls",
				"gograph_changes",
				"gograph_path",
				"gograph_complexity",
				"gograph_coupling",
				"gograph_returnusage",
				"gograph_arity",
				"gograph_concurrency",
				"gograph_fixtures",
				"gograph_godobj",
				"gograph_skeleton",
				"gograph_mutate",
				"gograph_sql",
				"gograph_errors",
				"gograph_embeds",
				"gograph_public",
				"gograph_usages",
				"gograph_literals",
				"gograph_constructors",
				"gograph_schema",
				"gograph_globals",
				"gograph_mocks",
				"gograph_explain",
				"gograph_stats",
				"gograph_trace",
				"gograph_diagram",
				"gograph_check",
				"gograph_summary",
				"gograph_untested",
				"gograph_doc",
				"gograph_wiki",
			},
			"recommended_workflows": map[string][]string{
				"session_start":   {"READ llm-wiki/index.md", "READ llm-wiki/project.md", "READ llm-wiki/agent-rules.md", "READ llm-wiki/agent-contract.md", "CLI gograph doctor --json", "gograph_summary", "gograph_stale"},
				"initial_explore": {"gograph_explore with compact=true", "retry gograph_explore in standard or deep=true mode only when more evidence is needed", "gograph_focus or a specialized tool when a complete section is needed"},
				"before_edit":     {"gograph_context", "gograph_plan"},
				"after_edit":      {"gograph_review", "gograph_risk", "gograph_api", "gograph_boundaries"},
				"error_changes":   {"gograph_errorflow", "gograph_review"},
				"security_audit":  {"gograph_flow", "gograph_source", "gograph_callers"},
				"api_changes":     {"gograph_api", "gograph_review"},
			},
			"limitations": []string{
				"Precise route analysis names the factory and follows a statically known returned function or closure through at most eight factory calls; the returned handler is not resolved for dynamic or multiple returns.",
				"AST route analysis checks supported router import provenance; precise builds check router types and local path/function-handler adapters. Unresolved local types remain explicit route candidates in AST mode; run gograph build . --precise to check them. Unsupported types are excluded.",
				"Empty AST-only tests, envs and usages answers may be incomplete and recommend gograph build . --precise in text, JSON and MCP.",
				"Package-level variable and constant usages require a precise build and exclude local shadowing. AST-only graphs do not record these references.",
				"File-qualified symbol selectors use path/to/file.go:Name or path/to/file.go:Receiver.Method ((*Receiver).Method also works); the file may also be qualified by its full import path, or given as a bare file name when no directory is needed. pkg.Name selects package-level symbols only. callers and callees match exact spellings first and never also select longer names, and file selectors find callers on AST graphs too; a file selector that matches nothing names the real ones. Deleted-symbol review reports declaration evidence only, not historical callers, tests or risk.",
				"Precise environment analysis recognizes constant keys called through function parameters with an observed os.Getenv fallback, including one same-package helper. These are conditional reads; arbitrary getter propagation and dynamic keys are not resolved.",
				"Installation comparison reads local Go executable metadata without execution or network access. Only this server and its PATH binary are compared; separate running MCP processes, wrappers and unversioned builds cannot be inspected. Restart servers after upgrading.",
				"gograph is static analysis.",
				"MCP tools do not execute target repository code.",
				"The MCP transport is local stdio. Default AST analysis does not call application services, but indexing asks the installed Go toolchain for effective build/module context. Precise analysis additionally type-loads packages and gograph_doc runs go doc; dependency/toolchain resolution follows the user's configured module/cache/network policy and remains open-world.",
				"Repository-directed source, Go build inputs, module/workspace metadata, configs, and persisted-index reads reject relevant linked or special entries. Applicable workspace members are confined beneath their workspace directory and validated before cmd/go; precise package loading and gograph_doc reject source-tree links the Go toolchain may inspect across the selected root plus its effective module root, or the workspace root and member trees (.git/.gograph excluded). Graphs missing the current source-policy marker are rebuilt, and serialized roots are ignored. Older binaries do not enforce this contract and should not be used for untrusted repositories.",
				"Errorflow uses heuristic static call-graph and AST reference analysis. It does not perform SSA or full data-flow tracking.",
				"Security flow analysis is interprocedural and path-insensitive, with call/return context for the 3 most recent call sites by default (context depth up to 16; deeper returns that lose their call site are kept at low confidence), bounded by a size-derived work budget that reports incomplete runs explicitly. Findings are review leads, not proof; unresolved external calls lower confidence.",
				"Ambiguous short names can be disambiguated in MCP tools whose symbol argument advertises standard Go dot-separated package qualification or fully-qualified IDs. gograph_callers additionally supports Interface.Method and expands every recorded precise implementation.",
				"Precise interface dispatch uses conservative CHA unless SSA proves one concrete dynamic receiver type at the call site. A single visible implementation is never enough to claim exactness. Open invokes retain every valid named in-repository implementation, including promoted methods through hidden traversal-only wrapper edges; reflection, unsafe, plugins, unresolved function values, test-only packages, unnamed concrete types, and module-external implementations can remain incomplete.",
				"Test-call attribution is independent from production precision. AST graphs use selector-name heuristics; precise builds bind direct calls and single-assignment non-escaping concrete interface locals exactly while retaining open interface candidates as possible. typed_partial means some tests stayed heuristic. Transitive tests/untested propagate uncertainty, and static attribution never proves runtime coverage.",
				"Constant Gin/Echo/Fiber Group prefixes and Chi Route closure prefixes are composed statically, including nested groups. Variadic Gin/Fiber registrations use the final argument as the terminal handler; Echo retains its path, handler, middleware ordering. Dynamically computed prefixes remain unresolved; search those routes by their known suffix or handler symbol.",
			},
		}
		if readOnlyProfile {
			for _, section := range []string{"task_index", "mutation_resolution", "sql_static_classification", "http_resolution", "path_ranking"} {
				delete(resp, section) // about tools this set does not have
			}
			resp = withoutUnlistedTools(resp).(map[string]any)
			resp["prerequisite"] = "Source analysis refreshes in memory; session telemetry and persistent refresh are disabled. The fixed allowlist does not sandbox cmd/go or restrict existing repository/worktree scope selection. Consult tools/list for available arguments and graph-state metadata for freshness and precision."
			resp["transport_contract"] = map[string]any{
				"project_server_tools": len(readOnlyTools),
				"session_tools":        []string{},
				"note":                 "Only listed analysis tools are callable; no forwarding tool.",
			}
			resp["recommended_workflows"] = map[string][]string{
				"initial_explore": {"gograph_explore with compact=true", "gograph_focus"},
				"before_edit":     {"gograph_context", "gograph_plan"},
				"after_edit":      {"gograph_review", "gograph_tests"},
			}
			resp["mermaid"] = map[string]any{
				"parameter": "set mermaid=true to return Markdown-fenced Mermaid instead of structured JSON",
				"tools":     []string{"gograph_callers", "gograph_callees", "gograph_impact"},
			}
		}
		data, err := json.Marshal(resp)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_query
	queryTool := mcp.NewTool("gograph_query",
		mcp.WithBoolean("no_tests", mcp.Description("Exclude rows located in *_test.go files, matching CLI --no-tests")),
		mcp.WithDescription("Search the graph index for symbols, packages, files, and import edges that match one or more keyword substrings (OR semantics). Receiver.Method terms match those methods. WHEN TO USE: Exploring by keyword when the package is unknown. NOT TO USE: When you already know the exact symbol (use gograph_source or gograph_node); for package dependency trees (use gograph_deps). RETURNS: Matching symbols, files, and imports (declarations of constraint-excluded files carry resolution_status inactive); empty when no terms match."),
		mcp.WithString("term", mcp.Description("One keyword search term (e.g. 'AuthService' or a route path such as '/api/v1/users/{id}')")),
		mcp.WithString("query", mcp.Description("Alias of term")),
		mcp.WithArray("terms", mcp.Description("Optional list of keyword terms combined with OR semantics"), mcp.WithStringItems()),
		mcp.WithString("package", mcp.Description("Package name, dir or import path filter; alone, lists its declarations")),
	)
	addTool(queryTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		var terms []string
		for _, name := range []string{"term", "query"} {
			if value, exists := args[name]; exists {
				term, ok := value.(string)
				if !ok {
					return mcp.NewToolResultError(name + " must be a string"), nil
				}
				if term != "" {
					terms = append(terms, term)
				}
			}
		}
		if rawTerms, ok := args["terms"].([]any); ok {
			for _, raw := range rawTerms {
				if term, ok := raw.(string); ok && term != "" {
					terms = append(terms, term)
				}
			}
		} else if rawTerms, ok := args["terms"].([]string); ok {
			terms = append(terms, rawTerms...)
		}
		pkg, _ := args["package"].(string)
		if len(terms) == 0 && pkg == "" {
			return mcp.NewToolResultError("provide term, at least one terms entry, or package"), nil
		}
		var results []search.Result
		if len(terms) == 0 {
			results = search.Declarations(g, func(string) bool { return true })
		} else {
			results = search.Query(g, terms)
		}
		var note string
		if pkg != "" {
			scope, err := search.ResolvePackageScope(g, pkg)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			results, note = scope.FilterWithNote(results)
		}
		if boolArg(args, "no_tests") {
			results = search.WithoutTestResults(results)
		}
		result := formatResults(g, results)
		if note != "" {
			result.Content = append(result.Content, mcp.NewTextContent("NOTE: "+note))
		}
		return result, nil
	})

	// Tool: gograph_strings
	stringsTool := mcp.NewTool("gograph_strings",
		mcp.WithDescription("Search Go string literals in the indexed source files for one or more case-insensitive substrings (OR semantics), returning file, line, the literal, and its enclosing function. Route-shaped terms match any path-parameter spelling (:id, {id}, *id). Unreadable files are named in a warning. WHEN TO USE: To find raw route strings, URLs, SQL fragments, header names, or messages that are not symbols, instead of grep. NOT TO USE: For symbols (use gograph_query) or registered routes with handlers (use gograph_routes). RETURNS: gograph.results.v1 rows of kind string with total/returned/truncated/next_cursor."),
		mcp.WithString("term", mcp.Description("Substring to find inside string literals (e.g. '/api/setup/license')")),
		mcp.WithString("query", mcp.Description("Alias of term")),
		mcp.WithArray("terms", mcp.Description("Optional list of substrings combined with OR semantics"), mcp.WithStringItems()),
		mcp.WithBoolean("no_tests", mcp.Description("Exclude *_test.go files")),
		mcp.WithString("package", mcp.Description("Package name, dir or import path filter")),
		mcp.WithInteger("limit", mcp.Description("Maximum rows in this page")),
		mcp.WithString("cursor", mcp.Description("Opaque next_cursor from the previous gograph_strings result")),
	)
	addTool(stringsTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		var terms []string
		for _, name := range []string{"term", "query"} {
			if value, exists := args[name]; exists {
				term, ok := value.(string)
				if !ok {
					return mcp.NewToolResultError(name + " must be a string"), nil
				}
				if term != "" {
					terms = append(terms, term)
				}
			}
		}
		if rawTerms, exists := args["terms"]; exists {
			list, ok := rawTerms.([]any)
			if !ok {
				return mcp.NewToolResultError("terms must be an array of strings"), nil
			}
			for _, raw := range list {
				term, ok := raw.(string)
				if !ok {
					return mcp.NewToolResultError("terms must be an array of strings"), nil
				}
				if term != "" {
					terms = append(terms, term)
				}
			}
		}
		if len(terms) == 0 {
			return mcp.NewToolResultError("provide term or at least one terms entry"), nil
		}
		results, diagnostic, err := search.StringLiterals(g, terms, !boolArg(args, "no_tests"))
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		var note string
		if pkg, _ := args["package"].(string); pkg != "" {
			scope, err := search.ResolvePackageScope(g, pkg)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			results, note = scope.FilterWithNote(results)
		}
		result := formatResults(g, results)
		if diagnostic != "" {
			result.Content = append(result.Content, mcp.NewTextContent("WARNING: "+diagnostic))
		}
		if note != "" {
			result.Content = append(result.Content, mcp.NewTextContent("NOTE: "+note))
		}
		return result, nil
	})

	// Tool: gograph_explore
	exploreTool := mcp.NewTool("gograph_explore",
		mcp.WithDescription("Explore a lexical term or Go symbol in one bounded call. Standard mode combines ranked matches with selected-symbol source, direct callers/callees, tests, and exact impact. compact=true returns discovery, selected-node metadata, role, complete counts, and explicit omitted_sections while suppressing token-heavy bodies (default limit 5). deep=true retains standard evidence and adds bounded depth-3 exact identity callers/callees, package context, and explanation (default limit 25). compact and deep are mutually exclusive; an explicit limit overrides their defaults. Possible dispatch is excluded from bundled identity impact and deep traversals. Question-like text is lexical, not model-interpreted. Focused tools remain authoritative for complete output. RETURNS: shared gograph.explore.v1 with mode, selection_basis, ambiguity, totals, truncation, and omission metadata."),
		mcp.WithString("query", mcp.Required(), mcp.Description("A symbol, fully-qualified ID, lexical feature term, or short question-like phrase to explore")),
		mcp.WithInteger("limit", mcp.Description("Maximum rows returned per section, clamped to 1-100; defaults to 5 compact, 10 standard, or 25 deep")),
		mcp.WithBoolean("exact", mcp.Description("Require exact resolution for selected-symbol context; broad lexical matches remain visible")),
		mcp.WithBoolean("compact", mcp.Description("Low-token response: matches, selected node/role, complete counts, and explicit omissions; mutually exclusive with deep")),
		mcp.WithBoolean("deep", mcp.Description("Expanded response: standard evidence plus bounded depth-3 exact callers/callees, package context, and explanation; mutually exclusive with compact")),
	)
	addTool(exploreTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		query, ok := args["query"].(string)
		if !ok || strings.TrimSpace(query) == "" {
			return mcp.NewToolResultError("query must be a non-empty string"), nil
		}
		compact := boolArg(args, "compact")
		deep := boolArg(args, "deep")
		if compact && deep {
			return mcp.NewToolResultError("compact and deep are mutually exclusive"), nil
		}
		mode := search.ExploreModeStandard
		if compact {
			mode = search.ExploreModeCompact
		} else if deep {
			mode = search.ExploreModeDeep
		}
		limit, err := intArg(args, "limit", search.DefaultExploreLimitForMode(mode), 1, search.MaxExploreLimit)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		result := search.Explore(g, graphRoot(g), query, search.ExploreOptions{
			Limit: limit,
			Exact: boolArg(args, "exact"),
			Mode:  mode,
		})
		data, err := json.Marshal(result)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_focus
	focusTool := mcp.NewTool("gograph_focus",
		mcp.WithDescription("Extract a comprehensive structural summary of one Go package: all files, defined symbols, internal call edges, and package-level imports. WHEN TO USE: When orienting to an unfamiliar package before editing it — provides a full map of what the package contains and how it connects to the rest of the codebase. NOT TO USE: For a single symbol's details (use gograph_context or gograph_source); for global keyword searches (use gograph_query). RETURNS: All files, symbol names, call edges, and import paths within the package; empty when the package is not found."),
		mcp.WithString("package", mcp.Required(), mcp.Description("The package path or name to focus on (e.g., 'internal/auth')")),
	)
	addTool(focusTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		pkg, ok := args["package"].(string)
		if !ok {
			return mcp.NewToolResultError("package must be a string"), nil
		}
		results := search.Focus(g, pkg)
		return formatResults(g, results), nil
	})

	// Tool: gograph_callers
	callersTool := mcp.NewTool("gograph_callers",
		mcp.WithDescription("Find functions and methods that call the specified function or interface method. Defaults to one-hop fan-in; depth 2-10 expands callers-of-callers. In a precise graph, Interface.Method expands through all recorded implementations and reports a shared source call site once. In an AST graph, a method call whose receiver type is spelled in the calling function (receiver, typed parameter or var, composite literal, then struct fields), or that is called directly on T{}, new(T) or x.(T), is not matched to a same-name method of another type, and a receiver of a package outside the graph (bytes.Buffer) matches no repository method; unknown receivers stay candidates. WHEN TO USE: Before renaming, removing, or changing a function or interface method signature. NOT TO USE: For unbounded upstream blast radius (use gograph_impact); for downstream callees (use gograph_callees). RETURNS: Caller symbols with package paths, file locations, and call-site line numbers; with mermaid=true, Mermaid flowchart text."),
		mcp.WithString("function", mcp.Required(), mcp.Description("The target function or method (supports short name 'BuildGraph', interface notation 'Repository.Delete', concrete dot-notation 'Store.Delete', or a fully-qualified ID)")),
		mcp.WithInteger("depth", mcp.Description("Traversal depth from 1 to 10 (default 1)")),
		mcp.WithBoolean("no_tests", mcp.Description("Exclude call edges originating in *_test.go files")),
		mcp.WithBoolean("exact", mcp.Description("Require an exact symbol-name or fully-qualified-ID match")),
		mcp.WithBoolean("mermaid", mcp.Description("Return Mermaid flowchart text instead of the normal response")),
	)
	addTool(callersTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		fn, ok := args["function"].(string)
		if !ok {
			return mcp.NewToolResultError("function must be a string"), nil
		}
		depth, err := intArg(args, "depth", 1, 1, 10)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		includeTests := !boolArg(args, "no_tests")
		exact := boolArg(args, "exact")
		if boolArg(args, "mermaid") {
			return mcp.NewToolResultText(search.CallersToMermaid(g, fn, depth, includeTests, exact)), nil
		}
		var results []search.Result
		if depth > 1 {
			results = search.CallersDepth(g, fn, depth, includeTests, exact)
		} else {
			results = search.Callers(g, fn, includeTests, exact)
		}
		return formatResults(g, results), nil
	})

	// Tool: gograph_callees
	calleesTool := mcp.NewTool("gograph_callees",
		mcp.WithDescription("Find functions and methods called by the specified function. Defaults to one-hop fan-out; depth 2-10 expands the downstream call graph. WHEN TO USE: To understand a function's downstream dependencies. NOT TO USE: For upstream callers (use gograph_callers); for package dependency trees (use gograph_deps). RETURNS: Callee symbols with package paths, file locations, and call-site line numbers; with mermaid=true, Mermaid flowchart text."),
		mcp.WithString("function", mcp.Required(), mcp.Description("The name of the calling function to inspect callees for (supports short name 'Serve', dot-notation 'graph.Graph.Build', or fully-qualified ID)")),
		mcp.WithInteger("depth", mcp.Description("Traversal depth from 1 to 10 (default 1)")),
		mcp.WithBoolean("no_tests", mcp.Description("Exclude call edges originating in *_test.go files")),
		mcp.WithBoolean("mermaid", mcp.Description("Return Mermaid flowchart text instead of the normal response")),
	)
	addTool(calleesTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		fn, ok := args["function"].(string)
		if !ok {
			return mcp.NewToolResultError("function must be a string"), nil
		}
		depth, err := intArg(args, "depth", 1, 1, 10)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		includeTests := !boolArg(args, "no_tests")
		if boolArg(args, "mermaid") {
			return mcp.NewToolResultText(search.CalleesToMermaid(g, fn, depth, includeTests)), nil
		}
		var results []search.Result
		if depth > 1 {
			results = search.CalleesDepth(g, fn, depth, includeTests)
		} else {
			results = search.Callees(g, fn, includeTests, false)
		}
		return formatResults(g, results), nil
	})

	// Tool: gograph_implementers
	implementersTool := mcp.NewTool("gograph_implementers",
		mcp.WithDescription("Find all concrete structs that implement a named Go interface. Type-checked production results are merged with AST-discovered implementations from test files because production package loading excludes test variants. Type-checked production results merge AST-discovered test-file fakes; set test_only=true to restrict to structs in *_test.go files (mocks/stubs). WHEN TO USE: When tracing polymorphism, locating dependency injection points, or finding all mock implementations of an interface. NOT TO USE: For interfaces a struct satisfies — inverse direction (use gograph_interfaces instead); for struct fields (use gograph_fields). RETURNS: List of implementing struct names with package paths and file locations; empty when no struct implements the interface."),
		mcp.WithString("interface", mcp.Required(), mcp.Description("The name of the interface (e.g., 'AuthService')")),
		mcp.WithBoolean("test_only", mcp.Description("If true, return only structs defined in test or mock files (replaces gograph_mocks)")),
	)
	addTool(implementersTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		iface, ok := args["interface"].(string)
		if !ok {
			return mcp.NewToolResultError("interface must be a string"), nil
		}
		if testOnly, _ := args["test_only"].(bool); testOnly {
			results := search.Mocks(g, iface)
			return formatResults(g, results), nil
		}
		results := search.Implementers(g, iface)
		return formatResults(g, results), nil
	})

	// Tool: gograph_fields
	fieldsTool := mcp.NewTool("gograph_fields",
		mcp.WithDescription("Extract all declared fields from a named Go struct: field names, Go types, and raw struct tag strings (json, db, yaml, gorm, etc.). WHEN TO USE: When mapping JSON/DB serialization tags, inspecting struct layouts, or enumerating fields before adding a new one. NOT TO USE: For methods on the struct (use gograph_node or gograph_source); for all struct initialization sites (use gograph_literals). RETURNS: Array of field entries with name, type, and tag string; empty when the struct is not found."),
		mcp.WithString("struct", mcp.Required(), mcp.Description("The exact name of the target struct to inspect fields for (e.g., 'Config', 'User')")),
	)
	addTool(fieldsTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		structName, ok := args["struct"].(string)
		if !ok {
			return mcp.NewToolResultError("struct must be a string"), nil
		}
		results := search.Fields(g, structName)
		return formatResults(g, results), nil
	})

	// Tool: gograph_source
	sourceTool := mcp.NewTool("gograph_source",
		mcp.WithDescription("Retrieve verbatim Go source for a named function, method, struct, interface, type, variable, or constant. Reads are confined to regular .go files in the repository (no symlinks). Oversized declarations name a line range that fits. WHEN TO USE: To read one declaration without loading a large file. NOT TO USE: call hierarchy (gograph_callers/gograph_callees); metadata only (gograph_node). RETURNS: Raw Go source blocks with file paths and line numbers, or a named refusal: absent symbol, ambiguity with candidates, unsafe/unreadable source, invalid indexed range, or source over 65536 bytes (with its size). `lines` (START-END, file line numbers) returns only that part of the declaration; `symbol` may then also be an indexed .go file path to read any region of that file, including its imports, or give the range itself (file.go:START-END). `head` N returns the first N lines and names the selector for the rest."),
		mcp.WithString("symbol", mcp.Required(), mcp.Description("The name of the symbol to retrieve source for (supports short name 'ValidateToken', dot-notation 'graph.Graph', full ID, or Type.Field); a .go path or unique file name: its outline, with lines a region")),
		mcp.WithString("lines", mcp.Description("Optional file line range START-END (1-based, inclusive). Limits the answer to those lines of the declaration, or of the file when symbol is a .go path")),
		mcp.WithString("package", mcp.Description("Package name, dir or import path; picks among same-named symbols (not with lines)")),
		mcp.WithInteger("head", mcp.Description("Return only the first N lines")),
	)
	addTool(sourceTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		sym, ok := args["symbol"].(string)
		if !ok {
			return mcp.NewToolResultError("symbol must be a string"), nil
		}
		head, err := integerArg(args, "head", 0)
		if err != nil || head < 0 || (head == 0 && args["head"] != nil) {
			return mcp.NewToolResultError("head must be a positive line count"), nil
		}
		headed := func(code string) string {
			if head > 0 {
				return search.HeadSource(code, head)
			}
			return code
		}
		if pkg, _ := args["package"].(string); pkg != "" {
			if lines, _ := args["lines"].(string); strings.TrimSpace(lines) != "" {
				return mcp.NewToolResultError("package selects among same-named declarations; do not combine it with lines"), nil
			}
			if strings.HasSuffix(sym, ".go") || strings.Contains(sym, ".go:") {
				return mcp.NewToolResultError("package applies to symbol names, not file selectors"), nil
			}
			scope, err := search.ResolvePackageScope(g, pkg)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			code, err := search.SourceInPackage(g, g.Root, sym, scope)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			code = headed(code)
			if note := scope.Note(); note != "" {
				code = "// note: " + note + "\n" + code
			}
			return mcp.NewToolResultText(code), nil
		}
		sym, err = search.ResolveFileBasename(g, sym)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		var code string
		if file, start, end, ok := search.FileLineSelector(sym); ok {
			// file.go:START-END, as the CLI accepts and head notes name.
			if lines, _ := args["lines"].(string); strings.TrimSpace(lines) != "" {
				return mcp.NewToolResultError("symbol " + sym + " already names a line range; do not also pass lines"), nil
			}
			code, err = search.SourceLines(g, g.Root, file, start, end)
		} else if lines, _ := args["lines"].(string); strings.TrimSpace(lines) != "" {
			start, end, rangeErr := search.ParseLineRange(lines)
			if rangeErr != nil {
				return mcp.NewToolResultError(rangeErr.Error()), nil
			}
			code, err = search.SourceLines(g, g.Root, sym, start, end)
		} else {
			// MCP currently defaults to root = g.Root
			code, err = search.Source(g, g.Root, sym)
		}
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(headed(code)), nil
	})

	// Tool: gograph_orphans
	orphansTool := mcp.NewTool("gograph_orphans",
		mcp.WithDescription("Find functions and methods unreachable from runtime roots (main/init), test/benchmark/fuzz roots, HTTP route handlers, and eligible externally callable exports; exports confined under internal/ are not roots. Uses full BFS reachability. WHEN TO USE: During code cleanup or dead-code audits. NOT TO USE: For checking one symbol's usages (use gograph_usages or gograph_callers). RETURNS: Orphan symbols with package paths and file locations; empty means no unreachable code was detected."),
	)
	addTool(orphansTool, func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		results := search.ReachableOrphans(g)
		return formatResults(g, results), nil
	})

	// Tool: gograph_impact
	impactTool := mcp.NewTool("gograph_impact",
		mcp.WithDescription("Traverse the call graph backwards to find every symbol that transitively calls the target — the full upstream blast radius of a change. Three modes: (1) single symbol via `symbol`; (2) uncommitted changes via `uncommitted=true`; (3) git-ref changes via `since`. WHEN TO USE: Before refactoring a core function to see what breaks. NOT TO USE: For direct one-hop callers only (use gograph_callers). RETURNS: Transitive upstream symbols, a bounded page (exact and possible kept distinct); mermaid=true gives a flowchart (dotted edges are possible)."),
		mcp.WithString("symbol", mcp.Description("Symbol name for single-symbol blast radius (supports short name 'ValidateToken', dot-notation 'graph.Graph', or fully-qualified ID)")),
		mcp.WithBoolean("exact_only", mcp.Description("Exclude any path that depends on possible call evidence; default false retains explicitly labeled possible results")),
		mcp.WithBoolean("uncommitted", mcp.Description("If true, compute blast radius of all uncommitted modified symbols")),
		mcp.WithString("since", mcp.Description("Git ref (e.g. 'main', 'HEAD~5'): blast radius of all symbols changed since this ref")),
		mcp.WithString("calls", mcp.Description("With symbol: keep upstream functions that call this one directly")),
		mcp.WithBoolean("mermaid", mcp.Description("Return Mermaid flowchart text instead of the normal response")),
	)
	addTool(impactTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}

		options := search.ImpactOptions{IncludeTests: true, ExactOnly: boolArg(args, "exact_only")}
		if value, exists := args["exact_only"]; exists {
			if _, ok := value.(bool); !ok {
				return mcp.NewToolResultError("exact_only must be a boolean"), nil
			}
		}
		modes := 0
		if symbol, _ := args["symbol"].(string); symbol != "" {
			modes++
		}
		if ref, _ := args["since"].(string); ref != "" {
			modes++
		}
		if boolArg(args, "uncommitted") {
			modes++
		}
		if modes != 1 {
			return mcp.NewToolResultError("provide exactly one of symbol, uncommitted=true, or since"), nil
		}

		// --since <ref> mode
		if ref, ok := args["since"].(string); ok && ref != "" {
			root := g.Root
			changes, err := search.ChangesByGitRefContext(ctx, g, root, ref)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if changes.Evaluation != "complete" {
				return mcp.NewToolResultError("cannot evaluate impact from incomplete changes: " + strings.Join(changes.Diagnostics, "; ")), nil
			}
			if len(changes.Symbols) == 0 {
				return formatResults(g, nil), nil
			}
			names, err := search.CurrentChangedSymbolIDs(g, changes)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			reason := fmt.Sprintf("downstream impact of changes since %s (%d symbols)", ref, len(names))
			if boolArg(args, "mermaid") {
				return mcp.NewToolResultText(queriesForRequest(ctx).ImpactMermaid(names, options)), nil
			}
			results := queriesForRequest(ctx).Impact(names, reason, options)
			return formatResults(g, results), nil
		}

		// --uncommitted mode
		if u, _ := args["uncommitted"].(bool); u {
			syms, err := search.UncommittedSymbolsContext(ctx, g)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if len(syms) == 0 {
				return formatResults(g, nil), nil
			}
			reason := fmt.Sprintf("downstream impact of uncommitted changes (%d symbols)", len(syms))
			if boolArg(args, "mermaid") {
				return mcp.NewToolResultText(queriesForRequest(ctx).ImpactMermaid(syms, options)), nil
			}
			results := queriesForRequest(ctx).Impact(syms, reason, options)
			return formatResults(g, results), nil
		}

		// single symbol mode
		sym, ok := args["symbol"].(string)
		if !ok || sym == "" {
			return mcp.NewToolResultError("must provide symbol, set uncommitted=true, or provide a since ref"), nil
		}
		if boolArg(args, "mermaid") {
			return mcp.NewToolResultText(queriesForRequest(ctx).ImpactMermaid([]string{sym}, options)), nil
		}
		results := queriesForRequest(ctx).Impact([]string{sym}, "downstream impact of "+sym, options)
		if calls, _ := args["calls"].(string); calls != "" {
			results = search.UpstreamCallersOf(g, results, calls, sym, options.IncludeTests)
		}
		return formatResults(g, results), nil
	})

	// Tool: gograph_boundaries
	boundariesTool := mcp.NewTool("gograph_boundaries",
		mcp.WithDescription("Refresh source analysis and check package imports against a boundaries.json configuration. The required config defaults to the committable gograph/boundaries.json, then .gograph/boundaries.json; explicit paths must remain inside the analyzed project, and every path component plus the final regular file is read through the rooted repository boundary. Create it with gograph_boundaries_create. WHEN TO USE: In CI gates or post-edit reviews to enforce layer separation. NOT TO USE: For unconstrained dependency exploration (use gograph_deps or gograph_coupling). RETURNS: Structured pass state and boundary violations."),
		mcp.WithString("config", mcp.Description("Optional in-project path to a regular, non-linked boundary config (default gograph/boundaries.json, then .gograph/boundaries.json)")),
	)
	addTool(boundariesTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)

		configPath, _ := projectfile.PolicyPath(graphRoot(g), "boundaries.json")
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			if cp, ok := args["config"].(string); ok && cp != "" {
				configPath = cp
			}
		}

		results, err := search.Boundaries(g, configPath)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("could not read boundaries config at %s: %v", configPath, err)), nil
		}

		summary := "Boundary violations found."
		pass := false
		if len(results) == 0 {
			summary = "No boundary violations found."
			pass = true
		}

		resp := map[string]any{
			"summary":     summary,
			"policy_path": configPath,
			"findings":    results,
			"risk": map[string]any{
				"pass":            pass,
				"violation_count": len(results),
			},
		}

		b, _ := json.Marshal(resp)
		return mcp.NewToolResultText(string(b)), nil
	})

	// Tool: gograph_boundaries_create
	boundariesCreateTool := mcp.NewTool("gograph_boundaries_create",
		mcp.WithDescription("Create a baseline architecture boundary configuration from the repository's current package imports. Defaults to the committable gograph/boundaries.json under the graph root, uses repository-rooted regular-file creation, and refuses linked paths or overwrite. Mutating and non-idempotent; no network access. WHEN TO USE: Once when adopting boundary checks in an existing repository, then review and tighten the generated rules. NOT TO USE: To verify an existing configuration (use gograph_boundaries). RETURNS: The written config path or an error when the path is unsafe or already exists."),
		mcp.WithString("config", mcp.Description("Optional in-project output path, absolute or repository-relative; linked components and existing entries are refused (default gograph/boundaries.json)")),
	)
	addTool(boundariesCreateTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		configPath := path.Join(projectfile.CommittedPolicyDir, "boundaries.json")
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			if value, ok := args["config"].(string); ok && value != "" {
				configPath = value
			}
		}
		if err := search.CreateBoundaries(g, configPath); err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		resolved := configPath
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(graphRoot(g), resolved)
		}
		data, _ := json.Marshal(map[string]any{
			"created": true,
			"config":  filepath.Clean(resolved),
		})
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_endpoint
	endpointTool := mcp.NewTool("gograph_endpoint",
		mcp.WithDescription("Build a full vertical slice for one HTTP route: the matched handler symbol, a BFS call chain downstream (default depth 5), all SQL queries emitted in that chain, and all env vars read. Constant nested Gin/Echo/Fiber Group prefixes and Chi Route closure prefixes are composed into final paths; dynamically computed prefixes remain unresolved and can still be queried by suffix or handler. WHEN TO USE: When auditing what an API endpoint does end-to-end — its downstream dependencies, database queries, and configuration reads. NOT TO USE: For listing all routes (use gograph_routes first to find the pattern); for raw handler source code only (use gograph_source). RETURNS: Array of endpoint slices with route, handler, call chain, SQL, and env fields; found:false with a suggestion when the query does not match any route. `query` accepts route pattern (\"POST /api/users\"), path fragment (\"/users\"), or handler name. `depth` controls call-chain BFS depth (default: 5)."),
		mcp.WithString("query", mcp.Required(), mcp.Description(`Route pattern ("POST /api/users"), path suffix ("POST /users"), or handler symbol name ("CreateUser"). Constant grouped prefixes are resolved; dynamic prefixes remain best-effort.`)),
		mcp.WithInteger("depth", mcp.Description("BFS depth for call chain traversal, clamped to 1-20 (default: 5)")),
		mcp.WithBoolean("include_tests", mcp.Description("Include routes registered in *_test.go files")),
		mcp.WithBoolean("mermaid", mcp.Description("Return Mermaid flowchart text instead of structured JSON")),
	)
	addTool(endpointTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, _ := request.Params.Arguments.(map[string]any)
		query, _ := args["query"].(string)
		if query == "" {
			return mcp.NewToolResultError("query is required"), nil
		}
		depth, err := intArg(args, "depth", 5, 1, 20)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		slices := search.Endpoint(g, query, depth, boolArg(args, "include_tests"))
		if len(slices) == 0 {
			b, _ := json.Marshal(map[string]any{
				"query":   query,
				"found":   false,
				"message": "No matching HTTP routes found. Run gograph_routes to see available routes.",
			})
			return mcp.NewToolResultText(string(b)), nil
		}
		if boolArg(args, "mermaid") {
			return mcp.NewToolResultText(search.EndpointToMermaid(slices)), nil
		}
		b, _ := json.Marshal(map[string]any{
			"query":  query,
			"found":  true,
			"count":  len(slices),
			"slices": slices,
		})
		return mcp.NewToolResultText(string(b)), nil
	})

	// Tool: gograph_api

	apiTool := mcp.NewTool("gograph_api",
		mcp.WithDescription("Detect public API surface drift by comparing exported Go symbols between the current working tree and a baseline. A `since` value ending in `.json` loads a regular saved graph inside the project root with no linked path component and the exact current repository source-policy marker; its serialized root is ignored. Otherwise gograph validates the value as a Git ref and uses `git archive` to build a temporary baseline. Read-only apart from reading the selected graph or extracting a temporary archive that is removed after the call. WHEN TO USE: Before releasing or merging a PR to catch breaking-change regressions — exported symbols added, removed, or renamed since the baseline. NOT TO USE: For listing current exports without a diff baseline (use gograph_public or gograph_skeleton instead). RETURNS: JSON with baseline and breaking flags; nested exported_symbols, interfaces, structs, and routes groups containing added/removed arrays plus changed detail objects; affected_tests, affected_mocks, and findings arrays. Empty groups indicate no drift."),
		mcp.WithString("since", mcp.Required(), mcp.Description("A baseline Git ref (for example 'main' or 'HEAD~1') or regular in-project saved graph path ending in .json, with no linked component and the exact current source-policy marker")),
	)
	addTool(apiTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		sinceRef, ok := args["since"].(string)
		if !ok {
			return mcp.NewToolResultError("since must be a string"), nil
		}

		if !strings.HasSuffix(sinceRef, ".json") {
			if err := sanitizeGitRef(sinceRef); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
		}

		baselineGraph, err := buildBaseline(ctx, sinceRef)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("error building baseline graph: %v", err)), nil
		}

		res := search.APIDrift(baselineGraph, g, sinceRef)

		// Convert the APIDriftResult into formatted JSON string for the agent
		b, _ := json.Marshal(res)
		return mcp.NewToolResultText(string(b)), nil
	})

	// Tool: gograph_routes
	routesTool := mcp.NewTool("gograph_routes",
		mcp.WithDescription("List a deterministic bounded page of HTTP routes with methods, URL patterns, handler names, and source locations. Production routes are returned by default; include_tests=true adds *_test.go registrations. Optional term matches method/path, handler, or file. module selects an exact module path/directory, a unique nested-module directory basename, or the repository directory name for a root module. limit defaults to 100 and is restricted to 1-200; next_cursor continues the same filtered census. Each page is also bounded to 64 KiB so the result stays directly consumable instead of spilling to an out-of-band file. Constant nested Gin/Echo/Fiber Group prefixes and Chi Route closure prefixes are composed; Gin/Fiber use the final variadic argument as the terminal handler, while Echo uses the handler immediately after the path. Dynamically computed prefixes remain unresolved. WHEN TO USE: To inventory one service/module or find a route before gograph_endpoint. NOT TO USE: For a handler's downstream call chain (use gograph_endpoint). RETURNS: gograph.routes.v1 JSON with total, returned, truncated, routes[], and next_cursor when more matches exist."),
		mcp.WithString("term", mcp.Description("Optional case-insensitive substring matched against method/path, handler, or file. Path parameters match in any spelling: :id, {id}, and *id are equivalent")),
		mcp.WithString("query", mcp.Description("Alias of term")),
		mcp.WithString("module", mcp.Description("Optional exact module path/directory, unique nested-module directory basename, or repository directory name for a root module (for example identuum-idp)")),
		mcp.WithBoolean("include_tests", mcp.Description("Include routes registered in *_test.go files; false by default")),
		mcp.WithInteger("limit", mcp.Description("Maximum rows in this page, 1-200 (default: 100); the 64 KiB byte budget may return fewer")),
		mcp.WithString("cursor", mcp.Description("Opaque next_cursor from the previous gograph_routes result; reuse the same filters")),
	)
	addTool(routesTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := map[string]any{}
		if request.Params.Arguments != nil {
			var ok bool
			args, ok = request.Params.Arguments.(map[string]any)
			if !ok {
				return mcp.NewToolResultError("invalid arguments"), nil
			}
		}
		stringOption := func(name string) (string, error) {
			value, exists := args[name]
			if !exists {
				return "", nil
			}
			text, ok := value.(string)
			if !ok {
				return "", fmt.Errorf("%s must be a string", name)
			}
			return text, nil
		}
		term, err := stringOption("term")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		alias, err := stringOption("query")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if term != "" && alias != "" && term != alias {
			return mcp.NewToolResultError("term and query are aliases; supply one"), nil
		}
		if term == "" {
			term = alias
		}
		module, err := stringOption("module")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		cursor, err := stringOption("cursor")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		limit, err := integerArg(args, "limit", search.DefaultRoutesLimit)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		page, err := queriesForRequest(ctx).QueryRoutes(search.RouteQuery{
			Term:         term,
			Module:       module,
			IncludeTests: boolArg(args, "include_tests"),
			Limit:        limit,
			Cursor:       cursor,
		})
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		data, err := json.Marshal(page)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_context
	contextTool := mcp.NewTool("gograph_context",
		mcp.WithDescription("Fetch a pre-flight context bundle for a single Go symbol: AST node metadata, source code, direct callers, direct callees, linked test functions, and architectural role classification — all in one call. Read-only analysis; an active audit session may append local command telemetry. Set uncommitted=true to bundle context for all currently modified symbols at once. WHEN TO USE: As the first call before editing a symbol — eliminates 4–5 separate tool roundtrips. NOT TO USE: For package-level orientation (use gograph_focus); for transitive blast radius (use gograph_impact). RETURNS: JSON with node (first match), nodes[] (all matches), source, callers[], callees[], tests[], test_results[], and top-level role; a missing symbol is a named error. source_error reports a partial context when indexed metadata exists but source cannot be served, also named in _meta.gograph_graph_state.read_diagnostic. With uncommitted=true, returns a contexts[] array; count:0 when no uncommitted symbols exist."),
		mcp.WithString("symbol", mcp.Description("The exact name, dot-notation 'graph.Graph', or ID of the symbol to retrieve context for.")),
		mcp.WithBoolean("uncommitted", mcp.Description("If true, return context for all uncommitted modified symbols bundled in one response.")),
		mcp.WithBoolean("exact", mcp.Description("Require an exact symbol-name or fully-qualified-ID match in single-symbol mode.")),
	)
	addTool(contextTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}

		root := g.Root

		if u, _ := args["uncommitted"].(bool); u {
			syms, err := search.UncommittedSymbolsContext(ctx, g)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if len(syms) == 0 {
				data, _ := json.Marshal(map[string]any{
					"summary":  "No uncommitted modified symbols found.",
					"count":    0,
					"contexts": []any{},
				})
				return mcp.NewToolResultText(string(data)), nil
			}
			var contexts []symbolContext
			for _, sym := range syms {
				r := search.Context(g, root, sym, false)
				if r == nil {
					continue
				}
				contexts = append(contexts, newSymbolContext(sym, r))
			}
			data, err := json.Marshal(map[string]any{
				"summary":  fmt.Sprintf("Context for %d uncommitted symbol(s)", len(contexts)),
				"count":    len(contexts),
				"contexts": contexts,
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(string(data)), nil
		}

		symbol, ok := args["symbol"].(string)
		if !ok || symbol == "" {
			return mcp.NewToolResultError("must provide either symbol or set uncommitted to true"), nil
		}
		result := search.Context(g, root, symbol, boolArg(args, "exact"))
		if result == nil {
			if hint := search.FileSelectorHint(g, symbol); hint != "" {
				return mcp.NewToolResultError(fmt.Sprintf("symbol '%s' not found; %s", symbol, hint)), nil
			}
			return mcp.NewToolResultError(fmt.Sprintf("symbol '%s' not found", symbol)), nil
		}
		resp := struct {
			Summary string `json:"summary"`
			search.ContextPayload
			Risk map[string]any `json:"risk"`
		}{
			Summary:        "Context for " + symbol,
			ContextPayload: search.NewContextPayload(symbol, result),
			Risk:           map[string]any{"role": result.Role},
		}
		data, err := json.Marshal(resp)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_plan
	planTool := mcp.NewTool("gograph_plan",
		mcp.WithDescription("Generate a structured pre-edit plan for a target symbol: which symbols to read first, which tests cover them, which routes and env vars they touch, and whether the change is public-API or SQL-touching. Set with_context=true to inline full source+callers+callees for each symbol to inspect — eliminates follow-up gograph_context calls. A .go path plans each declaration in it. WHEN TO USE: Before multi-file refactoring or architectural changes to understand scope upfront. NOT TO USE: For trivial single-line fixes; for post-edit verification (use gograph_review instead). RETURNS: JSON with inspect_first[], tests[], routes[], env[], and a risk object (public_api, touches_sql, etc.); with with_context=true, also includes inspect_contexts[] with full per-symbol bundles."),
		mcp.WithString("symbol", mcp.Description("The name of the symbol you intend to modify (supports short name 'ValidateToken', dot-notation 'graph.Graph', or fully-qualified ID)")),
		mcp.WithBoolean("uncommitted", mcp.Description("Set to true to generate a global plan for all currently uncommitted changes across the repository")),
		mcp.WithBoolean("with_context", mcp.Description("If set to true, bundles full context, source code, callers, callees, and architectural roles for each symbol to be inspected")),
	)
	addTool(planTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		var symbolNames []string
		var title string
		if u, ok := args["uncommitted"].(bool); ok && u {
			syms, err := search.UncommittedSymbolsContext(ctx, g)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			symbolNames = syms
			title = "Uncommitted Changes"
		} else if sym, ok := args["symbol"].(string); ok && sym != "" {
			symbolNames = []string{sym}
			title = sym
		} else {
			return mcp.NewToolResultError("must provide either symbol or set uncommitted to true"), nil
		}

		planRes := queriesForRequest(ctx).Plan(symbolNames, title)
		withContext, _ := args["with_context"].(bool)

		next := []string{"gograph_tests uncommitted=true max_depth=3", "gograph_impact uncommitted=true"}
		if title != "Uncommitted Changes" {
			next = []string{
				fmt.Sprintf("gograph_tests symbol=%q select=true max_depth=3", title),
				fmt.Sprintf("gograph_tests symbol=%q transitive=true", title),
				fmt.Sprintf("gograph_impact symbol=%q", title),
			}
		}
		resp := map[string]any{
			"summary":       "Change plan for " + planRes.Title,
			"next":          next,
			"inspect_first": planRes.ReadFirst,
			"tests":         planRes.Tests,
			"routes":        planRes.Routes,
			"env":           planRes.Envs,
			"risk": map[string]any{
				"public_api":     planRes.PublicAPI,
				"touches_sql":    planRes.TouchesSQL,
				"touches_routes": len(planRes.Routes) > 0,
				"touches_env":    len(planRes.Envs) > 0,
			},
		}
		if planRes.Hint != "" {
			resp["hint"] = planRes.Hint
		}

		if withContext {
			root := g.Root
			var contexts []symbolContext
			for _, sym := range planRes.ReadFirst {
				_, r := search.ContextForPlanResult(g, root, sym)
				if r == nil {
					continue
				}
				contexts = append(contexts, newSymbolContext(sym.Name, r))
			}
			resp["inspect_contexts"] = contexts
		}

		data, err := json.Marshal(resp)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_review
	reviewTool := mcp.NewTool("gograph_review",
		mcp.WithDescription("Summarize the scope and risk profile of a change: which symbols changed, which tests cover them, which routes and env vars they touch, and whether SQL is involved. Requires symbol, uncommitted=true, or since=<git ref>. WHEN TO USE: After editing — as a post-edit verification step before committing; confirms the blast radius matches expectations. Use uncommitted=true to review all current unstaged changes at once, or since=<ref> to review everything changed after that ref (commits plus uncommitted edits). NOT TO USE: For boundary constraint enforcement (use gograph_boundaries); for pre-edit planning (use gograph_plan). RETURNS: JSON with changed_symbols[], tests[], routes[], env[], errors[], and a risk object (public_api, touches_sql, touches_routes, touches_env)."),
		mcp.WithString("symbol", mcp.Description("The name of the target symbol to run the design review for (e.g. 'AuthService')")),
		mcp.WithBoolean("uncommitted", mcp.Description("Set to true to review all uncommitted/modified changes in the repository")),
		mcp.WithString("since", mcp.Description("Git ref (e.g. 'HEAD~3', 'main'); review every declaration changed between it and the working tree")),
	)
	addTool(reviewTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		var symbolNames []string
		var title string
		var revRes *search.ReviewResult
		if since, ok := args["since"].(string); ok && since != "" {
			if err := sanitizeGitRef(since); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			title = "Changes since " + since
			var err error
			revRes, err = search.ReviewSinceWithBaseContext(ctx, g, since, title, reviewBaseLoader(buildBaseline))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
		} else if u, ok := args["uncommitted"].(bool); ok && u {
			var err error
			revRes, err = search.ReviewSinceWithBaseContext(ctx, g, "HEAD", "Uncommitted Changes", reviewBaseLoader(buildBaseline))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			title = "Uncommitted Changes"
		} else if sym, ok := args["symbol"].(string); ok && sym != "" {
			symbolNames = []string{sym}
			title = sym
		} else {
			return mcp.NewToolResultError("must provide symbol, uncommitted=true, or since=<git ref>"), nil
		}

		if revRes == nil {
			revRes = queriesForRequest(ctx).Review(symbolNames, title)
		}

		resp := MCPResponse{
			Summary:             "Code Review for " + revRes.Title,
			DeclarationEvidence: revRes.DeclarationEvidence,
			Limitations:         revRes.Limitations,
			Deleted:             revRes.Deleted,
			ChangedSymbols:      revRes.Changes,
			Tests:               revRes.Tests,
			Routes:              revRes.Routes,
			Env:                 revRes.Envs,
			Errors:              revRes.Errors,
			Risk: map[string]any{
				"public_api":      revRes.PublicAPI,
				"touches_sql":     revRes.TouchesSQL,
				"touches_routes":  len(revRes.Routes) > 0,
				"touches_env":     len(revRes.Envs) > 0,
				"touches_errors":  len(revRes.Errors) > 0,
				"touches_globals": false,
			},
		}
		data, err := json.Marshal(resp)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_risk
	riskTool := mcp.NewTool("gograph_risk",
		mcp.WithDescription("Evaluate the change risk profile of target symbol(s) or uncommitted changes. Combines blast radius, cyclomatic complexity, test coverage, and downstream environment/SQL dependencies into a normalized 0–100 risk score and verdict. Requires either symbol or uncommitted=true. WHEN TO USE: Before committing edits or when planning changes to understand the technical risk. NOT TO USE: For post-edit review checklist generation (use gograph_review); for pre-edit plan generation (use gograph_plan). RETURNS: JSON with title, results[] containing risk scores, verdicts, and breakdown metrics, and optional message."),
		mcp.WithString("symbol", mcp.Description("The name of the target symbol to run the risk evaluation for (e.g. 'AuthService')")),
		mcp.WithBoolean("uncommitted", mcp.Description("Set to true to evaluate risk for all uncommitted/modified changes in the repository")),
	)
	addTool(riskTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		var symbolNames []string
		var title string
		if u, ok := args["uncommitted"].(bool); ok && u {
			syms, err := search.UncommittedSymbolsContext(ctx, g)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			symbolNames = syms
			title = "Uncommitted Changes"
		} else if sym, ok := args["symbol"].(string); ok && sym != "" {
			symbolNames = []string{sym}
			title = sym
		} else {
			return mcp.NewToolResultError("must provide either symbol or set uncommitted to true"), nil
		}

		// Calculate risk report
		report := search.Risk(g, symbolNames, title)

		// Ensure arrays in JSON are initialized to empty slices rather than nil
		if report.Results == nil {
			report.Results = []search.RiskDetail{}
		}

		reportData, err := json.Marshal(report)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(reportData)), nil
	})

	// Tool: gograph_errorflow
	flowTool := mcp.NewTool("gograph_flow",
		mcp.WithDescription("Find potential untrusted-data paths from HTTP request objects, decoded JSON values, or environment variables to SQL query text, process execution arguments, filesystem paths, or outbound HTTP targets. Run `gograph build . --precise` first for stronger method/interface targets. WHEN TO USE: During a security review or before changing request parsing, command execution, file access, SQL construction, or URL handling. NOT TO USE: As proof of exploitability; the analysis is path-insensitive and call/return context for the 3 most recent call sites by default (context depth up to 16; deeper returns that lose their call site are kept at low confidence), bounded by a size-derived work budget that reports incomplete runs explicitly. RETURNS: Structured findings with source, sink, severity, confidence, parameter_only (constant non-shell program), and path steps; an exhausted budget lists top_functions by work. The policy (.gograph/flow.json or config) adds return-value or argument sanitizers and custom sources and sinks by function."),
		mcp.WithString("term", mcp.Description("Optional substring filter matched against functions, files, endpoints, and path steps")),
		mcp.WithString("source", mcp.Description("Optional source kind: http_request, decoded_json, or environment")),
		mcp.WithString("sink", mcp.Description("Optional sink kind: sql_query, process_execution, filesystem, or outbound_http")),
		mcp.WithString("config", mcp.Description("Policy path inside the graph root (default gograph/flow.json, else .gograph/flow.json, when present)")),
		mcp.WithBoolean("no_tests", mcp.Description("Exclude functions in *_test.go files")),
		mcp.WithNumber("max_work", mcp.Description("Optional work budget (sized by default); if exhausted, completeness.complete=false, findings are partial.")),
		mcp.WithNumber("limit", mcp.Description("Findings to list, most severe first (default 100)")),
		mcp.WithNumber("context_depth", mcp.Description("Optional call-site frames kept per value (default 3, max 16); more is more precise and more work.")),
		mcp.WithArray("packages", mcp.WithStringItems(), mcp.Description("Limit analysis to these import paths; prefix/... includes descendants")),
	)
	addTool(flowTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		stringOption := func(name string) (string, error) {
			value, exists := args[name]
			if !exists {
				return "", nil
			}
			text, ok := value.(string)
			if !ok {
				return "", fmt.Errorf("%s must be a string", name)
			}
			return text, nil
		}
		term, err := stringOption("term")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		source, err := stringOption("source")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		sink, err := stringOption("sink")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		config, err := stringOption("config")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		positive := func(name string) (int, error) {
			value, exists := args[name]
			if !exists || value == nil {
				return 0, nil
			}
			number, ok := value.(float64)
			if !ok || number < 1 || number != float64(int(number)) {
				return 0, fmt.Errorf("%s must be a positive integer", name)
			}
			return int(number), nil
		}
		maxWork, err := positive("max_work")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		contextDepth, err := positive("context_depth")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		limit, err := positive("limit")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if limit == 0 {
			limit = defaultFlowFindings
		}
		packages, err := stringSliceArg(args, "packages")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		report, err := search.FlowWithReport(g, search.FlowOptions{
			Term: term, Source: source, Sink: sink, ConfigPath: config,
			IncludeTests: !boolArg(args, "no_tests"), MaxWork: maxWork, ContextDepth: contextDepth,
			Packages: packages,
		})
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		results := report.Results
		limitations := []string{fmt.Sprintf("Path-insensitive static analysis keeping %d call-site frames per value; returns past a dropped frame are low confidence. Review findings in source before acting.", report.Completeness.ContextDepth)}
		if !report.Completeness.Complete {
			limitations = append([]string{report.Completeness.Reason}, limitations...)
		}
		total := len(results)
		if total > limit {
			results = results[:limit]
			limitations = append([]string{fmt.Sprintf("Only the first %d of %d findings are listed, most severe first. Raise limit, or narrow with packages, source, sink, term or no_tests.", limit, total)}, limitations...)
		}
		response := struct {
			Query        string                  `json:"query,omitempty"`
			Count        int                     `json:"count"` // of all findings
			Findings     []search.FlowResult     `json:"findings"`
			Completeness search.FlowCompleteness `json:"completeness"`
			PolicyPath   string                  `json:"policy_path,omitempty"`
			Limitations  []string                `json:"limitations"`
		}{
			Query: term, Count: total, Findings: results, Completeness: report.Completeness,
			PolicyPath: report.PolicyPath, Limitations: limitations,
		}
		data, err := json.Marshal(response)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_errorflow
	errorflowTool := mcp.NewTool("gograph_errorflow",
		mcp.WithDescription("Trace how a named error sentinel or error message string is defined, returned, and propagates up the call graph toward HTTP handlers or CLI entry points. Accepts either `query` (preferred) or `term` as the error name or message substring. Precise graphs also list functions referencing an error constant. WHEN TO USE: When auditing how a specific error is produced and handled end-to-end — find definition sites, all return sites, and upstream propagation paths (e.g., ErrNotFound). NOT TO USE: For general upstream traversal of any function (use gograph_callers or gograph_impact); for listing all error definitions (use gograph_errors). RETURNS: Definition sites, return sites, propagation path chains, and related test names; paths is empty when no propagation chain is found. Note: heuristic analysis — does not perform SSA or full data-flow tracking."),
		mcp.WithString("term", mcp.Description("The error string or sentinel error name (e.g., 'ErrInvalidToken' or 'invalid token')")),
		mcp.WithString("query", mcp.Description("The error string or sentinel error name (preferred over term)")),
		mcp.WithBoolean("no_tests", mcp.Description("If true, exclude test files from related-test collection (matches CLI --no-tests)")),
	)
	addTool(errorflowTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}

		var term string
		if q, ok := args["query"].(string); ok && q != "" {
			term = q
		} else if t, ok := args["term"].(string); ok && t != "" {
			term = t
		}

		if term == "" {
			return mcp.NewToolResultError("query or term must be a non-empty string"), nil
		}

		noTests, _ := args["no_tests"].(bool)
		report := search.ErrorFlow(g, term, !noTests)

		resp := search.NewErrorFlowPayload(report)
		data, err := json.Marshal(resp)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_imports
	importsTool := mcp.NewTool("gograph_imports",
		mcp.WithDescription("Find all files and packages in the codebase that import a specific package by its exact import path. WHEN TO USE: When isolating usage of a third-party library before removing or replacing it, or tracing where an internal package is consumed from outside. NOT TO USE: For a package's own outgoing imports (use gograph_deps); for reverse package-level dependency lookup by short name (use gograph_dependents). RETURNS: File paths and package names of all importers; empty when the package is imported nowhere."),
		mcp.WithString("package", mcp.Required(), mcp.Description("The exact import path of the target package to trace imports for (e.g., 'github.com/redis/go-redis')")),
	)
	addTool(importsTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		pkg, ok := args["package"].(string)
		if !ok {
			return mcp.NewToolResultError("package must be a string"), nil
		}
		results := search.ExternalImports(g, pkg)
		return formatResults(g, results), nil
	})

	// Tool: gograph_dependents
	dependentsTool := mcp.NewTool("gograph_dependents",
		mcp.WithDescription("Find all packages that import the named package (inverse of gograph_deps). WHEN TO USE: Before a package-level interface change or removal. NOT TO USE: For a single function's callers (use gograph_callers). RETURNS: Dependent packages; with mermaid=true, Mermaid flowchart text."),
		mcp.WithString("package", mcp.Required(), mcp.Description("The package to find dependents for (e.g., 'internal/auth', 'auth', or a full import path)")),
		mcp.WithBoolean("mermaid", mcp.Description("Return Mermaid flowchart text instead of the normal response")),
	)
	addTool(dependentsTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		pkg, ok := args["package"].(string)
		if !ok || pkg == "" {
			return mcp.NewToolResultError("package must be a non-empty string"), nil
		}
		results := search.Dependents(g, pkg)
		if boolArg(args, "mermaid") {
			return mcp.NewToolResultText(search.DependentsToMermaid(pkg, results)), nil
		}
		return formatResults(g, results), nil
	})

	// Tool: gograph_sql
	sqlTool := mcp.NewTool("gograph_sql",
		mcp.WithDescription("Return one bounded gograph.sql.v1 page of static PostgreSQL query literals with operation, read/write/DDL access, referenced tables, enclosing function, module ownership, and source location. Extraction covers direct literals plus statically resolvable local or same-file package const/var declarations, straight-line assignments, and bounded string concatenations. Filters in different categories AND-compose; repeated values within tables, verbs, and accesses OR-compose. Tests remain included by default for backward compatibility; set no_tests=true for production-only results. CTEs resolve to their actual operation, data-modifying CTEs retain write access/table evidence, PostgreSQL UPSERT remains INSERT, and unsupported classification is explicit rather than guessed. WHEN TO USE: Audit database interactions, write paths, or queries touching a table. NOT TO USE: For ORM struct mappings (use gograph_schema) or runtime-generated SQL that is not a static literal. RETURNS: A deterministic page with total/returned/truncated/next_cursor and queries[]."),
		mcp.WithString("term", mcp.Description("Optional case-insensitive raw SQL substring filter"), mcp.MaxLength(4096)),
		mcp.WithArray("tables", mcp.Description("Optional PostgreSQL table selectors; values OR-compose and may be table or schema.table"), mcp.WithStringItems(mcp.MinLength(1), mcp.MaxLength(256)), mcp.MaxItems(32)),
		mcp.WithArray("verbs", mcp.Description("Optional PostgreSQL operation filters; values OR-compose"), mcp.WithStringItems(mcp.Enum("SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "CREATE", "ALTER", "DROP", "TRUNCATE")), mcp.MaxItems(32)),
		mcp.WithArray("accesses", mcp.Description("Optional statement access classes; values OR-compose"), mcp.WithStringItems(mcp.Enum("read", "write", "ddl")), mcp.MaxItems(32)),
		mcp.WithString("function", mcp.Description("Optional case-insensitive enclosing-function substring"), mcp.MaxLength(1024)),
		mcp.WithString("module", mcp.Description("Optional exact module path/directory, unique nested basename, or repository basename for a root module"), mcp.MaxLength(1024)),
		mcp.WithBoolean("no_tests", mcp.Description("Exclude SQL facts from *_test.go files; tests are included by default")),
		mcp.WithInteger("limit", mcp.Description("Page size from 1 to 200; defaults to 100"), mcp.Min(1), mcp.Max(200)),
		mcp.WithString("cursor", mcp.Description("Opaque next_cursor from the previous gograph_sql page; reuse the same filters"), mcp.MaxLength(1024)),
	)
	addTool(sqlTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := map[string]any{}
		if request.Params.Arguments != nil {
			var ok bool
			args, ok = request.Params.Arguments.(map[string]any)
			if !ok {
				return mcp.NewToolResultError("invalid arguments"), nil
			}
		}
		stringOption := func(name string) (string, error) {
			value, exists := args[name]
			if !exists {
				return "", nil
			}
			text, ok := value.(string)
			if !ok {
				return "", fmt.Errorf("%s must be a string", name)
			}
			return text, nil
		}
		term, err := stringOption("term")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		function, err := stringOption("function")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		module, err := stringOption("module")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		cursor, err := stringOption("cursor")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		tables, err := stringSliceArg(args, "tables")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		verbs, err := stringSliceArg(args, "verbs")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		accesses, err := stringSliceArg(args, "accesses")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		limit, err := integerArg(args, "limit", search.DefaultSQLLimit)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		page, err := queriesForRequest(ctx).QuerySQL(search.SQLQuery{
			Term: term, Tables: tables, Verbs: verbs, Accesses: accesses,
			Function: function, Module: module, NoTests: boolArg(args, "no_tests"),
			Limit: limit, Cursor: cursor,
		})
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		data, err := json.Marshal(page)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_errors
	errorsTool := mcp.NewTool("gograph_errors",
		mcp.WithDescription("Find all error and panic sites in the codebase: errors.New, fmt.Errorf, sentinel var declarations, and panic calls. Optional `term` filters by message substring (e.g., \"ErrInvalid\", \"unauthorized\"). WHEN TO USE: When cataloging error codes and panic paths, standardizing error messages, or checking whether a specific error string is already defined before adding a new one. NOT TO USE: For tracing how an error propagates up the call stack (use gograph_errorflow instead). RETURNS: List of error or panic sites with message text, file path, and line number; empty when no matches found."),
		mcp.WithString("term", mcp.Description("Optional keyword to filter the returned error structures (e.g., 'ErrInvalid', 'unauthorized')")),
		mcp.WithBoolean("no_tests", mcp.Description("Exclude error sites in *_test.go files")),
	)
	addTool(errorsTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		term := ""
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			if t, ok := args["term"].(string); ok {
				term = t
			}
		}
		includeTests := true
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			includeTests = !boolArg(args, "no_tests")
		}
		results := search.Errors(g, term, includeTests)
		return formatResults(g, results), nil
	})

	// Tool: gograph_embeds
	embedsTool := mcp.NewTool("gograph_embeds",
		mcp.WithDescription("Find all Go structs that embed the named struct via anonymous field composition. WHEN TO USE: When understanding how a base type is extended throughout the codebase, or before modifying a shared embedded struct to estimate blast radius. NOT TO USE: For interface implementations (use gograph_implementers); for named field type references in other structs (use gograph_usages). RETURNS: List of embedding parent struct names with package paths and file locations; empty when the struct is embedded nowhere."),
		mcp.WithString("struct", mcp.Required(), mcp.Description("The exact name of the target struct to inspect embedding relationships for (e.g., 'Symbol', 'PackageNode')")),
	)
	addTool(embedsTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		structName, ok := args["struct"].(string)
		if !ok {
			return mcp.NewToolResultError("struct must be a string"), nil
		}
		results := search.Embeds(g, structName)
		return formatResults(g, results), nil
	})

	// Tool: gograph_public
	publicTool := mcp.NewTool("gograph_public",
		mcp.WithDescription("List all exported (public) symbols of a specific package, including functions, methods, types/interfaces, variables, and constants. WHEN TO USE: When reviewing a package's public contract before changing it, building integration documentation, or checking what a package exposes to callers. NOT TO USE: For unexported/private symbols (use gograph_node or gograph_focus); for API drift detection against a baseline (use gograph_api). RETURNS: List of exported symbol names with kinds and file locations; empty when the package has no exports or is not found."),
		mcp.WithString("package", mcp.Required(), mcp.Description("The package name or path to inspect (e.g., 'internal/auth')")),
	)
	addTool(publicTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		pkgName, ok := args["package"].(string)
		if !ok {
			return mcp.NewToolResultError("package must be a string"), nil
		}
		results := search.Public(g, pkgName)
		return formatResults(g, results), nil
	})

	initNewTools(g, buildGraph, buildBaseline, selectedOptions, addTool)

	// Start stdio server
	return s
}

// Serve runs the gograph MCP server over stdio.
func Serve(
	g *graph.Graph,
	rebuild func() (*graph.Graph, error),
	buildGraph func(string) (*graph.Graph, error),
	buildBaseline func(context.Context, string) (*graph.Graph, error),
	version string,
	options ...ServerOptions,
) error {
	s := NewServer(g, rebuild, buildGraph, buildBaseline, version, options...)
	if resolveServerOptions(options).ToolSet == ToolSetCore {
		// Only the served listing shrinks; per-checkout scope servers keep
		// every handler so gograph_call can route to them.
		ApplyCoreToolSet(s)
	}
	return server.ServeStdio(s)
}

func formatResults(g *graph.Graph, results []search.Result) *mcp.CallToolResult {
	return &mcp.CallToolResult{StructuredContent: pendingResults{Graph: g, Rows: results}}
}

func formatUnpagedResults(results []search.Result) *mcp.CallToolResult {
	if len(results) == 0 {
		return mcp.NewToolResultText("No results found.")
	}

	var sb strings.Builder
	for _, r := range results {
		sb.WriteString(r.String())
		sb.WriteString("\n")
	}

	return mcp.NewToolResultText(sb.String())
}

func initNewTools(
	g *graph.Graph,
	buildGraph func(string) (*graph.Graph, error),
	buildBaseline func(context.Context, string) (*graph.Graph, error),
	selectedOptions ServerOptions,
	addTool func(tool mcp.Tool, handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)),
) {
	indexedGraph := g
	serverRoot := graphRoot(indexedGraph)

	// Tool: gograph_usages
	usagesTool := mcp.NewTool("gograph_usages",
		mcp.WithDescription("Find every place a named Go type appears in function parameter lists, return type signatures, struct field or interface method declarations, composite-literal construction, type assertions and type switch cases. WHEN TO USE: Before changing an interface or type definition. NOT TO USE: For call sites of a function (use gograph_callers); for transitive callers use gograph_impact. Also answers struct fields: 'Type.Field', 'pkg.Type.Field', or a bare field name returns the declaration plus every field_read, field_write, field_address, and field_literal site, attributed to the declaring struct so promoted fields resolve; typed rows come from precise builds (tests included), while AST graphs return labelled name-only possible_field_use rows. RETURNS: File and line of each place the type or field appears."),
		mcp.WithString("type", mcp.Required(), mcp.Description("The type name (e.g., 'AuthService') or struct field ('Config.Limit', or a bare field name) to search for")),
		mcp.WithBoolean("no_tests", mcp.Description("Drop test-file rows (CLI --no-tests)")),
	)
	addTool(usagesTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		typeName, ok := args["type"].(string)
		if !ok || typeName == "" {
			return mcp.NewToolResultError("type must be a non-empty string"), nil
		}
		results := search.Usages(g, typeName)
		if noTests, _ := args["no_tests"].(bool); noTests {
			results = search.WithoutTestFiles(results)
		}
		return formatResults(g, results), nil
	})

	// Tool: gograph_literals
	literalsTool := mcp.NewTool("gograph_literals",
		mcp.WithDescription("Find every composite-literal initialization site (Foo{...}) for a named Go struct. WHEN TO USE: Before adding a required field to a struct — every site returned will fail to compile if the new field has no default; run this first to scope the migration blast radius. NOT TO USE: For factory functions that return the struct (use gograph_constructors). RETURNS: File and line of each composite literal; empty when there are none."),
		mcp.WithString("struct", mcp.Required(), mcp.Description("The name of the struct (e.g., 'User')")),
		mcp.WithBoolean("no_tests", mcp.Description("Exclude *_test.go sites")),
	)
	addTool(literalsTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		structName, ok := args["struct"].(string)
		if !ok || structName == "" {
			return mcp.NewToolResultError("struct must be a non-empty string"), nil
		}
		results := search.Literals(g, structName)
		if boolArg(args, "no_tests") {
			results = search.WithoutTestResults(results)
		}
		return formatResults(g, results), nil
	})

	// Tool: gograph_constructors
	constructorsTool := mcp.NewTool("gograph_constructors",
		mcp.WithDescription("Find all factory and constructor functions that instantiate and return a named Go struct (functions whose return type includes the struct name). WHEN TO USE: When looking for the canonical way to create a struct, or before modifying struct initialization to ensure all construction paths are updated. NOT TO USE: For direct composite-literal sites (use gograph_literals); for struct fields (use gograph_fields). RETURNS: List of constructor function names with signatures, package paths, and file locations; empty when no factory functions are found."),
		mcp.WithString("struct", mcp.Required(), mcp.Description("The exact name of the target Go struct to find constructors for (e.g., 'User', 'Config')")),
	)
	addTool(constructorsTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		str, ok := args["struct"].(string)
		if !ok || str == "" {
			return mcp.NewToolResultError("missing 'struct' argument"), nil
		}
		results := search.Constructors(g, str)
		return formatResults(g, results), nil
	})

	// Tool: gograph_schema
	schemaTool := mcp.NewTool("gograph_schema",
		mcp.WithDescription("Find Go structs that declare a mapping to a specific database table via struct tags (e.g., `db:\"table_name\"`, `gorm:\"table:table_name\"`). WHEN TO USE: When tracing which Go types represent a database table, or before writing a migration to understand the current ORM model. NOT TO USE: For non-tagged Go structs used as query results (use gograph_fields or gograph_query instead). RETURNS: Matching struct names with package paths and file locations; empty when no structs map to the named table."),
		mcp.WithString("table", mcp.Required(), mcp.Description("The table or schema name to search for in struct tags (e.g., 'users', 'roles')")),
	)
	addTool(schemaTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		tbl, ok := args["table"].(string)
		if !ok || tbl == "" {
			return mcp.NewToolResultError("missing 'table' argument"), nil
		}
		results := search.Schema(g, tbl)
		return formatResults(g, results), nil
	})

	// Tool: gograph_globals
	globalsTool := mcp.NewTool("gograph_globals",
		mcp.WithDescription("Find package-level variable declarations (var blocks) and the functions that mutate them in a specific package. WHEN TO USE: When auditing mutable global state, identifying thread-safety hazards, or locating shared singleton variables before a concurrency refactor. NOT TO USE: For local-scope variables; for environment variable reads (use gograph_envs). RETURNS: Package-level variable names, types, and the functions that write to them; empty when the package has no package-level variables."),
		mcp.WithString("package", mcp.Required(), mcp.Description("Package to inspect: a path containing '/' (e.g., 'internal/config' or the full import path) selects that package exactly; a bare name matches package names by substring")),
	)
	addTool(globalsTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		pkg, ok := args["package"].(string)
		if !ok || pkg == "" {
			return mcp.NewToolResultError("missing 'package' argument"), nil
		}
		results := search.Globals(g, pkg)
		return formatResults(g, results), nil
	})

	// Tool: gograph_mocks
	mocksTool := mcp.NewTool("gograph_mocks",
		mcp.WithDescription("Find structs in *_test.go files that implement a named interface — test doubles, mocks, and stubs. Equivalent to gograph_implementers with test_only=true; kept for compatibility. WHEN TO USE: When writing tests and wanting to find existing mock implementations before creating a new one. NOT TO USE: For production interface implementers (use gograph_implementers without test_only); prefer gograph_implementers(test_only=true) for new code. RETURNS: Test-file struct names implementing the interface with file locations; empty when no test mocks exist for the interface."),
		mcp.WithString("interface", mcp.Required(), mcp.Description("The name of the interface (e.g., 'AuthService')")),
	)
	addTool(mocksTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		iface, ok := args["interface"].(string)
		if !ok || iface == "" {
			return mcp.NewToolResultError("missing 'interface' argument"), nil
		}
		results := search.Mocks(g, iface)
		return formatResults(g, results), nil
	})

	// Tool: gograph_explain
	explainTool := mcp.NewTool("gograph_explain",
		mcp.WithDescription("Generate a synthesized, LLM-ready narrative for a Go symbol: role classification, callers, callees, complexity, SQL, env vars, HTTP routes, concurrency primitives, tests, and interface satisfaction — all in one structured document. WHEN TO USE: For onboarding to an unfamiliar symbol, generating PR documentation, or getting an opinionated architectural assessment without issuing multiple tool calls. NOT TO USE: For raw source code (use gograph_source); for targeted blast-radius analysis (use gograph_impact). RETURNS: Rich structured JSON with role, narrative summary, and all associated cross-references; {\"found\":false} when symbol is not in the graph."),
		mcp.WithString("symbol", mcp.Required(), mcp.Description("The name or ID of the symbol to explain (supports short name 'CreateUser', dot-notation 'graph.Graph', or fully-qualified ID)")),
	)
	addTool(explainTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		sym, ok := args["symbol"].(string)
		if !ok || sym == "" {
			return mcp.NewToolResultError("symbol must be a non-empty string"), nil
		}
		result := search.Explain(g, sym)
		if result == nil {
			return nativeResult(map[string]any{"schema_version": "gograph.explain.v1", "symbol": sym, "status": "not_found", "found": false}), nil
		}
		return nativeResult(result), nil
	})

	// Tool: gograph_node
	nodeTool := mcp.NewTool("gograph_node",
		mcp.WithDescription("Fetch AST metadata for a named symbol, package, or file: kind, file path, line number, full signature (a constant's declared value), doc comment, and struct fields if applicable. An exact case-sensitive name or selector selects only that declaration; substring matching applies only when nothing matches exactly. WHEN TO USE: When you need structural metadata (kind, signature, line number) without the full source body — lighter than gograph_source for metadata-only lookups. NOT TO USE: For full source code (use gograph_source); for call relationships (use gograph_callers/gograph_callees). RETURNS: Node properties array with kind, file, line, and signature; empty when the name is not found."),
		mcp.WithString("name", mcp.Required(), mcp.Description("The exact symbol, package path, or Go file name to inspect (e.g., 'Graph', 'internal/search', 'server.go')")),
	)
	addTool(nodeTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		name, ok := args["name"].(string)
		if !ok || name == "" {
			return mcp.NewToolResultError("name must be a non-empty string"), nil
		}
		results := search.Node(g, name)
		return formatResults(g, results), nil
	})

	// Tool: gograph_envs
	envsTool := mcp.NewTool("gograph_envs",
		mcp.WithDescription("Find all environment variable reads in the codebase via os.Getenv, os.LookupEnv, and common config frameworks, with their enclosing function context. Optional `term` filters by key name substring (e.g., \"DATABASE\" matches DATABASE_URL and DATABASE_HOST). WHEN TO USE: When compiling a deployment configuration manifest, documenting required env vars, or auditing what secrets a service reads at startup. NOT TO USE: For reading actual runtime env values (this is static analysis); for database queries (use gograph_sql). RETURNS: List of env key names, calling function, and file/line; empty when no env reads match the filter."),
		mcp.WithString("term", mcp.Description("Optional filter term (e.g., 'DATABASE' matches DATABASE_URL, DATABASE_HOST, etc.)")),
	)
	addTool(envsTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		term := ""
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			if t, ok := args["term"].(string); ok {
				term = t
			}
		}
		results := search.Envs(g, term)
		return formatResults(g, results), nil
	})

	// Tool: gograph_interfaces
	interfacesTool := mcp.NewTool("gograph_interfaces",
		mcp.WithDescription("Find all Go interfaces satisfied by a named concrete struct (duck-typing resolution — inverse of gograph_implementers). Given a struct name, returns every interface whose complete method set is a subset of that struct's methods. WHEN TO USE: When you need to know which contracts a struct implicitly fulfills — useful before refactoring a method to understand which interface contracts will break. NOT TO USE: For finding structs that implement an interface (use gograph_implementers); for listing interface declarations in a package (use gograph_node or gograph_public). RETURNS: Interface names, method signatures, and file locations; empty when the struct satisfies no known interfaces."),
		mcp.WithString("struct", mcp.Required(), mcp.Description("The name of the struct (e.g., 'AuthService')")),
	)
	addTool(interfacesTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		structName, ok := args["struct"].(string)
		if !ok || structName == "" {
			return mcp.NewToolResultError("struct must be a non-empty string"), nil
		}
		results := search.Interfaces(g, structName)
		return formatResults(g, results), nil
	})

	// Tool: gograph_tests
	testsTool := mcp.NewTool("gograph_tests",
		mcp.WithDescription("Find test functions in *_test.go files that statically exercise a named symbol, or list all attributed test edges when no symbol is given. Direct mode accepts Receiver.Method (including pointer receivers) or a full stable symbol ID. Set transitive=true with a required symbol to return gograph.tests.v1 reverse attribution: a summary of every reaching test by depth and resolution, then one page (default 50, nearest first, with total, truncated and next_cursor) of tests with exact/possible resolution, depth, and a stable-ID path; max_depth keeps only nearby tests; exact_only omits uncertain paths and package disambiguates the selected product symbol. select=true accepts a _test.go helper. WHEN TO USE: To choose which tests to run after an edit (uncommitted=true); before editing a function — use transitive=true for router/callback-mediated coverage and direct mode for concrete test call sites. NOT TO USE: For test helpers (use gograph_fixtures) or runtime coverage. Set uncommitted=true, since=<ref>, or select=true with a symbol to get gograph.test_selection.v1: the tests to run for a change, grouped per package, each with an anchored go test -run pattern and ready go test commands (with the graph's build tags); status partial or unfollowed_places above 0 means tests may be missing. RETURNS: Direct result rows by default, or a versioned reverse-transitive report or test selection when requested."),
		mcp.WithString("symbol", mcp.Description("The symbol name to find tests for (optional)")),
		mcp.WithBoolean("transitive", mcp.Description("Return reverse-transitive test attribution; requires symbol")),
		mcp.WithBoolean("exact_only", mcp.Description("With transitive=true, omit paths containing possible edges")),
		mcp.WithString("package", mcp.Description("Package name or import path: picks the symbol (transitive/select) or keeps its tests (uncommitted/since)")),
		mcp.WithArray("symbols", mcp.WithStringItems(), mcp.Description("Symbols for select=true")),
		mcp.WithBoolean("select", mcp.Description("With symbol(s): gograph.test_selection.v1, the tests to run per package")),
		mcp.WithBoolean("uncommitted", mcp.Description("Select the tests to run for all uncommitted changes (gograph.test_selection.v1)")),
		mcp.WithString("since", mcp.Description("Git ref (e.g. 'main', 'HEAD~1'): select the tests to run for all changes since this ref (gograph.test_selection.v1)")),
		mcp.WithString("path", mcp.Description("With uncommitted or since: only changes in this repo file or directory")),
		mcp.WithInteger("max_depth", mcp.Description("With transitive, select, uncommitted or since: keep tests whose shortest call path is at most this long; 0 or omitted is unlimited")),
		mcp.WithInteger("limit", mcp.Description("With transitive=true: tests per page, nearest first (default 50; 0 returns all)")),
		mcp.WithString("cursor", mcp.Description("With transitive=true: next_cursor from the previous page")),
	)
	addTool(testsTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		term := ""
		transitive := false
		exactOnly := false
		selectTests := false
		uncommitted := false
		sinceRef := ""
		packageName := ""
		changePath := ""
		var symbols []string
		pageOptions := search.TestsPageOptions{}
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			maxDepth, err := integerArg(args, "max_depth", 0)
			if err != nil || maxDepth < 0 {
				return mcp.NewToolResultError("max_depth must be a non-negative integer"), nil
			}
			limit, err := integerArg(args, "limit", search.DefaultTestsLimit)
			if err != nil || limit < 0 {
				return mcp.NewToolResultError("limit must be a non-negative integer"), nil
			}
			if limit == 0 {
				limit = -1 // limit 0 returns every test
			}
			cursor, _ := args["cursor"].(string)
			pageOptions = search.TestsPageOptions{MaxDepth: maxDepth, Limit: limit, Cursor: cursor}
			if s, ok := args["symbol"].(string); ok {
				term = s
			}
			transitive = boolArg(args, "transitive")
			exactOnly = boolArg(args, "exact_only")
			selectTests = boolArg(args, "select")
			uncommitted = boolArg(args, "uncommitted")
			sinceRef, _ = args["since"].(string)
			packageName, _ = args["package"].(string)
			changePath, _ = args["path"].(string)
			if values, ok := args["symbols"].([]any); ok {
				for _, value := range values {
					symbol, ok := value.(string)
					if !ok || strings.TrimSpace(symbol) == "" {
						return mcp.NewToolResultError("symbols must be non-empty strings"), nil
					}
					symbols = append(symbols, symbol)
				}
			}
		}
		if len(symbols) > 0 {
			if !selectTests || transitive || uncommitted || sinceRef != "" || strings.TrimSpace(term) != "" {
				return mcp.NewToolResultError("symbols requires select=true, without symbol, transitive, uncommitted or since"), nil
			}
			selection, err := queriesForRequest(ctx).SelectTestsForTerms(symbols, packageName, exactOnly, pageOptions.MaxDepth)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonToolResult(selection)
		}
		if changePath != "" && !uncommitted && sinceRef == "" {
			return mcp.NewToolResultError("path keeps the changes in one file or directory: use it with uncommitted=true or since"), nil
		}
		if uncommitted || sinceRef != "" {
			if uncommitted && sinceRef != "" || strings.TrimSpace(term) != "" {
				return mcp.NewToolResultError("provide exactly one of symbol, uncommitted=true, or since; with a change, package keeps the selected tests of that package"), nil
			}
			ref, selector := sinceRef, "--since "+sinceRef
			if uncommitted {
				ref, selector = "HEAD", "--uncommitted"
			}
			changes, err := search.ChangesByGitRefContext(ctx, g, g.Root, ref)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if changes.Evaluation != "complete" {
				return mcp.NewToolResultError("cannot select tests from incomplete changes: " + strings.Join(changes.Diagnostics, "; ")), nil
			}
			inputs := search.SelectionInputsFromChanges(changes)
			if strings.TrimSpace(changePath) != "" {
				if inputs = search.SelectionInputsUnder(inputs, changePath); len(inputs) == 0 {
					return mcp.NewToolResultError(fmt.Sprintf("no changed declaration is in %s; changed files: %s", changePath, strings.Join(changes.ChangedFiles, ", "))), nil
				}
				selector += " --path " + changePath
			}
			var base *graph.Graph
			for _, input := range inputs {
				if input.Change == string(search.ChangeDeleted) && !strings.HasSuffix(input.File, "_test.go") && buildBaseline != nil {
					// The current graph no longer holds a deleted declaration;
					// read its former callers from the compared revision's
					// graph. Without it the declaration is reported unselected.
					if built, err := buildBaseline(ctx, ref); err == nil {
						base = built
					}
					break
				}
			}
			selection := queriesForRequest(ctx).SelectTestsWithBase(selector, inputs, exactOnly, pageOptions.MaxDepth, base)
			if packageName != "" {
				if err := selection.NarrowToPackage(g, packageName); err != nil {
					return mcp.NewToolResultError(err.Error()), nil
				}
			}
			return jsonToolResult(selection)
		}
		if selectTests {
			if strings.TrimSpace(term) == "" {
				return mcp.NewToolResultError("symbol must be a non-empty string when select=true"), nil
			}
			report := queriesForRequest(ctx).TransitiveTests(term, packageName, false)
			if report.Status == "not_found" {
				// A type, variable or constant selects the tests of its uses.
				if declarations := search.ResolveDeclarations(g, term, packageName); len(declarations) == 1 {
					declaration := declarations[0]
					return jsonToolResult(queriesForRequest(ctx).SelectTestsWithin(term, []search.SelectionInput{{StableID: declaration.ID, Name: declaration.Name, File: declaration.File}}, exactOnly, pageOptions.MaxDepth))
				}
				// A test helper selects the tests that reach it.
				if helpers := search.ResolveTestHelpers(g, term, packageName); len(helpers) == 1 {
					helper := helpers[0]
					return jsonToolResult(queriesForRequest(ctx).SelectTestsWithin(term, []search.SelectionInput{{StableID: helper.ID, Name: helper.Name, File: helper.File}}, exactOnly, pageOptions.MaxDepth))
				}
			}
			if report.Status != "exact" {
				return jsonToolResult(report)
			}
			match := report.MatchedSymbols[0]
			return jsonToolResult(queriesForRequest(ctx).SelectTestsWithin(term, []search.SelectionInput{{StableID: match.StableID, Name: match.Name, File: match.File}}, exactOnly, pageOptions.MaxDepth))
		}
		if transitive {
			if strings.TrimSpace(term) == "" {
				return mcp.NewToolResultError("symbol must be a non-empty string when transitive=true"), nil
			}
			report, err := queriesForRequest(ctx).TransitiveTestsPage(term, packageName, exactOnly, pageOptions)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonToolResult(report)
		}
		if exactOnly || packageName != "" {
			return mcp.NewToolResultError("exact_only and package require transitive=true, select=true, uncommitted=true, or since"), nil
		}
		results := search.Tests(g, term)
		return formatResults(g, results), nil
	})

	// Tool: gograph_coverage
	coverageTool := mcp.NewTool("gograph_coverage",
		mcp.WithDescription("Return the transitive set of production functions and methods statically reachable from one test function. Exact results have an all-static path; any parser-only or CHA dispatch edge degrades that symbol and its descendants to possible. Same-named tests in multiple packages return status=ambiguous and are never merged; retry with the stable test ID from matched_tests or gograph_identity. The optional package qualifier resolves the uncommon in-package versus external foo_test ID collision. Set exact_only=true to omit possible results. This is static attribution, not runtime or branch coverage proof. WHEN TO USE: To map one test to the product symbols it structurally exercises. NOT TO USE: To claim execution or branch coverage. RETURNS: gograph.coverage.v1 JSON with analysis precision, test-call resolution, matched tests, symbols, resolution, depth, representative stable-ID paths, and limitations."),
		mcp.WithString("test", mcp.Required(), mcp.Description("Exact test name or canonical stable test symbol ID")),
		mcp.WithString("package", mcp.Description("Optional exact Go package name used only to disambiguate matching test symbols")),
		mcp.WithBoolean("exact_only", mcp.Description("Return only symbols reached entirely through exact/static edges")),
	)
	addTool(coverageTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		testName, _ := args["test"].(string)
		if strings.TrimSpace(testName) == "" {
			return mcp.NewToolResultError("test must be a non-empty string"), nil
		}
		packageName, _ := args["package"].(string)
		report := queriesForRequest(ctx).Coverage(testName, packageName, boolArg(args, "exact_only"))
		data, err := json.Marshal(report)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_identity
	identityTool := mcp.NewTool("gograph_identity",
		mcp.WithDescription("Resolve an exact Go symbol spelling or canonical stable ID to location-independent symbol identity plus current source location. Canonical IDs are module import path + receiver/name and survive line shifts and file moves within the same package; package/module moves, receiver changes, and renames change the ID. Ambiguous short names return every candidate and never select one silently. An optional exact package qualifier disambiguates the uncommon in-package versus external foo_test ID collision. WHEN TO USE: Before persisting cross-document references or to re-resolve an existing stable ID. RETURNS: gograph.identity.v1 JSON with status exact, ambiguous, or not_found and deterministic matches."),
		mcp.WithString("symbol", mcp.Required(), mcp.Description("Exact symbol name, package/receiver-qualified spelling, or canonical stable ID")),
		mcp.WithString("package", mcp.Description("Optional exact Go package name used to disambiguate matching symbols")),
	)
	addTool(identityTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		symbol, _ := args["symbol"].(string)
		if strings.TrimSpace(symbol) == "" {
			return mcp.NewToolResultError("symbol must be a non-empty string"), nil
		}
		packageName, _ := args["package"].(string)
		report := search.IdentityInPackage(g, symbol, packageName)
		data, err := json.Marshal(report)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_hotspot
	hotspotTool := mcp.NewTool("gograph_hotspot",
		mcp.WithDescription("Rank functions by incoming call count (fan-in). `top` controls result count (default: 10; 0 = all). include_tests=true counts test-file call edges (excluded by default so test helpers don't dominate). A dynamic call site with several possible targets (err.Error()) counts for none unless possible=true; a NOTE gives how many were skipped. WHEN TO USE: deciding where to invest refactoring effort; high fan-in functions are the highest-risk change targets. NOT TO USE: single-package metrics (gograph_focus, gograph_coupling) or complexity (gograph_complexity). RETURNS: ranked function names with fan-in count and location."),
		mcp.WithInteger("top", mcp.Description("Number of results to return (default: 10, 0 = all)")),
		mcp.WithBoolean("include_tests", mcp.Description("Include call edges from *_test.go files (default false)")),
		mcp.WithBoolean("possible", mcp.Description("Count multi-target dynamic sites for every possible target")),
	)
	addTool(hotspotTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		top := 10
		includeTests, possible := false, false
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			var err error
			top, err = integerArg(args, "top", top)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if b, ok := args["include_tests"].(bool); ok {
				includeTests = b
			}
			possible = boolArg(args, "possible")
		}
		results, skipped := search.HotspotWith(g, top, includeTests, possible)
		data, err := json.Marshal(results)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		result := mcp.NewToolResultText(string(data))
		if skipped > 0 {
			result.Content = append(result.Content, mcp.NewTextContent(fmt.Sprintf("NOTE: %d dynamic call site(s) with several possible targets are not counted; possible=true counts them for every target", skipped)))
		}
		return result, nil
	})

	// Tool: gograph_deps
	depsTool := mcp.NewTool("gograph_deps",
		mcp.WithDescription("List the import dependencies of a named package. With transitive=false (default), returns direct imports; true returns the BFS closure. WHEN TO USE: When auditing package layering. NOT TO USE: For reverse lookup (use gograph_dependents). RETURNS: direct[] and transitive[] arrays; with mermaid=true, Mermaid flowchart text; found:false when absent."),
		mcp.WithString("package", mcp.Required(), mcp.Description("The target package path or name to inspect (e.g., 'internal/search', 'internal/cli')")),
		mcp.WithBoolean("transitive", mcp.Description("If true, return the full transitive import closure via Breadth-First Search (BFS)")),
		mcp.WithBoolean("mermaid", mcp.Description("Return Mermaid flowchart text instead of structured JSON")),
	)
	addTool(depsTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		pkg, ok := args["package"].(string)
		if !ok || pkg == "" {
			return mcp.NewToolResultError("package must be a non-empty string"), nil
		}
		transitive, _ := args["transitive"].(bool)
		result := search.Deps(g, pkg, transitive)
		if result == nil {
			return mcp.NewToolResultText(fmt.Sprintf(`{"package":%q,"found":false}`, pkg)), nil
		}
		if boolArg(args, "mermaid") {
			return mcp.NewToolResultText(search.DepsToMermaid(g, result)), nil
		}
		data, err := json.Marshal(result)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_changes
	changesTool := mcp.NewTool("gograph_changes",
		mcp.WithDescription("Compare Go declaration fingerprints, including bodies, without marking every symbol in an edited file modified. Without git_ref, inspects trusted persisted graph.json without refreshing, or the startup fallback if no usable artifact exists. With git_ref, refreshes and extracts a confined declaration baseline without compiling application code. Existing but deselected files are excluded, not deleted; unsafe inputs and parse failures produce diagnostics, never deletion proof. Missing legacy declaration fingerprints produce unknown. Read-only analysis. WHEN TO USE: After editing to identify changed declarations before impact/review. NOT TO USE: For line-level diffs or a complete census when evaluation is partial/cannot_evaluate. RETURNS: Native gograph.changes.v1 with complete/partial/cannot_evaluate, diagnostics, changed_files, and new/modified/deleted/excluded/unknown symbol rows; CLI uses the same value and exits 2 for incomplete evaluation."),
		mcp.WithString("git_ref", mcp.Description("Optional git reference to compare against (e.g., 'main', 'HEAD~5', 'v1.4.50')")),
	)
	addTool(changesTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		gitRef := ""
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			if r, ok := args["git_ref"].(string); ok {
				gitRef = r
			}
		}
		if gitRef != "" {
			g := graphForRequest(ctx)
			root := graphRoot(g)
			result, err := search.ChangesByGitRefContext(ctx, g, root, gitRef)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return nativeResult(result), nil
		}
		base, source := persistedGraphWithSource(indexedGraph)
		result := search.ChangesContext(ctx, base, graphRoot(base))
		toolResult := nativeResult(result)
		attachGraphState(toolResult, inspectedGraphState(ctx, base, source, selectedOptions))
		return toolResult, nil
	})

	// Tool: gograph_path
	pathTool := mcp.NewTool("gograph_path",
		mcp.WithDescription("Find the best call chain from one symbol to another. Competing paths rank exact before possible, then shorter, production before tests, typed resolution before heuristics, with a deterministic canonical tie-breaker. WHEN TO USE: To confirm reachability between non-adjacent symbols. NOT TO USE: For all transitive upstream callers (use gograph_impact). RETURNS: from, to, found, and steps[]; with mermaid=true, Mermaid flowchart text."),
		mcp.WithString("from", mcp.Required(), mcp.Description("The starting symbol name")),
		mcp.WithString("to", mcp.Required(), mcp.Description("The target symbol name")),
		mcp.WithBoolean("mermaid", mcp.Description("Return Mermaid flowchart text instead of structured JSON")),
	)
	addTool(pathTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		from, ok := args["from"].(string)
		if !ok || from == "" {
			return mcp.NewToolResultError("from must be a non-empty string"), nil
		}
		to, ok := args["to"].(string)
		if !ok || to == "" {
			return mcp.NewToolResultError("to must be a non-empty string"), nil
		}
		chain := search.Path(g, from, to, true)
		if len(chain) == 0 {
			return mcp.NewToolResultText(fmt.Sprintf(`{"from":%q,"to":%q,"found":false}`, from, to)), nil
		}
		if boolArg(args, "mermaid") {
			return mcp.NewToolResultText(search.PathToMermaid(chain)), nil
		}
		data, err := json.Marshal(map[string]any{
			"from":  from,
			"to":    to,
			"found": true,
			"steps": chain,
		})
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_stale
	staleTool := mcp.NewTool("gograph_stale",
		mcp.WithDescription("Check whether the trusted persisted graph index loaded from a regular, repository-confined .gograph/graph.json differs from the current selected-file inventory, effective Go build context, or selected source content digests. Modification times are returned only as diagnostics; legacy indexes without digests temporarily use the former mtime fallback until rebuilt. This tool intentionally does not refresh first; when the artifact is missing, unreadable, unsafe, or uses an unsupported source policy it compares against the startup auto-build fallback. WHEN TO USE: To decide whether CLI snapshot analysis or precise enrichment needs rebuilding. NOT TO USE: For module dependency freshness; for changed symbols (use gograph_changes). RETURNS: is_stale, graph_age, newest source metadata, changed_files, and build_context_changed."),
	)
	addTool(staleTool, func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		base, source := persistedGraphWithSource(indexedGraph)
		config, _ := buildctx.ResolveOrDefaultWithOptions(ctx, graphRoot(base), buildctx.ResolveOptions{BuildTags: selectedOptions.RequestedBuildTags, ExcludeDirs: selectedOptions.ExcludeDirs})
		sr := search.StaleWithConfig(base, graphRoot(base), config)
		data, err := json.Marshal(sr)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		result := mcp.NewToolResultText(string(data))
		attachGraphState(result, inspectedGraphState(ctx, base, source, selectedOptions))
		return result, nil
	})

	// Tool: gograph_complexity
	complexityTool := mcp.NewTool("gograph_complexity",
		mcp.WithDescription("Report estimated cyclomatic complexity for Go functions, sorted highest-to-lowest with severity labels (LOW/MEDIUM/HIGH/VERY HIGH). A function whose repository source cannot be read or parsed safely is retained as UNKNOWN with score -1. Optional `symbol` substring filters to a specific function or set of functions; `top` limits the report (default: 20; 0 = all). WHEN TO USE: During code quality audits, identifying functions that need decomposition, or setting complexity budgets in CI. NOT TO USE: For import dependency metrics (use gograph_coupling or gograph_deps); for God Object detection (use gograph_godobj). RETURNS: Structured list of functions with complexity score and severity label; empty when no functions match the filter."),
		mcp.WithString("symbol", mcp.Description("Optional Go function or method symbol name substring to filter the complexity report (e.g., 'Build')")),
		mcp.WithInteger("top", mcp.Description("Number of results to return, highest first (default: 20, 0 = all)")),
		mcp.WithBoolean("no_tests", mcp.Description("Drop functions declared in _test.go files")),
		mcp.WithString("path", mcp.Description("Keep functions in this repository-relative directory subtree")),
	)
	addTool(complexityTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		term := ""
		top := defaultReportTop
		filter := search.ComplexityFilter{}
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			if s, ok := args["symbol"].(string); ok {
				term = s
			}
			filter.NoTests = boolArg(args, "no_tests")
			filter.Path, _ = args["path"].(string)
			var err error
			if top, err = integerArg(args, "top", top); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
		}
		if top < 0 {
			return mcp.NewToolResultError("top must be 0 (all) or positive"), nil
		}
		filter.Top = top
		results := search.FilterComplexity(search.Complexity(g, term), filter)
		data, err := json.Marshal(results)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_coupling
	couplingTool := mcp.NewTool("gograph_coupling",
		mcp.WithDescription("Report fan-in (Ca), fan-out (Ce), and instability I=Ce/(Ca+Ce) per package. package filters by substring; include_stdlib and internal_only control scope. WHEN TO USE: To evaluate package isolation. RETURNS: Package coupling records; with mermaid=true, Mermaid flowchart text."),
		mcp.WithString("package", mcp.Description("Optional package name substring to filter results")),
		mcp.WithBoolean("include_stdlib", mcp.Description("Include standard-library packages in the report. Default false — users asking 'how coupled is my code?' rarely care about stdlib coupling.")),
		mcp.WithBoolean("internal_only", mcp.Description("Restrict the report to the project's own packages (anything starting with the module path from go.mod). Strictly stronger than excluding stdlib — also excludes third-party deps.")),
		mcp.WithBoolean("mermaid", mcp.Description("Return Mermaid flowchart text instead of structured JSON")),
	)
	addTool(couplingTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		term := ""
		opts := search.CouplingOptions{}
		mermaid := false
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			if p, ok := args["package"].(string); ok {
				term = p
			}
			if b, ok := args["include_stdlib"].(bool); ok {
				opts.IncludeStdlib = b
			}
			if b, ok := args["internal_only"].(bool); ok && b {
				if mod := search.ReadModulePath(graphRoot(g)); mod != "" {
					opts.ModuleOnly = mod
				}
			}
			mermaid = boolArg(args, "mermaid")
		}
		if mermaid {
			return mcp.NewToolResultText(search.CouplingToMermaid(g, term, opts)), nil
		}
		results := search.Coupling(g, term, opts)
		data, err := json.Marshal(results)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_arity
	arityTool := mcp.NewTool("gograph_arity",
		mcp.WithDescription("Find functions and methods with at least a threshold number of parameters — the long-parameter-list smell. `min` sets the inclusive minimum (default: 5; 0 includes zero-arity functions), matching CLI --min. WHEN TO USE: During code smell audits. NOT TO USE: For struct field counts (use gograph_fields or gograph_godobj). RETURNS: Functions meeting the threshold with parameter count, signature, and file location."),
		mcp.WithInteger("min", mcp.Description("Inclusive minimum argument count to report (default: 5; 0 includes zero-arity functions)")),
	)
	addTool(arityTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		minArgs := 5
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			var err error
			minArgs, err = integerArg(args, "min", minArgs)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
		}
		results := search.Arity(g, minArgs)
		return formatResults(g, results), nil
	})

	// Tool: gograph_concurrency
	concurrencyTool := mcp.NewTool("gograph_concurrency",
		mcp.WithDescription("Find indexed concurrency sites: goroutine spawns (`go` statements and sync.WaitGroup.Go), channel sends, and calls on sync.Mutex/RWMutex (TryLock included), WaitGroup and Once. Optional `term` filter (e.g., \"mutex\", \"goroutine\", \"channel\"); no_tests=true drops *_test.go rows. WHEN TO USE: race audits and concurrency refactors. NOT TO USE: sequential call flow (use gograph_callers/gograph_callees). RETURNS: file, line and primitive kind per site; empty when none. Channel receives and select statements are not indexed. LOCK SCOPE: pass `function` (a function or method selector) instead of `term` to parse that body now and list each Lock/RLock/TryLock, or call to a one-level indexed lock or unlock helper (lock(&m.mu), m.lock()), with its release (unlock lines, deferred until return, or not released) and the calls in between; spans are lexical, and a call after an unlock in the same block is not listed."),
		mcp.WithString("term", mcp.Description("Optional filter term (e.g., 'goroutine', 'mutex', 'channel')")),
		mcp.WithBoolean("no_tests", mcp.Description("Drop *_test.go sites")),
		mcp.WithString("function", mcp.Description("Function or method selector (e.g., 'Manager.startPass'); returns its lock scopes instead of the site list")),
	)
	addTool(concurrencyTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		term := ""
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			if t, ok := args["term"].(string); ok {
				term = t
			}
			if function, _ := args["function"].(string); strings.TrimSpace(function) != "" {
				if strings.TrimSpace(term) != "" {
					return mcp.NewToolResultError("pass either term or function, not both"), nil
				}
				report, err := search.LockScopes(g, g.Root, function)
				if err != nil {
					return mcp.NewToolResultError(err.Error()), nil
				}
				return mcp.NewToolResultText(search.FormatLockScopes(report)), nil
			}
		}
		results := search.Concurrency(g, term)
		if args, ok := request.Params.Arguments.(map[string]any); ok && boolArg(args, "no_tests") {
			results = search.WithoutTestResults(results)
		}
		return formatResults(g, results), nil
	})

	// Tool: gograph_httpcalls
	httpcallsTool := mcp.NewTool("gograph_httpcalls",
		mcp.WithDescription("List a bounded page of HTTP evidence from imported, unshadowed net/http Get/Post/PostForm/Head calls and possible NewRequest/NewRequestWithContext construction. Client receiver methods and arbitrary URL-building functions are not inferred. Static strings and bounded lexical base + static suffix expressions are recorded; runtime environment values are never read. Construction is not dispatch proof. Workspace http_clients may explicitly map bases or env:KEY to scoped logical authorities; unresolved destinations remain workspace diagnostics. Optional term matches method, URL/base, or function. RETURNS: gograph.results.v1 rows with file/line and dynamic base/suffix or request-only evidence in detail, plus total/returned/truncated/next_cursor. For server routes use gograph_routes."),
		mcp.WithString("term", mcp.Description("Optional filter term (matches method, URL, or function name — e.g., 'POST' or 'api.example.com')")),
	)
	addTool(httpcallsTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		term := ""
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			if t, ok := args["term"].(string); ok {
				term = t
			}
		}
		results := search.HTTPCalls(g, term)
		return formatResults(g, results), nil
	})

	// Tool: gograph_fixtures
	fixturesTool := mcp.NewTool("gograph_fixtures",
		mcp.WithDescription("Find test helper structs and factory/builder functions declared in *_test.go files for a named package. WHEN TO USE: Before writing new tests, to reuse existing helper builders, stubs and setup structs. NOT TO USE: For test functions that exercise a symbol (use gograph_tests); for test data files on disk (not in the graph). RETURNS: Helper structs and functions in the package's test files; empty when none exist."),
		mcp.WithString("package", mcp.Required(), mcp.Description("The package path or name (e.g., 'internal/auth')")),
	)
	addTool(fixturesTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		pkg, ok := args["package"].(string)
		if !ok || pkg == "" {
			return mcp.NewToolResultError("package must be a non-empty string"), nil
		}
		results := search.Fixtures(g, pkg)
		return formatResults(g, results), nil
	})

	// Tool: gograph_godobj
	godobjTool := mcp.NewTool("gograph_godobj",
		mcp.WithDescription("Detect God Object anti-pattern candidates by scoring structs on method count, field count, and outgoing call count. Thresholds: `methods` (default: 5), `fields` (default: 8), `calls` (default: 15); `top` limits results (default: 10). Exceeding any enabled threshold qualifies a struct, and the combined excess determines rank. WHEN TO USE: During architecture reviews to find monolithic structs that should be decomposed. NOT TO USE: For general struct layout inspection (use gograph_fields); for single-function complexity (use gograph_complexity). RETURNS: Ranked candidates with method, field, and call counts; empty when no threshold is exceeded."),
		mcp.WithInteger("methods", mcp.Description("Minimum method count (default: 5)")),
		mcp.WithInteger("fields", mcp.Description("Minimum field count (default: 8)")),
		mcp.WithInteger("calls", mcp.Description("Minimum outgoing call count (default: 15)")),
		mcp.WithInteger("top", mcp.Description("Maximum results to return (default: 10)")),
	)
	addTool(godobjTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		p := search.DefaultGodObjectParams()
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			methods, err := integerArg(args, "methods", p.MinMethods)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			fields, err := integerArg(args, "fields", p.MinFields)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			calls, err := integerArg(args, "calls", p.MinCalls)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			top, err := integerArg(args, "top", p.Top)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if methods >= 0 {
				p.MinMethods = methods
			}
			if fields >= 0 {
				p.MinFields = fields
			}
			if calls >= 0 {
				p.MinCalls = calls
			}
			if top >= 0 {
				p.Top = top
			}
		}
		candidates := search.GodObjects(g, p)
		data, err := json.Marshal(candidates)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_skeleton
	skeletonTool := mcp.NewTool("gograph_skeleton",
		mcp.WithDescription("Emit API signatures with function bodies stripped — struct definitions, interface declarations, and function/method signatures only. file (or files) selects indexed files, each with its import block; omit both for the whole repository (can be very large). WHEN TO USE: For a file's declarations or a map of the codebase. NOT TO USE: For full implementations (use gograph_source); for a single package (use gograph_public). RETURNS: Multi-line text of stripped declarations and package names."),
		mcp.WithString("file", mcp.Description("Optional repository-relative indexed file; only its package, imports and declarations. Unknown files are errors, never a repository fallback.")),
		mcp.WithArray("files", mcp.Description("Several indexed files, each block headed by its path"), mcp.WithStringItems()),
	)
	addTool(skeletonTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			if raw, provided := args["files"].([]any); provided && len(raw) > 0 {
				var blocks []string
				for _, value := range raw {
					file, ok := value.(string)
					if !ok || file == "" {
						return mcp.NewToolResultError("files must be non-empty strings"), nil
					}
					text, err := search.SkeletonFile(g, file)
					if err != nil {
						return mcp.NewToolResultError(file + ": " + err.Error()), nil
					}
					blocks = append(blocks, "// "+file+"\n"+text)
				}
				return mcp.NewToolResultText(strings.Join(blocks, "\n---\n")), nil
			}
			if value, provided := args["file"]; provided {
				file, ok := value.(string)
				if !ok || file == "" {
					return mcp.NewToolResultError("file must be a non-empty string"), nil
				}
				text, err := search.SkeletonFile(g, file)
				if err != nil {
					return mcp.NewToolResultError(err.Error()), nil
				}
				return mcp.NewToolResultText(text), nil
			}
		}
		return mcp.NewToolResultText(search.Skeleton(g)), nil
	})

	// Tool: gograph_returnusage
	returnusageTool := mcp.NewTool("gograph_returnusage",
		mcp.WithDescription("Show how each caller uses the return value(s) of a named function: discarded, assigned, partially ignored, returned upstream, or passed directly to another call. WHEN TO USE: Before changing a function's return signature — see which callers ignore the error or only use some return values. NOT TO USE: For error propagation tracing (use gograph_errorflow); for finding all callers without usage detail (use gograph_callers). RETURNS: List of call sites with usage classification (discarded/assigned/partially_ignored/returned/passed); empty when the function has no callers."),
		mcp.WithString("function", mcp.Required(), mcp.Description("The function name to analyse (e.g., 'ValidateToken')")),
	)
	addTool(returnusageTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		fn, ok := args["function"].(string)
		if !ok || fn == "" {
			return mcp.NewToolResultError("function must be a non-empty string"), nil
		}
		results := search.ReturnUsages(g, fn)
		return formatResults(g, results), nil
	})

	// Tool: gograph_mutate
	mutateTool := mcp.NewTool("gograph_mutate",
		mcp.WithDescription("Find struct-field and package-global mutation sites. Use Type.Field to exclude same-named fields on unrelated types; ordinary local-variable assignments are excluded. A precise graph adds ++/+=, pointer-alias, atomic/sync/wrapper, and channel mutations and re-runs that analysis after source edits. WHEN TO USE: Diagnosing state changes or auditing mutability. NOT TO USE: For field declarations (gograph_fields) or whole-struct initialization (gograph_literals). RETURNS: Mutation locations and indirect mutator method names when applicable."),
		mcp.WithString("field", mcp.Required(), mcp.Description("The field name to search for mutations (e.g., 'Status')")),
	)
	addTool(mutateTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		field, ok := args["field"].(string)
		if !ok || field == "" {
			return mcp.NewToolResultError("field must be a non-empty string"), nil
		}
		results := search.Mutate(g, field)
		return formatResults(g, results), nil
	})

	// Tool: gograph_stats
	statsTool := mcp.NewTool("gograph_stats",
		mcp.WithDescription("Report trusted persisted-index health and counts without refreshing source analysis, or startup-fallback health when graph.json is missing, unreadable, unsafe, or uses an unsupported source policy: schema/build timestamps, complete/partial status, ast/precise/precise_fallback analysis status, scanned/parsed/reused/rebuilt-package/failure counts, and graph entity totals. WHEN TO USE: To validate the snapshot/fallback before relying on its data. NOT TO USE: For a live symbol profile (use gograph_node or gograph_complexity). RETURNS: Structured build health and repository counts."),
	)
	addTool(statsTool, func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		base, source := persistedGraphWithSource(indexedGraph)
		st := search.Stats(base)
		data, err := json.Marshal(st)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		result := mcp.NewToolResultText(string(data))
		attachGraphState(result, inspectedGraphState(ctx, base, source, selectedOptions))
		return result, nil
	})

	// Tool: gograph_trace
	// Alias for gograph_errorflow -- kept for backward compatibility with agents
	// that learned the 'trace' name from earlier CLI versions or documentation.
	traceTool := mcp.NewTool("gograph_trace",
		mcp.WithDescription("Alias for gograph_errorflow. Refreshes in-memory source analysis, then traces an error string heuristically from its definition up through the call chain to HTTP handlers. WHEN TO USE: Prefer gograph_errorflow; this alias exists for compatibility. RETURNS: The same structured output as gograph_errorflow."),
		mcp.WithString("term", mcp.Required(), mcp.Description("Error string or symbol name to trace (e.g. 'ErrNotFound', 'permission denied')")),
		mcp.WithBoolean("no_tests", mcp.Description("If true, skip collecting related test functions")),
	)
	addTool(traceTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		term, ok := args["term"].(string)
		if !ok || term == "" {
			return mcp.NewToolResultError("term must be a non-empty string"), nil
		}
		noTests := false
		if v, ok := args["no_tests"].(bool); ok {
			noTests = v
		}
		result := search.ErrorFlow(g, term, !noTests)
		data, err := json.Marshal(search.NewErrorFlowPayload(result))
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_diagram
	diagramTool := mcp.NewTool("gograph_diagram",
		mcp.WithDescription("Refresh source analysis and generate a Mermaid architecture diagram of the package dependency graph. WHEN TO USE: Onboarding, architecture review, or communicating package structure. Use group_by=module for monorepos and group_by=file for drill-downs. NOT TO USE: For call-graph traversal or single-package focus. RETURNS: Mermaid text; use max_depth or coarser grouping for large graphs."),
		mcp.WithString("group_by", mcp.Description("Grouping level: 'package' (default), 'module', 'service', or 'file'")),
		mcp.WithInteger("max_depth", mcp.Description("Maximum BFS depth from graph roots (0 = unlimited)")),
		mcp.WithBoolean("include_stdlib", mcp.Description("If true, include Go standard library packages in the diagram")),
	)
	addTool(diagramTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, _ := request.Params.Arguments.(map[string]any)
		groupBy := "package"
		maxDepth := 0
		includeStdlib := false
		if args != nil {
			if v, ok := args["group_by"].(string); ok && v != "" {
				groupBy = v
			}
			var err error
			maxDepth, err = integerArg(args, "max_depth", maxDepth)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if v, ok := args["include_stdlib"].(bool); ok {
				includeStdlib = v
			}
		}
		diagram := search.DiagramToMermaid(g, groupBy, maxDepth, includeStdlib)
		return mcp.NewToolResultText(diagram), nil
	})

	// Tool: gograph_check
	checkTool := mcp.NewTool("gograph_check",
		mcp.WithDescription("Refresh source analysis and run static policy checks: boundaries, API drift, changed-route/export tests, test coverage, orphans, globals, arity, and complexity. The default or a relative checks config is confined to a regular non-linked file beneath the project; an absolute config is an explicit operator-selected regular file. Baselines use the same validated builder as CLI: a value ending in `.json` loads a regular saved graph inside the project root with no linked component and the exact current source-policy marker, ignoring its serialized root; otherwise it is treated as a Git ref and extracted temporarily. WHEN TO USE: During PR review or pre-commit analysis. NOT TO USE: For CI process exit enforcement (use CLI gograph gate). RETURNS: Structured pass/warn/fail status, findings, and summary counts."),
		mcp.WithString("since", mcp.Description("Git ref or regular in-project saved graph path ending in .json, with no linked component and the exact current source-policy marker, for api_drift")),
		mcp.WithBoolean("uncommitted", mcp.Description("If true, include uncommitted changes in the analysis scope")),
		mcp.WithString("config", mcp.Description("Optional checks.json path; relative/default paths are project-confined, while an absolute path explicitly selects a regular local file")),
	)
	addTool(checkTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		args, _ := request.Params.Arguments.(map[string]any)
		var sinceRef string
		uncommitted := false
		configPath := ""
		if args != nil {
			if v, ok := args["since"].(string); ok {
				sinceRef = v
			}
			if v, ok := args["uncommitted"].(bool); ok {
				uncommitted = v
			}
			if v, ok := args["config"].(string); ok {
				configPath = v
			}
		}
		root := g.Root
		if root == "" {
			root = "."
		}
		boundariesPolicy, _ := projectfile.PolicyPath(root, "boundaries.json")
		cfg := &search.CheckConfig{
			Checks: map[string]any{
				"boundaries":     "warn",
				"max_arity":      map[string]any{"level": "warn", "value": 6.0},
				"max_complexity": map[string]any{"level": "warn", "value": 20.0},
			},
			BoundariesConfig: filepath.Join(root, filepath.FromSlash(boundariesPolicy)),
		}
		defaultChecks, _ := projectfile.PolicyPath(root, "checks.json")
		data, _, foundConfig, err := projectfile.ReadConfig(root, configPath, defaultChecks)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("failed to read config: %v", err)), nil
		}
		if foundConfig {
			if err := json.Unmarshal(data, cfg); err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("failed to parse config: %v", err)), nil
			}
		}
		if cfg.BoundariesConfig != "" && !filepath.IsAbs(cfg.BoundariesConfig) {
			cfg.BoundariesConfig = filepath.Join(root, cfg.BoundariesConfig)
		}
		if sinceRef != "" {
			cfg.Baseline = sinceRef
		}
		var baselineGraph *graph.Graph
		if cfg.Baseline != "" {
			var err error
			baselineGraph, err = buildBaseline(ctx, cfg.Baseline)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("failed to build baseline graph for %q: %v", cfg.Baseline, err)), nil
			}
		}
		p := &search.CheckParams{
			CurrentGraph:  g,
			BaselineGraph: baselineGraph,
			Config:        cfg,
			SinceRef:      cfg.Baseline,
			Uncommitted:   uncommitted,
			RootDir:       root,
		}
		report, err := search.RunChecks(p)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("check failed: %v", err)), nil
		}
		checkData, err := json.Marshal(report)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(checkData)), nil
	})

	// Tool: gograph_session_create
	sessionCreateTool := mcp.NewTool("gograph_session_create",
		mcp.WithDescription("Start a telemetry audit session for tracking agent compliance and tool success metrics. Writes only regular, repository-confined session state under .gograph/sessions and refuses linked storage; MCP annotations mark it mutating and non-idempotent. No prerequisites once the MCP server is running. WHEN TO USE: Call once at the start of a multi-step coding task to track your work. Pass the returned ID as session_id on this caller's later requests. An intention given here becomes the session's default: later calls that omit intention use it. Independent callers may create alongside other active sessions. RETURNS: Message with the caller session ID."),
		mcp.WithString("custom_word", mcp.Description("Optional word prefix for the session ID; only letters, digits and underscores are kept ('fix-parser' becomes 'fixparser')")),
	)
	addTool(sessionCreateTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, _ := request.Params.Arguments.(map[string]any)
		customWord := ""
		if args != nil {
			if w, ok := args["custom_word"].(string); ok {
				customWord = w
			}
		}
		callerID, _ := args["session_id"].(string)
		intention, _ := args["intention"].(string)
		sessionID, err := session.StartCallerSessionWithIntentionAt(serverRoot, customWord, callerID, session.OwnerMCP, intention)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		message := fmt.Sprintf("Session %q successfully created and activated.", sessionID)
		if cleaned := session.CleanSessionWord(customWord); cleaned != customWord {
			if cleaned == "" {
				cleaned = "session"
			}
			message += fmt.Sprintf(" Note: the word %q was stored as %q (%s).", customWord, cleaned, session.SessionWordRule)
		}
		return mcp.NewToolResultText(message), nil
	})

	// Tool: gograph_session_end
	sessionEndTool := mcp.NewTool("gograph_session_end",
		mcp.WithDescription("End only the explicitly selected caller session, append its end record, and remove its active marker through repository-confined regular-file operations. MCP annotations mark it mutating and non-idempotent. No additional prerequisite once the MCP server is running. WHEN TO USE: Call once after you have completed all edits and post-edit reviews. NOT TO USE: When no session is active. RETURNS: Message confirming ending of the session."),
	)
	addTool(sessionEndTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, _ := request.Params.Arguments.(map[string]any)
		callerID, _ := args["session_id"].(string)
		sessionID, err := session.EndCallerSessionAt(serverRoot, callerID)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(fmt.Sprintf("Session %q successfully ended.", sessionID)), nil
	})

	// Tool: gograph_session_audit
	sessionAuditTool := mcp.NewTool("gograph_session_audit",
		mcp.WithDescription("Review and grade agent compliance (Plan rule, Review rule, Composability/Efficiency) and tool success rates. Session IDs are strictly validated and only regular repository-confined logs are read. No additional prerequisite once the MCP server is running. WHEN TO USE: After ending a session to obtain compliance metrics and recommendations. RETURNS: Audited session details and grade."),
		mcp.WithString("session_id", mcp.Description("Optional session ID to audit. If not supplied, audits the most recent session in the repository.")),
		mcp.WithBoolean("json", mcp.Description("Set to true to return structured JSON format instead of human-readable ASCII layout.")),
	)
	addTool(sessionAuditTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, _ := request.Params.Arguments.(map[string]any)
		sessionID := ""
		jsonMode := false
		if args != nil {
			if s, ok := args["session_id"].(string); ok {
				sessionID = s
			}
			if j, ok := args["json"].(bool); ok {
				jsonMode = j
			}
		}

		var stdout, stderr bytes.Buffer
		exitCode := session.RunAuditToAt(serverRoot, sessionID, jsonMode, &stdout, &stderr)

		if exitCode != 0 {
			return mcp.NewToolResultError(fmt.Sprintf("Audit failed: %s", stderr.String())), nil
		}

		return mcp.NewToolResultText(stdout.String()), nil
	})

	// Tool: gograph_session_cleanup
	sessionCleanupTool := mcp.NewTool("gograph_session_cleanup",
		mcp.WithDescription("Archive stale and inactive session telemetry without following linked repository paths; never deletes. Each pass moves files into .gograph/_to_delete/<UTC time>_<suffix>/. First ends other callers' CLI-owned sessions idle past the idle limit (GOGRAPH_SESSION_IDLE_LIMIT, default 2h) or MCP-owned sessions whose server process exited on this host (owners without metadata or on another host are kept), listing each, and archives an unselected legacy active_session.json; then archives logs with end records; preserves the selected active log and refuses while any other caller is still live. MCP annotations mark this operation mutating and destructive. No prerequisites. WHEN TO USE: Call after auditing to keep the repository clean. RETURNS: Each ended session, any archived legacy pointer, and the number of session logs moved with the archive folder, or Nothing to archive."),
	)
	addTool(sessionCleanupTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, _ := request.Params.Arguments.(map[string]any)
		callerID, _ := args["session_id"].(string)
		report, err := session.CleanupCallerSessionsReportAt(serverRoot, callerID)
		lines := report.Lines()
		if err != nil {
			return mcp.NewToolResultError(strings.Join(append(lines, err.Error()), "\n")), nil
		}
		if report.ArchiveDir == "" {
			lines = append(lines, "Nothing to archive.")
		}
		return mcp.NewToolResultText(strings.Join(lines, "\n")), nil
	})
	// Tool: gograph_wiki
	wikiTool := mcp.NewTool("gograph_wiki",
		mcp.WithDescription("Generate the llm-wiki/ directory of machine-first markdown pages from the static graph. Pages produced: overview.md, architecture.md, hotspots.md, routes.md, env.md, errors.md, concurrency.md, api-surface.md, and one packages/<name>.md per internal package. A relative output is anchored beneath the graph root and rejects linked components; an absolute output explicitly selects a local destination whose final directory must be real. Generated page paths and regular-file writes remain confined beneath the selected output root. Writes may overwrite existing regular files; MCP annotations mark it mutating and destructive. WHEN TO USE: At the start of an agent session on an unfamiliar codebase — run once to get a token-efficient orientation without issuing dozens of individual tool calls. NOT TO USE: For targeted symbol lookups (use gograph_context or gograph_source). RETURNS: JSON manifest of written page filenames and a count; error when the graph cannot be loaded or the output directory is unsafe or cannot be created."),
		mcp.WithString("output", mcp.Description("Wiki directory: relative paths are graph-rooted; an absolute path explicitly selects a real local output root (default 'llm-wiki')")),
	)
	addTool(wikiTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		outputDir := "llm-wiki"
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			if v, ok := args["output"].(string); ok && v != "" {
				outputDir = v
			}
		}
		gen := wiki.New(g)
		pages, err := gen.Generate(outputDir)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("wiki generation failed: %v", err)), nil
		}
		var written []string
		for _, p := range pages {
			if p.Content != "" {
				written = append(written, p.Filename)
			}
		}
		resolvedOutput := outputDir
		if !filepath.IsAbs(resolvedOutput) {
			resolvedOutput = filepath.Join(graphRoot(g), filepath.Clean(resolvedOutput))
		}
		data, err := json.Marshal(map[string]any{
			"output": resolvedOutput,
			"count":  len(written),
			"pages":  written,
		})
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_summary
	summaryTool := mcp.NewTool("gograph_summary",
		mcp.WithDescription("Single-call codebase briefing: top 3 hotspots (most-called symbols), worst instability package, highest cyclomatic complexity function, total orphan count, and god-object count. WHEN TO USE: At the very start of any session — replaces running gograph_hotspot + gograph_coupling + gograph_orphans + gograph_complexity + gograph_godobj separately (5 calls → 1). NOT TO USE: For detailed drill-down into a specific metric (use the dedicated tool after reviewing summary). RETURNS: JSON with symbols, packages, hotspots[], worst_instability, top_complexity, orphan_count, and god_object_count."),
	)
	addTool(summaryTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g := graphForRequest(ctx)
		hotspots := search.Hotspot(g, 3, false)
		coupling := search.Coupling(g, "", search.CouplingOptions{})
		complexity := search.Complexity(g, "")
		orphanList := search.ReachableOrphans(g)
		godObjs := search.GodObjects(g, search.DefaultGodObjectParams())
		stats := search.Stats(g)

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
		data, err := json.Marshal(res)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_untested
	untestedTool := mcp.NewTool("gograph_untested",
		mcp.WithDescription("Sweep the full graph in one pass and return called production functions and methods without an exact transitive static path from any test. Precise direct calls and proof-backed concrete interface receivers are exact; open CHA or parser-only paths propagate possible to descendants, which remain visible with test_resolution=possible and possible_test_count. Repeatable CLI --exclude globs map to the MCP exclude string array and match repository-relative source paths lexically. This is static attribution, not runtime coverage proof. WHEN TO USE: During test census or pre-release hardening; it replaces N forward coverage or direct gograph_tests probes. NOT TO USE: For running tests or proving branch execution. RETURNS: JSON rows sorted by caller_count with stable_id, name, kind, file, line, caller_count, package, test_resolution, and optional possible_test_count."),
		mcp.WithString("pkg", mcp.Description("Optional package name substring to filter results (e.g. 'cli', 'search')")),
		mcp.WithInteger("top", mcp.Description("Limit results to top N by caller count (default: 20, 0 = all)")),
		mcp.WithArray("exclude", mcp.WithStringItems(), mcp.Description("Repository-relative path globs to exclude; use prefix/** for all descendants")),
		mcp.WithBoolean("exclude_interface_methods", mcp.Description("Skip methods implementing an interface method (Error, String, MarshalJSON, or a repository interface); the response then is {summary, results} with the skipped count")),
		mcp.WithString("coverprofile", mcp.Description("Repository-relative go test -coverprofile file (merged profiles allowed): report production functions with no executed statement instead; the response then is {summary, results}")),
	)
	addTool(untestedTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		options := search.UntestedOptions{}
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			options.ExcludeInterfaceMethods = boolArg(args, "exclude_interface_methods")
			if name, _ := args["coverprofile"].(string); name != "" {
				profile, err := repositoryCoverProfile(graphForRequest(ctx), name)
				if err != nil {
					return mcp.NewToolResultError(err.Error()), nil
				}
				options.Coverage = profile
			}
		}
		results, summary := queriesForRequest(ctx).UntestedWith(options)

		// Parse optional filters from MCP arguments.
		pkg := ""
		top := defaultReportTop
		if args, ok := request.Params.Arguments.(map[string]any); ok {
			if v, ok := args["pkg"].(string); ok {
				pkg = v
			}
			var err error
			top, err = integerArg(args, "top", top)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			excludes, err := stringSliceArg(args, "exclude")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			results, err = search.FilterUntested(results, excludes)
			if err != nil {
				return mcp.NewToolResultError("invalid exclude glob: " + err.Error()), nil
			}
		}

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
		if top > 0 && len(results) > top {
			results = results[:top]
		}
		if options.ExcludeInterfaceMethods || options.Coverage != nil {
			if results == nil {
				results = []search.UntestedResult{}
			}
			return jsonToolResult(struct {
				Summary search.UntestedSummary  `json:"summary"`
				Results []search.UntestedResult `json:"results"`
			}{summary, results})
		}

		data, err := json.Marshal(results)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	// Tool: gograph_uncovered
	uncoveredTool := mcp.NewTool("gograph_uncovered",
		mcp.WithDescription("Changed lines of non-test Go files that a go test -coverprofile run never executed, as exact line ranges per file (gograph.uncovered.v1). Lines outside coverage blocks are never reported; changed files without profile data are listed separately. WHEN TO USE: After running tests with -coverprofile, to see which lines of your change no test executed. RETURNS: files with uncovered ranges, changed and uncovered line counts."),
		mcp.WithBoolean("uncommitted", mcp.Description("Compare the working tree with HEAD, including untracked files")),
		mcp.WithString("since", mcp.Description("Git ref: compare the working tree with this ref")),
		mcp.WithString("coverprofile", mcp.Required(), mcp.Description("Repository-relative go test -coverprofile file")),
	)
	addTool(uncoveredTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, _ := request.Params.Arguments.(map[string]any)
		uncommitted := boolArg(args, "uncommitted")
		sinceRef, _ := args["since"].(string)
		name, _ := args["coverprofile"].(string)
		if uncommitted == (sinceRef != "") || name == "" {
			return mcp.NewToolResultError("provide coverprofile and exactly one of uncommitted=true or since"), nil
		}
		g := graphForRequest(ctx)
		profile, err := repositoryCoverProfile(g, name)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		selector := "--since " + sinceRef
		if uncommitted {
			selector = "--uncommitted"
		}
		changed, err := search.ChangedGoLines(ctx, g.Root, sinceRef)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return jsonToolResult(search.Uncovered(selector, g.Root, changed, profile))
	})

	// Tool: gograph_doc
	docTool := mcp.NewTool("gograph_doc",
		mcp.WithDescription("Fetch Go documentation for a package, stdlib symbol, or third-party symbol by running `go doc <query>`. The handler does not query the graph, though the project-scoped MCP server must already have started with a usable artifact or buildable Go source. Filesystem-shaped queries are rejected, and the command is refused for source-tree links the Go toolchain may inspect across the selected root plus its effective module root, or the workspace root and member trees; .git and .gograph are excluded from that preflight. It also refuses a special recognized Go build input, linked/non-regular Go tool metadata (go.mod, go.sum, go.work, go.work.sum, or vendor/modules.txt), or a workspace member outside the workspace directory. Each applicable member directory, go.mod, and optional go.sum is validated first. Dependency and toolchain resolution remain open-world under the user's Go environment. WHEN TO USE: When a call chain reaches code outside the project. NOT TO USE: For project-internal symbols (use gograph_source or gograph_context). RETURNS: A one-element JSON array containing {query, output}, where output is the raw go doc text; an error when the query or repository input is unsafe, the symbol is not found, or go is unavailable."),
		mcp.WithString("query", mcp.Required(), mcp.Description("The go doc query string. Examples: 'fmt.Errorf', 'net/http.HandleFunc', 'io.Reader', 'github.com/jackc/pgx/v5.Conn.QueryRow'")),
	)
	addTool(docTool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		query, ok := request.Params.Arguments.(map[string]any)
		if !ok {
			return mcp.NewToolResultError("invalid arguments"), nil
		}
		q, _ := query["query"].(string)
		if q == "" {
			return mcp.NewToolResultError("query is required"), nil
		}
		if err := scanner.ValidateGoDocQuery(q); err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		docRoot, err := scanner.SourceValidationRoot(graphRoot(g))
		if err != nil {
			return mcp.NewToolResultError("cannot determine repository validation root: " + err.Error()), nil
		}
		if err := scanner.ValidateToolchainSourceInputs(docRoot); err != nil {
			return mcp.NewToolResultError("refusing to run the Go toolchain with unsafe repository source or metadata: " + err.Error()), nil
		}

		cmd := exec.CommandContext(ctx, "go", "doc", q)
		cmd.Dir = docRoot
		out, err := cmd.Output()
		if err != nil {
			var exitErr *exec.ExitError
			errMsg := err.Error()
			if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
				errMsg = strings.TrimSpace(string(exitErr.Stderr))
			}
			return mcp.NewToolResultError(errMsg), nil
		}
		text := strings.TrimSpace(string(out))
		type docResult struct {
			Query  string `json:"query"`
			Output string `json:"output"`
		}
		data, err := json.Marshal([]docResult{{Query: q, Output: text}})
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})
}

func sanitizeGitRef(ref string) error {
	if ref == "" || strings.HasPrefix(ref, "-") || !safeGitRef.MatchString(ref) {
		return fmt.Errorf("invalid git reference: contains unsafe characters or is empty")
	}
	return nil
}

// jsonToolResult marshals a versioned report as compact JSON text.
func jsonToolResult(value any) (*mcp.CallToolResult, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(string(data)), nil
}

// repositoryCoverProfile reads a coverage profile confined to the repository.
func repositoryCoverProfile(g *graph.Graph, name string) (*search.CoverageProfile, error) {
	if g == nil || g.Root == "" {
		return nil, fmt.Errorf("graph root is unavailable")
	}
	reader, err := sourcefs.Open(g.Root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	data, err := reader.ReadRegularFileLimit(name, 512<<20)
	if err != nil {
		return nil, fmt.Errorf("read coverage profile %q (repository-relative regular file): %w", name, err)
	}
	return search.ParseCoverProfile(data, g)
}

// reviewBaseLoader adapts the server's baseline builder for review's
// deleted-declaration evidence; nil when the server has none.
func reviewBaseLoader(buildBaseline func(context.Context, string) (*graph.Graph, error)) search.BaseGraphLoader {
	if buildBaseline == nil {
		return nil
	}
	return func(ctx context.Context, ref string) (*graph.Graph, error) {
		return buildBaseline(ctx, ref)
	}
}
