package search

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

// flowTraceKey identifies one tainted value of the source being followed: its
// value, its (interned) call-site stack and the sink kinds it was sanitized
// for. One source can have a million traces, so they are kept small.
type flowTraceKey struct {
	value, stack, sanitized int32
}

type flowTrace struct {
	path int32 // the best known, in flowPaths
	// low marks paths crossing an unresolved call or an unmatched return.
	low bool
	// truncated marks a call stack whose oldest frames were dropped.
	truncated bool
}

type flowEvent struct {
	key   flowTraceKey
	trace flowTrace
}

// flowPaths holds the paths of the source being followed. Paths that extend
// the same prefix share it. The first element is the empty path.
type flowPaths []flowPathNode

type flowPathNode struct {
	step         *FlowStep // shared by every path through the same fact
	prev, length int32
}

func (paths *flowPaths) extend(path int32, step *FlowStep) int32 {
	last := (*paths)[path].step
	if last != nil && (last == step || last.Kind == step.Kind && last.File == step.File && last.Line == step.Line && last.Detail == step.Detail) {
		return path
	}
	*paths = append(*paths, flowPathNode{step: step, prev: path, length: (*paths)[path].length + 1})
	return int32(len(*paths) - 1)
}

func (paths flowPaths) steps(path int32) []*FlowStep {
	steps := make([]*FlowStep, paths[path].length)
	for ; path != 0; path = paths[path].prev {
		steps[paths[path].length-1] = paths[path].step
	}
	return steps
}

// compare orders shorter paths first and equal-length paths by their first
// different step, so that a choice never depends on the order of the work.
func (paths flowPaths) compare(left, right int32, steps func(a, b *FlowStep) int) int {
	if order := cmp.Compare(paths[left].length, paths[right].length); order != 0 {
		return order
	}
	order := 0
	for ; left != right; left, right = paths[left].prev, paths[right].prev {
		if step := steps(paths[left].step, paths[right].step); step != 0 {
			order = step
		}
	}
	return order
}

// compareFlowSteps orders the paths of one trace.
func compareFlowSteps(a, b *FlowStep) int {
	if a == b {
		return 0
	}
	return cmp.Or(strings.Compare(a.File, b.File), strings.Compare(a.Kind, b.Kind), strings.Compare(a.Function, b.Function), strings.Compare(a.Detail, b.Detail), cmp.Compare(a.Line, b.Line))
}

// compareResultSteps orders the paths a finding can be reported with.
func compareResultSteps(a, b *FlowStep) int {
	if a == b {
		return 0
	}
	return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), strings.Compare(a.Kind+a.Function+a.Detail, b.Kind+b.Function+b.Detail))
}

// better is a strict order: confident before low, complete stack before
// truncated, then by path.
func (paths flowPaths) better(candidate, existing flowTrace) bool {
	if candidate.low != existing.low {
		return !candidate.low
	}
	if candidate.truncated != existing.truncated {
		return !candidate.truncated
	}
	return paths.compare(candidate.path, existing.path, compareFlowSteps) < 0
}

// flowFinding is the best path from one source to one sink.
type flowFinding struct {
	sink  *flowSink
	low   bool
	steps []*FlowStep
}

func (finding flowFinding) better(existing flowFinding) bool {
	if finding.low != existing.low {
		return !finding.low
	}
	if len(finding.steps) != len(existing.steps) {
		return len(finding.steps) < len(existing.steps)
	}
	return slices.CompareFunc(finding.steps, existing.steps, compareResultSteps) < 0
}

// run follows one source after the other: the traces of two sources never
// meet, so only those of one are held at a time.
//
// The work is shared: every source may use an equal part of what the sources
// before it left, so that an incomplete analysis has the shortest paths of each
// source instead of all paths of the first. A source that needs more is
// followed again when the others are done, with all the work that is left. An
// analysis whose work fits the budget is therefore always complete.
func (a *flowAnalyzer) run() []FlowResult {
	a.traces, a.paths = map[flowTraceKey]flowTrace{}, flowPaths{{}}
	found := make([]map[string]flowFinding, len(a.plan.seeds))
	var sources, unfinished []int
	for source, seeds := range a.plan.seeds {
		if len(seeds) > 0 {
			sources = append(sources, source)
		}
	}
	spent := make([]int, len(a.plan.seeds))
	for at, source := range sources {
		var complete bool
		found[source], spent[source], complete = a.follow(source, (a.maxWork-a.work)/(len(sources)-at))
		a.work += spent[source]
		if !complete {
			unfinished = append(unfinished, source)
		}
	}
	for _, source := range unfinished {
		a.work -= spent[source]
		more, work, complete := a.follow(source, a.maxWork-a.work)
		a.work += work
		found[source] = more
		if !complete {
			a.exhausted = true
			break
		}
	}
	return a.results(found)
}

// follow passes the taint of one source on until nothing changes, or until it
// has done limit steps.
func (a *flowAnalyzer) follow(source, limit int) (found map[string]flowFinding, work int, complete bool) {
	clear(a.traces)
	a.paths, a.events = a.paths[:1], a.events[:0]
	complete = true
	add := func(key flowTraceKey, trace flowTrace) (kept bool) {
		if work >= limit {
			complete = false
			return false
		}
		work++
		a.workBy[a.plan.values[key.value].function]++
		if existing, exists := a.traces[key]; exists && !a.paths.better(trace, existing) {
			return false
		}
		a.traces[key] = trace
		a.events = append(a.events, flowEvent{key, trace})
		return true
	}
	pass := func(event flowEvent, uses []flowUse) {
		for i := range uses {
			use, key, trace := &uses[i], event.key, event.trace
			key.sanitized = a.mergeSanitized(a.mergeSanitized(key.sanitized, use.trusted), use.sanitized)
			trace.low = trace.low || use.low
			known, kept := len(a.paths), false
			trace.path = a.paths.extend(trace.path, use.step)
			for _, target := range use.targets {
				key.value = target
				kept = add(key, trace) || kept
			}
			if !kept {
				a.paths = a.paths[:known] // most new paths are not better
			}
		}
	}
	for _, seed := range a.plan.seeds[source] {
		add(flowTraceKey{value: seed.value}, flowTrace{path: a.paths.extend(0, seed.step)})
	}
	for next := 0; next < len(a.events) && complete; next++ {
		if next >= 1<<16 && next > len(a.events)/2 {
			a.events = a.events[:copy(a.events, a.events[next:])]
			next = 0
		}
		event := a.events[next]
		// A better trace has its own event.
		if a.traces[event.key] != event.trace {
			continue
		}
		value := &a.plan.values[event.key.value]
		uses := value.uses
		for i := range uses {
			passed := event
			if uses[i].frame >= 0 {
				var dropped bool
				passed.key.stack, dropped = a.pushFrame(event.key.stack, uses[i].frame)
				passed.trace.truncated = event.trace.truncated || dropped
			}
			pass(passed, uses[i:i+1])
		}
		if value.result < 0 {
			continue
		}
		if frames := a.stacks[event.key.stack]; len(frames) > 0 {
			event.key.stack = a.popFrame(event.key.stack)
			pass(event, a.plan.returns[flowReturnSite{value.function, frames[len(frames)-1], value.result}])
			continue
		}
		// If the matching call site was dropped from the stack, this return
		// may reach callers that never passed the value.
		event.trace.low = event.trace.low || event.trace.truncated
		pass(event, a.plan.returned[[2]int32{value.function, value.result}])
	}
	return a.findings(source), work, complete
}

// findings returns the sinks that the source just followed reaches.
func (a *flowAnalyzer) findings(source int) map[string]flowFinding {
	read := map[int32][]flowEvent{}
	for key, trace := range a.traces {
		if a.sinkValues[key.value] {
			read[key.value] = append(read[key.value], flowEvent{key, trace})
		}
	}
	found := map[string]flowFinding{}
	best := map[flowTraceKey]flowTrace{} // by stack and sanitized kinds
	for index := range a.plan.sinks {
		sink := &a.plan.sinks[index]
		clear(best)
		for _, use := range sink.reads {
			for _, event := range read[use.value] {
				key := flowTraceKey{stack: event.key.stack, sanitized: a.mergeSanitized(event.key.sanitized, use.trusted)}
				if sanitized := a.sanitized[key.sanitized]; sanitized["*"] || sanitized[sink.endpoint.Kind] {
					continue
				}
				if existing, exists := best[key]; !exists || a.paths.better(event.trace, existing) {
					best[key] = event.trace
				}
			}
		}
		var chosen flowTrace
		for _, trace := range best {
			if a.options.Term != "" && !flowResultMatches(a.result(source, a.finding(sink, trace)), a.options.Term) {
				continue
			}
			if chosen.path == 0 || trace.low != chosen.low && !trace.low ||
				trace.low == chosen.low && a.paths.compare(trace.path, chosen.path, compareResultSteps) < 0 {
				chosen = trace
			}
		}
		if chosen.path == 0 {
			continue
		}
		finding := a.finding(sink, chosen)
		if existing, exists := found[sink.key]; !exists || finding.better(existing) {
			found[sink.key] = finding
		}
	}
	return found
}

func (a *flowAnalyzer) finding(sink *flowSink, trace flowTrace) flowFinding {
	return flowFinding{sink: sink, low: trace.low, steps: append(a.paths.steps(trace.path), sink.step)}
}

func (a *flowAnalyzer) result(source int, finding flowFinding) FlowResult {
	endpoint := a.sources[source].endpoint
	result := FlowResult{
		Severity: finding.sink.severity, Confidence: "medium", ParameterOnly: finding.sink.parameterOnly,
		Source: endpoint, Sink: finding.sink.endpoint, Path: finding.steps,
	}
	if finding.low {
		result.Confidence = "low"
	}
	if result.Severity == "" {
		result.Severity = flowSeverity(endpoint.Kind, result.Sink.Kind)
	}
	if result.ParameterOnly && result.Severity == "high" {
		result.Severity = "medium"
	}
	return result
}

// results lists the findings. Several facts of one line can have the same
// source and sink; they are in the same order in every run.
func (a *flowAnalyzer) results(found []map[string]flowFinding) []FlowResult {
	type keyed struct {
		key    string
		result FlowResult
	}
	var all []keyed
	for source, findings := range found {
		for _, key := range slices.Sorted(maps.Keys(findings)) {
			all = append(all, keyed{a.sources[source].key + "|" + key, a.result(source, findings[key])})
		}
		found[source] = nil
	}
	slices.SortFunc(all, func(left, right keyed) int {
		return cmp.Or(compareFlowResults(left.result, right.result), strings.Compare(left.key, right.key))
	})
	results := make([]FlowResult, len(all))
	for index := range all {
		results[index] = all[index].result
	}
	return results
}

func compareFlowResults(left, right FlowResult) int {
	return cmp.Or(
		cmp.Compare(flowSeverityRank(right.Severity), flowSeverityRank(left.Severity)),
		strings.Compare(left.Sink.File, right.Sink.File), cmp.Compare(left.Sink.Line, right.Sink.Line),
		strings.Compare(left.Source.File, right.Source.File), cmp.Compare(left.Source.Line, right.Source.Line),
		strings.Compare(left.Sink.Function, right.Sink.Function), strings.Compare(left.Source.Kind, right.Source.Kind),
	)
}

// pushFrame returns the stack after a call, and whether its oldest frame had
// to be dropped.
func (a *flowAnalyzer) pushFrame(stack, frame int32) (after int32, dropped bool) {
	current := a.stacks[stack]
	dropped = len(current)+1 > a.contextDepth
	call := [2]int32{stack, frame}
	after, known := a.pushed[call]
	if !known {
		frames := append(slices.Clone(current), frame)
		after = a.internStack(frames[max(0, len(frames)-a.contextDepth):])
		a.pushed[call] = after
	}
	return after, dropped
}

// popFrame returns the stack before the last call of a non-empty stack.
func (a *flowAnalyzer) popFrame(stack int32) int32 {
	caller, known := a.popped[stack]
	if !known {
		frames := a.stacks[stack]
		caller = a.internStack(frames[:len(frames)-1])
		a.popped[stack] = caller
	}
	return caller
}

func (a *flowAnalyzer) mergeSanitized(left, right int32) int32 {
	switch {
	case right == 0 || left == right:
		return left
	case left == 0:
		return right
	}
	pair := [2]int32{left, right}
	merged, known := a.merged[pair]
	if !known {
		merged = a.internSanitized(left, a.sanitized[right])
		a.merged[pair] = merged
	}
	return merged
}
