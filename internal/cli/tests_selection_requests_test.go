package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mcpprotocol "github.com/mark3labs/mcp-go/mcp"
	"github.com/ozgurcd/gograph/internal/graph"
	mcpserver "github.com/ozgurcd/gograph/internal/mcp"
)

func writeSelectionFixture(t *testing.T, root string) {
	t.Helper()
	files := map[string]string{
		"go.mod":       "module example.com/sel\n\ngo 1.22\n",
		"base/base.go": "package base\n\nconst Limit = 3\n\ntype Gate struct{}\n\nfunc (Gate) Check() bool { return true }\n\nfunc B() int { return Limit }\n",
		"x/x.go":       "package x\n\nimport \"example.com/sel/base\"\n\nfunc X() int { return base.B() }\n",
		"x/x_test.go":  "package x\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) { _ = X() }\n",
		"y/y.go":       "package y\n\nimport \"example.com/sel/base\"\n\nfunc Y() bool { return base.Gate{}.Check() }\n\nfunc Y2() int { return base.B() }\n",
		"y/y_test.go":  "package y\n\nimport \"testing\"\n\nfunc TestY(t *testing.T) { _ = Y() }\n\nfunc TestY2(t *testing.T) { _ = Y2() }\n",
	}
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTestsSelectionRequests(t *testing.T) {
	root := t.TempDir()
	writeSelectionFixture(t, root)
	runGitForJSONTest(t, root, "init", "-q")
	runGitForJSONTest(t, root, "add", ".")
	runGitForJSONTest(t, root, "-c", "user.name=gograph test", "-c", "user.email=gograph@example.invalid", "-c", "commit.gpgSign=false", "commit", "-q", "-m", "initial")
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", ".", "--precise"); code != 0 {
		t.Fatal(stderr)
	}

	// --package with a stable ID's import path, and pkg::Method.
	out, stderr, code := run("tests", "example.com/sel/base::B", "--package", "example.com/sel/base", "--format", "go-test")
	if code != 0 || !strings.Contains(out, "go test example.com/sel/x") {
		t.Fatalf("--package accepts an import path: code=%d out=%s err=%s", code, out, stderr)
	}
	out, stderr, code = run("tests", "example.com/sel/base::Check", "--format", "go-test")
	if code != 0 || !strings.Contains(out, "go test example.com/sel/y -run '^(TestY)$'") {
		t.Fatalf("pkg::Method resolves the method: code=%d out=%s err=%s", code, out, stderr)
	}

	// A diff selection narrowed by --package.
	if err := os.WriteFile(filepath.Join(root, "base", "base.go"), []byte("package base\n\nconst Limit = 4\n\ntype Gate struct{}\n\nfunc (Gate) Check() bool { return true }\n\nfunc B() int { return Limit + 0 }\n\nconst Unused = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := run("build", ".", "--precise"); code != 0 {
		t.Fatal(stderr)
	}
	out, stderr, code = run("tests", "--uncommitted", "--format", "go-test", "--package", "y")
	if code != 0 || strings.Contains(out, "example.com/sel/x") || !strings.Contains(out, "go test example.com/sel/y") {
		t.Fatalf("--package narrows the diff selection to y: code=%d out=%s err=%s", code, out, stderr)
	}
	if !strings.Contains(stderr, "Unused") || !strings.Contains(stderr, "no recorded uses") {
		t.Fatalf("a new constant without uses is named: %s", stderr)
	}
	if _, stderr, code = run("tests", "--uncommitted", "--format", "go-test", "--package", "nosuch"); code == 0 || !strings.Contains(stderr, "matches no package") {
		t.Fatalf("an unknown --package is refused: %s", stderr)
	}
	if _, stderr, code = run("tests", "B", "--uncommitted"); code == 0 || !strings.Contains(stderr, "do not pass a symbol") {
		t.Fatalf("a symbol with --uncommitted is refused: %s", stderr)
	}

	// An empty selection says so.
	if _, stderr, _ = run("tests", "example.com/sel/base::B", "--format", "go-test", "--max-depth", "1"); !strings.Contains(stderr, "no test reaches example.com/sel/base::B within --max-depth 1") {
		t.Fatalf("an empty selection is explained: %s", stderr)
	}
}

func TestSinceSelectsFormerTestsOfDeletedDeclarationsFromTheBaseGraph(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":          "module example.com/del\n\ngo 1.22\n",
		"lib/lib.go":      "package lib\n\nfunc Old() int { return 1 }\n\nfunc Keep() int { return Old() }\n",
		"use/use.go":      "package use\n\nimport \"example.com/del/lib\"\n\nfunc U() int { return lib.Keep() }\n",
		"use/use_test.go": "package use\n\nimport \"testing\"\n\nfunc TestU(t *testing.T) { _ = U() }\n",
	}
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		runGitForJSONTest(t, root, append([]string{"-c", "user.name=gograph test", "-c", "user.email=gograph@example.invalid", "-c", "commit.gpgSign=false"}, args...)...)
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "base")
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", ".", "--precise"); code != 0 {
		t.Fatal(stderr)
	}
	// The historical graph of a precise working graph is precise.
	if out, stderr, code := run("--rev", "HEAD", "tests", "lib.Old", "--transitive"); code != 0 || !strings.Contains(out, "exact 1, possible 0") {
		t.Fatalf("--rev answers with exact edges: code=%d out=%s err=%s", code, out, stderr)
	}
	if err := os.WriteFile(filepath.Join(root, "lib", "lib.go"), []byte("package lib\n\nfunc Keep() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-q", "-am", "delete Old")
	if _, stderr, code := run("build", ".", "--precise"); code != 0 {
		t.Fatal(stderr)
	}
	out, stderr, code := run("tests", "--since", "HEAD~1", "--json")
	if code != 0 {
		t.Fatalf("since: %s", stderr)
	}
	if strings.Contains(out, "former callers are unknown") || !strings.Contains(out, `"stable_id": "example.com/del/lib::Old"`) || !strings.Contains(out, `"name": "TestU"`) {
		t.Fatalf("the deleted Old selects TestU from the base graph: %s %s", out, stderr)
	}

	// MCP gograph_tests reads the same base graph.
	g, err := loadGraph(root)
	if err != nil {
		t.Fatal(err)
	}
	previous := mcpserver.ExposeToolsForTesting
	handlers := make(map[string]func(context.Context, mcpprotocol.CallToolRequest) (*mcpprotocol.CallToolResult, error))
	mcpserver.ExposeToolsForTesting = handlers
	t.Cleanup(func() { mcpserver.ExposeToolsForTesting = previous })
	mcpserver.NewServer(g, func() (*graph.Graph, error) { return g, nil },
		func(string) (*graph.Graph, error) { t.Fatal("unexpected directory graph build"); return nil, nil },
		func(_ context.Context, ref string) (*graph.Graph, error) {
			return BuildBaselineGraphFromGitRefAtRoot(root, ref, func(dir string) (*graph.Graph, error) { return buildGraphWithTags(dir, nil) })
		},
		"test")
	request := mcpprotocol.CallToolRequest{}
	request.Params.Arguments = map[string]any{"since": "HEAD~1"}
	result, err := handlers["gograph_tests"](context.Background(), request)
	if err != nil || result == nil || result.IsError {
		t.Fatalf("MCP tests since: %+v %v", result, err)
	}
	text := mcpResultText(t, result)
	if strings.Contains(text, "former callers are unknown") || !strings.Contains(text, "example.com/del/lib::Old") || !strings.Contains(text, "TestU") {
		t.Fatalf("MCP selects TestU for the deleted Old from the base graph: %s", text)
	}
}
