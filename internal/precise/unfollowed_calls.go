package precise

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
	"golang.org/x/tools/go/packages"
)

// unfollowedCollector finds the places where code outside the repository, or
// reflection, may call repository methods. Dependencies have no bodies in the
// call graph, so such calls have no edge.
type unfollowedCollector struct {
	symbols    map[string]bool // repository symbol IDs
	repository map[string]bool // repository import paths
	concretes  []types.Type    // package-level non-interface types
	// protocols are, per outside package, the interfaces its functions look
	// for in a value passed as any.
	protocols map[*types.Package][]*types.Interface
	// implementers holds the methods callable through each interface type,
	// by the name records refer to it with.
	implementers map[string][]string
	// concrete caches the methods found in a non-interface value passed as
	// any, by type and package.
	concrete map[string][]string
	pointers []types.Type // to the concretes
	sets     map[types.Type]*types.MethodSet
	calls    []graph.UnfollowedCall
}

// collectUnfollowedCalls records the unfollowed calls of the loaded files:
// the test files when tests is set, the others otherwise.
func collectUnfollowedCalls(loaded []*packages.Package, g *graph.Graph, tests bool) {
	collector := &unfollowedCollector{
		symbols: make(map[string]bool, len(g.Symbols)), repository: map[string]bool{},
		protocols: map[*types.Package][]*types.Interface{}, implementers: map[string][]string{}, concrete: map[string][]string{},
		sets: map[types.Type]*types.MethodSet{},
	}
	for _, symbol := range g.Symbols {
		collector.symbols[symbol.ID] = true
		if path, _, ok := strings.Cut(symbol.ID, "::"); ok {
			collector.repository[path] = true
		}
	}
	files := make(map[string]string, len(g.Files))
	for _, file := range g.Files {
		files[absoluteSourcePath(g.Root, file.Path)] = file.Path
	}
	for _, pkg := range loaded {
		if pkg.Types == nil {
			continue
		}
		scope := pkg.Types.Scope()
		for _, name := range scope.Names() {
			object, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || object.IsAlias() || types.IsInterface(object.Type()) {
				continue
			}
			if named, ok := object.Type().(*types.Named); !ok || named.TypeParams().Len() == 0 {
				collector.concretes = append(collector.concretes, object.Type())
			}
		}
	}
	for _, pkg := range loaded {
		if pkg.Fset == nil || pkg.TypesInfo == nil {
			continue
		}
		for _, file := range pkg.Syntax {
			rel, selected := files[filepath.Clean(pkg.Fset.Position(file.Pos()).Filename)]
			if !selected || strings.HasSuffix(filepath.ToSlash(rel), "_test.go") != tests {
				continue
			}
			for _, declaration := range file.Decls {
				collector.declaration(pkg, declaration, rel)
			}
		}
	}
	names := make([]string, 0, len(collector.implementers))
	for name, targets := range collector.implementers {
		if len(targets) > 0 {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		collector.calls = append(collector.calls, graph.UnfollowedCall{Kind: graph.UnfollowedImplementers, Method: name, Targets: collector.implementers[name]})
	}
	addUnfollowedCalls(g, collector.calls)
}

// addUnfollowedCalls adds the records of one pass to the graph. Records of
// one caller that differ only in the place are kept once, at the first place.
func addUnfollowedCalls(g *graph.Graph, calls []graph.UnfollowedCall) {
	all := append(append([]graph.UnfollowedCall(nil), g.UnfollowedCalls...), calls...)
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Method != b.Method {
			return a.Method < b.Method
		}
		return strings.Join(a.Targets, " ") < strings.Join(b.Targets, " ")
	})
	seen := make(map[string]bool, len(all))
	kept := all[:0]
	for _, call := range all {
		key := strings.Join([]string{call.Kind, call.CallerSymbolID, call.File, call.Method, strings.Join(call.Targets, " ")}, "\x00")
		if call.AnyMethod {
			key += "\x00any"
		}
		if !seen[key] {
			seen[key] = true
			kept = append(kept, call)
		}
	}
	g.UnfollowedCalls = kept
}

func (c *unfollowedCollector) declaration(pkg *packages.Package, declaration ast.Decl, rel string) {
	info := pkg.TypesInfo
	switch value := declaration.(type) {
	case *ast.FuncDecl:
		if value.Body == nil {
			return
		}
		function, _ := info.Defs[value.Name].(*types.Func)
		if id := c.symbolID(typesFunctionSymbolID(function)); id != "" {
			c.body(pkg, value.Body, id, rel)
		}
	case *ast.GenDecl:
		for _, spec := range value.Specs {
			variables, ok := spec.(*ast.ValueSpec)
			if !ok || len(variables.Names) == 0 {
				continue
			}
			id := c.symbolID(pkg.Types.Path() + "::" + variables.Names[0].Name)
			for _, initializer := range variables.Values {
				if id != "" {
					c.body(pkg, initializer, id, rel)
				}
			}
		}
	}
}

// symbolID returns the graph's spelling of id, or "" when the graph has no
// such symbol. An external test package shares the import path of the
// package it tests there.
func (c *unfollowedCollector) symbolID(id string) string {
	if c.symbols[id] {
		return id
	}
	if path, name, ok := strings.Cut(id, "_test::"); ok && c.symbols[path+"::"+name] {
		return path + "::" + name
	}
	return ""
}

func (c *unfollowedCollector) body(pkg *packages.Package, body ast.Node, caller, rel string) {
	info := pkg.TypesInfo
	var testingT types.Type
	for _, imported := range pkg.Types.Imports() {
		if object := imported.Scope().Lookup("T"); object != nil && imported.Path() == "testing" {
			testingT = types.NewPointer(object.Type())
		}
	}
	add := func(call *ast.CallExpr, record graph.UnfollowedCall) {
		record.CallerSymbolID, record.File, record.Line = caller, rel, pkg.Fset.Position(call.Lparen).Line
		c.calls = append(c.calls, record)
	}
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		function := calledFunction(info, call)
		if function == nil || function.Pkg() == nil || c.inRepository(function.Pkg()) {
			return true
		}
		if function.Pkg().Path() == "reflect" {
			if record, ok := c.reflectedCall(info, body, call, function); ok {
				add(call, record)
			}
			return true
		}
		if function.Pkg().Path() == "testing" || reportsFailures(function, testingT) {
			// A value passed to t.Fatal or to an assertion is formatted for
			// a failure message; no test result depends on it.
			return true
		}
		if targets := c.externalTargets(info, call, function); len(targets) > 0 {
			add(call, graph.UnfollowedCall{Kind: graph.UnfollowedExternal, Detail: functionLabel(function), Targets: targets})
		}
		return true
	})
}

// reportsFailures reports whether function is an assertion: it takes, or its
// receiver holds, an interface that *testing.T satisfies and that can report
// a test failure.
func reportsFailures(function *types.Func, testingT types.Type) bool {
	signature, ok := function.Type().(*types.Signature)
	if !ok || testingT == nil {
		return false
	}
	reporter := func(value types.Type) bool {
		candidate, ok := value.Underlying().(*types.Interface)
		if !ok || !types.Implements(testingT, candidate) {
			return false
		}
		for i := range candidate.NumMethods() {
			if candidate.Method(i).Name() == "Errorf" {
				return true
			}
		}
		return false
	}
	for i := range signature.Params().Len() {
		if reporter(signature.Params().At(i).Type()) {
			return true
		}
	}
	if signature.Recv() == nil {
		return false
	}
	receiver := signature.Recv().Type()
	if pointer, ok := receiver.(*types.Pointer); ok {
		receiver = pointer.Elem()
	}
	if holder, ok := receiver.Underlying().(*types.Struct); ok {
		for i := range holder.NumFields() {
			if reporter(holder.Field(i).Type()) {
				return true
			}
		}
	}
	return false
}

func (c *unfollowedCollector) inRepository(pkg *types.Package) bool {
	return c.repository[pkg.Path()] || c.repository[strings.TrimSuffix(pkg.Path(), "_test")]
}

// calledFunction is the declared function or method a call names, or nil for
// a conversion, a builtin or a function value.
func calledFunction(info *types.Info, call *ast.CallExpr) *types.Func {
	expression := ast.Unparen(call.Fun)
	switch value := expression.(type) {
	case *ast.IndexExpr:
		expression = value.X
	case *ast.IndexListExpr:
		expression = value.X
	}
	var identifier *ast.Ident
	switch value := expression.(type) {
	case *ast.Ident:
		identifier = value
	case *ast.SelectorExpr:
		identifier = value.Sel
	}
	function, _ := info.Uses[identifier].(*types.Func)
	return function
}

func functionLabel(function *types.Func) string {
	label := function.Pkg().Name() + "."
	if signature, ok := function.Type().(*types.Signature); ok && signature.Recv() != nil {
		label += strings.TrimPrefix(formatReceiverType(signature.Recv().Type()), "*") + "."
	}
	return label + function.Name()
}

// externalTargets lists the repository methods that function, declared
// outside the repository, can call on the arguments of call.
func (c *unfollowedCollector) externalTargets(info *types.Info, call *ast.CallExpr, function *types.Func) []string {
	signature, ok := function.Type().(*types.Signature)
	if !ok {
		return nil
	}
	found := map[string]bool{}
	for index, argument := range call.Args {
		parameter := parameterType(signature, index, call.Ellipsis != token.NoPos)
		if parameter == nil {
			continue
		}
		if _, generic := parameter.(*types.TypeParam); generic {
			continue
		}
		accepted, ok := parameter.Underlying().(*types.Interface)
		value := info.TypeOf(argument)
		if !ok || value == nil {
			continue
		}
		called := []*types.Interface{accepted}
		if accepted.NumMethods() == 0 {
			called = c.calledOnAny(function.Pkg())
		}
		if types.IsInterface(value) {
			name := types.TypeString(value, nil) + " in " + types.TypeString(parameter, nil)
			if accepted.NumMethods() == 0 {
				name = types.TypeString(value, nil) + " in " + function.Pkg().Path()
			}
			if len(c.implementersOf(name, value, called)) > 0 {
				found[name] = true
			}
			continue
		}
		if accepted.NumMethods() > 0 {
			c.methods(value, called, found)
			continue
		}
		name := types.TypeString(value, nil) + " in " + function.Pkg().Path()
		targets, known := c.concrete[name]
		if !known {
			walked := map[string]bool{}
			for _, held := range c.heldTypes(value) {
				c.methods(held, called, walked)
			}
			targets = sortedKeys(walked)
			c.concrete[name] = targets
		}
		for _, target := range targets {
			found[target] = true
		}
	}
	return sortedKeys(found)
}

func parameterType(signature *types.Signature, index int, spread bool) types.Type {
	parameters := signature.Params()
	last := parameters.Len() - 1
	if !signature.Variadic() || index < last {
		if index > last {
			return nil
		}
		return parameters.At(index).Type()
	}
	slice, ok := parameters.At(last).Type().(*types.Slice)
	if !ok || spread {
		return nil
	}
	return slice.Elem()
}

// calledOnAny lists the interfaces a function of pkg may look for in a value
// it receives as any: those pkg declares, those of its direct imports that
// turn a value into data or back (fmt.Stringer, encoding.TextMarshaler), and
// error.
func (c *unfollowedCollector) calledOnAny(pkg *types.Package) []*types.Interface {
	if known, ok := c.protocols[pkg]; ok {
		return known
	}
	errorInterface := types.Universe.Lookup("error").Type().Underlying().(*types.Interface)
	result := []*types.Interface{errorInterface}
	declared := func(from *types.Package, conversionsOnly bool) {
		for _, name := range from.Scope().Names() {
			object, ok := from.Scope().Lookup(name).(*types.TypeName)
			if !ok || !object.Exported() {
				continue
			}
			candidate, ok := object.Type().Underlying().(*types.Interface)
			if named, isNamed := object.Type().(*types.Named); isNamed && named.TypeParams().Len() > 0 {
				ok = false
			}
			if ok && candidate.NumMethods() > 0 && (!conversionsOnly || isConversion(candidate)) {
				result = append(result, candidate)
			}
		}
	}
	declared(pkg, false)
	for _, imported := range pkg.Imports() {
		declared(imported, true)
	}
	c.protocols[pkg] = result
	return result
}

// isConversion reports whether an interface has a single method that returns
// the value in another form (String() string, MarshalText() ([]byte, error))
// or reads it from bytes (UnmarshalText([]byte) error).
func isConversion(candidate *types.Interface) bool {
	if candidate.NumMethods() != 1 {
		return false
	}
	signature, ok := candidate.Method(0).Type().(*types.Signature)
	if !ok {
		return false
	}
	parameters, results := signature.Params(), signature.Results()
	if parameters.Len() == 0 {
		return results.Len() > 0 && !isErrorType(results.At(0).Type())
	}
	return parameters.Len() == 1 && results.Len() == 1 && isErrorType(results.At(0).Type()) &&
		types.Identical(parameters.At(0).Type(), types.NewSlice(types.Typ[types.Byte]))
}

func isErrorType(value types.Type) bool {
	return types.Identical(value, types.Universe.Lookup("error").Type())
}

// implementersOf records under name the methods of every repository type a
// value of the interface type value can hold.
func (c *unfollowedCollector) implementersOf(name string, value types.Type, called []*types.Interface) []string {
	if known, ok := c.implementers[name]; ok {
		return known
	}
	found := map[string]bool{}
	held, _ := value.Underlying().(*types.Interface)
	if c.pointers == nil {
		// The pointer's method set also holds the methods of the value.
		c.pointers = make([]types.Type, len(c.concretes))
		for i, concrete := range c.concretes {
			c.pointers[i] = types.NewPointer(concrete)
		}
	}
	for _, candidate := range c.pointers {
		if held == nil || c.methodSet(candidate).Len() == 0 || !c.named(candidate, held) {
			continue
		}
		for _, wanted := range called {
			if c.named(candidate, wanted) {
				if types.Implements(candidate, held) {
					c.methods(candidate, called, found)
				}
				break
			}
		}
	}
	c.implementers[name] = sortedKeys(found)
	return c.implementers[name]
}

func (c *unfollowedCollector) methodSet(value types.Type) *types.MethodSet {
	set := c.sets[value]
	if set == nil {
		set = types.NewMethodSet(value)
		c.sets[value] = set
	}
	return set
}

// named reports whether value has methods with the names that wanted asks
// for. It rules out most types before their signatures are compared.
func (c *unfollowedCollector) named(value types.Type, wanted *types.Interface) bool {
	set := c.methodSet(value)
	if set.Len() < wanted.NumMethods() {
		return false
	}
	for i := range wanted.NumMethods() {
		if method := wanted.Method(i); set.Lookup(method.Pkg(), method.Name()) == nil {
			return false
		}
	}
	return true
}

// methods adds the repository methods with which value satisfies each of the
// called interfaces.
func (c *unfollowedCollector) methods(value types.Type, called []*types.Interface, found map[string]bool) {
	set := c.methodSet(value)
	for _, candidate := range called {
		if !c.named(value, candidate) || !types.Implements(value, candidate) {
			continue
		}
		for i := range candidate.NumMethods() {
			method := candidate.Method(i)
			if selection := set.Lookup(method.Pkg(), method.Name()); selection != nil {
				c.addMethod(selection, found)
			}
		}
	}
}

func (c *unfollowedCollector) addMethod(selection *types.Selection, found map[string]bool) {
	function, ok := selection.Obj().(*types.Func)
	if !ok {
		return
	}
	if id := c.symbolID(typesFunctionSymbolID(function.Origin())); id != "" {
		found[id] = true
	}
}

// heldTypes lists value and the types reachable from it through pointers,
// containers and exported struct fields: what a function taking any can walk.
// Fields of types declared outside the repository are left out.
func (c *unfollowedCollector) heldTypes(value types.Type) []types.Type {
	var held []types.Type
	seen := map[types.Type]bool{}
	var walk func(types.Type)
	walk = func(current types.Type) {
		if seen[current] {
			return
		}
		seen[current] = true
		held = append(held, current)
		switch underlying := current.Underlying().(type) {
		case *types.Pointer:
			walk(underlying.Elem())
		case *types.Slice:
			walk(underlying.Elem())
		case *types.Array:
			walk(underlying.Elem())
		case *types.Map:
			walk(underlying.Key())
			walk(underlying.Elem())
		case *types.Struct:
			if named, ok := current.(*types.Named); ok && (named.Obj().Pkg() == nil || !c.inRepository(named.Obj().Pkg())) {
				return
			}
			for i := range underlying.NumFields() {
				if field := underlying.Field(i); field.Exported() {
					walk(field.Type())
				}
			}
		}
	}
	walk(value)
	return held
}

// reflectedCall describes a call of Method or MethodByName of reflect.Value
// or reflect.Type. The Type forms only describe a method, so they count when
// the method's Func is used in the same function.
func (c *unfollowedCollector) reflectedCall(info *types.Info, body ast.Node, call *ast.CallExpr, function *types.Func) (graph.UnfollowedCall, bool) {
	signature, _ := function.Type().(*types.Signature)
	if signature == nil || signature.Recv() == nil || len(call.Args) != 1 || function.Name() != "Method" && function.Name() != "MethodByName" {
		return graph.UnfollowedCall{}, false
	}
	if formatReceiverType(signature.Recv().Type()) != "Value" && !usesMethodFunc(info, body) {
		return graph.UnfollowedCall{}, false
	}
	record := graph.UnfollowedCall{Kind: graph.UnfollowedReflection, Detail: functionLabel(function)}
	if function.Name() == "MethodByName" {
		if value := info.Types[call.Args[0]].Value; value != nil && value.Kind() == constant.String {
			record.Method = constant.StringVal(value)
		}
	}
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return record, false
	}
	reflected := reflectedType(info, body, selector.X, 0)
	if reflected == nil || types.IsInterface(reflected) {
		record.AnyMethod = true
		return record, true
	}
	found := map[string]bool{}
	set := types.NewMethodSet(reflected)
	for i := range set.Len() {
		if name := set.At(i).Obj().Name(); ast.IsExported(name) && (record.Method == "" || record.Method == name) {
			c.addMethod(set.At(i), found)
		}
	}
	record.Targets = sortedKeys(found)
	return record, len(record.Targets) > 0
}

func usesMethodFunc(info *types.Info, body ast.Node) bool {
	used := false
	ast.Inspect(body, func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "Func" {
			if field, ok := info.Uses[selector.Sel].(*types.Var); ok && field.Pkg() != nil && field.Pkg().Path() == "reflect" {
				used = true
			}
		}
		return !used
	})
	return used
}

// maxReflectedSteps bounds the chain of local variables reflectedType reads.
const maxReflectedSteps = 8

// reflectedType is the static type behind a reflect.Value or reflect.Type
// expression built from reflect.ValueOf or reflect.TypeOf in the same
// function, or nil when it is not known.
func reflectedType(info *types.Info, body ast.Node, expression ast.Expr, steps int) types.Type {
	if steps > maxReflectedSteps {
		return nil
	}
	switch value := ast.Unparen(expression).(type) {
	case *ast.Ident:
		if assigned := onlyAssignment(info, body, info.Uses[value]); assigned != nil {
			return reflectedType(info, body, assigned, steps+1)
		}
	case *ast.CallExpr:
		function := calledFunction(info, value)
		if function == nil || function.Pkg() == nil || function.Pkg().Path() != "reflect" {
			return nil
		}
		switch function.Name() {
		case "ValueOf", "TypeOf":
			if len(value.Args) == 1 {
				return info.TypeOf(value.Args[0])
			}
		case "Elem":
			if selector, ok := ast.Unparen(value.Fun).(*ast.SelectorExpr); ok {
				if pointer, ok := reflectedType(info, body, selector.X, steps+1).(*types.Pointer); ok {
					return pointer.Elem()
				}
			}
		}
	}
	return nil
}

// onlyAssignment returns the value of a local variable assigned exactly once.
func onlyAssignment(info *types.Info, body ast.Node, object types.Object) ast.Expr {
	if object == nil {
		return nil
	}
	var assigned ast.Expr
	count := 0
	ast.Inspect(body, func(node ast.Node) bool {
		assignment, ok := node.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for index, left := range assignment.Lhs {
			identifier, ok := left.(*ast.Ident)
			if !ok || info.Defs[identifier] != object && info.Uses[identifier] != object {
				continue
			}
			count++
			if len(assignment.Lhs) == len(assignment.Rhs) {
				assigned = assignment.Rhs[index]
			}
		}
		return true
	})
	if count != 1 {
		return nil
	}
	return assigned
}
