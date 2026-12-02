package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writePackageScopeFixture writes two packages that declare the same names,
// so --package has something to choose between.
func writePackageScopeFixture(t *testing.T, root string) {
	t.Helper()
	files := map[string]string{
		"go.mod":         "module example.com/ps\n\ngo 1.22\n",
		"a/a.go":         "package a\n\ntype Opt struct{ N int }\n\nfunc Run() string { return \"alpha message\" }\n\nfunc Call() int { return Helper() }\n\nfunc Helper() int { return Leaf() }\n\nfunc Leaf() int { return Opt{N: 1}.N }\n",
		"a/a_test.go":    "package a\n\nimport \"testing\"\n\nfunc TestRun(t *testing.T) { _ = Opt{N: 2}; _ = \"alpha test message\" }\n",
		"b/b.go":         "package b\n\ntype Opt struct{ N int }\n\nfunc Run() string { return \"beta message\" }\n",
		"nested/b/b2.go": "package b\n\nfunc Other() string { return \"gamma message\" }\n",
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
}

func TestPackageScopeFlags(t *testing.T) {
	root := t.TempDir()
	writePackageScopeFixture(t, root)
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatal(stderr)
	}

	// query --package keeps one package's rows, by name, directory or import path.
	for _, pkg := range []string{"a", "./a", "a/", "example.com/ps/a"} {
		out, stderr, code := run("query", "Run", "--package", pkg)
		if code != 0 || !strings.Contains(out, "a/a.go") || strings.Contains(out, "b/b.go") {
			t.Fatalf("query --package %s: code=%d out=%s err=%s", pkg, code, out, stderr)
		}
	}
	// A name shared by two directories keeps both and says so.
	out, stderr, code := run("query", "message", "--package", "b")
	if code != 0 || !strings.Contains(stderr, `--package "b" matched 2 packages: b, nested/b`) {
		t.Fatalf("a shared package name is reported: code=%d out=%s err=%s", code, out, stderr)
	}
	if _, stderr, code = run("query", "Run", "--package", "nosuch"); code == 0 || !strings.Contains(stderr, `no indexed package matches --package "nosuch"`) {
		t.Fatalf("an unknown --package is refused: code=%d err=%s", code, stderr)
	}
	// A filter that removes every row says the matches lie elsewhere.
	if _, stderr, _ = run("query", "Helper", "--package", "b"); !strings.Contains(stderr, `matching row(s) lie outside --package "b"`) {
		t.Fatalf("an emptied --package result is explained: %s", stderr)
	}
	if _, stderr, code = run("query", "Run", "--pkg", "a"); code == 0 || !strings.Contains(stderr, "use --package") {
		t.Fatalf("--pkg points at --package: code=%d err=%s", code, stderr)
	}

	// query with only a scope lists that scope's declarations.
	out, stderr, code = run("query", "--path", "a/a.go")
	if code != 0 || !strings.Contains(out, "Helper") || !strings.Contains(out, "Opt") || strings.Contains(out, "TestRun") {
		t.Fatalf("query --path FILE without a term: code=%d out=%s err=%s", code, out, stderr)
	}
	out, stderr, code = run("query", "--package", "a", "--no-tests")
	if code != 0 || !strings.Contains(out, "Leaf") || strings.Contains(out, "TestRun") || strings.Contains(out, "b/b.go") {
		t.Fatalf("query --package without a term: code=%d out=%s err=%s", code, out, stderr)
	}
	if _, stderr, code = run("query"); code == 0 || !strings.Contains(stderr, "usage: gograph query") {
		t.Fatalf("query without a term or scope is refused: code=%d err=%s", code, stderr)
	}

	// strings --package filters, and still needs a term.
	out, stderr, code = run("strings", "message", "--package", "a", "--no-tests")
	if code != 0 || !strings.Contains(out, "alpha message") || strings.Contains(out, "beta") || strings.Contains(out, "alpha test") {
		t.Fatalf("strings --package: code=%d out=%s err=%s", code, out, stderr)
	}
	if _, stderr, code = run("strings", "--package", "a"); code == 0 || !strings.Contains(stderr, "usage: gograph strings") {
		t.Fatalf("strings without a term is refused: code=%d err=%s", code, stderr)
	}

	// literals --no-tests drops test-file sites.
	out, stderr, code = run("literals", "a.Opt")
	if code != 0 || !strings.Contains(out, "a_test.go") {
		t.Fatalf("literals keeps test sites by default: code=%d out=%s err=%s", code, out, stderr)
	}
	out, stderr, code = run("literals", "a.Opt", "--no-tests")
	if code != 0 || strings.Contains(out, "a_test.go") || !strings.Contains(out, "a/a.go") {
		t.Fatalf("literals --no-tests: code=%d out=%s err=%s", code, out, stderr)
	}

	// source --package picks one of several same-named declarations.
	if _, stderr, code = run("source", "Run"); code == 0 || !strings.Contains(stderr, "ambiguous") {
		t.Fatalf("source Run is ambiguous without --package: code=%d err=%s", code, stderr)
	}
	out, stderr, code = run("source", "Run", "--package", "b")
	if code != 0 || !strings.Contains(out, "beta message") || strings.Contains(out, "alpha") {
		t.Fatalf("source --package: code=%d out=%s err=%s", code, out, stderr)
	}
	if _, stderr, code = run("source", "Helper", "--package", "b"); code == 0 || !strings.Contains(stderr, `"Helper" is not declared in --package "b"; it is declared in a/a.go`) {
		t.Fatalf("source --package names where a symbol lives: code=%d err=%s", code, stderr)
	}
	if _, stderr, code = run("source", "a/a.go:Run", "--package", "a"); code == 0 || !strings.Contains(stderr, "not file selectors") {
		t.Fatalf("source --package refuses file selectors: code=%d err=%s", code, stderr)
	}
	if _, stderr, code = run("source", "Run", "--package", "a", "--lines", "1-2"); code == 0 || !strings.Contains(stderr, "do not combine it with --lines") {
		t.Fatalf("source --package refuses --lines: code=%d err=%s", code, stderr)
	}

	// callers and callees take --max-depth as --depth.
	for _, command := range [][]string{{"callers", "Leaf"}, {"callees", "Call"}} {
		depth, _, code1 := run(append(command, "--depth", "2")...)
		maxDepth, stderr, code2 := run(append(command, "--max-depth", "2")...)
		if code1 != 0 || code2 != 0 || depth != maxDepth || !strings.Contains(maxDepth, "depth 2") {
			t.Fatalf("%s --max-depth equals --depth: %d/%d\n%s\n---\n%s\nerr=%s", command[0], code1, code2, depth, maxDepth, stderr)
		}
	}
}
