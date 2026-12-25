package search

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ozgurcd/gograph/internal/buildctx"
	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/parallel"
	"github.com/ozgurcd/gograph/internal/pathrank"
	"github.com/ozgurcd/gograph/internal/scanner"
	"github.com/ozgurcd/gograph/internal/sourcefs"
)

func normalizeSymbolName(name string) string {
	name = strings.TrimPrefix(name, "(")
	if idx := strings.Index(name, ")."); idx >= 0 {
		name = name[idx+2:]
	}
	if idx := strings.LastIndex(name, "."); idx >= 0 {
		name = name[idx+1:]
	}
	return strings.ToLower(name)
}

// isFullyQualifiedID reports whether the user-supplied query looks like a
// full SymbolNode.ID — recognisable by the "::" separator the parser uses
// between an import path and the symbol's bare name
// (e.g. "github.com/foo/bar::(*Service).Validate"). Query commands use this
// to switch from fuzzy substring matching against bare names to exact
// matching against CalleeSymbolID/CallerSymbolID. The short-name UX is
// preserved: "Validate" still works as before; "pkg::(*S).Validate"
// disambiguates between methods that happen to share a short name.
func isFullyQualifiedID(s string) bool {
	return strings.Contains(s, "::")
}

// Path finds the best call chain from symbol `from` to symbol `to`. Competing
// paths are ranked by certainty, visible length, production/test provenance,
// typed/heuristic resolution, and a canonical tie-breaker. It returns the
// selected chain as Result values ordered from source to destination. An empty
// slice means no path was found. Both names are matched case-insensitively as
// substrings so partial names work; package-qualified names like "cli.Run" are
// normalized to just "Run".
func Path(g *graph.Graph, from, to string, includeTests bool) []Result {
	// File, package-path and ID selectors name one declaration: walk from or
	// to its stable ID. AST call edges carry no callee IDs, so the destination
	// also matches through the same per-symbol matcher callers uses.
	var toMatcher *callTargetMatcher
	if pathDeclarationSelector(from) {
		symbol, ok := pathSelectorSymbol(g, from)
		if !ok {
			return nil
		}
		from = symbol.ID
	}
	if pathDeclarationSelector(to) {
		symbol, ok := pathSelectorSymbol(g, to)
		if !ok {
			return nil
		}
		to = symbol.ID
		toMatcher = newSymbolCallMatcher(g, symbol)
	}
	fl := normalizeSymbolName(from)
	tl := normalizeSymbolName(to)
	fromFQ := isFullyQualifiedID(from)
	toFQ := isFullyQualifiedID(to)

	// Matchers accept either a CallerName/CalleeRaw (substring) OR a full
	// SymbolNode.ID (exact, when the user gave an FQ query). Path treats
	// from/to symmetrically — both can be FQ to disambiguate same-named
	// methods, or short for the legacy fuzzy UX.
	//
	// IMPORTANT: matchesToName must NOT fire when the user gave an FQ
	// destination. normalizeSymbolName strips an FQ down to its bare name
	// ("pkg::(*A).Validate" → "validate"), and falling back to a substring
	// match on that would terminate on the first node containing "validate"
	// regardless of receiver — defeating the whole point of FQ disambiguation.
	matchesFromName := func(s string) bool {
		if fromFQ {
			return false
		}
		return strings.Contains(strings.ToLower(s), fl)
	}
	matchesToName := func(s string) bool {
		if toFQ {
			return false
		}
		return strings.Contains(strings.ToLower(s), tl)
	}
	matchesToID := func(id string) bool { return toFQ && id != "" && id == to }
	matchesToEdge := func(edge graph.CallEdge) bool {
		if matchesToID(edge.CalleeSymbolID) {
			return true
		}
		return toMatcher != nil && edge.CalleeSymbolID == "" && toMatcher.matches(edge, edge.CallerSymbolID)
	}

	// Build adjacency keyed by caller NAME (legacy) and by CallerSymbolID
	// (precise). The BFS below walks both maps so an edge is reachable
	// whether the node was added by name or by ID.
	adj := make(map[string][]*graph.CallEdge)
	adjLower := make(map[string][]*graph.CallEdge)
	adjByID := make(map[string][]*graph.CallEdge)
	for i := range g.Calls {
		c := &g.Calls[i]
		if !includeTests && isTestFile(c.File) {
			continue
		}
		adj[c.CallerName] = append(adj[c.CallerName], c)
		adjLower[strings.ToLower(c.CallerName)] = append(adjLower[strings.ToLower(c.CallerName)], c)
		// A method's edges are recorded under "(*Recv).Name", but an AST hop
		// into it arrives at the bare callee name; index the bare name too so
		// the walk can continue through methods.
		if bare := pathBareCallerName(c.CallerName); bare != c.CallerName {
			adjLower[strings.ToLower(bare)] = append(adjLower[strings.ToLower(bare)], c)
		}
		if c.CallerSymbolID != "" {
			adjByID[c.CallerSymbolID] = append(adjByID[c.CallerSymbolID], c)
		}
	}

	// Search all relevant rank classes instead of returning the first BFS hit.
	// A later possible/test/heuristic edge can erase a prefix's categorical
	// advantage, so each node retains one best path per categorical class.
	type state struct {
		node string
		path []*graph.CallEdge
	}
	var queue pathrank.Queue[state]
	best := make(map[string]pathrank.Rank)
	push := func(next state, rank pathrank.Rank) {
		key := next.node + "\x00" + rank.ClassKey()
		if previous, ok := best[key]; ok && !rank.Less(previous) {
			return
		}
		best[key] = rank
		queue.Push(next, rank)
	}
	seed := func(node string) {
		push(state{node: node}, pathrank.Rank{Tie: "seed:" + node})
	}
	for _, c := range g.Calls {
		seedByName := matchesFromName(c.CallerName)
		seedByID := fromFQ && c.CallerSymbolID == from
		if seedByName || seedByID {
			seed(c.CallerName)
		}
		// When the FROM query is an FQ ID, also seed by that exact ID so
		// the BFS can walk via adjByID without name conflation.
		if seedByID {
			seed(c.CallerSymbolID)
		}
	}
	for _, s := range g.Symbols {
		node := s.Name
		if strings.HasPrefix(s.ID, "(") {
			if idx := strings.Index(s.ID, ")"); idx > 0 {
				node = s.ID[idx+1:]
			}
		}
		if matchesFromName(node) {
			seed(node)
		}
		if fromFQ && s.ID == from {
			seed(s.ID)
		}
	}

	edgeKey := func(edge *graph.CallEdge) string {
		return edge.CallerSymbolID + "\x00" + edge.CallerName + "\x00" + edge.CalleeSymbolID + "\x00" + edge.CalleeRaw + "\x00" + edge.Resolution.String() + fmt.Sprintf("\x00%t\x00%t", edge.Synthetic, edge.Precise) + "\x00" + edge.File + fmt.Sprintf("\x00%09d\x00%09d", edge.Line, edge.Column)
	}
	outgoing := func(node string) []*graph.CallEdge {
		candidates := append([]*graph.CallEdge(nil), adj[node]...)
		candidates = append(candidates, adjByID[node]...)
		candidates = append(candidates, adjLower[strings.ToLower(node)]...)
		byKey := make(map[string]*graph.CallEdge, len(candidates))
		for _, edge := range candidates {
			byKey[edgeKey(edge)] = edge
		}
		keys := make([]string, 0, len(byKey))
		for key := range byKey {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		result := make([]*graph.CallEdge, 0, len(keys))
		for _, key := range keys {
			result = append(result, byKey[key])
		}
		return result
	}

	enqueueEdge := func(cur state, rank pathrank.Rank, edge *graph.CallEdge) {
		nextNode := edge.CalleeRaw
		if strings.Contains(nextNode, ".") {
			normalized := normalizeSymbolName(nextNode)
			parts := strings.Split(normalized, ".")
			nextNode = parts[len(parts)-1]
		}
		newPath := make([]*graph.CallEdge, len(cur.path)+1)
		copy(newPath, cur.path)
		newPath[len(cur.path)] = edge
		certainty := pathrank.Exact
		if edge.Resolution == graph.CallResolutionCHA || edge.CalleeSymbolID == "" {
			certainty = pathrank.Possible
		}
		nextRank := rank.Extend(certainty, !edge.Synthetic, isTestFile(edge.File), edge.Resolution == 0, false, edgeKey(edge))
		nodes := []string{nextNode, edge.CalleeRaw, edge.CalleeSymbolID}
		if toFQ && matchesToEdge(*edge) {
			// Name-keyed nodes conflate same-named functions; an edge into the
			// selected destination is also queued under its ID so a longer
			// path to it is not discarded behind a shorter one to a namesake.
			nodes = append(nodes, to)
		}
		seen := make(map[string]bool, len(nodes))
		for _, node := range nodes {
			if node == "" || seen[node] {
				continue
			}
			seen[node] = true
			candidateRank := nextRank
			candidateRank.Tie += "\x1f" + node
			push(state{node: node, path: newPath}, candidateRank)
		}
	}

	for {
		cur, rank, ok := queue.Pop()
		if !ok {
			break
		}
		if current := best[cur.node+"\x00"+rank.ClassKey()]; current != rank {
			continue
		}

		// Termination: either the current node name matches (legacy fuzzy
		// match) OR the last edge's CalleeSymbolID matches an FQ to-query.
		matched := matchesToName(cur.node)
		if !matched && len(cur.path) > 0 {
			last := cur.path[len(cur.path)-1]
			if matchesToEdge(*last) {
				matched = true
			}
		}
		if matched && len(cur.path) > 0 {
			var chain []Result
			for _, edge := range cur.path {
				if edge.Synthetic {
					continue
				}
				chain = append(chain, Result{
					Kind:   "path",
					Name:   edge.CallerName,
					File:   edge.File,
					Line:   edge.Line,
					Detail: fmt.Sprintf("calls %s", edge.CalleeRaw),
					Score:  10,
				})
			}
			last := cur.path[len(cur.path)-1]
			destinationFile, destinationLine := last.File, last.Line
			if last.CalleeSymbolID == "" && toMatcher != nil && len(toMatcher.targets) == 1 {
				destinationFile, destinationLine = toMatcher.targets[0].File, toMatcher.targets[0].Line
			} else if last.CalleeSymbolID != "" {
				for _, symbol := range g.Symbols {
					if symbol.ID == last.CalleeSymbolID {
						destinationFile, destinationLine = symbol.File, symbol.Line
						break
					}
				}
			}
			chain = append(chain, Result{
				Kind:   "path",
				Name:   last.CalleeRaw,
				File:   destinationFile,
				Line:   destinationLine,
				Detail: "destination",
				Score:  10,
			})
			return chain
		}

		for _, edge := range outgoing(cur.node) {
			enqueueEdge(cur, rank, edge)
		}
	}
	return nil
}

func isInternal(path string) bool {
	parts := strings.Split(path, "/")
	for _, p := range parts {
		if p == "internal" {
			return true
		}
	}
	return false
}

// ReachableOrphans returns symbols that are truly unreachable from any program
// entry point. Entry points are: main() functions, HTTP route handlers, and
// exported functions (which may be called by external consumers).
//
// This is stricter than the simple "0 incoming edges" orphan check — a
// function called only by dead code is itself flagged as dead.
func ReachableOrphans(g *graph.Graph) []Result {
	rootIDs := make(map[string]bool)
	// Package-level initializers are emitted with CallerName == "init" and
	// may not have a corresponding SymbolNode. This is a genuine identity-free
	// runtime root, so retain the legacy name key for it.
	fallbackRoots := map[string]bool{"init": true}
	symbolIDsByName := make(map[string][]string)
	for _, s := range g.Symbols {
		if (s.Kind == graph.KindFunction || s.Kind == graph.KindMethod) && s.ID != "" {
			name := normalizeSymbolName(s.Name)
			symbolIDsByName[name] = append(symbolIDsByName[name], s.ID)
		}
	}
	addRoot := func(s graph.SymbolNode) {
		if s.ID != "" {
			rootIDs[s.ID] = true
			return
		}
		fallbackRoots[normalizeSymbolName(s.Name)] = true
	}

	for _, s := range g.Symbols {
		if s.Kind != graph.KindFunction && s.Kind != graph.KindMethod {
			continue
		}
		// Entry points the Go runtime always invokes:
		//   - main()  — program entry point
		//   - init()  — runs at package load time, every package, every binary
		if s.Name == "main" || s.Name == "init" {
			addRoot(s)
			continue
		}
		if isTestFile(s.File) {
			if strings.HasPrefix(s.Name, "Test") || strings.HasPrefix(s.Name, "Benchmark") || strings.HasPrefix(s.Name, "Fuzz") {
				addRoot(s)
			}
			continue
		}
		if isInternal(s.File) || isInternal(s.ID) {
			// Exported symbols inside internal packages are NOT roots.
			continue
		}
		if len(s.Name) > 0 && s.Name[0] >= 'A' && s.Name[0] <= 'Z' {
			addRoot(s)
		}
	}

	for _, route := range g.Routes {
		matched := false
		for _, s := range g.Symbols {
			if s.Kind != graph.KindFunction && s.Kind != graph.KindMethod {
				continue
			}
			if s.ID != "" && MatchSymbol(s, route.Handler) {
				rootIDs[s.ID] = true
				matched = true
			}
		}
		if matched {
			continue
		}
		handlerName := normalizeSymbolName(route.Handler)
		if ids := symbolIDsByName[handlerName]; len(ids) > 0 {
			for _, id := range ids {
				rootIDs[id] = true
			}
			continue
		}
		fallbackRoots[handlerName] = true
	}

	// Exact symbol IDs remain isolated. Name keys exist only for roots or
	// call edges whose identity was unavailable in the graph.
	reachable := make(map[string]bool)
	for id := range rootIDs {
		reachable[id] = true
	}
	for name := range fallbackRoots {
		reachable[name] = true
	}

	adj := make(map[string][]string)
	for _, call := range g.Calls {
		callerKey := call.CallerSymbolID
		if callerKey == "" {
			callerKey = normalizeSymbolName(call.CallerName)
		}

		if call.CalleeSymbolID != "" {
			adj[callerKey] = append(adj[callerKey], call.CalleeSymbolID)
			continue
		}

		// With no resolved callee identity, preserve the legacy conservative
		// fallback: walk the name key and every symbol sharing that name.
		calleeName := normalizeSymbolName(call.CalleeRaw)
		adj[callerKey] = append(adj[callerKey], calleeName)
		adj[callerKey] = append(adj[callerKey], symbolIDsByName[calleeName]...)
	}

	bfsQueue := make([]string, 0, len(reachable))
	for root := range reachable {
		bfsQueue = append(bfsQueue, root)
	}
	for len(bfsQueue) > 0 {
		cur := bfsQueue[0]
		bfsQueue = bfsQueue[1:]
		for _, callee := range adj[cur] {
			if !reachable[callee] {
				reachable[callee] = true
				bfsQueue = append(bfsQueue, callee)
			}
		}
	}

	incomingCount := make(map[string]int)
	for _, call := range sourceCallSites(g.Calls) {
		incomingCount[normalizeSymbolName(call.CalleeRaw)]++
	}

	var results []Result
	for _, s := range g.Symbols {
		if s.Kind != graph.KindFunction && s.Kind != graph.KindMethod {
			continue
		}
		if isTestFile(s.File) {
			continue
		}
		if s.ID != "" && reachable[s.ID] {
			continue
		}
		if s.ID == "" && reachable[normalizeSymbolName(s.Name)] {
			continue
		}
		results = append(results, Result{
			Kind:   "orphan",
			Name:   s.ID,
			File:   s.File,
			Line:   s.Line,
			Detail: fmt.Sprintf("unreachable from any entry point (incoming calls: %d)", incomingCount[normalizeSymbolName(s.Name)]),
			Score:  10,
		})
	}
	sortResults(results)
	return results
}

// StaleResult reports the freshness of graph.json relative to source files.
type StaleResult struct {
	IsStale             bool     `json:"is_stale"`
	GraphAge            string   `json:"graph_age"`
	NewestSourceMtime   string   `json:"newest_source_mtime,omitempty"`
	NewestSourceFile    string   `json:"newest_source_file,omitempty"`
	ChangedFiles        []string `json:"changed_files"`
	BuildContextChanged bool     `json:"build_context_changed"`
	// BuildContextChanges names the build-context inputs that differ, as
	// "NAME was <graph value>, now <current value>". Empty when the graph predates
	// recorded inputs or only module ignore directives changed.
	BuildContextChanges []string `json:"build_context_changes,omitempty"`
	// InactiveFilesChanged lists files excluded by build constraints that
	// were added, removed or edited since the build (or every such file when
	// the graph predates inactive indexing). Kept apart from ChangedFiles,
	// which lists selected sources only.
	InactiveFilesChanged []string `json:"inactive_files_changed,omitempty"`
}

// ChangeCount returns the number of independent stale signals represented by
// the result. It keeps machine-readable envelopes non-empty for a context-only
// transition while retaining one count per changed selected file.
func (r StaleResult) ChangeCount() int {
	count := len(r.ChangedFiles) + len(r.InactiveFilesChanged)
	if r.BuildContextChanged {
		count++
	}
	return count
}

// GodObjectCandidate is a struct that exceeded at least one threshold.
type GodObjectCandidate struct {
	Name          string `json:"name"`
	File          string `json:"file"`
	Line          int    `json:"line"`
	MethodCount   int    `json:"method_count"`
	FieldCount    int    `json:"field_count"`
	OutgoingCalls int    `json:"outgoing_calls"`
	Severity      string `json:"severity"`
	Score         int    `json:"score"`
}

// Stale compares graph.json's selected-file inventory, effective build
// context, and persisted content digests with the current repository state.
// File modification times remain diagnostic only. Pass the absolute
// repository root path.
//
// Returns:
//   - is_stale:            true when selected files or their build context differ.
//   - graph_age:           UTC timestamp of the graph build.
//   - newest_source_mtime: UTC mtime of the newest .go file found (populated
//     regardless of staleness — useful for diagnosis).
//   - newest_source_file:  repo-relative path of that newest file.
//   - changed_files:       files whose bytes changed or that were added/removed
//     from the active build selection (stale case only).
//   - build_context_changed: true when source-selection inputs changed.
func Stale(g *graph.Graph, root string) StaleResult {
	if g != nil && g.Build != nil && g.Build.Selection != nil && len(g.Build.Selection.ExcludeDirs) > 0 {
		return staleWithRecordedExclusions(g, root)
	}
	// Same selection as scanner.WalkWithFingerprint; StaleWithConfig also
	// names the build-context inputs that changed.
	config, _ := buildctx.ResolveOrDefault(context.Background(), root)
	return StaleWithConfig(g, root, config)
}

// StaleWithConfig compares a graph with source selected by an already-resolved
// build configuration. Servers that were started with explicit build tags use
// this variant so refreshes remain in the selected context instead of falling
// back to the process's ambient GOFLAGS.
func StaleWithConfig(g *graph.Graph, root string, config buildctx.Config) StaleResult {
	walk := scanner.WalkSelection(root, config)
	result := staleWithSelection(g, root, walk.Paths, walk.Fingerprint)
	if changed := inactiveFilesChanged(g, root, walk.Inactive); len(changed) > 0 {
		result.InactiveFilesChanged = changed
		result.IsStale = true
	}
	if result.BuildContextChanged && g.Build != nil {
		result.BuildContextChanges = BuildContextChanges(g.Build.BuildContextInputs, config.FingerprintInputs())
	}
	return result
}

// BuildContextChanges lists the inputs whose values differ between a graph's
// recorded build context and the current one, sorted by name.
func BuildContextChanges(recorded, current map[string]string) []string {
	if len(recorded) == 0 {
		return nil
	}
	var changes []string
	for name, now := range current {
		if before, ok := recorded[name]; ok && before != now {
			changes = append(changes, fmt.Sprintf("%s was %s, now %s", name, displayContextValue(before), displayContextValue(now)))
		}
	}
	sort.Strings(changes)
	return changes
}

func displayContextValue(value string) string {
	if value == "" {
		return "(empty)"
	}
	return value
}

func staleWithSelection(g *graph.Graph, root string, files []string, buildContextFingerprint string) StaleResult {
	graphTime := g.GeneratedAt
	staleFiles := make(map[string]struct{})
	var newestMtime time.Time
	var newestPath string

	currentFiles := make(map[string]struct{}, len(files))
	previousDigests := make(map[string]string, len(g.Files))
	for _, file := range g.Files {
		previousDigests[graphFileRelative(root, file.Path)] = file.ContentDigest
	}
	sourceReader, sourceErr := sourcefs.Open(root)
	if sourceReader != nil {
		defer func() { _ = sourceReader.Close() }()
	}
	type currentFile struct {
		info   os.FileInfo
		digest string // empty when the file cannot be read or need not be
	}
	inspected := make([]currentFile, len(files))
	parallel.For(len(files), func(index int) {
		info, err := os.Stat(files[index])
		if err != nil {
			return
		}
		inspected[index].info = info
		rel := graphFileRelative(root, files[index])
		if sourceErr != nil || previousDigests[rel] == "" {
			return
		}
		if source, err := sourceReader.ReadFile(rel); err == nil {
			inspected[index].digest = graph.SourceDigest(source)
		}
	})
	for index, path := range files {
		rel := graphFileRelative(root, path)
		currentFiles[rel] = struct{}{}
		info := inspected[index].info
		if info == nil {
			continue
		}
		if newestMtime.IsZero() || info.ModTime().After(newestMtime) {
			newestMtime = info.ModTime()
			newestPath = path
		}
		oldDigest := previousDigests[rel]
		if oldDigest == "" {
			// Legacy graphs did not persist digests. Preserve their historical
			// mtime fallback until the next successful build upgrades them.
			if info.ModTime().After(graphTime) {
				staleFiles[rel] = struct{}{}
			}
			continue
		}
		if inspected[index].digest != oldDigest {
			staleFiles[rel] = struct{}{}
		}
	}

	previousFiles := make(map[string]struct{})
	for _, file := range g.Files {
		previousFiles[graphFileRelative(root, file.Path)] = struct{}{}
	}
	if g.Build != nil {
		for _, failure := range g.Build.Failures {
			previousFiles[graphFileRelative(root, failure.File)] = struct{}{}
		}
	}
	if len(previousFiles) > 0 {
		for path := range previousFiles {
			if _, ok := currentFiles[path]; !ok {
				staleFiles[path] = struct{}{}
			}
		}
		for path := range currentFiles {
			if _, ok := previousFiles[path]; !ok {
				staleFiles[path] = struct{}{}
			}
		}
	}

	buildContextChanged := g.Build != nil &&
		g.Build.BuildContextFingerprint != "" &&
		g.Build.BuildContextFingerprint != buildContextFingerprint
	changedFiles := make([]string, 0, len(staleFiles))
	for path := range staleFiles {
		changedFiles = append(changedFiles, path)
	}
	sortStrings(changedFiles)

	sr := StaleResult{
		IsStale:             len(changedFiles) > 0 || buildContextChanged,
		GraphAge:            graphTime.Format("2006-01-02 15:04:05 UTC"),
		ChangedFiles:        changedFiles,
		BuildContextChanged: buildContextChanged,
	}
	if !newestMtime.IsZero() {
		sr.NewestSourceMtime = newestMtime.UTC().Format("2006-01-02 15:04:05 UTC")
		if rel, err := filepath.Rel(root, newestPath); err == nil {
			sr.NewestSourceFile = rel
		} else {
			sr.NewestSourceFile = newestPath
		}
	}
	return sr
}

// GodObjectParams holds the configurable thresholds for god-object detection.
// All thresholds are minimums: a struct is flagged when it exceeds any one of them.
type GodObjectParams struct {
	// MinMethods is the minimum number of methods on a struct to flag it.
	MinMethods int
	// MinFields is the minimum number of struct fields to flag it.
	MinFields int
	// MinCalls is the minimum number of total outgoing calls from a struct's
	// methods combined to flag it.
	MinCalls int
	// Top limits output to the N highest-scoring results. 0 means show all.
	Top int
}

// DefaultGodObjectParams returns conservative defaults suitable for most Go
// projects. Users can override any threshold via CLI flags.
func DefaultGodObjectParams() GodObjectParams {
	return GodObjectParams{
		MinMethods: 5,
		MinFields:  8,
		MinCalls:   15,
		Top:        10,
	}
}

// severity determines a label based on how far the candidate exceeds thresholds.
func severity(methodCount, fieldCount, outgoingCalls int, p GodObjectParams) (string, int) {
	score := 0
	if p.MinMethods > 0 && methodCount > p.MinMethods {
		score += methodCount - p.MinMethods
	}
	if p.MinFields > 0 && fieldCount > p.MinFields {
		score += fieldCount - p.MinFields
	}
	if p.MinCalls > 0 && outgoingCalls > p.MinCalls {
		score += (outgoingCalls - p.MinCalls) / 2
	}
	label := "LOW"
	switch {
	case score >= 40:
		label = "CRITICAL"
	case score >= 20:
		label = "HIGH"
	case score >= 8:
		label = "MEDIUM"
	}
	return label, score
}

// GodObjects scans the graph for struct types that exceed the given thresholds
// and returns them sorted by severity score descending.
// Results are best-effort: only structs visible in the AST are considered.
func GodObjects(g *graph.Graph, p GodObjectParams) []GodObjectCandidate {
	// 1. Count methods per receiver type. Keys are "pkg::Type" so same-named
	//    types in different packages stay separate, and pointer and value
	//    receivers count toward the same type.
	methodCount := make(map[string]int)
	for _, s := range g.Symbols {
		if s.Kind != graph.KindMethod || s.Receiver == "" {
			continue
		}
		if key, ok := receiverOwnerKey(s.ID); ok {
			methodCount[key]++
		}
	}

	// 2. Count total outgoing calls per receiver type (sum across its methods).
	outgoingCalls := make(map[string]int)
	for _, c := range sourceCallSites(g.Calls) {
		if key, ok := receiverOwnerKey(c.CallerSymbolID); ok {
			outgoingCalls[key]++
		}
	}

	// 3. Collect struct nodes.
	var candidates []GodObjectCandidate
	for _, s := range g.Symbols {
		if s.Kind != graph.KindStruct {
			continue
		}
		mc := methodCount[s.ID]
		fc := len(s.StructFields)
		oc := outgoingCalls[s.ID]

		// Must exceed at least one threshold to be considered.
		exceeds := (p.MinMethods > 0 && mc > p.MinMethods) ||
			(p.MinFields > 0 && fc > p.MinFields) ||
			(p.MinCalls > 0 && oc > p.MinCalls)
		if !exceeds {
			continue
		}

		sev, score := severity(mc, fc, oc, p)
		candidates = append(candidates, GodObjectCandidate{
			Name:          s.Name,
			File:          s.File,
			Line:          s.Line,
			MethodCount:   mc,
			FieldCount:    fc,
			OutgoingCalls: oc,
			Severity:      sev,
			Score:         score,
		})
	}

	// Sort by score descending (worst first).
	for i := 1; i < len(candidates); i++ {
		for j := i; j > 0 && candidates[j].Score > candidates[j-1].Score; j-- {
			candidates[j], candidates[j-1] = candidates[j-1], candidates[j]
		}
	}

	if p.Top > 0 && len(candidates) > p.Top {
		candidates = candidates[:p.Top]
	}
	return candidates
}

// pathDeclarationSelector reports a selector that names one declaration: a
// file selector, a package-path selector or a stable ID.
func pathDeclarationSelector(query string) bool {
	return strings.Contains(query, ".go:") || strings.Contains(query, "/") || strings.Contains(query, "::")
}

// pathSelectorSymbol resolves a declaration selector to its single symbol.
func pathSelectorSymbol(g *graph.Graph, query string) (graph.SymbolNode, bool) {
	targets, err := sourceTargets(g, query)
	if err != nil || len(targets) != 1 {
		return graph.SymbolNode{}, false
	}
	return targets[0], true
}

// pathBareCallerName strips a receiver from a caller name: "(*Recv).Name" and
// "Recv.Name" give "Name".
func pathBareCallerName(name string) string {
	if position := strings.LastIndex(name, "."); position >= 0 {
		return name[position+1:]
	}
	return name
}

// receiverOwnerKey maps a method's stable ID, "pkg::(*T).M" or "pkg::(T).M",
// to its receiver type's stable ID "pkg::T". Generic type parameters are
// dropped. It reports false for IDs that do not name a method.
func receiverOwnerKey(id string) (string, bool) {
	pkg, rest, ok := strings.Cut(id, "::")
	if !ok || !strings.HasPrefix(rest, "(") {
		return "", false
	}
	end := strings.Index(rest, ")")
	if end <= 1 {
		return "", false
	}
	receiver := receiverBaseName(rest[1:end])
	if receiver == "" {
		return "", false
	}
	return pkg + "::" + receiver, true
}

// inactiveFilesChanged compares the files the build context currently leaves
// out with the graph's InactiveFiles by path and content digest.
func inactiveFilesChanged(g *graph.Graph, root string, inactive []string) []string {
	recorded := make(map[string]string, len(g.InactiveFiles))
	for _, file := range g.InactiveFiles {
		recorded[file.Path] = file.ContentDigest
	}
	indexed := g.Build != nil && g.Build.InactiveIndexed
	if !indexed && len(inactive) == 0 {
		return nil
	}
	reader, err := sourcefs.Open(root)
	if reader != nil {
		defer func() { _ = reader.Close() }()
	}
	if err != nil {
		return nil
	}
	activePackages := map[string]map[string]bool{}
	for _, file := range g.Files {
		dir := filepath.ToSlash(filepath.Dir(graphFileRelative(root, file.Path)))
		if activePackages[dir] == nil {
			activePackages[dir] = map[string]bool{}
		}
		activePackages[dir][strings.TrimSuffix(file.PackageName, "_test")] = true
	}
	var changed []string
	current := make(map[string]struct{}, len(inactive))
	for _, path := range inactive {
		rel := filepath.ToSlash(graphFileRelative(root, path))
		source, readErr := reader.ReadFile(rel)
		if readErr == nil && !scanner.InactiveVariant(source, activePackages[filepath.ToSlash(filepath.Dir(rel))]) {
			// Ignore tools and other packages are never recorded (the build
			// applies the same rule).
			continue
		}
		current[rel] = struct{}{}
		digest, ok := recorded[rel]
		if !ok || readErr != nil || graph.SourceDigest(source) != digest {
			changed = append(changed, rel)
		}
	}
	for path := range recorded {
		if _, ok := current[path]; !ok {
			changed = append(changed, path)
		}
	}
	sortStrings(changed)
	return changed
}
