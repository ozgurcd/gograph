package precise

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/types"
	"slices"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
	"golang.org/x/tools/go/packages"
)

// packageFacts collects variable uses, environment reads and function values
// from the type information of one package at a time. No source is
// reparsed and no user getter is executed. Getter facts are conditional: an
// injected function may replace the default os.Getenv implementation.
type packageFacts struct {
	files      *sourceFiles
	symbols    map[string]bool
	uses       []graph.VariableUse // not in the graph yet
	envs       map[graph.EnvRead]bool
	namedReads map[string]bool
	helpers    map[types.Object]int // of the package added last
	helpersOf  *types.Package
	wanted     map[valueRef]bool // the function values among the graph's calls
	valueRefs  map[valueRef]*valueRefVerdict
}

// functionValues lists the function values among the calls of g.
func functionValues(g *graph.Graph) map[valueRef]bool {
	values := map[valueRef]bool{}
	for _, call := range g.Calls {
		if call.FunctionValue {
			values[valueRef{call.File, call.Line, call.Column, call.CalleeRaw}] = true
		}
	}
	return values
}

func newPackageFacts(g *graph.Graph, files *sourceFiles, symbols map[string]bool, values map[valueRef]bool) *packageFacts {
	facts := &packageFacts{files: files, symbols: symbols, wanted: values, valueRefs: map[valueRef]*valueRefVerdict{}}
	facts.restart(g)
	return facts
}

// restart continues with the facts already stored in g.
func (facts *packageFacts) restart(g *graph.Graph) {
	facts.uses = nil
	facts.envs = make(map[graph.EnvRead]bool)
	facts.namedReads = make(map[string]bool)
	for _, e := range g.EnvReads {
		facts.envs[e] = true
		facts.namedReads[fmt.Sprintf("%s:%d:%s", e.File, e.Line, e.Key)] = true
	}
}

func (facts *packageFacts) add(pkg *packages.Package) {
	files, symbols, envs, namedReads := facts.files, facts.symbols, facts.envs, facts.namedReads
	if pkg.Fset == nil || pkg.TypesInfo == nil {
		return
	}
	info := pkg.TypesInfo
	for _, file := range pkg.Syntax {
		if rel, selected := files.graphPath(pkg, file); selected {
			collectValueRefs(pkg.Fset, info, file, rel, symbols, facts.wanted, facts.valueRefs)
		}
	}
	// A summary maps a helper's key parameter to an invocation of a
	// function parameter with an observed os.Getenv fallback assignment.
	if facts.helpersOf != pkg.Types {
		facts.helpersOf, facts.helpers = pkg.Types, make(map[types.Object]int)
	}
	helpers := facts.helpers // also of the parts of pkg added before
	for _, file := range pkg.Syntax {
		rel, selected := files.graphPath(pkg, file)
		if !selected {
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			parameters := make(map[types.Object]int)
			index := 0
			if fn.Type.Params != nil {
				for _, field := range fn.Type.Params.List {
					for _, name := range field.Names {
						parameters[info.Defs[name]] = index
						index++
					}
				}
			}
			getters := make(map[types.Object]bool)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				assign, ok := n.(*ast.AssignStmt)
				if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
					return true
				}
				lhs, ok := assign.Lhs[0].(*ast.Ident)
				if !ok {
					return true
				}
				obj := info.ObjectOf(lhs)
				if _, ok := parameters[obj]; !ok {
					return true
				}
				if sel, ok := assign.Rhs[0].(*ast.SelectorExpr); ok {
					f, ok := info.ObjectOf(sel.Sel).(*types.Func)
					if ok && f.Pkg() != nil && f.Pkg().Path() == "os" && f.Name() == "Getenv" {
						getters[obj] = true
					}
				}
				return true
			})
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if !ok || !getters[info.ObjectOf(id)] {
					return true
				}
				if value := info.Types[call.Args[0]].Value; value != nil && value.Kind() == constant.String {
					envs[graph.EnvRead{Precise: true, Key: constant.StringVal(value), Accessor: "parameter (may use os.Getenv)", Function: fn.Name.Name, File: rel, Line: pkg.Fset.Position(call.Pos()).Line}] = true
				} else if key, ok := call.Args[0].(*ast.Ident); ok {
					if parameter, ok := parameters[info.ObjectOf(key)]; ok {
						helpers[info.Defs[fn.Name]] = parameter
					}
				}
				return true
			})
		}
	}
	targets := map[types.Object]string{} // symbol IDs, or "" without a symbol
	for _, file := range pkg.Syntax {
		rel, selected := files.graphPath(pkg, file)
		if !selected {
			continue
		}
		// The package itself has given the uses in its production files.
		repeated := pkg.ForTest != "" && !strings.HasSuffix(rel, "_test.go")
		for _, decl := range file.Decls {
			function := "package initializer"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				function = fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					v := info.Uses[id]
					_, variable := v.(*types.Var)
					_, constant := v.(*types.Const)
					if !repeated && (variable || constant) && v.Pkg() != nil && v.Parent() == v.Pkg().Scope() {
						target, known := targets[v]
						if !known {
							if target = v.Pkg().Path() + "::" + v.Name(); !symbols[target] {
								target = ""
							}
							targets[v] = target
						}
						if target != "" {
							pos := pkg.Fset.Position(id.Pos())
							facts.uses = append(facts.uses, graph.VariableUse{SymbolID: target, PackageName: v.Pkg().Name(), Name: v.Name(), Function: function, File: rel, Line: pos.Line, Column: pos.Column})
						}
					}
				}
				if call, ok := n.(*ast.CallExpr); ok {
					// A named accessor whose key is a constant expression
					// (a constant of this or another package) reads a
					// variable the parser could not name.
					if accessor := namedEnvAccessor(info, call); accessor != "" && len(call.Args) > 0 {
						if value := info.Types[call.Args[0]].Value; value != nil && value.Kind() == constant.String {
							key := constant.StringVal(value)
							line := pkg.Fset.Position(call.Lparen).Line
							if !namedReads[fmt.Sprintf("%s:%d:%s", rel, line, key)] {
								namedReads[fmt.Sprintf("%s:%d:%s", rel, line, key)] = true
								envs[graph.EnvRead{Precise: true, Key: key, Accessor: accessor, Function: function, File: rel, Line: line}] = true
							}
						}
					}
					if id, ok := call.Fun.(*ast.Ident); ok {
						if key, ok := helpers[info.ObjectOf(id)]; ok && key < len(call.Args) {
							if value := info.Types[call.Args[key]].Value; value != nil && value.Kind() == constant.String {
								envs[graph.EnvRead{Precise: true, Key: constant.StringVal(value), Accessor: "parameter via " + id.Name + " (may use os.Getenv)", Function: function, File: rel, Line: pkg.Fset.Position(call.Pos()).Line}] = true
							}
						}
					}
				}
				return true
			})
		}
	}
}

// apply stores the facts in g. Every package whose types may implement an
// interface must have been type-checked.
func (facts *packageFacts) apply(g *graph.Graph, implementers *interfaceImplementers) {
	applyValueRefs(g, facts.valueRefs, implementers)
	envs := facts.envs
	g.VariableUses = append(g.VariableUses, facts.uses...)
	facts.uses = nil
	sort.Slice(g.VariableUses, func(i, j int) bool {
		a, b := g.VariableUses[i], g.VariableUses[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		return a.SymbolID < b.SymbolID
	})
	g.VariableUses = slices.Clip(slices.Compact(g.VariableUses))
	for _, existing := range g.EnvReads {
		delete(envs, existing)
	}
	for e := range envs {
		g.EnvReads = append(g.EnvReads, e)
	}
	sort.Slice(g.EnvReads, func(i, j int) bool {
		a, b := g.EnvReads[i], g.EnvReads[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.Accessor < b.Accessor
	})
}

// namedEnvAccessor returns "os.Getenv", "os.LookupEnv" or "syscall.Getenv"
// when call invokes that function, or "".
func namedEnvAccessor(info *types.Info, call *ast.CallExpr) string {
	var id *ast.Ident
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		id = fun.Sel
	case *ast.Ident:
		id = fun
	default:
		return ""
	}
	f, ok := info.Uses[id].(*types.Func)
	if !ok || f.Pkg() == nil {
		return ""
	}
	name := f.Pkg().Path() + "." + f.Name()
	switch name {
	case "os.Getenv", "os.LookupEnv", "syscall.Getenv":
		return name
	}
	return ""
}
