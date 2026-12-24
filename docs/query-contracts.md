# Query contracts for CLI and MCP

## File-qualified selectors

`path/to/file.go:Name` and `path/to/file.go:Receiver.Method` select indexed
declarations, as do the import-qualified forms printed by an ambiguous `source`
answer. CLI and MCP support them in query, node, source, context, callers,
callees, impact, path, explain, explore, plan, review, risk, identity, fields,
interfaces, implementers, mocks, tests (direct and transitive), and coverage.
`file.go:Name` selects only a function, type, variable or constant, never a
method, so the selector printed for a function stays unique when the same file
declares a method with that name; a bare name that matches only methods returns
a hint naming the `file.go:Receiver.Method` selectors. `source` prefers a
case-sensitive name match (`SymbolIdentity` versus `symbolIdentity`); when the
only match differs in letter case it prints a `// note:` line saying so. A bare
file selector (`path/to/file.go` or a unique base name) in `plan` plans every
declaration in that file; `tests <test helper>` with `--format` (MCP
`select=true`) selects the tests that reach a non-test function in a `_test.go`
file.

The receiver may also be written `(*Receiver).Method` or `(Receiver).Method`.
A selector without a directory (`provider_hooks.go:Manager.Run`) matches by
file name alone; when several packages have that file name, the answer is the
usual ambiguity list of full selectors. A file selector that matches nothing
prints the selectors that exist for that name (a method written without its
receiver gets `file.go:Receiver.Method`), or says that no indexed file matches;
`plan`, `review`, `explain`, `context`, `tests`, `source`, `callers`, `callees`
and `impact` all print that hint. Any other selector that matches nothing in `source` (CLI and MCP) gets
up to five "did you mean" selectors: the same
name under another receiver or package, another letter case, then close
spellings. An empty `callers`/`callees` answer says when no indexed declaration
matches the name, with the same suggestions, so a typo is not read as "no
callers". `pkg.Name` selects package-level symbols only; methods are
`pkg.Receiver.Method` or `Receiver.Method`.

Package-path selectors accept the full import path or the repository-relative
directory: `internal/client::Run`, `internal/client.Run` and
`example.com/m/internal/client::Run` select the same function, and
`internal/client::Manager.Run` a method. A shorter path matches whole trailing
path segments only: `client::Manager.Run` matches the last segment, and
`ernal/client::Run` matches nothing.

File selectors and IDs find callers, callees and tests on AST graphs as well
as precise ones. An AST graph records calls by name, so callers match an
unresolved call when its called identifier equals the symbol's name and, for a
function, the call is unqualified in the same package or goes through the name
the calling file imports the package under; for a method, through a receiver
expression that is not an import name. A chained call such as
`NewSnapshot(g).Untested()` needs `--precise`. `callers` and `callees` select
exact spellings first, so `search.Callers` never also selects `CallersDepth`;
`callers` matches whole identifiers of names outside the repository
(`json.Marshal` is not `json.MarshalIndent`), and `callees` falls back to a
substring match only for a name that matches nothing exactly.

`path` accepts a file, package-path or ID selector at either end: the walk
starts from, or ends at, that one declaration, and on AST graphs the
destination is matched with the same per-declaration rule as `callers`, so a
same-named function in another package does not stand in for it. Unresolved
method calls carry `qualifier_type`, the lexically known type of the receiver
root (`x` in `x.f.M()`), or the spelled type of a method called directly on
`T{}`, `&T{}`, `new(T)` or `x.(T)` (whose raw callee is the bare method name);
AST matching for callers, path, tests, plan, review and coverage follows it
through struct fields and drops a target whose receiver is a different type
that declares the method itself or has no embedded types, or a type of a
package outside the graph (such as `bytes.Buffer`). Unknown or interface types
keep the call a candidate.

Named limits: embeds, constructors, literals, returnusage, mutate and
endpoint reject file-qualified selectors. Their relationship records use
lexical names and cannot reliably bind that file's declaration; use the
documented name/type/field/route form. `usages` supports file-qualified variables
and constants, but returns a named limit for file-qualified types because type
references are lexical. This avoids presenting an empty answer as a complete
identity-based census. These limits also appear in capabilities.

Package selectors (focus, public, imports, deps, dependents, globals; globals
and fixtures take a package name or a path such as `internal/app`), route/SQL
filters, and lexical filters (envs, concurrency `[term]`, errors, errorflow/trace, flow,
httpcalls) are not declaration selectors. The external `doc` command accepts
Go import/symbol syntax, not repository file selectors. Workspace selectors
use their separate member-and-stable-ID contract.

## Fields, routes and file lists

`query TokenTTLSecs` includes declared struct fields. `query --no-tests`
excludes rows in `_test.go` files before pagination; MCP uses `no_tests=true`.
`mutate Type.Field` in a precise graph recovers the type of assigned fields on
returned values. AST-only type inference remains limited for those values.
Known fields with no indexed mutation sites return a `mutation-resolution limit`
row, not empty success. Arbitrary pointer-argument writes (including database
Scan), aliases and reflective effects are not resolved. Capabilities expose this
boundary as `mutation_resolution`; no indexed mutation is not proof of immutability.

Route registrations with unresolved paths remain visible with an explicit
diagnostic. AST analysis resolves local constants and concatenations; precise
analysis resolves cross-file and imported constants. ServeMux method patterns
such as `"GET " + AdminPath` report the method separately from the path.
Runtime path expressions remain unresolved; analysis executes no target code.

`tests SYMBOL --transitive --files-only` prints each returned file once, sorted,
without test names or call paths. MCP's transitive report retains the same file
set across its pages. Missing or ambiguous selectors are refused in files-only
mode, so an empty list does not hide a selector error. Without `--files-only`,
transitive results are paged (50 tests by default, nearest first) with a summary
of every reaching test; `--files-only` is not paged.

## Freshness check context

Graph-state output and capabilities include `freshness_context`. CLI compares
the saved graph to the querying process's effective Go context. Query commands
accept `--tags=a,b` to name the tags; without `--tags` and without `-tags` in
GOFLAGS, the CLI uses the tags the graph was built with, so a graph built with
`--tags=integration` is current for plain `gograph source X`. Tags given by
`--tags` or GOFLAGS that differ from the recorded ones are stale (fail-closed).
`stale` and `gate` without `--tags` follow the same rule. MCP uses its startup
context and explicit startup tags when supplied. Recorded directory exclusions
remain in force. No environment values are printed. MCP refreshes in its chosen
startup context.

CLI and MCP share search implementations. CLI normally reads the persisted
repository graph; MCP refreshes before source-analysis queries. Compare results
from the same graph content and filters when testing parity. A running MCP
process does not load a replacement binary: restart it after upgrading and
check the `version` returned by `gograph_capabilities`.

## Function-value calls

On precise graphs, a call edge with `resolution: "func_value"` is a call
through a function value (a func-typed field, variable or parameter). It has
no `callee_symbol_id` and is never matched to a declaration by name in
`callers`, `impact`, `tests`, `coverage` or `plan`; the functions stored in
that value are recorded as references where they are assigned.

## Inactive declarations and nested modules

Declarations of files the build context's constraints exclude are stored in
the graph's `inactive_files` (path, package, digest, constraint, symbols).
`query` rows for them carry `resolution_status: "inactive"` and a detail that
names the constraint; `source` prints them with an `inactive: <constraint>`
header. They are never returned by `callers`, `callees`, `tests`, `impact`,
`plan` or `review`. `stale` JSON lists changed inactive files in
`inactive_files_changed`, apart from `changed_files`. `build.nested_modules`
lists nested modules with Go files that the graph does not contain.

## Git revisions

The global CLI `--rev <ref>` resolves `ref` to a full commit ID with
`git rev-parse --verify <ref>^{commit}` (refs are validated like baseline refs)
and answers from `<user cache>/gograph/revs/<repository>/<commit>/` (or
`.gograph/revs/<commit>/` with `GOGRAPH_REVS_DIR=off`), the project's `git archive`
tree at that commit with its own graph, stored as `.gograph/graph.json.gz`. Paths, selectors and JSON envelopes are the
same as for the working tree; `graph_state` describes the revision graph, which
is current unless its files were edited. The graph uses the working graph's
recorded build tags and exclusions unless `--tags` or `GOFLAGS -tags` select
others. `--rev` is refused by commands that build, serve or compare with the
working tree (`build`, `mcp`, `stale`, `workspace`, `--uncommitted`, `--since`).
MCP has no per-call revision.

A CLI query uses the revision graph that passed its freshness check. The reader streams the compressed JSON and enforces the artifact limit on both the stored and expanded graph. For a deleted declaration, CLI review and test selection can use the base revision to recover former callers and tests. They inherit the working graph’s build context.

A CLI query answers from the nearest directory with `go.mod` or `.git`. When
that is a parent of the working directory, text output names it on stderr;
`--json` keeps stderr empty. `--root <dir>` (MCP `root`) selects exactly one
project and never falls back to a parent. `--timings` adds phase lines to stderr
only; it never changes stdout.

`gograph tests A B --format go-test` and MCP `gograph_tests` with `select=true`
and `symbols` return the same `gograph.test_selection.v1`: `roots` holds the test
count of each symbol, and unresolved names are in `unselected` with status
`partial`. The call fails only when no name resolves.

In `gograph.test_selection.v1`, `status` is `complete` when every declaration
was found and every call gograph can follow was followed. It is `partial` when a
declaration is in `unselected`, or when `unfollowed` names, at a place unselected
tests reach, outside code that may call a changed method itself, or a call
through a type parameter whose type arguments are not all known because a
package or test does not type-check (`kind` is `generic`).
`unfollowed_notes` lists vaguer places (reflection, callbacks
registered in a package-level variable, templates known only at run
time, outside calls that reach a caller of the change) and leaves the status as
it is; `unfollowed_places` counts them. Both lists are always present. A machine
gate that must not miss a test should require `complete` and
`unfollowed_places == 0`. The status does not change the exit code.

A CLI graph query whose persisted graph is stale for the same build context
rebuilds it once before answering (as `gograph build` would, with the graph's
recorded precision, build tags and excluded directories) and reports that on
stderr, or in the JSON envelope's `warning`. `--no-refresh` or
`GOGRAPH_NO_REFRESH=1` disables it. It never runs for `--rev`, for a different
build context, when another caller's session refuses writes, or for `stale`,
`stats`, `changes`, `build`, `mcp`, `hook-guard`, `hook`, `session` and the enforcement
commands `gate`, `check` and `boundaries` (which judge the persisted graph;
`gate` still fails closed on a stale one).

## Bounded result lists

These commands share result pagination with their `gograph_<command>` tools:

`query`, `focus`, `node`, `callers`, `callees`, `implementers`, `mocks`,
`fields`, `envs`, `interfaces`, `concurrency`, `dependents`, `public`,
`embeds`, `imports`, `impact`, `errors`, `httpcalls`, `mutate`, `constructors`,
`usages`, `returnusage`, `literals`, `schema`, `globals`, `fixtures`, `orphans`,
and `boundaries`.

```sh
gograph query Handler --limit 100 --json
gograph query Handler --cursor '<next_cursor>' --json
```

The MCP equivalents use `limit` and `cursor`. Default limit is 100; valid
limits are 1–200. The native page budget is 16 KiB. The byte budget may return
fewer rows than the requested limit.

Every page has `command`, `status`, `limit`, `offset`, `count`, `total`,
`returned`, `truncated`, `next_cursor`, and `results`. `count` equals
`returned`, not `total`. Empty pages contain an empty result array and all
pagination fields. The last page has `truncated=false` and an empty cursor.
Never interpret a single page as a complete census without checking these fields.

MCP sends the native `gograph.results.v1` page once, as compact JSON text. CLI
`--json` retains its standard envelope and result array, exposing the same
pagination fields directly. Equivalent CLI and MCP queries can exchange cursors.
CLI text prints the page and a continuation instruction. `--files-only` remains
a complete deduplicated file census; it is not a dump of every result row.
Do not combine row pagination with `--files-only` or `--mermaid`.

Cursors bind to the graph build (its generation time and build metadata), the
command, and every filtered row. They are not reusable offsets. A rebuilt graph
or a changed result rejects an old cursor with
restart guidance. Changing page size is allowed. No result cell is silently
shortened: an individual oversized row is refused with narrowing/source guidance.

`routes` and `sql` retain their specialized `gograph.routes.v1` and
`gograph.sql.v1` pages and 64 KiB native budgets. Their cursors also bind to
the graph snapshot and normalized filters. Other specialized commands retain
their documented schemas and limits; they do not implicitly gain these flags.

## Identity, certainty, and changes

`impact` returns canonical `stable_id` and `resolution_status` (`exact` or
`possible`). Default repository impact conservatively includes possible paths,
but labels them; `--exact-only` / MCP `exact_only=true` excludes any path that
depends on possible evidence. An independent all-exact path can establish an
exact result. Resolved call identities never fall back to another symbol's
matching display name. Mermaid uses dotted edges for possible paths and does
not silently stop at 20 hops. Workspace traversal retains its separate,
exact-by-default `--include-possible` policy.

`explain` uses `gograph.explain.v1`. Ambiguous names return `status=ambiguous`
and sorted `candidates`; no arbitrary candidate gets a narrative. Select a
canonical identity to disambiguate. Supporting SQL/environment/concurrency facts
must match the selected declaration's file and range. Resolved call/test targets
take precedence over raw names; unresolved references require a unique lexical
package/import match. Ambiguous references and dynamic route factories are not
presented as established handler relationships.

`changes` uses `gograph.changes.v1`. It compares declaration fingerprints,
including function bodies, and ignores formatting/comment-only changes to a
declaration. A changed file does not make every symbol in it modified. Removed
declarations can be detected inside a surviving file. Const-group fingerprints
are conservative because implicit values and `iota` depend on their group.

Statuses are `new`, `modified`, `moved`, `deleted`, `excluded`, or `unknown`.
A declaration whose stable ID left one file and appeared in another is one
`moved` change with `from_file` and `from_line`; it is treated like a modified
declaration. An existing
file no longer selected for analysis is excluded, not deleted. Unsafe paths and
parse failures are diagnostics, not evidence of deletion. Legacy baselines
without declaration digests cannot prove which declarations changed and report
unknown instead. `--git REF` / MCP `git_ref` builds a confined declaration
baseline from the reference without compiling application code.

New graph build metadata records platform/compiler/CGO selection and effective
build/tool/release tags, without serializing filesystem authority. Both modes
reuse that selection instead of silently inheriting a different `GOFLAGS`.
An older persisted baseline without selection metadata is explicitly partial.
Current module ownership is rediscovered: changing a module path or introducing
a nested module can produce removed/added identities even when Go source bytes
are unchanged. `package_name` distinguishes external-test and renamed-package
declarations. Repeated `init`/blank declarations are retained, and changing
their initialization order is reported. A source/selection race invalidates
the comparison instead of publishing a mixed-snapshot change list.

Aggregate evaluation is `complete`, `partial`, or `cannot_evaluate`. CLI exits
2 for an incomplete evaluation; MCP exposes the same evaluation and diagnostics
in its native result. Do not treat incomplete output as a clean change census.
Git comparisons parse only changed files of the old revision.
Change-based impact refuses incomplete comparisons. `--uncommitted` consumers
use the same declaration comparison against `HEAD`, including untracked selected
Go files, instead of matching Git hunk lines to old symbol ranges. Nested analysis
roots do not include sibling repositories' changes.

Current-graph traversal cannot reconstruct historical callers of deleted
declarations. Impact and other traversal consumers explicitly refuse such
selections, ambiguous identities, and new declarations absent from the graph
(one exception: a test helper declared in a package's own tests and in its
external `_test` package shares a stable ID; traversal covers both and review
says so);
they do not report an empty successful result. Use `changes --git REF` to inspect
the complete declaration census. Rebuild before traversing newly added symbols;
rebuilding does not recover historical caller evidence for deletions.

`review --uncommitted` is a scoped exception: it includes the declaration census
from `changes --git HEAD` and, for each deleted declaration, its former callers
(for constants and variables on a precise graph, the functions that referenced
them), what became of each caller (`changed`, `deleted`, `unchanged`) and its
former tests, read from the HEAD graph (a cached `--rev` tree; MCP uses its
baseline builder). When that graph is unavailable it says so and states that
historical callers, tests and risk are not evaluated. Surviving declarations retain their
normal current-graph review. Incomplete comparisons still fail.

Blank-identifier declarations do not bind addressable symbols. Uncommitted
plan/review omit them from symbol traversal, including repeated interface
assertions such as `var _ I = (*T)(nil)`. Review retains their declaration
evidence and states that limit. The complete changes census still includes new,
modified, and deleted blanks; named identity and deletion refusals stay binding.

## Package constant references

Precise indexing records resolved package-level variables and constants in
comparisons, switch cases, composite values, and function arguments. `usages`
accepts their name, package-qualified name, stable ID, or supported file selector.
Broad `query` includes the same reference evidence as `usage` rows with stable
identity and source location. Typed enum-like constants remain distinct from
local shadows. AST-only builds do not claim these type-resolved references. `errorflow <Name>` lists the functions that reference such a constant or variable as reference sites and path starts.

## HTTP extraction and workspace resolution

See [dynamic HTTP URL bases](workspaces.md#dynamic-http-url-bases) for the shared
HTTP extraction and workspace-resolution contract: explicit lexical-base
mappings, static suffixes, scope-isolated service ownership, possible-only request
construction, filtered `http_unresolved` query diagnostics, and verified status
counts. Unresolved evidence never participates in traversal. Member graphs need
`net_http_v2` extraction facts and overlays use `http-contract-v2`.

## Request snapshots and cancellation


MCP serializes graph refresh/publication, not independent query execution.
Each query retains its selected immutable graph and graph-state provenance
throughout the request. Refreshing another request cannot change that identity.
Cancellation reaches Go build-context resolution, package loading, and checks
between parsing/enrichment stages. Long non-context-aware phases finish before
their next check; cancellation is cooperative, not an immediate memory kill.

Canceled build work is not adopted as a successful degraded graph. Artifact
publication checks cancellation while acquiring its lock and before committing
staged artifacts. Once a commit starts, its artifact set finishes; cancellation
does not promise rollback of an operation already committing.

SQL classification, sorted routes, reverse call adjacency, and test attribution
indexes are reused within an immutable query snapshot. The server retains its
current fingerprint's indexes; in-flight queries may temporarily retain an
older snapshot. This is not a persistent multi-branch cache or an unbounded
query-result memo table.

Workspace loads cache only successful deterministic-overlay verification
receipts, in a fixed 16-entry cache. Every load still verifies current member
source paths, freshness, module ownership, and artifact bytes. A cache hit
cannot authorize a stale, substituted, or unsafe member.


## Source and context reads

CLI `source SYMBOL --json` and `context SYMBOL --json` retain their existing
version-1 CLI envelopes. MCP `gograph_source` returns the source text and
`gograph_context` returns its context JSON (`node`, `nodes`, `source`, `role`,
callers, callees, tests), each once and without `structuredContent`. A refused
read has MCP `isError: true` and the reason as its text. A missing context is a
named refusal on both transports, not a successful empty object. A partial
context retains its node evidence and carries `source_error`.

Source selection refuses ambiguity and lists candidate identities and locations;
select a fully qualified identity to disambiguate. Source reads retain the
regular, repository-confined .go-file boundary. Missing files, unsafe paths,
and invalid indexed line ranges are explicit refusals. The complete source block
has a 65536-byte budget; an oversized block is refused with its actual byte size
and the limit, never truncated. AST precision can serve source; precise analysis
is not required. Metadata or precision alone never proves that source is readable.

`concurrency --locks FUNCTION` (MCP `gograph_concurrency` with `function`) uses
the same declaration selection and refuses ambiguity, non-function symbols and
files changed since the build. It parses the body at query time and reports each
`Lock`/`RLock`/`TryLock`/`TryRLock`, and each call to a one-level indexed lock
helper (a function locking a mutex passed as `&x`, or a method locking a field
of its receiver, without deferring its own unlock; `via` names the helper),
with `release` = `unlock` (with `unlock_lines`; an unlock helper counts),
`deferred` (held until return) or `none`, and the calls lexically inside the
span, except calls that follow a matching unlock in the same block or case
clause. MCP returns the text form; CLI `--json` returns the report object in
the version-1 envelope, with `count` = number of locks. MCP rejects `term`
together with `function`.

CLI and MCP graph state include additive `read_diagnostic` when a read refuses
or a context's indexed node cannot supply source. This reports the finding that
an indexed symbol could not be read without mislabeling analysis precision or
freshness. It is scoped to that request, not a claim that every indexed source
file was audited. Non-read tools retain their existing schemas and behavior.

After upgrading, restart MCP servers and check `gograph_capabilities.version`.
Consumers that read `structuredContent` must parse the JSON text instead; the
refusal reason is also in `_meta.gograph_graph_state.read_diagnostic`.
