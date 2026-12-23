package cli_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// scopeProject writes a module with a subdirectory that has no go.mod and a
// nested module, and indexes the outer one.
func scopeProject(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"go.mod":           "module example.com/outer\n\ngo 1.24\n",
		"outer.go":         "package outer\n\nfunc Outer() int { return Shared() }\n\nfunc Shared() int { return 1 }\n\nfunc Lonely() {}\n",
		"outer_test.go":    "package outer\n\nimport \"testing\"\n\nfunc TestOuter(t *testing.T) { Outer() }\n\nfunc TestShared(t *testing.T) { Shared() }\n",
		"plain/plain.go":   "package plain\n\nfunc Plain() {}\n",
		"nested/go.mod":    "module example.com/nested\n\ngo 1.24\n",
		"nested/nested.go": "package nested\n\nfunc Nested() {}\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, stderr, code := runScoped(t, root, nil, "build", "."); code != 0 {
		t.Fatalf("build: %s", stderr)
	}
	return root
}

func runScoped(t *testing.T, dir string, env []string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(buildTestBinary(t), args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PWD="+dir)
	cmd.Env = append(cmd.Env, env...)
	var out, errs strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return out.String(), errs.String(), cmd.ProcessState.ExitCode()
}

func TestParentProjectIsNamedOnStderr(t *testing.T) {
	root := scopeProject(t)
	plain := filepath.Join(root, "plain")

	stdout, stderr, code := runScoped(t, plain, nil, "source", "Outer")
	if code != 0 || !strings.Contains(stdout, "func Outer()") {
		t.Fatalf("source from a subdirectory: exit %d\n%s%s", code, stdout, stderr)
	}
	if strings.Count(stderr, root) != 1 || !strings.Contains(stderr, "--root") {
		t.Fatalf("stderr does not name the parent project once:\n%s", stderr)
	}
	if _, stderr, _ := runScoped(t, root, nil, "source", "Outer"); stderr != "" {
		t.Fatalf("note printed in the project root:\n%s", stderr)
	}
	if _, stderr, _ := runScoped(t, plain, nil, "source", "Outer", "--json"); stderr != "" {
		t.Fatalf("--json stderr must stay empty:\n%s", stderr)
	}
}

func TestRootSelectsExactlyOneProject(t *testing.T) {
	root := scopeProject(t)
	elsewhere := t.TempDir()

	for _, args := range [][]string{
		{"--root", root, "source", "Outer"},
		{"source", "Outer", "--root=" + root},
	} {
		stdout, stderr, code := runScoped(t, elsewhere, nil, args...)
		if code != 0 || !strings.Contains(stdout, "func Outer()") || stderr != "" {
			t.Fatalf("%v: exit %d\n%s%s", args, code, stdout, stderr)
		}
	}

	if _, stderr, code := runScoped(t, root, nil, "--root", "nested", "build"); code != 0 {
		t.Fatalf("build --root nested: %s", stderr)
	}
	if _, err := os.Stat(filepath.Join(root, "nested", ".gograph", "graph.json")); err != nil {
		t.Fatal(err)
	}
	if stdout, _, _ := runScoped(t, root, nil, "--root", "nested", "source", "Nested"); !strings.Contains(stdout, "func Nested()") {
		t.Fatalf("nested module was not selected:\n%s", stdout)
	}

	// A directory without a project never falls back to its parent.
	for _, args := range [][]string{{"--root", "plain", "source", "Outer"}, {"--root", "missing", "stats"}, {"stats", "--root"}} {
		stdout, stderr, code := runScoped(t, root, nil, args...)
		if code == 0 || !strings.Contains(stdout+stderr, "--root") {
			t.Fatalf("%v: exit %d\n%s%s", args, code, stdout, stderr)
		}
	}
	if _, stderr, _ := runScoped(t, root, nil, "--root", "plain", "stats"); !strings.Contains(stderr, "go.mod") {
		t.Fatalf("error does not say what is missing:\n%s", stderr)
	}
}

func TestMaxArtifactSizeOverridesEnvironment(t *testing.T) {
	root := scopeProject(t)
	graphPath := filepath.Join(root, ".gograph", "graph.json")
	data, err := os.ReadFile(graphPath)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, slices.Repeat([]byte(" "), 2<<20)...)
	if err := os.WriteFile(graphPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	low := []string{"GOGRAPH_MAX_ARTIFACT_BYTES=1MiB"}

	_, stderr, code := runScoped(t, root, low, "stats")
	if code == 0 || !strings.Contains(stderr, "--max-artifact-size") || !strings.Contains(stderr, "GOGRAPH_MAX_ARTIFACT_BYTES") {
		t.Fatalf("limit error must name both settings: exit %d\n%s", code, stderr)
	}
	for _, args := range [][]string{{"--max-artifact-size", "4MiB", "stats"}, {"stats", "--max-artifact-size=4MiB"}} {
		if _, stderr, code := runScoped(t, root, low, args...); code != 0 {
			t.Fatalf("%v: exit %d\n%s", args, code, stderr)
		}
	}
	if _, stderr, code := runScoped(t, root, nil, "--max-artifact-size", "1MiB", "stats"); code == 0 {
		t.Fatalf("a lower limit was ignored:\n%s", stderr)
	}
	if _, stderr, code := runScoped(t, root, nil, "--max-artifact-size", "9GiB", "stats"); code == 0 || !strings.Contains(stderr, "8 GiB") {
		t.Fatalf("an out-of-range limit was accepted: exit %d\n%s", code, stderr)
	}
}

func TestTimingsReportPhasesOnStderr(t *testing.T) {
	root := scopeProject(t)
	plainOut, _, _ := runScoped(t, root, nil, "callers", "Shared")
	stdout, stderr, code := runScoped(t, root, nil, "callers", "Shared", "--timings")
	if code != 0 || stdout != plainOut {
		t.Fatalf("--timings changed the answer: exit %d\n%s", code, stdout)
	}
	for _, want := range []string{"root " + root, "freshness check started", "index load started", "graph.json", "MiB", "query ", "total "} {
		if !strings.Contains(stderr, want) {
			t.Errorf("timings lack %q:\n%s", want, stderr)
		}
	}

	file := filepath.Join(root, "outer.go")
	source, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(source, "\nfunc Added() {}\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, _ := runScoped(t, root, nil, "source", "Added", "--json", "--timings"); !strings.Contains(stderr, "index rebuild started") {
		t.Fatalf("timings lack the rebuild:\n%s", stderr)
	}
	if _, stderr, code := runScoped(t, root, nil, "mcp", "--timings"); code == 0 || !strings.Contains(stderr, "--timings") {
		t.Fatalf("mcp accepted --timings: exit %d\n%s", code, stderr)
	}
}

func TestTestsSelectsSeveralSymbolsAtOnce(t *testing.T) {
	root := scopeProject(t)
	type selection struct {
		Results struct {
			Status string
			Roots  []struct {
				Name  string
				Tests int
			}
			Unselected []struct{ Name, Reason string }
			Packages   []struct{ Tests []struct{ Name string } }
		}
	}
	names := func(args ...string) (selection, []string) {
		t.Helper()
		stdout, stderr, code := runScoped(t, root, nil, append(append([]string{"tests"}, args...), "--format", "go-test", "--json")...)
		if code != 0 {
			t.Fatalf("tests %v: exit %d\n%s%s", args, code, stdout, stderr)
		}
		var got selection
		if err := json.Unmarshal([]byte(stdout), &got); err != nil {
			t.Fatal(err)
		}
		var tests []string
		for _, pkg := range got.Results.Packages {
			for _, test := range pkg.Tests {
				tests = append(tests, test.Name)
			}
		}
		slices.Sort(tests)
		return got, tests
	}

	batch, got := names("Outer", "Shared", "TestOuter", "Lonely")
	var union []string
	for _, term := range []string{"Outer", "Shared", "TestOuter", "Lonely"} {
		_, tests := names(term)
		union = append(union, tests...)
	}
	slices.Sort(union)
	if union = slices.Compact(union); !slices.Equal(got, union) {
		t.Fatalf("batch selected %v, single symbols %v", got, union)
	}
	counts := map[string]int{}
	for _, root := range batch.Results.Roots {
		counts[root.Name] = root.Tests
	}
	if batch.Results.Status != "complete" || counts["Outer"] != 1 || counts["Shared"] != 2 || counts["Lonely"] != 0 || len(counts) != 4 {
		t.Fatalf("status %q, per-symbol counts %v", batch.Results.Status, counts)
	}

	partial, got := names("Outer", "Missing")
	if !slices.Equal(got, []string{"TestOuter"}) || partial.Results.Status != "partial" ||
		len(partial.Results.Unselected) != 1 || partial.Results.Unselected[0].Name != "Missing" {
		t.Fatalf("an unresolved symbol must not discard the others: %v %+v", got, partial)
	}
	if _, stderr, code := runScoped(t, root, nil, "tests", "Missing", "Absent", "--format", "go-test"); code == 0 || !strings.Contains(stderr, "Missing") || !strings.Contains(stderr, "Absent") {
		t.Fatalf("nothing resolved, yet exit %d:\n%s", code, stderr)
	}
}
