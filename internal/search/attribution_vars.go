package search

import (
	"path"

	"github.com/ozgurcd/gograph/internal/graph"
)

// addPackageVariableLinks lets test attribution follow functions that are
// stored in a package-level variable's initializer, such as a registry
// (var checks = []check{{run: doctorSignals}}). The parser attributes those
// references to the package initializer ("init"); here they become links
// from the variable to each referenced function, and every recorded use of
// the variable (precise graphs) links the using function to the variable.
// Reading a registry does not prove that a given entry runs, so use links
// are possible evidence.
func addPackageVariableLinks(g *graph.Graph, symbols map[string]graph.SymbolNode, testsBySite map[string][]string, add func(from, to, resolution string)) {
	var vars []graph.SymbolNode
	for _, symbol := range g.Symbols {
		if symbol.Kind == graph.KindVar && symbol.File != "" && symbol.Line > 0 {
			vars = append(vars, symbol)
		}
	}
	if len(vars) == 0 {
		return
	}
	holding := map[string]bool{}
	for _, call := range g.Calls {
		if call.CallerSymbolID != "" || call.CallerName != "init" || call.CalleeSymbolID == "" {
			continue
		}
		for _, v := range vars {
			end := v.EndLine
			if end < v.Line {
				end = v.Line
			}
			if v.File == call.File && v.Line <= call.Line && call.Line <= end {
				add(v.ID, call.CalleeSymbolID, callResolution(call.Resolution))
				holding[v.ID] = true
				break
			}
		}
	}
	if len(holding) == 0 {
		return
	}
	for _, use := range g.VariableUses {
		if !holding[use.SymbolID] {
			continue
		}
		fromIDs := testsBySite[use.Function+"\x00"+path.Clean(use.File)]
		if len(fromIDs) == 0 {
			if id := enclosingDeclarationID(g, use.File, use.Line); id != "" {
				fromIDs = []string{id}
			}
		}
		for _, from := range fromIDs {
			add(from, use.SymbolID, "possible")
		}
	}
}
