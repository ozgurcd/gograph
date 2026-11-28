package search

import (
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

// impactBinder finds the declarations an unresolved call may target with the
// scoping rules callers uses, for calls whose spelling alone is ambiguous.
type impactBinder struct {
	matcher *callTargetMatcher
	byName  map[string][]graph.SymbolNode
}

func newImpactBinder(g *graph.Graph) *impactBinder {
	binder := &impactBinder{matcher: &callTargetMatcher{}, byName: make(map[string][]graph.SymbolNode)}
	binder.matcher.indexImports(g)
	for _, symbol := range g.Symbols {
		if symbol.ID == "" || (symbol.Kind != graph.KindFunction && symbol.Kind != graph.KindMethod) {
			continue
		}
		binder.byName[symbol.Name] = append(binder.byName[symbol.Name], symbol)
	}
	return binder
}

// candidates returns the IDs of every function or method call may target.
// Without a package-qualified caller identity (legacy graphs) Go scoping
// cannot decide, so the call stays unresolved.
func (binder *impactBinder) candidates(call graph.CallEdge) []string {
	if binder == nil || !strings.Contains(call.CallerSymbolID, "::") {
		return nil
	}
	_, name := splitRawCallee(call.CalleeRaw)
	var ids []string
	for _, target := range binder.byName[name] {
		if binder.matcher.rawCallMayTarget(call, call.CallerSymbolID, target) {
			ids = append(ids, target.ID)
		}
	}
	return ids
}
