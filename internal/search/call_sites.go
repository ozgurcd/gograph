package search

import (
	"iter"

	"github.com/ozgurcd/gograph/internal/graph"
)

type sourceCallSiteKey struct {
	callerIdentity string
	file           string
	line           int
	column         int
	calleeRaw      string
}

func callSourceSiteKey(call *graph.CallEdge) sourceCallSiteKey {
	callerIdentity := call.CallerSymbolID
	if callerIdentity == "" {
		callerIdentity = call.CallerName
	}
	return sourceCallSiteKey{
		callerIdentity: callerIdentity,
		file:           call.File,
		line:           call.Line,
		column:         call.Column,
		calleeRaw:      call.CalleeRaw,
	}
}

func hasSourceCallLocation(call *graph.CallEdge) bool {
	return call.File != "" && call.Line > 0
}

// siteRecords holds a value for each key of a call site. The calls of a stored
// graph are sorted by position, so what is recorded for one position is
// dropped at the next: a map of every site would outweigh the calls.
type siteRecords[K comparable, V any] struct {
	records      map[K]V
	sorted       bool
	file         string
	line, column int
}

func newSiteRecords[K comparable, V any](calls []graph.CallEdge) *siteRecords[K, V] {
	return &siteRecords[K, V]{records: make(map[K]V), sorted: callsSortedByPosition(calls)}
}

func callsSortedByPosition(calls []graph.CallEdge) bool {
	for i := 1; i < len(calls); i++ {
		a, b := &calls[i-1], &calls[i]
		if a.File != b.File {
			if a.File > b.File {
				return false
			}
		} else if a.Line > b.Line || a.Line == b.Line && a.Column > b.Column {
			return false
		}
	}
	return true
}

// at returns the records that can concern call.
func (s *siteRecords[K, V]) at(call *graph.CallEdge) map[K]V {
	if s.sorted && (call.Line != s.line || call.Column != s.column || call.File != s.file) {
		clear(s.records)
		s.file, s.line, s.column = call.File, call.Line, call.Column
	}
	return s.records
}

// sourceCallSites yields one representative edge per source call expression.
// Precise interface dispatch stores one parallel edge per valid target, while
// source-oriented metrics must count the invocation itself only once.
// Synthetic wrapper forwarding has no source expression and is excluded.
func sourceCallSites(calls []graph.CallEdge) iter.Seq2[int, *graph.CallEdge] {
	return distinctCalls(calls, nil, callSourceSiteKey)
}

type targetSiteKey struct {
	site   sourceCallSiteKey
	target string
}

// targetCallSites yields one edge per distinct target at each source
// expression. This is the correct view for per-symbol fan-in metrics: parallel
// interface targets count once each, while duplicate edges to the same target
// do not inflate the result. Calls that skip selects do not exist for it.
func targetCallSites(calls []graph.CallEdge, skip func(*graph.CallEdge) bool) iter.Seq2[int, *graph.CallEdge] {
	return distinctCalls(calls, skip, func(call *graph.CallEdge) targetSiteKey {
		target := call.CalleeSymbolID
		if target == "" {
			target = call.CalleeRaw
		}
		return targetSiteKey{site: callSourceSiteKey(call), target: target}
	})
}

// distinctCalls yields the first call of every key, numbered.
func distinctCalls[K comparable](calls []graph.CallEdge, skip func(*graph.CallEdge) bool, key func(*graph.CallEdge) K) iter.Seq2[int, *graph.CallEdge] {
	return func(yield func(int, *graph.CallEdge) bool) {
		seen := newSiteRecords[K, struct{}](calls)
		count := 0
		for i := range calls {
			call := &calls[i]
			if call.Synthetic || skip != nil && skip(call) {
				continue
			}
			// Legacy and hand-built graphs may have no source provenance. There is
			// no evidence that two such records are the same invocation, so preserve
			// their historical edge-count behavior instead of collapsing them.
			if hasSourceCallLocation(call) {
				records, key := seen.at(call), key(call)
				if _, exists := records[key]; exists {
					continue
				}
				records[key] = struct{}{}
			}
			if !yield(count, call) {
				return
			}
			count++
		}
	}
}

// sourceTargetCallCounts counts distinct source-target pairs and propagates a
// real wrapper target through traversal-only forwarding edges to the declared
// promoted method that executes.
func sourceTargetCallCounts(calls []graph.CallEdge, skip, include func(*graph.CallEdge) bool) (map[string]int, map[string]int) {
	forward := make(map[string][]string)
	for i := range calls {
		call := &calls[i]
		if call.Synthetic && call.CallerSymbolID != "" && call.CalleeSymbolID != "" && (skip == nil || !skip(call)) {
			forward[call.CallerSymbolID] = append(forward[call.CallerSymbolID], call.CalleeSymbolID)
		}
	}

	byID := make(map[string]int)
	byRaw := make(map[string]int)
	sites := newSiteRecords[targetSiteKey, struct{}](calls)
	for _, call := range targetCallSites(calls, skip) {
		if include != nil && !include(call) {
			continue
		}
		counted := sites.at(call)
		if call.CalleeSymbolID == "" {
			if !hasSourceCallLocation(call) {
				byRaw[call.CalleeRaw]++
				continue
			}
			key := targetSiteKey{site: callSourceSiteKey(call), target: call.CalleeRaw}
			if _, exists := counted[key]; !exists {
				counted[key] = struct{}{}
				byRaw[call.CalleeRaw]++
			}
			continue
		}
		visited := make(map[string]bool)
		queue := []string{call.CalleeSymbolID}
		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]
			if id == "" || visited[id] {
				continue
			}
			visited[id] = true
			if !hasSourceCallLocation(call) {
				byID[id]++
			} else {
				key := targetSiteKey{site: callSourceSiteKey(call), target: id}
				if _, exists := counted[key]; !exists {
					counted[key] = struct{}{}
					byID[id]++
				}
			}
			queue = append(queue, forward[id]...)
		}
	}
	return byID, byRaw
}
