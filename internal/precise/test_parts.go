package precise

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"iter"
	"os"
	"strings"

	"golang.org/x/tools/go/packages"
)

// Type information of function bodies takes about 25 times the size of their
// source, and go/types checks a package as a whole. A package with many
// megabytes of tests would decide the memory of the build alone. Its tests are
// checked in parts instead: first all declarations, with the bodies in the
// test files left out, then the bodies of some files at a time, each as a
// function literal in the scope of its file.
//
// The types and objects are those of one package, as in one check. Only an
// error differs: the rest of a function after its first error is not checked,
// where otherwise only the statement is lost. Both make the resolution of the
// test calls partial and name the error.
var (
	// minSplitTestSource is the test source, in bytes, that is worth it.
	minSplitTestSource = int64(4 << 20)
	// testPartSource is the source of one part.
	testPartSource = int64(2 << 20)
)

// testParts are the test files of one package whose bodies are not checked
// with it.
type testParts struct {
	files  []*testPartFile
	unused map[token.Pos]error // imports without a use so far
}

type testPartFile struct {
	syntax *ast.File
	name   string
	size   int64
	bodies map[int]bool // indexes of the declarations without their body
	info   *types.Info  // of the declarations
}

func splitsTests(pkg *packages.Package) bool {
	size := int64(0)
	for _, name := range pkg.CompiledGoFiles {
		if strings.HasSuffix(name, "_test.go") {
			size += sourceSize(name)
		}
	}
	return size >= minSplitTestSource
}

func sourceSize(name string) int64 {
	info, err := os.Stat(name)
	if err != nil {
		return 0
	}
	return info.Size()
}

// takeBodies removes the function bodies of a test file that can be checked
// on their own. It returns nil when the file has to stay whole.
func takeBodies(file *ast.File, name string) *testPartFile {
	for _, spec := range file.Imports {
		if spec.Name != nil && spec.Name.Name == "." {
			return nil // a use of such an import does not name it
		}
	}
	// The callers of a function that reads the environment for them may be in
	// any file, and it has to be known before them.
	reads := false
	ast.Inspect(file, func(node ast.Node) bool {
		if assign, ok := node.(*ast.AssignStmt); ok {
			for _, value := range assign.Rhs {
				if selector, ok := value.(*ast.SelectorExpr); ok && selector.Sel.Name == "Getenv" {
					reads = true
				}
			}
		}
		return !reads
	})
	if reads {
		return nil
	}
	part := &testPartFile{syntax: file, name: name, size: sourceSize(name), bodies: map[int]bool{}}
	for index, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil || function.Name.Name == "init" || function.Name.Name == "main" || declaredGeneric(function) {
			continue
		}
		function.Body = nil
		part.bodies[index] = true
	}
	return part
}

// declaredGeneric reports whether a function or its receiver has type
// parameters, from the syntax alone.
func declaredGeneric(function *ast.FuncDecl) bool {
	if function.Type.TypeParams != nil {
		return true
	}
	generic := false
	if function.Recv != nil {
		ast.Inspect(function.Recv, func(node ast.Node) bool {
			switch node.(type) {
			case *ast.IndexExpr, *ast.IndexListExpr:
				generic = true
			}
			return !generic
		})
	}
	return generic
}

// holds reports whether an error only says that no declaration of a file
// without bodies uses an import, and remembers it until the bodies are checked.
func (parts *testParts) holds(problem error) bool {
	typed, ok := problem.(types.Error)
	if parts == nil || !ok || !typed.Pos.IsValid() || !unusedImport(typed) {
		return false
	}
	for _, file := range parts.files {
		if file.syntax.FileStart <= typed.Pos && typed.Pos <= file.syntax.FileEnd {
			parts.unused[typed.Pos] = problem
			return true
		}
	}
	return false
}

// moveInfo moves what info holds about each file's declarations to the file.
func (parts *testParts) moveInfo(info *types.Info) {
	for _, file := range parts.files {
		file.info = newTypesInfo()
		file.info.FileVersions[file.syntax] = info.FileVersions[file.syntax]
		delete(info.FileVersions, file.syntax)
		ast.Inspect(file.syntax, func(node ast.Node) bool {
			if node == nil {
				return false
			}
			if expression, ok := node.(ast.Expr); ok {
				move(info.Types, file.info.Types, expression)
			}
			move(info.Implicits, file.info.Implicits, node)
			switch node := node.(type) {
			case *ast.Ident:
				move(info.Defs, file.info.Defs, node)
				move(info.Uses, file.info.Uses, node)
				move(info.Instances, file.info.Instances, node)
			case *ast.SelectorExpr:
				move(info.Selections, file.info.Selections, node)
			}
			return true
		})
	}
}

func move[K comparable, V any](from, to map[K]V, key K) {
	if value, ok := from[key]; ok {
		to[key] = value
		delete(from, key)
	}
}

func newTypesInfo() *types.Info {
	return &types.Info{
		Types:        make(map[ast.Expr]types.TypeAndValue),
		Defs:         make(map[*ast.Ident]types.Object),
		Uses:         make(map[*ast.Ident]types.Object),
		Implicits:    make(map[ast.Node]types.Object),
		Instances:    make(map[*ast.Ident]types.Instance),
		Selections:   make(map[*ast.SelectorExpr]*types.Selection),
		FileVersions: make(map[*ast.File]string),
	}
}

// parts returns a checked package in one or more parts. Each has some of the
// files with their type information; everything else is that of the package.
// Errors found on the way are added to the package.
func (loader *packageLoader) parts(pkg *packages.Package) iter.Seq[*packages.Package] {
	return func(yield func(*packages.Package) bool) {
		loader.mu.Lock()
		parts := loader.split[pkg]
		delete(loader.split, pkg)
		loader.mu.Unlock()
		if !yield(pkg) || parts == nil {
			return
		}
		for len(parts.files) > 0 && loader.ctx.Err() == nil {
			part := *pkg
			part.Syntax, part.TypesInfo = nil, newTypesInfo()
			size := int64(0)
			for len(parts.files) > 0 && (size == 0 || size+parts.files[0].size <= testPartSource) {
				file := parts.files[0]
				parts.files[0] = nil // the caller may keep the part, not the package
				parts.files = parts.files[1:]
				size += max(1, file.size)
				for _, problem := range loader.checkBodies(pkg, file, part.TypesInfo) {
					addPackageError(pkg, problem)
				}
				for _, used := range part.TypesInfo.Uses {
					if name, ok := used.(*types.PkgName); ok {
						delete(parts.unused, name.Pos())
					}
				}
				for pos, problem := range parts.unused {
					if file.syntax.FileStart <= pos && pos <= file.syntax.FileEnd {
						addPackageError(pkg, problem)
						delete(parts.unused, pos)
					}
				}
				part.Syntax = append(part.Syntax, file.syntax)
			}
			if !yield(&part) {
				return
			}
		}
	}
}

// checkBodies puts the bodies of a file back and checks them. It adds the
// type information of the whole file to info.
func (loader *packageLoader) checkBodies(pkg *packages.Package, file *testPartFile, info *types.Info) []error {
	var problems []error
	again, err := loader.parseFile(file.name, true)
	if again == nil || len(again.Decls) != len(file.syntax.Decls) {
		return []error{fmt.Errorf("%s changed during the analysis", file.name)}
	}
	if err != nil {
		problems = append(problems, err)
	}
	for index, declaration := range file.syntax.Decls {
		if !file.bodies[index] {
			continue
		}
		function := declaration.(*ast.FuncDecl)
		same, ok := again.Decls[index].(*ast.FuncDecl)
		if !ok || same.Body == nil || same.Name.Name != function.Name.Name {
			problems = append(problems, fmt.Errorf("%s changed during the analysis", file.name))
			continue
		}
		function.Body = same.Body
		literal := &ast.FuncLit{Type: &ast.FuncType{Func: function.Type.Func, Params: literalParams(function), Results: function.Type.Results}, Body: function.Body}
		if err := types.CheckExpr(loader.fset, pkg.Types, file.syntax.Package, literal, info); err != nil {
			problems = append(problems, err)
		}
	}
	// The parameters are those that the bodies refer to, the rest is new.
	add(info.Types, file.info.Types)
	add(info.Defs, file.info.Defs)
	add(info.Uses, file.info.Uses)
	add(info.Implicits, file.info.Implicits)
	add(info.Instances, file.info.Instances)
	add(info.Selections, file.info.Selections)
	add(info.FileVersions, file.info.FileVersions)
	file.info = nil
	return problems
}

func add[K comparable, V any](to, from map[K]V) {
	for key, value := range from {
		if _, ok := to[key]; !ok {
			to[key] = value
		}
	}
}

// literalParams are the parameters of a function after its receiver. Either
// all of them need a name or none.
func literalParams(function *ast.FuncDecl) *ast.FieldList {
	if function.Recv == nil || len(function.Recv.List) == 0 || len(function.Recv.List[0].Names) == 0 {
		return function.Type.Params
	}
	params := *function.Type.Params
	params.List = append([]*ast.Field(nil), function.Recv.List...)
	for _, field := range function.Type.Params.List {
		if len(field.Names) == 0 {
			named := *field
			named.Names = []*ast.Ident{{NamePos: field.Type.Pos(), Name: "_"}}
			field = &named
		}
		params.List = append(params.List, field)
	}
	return &params
}

// releasePart is releasePackage for a part, or for a package without SSA form.
func releasePart(part *packages.Package) {
	// Types of a part refer to its checker, and that to this.
	if part.TypesInfo != nil {
		*part.TypesInfo = types.Info{}
	}
	releasePackage(part)
}
