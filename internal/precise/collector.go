package precise

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"

	"github.com/ozgurcd/gograph/internal/graph"
)

// packageCollector takes from each selected package, while its syntax and
// type information are in memory, everything the analysis needs of them. They
// take several times the memory of the types alone, so they are released
// before the next packages are checked. What depends on the types of all
// packages, such as the implementations of an interface, is kept as a question
// about types and answered when every package has been collected.
type packageCollector struct {
	files     *sourceFiles
	symbols   map[string]bool // graph symbol IDs
	collected map[*packages.Package]bool
	facts     *packageFacts
	fields    *fieldUses
	generics  *genericCalls

	// Only for the production packages.
	ssa        *ssaBuilder
	unfollowed *unfollowedCollector
	mutations  *mutationTypes
	receivers  *routeReceivers
	factories  *routeFactories
	settled    *settledBodies
	parsed     []*token.File
}

func newPackageCollector(g *graph.Graph, fields *fieldUses, values map[valueRef]bool) *packageCollector {
	collector := &packageCollector{
		files: newSourceFiles(g), symbols: make(map[string]bool, len(g.Symbols)), collected: map[*packages.Package]bool{}, fields: fields,
	}
	for _, symbol := range g.Symbols {
		collector.symbols[symbol.ID] = true
	}
	fields.files = collector.files
	collector.facts = newPackageFacts(g, collector.files, collector.symbols, values)
	collector.generics = newGenericCalls(g, collector.files, collector.symbols)
	return collector
}

// collectProduction checks and collects the production packages, each after
// the packages it imports. Errors stay with the packages: the caller reports
// them, and nothing collected is used then.
func (collector *packageCollector) collectProduction(load *preciseLoad, g *graph.Graph, ahead window) {
	repository := map[string]bool{}
	for id := range collector.symbols {
		if path, _, ok := strings.Cut(id, "::"); ok {
			repository[path] = true
		}
	}
	collector.ssa = newSSABuilder(load.loader.fset)
	collector.unfollowed = newUnfollowedCollector(collector.files, collector.symbols, repository, false)
	collector.mutations = &mutationTypes{relative: relativeSourcePaths(g.Root), names: map[mutationSite]string{}}
	collector.receivers = newRouteReceivers(g)
	collector.factories = newRouteFactories(g)
	collector.settled = newSettledBodies(collector.facts, collector.generics)

	failed := false
	load.loader.stream(importsFirst(load.production), ahead, func(pkg *packages.Package) {
		collector.collected[pkg] = true
		if failed = failed || pkg.IllTyped; !failed {
			built := collector.ssa.create(pkg)
			together(
				built.Build,
				func() { collector.facts.add(pkg) },
				func() { collector.unfollowed.add(pkg) },
				func() { collector.settled.add(pkg, collector.files) },
				func() { collector.generics.add(pkg) },
				func() {
					collector.fields.add(pkg)
					collector.mutations.add(pkg)
					collector.receivers.add(pkg)
					collector.factories.add(pkg)
				},
			)
			collector.ssa.release(pkg, len(collector.factories.dynamic) > 0)
		}
		for _, file := range pkg.Syntax {
			collector.parsed = append(collector.parsed, load.loader.fset.File(file.Pos()))
		}
		releasePackage(pkg)
	})
}

// releaseProduction drops the production analysis, whose facts are in g now.
func (collector *packageCollector) releaseProduction(g *graph.Graph) {
	collector.ssa, collector.unfollowed, collector.mutations, collector.receivers, collector.factories = nil, nil, nil, nil, nil
	collector.facts.restart(g)
	for _, file := range collector.parsed {
		file.SetLines([]int{0}) // the lines are in the graph now
	}
	collector.parsed = nil
}

// uncollected are the packages not collected yet, in the same order.
func (collector *packageCollector) uncollected(pkgs []*packages.Package) []*packages.Package {
	var rest []*packages.Package
	for _, pkg := range pkgs {
		if !collector.collected[pkg] {
			rest = append(rest, pkg)
		}
	}
	return rest
}

func importsFirst(pkgs []*packages.Package) []*packages.Package {
	wanted := make(map[*packages.Package]bool, len(pkgs))
	for _, pkg := range pkgs {
		wanted[pkg] = true
	}
	ordered := make([]*packages.Package, 0, len(pkgs))
	packages.Visit(pkgs, nil, func(pkg *packages.Package) {
		if wanted[pkg] {
			ordered = append(ordered, pkg)
		}
	})
	return ordered
}

// releasePackage keeps the declared types of pkg, its errors and its file
// names.
func releasePackage(pkg *packages.Package) {
	pkg.Syntax, pkg.TypesInfo = nil, nil
	releaseLocalScopes(pkg.Types)
}

// together runs independent steps concurrently and waits for all of them.
func together(steps ...func()) {
	var running sync.WaitGroup
	for _, step := range steps {
		running.Go(step)
	}
	running.Wait()
}

// sourceFiles finds the graph's path of a type-checked file.
type sourceFiles struct {
	root, base string
	paths      map[string]string // by absolute path
	selected   map[string]bool   // slash-separated graph paths
}

func newSourceFiles(g *graph.Graph) *sourceFiles {
	files := &sourceFiles{
		root: g.Root, base: absoluteSourcePath(g.Root, "."),
		paths: make(map[string]string, len(g.Files)), selected: make(map[string]bool, len(g.Files)),
	}
	for _, file := range g.Files {
		files.paths[absoluteSourcePath(g.Root, file.Path)] = file.Path
		files.selected[filepath.ToSlash(file.Path)] = true
	}
	return files
}

func (files *sourceFiles) graphPath(pkg *packages.Package, file *ast.File) (string, bool) {
	path, ok := files.paths[filepath.Clean(pkg.Fset.Position(file.Pos()).Filename)]
	return path, ok
}

// resolvedPath is graphPath with slashes, also through a symbolic link.
func (files *sourceFiles) resolvedPath(pkg *packages.Package, file *ast.File) (string, bool) {
	rel, err := filepath.Rel(files.base, absoluteSourcePath(files.root, pkg.Fset.Position(file.Pos()).Filename))
	rel = filepath.ToSlash(rel)
	return rel, err == nil && files.selected[rel]
}

// ssaBuilder builds the SSA form of the repository, one package at a time.
// Only the given packages get function bodies. Dependencies still have SSA
// package and type stubs so local calls can refer to them. Building
// dependency bodies increases precise-analysis memory and introduces
// source-less dependency-wrapper edges that are not repository facts.
type ssaBuilder struct {
	prog    *ssa.Program
	created map[*packages.Package]bool
}

func newSSABuilder(fset *token.FileSet) *ssaBuilder {
	return &ssaBuilder{prog: ssa.NewProgram(fset, ssa.InstantiateGenerics), created: map[*packages.Package]bool{}}
}

// create returns the package of pkg, ready to be built. The repository
// packages that pkg imports must have been created before.
func (builder *ssaBuilder) create(pkg *packages.Package) *ssa.Package {
	builder.created[pkg] = true
	for _, imported := range pkg.Imports {
		builder.stub(imported)
	}
	return builder.prog.CreatePackage(pkg.Types, pkg.Syntax, pkg.TypesInfo, true)
}

func (builder *ssaBuilder) stub(pkg *packages.Package) {
	if builder.created[pkg] {
		return
	}
	builder.created[pkg] = true
	for _, imported := range pkg.Imports {
		builder.stub(imported)
	}
	if pkg.Types != nil && !pkg.IllTyped {
		builder.prog.CreatePackage(pkg.Types, nil, nil, true)
	}
}

// release frees the type information and the function bodies that the SSA
// functions of a built package still refer to. A generic function needs both:
// it is built again for every new set of type arguments.
func (builder *ssaBuilder) release(pkg *packages.Package, keepBodies bool) {
	info := pkg.TypesInfo
	needed := types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Implicits: map[ast.Node]types.Object{}, Instances: map[*ast.Ident]types.Instance{},
		Selections: map[*ast.SelectorExpr]*types.Selection{}, FileVersions: info.FileVersions,
	}
	keep := func(node ast.Node) bool {
		if object := info.Implicits[node]; object != nil {
			needed.Implicits[node] = object
		}
		if expression, ok := node.(ast.Expr); ok {
			if value, ok := info.Types[expression]; ok {
				needed.Types[expression] = value
			}
		}
		switch node := node.(type) {
		case *ast.Ident:
			if object, ok := info.Defs[node]; ok {
				needed.Defs[node] = object
			}
			if object, ok := info.Uses[node]; ok {
				needed.Uses[node] = object
			}
			if instance, ok := info.Instances[node]; ok {
				needed.Instances[node] = instance
			}
		case *ast.SelectorExpr:
			if selection, ok := info.Selections[node]; ok {
				needed.Selections[node] = selection
			}
		}
		return true
	}
	var bodies []**ast.BlockStmt
	for _, file := range pkg.Syntax {
		ast.Inspect(file, func(node ast.Node) bool {
			switch function := node.(type) {
			case *ast.FuncDecl:
				if isGeneric(info.Defs[function.Name]) {
					ast.Inspect(function, keep)
					return false
				}
				bodies = append(bodies, &function.Body)
			case *ast.FuncLit:
				bodies = append(bodies, &function.Body)
			}
			return true
		})
	}
	*info = needed
	if keepBodies {
		return
	}
	for _, body := range bodies {
		*body = nil
	}
}

// isGeneric reports whether function has type parameters, of its own or of
// its receiver.
func isGeneric(function types.Object) bool {
	if function == nil {
		return false
	}
	signature, ok := function.Type().(*types.Signature)
	return ok && signature.TypeParams().Len()+signature.RecvTypeParams().Len() > 0
}
