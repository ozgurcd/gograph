package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sourceGraphFixture(t *testing.T) (string, func(args ...string) (string, string, int)) {
	t.Helper()
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/light\n\ngo 1.22\n")
	writeTestFile(t, filepath.Join(root, "p", "p.go"), "package p\n\n// T is a type.\ntype T struct {\n\tName string // the name\n}\n\nfunc (t *T) Run() int { return helper() }\n\nfunc helper() int { return 1 }\n")
	writeTestFile(t, filepath.Join(root, "q", "q.go"), "package q\n\nfunc helper() int { return 2 }\n")
	writeTestFile(t, filepath.Join(root, "p", "tagged.go"), "//go:build specialcase\n\npackage p\n\nfunc Tagged() {}\n")
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatal(stderr)
	}
	return root, run
}

// The sidecars never change an answer, an error or a hint.
func TestSourceAnswersMatchWithAndWithoutSidecars(t *testing.T) {
	root, run := sourceGraphFixture(t)
	queries := [][]string{
		{"T"}, {"T.Run"}, {"T.Name"}, {"t.run"}, {"helper"}, {"helper", "--package", "q"}, {"p/p.go:helper"},
		{"p/p.go"}, {"p.go"}, {"p/p.go:8"}, {"p/p.go:1-3"}, {"p.go:1-3"}, {"p/p.go", "--lines", "3-6"},
		{"T", "--lines", "4-5"}, {"T", "--head", "1"}, {"p/p.go:900-901"}, {"p/p.go:3-1"},
		{"Tagged"}, {"p/tagged.go"}, {"p/tagged.go:1-3"}, {"p/tagged.go:Tagged"},
		{"Missing"}, {"p/missing.go:1-3"}, {"../outside.go:1-3"}, {"T", "T.Run"}, {"T", "Missing", "q/q.go:1-1"},
	}
	type answer struct {
		out, stderr string
		code        int
	}
	collect := func() []answer {
		var answers []answer
		for _, query := range queries {
			for _, flags := range [][]string{nil, {"--json"}, {"--no-refresh"}} {
				out, stderr, code := run(append(append([]string{"source"}, query...), flags...)...)
				answers = append(answers, answer{out, stderr, code})
			}
		}
		return answers
	}
	light := collect()
	for _, file := range []string{graphMetaFile, graphSymbolsFile} {
		if err := os.Remove(filepath.Join(root, file)); err != nil {
			t.Fatal(err)
		}
	}
	for i, full := range collect() {
		if light[i] != full {
			t.Errorf("source %v (variant %d)\nwith sidecars: %+v\nfull graph:    %+v", queries[i/3], i%3, light[i], full)
		}
	}
}

// A successful read does not decode graph.json: here its content is unusable
// while its size and modification time are unchanged.
func TestSourceReadsSidecarsInsteadOfGraph(t *testing.T) {
	root, run := sourceGraphFixture(t)
	path := filepath.Join(root, graphFile)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), int(info.Size())), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	for _, selector := range []string{"T.Run", "p/p.go:1-3"} {
		if out, stderr, code := run("source", selector); code != 0 || !strings.Contains(out, "p/p.go") {
			t.Errorf("source %s: code=%d out=%q stderr=%q", selector, code, out, stderr)
		}
	}
	// Line ranges need no declarations either.
	if err := os.Remove(filepath.Join(root, graphSymbolsFile)); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := run("source", "p/p.go:1-3"); code != 0 {
		t.Errorf("a line range needs only the meta sidecar: %s", stderr)
	}
	if _, _, code := run("source", "T.Run"); code == 0 {
		t.Error("without the symbols sidecar the (unusable) graph must be read")
	}
}

// A stale graph is still rebuilt from the full previous graph, and a later
// full query sees every record.
func TestSourceRefreshesStaleGraphInFull(t *testing.T) {
	root, run := sourceGraphFixture(t)
	writeTestFile(t, filepath.Join(root, "q", "q.go"), "package q\n\nfunc renamed() int { return 3 }\n")
	out, stderr, code := run("source", "q/q.go:3-3")
	if code != 0 || !strings.Contains(out, "renamed") || !strings.Contains(stderr, "rebuilt the stale graph") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	if out, stderr, code := run("callers", "p/p.go:helper"); code != 0 || !strings.Contains(out, "Run") {
		t.Fatalf("calls of unchanged files must survive the refresh: code=%d out=%q stderr=%q", code, out, stderr)
	}
	writeTestFile(t, filepath.Join(root, "q", "q.go"), "package q\n\nfunc again() int { return 3 }\n")
	if _, stderr, _ := run("source", "T.Run", "--no-refresh"); !strings.Contains(stderr, "graph is stale") {
		t.Fatalf("the stale warning is kept: %q", stderr)
	}
}
