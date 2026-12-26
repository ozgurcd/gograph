# Gograph + Claude Code Integration

[Claude Code](https://docs.anthropic.com/en/docs/agents-and-tools/claude-code) is Anthropic's official CLI-based agent. Its text tools are useful for literals, documentation, configuration, and non-Go files, but text matching alone does not resolve Go interface satisfaction or call relationships.

Adding `gograph` gives Claude Code a local AST-derived repository graph and
composed change-analysis workflows. The benefit depends on the repository and
task; treat results as static-analysis evidence rather than runtime proof.
Indexing reads Go source, recognized non-Go build inputs, and ordinary project
metadata such as `go.mod`, `go.sum`, `go.work`, `go.work.sum`,
`vendor/modules.txt`, `.gitignore`, Git state, persisted graph data, and explicitly selected gograph
configuration. It does not intentionally scan secret-bearing `.env`, key,
certificate, kubeconfig, tfstate, or credential files. Descendant links and
special files for recognized Go build inputs are excluded, linked
module/workspace files, sums, and `vendor/modules.txt` are rejected before
toolchain use, and applicable workspace members must stay beneath the workspace
directory with their directories and module metadata validated first. Precise
package loading and `doc` reject source-tree links `cmd/go` may inspect across
the selected root plus its effective module root, or the workspace root and
member trees, before toolchain use (`.git` and `.gograph` are excluded from that walk),
and graph-directed source reads are
confined to regular files beneath the analyzed repository. Persisted
`graph.json` is subject to the same descendant-link boundary, `.gograph` must
be a real directory for publication, and graphs with a missing or unsupported
source-policy marker require rebuilding. Use the current binary for untrusted
repositories; older binaries do not enforce this confinement.

## 1. How Gograph Complements Gopls

[`gopls`](https://go.dev/gopls/features/mcp) is the Go project's
compiler-backed language server and should remain the primary tool for live
workspace diagnostics, navigation, implementations, and refactoring. Its
experimental MCP server also exposes a subset of that functionality to coding
assistants. **`gograph` adds compact, repository-level agent workflows**:

- **Tool-Call Overhead**: `gograph context` bundles node metadata, callers, callees, tests, role, and requested source in one response instead of requiring several position-follow-up reads.
- **Repository-Level Signals**: gograph adds routes, SQL, env reads, coupling, reachability, risk, policy, and change-oriented composites that are not ordinary LSP queries.
- **Interface Navigation**: default mode uses structural method-set heuristics; precise mode adds package-qualified type information when packages compile.

Benchmark results depend on repository size, cache state, query, and follow-up behavior. The controlled suite in `benchmarks/` publishes manually reviewable ground truth, exact commands, and raw output; use `scripts/benchmark.go` to reproduce it or adapt the methodology to your own codebase.

## 2. Installation

Ensure `gograph` is built and accessible in your system `$PATH` so Claude Code can invoke it directly from the terminal.

```bash
# Using Homebrew
brew install --cask ozgurcd/tap/gograph

# Or with Go
go install github.com/ozgurcd/gograph/cmd/gograph@latest

# Or manually from source
cd /path/to/gograph
make build
# symlink bin/gograph to /usr/local/bin/gograph
```

MCPB-capable desktop clients can alternatively discover the local server as
`io.github.ozgurcd/gograph` in the official MCP Registry. The Registry is in
preview, and this path installs a platform-specific bundle rather than placing
the CLI on `PATH`; it does not replace Claude Code's marketplace plugin or its
per-project MCP registration. The bundle prompts for the Go project directory
and launches arguments equivalent to `gograph mcp <project-directory>`.
Releases cover macOS, Linux, and Windows on amd64 and arm64, but current
Registry metadata cannot select CPU architecture portably. Choose the matching
asset filename, or use Homebrew/`go install` plus manual registration. See
[Official MCP Registry and MCPB Distribution](mcp-registry.md).

The Registry bundle and installer-generated MCP registrations leave refresh
persistence off. A custom local registration can add `--persist-refresh` when
you explicitly want successful refreshes to overwrite `.gograph` artifacts.
For constrained hosts, that custom registration may also add
`--memory-mode=low --max-memory=1GiB`; MCP startup and refresh then use the same
correctness-preserving soft heap policy as CLI builds.

## 3. Project Instructions Setup

Claude Code looks for a `CLAUDE.md` file in the root of your repository to understand project-specific rules and tool preferences. 

Add the following block to your repository's `CLAUDE.md`:

```markdown
## Repository Navigation (CRITICAL)
This project is indexed using `gograph`. **DO NOT use `grep` or `cat` for structural Go code analysis.**

1. Before answering architecture or repository questions, inspect the available `gograph_*` MCP tools for the current project and use the server registered for that repository.
2. The MCP server builds and refreshes an in-memory AST graph automatically. If MCP tools are unavailable, run `gograph build .` in the terminal, then use CLI commands such as `gograph implementers <InterfaceName>`.
3. For compilable, build-selected packages, `gograph build . --precise` adds type-checked CHA/SSA enrichment. Add `--tags=integration` when tagged files/tests belong to the graph, and use the same option on `gograph mcp` startup so refreshes retain the selection. CHA is conservative, and a failed retry retains an already-fresh successful precise artifact for the same sources instead of replacing it with a fallback.
4. To extract a function body or mock stub without reading the whole file, use the source tool.
5. Use targeted text search for string literals, ordinary non-sensitive configuration, generated or non-indexed files, and documentation. Do not inspect `.env`, key, certificate, kubeconfig, tfstate, or credential files unless the user explicitly places them in scope.
6. Before running tests for a change: `gograph tests --uncommitted --format go-test` (MCP `gograph_tests` with `uncommitted=true`) and run only the tests it names; add `--max-depth 3` for nearby tests, or use `gograph tests <changed symbol> --transitive` to list indirect callers.
```

## 4. Example Workflows

Here is how Claude Code behaves before and after `gograph`:

### Scenario: Finding how an interface is implemented

**❌ Without Gograph (The `grep` loop)**
1. Claude: `grep -rn "AuthService" .`
2. Claude: *Receives declarations, comments, mocks, and unrelated same-name text.*
3. Claude opens likely source files and compares method sets manually.
4. Claude uses compiler or source evidence to verify the candidate implementation.

**✅ With Gograph (The structural loop)**
1. Claude: `gograph implementers "AuthService" --json`
2. Claude receives indexed implementation candidates and their file paths.
3. Claude: `gograph source "authServiceImpl" --json`
4. Claude inspects the matching declaration, then verifies ambiguous or fallback results with `gopls` or targeted source search.

### Scenario: Modifying a function safely

**✅ With Gograph (Blast Radius check)**
1. Claude: `gograph impact "ValidateToken"`
2. Claude: *Sees the transitive upstream callers, including candidate HTTP handlers affected by the signature change.*
3. Claude: `gograph source "ValidateToken"`
4. Claude: *Reads the function, plans the edit, and safely applies it.*
5. Claude: `gograph check --uncommitted`
6. Claude: `gograph tests --uncommitted --format go-test --max-depth 3`, then runs the printed `go test` commands.
7. Claude reviews static policy findings and test results, then runs the repository's compiler and required checks for behavioral verification.

### Scenario: Reviewing untrusted-data paths

1. Claude runs `gograph flow --no-tests` or invokes MCP `gograph_flow` with `no_tests=true`.
2. Claude receives structured HTTP/JSON/environment source paths to SQL query text, process execution, filesystem, and outbound HTTP sinks.
3. Claude uses `gograph source <symbol>` to inspect each finding. Flow results are path-insensitive review leads with bounded call-site matching, not proof of exploitability.

### Scenario: Auditing PostgreSQL access

1. Claude runs `gograph sql --table users --access write --no-tests` or invokes `gograph_sql` with `tables=["users"]`, `accesses=["write"]`, and `no_tests=true`.
2. The shared bounded result reports the PostgreSQL operation, referenced tables, enclosing function, module, source, and exact/partial/unknown classification. Direct literals and statically resolvable local or same-file package declarations, straight-line assignments, and bounded concatenations participate in the same table/access filters.
3. Claude follows `next_cursor` with the same filters, then uses `gograph source <function>` for any query requiring review. Runtime-generated SQL remains outside this static census.

## 5. MCP Integration

Registering `gograph` as a [Model Context Protocol (MCP)](https://modelcontextprotocol.io/) server exposes all 66 repository query, analysis, and workflow capabilities as project tools such as `gograph_explore`, `gograph_query`, `gograph_coverage`, and `gograph_identity`, plus four session lifecycle tools. `gograph_explore` is an additive bounded first call with mutually exclusive typed `compact` and `deep` booleans matching CLI modes: compact returns low-token discovery, identity/role, complete counts, and explicit omissions; standard includes source/direct evidence and exact identity impact; deep adds bounded depth-3 exact callers/callees, selected package context, and explanation. Mode defaults are 5/10/25 rows and an explicit limit overrides them. Possible dispatch stays excluded from exact impact and deep traversal, while focused tools remain available for complete sections and broader fallback traversal. The separate `gograph workspace mcp` server exposes status, query, path, and impact with the same native results as their CLI counterparts. Process/host/artifact operations (`build`, `validate`, `doctor`, `gate`, `snapshot`, plugin/hook installation, project/workspace MCP startup, workspace build/member refresh, and help) intentionally remain CLI-only. The standalone `version` command has no MCP tool, while `gograph_capabilities` reports the running server version. Presentation is transport-specific: MCP uses typed parameters and content payloads instead of CLI output flags. For `callers`, `callees`, `impact`, `endpoint`, `dependents`, `deps`, `path`, and `coupling`, set `mermaid=true` to receive the same Markdown-fenced Mermaid diagram produced by CLI `--mermaid`. See the [complete transport matrix](../docs-site/content/docs/command-reference.md#cli--mcp-transport-matrix).

### Claude Desktop Config + Shared Claude Rules/Hook

```bash
gograph add-claude-plugin
```

This single command performs **three installation steps**:

| Step | What is installed | Location |
|---|---|---|
| **MCP server** | Registers gograph in `claude_desktop_config.json` | macOS: `~/Library/Application Support/Claude/` |
| **CLAUDE.md rules** | Injects steering rules Claude reads at every session start | `~/.claude/CLAUDE.md` |
| **PreToolUse hook** | `gograph hook --agent claude` for `Bash`: steers Go navigation (symbol searches, `.go` region reads, unexplained Go text searches) to gograph in indexed repositories (replaces the former `~/.claude/hooks/gograph-guard.sh` entry) | `~/.claude/settings.json` |

The installer exits non-zero if any step fails. Restart Claude Desktop / Claude Code after successful installation. Claude Code MCP registration is still per project, as shown below.

#### What the PreToolUse hook does

`add-claude-plugin` registers `gograph hook --agent claude` for Claude Code's
`Bash` tool. It checks navigation only: besides the symbol-search redirect
described here, region reads of `.go` files and Go text searches without a
`# gograph-cannot: <reason>` comment are denied inside indexed repositories.
Editing is not checked unless the opt-in `--deny-go-writes` or
`--require-session` flags are added (see `gograph hook --help`).

When Claude tries to `grep` for a Go symbol, the hook:

1. Resolves parsed search targets against the tool call's `cwd` and checks for a real `.gograph` ancestor
2. Detects it is a Go symbol search (every non-exempt pattern branch is a valid identifier or an identifier-only alternation, with each branch matching `[A-Za-z_][a-zA-Z0-9_]{2,}`)
3. Blocks the call (exit code `2`) and tells Claude on stderr which `gograph` tool to use instead
4. Claude immediately retries using the correct `gograph_explore` / `gograph_query` / `gograph_context` / etc. call

**The hook is smart — it only intercepts symbol searches.** These pass through unchanged:
- Searches whose effective targets have no `.gograph` ancestor, including non-Go repositories in multi-root workspaces
- Searches targeting only non-Go files (`*.yaml`, `*.md`, `*.sql`, `*.sh`)
- Comment/doc-only searches (TODO, FIXME, HACK, DEPRECATED)
- Searches targeting only `docs/`, `.github/`, `testdata/`, or `migrations/`
- Short patterns and patterns containing non-identifier regex/literal text
- Literal-pipe patterns in fixed-string mode and escaped pipes in `grep -E`/`rg`

Alternation is mode-aware: basic `grep` uses `\|`; `grep -E` and `rg` use bare
`|`. The hook understands direct-command quoting, pattern flags, glob/context
option values, and the first shell pipeline stage. Unsupported or dynamic shell
syntax is allowed because the hook is steering rather than a security boundary.
Explicit paths take precedence over the launch directory for index detection:
searches from an unindexed folder into an indexed sibling are steered, while
searches from an indexed folder into only unindexed targets are allowed. When
the hook payload omits `cwd`, the hook process working directory is used.

**Optional rules and other agents.** The same `gograph hook-guard` binary
also works as a Codex and Antigravity `PreToolUse` hook (it detects the
payload format). Opt-in flags add gograph-first rules inside indexed
repositories: `--deny-go-writes`, `--deny-region-reads`, `--require-reason`
(`# gograph-cannot: <reason>` on Go text searches), `--require-session`, or
`--strict` for all four; `--ask` asks the user instead of denying where the
agent supports it. See
[coding-agent usage](coding-agent-usage.md#optional-rules-and-other-agents).
`gograph hook --agent claude|codex|opencode|agy` applies the navigation rules
(symbol searches, region reads, reasons on Go text searches) to each agent's
shell tool, adds the editing rules only with `--deny-go-writes` /
`--require-session`, and `gograph hook --help` prints each agent's
registration.

### Claude Code (CLI) — Per-Project Registration

Because Claude Code isolates tools per-project, you must explicitly add `gograph` to each repository:

```bash
claude mcp add gograph -- gograph mcp .
```

The registration above uses the safe default: refreshed graphs remain in
memory. To make successful refreshes available to later CLI/server processes,
register `gograph mcp . --persist-refresh` instead. This overwrites the latest
`.gograph/graph.json` and nine reports, does not update `.gitignore`, and is not
a per-branch cache. Reports are replaced first and `graph.json` is replaced
last as the publication marker. Same-directory replacement is atomic on
Unix-like systems but is not guaranteed atomic by Go on non-Unix platforms;
the whole ten-file bundle is not one atomic transaction, and `.artifacts.lock`
remains as separate operational state. Publication failures during tool-triggered refreshes are
returned to the MCP tool and retried on a later refresh-capable call; failure
to publish a required startup auto-build prevents the server from starting.

To keep the tool listing small, register `gograph mcp . --tools core`: the
server lists 18 core tools plus `gograph_call`, which lists, describes and runs
the other tools (about a third of the default `tools/list` payload). Calls
through `gograph_call` use the tools' own handlers, so results are the same.
`--tools read-only` offers 15 analysis tools only, without sessions or writes to
the repository.

**How it works:**
- Claude Code records the MCP server entry in your home configuration (`~/.claude.json`) and scopes it to the current project directory.
- The `.` in `gograph mcp .` tells the server to index whatever specific folder Claude Code is currently operating in.
- **You must run this command once for each Go project repository** you wish to use it in. This prevents your agent from accidentally querying index databases from other projects!

## Query contracts and upgrades

When unrelated directories block precise builds, use
`gograph build . --precise --exclude-dirs=legacy,examples/broken` and add the same
flag to the registered `gograph mcp` startup command. Restart the server afterward.
See [directory exclusions](build-selection.md) for selection and dependency limits.
For symlinked skills, v1.7.2+ supports `--exclude-dirs=.claude/skills`: the
excluded directory must be real, and its directory links are masked during
precise loading without following their targets. Linked Go inputs and metadata
remain errors. Restart the MCP server with the matching exclusion.

Common row-list tools now return bounded `gograph.results.v1` pages with
`total`, `returned`, `truncated`, and `next_cursor`. Default limit is 100,
maximum 200, with a 16 KiB native budget; follow the cursor on the same snapshot
and filters to finish a census. Routes and SQL retain their specialized pages.
Graph changes invalidate cursors; restart the census rather than reuse an offset.
Do not combine pagination with Mermaid or files-only mode.

Repository impact labels exact/possible paths; `exact_only=true` excludes
uncertain evidence. Explain returns ambiguity candidates instead of choosing
a same-named symbol. Changes reports declaration-level new/modified/deleted/
excluded/unknown status and complete/partial/cannot_evaluate evaluation, reusing
recorded build selection and detecting current module ownership and source races.
MCP results are compact JSON text sent once, without `structuredContent`;
provenance is in `_meta.gograph_graph_state`. See the
[shared query contracts](query-contracts.md) before writing a machine gate.

Workspace HTTP base mappings are explicit `http_clients` configuration, not
runtime environment lookup. Workspace query retains unresolved diagnostics;
request construction alone is possible evidence. See the
[workspace guide](workspaces.md#dynamic-http-url-bases).

MCP queries pin immutable graph/state snapshots; refresh is serialized and
derived indexes are retained per current fingerprint. Cancellation is cooperative
and reaches Go loading and pre-publication checks, not rollback of a started commit.
After installing a replacement binary, **restart the running MCP server** and
check `gograph_capabilities.version`. Existing processes do not hot-reload tool
schemas. Rebuild old repository graphs for the new declaration/build-selection
and HTTP facts, then rebuild workspace overlays.
