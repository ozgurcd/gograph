package mcp_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
)

// packageScopeGraph has two packages that both declare Run and a test-file
// literal of a.Opt, so the package and no_tests arguments have work to do.
func packageScopeGraph(t *testing.T) *graph.Graph {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"a/a.go":      "package a\n\ntype Opt struct{}\n\nfunc Run() string { return \"alpha message\" }\n",
		"a/a_test.go": "package a\n\nvar _ = Opt{}\n",
		"b/b.go":      "package b\n\nfunc Run() string { return \"beta message\" }\n",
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
	return &graph.Graph{
		Root:  root,
		Build: &graph.BuildMetadata{Complete: true, Precision: graph.PrecisionAST},
		Packages: []graph.PackageNode{
			{ID: "a", Name: "a", ImportPathBestEffort: "example.com/ps/a", Dir: "a", Files: []string{"a/a.go", "a/a_test.go"}},
			{ID: "b", Name: "b", ImportPathBestEffort: "example.com/ps/b", Dir: "b", Files: []string{"b/b.go"}},
		},
		Files: []graph.FileNode{
			{ID: "a/a.go", Path: "a/a.go", PackageName: "a", Lines: 5},
			{ID: "a/a_test.go", Path: "a/a_test.go", PackageName: "a", Lines: 3},
			{ID: "b/b.go", Path: "b/b.go", PackageName: "b", Lines: 3},
		},
		Symbols: []graph.SymbolNode{
			{ID: "example.com/ps/a::Opt", Name: "Opt", Kind: graph.KindStruct, PackageName: "a", File: "a/a.go", Line: 3, EndLine: 3},
			{ID: "example.com/ps/a::Run", Name: "Run", Kind: graph.KindFunction, PackageName: "a", File: "a/a.go", Line: 5, EndLine: 5},
			{ID: "example.com/ps/b::Run", Name: "Run", Kind: graph.KindFunction, PackageName: "b", File: "b/b.go", Line: 3, EndLine: 3},
		},
		Literals: []graph.LiteralEdge{
			{TypeName: "Opt", File: "a/a.go", Line: 3, Function: "init"},
			{TypeName: "Opt", File: "a/a_test.go", Line: 3, Function: "init"},
		},
	}
}

func TestPackageScopeArguments(t *testing.T) {
	handlers := setupHandlers(t, packageScopeGraph(t))

	text := callTool(t, handlers["gograph_query"], map[string]any{"term": "Run", "package": "example.com/ps/b"})
	if !strings.Contains(text, "b/b.go") || strings.Contains(text, "a/a.go") {
		t.Fatalf("query package keeps one package: %s", text)
	}
	text = callTool(t, handlers["gograph_query"], map[string]any{"package": "a"})
	if !strings.Contains(text, "Opt") || !strings.Contains(text, "a/a.go") || strings.Contains(text, "b/b.go") {
		t.Fatalf("query with only package lists its declarations: %s", text)
	}
	if result := callToolResult(t, handlers["gograph_query"], map[string]any{"package": "nosuch"}); !result.IsError {
		t.Fatal("an unknown package must be refused")
	}

	text = callTool(t, handlers["gograph_strings"], map[string]any{"term": "message", "package": "b"})
	if !strings.Contains(text, "beta message") || strings.Contains(text, "alpha") {
		t.Fatalf("strings package keeps one package: %s", text)
	}

	text = callTool(t, handlers["gograph_source"], map[string]any{"symbol": "Run", "package": "a"})
	if !strings.Contains(text, "alpha message") || strings.Contains(text, "beta") {
		t.Fatalf("source package picks one declaration: %s", text)
	}
	if result := callToolResult(t, handlers["gograph_source"], map[string]any{"symbol": "Run", "package": "a", "lines": "1-2"}); !result.IsError {
		t.Fatal("source package with lines must be refused")
	}
	text = callTool(t, handlers["gograph_source"], map[string]any{"symbol": "a/a.go", "lines": "1-5", "head": 2})
	if !strings.Contains(text, "package a") || strings.Contains(text, "alpha message") || !strings.Contains(text, "// head: showing 2 of 5 lines; the rest is selector a/a.go:3-5") {
		t.Fatalf("source head keeps the first lines and names the rest: %s", text)
	}
	if text = callTool(t, handlers["gograph_source"], map[string]any{"symbol": "a/a.go:3-5"}); !strings.Contains(text, "alpha message") {
		t.Fatalf("the named rest selector reads the remaining lines: %s", text)
	}
	text = callTool(t, handlers["gograph_source"], map[string]any{"symbol": "Run", "package": "a", "head": 5})
	if !strings.Contains(text, "alpha message") || strings.Contains(text, "// head:") {
		t.Fatalf("source within head is unchanged: %s", text)
	}
	if result := callToolResult(t, handlers["gograph_source"], map[string]any{"symbol": "Run", "head": 0}); !result.IsError {
		t.Fatal("source head 0 must be refused")
	}

	all := callTool(t, handlers["gograph_literals"], map[string]any{"struct": "Opt"})
	production := callTool(t, handlers["gograph_literals"], map[string]any{"struct": "Opt", "no_tests": true})
	if !strings.Contains(all, "a_test.go") || strings.Contains(production, "a_test.go") || !strings.Contains(production, "a/a.go") {
		t.Fatalf("literals no_tests drops test sites:\n%s\n---\n%s", all, production)
	}
}
