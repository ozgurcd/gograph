package precise

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"iter"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/buildctx"
	"github.com/ozgurcd/gograph/internal/graph"
	"golang.org/x/tools/go/packages"
)

type typedTestTarget struct {
	id         string
	resolution graph.CallResolution
}

type testCallSite struct {
	file         string
	line, column int
}

// enrichTypedTestCalls is deliberately separate from the production CHA/SSA
// pass. Test packages are useful for attributing coverage, but a broken test
// package must not turn an otherwise complete production graph into a precise
// fallback. Successful packages enrich exact and bounded-possible test call
// targets; omitted or ill-typed tests leave their parser edges unresolved and
// produce typed_partial capability metadata.
func enrichTypedTestCalls(ctx context.Context, absRoot string, g *graph.Graph, config buildctx.Config, flags []string, load *preciseLoad, collector *packageCollector, templates *templateFacts, options Options) (graph.TestCallResolutionMode, error) {
	if err := ctx.Err(); err != nil {
		return graph.TestCallResolutionPartial, err
	}
	if g == nil {
		return graph.TestCallResolutionPartial, fmt.Errorf("cannot resolve test calls in a nil graph")
	}
	if load.all == nil {
		var err error
		load, err = listPrecisePackages(ctx, absRoot, g, config, flags, true)
		if ctx.Err() != nil {
			return graph.TestCallResolutionPartial, ctx.Err()
		}
		if err != nil {
			return graph.TestCallResolutionPartial, fmt.Errorf("load test packages: %w", err)
		}
		// These packages have types of their own.
		collector = newPackageCollector(g, collector.fields, collector.facts.wanted)
	} else {
		load.loader.settled = collector.settled
	}
	loaded := load.all

	calls := newTestCalls(g, collector, absRoot, loaded)
	unfollowed := newUnfollowedCollector(collector.files, collector.symbols, calls.interfaces.repository, true)
	pending := templates.testReader(loaded, g, absRoot)
	var problems []string
	problemSeen := make(map[string]struct{})
	wellTyped := true
	var production *setAside[graph.CallEdge]
	if options.LowMemory {
		// Nothing needs the calls before all packages are collected.
		production = setAsideRecords(g.Calls, true)
		defer production.close()
		g.Calls = nil
	}
	load.loader.stream(importsFirst(collector.uncollected(loaded)), options.window(), func(pkg *packages.Package) {
		for part := range load.loader.parts(pkg) {
			together(
				func() { calls.add(part) },
				func() { collector.facts.add(part) },
				func() { collector.generics.add(part) },
				func() { collector.fields.add(part) },
				func() { unfollowed.add(part) },
			)
			if !pending.keeps(pkg, part) {
				releasePart(part)
			}
		}
		for _, pkgErr := range pkg.Errors {
			message := strings.Join(strings.Fields(pkgErr.Msg), " ")
			if message == "" {
				message = "unknown package error"
			}
			problem := pkg.PkgPath + ": " + message
			if _, exists := problemSeen[problem]; !exists {
				problemSeen[problem] = struct{}{}
				problems = append(problems, problem)
			}
		}
		wellTyped = wellTyped && len(pkg.Errors) == 0
	})
	if err := ctx.Err(); err != nil {
		return graph.TestCallResolutionPartial, err
	}
	selectedTests := make(map[string]struct{})
	for _, file := range g.Files {
		if strings.HasSuffix(filepath.ToSlash(file.Path), "_test.go") {
			selectedTests[filepath.Clean(file.Path)] = struct{}{}
			wellTyped = wellTyped && calls.seen[filepath.Clean(file.Path)]
		}
	}
	seenTests := calls.seen
	collector.generics.instantiateAll(wellTyped)
	if err := calls.apply(g, production, options.original, collector.generics); err != nil {
		return graph.TestCallResolutionPartial, fmt.Errorf("%w: %w", errRecordsLost, err)
	}
	calls.resolved, calls.pending = nil, nil
	collector.facts.apply(g, &interfaceImplementers{loaded: loaded, symbols: collector.symbols, generics: collector.generics})
	collector.generics.settle(g)
	pending.read()
	unfollowed.apply(loaded, g)

	for testFile := range selectedTests {
		if !seenTests[testFile] {
			problems = append(problems, "test package loading omitted "+testFile)
		}
	}
	if len(problems) == 0 {
		return graph.TestCallResolutionTyped, nil
	}
	sort.Strings(problems)
	const limit = 3
	details := problems
	if len(details) > limit {
		details = details[:limit]
	}
	message := strings.Join(details, "; ")
	if remaining := len(problems) - len(details); remaining > 0 {
		message += fmt.Sprintf("; and %d more", remaining)
	}
	return graph.TestCallResolutionPartial, fmt.Errorf("typed test call resolution reported %d problem(s): %s", len(problems), message)
}

// testCalls finds the targets of the calls in test files.
type testCalls struct {
	root       string
	symbols    map[string]bool
	names      map[string]bool // of the repository functions and methods
	interfaces *interfaceCallTargets
	methods    *interfaceMethods
	seen       map[string]bool // test files
	ids        map[string]string
	resolved   map[testCallSite][]typedTestTarget
	pending    []pendingTestCall
}

// pendingTestCall is a call whose targets depend on the types of all packages.
type pendingTestCall struct {
	site     testCallSite
	targets  []typedTestTarget
	outside  methodCall // an interface declared outside the repository
	iface    *types.Interface
	receiver types.Type
	method   *types.Func
}

func newTestCalls(g *graph.Graph, collector *packageCollector, root string, loaded []*packages.Package) *testCalls {
	calls := &testCalls{
		root: root, symbols: collector.symbols, names: map[string]bool{}, interfaces: newInterfaceCallTargets(loaded, g),
		methods: newInterfaceMethods(g), seen: map[string]bool{}, ids: map[string]string{}, resolved: map[testCallSite][]typedTestTarget{},
	}
	for _, symbol := range g.Symbols {
		if symbol.Kind == graph.KindFunction || symbol.Kind == graph.KindMethod {
			calls.names[symbol.Name] = true
		}
	}
	return calls
}

func (calls *testCalls) add(pkg *packages.Package) {
	if pkg.Fset == nil || pkg.TypesInfo == nil {
		return
	}
	for _, syntax := range pkg.Syntax {
		if rel, ok := repositoryTestPath(calls.root, pkg.Fset.Position(syntax.Pos()).Filename); ok {
			calls.seen[rel] = true
			calls.file(pkg, syntax, rel)
		}
	}
}

func (calls *testCalls) resolve(site testCallSite, targets []typedTestTarget) {
	if len(targets) == 0 {
		return
	}
	resolved := calls.resolved[site]
	if resolved == nil {
		resolved = make([]typedTestTarget, 0, len(targets))
	}
	for _, target := range targets {
		known := slices.IndexFunc(resolved, func(other typedTestTarget) bool { return other.id == target.id })
		if known < 0 {
			if id, ok := calls.ids[target.id]; ok {
				target.id = id // one copy of the text for all calls
			} else {
				calls.ids[target.id] = target.id
			}
			resolved = append(resolved, target)
		} else if target.resolution == graph.CallResolutionStatic {
			resolved[known].resolution = target.resolution
		}
	}
	calls.resolved[site] = resolved
}

// errRecordsLost means that the graph is incomplete.
var errRecordsLost = errors.New("the calls of the graph cannot be restored")

// apply stores the targets in g. If production is set, it holds the calls of
// the production files, and original the test edges and the other calls.
func (calls *testCalls) apply(g *graph.Graph, production *setAside[graph.CallEdge], original *calledRecords, generics *genericCalls) error {
	for _, call := range calls.pending {
		targets := call.targets
		if len(targets) == 0 && call.iface != nil {
			targets = calls.interfaces.testCall(call.iface, call.outside.method)
		}
		calls.resolve(call.site, generics.testTargets(call.receiver, call.method, targets))
	}
	further := 0
	for _, targets := range calls.resolved {
		further += len(targets) - 1
	}
	testEdges, recorded := g.TestEdges, g.Calls
	if production == nil {
		g.TestEdges = make([]graph.TestEdge, 0, len(testEdges)+further)
		g.Calls = make([]graph.CallEdge, 0, len(recorded)+further)
		applyTypedTestTargets(g, slices.Values(testEdges), slices.Values(recorded), calls.resolved)
		return nil
	}
	g.TestEdges = make([]graph.TestEdge, 0, original.testEdges.count+further)
	g.Calls = make([]graph.CallEdge, 0, production.count+original.testCalls+further)
	var edgesErr, productionErr, testsErr error
	applyTypedTestTargets(g, original.testEdges.each(&edgesErr), production.each(&productionErr), calls.resolved)
	applyTypedTestTargets(g, slices.Values([]graph.TestEdge(nil)), func(yield func(graph.CallEdge) bool) {
		for call := range original.calls.each(&testsErr) {
			if inTestFile(&call) && !yield(call) {
				return
			}
		}
	}, calls.resolved)
	return errors.Join(edgesErr, productionErr, testsErr)
}

func repositoryTestPath(root, path string) (string, bool) {
	if path == "" {
		return "", false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) || !strings.HasSuffix(filepath.ToSlash(rel), "_test.go") {
		return "", false
	}
	return filepath.Clean(rel), true
}

func (calls *testCalls) file(pkg *packages.Package, file *ast.File, rel string) {
	symbolIDs, g := calls.symbols, calls.methods
	bindings := make(map[types.Object][]typedTestTarget)
	exactReceivers := exactInterfaceReceiverTypes(pkg.TypesInfo, file)
	ast.Inspect(file, func(node ast.Node) bool {
		switch value := node.(type) {
		case *ast.AssignStmt:
			if len(value.Lhs) != len(value.Rhs) {
				return true
			}
			for index, lhs := range value.Lhs {
				ident, ok := lhs.(*ast.Ident)
				if !ok {
					continue
				}
				object := pkg.TypesInfo.Defs[ident]
				if object == nil {
					object = pkg.TypesInfo.Uses[ident]
				}
				if object == nil {
					continue
				}
				targets := resolveTypedTestExpr(pkg.TypesInfo, value.Rhs[index], bindings, exactReceivers, symbolIDs, g)
				bindings[object] = mergeTypedTestTargets(bindings[object], targets)
			}
		case *ast.ValueSpec:
			if len(value.Names) != len(value.Values) {
				return true
			}
			for index, ident := range value.Names {
				object := pkg.TypesInfo.Defs[ident]
				if object == nil {
					continue
				}
				targets := resolveTypedTestExpr(pkg.TypesInfo, value.Values[index], bindings, exactReceivers, symbolIDs, g)
				bindings[object] = mergeTypedTestTargets(bindings[object], targets)
			}
		}
		return true
	})

	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		position := pkg.Fset.Position(call.Lparen)
		if position.Line <= 0 || position.Column <= 0 {
			return true
		}
		targets := resolveTypedTestExpr(pkg.TypesInfo, call.Fun, bindings, exactReceivers, symbolIDs, g)
		if len(targets) == 0 {
			targets = outsideFunctionTarget(pkg.TypesInfo, call.Fun, exactReceivers, calls.names)
		}
		site := testCallSite{file: rel, line: position.Line, column: position.Column}
		later := pendingTestCall{site: site, targets: targets}
		if len(targets) == 0 {
			later.iface, later.outside.method = calls.interfaces.outsideInterface(pkg.TypesInfo, call.Fun)
		}
		later.receiver, later.method = dynamicReceiver(pkg.TypesInfo, call.Fun)
		if later.iface == nil && later.receiver == nil {
			calls.resolve(site, targets)
		} else {
			calls.pending = append(calls.pending, later)
		}
		return true
	})
}

func resolveTypedTestExpr(info *types.Info, expression ast.Expr, bindings map[types.Object][]typedTestTarget, exactReceivers map[types.Object]types.Type, symbolIDs map[string]bool, g *interfaceMethods) []typedTestTarget {
	switch value := expression.(type) {
	case *ast.ParenExpr:
		return resolveTypedTestExpr(info, value.X, bindings, exactReceivers, symbolIDs, g)
	case *ast.IndexExpr:
		return resolveTypedTestExpr(info, value.X, bindings, exactReceivers, symbolIDs, g)
	case *ast.IndexListExpr:
		return resolveTypedTestExpr(info, value.X, bindings, exactReceivers, symbolIDs, g)
	case *ast.Ident:
		object := info.Uses[value]
		if function, ok := object.(*types.Func); ok {
			return repositoryFunctionTarget(function, symbolIDs)
		}
		return append([]typedTestTarget(nil), bindings[object]...)
	case *ast.SelectorExpr:
		if selection := info.Selections[value]; selection != nil {
			function, ok := selection.Obj().(*types.Func)
			if !ok {
				return nil
			}
			if interfaceID := namedInterfaceID(selection.Recv()); interfaceID != "" {
				if dynamicType, ok := exactReceiverType(info, value.X, exactReceivers); ok {
					return concreteMethodTarget(dynamicType, function, symbolIDs)
				}
				return g.targets(interfaceID, function.Name())
			}
			return repositoryFunctionTarget(function, symbolIDs)
		}
		if function, ok := info.Uses[value.Sel].(*types.Func); ok {
			return repositoryFunctionTarget(function, symbolIDs)
		}
	}
	return nil
}

type interfaceAssignment struct {
	rhs          ast.Expr
	count        int
	addressTaken bool
}

// exactInterfaceReceiverTypes proves the dynamic type of an interface local
// only when the variable has one syntactic assignment and its address never
// escapes. Conditional execution may leave the interface nil, but any method
// invocation that executes still has the one proven concrete receiver type.
func exactInterfaceReceiverTypes(info *types.Info, file *ast.File) map[types.Object]types.Type {
	assignments := make(map[types.Object]*interfaceAssignment)
	record := func(identifier *ast.Ident, rhs ast.Expr) {
		if identifier == nil || identifier.Name == "_" {
			return
		}
		object := info.Defs[identifier]
		if object == nil {
			object = info.Uses[identifier]
		}
		if object == nil || !isInterfaceType(object.Type()) {
			return
		}
		assignment := assignments[object]
		if assignment == nil {
			assignment = &interfaceAssignment{}
			assignments[object] = assignment
		}
		assignment.count++
		assignment.rhs = rhs
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch value := node.(type) {
		case *ast.AssignStmt:
			if len(value.Lhs) == len(value.Rhs) {
				for index, lhs := range value.Lhs {
					identifier, _ := lhs.(*ast.Ident)
					record(identifier, value.Rhs[index])
				}
			}
		case *ast.ValueSpec:
			if len(value.Names) == len(value.Values) {
				for index, identifier := range value.Names {
					record(identifier, value.Values[index])
				}
			}
		case *ast.RangeStmt:
			for _, expression := range []ast.Expr{value.Key, value.Value} {
				if identifier, ok := expression.(*ast.Ident); ok {
					record(identifier, nil)
				}
			}
		case *ast.UnaryExpr:
			if value.Op != token.AND {
				break
			}
			identifier, ok := ast.Unparen(value.X).(*ast.Ident)
			if !ok {
				break
			}
			object := info.Uses[identifier]
			if assignment := assignments[object]; assignment != nil {
				assignment.addressTaken = true
			} else if object != nil && isInterfaceType(object.Type()) {
				assignments[object] = &interfaceAssignment{addressTaken: true}
			}
		}
		return true
	})

	resolved := make(map[types.Object]types.Type)
	for changed := true; changed; {
		changed = false
		for object, assignment := range assignments {
			if assignment.count != 1 || assignment.addressTaken || resolved[object] != nil {
				continue
			}
			if dynamicType, ok := exactDynamicTypeOfExpr(info, assignment.rhs, resolved); ok {
				resolved[object] = dynamicType
				changed = true
			}
		}
	}
	return resolved
}

func exactDynamicTypeOfExpr(info *types.Info, expression ast.Expr, resolved map[types.Object]types.Type) (types.Type, bool) {
	if expression == nil {
		return nil, false
	}
	switch value := expression.(type) {
	case *ast.ParenExpr:
		return exactDynamicTypeOfExpr(info, value.X, resolved)
	case *ast.Ident:
		if dynamicType := resolved[info.Uses[value]]; dynamicType != nil {
			return dynamicType, true
		}
	case *ast.CallExpr:
		if len(value.Args) == 1 {
			if typeValue, ok := info.Types[value.Fun]; ok && typeValue.IsType() && isInterfaceType(typeValue.Type) {
				return exactDynamicTypeOfExpr(info, value.Args[0], resolved)
			}
		}
	}
	staticType := info.TypeOf(expression)
	if staticType == nil || isInterfaceType(staticType) {
		return nil, false
	}
	return staticType, true
}

func exactReceiverType(info *types.Info, expression ast.Expr, exactReceivers map[types.Object]types.Type) (types.Type, bool) {
	for {
		parenthesized, ok := expression.(*ast.ParenExpr)
		if !ok {
			break
		}
		expression = parenthesized.X
	}
	identifier, ok := expression.(*ast.Ident)
	if !ok {
		return nil, false
	}
	dynamicType := exactReceivers[info.Uses[identifier]]
	return dynamicType, dynamicType != nil
}

func concreteMethodTarget(dynamicType types.Type, interfaceMethod *types.Func, symbolIDs map[string]bool) []typedTestTarget {
	if dynamicType == nil || interfaceMethod == nil {
		return nil
	}
	selection := types.NewMethodSet(dynamicType).Lookup(interfaceMethod.Pkg(), interfaceMethod.Name())
	if selection == nil {
		return nil
	}
	function, _ := selection.Obj().(*types.Func)
	return repositoryFunctionTarget(function, symbolIDs)
}

func repositoryFunctionTarget(function *types.Func, symbolIDs map[string]bool) []typedTestTarget {
	id := typesFunctionSymbolID(function)
	if !symbolIDs[id] {
		// The graph names the declarations of an external test package after
		// the package it tests.
		if function == nil || function.Pkg() == nil || !strings.HasSuffix(function.Pkg().Name(), "_test") {
			return nil
		}
		tested, external := strings.CutSuffix(function.Pkg().Path(), "_test")
		id = tested + strings.TrimPrefix(id, function.Pkg().Path())
		if !external || !symbolIDs[id] {
			return nil
		}
	}
	return []typedTestTarget{{id: id, resolution: graph.CallResolutionStatic}}
}

// outsideFunctionTarget is the target of a call of a function or concrete
// method declared outside the repository. It is recorded only when names
// holds its name, so that the call is never taken for one of a repository
// function that merely shares the name.
func outsideFunctionTarget(info *types.Info, expression ast.Expr, exactReceivers map[types.Object]types.Type, names map[string]bool) []typedTestTarget {
	var identifier *ast.Ident
	expression = ast.Unparen(expression)
	switch value := expression.(type) {
	case *ast.Ident:
		identifier = value
	case *ast.SelectorExpr:
		identifier = value.Sel
	default:
		return nil
	}
	function, ok := info.Uses[identifier].(*types.Func)
	if !ok || !names[function.Name()] {
		return nil
	}
	if signature, _ := function.Type().(*types.Signature); signature != nil && signature.Recv() != nil && types.IsInterface(signature.Recv().Type()) {
		selector, ok := expression.(*ast.SelectorExpr)
		if !ok {
			return nil
		}
		// Only a receiver whose dynamic type is known tells what is called.
		dynamicType, ok := exactReceiverType(info, selector.X, exactReceivers)
		if !ok {
			return nil
		}
		selection := types.NewMethodSet(dynamicType).Lookup(function.Pkg(), function.Name())
		if selection == nil {
			return nil
		}
		if function, ok = selection.Obj().(*types.Func); !ok {
			return nil
		}
	}
	id := typesFunctionSymbolID(function.Origin())
	if id == "" {
		return nil
	}
	return []typedTestTarget{{id: id, resolution: graph.CallResolutionStatic}}
}

func typesFunctionSymbolID(function *types.Func) string {
	if function == nil || function.Pkg() == nil || function.Name() == "" {
		return ""
	}
	signature, _ := function.Type().(*types.Signature)
	if signature != nil && signature.Recv() != nil {
		return fmt.Sprintf("%s::(%s).%s", function.Pkg().Path(), formatReceiverType(signature.Recv().Type()), function.Name())
	}
	return function.Pkg().Path() + "::" + function.Name()
}

func namedInterfaceID(value types.Type) string {
	if pointer, ok := value.(*types.Pointer); ok {
		value = pointer.Elem()
	}
	named, ok := value.(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return ""
	}
	if _, ok := named.Underlying().(*types.Interface); !ok {
		return ""
	}
	return named.Obj().Pkg().Path() + "::" + named.Obj().Name()
}

// interfaceMethods remembers the targets found for each interface method.
type interfaceMethods struct {
	g     *graph.Graph
	known map[[2]string][]typedTestTarget
}

func newInterfaceMethods(g *graph.Graph) *interfaceMethods {
	return &interfaceMethods{g: g, known: map[[2]string][]typedTestTarget{}}
}

func (methods *interfaceMethods) targets(interfaceID, method string) []typedTestTarget {
	key := [2]string{interfaceID, method}
	targets, ok := methods.known[key]
	if !ok {
		targets = interfaceMethodTargets(interfaceID, method, methods.g)
		methods.known[key] = targets
	}
	return targets
}

func interfaceMethodTargets(interfaceID, method string, g *graph.Graph) []typedTestTarget {
	concreteNames := make(map[string]struct{})
	for _, implementation := range g.Implements {
		if implementation.InterfaceID != interfaceID || implementation.ConcreteID == "" {
			continue
		}
		name := implementation.ConcreteID
		if index := strings.LastIndex(name, "::"); index >= 0 {
			name = name[index+2:]
		}
		concreteNames[strings.TrimPrefix(strings.Trim(name, "()"), "*")] = struct{}{}
	}
	var targets []typedTestTarget
	for _, symbol := range g.Symbols {
		if symbol.Kind != graph.KindMethod || symbol.Name != method {
			continue
		}
		receiver := strings.TrimPrefix(strings.TrimSpace(symbol.Receiver), "*")
		if _, ok := concreteNames[receiver]; ok {
			targets = append(targets, typedTestTarget{id: symbol.ID, resolution: graph.CallResolutionCHA})
		}
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].id < targets[j].id })
	return targets
}

func mergeTypedTestTargets(existing, added []typedTestTarget) []typedTestTarget {
	byID := make(map[string]graph.CallResolution, len(existing)+len(added))
	for _, target := range append(append([]typedTestTarget(nil), existing...), added...) {
		resolution := byID[target.id]
		if resolution == 0 || resolution == graph.CallResolutionCHA && target.resolution == graph.CallResolutionStatic {
			byID[target.id] = target.resolution
		}
	}
	result := make([]typedTestTarget, 0, len(byID))
	for id, resolution := range byID {
		result = append(result, typedTestTarget{id: id, resolution: resolution})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].id < result[j].id })
	if len(result) > 1 {
		for index := range result {
			result[index].resolution = graph.CallResolutionCHA
		}
	}
	return result
}

// applyTypedTestTargets stores the given test edges and calls in g, with one
// record for every target found.
func applyTypedTestTargets(g *graph.Graph, testEdges iter.Seq[graph.TestEdge], calls iter.Seq[graph.CallEdge], resolved map[testCallSite][]typedTestTarget) {
	for edge := range testEdges {
		targets := sortedTestSiteTargets(resolved[testCallSite{file: filepath.Clean(edge.File), line: edge.Line, column: edge.Column}])
		if len(targets) == 0 {
			g.TestEdges = append(g.TestEdges, edge)
			continue
		}
		for index, target := range targets {
			resolvedEdge := edge
			resolvedEdge.TargetSymbolID = target.id
			resolvedEdge.Resolution = target.resolution
			resolvedEdge.Precise = edge.Precise || index > 0
			g.TestEdges = append(g.TestEdges, resolvedEdge)
		}
	}
	for call := range calls {
		var targets []typedTestTarget
		// A function value passed to a call shares the call's position, but
		// the call's target is not the value's: applyValueRefs resolves it.
		if !call.Synthetic && !call.FunctionValue && inTestFile(&call) {
			targets = sortedTestSiteTargets(resolved[testCallSite{file: filepath.Clean(call.File), line: call.Line, column: call.Column}])
		}
		if len(targets) == 0 {
			g.Calls = append(g.Calls, call)
			continue
		}
		for index, target := range targets {
			resolvedCall := call
			resolvedCall.CalleeSymbolID = target.id
			resolvedCall.Resolution = target.resolution
			resolvedCall.Precise = call.Precise || index > 0
			g.Calls = append(g.Calls, resolvedCall)
		}
	}
}

func sortedTestSiteTargets(targets []typedTestTarget) []typedTestTarget {
	result := slices.Clone(targets)
	sort.Slice(result, func(i, j int) bool { return result[i].id < result[j].id })
	return result
}
