package search

import (
	"cmp"
	"go/types"
	"maps"
	"math/bits"
	"path"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ozgurcd/gograph/internal/graph"
)

const (
	IdentitySchemaVersion = "gograph.identity.v1"
	CoverageSchemaVersion = "gograph.coverage.v1"
	TestsSchemaVersion    = "gograph.tests.v1"
)

// SymbolIdentity is the durable, location-independent identity of a graph
// symbol. StableID is module import path + receiver/name identity; File and
// Line are current location metadata and are not part of the identity.
type SymbolIdentity struct {
	StableID  string           `json:"stable_id"`
	Kind      graph.SymbolKind `json:"kind"`
	Name      string           `json:"name"`
	Receiver  string           `json:"receiver,omitempty"`
	Package   string           `json:"package"`
	File      string           `json:"file"`
	Line      int              `json:"line"`
	Signature string           `json:"signature,omitempty"`
	// Selector is a copy-ready file selector (dir/file.go:Name or
	// dir/file.go:Recv.Method) that selects this declaration alone.
	Selector string `json:"selector,omitempty"`
}

// IdentityReport resolves a canonical symbol ID or an exact user-facing
// symbol spelling without silently choosing among ambiguous matches.
type IdentityReport struct {
	SchemaVersion string           `json:"schema_version"`
	Query         string           `json:"query"`
	Package       string           `json:"package,omitempty"`
	Status        string           `json:"status"`
	Matches       []SymbolIdentity `json:"matches"`
}

func symbolIdentity(s graph.SymbolNode) SymbolIdentity {
	return SymbolIdentity{
		StableID:  s.ID,
		Kind:      s.Kind,
		Name:      s.Name,
		Receiver:  s.Receiver,
		Package:   s.PackageName,
		File:      s.File,
		Line:      s.Line,
		Signature: s.Signature,
		Selector:  fileSelector(s),
	}
}

// Identity resolves exact canonical IDs case-sensitively. Other accepted
// forms use the same exact package/receiver/name grammar as exact call queries.
func Identity(g *graph.Graph, query string) IdentityReport {
	return IdentityInPackage(g, query, "")
}

// IdentityInPackage applies an optional exact Go package-name qualifier. The
// qualifier disambiguates the uncommon case where an in-package test and an
// external foo_test package produce the same module-rooted graph ID.
func IdentityInPackage(g *graph.Graph, query, packageName string) IdentityReport {
	query = strings.TrimSpace(query)
	packageName = strings.TrimSpace(packageName)
	report := IdentityReport{SchemaVersion: IdentitySchemaVersion, Query: query, Package: packageName, Status: "not_found", Matches: []SymbolIdentity{}}
	if g == nil || query == "" {
		return report
	}
	canonical := isFullyQualifiedID(query)
	inPackage := func(s graph.SymbolNode) bool {
		if packageName == "" || s.PackageName == packageName {
			return true
		}
		importPath, _, _ := strings.Cut(s.ID, "::")
		return importPath == packageName
	}
	for _, s := range g.Symbols {
		if !inPackage(s) {
			continue
		}
		matched := s.ID == query
		if !canonical {
			matched = matchSymbolExact(s, query)
		}
		if matched {
			report.Matches = append(report.Matches, symbolIdentity(s))
		}
	}
	// "pkg::Name" for a method: offer each method Name of that package, whose
	// stable ID spells the receiver ("pkg::(*T).Name").
	if canonical && len(report.Matches) == 0 {
		if importPath, name, ok := strings.Cut(query, "::"); ok && name != "" && !strings.ContainsAny(name, "().*") {
			for _, s := range g.Symbols {
				if s.Kind == graph.KindMethod && s.Name == name && inPackage(s) && strings.HasPrefix(s.ID, importPath+"::(") {
					report.Matches = append(report.Matches, symbolIdentity(s))
				}
			}
		}
	}
	if !canonical && len(report.Matches) > 1 {
		report.Matches = preferExactCaseIdentities(report.Matches, query)
	}
	sort.Slice(report.Matches, func(i, j int) bool { return report.Matches[i].StableID < report.Matches[j].StableID })
	switch len(report.Matches) {
	case 0:
		report.Status = "not_found"
	case 1:
		report.Status = "exact"
	default:
		report.Status = "ambiguous"
	}
	return report
}

// CoverageSymbol is one production symbol statically reachable from a test.
// Resolution is exact only when every edge in the representative path is
// statically resolved; any uncertain edge degrades the result to possible.
type CoverageSymbol struct {
	StableID   string           `json:"stable_id"`
	Kind       graph.SymbolKind `json:"kind"`
	Name       string           `json:"name"`
	Receiver   string           `json:"receiver,omitempty"`
	Package    string           `json:"package"`
	File       string           `json:"file"`
	Line       int              `json:"line"`
	Resolution string           `json:"resolution"`
	Depth      int              `json:"depth"`
	Path       []string         `json:"path"`
}

// CoverageReport is reverse test attribution: the transitive product-symbol
// set exercised by one unambiguous test according to the static graph.
type CoverageReport struct {
	SchemaVersion      string                       `json:"schema_version"`
	Query              string                       `json:"query"`
	Package            string                       `json:"package,omitempty"`
	Status             string                       `json:"status"`
	AnalysisPrecision  graph.PrecisionMode          `json:"analysis_precision"`
	TestCallResolution graph.TestCallResolutionMode `json:"test_call_resolution"`
	MatchedTests       []SymbolIdentity             `json:"matched_tests"`
	Symbols            []CoverageSymbol             `json:"symbols"`
	Limitations        []string                     `json:"limitations"`
}

// AttributingTest is one test with a representative static path to a selected
// product symbol. Resolution is exact only when every edge on that path is
// statically resolved.
type AttributingTest struct {
	StableID   string   `json:"stable_id"`
	Name       string   `json:"name"`
	Package    string   `json:"package"`
	File       string   `json:"file"`
	Line       int      `json:"line"`
	Resolution string   `json:"resolution"`
	Depth      int      `json:"depth"`
	Path       []string `json:"path"`
}

// TestsReport is reverse-transitive test attribution for one unambiguous
// product symbol. It complements the legacy direct Tests query without
// changing that command's result contract.
type TestsReport struct {
	SchemaVersion string `json:"schema_version"`
	Query         string `json:"query"`
	Package       string `json:"package,omitempty"`
	Status        string `json:"status"`
	// Summary counts every reaching test (within max_depth) by depth and
	// resolution before paging. Set by TransitiveTestsPage.
	Summary            *TestsSummary                `json:"summary,omitempty"`
	AnalysisPrecision  graph.PrecisionMode          `json:"analysis_precision"`
	TestCallResolution graph.TestCallResolutionMode `json:"test_call_resolution"`
	MatchedSymbols     []SymbolIdentity             `json:"matched_symbols"`
	Tests              []AttributingTest            `json:"tests"`
	// Paging fields are set by TransitiveTestsPage.
	MaxDepth    int      `json:"max_depth,omitempty"`
	Total       *int     `json:"total,omitempty"`
	Returned    *int     `json:"returned,omitempty"`
	Offset      *int     `json:"offset,omitempty"`
	Limit       int      `json:"limit,omitempty"`
	Truncated   *bool    `json:"truncated,omitempty"`
	NextCursor  *string  `json:"next_cursor,omitempty"`
	Limitations []string `json:"limitations"`
}

// TestsSummary counts reaching tests before paging.
type TestsSummary struct {
	Total       int              `json:"total"`
	Exact       int              `json:"exact"`
	Possible    int              `json:"possible"`
	ByDepth     []TestDepthCount `json:"by_depth"`
	BeyondDepth int              `json:"beyond_max_depth,omitempty"`
	NextCommand string           `json:"next_command,omitempty"`
}

// TestDepthCount counts the tests at one call depth.
type TestDepthCount struct {
	Depth    int `json:"depth"`
	Exact    int `json:"exact"`
	Possible int `json:"possible"`
}

type coverageState struct {
	id         string
	resolution string
	depth      int
	parent     string
}

type attributionLink struct {
	from       string
	to         string
	resolution string
}

type reverseAttributionState struct {
	id         string
	resolution string
	depth      int
	next       string
}

type symbolTestReach struct {
	exactCount    int
	possibleCount int
}

type attributionGraphData struct {
	links []attributionLink
	tests map[string]graph.SymbolNode
}

// Coverage attributes transitive static product reachability to one test. A
// short test name that exists in multiple packages is ambiguous and is never
// merged; callers can retry with the stable test symbol ID.
func Coverage(g *graph.Graph, query string, exactOnly bool) CoverageReport {
	return CoverageInPackage(g, query, "", exactOnly)
}

// CoverageInPackage applies an optional exact package-name qualifier to the
// test seed before traversing product calls.
func CoverageInPackage(g *graph.Graph, query, packageName string, exactOnly bool) CoverageReport {
	return NewSnapshot(g).Coverage(query, packageName, exactOnly)
}

func (snapshot *Snapshot) Coverage(query, packageName string, exactOnly bool) CoverageReport {
	g := snapshot.g
	report := CoverageReport{
		SchemaVersion:      CoverageSchemaVersion,
		Query:              strings.TrimSpace(query),
		Package:            strings.TrimSpace(packageName),
		Status:             "not_found",
		AnalysisPrecision:  graph.PrecisionAST,
		TestCallResolution: graph.TestCallResolutionAST,
		MatchedTests:       []SymbolIdentity{},
		Symbols:            []CoverageSymbol{},
		Limitations: []string{
			"Static call attribution is not runtime or branch coverage proof.",
			"Possible results may over-approximate dynamic dispatch or parser-only call targets.",
		},
	}
	if g == nil {
		return report
	}
	report.AnalysisPrecision = g.Build.EffectivePrecision()
	report.TestCallResolution = g.Build.EffectiveTestCallResolution()

	identity := IdentityInPackage(g, query, packageName)
	for _, match := range identity.Matches {
		if isTestFile(match.File) && match.Kind == graph.KindFunction && strings.HasPrefix(match.Name, "Test") {
			report.MatchedTests = append(report.MatchedTests, match)
		}
	}
	if len(report.MatchedTests) == 0 {
		return report
	}
	if len(report.MatchedTests) > 1 {
		report.Status = "ambiguous"
		return report
	}
	report.Status = "exact"
	test := report.MatchedTests[0]

	symbols, adjacency := snapshot.callIndex()

	best := make(map[string]coverageState)
	queue := make([]coverageState, 0)
	enqueue := func(state coverageState) {
		if state.id == "" || state.id == test.StableID {
			return
		}
		previous, exists := best[state.id]
		if exists {
			if previous.resolution == "exact" && state.resolution == "possible" {
				return
			}
			if previous.resolution == state.resolution && previous.depth <= state.depth {
				return
			}
		}
		best[state.id] = state
		queue = append(queue, state)
	}

	for _, edge := range g.TestEdges {
		if edge.TestFunc != test.Name || edge.File != test.File {
			continue
		}
		resolution := callResolution(edge.Resolution)
		if edge.TargetSymbolID != "" {
			enqueue(coverageState{id: edge.TargetSymbolID, resolution: resolution, depth: 1, parent: test.StableID})
			continue
		}
		for _, id := range snapshot.unresolvedTargets().receiverTargetIDs(edge.Target, test.Package, edge.QualifierType, edge.File) {
			enqueue(coverageState{id: id, resolution: "possible", depth: 1, parent: test.StableID})
		}
	}

	for head := 0; head < len(queue); head++ {
		state := queue[head]
		// Skip superseded possible work when an exact path was found later.
		if current := best[state.id]; current.resolution != state.resolution || current.depth != state.depth {
			continue
		}
		for _, edge := range adjacency[state.id] {
			edgeResolution := callResolution(edge.Resolution)
			resolution := state.resolution
			if edgeResolution == "possible" {
				resolution = "possible"
			}
			if edge.CalleeSymbolID != "" {
				enqueue(coverageState{id: edge.CalleeSymbolID, resolution: resolution, depth: state.depth + 1, parent: state.id})
				continue
			}
			if edge.Resolution == graph.CallResolutionFuncValue {
				continue
			}
			for _, id := range snapshot.unresolvedTargets().receiverTargetIDs(edge.CalleeRaw, symbols[state.id].PackageName, edge.QualifierType, edge.File) {
				enqueue(coverageState{id: id, resolution: "possible", depth: state.depth + 1, parent: state.id})
			}
		}
	}

	for id, state := range best {
		symbol, ok := symbols[id]
		if !ok || isTestFile(symbol.File) || symbol.Kind != graph.KindFunction && symbol.Kind != graph.KindMethod {
			continue
		}
		if exactOnly && state.resolution != "exact" {
			continue
		}
		report.Symbols = append(report.Symbols, CoverageSymbol{
			StableID: id, Kind: symbol.Kind, Name: symbol.Name, Receiver: symbol.Receiver,
			Package: symbol.PackageName, File: symbol.File, Line: symbol.Line,
			Resolution: state.resolution, Depth: state.depth, Path: coveragePath(best, test.StableID, state),
		})
	}
	sort.Slice(report.Symbols, func(i, j int) bool {
		if report.Symbols[i].Resolution != report.Symbols[j].Resolution {
			return report.Symbols[i].Resolution == "exact"
		}
		if report.Symbols[i].Depth != report.Symbols[j].Depth {
			return report.Symbols[i].Depth < report.Symbols[j].Depth
		}
		return report.Symbols[i].StableID < report.Symbols[j].StableID
	})
	return report
}

// TransitiveTests returns every test with a static path to one unambiguous
// symbol. Direct Tests results remain available separately for compatibility.
func TransitiveTests(g *graph.Graph, query string, exactOnly bool) TestsReport {
	return TransitiveTestsInPackage(g, query, "", exactOnly)
}

// TransitiveTestsInPackage applies an optional exact package-name qualifier to
// the selected product symbol before traversing the reverse call graph.
func TransitiveTestsInPackage(g *graph.Graph, query, packageName string, exactOnly bool) TestsReport {
	return NewSnapshot(g).TransitiveTests(query, packageName, exactOnly)
}

func (snapshot *Snapshot) TransitiveTests(query, packageName string, exactOnly bool) TestsReport {
	g := snapshot.g
	report := TestsReport{
		SchemaVersion:      TestsSchemaVersion,
		Query:              strings.TrimSpace(query),
		Package:            strings.TrimSpace(packageName),
		Status:             "not_found",
		AnalysisPrecision:  graph.PrecisionAST,
		TestCallResolution: graph.TestCallResolutionAST,
		MatchedSymbols:     []SymbolIdentity{},
		Tests:              []AttributingTest{},
		Limitations: []string{
			"Static test attribution is not runtime or branch coverage proof.",
			"Possible results may over-approximate dynamic dispatch or parser-only call targets.",
		},
	}
	if g == nil {
		return report
	}
	report.AnalysisPrecision = g.Build.EffectivePrecision()
	report.TestCallResolution = g.Build.EffectiveTestCallResolution()

	identity := IdentityInPackage(g, query, packageName)
	for _, match := range identity.Matches {
		if !isTestFile(match.File) && (match.Kind == graph.KindFunction || match.Kind == graph.KindMethod) {
			report.MatchedSymbols = append(report.MatchedSymbols, match)
		}
	}
	if len(report.MatchedSymbols) == 0 {
		return report
	}
	if len(report.MatchedSymbols) > 1 {
		report.Status = "ambiguous"
		return report
	}
	report.Status = "exact"
	target := report.MatchedSymbols[0]

	attribution, best := snapshot.reverseSelectionReach(target.StableID)

	for id, state := range best {
		symbol, ok := attribution.tests[id]
		if !ok || exactOnly && state.resolution != "exact" {
			continue
		}
		report.Tests = append(report.Tests, AttributingTest{
			StableID: symbol.ID, Name: symbol.Name, Package: symbol.PackageName, File: symbol.File, Line: symbol.Line,
			Resolution: state.resolution, Depth: state.depth, Path: reverseAttributionPath(best, attribution.tests, target.StableID, state),
		})
	}
	// Nearest tests first: depth, then exact before possible.
	sort.Slice(report.Tests, func(i, j int) bool {
		if report.Tests[i].Depth != report.Tests[j].Depth {
			return report.Tests[i].Depth < report.Tests[j].Depth
		}
		if report.Tests[i].Resolution != report.Tests[j].Resolution {
			return report.Tests[i].Resolution == "exact"
		}
		if report.Tests[i].StableID != report.Tests[j].StableID {
			return report.Tests[i].StableID < report.Tests[j].StableID
		}
		if report.Tests[i].Package != report.Tests[j].Package {
			return report.Tests[i].Package < report.Tests[j].Package
		}
		return report.Tests[i].File < report.Tests[j].File
	})
	return report
}

// reverseTestReach walks attribution links backwards from targetID and returns
// the best (exact before possible, then shallowest) path state for every node
// that reaches it. Traversal stops at test entry points other than targetID.
func (snapshot *Snapshot) reverseTestReach(targetID string) (attributionGraphData, map[string]reverseAttributionState) {
	attribution, reverse := snapshot.attributionIndex()
	return attribution, reverseReach(targetID, attribution, reverse, nil)
}

// reverseReach is the walk of reverseTestReach over the links of reverse and,
// for test selection, those of extra.
func reverseReach(targetID string, attribution attributionGraphData, reverse, extra map[string][]attributionLink) map[string]reverseAttributionState {
	best := map[string]reverseAttributionState{
		targetID: {id: targetID, resolution: "exact"},
	}
	queue := []reverseAttributionState{best[targetID]}
	enqueue := func(state reverseAttributionState) {
		previous, exists := best[state.id]
		if exists && !betterAttributionPath(state.resolution, state.depth, previous.resolution, previous.depth) {
			return
		}
		best[state.id] = state
		queue = append(queue, state)
	}

	for head := 0; head < len(queue); head++ {
		state := queue[head]
		current := best[state.id]
		if current.resolution != state.resolution || current.depth != state.depth || current.next != state.next {
			continue
		}
		if _, isTest := attribution.tests[state.id]; state.id != targetID && isTest {
			continue
		}
		for _, links := range [][]attributionLink{reverse[state.id], extra[state.id]} {
			for _, link := range links {
				resolution := state.resolution
				if link.resolution == "possible" {
					resolution = "possible"
				}
				enqueue(reverseAttributionState{id: link.from, resolution: resolution, depth: state.depth + 1, next: state.id})
			}
		}
	}
	return best
}

func betterAttributionPath(resolution string, depth int, previousResolution string, previousDepth int) bool {
	if resolution != previousResolution {
		return resolution == "exact"
	}
	return depth < previousDepth
}

func reverseAttributionPath(best map[string]reverseAttributionState, tests map[string]graph.SymbolNode, targetID string, state reverseAttributionState) []string {
	path := make([]string, 0, state.depth+1)
	seen := make(map[string]bool, state.depth+1)
	for {
		pathID := state.id
		if test, ok := tests[state.id]; ok {
			pathID = test.ID
		}
		path = append(path, pathID)
		if state.id == targetID || state.next == "" || seen[state.next] {
			break
		}
		seen[state.id] = true
		next, ok := best[state.next]
		if !ok {
			break
		}
		state = next
	}
	return path
}

func isTestEntrySymbol(symbol graph.SymbolNode) bool {
	if symbol.Kind != graph.KindFunction || !isTestFile(symbol.File) || isTestMainSymbol(symbol) {
		return false
	}
	return isGoTestEntryName(symbol.Name, "Test") ||
		isGoTestEntryName(symbol.Name, "Benchmark") ||
		isGoTestEntryName(symbol.Name, "Fuzz") ||
		isGoTestEntryName(symbol.Name, "Example")
}

func isGoTestEntryName(name, prefix string) bool {
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	suffix := strings.TrimPrefix(name, prefix)
	if suffix == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(suffix)
	return !unicode.IsLower(r)
}

func testAttributionNode(symbol graph.SymbolNode) string {
	return symbol.ID + "\x00test\x00" + symbol.PackageName + "\x00" + path.Clean(symbol.File)
}

func buildAttributionGraph(g *graph.Graph) attributionGraphData {
	if g == nil {
		return attributionGraphData{tests: make(map[string]graph.SymbolNode)}
	}
	symbols := make(map[string]graph.SymbolNode, len(g.Symbols))
	testsBySite := make(map[string][]string)
	tests := make(map[string]graph.SymbolNode)
	for _, symbol := range g.Symbols {
		symbols[symbol.ID] = symbol
		if isTestEntrySymbol(symbol) {
			node := testAttributionNode(symbol)
			tests[node] = symbol
			key := symbol.Name + "\x00" + path.Clean(symbol.File)
			testsBySite[key] = append(testsBySite[key], node)
		}
	}
	for key := range testsBySite {
		sort.Strings(testsBySite[key])
	}

	// Links name their nodes by number until all are known: millions of
	// concatenated symbol names would outweigh the graph.
	type linkKey struct {
		from, to int32
		exact    bool
	}
	seen := make(map[linkKey]struct{})
	numbers := make(map[string]int32)
	var names []string
	number := func(name string) int32 {
		n, ok := numbers[name]
		if !ok {
			n = int32(len(names))
			numbers[name], names = n, append(names, name)
		}
		return n
	}
	targetIndex := newUnresolvedTargetIndex(g)
	resolvedTargets := make(map[string][]string)
	resolveTargets := func(raw, callerPackage, qualifierType, file string) []string {
		key := raw + "\x00" + callerPackage
		if qualifierType != "" {
			key += "\x00" + qualifierType + "\x00" + file
		}
		if ids, ok := resolvedTargets[key]; ok {
			return ids
		}
		ids := targetIndex.receiverTargetIDs(raw, callerPackage, qualifierType, file)
		resolvedTargets[key] = ids
		return ids
	}
	add := func(from, to, resolution string) {
		if from == "" || to == "" || from == to {
			return
		}
		seen[linkKey{from: number(from), to: number(to), exact: resolution == "exact"}] = struct{}{}
	}
	addPackageVariableLinks(g, symbols, testsBySite, add)

	for _, call := range g.Calls {
		if call.CallerSymbolID == "" {
			continue
		}
		fromIDs := []string{call.CallerSymbolID}
		if testIDs := testsBySite[call.CallerName+"\x00"+path.Clean(call.File)]; len(testIDs) > 0 {
			fromIDs = testIDs
		}
		resolution := callResolution(call.Resolution)
		if call.CalleeSymbolID != "" {
			for _, from := range fromIDs {
				add(from, call.CalleeSymbolID, resolution)
			}
			continue
		}
		if call.Resolution == graph.CallResolutionFuncValue {
			// A function-value call names no declaration.
			continue
		}
		for _, from := range fromIDs {
			callerPackage := symbols[call.CallerSymbolID].PackageName
			if test, ok := tests[from]; ok {
				callerPackage = test.PackageName
			}
			for _, id := range resolveTargets(call.CalleeRaw, callerPackage, call.QualifierType, call.File) {
				add(from, id, "possible")
			}
		}
	}
	for _, edge := range g.TestEdges {
		fromIDs := testsBySite[edge.TestFunc+"\x00"+path.Clean(edge.File)]
		if len(fromIDs) == 0 || edge.Resolution == graph.CallResolutionFuncValue {
			continue
		}
		resolution := callResolution(edge.Resolution)
		for _, from := range fromIDs {
			if edge.TargetSymbolID != "" {
				add(from, edge.TargetSymbolID, resolution)
				continue
			}
			for _, id := range resolveTargets(edge.Target, tests[from].PackageName, edge.QualifierType, edge.File) {
				add(from, id, "possible")
			}
		}
	}
	links := make([]attributionLink, 0, len(seen))
	for key := range seen {
		resolution := "possible"
		if key.exact {
			resolution = "exact"
		}
		links = append(links, attributionLink{from: names[key.from], to: names[key.to], resolution: resolution})
	}
	slices.SortFunc(links, func(a, b attributionLink) int {
		return cmp.Or(strings.Compare(a.to, b.to), strings.Compare(a.from, b.from), strings.Compare(a.resolution, b.resolution))
	})
	return attributionGraphData{links: links, tests: tests}
}

// groupLinks maps each node to its links, which must be adjacent. The groups
// share the storage of links.
func groupLinks(links []attributionLink, node func(attributionLink) string) map[string][]attributionLink {
	groups := make(map[string][]attributionLink)
	for start := 0; start < len(links); {
		end := start + 1
		for end < len(links) && node(links[end]) == node(links[start]) {
			end++
		}
		groups[node(links[start])] = links[start:end:end]
		start = end
	}
	return groups
}

// testBatchWords is the number of 64-test words computeTestReachability
// follows through the graph at a time.
const testBatchWords = 32

func (snapshot *Snapshot) computeTestReachability() map[string]symbolTestReach {
	g := snapshot.g
	if g == nil {
		return map[string]symbolTestReach{}
	}
	attribution, _ := snapshot.attributionIndex()
	testIDs := slices.Sorted(maps.Keys(attribution.tests))

	numbers := make(map[string]int32)
	var names []string
	number := func(name string) int32 {
		n, ok := numbers[name]
		if !ok {
			n = int32(len(names))
			numbers[name], names = n, append(names, name)
		}
		return n
	}
	tests := make([]int32, len(testIDs))
	for index, id := range testIDs {
		tests[index] = number(id)
	}
	// The links from node n are at targets[first[n]:first[n+1]].
	from := make([]int32, len(attribution.links))
	for index, link := range attribution.links {
		from[index] = number(link.from)
		number(link.to)
	}
	first := make([]int32, len(names)+1)
	for _, node := range from {
		first[node+1]++
	}
	for node := range names {
		first[node+1] += first[node]
	}
	type target struct {
		node  int32
		exact bool
	}
	targets := make([]target, len(from))
	next := slices.Clone(first)
	for index, link := range attribution.links {
		targets[next[from[index]]] = target{node: numbers[link.to], exact: link.resolution == "exact"}
		next[from[index]]++
	}

	type reachBits struct{ exact, possible [testBatchWords]uint64 }
	reached := make([]reachBits, len(names))
	counts := make([]symbolTestReach, len(names))
	queued := make([]bool, len(names))
	var queue []int32
	for batch := range slices.Chunk(tests, 64*testBatchWords) {
		clear(reached)
		queue = queue[:0]
		for index, node := range batch {
			reached[node].exact[index/64] |= uint64(1) << uint(index%64)
			queue = append(queue, node)
			queued[node] = true
		}
		words := (len(batch) + 63) / 64
		for head := 0; head < len(queue); head++ {
			node := queue[head]
			queued[node] = false
			source := &reached[node]
			for _, link := range targets[first[node]:first[node+1]] {
				destination := &reached[link.node]
				changed := false
				for word := range words {
					exact, possible := destination.exact[word], destination.possible[word]|source.possible[word]
					if link.exact {
						exact |= source.exact[word]
					} else {
						possible |= source.exact[word]
					}
					changed = changed || exact != destination.exact[word] || possible != destination.possible[word]
					destination.exact[word], destination.possible[word] = exact, possible
				}
				if changed && !queued[link.node] {
					queued[link.node] = true
					queue = append(queue, link.node)
				}
			}
		}
		for node := range reached {
			bitsOf := &reached[node]
			for word := range words {
				counts[node].exactCount += bits.OnesCount64(bitsOf.exact[word])
				counts[node].possibleCount += bits.OnesCount64(bitsOf.possible[word] &^ bitsOf.exact[word])
			}
		}
	}

	reach := make(map[string]symbolTestReach)
	for _, symbol := range g.Symbols {
		if node, ok := numbers[symbol.ID]; ok && counts[node] != (symbolTestReach{}) {
			reach[symbol.ID] = counts[node]
		}
	}
	return reach
}

func coveragePath(best map[string]coverageState, testID string, state coverageState) []string {
	reversed := make([]string, 0, state.depth+1)
	seen := make(map[string]bool, state.depth)
	for {
		reversed = append(reversed, state.id)
		if state.parent == testID {
			reversed = append(reversed, testID)
			break
		}
		if state.parent == "" || seen[state.parent] {
			// Defensive fallback for malformed legacy graphs. Coverage traversal
			// is finite independently, and the incomplete path remains explicit.
			break
		}
		seen[state.parent] = true
		parent, ok := best[state.parent]
		if !ok {
			break
		}
		state = parent
	}
	for left, right := 0, len(reversed)-1; left < right; left, right = left+1, right-1 {
		reversed[left], reversed[right] = reversed[right], reversed[left]
	}
	return reversed
}

func callResolution(resolution graph.CallResolution) string {
	if resolution == graph.CallResolutionStatic || resolution == graph.CallResolutionSynthetic {
		return "exact"
	}
	return "possible"
}

// unresolvedTargetIndex groups callable symbols by lower-cased name so a raw
// parser target is compared only with symbols whose name can occur in it,
// instead of with every symbol in the graph. The index is immutable after
// construction and safe for concurrent use.
type unresolvedTargetIndex struct {
	g         *graph.Graph
	byName    map[string][]int
	receivers *receiverTypeIndex
	// qualifiers maps a file to the name it imports each package under.
	qualifiers map[string]map[string]string
}

func newUnresolvedTargetIndex(g *graph.Graph) *unresolvedTargetIndex {
	index := &unresolvedTargetIndex{g: g, byName: make(map[string][]int)}
	if g == nil {
		return index
	}
	index.receivers = newReceiverTypeIndex(g)
	index.qualifiers = importQualifiers(g)
	for position, symbol := range g.Symbols {
		if symbol.Kind != graph.KindFunction && symbol.Kind != graph.KindMethod {
			continue
		}
		key := strings.ToLower(symbol.Name)
		index.byName[key] = append(index.byName[key], position)
	}
	return index
}

// unresolvedTargetSeparators covers every character that can sit between a
// symbol name and the rest of a selector, stable ID, or file selector.
const unresolvedTargetSeparators = ".:()*/[], \t"

// unresolvedCandidateNames returns every lower-cased token of raw that could equal a
// matching symbol's name. It is a superset of the names matchSymbolExact and
// the short-name fallback can accept, so filtering by it never drops a match.
func unresolvedCandidateNames(raw, name string) []string {
	names := map[string]struct{}{strings.ToLower(raw): {}, strings.ToLower(name): {}}
	addTokens := func(value, separators string) {
		for _, token := range strings.FieldsFunc(strings.ToLower(value), func(r rune) bool {
			return strings.ContainsRune(separators, r)
		}) {
			names[token] = struct{}{}
		}
	}
	addTokens(raw, unresolvedTargetSeparators)
	// Keep generic instantiation brackets for names that contain them.
	addTokens(raw, ".:()*/, \t")
	// matchSymbolExact compares after removing "(", ")", "*", and spaces,
	// which can join adjacent fragments.
	addTokens(selectorNormalizer.Replace(raw), ".:/[]")
	out := make([]string, 0, len(names))
	for token := range names {
		out = append(out, token)
	}
	return out
}

func (index *unresolvedTargetIndex) targetIDs(raw, callerPackage string) []string {
	return index.receiverTargetIDs(raw, callerPackage, "", "")
}

// receiverTargetIDs is targetIDs for a call written in file whose receiver
// root has the lexical type qualifierType (CallEdge.QualifierType): methods
// of a provably different receiver type are dropped.
func (index *unresolvedTargetIndex) receiverTargetIDs(raw, callerPackage, qualifierType, file string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || index.g == nil {
		return nil
	}
	name := raw
	if position := strings.LastIndex(name, "."); position >= 0 {
		name = name[position+1:]
	}
	if position := strings.Index(name, "["); position >= 0 {
		name = name[:position]
	}
	var positions []int
	for _, token := range unresolvedCandidateNames(raw, name) {
		positions = append(positions, index.byName[token]...)
	}
	sort.Ints(positions)
	seen := make(map[string]bool)
	var ids []string
	for _, position := range positions {
		symbol := index.g.Symbols[position]
		matched := matchSymbolExact(symbol, raw)
		if !matched && symbol.Name == name {
			matched = strings.Contains(raw, ".") || symbol.PackageName == callerPackage
		}
		// raw is Go source, where case matters: string(x) calls no String.
		if matched && (!strings.Contains(raw, symbol.Name) || symbol.Kind == graph.KindMethod && index.predeclaredCall(raw, file)) {
			matched = false
		}
		if matched && file != "" && strings.Contains(symbol.ID, "::") {
			matched = index.qualifierMayCall(raw, file, symbol)
		}
		if matched && qualifierType != "" && symbol.Kind == graph.KindMethod {
			qualifier, _ := splitRawCallee(raw)
			if qualifier == "" {
				matched = index.receivers.mayCall(qualifierType, file, symbol)
			} else {
				matched = !index.receivers.excludes(qualifier, qualifierType, file, symbol)
			}
		}
		if matched && !seen[symbol.ID] {
			seen[symbol.ID] = true
			ids = append(ids, symbol.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

// predeclaredCall reports whether an unresolved call spelled raw in file is a
// builtin call or a conversion such as len(x) or string(x). The parser spells
// a method call on a call result, open().len(), the same way; only where types
// were known is an unresolved one certain not to be a method.
func (index *unresolvedTargetIndex) predeclaredCall(raw, file string) bool {
	if types.Universe.Lookup(raw) == nil || index.g.Build.EffectivePrecision() != graph.PrecisionPrecise {
		return false
	}
	return file != "" && (!strings.HasSuffix(file, "_test.go") || index.g.Build.TestCallResolution == graph.TestCallResolutionTyped)
}

// FilterUntested excludes repository-relative source paths using path.Match
// syntax. A trailing /** matches every descendant. Matching is lexical and
// never reads the filesystem.
func FilterUntested(results []UntestedResult, excludes []string) ([]UntestedResult, error) {
	normalized := make([]string, 0, len(excludes))
	for _, pattern := range excludes {
		pattern = strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(pattern), "\\", "/"), "./")
		if pattern == "" {
			continue
		}
		probe := pattern
		if strings.HasSuffix(probe, "/**") {
			probe = strings.TrimSuffix(probe, "/**") + "/*"
		}
		if _, err := path.Match(probe, "probe"); err != nil {
			return nil, err
		}
		normalized = append(normalized, pattern)
	}
	filtered := make([]UntestedResult, 0, len(results))
	for _, result := range results {
		file := strings.TrimPrefix(strings.ReplaceAll(result.File, "\\", "/"), "./")
		excluded := false
		for _, pattern := range normalized {
			if prefix := strings.TrimSuffix(pattern, "/**"); prefix != pattern && (file == prefix || strings.HasPrefix(file, prefix+"/")) {
				excluded = true
				break
			}
			if matched, _ := path.Match(pattern, file); matched {
				excluded = true
				break
			}
		}
		if !excluded {
			filtered = append(filtered, result)
		}
	}
	return filtered, nil
}

// ResolveTestEntries returns the Test, Benchmark, Fuzz and Example functions
// that term selects exactly: a case-sensitive spelling first, then a
// case-insensitive one.
func ResolveTestEntries(g *graph.Graph, term string) []graph.SymbolNode {
	if g == nil || strings.TrimSpace(term) == "" {
		return nil
	}
	for _, match := range []func(graph.SymbolNode, string) bool{exactCaseSymbolMatch, matchSymbolExact} {
		var entries []graph.SymbolNode
		for _, symbol := range g.Symbols {
			if isTestEntrySymbol(symbol) && match(symbol, term) {
				entries = append(entries, symbol)
			}
		}
		if len(entries) > 0 {
			return entries
		}
	}
	return nil
}

// preferExactCaseIdentities is preferExactCase for identity matches.
func preferExactCaseIdentities(matches []SymbolIdentity, query string) []SymbolIdentity {
	bare := suggestionBareName(query)
	if bare == "" {
		return matches
	}
	var exact []SymbolIdentity
	for _, match := range matches {
		if match.Name == bare {
			exact = append(exact, match)
		} else if !strings.EqualFold(match.Name, bare) {
			return matches
		}
	}
	if len(exact) == 0 {
		return matches
	}
	return exact
}

// importQualifiers maps each file to the name it imports each package under.
func importQualifiers(g *graph.Graph) map[string]map[string]string {
	qualifiers := make(map[string]map[string]string)
	for _, edge := range g.Imports {
		qualifier := edge.Alias
		if qualifier == "_" {
			continue
		}
		if qualifier == "" {
			qualifier = path.Base(edge.ImportPath)
		}
		byPath := qualifiers[edge.FromFile]
		if byPath == nil {
			byPath = make(map[string]string)
			qualifiers[edge.FromFile] = byPath
		}
		byPath[edge.ImportPath] = qualifier
	}
	return qualifiers
}

// qualifierMayCall applies Go's selector rules to an unresolved call spelled
// raw in file: "q.Name" with q an imported package name calls that package's
// function Name and no method; a function is called only unqualified or
// through the name its package is imported under.
func (index *unresolvedTargetIndex) qualifierMayCall(raw, file string, symbol graph.SymbolNode) bool {
	qualifier, _ := splitRawCallee(raw)
	if qualifier == "" {
		return true
	}
	imports := index.qualifiers[file]
	isImport := false
	for _, name := range imports {
		if name == qualifier {
			isImport = true
			break
		}
	}
	if symbol.Kind == graph.KindMethod {
		return !isImport
	}
	return imports[symbolPackagePath(symbol.ID)] == qualifier
}

// ResolveTestHelpers returns the functions and methods declared in _test.go
// files that are not test entry points (Test, Benchmark, Fuzz, Example) and
// match term exactly. Exact-case matches win. packageName, when set, keeps
// only helpers of that package.
func ResolveTestHelpers(g *graph.Graph, term, packageName string) []graph.SymbolNode {
	if g == nil || strings.TrimSpace(term) == "" {
		return nil
	}
	file, name, hasFile := splitFileSelector(term)
	for _, match := range []func(graph.SymbolNode, string) bool{exactCaseSymbolMatch, matchSymbolExact} {
		var helpers []graph.SymbolNode
		for _, symbol := range g.Symbols {
			if symbol.Kind != graph.KindFunction && symbol.Kind != graph.KindMethod {
				continue
			}
			if !isTestFile(symbol.File) || isTestEntrySymbol(symbol) {
				continue
			}
			if packageName != "" && symbol.PackageName != packageName {
				continue
			}
			if hasFile {
				if (symbol.File == file || strings.HasSuffix(symbol.File, "/"+file)) && (symbol.Name == name || matchSymbolExact(symbol, name)) {
					helpers = append(helpers, symbol)
				}
				continue
			}
			if match(symbol, term) {
				helpers = append(helpers, symbol)
			}
		}
		if len(helpers) > 0 || hasFile {
			return helpers
		}
	}
	return nil
}

// isTestMainSymbol reports whether symbol is a package's TestMain(*testing.M):
// the test binary's entry point, not a test that -run can select. A change to
// it affects every test of its package.
func isTestMainSymbol(symbol graph.SymbolNode) bool {
	return symbol.Kind == graph.KindFunction && symbol.Name == "TestMain" && isTestFile(symbol.File) &&
		(symbol.Signature == "" || strings.Contains(symbol.Signature, "testing.M"))
}
