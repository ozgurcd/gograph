# gograph for Coding Agents

For Codex registration and verification, see [Codex MCP setup](codex-integration.md).
For `.claude/skills` directory symlinks, use v1.7.2+ with matching
`--exclude-dirs=.claude/skills` on build and MCP startup; see
[the masking and security boundary](build-selection.md#symlinked-skills-and-tooling-directories).

How `gograph` helps coding agents (Claude Code, Cursor, Copilot, Gemini, Codeium, Antigravity, etc.) work effectively in Go repositories.

`query TokenTTLSecs --no-tests` includes struct fields and excludes test-file
results. Precise builds resolve constant route paths and typed assignment
receivers. Unresolved routes and known fields without resolved mutation sites
carry named diagnostics. See [query contracts](query-contracts.md) for the
file-selector support matrix, mutation limits, and `freshness_context` diagnostic.
For a file list, use `tests SYMBOL --transitive --files-only`.

## The problem gograph solves

Coding agents typically explore a repo by reading raw files and grepping. This is fine for small projects but becomes expensive in larger Go codebases:

- **Context burn** — each `Read` of a 500-line file fills the context window with bodies the agent doesn't need just to learn that a function exists.
- **Repeated first-orientation** — answering "where does X live?" or "what calls Y?" can require several text searches and source reads.
- **Missed structure** — agents read files in isolation and miss the package layout, import graph, and call relationships that a human would skim from a directory tree.
- **Stale mental model** — after edits, the agent's earlier reads no longer reflect reality.

`gograph` produces a static, AST-derived map of the repo so the agent can answer structural questions from one small file (`.gograph/GRAPH_REPORT.md`) instead of dozens of file reads.

## What it gives the agent

A single command (`gograph build .`) emits `graph.json` plus nine focused Markdown reports under `.gograph/`:

| Artifact | Use |
|---|---|
| `GRAPH_REPORT.md` + split reports | Human + agent readable summaries for symbols, dependencies, routes, SQL, errors, configuration, concurrency, and tests. |
| `graph.json` | Machine-readable full graph — dependencies, packages, files, structs, interfaces, funcs, methods, imports, call edges, env reads, SQL queries, errors, concurrency primitives, test edges. |

*Note: Use `gograph build . --precise` for type-checked interface, CHA, and SSA enrichment. Add `--strict` when CI must fail if enrichment falls back; the diagnostic artifact is still published or retained. Add `--tags=integration` (or another validated comma-separated tag list) when tagged files and tests must be part of that graph; an explicit value replaces `GOFLAGS -tags`, while omitting it preserves inherited behavior. SSA bodies are limited to selected repository packages rather than the transitive dependency closure; imported types and local external-call references remain available. That production enrichment requires compilable, build-selected packages; if type/load analysis fails or omits an indexed non-test file, gograph warns, retains the AST graph, and records `precise_fallback`, unless a fresh successful precise artifact already covers the same sources. Test packages are resolved separately: broken tests produce `typed_partial` test attribution without downgrading successful production precision. Typed-only test targets are recomputed on incremental builds rather than restored as parser facts. Persisted graph JSON over 1 GiB is rejected before allocation. `GOGRAPH_MAX_ARTIFACT_BYTES` overrides that ceiling (1 MiB to 8 GiB; for example `2GiB`) and is not the soft `--max-memory` target. An invalid value refuses startup. Rerun `gograph build` to reconstruct an oversized graph from source. On constrained hosts, `gograph build . --precise --memory-mode=low --max-memory=1GiB` preserves precision while prioritizing lower heap use through aggressive reclamation and a soft Go runtime memory target; it is not a hard RSS cap and may use more GC CPU. `go.work` sibling modules are accepted inside the nearest real Git checkout, and unrelated non-Go data-file links do not block precision; linked directories, Go inputs, and tool metadata remain rejected.*

And query commands the agent can invoke without re-parsing:

Start an agent session with `gograph doctor --json` so an older PATH-resolved
or shadowed installation and the current graph's freshness, analysis
capabilities, or build-context diagnostic are visible before any MCP result is
trusted.

```sh
gograph explore <term...> [--compact|--deep] # bounded discovery at the response depth the agent needs
gograph query <term> [--package P] # symbol/package/file/import/call substring search; --package (or --path) alone lists that scope's declarations
gograph focus <package>         # isolate context for a specific package
gograph callers <function|Interface.Method> [--no-tests] [--depth N] [--exact] # who calls it; interface-qualified queries expand precise CHA targets
gograph callees <function> [--no-tests] [--depth N] # what it calls; --depth 2-10 (alias --max-depth) expands N hops down
gograph implementers <interface> # precise production types plus test-file fakes; add --test-only for only fakes
gograph interfaces <struct>     # which interfaces a struct satisfies (precise if --precise used)
gograph fields <struct>         # extract fields and types of a struct
gograph source <symbol...> [--package P] # extract the indexed declarations' source blocks; --package picks one of same-named ones
gograph source <sym|file.go> --lines A-B  # one region of a declaration or file (imports included)
gograph impact <symbol>         # find downstream callers (blast radius)
gograph impact --uncommitted    # find blast radius of all uncommitted code changes
gograph impact --since main     # blast radius of all symbols changed since main (PR-level)
gograph orphans                 # functions unreachable via BFS from main/init, test, route, and eligible public roots — stricter than a 0-call check
gograph routes [term] --module <module>  # bounded production HTTP route page; add --include-tests when needed
gograph imports <pkg>           # trace external/internal package usage
gograph sql [term] --table <table> --verb <verb> --no-tests # bounded PostgreSQL static SQL page; declared static strings are resolved; filters are optional/repeatable
gograph errors                  # custom error variables and panics mapped to their source
gograph embeds <struct>         # find which structs embed a target struct
gograph public <pkg>            # list only the exported API surface of a package
gograph envs [term]             # list indexed environment reads
gograph --rev <ref> <query>     # answer any graph query from a commit/branch/tag (cached per commit in <user cache>/gograph/revs/, graph gzip-compressed)
gograph concurrency [term] [--no-tests]  # goroutines (incl. WaitGroup.Go), channel sends, mutexes, waitgroups, sync.Once
gograph concurrency --locks <function>  # each Lock/RLock/TryLock or lock helper in a function, its release, calls under it
gograph tests [symbol]          # direct attributed test calls; accepts Receiver.Method or stable ID
gograph tests <symbol> --transitive [--exact-only] [--package name] # every reaching test with path/depth
gograph coverage <TestFunc> [--exact-only] [--package name] # transitive product symbols one test statically reaches
gograph identity <symbol-or-stable-id> [--package name] # print or re-resolve canonical symbol identity
gograph path <from> <to>        # best deterministically ranked call chain between two symbols
gograph stale                   # check selected files and build context vs graph.json
gograph stats                   # compact index health summary: schema/build/production precision/test-resolution status and graph counts
gograph godobj                  # find god-object struct candidates (default thresholds)
gograph godobj --methods 10 --fields 12 --calls 30 --top 5  # custom thresholds
gograph complexity              # cyclomatic complexity for all functions, highest first
gograph complexity "Run"        # complexity for a specific function by name
gograph coupling                # package fan-in, fan-out, and instability table
gograph coupling "internal/auth" # filter to a specific package
gograph coupling --internal-only # exclude standard-library and third-party packages
# --- COMPOSED AGENT WORKFLOWS ---
gograph context "ValidateToken" --exact # node + source + callers + callees + tests + role in ONE call
gograph context --uncommitted    # context for ALL uncommitted symbols bundled — replaces 5-8 sequential calls after plan --uncommitted
gograph explain "ValidateToken"  # LLM-ready narrative: role, complexity, SQL, env, routes, interfaces (use to understand purpose)
gograph hotspot                  # top 10 most-called functions (focus study here first)
gograph hotspot --top 20         # expand the hotspot window
gograph source <sym> --head 40   # first 40 lines of a long body (names the rest)
gograph deps "internal/auth"     # direct import dependencies of a package
gograph deps "internal/auth" --transitive  # full transitive import closure
gograph dependents "internal/auth"  # all packages that import this package (inverse of deps — run before any package refactor)
gograph plan <symbol>            # generate an operational change plan for a symbol
gograph plan <symbol> --with-context  # plan + full context for every inspect_first symbol in ONE call
gograph plan --uncommitted       # generate a change plan for all uncommitted changes
gograph risk <symbol>            # evaluate change risk profile (blast radius, complexity, tests, SQL/env)
gograph risk --uncommitted       # evaluate risk profile for all uncommitted changes
gograph changes                  # declaration-level new/modified/deleted/excluded/unknown;
                                 # check evaluation and diagnostics; incomplete exits 2
gograph changes --git <ref>      # declaration comparison against a confined Git baseline
gograph errorflow "parse failed" --no-tests  # trace error path to entry points, excluding test references
gograph trace "parse failed"     # alias for errorflow (kept for compatibility)
gograph flow --no-tests          # potential HTTP/JSON/env paths to SQL, process, filesystem, or outbound HTTP sinks
gograph diagram                  # Mermaid architecture diagram of package dependency graph [--group-by package|module|service|file] [--max-depth N] [--include-stdlib]
gograph check                    # run static policy checks (.gograph/checks.json): boundaries, api_drift, max_arity, max_complexity, test_coverage
gograph check --uncommitted      # include uncommitted code in check scope
gograph check --since main       # include api_drift against a Git ref
# or: gograph check --since path/to/baseline.json
gograph mutate "User.Status"     # find mutations of a specific struct field; Type.Field filters same-named fields on other types. Ordinary local assignments are excluded. IncDec/augmented and indirect atomic/sync/wrapper/channel mutations require --precise. Indirect results identify the mutating method.
gograph arity --min 5            # find functions with many arguments (long parameter list smell)
gograph skeleton                 # output the whole repository's API signatures (bodies stripped)
gograph constructors <struct>    # find factory functions returning a named struct
gograph literals <struct> [--no-tests] # all Foo{...} composite literal sites — run before adding/removing a required field
gograph strings <term...>        # Go string literals (raw route strings, URLs, messages) with enclosing function
gograph usages <type>            # indexed signature/field/interface-method/composite-literal/type-assertion uses (a function selector points at callers)
gograph returnusage <function>   # how each caller uses the return value (discarded/assigned/partially_ignored/returned/passed) — run before changing a return signature
gograph schema <table>           # find structs mapped to a database table or schema via tags
gograph globals <pkg|dir>        # find pkg-level vars, consts, and functions mutating them
gograph implementers <interface> --test-only  # find structs implementing an interface in test or mock files
gograph mocks <interface>        # alias for implementers --test-only (kept for compatibility)
gograph fixtures <pkg|dir>       # find test helper structs and functions in test files (package name, directory or import path)
gograph endpoint <route>         # full vertical slice for one HTTP endpoint: handler, call chain, SQL, env reads [--depth N] [--json]
gograph capabilities             # print token-optimized AI agent cheat sheet
gograph wiki [--output dir]      # generate llm-wiki/ — curated, machine-first markdown pages (overview, architecture,
                                 # hotspots, routes, env, errors, concurrency, per-package docs, api-surface).
                                 # Run once per session for generated codebase orientation.
                                 # Default output: ./llm-wiki/  (add llm-wiki/ to .gitignore)
                                 # Obsolete generated package pages are pruned; custom pages are preserved.
gograph summary                  # single-call briefing: top 3 hotspots + worst instability + highest complexity +
                                 # orphan count + god-object count. Replaces 5 separate tool calls. [--json]
gograph untested                 # called production symbols without an exact transitive test path. Open interface
                                 # candidates remain test_resolution=possible. Flags: [--pkg <name>] [--top N]
                                 # [--exclude <repository-relative-glob>]... [--wide] [--json]
gograph doctor                   # diagnose installations plus current graph freshness/capabilities [--json]
gograph doc <pkg[.Symbol]>       # go doc wrapper: signature + doc comment for any stdlib or third-party symbol.
                                 # No graph required. Rejects filesystem-shaped queries and refuses unsafe
                                 # descendant links, Go tool metadata, and unconfined workspace members before go doc;
                                 # dependencies are open-world.
                                 # Use when following call chains outside the project.
                                 # Examples: gograph doc fmt.Errorf   gograph doc io.Reader
                                 #           gograph doc net/http.HandleFunc  [--json]
gograph mcp [path] [--persist-refresh] [--tags=integration[,tag...]] [--exclude-dirs=dir1,dir2] [--memory-mode=low] [--max-memory=1GiB]
                                 # stdio MCP server; optional successful-refresh publication
                                 # memory options match CLI build/refresh semantics; use the
                                 # same GOWORK/GOFLAGS/tags as the persisted graph
gograph httpcalls [term]         # net/http calls + possible request construction; bounded pages, method/URL/base/function filter
gograph add-claude-plugin        # install MCP server + CLAUDE.md rules + register `gograph hook --agent claude` (Claude Desktop & Claude Code)
gograph hook-guard [rules]       # PreToolUse hook for Claude Code, Codex, Antigravity — blocks indexed-repository Go symbol greps; opt-in rules enforce gograph-first
gograph hook --agent A [rules]   # PreToolUse hook for claude, codex, opencode, agy — steers Go navigation (symbol searches, .go region reads, unexplained Go text searches) to gograph; editing rules opt-in
gograph hook --agent <A>         # PreToolUse hook steering Go navigation for claude, codex, opencode, agy; opt-in --deny-go-writes, --require-session; --record DIR, --selftest DIR
# --- CI ENFORCEMENT ---
gograph gate                     # read regular non-linked project-root .gograph.yml and fail CI on threshold violations
# --- SNAPSHOTS ---
gograph snapshot save <name>     # capture current architectural metrics under a label
gograph snapshot diff <name>     # compare current graph against a saved snapshot (shows improved / WORSE per metric)
gograph snapshot list            # list all saved snapshots
gograph snapshot drop <name>     # delete a named snapshot
```

## Claude Code / Claude Desktop Integration

For unrelated packages that break precise loading, build with
`--exclude-dirs=legacy,examples/broken` and pass the same option at MCP startup.
The shared selection excludes literal root-relative subtrees from AST and
precise targets; it does not hide imported dependency errors or bypass safety
checks. Capabilities reports `analysis_build_context.exclude_dirs`, and refreshes
retain it. See [directory exclusions](build-selection.md), including the distinction
between a selected graph and full-repository machine validation.

Running `gograph add-claude-plugin` performs three installation steps in one command:

| Step | What it does | Where |
|---|---|---|
| **MCP server** | Registers gograph so Claude has native tool access | `~/Library/Application Support/Claude/claude_desktop_config.json` (macOS) |
| **CLAUDE.md rules** | Injects steering instructions Claude reads at session start | `~/.claude/CLAUDE.md` |
| **PreToolUse hook** | `gograph hook --agent claude` for `Bash`: steers Go navigation (symbol searches, `.go` region reads, unexplained Go text searches) to gograph in indexed repositories (replaces the former `~/.claude/hooks/gograph-guard.sh` entry) | `~/.claude/settings.json` |

### How the hook works

`add-claude-plugin` registers `gograph hook --agent claude` for Claude Code's
`Bash` tool. It checks navigation only: besides the symbol-search redirect
described here, region reads of `.go` files and Go text searches without a
`# gograph-cannot: <reason>` comment are denied inside indexed repositories.
Editing is not checked unless the opt-in `--deny-go-writes` or
`--require-session` flags are added (see `gograph hook --help`).

For a `grep`/`rg` command (the same check `gograph hook-guard` makes) it:

1. Reads the tool call JSON from stdin.
2. Checks if the command is `grep` or `rg`.
3. Resolves parsed search paths against the payload's `cwd` (falling back to the hook process working directory when `cwd` is absent) and checks each path for a real `.gograph` ancestor.
4. If at least one effective target belongs to an indexed repository, the search can cover Go files, and every non-exempt pattern branch is either one Go identifier or an identifier-only alternation (3+ ASCII identifier characters per branch) → **blocks** with exit code `2` and tells Claude which `gograph` tool to use instead.
5. Otherwise → **allows** with exit code `0`.

**Allowed through (not blocked):**
- Searches whose effective targets have no `.gograph` ancestor, including non-Go repositories in multi-root workspaces
- Searches targeting only non-Go files (`*.yaml`, `*.md`, `*.sql`, etc.)
- Comment/doc-only searches (TODO, FIXME, HACK, etc.)
- Searches targeting only `docs/`, `.github/`, `testdata/`, or `migrations/`
- Patterns containing non-identifier regex or literal text. In particular,
  literal-pipe patterns in fixed-string mode and escaped pipes in `grep -E`/`rg`
  remain text searches.

### Optional rules and other agents

By default the hook only redirects Go symbol searches. Each of these rules is
opt-in, applies only inside indexed repositories, and is added as a flag to
the hook command:

| Flag | Denies |
|---|---|
| `--deny-go-writes` | text tools used as a `.go` editor: `sed -i`, `perl -i`, `awk -i inplace`, and an output redirect or `tee` into a `.go` file fed by a text tool (`echo`, `printf`, `cat`, a heredoc, `sed`, `awk`, `perl`, `tr`, `cut`, `sort`, `head`, `tail`, ...) or a bare redirect. `mv`, `cp`, `install`, `ln`, `dd`, `truncate` and program output (`go run ./gen > x.go`, `git show HEAD:x.go > x.go`) are allowed; a `# gograph-cannot: <reason>` comment allows the call |
| `--deny-region-reads` | `cat`, `head`, `tail`, `less`, `more`, `nl`, `sed`, `awk`, `perl -n` of working-tree `.go` files, unless piped into `wc` or a checksum or the command carries a `# gograph-cannot: <reason>` comment; `git show rev:x.go` and `git diff` stay allowed. Not applied to Codex, which has no separate file-read tool |
| `--require-reason` | `grep`/`rg`/`ag`/`git grep` text searches over Go source without a `# gograph-cannot: <reason>` comment (counts and `-l` listings pass). Lowercase snake_case patterns (an SQL table, a JSON key) are literals that need a reason, not symbol questions; a declaration head (`func X`, `type X`) or a call site (`X(`) is a symbol question even with a reason. A search with no path that reads a pipe from a command not printing Go source (`go test ./... \| rg X`, `git status \| grep X`, `git log/blame x.go \| grep X`) is allowed |
| `--require-session` | edits of `.go` files while no gograph session is open (`gograph session create`) |
| `--strict` | all four |

`--ask` turns every denial into an approval prompt where the agent supports
one (Claude Code, Antigravity). Codex cannot ask (it treats `ask` as
continue), so there it still denies. With `--ask` the reason is shown to the
user, not the model.

It follows `cd` and `git -C`; a `cd` into `$VAR`, `cd -`, `popd`, or a `cd`
in a pipe, subshell or background job makes the directory unknown, and an
unknown directory keeps the blocking judgement. Heredoc bodies are data,
except a shell's own heredoc program. Commands hidden behind shell syntax are
judged too: bodies of `for`/`if`/`while`, a `for` variable's words, `sh -c` /
`bash -c` scripts, `eval`, `xargs <cmd>` and `find ... -exec <cmd> {} +` fed
by a Go file listing, and the shell commands a `python`/`perl`/`ruby`
program runs (`subprocess`, `os.system`, `system`, backticks). A line with an
unbalanced quote is split without regard to quotes, so it cannot hide a
command.

The same binary serves three agents; it detects the payload format:

| Agent | Register in | Deny signal |
|---|---|---|
| Claude Code | `~/.claude/settings.json`, `PreToolUse` matchers `Bash` and `Edit\|Write\|MultiEdit` | exit 2, reason on stderr |
| Codex | `~/.codex/config.toml` (`[[hooks.PreToolUse]]`, matchers `^Bash$` and `^apply_patch$`) | exit 2, reason on stderr |
| Antigravity | `~/.gemini/config/hooks.json`, `PreToolUse` matcher `run_command\|write_to_file\|replace_file_content\|multi_replace_file_content` | `{"decision":"deny","reason":...}` on stdout |

**Blocked and redirected:**
```bash
grep -r "ValidateToken" .        # → gograph_query "ValidateToken"
rg "UserService" -g '*.go' .     # → gograph_context "UserService"
grep -rn "runCheck" .            # → gograph_callers "runCheck"
grep -rn 'LoadUser\|SaveUser' .   # basic grep alternation → LoadUser first
rg 'LoadUser|SaveUser' -g '*.go'  # ripgrep alternation → LoadUser first
```

Index detection follows the actual parsed targets rather than only `cwd`. A
command launched from an unindexed repository is still steered when it searches
an indexed sibling, while a command launched from an indexed repository is
allowed when all of its search targets are unindexed.

Alternation follows the selected search dialect: basic `grep` uses `\|`, while
`grep -E` and `rg` use bare `|`. The hook parses direct `grep`/`rg` arguments,
option values, quotes, and the first shell pipeline stage; malformed or dynamic
shell syntax fails open.

The hook is steering, not a correctness boundary. If graph precision is
`ast`/`precise_fallback`, a result is ambiguous, or a known call is missing,
verify with `gopls` or a targeted source/text search and disclose that fallback.
Literal, comment, generated/non-indexed, and non-Go searches belong in text
search from the start.

### One hook for every agent: `gograph hook --agent`

`gograph hook --agent claude|codex|opencode|agy` steers Go navigation to
gograph, the same way for every agent: inside indexed repositories it denies
Go symbol searches, region reads of `.go` files and Go text searches without a
`# gograph-cannot: <reason>` comment (`hook-guard --deny-region-reads
--require-reason` with the symbol redirect). Editing is not checked unless
asked: `--deny-go-writes` adds the text-tool edit rule and `--require-session`
the session rule for `.go` edits, writes and patches. Each agent's input is
read into one common event (tool kind, command, paths, working directory,
session), one shared rule set decides, and the answer is written in the
agent's own format:

| Agent | Tools checked | With `--require-session` also | Deny signal |
|---|---|---|---|
| `claude` (default) | `Bash` | `Edit`, `Write`, `MultiEdit`, `NotebookEdit` | exit 0, `hookSpecificOutput.permissionDecision` = `deny` |
| `codex` | shell (`Bash`, `shell`, `local_shell`, `exec_command`) | `apply_patch` (every `*** Add/Update/Delete File:` and `*** Move to:` path) | exit 2, reason on stderr |
| `opencode` | `bash`, called from a plugin | `edit`, `write`, `multiedit`, `apply_patch` | `{"decision":"deny","reason":...}`; the plugin throws |
| `agy` | `run_command` | `write_to_file`, `replace_file_content`, `multi_replace_file_content` | `{"decision":"deny","reason":...}` |

A shell call whose input cannot be read is denied, and under an editing rule
so is an unreadable write call or a malformed patch; an unknown read-only tool
is allowed. `gograph hook --help` prints the exact registration for each
agent, including a minimal opencode plugin.

Agent formats are confirmed from recordings: `gograph hook --agent X --record DIR`
writes each raw input to `DIR/<agent>-<time>.json` (strings cut to 4 KiB) and
allows the call. Until an agent has recorded fixtures, its denials say
`no fixture-backed format for <agent>`. `gograph hook --selftest DIR` replays
recorded inputs against `DIR/verdicts.tsv`.

## Concrete agent workflows

### Recommended agent workflow:
- Session start: read `llm-wiki/index.md` → `llm-wiki/project.md` → `llm-wiki/agent-rules.md` → `llm-wiki/agent-contract.md` (if these maintained pages exist). Treat `agent-rules.md` as protected policy and use the repository's governed draft workflow for proposed changes.
- If generated pages are missing: `gograph build . --precise && gograph wiki`
- Graph freshness: `gograph stats` + `gograph stale`
- Start from an unfamiliar term: `gograph explore <term...> --compact` for low-token identity/counts, standard `explore` for source/direct evidence, or `--deep` for bounded depth-3 exact evidence, package context, and explanation
- Understand a known symbol: `gograph context <symbol>` (raw data) or `gograph explain <symbol>` (narrative — use when you need to understand purpose and architecture)
- Before editing: `gograph plan <symbol>` (callers, tests, SQL/env/route risk)
- Before a package refactor: `gograph dependents <pkg>` (indexed import consumers)
- After editing: `gograph build . --precise`, then `gograph review --uncommitted`, followed by the repository's required tests and checks
- Before done: `gograph check --uncommitted`
- If API-facing changes exist: `gograph check --since main` (or `master`)
*(Note: A Git baseline must exist locally. A baseline path ending in `.json`
loads a saved graph instead. Saved graphs must be regular files inside the
selected project, with no linked path component and the exact current
source-policy marker. Their serialized `root` is ignored in favor of the
selected project root.)*

### Config Example for gograph/checks.json:
```json
{
  "checks": {
    "boundaries": "error",
    "api_drift": "warn",
    "require_tests_for_changed_routes": "error",
    "require_tests_for_changed_exported_symbols": "warn",
    "test_coverage": "warn",
    "no_orphans": "error",
    "new_globals": "warn",
    "unbounded_make": "warn",
    "max_arity": {
      "level": "warn",
      "value": 6
    },
    "max_complexity": {
      "level": "warn",
      "value": 20
    }
  },
  "boundaries_config": ".gograph/boundaries.json",
  "baseline": "master"
}
```
*(Note: The `"baseline"` property accepts a local Git branch/tag/commit such as
`"main"` or `"v1.0"`, or a saved graph path ending in `.json`, for checks that
compare against earlier state. Saved graphs have the same in-project,
regular-file, no-linked-component, current-source-policy requirements as
`--since`; their serialized root is not trusted. `unbounded_make` reports
`make(T, n)` in production code whose size or capacity is not a literal, a
package constant, `len()`/`cap()` or arithmetic of those, such as `n` from a
request; rebuild the index once so make calls are recorded.)*

### 1. Onboarding to an unfamiliar repo
Instead of `ls -R` + reading 10 random files, the agent reads `.gograph/GRAPH_REPORT.md` and immediately knows: packages, entry points, hottest files, hottest symbols, what imports what.

### 2. "Where is X implemented?"
`gograph query X` returns file:line locations for matching symbols, packages, files, imports, and call sites — typically one tool call vs. several `grep` rounds.

### 3. Impact analysis before a refactor
`gograph callers SomeFunc` lists indexed call sites with source locations and
the recorded call expression. Combined with `callees`, it provides a static
blast-radius starting point before editing. Use `--no-tests` (`gograph callers
SomeFunc --no-tests`) to filter indexed test callers. Dynamic calls, external
implementations, and incomplete/fallback analysis still require verification.

### 4. Configuration / secrets surface
`gograph envs` lists recognized `os.Getenv`, `os.LookupEnv`, and supported
configuration-read sites with file, line, and enclosing function. Filter by
name: `gograph envs DATABASE`.

### 5. Interface satisfaction discovery
`gograph interfaces Worker` uses duck-typing to show which interfaces `Worker` satisfies without running the compiler. Essential when mocking a service layer for tests.

### 6. Concurrency audit
`gograph concurrency` shows recognized goroutine, channel, and typed `sync`
operations in indexed files (`WaitGroup.Go` counts as a goroutine, `TryLock` as a
lock). Filter: `gograph concurrency goroutine --no-tests` or
`gograph concurrency mutex`. To see what runs while a mutex is held, run
`gograph concurrency --locks Manager.startPass`: each `Lock`/`RLock`/`TryLock` or lock helper call (`lockContext(ctx, &m.mu)`, `m.lock()`), where it
is released (unlock lines, deferred until return, or not released) and the
calls in between. Spans are lexical; a call after an unlock in the same block
(an early-return branch) is not listed.

### 7. Test coverage lookup
`gograph tests ValidateToken` shows direct statically mapped test calls.
`gograph tests ValidateToken --transitive` answers the broader reverse question
in one pass: every test with a stable-ID path to the product symbol, including
router/callback intermediates and exact/possible propagation. Neither form is a
runtime-execution claim.

For the inverse question, `gograph coverage TestValidateToken` returns the
transitive product-symbol set attributed to that one test, with stable IDs and
`exact`/`possible` propagation. Use `--exact-only` for claims that must exclude
uncertain dispatch. `gograph identity <symbol>` prints or re-resolves a stable
ID for cross-document references. The optional package qualifier disambiguates
an in-package test from an external `foo_test` package when their graph IDs
collide. These remain static graph claims, not proof that a test or branch
executed.

To run only what a change needs, `gograph tests --uncommitted --format go-test
--max-depth 3` prints the commands; stderr notes when part of the selection is
possible only (interface dispatch, or a signature naming a type) and what
`--exact-only` keeps. A `partial` selection, or a note that places could not be
followed, means that tests may be missing: run the package's tests as well. `gograph tests --uncommitted --skip-passed --run` also
skips tests that already passed on identical inputs in any worktree; on a
`--precise` graph only the tests that may reach a process start, unnamed
environment read or service connection are refused (`gograph help
test-memory`).

### 8. Ranked call-chain pathfinding

`gograph path CreateUser sql` selects the best indexed path between two symbols.
When alternatives exist, both CLI and MCP use the same deterministic order:
exact before possible, then shorter paths, production before tests, typed
resolution before heuristics, and finally a canonical relationship key. Example
output:
```
Call path: CreateUser → sql
  1. [path] CreateUser — calls UserService.Create (handlers/user.go:42)
  2. [path] UserService.Create — calls db.ExecContext (service/user.go:88)
  3. [path] db.ExecContext (service/user.go:88)
```
This lets an agent inspect whether the indexed graph contains a candidate path
from an HTTP handler to a SQL call without first reading every intermediate
file. It does not prove that the path executes at runtime.

### 9. Graph freshness check

CLI and MCP stream the graph from `.gograph/graph.json`. The next rewrite compacts older JSON automatically. An unchanged build can check file digests in `.gograph/graph.meta.json` without reading the full graph, and common queries use the positions it records to decode only the parts of `graph.json` they need. Run `gograph build .` once to add those positions to an index built by an older version; it does not rebuild an unchanged graph. The shared precise cache accepts both new gzip entries and older JSON entries.

`gograph stale` compares the selected-file inventory, effective Go build context, and SHA-256 source-content digests with the persisted graph. Use `gograph stale --tags=integration` for a graph built with that explicit selection; without the option it resolves inherited `GOFLAGS`. It detects byte edits even when mtimes are preserved, plus added, deleted, newly inactive, and newly active source files. The newest mtime remains diagnostic only. It displays the graph age, changed files, whether the build context changed, and the orthogonal `gograph.graph-state.v1` values: persisted source, current/stale freshness, complete/partial parsing, and AST/precise/fallback analysis. The same state appears as top-level `graph_state` in every successful repository graph-backed CLI JSON envelope. It uses the trusted directory from which `graph.json` was loaded—not its serialized `root` metadata—so results are identical from repository subdirectories. Agents should run this before any structural analysis.

On rebuild, gograph reparses every selected file in a changed package and
reuses parser-owned records for unchanged packages. `gograph stats` exposes
the resulting `reused_files` and `rebuilt_packages` counts. Precise mode keeps
this AST reuse but recomputes repository-wide type/CHA/SSA enrichment for
cross-package correctness.

The command uses the same tri-state exit contract in text and JSON modes: `0`
means the graph is current, `2` means it is stale, and `1` means an operational
or JSON serialization error. Exit `2` is an expected freshness result, not a failed check.
Scripts—especially those using `set -e`—must branch explicitly:

```sh
set -e
if gograph stale; then
  echo "Graph is current."
else
  status=$?
  case "$status" in
    2) gograph build . ;;
    *) exit "$status" ;;
  esac
fi
```

Avoid `gograph stale || gograph build .`: that also rebuilds after exit `1` and
can mask a real freshness-check failure.

The project is the nearest directory with `go.mod` or `.git`. A text query from
a subdirectory names that project on stderr; `--root <dir>` selects exactly one
project instead, without searching parents (use it in scratch directories). If
a command is slow or times out, repeat it with `--timings`: each phase is
printed as it starts. Raise the 1 GiB index limit with `--max-artifact-size`
or `GOGRAPH_MAX_ARTIFACT_BYTES`.

If memory is short, or several agents work at once, set
`GOGRAPH_OPTIMIZE=memory`: every command and MCP server then uses less memory
and more processor time, with the same answers. A build that says it is waiting
for another large analysis is not stuck: two run at a time on one machine
(`GOGRAPH_MAX_BUILDS`). See `gograph help memory`.

To choose tests for several symbols, pass them together, `gograph tests A B C
--format go-test` (MCP `select=true`, `symbols`), so the graph is loaded once.

Graph queries do this themselves: a CLI query that finds the graph stale
rebuilds it (changed packages only, with the recorded precision, tags and
excluded directories) and prints `gograph: rebuilt the stale graph ...` on
stderr, or adds it to `warning` under `--json`. `--no-refresh` or
`GOGRAPH_NO_REFRESH=1` keeps the old behavior (answer from the stale graph
with a warning). A different build context or another caller's active session
also leaves the graph as it is, with the warning; for a graph built for another
`GOOS`, `GOARCH`, tag set or Go version the warning says so, and `gograph
source` still prints a file that context leaves out, from disk. An unchanged
`gograph build .` writes nothing and decides from `.gograph/graph.meta.json`
without decoding the graph.

### 10. Reading Internal Implementations (Mock Stubs, Algorithms)
When you need to read an indexed method body (for example, to check whether a
mock repository has a `panic("not implemented")` stub), or inspect an indexed
interface declaration, start with `gograph source` rather than locating it with
a broad text search.

Simply run:
`gograph source NotificationSender`
It extracts the matching declaration's source block. If names are ambiguous,
use receiver notation or a fully-qualified ID; if the declaration is absent or
analysis fell back, verify with `gopls` or a targeted source search.

### 11. Reachability-based dead code
`gograph orphans` performs a BFS from runtime roots (`main`, `init`), test/benchmark/fuzz roots, HTTP handlers, and exported symbols that can serve as external roots (excluding exports confined under `internal/`). A function called only by other dead code is also reported.

### 11. God-object detection
`gograph godobj` scans the graph for struct types that exceed configurable thresholds across three dimensions: method count, field count, and total outgoing calls from their methods. Methods and calls are counted per declared type (package and name, pointer and value receivers together), so same-named types in different packages stay separate. It produces a ranked, severity-labeled list so an agent can quickly identify candidates for refactoring.

Thresholds are all overridable:
```
gograph godobj --methods 10 --fields 12 --calls 30 --top 5
```
Example output:
```
God Object Candidates (methods>5, fields>8, calls>15):

[HIGH    ] AuthService — 18 methods, 6 fields, 42 outgoing calls  (internal/auth/service.go:12)
[MEDIUM  ] Server — 11 methods, 14 fields, 28 outgoing calls  (internal/server/server.go:8)
[LOW     ] Config — 7 methods, 22 fields, 9 outgoing calls  (internal/config/config.go:3)
```
Results are best-effort — data structs with many fields but no methods are expected in well-structured Go code and can be tuned out by raising `--fields`.

### 12. Cyclomatic complexity
`gograph complexity` estimates the cyclomatic complexity of every function in the graph, sorted highest-first. Each branch-inducing construct (`if`, `for`, `range`, `switch case`, `select case`, `&&`, `||`) increments the score by 1, starting at 1.

Labels follow McCabe thresholds:
| Score | Label |
|-------|-------|
| 1–5   | LOW |
| 6–10  | MEDIUM |
| 11–20 | HIGH |
| > 20  | VERY HIGH |

Filter to a specific function: `gograph complexity "ValidateToken"`

Example output:
```
Cyclomatic Complexity (sorted highest first):

[VERY HIGH] score=23   Run  (internal/cli/cli.go:36)
[MEDIUM   ] score=10   runGodObj  (internal/cli/cli.go:783)
[LOW      ] score=3    loadGraph  (internal/cli/cli.go:220)
```
An agent can use this to identify risky functions before a refactor and prioritize test coverage.

### 13. Package coupling
`gograph coupling` computes three metrics for every package:
- **Fan-out** — how many distinct packages this package imports (measures dependency breadth)
- **Fan-in** — how many distinct packages import this package (blast radius of changes)
- **Instability** — `FanOut / (FanIn + FanOut)`, range [0.0–1.0]
  - `0.0` = maximally stable (nothing it depends on changes)
  - `1.0` = maximally unstable (depends on many things, nothing depends on it)

Filter to a specific package: `gograph coupling "internal/auth"`

Example output:
```
Package Coupling (sorted by instability, highest first):

Package                                                  FanOut   FanIn  Instability
----------------------------------------------------------------------------------
cli                                                          14       0  1.00
search                                                        9       0  1.00
graph                                                         3       8  0.27
```

### Bounded first-call exploration

`gograph explore <term...> [--compact|--deep] [--limit N] [--exact]` combines broad lexical
discovery with a selected symbol's source, nodes, direct callers, direct
callees, attributed tests, and exact identity-resolved transitive upstream
impact. Possible dispatch edges are excluded from that bounded impact section. It reports
`selection_basis`, `ambiguous`, complete section totals, and
`truncated_sections` so a ranked match is never presented as an undisclosed
exact choice. Question-like input is tokenized lexically; no model interprets
the question.

Response modes are mutually exclusive:

- Standard (no mode flag) preserves the original response and defaults to 10
  rows per section.
- `--compact` defaults to 5 rows. It keeps ranked matches, the selected
  node/role, complete pre-omission totals, and `omitted_sections`, but omits
  source, caller, callee, test, and impact bodies.
- `--deep` defaults to 25 rows. It retains the standard response and adds a
  `deep` object containing bounded depth-3 exact identity callers/callees,
  selected package context, an explanation, full totals, and truncation
  metadata. Possible dispatch is excluded and synthetic forwarders are crossed
  transparently; caller/callee rows include stable identity, call-site
  provenance, and declaration location when indexed. Deep expansion is omitted
  for an ambiguous selection; retry with a fully-qualified symbol identity.

An explicit `--limit` overrides the selected mode's default and is clamped to
1-100. Use `query`, `context`, or `impact` when a complete focused section is
required. CLI `--json` wraps the same `gograph.explore.v1` native value returned
by MCP `gograph_explore`, whose typed `compact` and `deep` booleans have the same
mutual-exclusion and limit behavior. Use focused `impact` when broader
short-name fallback traversal is required.

### 15. Symbol context bundle (primary token saver)
`gograph context <symbol>` is a composed command that bundles the following
indexed evidence into one response:
- **Node** — kind, file, line, signature, doc string
- **Source** — the raw function body extracted from the source file
- **Callers** — functions with retained call edges to this symbol
- **Callees** — retained call edges from this symbol
- **Tests** — test functions that exercise this symbol

Without this command, an agent needs 4–5 separate tool calls to gather the same information.

Example:
```
gograph context "ValidateToken"
```
```
=== CONTEXT: ValidateToken ===

--- NODE ---
[function] ValidateToken — func ValidateToken(token string) (bool, error)  (internal/auth/validator.go:42)

--- SOURCE ---
// internal/auth/validator.go::ValidateToken (internal/auth/validator.go:42-67)
func ValidateToken(token string) (bool, error) { ... }

--- CALLERS (3) ---
[caller] HandleLogin — calls ValidateToken  (internal/api/handler.go:88)
...

--- CALLEES (5) ---
[callee] jwt.Parse — called by ValidateToken  (internal/auth/validator.go:45)
...

--- TESTS (2) ---
[test] TestValidateToken  (internal/auth/validator_test.go:12)
```

### 16. Change plan generation (Safe Edits)
While `context` is used to *understand* code, `gograph plan <symbol>` is used to *safely edit* code. It aggregates multiple primitives (`impact`, `tests`, `routes`, `sql`, `envs`) into a single actionable checklist. 

Use `gograph plan ValidateToken --with-context` or call `gograph_plan` with `{"symbol":"ValidateToken","with_context":true}` to include source, callers, callees and tests for each declaration in the reading list. A lookup can reuse lines from the same file. Later requests read source again, so you can repeat the plan after editing. Omit the flag for a shorter checklist.
```
gograph plan "ValidateToken"
```
```
Change plan for ValidateToken

1. Read first:
   - internal/auth/validator.go:42 ValidateToken
   - internal/auth/service.go:88 AuthService.Login
   - internal/api/login.go:53 HandleLogin

2. Update likely affected tests:
   - internal/auth/validator_test.go
   - internal/api/login_test.go

3. Risk:
   - Public API: yes
   - Called by HTTP route: POST /login
   - Reads env: JWT_SECRET
   - Touches SQL: no
```
Agents should **always** run `gograph plan` before editing a symbol to avoid breaking downstream callers or missing test updates. It can also be run for all uncommitted changes using `gograph plan --uncommitted`.

Uncommitted modes compare declarations against `HEAD`, including selected
untracked Go files. They refuse incomplete changes, ambiguous/missing graph
identities, and deletions that require historical caller evidence. Use
`gograph changes --git HEAD` to inspect deletions; rebuild to include added
symbols before asking for their current-graph context or impact. CLI and MCP
use the same guard. A refused selection is not a clean review.

### 17. Change review (Post-Edit Verification)
`gograph review <symbol>` (or `gograph review --uncommitted`) acts as the final gate *after* you have made code changes, but *before* you commit them.

It aggregates the current AST state of the modified files and generates a completion report, answering critical safety questions:
- What exactly changed?
- Which of the modified symbols lack mapped tests? (Highlights coverage gaps)
- Did complexity increase? (Flags functions that exceeded the McCabe threshold)
- Did the public API or HTTP route surface change?
- What are the downstream execution risks? (Did you accidentally introduce an `os.Getenv` or a SQL query into a tight loop?)

Example:
```
gograph review --uncommitted
```
```
Code Review for Uncommitted Changes

Analyzed 2 modified symbols.

1. What changed?
   - internal/auth/validator.go:42 ValidateToken (function)
   - internal/auth/service.go:88 AuthService.Login (method)

2. Which changed symbols lack mapped tests?
   - AuthService.Login

3. Complexity & Architectural Risk (Current State)
   - [HIGH COMPLEXITY] ValidateToken: score=12

4. Did public API or route surface change?
   - [PUBLIC API] ValidateToken
   - [PUBLIC API] Login
   - [HTTP ROUTE] POST /login -> Login

5. Downstream Execution Risks (What do these changes touch?)
   - Reads Environment Variables: JWT_SECRET
   - Touches SQL: false
   - Emits Custom Errors/Panics: true
   - Uses Concurrency Primitives: false
```
If you are an agent making autonomous edits, run `gograph build . --precise`
followed by `gograph review --uncommitted` as a final static review step. Then
run the repository's tests and required checks; gograph review alone cannot
prove that no regression was introduced.

### 18. Change Risk Evaluation (gograph risk)
`gograph risk <symbol>` (or `gograph risk --uncommitted`) evaluates the risk profile of a set of changes or a target symbol. It calculates a normalized 0–100 risk score and provides a verdict: `SAFE` (0–30), `REVIEW` (31–70), or `DANGER` (>70).

It combines multiple structural metrics into a single weighted score:
- **Blast Radius** (Max 30 points): $3 \times \text{transitive callers}$ (BFS).
- **Cyclomatic Complexity** (Max 25 points): $2 \times (\text{complexity} - 1)$ of the function.
- **Test Coverage** (Max 20 points): 0 if $\ge 2$ tests, 10 if $1$ test, 20 if $0$ tests.
- **Public API** (Max 10 points): 10 if exported, 0 if private.
- **SQL downstream** (Max 10 points): 10 if SQL is used downstream.
- **Environment variables downstream** (Max 5 points): 5 if env vars are read downstream.

Example:
```bash
gograph risk RunAudit
```
```
Risk Report for RunAudit
Verdict: SAFE (Score: 23/100)

Metrics:
  - Blast Radius: 2 callers (6/30)
  - Complexity: 6 (10/25)
  - Tests: 2 (0/20)
  - Exported API: Yes (10/10)
  - Touches SQL: No (0/10)
  - Touches Env: No (0/5)
```

### 19. Error Flow Tracing
`gograph errorflow <error-string|ErrSymbol>` is a powerful backend diagnostic command that maps the lifecycle of an error up to the HTTP layer.

`gograph trace` is an alias for `errorflow` kept for compatibility — always prefer `errorflow` directly. `errorflow` searches for:
1. **Definition sites**: Where the sentinel error is declared (`var ErrInvalidToken = errors.New(...)`).
2. **Return/wrap/reference sites**: Where the error string is created or wrapped (`fmt.Errorf("... %w", ErrInvalidToken)`), and, on a `--precise` index, every function that references a named error constant or variable (`return ErrInvalidToken`, `fail(E_CODE)`); those functions also start the upward paths.
3. **Upward Paths**: It traverses the AST call graph upwards until it hits an entrypoint (like an HTTP route or `main`).

**⚠️ Important Disclaimer:** `gograph errorflow` uses a pure **AST (Abstract Syntax Tree) call-graph heuristic**. It does **NOT** use SSA (Static Single Assignment) or data-flow/taint tracking. This means it is highly useful for navigating likely error paths, but it cannot mathematically prove that an error flows to a specific route if it is swallowed by complex middleware or interface indirection. The command assigns a `HIGH`, `MEDIUM`, or `LOW` confidence rating to each path based on its findings.

Example:
```bash
gograph errorflow ErrInvalidToken
```

### Security flow analysis

`gograph flow [term]` follows potential untrusted data across assignments, return values, and repository function calls. It recognizes typed HTTP request/framework contexts, decoded JSON/framework binding targets, and environment/config reads as sources. It reports paths into SQL query text, `os/exec` arguments, filesystem paths, and outbound HTTP targets.

```bash
gograph flow --no-tests
gograph flow --source decoded_json --sink sql_query --no-tests
gograph flow "CreateUser" --json
```

Test files are included by default; use `--no-tests` for a production-only review. Text output shows severity, confidence, and path steps. `--json` returns structured findings, and `--files-only` returns the deduplicated source and sink files.

Policy is read from `gograph/flow.json` (else `.gograph/flow.json`) at query time, so policy edits do not require `gograph build`:

```json
{
  "sanitizers": [
    { "function": "security.CleanPath", "for": ["filesystem"] },
    { "function": "security.ValidateURL", "for": ["outbound_http"] }
  ]
}
```

Use `--config <path>` for another JSON file inside the graph root. Omitting `for` applies a sanitizer to all sink kinds. `function` accepts the call spelling or a fully-qualified symbol ID; use the fully-qualified form when names collide. Sanitizers describe trusted return values; a function that returns only `bool` or `error` does not sanitize the unchanged input.

This is interprocedural, path-insensitive static analysis with call/return context for the 3 most recent call sites by default (context depth up to 16; deeper returns that lose their call site are kept at low confidence), bounded by a size-derived work budget that reports incomplete runs explicitly. Default graphs resolve direct local/imported functions; run `gograph build . --precise` for stronger method/interface targets. It does not model reflection, globals, arbitrary heap aliases, or every dynamic call. Unresolved external transformations lower confidence. Treat every result as a source-review lead, not proof of exploitability.

### 20. Hotspot ranking
`gograph hotspot [--top N]` ranks all functions by how many call sites depend on them (fan-in). The top hotspots are the most load-bearing code in the codebase — the functions an agent must understand before making any structural change. A dynamic call with several possible targets (`err.Error()`) counts only with `--possible`, so interface methods such as `Error` do not fill the ranking.

```
gograph hotspot --top 5
```
```
Hotspot Functions (top 5, sorted by incoming calls):

  1.  42     calls  loadGraph  (internal/cli/cli.go:220)
  2.  38     calls  sortResults  (internal/search/search.go:198)
  3.  28     calls  formatResults  (internal/mcp/server.go:322)
```
An agent onboarding to a new repo should always run `hotspot` before reading any files, to know where to focus.

### 21. HTTP Endpoint Vertical Slice
`gograph endpoint <route>` answers the question every developer asks when entering a new codebase or reviewing a PR: **"what actually happens when this endpoint is called?"**

It composes in one command:
1. **Route resolution** — finds the `HTTPRoute` whose method+path matches the query
2. **Handler symbol** — locates the handler function in the symbol graph
3. **Full callee chain** — BFS downstream through call edges (default depth: 5 hops)
4. **SQL emitted** — all SQL queries touched by any symbol in the chain
5. **Env reads** — all environment variables read within the chain

**Input formats accepted:**
```bash
gograph endpoint "POST /api/users"   # exact method + path
gograph endpoint "/users"            # path fragment (matches all methods)
gograph endpoint "CreateUser"        # handler symbol name directly (RECOMMENDED — see below)
```

**Example output:**
```
ROUTE    POST /api/users
HANDLER  CreateUser  (internal/api/users.go:42)

CALL CHAIN
  1  CreateUser          → ValidateUserInput, hashPassword, userRepo.Save
  2  ValidateUserInput   → validateEmail, validatePassword
  3  userRepo.Save       → db.ExecContext

SQL
  [internal/repo/user.go:87] INSERT INTO users (email, password_hash) VALUES ($1, $2)

ENV READS
  DATABASE_URL

LIMITATIONS
  ⚠  Call chain uses heuristic AST call-graph, not SSA data-flow.
  ⚠  Calls through interfaces or dynamic dispatch may not appear.
```

**Flags:**
- `--depth N` — BFS depth for call chain (default: 5)
- `--json` — machine-readable JSON output

---

#### Grouped Routes (Gin, Echo, Chi, Fiber)

gograph composes constant route prefixes across Gin, Echo, and Fiber
`.Group("...")` assignments and chains, plus nested Chi
`.Route("...", func(r Router) { ... })` closures. Chi's title-case verb methods
such as `Get` and `Delete` are normalized to HTTP verbs.

**Flat and grouped routing:**
```go
v1 := router.Group("/api/v1")
users := v1.Group("/users")
users.POST("/", CreateUser)             // recorded: POST /api/v1/users/
users.GET("/:id", GetUser)              // recorded: GET /api/v1/users/:id

router.Route("/admin", func(r Router) {
    r.Get("/audit", Audit)               // recorded: GET /admin/audit
})
```

The prefix expression itself must be a string literal. Dynamically computed
prefixes such as `router.Group(prefixFromConfig)` cannot be reconstructed
without executing application code; those routes retain their known literal
suffix. Query a constant final path when available, or use the handler symbol
for dynamic cases:

```bash
gograph routes [term] [--module MODULE] [--include-tests] [--limit N] [--cursor CURSOR]
gograph endpoint "POST /api/v1/users/"
gograph endpoint "CreateUser"
```

`routes` returns a deterministic `gograph.routes.v1` page: production routes
only by default, 100 rows by default, at most 200 rows, and never more than
64 KiB of compact JSON. `term` matches method/path, handler, or file;
`--module` accepts an exact module path/directory, a unique nested-module
directory basename, or the repository directory name for the root module.
Continue with the returned cursor and exactly the same graph snapshot and filters.
A refresh invalidates old cursors; restart without `--cursor`. CLI JSON mirrors
`total`, `returned`, `truncated`, and `next_cursor` on the outer envelope while
retaining the complete native `gograph.routes.v1` page under `results`.
CLI `--files-only` follows all pages locally and keeps the legacy complete,
deduplicated file census—not a complete route-row dump; text and JSON expose
one bounded page at a time.

For variadic Gin/Fiber registration, middleware precedes the terminal handler,
so gograph treats the final registration argument as the handler. Echo uses
`path, handler, middleware...`, and gograph retains that ordering. For example,
`group.POST("/x", RequireScopes(...), Handler(deps))` records `Handler` rather
than a scope constant or middleware function; the factory remains marked
dynamic when its returned closure cannot be resolved statically.

---

#### 📦 Inline (Anonymous) Handler Source

When a route is registered with an anonymous closure:

```go
router.POST("/users/bulk", func(c *gin.Context) {
    // logic here
})
```

gograph records this as `<inline handler at line N>` and **captures the full function source** at build time using `go/printer`. The source is stored in `graph.json` as `inline_body` on the route entry — no file I/O is needed at query time.

The `endpoint` command displays it directly:

```
ROUTE    POST /users/bulk
HANDLER  <inline handler at line 578>  (internal/api/router.go:578)

HANDLER SOURCE (inline closure)

  func(c *gin.Context) {
      ids := c.QueryArray("id")
      // ...
  }

LIMITATIONS
  ⚠  Handler is an inline closure — no symbol name in the graph. ...
  ⚠  Call chain uses heuristic AST call-graph, not SSA data-flow.
```

**Important:** `inline_body` is captured during `gograph build`. If you see `Source not available`, run `gograph build .` to rebuild the graph with this feature.

The call chain is **not traceable** for inline handlers because they have no symbol name in the graph. The source display is the substitute.


### 17. Dependency trees

`gograph deps <package>` shows the direct import dependencies of a package. Adding `--transitive` expands this to the full import closure via BFS.

```
gograph deps "internal/cli"
gograph deps "internal/cli" --transitive
```
Output:
```
Package: cli

Direct imports (14):
  encoding/json
  github.com/ozgurcd/gograph/internal/graph
  ...

Transitive imports (24):
  ...
```
This reports packages connected through the indexed import graph so the agent
can prioritize review without following each import manually.

### 18. Change detection
`gograph changes` compares declaration fingerprints against the persisted graph.
It reports `modified` only when that declaration changed, `new` for additions,
and `deleted` for removed declarations, including removals inside surviving files.
Formatting and comment-only edits do not mark declarations modified. Const-group
changes are conservative because implicit values and `iota` depend on the group.

Existing files no longer selected are `excluded`, not deleted. Unsafe inputs and
parse failures produce diagnostics; a legacy baseline without declaration digests
reports `unknown`. Check the aggregate `evaluation`: `complete`, `partial`, or
`cannot_evaluate`. Incomplete CLI evaluation exits 2.

`gograph changes --git <ref>` uses the same comparison after extracting a confined
declaration baseline from Git, without compiling application code. It supports
additions and deletions as well as modifications. Only changed files of the old
revision are parsed, so a syntax error in an unchanged one does not fail it. Reference validation and safe
baseline extraction apply. MCP `gograph_changes` exposes the same native
`gograph.changes.v1` result and evaluation field.
Both modes reuse the graph's recorded platform/compiler/CGO selection and
effective build/tool/release tags. Ambient `GOFLAGS` does not silently change
the measured universe. Missing legacy selection metadata is partial; rebuild
before beginning the next edit. Module ownership is rediscovered even if Go
bytes do not change, and `package_name` distinguishes external-test twins.
Repeated initializers are retained and initialization-order changes reported.
Detected source/selection races invalidate the result instead of mixing snapshots.

See [query contracts](query-contracts.md) for cursor, identity, and trust rules.

```
gograph changes
```
```
Changes since persisted graph — evaluation: complete

Changed files (2):
  internal/auth/validator.go
  internal/api/handler.go

Affected symbols: 2 modified, 1 new, 0 deleted, 0 excluded, 0 unknown

[NEW     ] example.com/app/internal/auth::RefreshToken  (internal/auth/validator.go:71)
[MODIFIED] example.com/app/internal/auth::ValidateToken  (internal/auth/validator.go:42)
[MODIFIED] example.com/app/internal/api::HandleLogin  (internal/api/handler.go:88)
```

### 20. Architecture Boundary Enforcement
You can configure `gograph` to actively enforce clean architecture by defining boundaries in the committable `gograph/boundaries.json` (legacy `.gograph/boundaries.json` is read when no committed file exists):
```json
{
  "layers": [
    {
      "name": "domain",
      "packages": ["internal/domain/**"],
      "may_import": []
    },
    {
      "name": "handler",
      "packages": ["internal/handler/**"],
      "may_import": ["internal/service/**", "internal/domain/**"]
    }
  ]
}
```
Run the enforcement check:
```bash
gograph stale                    # rebuild first when this exits 2
gograph boundaries
```
The CLI reads the persisted graph and defaults to
`gograph/boundaries.json`, else `.gograph/boundaries.json`; use `--config PATH` for another confined policy.
If a violation is found (e.g., `handler` imports `internal/repository`
directly), it exits with code 1 and prints the exact file that violated the
rule. MCP refreshes before applying the same evaluation.

### 21. API / Contract Drift
`gograph api --since <ref|graph.json>` compares the public-facing contract and
integration surface of the Go codebase against either a local Git reference or
a saved graph path ending in `.json`. A saved graph must be a regular file
inside the selected project, have no linked path component, and carry the exact
current source-policy marker. Its serialized root is replaced with the selected
project root before use.

It identifies structural changes that may break callers, clients, mocks, tests, or coding agents, focusing on:
1. Exported Go API drift (signature changes)
2. Interface drift
3. Struct / JSON contract drift
4. HTTP route surface drift

Example:
```bash
gograph api --since main
```
*Note: Contract drift is based on static AST and graph comparison. It identifies likely breaking surface changes, but it does not prove runtime compatibility.*
*Tip: Run `gograph build . --precise` before `gograph api --since main` for best results.*

### 22. Native Execution via MCP
Agents that support the Model Context Protocol (like Claude Desktop, Cursor, and Antigravity) can run `gograph` as a native MCP server:
```json
{
  "mcpServers": {
    "gograph": {
      "command": "gograph",
      "args": ["mcp", "/path/to/repo"]
    }
  }
}
```

MCPB-capable clients can obtain the same local stdio server from the preview
official Registry under `io.github.ozgurcd/gograph`. Registry installation
prompts for `/path/to/repo`; it is separate from Homebrew, `go install`, and
the Claude Code marketplace plugin. Six bundles cover macOS, Linux, and
Windows on amd64 and arm64, but current Registry metadata cannot select CPU
architecture portably. Choose the matching asset filename, or use the manual
configuration above. See [Official MCP Registry and MCPB
Distribution](mcp-registry.md).

`gograph` exposes its repository query, analysis, and workflow suite directly
as project MCP tools, with workspace status/query/path/impact on the separate
workspace server. The complete CLI-only lifecycle surface is `build`,
`validate`, `doctor`, `gate`, `snapshot`, plugin/hook installation,
project/workspace MCP startup, workspace build/member refresh, help, and
version. In particular, `doctor` inspects the invoking machine's executable and
`PATH`, not repository graph state.

MCP agents should call `gograph_capabilities` first when they need to discover available gograph tools and recommended workflows.

At startup, the MCP server loads a regular repository-confined persisted graph with the exact current source-policy marker, or creates an in-memory AST graph when the artifact is missing, unreadable, unsafe, or unsupported. Source-analysis tools compare source-content digests and the build/module fingerprint per call, adopt a newer persisted precise graph, and reparse changed packages in memory while reusing unchanged package AST records. Refresh-backed results attach per-request `_meta.gograph_graph_state`. Each answer is sent once, as compact JSON text without `structuredContent`: bounded row lists use native `gograph.results.v1`, and native explain/changes keep their own schemas. The shared state separates source (`persisted`/`in_memory`), freshness (`current`/`stale`), completeness (`complete`/`partial`), precision (`ast`/`precise`/`fallback`), refresh outcome, and persistence outcome; refresh and persistence diagnostics are independently bounded. Failed precise enrichment may serve an explicitly marked current in-memory fallback. An ordinary refresh failure may serve the last trusted stale graph. Neither degraded state is silently published, while a stale graph from a different effective `GOWORK`, `GOFLAGS`, or tag selection still fails closed. A precise or fallback session re-attempts repository-wide CHA/SSA after an edit. If the same sources already have a fresh successful precise artifact, a failed retry retains it rather than publishing a fallback. `gograph doctor --json` reports persisted-artifact diagnostics. `gograph_stale`, default `gograph_changes`, and `gograph_stats` inspect trusted persisted `graph.json` when available, or the startup auto-build fallback when no usable artifact exists.

To keep tool schemas small in the agent's context, start the server with
`gograph mcp --tools core`: it lists 17 core tools plus `gograph_call`, which
lists, describes and runs every other tool. This is a schema compression
profile, not an access boundary. For a smaller, fixed read-only analysis
allowlist, use `gograph mcp --tools read-only`. It excludes the forwarding,
wiki, boundary creation and session tools, rejects `session_id`, ignores `intention`, and
does not expire or append to session logs. It rejects `--persist-refresh`.
This profile is not an OS sandbox or a per-worktree authorization boundary;
toolchain/cache/network policy and scope selection are unchanged.
Refreshes are in-memory by default. Starting the server as
`gograph mcp [path] --persist-refresh` opts into writing or overwriting
`.gograph/graph.json` and the nine Markdown reports after each confirmed-fresh
refresh. The MCP path does not update `.gitignore`, so configure the ignore
entry separately. Publication retains one latest state, not a branch-aware
cache. If startup has to auto-build, it publishes that graph before serving and
fails startup if publication fails. A later tool-triggered publication failure
serves the fresh in-memory result with `persistence.outcome=failed`; the server
retries the write on a later refresh-capable call without rebuilding it. Writers coordinate
through `.gograph/.artifacts.lock`. Fixed plugin and MCPB configurations omit
the flag. Reports are replaced first and `graph.json` is replaced last as the
publication marker. Same-directory replacement is atomic on Unix-like systems
but is not guaranteed atomic by Go on non-Unix platforms; the complete
ten-file bundle is not a single atomic filesystem transaction. The lock file
remains as separate operational state.

For constrained hosts, add `--memory-mode=low --max-memory=1GiB` to the MCP
startup command. The policy applies to startup analysis and every later
refresh, and `gograph_capabilities` reports its requested/effective byte
targets. The limit is a soft Go runtime memory target rather than a hard process/RSS cap.

Default `gograph_changes` compares source with the persisted graph. With
persistence enabled, a successful refresh advances that baseline, so the edits
just published normally disappear from the default changes result. Use
`git_ref` when the comparison should remain anchored to a Git revision.

MCP annotations describe each tool's functional contract: analysis tools are
read-only by default. If an audit session is active, non-session MCP calls also
append local observational command telemetry; this does not include query
results or MCP arguments. MCP tools do not expose or enforce the CLI's
`--intention` field, so those observational records have an empty intention.
In addition,
`gograph_session_create` and `gograph_session_end` mutate telemetry state;
`gograph_boundaries_create` writes configuration; `gograph_session_cleanup`
is destructive; and `gograph_wiki` writes or overwrites documentation. `gograph_doc`
is open-world because the local Go toolchain follows the user's module environment. Audit output is rendered to request-local buffers,
so parallel MCP traffic never replaces process-global stdout.
When `--persist-refresh` is enabled, refresh-capable analysis tools are marked
non-read-only because a request may publish artifacts.

### Registered MCP Tools

The current suite registers 70 MCP endpoints: 66 query, analysis, and workflow tools plus four session lifecycle tools. The live `gograph_capabilities` payload is tested against the server registry. The optional `mermaid=true` parameter on `callers`, `callees`, `impact`, `endpoint`, `dependents`, `deps`, `path`, and `coupling` returns the same Markdown-fenced Mermaid presentation as CLI `--mermaid`; absent or false, each tool retains its normal response format.
- **`gograph_capabilities`**: Record the running MCP server `version` and discover available tools and workflows. Starts with `task_index`, rows mapping jobs (for example "choose which tests to run for a change") to the CLI command and MCP tool.
- **`gograph_stale`**: Check whether trusted persisted `.gograph/graph.json`, or the startup fallback when no usable artifact exists, is outdated relative to selected Go source content digests or the effective build context. The newest mtime fields are diagnostic only. Returns the compatibility JSON fields and attaches the exact inspected `gograph.graph-state.v1` in MCP metadata without refreshing first.
- **`gograph_session_create`**: Start a telemetry audit session using a strictly validated ID and regular, repository-confined state under `.gograph/sessions/`; linked storage is refused.
- **`gograph_session_end`**: End the active session using the same rooted regular-file boundary and remove its active pointer.
- **`gograph_session_audit`**: Review and grade agent compliance and tool success rates. IDs accept only letters, digits, and underscore; logs must be regular repository-confined files.
- **`gograph_session_cleanup`**: Delete stale inactive regular session logs without following linked directories or files; the active log is preserved.
- **`gograph_query`**: Accepts `term` or a `terms` array; multiple terms use the CLI's OR semantics. `package` (name, directory or import path) keeps one package's rows; without terms it lists that package's declarations. Declarations of files excluded by build constraints come back with `resolution_status: "inactive"` (found by name, no call graph).
- **`gograph_explore`**: Bounded first-call discovery matching CLI `explore`. Required `query` accepts a symbol, fully-qualified ID, lexical term, or short question-like phrase; optional `limit` is clamped to 1-100 and `exact` prevents fuzzy promotion into symbol context. Mutually exclusive typed booleans `compact` and `deep` select the same native modes as CLI: compact defaults to 5 and returns identity/role plus complete counts and omissions; standard defaults to 10; deep defaults to 25 and adds bounded depth-3 exact callers/callees, selected package context, and explanation. Returns the shared `gograph.explore.v1` value.
- **`gograph_focus`**
- **`gograph_callers`**: Supports `depth` (1-10), `no_tests`, exact matching, and optional Mermaid presentation, equivalent to the CLI traversal options. In a precise graph, `Interface.Method` resolves through every recorded implementer while returning a shared source call site once.
- **`gograph_callees`**: Supports `depth` (1-10), `no_tests`, and optional Mermaid presentation, equivalent to the CLI traversal options.
- **`gograph_implementers`**: Merges type-checked production implementers with
  AST-discovered test-file fakes; `test_only=true` returns only test/mock types.
- **`gograph_fields`**
- **`gograph_source`**: Repository-confined source for a named function, method, struct, interface, type, variable, or constant. It refuses absent or ambiguous symbols (with candidates), unsafe/unreadable source, invalid ranges, and source over 65536 bytes (with its size). Optional `lines` (START-END, file line numbers) returns only that region of the declaration, or, when `symbol` is an indexed `.go` path, that region of the file including its imports. A `file.go:START-END` symbol reads that region. Optional `head` (N) returns the first N lines and ends with a note naming the selector for the rest. Optional `package` (name, directory or import path) picks among same-named declarations; it is refused with `lines` or a file selector.
- **`gograph_orphans`**
- **`gograph_impact`**: Identity-safe blast radius with exact/possible path labels. Choose exactly one mode: `symbol`, `uncommitted=true`, or `since=<ref>`. Optional `exact_only=true` excludes any path depending on possible evidence. Default conservative results use the shared bounded-page contract. `mermaid=true` applies to all three modes and renders possible paths as dotted edges; do not combine Mermaid with limit/cursor.
- **`gograph_boundaries`**: Verifies package architecture constraints from a regular, non-linked file inside the selected project (default `gograph/boundaries.json`, else `.gograph/boundaries.json`; override with `config`). MCP refreshes source analysis before evaluation; CLI reads the persisted graph and should be preceded by `stale`/`build`. Returns structured output.
- **`gograph_boundaries_create`**: Creates a regular repository-rooted baseline boundary config, rejecting linked ancestors/finals and overwrite; equivalent to CLI `boundaries --create`.
- **`gograph_api`**: Compares public-facing contract and integration surface
  drift against a Git reference or a saved graph path ending in `.json`. Saved
  graphs must be regular non-linked files inside the selected project, require
  the exact current source-policy marker, and cannot supply the trusted root.
- **`gograph_routes`**: Return a deterministic `gograph.routes.v1` page. Optional `term` matches method/path, handler, or file; `module` accepts an exact module path/directory, a unique nested-module directory basename, or the repository directory name for a root module; `include_tests` opts into `_test.go` routes. `limit` defaults to 100 and is restricted to 1-200, while a 64 KiB page budget may return fewer. Continue with `next_cursor` as `cursor` and the same graph snapshot and filters; a refresh invalidates old cursors. CLI `--files-only` follows pages for a complete file census, not a route-row dump. Constant nested Gin/Echo/Fiber Group prefixes and Chi Route closure prefixes are composed into final paths; Gin/Fiber use the final variadic argument as the terminal handler, while Echo uses the handler immediately after the path. Unresolvable handler factories remain marked dynamic.
- **`gograph_node`**: AST metadata for a symbol: kind, file, line, signature, doc comment. Lighter than `gograph_source` when you only need metadata.
- **`gograph_path`**: Best deterministically ranked call chain between two symbols. It uses the same certainty, length, production/test, and typed/heuristic ordering as CLI `path`; accepts `mermaid=true` for visual output.
- **`gograph_changes`**: Declaration-level `gograph.changes.v1` comparison against the trusted persisted graph, or a confined Git declaration baseline with `git_ref`. Reports new/modified/deleted/excluded/unknown and aggregate complete/partial/cannot_evaluate with diagnostics. Existing but deselected files are excluded; unsafe paths are never proof of deletion. Default mode does not refresh and attaches the state it inspected; Git mode refreshes and attaches its live state.
- **`gograph_context`**: Bundles node details, callers, callees, tests, source code, and top-level architectural role into one compact structured response shared with CLI JSON. `node` retains the first match for compatibility, `nodes[]` preserves all ambiguous matches, test names and `test_results[]` preserve test evidence, and `source_error` reports a non-fatal source read failure. Supports exact matching and uncommitted mode.
- **`gograph_plan`**: Pre-edit planning. Highlights likely affected tests, routes, env reads, SQL touches, and public API impact, and lists the `next` tool calls (test selection, transitive tests, impact). Set `with_context=true` to bundle full context for every `inspect_first` symbol — eliminates follow-up `context` calls.
- **`gograph_review`**: Post-edit review. Summarizes what changed and its risk profile in a structured JSON payload. Parameters: `symbol`, `uncommitted` (bool), or `since` (Git ref; commits after it plus uncommitted edits).
- **`gograph_risk`**: Risk evaluation. Combines blast radius, complexity, test coverage, and SQL/env dependencies into a 0–100 risk score and verdict (SAFE/REVIEW/DANGER). Supports `symbol` or `uncommitted=true`.
- **`gograph_errorflow`**: Traces likely error paths up to entry points (HTTP routes or CLI commands). CLI JSON, this tool, and `gograph_trace` share definition sites, return sites, paths, test names, and structured test rows. (*Limitation: Uses heuristic static call-graph and AST reference analysis, not SSA data-flow tracking.*)
- **`gograph_flow`**: Potential source-to-sink security paths with severity, confidence, `parameter_only` (constant non-shell program), and path steps. Lists the 100 most severe findings unless `limit` says otherwise; `count` is the total. Optional parameters: `term`, `source`, `sink`, `config`, `no_tests`, `packages[]`, `max_work`, and `context_depth`. Built-in source kinds are `http_request`, `decoded_json`, and `environment`; sink kinds are `sql_query`, `process_execution`, `filesystem`, and `outbound_http`; the policy adds custom sources, sinks and argument sanitizers. Uses `gograph/flow.json`, else `.gograph/flow.json`, by default when present and reports `policy_path`; an exhausted budget lists `completeness.top_functions`.
- **`gograph_imports`**
- **`gograph_envs`**: All `os.Getenv`/`os.LookupEnv` and supported Viper `Get*` reads in the codebase. Filter by key name substring.
- **`gograph_endpoint`**: Full vertical slice for one HTTP route: handler, BFS call chain (default depth 5; clamped to 1-20), SQL, and env reads. Query by route pattern, path fragment, or handler name. `include_tests` includes routes registered in `_test.go` files; `mermaid` selects flowchart output.
- **`gograph_interfaces`**: Interfaces satisfied by a named struct — inverse of `gograph_implementers`. Use before refactoring a method to know which contracts break.
- **`gograph_mutate`**: Struct-field and package-global mutation sites. AST mode reports direct assignments; precise mode adds `++`/`+=`, pointer aliases, atomic/sync/wrapper calls, and channel evidence. Use before adding field validation or changing shared state.
- **`gograph_tests`**: Which tests to run, and which tests reach a symbol. `uncommitted=true`, `since=<ref>`, or `symbol` with `select=true` (also a type, variable or constant: the tests of the functions that use it; variables and constants need a precise graph) return `gograph.test_selection.v1`: per package, anchored `go test -run` patterns and ready `go test` commands with the graph's build tags (`max_depth`, `exact_only` narrow it). Direct attributed test calls by default; `symbol` accepts `Receiver.Method` (including pointer receivers) or a stable ID without matching another receiver's same-named method. Set `transitive=true` to receive `gograph.tests.v1`: a summary by depth and resolution, then 50 tests per page nearest first with a representative stable-ID path (`limit`, `limit=0` for all, `cursor`, `max_depth`). Optional `exact_only` filters uncertain paths and `package` disambiguates the selected product symbol. CLI uses `--uncommitted`, `--since`, `--format run|go-test`, `--transitive`, `--exact-only`, `--package`, `--max-depth`, `--limit`, and `--cursor`.
- **`gograph_coverage`**: Transitive product symbols statically reachable from one unambiguous test, with stable-ID paths and exact/possible propagation. Parameters: required `test`; optional `exact_only` and exact `package` disambiguator. Equivalent to CLI `coverage`.
- **`gograph_uncovered`**: Changed lines of non-test Go files that a `go test -coverprofile` run never executed, as exact line ranges (`gograph.uncovered.v1`). Parameters: required repository-relative `coverprofile`; exactly one of `uncommitted=true` or `since`. Equivalent to CLI `uncovered`.
- **`gograph_identity`**: Resolve an exact symbol spelling or stable ID. Returns exact, ambiguous, or not_found without silently choosing a candidate; optional `package` disambiguates an external-test collision. Equivalent to CLI `identity`.
- **`gograph_sql`**: Bounded `gograph.sql.v1` PostgreSQL static SQL census. Direct literals and statically resolvable local or same-file package declarations, straight-line assignments, and bounded concatenations are indexed. Optional `term` is a raw-query substring; `tables[]`, `verbs[]`, and `accesses[]` OR-compose within their category and AND-compose across categories. `function`, `module`, `no_tests`, `limit`, and `cursor` match CLI `--function`, `--module`, `--no-tests`, `--limit`, and `--cursor`. Tests remain included by default. Rows expose operation, read/write/DDL access, referenced tables, `exact`/`partial`/`unknown` classification, function, and source. Follow `next_cursor` with unchanged graph content and filters; restart after a snapshot change.
- **`gograph_errors`**: Error constructors, sentinels, and panic sites; supports a term filter and `no_tests`.
- **`gograph_embeds`**
- **`gograph_public`**
- **`gograph_constructors`**
- **`gograph_strings`**: Search Go string literals for raw route strings, URLs, SQL fragments, and messages, with the enclosing function. Route-shaped terms match any path-parameter spelling (`:id`, `{id}`, `*id`). Use instead of grep for text that is not a symbol. `package` (name, directory or import path) keeps one package's rows.
- **`gograph_literals`**: Find all composite-literal initialization sites for a named struct. Run before adding a required field — every site returned will break at compile time. `no_tests` drops `_test.go` sites.
- **`gograph_usages`**: Find every place a named type appears in function signatures (param/return), struct fields, and interface method signatures. Run before changing an interface to see the full consumption blast radius. With `Type.Field` (or a bare field name) it lists every read, write, address-of, and keyed-literal use of a struct field from a precise build; AST graphs return labelled name-only rows.
- **`gograph_returnusage`**: Show how each caller uses the return value of a function (discarded/assigned/partially_ignored/returned/passed). Run before changing a return signature to find callers that silently discard values.
- **`gograph_arity`**: Find functions with too many arguments. Optional `min` parameter (default: 5).
- **`gograph_complexity`**: Cyclomatic complexity per function, sorted highest first. Labels: LOW/MEDIUM/HIGH/VERY HIGH (McCabe thresholds: 5/10/20); source that cannot be read or parsed safely is retained as UNKNOWN with score -1. Filter by symbol name substring; `no_tests` drops `_test.go` functions, `path` keeps one directory subtree, and `top` limits rows (MCP default 20; `0` = all). CLI: `--no-tests`, `--path`, `--top`.
- **`gograph_coupling`**: Fan-in, fan-out, and instability per package. Instability = FanOut/(FanIn+FanOut). Range [0,1]. Supports package filtering, `include_stdlib`, `internal_only`, and `mermaid`.
- **`gograph_deps`**: Import dependency tree of a package. Set `transitive=true` for full BFS closure or `mermaid=true` for a diagram.
- **`gograph_dependents`**: All packages that import the named package (inverse of `gograph_deps`). Essential before any package-level refactor; accepts `mermaid=true`.
- **`gograph_hotspot`**: Functions ranked by fan-in (incoming call count). High fan-in = highest-risk change target. Optional `top` parameter (default: 10); `include_tests` adds test-file call edges.
- **`gograph_concurrency`**: Map goroutine spawns, channel sends, and calls on mutex/RWMutex, WaitGroup, and sync.Once. Channel receives and `select` statements are not indexed. Optional filter by kind. Pass `function` instead for the lock scopes of one function (each Lock/RLock, its release, and the calls under it).
- **`gograph_fixtures`**: Find test helper structs and functions in test files for a package (name, directory such as internal/app, or import path).
- **`gograph_godobj`**: Find god-object struct candidates. Optional thresholds: `methods`, `fields`, `calls`, `top`.
- **`gograph_skeleton`**: Full repository API signatures with bodies stripped. Large output — use on small repos or targeted packages.
- **`gograph_schema`**
- **`gograph_globals`**: Package-level vars/consts and the functions that assign them. Parameter: `package` — a package name (substring match) or a path containing `/` such as `internal/app` (exact package).
- **`gograph_mocks`**
- **`gograph_explain`**: LLM-ready architectural summary. Synthesizes callers (prod vs test), callees, complexity, SQL, env, routes, concurrency, test coverage, interface satisfaction, and an opinionated role classification into one structured narrative.
- **`gograph_stats`**: Compact trusted persisted-index health summary, or startup-fallback health when no usable artifact exists. Returns schema version, build timestamp, complete/partial build status, production analysis precision (`ast`, `precise`, or `precise_fallback`), test-call resolution (`ast_heuristic`, `typed_complete`, or `typed_partial`), parsed/scanned file counts, parse-failure count, and graph entity counts including persisted flow functions. It attaches the same inspected graph state as `gograph_stale`. Use this as a quick sanity check at the start of any analysis session.
- **`gograph_trace`**: Alias for `gograph_errorflow`. Kept for backward compatibility — prefer `gograph_errorflow` directly.
- **`gograph_diagram`**: Mermaid architecture diagram of the repository package dependency graph. Parameters: `group_by` (package/module/service/file), `max_depth` (0=unlimited), `include_stdlib` (bool). Use for onboarding or communicating package structure.
- **`gograph_check`**: Run static policy checks (`boundaries`, `api_drift`, `require_tests_for_changed_routes`, `require_tests_for_changed_exported_symbols`, `test_coverage`, `no_orphans`, `new_globals`, `max_arity`, and `max_complexity`). Parameters: `since` (Git ref or saved graph path ending in `.json`), `uncommitted` (bool), `config` (path to checks.json). Default/relative config is confined to a regular non-linked project file; an absolute config explicitly selects a regular local file. Saved graphs must be regular non-linked files inside the selected project, require the exact current source-policy marker, and cannot supply the trusted root. CLI and MCP share one validated baseline builder. Changed-route checks map by handler identity and include body-only changes. Returns structured JSON with status, findings, and summary counts. For CI enforcement with non-zero exit codes, use CLI `gograph gate`, which reads only a regular non-linked project-root `.gograph.yml`.
- **`gograph_wiki`**: Generate the `llm-wiki/` directory of machine-first markdown pages from the static graph. Pages: overview, architecture, hotspots, routes, env, errors, concurrency, api-surface, and one file per internal package. A relative `output` is anchored to the selected project and rejects linked ancestors; an absolute path is an explicit local destination whose final directory must be real. Generated descendants and writes remain rooted beneath the chosen output. Obsolete generator-owned package pages are pruned, while custom pages and `packages/README.md` remain. Run once per session for zero-cost orientation. Returns a JSON manifest of written page filenames.
- **`gograph_summary`**: Single-call codebase briefing: top 3 hotspots, worst instability package, highest complexity function, orphan count, and god-object count. Replaces 5 separate tool calls.
- **`gograph_untested`**: Called production functions and methods without an exact transitive path from any test, ranked `none` before `possible` (often dynamic dispatch), then by callers. Precise direct calls and proof-backed concrete interface receivers are exact; open CHA/parser paths propagate `possible` to descendants. Rows include `stable_id`, `test_resolution`, and `possible_test_count`. `typed_partial` stats mean the census remains an upper bound. Optional `pkg`, `top` (MCP default 20; `0` = all), repository-relative `exclude[]`, `exclude_interface_methods` (skips Error/String/MarshalJSON-style methods and reports the count), and a repository-relative `coverprofile` (reports functions a `go test -coverprofile` run never executed); with either of the last two the response is `{summary, results}`. CLI also supports `--wide`, `--exclude-interface-methods`, and `--coverprofile`. Replaces N forward coverage or direct-test probes.
- **`gograph_doc`**: `go doc` wrapper — signature + doc comment for any stdlib or third-party package/symbol. The handler does not query the graph, though the project-scoped MCP server must already have started with a usable artifact or buildable Go source. Rejects filesystem-shaped queries and refuses source-tree links `cmd/go` may inspect across the selected root plus its effective module root, or the workspace root and member trees, special recognized Go build inputs, or linked/non-regular `go.mod`, `go.sum`, `go.work`, `go.work.sum`, and `vendor/modules.txt` metadata before invoking the toolchain; `.git` and `.gograph` are excluded from the source-tree walk. Applicable `go.work` members may be siblings beneath the nearest real Git checkout and otherwise remain confined beneath the workspace directory, with each directory, `go.mod`, and optional `go.sum` validated first. Unrelated non-Go regular-file/dangling links do not block preflight; dependency resolution remains open-world. Returns a one-element JSON array with `query` and raw-text `output`. Use when a call chain leads outside the project. Examples: `fmt.Errorf`, `io.Reader`.
- **`gograph_httpcalls`**: Imported, unshadowed `net/http` Get/Post/PostForm/Head calls
  and possible NewRequest/NewRequestWithContext construction, using the same
  bounded pages and method/URL/base/function filter as CLI `httpcalls`. Dynamic
  base/static-suffix evidence is retained; construction is not dispatch proof.
  Client receiver methods and arbitrary URL builders are not inferred. Workspace
  member `http_clients` explicitly maps lexical bases or `env:KEY` to scoped
  logical authorities; no runtime environment values are read. Query returns
  filtered `http_unresolved` diagnostics; verified status gives per-scope counts.
  See [workspace configuration and trust rules](workspaces.md#dynamic-http-url-bases).

The separate workspace server started by `gograph workspace mcp` exposes four
additional read-only tools, each backed by the same native implementation as
its CLI operation:

- **`gograph_workspace_status`** ↔ `gograph workspace status`
- **`gograph_workspace_query`** ↔ `gograph workspace query`
- **`gograph_workspace_path`** ↔ `gograph workspace path`
- **`gograph_workspace_impact`** ↔ `gograph workspace impact`

> **CLI/MCP parity:** Every repository query, analysis, and workflow command, including boundary baseline creation, has a project-MCP equivalent. The normal mapping is `<command>` → `gograph_<command>`; `contract`, `boundaries --create`, and session actions use the special mappings in the [complete transport matrix](../docs-site/content/docs/command-reference.md#cli--mcp-transport-matrix). The intentional CLI-only surface is `build`, `validate`, `doctor`, `gate`, `snapshot`, `add-claude-plugin`, `hook-guard`, `hook`, project/workspace MCP startup, workspace build/member refresh, and `help`; these publish artifacts, inspect/configure the host installation, enforce process exit status, or start the host integration. The standalone `version` command has no MCP tool, but `gograph_capabilities` exposes the running server version. Presentation remains transport-specific: CLI output flags map to MCP parameters or JSON text rather than byte-identical output.

## Recommended project setup

1. **Build the binary once per machine:**
   ```sh
   make build && cp bin/gograph /usr/local/bin/gograph
   ```

2. **Generate the graph in the target repo:**
   ```sh
   cd /path/to/your-go-repo
   gograph build .
   ```
   This writes `.gograph/graph.json` plus nine Markdown reports and adds `.gograph/` to the Git repository root `.gitignore` non-destructively. If no Go files are found or no file parses successfully, the build exits without replacing artifacts. Partial failures are listed in graph build metadata. Artifacts are staged under a local writer lock, reports are renamed first, and `graph.json` is synced and renamed last as the commit marker; same-directory replacement is atomic on Unix-like systems but is not guaranteed atomic by Go on non-Unix platforms, and the full bundle is not one atomic transaction.

3. **Tell the agent to use it.** You don't need a huge instruction template anymore. Just add this to `CLAUDE.md`, `.cursorrules`, `.github/copilot-instructions.md`, or whatever file your agent reads:

   > Before answering architecture or repository questions, run `gograph capabilities` and follow the instructions it prints.

   The `gograph capabilities` command prints the current command surface and
   workflow guidance. Use gograph for supported structural questions, `gopls`
   for live compiler-backed operations, and targeted text search for literals,
   comments, generated/non-indexed files, and verification fallbacks.

4. **Optional — refresh on demand.** Have the agent run `gograph build .` after creating/renaming/removing symbols, or wire it into a `pre-commit` / `Makefile` target.
5. **Enforce architecture gates in GitHub Actions (`ozgurcd/gograph@v1.7.30`):** Add the root composite action (`action.yml`) to a workflow so pull requests run the same gates agents check locally:
   ```yaml
   - uses: ozgurcd/gograph@v1.7.30
     id: gograph
     with:
       gates: 'auto,api'
       detect-tests: 'true'
       summary: 'true'
   ```
   - **Inputs:** `version`, `binary-path`, `working-directory` (`.`), `precise` (`true`), `strict` (`true`), `tags`, `exclude-dirs`, `base-ref` (auto-detected on `pull_request` events), `gates` (`auto`, `none`, `gate`, `boundaries`, `check`, `flow`, `api`), `boundaries-config`, `check-config`, `flow-config`, `fail-on-flow` (`true`), `detect-tests` (`false`), and `summary` (`true`).
   - **Outputs:** `gate-status` (`passed`|`failed`), `api-breaking` (`true`|`false`|`skipped`), and `go-test-pattern` (runnable `go test` selection lines from `gograph tests --since <base-ref> --format go-test` when `detect-tests: 'true'`).
   - **Annotations & summary:** Emits inline `::error` / `::warning` workflow annotations for `boundaries`, `check`, `flow --no-tests`, and `api` findings and writes collapsible `review` + `impact` (or `summary`) blocks to `GITHUB_STEP_SUMMARY`. `auto` mode only reads committed configs (`.gograph.yml`, `gograph/boundaries.json`, `gograph/checks.json`, `gograph/flow.json`) or explicit `*-config` inputs and never falls back to untracked `.gograph/` files.

6. **Maintainer release preparation (`gograph` repo):** Prepare a PR-friendly version bump with `make bump-patch` (`bump-minor`, `bump-major`), which runs `go run ./cmd/mcpb-release prepare --repository-root . --bump <kind>` to update `.bumpversion.cfg` and `plugin.json`, promote `## Unreleased` in `RELEASE_NOTES.md` to `## vNEXT — YYYY-MM-DD`, build and smoke-test deterministic `.mcpb` bundles once, rewrite `server.json`, and print the exact `git add ... && git commit -m "Bump version: OLD → NEXT"` command. After the release PR merges into `main`, `make release` recognizes the merged release commit and pushes the annotated `vNEXT` tag. For fast local test iteration without `-race`, run `make test-quick`; `make test` runs a single `-count=1 -race` pass plus lint, staticcheck, and vulnerability scans.

## Workflow Telemetry & Audit Sessions

`gograph` includes a high-fidelity workflow logging and session tracking engine. This system allows developers, teams, and CI/CD pipelines to audit agent behaviors, ensure compliance with agent workflow rules, and track command success/failure telemetry.

### 1. Activating a Session
A session is started using the `session create` subcommand. You can supply an optional custom word which will be incorporated into the session ID along with a timestamp. The word keeps only letters, digits, and underscores; other characters are dropped (`fix-parser` is stored as `fixparser`), `create` prints a note naming the stored word when it differs, and `session audit fix-parser` still finds its sessions:
```sh
gograph session create implement_refactor
# Output: Session "implement_refactor_20260530_200840" successfully created and activated.
```
If the custom word is omitted, `gograph` will generate a short, random, unique identifier:
```sh
gograph session create
# Output: Session "session_d3f45a_20260530_200840" successfully created and activated.
```
Only one session can be active at a time per workspace. The active session pointer is tracked in `.gograph/active_session.json`.

### 2. Mandatory Intention Enforcement
When a session is active, the AI agent is **required** to state its technical rationale using the `--intention` or `-i` flag for every analytical command:
```sh
gograph stale -i "Check if the graph is stale before analyzing the codebase"
```
If the agent fails to supply `-i` when a session is active, `gograph` blocks execution and returns a structured exit code `1` with an error message:
```
Error: Active session "implement_refactor_20260530_200840" requires an intention. Please supply the --intention (-i) flag stating your technical rationale, or create the session with `gograph session create <word> -i "<task>"` to give every call a default.
```
Create the session with a task intention to avoid repeating it: `gograph session
create fix_parser -i "fix the parser's error recovery"` (MCP:
`gograph_session_create` with `intention`). Calls in that session that omit
`-i` are logged with that default; a call's own `-i` still wins.
*Note: Session commands, `mcp`, `build`, `doctor`, `stale`, `stats`, `capabilities`, `wiki`, `doc`, plugin/hook setup, help, and version are exempt from intention enforcement. Other analytical commands require an intention while a session is active.*

### 3. Ending a Session
Once the agent finishes its work, the session is cleanly ended:
```sh
gograph session end
# Output: Session "implement_refactor_20260530_200840" successfully ended.
```
Each agent shell command is a new process, so `GOGRAPH_SESSION` is often not set. While the session is the repository's only active session and was created by this host's CLI, commands without a selector use it automatically, including `build`, `plan`, `review`, and `session end`. Otherwise pass `--session-id ID`, or `gograph session end ID`.

A forgotten session expires on its own. Before anything else, every CLI command and MCP call ends other callers' CLI sessions that recorded no activity for `GOGRAPH_SESSION_IDLE_LIMIT` (default `2h`; `0` or `off` disables), and sessions of MCP servers that have exited on this host. Each ended session gets a `stale` end record, and the command names it on stderr. Refused calls, such as a missing `--intention`, do not count as activity. A call's own selected session is never ended; if it was ended while its owner was away, the owner's next call says so.

### 4. Telemetry Log Architecture (Append-Only JSONL)
CLI and MCP analysis invocations during an active session are logged inside `.gograph/sessions/session_<session_id>.jsonl`. Session lifecycle/MCP startup calls, successful `hook-guard` checks and every `hook` call are excluded.
To ensure architectural cleanliness and avoid heavy I/O operations or disk bloat, **raw query results are never logged**. Only telemetry metadata is captured:
- Command name and arguments
- Technical intention (`-i` / `--intention`)
- Latency (execution time in milliseconds)
- Exit status (`success` or `failure`)

Example log format:
```json
{"type":"session_start","session_id":"my_refactor_20260530_200840","created_at":"2026-05-30T20:08:40-04:00"}
{"type":"command","timestamp":"2026-05-30T20:08:48-04:00","command":"stale","args":[],"intention":"Check graph status","execution_ms":57,"status":"success"}
{"type":"session_end","ended_at":"2026-05-30T20:08:54-04:00","status":"completed"}
```

### 5. Auditing and Compliance Scoring
You can audit the agent's work at any time during or after a session using the `session audit` command:
```sh
gograph session audit [session_id]
```
If `session_id` is omitted, the tool automatically scans `.gograph/sessions/` and audits the **most recent** session.
Pass the session's creation word instead of an ID (`gograph session audit fix_parser`)
to grade every session created with that word as one task, so a `plan` run in one
session and a `review` in a later one both count. A single-session audit names the
word when other sessions share it.

The audit report provides:
1. **Agent Compliance Score & Grade**:
   - **Plan Rule compliance (35%)**: Did the agent run `plan <symbol>` before modifying code?
   - **Review Rule compliance (35%)**: Did the agent run `review --uncommitted` after making edits?
   - **Efficiency / Composability (30%)**: Did the agent use composed token-saving commands (like `context <symbol>`) instead of running dozens of verbose raw queries (like `node`, `callers`, `callees`)?
   - **Overall Grade**: Scores are mapped to academic grades (A: Highly Compliant, B: Good, C: Needs Improvement, F: Non-Compliant).
2. **Success Rate**: The percentage of successfully completed commands versus failed ones.
3. **Actionable Recommendations**: If the agent missed core rules, the report details exactly how to instruct or steer the agent to improve its efficiency.

#### ⚠️ Strict Agent Access Ban
To preserve the integrity of the audit pipeline and prevent the agent from parsing or altering logs:
> [!IMPORTANT]
> **AI Coding Agents are strictly forbidden from listing, reading, or parsing files inside the `.gograph/sessions/` directory.**

### 6. Session Cleanup
To prevent `.gograph/sessions/` from growing indefinitely and accumulating stale session metadata, you can trigger a cleanup at any time:
```sh
gograph session cleanup
```
*Note: If an active session is currently running, `session cleanup` safely skips deleting the active session's `.jsonl` log file to prevent telemetry corruption.*

Cleanup never deletes session state. Each pass moves what it sets aside into `.gograph/_to_delete/<UTC time>_<suffix>/`. It first ends other callers' sessions only on proof the owner is gone — a CLI-owned session that recorded nothing for the idle limit (`GOGRAPH_SESSION_IDLE_LIMIT`, default 2 hours), or an MCP-owned session whose server process has exited on this host — printing each ended ID; sessions without owner metadata or owned on another host are kept (end them with `session end --session-id <id>`), and archives an unselected legacy `active_session.json`. It still refuses while another caller's session is live; otherwise it archives ended logs. A legacy pointer no longer blocks other callers; select it by its ID to finish it. Each marker (`session_<id>.active`) holds only the session ID, as older releases expect; a `session_<id>.meta.json` sidecar records the owner (`cli` or `mcp`), process ID, host, working directory and creation time, and cleanup archives it with its session.

All gograph state for a project lives in that project's own `.gograph/`. The project root is the nearest directory, walking up, that holds `.git` (a non-empty directory or a linked-worktree file) or `go.mod`. An empty `.git` directory, such as a mount point a sandbox leaves behind, is ignored, as Git does; an ancestor `.gograph` above it is never used. A nested module is its own project, and the AST walk skips it like `cmd/go` expanding `./...`, even when the root's `go.work` uses it, so AST and precise selection always agree; build a nested module from its own directory.

---

## Why this is safe to give an agent

`gograph` is intentionally narrow, but its actual I/O boundary matters:

- **No target-code execution** — gograph never runs the repository's binaries, tests, or application entry points. Default indexing uses Go AST parsing but asks the installed Go toolchain for effective build/module context. Precise mode additionally type-loads repository packages, and `doc` invokes `go doc`; dependency/toolchain resolution follows the user's configured module cache and network policy and remains open-world.
- **Local stdio MCP transport** — the server opens no listening port and sends no data to a gograph service. Optional session telemetry is local metadata under `.gograph/sessions/`; raw query results are not logged.
- **Project metadata reads** — in addition to `.go` files, gograph reads regular `go.mod`, `go.sum`, `go.work`, `go.work.sum`, and `vendor/modules.txt` metadata, `.gitignore`, Git state, `.gograph/graph.json`, and user-selected gograph JSON/YAML configs, including `.gograph/flow.json`. It does not intentionally read `.env`, key, certificate, kubeconfig, or tfstate files.
- **Targeted source output** — `source` and `context` return requested Go source, and inline route-handler bodies are stored in `graph.json` so endpoint analysis can return them. Other graph data is structural metadata.
- **Generated files skipped** — `.pb.go`, `_generated.go`, files with `// Code generated` headers are excluded so they don't pollute the map.
- **Repository-confined source** — linked directories and linked/special files for extensions recognized by `go/build` are reported and excluded; unrelated regular-file or dangling non-Go links do not block precision. AST and query-time source reads use a repository-rooted handle, reject symlink path components, and accept only regular Go files. Linked/non-regular `go.mod`, `go.sum`, `go.work`, `go.work.sum`, and `vendor/modules.txt` inputs are rejected before gograph or the Go toolchain reads them. Applicable `go.work use` members may be siblings beneath the nearest real Git checkout; without one they stay beneath their workspace directory. Nested Git boundaries are not crossed, and each member directory, `go.mod`, and optional `go.sum` is preflighted. Persisted `graph.json` is read through the same descendant-link boundary; publication rejects a linked or non-directory `.gograph`. An explicitly symlinked repository root remains supported. Graphs with a missing or unsupported source-policy marker must be rebuilt, and their serialized root is never authority. Saved baseline graphs are likewise confined to regular non-linked files inside the selected project and require the exact marker. Default/relative check configs, flow configs, boundaries, and gate config are also rooted regular-file reads. Older binaries should not be used for untrusted repositories. Precise repository package loading and `go doc` run only after a preflight that rejects source-tree links and special recognized build inputs `cmd/go` may inspect across the selected root plus its effective module root, or the workspace root and member trees; `.git` and `.gograph` are excluded from that walk, and `doc` also rejects filesystem-shaped queries.
- **Repository-confined mutations** — session state, snapshots, boundary creation, gate initialization, relative wiki output, graph artifacts, locks, and the automatic `.gitignore` update use project-rooted checks and reject linked/special targets. Session and snapshot names are strictly validated. An absolute check config or wiki output is an explicit operator-selected local location; generated wiki descendants remain confined beneath its real output directory.
- **Inactive and ignored paths excluded** — Go build constraints, GOOS/GOARCH filenames, cgo state, cmd/go's hidden/underscore/`testdata` package-directory rules, Go 1.26 module ignore directives, generated sources, `.claude/`, `.cursor/`, `.agents/`, and Git-ignored paths are excluded consistently. The same scanner policy powers build, stale, and changes.
- **Subdirectory aware** — graph-backed query commands auto-discover the project root by walking up to the nearest `.gograph/` directory. Agents do not need to `cd` back to the repo root before running `plan` or `review`; `doc` instead uses its enclosing Go module/source-validation root.
- **Publication ordering** — output files are mode `0640`; writers require a real `.gograph` directory, stage under a local lock, replace reports first, then sync and rename `graph.json` last as the commit marker. Same-directory replacement is atomic on Unix-like systems but is not guaranteed atomic by Go on non-Unix platforms. The full ten-file bundle is not one atomic filesystem transaction, and `.artifacts.lock` remains as separate operational state. CLI `build` appends to the Git repository root `.gitignore` without overwriting it.
- **Optional MCP publication** — `--persist-refresh` uses the analyzed
  project's `.gograph/` directory but deliberately does not modify
  `.gitignore`. Writers coordinate through `.gograph/.artifacts.lock`. It is
  disabled in generated and bundled configurations.
- **Optional low-memory execution** — CLI builds, explicit workspace member
  refreshes, and project MCP refreshes accept `--memory-mode=low` with an
  optional `--max-memory=<size>`. This changes GC and phase scheduling only;
  it never silently removes precise analysis facts to satisfy the soft target.

The agent gains a local structural view without a hosted gograph dependency; normal filesystem and local toolchain permissions still apply.

## Measuring workflow cost

Do not assume a fixed token reduction. Repository size, selected command,
client envelopes, tokenizer, follow-up reads, cache state, and whether the
static result answers the task all affect cost.

For a defensible comparison, choose representative tasks and manually reviewed
expected answers. Record actual tool calls, model tokens, wall-clock time,
false positives, false negatives, fallback searches, and task success. The
controlled harness in `scripts/benchmark.go` verifies declared structural
evidence and records exact commands, complete raw output, process calls, payload
size, and repeated timing. It deliberately does not infer model-token cost or
end-to-end agent success; see `docs/benchmarking.md` for its fixture,
methodology, and limitations.

## Limitations the agent should know about

- **Go only.** No multi-language parsing.
- **Default call edges are best-effort AST evidence.** Without precise enrichment, overloaded names and method receivers may collide and interface dispatch can be unresolved. AST graphs record a method call's lexically known receiver type (receiver, typed params and vars, composite literals, struct fields, and a method called directly on `T{}`, `&T{}`, `new(T)` or `x.(T)`); a call whose known type declares a different same-name method, or is a type from a package outside the graph (for example `bytes.Buffer`), is not matched. Unknown receivers (interfaces, call results, shadowed names, embedding) stay candidates. Treat `callers`/`callees` results as navigation evidence, not runtime proof. **Workaround:** when you need to disambiguate same-named methods/functions or query symbols cleanly:
  1. Use standard Go **package-qualified dot-notation** (e.g. `service.GenerateRequest`, `graph.Graph` or `graph.Graph.Build`) with call-graph commands that advertise symbol selectors. `callers` also accepts `Interface.Method` on a precise graph.
  2. For precise target matching with no same-name conflation, pass the fully-qualified symbol ID (e.g., `gograph callers 'github.com/foo/bar/internal/auth::(*Service).Validate'`). The same FQ-ID syntax works for `callees`, `impact`, and `path` (both endpoints). Requires `--precise` mode at build time.
- **Precise interface dispatch remains conservative unless the receiver is proven.** SSA devirtualizes a call only when its interface value is constructed from one concrete dynamic type; merely seeing one implementation in the repository is insufficient. Other invokes retain all named in-repository CHA candidates. Promoted concrete methods use a traversal-only wrapper edge. Reflection, `unsafe`, plugins, unresolved function values, test-only packages, unnamed concrete types, and module-external implementations can still cause omissions.
- **Test-call attribution has its own capability.** AST graphs use selector-name heuristics. Precise builds type-resolve compiling tests: direct selectors, local method values, and single-assignment non-escaping concrete interface locals are exact, while open interface candidates stay `possible`. Broken or omitted test packages produce `typed_partial` without weakening production precision. Reverse-transitive tests and `untested` propagate uncertainty through descendants; even exact static attribution is not runtime coverage proof.
- **Graph call counts are edge counts.** In a precise graph, one interface call expression contributes one edge per retained concrete target, and promoted-method forwarding can add explicitly marked synthetic traversal edges. Current caller/callee call-site output hides forwarding edges and deduplicates parallel targets for presentation. Content digests, analysis-cache markers, parser/precise provenance, and reuse counters are also additive v2 fields. A legacy graph without digests uses mtime freshness until rebuilt and is not eligible for parser-record reuse. Older v2 binaries can decode the additive fields but may count or display synthetic records as ordinary edges, so use the current binary with newly generated precise graphs.
- **Repository graphs do not resolve module-external edges by themselves.** External dependencies are extracted from `go.mod`; a configured workspace can resolve eligible facts between member repositories through its separate overlay, while third-party call targets remain unresolved.
- **Security flow is a conservative heuristic.** It is path-insensitive, uses field/root approximation, and call/return context for the 3 most recent call sites by default (context depth up to 16; deeper returns that lose their call site are kept at low confidence), bounded by a size-derived work budget that reports incomplete runs explicitly. Default graphs have weaker method/interface resolution than precise graphs. Reflection, globals, arbitrary heap aliases, and unresolved dynamic calls can cause misses or false positives. External-call propagation is marked low confidence. A finding is not an exploitability claim.
- **CLI snapshot vs MCP refresh.** CLI graph-backed analysis reflects the last trusted published graph and reports that state in JSON. MCP source-analysis tools compare source digests plus the build/module fingerprint and newer persisted graphs, then reparse changed packages in memory using the current requested mode. Precise mode still recomputes repository-wide CHA/SSA. A precise fallback is usable only as an explicitly marked in-memory fallback; a failed ordinary refresh may use the explicitly stale trusted artifact. A graph built under a different effective `GOWORK`, `GOFLAGS`, or tag selection is never served after refresh failure. MCP `stale`, default `changes`, and `stats` inspect the trusted persisted snapshot, or the startup fallback when no usable artifact exists. `--persist-refresh` advances that snapshot only after successful publication and reports later publication failures without discarding the fresh in-memory result. It stores only the latest artifact set and does not avoid a rebuild when switching back to a previously analyzed branch.

## TL;DR

`gograph` gives coding agents a persisted Go repository map and targeted
structural queries. It can reduce repeated exploration while keeping graph
artifacts local and avoiding target-program execution, but its results must be
interpreted according to the analysis mode and limitations above.

### Shared pagination and request lifecycle

Common list commands such as `query`, `callers`, `usages`, and `impact` now
return bounded pages rather than unbounded lists. Follow `next_cursor` while
`truncated=true`; `count` is the page count, not the census total. CLI
`--limit`/`--cursor` and MCP `limit`/`cursor` use the same result selection
and continuation tokens. Each request pins graph content and provenance while
other requests may refresh a newer snapshot. Cancellation does not silently
turn into a successful fallback. See [query contracts](query-contracts.md) for
the full command inventory, byte budgets, cache boundaries, and commit semantics.
