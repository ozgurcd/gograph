# AGENTS.md

# Project authority

Current source, tests, generated CLI/MCP contracts, release artifacts, and live
services are the source of truth for behavior. `llm-wiki/` stores durable
decisions, rationale, security constraints, provenance, and cross-session
context; it is not a substitute for verifying the code or current external
state. Generated gograph wiki pages are caches and must be freshness-checked
before use.

# Conditional Scrinium use

Do not start Scrinium, call `capabilities`, or create a Scrinium session for a
read-only question, repository status check, trivial edit, or ordinary change
that creates no durable cross-session knowledge. A code or documentation change
by itself does not require a Scrinium session.

Use Scrinium when the task will create or update maintained `llm-wiki/`
content, or when a material architecture, security, release, governance, or
externally sourced decision should persist for future agents.

When Scrinium is required:

1. Start one server for the working session with `scrinium ./scrinium.json`.
2. Call `capabilities` once for that server connection, then call
   `begin_session`.
3. Read `index.md` and `agent-rules.md`, which Scrinium requires before wiki
   writes. Read only the additional pages directly relevant to the task; do not
   preload the whole wiki.
4. Make project changes and write only durable knowledge through Scrinium.
   Do not log routine implementation details, formatting cleanup, or facts that
   are already obvious from source control.
5. Update `log.md`, `index.md`, and `source-registry.md` only when
   `session_status` requires them. Use one concise log entry per material
   outcome.
6. Call `session_status` and `finish_session` before reporting completion of a
   session that was started. Do not call them when no Scrinium session exists.

Protected pages must use Scrinium's draft workflow. Scrinium governs writes
made through its tools; it is workflow assistance, not a security boundary for
arbitrary filesystem edits.



## gograph (v1.7.21+)

Index first: `gograph build . --precise` (add `--tags=integration` if tagged tests matter).
`gograph capabilities` (MCP: `gograph_capabilities`) starts with a task index; check it before guessing a command.

### Choosing and running tests
- After editing, before running tests:
  `gograph tests --uncommitted --format go-test --max-depth 3`
  Run only the `go test` lines it prints. Drop `--max-depth` to get every test that reaches the change;
  add `--exact-only` to skip paths through interfaces or other dynamic calls.
  MCP: `gograph_tests` with `uncommitted=true, max_depth=3`.
- Changes since a branch: `gograph tests --since main --format go-test`.
- One symbol: `gograph tests <Symbol> --format go-test` (MCP: `symbol=<Symbol>, select=true`).
- Tests reaching a symbol: `gograph tests <Symbol> --transitive`. It prints a summary by depth first,
  then 50 tests per page, nearest first; use `--cursor` for more and `--max-depth N` to stay close.
- "Unselected" entries (changed types or constants, or functions not yet indexed) are not covered by
  the selection: rebuild the index, or pick tests yourself.

### Coverage gaps
- `go test -coverprofile=cover.out ./...`, then:
  - `gograph uncovered --uncommitted --coverprofile cover.out`: changed lines no test executed.
  - `gograph untested --coverprofile cover.out`: functions never executed.
- Without a profile: `gograph untested --exclude-interface-methods --top 20`.

### Before editing / reviewing
- `gograph plan <Symbol>`: callers, tests and risks; it ends with the exact next commands.
- `gograph impact <Symbol>` or `gograph impact --uncommitted`: blast radius.
- `gograph review --uncommitted` after editing.

### Policies (files in the committed `gograph/` directory)
- `gograph boundaries` (`gograph/boundaries.json`), `gograph check` (`gograph/checks.json`).
- `gograph flow --no-tests` (`gograph/flow.json`). The policy can declare custom sources, sinks and
  argument sanitizers; `--package <path>` narrows the analysis.
- Enforce rules with `gograph validate --repo . --binding-json '<binding>' --json` using
  `imports_only_from`, `callers_only_from` or `call_arg_constant`. It prints every violating file:line;
  exit codes are 0 pass, 1 fail, 2 cannot evaluate.

### Other
- `gograph complexity --no-tests --top 20` for production hot spots.
- `gograph whatsnew` for what changed in the installed version.
- Use `file.go:Receiver.Method` for methods; a bare `file.go:Name` never matches a method.
