BINARY    = gograph
BUILD_DIR = bin
CMD       = ./cmd/gograph
INSTALL   = /usr/local/bin
MCPB_VERSION ?= $(shell awk -F ' = ' '$$1 == "current_version" { print $$2 }' .bumpversion.cfg)
MCPB_OUTPUT  ?= .release-mcpb
MCPB_SERVER  ?= server.json
BENCHMARK_VERSION ?= $(MCPB_VERSION)
BENCHMARK_RESULT ?= benchmarks/results/gograph-v$(BENCHMARK_VERSION).json
RELEASE_REMOTE ?= origin
RELEASE_DIST ?= $(MCPB_OUTPUT)/goreleaser-dist
GRYPE ?= grype
override GORELEASER_VERSION := v2.17.0
override STATICCHECK_VERSION := v0.8.2
override GOLANGCI_LINT_VERSION := v2.14.0
override GOVULNCHECK_VERSION := v1.3.0

.PHONY: build test test-quick race verify benchmark format-check lint staticcheck govulncheck vulnerability-check release-artifact-vulnerability-check run-build clean bump-patch bump-minor bump-major install release release-dry-run release-verify release-go-check release-goreleaser-check mcpb-build mcpb-verify mcpb-smoke mcpb-check docs-check

build:
	$(eval VERSION := $(shell grep '^current_version' .bumpversion.cfg | awk '{print $$3}'))
	$(eval GIT_COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown"))
	$(eval DIRTY := $(shell git diff --quiet || echo '-dirty'))
	@mkdir -p $(BUILD_DIR)
	go build -ldflags "-X main.version=$(VERSION)-$(GIT_COMMIT)$(DIRTY) -X main.releaseVersionMarker=gograph-release-version=/$(VERSION)-$(GIT_COMMIT)$(DIRTY)/" -o $(BUILD_DIR)/$(BINARY) $(CMD)
	@echo "Built $(BUILD_DIR)/$(BINARY) v$(VERSION)-$(GIT_COMMIT)$(DIRTY)"

benchmark: build
	go run ./scripts/benchmark.go --suite benchmarks/suite.json --gograph-bin $(BUILD_DIR)/$(BINARY) --runs 3 --output $(BENCHMARK_RESULT) --demo-output docs-site/static/demo/data.json

release:
	go run ./cmd/mcpb-release auto-release --repository-root . --remote "$(RELEASE_REMOTE)"

release-dry-run:
	go run ./cmd/mcpb-release auto-release --repository-root . --remote "$(RELEASE_REMOTE)" --dry-run

release-verify: release-go-check test docs-check release-artifact-vulnerability-check

verify: release-go-check test docs-check

release-go-check:
	go mod verify
	go mod tidy -diff
	go vet ./...

# The GoReleaser build hook in .goreleaser.yaml Grype-scans every binary it
# builds, so the snapshot is also the release artifact vulnerability gate. The
# hook runs once per target in parallel and never updates the database, so the
# database is refreshed once here first.
ifeq ($(MCPB_PREBUILT),1)
MCPB_GORELEASER_PREREQ := mcpb-verify mcpb-smoke
else
MCPB_GORELEASER_PREREQ := mcpb-check
endif

release-goreleaser-check: $(MCPB_GORELEASER_PREREQ)
	go run ./cmd/mcpb-release render-goreleaser --repository-root . --input .goreleaser.yaml --output "$(MCPB_OUTPUT)/.goreleaser.snapshot.yaml" --mcpb-output "$(MCPB_OUTPUT)" --dist "$(RELEASE_DIST)"
	$(GRYPE) db update
	GRYPE="$(GRYPE)" go run github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION) release --snapshot --clean --skip=publish --config "$(MCPB_OUTPUT)/.goreleaser.snapshot.yaml"

release-artifact-vulnerability-check: release-goreleaser-check

# install only copies whatever is already in bin/ — no implicit build.
install:
	@test -f $(BUILD_DIR)/$(BINARY) || (echo "Run 'make build' first — $(BUILD_DIR)/$(BINARY) not found." && exit 1)
	sudo rm -f $(INSTALL)/$(BINARY)
	sudo cp $(BUILD_DIR)/$(BINARY) $(INSTALL)/
	@echo "Installed $(BINARY) to $(INSTALL)/"

format-check:
	@unformatted="$$(gofmt -l .)"; \
	if [ -n "$$unformatted" ]; then \
		echo "The following Go files are not formatted:"; \
		echo "$$unformatted"; \
		exit 1; \
	fi

lint:
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...

staticcheck:
	staticcheck --version | grep -F "(0.8.2)"
	staticcheck ./...

govulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

# Race tests run locally, not in CI: run `make race` before tagging a release.
race:
	go test -count=1 -race ./...

test-quick:
	go test -count=1 ./...

test: format-check vulnerability-check
	@echo "Running all unit tests and e2e integration tests with race detector..."
	go test -count=1 -race ./...
	@echo "Running linter..."
	$(MAKE) --no-print-directory lint
	@echo "Running static analysis..."
	$(MAKE) --no-print-directory staticcheck
	@echo "Running vulnerability check..."
	$(MAKE) --no-print-directory govulncheck

vulnerability-check: build
	@echo "Scanning declared source dependencies..."
	$(GRYPE) file:go.mod --fail-on high
	@echo "Scanning the freshly built native binary..."
	$(GRYPE) file:$(BUILD_DIR)/$(BINARY) --fail-on high

# Counts code that any package's tests run, not only its own package's.
test-coverage:
	go test -count=1 -coverpkg=./... -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

test-fuzz:
	@echo "Running FuzzConstructors for 5s..."
	go test -fuzz=FuzzConstructors -fuzztime=5s ./internal/search
	@echo "Running FuzzSchema for 5s..."
	go test -fuzz=FuzzSchema -fuzztime=5s ./internal/search

mcpb-build:
	go run ./cmd/mcpb-release build --version "$(MCPB_VERSION)" --output "$(MCPB_OUTPUT)"

mcpb-verify:
	go run ./cmd/mcpb-release verify --version "$(MCPB_VERSION)" --input "$(MCPB_OUTPUT)" --server "$(MCPB_SERVER)"

mcpb-smoke:
	go run ./cmd/mcpb-release smoke --version "$(MCPB_VERSION)" --input "$(MCPB_OUTPUT)"

mcpb-check: mcpb-build
	$(MAKE) mcpb-verify MCPB_VERSION="$(MCPB_VERSION)" MCPB_OUTPUT="$(MCPB_OUTPUT)" MCPB_SERVER="$(MCPB_SERVER)"
	$(MAKE) mcpb-smoke MCPB_VERSION="$(MCPB_VERSION)" MCPB_OUTPUT="$(MCPB_OUTPUT)"

docs-check:
	hugo --source docs-site --renderToMemory --minify

run-build:
	go run $(CMD) build .

clean:
	rm -rf $(BUILD_DIR) $(MCPB_OUTPUT)

bump-patch:
	go run ./cmd/mcpb-release prepare --repository-root . --bump patch

bump-minor:
	go run ./cmd/mcpb-release prepare --repository-root . --bump minor

bump-major:
	go run ./cmd/mcpb-release prepare --repository-root . --bump major
