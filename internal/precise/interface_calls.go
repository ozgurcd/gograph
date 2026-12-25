package precise

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/ozgurcd/gograph/internal/graph"
)

// interfaceCallTargets rules out repository methods for interface calls that
// no call graph pass resolved. Left alone, such a call would be matched with
// every method that shares its name.
type interfaceCallTargets struct {
	implementers *interfaceImplementers
	byName       map[string][]string // method symbol IDs by name
	typed        map[string]bool     // methods whose receiver type was listed
	repository   map[string]bool     // repository import paths
}

func newInterfaceCallTargets(loaded []*packages.Package, g *graph.Graph) *interfaceCallTargets {
	symbols := make(map[string]bool, len(g.Symbols))
	targets := &interfaceCallTargets{byName: map[string][]string{}, repository: map[string]bool{}}
	for _, symbol := range g.Symbols {
		symbols[symbol.ID] = true
		if path, _, ok := strings.Cut(symbol.ID, "::"); ok {
			targets.repository[path] = true
		}
		if symbol.Kind == graph.KindMethod {
			targets.byName[symbol.Name] = append(targets.byName[symbol.Name], symbol.ID)
		}
	}
	targets.implementers = &interfaceImplementers{loaded: loaded, symbols: symbols}
	return targets
}

// outsideInterface is the interface and method that a call in a test file
// uses, when narrow applies to it. A test package has its own copy of the
// package it tests, whose types differ from those other packages see, so only
// interfaces declared outside the repository are compared.
func (targets *interfaceCallTargets) outsideInterface(info *types.Info, expression ast.Expr) (*types.Interface, *types.Func) {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok {
		return nil, nil
	}
	method, ok := info.Uses[selector.Sel].(*types.Func)
	if !ok || len(targets.byName[method.Name()]) == 0 ||
		method.Pkg() != nil && targets.repository[strings.TrimSuffix(method.Pkg().Path(), "_test")] {
		return nil, nil
	}
	return interfaceOfMethodValue(info, selector, method), method
}

// testCall is narrow for a call in a test file.
func (targets *interfaceCallTargets) testCall(iface *types.Interface, method *types.Func) []typedTestTarget {
	ids, ok := targets.narrow(iface, method)
	if !ok {
		return nil
	}
	if len(ids) == 0 {
		return []typedTestTarget{{resolution: graph.CallResolutionFuncValue}}
	}
	resolved := make([]typedTestTarget, 0, len(ids))
	for _, id := range ids {
		resolved = append(resolved, typedTestTarget{id: id, resolution: graph.CallResolutionCHA})
	}
	return resolved
}

// narrow returns the repository methods named like method that a call of it
// through iface may reach. ok is false when types say nothing about any of
// them, so that the call can stay as it is. A method whose receiver type was
// not loaded or is generic is never ruled out.
func (targets *interfaceCallTargets) narrow(iface *types.Interface, method *types.Func) (ids []string, ok bool) {
	named := targets.byName[method.Name()]
	if len(named) == 0 {
		return nil, false
	}
	if targets.typed == nil {
		targets.typed = map[string]bool{}
		targets.implementers.list()
		for _, concrete := range targets.implementers.concrete {
			declared, _ := concrete.(*types.Pointer).Elem().(*types.Named)
			if declared == nil {
				continue
			}
			for index := 0; index < declared.NumMethods(); index++ {
				targets.typed[typesFunctionSymbolID(declared.Method(index))] = true
			}
		}
	}
	callable := map[string]bool{}
	for _, id := range targets.implementers.methods(iface, method) {
		callable[id] = true
	}
	for _, id := range named {
		if callable[id] || !targets.typed[id] {
			ids = append(ids, id)
		}
	}
	return ids, len(ids) < len(named) || len(callable) > 0
}
