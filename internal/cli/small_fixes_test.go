package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTestMainSelectsItsPackageAndMethodValueCallersAreListedOnce covers
// three small fixes: TestMain is not a selectable test but a change to it
// selects every test of its package; a method value inside a call on the
// right of an assignment is one caller row, not two; and a build that finds
// the graph current records that it reused it.
func TestTestMainSelectsItsPackageAndMethodValueCallersAreListedOnce(t *testing.T) {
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
	write("go.mod", "module example.com/small\n\ngo 1.22\n")
	write("app/app.go", "package app\n\ntype Manager struct{ hooks []func() int }\n\nfunc (m *Manager) history() int { return 1 }\n\nfunc (m *Manager) register() { m.hooks = append(m.hooks, m.history) }\n")
	testMain := func(body string) string {
		return "package app\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { " + body + "os.Exit(m.Run()) }\n\nfunc TestA(t *testing.T) { (&Manager{}).register() }\n\nfunc TestB(t *testing.T) {}\n"
	}
	write("app/app_test.go", testMain(""))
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

	lastBuildReusedGraph = false
	if _, stderr, code := run("build", "."); code != 0 || !lastBuildReusedGraph {
		t.Fatalf("a build of a current graph records the reuse: code=%d reused=%v err=%s", code, lastBuildReusedGraph, stderr)
	}

	out, _, _ := run("callers", "Manager.history")
	if strings.Count(out, "[caller] (*Manager).register") != 1 {
		t.Fatalf("a method value inside append is one caller row: %s", out)
	}

	out, stderr, _ := run("tests", "TestMain", "--format", "go-test")
	if strings.TrimSpace(out) != "go test example.com/small/app" {
		t.Fatalf("TestMain selects its whole package: %q %s", out, stderr)
	}
	write("app/app_test.go", testMain("_ = 1; "))
	out, stderr, _ = run("tests", "--uncommitted", "--format", "go-test")
	if strings.TrimSpace(out) != "go test example.com/small/app" || strings.Contains(out, "TestMain") {
		t.Fatalf("a changed TestMain selects every test of its package: %q %s", out, stderr)
	}
	out, _, _ = run("tests", "--uncommitted", "--format", "run")
	if !strings.Contains(out, "2 tests in 1 packages") {
		t.Fatalf("TestMain is not counted as a test: %s", out)
	}
}
