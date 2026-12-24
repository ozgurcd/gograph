package search

import (
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
)

// TestSelectionFindsTestsOfDeletedFunction checks that a function the change
// deleted selects the tests that reached it before, when they still exist.
func TestSelectionFindsTestsOfDeletedFunction(t *testing.T) {
	symbol := func(name, file string) graph.SymbolNode {
		return graph.SymbolNode{ID: "example.com/a::" + name, Kind: graph.KindFunction, Name: name, PackageName: "a", File: file, Line: 1}
	}
	call := func(from, to, file string) graph.CallEdge {
		return graph.CallEdge{
			CallerSymbolID: "example.com/a::" + from, CallerName: from, CalleeRaw: to, CalleeSymbolID: "example.com/a::" + to,
			File: file, Line: 1, Resolution: graph.CallResolutionStatic,
		}
	}
	base := &graph.Graph{
		Symbols: []graph.SymbolNode{symbol("Deleted", "a.go"), symbol("Caller", "a.go"), symbol("TestCaller", "a_test.go"), symbol("TestGone", "a_test.go")},
		Calls:   []graph.CallEdge{call("Caller", "Deleted", "a.go"), call("TestCaller", "Caller", "a_test.go"), call("TestGone", "Deleted", "a_test.go")},
	}
	current := &graph.Graph{Symbols: []graph.SymbolNode{symbol("Caller", "a.go"), symbol("TestCaller", "a_test.go")}}
	selection := NewSnapshot(current).SelectTestsWithBase("--uncommitted", []SelectionInput{
		{StableID: "example.com/a::Deleted", Name: "Deleted", File: "a.go", Change: string(ChangeDeleted)},
	}, false, 0, base)
	if selection.TestCount != 1 || selection.Packages[0].Tests[0].Name != "TestCaller" || selection.Roots[0].Tests != 1 {
		t.Fatalf("a deleted function selects its former tests that still exist: %+v", selection)
	}
}
