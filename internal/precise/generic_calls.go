package precise

import (
	"go/ast"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/ozgurcd/gograph/internal/graph"
)

// genericCalls finds the methods a call in generic code can reach. The call
// graph passes see only the instantiations that production code runs, so a
// call through a type parameter would keep the methods of those alone. This
// one starts from every instantiation written in the loaded packages, tests
// included, and follows generic code that instantiates other generic code.
type genericCalls struct {
	context *types.Context
	files   *sourceFiles
	symbols map[string]bool
	// methods holds the repository method symbols by name.
	methods map[string][]string
	// genericMethods are the methods declared on generic types.
	genericMethods map[string]bool
	// parameters tells which declaration a type parameter belongs to.
	parameters map[*types.TypeParam]typeParameter
	// arguments lists the type arguments each declaration is used with, by
	// symbol ID, so that a package and its test variant share them.
	arguments map[string]*argumentLists
	// open holds, by declaration, the types and functions its code
	// instantiates with its own type parameters.
	open map[string][]instantiation
	// receivers lists pointers to the types with a method, by method name.
	receivers map[string][]types.Type
	received  *argumentLists // generic types already in receivers
	pending   []declaredArguments
	resolved  map[types.Type]map[string]callTargets
	held      map[types.Type][]types.Type // by interface
	// complete is false when a package did not load, so that instantiations
	// may be missing.
	complete bool

	sites    map[testCallSite]*genericSite                   // in production code
	declared map[string]map[declaredInterface][]*genericSite // sites by the import path that declares the interface
	reports  []genericReport
	external []genericReport
}

// methodCall is a call of method on a value of type receiver, a type
// parameter or an interface.
type methodCall struct {
	receiver types.Type
	method   *types.Func
}

// genericReport is a record whose targets depend on all instantiations.
type genericReport struct {
	record graph.UnfollowedCall
	calls  []methodCall
}

type typeParameter struct {
	declaration string
	index       int
}

// instantiation is a generic type or function with its type arguments.
type instantiation struct {
	declaration string
	arguments   []types.Type
	named       *types.Named // nil for a function
}

type declaredArguments struct {
	declaration string
	arguments   []types.Type
}

// callTargets are the repository methods a call may reach. known is false
// when there may be others.
type callTargets struct {
	ids   []string
	known bool
}

// argumentLists is a set of type argument lists.
type argumentLists struct {
	all    [][]types.Type
	byText map[string][]int
}

func (lists *argumentLists) add(arguments []types.Type) bool {
	text := strings.Builder{}
	for _, argument := range arguments {
		text.WriteString(types.TypeString(argument, nil))
		text.WriteByte(0)
	}
	if lists.byText == nil {
		lists.byText = map[string][]int{}
	}
	// Types declared in two functions, or in a package and its test variant,
	// have the same text.
	for _, index := range lists.byText[text.String()] {
		same := true
		for i, argument := range arguments {
			same = same && types.Identical(argument, lists.all[index][i])
		}
		if same {
			return false
		}
	}
	lists.byText[text.String()] = append(lists.byText[text.String()], len(lists.all))
	lists.all = append(lists.all, arguments)
	return true
}

// maxTypeNesting bounds instantiations that grow without end, as a method of
// Box[T] that returns a Box[Box[T]] does. Deeper ones have the same methods.
const maxTypeNesting = 8

func newGenericCalls(g *graph.Graph, files *sourceFiles, symbols map[string]bool) *genericCalls {
	calls := &genericCalls{
		context: types.NewContext(), files: files, symbols: symbols, methods: map[string][]string{},
		genericMethods: map[string]bool{}, parameters: map[*types.TypeParam]typeParameter{}, arguments: map[string]*argumentLists{},
		open: map[string][]instantiation{}, receivers: map[string][]types.Type{}, received: &argumentLists{},
		resolved: map[types.Type]map[string]callTargets{}, held: map[types.Type][]types.Type{}, sites: map[testCallSite]*genericSite{},
		declared: map[string]map[declaredInterface][]*genericSite{},
	}
	for _, symbol := range g.Symbols {
		if symbol.Kind == graph.KindMethod {
			calls.methods[symbol.Name] = append(calls.methods[symbol.Name], symbol.ID)
		}
	}
	return calls
}

// add records what pkg declares, instantiates and calls. The targets of the
// calls are looked up by settle, when every package has been added.
func (calls *genericCalls) add(pkg *packages.Package) {
	if pkg.Types == nil || pkg.TypesInfo == nil {
		return
	}
	calls.declarations(pkg)
	calls.instantiations(pkg)
	if pkg.PkgPath == pkg.ForTest {
		calls.variant(pkg.Types)
	}
	for _, file := range pkg.Syntax {
		if rel, selected := calls.files.graphPath(pkg, file); selected {
			for _, declaration := range file.Decls {
				calls.declaration(pkg, declaration, filepath.Clean(rel))
			}
		}
	}
}

// instantiateAll follows the generic code that instantiates other generic
// code. complete is false when a package did not load.
func (calls *genericCalls) instantiateAll(complete bool) {
	calls.complete = complete
	for len(calls.pending) > 0 {
		next := calls.pending[len(calls.pending)-1]
		calls.pending = calls.pending[:len(calls.pending)-1]
		for _, inner := range calls.open[next.declaration] {
			calls.substitutions(inner.arguments, &next, func(replace typeSubstitution) {
				calls.instantiate(inner, replace)
			})
		}
	}
}

// declarations records the type parameters of pkg and its package-level types.
func (calls *genericCalls) declarations(pkg *packages.Package) {
	own := func(declaration string, list *types.TypeParamList) {
		for index := range list.Len() {
			calls.parameters[list.At(index)] = typeParameter{declaration, index}
		}
	}
	for _, object := range pkg.TypesInfo.Defs {
		switch value := object.(type) {
		case *types.Func:
			signature, ok := value.Type().(*types.Signature)
			if !ok {
				continue
			}
			own(typesFunctionSymbolID(value), signature.TypeParams())
			if receiver := signature.Recv(); receiver != nil && signature.RecvTypeParams().Len() > 0 {
				if named := namedReceiverType(receiver.Type()); named != nil {
					own(typeObjectID(named.Obj()), signature.RecvTypeParams())
				}
			}
		case *types.TypeName:
			switch declared := value.Type().(type) {
			case *types.Alias:
				own(typeObjectID(value), declared.TypeParams())
			case *types.Named:
				if value.IsAlias() {
					continue
				}
				own(typeObjectID(value), declared.TypeParams())
				if declared.TypeParams().Len() == 0 {
					if value.Parent() == pkg.Types.Scope() && !types.IsInterface(declared) {
						calls.receiver(declared)
					}
					continue
				}
				for index := range declared.NumMethods() {
					calls.genericMethods[calls.symbolID(declared.Method(index))] = true
				}
			}
		}
	}
}

// receiver lists the methods of a type that an interface can hold.
func (calls *genericCalls) receiver(named *types.Named) {
	pointer := types.NewPointer(named)
	set := types.NewMethodSet(pointer)
	for index := range set.Len() {
		name := set.At(index).Obj().Name()
		if len(calls.methods[name]) > 0 {
			calls.receivers[name] = append(calls.receivers[name], pointer)
		}
	}
}

func (calls *genericCalls) instantiations(pkg *packages.Package) {
	for identifier, instance := range pkg.TypesInfo.Instances {
		function, ok := pkg.TypesInfo.Uses[identifier].(*types.Func)
		if !ok {
			calls.mention(instance.Type)
			continue
		}
		arguments := make([]types.Type, instance.TypeArgs.Len())
		for index := range arguments {
			arguments[index] = instance.TypeArgs.At(index)
			calls.mention(arguments[index])
		}
		calls.record(instantiation{declaration: typesFunctionSymbolID(function.Origin()), arguments: arguments})
	}
}

// mention records the instantiated types that value is made of.
func (calls *genericCalls) mention(value types.Type) {
	eachType(value, func(part types.Type) {
		if named, ok := part.(*types.Named); ok && named.TypeArgs().Len() > 0 {
			calls.record(instantiationOf(named))
		}
	})
}

func instantiationOf(named *types.Named) instantiation {
	arguments := make([]types.Type, named.TypeArgs().Len())
	for index := range arguments {
		arguments[index] = named.TypeArgs().At(index)
	}
	return instantiation{declaration: typeObjectID(named.Origin().Obj()), arguments: arguments, named: named}
}

func (calls *genericCalls) record(used instantiation) {
	owners := map[string]bool{}
	for _, parameter := range freeParameters(used.arguments...) {
		owners[calls.parameters[parameter].declaration] = true
	}
	for owner := range owners {
		calls.open[owner] = append(calls.open[owner], used)
	}
	if len(owners) > 0 {
		return
	}
	for _, argument := range used.arguments {
		if typeNesting(argument) > maxTypeNesting {
			return
		}
	}
	known := calls.arguments[used.declaration]
	if known == nil {
		known = &argumentLists{}
		calls.arguments[used.declaration] = known
	}
	if known.add(used.arguments) {
		calls.pending = append(calls.pending, declaredArguments{used.declaration, used.arguments})
	}
	if used.named != nil && !types.IsInterface(used.named) && calls.received.add([]types.Type{used.named}) {
		calls.receiver(used.named)
	}
}

// instantiate records an instantiation written in generic code for one set of
// type arguments of that code.
func (calls *genericCalls) instantiate(open instantiation, replace typeSubstitution) {
	if open.named != nil {
		calls.mention(calls.replaced(open.named, replace))
		return
	}
	closed := instantiation{declaration: open.declaration, arguments: make([]types.Type, len(open.arguments))}
	for index, argument := range open.arguments {
		closed.arguments[index] = calls.replaced(argument, replace)
		calls.mention(closed.arguments[index])
	}
	if len(freeParameters(closed.arguments...)) == 0 {
		calls.record(closed)
	}
}

// substitutions calls visit with every known set of type arguments for the
// type parameters in values. fixed, if any, stands for all those of its
// declaration.
func (calls *genericCalls) substitutions(values []types.Type, fixed *declaredArguments, visit func(typeSubstitution)) {
	parameters := freeParameters(values...)
	var declarations []string
	seen := map[string]bool{}
	for _, parameter := range parameters {
		if declaration := calls.parameters[parameter].declaration; !seen[declaration] {
			seen[declaration] = true
			declarations = append(declarations, declaration)
		}
	}
	replace := typeSubstitution{}
	var choose func(int)
	choose = func(position int) {
		if position == len(declarations) {
			visit(replace)
			return
		}
		declaration := declarations[position]
		var lists [][]types.Type
		if fixed != nil && fixed.declaration == declaration {
			lists = [][]types.Type{fixed.arguments}
		} else if known := calls.arguments[declaration]; known != nil {
			lists = known.all
		}
		for _, arguments := range lists {
			for _, parameter := range parameters {
				if owner := calls.parameters[parameter]; owner.declaration == declaration && owner.index < len(arguments) {
					replace[parameter] = arguments[owner.index]
				}
			}
			choose(position + 1)
		}
	}
	choose(0)
}

// symbolID is the graph's ID of a method or function, or "". An external test
// package shares the import path of the package it tests there.
func (calls *genericCalls) symbolID(function *types.Func) string {
	id := typesFunctionSymbolID(function.Origin())
	if calls.symbols[id] {
		return id
	}
	if path, name, ok := strings.Cut(id, "_test::"); ok && calls.symbols[path+"::"+name] {
		return path + "::" + name
	}
	return ""
}

// targets lists the repository methods that a call of method on a value of
// type receiver, a type parameter or an interface, may reach.
func (calls *genericCalls) targets(receiver types.Type, method *types.Func) callTargets {
	if known, ok := calls.resolved[receiver][method.Id()]; ok {
		return known
	}
	found := map[string]bool{}
	if len(calls.methods[method.Name()]) > 0 {
		if len(freeParameters(receiver)) == 0 {
			calls.methodsOf(receiver, method, found, map[types.Type]bool{})
		} else {
			// Code that nothing instantiates does not run and has no target.
			seen := &argumentLists{}
			calls.substitutions([]types.Type{receiver}, nil, func(replace typeSubstitution) {
				if actual := calls.replaced(receiver, replace); seen.add([]types.Type{actual}) {
					calls.methodsOf(actual, method, found, map[types.Type]bool{})
				}
			})
		}
	}
	result := callTargets{ids: sortedKeys(found), known: calls.complete}
	if calls.resolved[receiver] == nil {
		calls.resolved[receiver] = map[string]callTargets{}
	}
	calls.resolved[receiver][method.Id()] = result
	return result
}

// methodsOf adds the method that a value of the static type receiver has, or
// those of every type it can hold when it is an interface. entered holds the
// interfaces already looked at.
func (calls *genericCalls) methodsOf(receiver types.Type, method *types.Func, found map[string]bool, entered map[types.Type]bool) {
	if held, ok := receiver.Underlying().(*types.Interface); ok {
		// A wrapper can embed the interface it implements.
		if entered[receiver] {
			return
		}
		entered[receiver] = true
		for _, candidate := range calls.holding(receiver, held) {
			calls.lookup(candidate, method, found, entered)
		}
		return
	}
	calls.lookup(receiver, method, found, entered)
}

// holding lists the types that the interface receiver can hold. At least one
// of its methods has the name of a repository method. The type has them all,
// so those listed for the rarest name are enough.
func (calls *genericCalls) holding(receiver types.Type, held *types.Interface) []types.Type {
	if known, ok := calls.held[receiver]; ok {
		return known
	}
	var candidates []types.Type
	first := true
	for index := range held.NumMethods() {
		name := held.Method(index).Name()
		if len(calls.methods[name]) == 0 {
			continue // receivers does not list it
		}
		if first || len(calls.receivers[name]) < len(candidates) {
			candidates, first = calls.receivers[name], false
		}
	}
	var holding []types.Type
	for _, candidate := range candidates {
		if types.Implements(candidate, held) {
			holding = append(holding, candidate)
		}
	}
	calls.held[receiver] = holding
	return holding
}

func (calls *genericCalls) lookup(receiver types.Type, method *types.Func, found map[string]bool, entered map[types.Type]bool) {
	object, _, _ := types.LookupFieldOrMethod(receiver, true, method.Pkg(), method.Name())
	function, ok := object.(*types.Func)
	if !ok {
		return
	}
	if signature, ok := function.Type().(*types.Signature); ok && signature.Recv() != nil && types.IsInterface(signature.Recv().Type()) {
		// The method of an interface embedded in a struct.
		if !types.Identical(signature.Recv().Type(), receiver) {
			calls.methodsOf(signature.Recv().Type(), function, found, entered)
		}
		return
	}
	if id := calls.symbolID(function); id != "" {
		found[id] = true
	}
}

// mayReach reports whether a call of method through receiver, as
// dynamicReceiver returns them, can depend on the types of the repository.
func (calls *genericCalls) mayReach(receiver types.Type, method *types.Func) bool {
	return len(calls.methods[method.Name()]) > 0 || len(freeParameters(receiver)) > 0
}

// dynamicReceiver is the type parameter or interface that a selector takes
// its method from, or nil when the method is declared on a concrete type.
func dynamicReceiver(info *types.Info, expression ast.Expr) (types.Type, *types.Func) {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok {
		return nil, nil
	}
	method, ok := info.Uses[selector.Sel].(*types.Func)
	if !ok || interfaceOfMethodValue(info, selector, method) == nil {
		return nil, nil
	}
	if selection := info.Selections[selector]; selection != nil && types.IsInterface(selection.Recv()) {
		return selection.Recv(), method
	}
	return method.Type().(*types.Signature).Recv().Type(), method
}

// testTargets corrects the targets found for a call in a test file.
func (calls *genericCalls) testTargets(receiver types.Type, method *types.Func, targets []typedTestTarget) []typedTestTarget {
	if receiver == nil {
		return targets
	}
	possible := calls.targets(receiver, method)
	dependent := len(freeParameters(receiver)) > 0
	for _, target := range targets {
		if !dependent && target.resolution != graph.CallResolutionCHA {
			return targets // the type held is known
		}
	}
	ids := map[string]bool{}
	for _, id := range possible.ids {
		ids[id] = true
	}
	for _, target := range targets {
		if target.id != "" && !dependent && !calls.genericMethods[target.id] {
			ids[target.id] = true
		}
	}
	if len(ids) == 0 {
		if dependent { // settle reports it when that may be wrong
			return []typedTestTarget{{resolution: graph.CallResolutionFuncValue}}
		}
		return targets
	}
	corrected := make([]typedTestTarget, 0, len(ids))
	for _, id := range sortedKeys(ids) {
		corrected = append(corrected, typedTestTarget{id: id, resolution: graph.CallResolutionCHA})
	}
	return corrected
}

// genericSite is what types say about one call in production code.
type genericSite struct {
	// dynamic is set for a call through a type parameter or an interface,
	// dependent when its receiver type uses a type parameter.
	dynamic, dependent bool
	calls              []methodCall
	targets            map[string]bool
	function           string // the declared function called otherwise
	value              bool   // the call is of a function value
	known              bool
}

// settle corrects the production calls whose targets depend on type
// arguments, and records those it cannot resolve.
func (calls *genericCalls) settle(g *graph.Graph) {
	var unresolved []graph.UnfollowedCall
	add := func(record graph.UnfollowedCall, targets []string) {
		if len(targets) > 0 {
			record.Targets = targets
			unresolved = append(unresolved, record)
		}
	}
	if !calls.complete {
		for _, report := range calls.reports {
			add(report.record, calls.fitting(report.calls[0].receiver, report.calls[0].method))
		}
	}
	for _, report := range calls.external {
		found := map[string]bool{}
		for _, call := range report.calls {
			for _, id := range calls.targets(call.receiver, call.method).ids {
				found[id] = true
			}
		}
		add(report.record, sortedKeys(found))
	}
	for _, site := range calls.sites {
		if !site.dynamic {
			continue
		}
		site.known = calls.complete
		site.targets = map[string]bool{}
		for _, call := range site.calls {
			for _, id := range calls.targets(call.receiver, call.method).ids {
				site.targets[id] = true
			}
		}
	}
	calls.apply(g, calls.sites)
	addUnfollowedCalls(g, unresolved)
}

func (calls *genericCalls) declaration(pkg *packages.Package, declaration ast.Decl, rel string) {
	sites := calls.sites
	info := pkg.TypesInfo
	caller, generic := "", false
	if function, ok := declaration.(*ast.FuncDecl); ok {
		if object, ok := info.Defs[function.Name].(*types.Func); ok {
			caller = calls.symbolID(object)
			signature := object.Type().(*types.Signature)
			generic = signature.TypeParams().Len() > 0 || signature.RecvTypeParams().Len() > 0
		}
	}
	ast.Inspect(declaration, func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok && generic && caller != "" {
			receiver, method := dynamicReceiver(info, selector)
			if receiver != nil && len(freeParameters(receiver)) > 0 {
				calls.reports = append(calls.reports, genericReport{graph.UnfollowedCall{
					Kind: graph.UnfollowedGeneric, CallerSymbolID: caller, File: rel, Line: pkg.Fset.Position(selector.Sel.Pos()).Line,
					Method: method.Name(), Detail: types.TypeString(receiver, types.RelativeTo(pkg.Types)),
				}, []methodCall{{receiver, method}}})
			}
		}
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if caller != "" {
			if required, label := calls.outsideGeneric(info, call); len(required) > 0 {
				calls.external = append(calls.external, genericReport{graph.UnfollowedCall{
					Kind: graph.UnfollowedExternal, CallerSymbolID: caller, File: rel, Line: pkg.Fset.Position(call.Lparen).Line, Detail: label,
				}, required})
			}
		}
		if strings.HasSuffix(filepath.ToSlash(rel), "_test.go") {
			return true // resolveTestFileCalls settles it
		}
		position := pkg.Fset.Position(call.Lparen)
		key := testCallSite{file: rel, line: position.Line, column: position.Column}
		found := genericSite{known: true}
		if receiver, method := dynamicReceiver(info, call.Fun); receiver != nil {
			if !calls.mayReach(receiver, method) {
				return true
			}
			found.dynamic, found.dependent = true, len(freeParameters(receiver)) > 0
			found.calls = []methodCall{{receiver, method}}
		} else if !generic {
			return true
		} else if function := calledFunction(info, call); function != nil {
			if found.function = calls.symbolID(function); found.function == "" {
				found.function = typesFunctionSymbolID(function.Origin())
			}
		} else if value, ok := info.Types[call.Fun]; ok && value.IsValue() {
			found.value = true
		} else {
			return true
		}
		site := sites[key]
		if site == nil {
			site = &found
			sites[key] = site
		} else {
			// The package and its test variant hold the same file.
			for _, call := range found.calls {
				if !slices.Contains(site.calls, call) {
					site.calls = append(site.calls, call)
				}
			}
		}
		if pkg.ForTest == "" && found.dynamic {
			if name := declaredHere(found.calls[0].receiver, pkg.Types); name != "" {
				declared := calls.declared[pkg.PkgPath]
				if declared == nil {
					declared = map[declaredInterface][]*genericSite{}
					calls.declared[pkg.PkgPath] = declared
				}
				at := declaredInterface{name, found.calls[0].method}
				declared[at] = append(declared[at], site)
			}
		}
		return true
	})
}

// declaredInterface is a method called on an interface type that a package
// declares under name.
type declaredInterface struct {
	name   string
	method *types.Func
}

// declaredHere is the name of a type without type arguments that pkg
// declares, or "".
func declaredHere(value types.Type, pkg *types.Package) string {
	named, ok := value.(*types.Named)
	if !ok || named.TypeArgs().Len() > 0 || named.TypeParams().Len() > 0 || named.Obj().Parent() != pkg.Scope() {
		return ""
	}
	return named.Obj().Name()
}

// variant adds to the interface calls of a package the same calls on the
// types of its test variant pkg, which tests may implement.
func (calls *genericCalls) variant(pkg *types.Package) {
	for declared, sites := range calls.declared[pkg.Path()] {
		object, ok := pkg.Scope().Lookup(declared.name).(*types.TypeName)
		if !ok {
			continue
		}
		selected, _, _ := types.LookupFieldOrMethod(object.Type(), false, pkg, declared.method.Name())
		method, ok := selected.(*types.Func)
		if !ok {
			continue
		}
		for _, site := range sites {
			if call := (methodCall{object.Type(), method}); !slices.Contains(site.calls, call) {
				site.calls = append(site.calls, call)
			}
		}
	}
}

// fitting lists the repository methods that may be the unknown target of a
// call: those with the name of method whose receiver, when that can be told,
// has the other methods of the type parameter's constraint as well.
func (calls *genericCalls) fitting(receiver types.Type, method *types.Func) []string {
	constraint, _ := receiver.Underlying().(*types.Interface)
	if constraint == nil {
		return calls.methods[method.Name()]
	}
	found := map[string]bool{}
	for _, candidate := range calls.receivers[method.Name()] {
		fits := true
		for index := range constraint.NumMethods() {
			wanted := constraint.Method(index)
			object, _, _ := types.LookupFieldOrMethod(candidate, true, wanted.Pkg(), wanted.Name())
			has, ok := object.(*types.Func)
			fits = fits && ok && (len(freeParameters(wanted.Type())) > 0 || types.Identical(has.Type(), wanted.Type()))
		}
		if fits {
			calls.lookup(candidate, method, found, map[types.Type]bool{})
		}
	}
	for _, id := range calls.methods[method.Name()] {
		if calls.genericMethods[id] {
			found[id] = true // its instantiations are not all known
		}
	}
	return sortedKeys(found)
}

// outsideGeneric lists the method calls that a generic function, or a
// method of a generic type, declared outside the repository can make because
// a constraint requires them of a type argument.
func (calls *genericCalls) outsideGeneric(info *types.Info, call *ast.CallExpr) ([]methodCall, string) {
	function := calledFunction(info, call)
	if function == nil || function.Pkg() == nil || calls.symbolID(function) != "" {
		return nil, ""
	}
	signature, ok := function.Origin().Type().(*types.Signature)
	if !ok {
		return nil, ""
	}
	var possible []methodCall
	required := func(parameters *types.TypeParamList, arguments *types.TypeList) {
		for index := range min(parameters.Len(), arguments.Len()) {
			constraint, _ := parameters.At(index).Constraint().Underlying().(*types.Interface)
			for number := range constraint.NumMethods() {
				if method := constraint.Method(number); len(calls.methods[method.Name()]) > 0 {
					possible = append(possible, methodCall{arguments.At(index), method})
				}
			}
		}
	}
	if signature.TypeParams().Len() > 0 {
		ast.Inspect(call.Fun, func(node ast.Node) bool {
			if identifier, ok := node.(*ast.Ident); ok && info.Uses[identifier] == types.Object(function) {
				required(signature.TypeParams(), info.Instances[identifier].TypeArgs)
			}
			return true
		})
	}
	if actual, ok := function.Type().(*types.Signature); ok && actual.Recv() != nil {
		if named := namedReceiverType(actual.Recv().Type()); named != nil && named.TypeArgs().Len() > 0 {
			required(named.Origin().TypeParams(), named.TypeArgs())
		}
	}
	return possible, functionLabel(function)
}

// apply rewrites the production call edges at the sites. An edge that types
// resolved for certain is kept unless its target depends on type arguments.
func (calls *genericCalls) apply(g *graph.Graph, sites map[testCallSite]*genericSite) {
	at := map[testCallSite][]int{}
	for index, call := range g.Calls {
		if call.Synthetic || call.FunctionValue {
			continue
		}
		key := testCallSite{file: filepath.Clean(call.File), line: call.Line, column: call.Column}
		if sites[key] != nil {
			at[key] = append(at[key], index)
		}
	}
	var further []graph.CallEdge
	dropped := map[int]bool{}
	for key, indices := range at {
		edges, changed := calls.edges(g, indices, sites[key])
		if !changed {
			continue
		}
		for position, index := range indices {
			if position < len(edges) {
				g.Calls[index] = edges[position]
			} else {
				dropped[index] = true
			}
		}
		further = append(further, edges[min(len(edges), len(indices)):]...)
	}
	if len(dropped) > 0 {
		kept := g.Calls[:0]
		for index, call := range g.Calls {
			if !dropped[index] {
				kept = append(kept, call)
			}
		}
		clear(g.Calls[len(kept):])
		g.Calls = kept
	}
	g.Calls = append(g.Calls, further...)
}

func (calls *genericCalls) edges(g *graph.Graph, indices []int, site *genericSite) ([]graph.CallEdge, bool) {
	prototype := g.Calls[indices[0]]
	current := map[string]bool{}
	unresolved, possible := false, true
	for _, index := range indices {
		call := g.Calls[index]
		if !call.Precise {
			prototype = call
		}
		if call.CalleeSymbolID != "" {
			current[call.CalleeSymbolID] = true
		}
		unresolved = unresolved || call.CalleeSymbolID == "" && call.Resolution == ""
		possible = possible && (call.Resolution == "" || call.Resolution == graph.CallResolutionCHA)
	}
	edge := func(id string, resolution graph.CallResolution) []graph.CallEdge {
		prototype.CalleeSymbolID, prototype.Resolution, prototype.Precise = id, resolution, false
		return []graph.CallEdge{prototype}
	}
	if !site.dynamic {
		if !unresolved || len(indices) != 1 {
			return nil, false
		}
		if site.value {
			return edge("", graph.CallResolutionFuncValue), true
		}
		return edge(site.function, graph.CallResolutionStatic), site.function != ""
	}
	if !site.dependent && !possible {
		return nil, false
	}
	ids := map[string]bool{}
	for id := range site.targets {
		ids[id] = true
	}
	for id := range current {
		if !site.known || !site.dependent && !calls.genericMethods[id] {
			ids[id] = true
		}
	}
	if len(ids) == 0 {
		if site.dependent {
			return edge("", graph.CallResolutionFuncValue), true
		}
		return nil, false
	}
	same := !site.dependent && len(ids) == len(current)
	for id := range ids {
		same = same && current[id]
	}
	if same {
		return nil, false
	}
	var edges []graph.CallEdge
	for position, id := range sortedKeys(ids) {
		edges = append(edges, edge(id, graph.CallResolutionCHA)...)
		edges[position].Precise = position > 0
	}
	return edges, true
}
