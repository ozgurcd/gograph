package cli

import (
	"slices"
	"sort"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/search"
)

const templateFixtureLibrary = `package tpl

import (
	"fmt"
	htmltemplate "html/template"
	"io"
	"text/template"
)

type Data struct {
	Child *Child
	Items []*Item
	Any   any
	tag   string
}

func (d Data) Direct() string              { return leaf() }
func (d Data) FromHelper() string          { return "x" }
func (d Data) FromConst() string           { return "x" }
func (d Data) FromVar() string             { return "x" }
func (d Data) FromTextVar() string         { return "x" }
func (d Data) FromHTML() string            { return "x" }
func (d Data) FromConcat() string          { return "x" }
func (d Data) FromTest() string            { return "x" }
func (d Data) FromTestText() string        { return "x" }
func (d Data) FromTestData() string        { return "x" }
func (d Data) FromMapEntry() string        { return "x" }
func (d Data) FromStored() string          { return "x" }
func (d Data) FromDelims() string          { return "x" }
func (d Data) FromClosure() string         { return "x" }
func (d Data) FromStandalone() string      { return "x" }
func (d Data) NeverNamed() string          { return "x" }
func (d Data) NeverParsed() string         { return "x" }
func (d Data) Broken() string              { return "x" }
func (d *Data) Pointer() string            { return d.tag }
func (d Data) Nested() *Nested             { return &Nested{} }

func leaf() string { return "x" }

type Child struct{}

func (*Child) OfField() string { return "x" }

type Item struct{}

func (*Item) OfElement() string { return "x" }

type Nested struct{}

func (*Nested) OfResult() string { return "x" }

type Hidden struct{}

func (Hidden) OfStored() string { return "x" }

// Unrelated has the methods the templates name but is never template data.
type Unrelated struct{}

func (Unrelated) Direct() string     { return "x" }
func (Unrelated) FromHelper() string { return "x" }
func (Unrelated) UseLine() string    { return "x" }

func Direct(w io.Writer) {
	_ = template.Must(template.New("a").Parse("{{.Direct}}{{.Pointer}}")).Execute(w, &Data{})
}

func helperText() string { return "{{if .FromHelper}}{{end}}" }

func render(w io.Writer, text string, data any) error {
	t := template.New("top")
	template.Must(t.Parse(text))
	return t.Execute(w, data)
}

func Helper(w io.Writer) { _ = render(w, helperText(), Data{}) }

const constText = "{{with .FromConst}}{{.}}{{end}}"

func Const(w io.Writer) { _ = render(w, constText, Data{}) }

var varTemplate = template.Must(template.New("v").Parse("{{.FromVar}}"))

func Var(w io.Writer) { _ = varTemplate.Execute(w, Data{}) }

var varText = "{{.FromTextVar}}"

func TextVar(w io.Writer) { _ = render(w, varText, Data{}) }

func HTML(w io.Writer) {
	t, err := htmltemplate.New("h").Parse("<b>{{.FromHTML}}</b>")
	if err == nil {
		_ = t.ExecuteTemplate(w, "h", Data{})
	}
}

func Concat(w io.Writer, on bool) {
	text := "{{if .FromConcat}}"
	if on {
		text += "a"
	}
	_ = render(w, text+"{{end}}", Data{})
}

func Chained(w io.Writer) {
	_ = render(w, "{{.Child.OfField}}{{range $i, $e := .Items}}{{$e.OfElement}}{{end}}{{.Nested.OfResult}}", Data{})
}

func Stored(w io.Writer) { _ = render(w, "{{.Any.OfStored}}", Data{Any: Hidden{}}) }

func MapEntry(w io.Writer) {
	_ = render(w, "{{.data.FromMapEntry}}", map[string]any{"data": Data{}})
}

type storing struct{ t *template.Template }

func newStoring() *storing { return &storing{t: template.Must(template.New("s").Parse("{{.FromStored}}"))} }
func (s *storing) run(w io.Writer) { _ = s.t.Execute(w, Data{}) }

type renderer struct{ run func(io.Writer, any) error }

func newRenderer(text string) *renderer {
	return &renderer{run: func(w io.Writer, data any) error {
		return template.Must(template.New("r").Parse(text)).Execute(w, data)
	}}
}

func Closure(w io.Writer) { _ = newRenderer("{{.FromClosure}}").run(w, Data{}) }

func Delims(w io.Writer) {
	_ = template.Must(template.New("d").Delims("[[", "]]").Parse("[[.FromDelims]] {{.NeverNamed}}")).Execute(w, Data{})
}

func Standalone() *template.Template { return template.Must(template.New("p").Parse("{{.FromStandalone}}")) }

func Broken(w io.Writer) { _ = render(w, "{{.Broken}}{{if}}", Data{}) }

func WithTestData(w io.Writer, data any) { _ = render(w, "{{.FromTestData}}", data) }

func NotATemplate() string { return fmt.Sprint("{{.NeverParsed}}") }

func FromFile(w io.Writer, name string) {
	_ = template.Must(template.ParseFiles(name)).Execute(w, Data{})
}

// Command has the shape of a command whose usage text can be replaced and
// whose help text calls a method that renders the usage text.
type Command struct {
	parent *Command
	usage  string
}

func (c *Command) SetUsage(s string) { c.usage = s }

func (c *Command) UsageText() string {
	if c.usage != "" {
		return c.usage
	}
	if c.parent != nil {
		return c.parent.UsageText()
	}
	return "Usage: {{.UseLine}}"
}

func (c *Command) UseLine() string  { return "line" }
func (c *Command) Custom() string   { return "custom" }
func (c *Command) UsageString() string {
	_ = c.usageFunc()(c)
	return ""
}

func (c *Command) usageFunc() func(*Command) error {
	return func(c *Command) error { return render(io.Discard, c.UsageText(), c) }
}

func (c *Command) Help() { _ = render(io.Discard, "{{.UsageString}}", c) }

func (d Data) FromInit() string { return "x" }

var registered *template.Template

func init() { registered = template.Must(template.New("i").Parse("{{.FromInit}}")) }

func Registered(w io.Writer) { _ = registered.Execute(w, Data{}) }
`

const templateFixtureTests = `package tpl

import (
	"io"
	"testing"
	"text/template"
)

func TestDirect(t *testing.T)     { Direct(io.Discard) }
func TestHelper(t *testing.T)     { Helper(io.Discard) }
func TestConst(t *testing.T)      { Const(io.Discard) }
func TestVar(t *testing.T)        { Var(io.Discard) }
func TestTextVar(t *testing.T)    { TextVar(io.Discard) }
func TestHTML(t *testing.T)       { HTML(io.Discard) }
func TestConcat(t *testing.T)     { Concat(io.Discard, true) }
func TestChained(t *testing.T)    { Chained(io.Discard) }
func TestStored(t *testing.T)     { Stored(io.Discard) }
func TestMapEntry(t *testing.T)   { MapEntry(io.Discard) }
func TestStoring(t *testing.T)    { newStoring().run(io.Discard) }
func TestDelims(t *testing.T)     { Delims(io.Discard) }
func TestClosure(t *testing.T)    { Closure(io.Discard) }
func TestBroken(t *testing.T)     { Broken(io.Discard) }
func TestNotATemplate(t *testing.T) { _ = NotATemplate() }
func TestFromFile(t *testing.T)   { FromFile(io.Discard, "x.tmpl") }
func TestStandalone(t *testing.T) { _ = Standalone().Execute(io.Discard, Data{}) }
func TestWithTestData(t *testing.T) { WithTestData(io.Discard, Data{}) }
func TestText(t *testing.T)       { _ = render(io.Discard, "{{.FromTestText}}", Data{}) }
func TestOwnTemplate(t *testing.T) {
	_ = template.Must(template.New("t").Parse("{{.FromTest}}")).Execute(io.Discard, Data{})
}
func TestHelp(t *testing.T) { (&Command{}).Help() }
func TestCustomUsage(t *testing.T) {
	c := &Command{}
	c.SetUsage("{{.Custom}}")
	_ = c.UsageString()
}
func TestPlain(t *testing.T) { _ = (&Command{}).UseLine() }
func TestRegistered(t *testing.T) { Registered(io.Discard) }
`

func templateFixture(t *testing.T) *graph.Graph {
	t.Helper()
	setDeterministicBuildEnvironment(t, "")
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod": "module example.com/tpl\n\ngo 1.22\n", "lib.go": templateFixtureLibrary, "lib_test.go": templateFixtureTests,
	} {
		writeBuildContextFixture(t, root, name, body)
	}
	g, err := buildPreciseGraph(root)
	if err != nil {
		skipCoverageCacheFallback(t, g)
		t.Fatalf("buildPreciseGraph: %v", err)
	}
	if got := g.Build.EffectivePrecision(); got != graph.PrecisionPrecise {
		t.Fatalf("precision = %s, want precise", got)
	}
	return g
}

func templateSelection(g *graph.Graph, id string, exactOnly bool, maxDepth int) ([]string, search.TestSelection) {
	selection := search.NewSnapshot(g).SelectTestsWithin(id, []search.SelectionInput{{StableID: id, Name: id}}, exactOnly, maxDepth)
	names := []string{}
	for _, pkg := range selection.Packages {
		for _, test := range pkg.Tests {
			names = append(names, test.Name)
		}
	}
	sort.Strings(names)
	return names, selection
}

// TestSelectionFollowsTemplateCalls checks that a method a constant template
// text names selects the tests reaching the declaration that holds the text.
func TestSelectionFollowsTemplateCalls(t *testing.T) {
	g := templateFixture(t)
	for _, test := range []struct {
		method string
		want   []string
	}{
		{"(Data).Direct", []string{"TestDirect"}},
		{"(*Data).Pointer", []string{"TestDirect"}},
		{"leaf", []string{"TestDirect"}},
		{"(Data).FromHelper", []string{"TestHelper"}},
		{"(Data).FromConst", []string{"TestConst"}},
		{"(Data).FromVar", []string{"TestVar"}},
		{"(Data).FromTextVar", []string{"TestTextVar"}},
		{"(Data).FromHTML", []string{"TestHTML"}},
		{"(Data).FromConcat", []string{"TestConcat"}},
		{"(*Child).OfField", []string{"TestChained"}},
		{"(*Item).OfElement", []string{"TestChained"}},
		{"(*Nested).OfResult", []string{"TestChained"}},
		{"(Data).Nested", []string{"TestChained"}},
		{"(Hidden).OfStored", []string{"TestStored"}},
		{"(Data).FromMapEntry", []string{"TestMapEntry"}},
		{"(Data).FromStored", []string{"TestStoring"}},
		{"(Data).FromDelims", []string{"TestDelims"}},
		{"(Data).FromClosure", []string{"TestClosure"}},
		{"(Data).Broken", []string{"TestBroken"}},
		{"(Data).FromStandalone", []string{"TestStandalone"}},
		{"(Data).FromTestData", []string{"TestWithTestData"}},
		{"(Data).FromTestText", []string{"TestText"}},
		{"(Data).FromTest", []string{"TestOwnTemplate"}},
		{"(Data).FromInit", []string{"TestRegistered"}},
		{"(*Command).Custom", []string{"TestCustomUsage"}},
		{"(*Command).UseLine", []string{"TestCustomUsage", "TestHelp", "TestPlain"}},
		// Never named, never parsed, or named only for another type.
		{"(Data).NeverNamed", []string{}},
		{"(Data).NeverParsed", []string{}},
		{"(Unrelated).Direct", []string{}},
		{"(Unrelated).FromHelper", []string{}},
		{"(Unrelated).UseLine", []string{}},
	} {
		if got, _ := templateSelection(g, "example.com/tpl::"+test.method, false, 0); !slices.Equal(got, test.want) {
			t.Errorf("%s: selected %v, want %v", test.method, got, test.want)
		}
	}
}

// TestTemplateCallsArePossibleAndOneCallDeep checks that --exact-only drops
// template links, that they count as one call, and that reports about calls
// in Go code do not follow them.
func TestTemplateCallsArePossibleAndOneCallDeep(t *testing.T) {
	g := templateFixture(t)
	const direct = "example.com/tpl::(Data).Direct"
	if got, selection := templateSelection(g, direct, false, 2); !slices.Equal(got, []string{"TestDirect"}) ||
		selection.PossibleCount != 1 || selection.Packages[0].Tests[0].Depth != 2 {
		t.Errorf("within two calls: %v %+v", got, selection.Packages)
	}
	if got, _ := templateSelection(g, direct, false, 1); len(got) != 0 {
		t.Errorf("within one call: %v", got)
	}
	if got, _ := templateSelection(g, direct, true, 0); len(got) != 0 {
		t.Errorf("exact only: %v", got)
	}
	if got, _ := templateSelection(g, "example.com/tpl::(*Command).UseLine", true, 0); !slices.Equal(got, []string{"TestPlain"}) {
		t.Errorf("an exact path is kept: %v", got)
	}
	if callers := search.Callers(g, direct, true, true); len(callers) != 0 {
		t.Errorf("a template is no caller: %+v", callers)
	}
}
