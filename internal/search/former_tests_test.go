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

// TestSelectionReportsUnfollowedCallsOfDeletedMethod checks that a deleted
// method that outside code called before the change is not passed over.
func TestSelectionReportsUnfollowedCallsOfDeletedMethod(t *testing.T) {
	function := func(name, file string) graph.SymbolNode {
		return graph.SymbolNode{ID: "example.com/a::" + name, Kind: graph.KindFunction, Name: name, PackageName: "a", File: file, Line: 1}
	}
	method := graph.SymbolNode{ID: "example.com/a::(T).String", Kind: graph.KindMethod, Name: "String", Receiver: "T", PackageName: "a", File: "a.go", Line: 2}
	call := graph.CallEdge{
		CallerSymbolID: "example.com/a::TestPrint", CallerName: "TestPrint", CalleeRaw: "Print", CalleeSymbolID: "example.com/a::Print",
		File: "a_test.go", Line: 1, Resolution: graph.CallResolutionStatic,
	}
	base := &graph.Graph{
		Symbols: []graph.SymbolNode{function("Print", "a.go"), method, function("TestPrint", "a_test.go")},
		Calls:   []graph.CallEdge{call},
		UnfollowedCalls: []graph.UnfollowedCall{{
			Kind: graph.UnfollowedExternal, CallerSymbolID: "example.com/a::Print", File: "a.go", Line: 1, Detail: "fmt.Print", Targets: []string{method.ID},
		}},
	}
	inputs := []SelectionInput{{StableID: method.ID, Name: "String", File: "a.go", Change: string(ChangeDeleted)}}
	current := &graph.Graph{Symbols: []graph.SymbolNode{function("Print", "a.go"), function("TestPrint", "a_test.go")}, Calls: []graph.CallEdge{call}}
	selection := NewSnapshot(current).SelectTestsWithBase("--uncommitted", inputs, false, 0, base)
	if selection.Status != "partial" || len(selection.Unfollowed) != 1 || selection.Unfollowed[0].UnselectedTests != 1 {
		t.Errorf("status %q, unfollowed %+v; want partial with one entry", selection.Status, selection.Unfollowed)
	}
	// A former test that no longer exists is not missing from the selection.
	current = &graph.Graph{Symbols: []graph.SymbolNode{function("Print", "a.go")}}
	if selection = NewSnapshot(current).SelectTestsWithBase("--uncommitted", inputs, false, 0, base); selection.Status != "complete" {
		t.Errorf("status %q, unfollowed %+v; want complete", selection.Status, selection.Unfollowed)
	}
}
