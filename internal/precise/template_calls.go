package precise

import (
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"

	"github.com/ozgurcd/gograph/internal/graph"
)

// templateFacts carries what the production pass learned about templates to
// the test pass, which has type information but no SSA. It holds no types, so
// the production packages can be released in between.
type templateFacts struct {
	sites []*templateSite
	// textParams and dataParams are the parameters that flow into the text or
	// the data of a site.
	textParams map[templateParam][]*templateSite
	dataParams map[templateParam][]*templateSite
	links      map[graph.TemplateCall]bool
	unfollowed []graph.UnfollowedCall
}

// templateSite is one call that gives a template its text.
type templateSite struct {
	caller string
	file   string
	line   int
	texts  []templateText
	// unknownText says why some text is unknown; "" when all of it is.
	unknownText  string
	dataTypes    []string // IDs of the repository types among the data
	dataComplete bool
	executed     bool
	// anyTargets are the methods text read at run time could call.
	anyTargets map[string]bool
	anyMethod  bool
	resolved   map[string]bool // names a link was found for
}

// templateText is one constant text: the declaration holding it and the
// field and method names it uses.
type templateText struct {
	holder string
	file   string
	line   int
	names  []string
}

func templatePackage(pkg *types.Package) bool {
	return pkg != nil && (pkg.Path() == "text/template" || pkg.Path() == "html/template")
}

func importsTemplates(loaded []*packages.Package) bool {
	for _, pkg := range loaded {
		if pkg.Types == nil {
			continue
		}
		for _, imported := range pkg.Types.Imports() {
			if templatePackage(imported) {
				return true
			}
		}
	}
	return false
}

// templateOperation classifies a function of the template packages: its name
// and whether it is a method of *Template.
func templateOperation(function *types.Func) (name string, method, ok bool) {
	if function == nil || !templatePackage(function.Pkg()) {
		return "", false, false
	}
	signature := function.Type().(*types.Signature)
	return function.Name(), signature.Recv() != nil, true
}

func ssaTemplateOperation(common *ssa.CallCommon) (name string, method, ok bool) {
	callee := common.StaticCallee()
	if callee == nil {
		return "", false, false
	}
	function, _ := callee.Object().(*types.Func)
	return templateOperation(function)
}

func readsTemplateFiles(name string) bool {
	return name == "ParseFiles" || name == "ParseGlob" || name == "ParseFS"
}

const (
	textFromFiles  = "the template text is read from files"
	textNotKnown   = "the template text is not a constant in this repository"
	dataTypeOpaque = "the type of the template data is not known"
)

// collectTemplateCalls links the declarations holding constant template text
// to the repository methods the text names, for every template parsed in
// production code.
func collectTemplateCalls(prog *ssa.Program, cg *callgraph.Graph, initial []*packages.Package, g *graph.Graph, analysisRoot string) *templateFacts {
	facts := &templateFacts{
		textParams: map[templateParam][]*templateSite{},
		dataParams: map[templateParam][]*templateSite{},
		links:      map[graph.TemplateCall]bool{},
	}
	if !importsTemplates(initial) {
		return facts
	}
	functions := repositoryFunctions(prog, analysisRoot)
	if cg != nil {
		known := make(map[*ssa.Function]bool, len(functions))
		for _, fn := range functions {
			known[fn] = true
		}
		var others []*ssa.Function
		for fn := range cg.Nodes {
			if fn != nil && !known[fn] && len(fn.Blocks) > 0 {
				others = append(others, fn)
			}
		}
		sort.Slice(others, func(i, j int) bool {
			if others[i].Pos() != others[j].Pos() {
				return others[i].Pos() < others[j].Pos()
			}
			return others[i].String() < others[j].String()
		})
		functions = append(functions, others...)
	}
	collector := &templateCollector{
		prog: prog, root: analysisRoot, facts: facts,
		index:     newValueFlowIndex(functions, cg),
		variables: map[string][]graph.SymbolNode{},
	}
	collector.types = newTemplateTypes(g, initial)
	collector.types.fieldTypes = func(field *types.Var) ([]types.Type, bool) {
		return collector.typesOf(collector.index.fieldSources(field))
	}
	collector.types.resultTypes = func(method *types.Func) ([]types.Type, bool) {
		fn := prog.FuncValue(method)
		if fn == nil || len(fn.Blocks) == 0 {
			return nil, false
		}
		var results []valueFlow
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				if returned, ok := instruction.(*ssa.Return); ok && len(returned.Results) > 0 {
					results = append(results, valueFlow{value: returned.Results[0], user: returned})
				}
			}
		}
		return collector.typesOf(results, true)
	}
	for _, symbol := range g.Symbols {
		if symbol.Kind == graph.KindVar {
			collector.variables[symbol.File] = append(collector.variables[symbol.File], symbol)
		}
	}
	collector.findOperations(functions)
	for _, parse := range collector.parses {
		collector.addSite(parse)
	}
	return facts
}

func newTemplateTypes(g *graph.Graph, loaded []*packages.Package) *templateTypes {
	lookup := &templateTypes{symbols: make(map[string]bool, len(g.Symbols))}
	for _, symbol := range g.Symbols {
		lookup.symbols[symbol.ID] = true
	}
	for _, pkg := range loaded {
		if pkg.Types == nil {
			continue
		}
		scope := pkg.Types.Scope()
		for _, name := range scope.Names() {
			object, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || object.IsAlias() || !lookup.symbols[typeObjectID(object)] {
				continue
			}
			if named, ok := object.Type().(*types.Named); ok && !isInterfaceType(named) && named.TypeParams().Len() == 0 {
				lookup.named = append(lookup.named, named)
			}
		}
	}
	return lookup
}

// templateRoots identifies the template objects a value may be.
type templateRoots struct {
	values   map[ssa.Value]bool
	complete bool
}

func (roots templateRoots) mayShare(other templateRoots) bool {
	for value := range roots.values {
		if other.values[value] {
			return true
		}
	}
	return false
}

type templateParse struct {
	site  ssa.CallInstruction
	text  ssa.Value // nil when the text is read from files
	roots templateRoots
}

type templateExecution struct {
	site  ssa.CallInstruction
	data  ssa.Value
	roots templateRoots
}

type templateCollector struct {
	prog       *ssa.Program
	root       string
	facts      *templateFacts
	index      *valueFlowIndex
	types      *templateTypes
	variables  map[string][]graph.SymbolNode
	parses     []templateParse
	executions []templateExecution
	delims     []templateParse // text is the left delimiter
	functions  []types.Type    // signatures of the registered template functions
}

func (collector *templateCollector) typesOf(sources []valueFlow, complete bool) ([]types.Type, bool) {
	tracer := newTemplateTracer(collector.index)
	var found []types.Type
	for _, source := range sources {
		data := tracer.dataOf(source)
		found, complete = append(found, data.types...), complete && data.complete
	}
	return found, complete
}

func (collector *templateCollector) findOperations(functions []*ssa.Function) {
	for _, fn := range functions {
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				if site, ok := instruction.(ssa.CallInstruction); ok {
					collector.addOperation(site)
				}
			}
		}
	}
}

func (collector *templateCollector) addOperation(site ssa.CallInstruction) {
	common := site.Common()
	if common.IsInvoke() {
		// A template behind an interface such as
		// interface{ Execute(io.Writer, any) error }.
		if name := common.Method.Name(); (name == "Execute" || name == "ExecuteTemplate") && len(common.Args) >= 2 &&
			isEmptyInterface(common.Args[len(common.Args)-1].Type()) && isWriter(common.Args[0].Type()) {
			collector.executions = append(collector.executions, templateExecution{site: site, data: common.Args[len(common.Args)-1]})
		}
		return
	}
	name, method, ok := ssaTemplateOperation(common)
	if !ok {
		return
	}
	switch {
	case !method && readsTemplateFiles(name):
		value, _ := site.(ssa.Value)
		collector.parses = append(collector.parses, templateParse{site: site, roots: templateRoots{values: map[ssa.Value]bool{value: true}, complete: true}})
	case !method:
	case name == "Parse":
		collector.parses = append(collector.parses, templateParse{site: site, text: common.Args[1], roots: collector.rootsOf(common.Args[0], site)})
	case readsTemplateFiles(name):
		collector.parses = append(collector.parses, templateParse{site: site, roots: collector.rootsOf(common.Args[0], site)})
	case name == "Execute" || name == "ExecuteTemplate":
		collector.executions = append(collector.executions, templateExecution{
			site: site, data: common.Args[len(common.Args)-1], roots: collector.rootsOf(common.Args[0], site),
		})
	case name == "Delims":
		collector.delims = append(collector.delims, templateParse{site: site, text: common.Args[1], roots: collector.rootsOf(common.Args[0], site)})
	case name == "Funcs":
		registered, _ := collector.index.elements(valueFlow{value: common.Args[1], user: site})
		found, _ := collector.typesOf(registered, true)
		collector.functions = append(collector.functions, found...)
	}
}

func isWriter(t types.Type) bool {
	contract, ok := t.Underlying().(*types.Interface)
	return ok && contract.NumMethods() == 1 && contract.Method(0).Name() == "Write"
}

// rootsOf follows a *Template back to the calls that created it. Methods such
// as Parse, Funcs and Lookup return a template associated with their
// receiver, so they lead to the same root.
func (collector *templateCollector) rootsOf(value ssa.Value, user ssa.Instruction) templateRoots {
	roots := templateRoots{values: map[ssa.Value]bool{}, complete: true}
	seen := map[ssa.Value]bool{}
	queue := []valueFlow{{value: value, user: user}}
	for len(queue) > 0 && len(seen) < maxTemplateFlowSteps {
		flow := queue[0]
		queue = queue[1:]
		if seen[flow.value] {
			continue
		}
		seen[flow.value] = true
		created := flow.value
		if extract, ok := created.(*ssa.Extract); ok && extract.Index == 0 {
			created = extract.Tuple
		}
		if call, ok := created.(*ssa.Call); ok {
			if name, method, ok := ssaTemplateOperation(&call.Call); ok {
				if method || name == "Must" {
					queue = append(queue, valueFlow{value: call.Call.Args[0], user: call})
				} else {
					roots.values[call] = true
				}
				continue
			}
		}
		if _, ok := created.(*ssa.Alloc); ok {
			roots.values[created] = true
			continue
		}
		if constantValue, ok := created.(*ssa.Const); ok && constantValue.Value == nil {
			continue
		}
		sources, complete := collector.index.sources(flow)
		queue, roots.complete = append(queue, sources...), roots.complete && complete
	}
	return roots
}

// executionsOf returns the executions that may run the parsed template: those
// sharing its template object, or, when there are none, those whose template
// object is not known.
func (collector *templateCollector) executionsOf(parse templateParse) []templateExecution {
	var shared, open []templateExecution
	for _, execution := range collector.executions {
		if parse.roots.mayShare(execution.roots) {
			shared = append(shared, execution)
		} else if !execution.roots.complete || !parse.roots.complete {
			open = append(open, execution)
		}
	}
	if len(shared) > 0 && parse.roots.complete {
		return shared
	}
	return append(shared, open...)
}

func (collector *templateCollector) addSite(parse templateParse) {
	facts := collector.facts
	id, file, line := collector.holder(valueFlow{user: parse.site})
	site := &templateSite{caller: id, file: file, line: line, dataComplete: true, resolved: map[string]bool{}}
	facts.sites = append(facts.sites, site)
	tracer := newTemplateTracer(collector.index)

	var texts *flowedTexts
	if parse.text == nil {
		site.unknownText = textFromFiles
	} else {
		texts = tracer.textsOf(valueFlow{value: parse.text, user: parse.site})
		if !texts.complete {
			site.unknownText = textNotKnown
		}
		for param := range texts.params {
			facts.textParams[param] = append(facts.textParams[param], site)
		}
	}

	var data []types.Type
	var executors []templateText
	for _, execution := range collector.executionsOf(parse) {
		site.executed = true
		if id, file, line := collector.holder(valueFlow{user: execution.site}); id != "" {
			executors = append(executors, templateText{holder: id, file: file, line: line})
		}
		found := tracer.dataOf(valueFlow{value: execution.data, user: execution.site})
		data = append(data, found.types...)
		site.dataComplete = site.dataComplete && found.complete
		for param := range found.params {
			facts.dataParams[param] = append(facts.dataParams[param], site)
		}
	}
	site.dataTypes = repositoryTypeIDs(data)
	if site.unknownText != "" {
		any := collector.types.methods(data, nil)
		site.anyTargets, site.anyMethod = any.targets, !any.complete || !site.dataComplete || !site.executed
	}
	if texts == nil {
		return
	}
	var delims [2]string
	for _, call := range collector.delims {
		if parse.roots.mayShare(call.roots) {
			left, right := tracer.textsOf(valueFlow{value: call.text, user: call.site}), tracer.textsOf(valueFlow{value: call.site.Common().Args[2], user: call.site})
			if len(left.texts) == 1 && len(right.texts) == 1 {
				delims = [2]string{left.texts[0].text, right.texts[0].text}
			}
		}
	}
	start := append(append([]types.Type(nil), data...), collector.functions...)
	for _, text := range texts.texts {
		names := templateNames(text.text, delims)
		if len(names) == 0 {
			continue
		}
		holder, holderFile, holderLine := collector.holder(text.flow)
		if holder == "" {
			site.unknownText = textNotKnown
			continue
		}
		held := templateText{holder: holder, file: holderFile, line: holderLine, names: names}
		site.texts = append(site.texts, held)
		methods := collector.types.methods(start, names)
		facts.link(site, held, methods)
		if strings.HasSuffix(holder, "::init") {
			// No call leads to an init function, so the text is reached
			// through the functions executing the template.
			for _, executor := range executors {
				executor.names = names
				facts.link(site, executor, methods)
			}
		}
	}
}

func (facts *templateFacts) link(site *templateSite, text templateText, methods templateMethods) {
	for id := range methods.targets {
		facts.links[graph.TemplateCall{FromSymbolID: text.holder, ToSymbolID: id, File: text.file, Line: text.line}] = true
	}
	for name := range methods.matched {
		site.resolved[name] = true
	}
	if !methods.complete {
		site.dataComplete = false
	}
}

// holder is the declaration in which flow.user uses the value: the enclosing
// function, or the package-level variable an initializer belongs to.
func (collector *templateCollector) holder(flow valueFlow) (id, file string, line int) {
	fn := flow.user.Parent()
	position := collector.prog.Fset.Position(flow.user.Pos())
	if position.Filename == "" {
		position = collector.prog.Fset.Position(fn.Pos())
	}
	for fn.Parent() != nil {
		fn = fn.Parent()
	}
	initializer := fn.Synthetic != "" && fn.Name() == "init"
	if initializer && position.Filename == "" && flow.global != nil {
		position = collector.prog.Fset.Position(flow.global.Pos())
	}
	rel, err := filepath.Rel(collector.root, position.Filename)
	if err != nil {
		return "", "", 0
	}
	file, line = filepath.ToSlash(rel), position.Line
	if !initializer {
		id = ssaFuncToSymbolID(fn)
		if before, _, ok := strings.Cut(id, "::init#"); ok {
			// SSA numbers the init functions of a package.
			id = before + "::init"
		}
		if !collector.types.symbols[id] {
			id = ""
		}
		return id, file, line
	}
	for _, variable := range collector.variables[filepath.Clean(rel)] {
		if variable.Line <= line && line <= max(variable.Line, variable.EndLine) {
			return variable.ID, file, line
		}
	}
	return "", file, line
}

// finish stores the links in the graph and returns the places whose template
// calls are not fully known. UnfollowedCalls of a site are only settled here
// because test code may supply its text or its data.
func (facts *templateFacts) finish(g *graph.Graph) []graph.UnfollowedCall {
	g.TemplateCalls = nil
	for link := range facts.links {
		g.TemplateCalls = append(g.TemplateCalls, link)
	}
	sort.Slice(g.TemplateCalls, func(i, j int) bool {
		a, b := g.TemplateCalls[i], g.TemplateCalls[j]
		if a.FromSymbolID != b.FromSymbolID {
			return a.FromSymbolID < b.FromSymbolID
		}
		if a.ToSymbolID != b.ToSymbolID {
			return a.ToSymbolID < b.ToSymbolID
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	var methods map[string][]string
	for _, site := range facts.sites {
		if site.unknownText != "" {
			facts.unfollowed = append(facts.unfollowed, graph.UnfollowedCall{
				Kind: "template", CallerSymbolID: site.caller, File: site.file, Line: site.line,
				Detail: site.unknownText, Targets: sortedKeys(site.anyTargets), AnyMethod: site.anyMethod,
			})
			continue
		}
		if site.executed && site.dataComplete {
			continue
		}
		if methods == nil {
			methods = map[string][]string{}
			for _, symbol := range g.Symbols {
				if symbol.Kind == graph.KindMethod && token.IsExported(symbol.Name) && !strings.HasSuffix(symbol.File, "_test.go") {
					methods[symbol.Name] = append(methods[symbol.Name], symbol.ID)
				}
			}
		}
		targets := map[string]bool{}
		for _, text := range site.texts {
			for _, name := range text.names {
				if !site.resolved[name] {
					for _, id := range methods[name] {
						targets[id] = true
					}
				}
			}
		}
		if len(targets) > 0 {
			facts.unfollowed = append(facts.unfollowed, graph.UnfollowedCall{
				Kind: "template", CallerSymbolID: site.caller, File: site.file, Line: site.line,
				Detail: dataTypeOpaque, Targets: sortedKeys(targets),
			})
		}
	}
	sort.SliceStable(facts.unfollowed, func(i, j int) bool {
		a, b := facts.unfollowed[i], facts.unfollowed[j]
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	return facts.unfollowed
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func constantString(value constant.Value) (string, bool) {
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}
