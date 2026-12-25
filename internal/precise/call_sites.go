package precise

import (
	"fmt"
	"go/token"
	"go/types"
	"path/filepath"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"

	"github.com/ozgurcd/gograph/internal/graph"
)

// markCallSitesOutsideCHA settles parser call edges the CHA pass leaves
// unresolved, by walking every repository function's SSA directly:
//
//   - A call through a function value (a func-typed field, variable or
//     parameter: not an interface invoke, no static callee) is labelled
//     CallResolutionFuncValue, so name matching never takes d.start() for a
//     call of an unrelated method or function named start.
//   - A static call inside a function CHA never reached (CHA starts from
//     package members, so an uncalled method of an unexported type has no
//     node) gets its callee, when that callee is a graph symbol.
//   - An interface call that types rule out for some same-named repository
//     methods keeps the others as possible targets, or names no declaration.
//
// Only edges without a callee or resolution are changed.
func markCallSitesOutsideCHA(prog *ssa.Program, cg *callgraph.Graph, g *graph.Graph, analysisRoot string, interfaces *interfaceCallTargets) {
	var extras []graph.CallEdge
	defer func() { g.Calls = append(g.Calls, extras...) }()
	sites := make(map[string][]int, len(g.Calls))
	for i, call := range g.Calls {
		if call.File == "" || call.Line == 0 || call.FunctionValue {
			continue
		}
		sites[callSiteKey(call.File, call.Line, call.Column)] = append(sites[callSiteKey(call.File, call.Line, call.Column)], i)
	}
	symbols := make(map[string]bool, len(g.Symbols))
	for _, symbol := range g.Symbols {
		symbols[symbol.ID] = true
	}
	for _, fn := range repositoryFunctions(prog, analysisRoot) {
		if fn.Blocks == nil {
			continue
		}
		owner := ssaFunctionOwnerPosition(prog.Fset, fn)
		if owner.Filename == "" || !pathWithinRoot(owner.Filename, analysisRoot) {
			continue
		}
		reached := cg != nil && cg.Nodes[fn] != nil
		for _, block := range fn.Blocks {
			for _, instr := range block.Instrs {
				site, ok := instr.(ssa.CallInstruction)
				if !ok {
					continue
				}
				common := site.Common()
				if _, builtin := common.Value.(*ssa.Builtin); builtin {
					continue
				}
				pos := prog.Fset.Position(callSitePos(site))
				if pos.Filename == "" || !pathWithinRoot(pos.Filename, analysisRoot) {
					continue
				}
				rel, err := filepath.Rel(analysisRoot, pos.Filename)
				if err != nil {
					continue
				}
				indices := sites[callSiteKey(filepath.ToSlash(rel), pos.Line, pos.Column)]
				if len(indices) == 0 {
					continue
				}
				if !common.IsInvoke() && common.StaticCallee() == nil {
					for _, index := range indices {
						if g.Calls[index].CalleeSymbolID == "" && g.Calls[index].Resolution == "" {
							g.Calls[index].Resolution = graph.CallResolutionFuncValue
						}
					}
					continue
				}
				if common.IsInvoke() {
					for _, index := range indices {
						extras = append(extras, resolveInterfaceCall(prog, &g.Calls[index], common, symbols, interfaces)...)
					}
					continue
				}
				if reached {
					continue
				}
				callee := common.StaticCallee()
				if origin := callee.Origin(); origin != nil {
					callee = origin
				}
				id := ssaFuncToSymbolID(callee)
				if !symbols[id] {
					continue
				}
				for _, index := range indices {
					call := &g.Calls[index]
					if call.CalleeSymbolID == "" && call.Resolution == "" && cleanName(call.CalleeRaw) == cleanName(callee.Name()) {
						call.CalleeSymbolID = id
						call.Resolution = graph.CallResolutionStatic
					}
				}
			}
		}
	}
}

// callSitePos is the position the parser records a call at, its "(". The SSA
// instruction of a deferred or go call has the position of the keyword.
func callSitePos(site ssa.CallInstruction) token.Pos {
	if pos := site.Common().Pos(); pos.IsValid() {
		return pos
	}
	return site.Pos()
}

// resolveInterfaceCall settles an interface call CHA found no repository
// target for, and returns the edges of further possible targets.
func resolveInterfaceCall(prog *ssa.Program, call *graph.CallEdge, common *ssa.CallCommon, symbols map[string]bool, interfaces *interfaceCallTargets) []graph.CallEdge {
	if call.CalleeSymbolID != "" || call.Resolution != "" || cleanName(call.CalleeRaw) != cleanName(common.Method.Name()) {
		return nil
	}
	if target, ok := devirtualizedInvokeTarget(prog, common); ok {
		if origin := target.Origin(); origin != nil {
			target = origin
		}
		if id := ssaFuncToSymbolID(target); symbols[id] {
			call.CalleeSymbolID, call.Resolution = id, graph.CallResolutionStatic
		} else {
			call.Resolution = graph.CallResolutionFuncValue
		}
		return nil
	}
	if _, generic := types.Unalias(common.Value.Type()).(*types.TypeParam); generic {
		return nil
	}
	iface, ok := common.Value.Type().Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	ids, ok := interfaces.narrow(iface, common.Method)
	if !ok {
		return nil
	}
	if len(ids) == 0 {
		call.Resolution = graph.CallResolutionFuncValue
		return nil
	}
	call.CalleeSymbolID, call.Resolution = ids[0], graph.CallResolutionCHA
	var extras []graph.CallEdge
	for _, id := range ids[1:] {
		extra := *call
		extra.CalleeSymbolID, extra.Precise = id, true
		extras = append(extras, extra)
	}
	return extras
}

func callSiteKey(file string, line, column int) string {
	return fmt.Sprintf("%s:%d:%d", filepath.ToSlash(file), line, column)
}

// repositoryFunctions lists the package-level functions, the declared
// methods of every non-generic named type (value and pointer method sets)
// and their closures, for every package of prog declared under root. Unlike
// CHA's starting set it includes methods nothing calls.
func repositoryFunctions(prog *ssa.Program, root string) []*ssa.Function {
	seen := make(map[*ssa.Function]bool)
	var out []*ssa.Function
	var visit func(*ssa.Function)
	visit = func(fn *ssa.Function) {
		if fn == nil || seen[fn] {
			return
		}
		seen[fn] = true
		out = append(out, fn)
		for _, anon := range fn.AnonFuncs {
			visit(anon)
		}
	}
	for _, pkg := range prog.AllPackages() {
		// Files generated for cgo lie outside root, so one member there says
		// nothing about the package.
		inRoot := false
		for _, member := range pkg.Members {
			if pathWithinRoot(prog.Fset.Position(member.Pos()).Filename, root) {
				inRoot = true
				break
			}
		}
		if !inRoot {
			continue
		}
		for _, member := range pkg.Members {
			switch m := member.(type) {
			case *ssa.Function:
				visit(m)
			case *ssa.Type:
				named, ok := m.Type().(*types.Named)
				if !ok || named.TypeParams().Len() > 0 || types.IsInterface(named) {
					continue
				}
				for _, t := range []types.Type{named, types.NewPointer(named)} {
					methods := prog.MethodSets.MethodSet(t)
					for i := 0; i < methods.Len(); i++ {
						fn := prog.MethodValue(methods.At(i))
						if fn != nil && fn.Synthetic == "" {
							visit(fn)
						}
					}
				}
			}
		}
	}
	return out
}
