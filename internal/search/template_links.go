package search

import (
	"path"
	"slices"
	"sort"

	"github.com/ozgurcd/gograph/internal/graph"
)

// reverseSelectionReach is reverseTestReach for choosing tests: it also
// follows the methods that template text names and the callbacks kept in
// package-level variables. Reports about calls (untested, review) use
// reverseTestReach and stay limited to calls in Go code.
func (snapshot *Snapshot) reverseSelectionReach(targetID string) (attributionGraphData, map[string]reverseAttributionState) {
	attribution, reverse := snapshot.attributionIndex()
	return attribution, reverseReach(targetID, attribution, reverse, snapshot.indirectIndex())
}

// indirectIndex maps a method to the declarations holding template text that
// names it, a package-level variable holding such text to its users, and a
// callback, or the function that registers it, to the functions calling what
// its variable holds. The links are possible: whether a template reaches a
// name depends on its data, and which callbacks run on what was registered.
func (snapshot *Snapshot) indirectIndex() map[string][]attributionLink {
	snapshot.templateOnce.Do(func() {
		g := snapshot.g
		if g == nil {
			return
		}
		links := slices.Clone(g.TemplateCalls)
		for _, call := range g.UnfollowedCalls {
			if call.Kind != graph.UnfollowedCallback {
				continue
			}
			for _, target := range call.Targets {
				links = append(links, graph.TemplateCall{FromSymbolID: call.CallerSymbolID, ToSymbolID: target, File: call.File, Line: call.Line})
			}
		}
		if len(links) == 0 {
			return
		}
		symbols := make(map[string]graph.SymbolNode, len(g.Symbols))
		testNodes := map[string][]string{}
		byName := map[string][]string{}
		for _, symbol := range g.Symbols {
			symbols[symbol.ID] = symbol
			if isTestEntrySymbol(symbol) {
				node := testAttributionNode(symbol)
				key := symbol.ID + "\x00" + path.Clean(symbol.File)
				testNodes[key] = append(testNodes[key], node)
				key = symbol.Name + "\x00" + path.Clean(symbol.File)
				byName[key] = append(byName[key], node)
			}
		}
		index := map[string][]attributionLink{}
		seen := map[[2]string]bool{}
		add := func(from, to string) {
			if from == "" || from == to || seen[[2]string{from, to}] {
				return
			}
			seen[[2]string{from, to}] = true
			index[to] = append(index[to], attributionLink{from: from, to: to, resolution: "possible"})
		}
		holding := map[string]bool{}
		for _, call := range links {
			if nodes := testNodes[call.FromSymbolID+"\x00"+path.Clean(call.File)]; len(nodes) > 0 {
				for _, node := range nodes {
					add(node, call.ToSymbolID)
				}
				continue
			}
			add(call.FromSymbolID, call.ToSymbolID)
			if symbols[call.FromSymbolID].Kind == graph.KindVar {
				holding[call.FromSymbolID] = true
			}
		}
		for _, use := range g.VariableUses {
			if !holding[use.SymbolID] {
				continue
			}
			if nodes := byName[use.Function+"\x00"+path.Clean(use.File)]; len(nodes) > 0 {
				for _, node := range nodes {
					add(node, use.SymbolID)
				}
				continue
			}
			add(enclosingDeclarationID(g, use.File, use.Line), use.SymbolID)
		}
		for _, links := range index {
			sort.Slice(links, func(i, j int) bool { return links[i].from < links[j].from })
		}
		snapshot.reverseTemplates = index
	})
	return snapshot.reverseTemplates
}
