package cli

// testMemoryHelp is printed by `gograph help test-memory`: the full test
// memory reference, kept out of the main help so `gograph tests --help` stays
// short. Sections are ordered by how often an agent needs them.
const testMemoryHelp = `TEST MEMORY: never rerun a Go test that already passed on identical inputs,
in this or any other worktree or clone of the repository.

RUN THIS
  gograph tests --uncommitted --skip-passed --run
  gograph tests --since main --skip-passed --run --go-flags '-race'
  gograph tests <symbol> --skip-passed --run
  It selects the tests that reach the change, drops those that already passed
  on identical inputs, runs the rest with go test -json, prints go test's
  output, records every pass and failure, and exits 1 when go test fails.
  "gograph tests: no test to run" means every selected test already passed.

FLAGS
  --skip-passed   drop selected tests that passed on identical inputs
                  (with --format go-test the printed commands omit them).
  --run           run the selection: one go test for all packages, the
                  selection's -tags, --go-flags, -json, whole top-level tests,
                  no benchmarks; record the results.
  --record F      record a go test -json run gograph did not start (F is a
                  file, or - for stdin): go test -json ./... | gograph tests --record -
                  Only for runs of gograph's printed commands with whole
                  top-level tests. Prefer --run.
  --go-flags 'F'  go test flags of the run, e.g. '-race -count=1'. Refused:
                  -run -skip -list -bench -fuzz -json -tags -c -o (gograph
                  picks the tests, -tags and -json; use gograph --tags).
                  To run chosen tests, name them: gograph tests <TestName> --run.
  --input P       a repository file or directory the tests read through a
                  computed path (repeatable).
  --trust-env     accept the inputs listed under REFUSALS as stable.
  --max-time D    with --run: stop go test after D (e.g. 20m) and exit 1;
                  packages that already finished stay recorded.
  --stop-on-fail  with --run: stop go test after the first failing package.
  Each package is recorded as soon as go test reports it, so a run that is
  stopped or killed keeps every package that finished.
  --go-flags, --input, --trust-env and --tags are part of the key: use the
  same values when recording and when skipping, or nothing matches.

A PASS IS REUSED ONLY WHEN ALL OF THESE ARE UNCHANGED
  - every file in the test's package directory and in each in-module package
    it imports, transitively (testdata and other non-Go files included);
  - repository paths the code names as literals ("../fixtures/x.json",
    filepath.Join("..", "fixtures", "x.json")), resolved from the package dir;
  - go.mod, go.sum, vendor/, the exact Go version (go env GOVERSION), build
    tags, GOOS/GOARCH/cgo, build environment (GOFLAGS, CGO_*, GOEXPERIMENT,
    GODEBUG, ...), and env vars the code reads by a constant name (a literal,
    or a constant or constant expression);
  - --go-flags, --input, --trust-env.
  A failed test is forgotten, so it runs until it passes. A package that fails
  without a failing test (TestMain exit status, a leak check) records no passes.

REFUSALS: refused tests always run
  stderr: gograph tests: test memory unavailable for PKG (REASON); its tests run
          gograph tests: N of M selected test(s) in PKG reach K call(s) ...
          not recorded: PKG (REASON)
  Every refusing call is counted and the first 5 are named with file:line.
  With a --precise graph a call refuses only the tests that may reach it: a
  recorded call path, a method of a type the test constructs, holds or calls,
  or a package variable naming it. A function literal a package variable
  stores runs only when called and refuses only the tests that reach the
  variable. A call reached from a package initializer or TestMain, or any
  call in a graph built without --precise, refuses the whole package. Not seen: state one test leaves for another in globals.
  REASON                                         FIX
  the graph is stale                             gograph build . first
  go.work / go.mod replace to a local directory  none (inputs outside the repo)
  imports X, which is not in the graph           build without excluding X
  calls os.Environ, os.ExpandEnv, a computed     --trust-env, if the environment
    os.Getenv name, exec.Command(Context),         and started processes are
    os.StartProcess                                stable
  calls sql.Open, sqlx/gorm/pgx/pgxpool,         --trust-env, if the database or
    net.Dial*, grpc.Dial/NewClient, redis,         service state is stable
    mongo, amqp, nats, kafka, sarama clients
  Not refused (local, repeatable): net/http clients, httptest servers.
  Not seen: aliased imports of those packages, methods on dialer values, paths
  computed at run time (name them with --input), other ways to reach services.

OUTPUT (stderr unless marked)
  gograph tests: test memory: N skipped, M to run, K of P package(s) without
    memory, R test(s) not remembered because they reach inputs the key cannot see
  gograph tests: skipped N test(s) that already passed on identical inputs: pkg.TestA ...
  gograph tests: go test -tags=T -json PKG... -run '^(...)$'
  stdout: go test output, then
          recorded P passed and forgot F failed test(s) in N package(s) (goVERSION)
  JSON (--format go-test --skip-passed --json): previously_passed lists skipped
  tests; packages[].commands run the rest.

STORE
  GOGRAPH_TEST_MEMORY_DIR picks the directory (default <user cache>/gograph/tests;
  off disables memory). Kept under 256MiB, least recently used records first.
`
