package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/search"
)

// TestSelectionShowsExactAndPossibleTests checks that text and JSON say which
// selected tests are exact and which only possible, with a count of each, and
// that the go-test format prints nothing but commands on stdout.
func TestSelectionShowsExactAndPossibleTests(t *testing.T) {
	setDeterministicBuildEnvironment(t, "")
	t.Setenv("GOGRAPH_NO_REFRESH", "1")
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod": "module example.com/kinds\n\ngo 1.22\n",
		"kinds.go": `package kinds

type doer interface{ Do() int }
type Real struct{}

func (Real) Do() int { return 1 }
func run(d doer) int { return d.Do() }
func Other() int     { return 2 }
`,
		"kinds_test.go": `package kinds

import "testing"

func TestDirect(t *testing.T)      { _ = Real{}.Do() }
func TestDispatchOne(t *testing.T) { _ = run(Real{}) }
func TestDispatchTwo(t *testing.T) { _ = run(Real{}) }
func TestOther(t *testing.T)       { _ = Other() }
`,
	} {
		writeBuildContextFixture(t, root, name, body)
	}
	run := func(args ...string) (string, string) {
		t.Helper()
		out, stderr, code := runCLIParityInDir(t, root, func() int { return Run(args) })
		if code != 0 {
			t.Fatalf("%v: code=%d %s", args, code, stderr)
		}
		return out, stderr
	}
	run("build", ".", "--precise")

	out, _ := run("tests", "Real.Do", "--format", "run")
	for _, want := range []string{"3 tests in 1 packages (exact 1, possible 2)", "  exact (1): TestDirect\n", "  possible (2): TestDispatchOne, TestDispatchTwo\n", "-run '^("} {
		if !strings.Contains(out, want) {
			t.Errorf("text report lacks %q:\n%s", want, out)
		}
	}
	out, _ = run("tests", "Real.Do", "--format", "run", "--exact-only")
	if !strings.Contains(out, "  exact (1): all\n") || strings.Contains(out, "possible (") {
		t.Errorf("--exact-only report:\n%s", out)
	}

	out, _ = run("tests", "Real.Do", "--format", "go-test", "--json")
	var envelope struct {
		Results search.TestSelection `json:"results"`
	}
	if err := json.Unmarshal([]byte(out), &envelope); err != nil {
		t.Fatal(err)
	}
	selection := envelope.Results
	if selection.TestCount != 3 || selection.ExactCount != 1 || selection.PossibleCount != 2 || len(selection.Packages) != 1 {
		t.Fatalf("selection counts: %+v", selection)
	}
	pkg := selection.Packages[0]
	if pkg.ExactCount != 1 || pkg.PossibleCount != 2 {
		t.Errorf("package counts: exact %d, possible %d", pkg.ExactCount, pkg.PossibleCount)
	}
	for _, test := range pkg.Tests {
		want := "possible"
		if test.Name == "TestDirect" {
			want = "exact"
		}
		if test.Resolution != want {
			t.Errorf("%s is %s, want %s", test.Name, test.Resolution, want)
		}
	}

	out, stderr := run("tests", "Real.Do", "--format", "go-test")
	if strings.TrimSpace(out) == "" {
		t.Error("no command printed")
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(line, "go test ") {
			t.Errorf("stdout line is not a command: %q", line)
		}
	}
	if !strings.Contains(stderr, "2 of 3 selected test(s)") {
		t.Errorf("stderr does not count the possible tests:\n%s", stderr)
	}
}
