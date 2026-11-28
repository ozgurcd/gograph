package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBuildOfUnchangedSourceWritesNothing(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":     "module example.com/noop\n\ngo 1.22\n",
		"a/a.go":     "package a\n\nfunc A() int { return 1 }\n",
		"gen/gen.go": "package gen\n\nfunc G() int { return 2 }\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	build := func(args ...string) string {
		t.Helper()
		out, stderr, code := runCLIParityInDir(t, root, func() int { return Run(append([]string{"build", "."}, args...)) })
		if code != 0 {
			t.Fatalf("build %v: %s %s", args, out, stderr)
		}
		return out
	}
	graphPath := filepath.Join(root, graphFile)
	mtime := func() time.Time {
		info, err := os.Stat(graphPath)
		if err != nil {
			t.Fatal(err)
		}
		return info.ModTime()
	}
	if out := build("--precise"); !strings.Contains(out, "wrote ") {
		t.Fatalf("first build writes: %s", out)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(graphPath, old, old); err != nil {
		t.Fatal(err)
	}
	before := mtime()
	if out := build("--precise"); !strings.Contains(out, "nothing written") || strings.Contains(out, "wrote ") || !mtime().Equal(before) {
		t.Fatalf("an unchanged precise build writes nothing: %s", out)
	}
	// Another precision, other exclusions, an edit, or --force rebuild.
	if out := build(); !strings.Contains(out, "wrote ") {
		t.Fatalf("an AST build after a precise one rebuilds: %s", out)
	}
	if out := build(); !strings.Contains(out, "nothing written") {
		t.Fatalf("an unchanged AST build writes nothing: %s", out)
	}
	if out := build("--exclude-dirs=gen"); !strings.Contains(out, "wrote ") {
		t.Fatalf("other exclusions rebuild: %s", out)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "a.go"), []byte("package a\n\nfunc A() int { return 3 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := build("--exclude-dirs=gen"); !strings.Contains(out, "wrote ") {
		t.Fatalf("an edit rebuilds: %s", out)
	}
	if out := build("--exclude-dirs=gen", "--force"); !strings.Contains(out, "wrote ") {
		t.Fatalf("--force rebuilds: %s", out)
	}
	if err := os.Remove(filepath.Join(root, testsFile)); err != nil {
		t.Fatal(err)
	}
	if out := build("--exclude-dirs=gen"); !strings.Contains(out, "wrote ") {
		t.Fatalf("a missing report rebuilds: %s", out)
	}
}
