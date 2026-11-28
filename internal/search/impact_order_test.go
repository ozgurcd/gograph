package search

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
)

// Result cursors hash the whole ordered list, so impact must order same-named
// symbols (several main functions) the same way on every run.
func TestImpactOrdersSameNamedSymbolsDeterministically(t *testing.T) {
	g := &graph.Graph{Symbols: []graph.SymbolNode{{ID: "example.com/lib::Target", Name: "Target", Kind: graph.KindFunction, File: "lib/lib.go", Line: 1}}}
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("example.com/cmd%02d::main", i)
		file := fmt.Sprintf("cmd%02d/main.go", i)
		g.Symbols = append(g.Symbols, graph.SymbolNode{ID: id, Name: "main", Kind: graph.KindFunction, File: file, Line: 3})
		g.Calls = append(g.Calls, graph.CallEdge{CallerSymbolID: id, CallerName: "main", CalleeRaw: "lib.Target", CalleeSymbolID: "example.com/lib::Target", File: file, Line: 4, Resolution: graph.CallResolution("exact")})
	}
	first := ImpactWithOptions(g, []string{"example.com/lib::Target"}, "impact", ImpactOptions{})
	if len(first) != 12 {
		t.Fatalf("results: %d", len(first))
	}
	for run := 0; run < 30; run++ {
		if next := ImpactWithOptions(g, []string{"example.com/lib::Target"}, "impact", ImpactOptions{}); !reflect.DeepEqual(first, next) {
			t.Fatalf("run %d ordered same-named results differently", run)
		}
	}
}
