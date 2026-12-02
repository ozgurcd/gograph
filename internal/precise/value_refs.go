package precise

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"

	"github.com/ozgurcd/gograph/internal/graph"
)

// valueRefVerdict is what type information says about one parser-recorded
// function-value reference (a name passed as a call argument or assigned):
// the repository functions it denotes, or that it denotes no function.
type valueRefVerdict struct {
	targets  map[string]bool // repository function symbol IDs
	function bool            // some occurrence denotes a function or method value
	other    bool            // some occurrence denotes no function (a field, variable, constant)
}

// valueRefKey identifies a reference as the parser records it: the position
// of the enclosing call's "(" or assignment, and the reference's spelling.
func valueRefKey(file string, line, column int, name string) string {
	return fmt.Sprintf("%s:%d:%d:%s", file, line, column, name)
}

// collectValueRefs records, for every function-value candidate the parser
// extracts from the call arguments and assignment right-hand sides of file,
// what the expression denotes. The walk mirrors the parser's extraction so
// the keys meet.
func collectValueRefs(fset *token.FileSet, info *types.Info, file *ast.File, rel string, symbols map[string]bool, verdicts map[string]*valueRefVerdict) {
	record := func(pos token.Position, expression ast.Expr, name string) {
		key := valueRefKey(rel, pos.Line, pos.Column, name)
		verdict := verdicts[key]
		if verdict == nil {
			verdict = &valueRefVerdict{targets: map[string]bool{}}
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
		if id := typesFunctionSymbolID(function.Origin()); symbols[id] {
			verdict.targets[id] = true
		}
	}
	var walk func(pos token.Position, expression ast.Expr)
	walkValues := func(values []ast.Expr, walk func(token.Position, ast.Expr)) {
		// Keyed at each value's position, as the parser emits them; a call
		// value's arguments are keyed at the call instead.
		for _, value := range values {
			if _, isCall := value.(*ast.CallExpr); isCall {
				continue
			}
			walk(fset.Position(value.Pos()), value)
		}
	}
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
		case *ast.ReturnStmt:
			walkValues(value.Results, walk)
		case *ast.ValueSpec:
			walkValues(value.Values, walk)
		case *ast.SendStmt:
			walkValues([]ast.Expr{value.Value}, walk)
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

// applyValueRefs resolves parser function-value edges with type information:
// an edge whose reference denotes a repository function gets that symbol as
// its target, and an edge whose reference never denotes a function (a struct
// field, a variable, a constant) is removed, so a same-named function or
// method elsewhere is not reported as called. Edges type information did not
// see are kept.
func applyValueRefs(g *graph.Graph, verdicts map[string]*valueRefVerdict) {
	if len(verdicts) == 0 {
		return
	}
	kept := g.Calls[:0]
	for _, call := range g.Calls {
		if call.Precise || call.Synthetic || call.CalleeSymbolID != "" {
			kept = append(kept, call)
			continue
		}
		verdict := verdicts[valueRefKey(call.File, call.Line, call.Column, call.CalleeRaw)]
		switch {
		case verdict == nil:
		case !verdict.function && verdict.other:
			continue
		case len(verdict.targets) == 1 && !verdict.other:
			for id := range verdict.targets {
				call.CalleeSymbolID = id
				call.Resolution = graph.CallResolutionStatic
			}
		}
		kept = append(kept, call)
	}
	g.Calls = kept
}
