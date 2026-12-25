package search

import (
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

// Repository impact retains its conservative default. ExactOnly excludes paths
// containing AST/CHA uncertainty; default results label that uncertainty rather
// than presenting possible impact as proof of a runtime call.
type ImpactOptions struct {
	IncludeTests bool
	ExactOnly    bool
}

func ImpactWithOptions(g *graph.Graph, names []string, reason string, options ImpactOptions) []Result {
	return NewSnapshot(g).Impact(names, reason, options)
}

type impactIndex struct {
	symbols    map[string]graph.SymbolNode
	incoming   map[string][]*graph.CallEdge
	unresolved []*graph.CallEdge
}

func buildImpactIndex(g *graph.Graph) impactIndex {
	symbols := make(map[string]graph.SymbolNode, len(g.Symbols))
	for _, symbol := range g.Symbols {
		symbols[symbol.ID] = symbol
	}
	incoming := make(map[string][]*graph.CallEdge)
	var unresolved []*graph.CallEdge
	// A raw spelling has the same candidates throughout this immutable graph.
	// Cache misses and ambiguities too, without retaining whole candidate lists.
	// Keep uniqueness separate from ID: legacy graphs may have an empty ID.
	type fallbackResolution struct {
		id     string
		unique bool
	}
	fallbacks := make(map[string]fallbackResolution)
	var resolver *symbolResolver
	var binder *impactBinder
	bindByScope := g.Build == nil || g.Build.EffectivePrecision() != graph.PrecisionPrecise
	for i := range g.Calls {
		call := &g.Calls[i]
		if call.CalleeSymbolID == "" {
			// Unique raw-spelling fallback is possible evidence only. An edge
			// already resolved elsewhere can never enter this fallback.
			resolved, cached := fallbacks[call.CalleeRaw]
			if !cached {
				if resolver == nil {
					prepared := newSymbolResolver(g.Symbols)
					resolver = &prepared
				}
				resolved.id, resolved.unique = resolver.unique(call.CalleeRaw)
				fallbacks[call.CalleeRaw] = resolved
			}
			if !resolved.unique {
				unresolved = append(unresolved, call)
				// A spelling shared by several declarations (a bare name
				// declared in two packages) still binds by Go scoping, as
				// callers binds it: a bare name to the caller's package or a
				// dot import, pkg.Name only through an import of that package,
				// a method through its known receiver type. Each declaration
				// the call may target gets it as possible evidence. Only AST
				// graphs: a precise graph's remaining unresolved calls are ones
				// type checking could not bind, and its answers stay as built.
				if bindByScope && binder == nil {
					binder = newImpactBinder(g)
				}
				for _, id := range binder.candidates(*call) {
					bound := *call
					bound.CalleeSymbolID = id
					bound.Resolution = ""
					incoming[id] = append(incoming[id], &bound)
				}
				continue
			}
			bound := *call
			bound.CalleeSymbolID = resolved.id
			bound.Resolution = ""
			call = &bound
		}
		incoming[call.CalleeSymbolID] = append(incoming[call.CalleeSymbolID], call)
	}
	return impactIndex{symbols: symbols, incoming: incoming, unresolved: unresolved}
}

func (snapshot *Snapshot) Impact(names []string, reason string, options ImpactOptions) []Result {
	g := snapshot.g
	if g == nil {
		return []Result{}
	}
	snapshot.impactOnce.Do(func() { snapshot.impact = buildImpactIndex(g) })
	symbols := snapshot.impact.symbols
	// Only unresolved-query seeds are request-local; cached adjacency is never
	// extended or filtered in place.
	incoming := snapshot.impact.incoming
	seedIncoming := make(map[string][]*graph.CallEdge)
	unresolved := snapshot.impact.unresolved
	targets := make(map[string]bool)
	for _, name := range names {
		resolved, _ := resolvedCallTargetIDs(g, name)
		for id := range resolved {
			targets[id] = true
		}
		if len(resolved) > 0 || isFullyQualifiedID(name) {
			continue
		}
		key := "unresolved-query:" + name
		for _, call := range unresolved {
			if name != "" && strings.Contains(strings.ToLower(call.CalleeRaw), strings.ToLower(name)) {
				seeded := *call
				seeded.Resolution = ""
				seedIncoming[key] = append(seedIncoming[key], &seeded)
				targets[key] = true
			}
		}
	}
	reach := func(exactOnly bool) map[string]bool {
		visited := make(map[string]bool)
		queue := make([]string, 0, len(targets))
		for id := range targets {
			visited[id] = true
			queue = append(queue, id)
		}
		for index := 0; index < len(queue); index++ {
			calls := incoming[queue[index]]
			if seed, ok := seedIncoming[queue[index]]; ok {
				calls = seed
			}
			for _, call := range calls {
				if !options.IncludeTests && isTestFile(call.File) {
					continue
				}
				if exactOnly && callResolution(call.Resolution) != "exact" && !call.Synthetic {
					continue
				}
				id := call.CallerSymbolID
				if id != "" && !visited[id] {
					visited[id] = true
					queue = append(queue, id)
				}
			}
		}
		return visited
	}
	exact := reach(true)
	selected := exact
	if !options.ExactOnly {
		selected = reach(false)
	}
	results := make([]Result, 0, len(selected))
	for id := range selected {
		if targets[id] {
			continue
		}
		symbol, ok := symbols[id]
		if !ok {
			continue
		} // synthetic wrappers are traversed, not presented
		status := "possible"
		if exact[id] {
			status = "exact"
		}
		results = append(results, Result{Kind: "impact", Name: symbol.Name, StableID: symbol.ID, File: symbol.File, Line: symbol.Line, Detail: reason, Score: 8, ResolutionStatus: status})
	}
	// selected is a map, and sortResults orders only by score and name, so
	// same-named symbols (two main functions) would come out in random order
	// and break result cursors, which hash the whole ordered list. Fix the
	// input order first; sortResults is stable.
	sort.Slice(results, func(i, j int) bool {
		if results[i].StableID != results[j].StableID {
			return results[i].StableID < results[j].StableID
		}
		if results[i].File != results[j].File {
			return results[i].File < results[j].File
		}
		return results[i].Line < results[j].Line
	})
	sortResults(results)
	return results
}
