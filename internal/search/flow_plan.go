package search

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

// flowUse is what one fact does with one of the values it reads. Only uses
// that may lead to a sink are listed.
type flowUse struct {
	targets []int32
	step    *FlowStep
	frame   int32 // of the call entered, or -1
	// trusted are the sink kinds an argument sanitizer validated the value
	// for, sanitized those a sanitizer call makes its result safe for.
	trusted, sanitized int32
	low                bool
}

// flowReturnSite is one result of a function at one call site.
type flowReturnSite struct {
	function, frame, result int32
}

// flowRead is a value that reaches a sink if it is tainted.
type flowRead struct {
	value, trusted int32
}

type flowSink struct {
	key           string // the same for facts that are reported once
	endpoint      FlowEndpoint
	severity      string // of a custom sink
	parameterOnly bool
	step          *FlowStep
	reads         []flowRead
}

// flowSeed is a value that a source taints directly.
type flowSeed struct {
	value int32
	step  *FlowStep
}

type flowValue struct {
	function int32
	result   int32 // which result of its function it is, or -1
	uses     []flowUse
}

// flowPlan is everything a tainted value can do. Values that cannot reach a
// sink are left out.
type flowPlan struct {
	values   []flowValue
	returns  map[flowReturnSite][]flowUse
	returned map[[2]int32][]flowUse // by function and result, at every call site
	sinks    []flowSink
	seeds    [][]flowSeed // by source
}

// flowPlanner plans one function after the other.
type flowPlanner struct {
	*flowAnalyzer
	plan   *flowPlan
	params [][]int32 // the values of a function's parameters, -1 if left out
	frames int32

	// Of the function being planned:
	index    int
	function graph.FlowFunction
	names    flowNames
	values   map[string]int32
	reads    []flowPendingUse
	sinks    []flowPendingSink
	sites    map[flowSite]int32
}

type flowSite struct {
	line, column int
	target       string
}

type flowPendingUse struct {
	ref string
	use flowUse
}

type flowPendingSink struct {
	refs []string
	sink flowSink
}

func (a *flowAnalyzer) readPlan(records graph.FlowRecords) error {
	p := &flowPlanner{
		flowAnalyzer: a,
		plan:         &flowPlan{returns: map[flowReturnSite][]flowUse{}, returned: map[[2]int32][]flowUse{}},
		params:       make([][]int32, len(a.functions)),
		names:        flowNames{}, values: map[string]int32{}, sites: map[flowSite]int32{},
	}
	for index, function := range a.functions {
		known := map[string]int32{}
		for at, parameter := range function.Params {
			value := int32(-1)
			if id := a.interfaces[index].params[at]; id >= 0 && a.relevant[id] {
				var ok bool
				if value, ok = known[parameter.Name]; !ok {
					value = p.newValue(index, parameter.Name)
					known[parameter.Name] = value
				}
			}
			p.params[index] = append(p.params[index], value)
		}
	}
	err := a.eachFunction(records, p.addFunction)
	a.plan = p.plan
	return err
}

func (p *flowPlanner) newValue(function int, name string) int32 {
	p.plan.values = append(p.plan.values, flowValue{function: int32(function), result: int32(flowReturnIndex(name))})
	return int32(len(p.plan.values) - 1)
}

func (p *flowPlanner) addFunction(index int, function graph.FlowFunction) {
	p.index, p.function = index, function
	p.names.load(function)
	clear(p.values)
	clear(p.sites)
	p.reads, p.sinks = p.reads[:0], p.sinks[:0]
	for at, parameter := range function.Params {
		if value := p.params[index][at]; value >= 0 {
			p.values[parameter.Name] = value
		}
	}
	calls := p.calls[index]
	for factIndex, fact := range function.Facts {
		switch fact.Kind {
		case "source":
			if p.options.Source == "" || fact.SourceKind == p.options.Source {
				p.addSource(fact, fact.Target)
			}
		case "transfer", "return":
			if targets := p.wanted(fact.Target); targets != nil {
				p.addUse(fact.Inputs, flowUse{targets: targets, step: p.step(fact, fact.Kind, fact.Detail), frame: -1})
			}
		case "call":
			p.addCustomSources(factIndex, fact)
			p.addCall(fact, calls[0])
			calls = calls[1:]
		}
		p.addSinks(factIndex, fact)
	}

	// Now every value of the function is known.
	byRoot := map[string][]string{}
	for name := range p.values {
		byRoot[flowRefRoot(name)] = append(byRoot[flowRefRoot(name)], name)
	}
	related := func(ref string) []int32 {
		var values []int32
		for _, name := range byRoot[flowRefRoot(ref)] {
			if flowRefsRelated(ref, name) {
				values = append(values, p.values[name])
			}
		}
		slices.Sort(values)
		return values
	}
	for _, pending := range p.reads {
		for _, value := range related(pending.ref) {
			uses := &p.plan.values[value].uses
			*uses = append(*uses, pending.use)
		}
	}
	for _, pending := range p.sinks {
		for _, ref := range pending.refs {
			for _, value := range related(ref) {
				if read := (flowRead{value, p.trustedKinds(ref)}); !slices.Contains(pending.sink.reads, read) {
					pending.sink.reads = append(pending.sink.reads, read)
				}
			}
		}
		if len(pending.sink.reads) > 0 {
			p.plan.sinks = append(p.plan.sinks, pending.sink)
		}
	}
}

func (p *flowPlanner) step(fact graph.FlowFact, kind, detail string) *FlowStep {
	return &FlowStep{Kind: kind, Function: p.functions[p.index].Name, Detail: detail, File: p.functions[p.index].File, Line: fact.Line}
}

// wanted returns those of the function's values that may reach a sink.
func (p *flowPlanner) wanted(names ...string) []int32 {
	var targets []int32
	for _, name := range names {
		id, read := p.names[flowRefRoot(name)]
		if !read || !p.relevant[p.interfaces[p.index].first+id] {
			continue
		}
		value, known := p.values[name]
		if !known {
			value = p.newValue(p.index, name)
			p.values[name] = value
		}
		targets = append(targets, value)
	}
	return targets
}

func (p *flowPlanner) addUse(refs []string, use flowUse) {
	for at, ref := range refs {
		if !slices.Contains(refs[:at], ref) {
			use.trusted = p.trustedKinds(ref)
			p.reads = append(p.reads, flowPendingUse{ref, use})
		}
	}
}

func (p *flowPlanner) addCall(fact graph.FlowFact, call flowCall) {
	site := flowSite{fact.Line, fact.Column, fact.Target}
	frame, known := p.sites[site]
	if !known {
		frame = p.frames
		p.frames++
		p.sites[site] = frame
	}
	for _, callee := range call.targets {
		var step *FlowStep
		for argument, refs := range fact.Arguments {
			parameter := flowParameter(p.functions[callee], argument)
			if parameter < 0 || p.params[callee][parameter] < 0 {
				continue
			}
			if step == nil {
				step = p.step(fact, "call", "passes value to "+p.functions[callee].Name)
			}
			p.addUse(refs, flowUse{targets: p.params[callee][parameter : parameter+1], step: step, frame: frame})
		}
	}
	first := p.wanted(flowResultNames(fact.Target, 0)...)
	if call.sanitized != 0 {
		if first != nil {
			use := flowUse{targets: first, step: p.step(fact, "sanitizer", fact.Detail), frame: -1, sanitized: call.sanitized}
			p.addUse(fact.Inputs, use)
			p.addReturn(call, frame, 0, use)
		}
		return
	}
	if len(call.targets) == 0 {
		if first != nil {
			p.addUse(fact.Inputs, flowUse{targets: first, step: p.step(fact, "external_call", fact.Detail), frame: -1, low: true})
		}
		return
	}
	var results []int32
	for _, callee := range call.targets {
		for _, returned := range p.interfaces[callee].returned {
			if !slices.Contains(results, returned.result) {
				results = append(results, returned.result)
			}
		}
	}
	var step *FlowStep
	for _, result := range results {
		targets := first
		if result > 0 {
			targets = p.wanted(flowResultNames(fact.Target, int(result))...)
		}
		if targets == nil {
			continue
		}
		if step == nil {
			step = p.step(fact, "return", "returns from "+fact.Callee)
		}
		p.addReturn(call, frame, result, flowUse{targets: targets, step: step, frame: -1})
	}
}

func (p *flowPlanner) addReturn(call flowCall, frame, result int32, use flowUse) {
	for _, callee := range call.targets {
		site, every := flowReturnSite{int32(callee), frame, result}, [2]int32{int32(callee), result}
		p.plan.returns[site] = append(p.plan.returns[site], use)
		p.plan.returned[every] = append(p.plan.returned[every], use)
	}
}

func (p *flowPlanner) addSource(fact graph.FlowFact, names ...string) {
	source := p.sourceID(p.functions[p.index], fact)
	for len(p.plan.seeds) <= source {
		p.plan.seeds = append(p.plan.seeds, nil)
	}
	step := p.step(fact, "source", fact.Detail)
	for _, value := range p.wanted(names...) {
		p.plan.seeds[source] = append(p.plan.seeds[source], flowSeed{value, step})
	}
}

func (p *flowPlanner) addCustomSources(factIndex int, fact graph.FlowFact) {
	for _, source := range p.customSources[[2]int{p.index, factIndex}] {
		if p.options.Source != "" && source.Kind != p.options.Source {
			continue
		}
		var names []string
		if source.Return == nil || *source.Return == 0 {
			names = append(names, fact.Target)
		}
		if source.Return != nil {
			names = append(names, fmt.Sprintf("%s:%d", fact.Target, *source.Return))
		} else {
			for result := range 8 {
				names = append(names, fmt.Sprintf("%s:%d", fact.Target, result))
			}
		}
		p.addSource(graph.FlowFact{SourceKind: source.Kind, Target: fact.Target, Detail: "return of " + fact.Callee + " (custom source)", Line: fact.Line}, names...)
	}
}

func (p *flowPlanner) addSinks(factIndex int, fact graph.FlowFact) {
	function := p.functions[p.index]
	add := func(kind, severity string, parameterOnly bool, refs []string) {
		if p.options.Sink != "" && kind != p.options.Sink {
			return
		}
		p.sinks = append(p.sinks, flowPendingSink{refs: refs, sink: flowSink{
			key:      fmt.Sprintf("%s|%d|%s|%s|%d", function.File, fact.Line, kind, function.ID, fact.Column),
			endpoint: FlowEndpoint{Kind: kind, Label: fact.Detail, Function: function.Name, File: function.File, Line: fact.Line},
			severity: severity, parameterOnly: parameterOnly,
			step: p.step(fact, "sink", fact.Detail),
		}})
	}
	if fact.Kind == "sink" {
		add(fact.SinkKind, "", fact.ParameterOnly, fact.Inputs)
	}
	for _, sink := range p.customSinks[[2]int{p.index, factIndex}] {
		var refs []string
		for argument, values := range fact.Arguments {
			if sink.Argument == nil || *sink.Argument == argument {
				refs = append(refs, values...)
			}
		}
		severity := sink.Severity
		if severity == "" {
			severity = "high"
		}
		add(sink.Kind, severity, false, refs)
	}
}

// trustedKinds is the set of sink kinds that argument sanitizers trust ref for.
func (p *flowPlanner) trustedKinds(ref string) int32 {
	kinds := int32(0)
	for _, sanitizer := range p.argSanitized[p.index] {
		if ref == sanitizer.ref || strings.HasPrefix(ref, sanitizer.ref+".") {
			kinds = p.internSanitized(kinds, sanitizer.kinds)
		}
	}
	return kinds
}
