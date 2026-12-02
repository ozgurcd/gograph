package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSelectorAndAnswerFixes covers selector forms and empty answers that
// used to fail silently or misleadingly.
func TestSelectorAndAnswerFixes(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/fixes\n\ngo 1.22\n")
	writeTestFile(t, filepath.Join(root, "internal", "app", "app.go"), `package app

import "io"

type Manager struct{ r io.Reader }

func (m *Manager) Read(p []byte) (int, error) { return m.r.Read(p) }

type Config struct{ Name string }

func (c Config) Validate() error { return nil }

func newLauncher() int { return 1 }

func Run() int { return newLauncher() }
`)
	writeTestFile(t, filepath.Join(root, "internal", "store", "store.go"), `package store

import "os"

type File struct{ f *os.File }

func (f *File) Read(p []byte) (int, error) { return f.f.Read(p) }
`)
	writeTestFile(t, filepath.Join(root, "internal", "app", "app_test.go"), `package app

import "testing"

func helperRun(t *testing.T) { t.Helper(); _ = Run() }

func TestHelper(t *testing.T) { helperRun(t) }

func TestReadName(t *testing.T) { _ = Config{}.Validate() }
`)
	writeTestFile(t, filepath.Join(root, "internal", "store", "store_test.go"), `package store

import "testing"

func TestStoreRead(t *testing.T) { _ = &File{} }
`)
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", ".", "--precise"); code != 0 {
		t.Fatal(stderr)
	}

	// A test helper selects the tests that call it.
	if out, stderr, code := run("tests", "helperRun", "--format", "go-test"); code != 0 || !strings.Contains(out, "TestHelper") {
		t.Fatalf("tests <helper>: code=%d out=%s err=%s", code, out, stderr)
	}
	// fixtures accepts a package directory.
	if out, _, _ := run("fixtures", "internal/app"); !strings.Contains(out, "helperRun") {
		t.Fatalf("fixtures <dir>: %s", out)
	}
	// node takes several selectors.
	if out, _, _ := run("node", "Config.Validate", "Manager.Read"); !strings.Contains(out, "Validate") || !strings.Contains(out, "Read") {
		t.Fatalf("node with two selectors: %s", out)
	}
	// query accepts Receiver.Method.
	if out, _, _ := run("query", "Config.Validate"); !strings.Contains(out, "(Config).Validate") {
		t.Fatalf("query Receiver.Method: %s", out)
	}
	// source notes a match that differs only in case.
	if out, _, code := run("source", "newlauncher"); code != 0 || !strings.Contains(out, "differs only in letter case") || !strings.Contains(out, "func newLauncher") {
		t.Fatalf("source case note: %s", out)
	}
	if out, _, _ := run("source", "newLauncher"); strings.Contains(out, "letter case") {
		t.Fatalf("an exact name needs no note: %s", out)
	}
	// plan of a file plans its declarations.
	if out, _, _ := run("plan", "internal/app/app.go"); strings.Contains(out, "No source or callers found") || !strings.Contains(out, "Validate") {
		t.Fatalf("plan <file>: %s", out)
	}
	// plan of a shared method name lists tests that reach a Read method,
	// not tests whose names contain "Read".
	if out, _, _ := run("plan", "Read"); strings.Contains(out, "store_test.go") || strings.Contains(out, "app_test.go") {
		t.Fatalf("plan Read selected tests by name: %s", out)
	}
}

func TestSourceOversizeNamesSpanAndRange(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/big\n\ngo 1.22\n")
	var body strings.Builder
	body.WriteString("package big\n\nfunc Big() int {\n\tx := 0\n")
	for i := 0; i < 3000; i++ {
		fmt.Fprintf(&body, "\tx += %d // padding padding padding\n", i)
	}
	body.WriteString("\treturn x\n}\n")
	writeTestFile(t, filepath.Join(root, "big.go"), body.String())
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatal(stderr)
	}
	_, stderr, code := run("source", "Big")
	if code == 0 || !strings.Contains(stderr, "it spans big.go:3-3006") || !strings.Contains(stderr, "gograph source big.go:3-") {
		t.Fatalf("oversize refusal: code=%d err=%s", code, stderr)
	}
	start := strings.Index(stderr, "gograph source big.go:")
	selector := strings.Fields(stderr[start+len("gograph source "):])[0]
	if out, stderr, code := run("source", selector); code != 0 || !strings.Contains(out, "func Big") {
		t.Fatalf("suggested range %s must fit: code=%d err=%s", selector, code, stderr)
	}
}

func TestRevisionPathAbsentFromWorkingTree(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/revpath\n\ngo 1.22\n")
	writeTestFile(t, filepath.Join(root, "p", "p.go"), "package p\n\nfunc P() int { return 1 }\n")
	writeTestFile(t, filepath.Join(root, "old", "old.go"), "package old\n\nfunc Legacy() string { return \"legacy-text\" }\n")
	git := func(args ...string) {
		runGitForJSONTest(t, root, append([]string{"-c", "user.name=gograph test", "-c", "user.email=gograph@example.invalid", "-c", "commit.gpgSign=false"}, args...)...)
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "base")
	if err := os.RemoveAll(filepath.Join(root, "old")); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-q", "-m", "remove old")
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatal(stderr)
	}
	if out, stderr, code := run("--rev", "HEAD~1", "query", "Legacy", "--path", "old"); code != 0 || !strings.Contains(out, "Legacy") {
		t.Fatalf("--rev query --path of a removed directory: code=%d out=%s err=%s", code, out, stderr)
	}
	if out, stderr, code := run("--rev", "HEAD~1", "strings", "legacy-text", "--path", "old/old.go"); code != 0 || !strings.Contains(out, "legacy-text") {
		t.Fatalf("--rev strings --path of a removed file: code=%d out=%s err=%s", code, out, stderr)
	}
	if _, stderr, code := run("--rev", "HEAD~1", "query", "Legacy", "--path", "nowhere"); code == 0 || !strings.Contains(stderr, "names no Go file or directory of the --rev HEAD~1 graph") {
		t.Fatalf("a path absent at the revision is refused: code=%d err=%s", code, stderr)
	}
	if _, stderr, code := run("query", "Legacy", "--path", "old"); code == 0 || !strings.Contains(stderr, "is not a directory or file") {
		t.Fatalf("without --rev the working tree decides: code=%d err=%s", code, stderr)
	}
}
