package precise

import (
	"go/ast"
	"go/types"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/ozgurcd/gograph/internal/graph"
)

// templateTests links the template text and data that test code supplies:
// directly to the template packages, or through a parameter of production code
// that flows there. Tests have no SSA, so text that is not constant at the call
// is taken to be any constant template text of the same test declaration.
type templateTests struct {
	facts  *templateFacts
	loaded []*packages.Package
	g      *graph.Graph
	root   string
	kept   map[*packages.Package][]*packages.Package // parts, by package
}

// testReader is nil when neither production nor test code uses templates.
func (facts *templateFacts) testReader(loaded []*packages.Package, g *graph.Graph, root string) *templateTests {
	if len(facts.sites) == 0 && !importsTemplates(loaded) {
		return nil
	}
	return &templateTests{facts: facts, loaded: loaded, g: g, root: root, kept: map[*packages.Package][]*packages.Package{}}
}

// keeps reports whether read needs the syntax and type information of a part
// of owner. The data may have a type of any package, so read runs after all are
// checked.
func (tests *templateTests) keeps(owner, pkg *packages.Package) bool {
	if tests == nil || pkg.TypesInfo == nil {
		return false
	}
	supplied := func(call *ast.CallExpr) bool {
		function, _ := typeutil.Callee(pkg.TypesInfo, call).(*types.Func)
		if function == nil {
			return false
		}
		if _, _, ok := templateOperation(function); ok {
			return true
		}
		id := typesFunctionSymbolID(function.Origin())
		for index := range call.Args {
			param := templateParam{function: id, index: index}
			if len(tests.facts.textParams[param]) > 0 || len(tests.facts.dataParams[param]) > 0 {
				return true
			}
		}
		return false
	}
	found := false
	for _, file := range pkg.Syntax {
		if _, ok := repositoryTestPath(tests.root, pkg.Fset.Position(file.Pos()).Filename); ok && !found {
			ast.Inspect(file, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && !found {
					found = supplied(call)
				}
				return !found
			})
		}
	}
	if found {
		tests.kept[owner] = append(tests.kept[owner], pkg)
	}
	return found
}

// read links the kept packages, in the order they were listed.
func (tests *templateTests) read() {
	if tests == nil {
		return
	}
	declarations := map[string][]graph.SymbolNode{}
	for _, symbol := range tests.g.Symbols {
		if strings.HasSuffix(symbol.File, "_test.go") {
			declarations[symbol.File] = append(declarations[symbol.File], symbol)
		}
	}
	lookup := newTemplateTypes(tests.g, tests.loaded)
	named := map[string]types.Type{}
	for _, t := range lookup.named {
		named[typeObjectID(t.Obj())] = types.NewPointer(t)
	}
	var kept []*packages.Package
	for _, pkg := range tests.loaded {
		kept = append(kept, tests.kept[pkg]...)
	}
	for _, pkg := range kept {
		for _, file := range pkg.Syntax {
			rel, ok := repositoryTestPath(tests.root, pkg.Fset.Position(file.Pos()).Filename)
			if !ok {
				continue
			}
			for _, declaration := range file.Decls {
				position := pkg.Fset.Position(declaration.Pos())
				holder := ""
				for _, symbol := range declarations[rel] {
					// A grouped declaration is held by its first symbol.
					if holder == "" && symbol.Line >= position.Line && symbol.Line <= pkg.Fset.Position(declaration.End()).Line {
						holder = symbol.ID
					}
				}
				if holder == "" {
					continue
				}
				reader := &templateTestReader{facts: tests.facts, pkg: pkg, declaration: declaration, holder: holder, file: filepath.ToSlash(rel), types: lookup, named: named}
				reader.read()
			}
		}
		releasePackage(pkg)
	}
}

type templateTestReader struct {
	facts       *templateFacts
	pkg         *packages.Package
	declaration ast.Decl
	holder      string
	file        string
	types       *templateTypes
	named       map[string]types.Type
}

type testTemplateText struct {
	names []string
	line  int
}

func (reader *templateTestReader) read() {
	var parsed []testTemplateText
	var executed []types.Type
	executes, dataComplete := false, true
	var delims [2]string
	var calls []*ast.CallExpr
	ast.Inspect(reader.declaration, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			calls = append(calls, call)
			if name, method, ok := templateOperation(reader.callee(call)); ok && method && name == "Delims" && len(call.Args) == 2 {
				left, _ := constantString(reader.pkg.TypesInfo.Types[call.Args[0]].Value)
				right, _ := constantString(reader.pkg.TypesInfo.Types[call.Args[1]].Value)
				delims = [2]string{left, right}
			}
		}
		return true
	})
	for _, call := range calls {
		callee := reader.callee(call)
		if callee == nil || len(call.Args) == 0 {
			continue
		}
		if name, method, ok := templateOperation(callee); ok {
			switch {
			case readsTemplateFiles(name):
				reader.unfollowed(call, textFromFiles)
			case method && name == "Parse":
				texts, ok := reader.texts(call.Args[0], delims)
				if !ok {
					reader.unfollowed(call, textNotKnown)
				}
				parsed = append(parsed, texts...)
			case method && (name == "Execute" || name == "ExecuteTemplate"):
				found, complete := reader.dataTypes(call.Args[len(call.Args)-1])
				executes, dataComplete = true, dataComplete && complete
				executed = append(executed, found...)
			}
			continue
		}
		reader.readProductionCall(call, typesFunctionSymbolID(callee.Origin()))
	}
	if executes && len(parsed) == 0 {
		// The test runs a template production code returned or exported.
		for _, site := range reader.facts.sites {
			if !site.executed {
				reader.linkSite(site, executed)
				site.dataComplete = site.dataComplete && dataComplete
			}
		}
	}
	for _, text := range parsed {
		site := &templateSite{caller: reader.holder, file: reader.file, line: text.line, executed: executes, dataComplete: dataComplete, resolved: map[string]bool{}}
		reader.facts.sites = append(reader.facts.sites, site)
		site.texts = []templateText{{holder: reader.holder, file: reader.file, line: text.line, names: text.names}}
		reader.linkSite(site, executed)
	}
}

func (reader *templateTestReader) callee(call *ast.CallExpr) *types.Func {
	function, _ := typeutil.Callee(reader.pkg.TypesInfo, call).(*types.Func)
	return function
}

// readProductionCall handles arguments that production code turns into the
// text or the data of a template.
func (reader *templateTestReader) readProductionCall(call *ast.CallExpr, function string) {
	supplied := map[*templateSite][]types.Type{}
	for i, argument := range call.Args {
		sites := reader.facts.dataParams[templateParam{function: function, index: i}]
		if len(sites) == 0 {
			continue
		}
		found, complete := reader.dataTypes(argument)
		for _, site := range sites {
			supplied[site] = append(supplied[site], found...)
			site.dataComplete = site.dataComplete && complete
			reader.linkSite(site, found)
		}
	}
	for i, argument := range call.Args {
		sites := reader.facts.textParams[templateParam{function: function, index: i}]
		if len(sites) == 0 {
			continue
		}
		texts, ok := reader.texts(argument, [2]string{})
		if !ok {
			reader.unfollowed(call, textNotKnown)
		}
		for _, site := range sites {
			start := append([]types.Type(nil), supplied[site]...)
			for _, id := range site.dataTypes {
				if t := reader.named[id]; t != nil {
					start = append(start, t)
				}
			}
			for _, text := range texts {
				held := templateText{holder: reader.holder, file: reader.file, line: text.line, names: text.names}
				reader.facts.link(site, held, reader.types.methods(start, text.names))
			}
		}
	}
}

func (reader *templateTestReader) linkSite(site *templateSite, data []types.Type) {
	for _, text := range site.texts {
		reader.facts.link(site, text, reader.types.methods(data, text.names))
	}
}

// texts returns the template texts argument may be; ok is false when the
// declaration holds none it could be.
func (reader *templateTestReader) texts(argument ast.Expr, delims [2]string) (texts []testTemplateText, ok bool) {
	info := reader.pkg.TypesInfo
	add := func(expression ast.Expr) bool {
		text, isText := constantString(info.Types[expression].Value)
		if names := templateNames(text, delims); len(names) > 0 {
			texts = append(texts, testTemplateText{names: names, line: reader.pkg.Fset.Position(expression.Pos()).Line})
		}
		return isText
	}
	if add(argument) {
		return texts, true
	}
	ast.Inspect(reader.declaration, func(node ast.Node) bool {
		expression, isExpression := node.(ast.Expr)
		return !isExpression || !add(expression)
	})
	return texts, len(texts) > 0
}

// dataTypes returns the types a data argument may hold.
func (reader *templateTestReader) dataTypes(argument ast.Expr) (found []types.Type, complete bool) {
	info := reader.pkg.TypesInfo
	static := info.TypeOf(argument)
	if static == nil || isEmptyInterface(static) {
		return nil, false
	}
	if info.Types[argument].IsNil() {
		return nil, true
	}
	found = append(found, static)
	if holdsInterfaces(static) {
		// The values of the literals of this type in the declaration.
		ast.Inspect(reader.declaration, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok || info.TypeOf(literal) == nil || !types.Identical(info.TypeOf(literal), static) {
				return true
			}
			for _, element := range literal.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					element = pair.Value
				}
				if t := info.TypeOf(element); t != nil {
					found = append(found, t)
				}
			}
			return true
		})
	}
	return found, true
}

func (reader *templateTestReader) unfollowed(call *ast.CallExpr, detail string) {
	reader.facts.unfollowed = append(reader.facts.unfollowed, graph.UnfollowedCall{
		Kind: "template", CallerSymbolID: reader.holder, File: reader.file,
		Line: reader.pkg.Fset.Position(call.Pos()).Line, Detail: detail, AnyMethod: true,
	})
}
