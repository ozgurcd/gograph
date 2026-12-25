package precise

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/packages"
)

// packageLoader type-checks the packages of one package listing on request.
// packages.Load can do the same, but only for all packages at once: it checks
// the function bodies of every dependency and holds the syntax and the type
// maps of the whole build at the same time, which is most of the memory a
// precise build needs. This loader checks function bodies only in the selected
// packages, never keeps the syntax of a dependency, and leaves the caller to
// decide when a selected package is checked and released.
//
// All packages of a loader share one set of types.
type packageLoader struct {
	ctx      context.Context
	fset     *token.FileSet
	selected map[*packages.Package]bool
	settled  *settledBodies // function bodies to leave out, if any
	running  chan struct{}  // holds one entry for every package being checked
	mu       sync.Mutex
	checked  map[*packages.Package]chan struct{} // closed when checked
	split    map[*packages.Package]*testParts
}

// listMode is what the package listing itself must provide.
const listMode = packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
	packages.NeedImports | packages.NeedDeps | packages.NeedModule | packages.NeedForTest | packages.NeedTypesSizes

// listPackages lists the packages matching patterns and everything they
// import, without reading any source.
func listPackages(cfg *packages.Config, patterns []string) (*packageLoader, []*packages.Package, error) {
	cfg.Mode = listMode
	selected, err := packages.Load(cfg, patterns...)
	if err != nil {
		return nil, nil, err
	}
	loader := &packageLoader{
		ctx: cfg.Context, fset: token.NewFileSet(), selected: make(map[*packages.Package]bool, len(selected)),
		running: make(chan struct{}, runtime.GOMAXPROCS(0)), checked: map[*packages.Package]chan struct{}{},
		split: map[*packages.Package]*testParts{},
	}
	for _, pkg := range selected {
		loader.selected[pkg] = true
	}
	return loader, selected, nil
}

// check type-checks the given packages, after the packages they import. A
// package is checked once, also when it is asked for again.
func (loader *packageLoader) check(pkgs []*packages.Package) {
	for _, pkg := range pkgs {
		loader.start(pkg)
	}
	for _, pkg := range pkgs {
		<-loader.start(pkg)
	}
}

// stream checks the packages and passes them to visit one by one, in the given
// order. It starts only as many packages ahead of visit as ahead allows, so
// that visit can release each package before many others need memory.
func (loader *packageLoader) stream(pkgs []*packages.Package, ahead window, visit func(*packages.Package)) {
	started := 0
	held := int64(0) // source bytes of the packages started and not yet visited
	for index, pkg := range pkgs {
		for ; started < min(len(pkgs), index+ahead.packages); started++ {
			size := ahead.size(pkgs[started])
			if started > index && size > 0 && held+size > ahead.bytes {
				break
			}
			held += size
			loader.start(pkgs[started])
		}
		<-loader.start(pkg)
		if loader.ctx.Err() != nil {
			loader.check(pkgs[:started]) // returns once nothing runs any more
			return
		}
		visit(pkg)
		held -= ahead.size(pkg)
	}
}

// window limits the packages that hold their syntax and type information at
// the same time.
type window struct {
	packages int
	bytes    int64 // of source, or 0 for any; one package may be larger
}

func (ahead window) size(pkg *packages.Package) int64 {
	size := int64(0)
	if ahead.bytes > 0 {
		for _, name := range pkg.CompiledGoFiles {
			size += sourceSize(name)
		}
	}
	return size
}

func (loader *packageLoader) start(pkg *packages.Package) <-chan struct{} {
	loader.mu.Lock()
	defer loader.mu.Unlock()
	if done := loader.checked[pkg]; done != nil {
		return done
	}
	done := make(chan struct{})
	loader.checked[pkg] = done
	go func() {
		defer close(done)
		var imports []<-chan struct{}
		for _, imported := range pkg.Imports {
			imports = append(imports, loader.start(imported))
		}
		for _, imported := range imports {
			<-imported
		}
		loader.running <- struct{}{}
		defer func() { <-loader.running }()
		loader.checkPackage(pkg)
	}()
	return done
}

// checkPackage follows the loader of go/packages, whose errors the messages
// of a failed precise build show.
func (loader *packageLoader) checkPackage(pkg *packages.Package) {
	pkg.Fset = loader.fset
	if pkg.PkgPath == "unsafe" {
		pkg.Types = types.Unsafe
		return
	}
	pkg.Types = types.NewPackage(pkg.PkgPath, pkg.Name)
	if loader.ctx.Err() != nil {
		return // the caller reports it
	}
	selected := loader.selected[pkg]
	files, parts := loader.parse(pkg)
	skipped := map[string]bool{}
	if selected && loader.settled != nil {
		for _, file := range files {
			if loader.settled.skip(loader.fset, file) {
				skipped[loader.fset.File(file.Pos()).Name()] = true
			}
		}
	}
	ignored := false
	// An error anywhere in the repository fails the build, also in a package
	// left out of the graph. The load of the tests finds it checked already.
	unselectedOwn := !selected && loader.settled == nil && pkg.Module != nil && pkg.Module.Main
	config := &types.Config{
		Importer:         packageImporter(pkg.Imports),
		IgnoreFuncBodies: !selected && !unselectedOwn,
		Error: func(err error) {
			if causedBySkipping(err, skipped) || parts.holds(err) {
				ignored = true
				return
			}
			addPackageError(pkg, err)
		},
		Sizes: pkg.TypesSizes,
	}
	if pkg.Module != nil && pkg.Module.GoVersion != "" {
		config.GoVersion = "go" + pkg.Module.GoVersion
	}
	var info *types.Info
	if selected {
		info = newTypesInfo()
		pkg.Syntax, pkg.TypesInfo = files, info
	}
	err := types.NewChecker(config, loader.fset, pkg.Types, info).Files(files)
	if err != nil && len(pkg.Errors) == 0 && !ignored {
		addPackageError(pkg, err)
	}
	pkg.IllTyped = len(pkg.Errors) > 0
	for _, imported := range pkg.Imports {
		pkg.IllTyped = pkg.IllTyped || imported.IllTyped
	}
	if parts != nil {
		pkg.Syntax = slices.DeleteFunc(slices.Clone(files), func(file *ast.File) bool {
			return slices.ContainsFunc(parts.files, func(part *testPartFile) bool { return part.syntax == file })
		})
		parts.moveInfo(info)
		loader.mu.Lock()
		loader.split[pkg] = parts
		loader.mu.Unlock()
	}
	if !selected {
		// Of a position in a dependency only the file matters.
		releaseLocalScopes(pkg.Types)
		for _, file := range files {
			loader.fset.File(file.Pos()).SetLines([]int{0})
		}
	}
}

// parse returns the files of pkg, and those whose bodies are to be checked
// later, if any.
func (loader *packageLoader) parse(pkg *packages.Package) (files []*ast.File, parts *testParts) {
	if loader.selected[pkg] && loader.settled != nil && splitsTests(pkg) {
		parts = &testParts{unused: map[token.Pos]error{}}
	}
	for _, name := range pkg.CompiledGoFiles {
		file, err := loader.parseFile(name, loader.selected[pkg])
		if err != nil {
			addPackageError(pkg, err)
		}
		if file == nil {
			continue
		}
		files = append(files, file)
		if parts != nil && err == nil && strings.HasSuffix(name, "_test.go") {
			if part := takeBodies(file, name); part != nil {
				parts.files = append(parts.files, part)
			}
		}
	}
	return files, parts
}

func (loader *packageLoader) parseFile(name string, comments bool) (*ast.File, error) {
	// Comments are needed for the text of a route handler only.
	mode := parser.AllErrors | parser.SkipObjectResolution
	if comments {
		mode |= parser.ParseComments
	}
	file, err := parser.ParseFile(loader.fset, name, nil, mode)
	if file != nil {
		file.Comments = nil // a declaration keeps its own
	}
	return file, err
}

func addPackageError(pkg *packages.Package, err error) {
	var path *os.PathError
	var list scanner.ErrorList
	var typed types.Error
	switch {
	case errors.As(err, &path):
		pkg.Errors = append(pkg.Errors, packages.Error{Pos: path.Path + ":1", Msg: path.Err.Error(), Kind: packages.ParseError})
	case errors.As(err, &list):
		for _, problem := range list {
			pkg.Errors = append(pkg.Errors, packages.Error{Pos: problem.Pos.String(), Msg: problem.Msg, Kind: packages.ParseError})
		}
	case errors.As(err, &typed):
		pkg.Errors = append(pkg.Errors, packages.Error{Pos: typed.Fset.Position(typed.Pos).String(), Msg: typed.Msg, Kind: packages.TypeError})
	default:
		pkg.Errors = append(pkg.Errors, packages.Error{Pos: "-", Msg: err.Error(), Kind: packages.UnknownError})
	}
	// A go command newer than the one that built gograph may select files
	// that gograph's own parser and type checker do not understand.
	var built, required int
	if _, scanErr := fmt.Sscanf(runtime.Version(), "go1.%d", &built); scanErr != nil || pkg.Module == nil {
		return
	}
	if _, scanErr := fmt.Sscanf(pkg.Module.GoVersion, "1.%d", &required); scanErr == nil && built < required && !strings.Contains(pkg.Errors[len(pkg.Errors)-1].Msg, "gograph was built") {
		pkg.Errors = append(pkg.Errors, packages.Error{Pos: "-", Kind: packages.UnknownError,
			Msg: fmt.Sprintf("gograph was built with go1.%d and the module requires go1.%d; use a gograph built with a newer Go", built, required)})
	}
}

type packageImporter map[string]*packages.Package

func (imports packageImporter) Import(path string) (*types.Package, error) {
	if path == "unsafe" {
		return types.Unsafe, nil
	}
	pkg := imports[path]
	if pkg == nil || pkg.Types == nil || !pkg.Types.Complete() {
		return nil, fmt.Errorf("no metadata for %s", path)
	}
	return pkg.Types, nil
}
