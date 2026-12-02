package search_test

import (
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/search"
)

func TestErrorFlowListsReferenceSitesOfAnErrorConstant(t *testing.T) {
	g := &graph.Graph{
		Build: &graph.BuildMetadata{Precision: graph.PrecisionPrecise},
		Symbols: []graph.SymbolNode{
			{ID: "example.com/a::ErrCorrupt", Name: "ErrCorrupt", Kind: graph.KindConst, File: "a/codes.go", Line: 3},
			{ID: "example.com/a::load", Name: "load", Kind: graph.KindFunction, File: "a/load.go", Line: 5},
			{ID: "example.com/a::main", Name: "main", Kind: graph.KindFunction, File: "a/main.go", Line: 1},
		},
		Calls: []graph.CallEdge{{CallerName: "main", CalleeRaw: "load", File: "a/main.go", Line: 2}},
		VariableUses: []graph.VariableUse{
			{SymbolID: "example.com/a::ErrCorrupt", Name: "ErrCorrupt", Function: "load", File: "a/load.go", Line: 7},
			{SymbolID: "example.com/a::ErrCorrupt", Name: "ErrCorrupt", Function: "TestLoad", File: "a/load_test.go", Line: 9},
			{SymbolID: "example.com/b::ErrCorrupt", Name: "ErrCorrupt", Function: "other", File: "b/other.go", Line: 4},
		},
	}
	report := search.ErrorFlow(g, "ErrCorrupt", true)
	if len(report.ReturnSites) != 1 || report.ReturnSites[0].File != "a/load.go" || report.ReturnSites[0].Line != 7 {
		t.Fatalf("reference sites = %+v, want only a/load.go:7", report.ReturnSites)
	}
	if len(report.RelatedTests) != 1 || report.RelatedTests[0].Name != "TestLoad" {
		t.Fatalf("related tests = %+v", report.RelatedTests)
	}
	if len(report.Paths) != 1 {
		t.Fatalf("want one path from main through load, got %+v", report.Paths)
	}
	text := report.String()
	if !strings.Contains(text, "2. Return / Wrap / Check / Reference Sites") || !strings.Contains(text, "3. Likely Route") || !strings.Contains(text, "4. Related Tests") {
		t.Fatalf("sections must be numbered in order:\n%s", text)
	}
}
