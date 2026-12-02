package search_test

import (
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/search"
)

func TestGodObjectsCountsMethodsPerPackageTypeAndPointerReceiver(t *testing.T) {
	g := &graph.Graph{Symbols: []graph.SymbolNode{
		{ID: "example.com/a::Config", Name: "Config", Kind: graph.KindStruct, File: "a/config.go", Line: 1},
		{ID: "example.com/a::(Config).Validate", Name: "Validate", Receiver: "Config", Kind: graph.KindMethod},
		{ID: "example.com/a::(*Config).Load", Name: "Load", Receiver: "*Config", Kind: graph.KindMethod},
		{ID: "example.com/b::Config", Name: "Config", Kind: graph.KindStruct, File: "b/config.go", Line: 1},
		{ID: "example.com/b::(Config).Validate", Name: "Validate", Receiver: "Config", Kind: graph.KindMethod},
		{ID: "example.com/b::Manager", Name: "Manager", Kind: graph.KindStruct, File: "b/manager.go", Line: 1},
		{ID: "example.com/b::(*Manager).Run", Name: "Run", Receiver: "*Manager", Kind: graph.KindMethod},
		{ID: "example.com/b::(*Manager).Stop", Name: "Stop", Receiver: "*Manager", Kind: graph.KindMethod},
		{ID: "example.com/b::(*Manager).wait", Name: "wait", Receiver: "*Manager", Kind: graph.KindMethod},
	}}
	got := map[string]int{}
	for _, candidate := range search.GodObjects(g, search.GodObjectParams{MinMethods: 0, MinFields: 0, MinCalls: 0, Top: 10}) {
		got[candidate.File] = candidate.MethodCount
	}
	if len(got) != 0 {
		t.Fatalf("zero thresholds must disable every criterion, got %v", got)
	}
	for _, candidate := range search.GodObjects(g, search.GodObjectParams{MinMethods: 1, Top: 10}) {
		got[candidate.File] = candidate.MethodCount
	}
	want := map[string]int{"a/config.go": 2, "b/manager.go": 3}
	if len(got) != len(want) {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
	for file, count := range want {
		if got[file] != count {
			t.Fatalf("%s method count = %d, want %d (all: %v)", file, got[file], count, got)
		}
	}
}
