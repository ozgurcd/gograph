package precise

import (
	"go/types"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/ozgurcd/gograph/internal/graph"
)

// callGraph is a class hierarchy analysis (CHA) of the repository: a call of
// an interface method may reach every method of a type that implements the
// interface, and a call of a function value every function of its signature.
// It answers like golang.org/x/tools/go/callgraph/cha, but finds the callees
// of a call when asked instead of storing an edge for each of them.
type callGraph struct {
	functions map[*ssa.Function]bool

	methods     map[string][]*ssa.Function // by types.Func.Id, which tells unexported methods of two packages apart
	implemented map[interfaceMethod][]*ssa.Function
	signatures  *typeutil.Map // []*ssa.Function by signature; built on first use
}

type interfaceMethod struct {
	iface *types.Interface
	id    string
}

func newCallGraph(prog *ssa.Program) *callGraph {
	calls := &callGraph{
		functions: ssautil.AllFunctions(prog), methods: map[string][]*ssa.Function{},
		implemented: map[interfaceMethod][]*ssa.Function{},
	}
	for fn := range calls.functions {
		if method, ok := fn.Object().(*types.Func); ok && fn.Signature.Recv() != nil {
			calls.methods[method.Id()] = append(calls.methods[method.Id()], fn)
		}
	}
	return calls
}

// callees are the functions a call may reach.
func (calls *callGraph) callees(site ssa.CallInstruction) []*ssa.Function {
	common := site.Common()
	if common.IsInvoke() {
		iface, ok := common.Value.Type().Underlying().(*types.Interface)
		if !ok {
			return nil
		}
		key := interfaceMethod{iface, common.Method.Id()}
		found, known := calls.implemented[key]
		if !known {
			for _, fn := range calls.methods[key.id] {
				if types.Implements(fn.Signature.Recv().Type(), iface) {
					found = append(found, fn)
				}
			}
			calls.implemented[key] = found
		}
		return found
	}
	if callee := common.StaticCallee(); callee != nil {
		return []*ssa.Function{callee}
	}
	if _, builtin := common.Value.(*ssa.Builtin); builtin {
		return nil
	}
	if calls.signatures == nil {
		calls.signatures = &typeutil.Map{}
		for fn := range calls.functions {
			// Nothing can take the address of a package initializer.
			if fn.Signature.Recv() != nil || fn.Name() == "init" && fn.Synthetic == "package initializer" {
				continue
			}
			same, _ := calls.signatures.At(fn.Signature).([]*ssa.Function)
			calls.signatures.Set(fn.Signature, append(same, fn))
		}
	}
	found, _ := calls.signatures.At(common.Signature()).([]*ssa.Function)
	return found
}

// callSite is the source position of a call, as the parser records it.
type callSite struct {
	file         string // slash-separated
	line, column int
}

// callSites finds the parser's calls at a source position. It leaves out
// function values, which may share the position of the call that receives
// them, and the calls in test files, which production code never contains.
type callSites struct {
	last     map[callSite]int32 // index of the last call at a site
	previous []int32            // by call: the previous call at the same site, or -1
}

func newCallSites(calls []graph.CallEdge) *callSites {
	sites := &callSites{last: map[callSite]int32{}, previous: make([]int32, 0, len(calls))}
	for index := range calls {
		sites.add(calls, index)
	}
	return sites
}

func (sites *callSites) add(calls []graph.CallEdge, index int) {
	call := &calls[index]
	for len(sites.previous) <= index {
		sites.previous = append(sites.previous, -1)
	}
	if call.FunctionValue || call.File == "" || strings.HasSuffix(call.File, "_test.go") {
		return
	}
	site := callSite{filepath.ToSlash(call.File), call.Line, call.Column}
	if previous, ok := sites.last[site]; ok {
		sites.previous[index] = previous
	}
	sites.last[site] = int32(index)
}

// at lists the calls at site, in their order in the graph.
func (sites *callSites) at(site callSite) []int {
	index, ok := sites.last[site]
	if !ok {
		return nil
	}
	var found []int
	for ; index >= 0; index = sites.previous[index] {
		found = append(found, int(index))
	}
	for left, right := 0, len(found)-1; left < right; left, right = left+1, right-1 {
		found[left], found[right] = found[right], found[left]
	}
	return found
}
