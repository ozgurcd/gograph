package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

// An empty --rev answer names the commit's graph it came from.
func TestEmptyRevisionAnswerNamesItsGraph(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/revnote\n\ngo 1.22\n")
	writeTestFile(t, filepath.Join(root, "p", "p.go"), "package p\n\nfunc P() int { return 1 }\n")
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
	out, stderr, _ := run("--rev", "HEAD", "query", "Missing")
	if !strings.Contains(out, "no results") || !strings.Contains(stderr, "--rev HEAD answered from the graph of") || !strings.Contains(stderr, "1 files") {
		t.Fatalf("empty --rev answer names its graph: out=%s err=%s", out, stderr)
	}
	if _, stderr, _ := run("--rev", "HEAD", "query", "P"); strings.Contains(stderr, "answered from the graph of") {
		t.Fatalf("a non-empty answer has no note: %s", stderr)
	}
}
