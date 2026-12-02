package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReviewAcceptsHelpersSharedWithTheExternalTestPackage checks that a
// helper declared in a package's tests and in its external _test package
// (one stable ID) no longer makes review and plan refuse with an ambiguous
// identity; review lists both declarations and says it covers both.
func TestReviewAcceptsHelpersSharedWithTheExternalTestPackage(t *testing.T) {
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
	write("go.mod", "module example.com/twins\n\ngo 1.22\n")
	write("app/app.go", "package app\n\nfunc A() int { return 1 }\n")
	write("app/in_test.go", "package app\n\nimport \"testing\"\n\nfunc within(t *testing.T) int { return 1 }\n\nfunc TestIn(t *testing.T) { _ = within(t) }\n")
	write("app/out_test.go", "package app_test\n\nimport \"testing\"\n\nfunc within(t *testing.T) int { return 2 }\n\nfunc TestOut(t *testing.T) { _ = within(t) }\n")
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
	write("app/in_test.go", "package app\n\nimport \"testing\"\n\nfunc within(t *testing.T) int { return 10 }\n\nfunc TestIn(t *testing.T) { _ = within(t) }\n")
	write("app/out_test.go", "package app_test\n\nimport \"testing\"\n\nfunc within(t *testing.T) int { return 20 }\n\nfunc TestOut(t *testing.T) { _ = within(t) }\n")

	out, stderr, code := run("review", "--uncommitted")
	if code != 0 || !strings.Contains(out, "app/in_test.go:5 within") || !strings.Contains(out, "app/out_test.go:5 within") || !strings.Contains(out, "this review covers both") {
		t.Fatalf("review covers both helpers: code=%d out=%s err=%s", code, out, stderr)
	}
	if out, stderr, code = run("plan", "--uncommitted"); code != 0 || strings.Contains(out+stderr, "ambiguous graph identity") {
		t.Fatalf("plan accepts the shared helper: code=%d out=%s err=%s", code, out, stderr)
	}
}
