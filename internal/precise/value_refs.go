package precise

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"sort"

	"golang.org/x/tools/go/packages"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/parser"
)

// valueRefVerdict is what type information says about one parser-recorded
// function-value reference (a name passed as a call argument or assigned):
// the repository functions it denotes, or that it denotes no function.
type valueRefVerdict struct {
	targets map[string]bool // repository function symbol IDs
	// interfaces are the method values taken from interfaces. The methods
	// they may denote are only known once all packages are type-checked.
	interfaces  []interfaceValue
	function    bool // some occurrence denotes a function or method value
	ofInterface bool // some occurrence denotes a method of an interface
	other       bool // some occurrence denotes no function (a field, variable, constant)
}

// valueRef identifies a reference as the parser records it: the position
// of the enclosing call's "(" or assignment, and the reference's spelling.
type valueRef struct {
	file         string
	line, column int
	name         string
}

// interfaceValue is a method taken from a value of an interface type.
type interfaceValue struct {
	receiver types.Type // as dynamicReceiver reports it
	iface    *types.Interface
	method   *types.Func
}

// collectValueRefs records, for every function-value candidate the parser
// extracts from the call arguments and assignment right-hand sides of file,
// what the expression denotes, if it is one of wanted. The walk mirrors the parser's extraction so
// the keys meet.
func collectValueRefs(fset *token.FileSet, info *types.Info, file *ast.File, rel string, symbols map[string]bool, wanted map[valueRef]bool, verdicts map[valueRef]*valueRefVerdict) {
	record := func(pos token.Position, expression ast.Expr, name string) {
		key := valueRef{rel, pos.Line, pos.Column, name}
		if !wanted[key] {
			return
		}
		verdict := verdicts[key]
		if verdict == nil {
			verdict = &valueRefVerdict{}
			verdicts[key] = verdict
		}
		var ident *ast.Ident
		switch value := expression.(type) {
		case *ast.Ident:
			ident = value
		case *ast.SelectorExpr:
			ident = value.Sel
		}
		object := info.Uses[ident]
		function, ok := object.(*types.Func)
		if !ok {
			if object == nil {
				// Untyped: keep the parser's candidate.
				verdict.function = true
			} else {
				// A field, variable (a func-typed one's value is unknown
				// here), constant or type: no function symbol is named.
				verdict.other = true
			}
			return
		}
		verdict.function = true
		if iface := interfaceOfMethodValue(info, expression, function); iface != nil {
			verdict.ofInterface = true
			receiver, _ := dynamicReceiver(info, expression)
			if value := (interfaceValue{receiver, iface, function}); !slices.Contains(verdict.interfaces, value) {
				verdict.interfaces = append(verdict.interfaces, value)
			}
			return
		}
		if id := typesFunctionSymbolID(function.Origin()); symbols[id] {
			if verdict.targets == nil {
				verdict.targets = map[string]bool{}
			}
			verdict.targets[id] = true
		}
	}
	var walk func(pos token.Position, expression ast.Expr)
	walk = func(pos token.Position, expression ast.Expr) {
		switch value := expression.(type) {
		case *ast.Ident:
			switch value.Name {
			case "nil", "true", "false", "iota", "", "_":
				return
			}
			record(pos, value, value.Name)
		case *ast.SelectorExpr:
			if name := selectorSpelling(value); name != "" {
				record(pos, value, name)
			}
		case *ast.CallExpr:
			for _, argument := range value.Args {
				walk(pos, argument)
			}
		case *ast.CompositeLit:
			for _, element := range value.Elts {
				walk(pos, element)
			}
		case *ast.KeyValueExpr:
			walk(pos, value.Value)
		case *ast.UnaryExpr:
			walk(pos, value.X)
		case *ast.ParenExpr:
			walk(pos, value.X)
		case *ast.IndexExpr:
			walk(pos, value.X)
		case *ast.IndexListExpr:
			walk(pos, value.X)
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch value := node.(type) {
		case *ast.CallExpr:
			pos := fset.Position(value.Lparen)
			for _, argument := range value.Args {
				walk(pos, argument)
			}
		case *ast.AssignStmt:
			pos := fset.Position(value.Pos())
			for _, rhs := range value.Rhs {
				walk(pos, rhs)
			}
		}
		for _, value := range parser.FunctionValueExprs(node) {
			walk(fset.Position(value.Pos()), value)
		}
		return true
	})
}

// selectorSpelling is the parser's spelling of a selector chain ("a.b.C"),
// or "" when the chain does not start with an identifier.
func selectorSpelling(expression ast.Expr) string {
	switch value := expression.(type) {
	case *ast.Ident:
		return value.Name
	case *ast.SelectorExpr:
		prefix := selectorSpelling(value.X)
		if prefix == "" {
			return value.Sel.Name
		}
		return prefix + "." + value.Sel.Name
	}
	return ""
}

// interfaceOfMethodValue is the interface expression selects function from, or
// nil when function is not an interface method.
func interfaceOfMethodValue(info *types.Info, expression ast.Expr, function *types.Func) *types.Interface {
	signature, _ := function.Type().(*types.Signature)
	if signature == nil || signature.Recv() == nil || !types.IsInterface(signature.Recv().Type()) {
		return nil
	}
	receiver := signature.Recv().Type()
	if selector, ok := expression.(*ast.SelectorExpr); ok {
		// The selected value's interface may be narrower than the embedded
		// one that declares the method.
		if selection := info.Selections[selector]; selection != nil && types.IsInterface(selection.Recv()) {
			receiver = selection.Recv()
		}
	}
	iface, _ := receiver.Underlying().(*types.Interface)
	return iface
}

// interfaceImplementers finds the repository methods an interface method
// value may denote. The package-level types of the loaded packages are listed
// on first use, and each interface method is resolved once.
type interfaceImplementers struct {
	loaded   []*packages.Package
	symbols  map[string]bool
	concrete []types.Type
	listed   bool
	generics *genericCalls // nil until the test packages are loaded
	resolved map[*types.Interface]map[string][]string
}

// list collects the package-level types, except interfaces and generic types.
func (i *interfaceImplementers) list() {
	if i.listed {
		return
	}
	i.listed = true
	for _, pkg := range i.loaded {
		if pkg.Types == nil {
			continue
		}
		scope := pkg.Types.Scope()
		for _, name := range scope.Names() {
			typeName, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || typeName.IsAlias() || types.IsInterface(typeName.Type()) {
				continue
			}
			if named, ok := typeName.Type().(*types.Named); ok && named.TypeParams().Len() == 0 {
				i.concrete = append(i.concrete, types.NewPointer(named))
			}
		}
	}
}

// selected lists the methods that a method taken from an interface value may
// denote.
func (i *interfaceImplementers) selected(value interfaceValue) []string {
	receiver, iface, method := value.receiver, value.iface, value.method
	if i.generics == nil || receiver == nil {
		return i.methods(iface, method)
	}
	ids := i.generics.targets(receiver, method).ids
	if len(freeParameters(receiver)) == 0 {
		ids = append(append([]string(nil), ids...), i.methods(iface, method)...)
	}
	return ids
}

func (i *interfaceImplementers) methods(iface *types.Interface, method *types.Func) []string {
	if ids, ok := i.resolved[iface][method.Name()]; ok {
		return ids
	}
	i.list()
	found := map[string]bool{}
	for _, concrete := range i.concrete {
		// The pointer's method set also holds the methods of the value.
		if !types.Implements(concrete, iface) {
			continue
		}
		object, _, _ := types.LookupFieldOrMethod(concrete, false, method.Pkg(), method.Name())
		if function, ok := object.(*types.Func); ok {
			if id := typesFunctionSymbolID(function.Origin()); i.symbols[id] {
				found[id] = true
			}
		}
	}
	ids := make([]string, 0, len(found))
	for id := range found {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if i.resolved == nil {
		i.resolved = map[*types.Interface]map[string][]string{}
	}
	if i.resolved[iface] == nil {
		i.resolved[iface] = map[string][]string{}
	}
	i.resolved[iface][method.Name()] = ids
	return ids
}

// applyValueRefs resolves parser function-value edges with type information:
// an edge whose reference denotes a repository function gets that symbol as
// its target, a method value of an interface gets one possible target per
// repository type implementing it, and an edge whose reference never denotes
// a function (a struct field, a variable, a constant) is removed, so a
// same-named function or method elsewhere is not reported as called. Edges
// type information did not see are kept.
//
// The verdicts a later pass with more packages may still need are kept.
func applyValueRefs(g *graph.Graph, verdicts map[valueRef]*valueRefVerdict, implementers *interfaceImplementers) {
	if len(verdicts) == 0 {
		return
	}
	kept := g.Calls[:0]
	var further []graph.CallEdge
	open := map[valueRef]bool{}
	defer func() {
		maps.DeleteFunc(verdicts, func(key valueRef, _ *valueRefVerdict) bool { return !open[key] })
	}()
	for _, call := range g.Calls {
		var verdict *valueRefVerdict
		if call.FunctionValue {
			key := valueRef{call.File, call.Line, call.Column, call.CalleeRaw}
			verdict = verdicts[key]
			if verdict != nil && (verdict.ofInterface || verdict.other || len(verdict.targets) != 1) {
				open[key] = true
			}
			if verdict != nil && verdict.ofInterface && call.Resolution == graph.CallResolutionCHA {
				// An earlier pass, without the test packages, saw fewer types.
				if call.Precise {
					continue
				}
				call.CalleeSymbolID, call.Resolution = "", ""
			}
		}
		if !call.FunctionValue || call.CalleeSymbolID != "" {
			kept = append(kept, call)
			continue
		}
		switch {
		case verdict == nil:
		case !verdict.function && verdict.other:
			continue
		case verdict.ofInterface && !verdict.other:
			possible := maps.Clone(verdict.targets)
			if possible == nil {
				possible = map[string]bool{}
			}
			for _, value := range verdict.interfaces {
				for _, id := range implementers.selected(value) {
					possible[id] = true
				}
			}
			ids := sortedKeys(possible)
			if len(ids) == 0 {
				// No repository type implements the interface, so the value
				// names no declaration here, whatever shares its name.
				call.Resolution = graph.CallResolutionFuncValue
				break
			}
			call.Resolution = graph.CallResolutionCHA
			for _, id := range ids[1:] {
				// Only the first target keeps the parser's edge; an
				// incremental build recomputes the others.
				extra := call
				extra.CalleeSymbolID = id
				extra.Precise = true
				further = append(further, extra)
			}
			call.CalleeSymbolID = ids[0]
		case len(verdict.targets) == 1 && !verdict.other:
			for id := range verdict.targets {
				call.CalleeSymbolID = id
				call.Resolution = graph.CallResolutionStatic
			}
		}
		kept = append(kept, call)
	}
	clear(g.Calls[len(kept):])
	g.Calls = append(kept, further...)
}
