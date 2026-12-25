package cli

// memoryHelp is printed by `gograph help memory`.
const memoryHelp = `MEMORY: how much gograph uses, and how to choose.
No setting changes an answer: every mode runs the same analysis and writes the
same graph.

--optimize <mode>, or GOGRAPH_OPTIMIZE=<mode> for every call
  speed      collects garbage seldom. Fastest; about twice the memory of balanced.
  balanced   the default.
  memory     analyzes less at a time, keeps idle records in a temporary file
             that is gone when the build ends, and returns freed memory at
             once. Somewhat slower, two to three times the processor time.
  It covers every command: builds, automatic rebuilds before a query, --rev
  graphs, workspace builds, gograph mcp and queries. A flag wins over the
  variable; --memory-mode=<mode> of build, workspace build and mcp wins over
  both. The older names standard (balanced) and low (memory) still work.

--max-memory=<size>   with memory mode only, e.g. 1GiB: a soft target for the Go
  runtime. gograph never drops facts to meet it: below what an analysis needs,
  it only spends more processor time.

WHAT DECIDES THE PEAK
  A precise build type-checks one package at a time together with its tests, so
  your largest package decides: Go cannot check half a package. Splitting a very
  large package, or its tests, lowers the peak more than any setting. gograph
  build . without --precise and queries need far less.

BUILDS AT THE SAME TIME
  At most 2 type-checked analyses of large projects (300 Go files or more) run
  at a time for one user on one machine, over all checkouts, terminals and MCP
  servers. Another one says that it waits. A process that dies frees its place.
  After GOGRAPH_BUILD_WAIT (default 10m) it starts all the same.
  GOGRAPH_MAX_BUILDS  how many (default 2; 0 = no limit)

DISK
  GOGRAPH_CACHE_MAX   shared precise graphs (default 4GiB; 0 = none)
  GOGRAPH_REVS_MAX    graphs of other commits, per repository (default 2GiB)
  Details: gograph help caches

A GOGC or GOMEMLIMIT you set yourself is respected.
`
