package precise

import (
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"

	"github.com/ozgurcd/gograph/internal/graph"
)

// repositoryFlow is the code whose bodies are known: its functions, the values
// passed between them, and the declarations holding them.
type repositoryFlow struct {
	prog      *ssa.Program
	cg        *callgraph.Graph
	root      string
	functions []*ssa.Function
	symbols   map[string]bool               // graph symbol IDs
	variables map[string][]graph.SymbolNode // package-level variables by file
	values    *valueFlowIndex
}

func newRepositoryFlow(prog *ssa.Program, cg *callgraph.Graph, g *graph.Graph, root string) *repositoryFlow {
	flow := &repositoryFlow{
		prog: prog, cg: cg, root: root, functions: repositoryFunctions(prog, root),
		symbols: make(map[string]bool, len(g.Symbols)), variables: map[string][]graph.SymbolNode{},
	}
	for _, symbol := range g.Symbols {
		flow.symbols[symbol.ID] = true
		if symbol.Kind == graph.KindVar {
			flow.variables[symbol.File] = append(flow.variables[symbol.File], symbol)
		}
	}
	if cg == nil {
		return flow
	}
	known := make(map[*ssa.Function]bool, len(flow.functions))
	for _, fn := range flow.functions {
		known[fn] = true
	}
	var others []*ssa.Function
	for fn := range cg.Nodes {
		if fn != nil && !known[fn] && len(fn.Blocks) > 0 {
			others = append(others, fn)
		}
	}
	sort.Slice(others, func(i, j int) bool {
		if others[i].Pos() != others[j].Pos() {
			return others[i].Pos() < others[j].Pos()
		}
		return others[i].String() < others[j].String()
	})
	flow.functions = append(flow.functions, others...)
	return flow
}

// index is built on first use: many repositories need none.
func (flow *repositoryFlow) index() *valueFlowIndex {
	if flow.values == nil {
		flow.values = newValueFlowIndex(flow.functions, flow.cg)
	}
	return flow.values
}

// holder is the declaration containing pos in fn: the enclosing function, or
// the package-level variable an initializer belongs to. global is the variable
// to use for an initializer without a position.
func (flow *repositoryFlow) holder(fn *ssa.Function, pos token.Pos, global *ssa.Global) (id, file string, line int) {
	position := flow.prog.Fset.Position(pos)
	if position.Filename == "" {
		position = flow.prog.Fset.Position(fn.Pos())
	}
	for fn.Parent() != nil {
		fn = fn.Parent()
	}
	initializer := fn.Synthetic != "" && fn.Name() == "init"
	if initializer && position.Filename == "" && global != nil {
		position = flow.prog.Fset.Position(global.Pos())
	}
	rel, err := filepath.Rel(flow.root, position.Filename)
	if err != nil {
		return "", "", 0
	}
	file, line = filepath.ToSlash(rel), position.Line
	if !initializer {
		id = ssaFuncToSymbolID(fn)
		if before, _, ok := strings.Cut(id, "::init#"); ok {
			// SSA numbers the init functions of a package.
			id = before + "::init"
		}
		if !flow.symbols[id] {
			id = ""
		}
		return id, file, line
	}
	for _, variable := range flow.variables[filepath.Clean(rel)] {
		if variable.Line <= line && line <= max(variable.Line, variable.EndLine) {
			return variable.ID, file, line
		}
	}
	return "", file, line
}

// collectCallbackCalls records the calls of functions kept in package-level
// variables, usually registered by an init function. No test calls init, so
// the graph has no path from the test to what such a callback calls.
func collectCallbackCalls(flow *repositoryFlow) []graph.UnfollowedCall {
	var calls []graph.UnfollowedCall
	for _, fn := range flow.functions {
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				site, ok := instruction.(ssa.CallInstruction)
				if !ok || site.Common().IsInvoke() || site.Common().StaticCallee() != nil {
					continue
				}
				if _, builtin := site.Common().Value.(*ssa.Builtin); builtin {
					continue
				}
				global := storedIn(site.Common().Value)
				if global == nil || !pathWithinRoot(flow.prog.Fset.Position(global.Pos()).Filename, flow.root) {
					continue
				}
				caller, file, line := flow.holder(fn, callSitePos(site), nil)
				targets := flow.functionsIn(valueFlow{value: site.Common().Value, user: site})
				if caller == "" || len(targets) == 0 {
					continue
				}
				calls = append(calls, graph.UnfollowedCall{
					Kind: graph.UnfollowedCallback, CallerSymbolID: caller, File: file, Line: line,
					Detail: global.Pkg.Pkg.Name() + "." + global.Name(), Targets: targets,
				})
			}
		}
	}
	return calls
}

// storedIn returns the package-level variable value is read from: the variable
// itself or an element of it, also by ranging. A struct field is not followed.
func storedIn(value ssa.Value) *ssa.Global {
	for {
		switch current := value.(type) {
		case *ssa.Global:
			return current
		case *ssa.UnOp:
			if current.Op != token.MUL {
				return nil
			}
			value = current.X
		case *ssa.IndexAddr:
			value = current.X
		case *ssa.Index:
			value = current.X
		case *ssa.Slice:
			value = current.X
		case *ssa.Lookup:
			value = current.X
		case *ssa.ChangeType:
			value = current.X
		case *ssa.Extract:
			switch tuple := current.Tuple.(type) {
			case *ssa.Lookup:
				value = tuple.X
			case *ssa.Next:
				iterator, ok := tuple.Iter.(*ssa.Range)
				if !ok {
					return nil
				}
				value = iterator.X
			default:
				return nil
			}
		default:
			return nil
		}
	}
}

// functionsIn returns the declarations of the functions a value may be; a
// function literal belongs to the declaration it is written in.
func (flow *repositoryFlow) functionsIn(start valueFlow) []string {
	index := flow.index()
	found := map[string]bool{}
	seen := map[ssa.Value]bool{}
	queue := []valueFlow{start}
	for len(queue) > 0 && len(seen) < maxTemplateFlowSteps {
		current := queue[0]
		queue = queue[1:]
		if seen[current.value] {
			continue
		}
		seen[current.value] = true
		value := current.value
		if closure, ok := value.(*ssa.MakeClosure); ok {
			value = closure.Fn
		}
		fn, ok := value.(*ssa.Function)
		if !ok {
			next, _ := index.sources(current)
			queue = append(queue, next...)
			continue
		}
		if method, ok := fn.Object().(*types.Func); ok && fn.Synthetic != "" {
			// A method value or expression is a wrapper around the method.
			if id := typesFunctionSymbolID(method.Origin()); flow.symbols[id] {
				found[id] = true
			}
		} else if id, _, _ := flow.holder(fn, fn.Pos(), nil); id != "" {
			found[id] = true
		}
	}
	return sortedKeys(found)
}
