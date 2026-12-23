package cli

// helpTopics are the pages `gograph help <topic>` prints. They are help
// pages, not commands.
var helpTopics = map[string]string{
	"test-memory": testMemoryHelp,
	"caches":      cachesHelp,
}

// cachesHelp is printed by `gograph help caches`: how gograph avoids repeated
// work across worktrees, kept out of the main help to keep it short.
const cachesHelp = `CACHES: how gograph avoids repeating work across worktrees and clones.
Nothing here changes answers: every reused result is checked against the
checkout first. Test memory has its own page: gograph help test-memory

SHARED PRECISE GRAPHS (gograph build . --precise)
  A complete precise graph is stored in <user cache>/gograph/graphs, keyed by
  the exact selected source files, build selection (tags, GOOS/GOARCH, cgo,
  excluded dirs, module files), vendored source, the exact Go version and the
  gograph build. Not the checkout path: any worktree or clone with the same
  content reuses it after verifying it against its own files.
  New entries use gzip. Older JSON entries remain readable and count toward
  the same disk limit. The checkout keeps graph.json as compact JSON.
  build output  "reused the precise graph stored for this exact source and
                build context"   = no type-checked analysis ran
                "running type-checked precision analysis" = it ran (and is
                stored for others)
  Not shared: an active go.work, or a go.mod replace to a local directory
  (their sources are outside the key). Builds of the same content at the same
  time analyze once; the others wait and reuse.
  GOGRAPH_CACHE_DIR   directory (off disables)
  GOGRAPH_CACHE_MAX   size cap, e.g. 8GiB (default 4GiB; least recently used
                      entries go first; 0 disables)

UNCHANGED CHECKOUT (gograph build)
  When the published graph already matches the source, build context and
  requested precision (and every report exists), build writes nothing and
  prints "graph is current for this source and build context; nothing
  written". --force rebuilds and rewrites.

PARTIAL READS (common queries)
  graph.meta.json, beside graph.json, records file digests and where each part
  of graph.json lies, and is used only for the graph.json it was written with.
  source, query, strings, node, callers, callees, impact, usages, plan, context,
  explore, tests and review read only the parts they need; stale and file line
  ranges read none. Otherwise, and with --rev, graph.json is decoded whole.
  An unchanged build adds the positions to an index of an older version.

ONE BUILD PER CHECKOUT
  A second gograph build of the same checkout waits for the first and prints
  "reused the graph the concurrent build just published" when that graph fits.
  A CLI query that finds no graph waits for a running build instead of failing.
  An MCP server never waits. Waits under 200ms print nothing; longer ones print
  "gograph build: waiting up to ..." or "gograph: waiting up to ...".
  GOGRAPH_BUILD_WAIT  bound, Go duration (default 10m; 0 = fail at once)

--rev TREES (gograph --rev <ref> <query>)
  The commit's tree and its graph (precise when the working graph is
  precise; AST otherwise or when the commit does not type-check) live in
  <user cache>/gograph/revs/<repository>/<commit>, shared by every worktree of
  the repository; worktrees building one tree's graph build it once. The first
  shared-mode query removes per-checkout .gograph/revs trees left by earlier
  versions ("gograph: removed N of per-checkout revision trees ...").
  Trees a command is reading are never removed. A tree keeps its graph as
  .gograph/graph.json.gz (about a tenth of graph.json); older trees are
  compressed when next read.
  GOGRAPH_REVS_DIR    base directory (off = per checkout in .gograph/revs)
  GOGRAPH_REVS_MAX    size cap per repository, e.g. 4GiB (default 2GiB; least
                      recently used trees go first; 0 = no cap)

ARTIFACT CEILING
  Whole graph, baseline, validation, MCP-reload, and workspace-overlay JSON
  reads reject files over the ceiling before allocation. A build reconstructs
  an oversized previous graph from source. This is not --max-memory.
  GOGRAPH_MAX_ARTIFACT_BYTES  size from 1MiB to 8GiB (default 1GiB; for example
                              2GiB). An invalid value refuses startup.
  --max-artifact-size <size>  the same for one command or gograph mcp server;
                              overrides the variable. A larger graph needs the
                              limit on every read, so prefer the variable then.
`
