package precise

import (
	"context"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"reflect"
	"testing"

	"github.com/ozgurcd/gograph/internal/buildctx"
	"github.com/ozgurcd/gograph/internal/graph"
)

// This fails when a Go version renames the fields: without them a large
// repository needs much more memory.
func TestReleaseLocalScopesKeepsPackageNames(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", "package p\nfunc F(a int) int { b := a; { c := b; _ = c }; return b }\ntype T struct{ X int }\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := (&types.Config{Importer: importer.Default()}).Check("p", fset, []*ast.File{file}, nil)
	if err != nil {
		t.Fatal(err)
	}
	function := pkg.Scope().Child(0).Child(0)
	if function.Lookup("b") == nil || function.NumChildren() != 1 {
		t.Fatalf("unexpected scopes: %s", function)
	}
	releaseLocalScopes(pkg)
	if function.Lookup("b") != nil || function.NumChildren() != 0 || pkg.Scope().Child(0).NumChildren() != 0 {
		t.Fatal("the local names are still held")
	}
	if pkg.Scope().Lookup("F") == nil || pkg.Scope().Lookup("T") == nil {
		t.Fatal("the declarations of the package are gone")
	}
}

func TestFailedAnalysisLeavesTheGraphUnchanged(t *testing.T) {
	fixture := func() *graph.Graph {
		return &graph.Graph{
			Calls:     []graph.CallEdge{{CallerName: "A", CalleeRaw: "<-b", File: "a.go", Line: 3, Column: 2, FunctionValue: true}, {CallerName: "B"}},
			TestEdges: []graph.TestEdge{{TestFunc: "TestA", Target: "A", File: "a_test.go", Line: 1}},
		}
	}
	g := fixture()
	config, err := buildctx.Resolve(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := EnrichWithOptions(t.TempDir(), g, config, Options{}); err == nil {
		t.Fatal("an empty directory was analyzed")
	}
	if want := fixture(); !reflect.DeepEqual(g, want) {
		t.Fatalf("graph after a failure\n%+v\nwant\n%+v", g, want)
	}
}

func TestCallSitesListsTheCallsOfOnePosition(t *testing.T) {
	calls := []graph.CallEdge{
		{CalleeRaw: "a", File: "x.go", Line: 1, Column: 2},
		{CalleeRaw: "value", File: "x.go", Line: 1, Column: 2, FunctionValue: true},
		{CalleeRaw: "b", File: "x.go", Line: 1, Column: 2},
		{CalleeRaw: "test", File: "x_test.go", Line: 1, Column: 2},
	}
	sites := newCallSites(calls)
	// Edges without a position are appended without being added.
	calls = append(calls, graph.CallEdge{Synthetic: true}, graph.CallEdge{CalleeRaw: "c", File: "x.go", Line: 1, Column: 2})
	sites.add(calls, len(calls)-1)
	if found := sites.at(callSite{"x.go", 1, 2}); !reflect.DeepEqual(found, []int{0, 2, 5}) {
		t.Fatalf("calls of the position: %v", found)
	}
	if found := sites.at(callSite{"x_test.go", 1, 2}); found != nil {
		t.Fatalf("calls of a test file: %v", found)
	}
}
