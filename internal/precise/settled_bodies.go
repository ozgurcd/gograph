package precise

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
)

// settledBodies lists the production functions whose bodies need no second
// look. The test variant of a package holds its production files again, with
// types of its own. Type-checking all their functions again takes about as
// long as checking the tests, and only these need it:
//
//   - A call of a repository method through an unnamed or generic interface
//     that uses types of the package: a test may declare a type that
//     implements the variant's interface. genericCalls.variant finds that of a
//     declared interface by name, and those of other packages are the same.
//   - Generic code, and instantiations that use types of the package.
//   - A function value among the graph's calls, for the same reasons.
//   - A function that reads the environment for its callers, which the calls
//     in test files are compared with.
type settledBodies struct {
	generics *genericCalls
	values   map[string][]int // lines of the graph's function values, by file
	bodies   map[settledBody]bool
}

type settledBody struct {
	file   string // as it was opened
	offset int    // of the function's name
}

func newSettledBodies(facts *packageFacts, generics *genericCalls) *settledBodies {
	settled := &settledBodies{generics: generics, values: map[string][]int{}, bodies: map[settledBody]bool{}}
	for value := range facts.wanted {
		settled.values[value.file] = append(settled.values[value.file], value.line)
	}
	for _, lines := range settled.values {
		slices.Sort(lines)
	}
	return settled
}

// add lists the settled functions of a production package.
func (settled *settledBodies) add(pkg *packages.Package, files *sourceFiles) {
	for _, file := range pkg.Syntax {
		rel, selected := files.graphPath(pkg, file)
		if !selected {
			continue
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil || function.Name.Name == "init" || isGeneric(pkg.TypesInfo.Defs[function.Name]) {
				continue
			}
			first, last := pkg.Fset.Position(function.Pos()).Line, pkg.Fset.Position(function.End()).Line
			if at, _ := slices.BinarySearch(settled.values[rel], first); at < len(settled.values[rel]) && settled.values[rel][at] <= last {
				continue
			}
			if settled.settles(pkg, function) {
				settled.bodies[bodyAt(pkg.Fset, function)] = true
			}
		}
	}
}

func bodyAt(fset *token.FileSet, function *ast.FuncDecl) settledBody {
	file := fset.File(function.Name.Pos())
	return settledBody{file.Name(), file.Offset(function.Name.Pos())}
}

func (settled *settledBodies) settles(pkg *packages.Package, function *ast.FuncDecl) bool {
	info, result := pkg.TypesInfo, true
	own := func(value types.Type) bool {
		found := false
		eachType(value, func(part types.Type) {
			named, ok := part.(*types.Named)
			found = found || ok && named.Obj().Pkg() == pkg.Types
		})
		return found
	}
	ast.Inspect(function, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.Ident:
			if instance, instantiates := info.Instances[node]; instantiates {
				result = result && !own(instance.Type)
				for index := range instance.TypeArgs.Len() {
					result = result && !own(instance.TypeArgs.At(index))
				}
			}
			if used, ok := info.Uses[node].(*types.Func); ok && used.Pkg() != nil && used.Pkg().Path() == "os" && used.Name() == "Getenv" {
				result = false
			}
		case *ast.CallExpr:
			receiver, method := dynamicReceiver(info, node.Fun)
			if receiver != nil && own(receiver) && declaredHere(receiver, pkg.Types) == "" && settled.generics.mayReach(receiver, method) {
				result = false
			}
			required, _ := settled.generics.outsideGeneric(info, node)
			for _, call := range required {
				result = result && !own(call.receiver)
			}
		}
		return result
	})
	return result
}

// skip removes the settled bodies from a parsed file of a test variant and
// reports whether there were any.
func (settled *settledBodies) skip(fset *token.FileSet, file *ast.File) bool {
	skipped := false
	for _, declaration := range file.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok && function.Body != nil && settled.bodies[bodyAt(fset, function)] {
			function.Body = nil
			skipped = true
		}
	}
	return skipped
}

// causedBySkipping reports whether an error in a file with skipped bodies
// only says that nothing uses an import any more. The production package has
// the same file without the error.
func causedBySkipping(problem error, skipped map[string]bool) bool {
	typed, ok := problem.(types.Error)
	if !ok || len(skipped) == 0 || !typed.Pos.IsValid() {
		return false
	}
	return skipped[typed.Fset.File(typed.Pos).Name()] && unusedImport(typed)
}

func unusedImport(problem types.Error) bool {
	return strings.Contains(problem.Msg, " imported ") && strings.HasSuffix(problem.Msg, " and not used")
}
