package precise

import (
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"
)

const (
	// maxTemplateFlowSteps bounds the values visited for one template site.
	maxTemplateFlowSteps = 50_000
	// maxTemplateTextCombinations bounds the texts one concatenation yields.
	maxTemplateTextCombinations = 64
)

// valueFlow is a value and the instruction through which it was reached.
// global is the package-level variable it was read from, if any.
type valueFlow struct {
	value  ssa.Value
	user   ssa.Instruction
	global *ssa.Global
}

// templateParam is a parameter of a repository function; index does not count
// the receiver.
type templateParam struct {
	function string
	index    int
}

// valueFlowIndex answers where an SSA value may come from inside the
// repository. The repository is a closed world here: a test can reach a
// template only through repository code, so callers and stores elsewhere do
// not matter.
type valueFlowIndex struct {
	callers      map[*ssa.Function][]ssa.CallInstruction
	callees      map[ssa.CallInstruction][]*ssa.Function
	valueCallers map[*ssa.Function][]ssa.CallInstruction // possible callers of a function used as a value
	addressTaken map[*ssa.Function]bool
	bindings     map[*ssa.FreeVar][]valueFlow
	stores       map[ssa.Value][]valueFlow  // by *ssa.Alloc, *ssa.Global or *ssa.FreeVar
	fieldStores  map[*types.Var][]valueFlow // by struct field
	mapUpdates   map[any][]valueFlow        // by map value, *ssa.Global or *types.Var
}

func newValueFlowIndex(functions []*ssa.Function, cg *callgraph.Graph) *valueFlowIndex {
	index := &valueFlowIndex{
		callers:      map[*ssa.Function][]ssa.CallInstruction{},
		callees:      map[ssa.CallInstruction][]*ssa.Function{},
		valueCallers: map[*ssa.Function][]ssa.CallInstruction{},
		addressTaken: map[*ssa.Function]bool{},
		bindings:     map[*ssa.FreeVar][]valueFlow{},
		stores:       map[ssa.Value][]valueFlow{},
		fieldStores:  map[*types.Var][]valueFlow{},
		mapUpdates:   map[any][]valueFlow{},
	}
	for _, fn := range functions {
		if cg != nil && cg.Nodes[fn] != nil {
			for _, edge := range cg.Nodes[fn].Out {
				switch {
				case edge.Site == nil:
				case edge.Site.Common().IsInvoke():
					index.callees[edge.Site] = append(index.callees[edge.Site], edge.Callee.Func)
					index.callers[edge.Callee.Func] = append(index.callers[edge.Callee.Func], edge.Site)
				case edge.Site.Common().StaticCallee() == nil:
					// A call through a function value: CHA names every function
					// with its signature.
					index.valueCallers[edge.Callee.Func] = append(index.valueCallers[edge.Callee.Func], edge.Site)
				}
			}
		}
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				index.add(instruction)
			}
		}
	}
	return index
}

func (index *valueFlowIndex) add(instruction ssa.Instruction) {
	var called ssa.Value
	if site, ok := instruction.(ssa.CallInstruction); ok {
		if callee := site.Common().StaticCallee(); callee != nil {
			called = site.Common().Value
			index.callees[site] = append(index.callees[site], callee)
			index.callers[callee] = append(index.callers[callee], site)
		}
	}
	switch value := instruction.(type) {
	case *ssa.MakeClosure:
		fn := value.Fn.(*ssa.Function)
		for i, binding := range value.Bindings {
			index.bindings[fn.FreeVars[i]] = append(index.bindings[fn.FreeVars[i]], valueFlow{value: binding, user: value})
		}
		for _, referrer := range *value.Referrers() {
			if site, ok := referrer.(ssa.CallInstruction); !ok || site.Common().Value != value {
				index.addressTaken[fn] = true
			}
		}
		return
	case *ssa.Store:
		flow := valueFlow{value: value.Val, user: value}
		switch address := value.Addr.(type) {
		case *ssa.FieldAddr:
			if field := structField(address.X.Type(), address.Field); field != nil {
				index.fieldStores[field] = append(index.fieldStores[field], flow)
			}
		case *ssa.Global:
			flow.global = address
			index.stores[address] = append(index.stores[address], flow)
		default:
			index.stores[value.Addr] = append(index.stores[value.Addr], flow)
		}
	case *ssa.MapUpdate:
		key := mapIdentity(value.Map)
		index.mapUpdates[key] = append(index.mapUpdates[key], valueFlow{value: value.Value, user: value})
	}
	for _, operand := range instruction.Operands(nil) {
		if fn, ok := (*operand).(*ssa.Function); ok && *operand != called {
			index.addressTaken[fn] = true
		}
	}
}

// structField is field i of the struct t is, or points to.
func structField(t types.Type, i int) *types.Var {
	if pointer, ok := t.Underlying().(*types.Pointer); ok {
		t = pointer.Elem()
	}
	if structure, ok := t.Underlying().(*types.Struct); ok && i < structure.NumFields() {
		return structure.Field(i).Origin()
	}
	return nil
}

// mapIdentity joins updates of a map read from a variable or a field, which
// SSA loads into a new value every time.
func mapIdentity(value ssa.Value) any {
	if load, ok := value.(*ssa.UnOp); ok && load.Op == token.MUL {
		switch address := load.X.(type) {
		case *ssa.Global:
			return address
		case *ssa.FieldAddr:
			if field := structField(address.X.Type(), address.Field); field != nil {
				return field
			}
		}
	}
	return value
}

// sources returns the values flow.value may be a copy of. complete is false
// when it may also come from somewhere this index does not see.
func (index *valueFlowIndex) sources(flow valueFlow) (next []valueFlow, complete bool) {
	from := func(value ssa.Value, user ssa.Instruction) valueFlow {
		return valueFlow{value: value, user: user, global: flow.global}
	}
	switch value := flow.value.(type) {
	case *ssa.Phi:
		for _, edge := range value.Edges {
			next = append(next, from(edge, value))
		}
		return next, true
	case *ssa.ChangeType:
		return []valueFlow{from(value.X, value)}, true
	case *ssa.Convert:
		return []valueFlow{from(value.X, value)}, true
	case *ssa.ChangeInterface:
		return []valueFlow{from(value.X, value)}, true
	case *ssa.MakeInterface:
		return []valueFlow{from(value.X, value)}, true
	case *ssa.TypeAssert:
		return []valueFlow{from(value.X, value)}, true
	case *ssa.Call:
		return index.results(value, 0)
	case *ssa.Extract:
		switch tuple := value.Tuple.(type) {
		case *ssa.Call:
			return index.results(tuple, value.Index)
		case *ssa.TypeAssert:
			return []valueFlow{from(tuple.X, tuple)}, value.Index == 0
		case *ssa.Lookup:
			return index.elements(from(tuple.X, tuple))
		case *ssa.Next:
			if iterator, ok := tuple.Iter.(*ssa.Range); ok && value.Index == 2 {
				return index.elements(from(iterator.X, iterator))
			}
		}
	case *ssa.Lookup:
		return index.elements(from(value.X, value))
	case *ssa.Index:
		return index.elements(from(value.X, value))
	case *ssa.Field:
		return index.fieldSources(structField(value.X.Type(), value.Field))
	case *ssa.UnOp:
		if value.Op == token.MUL {
			return index.load(from(value.X, value), map[ssa.Value]bool{})
		}
	case *ssa.Parameter:
		return index.arguments(value)
	case *ssa.FreeVar:
		return index.bindings[value], len(index.bindings[value]) > 0
	}
	return nil, false
}

func (index *valueFlowIndex) results(call *ssa.Call, result int) (next []valueFlow, complete bool) {
	callees := index.callees[call]
	complete = len(callees) > 0
	for _, callee := range callees {
		if len(callee.Blocks) == 0 {
			complete = false
		}
		for _, block := range callee.Blocks {
			for _, instruction := range block.Instrs {
				if returned, ok := instruction.(*ssa.Return); ok && result < len(returned.Results) {
					next = append(next, valueFlow{value: returned.Results[result], user: returned})
				}
			}
		}
	}
	return next, complete
}

func (index *valueFlowIndex) arguments(parameter *ssa.Parameter) (next []valueFlow, complete bool) {
	fn := parameter.Parent()
	position := parameterIndex(parameter)
	sites := index.callers[fn]
	complete = true
	if index.addressTaken[fn] {
		// Without a caller in the repository, a library calls the value.
		sites = append(append([]ssa.CallInstruction(nil), sites...), index.valueCallers[fn]...)
		complete = len(index.valueCallers[fn]) > 0
	}
	for _, site := range sites {
		arguments, at := site.Common().Args, position
		if site.Common().IsInvoke() {
			at--
		}
		if at >= 0 && at < len(arguments) {
			next = append(next, valueFlow{value: arguments[at], user: site})
		}
	}
	return next, complete
}

func parameterIndex(parameter *ssa.Parameter) int {
	for i, candidate := range parameter.Parent().Params {
		if candidate == parameter {
			return i
		}
	}
	return -1
}

func (index *valueFlowIndex) fieldSources(field *types.Var) ([]valueFlow, bool) {
	stores := index.fieldStores[field]
	return stores, len(stores) > 0
}

// load returns the values stored at the address flow.value.
func (index *valueFlowIndex) load(flow valueFlow, seen map[ssa.Value]bool) (next []valueFlow, complete bool) {
	if seen[flow.value] {
		return nil, true
	}
	seen[flow.value] = true
	switch address := flow.value.(type) {
	case *ssa.Global:
		stores := index.stores[address]
		return stores, len(stores) > 0
	case *ssa.Alloc:
		next = append(next, index.stores[address]...)
		// A closure stores to the variable through its own free variable.
		for _, referrer := range *address.Referrers() {
			if closure, ok := referrer.(*ssa.MakeClosure); ok {
				for i, binding := range closure.Bindings {
					if binding == address {
						next = append(next, index.stores[closure.Fn.(*ssa.Function).FreeVars[i]]...)
					}
				}
			}
		}
		return next, true
	case *ssa.FieldAddr:
		return index.fieldSources(structField(address.X.Type(), address.Field))
	case *ssa.IndexAddr:
		return index.elements(valueFlow{value: address.X, user: address, global: flow.global})
	case *ssa.FreeVar:
		complete = len(index.bindings[address]) > 0
		for _, binding := range index.bindings[address] {
			stored, ok := index.load(binding, seen)
			next, complete = append(next, stored...), complete && ok
		}
		return next, complete
	case *ssa.Phi:
		complete = true
		for _, edge := range address.Edges {
			stored, ok := index.load(valueFlow{value: edge, user: address, global: flow.global}, seen)
			next, complete = append(next, stored...), complete && ok
		}
		return next, complete
	}
	return nil, false
}

// elements returns the values held by the map, slice or array flow.value is.
func (index *valueFlowIndex) elements(flow valueFlow) (next []valueFlow, complete bool) {
	complete = true
	seen := map[ssa.Value]bool{}
	queue := []valueFlow{flow}
	for len(queue) > 0 && len(seen) < maxTemplateFlowSteps {
		current := queue[0]
		queue = queue[1:]
		if seen[current.value] {
			continue
		}
		seen[current.value] = true
		next = append(next, index.mapUpdates[current.value]...)
		if identity := mapIdentity(current.value); identity != any(current.value) {
			next = append(next, index.mapUpdates[identity]...)
		}
		switch value := current.value.(type) {
		case *ssa.MakeMap, *ssa.MakeSlice, *ssa.Const:
			continue
		case *ssa.Slice:
			queue = append(queue, valueFlow{value: value.X, user: value, global: current.global})
			continue
		case *ssa.Alloc:
			for _, referrer := range *value.Referrers() {
				if element, ok := referrer.(*ssa.IndexAddr); ok {
					next = append(next, index.stores[element]...)
				}
			}
			next = append(next, index.stores[value]...)
			continue
		case *ssa.Call:
			if builtin, ok := value.Call.Value.(*ssa.Builtin); ok && builtin.Name() == "append" {
				for _, argument := range value.Call.Args {
					queue = append(queue, valueFlow{value: argument, user: value, global: current.global})
				}
				continue
			}
		}
		sources, ok := index.sources(current)
		queue, complete = append(queue, sources...), complete && ok
	}
	return next, complete
}

// flowedText is one constant text and the place that supplies it.
type flowedText struct {
	text string
	flow valueFlow
}

type flowedTexts struct {
	texts    []flowedText
	complete bool
	params   map[templateParam]bool
}

// templateTracer evaluates the string and data values of one template site.
type templateTracer struct {
	index *valueFlowIndex
	texts map[ssa.Value]*flowedTexts
	data  map[ssa.Value]*flowedData
	steps int
}

func newTemplateTracer(index *valueFlowIndex) *templateTracer {
	return &templateTracer{index: index, texts: map[ssa.Value]*flowedTexts{}, data: map[ssa.Value]*flowedData{}}
}

func (tracer *templateTracer) textsOf(flow valueFlow) *flowedTexts {
	if known := tracer.texts[flow.value]; known != nil {
		return known
	}
	result := &flowedTexts{complete: true, params: map[templateParam]bool{}}
	tracer.texts[flow.value] = result
	if tracer.steps++; tracer.steps > maxTemplateFlowSteps {
		result.complete = false
		return result
	}
	merge := func(source *flowedTexts, complete bool) {
		result.texts = append(result.texts, source.texts...)
		result.complete = result.complete && source.complete && complete
		for param := range source.params {
			result.params[param] = true
		}
	}
	switch value := flow.value.(type) {
	case *ssa.Const:
		if value.Value != nil && value.Value.Kind() == constant.String {
			result.texts = []flowedText{{text: constant.StringVal(value.Value), flow: flow}}
		}
		// The memo is by value, but each use of a constant is its own holder.
		delete(tracer.texts, flow.value)
		return result
	case *ssa.BinOp:
		left := tracer.textsOf(valueFlow{value: value.X, user: value, global: flow.global})
		right := tracer.textsOf(valueFlow{value: value.Y, user: value, global: flow.global})
		merge(&flowedTexts{texts: joinTexts(left.texts, right.texts), complete: left.complete, params: left.params}, true)
		merge(&flowedTexts{complete: right.complete, params: right.params}, true)
		return result
	case *ssa.Call:
		// Library functions shape text they are given: follow the first
		// string, which is the text or format in every common one.
		if callee := value.Call.StaticCallee(); callee != nil && len(callee.Blocks) == 0 {
			for _, argument := range value.Call.Args {
				if basic, ok := argument.Type().Underlying().(*types.Basic); ok && basic.Kind() == types.String {
					trims := callee.Pkg != nil && callee.Pkg.Pkg.Path() == "strings" && strings.HasPrefix(callee.Name(), "Trim")
					merge(tracer.textsOf(valueFlow{value: argument, user: value, global: flow.global}), trims)
					return result
				}
			}
		}
	case *ssa.Parameter:
		if param, ok := templateParamOf(value); ok {
			result.params[param] = true
		}
	}
	sources, complete := tracer.index.sources(flow)
	result.complete = complete
	for _, source := range sources {
		merge(tracer.textsOf(source), true)
	}
	return result
}

// joinTexts returns the concatenations of left and right. Past the limit it
// returns the pieces, whose names are still found without parsing.
func joinTexts(left, right []flowedText) []flowedText {
	if len(left) == 0 {
		return right
	}
	if len(right) == 0 {
		return left
	}
	if len(left)*len(right) > maxTemplateTextCombinations {
		return append(append([]flowedText(nil), left...), right...)
	}
	joined := make([]flowedText, 0, len(left)*len(right))
	for _, l := range left {
		for _, r := range right {
			holder := l.flow
			if !strings.Contains(l.text, "{{") && strings.Contains(r.text, "{{") {
				holder = r.flow
			}
			joined = append(joined, flowedText{text: l.text + r.text, flow: holder})
		}
	}
	return joined
}

func templateParamOf(parameter *ssa.Parameter) (templateParam, bool) {
	fn := parameter.Parent()
	id := ssaFuncToSymbolID(fn)
	position := parameterIndex(parameter)
	if fn.Signature.Recv() != nil {
		position--
	}
	if id == "" || fn.Parent() != nil || position < 0 {
		return templateParam{}, false
	}
	return templateParam{function: id, index: position}, true
}

type flowedData struct {
	types    []types.Type
	complete bool
	params   map[templateParam]bool
}

// dataOf returns the concrete types of the values flow.value may hold.
func (tracer *templateTracer) dataOf(flow valueFlow) *flowedData {
	if known := tracer.data[flow.value]; known != nil {
		return known
	}
	result := &flowedData{complete: true, params: map[templateParam]bool{}}
	tracer.data[flow.value] = result
	if tracer.steps++; tracer.steps > maxTemplateFlowSteps {
		result.complete = false
		return result
	}
	follow := func(sources []valueFlow, complete bool) {
		result.complete = result.complete && complete
		for _, source := range sources {
			found := tracer.dataOf(source)
			result.types = append(result.types, found.types...)
			result.complete = result.complete && found.complete
			for param := range found.params {
				result.params[param] = true
			}
		}
	}
	valueType := flow.value.Type()
	if !isInterfaceType(valueType) {
		result.types = append(result.types, valueType)
		if holdsInterfaces(valueType) {
			follow(tracer.index.elements(flow))
		}
		return result
	}
	if constantValue, ok := flow.value.(*ssa.Const); ok && constantValue.Value == nil {
		return result
	}
	if parameter, ok := flow.value.(*ssa.Parameter); ok {
		if param, ok := templateParamOf(parameter); ok {
			result.params[param] = true
		}
	}
	sources, complete := tracer.index.sources(flow)
	if !complete && valueType.Underlying().(*types.Interface).NumMethods() > 0 {
		// Any repository type implementing the interface.
		result.types, complete = append(result.types, valueType), true
	}
	follow(sources, complete)
	return result
}

// holdsInterfaces reports whether t is a map, slice or array of interface
// values, whose elements have types of their own.
func holdsInterfaces(t types.Type) bool {
	switch container := t.Underlying().(type) {
	case *types.Map:
		return isInterfaceType(container.Elem())
	case *types.Slice:
		return isInterfaceType(container.Elem())
	case *types.Array:
		return isInterfaceType(container.Elem())
	}
	return false
}
