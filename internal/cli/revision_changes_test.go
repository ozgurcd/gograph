package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestChangesGitRefAgainstRevisionTree checks that changes --git X --rev Y
// extracts X from the checkout (the --rev tree has no history) and compares
// it with the tree of Y.
func TestChangesGitRefAgainstRevisionTree(t *testing.T) {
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
	write("go.mod", "module example.com/revchanges\n\ngo 1.22\n")
	var commits []string
	for _, body := range []string{
		"package app\n\nfunc Old() int { return 1 }\n",
		"package app\n\nfunc New() int { return 2 }\n",
		"package app\n\nfunc Newest() int { return 3 }\n",
	} {
		write("app/a.go", body)
		git("add", "-A")
		git("commit", "-qm", "c")
		commits = append(commits, git("rev-parse", "HEAD"))
	}
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatalf("build: %s", stderr)
	}
	out, stderr, code := run("changes", "--git", commits[0], "--rev", commits[1])
	if code != 0 || !strings.Contains(out, "app/a.go") || !strings.Contains(out, "[NEW     ] example.com/revchanges/app::New") || !strings.Contains(out, "[DELETED ] example.com/revchanges/app::Old") || strings.Contains(out, "Newest") {
		t.Fatalf("changes --git <first> --rev <second> compares those two trees: code=%d out=%s err=%s", code, out, stderr)
	}
}
