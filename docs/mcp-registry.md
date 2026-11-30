# Official MCP Registry and MCPB Distribution

gograph is published to the official Model Context Protocol Registry as
`io.github.ozgurcd/gograph`. The Registry is currently in preview: its API,
stored data, and client support may change before general availability.

## Choose the installation path that matches your client

The available installation paths solve different problems:

| Path | What it installs | How MCP starts |
|---|---|---|
| Homebrew | The normal `gograph` CLI on `PATH` | Configure the client to run `gograph mcp <project-directory>` |
| `go install` | The normal `gograph` CLI in `GOBIN` or `GOPATH/bin` | Configure the client to run `gograph mcp <project-directory>` |
| Official Registry / MCPB | A self-contained, platform-specific bundle for an MCPB-capable client | The bundle prompts for the project directory and starts the bundled binary |
| Claude Code marketplace | gograph workflow guidance and plugin metadata | The `gograph` binary must still be installed and registered for the project |

Registry installation is therefore an alternative binary distribution path,
not another spelling of `brew install`, `go install`, or the Claude Code plugin
command. Clients that do not support MCPB should use the normal binary plus a
local stdio configuration.

## Registry discovery and configuration

Search for the exact server name:

```text
io.github.ozgurcd/gograph
```

During installation, the bundle asks for one required directory: the root of
the Go repository to analyze. Registry metadata identifies the package as a
local stdio MCPB; the bundle manifest represents the launch as an executable
plus two separate arguments:

```json
{
  "command": "${__dirname}/server/gograph",
  "args": ["mcp", "${user_config.project_directory}"]
}
```

This is equivalent to the following manual setup, without shell interpolation:

```bash
gograph mcp /absolute/path/to/go-project
```

The fixed bundle arguments intentionally keep `--persist-refresh` off. The
server therefore refreshes its working graph in memory and does not publish
refresh artifacts. Users who want successful refreshes to overwrite the
latest `.gograph` graph and reports must use a custom local MCP registration
that adds `--persist-refresh`; that mode does not update `.gitignore` and is
not a branch cache.

Restart running MCP processes after upgrading and check
`gograph_capabilities.version`. Existing processes do not hot-reload the binary
or tool schemas. See [query contracts](query-contracts.md) for snapshot-bound
pagination, native CLI/MCP payloads, cancellation, cache boundaries, and explicit
incomplete-change handling. Follow continuation cursors for a complete census;
never combine pages after a graph change invalidates the cursor.

To exclude unrelated broken directories, register a custom startup command such
as `gograph mcp /path/to/project --exclude-dirs=legacy,examples/broken`. The fixed
MCPB launch has no exclusion prompt. Match the repository build's selection and
restart the server; see [directory exclusions](build-selection.md).
For symlinked skill directories, v1.7.2+ supports
`--exclude-dirs=.claude/skills` through a temporary Go deletion overlay.
For Codex, follow [Codex MCP setup](codex-integration.md).

Select a different project directory for each repository-specific server
configuration. gograph anchors its graph, source refresh, configuration, Git
operations, and local session metadata to that analyzed project.

## Supported release targets

Each release provides a genuine MCPB ZIP containing `manifest.json`, `LICENSE`,
and one CGO-disabled, self-contained gograph executable. The four
OS/architecture targets are listed below. Bundles use `server/gograph`.
Darwin executables can use operating-system libraries. Windows binaries are
no longer built or published, starting with v1.7.4.

| Host | Go target | MCPB manifest platform | Asset suffix |
|---|---|---|---|
| macOS on Intel | `darwin/amd64` | `darwin` | `darwin_amd64.mcpb` |
| macOS on Apple silicon | `darwin/arm64` | `darwin` | `darwin_arm64.mcpb` |
| Linux x86-64 | `linux/amd64` | `linux` | `linux_amd64.mcpb` |
| Linux ARM64 | `linux/arm64` | `linux` | `linux_arm64.mcpb` |

Release assets use the complete pattern
`gograph_<version>_<goos>_<goarch>.mcpb`.

### Registry preview limitation: CPU selection

The current official `server.json` package format has no standardized OS or
CPU selector. The MCPB manifest can declare `darwin`, `linux`, or `win32`, but
has no standard CPU-architecture field, and clients see that manifest only
after downloading the bundle. Consequently, a Registry entry can list all four
valid packages but cannot guarantee that every client will automatically pick
the native one.

Choose the package whose filename matches the host architecture. If a client
does not expose that choice, install gograph with Homebrew or `go install` and
register `gograph mcp <project-directory>` manually. The asset filename is the
architecture discriminator; it is not a portable automatic-selection
mechanism.

## Local data and network behavior

An MCPB installation does not turn gograph into a hosted service:

- The server runs locally over stdio and opens no listening port.
- gograph sends no source, graph, query result, or session telemetry to a
  gograph service.
- Optional audit sessions write metadata under the selected project's
  `.gograph/sessions/` directory; raw query results are not logged there.
- Default indexing parses source locally and does not execute the target
  repository's binaries or tests.
- Linked directories and linked/special files for recognized Go build inputs
  are excluded, while unrelated non-Go regular-file/dangling links do not block
  precise analysis. Graph-directed source reads are confined to regular files
  beneath the selected project.
  Linked/non-regular `go.mod`, `go.sum`, `go.work`, `go.work.sum`, and
  `vendor/modules.txt` metadata is rejected before gograph or the Go toolchain
  reads it. Applicable `go.work` members may be siblings beneath the nearest
  real Git checkout; without one they remain beneath the workspace directory.
  Nested Git boundaries are not crossed, and their directories, `go.mod`, and
  optional `go.sum` are validated before `cmd/go`.
- Persisted `graph.json` must be a regular repository-confined file, and
  publication refuses a linked or non-directory `.gograph`. An unusable
  artifact is replaced by a safe in-memory startup graph unless durable MCP
  refresh publication is explicitly enabled.
- A persisted graph built under a different effective `GOWORK`, `GOFLAGS`, or
  tag selection is stale and not silently served. Run `gograph doctor --json`
  from the project to inspect the repository diagnostic.
- Saved `.json` baselines must be regular, non-linked files inside the selected
  project with the exact current source-policy marker. Persisted and baseline
  graph roots are metadata; the selected project root remains authoritative.
- Session state, boundary creation, relative wiki output, and other
  repository-controlled mutations use rooted regular-file operations and
  reject linked path components. Absolute wiki output is an explicit local
  destination whose generated descendants remain confined beneath it.
- Indexing invokes the installed Go toolchain for effective build context;
  precise repository package loading and `gograph doc` add further toolchain
  access. `doc` rejects filesystem-shaped queries. Repository package loading
  and `go doc` reject source-tree links `cmd/go` may inspect across the selected
  root plus its effective module root, or the workspace root and member trees
  (`.git` and `.gograph`
  are excluded from that walk) and are refused when build-input
  or module/workspace metadata
  validation fails, while dependency
  and toolchain resolution follow the user's configured module cache, proxy,
  and network policy and remain open-world.
- Graphs with a missing or unsupported source-policy marker are rebuilt. Use
  the current binary for untrusted repositories; older binaries do not enforce
  this confinement.

The selected project directory is intentionally visible to the local MCP
client because gograph must read its Go source, Go module/workspace metadata, Git metadata, ignore
rules, and gograph configuration to provide the requested analysis.

## Maintainer release process

The release implementation is pinned to these official formats and tools:

| Component | Pinned version |
|---|---|
| Registry `server.json` schema | `2025-12-11` |
| MCPB manifest schema | `0.4` |
| MCPB schema provenance/tooling reference | `@anthropic-ai/mcpb` `2.1.2` |
| Release Go compiler | `1.27.1` |
| Registry publisher | `mcp-publisher` `1.7.9` |
| GoReleaser local/CI gate | `v2.17.0` |
| Grype GitHub Actions gate | `v0.116.1` |

Treat changes to any pin as a compatibility change: review the official schema
and release notes, update the vendored validation input and tests, and verify
all four targets before changing it. Do not download an unverified moving
`latest` publisher in CI. The release workflow checks the pinned publisher
archive's SHA-256 digest and embedded version before execution.

For a new patch release, first commit the feature or fix on an attached branch
whose HEAD includes the latest official `main`, and leave the worktree clean.
Before preparing bundle hashes, check `go version` against the Go version in
`go.mod`: the exact patch version must match. Deterministic
bundles are reproducible for the same compiler and inputs, not across compiler
versions. The release workflow compares rebuilt hashes with committed
`server.json` and refuses publication when they differ.
Then run the same command used before Registry support:

```bash
make release
```

The target requires no manually supplied version. It computes the next patch
version and fails closed unless HEAD is attached to a branch, the selected
remote's `main` is an ancestor of HEAD, the worktree is clean, the current
version has a remote baseline tag in that history, and the next version, local
and remote tag, GitHub release, and Registry record are all unused. The
selected remote must push to the official `ozgurcd/gograph` repository; use
`make release RELEASE_REMOTE=upstream` when that remote is not named `origin`.
It then:

1. Updates the version metadata and builds the four deterministic MCPBs.
2. Renders `server.json` from their immutable versioned URLs and SHA-256
   hashes.
3. Runs the complete repository verification suite, validates the schemas,
   manifests, archive layouts, executable paths, version agreement, URLs, and
   hashes, and smoke-tests MCP initialization and `tools/list` from the native
   bundle. It also verifies/tidies modules, runs `go vet`, disables the Go test
   cache for the normal and race suites, and builds all ordinary release
   archives with a pinned, non-publishing GoReleaser snapshot whose MCPB and
   output paths remain inside the temporary release transaction. Grype scans
   the declared module graph in `go.mod`, the freshly rebuilt native binary,
   and, through a GoReleaser build hook, every binary GoReleaser builds before
   it is archived. The hosted release job runs the same hook on the build it
   publishes, so the scanned bytes are the published ones. MCPBs retain their
   separate schema/layout/hash/build-metadata and native smoke verification.
4. Commits only the generated version/release metadata and creates an
   annotated `v<version>` tag at that exact verified commit.
5. Atomically pushes the exact verified commit to the official remote's `main`
   together with the tag, so neither remote reference advances alone. The tag
   starts the GitHub Actions release workflow.

The checked-out branch remains the release source and stays checked out. The
coordinator does not check out, merge, rebase, force-push, move local `main`,
or push the source branch ref. This lets `git commit` followed by `make release`
work directly from a fast-forward topic or agent branch while keeping remote
`main` as the only publication branch.

A rerun at the same already-tagged release commit recognizes the release and
does not increment the patch version again. For CI or advanced diagnosis of a
prepared release state, run `make release-verify`; it performs the complete
local release gate against the currently declared version without committing,
tagging, or pushing. The gate never treats a repository-wide `grype dir:.`
result as release evidence: ignored historical artifacts can be stale, so
only the explicit current inputs above are scanned. CLI subprocess tests also
compile a current ephemeral executable and use isolated fixtures instead of
trusting `bin/` or an ambient `.gograph/graph.json`. `make release-dry-run`
instead exercises automatic patch preparation plus the same gates and
immutable-state checks, then restores the metadata without creating any ref
or remote change. If an atomic push fails, the verified local release commit
and tag are retained. Rerunning
`make release` retries that same version if remote `main` still allows the
fast-forward. If the unchanged release commit later lands on remote `main`, a
rerun verifies it and atomically publishes only the missing tag while leaving
the newer `main` tip unchanged. An incompatible remote advance fails closed
and requires manual reconciliation of the unpublished local commit and tag.
Protected-branch policy may also require repository-specific approval before
the atomic push can succeed.

### Intentionally prepared minor releases

Automatic version selection is patch-only. For an owner-approved minor version,
prepare it explicitly: align `.bumpversion.cfg` and `plugin.json`, give the new
`RELEASE_NOTES.md` section its version/date, build all four MCPBs with that version
into a new repository-local temporary directory, and use `render-server` to
generate `server.json` from their actual hashes. Commit the aligned metadata
and create an annotated local `v<version>` tag at that exact commit.

Then run `make release` from that clean tagged commit. The existing resume path
verifies the committed metadata against newly rebuilt bundles, runs the complete
release gate, checks that the version is unpublished, and atomically pushes the
commit and tag without incrementing the version. Do not push the prepared tag
before this verification, reuse a published version, or move an existing tag.

### Release preparation (`make bump-patch`, `bump-minor`, `bump-major`)

`make bump-patch`, `make bump-minor`, and `make bump-major` run
`go run ./cmd/mcpb-release prepare --repository-root . --bump <kind>`. The
command reads the aligned current version, updates `.bumpversion.cfg` and
`plugin.json`, promotes `## Unreleased` in `RELEASE_NOTES.md` to
`## vNEXT — YYYY-MM-DD` (failing closed if `## Unreleased` is missing or
empty, and staying idempotent if `## vNEXT — YYYY-MM-DD` already exists),
builds all four deterministic `.mcpb` bundles once in `.release-work/`,
writes `server.json`, runs bundle verification and native MCP smoke tests,
rolls back all owned files if any step fails, and prints the exact
`git add ... && git commit -m "Bump version: OLD → NEXT"` command for a
release PR.

Once the release PR merges into `main` (as a GitHub merge commit or squash
merge), pull `main` and run `make release`. The coordinator detects the
prepared release commit (on `HEAD` or `HEAD^2`), validates `RELEASE_NOTES.md`
and deterministic `server.json` bytes, passes `MCPB_PREBUILT=1` to
`make release-verify` so bundles are not built twice, and pushes the
annotated `vNEXT` tag to trigger publication. Pull-request CI also compares
`server.json` with a fresh render whenever the declared version has no tag
yet and verifies that embedded `RELEASE_NOTES.md` covers `current_version`.

GoReleaser publishes the ordinary archives, four MCPBs, `server.json`, and
checksums from the verified tag. The workflow then idempotently reconciles the
generated Homebrew cask, waits until every Registry-referenced asset is
publicly available, authenticates with `mcp-publisher login github-oidc`, and
publishes without a long-lived Registry token. Post-publication checks query
the exact Registry name and version, download and hash every package, repeat
the native MCP smoke test, and confirm the ordinary archives, checksums, and
Homebrew cask remain intact.

Release jobs are safe to rerun only when the already-published GitHub and
Registry metadata match exactly. A mismatch must fail closed; publication must
never overwrite an existing version. The repository's independent schema and
artifact verification is the release gate—do not substitute the standalone
`mcp-publisher validate` command from publisher 1.7.9, whose installed command
surface is not a dependable validation contract.

If the tag-triggered workflow fails before publication, fix the workflow on
`main` and dispatch the existing tag without moving it:

```bash
gh workflow run release.yml --ref main -f tag=vX.Y.Z
```

The recovery path checks out the named tag, dereferences it, requires that
exact commit to be contained in `origin/main`, and repeats every release gate.
It is not permission to delete, recreate, or retarget the tag.
