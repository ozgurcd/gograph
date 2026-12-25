package precise

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/callgraph/cha"

	"github.com/ozgurcd/gograph/internal/buildctx"
	"github.com/ozgurcd/gograph/internal/graph"
)

func templateCallsOf(t *testing.T, library, tests string, symbols ...graph.SymbolNode) (*graph.Graph, []graph.UnfollowedCall) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"go.mod": "module example.com/u\n\ngo 1.22\n", "u.go": library, "u_test.go": tests} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	config, err := buildctx.Resolve(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	g := &graph.Graph{Root: root, Files: []graph.FileNode{{ID: "u.go", Path: "u.go"}, {ID: "u_test.go", Path: "u_test.go"}}}
	for _, symbol := range symbols {
		symbol.ID = "example.com/u::" + symbol.ID
		g.Symbols = append(g.Symbols, symbol)
	}
	load, collector, err := loadPrecisePackages(Options{Context: t.Context()}, root, g, config, nil)
	requirePreciseEnrich(t, err)
	if load.all == nil {
		t.Fatal("test packages were not loaded")
	}
	prog := collector.ssa.prog
	facts := collectTemplateCalls(newRepositoryFlow(prog, cha.CallGraph(prog), g, root), load.production, g)
	load.loader.check(load.all)
	reader := facts.testReader(load.all, g, root)
	for _, pkg := range load.all {
		reader.keeps(pkg)
	}
	reader.read()
	return g, facts.finish(g)
}

func lineOf(source, marker string) int {
	return strings.Count(source[:strings.Index(source, marker)], "\n") + 1
}

func TestTemplateCallsReportWhatTheyCannotFollow(t *testing.T) {
	const library = `package u

import (
	"io"
	"os"
	"text/template"
)

type D struct{ N *Inner }

func (D) A() string { return "" }
func (*Inner) B() string { return "" }
func (Other) A() string { return "" }

type Inner struct{}
type Other struct{}

func File(w io.Writer) { _ = template.Must(template.ParseFiles("x")).Execute(w, D{}) }

func Env(w io.Writer) { _ = template.Must(template.New("e").Parse(os.Getenv("T"))).Execute(w, D{}) }

func Known(w io.Writer) { _ = template.Must(template.New("k").Parse("{{.A}}")).Execute(w, D{}) }

func Opaque(w io.Writer, load func() any) { _ = template.Must(template.New("o").Parse("{{.A}}")).Execute(w, load()) }

func Unused(w io.Writer, text string) { _ = template.Must(template.New("u").Parse(text)).Execute(w, D{}) }

func NoMethod(w io.Writer, load func() any) { _ = template.Must(template.New("n").Parse("{{.Zzz}}")).Execute(w, load()) }
`
	const tests = `package u

import (
	"io"
	"os"
	"testing"
)

func TestEnv(t *testing.T) { Unused(io.Discard, os.Getenv("U")) }
`
	method, function := graph.KindMethod, graph.KindFunction
	g, unfollowed := templateCallsOf(t, library, tests,
		graph.SymbolNode{ID: "D", Kind: graph.KindStruct, Name: "D", File: "u.go"},
		graph.SymbolNode{ID: "Inner", Kind: graph.KindStruct, Name: "Inner", File: "u.go"},
		graph.SymbolNode{ID: "Other", Kind: graph.KindStruct, Name: "Other", File: "u.go"},
		graph.SymbolNode{ID: "(D).A", Kind: method, Name: "A", File: "u.go"},
		graph.SymbolNode{ID: "(*Inner).B", Kind: method, Name: "B", File: "u.go"},
		graph.SymbolNode{ID: "(Other).A", Kind: method, Name: "A", File: "u.go"},
		graph.SymbolNode{ID: "File", Kind: function, Name: "File", File: "u.go"},
		graph.SymbolNode{ID: "Env", Kind: function, Name: "Env", File: "u.go"},
		graph.SymbolNode{ID: "Known", Kind: function, Name: "Known", File: "u.go"},
		graph.SymbolNode{ID: "Opaque", Kind: function, Name: "Opaque", File: "u.go"},
		graph.SymbolNode{ID: "Unused", Kind: function, Name: "Unused", File: "u.go"},
		graph.SymbolNode{ID: "NoMethod", Kind: function, Name: "NoMethod", File: "u.go"},
		graph.SymbolNode{ID: "TestEnv", Kind: function, Name: "TestEnv", File: "u_test.go", Line: lineOf(tests, "func TestEnv")},
	)
	if len(g.TemplateCalls) != 1 || g.TemplateCalls[0].FromSymbolID != "example.com/u::Known" || g.TemplateCalls[0].ToSymbolID != "example.com/u::(D).A" {
		t.Errorf("links = %+v, want only Known to (D).A", g.TemplateCalls)
	}
	want := []struct {
		caller, detail string
		targets        []string
		any            bool
	}{
		{"File", textFromFiles, []string{"(*Inner).B", "(D).A"}, false},
		{"Env", textNotKnown, []string{"(*Inner).B", "(D).A"}, false},
		{"Opaque", dataTypeOpaque, []string{"(D).A", "(Other).A"}, false},
		{"TestEnv", textNotKnown, nil, true},
	}
	if len(unfollowed) != len(want) {
		t.Fatalf("unfollowed = %+v", unfollowed)
	}
	for i, expected := range want {
		got := unfollowed[i]
		var targets []string
		for _, target := range got.Targets {
			targets = append(targets, strings.TrimPrefix(target, "example.com/u::"))
		}
		if got.Kind != "template" || got.CallerSymbolID != "example.com/u::"+expected.caller || got.Detail != expected.detail ||
			got.AnyMethod != expected.any || !slices.Equal(targets, expected.targets) || got.Line == 0 {
			t.Errorf("unfollowed[%d] = %+v, want %+v", i, got, expected)
		}
	}
}

func TestTemplateNames(t *testing.T) {
	for _, test := range []struct {
		text   string
		delims [2]string
		want   []string
	}{
		{"plain .Text", [2]string{}, nil},
		{"{{.A.B}} .Not {{$x := .C}}{{$x.D}}{{(call .E).F | printf \"%s\" .g}}", [2]string{}, []string{"A", "B", "C", "D", "E", "F"}},
		{"{{define \"t\"}}{{.InDefine}}{{end}}{{block \"b\" .Data}}{{.InBlock}}{{else}}{{.InElse}}{{end}}", [2]string{}, []string{"Data", "InBlock", "InDefine", "InElse"}},
		{"{{range .Items}}{{.X}}{{else}}{{.Y}}{{end}}{{with .W}}{{end}}{{template \"t\" .T}}", [2]string{}, []string{"Items", "T", "W", "X", "Y"}},
		{"{{/* .Comment */}}{{unknown .Known}}", [2]string{}, []string{"Known"}},
		{"{{if .Piece}}", [2]string{}, []string{"Piece"}},
		{"<<.A>>{{.B}}", [2]string{"<<", ">>"}, []string{"A"}},
	} {
		if got := templateNames(test.text, test.delims); !slices.Equal(got, test.want) {
			t.Errorf("%q: %v, want %v", test.text, got, test.want)
		}
	}
}
