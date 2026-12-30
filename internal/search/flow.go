package search

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/projectfile"
	"github.com/ozgurcd/gograph/internal/sourcefs"
)

var validFlowSources = map[string]bool{
	"http_request": true,
	"decoded_json": true,
	"environment":  true,
}

var validFlowSinks = map[string]bool{
	"sql_query":         true,
	"process_execution": true,
	"filesystem":        true,
	"outbound_http":     true,
}

// DefaultFlowContextDepth is the number of most recent call-site frames that
// keep a value's call/return context. Deeper chains are still followed: the
// oldest frames are dropped, and a return that can no longer be matched to its
// call site is reported with low confidence instead of being lost. Each extra
// frame can multiply the number of contexts, so deeper settings need a larger
// work budget on large repositories.
const (
	DefaultFlowContextDepth = 3
	MaxFlowContextDepth     = 16
)

// Flow work is counted in trace propagation attempts. The default budget grows
// with the number of persisted flow facts so that large repositories are not
// cut off by a fixed constant; MaxWork overrides it.
const (
	flowWorkPerFact = 100
	flowMinWork     = 2_000_000
	MaxFlowWork     = 2_000_000_000
)

// FlowOptions controls a security-flow query.
type FlowOptions struct {
	// Calls are the call edges, if the graph was loaded without them. The
	// analysis uses them up.
	Calls        *FlowCalls
	Term         string
	Source       string
	Sink         string
	ConfigPath   string
	IncludeTests bool
	// MaxWork bounds propagation work. Zero selects DefaultFlowWork.
	MaxWork int
	// ContextDepth is the number of call-site frames kept per value. Zero
	// selects DefaultFlowContextDepth.
	ContextDepth int
	// Packages limits analysis to functions in these import paths; an entry
	// ending in "/..." also matches descendants. Empty analyzes everything.
	Packages []string
}

// FlowSanitizer declares a function whose return value is trusted for the
// listed sink kinds. An empty For list applies to every sink kind. With
// Argument set, the function validates that argument instead: within the
// calling function, the variable passed there is trusted for those kinds.
type FlowSanitizer struct {
	Function string   `json:"function"`
	For      []string `json:"for,omitempty"`
	Argument *int     `json:"argument,omitempty"`
}

// FlowCustomSource declares a repository-specific untrusted input: the
// return values of Function (all of them, or only Return when set).
type FlowCustomSource struct {
	Function string `json:"function"`
	Kind     string `json:"kind"`
	Return   *int   `json:"return,omitempty"`
}

// FlowCustomSink declares a repository-specific sensitive operation: the
// arguments of Function (all of them, or only Argument when set).
type FlowCustomSink struct {
	Function string `json:"function"`
	Kind     string `json:"kind"`
	Argument *int   `json:"argument,omitempty"`
	// Severity is high (default), medium or low.
	Severity string `json:"severity,omitempty"`
}

// FlowConfig is the schema for .gograph/flow.json.
type FlowConfig struct {
	Sanitizers []FlowSanitizer    `json:"sanitizers"`
	Sources    []FlowCustomSource `json:"sources,omitempty"`
	Sinks      []FlowCustomSink   `json:"sinks,omitempty"`
	// loadedFrom is the policy file path that was read, if any.
	loadedFrom string
}

func (config FlowConfig) sourceKinds() map[string]bool {
	kinds := make(map[string]bool, len(validFlowSources)+len(config.Sources))
	for kind := range validFlowSources {
		kinds[kind] = true
	}
	for _, source := range config.Sources {
		kinds[source.Kind] = true
	}
	return kinds
}

func (config FlowConfig) sinkKinds() map[string]bool {
	kinds := make(map[string]bool, len(validFlowSinks)+len(config.Sinks))
	for kind := range validFlowSinks {
		kinds[kind] = true
	}
	for _, sink := range config.Sinks {
		kinds[sink.Kind] = true
	}
	return kinds
}

func sortedKinds(kinds map[string]bool) string {
	names := make([]string, 0, len(kinds))
	for kind := range kinds {
		names = append(names, kind)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func validFlowKindName(kind string) bool {
	if kind == "" || len(kind) > 64 {
		return false
	}
	for _, r := range kind {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

// FlowEndpoint describes one end of a reported source-to-sink path.
type FlowEndpoint struct {
	Kind     string `json:"kind"`
	Label    string `json:"label"`
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// FlowStep is one relevant operation along a reported path.
type FlowStep struct {
	Kind     string `json:"kind"`
	Function string `json:"function"`
	Detail   string `json:"detail"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// FlowResult is one potential untrusted-data path to a security-sensitive sink.
type FlowResult struct {
	Severity   string `json:"severity"`
	Confidence string `json:"confidence"`
	// ParameterOnly marks a process sink whose program (argv[0]) is a
	// constant non-shell literal: only its arguments carry the value, so
	// the risk is argument injection, not running another program.
	ParameterOnly bool         `json:"parameter_only,omitempty"`
	Source        FlowEndpoint `json:"source"`
	Sink          FlowEndpoint `json:"sink"`
	Path          []*FlowStep  `json:"path"` // findings share steps
}

func (r FlowResult) String() string {
	scope := ""
	if r.ParameterOnly {
		scope = ", parameters only"
	}
	return fmt.Sprintf("[%s] %s -> %s (%s confidence%s)  (%s:%d)",
		strings.ToUpper(r.Severity), r.Source.Kind, r.Sink.Kind, r.Confidence, scope, r.Sink.File, r.Sink.Line)
}

// FlowCompleteness reports whether propagation reached a fixed point.
type FlowCompleteness struct {
	Complete     bool   `json:"complete"`
	Work         int    `json:"work"`
	MaxWork      int    `json:"max_work"`
	ContextDepth int    `json:"context_depth"`
	Reason       string `json:"reason,omitempty"`
	// TopFunctions lists the functions that consumed most of an exhausted
	// budget, to choose --package scopes or sanitizers.
	TopFunctions []FlowWorkShare `json:"top_functions,omitempty"`
}

// FlowWorkShare is one function's share of propagation work.
type FlowWorkShare struct {
	Function string `json:"function"`
	File     string `json:"file"`
	Work     int    `json:"work"`
}

// FlowReport is a flow answer together with its completeness. Results of an
// incomplete report are a subset of the complete answer.
type FlowReport struct {
	Results      []FlowResult     `json:"findings"`
	Completeness FlowCompleteness `json:"completeness"`
	// PolicyPath is the policy file used, empty when none was read.
	PolicyPath string `json:"policy_path,omitempty"`
}

// DefaultFlowWork is the work budget used when FlowOptions.MaxWork is zero.
func DefaultFlowWork(g *graph.Graph) int {
	facts := 0
	if g != nil {
		facts = g.FlowFunctions.Facts()
	}
	work := facts * flowWorkPerFact
	if work < flowMinWork {
		work = flowMinWork
	}
	if work > MaxFlowWork {
		work = MaxFlowWork
	}
	return work
}

// Flow finds potential paths from untrusted inputs to security-sensitive
// operations. It uses persisted AST facts and never executes target code.
// An exhausted work budget is an error; use FlowWithReport for partial results.
func Flow(g *graph.Graph, options FlowOptions) ([]FlowResult, error) {
	report, err := FlowWithReport(g, options)
	if err != nil {
		return nil, err
	}
	if !report.Completeness.Complete {
		return report.Results, errors.New(report.Completeness.Reason)
	}
	return report.Results, nil
}

// FlowWithReport runs flow analysis and reports whether it completed.
func FlowWithReport(g *graph.Graph, options FlowOptions) (FlowReport, error) {
	analysis, err := PrepareFlow(g, options)
	if err != nil {
		return FlowReport{}, err
	}
	return analysis.Run(), nil
}

// FlowAnalysis is a flow analysis that has read all it needs from its graph.
type FlowAnalysis struct {
	analyzer   *flowAnalyzer
	policyPath string
}

// PrepareFlow validates the options and reads the graph.
func PrepareFlow(g *graph.Graph, options FlowOptions) (*FlowAnalysis, error) {
	if g == nil {
		return nil, fmt.Errorf("flow analysis requires a graph")
	}
	if options.MaxWork < 0 || options.MaxWork > MaxFlowWork {
		return nil, fmt.Errorf("flow max work must be between 1 and %d", MaxFlowWork)
	}
	if options.ContextDepth < 0 || options.ContextDepth > MaxFlowContextDepth {
		return nil, fmt.Errorf("flow context depth must be between 1 and %d", MaxFlowContextDepth)
	}

	config, err := loadFlowConfig(g, options.ConfigPath)
	if err != nil {
		return nil, err
	}
	if sources := config.sourceKinds(); options.Source != "" && !sources[options.Source] {
		return nil, fmt.Errorf("unsupported flow source %q (valid: %s)", options.Source, sortedKinds(sources))
	}
	if sinks := config.sinkKinds(); options.Sink != "" && !sinks[options.Sink] {
		return nil, fmt.Errorf("unsupported flow sink %q (valid: %s)", options.Sink, sortedKinds(sinks))
	}
	if g.FlowFunctions.Len() == 0 {
		return nil, fmt.Errorf("graph contains no security-flow facts; run `gograph build .` to refresh it")
	}

	analyzer, err := newFlowAnalyzer(g, options, config)
	if err != nil {
		return nil, err
	}
	return &FlowAnalysis{analyzer: analyzer, policyPath: config.loadedFrom}, nil
}

// Run follows the values and reports whether it completed. It can run once.
func (analysis *FlowAnalysis) Run() FlowReport {
	analyzer := analysis.analyzer
	results := analyzer.run()
	completeness := FlowCompleteness{
		Complete: !analyzer.exhausted, Work: analyzer.work,
		MaxWork: analyzer.maxWork, ContextDepth: analyzer.contextDepth,
	}
	if analyzer.exhausted {
		completeness.TopFunctions = analyzer.topWork(10)
		completeness.Reason = fmt.Sprintf("flow analysis incomplete: work budget of %d propagation steps exhausted before a fixed point at context depth %d; findings are a partial subset. Rerun with a larger --max-work (MCP max_work), a smaller --context-depth, or narrow with --package/--source/--sink/--no-tests; top_functions lists where the work went", analyzer.maxWork, analyzer.contextDepth)
	}
	return FlowReport{Results: results, Completeness: completeness, PolicyPath: analysis.policyPath}
}

func loadFlowConfig(g *graph.Graph, requestedPath string) (FlowConfig, error) {
	optional := requestedPath == ""
	if requestedPath == "" {
		// Committed gograph/flow.json first, then legacy .gograph/flow.json.
		requestedPath = path.Join(projectfile.LegacyPolicyDir, "flow.json")
		if g != nil && g.Root != "" {
			requestedPath, _ = projectfile.PolicyPath(g.Root, "flow.json")
		}
	}
	resolvedPath, err := boundaryConfigPath(g, requestedPath)
	if err != nil {
		return FlowConfig{}, err
	}
	var data []byte
	if g != nil && g.Root != "" {
		absRoot, rootErr := filepath.Abs(g.Root)
		if rootErr != nil {
			return FlowConfig{}, fmt.Errorf("resolve graph root: %w", rootErr)
		}
		rel, relErr := relativeWithinRoot(absRoot, resolvedPath)
		if relErr != nil {
			return FlowConfig{}, fmt.Errorf("invalid config path: must be inside graph root")
		}
		repository, openErr := sourcefs.Open(absRoot)
		if openErr != nil {
			return FlowConfig{}, fmt.Errorf("open graph root for flow config: %w", openErr)
		}
		data, err = repository.ReadRegularFile(rel)
		_ = repository.Close()
	} else {
		configRoot, name := filepath.Dir(resolvedPath), filepath.Base(resolvedPath)
		reader, openErr := sourcefs.Open(configRoot)
		if openErr != nil {
			return FlowConfig{}, fmt.Errorf("open flow config root: %w", openErr)
		}
		data, err = reader.ReadRegularFile(name)
		_ = reader.Close()
	}
	if err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			return FlowConfig{}, nil
		}
		return FlowConfig{}, fmt.Errorf("could not read flow config file: %w", err)
	}
	var config FlowConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return FlowConfig{}, fmt.Errorf("invalid JSON in flow config: %w", err)
	}
	for index, source := range config.Sources {
		if strings.TrimSpace(source.Function) == "" || !validFlowKindName(source.Kind) {
			return FlowConfig{}, fmt.Errorf("invalid flow config: sources[%d] needs a function and a kind of lower-case letters, digits and underscores", index)
		}
		if source.Return != nil && *source.Return < 0 {
			return FlowConfig{}, fmt.Errorf("invalid flow config: sources[%d].return must not be negative", index)
		}
	}
	for index, sink := range config.Sinks {
		if strings.TrimSpace(sink.Function) == "" || !validFlowKindName(sink.Kind) {
			return FlowConfig{}, fmt.Errorf("invalid flow config: sinks[%d] needs a function and a kind of lower-case letters, digits and underscores", index)
		}
		if sink.Argument != nil && *sink.Argument < 0 {
			return FlowConfig{}, fmt.Errorf("invalid flow config: sinks[%d].argument must not be negative", index)
		}
		switch sink.Severity {
		case "", "high", "medium", "low":
		default:
			return FlowConfig{}, fmt.Errorf("invalid flow config: sinks[%d].severity must be high, medium or low", index)
		}
	}
	sinkKinds := config.sinkKinds()
	for index, sanitizer := range config.Sanitizers {
		if strings.TrimSpace(sanitizer.Function) == "" {
			return FlowConfig{}, fmt.Errorf("invalid flow config: sanitizers[%d].function is required", index)
		}
		if sanitizer.Argument != nil && *sanitizer.Argument < 0 {
			return FlowConfig{}, fmt.Errorf("invalid flow config: sanitizers[%d].argument must not be negative", index)
		}
		for _, sink := range sanitizer.For {
			if !sinkKinds[sink] {
				return FlowConfig{}, fmt.Errorf("invalid flow config: sanitizer %q has unsupported sink %q", sanitizer.Function, sink)
			}
		}
	}
	config.loadedFrom = filepath.ToSlash(requestedPath)
	return config, nil
}

type flowSource struct {
	endpoint FlowEndpoint
	key      string
}

func flowRefRoot(ref string) string {
	if dot := strings.IndexByte(ref, '.'); dot >= 0 {
		return ref[:dot]
	}
	return ref
}

func flowReturnIndex(value string) int {
	switch {
	case value == "$return":
		return 0
	case strings.HasPrefix(value, "$return:"):
		parsed, err := strconv.Atoi(strings.TrimPrefix(value, "$return:"))
		if err == nil && parsed >= 0 {
			return parsed
		}
	}
	return -1
}

// flowCall is a call fact's resolution, computed once per analysis.
type flowCall struct {
	targets   []int
	sanitized int32 // the kinds a sanitizer makes the result safe for
}

// FlowCalls holds what a flow analysis needs of the call edges of a graph, in
// a fraction of their memory.
type FlowCalls struct {
	includeTests bool
	byCaller     map[string][]flowCallEdge
}

type flowCallEdge struct {
	raw, callee, file string
	line              int
}

// NewFlowCalls returns an empty set for an analysis with these options.
func NewFlowCalls(options FlowOptions) *FlowCalls {
	return &FlowCalls{includeTests: options.IncludeTests, byCaller: map[string][]flowCallEdge{}}
}

// Add records a call. Only resolved calls tell more than the flow facts do.
func (calls *FlowCalls) Add(call *graph.CallEdge) {
	if call.CalleeSymbolID != "" && !call.Potential && (calls.includeTests || !isTestFile(call.File)) {
		calls.byCaller[call.CallerSymbolID] = append(calls.byCaller[call.CallerSymbolID], flowCallEdge{call.CalleeRaw, call.CalleeSymbolID, call.File, call.Line})
	}
}

type flowAnalyzer struct {
	options   FlowOptions
	config    FlowConfig
	functions []graph.FlowFunction
	calls     [][]flowCall // the call facts of each function

	interfaces  []flowInterface
	identifiers int
	relevant    []bool // by identifier

	indexByKey    map[string]int
	keysByID      map[string][]int
	importsByFile map[string]map[string]string
	edges         *FlowCalls

	sources     []flowSource
	sourceIndex map[string]int
	sanitized   []map[string]bool
	sanIndex    map[string]int32
	merged      map[[2]int32]int32 // two sets of kinds to their union
	stacks      [][]int32
	stackIndex  map[string]int32
	pushed      map[[2]int32]int32 // stack and frame to the stack after the call
	popped      map[int32]int32    // stack to the stack before its last call

	plan       *flowPlan
	sinkValues map[int32]bool // the values that a sink reads

	// Of the source being followed:
	traces map[flowTraceKey]flowTrace
	paths  flowPaths
	events []flowEvent

	// customSources and customSinks index config entries per call fact.
	customSources map[[2]int][]FlowCustomSource
	customSinks   map[[2]int][]FlowCustomSink
	// argSanitized lists, per function, values validated by an argument
	// sanitizer call anywhere in that function.
	argSanitized [][]flowArgSanitized
	workBy       []int

	work         int
	maxWork      int
	contextDepth int
	exhausted    bool
}

// flowArgSanitized is a value (and its fields) trusted for kinds.
type flowArgSanitized struct {
	ref   string
	kinds map[string]bool
}

func flowPackageSelected(id string, packages []string) bool {
	if len(packages) == 0 {
		return true
	}
	importPath := stableIDPackagePath(id)
	for _, pattern := range packages {
		if prefix, ok := strings.CutSuffix(pattern, "/..."); ok {
			if importPath == prefix || strings.HasPrefix(importPath, prefix+"/") {
				return true
			}
		} else if importPath == pattern {
			return true
		}
	}
	return false
}

func newFlowAnalyzer(g *graph.Graph, options FlowOptions, config FlowConfig) (*flowAnalyzer, error) {
	analyzer := &flowAnalyzer{
		options:       options,
		config:        config,
		indexByKey:    make(map[string]int),
		keysByID:      make(map[string][]int),
		importsByFile: make(map[string]map[string]string),
		edges:         options.Calls,
		sourceIndex:   make(map[string]int),
		sanitized:     []map[string]bool{{}},
		sanIndex:      map[string]int32{"": 0},
		merged:        make(map[[2]int32]int32),
		stacks:        [][]int32{nil},
		stackIndex:    map[string]int32{"": 0},
		pushed:        make(map[[2]int32]int32),
		popped:        make(map[int32]int32),
		maxWork:       options.MaxWork,
		contextDepth:  options.ContextDepth,
	}
	if analyzer.maxWork == 0 {
		analyzer.maxWork = DefaultFlowWork(g)
	}
	if analyzer.contextDepth == 0 {
		analyzer.contextDepth = DefaultFlowContextDepth
	}
	if analyzer.edges == nil {
		analyzer.edges = NewFlowCalls(options)
		for i := range g.Calls {
			analyzer.edges.Add(&g.Calls[i])
		}
	}
	for _, imported := range g.Imports {
		alias := imported.Alias
		if alias == "" {
			alias = imported.ImportPath
			if slash := strings.LastIndex(alias, "/"); slash >= 0 {
				alias = alias[slash+1:]
			}
		}
		if alias == "" || alias == "." || alias == "_" {
			continue
		}
		if analyzer.importsByFile[imported.FromFile] == nil {
			analyzer.importsByFile[imported.FromFile] = make(map[string]string)
		}
		analyzer.importsByFile[imported.FromFile][alias] = imported.ImportPath
	}

	if err := analyzer.readInterfaces(g.FlowFunctions); err != nil {
		return nil, err
	}
	if err := analyzer.readRelevant(g.FlowFunctions); err != nil {
		return nil, err
	}
	analyzer.edges.byCaller = nil // the caller still holds options.Calls
	analyzer.importsByFile, analyzer.keysByID = nil, nil
	if err := analyzer.readPlan(g.FlowFunctions); err != nil {
		return nil, err
	}
	analyzer.workBy = make([]int, len(analyzer.functions))
	analyzer.sinkValues = map[int32]bool{}
	for _, sink := range analyzer.plan.sinks {
		for _, read := range sink.reads {
			analyzer.sinkValues[read.value] = true
		}
	}
	// The plan has all that is needed from here on.
	analyzer.calls, analyzer.argSanitized, analyzer.sourceIndex, analyzer.indexByKey = nil, nil, nil, nil
	analyzer.customSources, analyzer.customSinks = nil, nil
	analyzer.interfaces, analyzer.relevant = nil, nil
	return analyzer, nil
}

func (a *flowAnalyzer) internStack(frames []int32) int32 {
	var key strings.Builder
	for _, frame := range frames {
		key.WriteString(strconv.Itoa(int(frame)))
		key.WriteByte(',')
	}
	if id, ok := a.stackIndex[key.String()]; ok {
		return id
	}
	id := int32(len(a.stacks))
	a.stacks = append(a.stacks, slices.Clone(frames))
	a.stackIndex[key.String()] = id
	return id
}

func (a *flowAnalyzer) internSanitized(base int32, kinds map[string]bool) int32 {
	if len(kinds) == 0 {
		return base
	}
	merged := make([]string, 0, len(a.sanitized[base])+len(kinds))
	for kind := range a.sanitized[base] {
		merged = append(merged, kind)
	}
	for kind := range kinds {
		if !a.sanitized[base][kind] {
			merged = append(merged, kind)
		}
	}
	sort.Strings(merged)
	key := strings.Join(merged, ",")
	if id, ok := a.sanIndex[key]; ok {
		return id
	}
	set := make(map[string]bool, len(merged))
	for _, kind := range merged {
		set[kind] = true
	}
	id := int32(len(a.sanitized))
	a.sanitized = append(a.sanitized, set)
	a.sanIndex[key] = id
	return id
}

// sourceID numbers a source.
func (a *flowAnalyzer) sourceID(function graph.FlowFunction, fact graph.FlowFact) int {
	key := fmt.Sprintf("%s|%s|%d|%s|%s", fact.SourceKind, function.File, fact.Line, function.ID, fact.Target)
	id, ok := a.sourceIndex[key]
	if !ok {
		id = len(a.sources)
		a.sources = append(a.sources, flowSource{key: key, endpoint: FlowEndpoint{
			Kind: fact.SourceKind, Label: fact.Detail, Function: function.Name,
			File: function.File, Line: fact.Line,
		}})
		a.sourceIndex[key] = id
	}
	return id
}

// resolve finds what a call fact calls and which configured rules it matches.
func (a *flowAnalyzer) resolve(index, factIndex int, function graph.FlowFunction, fact graph.FlowFact) flowCall {
	targets := a.resolveCall(function, fact)
	candidates := a.callCandidates(function, fact, targets)
	a.indexCustomRules(index, factIndex, fact, candidates)
	return flowCall{targets: targets, sanitized: a.internSanitized(0, a.sanitizerKinds(candidates))}
}

func (a *flowAnalyzer) resolveCall(caller graph.FlowFunction, fact graph.FlowFact) []int {
	var preciseKeys []int
	for _, call := range a.edges.byCaller[caller.ID] {
		if call.line == fact.Line && call.file == caller.File && call.raw == fact.Callee {
			preciseKeys = append(preciseKeys, a.keysByID[call.callee]...)
		}
	}
	preciseKeys = uniqueFlowIndexes(preciseKeys)
	if len(preciseKeys) > 0 {
		return preciseKeys
	}

	shortName := flowShortFunctionName(fact.Callee)
	if dot := strings.Index(fact.Callee, "."); dot > 0 {
		qualifier := fact.Callee[:dot]
		if importPath := a.importsByFile[caller.File][qualifier]; importPath != "" {
			return uniqueFlowIndexes(a.keysByID[importPath+"::"+shortName])
		}
	}
	if !strings.Contains(fact.Callee, ".") {
		if separator := strings.LastIndex(caller.ID, "::"); separator >= 0 {
			id := caller.ID[:separator+2] + shortName
			if keys := a.keysByID[id]; len(keys) > 0 {
				return uniqueFlowIndexes(keys)
			}
		}
	}
	return nil
}

func uniqueFlowIndexes(values []int) []int {
	if len(values) == 0 {
		return nil
	}
	sorted := append([]int(nil), values...)
	sort.Ints(sorted)
	result := sorted[:1]
	for _, value := range sorted[1:] {
		if value != result[len(result)-1] {
			result = append(result, value)
		}
	}
	return result
}

// callCandidates lists the spellings a call fact can be matched by: its
// selector text, resolved repository flow targets, and precise callee IDs
// (including dependencies such as os/exec::Command) recorded at the site.
func (a *flowAnalyzer) callCandidates(caller graph.FlowFunction, fact graph.FlowFact, targets []int) []string {
	candidates := []string{fact.Callee}
	for _, target := range targets {
		function := a.functions[target]
		candidates = append(candidates, function.ID, function.Name)
	}
	for _, call := range a.edges.byCaller[caller.ID] {
		if call.line == fact.Line && call.file == caller.File && call.raw == fact.Callee {
			candidates = append(candidates, call.callee)
		}
	}
	return candidates
}

func flowCandidatesMatch(candidates []string, configured string) bool {
	for _, candidate := range candidates {
		if flowFunctionMatches(candidate, configured) {
			return true
		}
	}
	return false
}

// indexCustomRules records configured sources, sinks and argument
// sanitizers that match one call fact.
func (a *flowAnalyzer) indexCustomRules(index, factIndex int, fact graph.FlowFact, candidates []string) {
	key := [2]int{index, factIndex}
	for _, source := range a.config.Sources {
		if flowCandidatesMatch(candidates, source.Function) {
			a.customSources[key] = append(a.customSources[key], source)
		}
	}
	for _, sink := range a.config.Sinks {
		if flowCandidatesMatch(candidates, sink.Function) {
			a.customSinks[key] = append(a.customSinks[key], sink)
		}
	}
	for _, sanitizer := range a.config.Sanitizers {
		if sanitizer.Argument == nil || *sanitizer.Argument >= len(fact.Arguments) || !flowCandidatesMatch(candidates, sanitizer.Function) {
			continue
		}
		refs := fact.Arguments[*sanitizer.Argument]
		if len(refs) == 0 {
			continue
		}
		kinds := map[string]bool{"*": true}
		if len(sanitizer.For) > 0 {
			kinds = make(map[string]bool, len(sanitizer.For))
			for _, kind := range sanitizer.For {
				kinds[kind] = true
			}
		}
		// The first ref is the whole argument expression; its fields are
		// validated with it, its parents are not.
		a.argSanitized[index] = append(a.argSanitized[index], flowArgSanitized{ref: refs[0], kinds: kinds})
	}
}

// topWork returns the functions with the most propagation work.
func (a *flowAnalyzer) topWork(limit int) []FlowWorkShare {
	shares := make([]FlowWorkShare, 0, len(a.functions))
	for index, work := range a.workBy {
		if work > 0 {
			shares = append(shares, FlowWorkShare{Function: a.functions[index].ID, File: a.functions[index].File, Work: work})
		}
	}
	sort.Slice(shares, func(i, j int) bool {
		if shares[i].Work != shares[j].Work {
			return shares[i].Work > shares[j].Work
		}
		return shares[i].Function < shares[j].Function
	})
	if len(shares) > limit {
		shares = shares[:limit]
	}
	return shares
}

func (a *flowAnalyzer) sanitizerKinds(candidates []string) map[string]bool {
	if len(a.config.Sanitizers) == 0 {
		return nil
	}
	matched := make(map[string]bool)
	for _, sanitizer := range a.config.Sanitizers {
		if sanitizer.Argument != nil {
			continue
		}
		found := false
		for _, candidate := range candidates {
			if flowFunctionMatches(candidate, sanitizer.Function) {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		if len(sanitizer.For) == 0 {
			matched["*"] = true
			continue
		}
		for _, kind := range sanitizer.For {
			matched[kind] = true
		}
	}
	return matched
}

func flowRefsRelated(left, right string) bool {
	return left == right || strings.HasPrefix(left, right+".") || strings.HasPrefix(right, left+".")
}

func flowFunctionKey(function graph.FlowFunction) string {
	return function.ID + "|" + function.File
}

func flowShortFunctionName(name string) string {
	if separator := strings.LastIndex(name, "::"); separator >= 0 {
		name = name[separator+2:]
	}
	if dot := strings.LastIndex(name, "."); dot >= 0 {
		name = name[dot+1:]
	}
	return name
}

func flowFunctionMatches(candidate, configured string) bool {
	candidate = strings.TrimSpace(candidate)
	configured = strings.TrimSpace(configured)
	if strings.EqualFold(candidate, configured) {
		return true
	}
	if !strings.Contains(configured, ".") && !strings.Contains(configured, "::") {
		return strings.EqualFold(flowShortFunctionName(candidate), configured)
	}
	return strings.HasSuffix(strings.ToLower(candidate), "."+strings.ToLower(configured)) ||
		strings.HasSuffix(strings.ToLower(candidate), "::"+strings.ToLower(configured))
}

func flowSeverity(source, sink string) string {
	if sink == "sql_query" || sink == "process_execution" {
		return "high"
	}
	if sink == "filesystem" && (source == "http_request" || source == "decoded_json") {
		return "high"
	}
	return "medium"
}

func flowSeverityRank(severity string) int {
	switch severity {
	case "high":
		return 3
	case "medium":
		return 2
	default:
		return 1
	}
}

func flowResultMatches(result FlowResult, term string) bool {
	term = strings.ToLower(strings.TrimSpace(term))
	if term == "" {
		return true
	}
	values := []string{
		result.Source.Kind, result.Source.Label, result.Source.Function, result.Source.File,
		result.Sink.Kind, result.Sink.Label, result.Sink.Function, result.Sink.File,
	}
	for _, step := range result.Path {
		values = append(values, step.Kind, step.Function, step.Detail, step.File)
	}
	for _, value := range values {
		if strings.Contains(strings.ToLower(value), term) {
			return true
		}
	}
	return false
}
