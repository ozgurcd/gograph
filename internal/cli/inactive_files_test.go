package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/search"
)

// TestInactiveFilesAndNestedModules covers GG-D6: files excluded by build
// constraints are indexed by name only, ignore tools stay out, an edit to an
// inactive file makes the graph stale, and nested modules are named.
func TestInactiveFilesAndNestedModules(t *testing.T) {
	t.Setenv("GOOS", "darwin")
	t.Setenv("GOARCH", "amd64")
	t.Setenv("CGO_ENABLED", "0")
	root := t.TempDir()
	files := map[string]string{
		"go.mod":           "module example.com/inact\n\ngo 1.22\n",
		"app/a.go":         "package app\n\nfunc Shared() int { return helper() }\n",
		"app/h_darwin.go":  "package app\n\nfunc helper() int { return 1 }\n",
		"app/h_linux.go":   "//go:build linux\n\npackage app\n\nfunc helper() int { return 2 }\n\nfunc LinuxOnly() {}\n",
		"app/h_windows.go": "package app\n\nfunc helper() int { return 3 }\n",
		"app/gen.go":       "//go:build ignore\n\npackage main\n\nfunc main() { GeneratorSentinel() }\n\nfunc GeneratorSentinel() {}\n",
		"menubar/go.mod":   "module example.com/menubar\n\ngo 1.22\n",
		"menubar/m.go":     "package menubar\n\nfunc Menu() {}\n",
	}
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	_, stderr, code := run("build", ".")
	if code != 0 {
		t.Fatalf("build: %s", stderr)
	}
	if !strings.Contains(stderr, "nested module(s) with their own go.mod (menubar)") || !strings.Contains(stderr, "gograph build menubar") {
		t.Fatalf("the build names the skipped nested module: %s", stderr)
	}

	g, err := loadGraphIgnoringRev(root)
	if err != nil {
		t.Fatal(err)
	}
	constraints := map[string]string{}
	for _, file := range g.InactiveFiles {
		constraints[file.Path] = file.Constraint
	}
	if constraints["app/h_linux.go"] != "linux" || constraints["app/h_windows.go"] != "windows" {
		t.Fatalf("platform variants are inactive files: %+v", constraints)
	}
	if _, ok := constraints["app/gen.go"]; ok {
		t.Fatal("an ignore tool is not an inactive variant")
	}
	for _, s := range g.Symbols {
		if s.Name == "LinuxOnly" || s.Name == "GeneratorSentinel" {
			t.Fatalf("inactive declarations stay out of the active symbols: %+v", s)
		}
	}
	if len(g.Build.NestedModules) != 1 || g.Build.NestedModules[0] != "menubar" {
		t.Fatalf("nested modules are recorded: %+v", g.Build.NestedModules)
	}

	// query and source find inactive declarations, labelled.
	out, _, _ := run("query", "LinuxOnly")
	if !strings.Contains(out, "inactive: linux") || !strings.Contains(out, "app/h_linux.go:7") {
		t.Fatalf("query labels an inactive declaration: %s", out)
	}
	if out, _, _ = run("query", "GeneratorSentinel"); strings.Contains(out, "gen.go") {
		t.Fatalf("an ignore tool is not queryable: %s", out)
	}
	out, stderr, code = run("source", "helper")
	if code != 0 || !strings.Contains(out, "return 1") || !strings.Contains(out, "also declared in files excluded by build constraints: app/h_linux.go:helper (linux), app/h_windows.go:helper (windows)") {
		t.Fatalf("source names other-platform variants: code=%d out=%s err=%s", code, out, stderr)
	}
	out, stderr, code = run("source", "app/h_linux.go:helper")
	if code != 0 || !strings.Contains(out, "return 2") || !strings.Contains(out, "inactive: linux") {
		t.Fatalf("a file selector reads the inactive declaration: code=%d out=%s err=%s", code, out, stderr)
	}
	out, _, _ = run("callers", "LinuxOnly")
	if !strings.Contains(out, "declared only in files excluded by build constraints: app/h_linux.go (linux)") || !strings.Contains(out, "GOOS=linux gograph build .") {
		t.Fatalf("an empty call-graph answer explains the inactive declaration: %s", out)
	}
	if _, stderr, _ = run("source", "Menu"); !strings.Contains(stderr, "does not contain nested module(s) menubar") {
		t.Fatalf("a name not found mentions the nested module: %s", stderr)
	}
	if out, _, _ = run("source", "menubar/m.go"); !strings.Contains(out, "in nested module menubar") {
		t.Fatalf("a nested module file names its module: %s", out)
	}

	// An edit to only an inactive file makes the graph stale; the ignore tool
	// does not.
	if err := os.WriteFile(filepath.Join(root, "app/gen.go"), []byte(files["app/gen.go"]+"\n// edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if stale := search.Stale(g, root); stale.IsStale {
		t.Fatalf("an ignore tool edit does not make the graph stale: %+v", stale)
	}
	if err := os.WriteFile(filepath.Join(root, "app/h_linux.go"), []byte(files["app/h_linux.go"]+"\nfunc LinuxTwo() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stale := search.Stale(g, root)
	if !stale.IsStale || len(stale.InactiveFilesChanged) != 1 || stale.InactiveFilesChanged[0] != "app/h_linux.go" || len(stale.ChangedFiles) != 0 {
		t.Fatalf("an inactive edit makes the graph stale without changing selected files: %+v", stale)
	}

	// A graph built before inactive indexing is refreshed once.
	legacy := *g
	legacy.InactiveFiles = nil
	build := *g.Build
	build.InactiveIndexed = false
	legacy.Build = &build
	if !search.Stale(&legacy, root).IsStale {
		t.Fatal("a graph without inactive indexing is stale when inactive files exist")
	}
}
