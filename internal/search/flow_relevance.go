package search

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

// The facts of a large project take more memory than everything else together.
// The preparation of an analysis therefore reads them three times, one function
// at a time: to number the functions and their identifiers, to find what may
// reach a sink, and to plan what a tainted value can do.

// flowNames numbers the identifiers of one function: its parameters, its
// results and then every other one in the order of the facts. Reading the same
// function again gives the same numbers.
type flowNames map[string]int32

func (names flowNames) load(function graph.FlowFunction) {
	clear(names)
	add := func(ref string) {
		if root := flowRefRoot(ref); root != "" {
			if _, known := names[root]; !known {
				names[root] = int32(len(names))
			}
		}
	}
	for _, parameter := range function.Params {
		add(parameter.Name)
	}
	for _, fact := range function.Facts {
		if flowReturnIndex(fact.Target) >= 0 {
			add(fact.Target)
		}
	}
	for _, fact := range function.Facts {
		add(fact.Target)
		for _, ref := range fact.Inputs {
			add(ref)
		}
		for _, argument := range fact.Arguments {
			for _, ref := range argument {
				add(ref)
			}
		}
	}
}

// flowInterface is what callers need to know of a function. The identifiers
// are numbered across all functions.
type flowInterface struct {
	first    int32 // the number of the function's first identifier
	params   []int32
	returned []flowReturned
}

type flowReturned struct {
	result, identifier int32
}

// eachFunction reads the facts of the selected functions, one at a time.
func (a *flowAnalyzer) eachFunction(records graph.FlowRecords, visit func(index int, function graph.FlowFunction)) error {
	seen := make([]bool, len(a.functions))
	for function, err := range a.selectedFunctions(records) {
		if err != nil {
			return err
		}
		if index := a.indexByKey[flowFunctionKey(function)]; !seen[index] {
			seen[index] = true
			visit(index, function)
		}
	}
	return nil
}

func (a *flowAnalyzer) selectedFunctions(records graph.FlowRecords) func(func(graph.FlowFunction, error) bool) {
	selected := func(file string) bool { return a.options.IncludeTests || !isTestFile(file) }
	return func(yield func(graph.FlowFunction, error) bool) {
		for function, err := range records.All(selected) {
			if err != nil {
				yield(function, fmt.Errorf("read security-flow facts: %w", err))
				return
			}
			if flowPackageSelected(function.ID, a.options.Packages) && !yield(function, nil) {
				return
			}
		}
	}
}

// readInterfaces numbers the functions and their identifiers.
func (a *flowAnalyzer) readInterfaces(records graph.FlowRecords) error {
	type entry struct {
		key         string
		function    graph.FlowFunction
		known       flowInterface
		identifiers int32
	}
	var entries []entry
	names := flowNames{}
	for function, err := range a.selectedFunctions(records) {
		if err != nil {
			return err
		}
		names.load(function)
		read := entry{key: flowFunctionKey(function), function: function, identifiers: int32(len(names))}
		for _, parameter := range function.Params {
			number, ok := names[flowRefRoot(parameter.Name)]
			if !ok {
				number = -1
			}
			read.known.params = append(read.known.params, number)
		}
		for _, fact := range function.Facts {
			if result := flowReturnIndex(fact.Target); result >= 0 {
				returned := flowReturned{int32(result), names[flowRefRoot(fact.Target)]}
				if !slices.Contains(read.known.returned, returned) {
					read.known.returned = append(read.known.returned, returned)
				}
			}
		}
		read.function.Facts = nil
		entries = append(entries, read)
	}
	slices.SortStableFunc(entries, func(left, right entry) int { return strings.Compare(left.key, right.key) })
	entries = slices.CompactFunc(entries, func(left, right entry) bool { return left.key == right.key })
	counts := make([]int32, len(entries))
	for index, read := range entries {
		a.functions = append(a.functions, read.function)
		a.interfaces = append(a.interfaces, read.known)
		a.indexByKey[read.key] = index
		a.keysByID[read.function.ID] = append(a.keysByID[read.function.ID], index)
		counts[index] = read.identifiers
	}

	next := int32(0)
	for index := range a.interfaces {
		known := &a.interfaces[index]
		known.first = next
		for at := range known.params {
			if known.params[at] >= 0 {
				known.params[at] += next
			}
		}
		for at := range known.returned {
			known.returned[at].identifier += next
		}
		next += counts[index]
	}
	a.identifiers = int(next)
	return nil
}

// flowLinks leads from an identifier that matters to those that then matter
// too, because they may taint it.
type flowLinks struct {
	from, to []int32
}

func (links *flowLinks) add(from, to int32) {
	links.from, links.to = append(links.from, from), append(links.to, to)
}

// reach returns which of count identifiers can be reached from the given ones.
func (links *flowLinks) reach(from []int32, count int) []bool {
	starts := make([]int32, count+1)
	for _, source := range links.from {
		starts[source+1]++
	}
	for index := range count {
		starts[index+1] += starts[index]
	}
	next, targets := slices.Clone(starts), make([]int32, len(links.to))
	for index, source := range links.from {
		targets[next[source]] = links.to[index]
		next[source]++
	}
	reached := make([]bool, count)
	queue := slices.Clone(from)
	for len(queue) > 0 {
		identifier := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if reached[identifier] {
			continue
		}
		reached[identifier] = true
		queue = append(queue, targets[starts[identifier]:starts[identifier+1]]...)
	}
	return reached
}

// readRelevant resolves the calls and finds the identifiers that may reach a
// sink. Most never do, and no finding depends on them, so the analysis need not
// follow what taints them. It ignores the call-site context and the fields of a
// value. It can therefore only find too many, never too few.
func (a *flowAnalyzer) readRelevant(records graph.FlowRecords) error {
	a.calls = make([][]flowCall, len(a.functions))
	a.argSanitized = make([][]flowArgSanitized, len(a.functions))
	a.customSources = make(map[[2]int][]FlowCustomSource)
	a.customSinks = make(map[[2]int][]FlowCustomSink)
	var links flowLinks
	var sinks []int32
	names := flowNames{}
	err := a.eachFunction(records, func(index int, function graph.FlowFunction) {
		names.load(function)
		number := func(name string) int32 {
			if id, ok := names[flowRefRoot(name)]; ok {
				return a.interfaces[index].first + id
			}
			return -1 // nothing reads it
		}
		link := func(from int32, refs []string) {
			for _, ref := range refs {
				if to := number(ref); from >= 0 && to >= 0 {
					links.add(from, to)
				}
			}
		}
		sink := func(kind string, refs []string) {
			for _, ref := range refs {
				if id := number(ref); id >= 0 && (a.options.Sink == "" || kind == a.options.Sink) {
					sinks = append(sinks, id)
				}
			}
		}
		for factIndex, fact := range function.Facts {
			switch fact.Kind {
			case "sink":
				sink(fact.SinkKind, fact.Inputs)
			case "transfer", "return":
				link(number(fact.Target), fact.Inputs)
			case "call":
				call := a.resolve(index, factIndex, function, fact)
				a.calls[index] = append(a.calls[index], call)
				for _, custom := range a.customSinks[[2]int{index, factIndex}] {
					for argument, refs := range fact.Arguments {
						if custom.Argument == nil || *custom.Argument == argument {
							sink(custom.Kind, refs)
						}
					}
				}
				for _, callee := range call.targets {
					for argument, refs := range fact.Arguments {
						if parameter := flowParameter(a.functions[callee], argument); parameter >= 0 {
							link(a.interfaces[callee].params[parameter], refs)
						}
					}
					for _, returned := range a.interfaces[callee].returned {
						for _, name := range flowResultNames(fact.Target, int(returned.result)) {
							if from := number(name); from >= 0 {
								links.add(from, returned.identifier)
							}
						}
					}
				}
				if len(call.targets) == 0 || call.sanitized != 0 {
					for _, name := range flowResultNames(fact.Target, 0) {
						link(number(name), fact.Inputs)
					}
				}
			}
		}
	})
	a.relevant = links.reach(sinks, a.identifiers)
	return err
}

// flowResultNames are the names of one result of a call. The first is also
// known by the call's own name.
func flowResultNames(call string, result int) []string {
	if result == 0 {
		return []string{call, call + ":0"}
	}
	return []string{fmt.Sprintf("%s:%d", call, result)}
}

// flowParameter is the index of the parameter that receives an argument, or -1.
func flowParameter(function graph.FlowFunction, argument int) int {
	last := len(function.Params) - 1
	if argument <= last {
		return argument
	}
	if last >= 0 && strings.HasPrefix(function.Params[last].Type, "...") {
		return last
	}
	return -1
}
