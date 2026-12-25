package precise

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/types"
	"path/filepath"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
	"golang.org/x/tools/go/packages"
)

// routeReceivers finds the calls that register a route on a router.
type routeReceivers struct {
	root     string
	base     string
	verified map[string]bool
	paths    map[string]string
}

func newRouteReceivers(g *graph.Graph) *routeReceivers {
	return &routeReceivers{root: g.Root, base: absoluteSourcePath(g.Root, "."), verified: map[string]bool{}, paths: map[string]string{}}
}

func (routes *routeReceivers) add(pkg *packages.Package) {
	if pkg.TypesInfo == nil {
		return
	}
	for _, file := range pkg.Syntax {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !typedRouterCall(pkg, sel) {
				return true
			}
			pos := pkg.Fset.Position(call.Pos())
			rel, err := filepath.Rel(routes.base, absoluteSourcePath(routes.root, pos.Filename))
			if err == nil {
				key := fmt.Sprintf("%s:%d:%d", filepath.Clean(rel), pos.Line, pos.Column)
				routes.verified[key] = true
				if len(call.Args) > 0 {
					if value := pkg.TypesInfo.Types[call.Args[0]].Value; value != nil && value.Kind() == constant.String {
						routes.paths[key] = constant.StringVal(value)
					}
				}
			}
			return true
		})
	}
}

func (routes *routeReceivers) apply(g *graph.Graph) {
	verified, paths := routes.verified, routes.paths
	if g.RouteCandidates == nil {
		return
	}
	g.Routes = nil
	for _, route := range g.RouteCandidates {
		key := fmt.Sprintf("%s:%d:%d", filepath.Clean(route.File), route.Line, route.Column)
		if verified[key] {
			if resolved, ok := paths[key]; ok && route.UnresolvedPath {
				route.Path, route.UnresolvedPath = resolved, false
			}
			if route.Method == "Handle" || route.Method == "HandleFunc" {
				if method, pattern, ok := strings.Cut(route.Path, " "); ok && !route.UnresolvedPath {
					route.Method, route.Path = method, pattern
				}
			}
			route.ReceiverVerified = true
			route.ReceiverUnresolved = false
			g.Routes = append(g.Routes, route)
		}
	}
}

func typedRouterCall(pkg *packages.Package, selector *ast.SelectorExpr) bool {
	obj, _ := pkg.TypesInfo.Uses[selector.Sel].(*types.Func)
	if obj == nil {
		return false
	}
	sig, ok := obj.Type().(*types.Signature)
	if !ok {
		return false
	}
	if sig.Recv() == nil {
		return obj.Pkg() != nil && obj.Pkg().Path() == "net/http" && (obj.Name() == "Handle" || obj.Name() == "HandleFunc")
	}
	t := types.Unalias(pkg.TypesInfo.TypeOf(selector.X))
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	if named, ok := t.(*types.Named); ok && named.Obj().Pkg() != nil {
		if graph.RouterType(named.Obj().Pkg().Path(), named.Obj().Name()) {
			return true
		}
	}
	// A locally declared router adapter can implement the same typed contract:
	// a string path followed by a function handler (possibly variadic).
	// Any(key, any) and Values.Get(key) do not satisfy this contract.
	if obj.Pkg() != pkg.Types || sig.Params().Len() < 2 {
		return false
	}
	first, ok := sig.Params().At(0).Type().Underlying().(*types.Basic)
	if !ok || first.Kind() != types.String {
		return false
	}
	handler := sig.Params().At(1).Type().Underlying()
	if list, ok := handler.(*types.Slice); ok {
		handler = list.Elem().Underlying()
	}
	_, ok = handler.(*types.Signature)
	return ok
}
