package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTestsSelectionPathAndTransitiveHint checks that --path keeps the
// changes of one file or directory, refuses a path with no change and use
// without a change mode, and that an empty direct lookup counts the tests
// that reach the symbol through other functions.
func TestTestsSelectionPathAndTransitiveHint(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/broad\n\ngo 1.22\n")
	write("slots/s.go", "package slots\n\nfunc Code() int { return 1 }\n")
	write("slots/s_test.go", "package slots\n\nimport \"testing\"\n\nfunc TestCode(t *testing.T) { _ = Code() }\n")
	write("app/a.go", "package app\n\nfunc writeEnd() int { return 1 }\n\nfunc Run() int { return writeEnd() }\n")
	write("app/a_test.go", "package app\n\nimport \"testing\"\n\nfunc TestRun(t *testing.T) { _ = Run() }\n")
	git := func(args ...string) {
		runGitForJSONTest(t, root, append([]string{"-c", "user.name=gograph test", "-c", "user.email=gograph@example.invalid", "-c", "commit.gpgSign=false"}, args...)...)
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "base")
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatal(stderr)
	}
	write("slots/s.go", "package slots\n\nfunc Code() int { return 1 + 0 }\n")
	write("app/a.go", "package app\n\nfunc writeEnd() int { return 1 + 0 }\n\nfunc Run() int { return writeEnd() }\n")

	out, stderr, code := run("tests", "--uncommitted", "--format", "go-test", "--path", "app")
	if code != 0 || strings.TrimSpace(out) != "go test example.com/broad/app" {
		t.Fatalf("--path keeps the app changes: code=%d out=%q err=%s", code, out, stderr)
	}
	if _, stderr, code = run("tests", "--uncommitted", "--format", "go-test", "--path", "go.mod"); code == 0 || !strings.Contains(stderr, "no changed declaration is in go.mod; changed files: app/a.go, slots/s.go") {
		t.Fatalf("a path without changes is refused: code=%d err=%s", code, stderr)
	}
	if _, stderr, code = run("tests", "Run", "--path", "app"); code == 0 || !strings.Contains(stderr, "use it with --uncommitted or --since") {
		t.Fatalf("--path needs a change mode: code=%d err=%s", code, stderr)
	}
	if out, _, _ = run("tests", "writeEnd"); !strings.Contains(out, "no test calls writeEnd directly; 1 test(s) reach it through other functions") {
		t.Fatalf("an empty direct lookup counts reaching tests: %s", out)
	}
}
