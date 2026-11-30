---
title: "CI Architecture Gates for Go Repositories"
weight: 3
date: 2026-11-25
lastmod: 2026-11-30
description: "Enforce Go package boundaries, instability limits, cyclomatic complexity ceilings, and API drift checks in GitHub Actions with gograph."
---

Linters such as `golangci-lint` catch local defects and style issues inside individual files, whereas architectural drift occurs across package boundaries: an HTTP handler imports a database package directly, a core struct accumulates dozens of methods, or a pull request raises cyclomatic complexity in a hot path.

`gograph` provides deterministic CLI gates that enforce repository-wide structure directly from the compiled call and import graph.

---

## 1. Package Boundary Enforcement (`gograph boundaries`)

Define allowed import layers in a committed `gograph/boundaries.json` file so local runs and CI enforce the same architecture.

### Bootstrap a Baseline from Existing Code

On an existing repository, writing strict rules from scratch often fails on legacy imports. Generate a baseline matching current imports first:

```bash
gograph build . --precise
gograph boundaries --create
```

This writes `gograph/boundaries.json` grouping `internal/`, `pkg/`, and `cmd/` layers with zero initial violations. To tighten architecture incrementally, remove an unwanted import pattern from a layer's `may_import` list and commit the file.

### Example `gograph/boundaries.json`

```json
{
  "layers": [
    {
      "name": "domain",
      "packages": ["internal/domain/**"],
      "may_import": []
    },
    {
      "name": "service",
      "packages": ["internal/service/**"],
      "may_import": [
        "internal/domain/**",
        "internal/repository/**"
      ]
    },
    {
      "name": "handler",
      "packages": ["internal/handler/**"],
      "may_import": [
        "internal/domain/**",
        "internal/service/**",
        "github.com/gin-gonic/**"
      ]
    }
  ]
}
```

- Standard-library imports (first path segment without a dot) and same-layer imports are implicitly permitted.
- `gograph boundaries` exits non-zero and prints the violating file, line number, and import path on any breach.

---

## 2. Complexity, Instability and God-Object Gates (`gograph gate`)

`gograph gate` evaluates thresholds from a committed project-root `.gograph.yml` file and fails closed if `.gograph/graph.json` is stale.

### Initialize `.gograph.yml`

```bash
gograph gate init
```

Every key in `.gograph.yml` is optional; omit a key to disable that gate:

```yaml
# .gograph.yml — quality gates enforced by 'gograph gate'
max_complexity: 25
max_instability: 0.75
max_god_object_methods: 20
allow_new_orphans: false
max_new_coupling_edges: 5
```

Inspect current repository metrics before setting limits:

```bash
gograph complexity --no-tests --top 15
gograph coupling --internal-only
gograph godobj
```

> **Baseline-aware limits:** `allow_new_orphans` and `max_new_coupling_edges` compare against the immediately preceding persisted graph baseline and are skipped when no prior baseline exists.

---

## 3. Policy Checks, API Drift and Structural Predicates

For pull-request enforcement against `main`, combine `gograph api` and `gograph check`:

```bash
# Detect exported API additions, removals, and signature changes since main
gograph api --since origin/main

# Evaluate repository policy checks (boundaries, complexity, arity, changed-export tests)
gograph check --since origin/main
```

For machine-verifiable invariants in CI scripts, use `gograph validate` with closed structural predicates (`imports_only_from`, `callers_only_from`, `call_arg_constant`):

```bash
gograph validate --repo . --binding-json '{
  "schema_version": "gograph.binding.v1",
  "predicate": "callers_only_from",
  "subject": {"language": "go", "kind": "symbol", "id": "os/exec::Command"},
  "allow": [{"language": "go", "kind": "package", "id": "example.com/app/internal/runner"}],
  "required_precision": "precise"
}' --json
```

Exit codes are strictly tri-state: `0` (pass), `1` (conclusive violation with exact file:line rows), and `2` (cannot evaluate or invalid request).

---

## 4. GitHub Action (`ozgurcd/gograph@v1.7.30`)

Add an architecture-gate job in `.github/workflows/architecture.yml` using the root composite GitHub Action:

```yaml
name: Go Architecture Gates

on:
  pull_request:
    branches: [main]
  push:
    branches: [main]

permissions:
  contents: read

jobs:
  architecture:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0

      - uses: actions/setup-go@v5
        with:
          go-version-file: go.mod

      - name: Run gograph architecture gates
        id: gograph
        uses: ozgurcd/gograph@v1.7.30
        with:
          gates: 'auto,api'
          detect-tests: 'true'
          summary: 'true'
```

The action downloads the matching `Linux` or `Darwin` (`x86_64`/`arm64`) release archive, verifies its SHA-256 digest against `checksums.txt`, caches the binary in the runner tool cache, builds the repository graph, emits inline PR annotations (`::error` / `::warning`) from `boundaries`, `check`, `flow --no-tests`, and `api` findings, and appends collapsible `review` + `impact` (or `summary`) blocks to `GITHUB_STEP_SUMMARY`.

### Action Inputs

| Input | Default | Description |
|---|---|---|
| `version` | `''` | Release tag (`v1.7.30` or `1.7.30`). Defaults to a semver `github.action_ref` or the latest GitHub release. |
| `binary-path` | `''` | Path to a prebuilt `gograph` executable; skips release download when set. |
| `working-directory` | `'.'` | Go repository or module directory to analyze. |
| `precise` | `'true'` | Run type-checked `--precise` call-graph analysis. |
| `strict` | `'true'` | Pass `--strict` with `--precise` so type-check fallback fails closed. |
| `tags` | `''` | Comma-separated Go build tags passed to `--tags`. |
| `exclude-dirs` | `''` | Comma-separated repository-relative directories passed to `--exclude-dirs`. |
| `base-ref` | `''` | Git base ref for `--since` delta checks. Auto-detected from `github.base_ref` on `pull_request` events. |
| `gates` | `'auto'` | Comma-separated list of `auto`, `none`, `gate`, `boundaries`, `check`, `flow`, `api`. `auto` discovers only committed configs (`.gograph.yml`, `gograph/boundaries.json`, `gograph/checks.json`, `gograph/flow.json`) or explicit `*-config` inputs and ignores `.gograph/`. |
| `boundaries-config` | `''` | Explicit config path for `gograph boundaries --config`. |
| `check-config` | `''` | Explicit config path for `gograph check --config`. |
| `flow-config` | `''` | Explicit config path for `gograph flow --config`. |
| `fail-on-flow` | `'true'` | Fail the action when `gograph flow --no-tests` reports untrusted-data flows or incomplete analysis. |
| `detect-tests` | `'false'` | Opt-in: compute runnable `go test` lines since `base-ref` into `go-test-pattern`. |
| `summary` | `'true'` | Append collapsible PR review and blast-radius Markdown to `GITHUB_STEP_SUMMARY`. |

### Action Outputs

| Output | Values | Description |
|---|---|---|
| `gate-status` | `passed` \| `failed` | Overall result across all enabled gates. |
| `api-breaking` | `true` \| `false` \| `skipped` | Whether `gograph api --since <base-ref>` detected breaking Go API changes. |
| `go-test-pattern` | Multi-line string | Runnable `go test` lines from `gograph tests --since <base-ref> --format go-test` when `detect-tests: 'true'`. |

### Why `--precise --strict` in CI

By default, `gograph build . --precise` falls back to AST-only mode (`precision: precise_fallback`) and exits `0` when a package fails to compile. Keeping `precise: 'true'` and `strict: 'true'` (the action defaults) ensures CI fails loudly instead of evaluating gates on a degraded graph.

If you prefer running `gograph` directly without the composite action, install the binary and invoke `gograph build . --precise --strict`, `gograph boundaries`, `gograph gate`, and `gograph api --since origin/main` in shell steps.

## Related Documentation

- [Command Reference](/docs/command-reference/) — full flags for `boundaries`, `gate`, `check`, `api`, `validate`, `coupling`, and `complexity`
- [Tool Comparisons](/docs/comparisons/) — how `gograph` complements `golangci-lint` in CI
- [Engineering Workflows](/docs/workflows/) — pre-edit planning and post-edit review playbooks
