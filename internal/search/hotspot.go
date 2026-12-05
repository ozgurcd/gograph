package search

import (
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

// HotspotResult is a symbol ranked by how many call paths flow through it.
type HotspotResult struct {
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	File          string `json:"file"`
	Line          int    `json:"line"`
	IncomingCalls int    `json:"incoming_calls"`
}

// Hotspot ranks all functions and methods by incoming call count (fan-in).
// The higher the count, the more central this symbol is to the codebase.
// Results are sorted descending by IncomingCalls.
// top limits the result count; pass 0 for all results.
//
// includeTests controls whether call edges from *_test.go files are
// counted. When false (the default callsite passes false), the result
// reflects production-call fan-in and is not skewed by test helpers
// (which can dominate rankings — `baseReq`, `newTestSvc`, etc. — in
// test-heavy codebases). When true, every edge counts.
// bareNameCallCount returns the unresolved calls spelled as the symbol's bare
// name. A bare call (append(x), f()) can name a function, a function value or
// a builtin but never a method, so methods get zero.
func bareNameCallCount(rawCounts map[string]int, s graph.SymbolNode) int {
	if s.Receiver != "" || s.Kind == graph.KindMethod {
		return 0
	}
	return rawCounts[s.Name]
}

// Hotspot ranks functions by incoming calls without multi-target dynamic
// dispatch; see HotspotWith.
func Hotspot(g *graph.Graph, top int, includeTests bool) []HotspotResult {
	results, _ := HotspotWith(g, top, includeTests, false)
	return results
}

// HotspotWith ranks functions by incoming calls. Unless possible is set, a
// dynamic call site with several possible targets (err.Error() reaching every
// Error method) counts for none of them; a site with one possible target
// counts for it. It also returns how many such sites were left out.
func HotspotWith(g *graph.Graph, top int, includeTests bool, possible bool) ([]HotspotResult, int) {
	include := func(call graph.CallEdge) bool {
		return includeTests || !isTestFile(call.File)
	}
	calls := g.Calls
	skipped := 0
	if !possible {
		calls, skipped = withoutMultiTargetDispatch(g.Calls, include)
	}
	// Count distinct source expressions per resolved target. Wrapper targets
	// forward their counts to the promoted source method; unresolved legacy
	// calls retain the raw-name fallback.
	incomingByID, incomingRaw := sourceTargetCallCounts(calls, include)

	var results []HotspotResult
	for _, s := range g.Symbols {
		if s.Kind != graph.KindFunction && s.Kind != graph.KindMethod {
			continue
		}
		// Without include_tests, functions declared in test files are not
		// production hot spots either.
		if !includeTests && isTestFile(s.File) {
			continue
		}

		displayName := s.Name
		if s.Receiver != "" {
			displayName = "(" + s.Receiver + ")." + s.Name
		}

		// Aggregate all plausible callee string forms for this symbol.
		count := incomingByID[s.ID]
		count += bareNameCallCount(incomingRaw, s)
		count += incomingRaw[displayName]
		count += incomingRaw[s.ID]
		// Also check "pkg.FuncName" form (common for package-level calls).
		if s.PackageName != "" {
			count += incomingRaw[s.PackageName+"."+s.Name]
		}

		if count == 0 {
			continue
		}

		results = append(results, HotspotResult{
			Name:          displayName,
			Kind:          string(s.Kind),
			File:          s.File,
			Line:          s.Line,
			IncomingCalls: count,
		})
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].IncomingCalls != results[j].IncomingCalls {
			return results[i].IncomingCalls > results[j].IncomingCalls
		}
		return strings.ToLower(results[i].Name) < strings.ToLower(results[j].Name)
	})

	if top > 0 && len(results) > top {
		results = results[:top]
	}
	return results, skipped
}

// withoutMultiTargetDispatch drops the possible-target edges of every source
// call site that has more than one distinct possible target, and returns the
// number of included sites dropped.
func withoutMultiTargetDispatch(calls []graph.CallEdge, include func(graph.CallEdge) bool) ([]graph.CallEdge, int) {
	targets := make(map[sourceCallSiteKey]map[string]struct{})
	for _, call := range calls {
		if call.Resolution != graph.CallResolutionCHA || call.CalleeSymbolID == "" || !hasSourceCallLocation(call) {
			continue
		}
		key := callSourceSiteKey(call)
		if targets[key] == nil {
			targets[key] = make(map[string]struct{})
		}
		targets[key][call.CalleeSymbolID] = struct{}{}
	}
	kept := make([]graph.CallEdge, 0, len(calls))
	dropped := make(map[sourceCallSiteKey]struct{})
	for _, call := range calls {
		if call.Resolution == graph.CallResolutionCHA && hasSourceCallLocation(call) {
			key := callSourceSiteKey(call)
			if len(targets[key]) > 1 {
				if include(call) {
					dropped[key] = struct{}{}
				}
				continue
			}
		}
		kept = append(kept, call)
	}
	return kept, len(dropped)
}
