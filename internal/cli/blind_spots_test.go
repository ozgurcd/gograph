package cli

import (
	"slices"
	"strings"
	"testing"
)

const blindSpotLibrary = `package blind

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"sort"
	"text/template"
)

type T struct{ n int }

func (t T) TmplConst() string  { return "x" }
func (t T) TmplHelper() string { return "x" }
func (t T) TmplVar() string    { return "x" }
func (t T) TmplGlobal() string { return "x" }
func (t T) TmplFile() string   { return "x" }
func (t T) Reflected() string  { return "x" }

func Const(w io.Writer) { _ = template.Must(template.New("a").Parse("{{.TmplConst}}")).Execute(w, T{}) }

func text() string { return "{{.TmplHelper}}" }
func render(w io.Writer, s string, data any) { _ = template.Must(template.New("a").Parse(s)).Execute(w, data) }
func Helper(w io.Writer) { render(w, text(), T{}) }

const globalText = "{{if .TmplVar}}{{end}}"

func Var(w io.Writer) { render(w, globalText, T{}) }

var global = template.Must(template.New("g").Parse("{{.TmplGlobal}}"))

func Global(w io.Writer)         { _ = global.Execute(w, T{}) }
func File(w io.Writer, p string) { _ = template.Must(template.ParseFiles(p)).Execute(w, T{}) }
func Reflect(name string)        { reflect.ValueOf(T{}).MethodByName(name).Call(nil) }

type S struct{}

func (S) String() string { return "s" }
func Print(w io.Writer)  { fmt.Fprint(w, S{}) }

type J struct{}

func (J) MarshalJSON() ([]byte, error) { return []byte("1"), nil }
func Marshal()                         { _, _ = json.Marshal(J{}) }

type H struct{}

func (H) ServeHTTP(w http.ResponseWriter, r *http.Request) { inner() }
func inner()                                               {}

type L []int

func (l L) Len() int           { return len(l) }
func (l L) Less(i, j int) bool { return l[i] < l[j] }
func (l L) Swap(i, j int)      { l[i], l[j] = l[j], l[i] }
func Sort()                    { sort.Sort(L{2, 1}) }

func Plain() int { return 1 }

var callbacks []func()

func Register(callback func()) { callbacks = append(callbacks, callback) }
func init()                    { Register(func() { registered() }) }
func registered()              {}
func RunCallbacks() {
	for _, callback := range callbacks {
		callback()
	}
}

var byName = map[string]func(){}

func init()              { byName["a"] = mapped }
func mapped()            {}
func RunMapped(n string) { byName[n]() }

var listed = []func(){inList}

func inList() {}
func RunListed() {
	for _, callback := range listed {
		callback()
	}
}
`

const blindSpotTests = `package blind

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestConst(t *testing.T)   { Const(io.Discard) }
func TestHelper(t *testing.T)  { Helper(io.Discard) }
func TestVar(t *testing.T)     { Var(io.Discard) }
func TestGlobal(t *testing.T)  { Global(io.Discard) }
func TestFile(t *testing.T)    { File(io.Discard, "x.tmpl") }
func TestReflect(t *testing.T) { Reflect("Reflected") }
func TestPrint(t *testing.T)   { Print(io.Discard) }
func TestMarshal(t *testing.T) { Marshal() }
func TestSort(t *testing.T)    { Sort() }
func TestPlain(t *testing.T)   { _ = Plain() }
func TestCallbacks(t *testing.T) { RunCallbacks() }
func TestMapped(t *testing.T)    { RunMapped("a") }
func TestListed(t *testing.T)    { RunListed() }
func TestServe(t *testing.T) {
	s := httptest.NewServer(H{})
	defer s.Close()
	_, _ = http.Get(s.URL)
}
`

// TestSelectionNeverHidesABlindSpot checks calls that static analysis follows
// badly or not at all. The test that runs the method is selected, or the
// selection is partial because named outside code may call the method, or it
// stays complete with a note in text and JSON.
func TestSelectionNeverHidesABlindSpot(t *testing.T) {
	setDeterministicBuildEnvironment(t, "")
	t.Setenv("GOGRAPH_NO_REFRESH", "1")
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod": "module example.com/blind\n\ngo 1.22\n", "lib.go": blindSpotLibrary, "lib_test.go": blindSpotTests,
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
	const limited = "complete for the calls gograph can follow; 1 place could not be followed"
	for _, test := range []struct {
		symbol, selected       string // selected is the test chosen for symbol
		partial, noted, reason string // the kind of the entry or note, and its reason
		via, more              string
		tests                  int // unselected tests reaching the place, 1 when 0
		places                 int // places noted, one per note when 0
	}{
		{symbol: "T.TmplConst", selected: "TestConst"},
		{symbol: "T.TmplHelper", selected: "TestHelper"},
		{symbol: "T.TmplVar", selected: "TestVar"},
		{symbol: "T.TmplGlobal", selected: "TestGlobal"},
		// render executes a template with data of any type, so it may print an
		// S as well: the first of two places, reached by three tests.
		{symbol: "S.String", partial: "external", reason: "template.Template.Execute, which is outside this repository", via: "(S).String", tests: 3, more: " and 1 more)"},
		{symbol: "J.MarshalJSON", partial: "external", reason: "json.Marshal", via: "(J).MarshalJSON"},
		{symbol: "H.ServeHTTP", partial: "external", reason: "httptest.NewServer", via: "(H).ServeHTTP"},
		{symbol: "L.Less", partial: "external", reason: "sort.Sort", via: "(L).Less"},
		{symbol: "T.TmplFile", noted: "template", reason: "read from files", via: "(T).TmplFile"},
		{symbol: "T.Reflected", noted: "reflection", reason: "MethodByName", via: "(T).Reflected"},
		{symbol: "inner", noted: "external", reason: "its caller (H).ServeHTTP", via: "(H).ServeHTTP"},
		{symbol: "Plain", selected: "TestPlain"},
		// Only an init function registers these callbacks. A list written in
		// the variable itself is followed.
		{symbol: "registered", noted: "callback", reason: "kept in blind.callbacks", via: "init"},
		// The init functions of a package share one stable ID, so the place
		// calling the other callback counts as well.
		{symbol: "mapped", noted: "callback", reason: "kept in blind.byName", via: "mapped", tests: 2, places: 2, more: " and 1 more)"},
		{symbol: "inList", selected: "TestListed"},
	} {
		got := selectUnfollowed(t, root, test.symbol)
		text, _ := run("tests", test.symbol, "--format", "run")
		commands, stderr := run("tests", test.symbol, "--format", "go-test")
		if test.selected != "" {
			if !strings.Contains(commands, "^("+test.selected+")$") && !strings.Contains(commands, "^"+test.selected+"$") {
				t.Errorf("%s: commands %q do not select %s", test.symbol, commands, test.selected)
			}
		} else if commands != "" {
			t.Errorf("%s: unexpected commands %q", test.symbol, commands)
		}
		if got.Unfollowed == nil || got.Notes == nil {
			t.Errorf("%s: JSON leaves out unfollowed or unfollowed_notes", test.symbol)
		}
		status, kinds, notes := "complete", []string{}, []string{}
		if test.partial != "" {
			status, kinds = "partial", []string{test.partial}
		}
		if test.noted != "" {
			notes = []string{test.noted}
		}
		// The template file is also a place that may call the other methods of
		// T, which their own tests do not reach.
		if strings.HasPrefix(test.symbol, "T.") {
			notes = []string{"reflection", "template"}
		}
		gotKinds, gotNotes := []string{}, []string{}
		for _, entry := range got.Unfollowed {
			gotKinds = append(gotKinds, entry.Kind)
		}
		for _, entry := range got.Notes {
			gotNotes = append(gotNotes, entry.Kind)
		}
		if got.Status != status || !slices.Equal(gotKinds, kinds) || !slices.Equal(gotNotes, notes) || got.Places != max(test.places, len(notes)) {
			t.Errorf("%s: status %q, unfollowed %v, notes %v at %d places; want %q, %v, %v", test.symbol, got.Status, gotKinds, gotNotes, got.Places, status, kinds, notes)
		}
		if test.reason != "" {
			entries := append(append([]unfollowedEntry{}, got.Unfollowed...), got.Notes...)
			kind := test.partial + test.noted
			if !slices.ContainsFunc(entries, func(entry unfollowedEntry) bool {
				return entry.Kind == kind && strings.Contains(entry.Reason, test.reason) && strings.HasSuffix(entry.Via, "::"+test.via) &&
					entry.File != "" && entry.Line > 0 && entry.UnselectedTests == max(test.tests, 1)
			}) {
				t.Errorf("%s: no %s entry via %s naming %q in %+v", test.symbol, kind, test.via, test.reason, entries)
			}
			if !strings.Contains(text, test.reason) || !strings.Contains(text, test.more) {
				t.Errorf("%s: text does not name %q:\n%s", test.symbol, test.reason, text)
			}
		}
		if len(notes) == 0 {
			if !strings.Contains(text, "Status: "+status+".\n") || strings.Contains(stderr, "could not be followed") {
				t.Errorf("%s: unexpected note:\n%s%s", test.symbol, text, stderr)
			}
			continue
		}
		want := limited
		if got.Places == 2 {
			want = strings.Replace(limited, "1 place", "2 places", 1)
		}
		if strings.Contains(text, "Status: complete.") || !strings.Contains(text, "Status: "+want+".\n") || !strings.Contains(stderr, want) {
			t.Errorf("%s: text and stderr must say %q:\n%s%s", test.symbol, want, text, stderr)
		}
	}
}
