package precise

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/printer"
	"go/types"
	"path/filepath"

	"github.com/ozgurcd/gograph/internal/graph"
	"golang.org/x/tools/go/packages"
)

// routeDeclaration is a function that may return a route handler.
type routeDeclaration struct {
	pkg  *packages.Package
	decl *ast.FuncDecl
	// literal or target is the only thing the function returns, called tells
	// that it returns the result of calling target.
	literal *ast.FuncLit
	target  *types.Func
	called  bool
}

// routeFactory is a call written as an argument of a route registration.
type routeFactory struct {
	function *types.Func
	name     string
}

// routeFactories follows only a single, statically known returned
// function, never a parameter, mutable variable, or choice between handlers.
type routeFactories struct {
	relative     func(string) (string, error)
	dynamic      map[string]bool // registrations whose handler the parser could not name
	declarations map[*types.Func]routeDeclaration
	calls        map[string][]routeFactory
}

func newRouteFactories(g *graph.Graph) *routeFactories {
	factories := &routeFactories{
		relative: relativeSourcePaths(g.Root), dynamic: map[string]bool{},
		declarations: map[*types.Func]routeDeclaration{}, calls: map[string][]routeFactory{},
	}
	for _, routes := range [][]graph.HTTPRoute{g.Routes, g.RouteCandidates} {
		for _, route := range routes {
			if route.DynamicHandler {
				factories.dynamic[routeKey(route.File, route.Line, route.Column)] = true
			}
		}
	}
	return factories
}

func routeKey(file string, line, column int) string {
	return fmt.Sprintf("%s:%d:%d", filepath.Clean(file), line, column)
}

// add keeps the declarations of pkg, but not its type information.
func (factories *routeFactories) add(pkg *packages.Package) {
	if len(factories.dynamic) == 0 || pkg.TypesInfo == nil {
		return
	}
	for _, file := range pkg.Syntax {
		for _, d := range file.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok {
				if obj, ok := pkg.TypesInfo.Defs[fn.Name].(*types.Func); ok {
					factories.declarations[obj] = describeRouteDeclaration(pkg, fn)
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			pos := pkg.Fset.Position(call.Pos())
			rel, err := factories.relative(pos.Filename)
			if err != nil {
				return true
			}
			key := routeKey(rel, pos.Line, pos.Column)
			if !factories.dynamic[key] {
				return true
			}
			for _, arg := range call.Args[1:] {
				if factory, ok := arg.(*ast.CallExpr); ok {
					if obj := routeFunctionObject(pkg, factory.Fun); obj != nil {
						factories.calls[key] = append(factories.calls[key], routeFactory{obj, routeExpressionName(factory.Fun)})
					}
				}
			}
			return true
		})
	}
}

func (factories *routeFactories) apply(g *graph.Graph) {
	for index := range g.Routes {
		route := &g.Routes[index]
		if !route.DynamicHandler {
			continue
		}
		for _, factory := range factories.calls[routeKey(route.File, route.Line, route.Column)] {
			if route.Handler != factory.function.Name() && route.Handler != factory.name {
				continue
			}
			if handler := factories.returnedHandler(factory.function, g, make(map[*types.Func]bool)); handler != nil {
				route.ReturnedHandler = handler
				route.DynamicHandler = false
			}
		}
	}
}

func routeExpressionName(expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return routeExpressionName(x.X) + "." + x.Sel.Name
	case *ast.ParenExpr:
		return routeExpressionName(x.X)
	}
	return ""
}

func routeFunctionObject(pkg *packages.Package, expr ast.Expr) *types.Func {
	var obj types.Object
	switch e := expr.(type) {
	case *ast.Ident:
		obj = pkg.TypesInfo.Uses[e]
	case *ast.SelectorExpr:
		obj = pkg.TypesInfo.Uses[e.Sel]
	case *ast.ParenExpr:
		return routeFunctionObject(pkg, e.X)
	}
	fn, _ := obj.(*types.Func)
	return fn
}

func describeRouteDeclaration(pkg *packages.Package, decl *ast.FuncDecl) routeDeclaration {
	described := routeDeclaration{pkg: pkg, decl: decl}
	if decl.Body == nil {
		return described
	}
	var returns []*ast.ReturnStmt
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if r, ok := n.(*ast.ReturnStmt); ok {
			returns = append(returns, r)
		}
		return true
	})
	if len(returns) != 1 || len(returns[0].Results) != 1 {
		return described
	}
	switch expr := ast.Unparen(returns[0].Results[0]).(type) {
	case *ast.FuncLit:
		described.literal = expr
	case *ast.CallExpr:
		described.target, described.called = routeFunctionObject(pkg, expr.Fun), true
	default:
		described.target = routeFunctionObject(pkg, expr)
	}
	return described
}

func (factories *routeFactories) returnedHandler(fn *types.Func, g *graph.Graph, visited map[*types.Func]bool) *graph.RouteHandler {
	if visited[fn] || len(visited) >= 8 {
		return nil
	}
	visited[fn] = true
	d, ok := factories.declarations[fn]
	switch {
	case !ok:
	case d.literal != nil:
		return describeRouteHandler(d.pkg, d.literal, d.literal.Body, fn.Name()+"$returned", g)
	case d.target == nil:
	case d.called:
		return factories.returnedHandler(d.target, g, visited)
	default:
		if named, ok := factories.declarations[d.target]; ok && named.decl.Body != nil {
			return describeRouteHandler(named.pkg, named.decl, named.decl.Body, d.target.Name(), g)
		}
	}
	return nil
}

func describeRouteHandler(pkg *packages.Package, node ast.Node, body *ast.BlockStmt, name string, g *graph.Graph) *graph.RouteHandler {
	pos := pkg.Fset.Position(node.Pos())
	rel, err := filepath.Rel(absoluteSourcePath(g.Root, "."), absoluteSourcePath(g.Root, pos.Filename))
	if err != nil {
		return nil
	}
	var b bytes.Buffer
	if printer.Fprint(&b, pkg.Fset, node) != nil {
		return nil
	}
	h := &graph.RouteHandler{Name: name, File: rel, Line: pos.Line, Body: b.String()}
	sites := make(map[string]bool)
	lines := make(map[int]bool)
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if c, ok := n.(*ast.CallExpr); ok {
			p := pkg.Fset.Position(c.Lparen)
			sites[fmt.Sprintf("%d:%d", p.Line, p.Column)] = true
			lines[p.Line] = true
		}
		return true
	})
	seen := make(map[string]bool)
	for _, call := range g.Calls {
		key := fmt.Sprintf("%d:%d", call.Line, call.Column)
		if filepath.Clean(call.File) == filepath.Clean(rel) && sites[key] && !seen[key+call.CalleeRaw] {
			h.Calls = append(h.Calls, call)
			seen[key+call.CalleeRaw] = true
		}
	}
	for _, sq := range g.SQLs {
		if filepath.Clean(sq.File) == filepath.Clean(rel) && lines[sq.Line] {
			h.SQLs = append(h.SQLs, sq)
		}
	}
	for _, env := range g.EnvReads {
		if filepath.Clean(env.File) == filepath.Clean(rel) && lines[env.Line] {
			h.EnvReads = append(h.EnvReads, env)
		}
	}
	return h
}
