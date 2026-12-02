package cli

import (
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRevisionTreesKeepTheirGraphCompressed checks that a --rev tree stores
// graph.json.gz instead of graph.json, answers from it, and that a tree left
// with a plain graph.json by an earlier version is compressed when reused.
func TestRevisionTreesKeepTheirGraphCompressed(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null", "-c", "user.name=Gograph Test", "-c", "user.email=gograph-test@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("go.mod", "module example.com/revgz\n\ngo 1.22\n")
	write("app/a.go", "package app\n\nfunc Old() int { return 1 }\n")
	git("add", "-A")
	git("commit", "-qm", "c1")
	commit := git("rev-parse", "HEAD")
	write("app/a.go", "package app\n\nfunc New() int { return 2 }\n")
	git("add", "-A")
	git("commit", "-qm", "c2")
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatalf("build: %s", stderr)
	}
	if out, stderr, code := run("--rev", commit, "source", "Old"); code != 0 || !strings.Contains(out, "return 1") {
		t.Fatalf("--rev reads the old tree: code=%d out=%s err=%s", code, out, stderr)
	}
	tree := filepath.Join(root, ".gograph", "revs", commit)
	plain := filepath.Join(tree, filepath.FromSlash(graphFile))
	packed := filepath.Join(tree, filepath.FromSlash(compressedGraphFile))
	if _, err := os.Stat(plain); err == nil {
		t.Fatal("a revision tree must not keep plain graph.json")
	}
	if _, err := os.Stat(packed); err != nil {
		t.Fatalf("a revision tree keeps graph.json.gz: %v", err)
	}

	// Simulate a tree from an earlier version: plain graph.json only.
	file, err := os.Open(packed)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plain, data, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(packed); err != nil {
		t.Fatal(err)
	}
	releaseHeldRevisionLocks() // each CLI command is its own process
	for key := range revisionRoots {
		delete(revisionRoots, key)
	}
	if out, stderr, code := run("--rev", commit, "source", "Old"); code != 0 || !strings.Contains(out, "return 1") {
		t.Fatalf("a plain legacy tree still answers: code=%d out=%s err=%s", code, out, stderr)
	}
	if _, err := os.Stat(plain); err == nil {
		t.Fatal("a reused legacy tree is compressed")
	}
	if _, err := os.Stat(packed); err != nil {
		t.Fatalf("a reused legacy tree gains graph.json.gz: %v", err)
	}
	cache := filepath.Join(root, ".gograph", "revs")
	recorded := revisionTreeSize(cache, commit, false)
	if measured := revisionTreeSize(cache, commit, true); recorded != measured {
		t.Fatalf("the recorded size is refreshed after compression: recorded=%d measured=%d", recorded, measured)
	}
}
