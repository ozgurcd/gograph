package cli

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type unfollowedEntry struct {
	Symbol          string `json:"symbol"`
	StableID        string `json:"stable_id"`
	Via             string `json:"via"`
	Kind            string `json:"kind"`
	Reason          string `json:"reason"`
	File            string `json:"file"`
	Line            int    `json:"line"`
	UnselectedTests int    `json:"unselected_tests"`
}

type unfollowedSelection struct {
	Status     string            `json:"status"`
	TestCount  int               `json:"test_count"`
	Unfollowed []unfollowedEntry `json:"unfollowed"`
	Notes      []unfollowedEntry `json:"unfollowed_notes"`
	Places     int               `json:"unfollowed_places"`
}

func unfollowedFixture(t *testing.T) (string, fixtureHandlers) {
	t.Helper()
	t.Setenv("GOGRAPH_NO_REFRESH", "1")
	return sharedAnswersFixture(t, "unfollowed", "1.7.40")
}

func selectUnfollowed(t *testing.T, root string, args ...string) unfollowedSelection {
	t.Helper()
	args = append([]string{"tests", "--format", "go-test", "--json"}, args...)
	out, stderr, code := runCLIParityInDir(t, root, func() int { return Run(args) })
	if code != 0 {
		t.Fatalf("%v: code=%d %s", args, code, stderr)
	}
	var envelope struct {
		Results unfollowedSelection `json:"results"`
	}
	if err := json.Unmarshal([]byte(out), &envelope); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return envelope.Results
}

// TestSelectionReportsCallsItCannotFollow checks that a method another module
// may call makes the selection partial, that reflection and calls of a caller
// add a note, and that both name the symbol, the method called and the place.
func TestSelectionReportsCallsItCannotFollow(t *testing.T) {
	root, _ := unfollowedFixture(t)
	for _, test := range []struct{ symbol, via, kind, reason string }{
		{"Printed.String", "(Printed).String", "external", "fmt.Fprint"},
		{"Encoded.MarshalJSON", "(Encoded).MarshalJSON", "external", "json.Marshal"},
		{"Handler.ServeHTTP", "(Handler).ServeHTTP", "external", "httptest.NewServer"},
		{"inner", "(Handler).ServeHTTP", "external", "httptest.NewServer"},
		{"List.Less", "(List).Less", "external", "sort.Sort"},
		{"Shown.String", "(Shown).String", "external", "fmt.Sprint"},
		{"Named.ByConstant", "(Named).ByConstant", "reflection", "MethodByName"},
		{"Computed.ByName", "(Computed).ByName", "reflection", "MethodByName"},
	} {
		got := selectUnfollowed(t, root, test.symbol)
		status, entries, others := "partial", got.Unfollowed, got.Notes
		if test.kind == "reflection" || test.symbol == "inner" {
			status, entries, others = "complete", got.Notes, got.Unfollowed
		}
		if got.Status != status || len(entries) != 1 || len(others) != 0 || got.Places != len(got.Notes) {
			t.Errorf("%s: %+v; want %s with one entry", test.symbol, got, status)
			continue
		}
		entry := entries[0]
		if !strings.HasSuffix(test.symbol, entry.Symbol) || entry.StableID == "" || !strings.HasSuffix(entry.Via, "::"+test.via) || entry.Kind != test.kind ||
			!strings.Contains(entry.Reason, test.reason) || entry.File == "" || entry.Line == 0 || entry.UnselectedTests != 1 {
			t.Errorf("%s: entry %+v, want via %s, kind %s, reason naming %s", test.symbol, entry, test.via, test.kind, test.reason)
		}
	}
}

// TestSelectionStaysCompleteWithoutAMissingTest checks the cases that must
// not warn: no unfollowed call can reach the symbol, or every test that
// reaches that call is selected, also when a filter then drops tests.
func TestSelectionStaysCompleteWithoutAMissingTest(t *testing.T) {
	root, _ := unfollowedFixture(t)
	for _, test := range []struct {
		args  []string
		tests int
	}{
		{[]string{"Plain"}, 1},
		{[]string{"NotShown.String"}, 0},
		{[]string{"Named.ByOther"}, 0},
		{[]string{"Covered.String"}, 1},
		{[]string{"Possible.String"}, 1},
		{[]string{"Possible.String", "--exact-only"}, 0},
		{[]string{"Possible.String", "--max-depth", "1"}, 0},
	} {
		got := selectUnfollowed(t, root, test.args...)
		if got.Status != "complete" || len(got.Unfollowed) != 0 || len(got.Notes) != 0 || got.TestCount != test.tests {
			t.Errorf("%v: status %q, %d tests, unfollowed %+v; want complete with %d tests", test.args, got.Status, got.TestCount, got.Unfollowed, test.tests)
		}
	}
}

// TestUnfollowedCallsInTextAndCommands checks that the warning is readable in
// the text report and never mixes with the runnable commands on stdout.
func TestUnfollowedCallsInTextAndCommands(t *testing.T) {
	root, _ := unfollowedFixture(t)
	run := func(args ...string) (string, string) {
		t.Helper()
		out, stderr, code := runCLIParityInDir(t, root, func() int { return Run(args) })
		if code != 0 {
			t.Fatalf("%v: code=%d %s", args, code, stderr)
		}
		return out, stderr
	}
	out, _ := run("tests", "Printed.String", "--format", "run")
	if !strings.Contains(out, "Not followed") || !strings.Contains(out, "String") || !strings.Contains(out, "fmt.Fprint") || !strings.Contains(out, "lib.go:15") {
		t.Errorf("text report lacks the warning:\n%s", out)
	}
	out, stderr := run("tests", "Printed.String", "Plain", "--format", "go-test")
	if !strings.Contains(stderr, "not followed: ") || !strings.Contains(stderr, "fmt.Fprint") {
		t.Errorf("stderr lacks the warning:\n%s", stderr)
	}
	if out == "" {
		t.Error("no command printed")
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(line, "go test ") {
			t.Errorf("stdout line is not a command: %q", line)
		}
	}
	if _, stderr := run("tests", "Plain", "--format", "go-test"); strings.Contains(stderr, "not followed") {
		t.Errorf("warning on a complete selection:\n%s", stderr)
	}
	out, stderr = run("tests", "Printed.String", "Plain", "--format", "go-test", "--files-only")
	if strings.TrimSpace(out) != "lib_test.go" || !strings.Contains(stderr, "not followed: ") {
		t.Errorf("--files-only printed %q, stderr %q", out, stderr)
	}
}

// TestUnfollowedTemplateWarningOnASTGraphs checks that a graph without type
// information says that a template may call a changed exported method, and
// only such a method.
func TestUnfollowedTemplateWarningOnASTGraphs(t *testing.T) {
	setDeterministicBuildEnvironment(t, "")
	t.Setenv("GOGRAPH_NO_REFRESH", "1")
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod": "module example.com/page\n\ngo 1.22\n",
		"page.go": `package page

import (
	"io"
	"text/template"
)

type Page struct{}

func (Page) Title() string  { return title() }
func (Page) hidden() string { return "h" }
func title() string         { return "t" }

func Render(w io.Writer, t *template.Template) error { return t.Execute(w, Page{}) }
`,
		"page_test.go": `package page

import (
	"io"
	"testing"
	"text/template"
)

func TestRender(t *testing.T) { _ = Render(io.Discard, template.Must(template.New("").Parse("{{.Title}}"))) }
func TestHidden(t *testing.T) { _ = Page{}.hidden() }
`,
	} {
		writeBuildContextFixture(t, root, name, body)
	}
	if _, stderr, code := runCLIParityInDir(t, root, func() int { return Run([]string{"build", "."}) }); code != 0 {
		t.Fatal(stderr)
	}
	got := selectUnfollowed(t, root, "Page.Title")
	if got.Status != "complete" || len(got.Notes) != 1 || got.Notes[0].Kind != "template" || !strings.Contains(got.Notes[0].Reason, "--precise") {
		t.Errorf("exported method: %+v, want a template note advising --precise", got)
	}
	for _, symbol := range []string{"Page.hidden", "title"} {
		if got := selectUnfollowed(t, root, symbol); got.Status != "complete" || len(got.Unfollowed) != 0 || len(got.Notes) != 0 {
			t.Errorf("%s: %+v, want complete", symbol, got)
		}
	}
}

func TestCLIAndMCPUnfollowedParity(t *testing.T) {
	root, handlers := unfollowedFixture(t)
	for _, args := range []map[string]any{
		{"symbol": "inner", "select": true},
		{"symbols": []any{"inner"}, "select": true},
	} {
		var got unfollowedSelection
		text := answers177MCP(t, handlers["gograph_tests"], args)
		if err := json.Unmarshal([]byte(text), &got); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, text)
		}
		if want := selectUnfollowed(t, root, "inner"); len(want.Notes) == 0 || !reflect.DeepEqual(got, want) {
			t.Errorf("%v: MCP %+v, CLI %+v", args, got, want)
		}
	}
}
