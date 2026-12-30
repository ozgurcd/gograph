# Release Notes

## v1.7.45 — 2026-12-30

**The index takes a quarter of the space**

- `.gograph/graph.json` stores repeated names once and keeps its flow records compressed. On a project with 4,000 Go files it shrinks from 824 MB to 185 MB, on Hugo from 70 MB to 19 MB. Large projects reach the size limit of 1 GiB (`--max-artifact-size`) much later.
- Reading and writing it is faster: on the project above a precise build takes 19 s instead of 22 s, and `callers` 1.4 s instead of 1.7 s with 15% less memory. The answers are the same.
- Indexes of earlier versions stay readable; the next build that writes one uses the new form. After going back to v1.7.44 or earlier, run `gograph build .` once.
- If a script of yours reads `graph.json` itself: `calls`, `test_edges`, `field_uses`, `variable_uses` and `flow_functions` have another form. It is an internal format; use the `--json` output of the commands.

## v1.7.44 — 2026-12-30

**`flow` needs a tenth of the memory**

- Measured on macOS against v1.7.43, on a project with 4,000 Go files:

  | Command | v1.7.43 | Now |
  | --- | --- | --- |
  | `flow --no-tests` | 3.9 GB, 44 s | 0.24 GB, 12 s |
  | `flow` | 5.1 GB, 47 s | 0.52 GB, 18 s |
  | `flow --no-tests` on Hugo | 0.19 GB, 0.7 s | 0.05 GB, 0.6 s |

- An analysis that completes finds the same as before. For a few findings it shows a shorter path.
- An analysis that runs out of its budget finds more. The sources now share the budget and each gets its shortest paths first; before, the budget went to whatever was reached first. On the project above `flow --no-tests` reports 14,880 findings instead of 5,269, among them every one of medium confidence that v1.7.43 reports. Some long paths of low confidence are no longer reached: raise `--max-work` for those.
- `completeness.work` counts differently: a completed analysis needs a twentieth or less of the steps it needed before, so the default budget (`max_work`) is now a quarter of what it was. Adjust a `--max-work` of your own.
- MCP `gograph_flow` lists the 100 most severe findings instead of all; `limit` changes that and `count` is still the total.

**Less memory for large `--json` answers**

- Every command writes its JSON while it is encoded instead of holding the whole text first.

## v1.7.43 — 2026-12-26

**New: `gograph mcp --tools read-only`**

- Lists 15 analysis tools and nothing else, for clients that must not change the repository: no `gograph_call`, wiki, boundary or session tools, no session records and no saved refreshes. Any other tool is refused, and so is `--persist-refresh`. Linked worktrees follow the same limits.
- `session_id` is refused in this mode. `intention` is accepted and ignored.
- It limits which tools a client can call. It is not an operating-system sandbox: the Go toolchain, its caches and its network access work as before.
- `--tools all` (the default) and `--tools core` have not changed. Contributed by @mcpdev80.

## v1.7.42 — 2026-12-25

**NEW OPTION, FOR EVERY COMMAND: `--optimize speed|balanced|memory`**

Coding agents: use this instead of running gograph less, or giving up `--precise`, when memory or time is short.

- `gograph build . --precise --optimize=memory`: the machine is short of memory, a build was killed, or several agents work at once. Least memory, two to three times the processor time.
- `gograph build . --precise --optimize=speed`: memory is plentiful. Fastest, up to twice the memory of the default.
- `--optimize=balanced` is the default and needs no flag. It already uses about 80% less memory than v1.7.41 for a precise build.
- `export GOGRAPH_OPTIMIZE=memory` sets it once for every command, automatic rebuild and `gograph mcp` server.

The graph and every answer are the same in all three modes. `--memory-mode` takes the same names; `standard`, `low` and `--max-memory` still work. More: `gograph help memory`.

**A build may now wait for another**

- At most two type-checked analyses of large projects (300 Go files or more) run at a time on one machine. Another one prints that it waits: it is not stuck, do not kill or repeat it. `GOGRAPH_MAX_BUILDS` changes the number; 0 removes the limit.

**Less memory**

- Precise builds hold one package at a time instead of the whole program. Peak memory of a full precise build, against v1.7.41, on macOS with 18 processors:

  | Project | v1.7.41 | `speed` | `balanced` (default) | `memory` |
  | --- | --- | --- | --- | --- |
  | cobra | 0.6 GB | 0.15 GB | 0.13 GB | 0.09 GB |
  | Hugo | 5.5 GB | 1.0 GB | 0.7 GB | 0.5 GB |
  | 3,700 Go files, one package with 27 MB of source | 7.5 to 8.9 GB | 2.3 GB | 1.3 GB | 0.9 GB |

  The default is also faster: the largest project takes 17 s instead of 24 s. The largest package decides the peak, because Go checks a package as a whole. The test functions of a package with more than 4 MB of tests are checked some files at a time.
- Queries read less of the index and copy less of it. On the index of the largest project (760 MB) `callers`, `plan`, `review`, `tests` and the others need 0.1 to 0.5 GB instead of 1.7 GB, `gograph mcp` 0.5 GB instead of 2.7 GB, and `flow`, the largest, 3.1 GB instead of 10 GB.
- The functions of dependencies are no longer type-checked, only their declarations. An error inside a function of a dependency therefore no longer turns a precise build into a fallback. Errors anywhere in the repository still do.

**Repeatable answers**

- Precise builds of a repository that uses cgo could differ from run to run in a few test calls. They no longer do.
- `coupling` and `flow` list equal results in the same order every time.

## v1.7.41 — 2026-12-25

**Methods passed as values**

- On precise graphs, test files recorded the wrong target for a method passed to a repository function: in `r.Use(m.Handler)`, `m.Handler` pointed at `Use`. `tests`, `impact`, `plan` and `review` therefore missed the method, and `callers Use` listed the value as a second call. The value now has its own target. Tests that install middleware or callbacks this way are selected, as `exact`.
- Values in a table a `range` loop reads (`for _, c := range []T{{F: m.Handler}}`) and in a literal used directly (`T{F: m.Handler}.Run()`) are followed too.
- A method value of an interface (`r.Use(d.Do)`) is a `possible` use of `Do` on every repository type that implements the interface, and no longer matches a same-named method of another type.
- The first query after an upgrade rebuilds an index whose analysis is older, and says so on stderr. Before, an unchanged repository kept the old index until the next edit. `--no-refresh` turns this off.

**Calls in generic code**

- On precise graphs, a method call on a type parameter (`v.Render(x)` with `v` of type `V`), or on an interface that uses one (`interface{ Render(T) string }`), reaches the methods of every type argument the repository and its tests use, also through aliases and through generic code that uses other generic code. Before, it had only the types that production code itself ran, and one of them counted as `exact`. These calls are `possible` now.
- A type that fits a constraint but is never a type argument is not a target. If a package or test does not type-check, type arguments may be unknown: the selection is then `partial` and names the call.
- An interface call also reaches the generic types that implement the interface, the unexported types that only tests put in it, and the fakes declared in test files.
- A generic function passed as a value with its type argument (`Convert(s, parse[int])`) counts as used, and a direct call on a type whose type argument comes from a package (`Named[pkg.Item]`) keeps its target.
- `tests`, `callers`, `impact`, `plan` and `review` all use these calls.

**Methods called by templates**

- On precise graphs, test selection follows `text/template` and `html/template`. When the text is a constant in the Go code, a method it names (`{{.UseLine}}`) selects the tests that reach the text. The text and the data are traced through parameters, results, fields and variables, and a method counts only on the types the template can receive.
- These tests are `possible`: which names a template evaluates depends on its data. `--exact-only` leaves them out, and a template call counts as one call for `--max-depth`. A method named in a widely used template, such as a command's usage text, can select many tests.
- Only `tests` selections and `tests --transitive` follow templates. `impact`, `callers`, `plan`, `review` and `untested` do not yet.

**Changed variables and constants**

- On precise graphs, a variable, constant or type made from a changed variable or constant passes on its own users: with `var matcher = regexp.MustCompile(pattern)`, a change of `pattern` selects the tests that reach `matcher`. Before, such a change selected nothing, or only the tests of the functions that read the constant itself.
- A use in one of several same-named methods of a file is no longer lost.

**Callbacks kept in package-level variables**

- On precise graphs, test selection follows a function kept in a package-level variable, such as a list or map that `init` functions add to: the tests that reach the place calling it are selected for what it calls, as `possible`. A list that many tests run through, such as the one holding the template functions of Hugo, can select many tests. `--exact-only` leaves them out. `impact`, `callers`, `plan`, `review` and `untested` do not follow these calls yet.

**Tests of deleted functions**

- `tests --uncommitted` and `tests --since` select the tests that reached a deleted function in the compared revision, as documented. They selected none before, with status `complete`.

**Calls gograph cannot follow**

- A test selection no longer reads as simply `complete` when a test may be missing. If outside code known by name may call a changed method itself (`fmt.Fprint` calling `String`, `json.Marshal` calling `MarshalJSON`) and an unselected test reaches that place, the status is `partial` and `unfollowed` names the method, the reason and the place.
- Vaguer cases keep the status and are listed in the new JSON field `unfollowed_notes`, counted by `unfollowed_places`: reflection, templates known only at run time, and outside code that may reach the change only through one of its callers. The text report then says `complete for the calls gograph can follow; N places could not be followed`.
- Scripts and MCP clients that compare `status` with `complete` will see `partial` more often. No exit code changes. `--format go-test` prints only commands on stdout; warnings and notes go to stderr.
- The text report lists the `exact` and the `possible` tests of each package, and JSON has both counts per package. `--package` also subtracts the benchmarks it drops from the totals.
- `impact`, `callers`, `plan` and `review` do not report these places yet.

**Calls matched by name only**

- On precise graphs, deferred and `go` calls are resolved like any other call. They were matched by name before.
- A call is matched with a declaration only in the exact case, so `string(x)` is no call of a method `String`. On precise graphs `len(x)` or `close(ch)` is never a call of a method with that name.
- In tests, a call of a method outside the repository, and a call through an interface that no repository type implements, is no longer matched with a repository method of the same name. Selections, `callers`, `impact`, `plan` and `review` lose such false links.

## v1.7.40 — 2026-12-23

**Choose the project, the size limit and see where time goes**

- `--root <dir>` runs any command in exactly that project. The directory itself must hold `go.mod` or `.git`; gograph does not search its parents. Other relative paths resolve from it.
- A text query answered from the project of a parent directory now names that project on stderr. `--json` output and its empty stderr are unchanged.
- `--max-artifact-size <size>` sets the largest `graph.json` for one command or MCP server, from 1 MiB to 8 GiB. It overrides `GOGRAPH_MAX_ARTIFACT_BYTES`. The size error names both settings.
- `--timings` reports the project root, the index size and each phase on stderr. A phase is printed when it starts, so a command stopped by a timeout shows where it was.

**Select tests for several symbols at once**

- `gograph tests A B C --format go-test` loads the graph once and prints one merged selection. MCP: `gograph_tests` with `select=true` and `symbols`. JSON `roots` counts the tests of each symbol. A symbol that does not resolve is listed under `unselected` and makes the selection `partial`; the command fails only when none resolves.

**Faster flow analysis and freshness checks**

- The freshness check that runs before every query reads files in parallel (at most 8 at a time), and `gograph stale` runs it once instead of twice. On a 440 MB index of about 3,600 Go files on an Apple silicon Mac, `stale` went from 1.38 s to 0.39 s, and `callers`, `source` and `plan` became 11 to 20 percent faster. Results are unchanged.
- `gograph flow` does less repeated work. Findings are unchanged. On gograph's own precise index (41 MB) it went from 11.0 s to 4.6 s, and peak memory from 986 MB to 799 MB.

## v1.7.39 — 2026-12-17

**Queries read only what they need**

- `graph.meta.json` now records where each part of `graph.json` lies. `source`, `query`, `strings`, `node`, `callers`, `callees`, `impact`, `usages`, `plan`, `context`, `explore`, `tests` and `review` decode only the parts they need, and `stale` reads only `graph.meta.json`. Answers are unchanged.
- `graph.symbols.json`, added in v1.7.38, is no longer needed. The next build that writes a graph removes it.
- Run `gograph build .` once, with the `--precise` and `--tags` you normally use, to add the positions to an index built by an earlier version. An unchanged graph is not rebuilt. Until then queries work as before, only slower.

**Less work per query**

- `impact`, `plan` and `review` look up call targets in an index instead of comparing each one with every declaration.
- `review`, `tests --uncommitted`, `tests --since` and `changes --git` parse the old version of changed files only, not of the whole repository. A syntax error in an unchanged file of the old revision no longer fails the comparison.
- Paged lists no longer hash the whole graph on every call, in the CLI and MCP. A cursor still stops working after a rebuild or when the selected rows change. Cursors issued by an earlier version must be restarted.

Medians of three runs on a precise index of about 1,950 Go files (294 MB `graph.json`) on Linux amd64 with Go 1.27.5. `source` was already fast and is unchanged.

| Command | v1.7.38 | Updated | Peak memory |
|---|---:|---:|---:|
| `stale` | 1.20 s | 0.37 s | 494 → 23 MB |
| `node <symbol>` | 2.09 s | 0.29 s | 697 → 78 MB |
| `strings <text>` | 2.10 s | 0.50 s | 715 → 81 MB |
| `query <symbol>` | 1.99 s | 0.70 s | 710 → 446 MB |
| `callers <symbol>` | 1.92 s | 0.64 s | 706 → 444 MB |
| `usages <symbol>` | 1.86 s | 1.22 s | 701 → 480 MB |
| `context <symbol>` | 1.97 s | 1.46 s | 505 → 446 MB |
| `impact <symbol>` | 7.85 s | 0.68 s | 705 → 440 MB |
| `plan <symbol>` | 7.12 s | 0.99 s | 712 → 446 MB |
| `tests --uncommitted` | 8.00 s | 2.17 s | 762 → 485 MB |
| `review --uncommitted` | 15.83 s | 3.90 s | 1208 → 873 MB |

## v1.7.38 — 2026-12-17

**Faster `gograph source`**

- `gograph source` answers from two small files beside `graph.json` instead of decoding the whole graph: the existing `graph.meta.json` and a new `graph.symbols.json` that holds the declarations. A file line range needs only the first. Output, errors and hints are unchanged.
- The full graph is still read for `--package`, `--rev`, a stale graph that is about to be rebuilt, missing or outdated sidecars, and any selector that fails.
- Graphs built by earlier versions gain `graph.symbols.json` at their next rebuild. Run `gograph build . --force` (with the same `--precise` and `--tags`) to add it at once.

Medians of seven runs on this repository (497 Go files, precise index) on Linux amd64 with Go 1.27.5. Larger indexes gain more. Other queries are unchanged.

| Measurement | v1.7.37 | Updated |
|---|---:|---:|
| `source <symbol>` | 203 ms | 65 ms |
| `source <file> --lines 1-40` | 208 ms | 51 ms |
| Peak memory for `source <symbol>` | 93 MiB | 31 MiB |
| Peak memory for `source <file> --lines 1-40` | 92 MiB | 21 MiB |

**Runaway freshness checks fixed**

- Sorting the changed files of a stale graph took quadratic time. In a directory with about two million changed Go files, a query could use a full CPU core for hours. The same check now finishes in about a minute.
- An empty `.git` directory no longer marks a project root, matching Git. Sandboxes can leave one behind as a mount point, and queries below it then scanned every checkout under that directory. A `.git` directory with content, a linked-worktree `.git` file and `go.mod` still mark the root.

## v1.7.37 — 2026-12-13

**Smaller indexes and caches**

- Builds write compact `.gograph/graph.json` with the same fields and all nine Markdown reports. Existing indexes remain readable and switch to compact JSON on the next rewrite. An unchanged build still writes nothing.
- The freshness sidecar keeps only the path, package name and content digest for each active file. Package names let gograph recognize inactive variants without reopening the full graph.
- New shared precise graphs use gzip. Older JSON entries remain readable and count toward the same disk limit. Replacing an entry removes its older copy. Reads enforce the artifact limit on both compressed and expanded data.

**Faster builds and lower memory use**

- CLI, MCP and saved baseline readers stream JSON with Go's `encoding/json/v2`. Workspace builds also stream graph fingerprints. The checkout stays in JSON for compatibility with existing readers and to preserve the distinction between empty arrays and null values.
- Automatic refresh and publication reuse the previous graph while its file identity, size and modification time match. A concurrent replacement triggers a fresh read, even when the size and timestamp match.
- MCP takes build tags from the graph it serves, avoiding a second full decode on the first request. Explicit tags and `GOFLAGS` still take precedence.
- Precise builds share package loading across production and test analysis when possible. Only production packages enter production SSA. Dependency syntax and type-checking maps are released early. Low-memory mode keeps separate loads, and a failed combined load retries production independently.

**Measured on the gograph repository**

Both binaries indexed the same 494 Go files on macOS arm64 with Go 1.27.5. All 27 graph sections matched after excluding the generation timestamp. Timings and peak resident memory are local medians over three runs, or five for CLI queries and `stats`. Results vary by repository and host.

| Measurement | v1.7.36 | Updated |
|---|---:|---:|
| Checkout graph | 61.68 MB | 41.06 MB |
| Freshness sidecar | 113.1 kB | 78.5 kB |
| Shared precise cache entry | 41.06 MB | 4.77 MB |
| Forced precise rebuild with shared cache disabled | 2.82 s | 2.11 s |
| Forced precise rebuild with a shared cache hit | 1.15 s | 0.93 s |
| Unchanged precise build | 0.10 s | 0.10 s |
| CLI symbol query | 310 ms | 270 ms |
| Peak memory for `stats` | 174 MiB | 96 MiB |
| MCP startup through first symbol query | 519 ms | 376 ms |
| Peak memory through first MCP query | 245 MiB | 123 MiB |

**Faster plans, reviews and revision queries**

- CLI and MCP skip the fuzzy search when exact context was requested. Qualified lookups reject unrelated names before normalizing package paths. Caller and callee queries reuse source lines from the last file within each lookup. The next request reads the file again.
- Plans and reviews deduplicate call sites once when checking environment reads across several declarations.
- CLI revision queries use the graph that passed the freshness check. Reviews and test selection reuse the working graph when looking up deleted declarations. Revision and shared caches now use the same streaming gzip decoder with separate limits for compressed and expanded data.

These additional measurements compare the compact-index build above with the same build plus the query changes. Each pair used the same precise index and working tree. Values are medians of three runs. MCP requests used an already running server. The revision was cached.

| Measurement | Before query changes | After query changes |
|---|---:|---:|
| `plan loadGraph --with-context` | 2.43 s | 1.11 s |
| MCP `gograph_plan` with context for `loadGraph` | 2.23 s | 0.91 s |
| `--rev HEAD query loadGraph` | 0.79 s | 0.56 s |
| `tests --uncommitted --format go-test --max-depth 3` | 2.12 s | 1.79 s |
| `review --uncommitted` | 3.20 s | 2.26 s |
| Peak memory for `review --uncommitted` | 400 MiB | 199 MiB |

**Dependency update**

- Updated `github.com/mark3labs/mcp-go` to v1.6.0 to address [GO-2026-6911](https://pkg.go.dev/vuln/GO-2026-6911). The gograph binary uses the server packages and does not import the affected client transport.

## v1.7.36 — 2026-12-11

Changed:

- Release builds use Go 1.27.5. Go 1.27.4 failed the release vulnerability scan on standard-library findings GO-2026-7052, GO-2026-7051, GO-2026-7049, and GO-2026-7038.

## v1.7.35 — 2026-12-11

Changed:

- Whole graph, saved-baseline, validation, MCP-reload, and workspace-overlay JSON reads now reject artifacts larger than 1 GiB before allocation, instead of 512 MiB. `GOGRAPH_MAX_ARTIFACT_BYTES` overrides that ceiling for the process (1 MiB to 8 GiB; sizes match `--max-memory`, for example `2GiB`). An invalid value refuses startup. This ceiling is not the soft `--max-memory` runtime target. A build still reconstructs an oversized previous graph from source.
- On macOS, a fresh graph is no longer reported stale only because the checkout path and its canonical path differ (`/var` and `/private/var`).

## v1.7.34 — 2026-12-05

New:

- `gograph mcp --tools core` lists 17 tools (capabilities, explore, query, source, callers, callees, usages, tests, impact, plan, review, context, and the tools that write: session create/end/cleanup, boundaries_create, wiki) plus `gograph_call`, which lists every other tool with a one-line summary, returns one's description and input schema (`describe=true`), or runs it with its own arguments through its own handler (routing, freshness, sessions and telemetry unchanged). Tool schemas shrink from about 109 KB to about 31 KB of the agent's context. `--tools all` (the default) lists every tool as before; `gograph_capabilities` reports the set as `tool_set`.

Fixed:

- `gograph callers pkg.Name` (and every command that resolves `pkg.Name` or `Recv.Method` against stable IDs) matches whole identifiers: `callers exec.Command` no longer also lists `exec.CommandContext` calls, and `exec.Command` no longer matches a function `Command` of a package whose path merely ends in `exec` (`example.com/myexec`). `--exact` returned both rows too.
- `gograph hotspot`, `summary`, the MCP hotspot tools and the caller counts of `untested` no longer count bare calls with the same name (the builtin `append(...)`, `copy`, `delete`, or a function value) as calls of a method: a bare call can never invoke a method. A method named `append` used to rank with every `append` call in the repository.
- `gograph hotspot` (and `summary`, the wiki and MCP `gograph_hotspot`) no longer counts a dynamic call site with several possible targets for each of them: `err.Error()` used to add one call to every `Error` method, so they filled the top of the ranking. A site with one possible target still counts. `--possible` (MCP `possible`) restores the old counts; a stderr note (MCP `NOTE`, JSON `summary.multi_target_sites_skipped`) says how many sites were left out. Without `--include-tests`, functions declared in `_test.go` files are no longer ranked.
- `gograph concurrency` lists `sync.WaitGroup.Go` calls as goroutine spawns and `TryLock`/`TryRLock` as lock sites (`mutex_lock`, `rwmutex_lock`). Rebuild the index to record them.
- `gograph concurrency --locks <function>` (MCP `function`) reports `TryLock`/`TryRLock` scopes and follows one level of indexed lock helpers: a function that locks a mutex passed as `&x` (`lockContext(ctx, &m.mu)`) or a method that locks a field of its receiver (`m.lock()`), shown as `m.mu.Lock() via lockContext` (JSON `via`), and the matching unlock helpers (`m.unlock()`, deferred or not) as releases. A helper that defers its own unlock takes no lock for the caller.
- `gograph concurrency [term] --no-tests` (MCP `no_tests`) drops sites in `_test.go` files; the flag used to be a usage error.
- `gograph source <selector> --head N` (MCP `gograph_source` `head`) prints the first N lines of each declaration, region or outline and ends with `// head: showing N of M lines; the rest is selector file.go:START-END`, so piping to `head` or `sed -n` is not needed. MCP `gograph_source` also accepts a `file.go:START-END` symbol, as the CLI does; it used to answer "not found".
- `gograph skeleton --file F` (and `--file=F`) is accepted as `skeleton F`, matching the MCP `file` argument.
- The MCP refusal for a root outside the served repository explains that a server started with a fixed path (for example in a user-wide MCP configuration) serves only that repository, and that `gograph mcp` without a path, configured per project, serves the repository it starts in.


## v1.7.33 — 2026-12-02

Fixed:

- `gograph query` and `gograph strings` accept `--package P` (a package name, a repository-relative directory or an import path; MCP `package`) and keep only that package's rows; `--package` used to be an unknown flag. A name declared in several directories keeps all of them and stderr names each; a value that matches no indexed package is refused, a filter that removes every row says how many matching rows lie outside the package, and `--pkg` points at `--package`.
- `gograph query --path FILE|DIR` or `gograph query --package P` without a term lists every declaration in that scope (MCP `gograph_query` with only `package`) instead of failing with a usage error.
- `gograph source <name> --package P` (MCP `package`) picks among same-named declarations; a name not declared there is refused with the files that declare it. `--package` is refused with file selectors and `--lines`.
- `gograph literals <struct> --no-tests` (MCP `no_tests`) drops sites in `_test.go` files; the flag used to be a usage error.
- `gograph callers` and `gograph callees` accept `--max-depth N` as `--depth N`, matching `tests`; it used to be an unknown flag.
- `--rev` trees store their graph as `.gograph/graph.json.gz` instead of `graph.json`. The graph was about 85% of a tree (52 MB of 63 MB on this repository); compressed, a tree takes about a quarter of the space, so several times more revisions fit `GOGRAPH_REVS_MAX` before the least recently used one is evicted. Trees left by earlier versions are compressed the next time a query reads them.
- `gograph changes --git <base> --rev <ref>` compares the two commits: `<base>` is extracted from the checkout instead of the history-less `--rev` tree, where it used to fail with "not a valid object name" (or "exported ref snapshot lacks the base Git object").
- Files of indexed packages that the build context's constraints exclude (another `GOOS`/`GOARCH`, cgo, an unset tag) are indexed as inactive files: `query` lists their declarations labelled `inactive: <constraint>` (JSON `resolution_status: "inactive"`), `query --path x_linux.go` lists a file's declarations, `source Name` prints an inactive declaration when no active one matches, `source x_linux.go:Name` selects one, and an active match notes the other-platform variants of the name. They never join callers, callees, tests or impact; an empty `callers`/`tests` answer for such a name says so and names the platform build. `//go:build ignore` tools and other packages in the same directory stay out. Editing an inactive file makes the graph stale (`stale` lists it; JSON `inactive_files_changed`); graphs built earlier are refreshed once when inactive files exist.
- Nested modules (their own `go.mod`, with Go files) are not indexed, like `go list ./...`, even with a `go.work`. The build now names each one with the commands that index and query it (`gograph build <dir>`, `--path <dir>`), and `source` of a file in one, or a name not found, says so instead of blaming build constraints.
- On precise graphs, calls through func-typed fields, variables and parameters (`d.start()` with `start func() error`) are labelled `func_value` and no longer appear as callers of, or select tests for, a same-named method or function (they used to, even with `--exact` or a file selector, when the receiver was a call result, a range variable or an embedded struct). Such a call is also no longer recorded as a static call of a function sharing the field's name (`r.cfg.Now()` used to resolve to `time.Now`). Static calls inside methods that nothing calls are now resolved as well.
- `gograph review --uncommitted|--since <ref>` (MCP `gograph_review`) lists each deleted declaration with its former callers, what became of each (`changed`, `deleted`, `unchanged`) and its former tests, read from the compared revision's graph (JSON `deleted`); for a constant or variable on a precise graph the former users are the functions that referenced it. It used to say only that historical callers and tests were not evaluated.
- `gograph changes` reports a declaration moved to another file as one `moved` change (`from_file`, `from_line`) instead of a deletion plus an addition; `review` shows it as moved, and plans and test selection treat it like a modified declaration.
- Test selection follows functions stored in a package-level variable's initializer (a registry such as `var checks = []check{{run: doctorSignals}}`): on precise graphs, a test that reaches a function reading the variable now reaches every function stored there, as a possible path naming the variable (`TestChecks -> RunChecks -> checks -> doctorSignals`). `tests doctorSignals` used to find no test.
- Precise field uses (`usages Type.Field`, test selection for field changes) include reads and writes in `_test.go` files; they used to cover production packages only.
- `gograph usages <Type>` (MCP `gograph_usages`) also lists type assertions (`x.(T)`, rows `type_assertion`) and type switch cases (`type_switch`). Rebuild the index to record them.
- `review`, `plan` and `impact --uncommitted`/`--since` accept a changed test helper declared both in a package's tests and in its external `_test` package (the two share one stable ID); they used to refuse with "ambiguous graph identity". Review lists both declarations and says it covers both.
- Publishing a graph (CLI builds, automatic refresh, MCP refresh) now loads the previous graph, computes its baseline and renders and stages the reports before taking the publication lock; the lock is held only to re-check freshness and rename the staged files (about 1.6 s down to 85 ms on this repository), so concurrent publishers no longer time out on large repositories. A timeout now names the lock file and the wait.
- `TestMain(*testing.M)` is no longer emitted or counted as a selected test (`-run '^(TestMain)$'` ran nothing). A change to it, or `gograph tests TestMain`, selects every test of its package.
- A function value inside a call on the right of an assignment (`m.hooks = append(m.hooks, m.history)`) is one caller row instead of two.
- When automatic refresh waited for a concurrent build and reused its graph, the note now says a concurrent build rebuilt it instead of claiming this command rebuilt it; a refresh caused only by files excluded by build constraints says so.
- Literal `t.Run` subtests are indexed (graph `subtests`, nested ones by full path): `gograph query <name>` finds them with their `-run` selector, `query --path x_test.go` lists them, and `gograph tests TestName/sub --format go-test|run` prints the command for that one subtest (`-run '^TestName$/^sub$'`; spaces become `_` as in go test). Rebuild the index to record them.
- `gograph tests --uncommitted|--since <ref> --path F` (MCP `path`) selects tests for the changes in one file or directory only; a path without changes is refused with the list of changed files.
- `gograph tests <symbol>` without `--transitive` says, when no test calls the symbol directly, how many tests reach it through other functions and which command lists them.
- `gograph skeleton a.go b.go` (MCP `files`) prints one block per file, headed by its path; a file that fails makes the command fail naming it.
- `gograph usages <variable or constant>` no longer lists functions whose parameter merely shares the name (`errUnavailable bool` for `ErrUnavailable`), and a type with exactly that spelling is matched case-sensitively in signatures, fields and interface methods (`Use(config int)` is not a use of `Config`).
- `gograph session audit` lists each failed command with its time, arguments and intention (JSON `failed_commands`), and MCP calls are recorded with their arguments in CLI form; they used to be recorded without a selector.
- The `source ... --lines` refusal for a range outside a declaration names a per-declaration selector (`file.go:START-END`).
- Test selection for a type counts functions that convert to it (`T(x)`) or assert it (`x.(T)`, type switch cases) as exact users: `tests <ErrorCodeType>` now selects the tests of a function returning `ErrorCode("x")`, which it used to miss while selecting only tests reached through `err.Error()` dispatch (possible, dropped by `--exact-only`).
- New `check` rule `unbounded_make` (`gograph/checks.json`): reports `make(T, n)` in production code whose size or capacity is not a literal, a package constant, `len()`/`cap()` or arithmetic of those. Rebuild the index to record make calls.
- `gograph impact <symbol> --calls <function>` (MCP `calls`) keeps the functions upstream of the symbol that call the function directly, answering whether any caller chain above a symbol also calls another function, without the 10-hop limit of `callers --depth`.

## v1.7.32 — 2026-12-02

Fixed:

- `gograph godobj` (and the god-object counts in `summary`, `snapshot`, wiki hotspots and MCP `gograph_godobj`) counts methods and outgoing calls per declared type: same-named types in different packages no longer share one count, and pointer-receiver methods are counted (a type with only `*T` methods used to show 0 methods).
- Adding or editing one constant of a grouped `const (...)` block no longer marks its unchanged siblings as modified in `tests --uncommitted`/`--since`, `review` and `changes`. A constant's declaration digest now covers its own spec, the spec it repeats, and its iota index, so inserting an earlier iota sibling still marks the constants whose values shift. Rebuild the index to refresh stored digests.
- `gograph plan path/file.go` (or a unique base name; MCP `gograph_plan`) plans every declaration in that file instead of printing an empty plan.
- `gograph plan Read` and direct `gograph tests <symbol>` attribute tests to the declarations the selector resolves to: a selector that resolves to one declaration lists only tests whose recorded target is that declaration (or an unresolved call that can name it), and `plan` with a name shared by several methods no longer adds tests whose names or targets merely contain the name (`TestStoreRead` for `Manager.Read`). Plan test files are sorted.
- `gograph tests <test helper> --format go-test` (MCP `select=true`) selects the tests that reach a non-test function in a `_test.go` file; it used to fail with "product symbol not found". Without `--format`, `tests` names a test function, test helper, type, variable or constant instead of reporting it missing alongside a contradicting hint.
- `gograph fixtures internal/app` (a directory or import path, MCP `package`) finds the package's helpers; only a package name used to match.
- `gograph --rev <ref> query|strings --path P` accepts a path that exists only at that revision and checks it against the revision's graph; a path present in neither is refused.
- Function values that leave a function through `return`, a local `var x = f` or a channel send are recorded as references, like assignments and call arguments: `return launcher{start: startWeb}` now gives `startWeb` a caller, and tests that reach it through the value are selected.
- `gograph usages <function|method|constant>` says what the name is when nothing is found (a function points at `callers`, a constant or variable has no recorded uses, or no declaration matches) instead of "No usage sites found for type".
- `gograph node A B` looks up each name; several names used to be joined into one search that matched nothing. Names without a match are listed on stderr.
- `gograph query Config.Validate` (also `(*Manager).Run`, `pkg.Name`) matches that receiver's methods or that package's declaration.
- `gograph source` notes when it shows a declaration whose name differs from the selector only in letter case (`newlauncher` showing `newLauncher`).
- `gograph stale` and the stale-graph warning name the build-context inputs that changed (`GOPATH was /home/a/go, now /tmp/b/go`, `GOOS was darwin, now linux`); JSON adds `build_context_changes`. Graphs now record `build.build_context_inputs`; graphs built earlier report only the change until rebuilt.
- `gograph source` refuses an oversized declaration with its span and a first `file.go:START-END` range that fits the 64 KiB budget.
- `gograph errorflow <ErrorConstant>` (MCP `gograph_errorflow`, `trace`) lists, on a precise index, every function that references the named constant or variable as a reference site and path start, and tests that reference it as related tests; an AST-only index says it records no such references. Paths now reach `main` entry points, and report sections are numbered in order.
- `gograph session audit` in a repository with no sessions says that none was created yet and names `gograph session create`, instead of a raw file-system error.
- A precise package-loading failure names each error's position (`main.go:3:8: example.com/app: ...`). When an import's files declare another package name (`"golang.org/x/sys/unix" imported as agy`), the warning names the directory those files came from (the repository, its vendor directory, the module cache or elsewhere), the module and any replacement, whether the analyzed tree is a `--rev` tree, and the loader's `GOMODCACHE`, `GOFLAGS`, `GOWORK`, `GOOS` and `GOARCH`. Such errors come from the environment, not from gograph's caches.

## v1.7.31 — 2026-12-01

New:

- Added a root composite GitHub Action (`action.yml`, usable as `uses: ozgurcd/gograph@v1.7.30`) and path-filtered smoke workflow (`.github/workflows/action.yml`) so Go repositories can enforce `gograph` architecture gates (`gate`, `boundaries`, `check`, `flow --no-tests`, `api`) in CI with SHA-256-verified release downloads, inline PR annotations, collapsible `GITHUB_STEP_SUMMARY` review/impact reports, and opt-in `go-test-pattern` output (`detect-tests: 'true'`).
- Added `mcpb-release prepare` (wired into `make bump-patch`, `make bump-minor`, and `make bump-major`) to atomically bump `.bumpversion.cfg` and `plugin.json`, promote `## Unreleased` in `RELEASE_NOTES.md` to `## vNEXT — YYYY-MM-DD`, build and smoke-test deterministic `.mcpb` bundles once, and update `server.json` with rollback on failure.
- Added `make test-quick` (`go test -count=1 ./...`) for fast local non-race iteration, and an automated unit test verifying embedded `RELEASE_NOTES.md` covers `current_version` in `.bumpversion.cfg`.

Fixed:

- `mcpb-release auto-release` now promotes and validates `RELEASE_NOTES.md`, detects prepared release commits merged via PR merge commits (`HEAD^2`) or squash merges (` (#123)` suffix) so tagging after PR merges on protected `main` resumes cleanly, and passes `MCPB_PREBUILT=1` to `make release-verify` to avoid rebuilding all four `.mcpb` bundles twice.
- `make test` now runs `go test -count=1 -race ./...` once instead of running the full test suite twice back-to-back.
- Struct fields and signatures keep array lengths: `skeleton`, `source` outlines, `fields` and signatures now show `[32]byte`, `[sha256.Size]byte` and `[...]T` instead of `[]byte`. Rebuild the index to refresh stored types.
- `gograph session audit <word>` accepts the creation word as typed: `session create fix-parser` stores the word as `fixparser`, and auditing `fix-parser` used to fail with "invalid session ID". `create` (CLI and MCP) now prints a note naming the stored word when it differs, and the help states the rule (letters, digits and underscores).
- `gograph usages <Type> --no-tests` (MCP `no_tests`) drops rows in test files; the flag used to be rejected with a usage error.
- `gograph tests --run` prints the compiler and cgo diagnostics of a package that fails to build. `go test -json` reports them as `build-output` events, which were dropped, so only `[build failed]` was shown.
- An explicit `gograph build` without `--tags` (or `GOFLAGS -tags`) that replaces a graph built with tags now prints a note naming the dropped tags and the flag that keeps them. Automatic refreshes already repeat the recorded tags.
- The `testmemory` package comment no longer uses downstream-specific wording.
- A file-qualified selector that matches nothing now explains itself in `plan`, `review`, `explain`, `context` (CLI and MCP) and `tests`, as `source`, `callers` and `impact` already did: `plan store.go:Load` printed "(No source or callers found)" with no hint and now names `store.go:Store.Load` (methods need their receiver). `review` of a name that matches nothing used to print an empty review silently; it now says so above it. Plan JSON and MCP `gograph_plan` carry the hint as `hint`.
- `gograph source journal.go` (CLI and MCP `gograph_source`) resolves a bare file name to the one indexed file with that name, also as `journal.go:LINE` and `journal.go:START-END`; a name several files share lists their paths. A `.go` name no indexed file has is reported as a missing file instead of a symbol fuzzy match that suggested unrelated declarations.
- `gograph tests --go-flags` refusals name the alternative: a refused `-run`/`-skip` points at `gograph tests <TestName> --run`; `-bench`, `-fuzz` and `-list` at running `go test` directly.
- `gograph tests <unused constant, variable or type>` says it has no recorded uses yet, so no test reaches it (variables and constants on a `--precise` index, where their uses are recorded), instead of suggesting the `--format go-test` form; the go-test form no longer prints an empty `()` change kind for a symbol selection.
## v1.7.30 — 2026-11-30

Behavior changes:

- An empty answer under `--rev <ref>` names, on stderr, the graph it came
  from: `gograph: --rev <ref> answered from the graph of <tree> (N files,
  M symbols, built <time>)`. A query that finds nothing at a revision where
  the symbol exists then shows whether the revision's graph is the one
  expected.

  If a `--rev` query misses a symbol or file that `git show <ref>:<path>`
  shows:

  1. Read that stderr line: the tree should end in the full commit of
     `<ref>` and the project directory, and the file count should match the
     project.
  2. Run `gograph --rev <ref> stats` and `gograph --rev <ref> source
     <path/file.go>`; the second says whether the file is in that graph, or
     why not (build constraints, excluded directory).
  3. Run `git check-attr export-ignore <path/file.go>`: the revision tree is
     extracted with `git archive`, which leaves out paths marked
     `export-ignore` in `.gitattributes`.
  4. Revision trees and their graphs are shared by every worktree of the
     repository and kept under a size cap (`GOGRAPH_REVS_MAX`, default
     2 GiB; the least recently used tree is evicted, never one in use).
     Removing the tree directory named in step 1 makes the next `--rev`
     query extract and build it again.

## v1.7.29 — 2026-11-28

Fewer false test-memory refusals, faster no-op builds, and clearer test
selection, callers and source answers.

New:

- `gograph source path/file.go` prints a `.go` file that the graph's build
  context leaves out (build constraints, such as another `GOOS`), whole or as
  `file.go:START-END` / `--lines`, from disk with a header saying its
  declarations are not indexed. A name inside such a file still explains why
  it cannot be resolved, and the hint names the file's platform
  (`GOOS=linux gograph build .` for `x_linux.go`).
- A test selection that rests on possible paths only (interface dispatch, or
  a signature or literal naming a type) says so on stderr:
  `note: P of N selected test(s) in K package(s) are possible matches only
  ...; --exact-only keeps E test(s) in J package(s)`. A type whose method
  satisfies a common interface (`Error`, `String`) is a possible target of
  every call through that interface, which can select most packages.

Behavior changes:

- Test memory no longer treats a function literal stored in a package
  variable (`var open = func(...) { exec.Command(...) }`, or one held in a
  map or struct literal) as a package initializer: only the tests that reach
  the variable are refused. A literal the initializer calls still refuses the
  whole package. Methods that use a package variable are now linked to it
  for test refusal.
- `gograph build` of an unchanged checkout decides from a small sidecar,
  `.gograph/graph.meta.json` (build metadata and file digests of the
  published `graph.json`), instead of decoding the whole graph: on this
  repository 0.10 s instead of 0.55 s. The sidecar is used only for the
  `graph.json` whose size and modification time it records.
- MCP `gograph_tests` with `uncommitted` or `since` selects, for a declaration
  the change deleted, the tests that reached it in the graph of the compared
  revision, as the CLI does.
- The stale-graph warning for a graph built for another build context
  (`GOOS`, `GOARCH`, tags, Go version) says so and that it is not refreshed
  automatically, instead of listing every file as changed.

Fixed:

- `gograph callers Memory.key` also listed the callers of `Memory.Key` (and
  `store` those of `Store`). A spelling that matches some declarations with
  the exact letter case now selects only those; a spelling that matches none
  exactly still covers every case variant and lists them.
- Test memory refused every test of a package when a repository type named
  like a library type (`T`, as in `testing.T`; `Context`) reached an input
  the key cannot see: test signatures naming `testing.T` matched it. Only
  unqualified names and names qualified by a repository package (or an
  import alias of one) now match repository types.
- `gograph stale --help` printed the stale-graph warning note instead of the
  `stale` command, and `gograph tests --help` showed an empty description
  between its two usage forms. A command's forms now share one USAGE block.
- Help now covers the changes above: `source` prints build-excluded files,
  `callers` prefers exact case, `tests` notes possible-only selections, and
  the stale-graph note describes automatic refresh and build-context
  changes.

## v1.7.28 — 2026-11-28

Test memory that skips more tests, no-op rebuilds, and more exact test
selection and selectors.

New:

- Test memory refuses only the tests that can reach an input the key cannot
  see. On a `--precise` graph a starting process, unnamed environment read or
  database/service connection refuses the tests that reach it through a
  recorded call, through a method of a type the test constructs, holds or
  calls, or through a package variable naming it; the package's other tests
  are remembered. A call reached from a package initializer or `TestMain`, or
  any such call in a graph built without `--precise`, still refuses the whole
  package. Not seen: state one test leaves in globals for another.
- A refusal names every refusing call: the count and the first five with
  `file:line`, instead of only the first.
- `os.Getenv`, `os.LookupEnv` and `syscall.Getenv` with a constant name (a
  constant of the same or another file or package, or a constant expression)
  are keyed by that name instead of refusing memory.
- `gograph tests ... --run` records each package as soon as go test reports
  it, so a run that is stopped or killed keeps every finished package.
  `--max-time D` stops go test after `D`, and `--stop-on-fail` after the first
  failing package; both stop the running test binaries and exit 1.
- `gograph build --force` rebuilds and rewrites an unchanged graph.
- `gograph tests --uncommitted|--since <ref> --package <pkg>` keeps the
  selected tests of one package (MCP `gograph_tests`: `package` with
  `uncommitted` or `since`).
- `gograph source path/file.go:LINE` prints the declaration that holds the
  line.

Behavior changes:

- `gograph build` of an unchanged checkout writes nothing when the published
  graph matches the source, build context and requested precision and every
  report exists (on this repository 0.6 s instead of 6.8 s).
- The test memory summary names the package total and the tests that were
  not remembered: `N skipped, M to run, K of P package(s) without memory, R
  test(s) not remembered because they reach inputs the key cannot see`.
- `--package` takes an import path as well as a Go package name. A stable ID
  `pkg::Name` also finds the method `Name` of that package.
- `gograph --rev <ref>` builds a precise graph of the commit when the working
  graph is precise (AST when the commit does not type-check), so historical
  `tests`, `callers` and `impact` answers are exact instead of possible only.
- `gograph tests --since <ref>` selects, for a declaration the change deleted,
  the tests that reached it in the graph of `<ref>`.
- A selection made without `--max-depth` notes on stderr how many tests reach
  the change only through more than 3 call levels, and how many packages
  `--max-depth 3` keeps. An empty selection says so on stderr.
- Selectors: a name spelled with the exact letter case wins over names that
  differ only by case (`Store.checkpoint` and `Store.Checkpoint`); a method
  asked on the wrong receiver names the receivers that declare it; `source`
  of a `.go` file left out by build constraints says so and how to index it
  (`GOOS=<os> gograph build .` or `--tags`); `usages` of a function name
  points at `gograph callers`.

Fixed:

- Precise graphs reported a struct field passed as an argument
  (`append(keys, record.Key)`) as a call of every method of that name. Type
  information now checks such function-value references: a field, variable
  or constant is no call, and a function value binds to its function.
- Test attribution linked a package-qualified call (`os.Open`) to every
  repository function of that name. Qualified calls now bind through the
  file's imports, as `callers` does.
- `gograph tests <symbol> --transitive --max-depth N` said no test reaches
  the symbol when tests reach it only beyond `N`; it now prints the count
  beyond the depth.
- `gograph tests ... --run` dropped a package's failure without a failing test
  (TestMain exit status) when it recorded results, so such passes could be
  recorded.

## v1.7.27 — 2026-11-28

Cheaper builds for many parallel checkouts, test-result memory, and fewer
selector retries.

New:

- Shared precise graphs. A complete `gograph build . --precise` graph is kept
  in `<user cache>/gograph/graphs`, keyed by the exact selected source and
  build selection, not the checkout path. Another worktree or clone with the
  same content, tags and Go toolchain version reuses it after checking it
  against its own files (not with an active `go.work` or a local `replace`;
  vendored source content is part of the key);
  checkouts building the same content at the same time analyze it once.
  `GOGRAPH_CACHE_DIR` picks the directory (`off` disables it) and
  `GOGRAPH_CACHE_MAX` caps it (default 4GiB, least recently used entries are
  removed). On this repository a fresh worktree's precise build went from
  13.3 s to 2.7 s of CPU; three concurrent fresh worktrees from 41.7 s to
  18.8 s.
- Test memory. `go test -json ... | gograph tests --record -` remembers each
  top-level test that passed and forgets each that failed. `gograph tests
  ... --format go-test --skip-passed` leaves out tests that already passed on
  identical inputs, in any checkout, and names them on stderr (JSON:
  `previously_passed`). Inputs are every file in the test package's directory
  and in each in-module package it imports, transitively (testdata included),
  `go.mod`/`go.sum`/`vendor`, the Go version, build tags and environment, env
  vars the closure reads by name, repository paths its files name in string
  literals (`"../fixtures/x.json"`, or `filepath.Join` of literals), `--go-flags` and `--input` paths.
  `--go-flags` may not select tests or subtests (`-run`, `-skip`, ...), and a
  package that fails without a failing test records no passes. Memory is
  refused for a stale graph, `go.work`, a local `replace`, an import of an
  in-module package the graph does not hold, and (without `--trust-env`)
  inputs the key cannot see (`os.Environ`, `os.ExpandEnv`, a computed
  `os.Getenv` name, starting a process, or opening a database or service
  connection: `sql.Open`, sqlx/gorm/pgx, `net.Dial*`, gRPC, Redis, Mongo, AMQP,
  NATS, Kafka clients; plain HTTP and `httptest` stay allowed). On this repository 15 of 33
  packages qualify without `--trust-env`, all 33 with it. `--run` runs the selection itself (go test
  -json with the selection's `-tags` and `--go-flags`, whole top-level tests,
  all packages in one invocation), records the results and fails when go test
  fails; `--skip-passed --run` is the safe way to use memory. `--record` is for
  runs gograph did not start, and must use the printed commands with whole
  top-level tests.
- `gograph source path/file.go` prints the file's outline: every declaration
  with its line range. `path/file.go:START-END` reads a region, several
  regions and selectors may be mixed, and `--lines` applies to several
  selectors.
- `gograph source Type.Field` prints one struct field with its comments.
- Help topics: `gograph help test-memory` (the full test memory reference:
  commands, flags, what a pass is keyed on, every refusal with its fix, every
  output line) and `gograph help caches` (shared precise graphs, build lock,
  shared `--rev` trees, their environment variables). `gograph tests --help`
  and the first screen of `gograph help` name them; command help stays short.

Behavior changes:

- One build runs per checkout. A second `gograph build` waits for it and
  reuses its graph when it fits; a query that finds no graph waits for a
  running build instead of failing. `GOGRAPH_BUILD_WAIT` bounds the wait (Go
  duration, default 10m; `0` fails at once). Waits under 200ms print
  nothing; an MCP server never waits.
- `--rev` trees move from each checkout's `.gograph/revs` to
  `<user cache>/gograph/revs/<repository>/`, shared by every worktree of the
  repository (`GOGRAPH_REVS_DIR` picks the base; `off` keeps the per-checkout
  directory). They are kept under `GOGRAPH_REVS_MAX` per repository (default
  2GiB; `0` = no cap) by removing the least recently used trees that no
  command is reading; worktrees building one tree's graph at the same time
  build it once. The first shared-mode query removes the per-checkout
  `.gograph/revs` trees earlier versions left. On this repository a second
  worktree's first `--rev` query went from 3.5 s to 1.2 s of CPU.
- Ambiguity errors from `identity`, `explain`, `tests`, `coverage` and
  `source` print each candidate's exact file selector. `callers`, `callees`
  and `impact` name every merged exact match, with its selector, on stderr.

Fixed:

- `gograph doctor` judged a `--tags=integration` graph against the default
  build context and reported it stale. It now uses `--tags`, else
  `GOFLAGS -tags`, else the graph's recorded tags, and reports `build_tags`.
- An MCP server started without `--tags` adopts the persisted graph's tags
  instead of rebuilding a tagged graph without its tagged files.
- `gograph impact` on an AST graph (no `--precise`) found no callers for a
  function whose name another package also declares, even though
  `gograph callers` listed them. Such calls now bind by Go scoping, as for
  `callers`: a bare name to the caller's package, `pkg.Name` through that
  import, a method through its known receiver type, and count as possible
  evidence (`--exact-only` leaves them out). Precise graphs are unchanged.
- `gograph impact` returned same-named results (several `main` functions) in
  random order, so `--cursor` intermittently failed with "snapshot or filters
  changed". The order is now fixed.

## v1.7.26 — 2026-11-26

One hook for every coding agent, steering Go navigation to gograph.

New:

- `gograph hook --agent claude|codex|opencode|agy` is a `PreToolUse` hook that
  applies one rule set to Claude Code, Codex, opencode and Antigravity. Inside
  a repository with a `.gograph` index it denies Go symbol searches, region
  reads of `.go` files and Go text searches without a
  `# gograph-cannot: <reason>` comment. Commands inside loops, `sh -c`,
  `eval`, `xargs`, `find -exec`, shell heredocs and `python`/`perl`/`ruby`
  shell calls are judged too. Editing is checked only with `--deny-go-writes`
  or `--require-session`. A shell call whose input cannot be read is denied.
  `--record DIR` saves raw agent input, `--selftest DIR` replays verdicts, and
  `gograph hook --help` prints each agent's registration. Until an agent's
  input format is backed by recorded fixtures, its denials say
  `no fixture-backed format for <agent>`.

Behavior changes:

- `gograph add-claude-plugin` now registers `gograph hook --agent claude` for
  the `Bash` tool in `~/.claude/settings.json`, removes the entry for the
  former `~/.claude/hooks/gograph-guard.sh` (a `hook-guard` wrapper) and
  deletes that script when it is unchanged.
- `hook-guard --deny-go-writes` is narrowed to text tools used as a `.go`
  editor (`sed -i`, `perl -i`, `awk -i inplace`, a redirect or `tee` fed by
  `echo`, `printf`, `cat`, a heredoc, `sed`, `awk` ...). `mv`, `cp`,
  `install`, `ln`, `dd`, `truncate` and program output are allowed, and a
  `# gograph-cannot: <reason>` comment allows the call.
- `hook-guard --deny-region-reads` allows a region read that carries a
  `# gograph-cannot: <reason>` comment.
- `hook-guard` treats a declaration-head or call-site search (for example
  `grep "func Name"`) as a symbol search even with a
  `# gograph-cannot: <reason>` comment. With `--deny-go-writes`,
  `--deny-region-reads` or `--require-reason` it also judges commands inside
  loops, `sh -c`, `eval`, `xargs`, `find -exec` and shell heredocs.

Fixed:

- Per-command `--help` keeps the indentation of option lists nested under a
  description, and separates usage from description when a long usage is
  followed by a single space (`hook-guard`, `errors`).

## v1.7.25 — 2026-11-25

Fixes for three remaining reasons agents logged when gograph could not answer:
a stale graph after edits, sessions that demanded an intention on every call,
and test selection that ignored changed types and constants.

Behavior changes:

- CLI graph queries rebuild a stale graph before answering: changed packages
  only, with the graph's recorded precision (`--precise` graphs stay precise),
  build tags and excluded directories. A one-line note goes to stderr (under
  `--json`, to the envelope's `warning`; stderr stays empty). `--no-refresh`
  or `GOGRAPH_NO_REFRESH=1` keeps the old behavior. No rebuild for `--rev`, a
  different build context (other `--tags` or GOFLAGS tags), another caller's
  active session, or the `stale`, `stats`, `changes`, `build`, `mcp`,
  `hook-guard` and `session` commands. The enforcement commands `gate`,
  `check` and `boundaries` never rebuild either; `gate` still fails on a stale
  graph, so CI must build first.
- Test selection (`tests --uncommitted`, `--since`, `--format`, MCP
  `gograph_tests` with `uncommitted`, `since` or `select`) now follows changed
  types, variables and constants instead of reporting them as unselected. A
  type selects the tests of its methods (exact), of functions whose signatures
  name it and of composite literals of it (possible), and of its field uses on
  precise graphs (exact). A variable or constant selects the tests of its uses
  on precise graphs; AST graphs report it unselected with a `--precise` hint.
  Selection roots report `users`. When a change reaches a main package's
  `main`, that package's tests that start a process (`exec.Command`,
  `exec.CommandContext`, directly or through helpers) are added as possible
  matches. `tests <Type|var|const> --format go-test` and MCP `select=true`
  accept those declarations; direct and `--transitive` answers point to
  `--format` for them.

New:

- `gograph session create <word> -i "<task>"` (MCP `gograph_session_create`
  with `intention`) records a default intention: calls in that session that
  omit `--intention` use it. Sessions created without one still require it.
- `gograph session audit <word>` (MCP `gograph_session_audit` with the word as
  `session_id`) grades every session created with that word together, so a
  `plan` in one session and a `review` in a later one both count. A
  single-session audit names the word when other sessions share it.

## v1.7.24 — 2026-11-25

Fixes for the reasons agents logged when gograph could not answer: reading
code at another commit, part of a long function, import blocks and constant
values; seeing what runs under a mutex; and same-name methods mixed up on
AST graphs.

Behavior changes:

- `query` and `strings` with `--path <subdir>` now filter to that directory
  (before, a subdirectory searched everything).
- Freshness checks (queries, `stats`, `gate`, `stale`) use the build tags the
  graph was built with unless `--tags` or `GOFLAGS=-tags=...` says otherwise,
  so a `--tags=integration` graph no longer reads as stale. A graph built with
  different tags stays stale.
- On AST graphs, `callers`, `tests`, `plan`, `review`, `path` and `coverage`
  no longer match a method call to a same-name method of another type when
  the receiver's type is known from the source: the receiver, a typed
  parameter or `var`, a composite literal, `new(T)`, struct fields, or a call
  directly on `T{}`, `&T{}`, `new(T)` or `x.(T)`. A receiver whose type comes
  from a package outside the graph (`bytes.Buffer`, `testing.T`) matches no
  repository method. Interfaces, call results and shadowed names stay
  candidates. `tests Receiver.Method` selects that one method. Graphs
  re-parse automatically (analysis cache version 14).

New:

- `--rev <ref>` (CLI) answers a query from a commit, branch or tag: the tree
  is extracted to `.gograph/revs/<commit>/` and its graph is built once and
  reused (about 50 MB per gograph commit; not cleaned up automatically).
  Not accepted by `build`, `mcp`, `stale`, `workspace`, or with
  `--uncommitted`/`--since`.
- `source <symbol|file.go> --lines A-B` reads a line range (clamped, with
  the file's imports; refused when the file changed since the build). MCP
  `gograph_source` takes `lines`.
- `source A B ...` reads several symbols in one call; one failure fails the
  call after printing the rest.
- `concurrency --locks <function>` lists each `Lock`/`RLock`, where it is
  released (unlock lines, deferred until return, or not released) and the
  calls made under it; a call after an unlock in the same block is not
  listed. MCP `gograph_concurrency` takes `function`.
- `review --since <ref>` (MCP `since`); global `--tags` on queries.
- `skeleton <file>` shows the import block; `node` shows constant values
  (graphs built before this need `gograph build .`).
- `path` accepts file, package-path and ID selectors at either end.
- `globals` takes a package path; `internal/app::Run`, `internal/app.Run`
  and `app::Run` select by package.
- `tests TestX --format go-test` selects that test; terms after `--` may
  start with `-`.
- `node` tries an exact, case-sensitive match first; `source` suggests up to
  five close names when nothing matches; empty `callers`/`callees` say when
  no declaration matches.
- Per-command help prints every form of a command (for example
  `concurrency --help` shows `--locks`, `impact --help` shows `--since`).

## v1.7.23 — 2026-11-23

Fixes for the reasons agents logged when gograph could not answer: stale
graphs answered silently, exact selectors found nothing in AST graphs, and
common selector spellings were rejected.

- CLI commands now warn when the graph is stale. Text output prints
  `WARNING: the graph is stale` on stderr, naming the changed files and the
  rebuild command; `--json` carries the same text in `warning` next to
  `graph_state.freshness`. Before, a stale graph answered "no results" or
  "No string literals matched" with no sign that new code was missing.
  `stale`, `stats` and `changes` report freshness themselves.
- File selectors and symbol IDs now find callers and tests in AST graphs.
  AST graphs record calls by name only, so `callers dir/file.go:Name`,
  `callers --depth N`, `plan` and `tests` with a file selector returned
  nothing. Unresolved calls now match the selected symbol by its name and
  its package's import name (functions) or a receiver expression (methods).
  Chained calls such as `NewX().Method()` still need `--precise`.
- `callers` and `callees` no longer select longer names. `search.Callers`
  no longer also matched `CallersDepth`, `Snapshot.Untested` no longer
  listed calls to `UntestedWith`, and names outside the repository match
  whole identifiers (`json.Marshal` is not `json.MarshalIndent`). `callees`
  keeps the substring match as a fallback for names with no exact match.
- More selector spellings work: `file.go:Name` by file name alone,
  `file.go:(*Recv).Method` and `file.go:(Recv).Method`. `pkg.Name` now
  selects only package-level symbols, so `search.Untested` is no longer
  ambiguous with `(*Snapshot).Untested`. A file selector that matches
  nothing prints the selectors that exist for that name, and an empty
  `query` answer suggests `gograph strings` for text inside literals.
- `gograph strings` on a stale graph also searches Go files added since the
  build, and says which indexed files were deleted or moved and which could
  not be read (with the reason). It now supports `--json` and
  `--files-only`, which its help already listed.

## v1.7.22 — 2026-11-19

The Claude Code hook now also serves Codex and Antigravity, with opt-in
gograph-first rules.

- `gograph hook-guard` now serves Codex and Antigravity as well as Claude
  Code. It detects the payload format: Claude Code and Codex get exit 2 with
  the reason on stderr (Claude Code previously received it on stdout, which it
  does not show the model); Antigravity gets `{"decision":"allow"|"deny"}` on
  stdout, because it treats any other output as allow.
- Opt-in gograph-first rules for `gograph hook-guard`, each applied only
  inside indexed repositories and off by default: `--deny-go-writes` (shell
  writes to `.go` files), `--deny-region-reads` (`cat`/`head`/`sed`/... of
  `.go` files; counts, checksums and `git show`/`git diff` stay allowed; not
  applied to Codex), `--require-reason` (Go text searches need a
  `# gograph-cannot: <reason>` comment) and `--require-session` (`.go` edits
  through Edit/Write, `apply_patch`, `write_to_file` or `replace_file_content`
  need an open gograph session). `--strict` enables all four. `--ask` asks
  the user instead of denying in Claude Code and Antigravity; Codex cannot
  ask, so it still denies. The rules follow `cd` and `git -C`; an unknown
  directory keeps the blocking judgement. About 9 ms per call.

## v1.7.21 — 2026-11-17

Runnable test selection, faster test attribution, and fixes found by testing
gograph on real repositories.

- `gograph tests --uncommitted`, `--since <ref>` and `<symbol> --format
  run|go-test` select the tests to run for a change: per package, anchored
  `-run` patterns and ready `go test` commands with the graph's `-tags`.
  Deleted tests are never listed; deleted, new-but-unindexed and non-callable
  declarations are reported as unselected. MCP `gograph_tests` gains
  `uncommitted`, `since`, `select` and `max_depth`.
- `tests --transitive` puts a summary by depth first, sorts nearest tests
  first and returns 50 per page (`--limit`, `--cursor`, `--max-depth`). A hub
  symbol that returned 3.2 MB now returns 33 KB by default.
- `untested` and `tests --transitive` are up to 100 times faster: 4 min 51 s
  to 2.7 s on a 1,100-file repository, with identical output.
- `untested` ranks functions with no static test path before possible-only
  ones, can skip interface methods (`--exclude-interface-methods`), and reads
  `go test -coverprofile` output (`--coverprofile`). New `gograph uncovered`
  (MCP `gograph_uncovered`) lists changed lines no test executed.
- `flow` takes the SQL text from the right argument of pgx-style
  `Query(ctx, sql, ...)` (it reported the context and missed concatenated
  queries), supports custom sources, sinks and argument sanitizers in its
  policy, marks constant non-shell programs `parameter_only`, names the
  functions that used the work budget, and accepts `--package`.
- `validate` adds `imports_only_from`, `callers_only_from` and
  `call_arg_constant`, which list every violating file:line.
- Policy files are read from the committable `gograph/` directory first,
  then `.gograph/`; `boundaries --create` writes `gograph/boundaries.json`.
- `complexity` adds `--no-tests`, `--top` and `--path`.
- A file selector such as `search.go:Untested` no longer also matches a
  method named `Untested` in that file.
- A binary from `go install ...@vX.Y.Z` reports `X.Y.Z` instead of `dev`.
- `help` and `capabilities` start with a task index, `plan` and `explore`
  print the next commands to run, and `gograph whatsnew` shows these notes.

## v1.7.20 — 2026-11-16

Smaller MCP tool list and answers, and a test suite that runs in half the time.

- MCP answers are sent once. Each result is compact JSON text with no
  `structuredContent` copy, so clients that read both no longer receive the
  payload twice. Graph state stays in `_meta.gograph_graph_state`, and a stale
  or degraded graph is still named in the text. Clients that read
  `structuredContent` must parse the text instead.
- MCP JSON is no longer indented.
- `tools/list` fell from 143 KB to 103 KB on a real repository. Facts that 34
  to 54 tool descriptions repeated (read-only, freshness refresh, the change
  selection contract) are stated once in the new server instructions, and the
  shared `root`, `session_id`, `intention`, `limit` and `cursor` parameter
  descriptions are shorter.
- `gograph_complexity` gains `top` and `gograph_untested` now defaults to 20
  rows; `top: 0` returns all. On a 130-file repository they returned 88 KB and
  51 KB before.
- `gograph_capabilities` lists tool names without repeating each tool's
  purpose (in `tools/list`): 39 KB to 25 KB.
- Measured on 30 representative calls against a real repository, total MCP
  response bytes fell from 399 KB to 145 KB. CLI output is unchanged.
- An in-process `cli.Run` no longer leaves `--json`, `--files-only` or
  `--mermaid` set after it returns. The CLI binary was unaffected; tests that
  ran commands in one process depended on their order because of it.
- The race test step takes about half as long (5 min 40 s to about 2.5 min on
  4 cores): read-only precise fixtures are built once per test process, the
  MCPB packaging packages run without `-race`, and `internal/cli` tests run in
  2 parallel processes. CI also caches the Grype database and runs on
  `ubuntu-26.04`.

## v1.7.18 — 2026-11-04

- `session audit` credits plan and review calls made without a session
  selected (GG-07). Before, they were reported as not executed whenever several
  sessions were active. Now each such call is journaled when it starts and
  credited only if exactly one session was active and the call would have
  adopted it; calls that cannot be credited to one session are listed as
  unattributed and credit nothing. The audit also lists plan symbols and review
  targets.
- The unattributed journal stays bounded and exact. A full journal merges
  identical calls into counted lines and reports what no longer fits as
  `journal_dropped`; failed calls are not journaled. Appends and compaction run
  under a file lock and replace the journal atomically, so concurrent callers
  no longer lose or miscount calls.
- A plan or review whose changed declaration is missing from the graph now
  fails with the exact `gograph build` command to run.
- MCP servers answer for the caller's git worktree (GG-10). Every tool takes
  `root` (alias `cwd`), or the client's MCP `roots` are used; it must be the
  configured repository or one of its `git worktree list` entries, and the
  answer comes from that checkout's own graph. A path outside the repository
  and its worktrees is refused with an error naming the indexed root and the
  asked root, and the server never falls back to its own checkout for a path
  it does not own. Results carry `_meta.gograph_scope`, and an empty answer
  names the checkout it was empty for. Before this, a server started on a main
  checkout silently answered worktree and other-repository questions from the
  main checkout's graph.
- Idle MCP servers are cheap. Startup reads no graph and starts no background
  work; `tools/list` and `gograph_capabilities` never load one. A graph loads on
  its first request, loads are serialized, at most `--max-scopes` (default 4)
  checkouts stay in memory, and one idle longer than `--scope-idle-ttl`
  (default 10m) is dropped when a request needs an unloaded checkout (there is
  no background timer). Every `git` call the server makes now runs without
  `GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR` and the other repository-selecting
  `GIT_*` variables, and a worktree is accepted only if its git common directory
  is the configured repository's; before, an inherited `GIT_DIR` made another
  repository's worktrees valid. Refusals name only the indexed root and the
  asked root. Client roots that name several checkouts are refused as
  ambiguous. A checkout with a running
  request is never dropped. A root that cannot be built now fails on the first
  request instead of at startup.

## v1.7.17 — 2026-11-04

- A session its job forgot no longer blocks later jobs (GG-11). Before anything
  else, every CLI command and MCP call ends other callers' abandoned sessions:
  CLI sessions with no activity for `GOGRAPH_SESSION_IDLE_LIMIT` (a Go
  duration, default `2h`; `0` or `off` disables) and sessions of MCP servers
  that have exited on this host. Each gets a `stale` end record and loses its
  marker; its log and metadata stay for `session audit` and `session cleanup`.
  The CLI names each ended session on stderr.
- Refused calls, such as an adopted call without `--intention`, no longer count
  as session activity, so later jobs being refused cannot keep a forgotten
  session alive.
- A call's own selected session is never ended. If it was ended while its owner
  was away, the owner's next call says it was ended as abandoned instead of
  only "not active".
- `session cleanup` uses the same idle limit instead of a fixed 24 hours (24
  hours when automatic expiry is disabled).
- No installation or MCP restart happens automatically. Restart an existing MCP
  server after choosing to upgrade.

## v1.7.16 — 2026-11-03

- `flow` completes on large graphs. Propagation is a worklist over shared,
  interned call contexts and paths instead of repeated whole-graph sweeps.
  Each value keeps its 3 most recent call sites by default (`--context-depth`,
  MCP `context_depth`, 1-16); deeper chains are still followed, and a return
  past a dropped call site is reported with low confidence instead of being
  lost. Work is bounded by a budget derived from the number of flow facts
  (`--max-work`, MCP `max_work`). An exhausted budget is never silent: text
  prints `INCOMPLETE`, JSON and MCP add `completeness`, and the CLI exits 2.
  On gograph's own 37 MB graph, flow went from being killed for memory to
  completing in about 9 seconds.
- MCP answers are never silently empty or stale. Empty route and list pages
  carry a warning naming the analyzed root and indexed totals, and a result
  served from a stale graph after a failed refresh starts with a warning that
  names the refresh error. `gograph_routes` and `gograph_query` accept
  `query` as an alias of `term`; `gograph_routes` previously ignored it and
  returned every route unfiltered.
- Route paths match any parameter spelling: `/users/{id}`, `/users/:id`,
  `/users/{id:[0-9]+}` and `/users/*id` find each other in `routes`, `query`
  and `strings`. `query` also returns HTTP route patterns as `route` rows.
- New `strings <term...>` (MCP `gograph_strings`) searches Go string literals
  in indexed files with their enclosing function, for raw route strings, URLs,
  SQL fragments and messages that are not symbols.
- `query` and `strings` accept a repository path: `--path DIR`, or a trailing
  directory argument such as `gograph query org-link .`.
- `usages Type.Field` (also `pkg.Type.Field`, or a bare field name) lists a
  struct field's declaration and every read, write, address-of and keyed
  literal site. Precise builds record these type-checked uses in a new
  `field_uses` graph section, attributed to the declaring struct so promoted
  fields resolve; AST graphs return labelled name-only rows.
- CLI sessions survive separate shell calls. Without `--session-id` or
  `GOGRAPH_SESSION`, a CLI command uses the repository's only active session
  when this host's CLI created it, so `build`, `plan`, `review` and
  `session end` work and are audited without a selector. Several sessions, or
  an MCP-owned, other-host or metadata-less session, adopt nothing. `session
  end <ID>` ends a named session, and refusals say how to select a session.
  The audit no longer reports plan and review as not executed when they ran
  from fresh shells.
- `source` refuses a file that changed after the graph was built instead of
  printing the indexed line range from the changed file.
- Rebuild with `gograph build . --precise` to record `field_uses`; graphs from
  earlier releases still load, and `usages Type.Field` answers them with
  name-only rows until rebuilt. No installation or MCP restart happens
  automatically. Restart an existing MCP server after choosing to upgrade to
  get `gograph_strings` and the new flow and session behavior.

## v1.7.15 — 2026-10-30

- One project root for sessions, build, queries and cleanup: the nearest
  directory, walking up from the working directory or build path, that holds
  `.git` (directory or worktree file) or `go.mod`. An ancestor `.gograph`
  above that directory is never used, so a linked worktree or nested module
  keeps all its state in its own `.gograph/`. A nested module is its own
  project. Outside any `.git` or `go.mod`, the start directory itself is the
  project root for every operation; no command searches ancestors for
  `.gograph` state or a graph. `build <subdir>` now builds the project root,
  so a graph that an earlier release built in a subfolder's `.gograph` is no
  longer read; rebuild from the project root.
- Session markers (`session_<id>.active`) stay the bare session ID, exactly as
  v1.7.14 writes and reads them, so mixed versions share a project during an
  upgrade. Owner metadata (`id`, `owner` `cli` or `mcp`, `pid`, `host`, `cwd`,
  `created_at`) goes in a `session_<id>.meta.json` sidecar, written atomically
  before the marker. A marker without a sidecar, and a JSON marker of the same
  shape, are also read. A session without owner metadata is never ended by
  cleanup; end it with `session end --session-id <id>`.
- An MCP server's path, explicit or `.`, resolves through the same rule
  before its guards, graph loading and session storage, so `gograph mcp
  repo/sub` serves `repo`. An MCP server started on a directory with no `.git`
  or `go.mod` above it treats that directory as its own project root and keeps
  its state there. A linked start directory is resolved before its ancestors
  are searched.
- `session cleanup` (CLI and `gograph_session_cleanup`) never deletes. It moves
  files into a new `.gograph/_to_delete/<UTC time>_<suffix>/` folder per pass.
  Each move is one atomic no-replace rename between verified directory handles
  (`renameat2` `RENAME_NOREPLACE` on Linux, `renameatx_np` `RENAME_EXCL` on
  macOS, link and unlink elsewhere): it never overwrites a file and never
  follows a directory swapped for a link.
  It first ends other callers' sessions only on proof the owner is gone: a
  CLI-owned session idle over 24 hours, or an MCP-owned session whose process
  has exited on this host. Idle time never ends an MCP session, and sessions
  with unknown, legacy or other-host owners are kept. Each ended session gets
  a `stale` end record and is printed, and its marker, log and sidecar move
  together. A CLI creator's process exits at creation, so CLI sessions are
  judged by idle time only. Sidecars left after an older release deleted their
  session are archived too. Cleanup still refuses while another
  caller's session is live; otherwise it archives ended logs and unmarked logs
  idle over 24 hours.
- A legacy `active_session.json` pointer no longer blocks other callers. It
  stays usable when selected by its ID; cleanup by another caller archives it.
- The AST walk skips nested modules like `cmd/go` expanding `./...`, which
  precise loading uses, even when the root's `go.work` uses them and under any
  `GOWORK` setting, so AST and precise selection agree. A nested module no
  longer forces a precise build to fall back; build it as its own project.
- Built with Go 1.27.3 (fixes GO-2026-6809 in crypto/x509).
- No installation or MCP restart happens automatically. Restart an existing MCP
  server after choosing to upgrade; v1.7.14 and v1.7.15 can share a project
  while processes upgrade.

## v1.7.14 — 2026-10-10

- Concurrent caller sessions publish complete active markers with a confined
  atomic rename. Other callers no longer read a marker before its ID is written.
- Session enumeration tolerates a marker removed when its owner ends after
  directory listing. Malformed and linked markers still fail closed; independent
  audits, ownership guards, and scoring are unchanged.
- Release test fixtures establish their exact metadata permissions explicitly,
  so normal and race suites support both restrictive and ordinary launch umasks.
- No installation or MCP restart happens automatically. Restart an existing MCP
  server after choosing to upgrade.

## v1.7.13 — 2026-10-10

- Broad `query` now returns precise package constant and variable reference
  sites, including comparisons, switch cases, composite values, and function
  arguments. Typed constants retain their identity; local shadows are excluded.
  These sites were already indexed by `usages` in v1.7.12.
- Uncommitted plan/review skip blank-identifier declarations during symbol
  traversal. Review retains their declaration census and names the limit,
  instead of failing on repeated interface assertions such as
  `var _ I = (*T)(nil)`. Named identity and deletion checks remain strict.
- Isolated CLI fixtures confirm independent query/source/callers/usages/explain
  calls need no intention and leave another caller's audit unchanged in
  v1.7.12. The v1.7.12 explicit-caller session rules remain unchanged.
- No installation or MCP restart happens automatically. Rebuild the analyzed
  graph where needed; restart an existing MCP server after choosing to upgrade.

## v1.7.11 — 2026-10-07

- Routes now include constant paths and constant concatenations, including
  imported constants in precise builds and ServeMux method patterns.
  Unresolved runtime paths stay visible with an explanation.
- Queries show struct fields. Precise mutation queries recover receiver types
  from returned values. Known fields with no resolved mutation sites explain
  the limit, including writes through arbitrary pointer arguments.
- File-qualified selectors work across the supported symbol tools. Tools with
  only lexical relationship evidence name their remaining limits instead of
  returning misleading empty answers; capabilities list these limits.
- Query treats --no-tests as a filter. Transitive tests with --files-only print
  file paths without test names or call paths.
- Freshness answers explain which build context they check. A build-context
  mismatch can still mark unchanged source stale; no environment values appear.
- Rebuild indexes after upgrading. The owner must restart existing MCP servers
  to load the new executable; installation does not restart them.

## v1.7.10 — 2026-10-06

- Review of uncommitted changes now reports deleted declarations using the
  declaration comparison against HEAD. It clearly leaves historical callers,
  tests and risk unevaluated instead of refusing the whole review.
- Symbol queries accept file-qualified names and full import-qualified forms.
  Ambiguous source answers print exact selectors to use.
- Builds explain when an enclosing Git repository ignores the requested folder,
  instead of reporting only that no Go files were found.
- Review finds the same tests as context, and precise usage queries include
  package-level constants without confusing local shadowing.
- Session audits show invocation errors separately and exclude them from the
  compliance grade. The composability description explains that it measures
  command mix, not answer correctness or token savings.
- Rebuild indexes after upgrading. Restart running MCP servers to load the new
  executable; installing an upgrade does not restart them.

## v1.7.9 — 2026-10-05

- Endpoint answers show each reached call once when following a factory's
  returned handler, instead of printing the same traversal row twice.
- AST-only route answers explain that a precise build resolves statically known
  factory handlers and name `gograph build . --precise` in text, JSON and MCP.
- Plan, review and risk detect direct `os.Getenv` and `os.LookupEnv` calls in a
  selected symbol's body, including dynamic keys. Unknown keys are labelled
  explicitly; analysis never reads the running process's environment values.
- Corrected the contributing guide to name the four release archives.

## v1.7.8 — 2026-10-05

- Precise route analysis now names handler factories and follows their statically
  known returned functions or closures. Endpoint answers follow the returned
  handler body instead of factory setup calls. Dynamic or multiple returns
  remain explicitly unresolved.
- Route discovery checks router receiver provenance and types. Logging fields,
  URL values and HTTP header lookups no longer appear as HTTP routes.
- Empty AST-only `tests`, `envs` and `usages` answers now warn that results may be
  incomplete and recommend `gograph build . --precise`, in CLI text, JSON and MCP.
- Rebuild indexes after upgrading. Restart existing MCP servers to load the new
  executable.

## v1.7.7 — 2026-10-05

- Fixed package-qualified test queries such as `service.OIDCLoginService.InitiateLogin`
  losing tests that call methods through struct fields. Precise receiver identity is preserved.
- Added conditional environment reads through function parameters with an observed
  `os.Getenv` fallback, including constant keys passed through a same-package helper.
  These results require a precise build and say that an injected getter may behave differently.
- Added precise references to package-level variables to `usages`, excluding local
  variables that shadow the same name.
- Fixed `source` treating an exact full name as ambiguous because another name
  starts with it. Multiple exact matches still require disambiguation.
- Made route factory diagnostics explicit: the factory call is recorded, but its
  returned handler is not resolved to a named function or closure. This remains a limitation.
- Added action-specific descriptions, arguments and options to every `session` verb's help.
- Added installed-version comparison to MCP capabilities and an older-binary warning
  to `version` (including JSON). The comparison reads local Go build metadata without
  executing the installed program or contacting a server. Restart an older MCP server
  after upgrading; unrelated running MCP processes cannot be inspected by the CLI.
- Rebuild precise indexes after upgrading to obtain the new getter and variable facts.

## v1.7.6 — 2026-10-04

- Fixed `gograph skeleton <file>` silently ignoring the file argument and
  returning unrelated packages. An exact repository-relative indexed file now
  returns only its package and declarations; unknown files return an error.
- Added the same optional file selection to the MCP `gograph_skeleton` tool.
  Omitting the file preserves the whole-repository skeleton.
- Added CLI text/JSON and MCP regression coverage, including the reported
  `tools/devseed/main.go` example, and updated help and command documentation.
- Restart existing MCP servers after upgrading to load the new executable.

## v1.7.5 — 2026-09-27

- Improved CLI and MCP plan/review performance by caching repeated call-target
  resolution, preparing normalized symbol matching once per impact build, and
  reusing impact and downstream indexes within query snapshots.
- Reduced repository scan overhead by streaming native Git ignore checks through
  one process per scan. Responses are bounded and validated; a failed streaming
  check falls back to the existing per-path check. Each scan starts fresh so
  changes to ignore rules and the Git index remain visible.
- Preserved matching and traversal semantics, graph freshness checks, precise
  analysis, and source confinement. Added differential, concurrency, allocation,
  fuzz, and ignore-protocol regression coverage.
- Restart existing MCP servers after upgrading to load the new executable.

## v1.7.4 — 2026-09-17

- Windows binaries are no longer built or published; macOS and Linux targets are unchanged.
- The v1.7.3 workflow was cancelled before publication to apply this owner decision; its tag remains unchanged.

- Fixed MCP source/context structured responses that carried only graph state
  even when compatibility text contained an answer or error. The new
  `gograph.read.v1` schema carries the answer or named refusal independently.
- Missing contexts now refuse on CLI and MCP. Source ambiguity lists candidates;
  source over 65536 bytes refuses with its measured size instead of truncation.
  Unreadable indexed source is disclosed in `graph_state.read_diagnostic` without
  changing graph precision, freshness, analysis, or audit rules.
- Restart MCP servers after upgrading. Structured clients must accept the new
  read schema; existing source/context success text remains compatible.

## v1.7.2 — 2026-09-11

- Fixed precise builds blocked by directory symlinks beneath explicitly excluded
  directories, including `.claude/skills` links created by skill installers.
  Production and test loading mask the links with a temporary deletion overlay;
  targets are not followed, and imports through them cannot supply Go code.
- Preserved rejection of linked Go build inputs and module/workspace metadata.
  An existing user Go overlay is rejected when masking is needed, rather than
  silently replaced. The independent `doc` preflight remains strict.
- Added actual CLI/MCP build-and-refresh regressions, external-target and import
  boundary tests, updated help/capabilities, and a Codex MCP setup guide.
- Restart existing MCP servers after upgrading and pass the same
  `--exclude-dirs=.claude/skills` selection used for the repository build.

## v1.7.1 — 2026-09-11

- Added `build`, `mcp`, and `stale --exclude-dirs=dir1,dir2` for literal
  repository-relative directory subtrees. AST and precise package selection
  agree, including test packages; MCP refreshes preserve startup exclusions.
- Exclusions are normalized, recorded, and fingerprinted. Workspace members
  support the same selection through manifest `exclude_dirs` and shared CLI/MCP
  validation. Included imports still must type-check; source safety is unchanged.
- Updated help, capabilities, and documentation with scope, freshness, and
  dependency limitations. Existing MCP processes need a restart to use the flag.

## v1.7.0 — 2026-09-06

### Query correctness and bounded agent responses

- Common CLI/MCP result lists now share bounded pagination, with explicit
  totals and continuation fields even on empty results. Cursors bind to graph
  content and selection. The 16 KiB native-list budget accounts for MCP's
  duplicated text/structured content and JSON escaping; oversized individual
  rows fail with guidance instead of being silently shortened. Route and SQL
  cursors now also reject changed snapshots or filters.
- Repository impact preserves canonical identities and labels exact/possible
  paths. CLI `--exact-only` and MCP `exact_only=true` exclude uncertain paths.
  Impact diagrams preserve identity, use dotted possible edges, and no longer
  silently stop at 20 hops. Ambiguous `explain` queries return candidates
  rather than choosing an arbitrary symbol. Explanation facts are confined to
  the selected declaration and lexical package/import identities; same-named
  SQL, environment reads, callers, and handlers cannot contaminate the result.
- Declaration-based changes distinguish edited, added, removed, excluded, and
  unknown declarations. Git-reference mode uses a confined declaration
  baseline. Incomplete evaluation is explicit and exits 2 in CLI mode.
  Comparisons reuse recorded platform/build-tag selection, rediscover module
  ownership even when Go file bytes are unchanged, distinguish package names,
  and retain repeated initializers. Detected source/selection races invalidate
  the comparison; missing legacy selection is explicitly partial.
  Uncommitted selection uses the same declaration comparison against HEAD,
  including untracked Go files. Current-graph consumers refuse deletions that
  need historical caller evidence, missing new symbols, and ambiguous identities
  instead of silently reporting no impact.
- MCP queries pin immutable graph/state snapshots while refresh is serialized.
  Cancellation reaches Go loading and pre-publication checks. Already-started
  artifact commits finish their set; cancellation does not imply rollback.
  SQL, routes, calls, and test indexes are reused per current fingerprint.
  Workspace verification caches bounded positive receipts without bypassing
  member freshness, source confinement, ownership, or artifact-byte validation.
- HTTP extraction now preserves bounded lexical URL bases/static suffixes and
  distinguishes net/http request construction from proven dispatch. Explicit
  workspace `http_clients` mappings connect bases or `env:KEY` to logical
  authorities inside the selected scope; no runtime environment values or
  hostname guesses are used. Unresolved calls remain queryable diagnostics,
  with verified per-scope counts in status. CLI/MCP share these semantics.
- Upgrade note: rebuild repository graphs to populate declaration digests and
  `net_http_v2` HTTP facts, then rebuild workspace overlays (`http-contract-v2`).
  `workspace build --refresh-members` explicitly refreshes obsolete members.
  Restart running MCP servers after replacing the binary and check
  `gograph_capabilities.version`; existing processes do not hot-reload tool
  schemas. Clients must follow `next_cursor` to obtain a complete row census.

### Fixed

- Homebrew publication now fail-closed rewrites GoReleaser's legacy
  `postflight` hook to structured `postflight_steps` before updating the tap.
  This removes the Homebrew deprecation warning while retaining the existing
  macOS quarantine handling. Already-structured generated casks are accepted
  unchanged so the release path remains compatible with a future GoReleaser
  migration.

## v1.6.10 — 2026-09-02

### Trustworthy SQL, test, and type-usage lookup

- Static SQL extraction now resolves direct literals plus statically provable
  local or same-file package `const`/`var` declarations, straight-line
  assignments, and bounded string concatenations. This fixes local `const q = ...` statements
  missing from both the positional census and table/verb/access filters,
  including multiline PostgreSQL `INSERT ... RETURNING` queries. Runtime-built
  SQL remains excluded. The parser analysis-cache version is bumped so a new
  build cannot reuse incomplete SQL facts from an older artifact.
- Direct `tests Receiver.Method` lookup now matches canonical pointer- or
  value-receiver test targets without conflating another receiver's same-named
  method. CLI and MCP regressions cover the same shared resolver.
- Precise `implementers` now merges type-checked production implementations
  with package-qualified AST implementations from test files. `--test-only`
  and MCP `test_only=true` therefore find mocks/fakes even when a production
  implementation already populated the precise fast path.
- `usages <type>` now includes composite-literal construction sites in addition
  to signatures, fields, and interface methods. The existing `literals` command
  remains the focused construction-only view. CLI and MCP regressions cover the
  additive result.

### Clearer operational contracts

- CLI boundary help and missing-policy diagnostics now name the default
  `.gograph/boundaries.json`, show `--config PATH`, and state that CLI boundary
  checks read the persisted graph. MCP keeps the same boundary evaluation after
  its documented source refresh.
- Route documentation now distinguishes a cursor-paged route-row census from
  CLI `--files-only`, which follows pages to return a complete deduplicated file
  census. The 100-row default and cursor contract are unchanged.
- Updated CLI help, `capabilities`, MCP tool descriptions, README, public docs,
  coding-agent guidance, architecture-boundary guidance, integration docs, and
  the bundled skill. Added parser/search plus CLI/MCP behavior regressions and
  verified the previously missing OAuth table writes against the real
  multi-module repository.
- Rebuild repository graphs after upgrading so the new SQL and literal-usage
  facts are present. Running MCP servers do not hot-reload a replaced binary;
  restart each server (or its hosting client) and confirm v1.6.10 through
  `gograph_capabilities`.

## v1.6.9 — 2026-09-01

### PostgreSQL static SQL census

- CLI `sql` and MCP `gograph_sql` now share deterministic `gograph.sql.v1`
  pages. Optional table, verb, access, function, module, test, limit, and cursor
  filters compose identically across transports; the original positional raw
  SQL substring remains compatible.
- Static PostgreSQL classification records the actual operation, statement
  access class, referenced tables and per-table access, with explicit
  `exact`/`partial`/`unknown` status. CTEs resolve to their terminal operation,
  data-modifying CTEs retain write access/table evidence,
  quoted/schema-qualified identifiers remain distinct, and
  `INSERT ... ON CONFLICT` remains `INSERT`. Runtime-generated SQL is not
  presented as classified static evidence.
- Tests remain included by default; `--no-tests`/`no_tests=true` provides a
  production-only census. Pages default to 100 rows, allow at most 200, stay
  within 64 KiB, expose continuation metadata in both CLI and MCP, and make
  `--files-only` enumerate all pages.
- Added parser, PostgreSQL lexer/classifier, filter-composition, module,
  compatibility, pagination, result-budget, CLI-envelope, MCP-schema, and
  CLI/MCP native-contract regressions. Updated help, capabilities, README,
  generated SQL reports, public docs, coding-agent guidance, integrations, and
  the bundled skill.
- Running MCP servers keep the tool schema they registered at startup. After
  installing v1.6.9, restart each project MCP server (or its hosting client)
  before using the new `gograph_sql` parameters.

## v1.6.8 — 2026-08-27

### Bounded, accurate route censuses

- CLI `routes` and MCP `gograph_routes` now share deterministic
  `gograph.routes.v1` pages. Both accept term and module filters, exclude
  `_test.go` registrations by default, allow an explicit test opt-in, and use
  opaque cursor pagination with a 100-row default, 200-row maximum, and 64 KiB
  compact-result budget. CLI `--files-only` retains its complete deduplicated
  census by following every page locally.
- CLI `routes --json` now mirrors `total`, `returned`, `truncated`, and
  `next_cursor` directly on its standard envelope as well as retaining the
  complete native page under `results`, so a bounded result cannot look
  complete or become impossible to continue.
- A root module may be selected by the containing repository directory name in
  addition to its full module path or `.`; nested modules retain unique
  directory-basename selection.
- Variadic Gin/Fiber registrations now identify the final argument as the
  handler, while Echo retains its handler-before-middleware ordering. This
  prevents middleware and scope constants from being reported as handlers
  without changing Echo semantics. Unresolvable factories remain dynamic.
- `gograph_capabilities` now includes the running MCP server version, allowing
  MCP-only consumers to record the exact analysis instrument.
- Existing MCP processes do not hot-reload a replaced executable. After
  installing this update, stop and restart each project/workspace MCP server
  (or restart the hosting client), then confirm the new top-level `version` in
  `gograph_capabilities` before relying on the new route contract.

## v1.6.7 — 2026-08-27

### Seamless, explicit graph freshness

- Repository graph-backed CLI JSON envelopes now include additive
  `gograph.graph-state.v1` provenance. The independent axes identify whether
  the result came from a persisted or in-memory graph, whether it is current or
  stale, whether parsing is complete or partial, and whether analysis is AST,
  precise, or fallback. CLI `stats` and `stale` expose the same state in text.
- Refresh-backed project MCP tools preserve their existing text payloads and
  add `gograph.mcp-result.v1` structured content plus
  `_meta.gograph_graph_state`. `gograph_stale`, default `gograph_changes`, and
  `gograph_stats` attach the state of the persisted artifact or startup fallback
  they actually inspect.
- MCP still refreshes automatically. Failed precise enrichment can serve a
  current, explicitly marked in-memory fallback; an operational refresh
  failure can serve the last trusted stale graph. Degraded graphs are never
  silently published, publication failure is reported on its independent
  persistence axis while the fresh in-memory result remains usable, operation
  diagnostics are bounded, and a mismatched Go build context continues to fail
  closed.
- Added shared state/refresh regressions for partial and fallback composition,
  stale serving, context mismatch, publication failure, unchanged MCP text,
  structured metadata, and CLI JSON reporting. Updated CLI/MCP capabilities,
  help, public docs, agent guidance, and durable architecture contracts.

### Deterministic ranked relationship paths

- Repository `path`/`gograph_path` and workspace
  `workspace path`/`gograph_workspace_path` now select competing routes with
  one shared lexicographic policy: exact before ambiguous/possible, then
  shorter paths, production before tests, typed resolution before heuristics,
  and fewer cross-repository transitions when otherwise equivalent.
- Canonical relationship/provenance tie-breaking makes the selected path
  independent of graph edge iteration order. Existing singular path response
  shapes, exact-only workspace defaults, `--include-possible`, JSON envelopes,
  and Mermaid output remain compatible.
- CLI help, CLI capabilities, MCP tool descriptions/capabilities, coding-agent
  guidance, workspace documentation, and the public command reference now
  describe the same ranking contract.

### Bounded first-call exploration

- Added CLI `gograph explore <term...> [--compact|--deep] [--limit N] [--exact] [--json]` and
  project-MCP `gograph_explore`. Both use one shared `gograph.explore.v1`
  result that combines ranked lexical matches with an explicitly disclosed
  selected symbol's source, nodes, direct callers, direct callees, attributed
  tests, and exact identity-resolved transitive upstream impact; possible
  dispatch edges stay out of the bundled impact result.
- Explore results preserve ambiguity, report direct-versus-ranked selection,
  include complete section totals, and name every truncated section. The
  common per-section limit defaults to 10 and is clamped to 1-100; specialized
  commands remain available for complete focused output.
- Question-like input is deterministically tokenized for lexical search and is
  not presented as model-interpreted understanding. Exact mode retains broad
  matches while refusing to promote a fuzzy result into selected-symbol context.
- Added mutually exclusive compact and deep response modes with CLI/MCP parity.
  Compact defaults to five rows and keeps ranked discovery, selected node/role,
  complete section totals, and explicit omitted-section metadata while omitting
  token-heavy evidence bodies. Deep defaults to 25 rows and retains the standard
  response while adding bounded depth-3 exact identity callers/callees, selected
  package context, and an explanation. An explicit limit overrides the mode
  default and remains clamped to 1-100.
- Deep call traversal excludes possible dispatch and transparently crosses
  synthetic forwarders. Its caller/callee rows include stable identities,
  call-site provenance, and indexed declaration locations. Ambiguous selected
  symbols do not receive a deep expansion until the caller supplies an exact
  fully-qualified identity.
- Updated CLI help/capabilities, MCP capabilities, transport counts, README,
  agent guidance, public command reference, integrations, and durable project
  context. The project MCP server now exposes 64 CLI-equivalent capabilities
  plus four session lifecycle tools (68 endpoints total).

## v1.6.6 — 2026-08-25

### Safe monorepo precision and visible fallback

- `go.work` may now select ordinary sibling modules beneath the nearest real
  Git checkout boundary. Non-Git layouts retain the existing workspace-root
  confinement, nested Git boundaries are not crossed, and every member
  directory plus `go.mod`/optional `go.sum` remains link-checked before
  `cmd/go` runs.
- Precise preflight now ignores unrelated regular-file or dangling symlinks
  with non-Go extensions, such as YAML configuration and TSV fixtures. Linked
  directories, recognized Go build inputs, and Go tool metadata remain
  rejected. Source-policy version 2 makes older artifacts rebuild-required.
- The broader checkout authority applies only to repository build/freshness and
  workspace-member inspection. Machine validation keeps its existing explicit
  `--repo` toolchain boundary and still returns `cannot_evaluate` for a build
  context that escapes it.
- Added `gograph build . --precise --strict`. Default precise fallback still
  exits zero for compatibility; strict mode publishes or retains the same
  diagnostic artifact and then exits non-zero so CI cannot miss enrichment
  failure.
- Project MCP refresh succeeds for the same authorized monorepo layout. Graphs
  remain bound to their effective Go environment: a different `GOWORK` or build
  selection makes the artifact stale, requiring a successful refresh or a
  visible diagnostic instead of silently serving mismatched facts.

### Diagnostics, wiki hygiene, and discoverability

- `gograph doctor [--json]` now adds current repository graph availability,
  freshness, analysis mode, AST/precision/call-resolution capabilities,
  artifact fingerprint, and the machine-readable freshness diagnostic while
  preserving its installation/PATH checks and `gograph.doctor.v1` schema.
- Wiki generation removes obsolete generator-owned `packages/*.md` pages so
  prior package output cannot linger as current. Custom pages,
  `packages/README.md`, links, special entries, and oversized unknown pages are
  preserved.
- `gograph workspace --help` now lists every workspace command and includes a
  valid manifest example. Missing-manifest errors point directly to that help
  and the maintained workspace guide.
- CLI help, CLI capabilities, MCP capabilities, README, coding-agent guidance,
  workspace documentation, public command reference, and security guidance now
  describe the same source-authority, strict-build, MCP, doctor, and wiki
  contracts.

## v1.6.5 — 2026-08-25

### Proof-backed test attribution

- Precise production analysis now devirtualizes interface calls only when SSA
  proves that the receiver contains one concrete dynamic type. Merely finding
  one implementation in the repository never upgrades an open-world CHA edge.
  Open interface parameters, factory-returned interfaces, and mixed Phi values
  remain `cha_possible_target`.
- Typed test analysis applies the same rule to single-assignment, non-escaping
  interface locals. A test-local `var runner Runner = &Memory{}` binds exactly
  to `(*Memory).Run`; interface values returned by a factory retain every
  bounded possible implementation.
- Added CLI `tests <symbol> --transitive [--exact-only] [--package name]` and
  matching `gograph_tests` parameters. The opt-in `gograph.tests.v1` report
  lists every test with exact/possible resolution, depth, and a representative
  stable-ID path while preserving the existing direct `tests` result contract.
- `untested` now performs the same multi-source transitive attribution in one
  sweep. Exact router/callback-mediated paths suppress false gaps; possible
  paths and their test counts remain visible. Results add canonical
  `stable_id`, and CLI `--wide` prints complete identities without truncation.
  Ambiguous parser-only short names no longer hide same-named product symbols,
  and Go test, benchmark, fuzz, and example entry-name rules seed traversal.
- Reverse attribution keeps in-package and external-test declarations distinct
  even when graph-v2 gives them the same module-rooted test symbol ID. CLI/MCP
  parity, ambiguity, possible-propagation, incremental-reuse, and stable-output
  regressions cover the new behavior.

### Explicit Go build tags

- Added repeatable, validated `--tags=<tag[,tag...]>` selection to repository
  AST/precise builds and project MCP startup. Tagged files and tests now enter
  the same scanner, typed test-attribution, freshness, and baseline context;
  MCP refreshes retain the startup selection and capabilities report requested
  and effective tags.
- Added the same selection to explicit workspace member refresh, workspace
  status/query/path/impact, and workspace MCP startup so member validation and
  virtual queries cannot silently mix build contexts.
- Preserved existing behavior when `--tags` is absent. Explicit tags follow
  `cmd/go` precedence and replace only an inherited `GOFLAGS -tags` value;
  other Go environment settings continue to be resolved by the toolchain.

## v1.6.4 — 2026-08-24

### Optional low-memory precise builds

- Added optional `--memory-mode=low --max-memory=1GiB` controls to precise
  repository builds. Low mode preserves the precise graph contract while
  using aggressive garbage collection, reclaiming completed production
  type/SSA state before the separate typed-test load, and honoring an optional
  soft Go-runtime memory target.
- Added the same memory policy to project MCP startup/refresh and explicit
  workspace member refreshes. `gograph_capabilities` reports the MCP server's
  requested and effective byte targets. The CLI help, capabilities, README,
  command reference, getting-started, workflow, and agent-integration guides
  document both transports and the workspace refresh surface.
- Clarified that `--max-memory` is neither a hard RSS ceiling nor a promise to
  complete every repository within the requested amount. Mapped files,
  cgo, the executable, and Go toolchain subprocesses may exceed it; low mode
  never silently drops precise facts to meet the target.
- Replaced precise enrichment's whole-graph JSON round trip with a selective
  transactional copy of only mutable records. Failed enrichment still leaves
  the authoritative AST graph untouched.
- Added behavioral regression coverage for repository-only SSA bodies,
  standard/low result equivalence, byte-size parsing, preservation of stricter
  existing runtime limits, CLI precise builds, MCP option parsing, and MCP
  capability disclosure.

## v1.6.3 — 2026-08-24

### Bounded precise-build recovery

- Fixed an incremental precise-build amplification bug where typed interface
  targets in `test_edges` were restored as parser input and multiplied on every
  unchanged rebuild. Typed-only test targets now carry explicit provenance,
  parser reuse collapses legacy expanded sites, and analysis cache version 3
  forces one clean rebuild of older artifacts.
- Repository graphs, saved graph baselines, validation snapshots, MCP reloads,
  workspace member fingerprints, and workspace overlays now reject artifacts
  larger than 512 MiB before whole-file JSON allocation. A recovery build
  treats an oversized previous graph as unusable and reconstructs it from
  authoritative source instead of loading it into memory.
- Added a four-build interface-dispatch regression, sparse oversized-artifact
  recovery coverage, and a full-project stress reproduction. The reported
  project stayed at 20,356 test edges across unchanged precise builds after an
  affected v1.6.2 fixture had reproduced 4 → 10 → 28 → 82 edges.
- Precise enrichment now builds SSA bodies only for selected repository
  packages instead of the full transitive dependency closure. Imported types
  and local call sites remain available, while source-less forwarding edges
  from dependency wrappers are excluded. On the 696-file reproduction this
  reduced peak RSS from about 3.56 GB to 2.66 GB and removed 64 external
  synthetic wrapper edges without changing symbols, implementations,
  mutations, flow facts, or test attribution.

## v1.6.2 — 2026-08-23

### Reverse test attribution and stable symbol references

- Added CLI `coverage <TestFunc> [--exact-only] [--package name] [--json]` and MCP
  `gograph_coverage`. They return the transitive production-symbol set for one
  unambiguous test, with canonical IDs, representative paths, depth, and
  conservative `exact`/`possible` propagation. Same-named tests are never
  merged silently. Results are static attribution, not runtime or branch
  coverage proof.
- Added CLI `identity <symbol-or-stable-id> [--package name] [--json]` and MCP
  `gograph_identity`. Canonical IDs survive line shifts and file moves within
  one package; renames, receiver changes, and package/module moves change the
  identity. Ambiguous spellings return all candidates; an exact package
  qualifier disambiguates in-package and external-test symbols whose graph IDs
  collide.
- Added repeatable CLI `untested --exclude <repository-relative-glob>` and the
  equivalent MCP `exclude` string array. Matching is lexical and never reads
  excluded filesystem paths.
- Added explicit JSON regression coverage for `callers`, `tests`, and
  `untested`, plus CLI/MCP execution tests for the new contracts.
- Kept CLI `doctor --json` in the documented session-start workflow so agents
  detect an older PATH-resolved or shadowed installation before trusting MCP
  results.
- Deliberately did not add the proposed source-mutating `redprove` harness:
  arbitrary test execution and temporary source rewriting are outside
  gograph's structural-analysis trust boundary and cannot honestly provide a
  transaction/restore guarantee across crashes or concurrent tools.

### Complete CLI/MCP documentation contract

- Added one complete transport matrix covering all 63 CLI-equivalent project
  MCP capabilities, four session tools, and four separate workspace MCP tools.
  Help, CLI capabilities, MCP capabilities, the README, agent guides, public
  command reference, and contributor contracts now state the exact special
  mappings and CLI-only process/host/artifact boundary.
- Added registry-backed documentation tests so every live project MCP tool,
  every workspace MCP tool, and every canonical CLI command must remain present
  in the maintained reference surfaces.

### Typed test-call attribution and installation diagnostics

- Precise builds now type-resolve calls made from compiling Go test packages in
  a separate, non-fatal pass. Direct selectors and local method values bind to
  exact symbol IDs, while interface-dispatch candidates remain explicitly
  conservative instead of hiding every same-named method from `untested`.
- `untested` CLI and MCP results now distinguish `test_resolution=none` from
  bounded `test_resolution=possible` candidates. Exact typed attribution
  suppresses only the resolved symbol; parser-only graphs retain their existing
  heuristic behavior for compatibility.
- Graph metadata, `stats`, workspace member capabilities, generated test
  reports, CLI help, and MCP capabilities now expose test-call resolution as
  `ast_heuristic`, `typed_complete`, or `typed_partial`. Broken test packages do
  not downgrade otherwise successful production precision and are reported as
  partial test attribution.
- Added `gograph doctor [--json]` and the `gograph.doctor.v1` result contract.
  The command safely inspects the running binary and all distinct `gograph`
  executables on `PATH` without executing alternates, warning about duplicate
  installations, PATH shadowing, and comparable stable-version mismatches.
  This host-install diagnostic is intentionally CLI-only.

### Federated cross-repository workspaces

- Added a confined `gograph.workspace-manifest.v1` and deterministic
  `gograph.workspace-artifact.v1`. Member repository graphs remain independent
  and authoritative; the workspace artifact stores only per-scope module
  ownership, external Go-call resolutions, and first-class HTTP contracts.
- Added `gograph workspace build`, `status`, `query`, `path`, `impact`, and a
  separate four-tool read-only workspace MCP server. Member refresh is an
  explicit `--refresh-members` multi-repository mutation whose JSON result
  distinguishes planned, attempted, successful, and failed member writes.
- Workspace status, query, path, and impact have one CLI/MCP result contract:
  CLI `--json` wraps the native value in its standard envelope and each
  read-only MCP tool returns that exact value as JSON text. Contract tests
  compare decoded values for default and explicit scopes and for exact-only
  and possible-edge traversal.
- Added structured cross-repository identities, orthogonal certainty and
  evidence-origin metadata, input versus exact-artifact fingerprints,
  resolution scopes, collision detection, and strict descendant path
  confinement. HTTP scheme/host/port remain evidence qualifiers; logical
  authority, method, and normalized path form contract identity.
- Workspace loading revalidates confined member paths and verifies serialized
  module ownership against actual `go.mod` directives. Rooted atomic overlay
  publication rejects linked destinations. Heuristic Go calls, CHA targets,
  and dynamic HTTP handlers no longer participate in exact traversal, while
  synthetic wrapper calls and module-import edges remain available virtually.
- Repository root discovery preserves enclosing graphs for nested modules but
  does not cross a nested Git boundary. Advisory workspace Git status disables
  configured filesystem-monitor hooks and optional index writes.
- Repository graph v2 gained additive module inventory and a workspace-facts
  capability marker. Repository-only CLI and MCP contracts remain unchanged.

### Clean release diagnostics and Homebrew publication

- Captured and asserted expected malformed-source and symlink-rejection output
  inside the regression tests that produce it, preventing successful security
  tests from creating false GitHub Actions error annotations.
- Migrated GoReleaser's deprecated `brews` configuration to
  `homebrew_casks`. Future releases atomically publish the cask, add Homebrew's
  same-name formula-to-cask migration record, and remove the obsolete formula.
- Updated Homebrew installation examples to use `brew install --cask`.

### Go 1.27 CI compatibility

- Updated the pinned Staticcheck and GolangCI-Lint versions in both CI and the
  tag-triggered release workflow to releases built for Go 1.27. The previous
  Staticcheck pin could not decode Go 1.27 standard-library export data and
  failed before analyzing the project. Local verification and CI now share the
  exact analyzer commands from the Makefile; the release workflow carries the
  same contract-tested versions so it can also verify older immutable tags.

### Go 1.27 baseline

- Raised the module, CI, release, Docker, benchmark, and distributed-fixture
  baseline to Go 1.27.0.
- Adopted `encoding/json/v2` at strict, untrusted JSON boundaries. Validation
  bindings, persisted validation snapshots, MCPB manifests, and Registry schema
  inputs now reject duplicate object names and invalid UTF-8 through the
  standard library instead of custom token scanning. Existing public JSON
  output retains `encoding/json` v1 semantics while using Go 1.27's v2-backed
  implementation internally.
- Added analyzer coverage for Go 1.27 generic methods and for
  `encoding/json/v2`'s `Unmarshal`, `UnmarshalRead`, and `UnmarshalDecode`
  security-flow sources.
- Reviewed the other Go 1.27 additions. The new `uuid` package cannot replace
  `github.com/google/uuid` because it is an internal dependency of `mcp-go`,
  not a direct gograph dependency. ML-DSA/ML-KEM, experimental SIMD, generic
  methods as an internal implementation technique, and goroutine-leak
  profiling are not used because gograph currently has no production
  requirement that justifies them.

### Machine-readable structural validation

- Added `gograph version --json` (`gograph.version.v1`) and the read-only
  `gograph validate --repo PATH --binding-json JSON --json` interface using
  strict `gograph.binding.v1` and `gograph.validation.v1` documents.
- V1 evaluates exact `symbol_exists`, `package_imports`, `call_edge_exists`, and
  `type_implements` predicates. Predicate-specific completeness controls
  negative results; incomplete, stale, ambiguous, fallback, or unresolved
  evidence returns `cannot_evaluate`.
- New graphs persist a location-independent SHA-256 source/build-selection
  fingerprint. Validation also fingerprints the exact graph artifact and
  canonical binding, rechecks source state after evaluation, and never rebuilds
  or executes target code.
- Updated `golang.org/x/mod` and its coordinated `x/tools`, `x/sync`, and
  `x/sys` versions to clear the repository's high-severity dependency scan.

### Windows Call-Graph Queries

- Caller and callee results are now regression-protected for Windows-style
  subdirectory paths. Safely reading a call-site source line is optional
  presentation enrichment and can no longer determine whether a structurally
  valid graph edge is returned. The same regression verifies that `impact`
  stays limited to the target's actual transitive callers.

### Repository Source Confinement

- Repository scanning now excludes and reports descendant symlinks and special
  files for every input extension recognized by `go/build`, before
  build-constraint inspection. The AST parser receives bytes opened through a
  repository-rooted filesystem handle, while an explicitly symlinked
  repository root remains supported.
- `source`, caller/callee snippets, complexity, and changed-file parsing now
  accept only regular Go files without symlink path components and use rooted
  opens that cannot escape the analyzed repository. CLI and MCP share these
  query implementations.
- Persisted `graph.json` is accepted only as a regular repository-confined file,
  and publication refuses a linked or non-directory `.gograph` plus linked or
  non-regular lock entries. The build's `.gitignore` update also rejects a
  repository-provided link. These checks prevent static malicious-checkout
  links from redirecting graph reads or those publication-time writes.
- Session create/end/audit/cleanup, snapshot save/diff/list/drop, boundary
  reads/creation, check/flow config reads, and gate read/init now use
  repository-rooted operations that
  require real directories and regular, non-linked entries. Session IDs are
  restricted to letters, digits, and underscores, and cleanup removes only
  validated inactive regular logs.
- Relative CLI/MCP wiki outputs are rooted at the analyzed project, reject
  traversal and linked ancestors, and confine every generated page write;
  explicit absolute output still selects another local output root. Existing
  regular wiki pages and named snapshots may be overwritten, while boundary
  and gate initialization remain exclusive.
- Build-context resolution rejects linked/non-regular `go.mod`, `go.sum`,
  `go.work`, `go.work.sum`, and `vendor/modules.txt` before its first toolchain
  invocation. The scanner excludes linked/special recognized build inputs
  before build selection and AST reads. Applicable workspace `use` paths must stay beneath the workspace
  directory; every member directory, `go.mod`, and optional `go.sum`, plus the
  workspace-root `vendor/modules.txt`, is validated before `cmd/go`. Precise
  package loading and `doc` reject source-tree links `cmd/go` may inspect across
  the selected root plus its effective module root, or the workspace root and
  member trees;
  `.git` and `.gograph` are excluded from that walk. `doc` also rejects filesystem-shaped queries;
  dependency/toolchain resolution remains
  open-world. Failed precise enrichment leaves the original AST graph unchanged
  and records the existing `precise_fallback` outcome.
- Newly built graphs carry a source-policy trust marker. Persisted graphs with
  a missing or unsupported policy require a rebuild, and a non-current precise
  artifact cannot win publication retention over a safely rebuilt graph. The
  serialized graph root is ignored in favor of the trusted load location.
  Saved `.json` baselines additionally must be regular, non-linked files inside
  the selected project; their serialized roots are also ignored. Older binaries
  do not enforce the new confinement and should not be used for untrusted
  repositories.
- Reported by Dostxodjayev Abdullox (GitHub: `@squeeze440`).
- Updated `golang.org/x/text` to v0.39.0, together with its compatible
  `golang.org/x/mod`, `x/sync`, `x/sys`, and `x/tools` set, so dependency scans
  no longer retain the high-severity `GO-2026-5970` advisory.

### Release Verification Provenance

- Replaced the ambient repository-wide Grype scan with explicit scans of
  `go.mod` and the freshly rebuilt native binary. Historical ignored outputs
  under `bin/`, `dist/`, `.release-mcpb/`, or `.release-work/` can no longer
  contaminate release results or be mistaken for current candidates.
- The release gate now requires and scans each of the exact six freshly
  generated GoReleaser `.tar.gz`/`.zip` archives. Missing, substituted, or
  extra matching archives fail closed, and CI repeats the current-input and
  archive checks with pinned Grype `v0.116.1` before publication.
- Normal and race suites run with `-count=1`. CLI integration tests compile one
  current, version-marked executable into a cleaned OS temp directory and use
  isolated source/graph fixtures, so stale `bin/gograph[-test]` files and
  repository-resident `.gograph` state cannot satisfy them.

### Build-Context-Aware Repository Indexing

- The AST scanner and precise package loader now share cmd/go's effective
  build context, including modern and legacy build constraints, GOOS/GOARCH
  filenames, cgo, release/tool tags, and custom tags inherited through
  `GOFLAGS`. Inactive tooling files such as `//go:build ignore` no longer
  pollute graph records or force repository-wide `precise_fallback`.
- Scanner package discovery now matches `go list ./...` for hidden,
  underscore-prefixed, `testdata`, and Go 1.26 module-mode ignore directories
  while retaining nested-module coverage diagnostics and broken-source tolerance.
- Graph freshness now compares the selected-file inventory and an additive
  source-selection fingerprint, so deletions, active/inactive transitions,
  nested module-boundary changes, and build-context changes trigger MCP
  refresh instead of serving stale symbols.
- Build-context resolution decodes stdout separately from successful cmd/go
  stderr diagnostics, preserving precise analysis during toolchain messages.

### Official MCP Registry Distribution

- Restored the maintainer's one-command patch-release workflow: after a
  feature commit on any clean attached branch that fast-forwards official
  `main`, `make release` automatically selects the next patch version, builds
  and verifies MCPBs, renders `server.json`, commits the release metadata,
  creates an annotated tag, and atomically pushes the verified commit to
  remote `main` plus the tag. It leaves the working branch checked out and
  local `main` untouched; repeating the command at that tagged release commit
  does not create another version.
- The pre-tag gate now also verifies module integrity/tidiness, runs `go vet`,
  and builds a pinned GoReleaser `v2.17.0` snapshot with temporary MCPB and
  distribution paths, so ordinary archive failures cannot strand a new tag.
- Added official Registry metadata for `io.github.ozgurcd/gograph` and genuine
  MCPB binary bundles for macOS, Linux, and Windows on amd64 and arm64. Each
  bundle contains a pinned MCPB 0.4 manifest, the MIT license, and the matching
  CGO-disabled, self-contained target executable.
- MCPB installation prompts for the Go project directory and launches the
  bundled executable with `mcp` and the selected directory as separate
  arguments. It remains a local stdio server with no hosted gograph service or
  remote telemetry.
- Registry/MCPB distribution is documented as distinct from Homebrew,
  `go install`, and the Claude Code marketplace plugin. The existing release
  archives, checksums, and Homebrew publication remain intact.
- Added fail-closed bundle, schema, version, hash, and MCP initialization
  validation plus GitHub OIDC publication. Release automation pins Registry
  schema `2025-12-11`, MCPB tooling `2.1.2`/manifest `0.4`, and
  `mcp-publisher` `1.7.9` instead of downloading moving tool versions.
- Release binaries carry an exact linked-version marker; Linux bundles reject
  dynamic linking, while Darwin and Windows bundles allow only platform system
  libraries. Post-upload verification downloads and hashes all six MCPBs and
  initializes the native bundle before Registry publication.
- Homebrew uses the formula generated by GoReleaser but reconciles it in an
  idempotent step after GitHub assets are final, so tap failures can be retried
  without replacing immutable release assets.
- Documented that the official Registry is in preview and that its current
  package metadata cannot select CPU architecture portably. All six package
  assets can be published, but clients or users may need to choose the
  filename matching their host; Homebrew/`go install` plus manual stdio
  registration remains the fallback.

### Security Flow Analysis

- Added `gograph flow [term]` and MCP `gograph_flow` for interprocedural static source-to-sink analysis. Sources cover typed HTTP request/framework contexts, `encoding/json` decoding and recognized framework binders, and environment/config reads. Sinks cover dynamic SQL query text, `os/exec` process arguments, filesystem paths, and outbound HTTP targets.
- Flow facts are extracted with the normal tolerant AST build and persisted in `graph.json`; sanitizer policies are evaluated at query time, so editing `.gograph/flow.json` does not require rebuilding the graph. `--source`, `--sink`, `--config`, and `--no-tests` have matching MCP arguments.
- Findings return severity, medium/low confidence, source and sink locations, and path steps. The analysis is path-insensitive, while bounded call-site frames prevent returns from leaking across unrelated callers. Unresolved external transformations lower confidence, and results are review leads rather than exploitability proof.
- Added sink-scoped return-value sanitizers, repository-root config confinement (including symlink targets), parameterized-SQL safeguards, indexed multi-return propagation, import-aware helper resolution, bounded call-site frames, function-literal extraction, and parser/search/CLI/MCP regression coverage.
- CLI/MCP parity now covers 61 query, analysis, and workflow capabilities; MCP registers 65 endpoints including four session lifecycle tools.

### Graph Correctness and Integrity

- Precise CHA interface invocations now retain every valid named in-repository implementation as a deterministic parallel call edge instead of assigning the call site to whichever implementation was visited first. Caller output deduplicates the shared source site, while reachability and orphan analysis traverse every target.
- Promoted concrete methods are retained through their nil-package SSA wrappers. A traversal-only synthetic forwarding edge connects each wrapper to the declared embedded method, preserving exact paths and orphan reachability without inventing a source call site.
- `callers Interface.Method` now resolves direct and embedded interface methods through their recorded implementers. Interface-qualified, promoted/concrete receiver, fully-qualified ID, bare-name, exact, CLI, and MCP query forms share the same resolver.
- Graph v2's wire format added optional precision, call-column, and synthetic-forwarding fields with `ast`, `precise`, and `precise_fallback` states. The decoder still normalizes absent precision/column/synthetic fields to AST-only, line-only ordinary calls, but persisted graphs without the exact current repository-source policy are rebuild-required. Older v2 binaries can decode new graphs but neither enforce repository source confinement nor understand traversal-only forwarding semantics; use the current binary for untrusted repositories and new precise graphs. Text and JSON call-site output includes the source column when known.
- Precise enrichment now rejects empty or partial non-test package loads before mutating the AST graph, so build constraints or nested module boundaries cannot be mislabeled as fully precise.
- Call extraction now separates real calls from inferred callback references, rejects identifiers known to be ordinary variables, retains inferred references only when they resolve to repository callables, and deterministically deduplicates serialized edges.
- Precise CHA enrichment no longer expands unconstrained function values to every signature-compatible function. New dynamic targets are limited to repository implementations, and direct calls inside closures merge with their AST call site.
- Precise interface-satisfaction edges now carry package-qualified interface and concrete type IDs, preventing same-name collisions across packages.
- Synchronization extraction requires receivers tied to `sync.Mutex`, `sync.RWMutex`, `sync.WaitGroup`, or `sync.Once`. Error-message extraction is restricted to `panic`, `errors.New`, and `fmt.Errorf`, with import-alias support.
- Builds with zero successful parses fail without replacing an existing index. Partial builds record scanned/parsed counts, per-file failures, and selection/security warnings in `graph.json`; `stats` reports complete/partial status.
- `graph.json` is written to a synced temporary file and renamed into place; same-directory replacement is atomic on Unix-like systems.
- Mutation extraction no longer classifies ordinary local-variable assignments as struct/global mutations. Mutation edges retain their owning type when statically known, and `mutate Type.Field` now filters same-named fields on unrelated types.
- Summary, gate baselines, gate evaluation, and architectural snapshots now use the same reachability-based orphan definition as the `orphans` CLI/MCP feature.

### Repository and Policy Behavior

- Filesystem-backed CLI commands use the trusted location from which `graph.json` was loaded, so `stale`, `changes`, `source`, `context`, snapshots, and Git impact checks behave consistently from subdirectories. The serialized `root` field is metadata and is replaced at load time rather than used as filesystem authority.
- Build, stale, and change detection now share scanner rules, including generated files, agent worktrees, and individually Git-ignored Go files.
- CLI and MCP API/check tools share one validated, cancellable Git baseline builder implemented with the standard-library tar reader. Nested project roots are archived at the correct subtree; Git refs are never treated as directory paths.
- `gate` fails closed when the graph is stale and computes complexity in one pass. Snapshot complexity calculation now uses the same single-pass approach.
- Changed-route policy checks map changes to route handler identities and use Git changed files to catch body-only edits. Advertised `test_coverage` and `no_orphans` checks are now implemented.

### MCP Safety

- Added opt-in `gograph mcp [path] --persist-refresh`. MCP refreshes remain
  in-memory by default, including fixed plugin and MCPB configurations. When
  enabled, a confirmed-fresh refresh writes or overwrites `graph.json` and all
  nine Markdown reports under `.gograph/` without changing `.gitignore`.
- Persistent refresh keeps only the latest project state rather than a
  per-branch cache. Writers coordinate with `.gograph/.artifacts.lock`. A
  failed initial auto-build publication prevents startup; a later
  tool-triggered publication failure is returned as an MCP tool error. The
  fresh in-memory graph remains pending and publication is retried on a later
  refresh-capable call without repeating graph analysis. Because default
  `gograph_changes` compares against the persisted graph, successful
  publication advances that comparison baseline.
- Artifact publication stages and syncs the graph plus nine reports under a
  cross-process lock, replaces reports first, and replaces `graph.json` last
  as the commit marker. Same-directory replacements are atomic on Unix-like
  systems but are not guaranteed atomic by Go on non-Unix platforms; the
  complete ten-file bundle is not one atomic filesystem transaction. The
  `.artifacts.lock` file remains as separate operational coordination state.
- A failed manual `build --precise` retry cannot replace a still-fresh
  successful precise artifact with `precise_fallback`; explicit AST builds
  remain authoritative and can still downgrade intentionally.
- A running MCP server now adopts a newer persisted precise graph and preserves the requested precise mode across source refreshes. Source edits re-run precision analysis (including after a prior fallback) instead of silently downgrading to an AST-only graph; a failed precise refresh is returned to the client as an error.
- MCP handlers serialize graph rebuild/publication, eliminating shared-graph races and concurrent duplicate rebuilds.
- Session audit output uses injected writers instead of replacing process-global stdout.
- Session lifecycle, boundary creation, cleanup, wiki, and doc tools now publish accurate read-only, destructive, idempotency, and open-world annotations.
- `gograph_stale`, default `gograph_changes`, and `gograph_stats` inspect the persisted graph instead of rebuilding away the state they report. Source-analysis refresh failures now return an MCP error instead of silently querying an older graph.
- MCP summary and untested queries refresh before analysis. MCP `doc`, wiki output, coupling module detection, boundary configs, and session telemetry are anchored to the analyzed graph root even when the server starts from another directory.
- MCP graph refresh now reuses the latest graph while source is unchanged and rebuilds only after scanner-detected edits. Loaded CHA/SSA enrichment is preserved and recomputed after edits instead of being replaced with a basic AST graph.

### CLI/MCP Contract

- `gograph stale` now uses a tri-state exit contract in text and JSON modes:
  `0` when the graph is current, `2` when it is stale, and `1` for operational
  or JSON serialization errors. Automation—especially `set -e` scripts—must branch
  explicitly on `2` so genuine errors are not treated as rebuild requests.
- MCP callers/callees now expose CLI-equivalent depth and test filtering; callers/context expose exact matching; errors exposes test filtering; endpoint exposes test-edge inclusion.
- MCP callers, callees, impact, endpoint, dependents, deps, path, and coupling
  now accept `mermaid=true`, matching the eight CLI commands that support
  `--mermaid`. Caller/callee CLI depth is clamped to the documented 1-10 range;
  endpoint depth is clamped to the shared 1-20 range.
- MCP context now preserves all ambiguous node matches, top-level role,
  structured test rows, and source-read errors. Contextual plans preserve the
  same data, and CLI `plan --with-context --json` now emits its requested
  `inspect_contexts` instead of silently ignoring the flag.
- CLI endpoint JSON output now honors the global `--json` flag, boundary
  violations exit non-zero in JSON as well as text mode, and MCP arity accepts
  a zero threshold like the CLI. MCP endpoint and `go doc` response
  descriptions now match their actual schemas.
- CLI path and skeleton now honor the advertised global `--json` output mode;
  their default text and Mermaid presentations are unchanged.
- CLI JSON success envelopes always include `count`, normalize empty
  collection results to `[]`, and use structured error envelopes for invalid
  invocations and operational failures. `check --json` now follows the common
  envelope while preserving its non-zero policy-failure exit, and API drift
  counts reflect concrete additions, removals, and changes.
- Output flags are validated against the command surface and are mutually
  exclusive instead of being silently ignored. Empty `--files-only` results
  write zero lines; endpoint not-found and clean uncommitted plan/review modes
  return successful empty results consistently across text, JSON, and MCP.
- Mermaid callers now honors exact matching, and impact diagrams use their
  intended 20-hop traversal rather than inheriting the 10-hop callers cap.
  CLI/MCP errorflow and trace now share one structured payload, including
  related-test rows, and context payloads share transport-safe node, role,
  test, and source-error fields.
- Added `gograph_boundaries_create`, the MCP equivalent of CLI `boundaries --create`, with mutating/non-idempotent annotations and repository-root path containment.
- `gograph_capabilities` now lists every live registered tool, including flow, trace, diagram, check, and boundary creation. A regression test compares the payload to the exact server registry (65 endpoints total).
- CLI help now documents every canonical command and implemented mode, including summary, untested, doc, gate initialization, exact context/caller lookup, filtered SQL, coupling scope, hotspot test edges, and contextual plans. Regression tests cover both command names and these option surfaces in help and capabilities output.
- Claude integration installation exits non-zero on partial failure instead of reporting success when required files could not be written.
- Claude Desktop installation no longer warns that a graph must be built
  manually; MCP startup already creates a missing graph. Capabilities and
  generated guidance now name the actual governed wiki entry points and
  distinguish default in-memory refresh from opt-in artifact publication.

### Verification

- `make test-coverage` now drives module-wide `-coverpkg` instrumentation from packages that contain tests, preserving whole-module coverage while remaining compatible with Go installations that omit the standalone `covdata` tool used only for no-test packages.
- CI now enforces `gofmt`, `go mod tidy -diff`, race tests, `staticcheck`, `golangci-lint`, and `govulncheck` in addition to build, unit tests, and `go vet`.
- The module, CI, and release workflows now require Go 1.26.5 or newer so release binaries are not built with the vulnerable Go 1.26.4 standard library flagged by the SBOM scan.
- Complexity tests derive real function positions from the Go AST instead of hardcoded line numbers.

### Improvements

#### Repository-Root `.gitignore` Updates for Nested Modules
`gograph build` now appends `.gograph/` to the enclosing Git repository root `.gitignore` when the build target is inside a Git worktree. Graph artifacts are still written under the requested build target. Outside Git, the previous fallback behavior remains: the build target `.gitignore` is updated.

### Fixes

#### Hook Guard Is Scoped to Indexed Search Targets
`gograph hook-guard` now reads the Claude Code hook payload's `cwd`, resolves
parsed `grep`/`rg` targets against it, and intervenes only when at least one
effective target has a real `.gograph` ancestor. This prevents the globally
installed hook from blocking symbol-like searches in unindexed folders and
handles cross-repository paths in both directions. If `cwd` is absent, the
hook process working directory remains the fallback. The guard stays
intentionally CLI-only because it is a host `PreToolUse` integration rather
than a graph query or analysis endpoint.

#### Hook Guard Alternation Parsing
`gograph hook-guard` now recognizes identifier-only alternations without
mistaking quoted regex pipes for shell pipelines. Basic `grep` `\|`, extended
`grep`/ripgrep `|`, repeated pattern flags, ordered glob/type selectors,
redirections, context values, and fixed-string/engine modes are parsed according
to their command semantics. Literal or mixed-regex searches still fail open;
mixed targets or exempt branches no longer hide a Go-symbol search. Focused unit
and process-level tests cover the reported escaped-pipe false negative.

#### Empty Build Targets Do Not Write Artifacts
`gograph build` now exits with `no Go files in <path>` before running precise analysis or writing artifacts when the scanner finds zero Go files after ignore filtering.

### Documentation

- Documented interface-qualified caller queries, multi-target CHA representation, precision metadata/status, precision-aware MCP refresh, compatibility behavior, and the remaining conservative static-analysis limits.
- Updated CLI help, MCP capability and annotation descriptions, README, command reference, getting-started guide, coding-agent usage guide, contributor checks, and the agent skill for graph integrity, shared root/scanner behavior, policy checks, MCP side effects, and CI verification.
- Corrected safety and I/O claims: default AST analysis does not execute target code, but gograph reads project/config metadata; precise mode and `doc` invoke the local Go toolchain; source/context and inline endpoint handlers can return source; session telemetry is local rather than absent. Documented exact CLI/MCP parity boundaries and output-mode support.
- Updated the vendored Hugo templates to supported language direction and locale APIs, removing deprecation warnings from the documentation build.
- Corrected every maintained `go install` example to target the executable
  package at `github.com/ozgurcd/gograph/cmd/gograph`.
- Reworked Quick Start and getting-started flows to begin with repository-wide
  `stats`, `summary`, and `hotspot` results instead of assuming sample symbols
  exist in the user's project.
- Removed unsupported absolute accuracy, hallucination-rate, and fixed token-
  savings claims from current product, site, plugin, and agent guidance.
  Reframed gograph as complementary to `gopls` and targeted text search, and
  changed the comparison harness to report only observed command latency and
  raw payload size without a fabricated follow-up penalty.
- Re-audited maintained documentation, CLI help, MCP schemas, integration
  metadata, and agent guidance against source behavior. Corrected persistence,
  publication ordering, freshness fallback, gate baseline, session telemetry,
  CLI-only host operations, Mermaid parity, installer, and Registry release
  guidance; regenerated the public site and governed wiki pages.

---

## v1.4.87 — 2026-06-17

### Improvements

#### Working Directory Independence for Cyclomatic Complexity and MCP Tools
Resolved relative path issues in the search and MCP layers. Commands like `complexity` and MCP tools (`gograph_source`, `gograph_changes`, `gograph_context`, `gograph_plan`, `gograph_stale`, and `gograph_impact`) now correctly resolve paths against `g.Root` instead of raw working directory relative paths, ensuring consistent execution when run from subdirectories or external runtimes.

#### MCP Import Cycle Resolution
Fixed a compiler import cycle between the `cli` and `mcp` packages by passing the version string directly as a parameter to the MCP server on startup.

### Fixes

#### ReachableOrphans Refinement
Refined the orphan detection logic to:
- Stop treating exported functions inside `internal/` packages as automatic entry points (roots), since Go prevents them from being imported by external modules.
- Treat `Test...`, `Benchmark...`, and `Fuzz...` functions in test files as roots.
- Exclude all helper symbols and definitions in `_test.go` files from being reported as orphans.

### Documentation

| Target | Changes |
|---|---|
| `RELEASE_NOTES.md` | Added entries for v1.4.85, v1.4.86, and v1.4.87 |
| `internal/cli/cli.go` | Added `httpcalls` documentation to help text and capabilities |

---

## v1.4.86 — 2026-06-17

### Improvements

#### Claude Code Integration Configuration
Integrated plugin metadata (`.claude-plugin/plugin.json`) and marketplace configuration (`.claude-plugin/marketplace.json`) to allow seamless installation of `gograph` as a marketplace tool in Claude Code.

### Documentation

| Target | Changes |
|---|---|
| `README.md` | Documented installation instructions via Claude Code marketplace |
| `RELEASE_NOTES.md` | Added entry for v1.4.86 |

---

## v1.4.85 — 2026-06-17

### New Commands

#### `gograph httpcalls` / MCP `gograph_httpcalls`
Added the `gograph httpcalls` command and corresponding `gograph_httpcalls` MCP tool. It statically extracts all outbound HTTP client calls (`net/http` Get, Post, PostForm, and Head) in the codebase. Allows developers to filter results by HTTP method or URL substring.

**Token-saving benefit:** Helps agents map outbound integrations and third-party dependencies in a single call instead of reading every file or parsing standard libraries.

### Documentation

| Target | Changes |
|---|---|
| `README.md` | Documented `httpcalls` in the infrastructure commands table |
| `docs/coding-agent-usage.md` | Documented `httpcalls` in the cheat sheet and tool registry |
| `RELEASE_NOTES.md` | Added entry for v1.4.85 |

---

## v1.4.84 — 2026-06-14

### Security

#### Path Traversal Prevention in `gograph_boundaries` / `Boundaries` / `CreateBoundaries`
Added explicit input validation to `Boundaries` and `CreateBoundaries` in `internal/search/boundaries.go`. The current implementation resolves platform-native paths against the graph root, rejects paths outside that root, and performs reads and creation through the rooted filesystem boundary so linked components cannot escape it. The CLI and MCP handlers share this validation.

#### Poisoned Graph File Guard in `Callers`, `Callees`, and `Source`
Added `isSafePathSegment` checks in `internal/search/search.go` before resolving any `File` field from the graph into an absolute path via `filepath.Join`. This prevents a crafted `graph.json` with malicious file paths (e.g. `../../etc/passwd`) from causing arbitrary file reads.

#### Git Reference Validation Refactored in `gograph_api`
Extracted the inline git-ref allowlist check into a dedicated `sanitizeGitRef` function in `internal/mcp/server.go`. The function now uses the pre-compiled package-level `safeGitRef` regex instead of recompiling it on every tool invocation. The validation logic is unchanged.

#### Session Log Argument Redaction
Added `redactArgs` in `internal/session/session.go` to sanitize CLI arguments before writing them to the session audit log. Arguments containing `--config=`, `--session=`, `session_`, `session/`, or `.gograph/` are replaced with `***REDACTED***` to prevent sensitive paths from persisting in telemetry.

### Fixes

#### Dead Code Removal
Removed `sanitizePath` (was defined but never called) and the duplicate `safePathSegment` package variable that had been added alongside the pre-existing one in `internal/mcp/server.go`.

#### Test Line Number Drift
Updated hardcoded line number references in `internal/search/advanced_features_test.go` (`TestComplexity_RealFile`, `TestComplexity_SortedDescending`) to reflect the new position of `func Query` in `search.go` after the `isSafePathSegment` helper was prepended to that file.

### Documentation

| Target | Changes |
|---|---|
| `RELEASE_NOTES.md` | This entry |

---

## v1.4.81 — 2026-06-12

### New Commands

#### `gograph risk` / MCP `gograph_risk`
Added a new `gograph risk` command and corresponding `gograph_risk` MCP tool that calculates a normalized 0–100 change risk score and verdict (`SAFE`, `REVIEW`, or `DANGER`). The risk score is determined by Blast Radius, Cyclomatic Complexity, Test Coverage, Exported API, and Downstream SQL/Env dependencies. This command acts as a primary token-saver, consolidating data from multiple tools into a single action-oriented response.

### Improvements

#### Non-Analytical Command Exemptions from Session Intention
Exempted `gograph capabilities`, `gograph wiki`, and `gograph doc` commands from session technical intention checks (`-i` / `--intention` flag). These commands are non-analytical and do not perform graph modifications or structural changes, so requiring a technical intention was a UX hindrance.

#### String Builder Writes Optimization in `search.Skeleton`
Avoided inefficient string builder concatenations within `sb.WriteString(...)` calls by using separate, simple writes, eliminating temporary allocations and satisfying compiler/IDE warnings.

#### Git Path Resolution in `search.UncommittedSymbols`
Updated the `git` invocation to use `-C g.Root` when `g.Root` is set, ensuring correct path resolution and preventing errors when executing the tool under the MCP server sandbox.

### Fixes

#### Snapshot Name Security Validation
Added character validation checking (`^[a-zA-Z0-9_\-]+$`) to snapshot names for the `gograph snapshot save`, `diff`, and `drop` commands to prevent path traversal attempts.

### Documentation

| Target | Changes |
|---|---|
| `README.md` | Documented `risk` command in change analysis commands table. |
| `docs/coding-agent-usage.md` | Documented `risk` command, `gograph_risk` MCP tool, and renumbered sections. |
| `docs/coding-agent-usage.md` | Documented `capabilities`, `wiki`, and `doc` as exempt from intention checks. |
| `RELEASE_NOTES.md` | This file |

---

## v1.4.80 — 2026-06-09

### New Commands

#### `gograph doc <pkg[.Symbol]>` / MCP `gograph_doc`

Thin wrapper around `go doc` that surfaces Go documentation (signature + doc comment) for **any stdlib or third-party symbol** — no graph build required.

**Problem it solves:** When gograph traces a call chain into an external dependency (e.g. `pgx`, `net/http`, `encoding/json`), agents hit a dead wall — the graph only indexes project-internal symbols. Previously the only options were to shell out or hallucinate the signature. `gograph doc` closes this gap in one call.

**Examples:**
```bash
gograph doc fmt.Errorf
gograph doc net/http.HandleFunc
gograph doc io.Reader
gograph doc github.com/jackc/pgx/v5.Conn.QueryRow
gograph doc encoding/json.Unmarshal
gograph doc --json fmt.Errorf      # machine-readable envelope
```

**Key properties:**
- **No graph required** — works even without `.gograph/graph.json`
- **Delegates to `go doc`** — same output as running `go doc` in your shell; supports all go doc query formats
- **Error passthrough** — surfaced directly from `go doc` stderr for clarity

**NOT for project-internal symbols** — use `gograph source` or `gograph context` for those; they provide callers/callees too.

---

### Documentation

| Target | Changes |
|---|---|
| `README.md` | Added Doc row to command table |
| `docs/coding-agent-usage.md` | Added `gograph doc` to cheat sheet |
| `gograph capabilities` | Added "External symbol signature" workflow entry |
| `gograph --help` | Added `doc` command description |
| `internal/mcp/server.go` | Registered `gograph_doc`; added to capabilities list |
| `RELEASE_NOTES.md` | This file |

---

## v1.4.79 — 2026-06-09

### New Commands

#### `gograph untested [--pkg name] [--top N]` / MCP `gograph_untested`

Sweeps the full graph in one pass and returns production functions and methods that have **at least one non-test caller but zero test edges** — the coverage gap invisible to both `orphans` (zero callers) and per-symbol `tests <sym>` queries.

**Key properties:**
- **Distinct from orphans:** Untested symbols *are* called in production code — they are actively exercised but unverified.
- **Risk-sorted:** Results ordered by `caller_count` descending. A function called 60× with no test is higher risk than one called 1×.
- **Test files excluded from both sides:** Only production callers count; only production symbols are checked.

**Flags:**
- `--pkg <name>` — filter by package name or path substring
- `--top N` — limit output to top N results
- `--json` — machine-readable envelope

**Token-saving benefit:** Replaces N sequential `gograph tests <sym>` calls across all 600+ symbols. A single sweep surfaces the entire coverage gap ranked by blast radius risk.

**Example output:**
```
Untested Functions (top 10, sorted by caller count):

FUNCTION                                  PACKAGE       CALLERS  FILE
------------------------------------------------------------------------------------------
PrintJSON                                 cli               60  internal/cli/output.go:37
loadGraph                                 cli               57  internal/cli/cli.go:970
printResults                              cli               34  internal/cli/cli.go:683
```

---

### Architecture

- **`search.Untested(g *graph.Graph) []UntestedResult`** — single graph sweep:
  1. Build `testedIDs` from `g.TestEdges` (both FQ-ID and short-name keys)
  2. Build `callerCount` from `g.Calls` (skipping test files)
  3. Emit any function/method symbol with `callerCount > 0` and not in `testedIDs`
- **`search.UntestedResult`** — typed struct with `name`, `kind`, `file`, `line`, `caller_count`, `package` fields (JSON-tagged)

---

### Documentation

| Target | Changes |
|---|---|
| `README.md` | Added Untested row to command table |
| `docs/coding-agent-usage.md` | Added `gograph untested` to cheat sheet |
| `gograph capabilities` | Added "Test coverage gaps" workflow entry |
| `gograph --help` | Added `untested` command description |
| `internal/mcp/server.go` | Registered `gograph_untested`; added to capabilities list |
| `RELEASE_NOTES.md` | This file |

---

## v1.4.78 — 2026-06-09

### New Commands

#### `gograph summary` / MCP `gograph_summary`

Single-call codebase briefing that replaces the five orientation queries agents run at the start of every session.

**Aggregates in one call:**
- Top 3 hotspots (most-called symbols with caller count)
- Worst instability package (highest Ce/(Ca+Ce) ratio)
- Highest cyclomatic complexity function (score + severity label)
- Total orphan count (unreachable symbols)
- God-object count (structs exceeding method/field/call thresholds)

**Token-saving benefit:** Eliminates `hotspot` + `coupling` + `orphans` + `complexity` + `godobj` (5 tool calls → 1). The session-start workflow in `gograph capabilities` and the MCP `session_start` recommended workflow both now lead with `summary`.

**Output formats:**
```
CODEBASE SUMMARY  (637 symbols, 13 packages)

Hotspots:           PrintJSON (116x), loadGraph (112x), printResults (68x)
Worst instability:  github.com/ozgurcd/gograph/scripts (1.00)
Highest complexity: NewServer (score=138, VERY HIGH)
Orphans:            187 unreachable symbols
God objects:        10
```

Supports `--json` for the standard machine-readable envelope.

---

### Documentation

| Target | Changes |
|---|---|
| `README.md` | Added `summary` row to command table |
| `docs/coding-agent-usage.md` | Added `gograph summary` to cheat sheet |
| `gograph capabilities` | Updated session-start workflow to lead with `summary` |
| `internal/mcp/server.go` | Registered `gograph_summary`; updated `session_start` workflow; added to capabilities list |
| `RELEASE_NOTES.md` | This file |

---

## v1.4.72 — 2026-06-03

### Bug Fixes

#### Root-Aware Graph Loading — Plan/Review Now Work from Subdirectories
`gograph plan` and `gograph review` (and all other query commands) failed when invoked from a subdirectory of the project root:

```
cannot read .../internal/session/.gograph/graph.json — run `gograph build` first
```

**Root cause:** `loadGraph(".")` resolved `"."` to the current working directory via `filepath.Abs()`. When the working directory was a subdirectory, graph.json was sought under `<cwd>/.gograph/graph.json` instead of `<project-root>/.gograph/graph.json`.

**Fix:** `loadGraph` now calls `rootfind.FindRoot()` when invoked with `"."` (the default for all query commands). `FindRoot()` walks up from the current working directory until it finds a `.gograph/` directory, returning the project root. Falls back to `"."` when no `.gograph/` is found (fresh directories, test temp dirs).

This single-point fix in `loadGraph` makes **all ~50 query commands** (plan, review, callers, callees, context, explain, etc.) work from any subdirectory. Explicit path calls (e.g., `gograph build <path>`, `gograph mcp <path>`) are unaffected.

---

### Architecture Improvements

#### New `internal/rootfind` Package
Extracted the root-discovery logic into a dedicated shared package (`internal/rootfind`) to avoid coupling graph loading (a core concern) with session telemetry. Both `internal/cli` and `internal/session` now import `rootfind.FindRoot()` instead of duplicating the walk-up logic.

| Consumer | Before | After |
|---|---|---|
| `internal/session` | Inline `FindGographRoot()` with manual walk-up loop | Thin wrapper delegating to `rootfind.FindRoot()` |
| `internal/cli` | `loadGraph(".")` → `filepath.Abs(".")` → cwd | `loadGraph(".")` → `rootfind.FindRoot()` → project root |

`session.FindGographRoot()` is preserved as a backward-compatible wrapper.

#### `runPlan --with-context` Root Fix
The `--with-context` code path in `runPlan` used `filepath.Abs(".")` to resolve the root for source lookups. Updated to use `rootfind.FindRoot()` so that source file extraction also works from subdirectories.

---

### Test Coverage

#### New `internal/rootfind` Tests (3 tests)
- `TestFindRoot_NoGographDir_FallsBackToCwd` — no `.gograph/` anywhere → returns `"."`
- `TestFindRoot_FromRoot` — cwd = root with `.gograph/` → returns root
- `TestFindRoot_FromSubdirectory` — cwd = nested subdir → walks up, returns root

#### New Subdirectory Graph Loading Regression Tests (4 tests)
- `TestPlanFromRoot` — plan succeeds from repo root
- `TestPlanFromSubdirectory` — plan succeeds from a subdirectory (the key regression)
- `TestReviewFromSubdirectory` — review succeeds from a subdirectory
- `TestSessionAndGraphLoading_SubdirectoryE2E` — full lifecycle: session create at root → chdir into subdirectory → plan with `-i` → review with `-i` → end session → audit → verify `total_commands >= 2`, `success_count >= 2`, `failure_count = 0`, `plan_run = true`, `review_run = true`, grade ≠ F

---

### Documentation

| Target | Changes |
|---|---|
| `README.md` | Added **Subdirectory Aware** feature bullet |
| `docs/coding-agent-usage.md` | Added subdirectory-awareness guarantee to the "Why this is safe" section |
| `gograph capabilities` | Added `Subdirectory safe` entry to the LIMITATIONS block |
| `RELEASE_NOTES.md` | This file |

---

## v1.4.71 — 2026-06-03

### New MCP Tools (CLI↔MCP Parity Completion)

Three CLI commands that previously had no MCP equivalent are now fully accessible via the MCP server, closing the only remaining CLI↔MCP parity gap. The four intentionally CLI-only commands (`gate`, `snapshot`, `add-claude-plugin`, `hook-guard`) remain CLI-only by design.

#### `gograph_trace`
Alias for `gograph_errorflow`, identical behaviour and output schema. Added to the MCP tool registry for backward compatibility with agents that learned the `trace` name from earlier CLI documentation.

- **Parameters:** `term` (required), `no_tests` (bool)
- **Returns:** Same structured JSON as `gograph_errorflow` (definition sites, return sites, likely call paths to entry points)
- **When to use:** Prefer `gograph_errorflow` directly; this tool exists purely so agents trained on older documentation continue to function without modification.

#### `gograph_diagram`
Generates a Mermaid architecture diagram of the repository’s package dependency graph. Equivalent to CLI `gograph diagram`.

- **Parameters:** `group_by` (package/module/service/file, default: package), `max_depth` (int, 0 = unlimited), `include_stdlib` (bool)
- **Returns:** Mermaid diagram text, ready to paste into any Markdown renderer or Mermaid live editor.
- **When to use:** Onboarding to an unfamiliar repository, architecture review, or communicating package structure. Use `group_by=module` for monorepos; `group_by=file` for deep drill-downs. Diagrams with >30 nodes may be hard to read — use `max_depth=2` or a coarser grouping level.

#### `gograph_check`
Runs static policy checks against the repository graph. Equivalent to CLI `gograph check`.

- **Parameters:** `since` (git ref for api\_drift baseline), `uncommitted` (bool), `config` (path to checks.json — defaults to `.gograph/checks.json` if present)
- **Checks performed:** `boundaries` (package layer violations), `api_drift` (breaking changes vs baseline ref), `max_arity`, `max_complexity`, `test_coverage`, `no_orphans`
- **Returns:** Structured JSON with `status` (pass/warn/fail), `findings` array (level, check, message, location), and `summary` counts.
- **When to use:** During PR review or pre-commit analysis to surface policy violations. For CI/CD enforcement requiring a non-zero exit code, use CLI `gograph gate` instead.

**Token-saving benefit:** Agents can run a complete policy surface scan in a single MCP call instead of sequentially invoking `gograph_boundaries`, `gograph_complexity`, `gograph_arity`, and `gograph_orphans` individually.

---

### Scanner Improvement

#### `.agents` Directory Excluded from Walk
`.agents` added to the hardcoded scanner blocklist alongside `.claude` and `.cursor`. Covers generic agent framework scratch and worktree directories that may contain copies of the project source.

**Two-layer defence recap (full picture after v1.4.70 + v1.4.71):**

| Layer | Mechanism | Coverage |
|---|---|---|
| Hardcoded blocklist | `ignoredDirs` map (zero I/O, always active) | `.git`, `.gograph`, `vendor`, `testdata`, `node_modules`, `dist`, `build`, `.terraform`, `.claude`, `.cursor`, `.agents` |
| `.gitignore`-aware pruning | `git check-ignore --quiet <dir>` per directory | Any directory already listed in the repo’s `.gitignore`, including future tool directories not yet in the blocklist |

**Regression test added:** `TestWalk_SkipsAgentsDirs` in `internal/scanner/ignore_test.go`.

---

### Documentation

All mandatory documentation targets updated to reflect the changes introduced in v1.4.70 and v1.4.71:

| Target | Changes |
|---|---|
| `README.md` | Added `gograph diagram` to usage block; added **AI Worktree Safe** feature bullet |
| `docs/coding-agent-usage.md` | Added `diagram`, `check`, `check --uncommitted`, `check --since` to cheat sheet; added `gograph_trace`, `gograph_diagram`, `gograph_check` to MCP tools registry; added AI worktree exclusion note to the safety section |
| `gograph capabilities` | Added `diagram` to QUERY COMMANDS; updated `build` to list excluded dirs; updated `session` entry with `cleanup` subcommand and MCP audit fix note |
| `gograph --help` | Updated `build` with AI worktree exclusion note; updated `session` with `cleanup` and MCP audit note |
| `RELEASE_NOTES.md` | This file |
| `plugin.json` | Description updated to accurately reflect 57 tools; keywords expanded with `architecture-diagram`, `mermaid`, `workflow-telemetry`, `blast-radius`, `code-quality` |

---

## v1.4.70 — 2026-06-03

### Bug Fixes

#### MCP Session Telemetry — Plan/Review Counters Were Always Zero
`gograph_session_audit` reported `total_commands: 0`, `plan_run: false`, and `review_run: false` even when the coding agent had invoked `gograph_plan` and `gograph_review` via MCP.

Root cause: MCP tool handlers called `search.Plan` / `search.Review` directly and completely bypassed `session.LogCommand`. The CLI path already recorded every command at the end of `Run()`, but the MCP path had no equivalent.

**Fix:** The `addTool` closure in `NewServer` now wraps every handler registration with a timing + telemetry shim. It strips the `gograph_` prefix so `"gograph_plan"` records as `"plan"` — matching the CLI convention the audit engine reads. The four session management tools are excluded from recording to avoid noise. One change site covers all 50+ tools.

**Regression test:** `TestMCPSessionTelemetry_PlanAndReviewIncrementCounters` — creates a session, invokes `gograph_plan` and `gograph_review` via their MCP handlers, ends the session, audits, and asserts `total_commands >= 2`, `plan_run = true`, `review_run = true`, `grade != F`.

---

#### Duplicate Symbols from AI Agent Worktrees ([Issue #17](https://github.com/ozgurcd/gograph/issues/17))
When Claude Code (or other agents) create working trees inside the project directory (e.g. `.claude/worktrees/agent-<id>/`), `gograph build` was picking up those files, duplicating every symbol and call edge in the graph and polluting all outputs.

**Fix — two-layer defence:**
1. **Hardcoded blocklist** (always active, zero I/O): `.claude` and `.cursor` added to `ignoredDirs`, joining `.git`, `vendor`, `testdata`, etc.
2. **`.gitignore`-aware directory pruning**: `Walk` now calls `git check-ignore --quiet <dir>` before descending into any directory. If git reports it as gitignored the entire subtree is pruned with `filepath.SkipDir`. This is the general solution — any worktree or scratch directory already listed in `.gitignore` is automatically excluded, including future tool directories. Silently no-ops when git is unavailable.

**Regression tests:** `TestWalk_SkipsClaudeWorktrees` and `TestWalk_SkipsCursorDirs` — both work without git (blocklist layer).

---

### Architecture Improvements

#### Boundary Violations Resolved
Three violations in `.gograph/boundaries.json` caused by the session layer additions:
- `gopkg.in/yaml.v3` → `internal_cli.may_import`
- `internal/session/**` → `internal_cli.may_import`
- `internal/session/**` → `internal_mcp.may_import`

`gograph boundaries` now reports: **"No boundary violations found. Architecture is clean!"**

#### Hollow Pass-Through Wrapper Removed (`internal/cli/session.go`)
Six re-export stubs that added zero logic removed. `cli.go` now imports `internal/session` directly, consistent with `mcp/server.go`.

---

### Test Coverage
- **`internal/session`**: 18 new tests covering the full session lifecycle, `LogCommand` hook-guard filter, `FindMostRecentSessionID`, `CleanupSessions`, and `RunAudit`.
- **`internal/precise`**: 8 new tests covering `Enrich` integration, determinism, invalid-dir handling, and helper functions.

---

## v1.4.69 — 2026-05-30

### New Features

#### Agent Intention Audit & Session Telemetry
Introduced a workflow logging and session tracking engine designed to audit agent behaviors, track compliance with core workflow guidelines, and log tool execution telemetry.
- **CLI Commands:**
  - `gograph session create [word]`: Initiates a telemetry session. Generates IDs in the format `<word>_<timestamp>` (or `<session_slug>_<timestamp>` if the word is omitted).
  - `gograph session end`: Ends the active telemetry session.
  - `gograph session audit [session_id]`: Reads the session log stream, computes agent compliance score (Plan rule 35%, Review rule 35%, Composability 30%), calculates success rates, assigns a compliance grade (A, B, C, F), and renders highly actionable recommendations. Supports `--json` machine parsing.
  - `gograph session cleanup`: Deletes all inactive `.jsonl` files in `.gograph/sessions/` (safely skipping the active session file if one is active) to keep the repository clean.
- **MCP Server Tools:** Added matching `gograph_session_create`, `gograph_session_end`, `gograph_session_audit`, and `gograph_session_cleanup` native tools.
- **Intention Enforcement:** All analytical commands executed while a session is active are blocked unless an intention states their technical rationale via `--intention` / `-i`. Non-analytical commands (like `build`, `session`, `mcp`, `version`, `help`) are exempt from intention enforcement.
- **Append-Only Telemetry Logs:** Log metadata (latency, exit status, intention, command args) is stored in `.gograph/sessions/session_<session_id>.jsonl` with zero execution output bloat to guarantee low I/O overhead.
- **Agent Rules:** Agents are strictly forbidden from reading, listing, or parsing files in the `.gograph/sessions/` directory.

---

### Improvements

#### Asymmetric MCP Route Warning Resolution (Phase A)
- **MCP Descriptions:** Updated tool descriptions for `gograph_endpoint` and `gograph_routes` inside `internal/mcp/server.go` to explicitly outline AST static limitations regarding route-group variable drop behaviors (e.g., Gin, Echo, Chi, and Fiber `Group()` receiver paths).
- **Limitations Telemetry:** Surfaced warning context inside `gograph_capabilities` limitations array to prevent coding agents from suffering route lookup failures.

#### Telemetry Log Noise Reduction
- **Hook Guard Filter:** Skip recording successful `hook-guard` pre-tool use commands in the telemetry session logs. Only failed or blocked hook validations are written, ensuring full security audit capabilities while completely eliminating `.jsonl` file pollution.

---

## v1.4.60 – v1.4.68 — 2026-05-28
Integrated several major analytical and infrastructure hardening sweeps:
- **Symbol Resolution:** Added standard package-qualified dot-notation for all symbol queries (e.g. `service.GenerateRequest`, `graph.Graph`), resolving overload and package disambiguation limits.
- **MCP Server Hardening:** Refactored and hardened all 50 MCP tool schemas with strict usage rules, safety boundaries, and concrete symbol examples to maximize LLM client discovery and prevent hallucinated arguments.
- **Architecture Diagrams:** Implemented the `gograph diagram` command with Mermaid output formats supporting `package`, `module`, `service`, and `file` grouping boundaries.
- **Precision Reachability:** Upgraded graph traversal to track function-value references inside initializers, struct/variable assignments, and nested call expressions.
- **Orphan Sweeps:** Resolved various reachability edge cases inside the AST analysis logic to guarantee highly accurate dead-code identification.

---

## v1.4.59 — 2026-05-22

### Improvements

#### `gograph plan --with-context` / MCP `with_context=true`
When set, `plan` bundles full context (source, callers, callees, role, tests) for every symbol in its `inspect_first` list. Eliminates the N sequential `context` calls that normally follow `plan`.

- CLI: `gograph plan <sym> --with-context` prints the plan then each inspect_first symbol's full context block.
- MCP: `gograph_plan` with `with_context=true` adds `inspect_contexts` array to the response — each entry has `symbol`, `role`, `node`, `source`, `callers`, `callees`, `tests`.
- Works with `--uncommitted` too: `gograph plan --uncommitted --with-context`.

**Token-saving benefit:** Reduces `plan + N×context` (N+1 calls) to a single call. In a typical editing session with 3–5 inspect_first symbols, this saves 3–5 tool calls.

---

#### `gograph context` now includes architectural role
Every `context` response now includes a `role` field — a lightweight architectural classification computed from callers, callees, routes, and SQL already fetched during the call. No extra round trips.

Values: `"HTTP handler"`, `"data access"`, `"entry point"`, `"orchestrator"`, `"coordinator"`, `"utility"`, `"internal"`.

- CLI: displayed on the NODE line as `role: <value>`.
- MCP: included in the `risk` map as `risk.role`.
- `context --uncommitted` also includes `role` per symbol.

**Token-saving benefit:** Eliminates the follow-up `explain` call agents make just to get the architectural role. `context` now answers both "what data do I need?" and "what does this symbol do?" in one call.

---

#### `gograph returnusage <function>` / MCP `gograph_returnusage`
Shows how each caller consumes the return value of a named function. Recorded at parse time by classifying the AST statement wrapping each call site.

Labels: `discarded` (`foo()` standalone), `assigned` (`x := foo()`), `partially_ignored` (`_, err := foo()`), `returned` (`return foo()`), `goroutine` (`go foo()`), `deferred` (`defer foo()`), `passed` (nested inside another call).

- New field `ReturnUsage string` on `graph.CallEdge` (schema-compatible, `omitempty`).
- Parser change: `buildReturnUsageMap` walks the function body at the statement level before the existing call-extraction pass, mapping each `CallExpr.Pos()` to a label.

**Gap this fills:** before changing a return signature (adding an error return, changing a type), an agent needs to know which callers silently discard the return value — those will compile but behave incorrectly. `returnusage` shows this in one call; `callers` alone cannot.

---

#### MCP CLI parity — 17 new MCP tools
Added MCP equivalents for CLI commands that had no MCP counterpart:
`gograph_node`, `gograph_envs`, `gograph_interfaces`, `gograph_tests`, `gograph_hotspot`, `gograph_deps`, `gograph_changes`, `gograph_path`, `gograph_stale`, `gograph_complexity`, `gograph_coupling`, `gograph_mutate`, `gograph_arity`, `gograph_concurrency`, `gograph_fixtures`, `gograph_godobj`, `gograph_skeleton`.

CLI and MCP are now at full functional parity for all query and analysis commands. Remaining CLI-only commands (`check`, `gate`, `snapshot`) are CI/automation tools not appropriate for the MCP surface.

---

### Fix

#### `gograph add-claude-plugin` — unused parameter and stale CLAUDE.md rules
- `installMCPServer` had an unused `home string` parameter; removed.
- `claudeMDBlock` (the rules injected into `~/.claude/CLAUDE.md`) updated to reflect current workflow: `plan with_context=true`, `context uncommitted=true`, and the role field on context responses.

---

### Documentation

- `README.md`: added `plan --with-context`, `returnusage`, updated context description to mention role.
- `docs/coding-agent-usage.md`: added `plan --with-context`, `returnusage` to cheat sheet; added all 17 new MCP tools to MCP tools list; updated `gograph_plan` and `gograph_context` MCP entries.
- `gograph capabilities` and `gograph --help`: updated context, plan, and all 17 new MCP tool entries.

---

## v1.4.58 — 2026-05-22

### New Commands

#### `gograph dependents <package>`
Returns all packages in the repository that import the named package — the inverse of `gograph deps`. Accepts short name, path suffix, or full import path. Case-insensitive. New MCP tool: `gograph_dependents`.

---

#### `gograph literals <struct>`
Finds every composite-literal initialization site for a named struct (`Foo{Field: val}`). Collected at parse time via `ast.CompositeLit` walk. New `LiteralEdge` in `graph.json`. New MCP tool: `gograph_literals`.

**Gap this fills:** `constructors` finds `NewFoo()` but misses struct literals. Adding a required field breaks every literal site at compile time — `literals` finds them all before the change.

---

#### `gograph usages <type>`
Finds every place a named type is referenced in function signatures (param/return), struct fields, and interface method signatures. Word-boundary matching prevents false positives (`AuthService` does not match `AuthServiceImpl`). New MCP tool: `gograph_usages`.

**Gap this fills:** `implementers` shows who satisfies an interface; `usages` shows who *consumes* it — the true blast radius of an interface change.

---

### New Flags

#### `gograph context --uncommitted` / MCP `uncommitted=true`
Bundles context for all uncommitted modified symbols in one call. Replaces 5–8 sequential `context <sym>` calls after `plan --uncommitted`. MCP `gograph_context` `symbol` parameter is now optional — provide either `symbol` or `uncommitted=true`.

---

#### `gograph impact --since <ref>` / MCP `since=<ref>`
Blast radius of all symbols changed since a git ref — the PR-level equivalent of `impact --uncommitted`. Composes `ChangesByGitRef` + `ImpactMultiple` internally. MCP `gograph_impact` also gained `uncommitted` boolean (was CLI-only).

---

### Improvements

#### `make test` extended with security and quality gates
Added to the `test` target: `staticcheck ./...`, `golangci-lint run ./...`, `go run golang.org/x/vuln/cmd/govulncheck@latest ./...`, `grype dir:. --fail-on high`. All four gates run on every `make test`.

---

#### `gograph capabilities` restructured for agent onboarding
Capabilities output reorganised into five labelled sections: PREREQUISITE (build step requirement), COMMON WORKFLOWS (task → command), WHEN TO USE WHAT (disambiguation for overlapping commands), OUTPUT FORMAT (--json/--files-only), and STATIC ANALYSIS LIMITATIONS. Previously a flat command reference; now structured for a new agent reading it cold.

---

#### `gograph implementers <iface> --test-only`
Adds a `--test-only` flag to `implementers`. When set, results are filtered to structs defined in test or mock files — equivalent to the former `mocks` command.

- `gograph mocks <iface>` is now a one-line alias for `gograph implementers <iface> --test-only`. Kept for compatibility.
- MCP: `gograph_implementers` gains an optional `test_only` boolean parameter.
- `gograph_mocks` MCP tool retained for compatibility; description updated.

#### `gograph errorflow <term> --no-tests`
Adds a `--no-tests` flag to `errorflow`. When set, skips collecting `RelatedTests` from test files.

- `gograph trace <term> [--no-tests]` is now a one-line alias delegating to `errorflow`. Kept for compatibility.
- MCP: `gograph_errorflow` gains an optional `no_tests` boolean parameter. CLI and MCP behaviour are now identical.

---

### Fix

#### `gograph_orphans` MCP tool now uses reachability analysis
The MCP tool `gograph_orphans` was calling `search.Orphans` (simple 0-incoming-calls check) while the CLI `gograph orphans` was calling `search.ReachableOrphans` (full BFS from `main`, HTTP routes, and exported symbols). The MCP tool now calls `search.ReachableOrphans`, matching CLI behaviour. The tool description was updated to reflect this.

---

### Documentation

- `README.md`: added `dependents`, `literals`, `usages`, `context --uncommitted`, `impact --since`, `plan --with-context`; updated `mocks`/`trace` as aliases; fixed unclosed code block.
- `docs/coding-agent-usage.md`: updated cheat sheet and MCP tools list for all new commands.
- `gograph capabilities` and `gograph --help`: updated all affected command entries.

---

## v1.4.57 — 2026-05-22

### New Flags

#### `gograph callers <sym> --depth N` and `gograph callees <sym> --depth N`
Extends `callers` and `callees` with bounded BFS traversal up or down the call graph.

- **Default** (`--depth 1`, unchanged): direct callers/callees only.
- **`--depth 2`**: callers of callers (or callees of callees), one extra hop.
- **`--depth N`** (max 10): expands N hops, deduplicating by symbol ID across levels.
- Each result carries `depth N` in the Detail field so output is level-labelled.
- Combines with `--no-tests` as before.
- `--json` returns the standard machine-readable envelope.

**Gap this fills:** `callers` was depth 1, `impact` was unlimited. Agents doing PR review or tracing a narrow change radius now have a middle option — "2–3 hops up" without the full blast radius noise.

**New search functions:** `search.CallersDepth` and `search.CalleesDepth` in `internal/search/search.go`. Depth 1 delegates to the original functions (no behaviour change).

---

### Documentation

- `README.md`: added `--depth` examples to the callers/callees usage block.
- `docs/coding-agent-usage.md`: updated cheat sheet callers/callees entries with `--depth N`.
- `gograph capabilities`: updated callers/callees one-liners with `--depth N`.
- `gograph --help`: updated CALL GRAPH section entries with `--depth N`.


---


## v1.4.56 — 2026-05-22

### New Commands

#### `gograph stats`
Returns a compact index health summary in a single zero-parse call. Reads `graph.json` and emits:
- `schema_version` — graph schema version (currently `"2"`)
- `generated_at` — UTC timestamp of the last `gograph build` run
- `packages`, `files`, `symbols`, `calls`, `imports` — core graph counts
- `routes`, `sqls`, `env_reads`, `test_edges` — domain-specific signal counts

No flags required. Supports `--json` for machine-readable output (standard JSON envelope).

**Token-saving benefit:** Agents can confirm the graph is populated and check its version/timestamp in one call, without reading `GRAPH_REPORT.md` or running `gograph stale`. Typical use: run at the start of any analysis session as a sanity check.

**MCP tool registered:** `gograph_stats` — no arguments, returns the same payload.

---

### New Flags

#### `gograph changes --git <ref>`
Extends the existing `gograph changes` command with a git-ref mode. Instead of comparing file modification times against `graph.json`, it runs `git diff --name-only <ref>` and returns symbols in the changed files.

- **Default mode** (`gograph changes`) is unchanged: mtime vs `graph.json` generated_at.
- **Git-ref mode** (`gograph changes --git <ref>`) returns `[MODIFIED]` symbols from files git reports as changed since that ref.
- Accepts any valid git ref: branch name, tag, commit SHA (e.g. `--git main`, `--git HEAD~5`, `--git v1.4.50`).
- Ref is validated against a positive allowlist `[A-Za-z0-9._/\-~^]+` to prevent injection.
- `NEW` and `DELETED` classification is not available in git-ref mode (requires a full baseline graph build from that ref). A note is printed in text mode.
- Supports `--json` for the standard machine-readable envelope (`query` field is set to the ref).

**Token-saving benefit:** Agents can scope symbol changes to a PR branch (`--git main`) or a release (`--git v1.4.50`) without reading files or rebuilding the graph.

---

### Documentation

- `README.md`: added `stats` to the features list and usage block; updated Change Detection bullet with `--git` flag.
- `docs/coding-agent-usage.md`: added `gograph stats`, `gograph changes --git <ref>` to the cheat sheet; `gograph_stats` to MCP tool registry; expanded change detection section.
- `gograph capabilities`: added `stats` and `changes --git <ref>` entries.
- `gograph --help`: added `stats` to INDEXING section; `changes --git <ref>` to CODE QUALITY section.

---

## v1.4.55 — 2026-05-22

### Other

- fix scripts/gen-release-notes.sh
- style: refactor code and tests with consistent indentation and add CLAUDE.md to .gitignore
- +RELEASE_NOTES.md file


---


## v1.4.55 — 2026-05-22

### Other

- fix scripts/gen-release-notes.sh
- style: refactor code and tests with consistent indentation and add CLAUDE.md to .gitignore
- +RELEASE_NOTES.md file


---


## v1.4.54 — 2026-05-18

### New Commands

#### `gograph explain <symbol>`
LLM-ready architectural narrative for any function, struct, or interface. Synthesizes callers (prod vs test split), callees (cross-package ratio), cyclomatic complexity, SQL exposure, env reads, HTTP routes, concurrency primitives, test coverage, interface satisfaction, and struct metadata into a single prompt-ready prose block with an opinionated role classification (e.g. high-traffic leaf utility, service orchestrator, HTTP handler, data transfer object). Designed to collapse 6-8 separate tool calls into one. Supports `--json`.

#### `gograph gate`
First enforcement command in gograph. Reads thresholds from `.gograph.yml` at the repository root and exits with a non-zero code if any configured metric is violated, making it suitable as a CI/CD pipeline step. Does not trigger a rebuild — operates on the already-built `graph.json`. Warns if the graph is stale.

Supported thresholds:

| Field | Type | Description |
|---|---|---|
| `max_complexity` | integer | Maximum cyclomatic complexity for any single function |
| `max_instability` | float | Maximum instability score (0.0–1.0) for any package |
| `max_god_object_methods` | integer | Maximum methods on any single struct |
| `allow_new_orphans` | bool | If false, any increase in unreachable symbol count fails the gate |
| `max_new_coupling_edges` | integer | Maximum new import edges versus the last build |

Each check prints a pass/fail status line with the configured threshold, actual worst value, and location. Baseline orphan and coupling edge counts are captured automatically on each `gograph build` run.

#### `gograph snapshot`
Captures the current architectural metric state under a named label. Snapshots are stored in `.gograph/snapshots/` as JSON files.

Subcommands:

| Subcommand | Description |
|---|---|
| `snapshot save <name>` | Capture metrics (symbols, orphans, god objects, complexity, instability, coupling edges) |
| `snapshot diff <name>` | Compare current graph against a snapshot — marks each metric as improved or WORSE |
| `snapshot list` | Tabular list of all saved snapshots |
| `snapshot drop <name>` | Delete a named snapshot |

Useful for tracking architectural health trends across a sprint, measuring refactor impact, or generating PR-level regression data.

---

### Improvements

- **Graph baseline persistence**: `gograph build` now captures the previous orphan count and coupling edge count before overwriting `graph.json`. This baseline is embedded in the new graph and consumed by `gograph gate` for delta comparisons — no separate state file required.
- **MCP server**: `gograph_explain` registered as a first-class MCP tool alongside all existing tools. Capabilities registry updated for agent auto-discovery.

---

### Documentation

- `README.md`: added `gate` and `snapshot` command examples to the command reference block.
- `docs/coding-agent-usage.md`: added `explain`, `gate`, and all four `snapshot` subcommands to the AI agent cheat sheet and MCP tool registry.
- `gograph capabilities`: updated with `gate` and `snapshot` entries.
- `gograph --help`: updated CODE QUALITY section with `gate` and `snapshot` descriptions.

---

## v1.4.53 — 2026-05-17

### New Commands

#### `gograph explain <symbol>`
*(Initial implementation shipped in this tag — see v1.4.54 for full description.)*

---

## v1.4.49 — 2026-05-16

### Fix

- **MCP auto-build on startup**: `gograph mcp` now automatically runs a graph build when started if no `graph.json` is found. Prevents agents from receiving empty results on a fresh clone without a manual build step.
- **Plugin installer path**: `gograph add-claude-plugin` now uses the absolute project path when writing the MCP server config, preventing path resolution failures when Claude Desktop launches from a different working directory.

---

## v1.4.47 — 2026-05-15

### New Commands

#### `gograph add-claude-plugin`
Single command that performs three installation steps:
1. Registers the MCP server in `claude_desktop_config.json` (Claude Desktop).
2. Injects steering rules into `~/.claude/CLAUDE.md` so Claude knows to use `gograph_*` tools instead of `grep` for Go symbol searches.
3. Installs a smart `PreToolUse` hook at `~/.claude/hooks/gograph-guard.sh` that intercepts `grep`/`rg` calls targeting Go symbols and redirects Claude to the appropriate `gograph` MCP tool.

The hook only intercepts patterns that look like Go identifiers (PascalCase/camelCase, 3+ characters). Legitimate searches in YAML, Markdown, SQL, or comment files are passed through unchanged.

---

## v1.4.45 — 2026-05-14

### New Commands

#### `gograph check`
Static policy checks using `.gograph/checks.json`. Supports `--uncommitted` to include staged changes and `--since <ref>` to include API drift against a baseline git reference.

#### `gograph boundaries`
Enforce package architecture layering constraints using `.gograph/boundaries.json`. Exits non-zero and prints the violating file if any package imports a layer it is not permitted to depend on. `--create` auto-generates a baseline `boundaries.json` from the current import graph.

---

## v1.4.44 — 2026-05-13

### Improvements

- **MCP tool parity**: expanded MCP server to full parity with CLI. All major query commands now registered as MCP tools. Capabilities registry made machine-readable for agent auto-discovery.

---

## v1.4.42 — 2026-05-12

### New Commands

#### `gograph endpoint <route>`
Full vertical slice for a single HTTP endpoint. Composes route resolution, handler symbol lookup, full BFS callee chain, SQL emitted, and env vars read into one response. Supports `--depth N`, `--json`, and `--include-tests`. Accepts a route pattern (e.g. `POST /api/users`) or a handler symbol name. Handler name is preferred — route pattern lookup only resolves flat string literals and fails with grouped routers (Gin Group, Echo Group, Chi).

---

## v1.4.41 — 2026-05-11

### New Commands

#### `gograph api --since <ref>`
Detects breaking API and contract changes between the current graph and a git reference. Identifies removed exported functions, changed signatures, and deleted types.

---

## v1.4.40 — 2026-05-10

### Fix

- **Multiline SQL in markdown report**: SQL queries containing newlines or carriage returns (raw string literals with embedded line breaks) now have whitespace collapsed before insertion into the markdown table. Fixes malformed report output.

---

## v1.4.39 — 2026-05-09

### New Commands

#### `gograph errorflow <term>`
Traces an error string heuristically from its definition up through the call chain to HTTP handlers. Complements `gograph trace` (which traverses backwards from entry points). Uses AST heuristics — no SSA required. Accepts a search term matching error message text.

#### `gograph review <symbol>` / `gograph review --uncommitted`
Post-edit review report. Aggregates the current AST state of modified files and answers: are all callers tested, did complexity increase, were new SQL or env reads introduced, were any interfaces broken. Run after editing, before committing.

---

## v1.4.38 — 2026-05-08

### New Commands

#### `gograph plan <symbol>` / `gograph plan --uncommitted`
Pre-edit change plan. Aggregates callers, tests, blast radius, SQL/env/route exposure into a single checklist before modifying a symbol. Designed to be run before any edit as the primary safety check.

#### `gograph boundaries` *(initial)*
*(See v1.4.45 for full release notes.)*

---

## v1.4.37 — 2026-05-08

### Fix

- **`gograph trace` performance**: rewrote the trace engine to use a precomputed reverse adjacency map and a single reverse BFS per matched error. Previous implementation performed a full forward BFS from every entry point to every error instance, causing combinatorial explosion on large codebases. Now resolves instantly regardless of codebase size.

---

## v1.4.36 — 2026-05-08

### Fix

- **Precise call graph enrichment**: `gograph build --precise` no longer overwrites the heuristic call edges collected in the base build. Enrichment is now additive — type-checked edges are merged in without discarding AST-inferred edges.

---

## v1.4.35 — 2026-05-08

### New Commands

#### `gograph fixtures <pkg>`
Find test helper structs and functions in test files for a given package. Distinct from `gograph tests` (which maps coverage to a symbol) — `fixtures` surfaces the test infrastructure itself.

#### `gograph globals <pkg>`
Find package-level variables, constants, and the functions that mutate them. Extended to include constants in this release.

---

## v1.4.32 — 2026-05-08

### New Commands

#### `gograph source <symbol>` — polymorphic method support
`gograph source` now returns all concrete implementations of a method when the named symbol is defined on an interface. Previously returned only the interface definition.

---

## v1.4.31 — 2026-05-08

### Improvements

- **`--files-only` flag**: all search and query commands now accept `--files-only`, which strips all structural output and returns a flat deduplicated list of file paths. Token-efficient for building file checklists without full context.

