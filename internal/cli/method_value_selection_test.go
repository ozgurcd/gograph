package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/search"
)

// methodValueForms are the ways a method value can leave the expression that
// names it. In each body m is a *model and %s is the form's own method.
var methodValueForms = []struct{ name, body string }{
	{"Argument", "r := &router{}; r.Use(m.%s); r.run()"},
	{"ArgumentOfChainedReceiver", "r := &router{}; r.Use(newModel().%s); r.run()"},
	{"ArgumentOfPromotedMethod", "r := &router{}; r.Use(outer{m}.%s); r.run()"},
	{"ArgumentInParentheses", "r := &router{}; r.Use((m.%s)); r.run()"},
	{"ArgumentConverted", "r := &router{}; r.Use(handler(m.%s)); r.run()"},
	{"MethodExpression", "apply(m, (*model).%s)"},
	{"Variable", "f := m.%s; f()"},
	{"DeclaredVariable", "var f = m.%s; f()"},
	{"AssignedVariable", "var f func(); f = m.%s; f()"},
	{"VariablePassedOn", "f := m.%s; r := &router{}; r.Use(f); r.run()"},
	{"FieldLiteral", "h := holder{F: m.%s}; h.F()"},
	{"FieldAssignment", "var h holder; h.F = m.%s; h.F()"},
	{"LiteralReceiver", "holder{F: m.%s}.call()"},
	{"RangeOverTable", "for _, c := range []holder{{F: m.%s}} { c.F() }"},
	{"MapElement", "h := map[string]func(){\"a\": m.%s}; h[\"a\"]()"},
	{"ReturnedByClosure", "f := func() func() { return m.%s }; f()()"},
	{"Sent", "ch := make(chan func(), 1); ch <- m.%s; (<-ch)()"},
}

const methodValueLibrary = `package forms

type handler func()

type router struct{ handlers []func() }

func (r *router) Use(f func()) { r.handlers = append(r.handlers, f) }
func (r *router) run() {
	for _, f := range r.handlers {
		f()
	}
}

type holder struct{ F func() }

func (h holder) call() { h.F() }

type outer struct{ *model }
type model struct{ n int }

func newModel() *model { return &model{} }

func apply(m *model, f func(*model)) { f(m) }

func (m *model) Returned() { m.n++ }
func returned(m *model) func() { return m.Returned }

type doer interface{ Do() }
type first struct{}
type second struct{}
type unrelated struct{}

func (first) Do()          {}
func (*second) Do()        {}
func (unrelated) Do(n int) {}

func install(d doer) { r := &router{}; r.Use(d.Do); r.run() }
`

func methodValueFixture(t *testing.T) *graph.Graph {
	t.Helper()
	setDeterministicBuildEnvironment(t, "")
	root := t.TempDir()
	library, production, tests := strings.Builder{}, strings.Builder{}, strings.Builder{}
	library.WriteString(methodValueLibrary)
	production.WriteString("package forms\n")
	tests.WriteString("package forms\n\nimport \"testing\"\n")
	for _, form := range methodValueForms {
		fmt.Fprintf(&library, "\nfunc (m *model) InTest%s() { m.n++ }\nfunc (m *model) InProduction%s() { m.n++ }\n", form.name, form.name)
		fmt.Fprintf(&production, "\nfunc production%s() { m := newModel(); _ = m; %s }\n", form.name, fmt.Sprintf(form.body, "InProduction"+form.name))
		fmt.Fprintf(&tests, "\nfunc TestIn%s(t *testing.T) { m := newModel(); _ = m; %s }\n", form.name, fmt.Sprintf(form.body, "InTest"+form.name))
		fmt.Fprintf(&tests, "\nfunc TestVia%s(t *testing.T) { production%s() }\n", form.name, form.name)
	}
	tests.WriteString(`
func TestReturned(t *testing.T) { returned(newModel())() }
func TestInterfaceValue(t *testing.T) { install(first{}) }
func TestInterfaceValueInTest(t *testing.T) { ds := []doer{first{}, &second{}}; r := &router{}; r.Use(ds[0].Do); r.run() }
func TestUseDirectly(t *testing.T) { r := &router{}; r.Use(func() {}); r.run() }
`)
	for name, body := range map[string]string{
		"go.mod": "module example.com/forms\n\ngo 1.22\n", "lib.go": library.String(),
		"production.go": production.String(), "lib_test.go": tests.String(),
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

// selectedTests maps the name of each test selected for id to its resolution.
func selectedTests(g *graph.Graph, id string, exactOnly bool) map[string]string {
	selection := search.NewSnapshot(g).SelectTests(id, []search.SelectionInput{{StableID: id, Name: id}}, exactOnly)
	selected := map[string]string{}
	for _, pkg := range selection.Packages {
		for _, test := range pkg.Tests {
			selected[test.Name] = test.Resolution
		}
	}
	return selected
}

// TestSelectionFollowsMethodValues checks that naming a method as a value is
// an exact path from the function that names it, whatever it does with the
// value and whether that function is a test or production code.
func TestSelectionFollowsMethodValues(t *testing.T) {
	g := methodValueFixture(t)
	for _, form := range methodValueForms {
		for method, test := range map[string]string{"InTest" + form.name: "TestIn" + form.name, "InProduction" + form.name: "TestVia" + form.name} {
			got := selectedTests(g, "example.com/forms::(*model)."+method, true)
			if len(got) != 1 || got[test] != "exact" {
				t.Errorf("%s: selected %v, want exactly %s", method, got, test)
			}
		}
	}
	if got := selectedTests(g, "example.com/forms::(*model).Returned", true); len(got) != 1 || got["TestReturned"] != "exact" {
		t.Errorf("Returned: selected %v, want exactly TestReturned", got)
	}
}

// TestSelectionFollowsInterfaceMethodValues checks that a method value of an
// interface may be the method of each type implementing it, and of no other.
func TestSelectionFollowsInterfaceMethodValues(t *testing.T) {
	g := methodValueFixture(t)
	for _, id := range []string{"example.com/forms::(first).Do", "example.com/forms::(*second).Do"} {
		got := selectedTests(g, id, false)
		if len(got) != 2 || got["TestInterfaceValue"] != "possible" || got["TestInterfaceValueInTest"] != "possible" {
			t.Errorf("%s: selected %v, want both interface tests as possible", id, got)
		}
		if got := selectedTests(g, id, true); len(got) != 0 {
			t.Errorf("%s: --exact-only selected %v", id, got)
		}
	}
	if got := selectedTests(g, "example.com/forms::(unrelated).Do", false); len(got) != 0 {
		t.Errorf("a same-named method that does not implement the interface selected %v", got)
	}
}

// TestCallersKeepMethodValuesApartFromTheCallReceivingThem checks both sides
// of r.Use(m.Method): the value is no caller row of Use, and no real caller
// of either method is lost.
func TestCallersKeepMethodValuesApartFromTheCallReceivingThem(t *testing.T) {
	g := methodValueFixture(t)
	use := map[string]int{}
	for _, caller := range search.Callers(g, "example.com/forms::(*router).Use", true, true) {
		use[caller.Name]++
		if !strings.Contains(caller.Detail, "Use") {
			t.Errorf("false caller row of Use: %+v", caller)
		}
	}
	for _, want := range []string{"TestInArgument", "productionArgument", "TestInArgumentOfChainedReceiver", "TestInVariablePassedOn", "TestUseDirectly", "install", "TestInterfaceValueInTest"} {
		if use[want] != 1 {
			t.Errorf("%s has %d caller rows of Use, want 1", want, use[want])
		}
	}
	for method, want := range map[string]string{
		"InTestArgument": "TestInArgument", "InProductionArgument": "productionArgument",
		"InTestArgumentOfChainedReceiver": "TestInArgumentOfChainedReceiver", "InTestVariable": "TestInVariable", "Returned": "returned",
	} {
		// A variable holding the value and then called is two rows of one caller.
		callers := map[string]bool{}
		for _, caller := range search.Callers(g, "example.com/forms::(*model)."+method, true, true) {
			callers[caller.Name] = true
		}
		if len(callers) != 1 || !callers[want] {
			t.Errorf("callers of %s = %v, want only %s", method, callers, want)
		}
	}
}
