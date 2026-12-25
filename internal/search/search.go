// Package search provides case-insensitive query matching over a Graph.
package search

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/pathrank"
	"github.com/ozgurcd/gograph/internal/sourcefs"
)

// Result is a single match returned by any search function.
type Result struct {
	ResolutionStatus string `json:"resolution_status,omitempty"`
	Kind             string `json:"kind"`
	Name             string `json:"name"`
	StableID         string `json:"stable_id,omitempty"`
	File             string `json:"file,omitempty"`
	Line             int    `json:"line,omitempty"`
	Detail           string `json:"detail,omitempty"`
	Score            int    `json:"-"` // internal ranking only, not serialised

	// CallSiteFile, CallSiteLine, and CallSiteColumn carry the location of the call
	// expression that produced this result (callers/callees). Empty for
	// non-call results. This is the provenance field.
	CallSiteFile   string `json:"call_site_file,omitempty"`
	CallSiteLine   int    `json:"call_site_line,omitempty"`
	CallSiteColumn int    `json:"call_site_column,omitempty"`
}

// String returns a compact human-readable representation.
func (r Result) String() string {
	loc := r.File
	if r.Line > 0 {
		loc = fmt.Sprintf("%s:%d", r.File, r.Line)
	}
	provenance := ""
	if r.ResolutionStatus != "" {
		provenance = " [" + r.ResolutionStatus + "]"
	}
	if r.CallSiteFile != "" {
		provenance = fmt.Sprintf(" [call @ %s:%d]", r.CallSiteFile, r.CallSiteLine)
		if r.CallSiteColumn > 0 {
			provenance = fmt.Sprintf(" [call @ %s:%d:%d]", r.CallSiteFile, r.CallSiteLine, r.CallSiteColumn)
		}
	}
	if r.Detail != "" {
		return fmt.Sprintf("[%s] %s — %s  (%s)%s", r.Kind, r.Name, r.Detail, loc, provenance)
	}
	return fmt.Sprintf("[%s] %s  (%s)%s", r.Kind, r.Name, loc, provenance)
}

// WithoutTestResults excludes results whose evidence is in a Go test file.
func WithoutTestResults(results []Result) []Result {
	filtered := make([]Result, 0, len(results))
	for _, result := range results {
		if !strings.HasSuffix(result.File, "_test.go") {
			filtered = append(filtered, result)
		}
	}
	return filtered
}

// Query searches g for all occurrences of any of the given terms (OR logic)
// and returns ranked results. Matching is case-insensitive.
func Query(g *graph.Graph, terms []string) []Result {
	lterms := make([]string, len(terms))
	for i, t := range terms {
		lterms[i] = strings.ToLower(t)
	}
	match := func(s string) int {
		sl := strings.ToLower(s)
		for _, t := range lterms {
			if strings.Contains(sl, t) {
				return 1
			}
		}
		return 0
	}

	type queryIdentity struct {
		Kind, StableID, Name, File string
		Line                       int
	}
	seen := make(map[queryIdentity]bool)
	var results []Result
	add := func(r Result) {
		key := queryIdentity{r.Kind, r.StableID, r.Name, r.File, r.Line}
		if !seen[key] {
			seen[key] = true
			results = append(results, r)
		}
	}

	for _, pkg := range g.Packages {
		if match(pkg.Name)+match(pkg.Dir) > 0 {
			add(Result{Kind: "package", Name: pkg.Name, File: pkg.Dir, Score: 1})
		}
	}
	// Route patterns are string literals in source, so they are not symbols;
	// match them here so a path such as /api/v1/users/{id} finds its route.
	for _, route := range g.Routes {
		pattern := route.Method + " " + route.Path
		matched := match(pattern) > 0
		for _, term := range terms {
			matched = matched || RoutePatternContains(pattern, term)
		}
		if matched {
			add(Result{Kind: "route", Name: pattern, File: route.File, Line: route.Line, Detail: "handled by " + route.Handler, Score: 2})
		}
	}
	for _, f := range g.Files {
		if match(f.Path) > 0 {
			add(Result{Kind: "file", Name: f.Path, File: f.Path, Score: 1})
		}
	}
	for _, s := range g.Symbols {
		score := match(s.Name) + match(s.Doc) + match(s.Receiver)
		for _, term := range terms {
			if matched, qualified := qualifiedSymbolMatch(s, term); qualified && matched {
				score++
			} else if dottedSymbolMatch(s, term) {
				score++
			}
		}
		if score > 0 {
			name := s.Name
			if s.Receiver != "" {
				name = fmt.Sprintf("(%s).%s", s.Receiver, s.Name)
			}
			add(Result{Kind: string(s.Kind), StableID: s.ID, Name: name, File: s.File, Line: s.Line, Detail: string(s.Kind), Score: score})
		}
		for _, field := range s.StructFields {
			name := s.Name + "." + field.Name
			if match(name) > 0 {
				add(Result{Kind: "field", Name: name, File: s.File, Line: s.Line, Detail: field.Type, Score: 1})
			}
		}
	}
	for _, subtest := range subtestMatches(g, terms) {
		add(subtest)
	}
	// Declarations of files the build context leaves out are found by name
	// and labelled; they are never in the call graph.
	for _, file := range g.InactiveFiles {
		for _, s := range file.Symbols {
			score := match(s.Name) + match(s.Receiver)
			for _, term := range terms {
				if matched, qualified := qualifiedSymbolMatch(s, term); qualified && matched {
					score++
				}
			}
			if score > 0 {
				add(inactiveResult(s, file))
			}
		}
	}
	for _, imp := range g.Imports {
		if match(imp.ImportPath) > 0 {
			add(Result{Kind: "import", Name: imp.ImportPath, File: imp.FromFile, Detail: "imported by " + imp.FromPackage, Score: 1})
		}
	}
	for _, c := range g.Calls {
		if c.Synthetic {
			continue
		}
		if match(c.CalleeRaw) > 0 {
			add(Result{Kind: "call", Name: c.CalleeRaw, File: c.File, Line: c.Line, Detail: "called by " + c.CallerName, Score: 1})
		}
	}
	// Precise package references include constants in comparisons and switch
	// cases as well as values passed to calls or composite literals. These are
	// uses, not call edges; retain their resolved identity and source location.
	for _, use := range g.VariableUses {
		if match(use.Name)+match(use.PackageName+"."+use.Name)+match(use.SymbolID) == 0 {
			continue
		}
		add(Result{Kind: "usage", StableID: use.SymbolID, Name: use.SymbolID,
			File: use.File, Line: use.Line, Detail: "referenced in " + use.Function, Score: 1})
	}

	sortResults(results)
	return results
}

// Node finds symbols/packages/files whose name matches (exact or partial).
func Node(g *graph.Graph, name string) []Result {
	nl := strings.ToLower(name)
	seen := make(map[string]bool)
	var results []Result
	add := func(r Result) {
		key := fmt.Sprintf("%s|%s|%d", r.Kind, r.Name, r.Line)
		if !seen[key] {
			seen[key] = true
			results = append(results, r)
		}
	}

	for _, pkg := range g.Packages {
		if strings.ToLower(pkg.Name) == nl {
			add(Result{Kind: "package", Name: pkg.Name, File: pkg.Dir})
		}
	}
	for _, f := range g.Files {
		fl := strings.ToLower(f.Path)
		if fl == nl || fl == nl+".go" {
			add(Result{Kind: "file", Name: f.Path, File: f.Path})
		}
	}
	// Go names are case-sensitive: an exact spelling (Manager) selects only
	// that declaration, not manager or Manager's methods. A case-insensitive
	// exact match comes next, and the substring match only when neither finds
	// anything.
	matches := nodeSymbolTier(g, func(s graph.SymbolNode) bool { return exactCaseSymbolMatch(s, name) })
	if len(matches) == 0 {
		matches = nodeSymbolTier(g, func(s graph.SymbolNode) bool { return matchSymbolExact(s, name) })
	}
	if len(matches) == 0 {
		matches = nodeSymbolTier(g, func(s graph.SymbolNode) bool {
			sname := strings.ToLower(s.Name)
			full := strings.ToLower(fmt.Sprintf("(%s).%s", s.Receiver, s.Name))
			return MatchSymbol(s, name) || sname == nl || strings.Contains(full, nl) || strings.Contains(sname, nl)
		})
	}
	for _, s := range matches {
		n2 := s.Name
		if s.Receiver != "" {
			n2 = fmt.Sprintf("(%s).%s", s.Receiver, s.Name)
		}
		detail := s.Signature
		if s.Kind == graph.KindConst && s.Value != "" {
			detail = s.Value
		}
		add(Result{Kind: string(s.Kind), Name: n2, File: s.File, Line: s.Line, Detail: detail})
	}

	sortResults(results)
	return results
}

func nodeSymbolTier(g *graph.Graph, match func(graph.SymbolNode) bool) []graph.SymbolNode {
	var matches []graph.SymbolNode
	for _, s := range g.Symbols {
		if match(s) {
			matches = append(matches, s)
		}
	}
	return matches
}

// exactCaseSymbolMatch reports a case-sensitive exact selection: the name or
// ID, a file or package-path selector, pkg.Name, Receiver.Method,
// (*Receiver).Method or pkg.Receiver.Method.
func exactCaseSymbolMatch(s graph.SymbolNode, query string) bool {
	query = strings.TrimSpace(query)
	if matched, qualified := qualifiedSymbolMatch(s, query); qualified {
		return matched
	}
	if s.ID == query {
		return true
	}
	if s.Receiver == "" {
		return s.Name == query || s.PackageName+"."+s.Name == query
	}
	q := receiverNormalizer.Replace(query)
	receiver := receiverNormalizer.Replace(s.Receiver)
	return q == receiver+"."+s.Name || q == s.PackageName+"."+receiver+"."+s.Name
}

// Keep only the last file, scoped to one query. Calls in a file are
// usually adjacent, even when their source lines are out of order.
type callSiteSource struct {
	reader *sourcefs.Reader
	file   string
	lines  []string
}

// callSiteSnippet enriches a structural call edge with its source line when
// the graph path can be read safely on the current host. Source text is
// optional presentation data: an unreadable, unsafe, or foreign-separator path
// must never suppress an otherwise valid caller/callee result.
func (src *callSiteSource) callSiteSnippet(file string, line int) string {
	if src.reader == nil || line <= 0 {
		return ""
	}
	if src.file != file {
		data, err := src.reader.ReadFile(file)
		if err != nil {
			return ""
		}
		src.file = file
		src.lines = strings.Split(string(data), "\n")
	}
	if line > len(src.lines) {
		return ""
	}
	return strings.TrimSpace(src.lines[line-1])
}

// Callers returns functions/methods that contain a call expression matching name.
// Each result includes call-site provenance (CallSiteFile, CallSiteLine) pointing
// to the exact line of the call expression, not just the enclosing function.
//
// When name is a fully-qualified symbol ID (contains "::"), callees are matched
// exactly against CallEdge.CalleeSymbolID — this disambiguates (*A).Validate
// from (*B).Validate when both exist. Short names (e.g. "Validate") fall back
// to case-insensitive substring matching against CalleeRaw, preserving the
// fuzzy UX users rely on for casual queries. Interface.Method queries are
// expanded through Graph.Implements to every concrete method target retained by
// precise CHA; parallel target edges are collapsed to one source call-site row.
func Callers(g *graph.Graph, name string, includeTests bool, exactMatch bool) []Result {
	sourceReader, _ := sourcefs.Open(g.Root)
	if sourceReader != nil {
		defer func() { _ = sourceReader.Close() }()
	}
	src := callSiteSource{reader: sourceReader}
	resolvedTargets, interfaceMethodQuery := resolvedCallTargetIDs(g, name)
	callerSymbols := make(map[string]*graph.SymbolNode, len(g.Symbols))
	for i := range g.Symbols {
		s := &g.Symbols[i]
		callerSymbols[s.ID] = s
	}

	targetIDs, targetSymbols := callTargets(g, name, resolvedTargets, interfaceMethodQuery)
	matcher := newCallTargetMatcher(g, name, exactMatch, targetIDs, targetSymbols)
	matchesCallee := func(c graph.CallEdge) bool {
		if interfaceMethodQuery {
			return resolvedTargets[c.CalleeSymbolID]
		}
		return matcher.matches(c, c.CallerSymbolID)
	}

	// Collect all matching call edges (one per unique call site).
	type siteKey struct {
		callerIdentity string
		callFile       string
		callLine       int
		callColumn     int
		calleeRaw      string
	}
	seen := make(map[siteKey]bool)
	var results []Result
	for _, c := range g.Calls {
		if c.Synthetic {
			continue
		}
		if !includeTests && isTestFile(c.File) {
			continue
		}
		if matchesCallee(c) {
			callerIdentity := c.CallerSymbolID
			if callerIdentity == "" {
				callerIdentity = c.CallerName
			}
			k := siteKey{callerIdentity: callerIdentity, callFile: c.File, callLine: c.Line, callColumn: c.Column, calleeRaw: c.CalleeRaw}
			if seen[k] {
				continue
			}
			seen[k] = true
			sym, ok := callerSymbols[c.CallerSymbolID]
			file, line := c.File, 0
			if ok {
				file, line = sym.File, sym.Line
			}

			snippet := src.callSiteSnippet(c.File, c.Line)

			detail := fmt.Sprintf("calls %s", c.CalleeRaw)
			if snippet != "" {
				detail += fmt.Sprintf("  ->  `%s`", snippet)
			}

			results = append(results, Result{
				Kind:           "caller",
				Name:           c.CallerName,
				File:           file,
				Line:           line,
				Detail:         detail,
				CallSiteFile:   c.File,
				CallSiteLine:   c.Line,
				CallSiteColumn: c.Column,
			})
		}
	}
	sortResults(results)
	return results
}

// Callees returns call expressions found inside the given function/method name.
//
// When name is a fully-qualified symbol ID (contains "::"), the caller seed
// is matched exactly against SymbolNode.ID — disambiguates same-named
// functions/methods across types or packages. Short names fall back to
// fuzzy substring matching (preserves the casual-query UX).
func Callees(g *graph.Graph, name string, includeTests bool, exactMatch bool) []Result {
	sourceReader, _ := sourcefs.Open(g.Root)
	if sourceReader != nil {
		defer func() { _ = sourceReader.Close() }()
	}
	src := callSiteSource{reader: sourceReader}
	nl := strings.ToLower(name)
	fqQuery := isFullyQualifiedID(name)
	matchedIDs := make(map[string]bool)
	// Every documented identity form matches exactly first, so
	// "search.Callers" never also expands CallersDepth. The fuzzy substring
	// matcher is a fallback for names that match nothing exactly.
	for _, s := range g.Symbols {
		if (fqQuery && s.ID == name) || matchSymbolExact(s, name) {
			matchedIDs[s.ID] = true
		}
	}
	if len(matchedIDs) == 0 && !exactMatch && !fqQuery {
		for _, s := range g.Symbols {
			sname := strings.ToLower(s.Name)
			full := strings.ToLower(fmt.Sprintf("(%s).%s", s.Receiver, s.Name))
			if MatchSymbol(s, name) || sname == nl || strings.Contains(full, nl) || strings.Contains(sname, nl) {
				matchedIDs[s.ID] = true
			}
		}
	}

	type siteKey struct {
		callerIdentity string
		callFile       string
		callLine       int
		callColumn     int
		calleeRaw      string
	}
	seen := make(map[siteKey]bool)
	var results []Result
	for _, c := range g.Calls {
		if c.Synthetic {
			continue
		}
		if !includeTests && isTestFile(c.File) {
			continue
		}
		if matchedIDs[c.CallerSymbolID] {
			callerIdentity := c.CallerSymbolID
			if callerIdentity == "" {
				callerIdentity = c.CallerName
			}
			key := siteKey{
				callerIdentity: callerIdentity,
				callFile:       c.File,
				callLine:       c.Line,
				callColumn:     c.Column,
				calleeRaw:      c.CalleeRaw,
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			snippet := src.callSiteSnippet(c.File, c.Line)

			detail := fmt.Sprintf("called by %s", c.CallerName)
			if snippet != "" {
				detail += fmt.Sprintf("  ->  `%s`", snippet)
			}

			results = append(results, Result{
				Kind:           "callee",
				Name:           c.CalleeRaw,
				File:           c.File,
				Line:           c.Line,
				Detail:         detail,
				CallSiteFile:   c.File,
				CallSiteLine:   c.Line,
				CallSiteColumn: c.Column,
			})
		}
	}
	sortResults(results)
	return results
}

// CallersDepth traverses the caller graph up to depth hops above name.
// depth=1 is equivalent to Callers. Results carry a "depth N" prefix in Detail
// so callers can group output by level. maxDepth is clamped to [1, 10].
//
// Frontier tracking is done by symbol identity (both full ID and normalised
// short name) rather than name alone. When precise/CHA edges carry
// CalleeSymbolID, the BFS uses exact-ID matching to step backwards from
// (*A).Validate without leaking into (*B).Validate's caller tree (Bug 6).
// Name-keyed entries are kept in the frontier as a fallback for legacy
// edges that lack CalleeSymbolID.
func CallersDepth(g *graph.Graph, name string, maxDepth int, includeTests bool, exactMatch bool) []Result {
	if maxDepth <= 1 {
		return Callers(g, name, includeTests, exactMatch)
	}
	if maxDepth > 10 {
		maxDepth = 10
	}

	symByID := make(map[string]graph.SymbolNode)
	for _, s := range g.Symbols {
		symByID[s.ID] = s
	}

	// The frontier holds the symbols whose callers the next hop finds. Edges
	// with a CalleeSymbolID match by identity; unresolved edges (every edge
	// of an AST graph) match a frontier symbol by called identifier and
	// qualifier, as in Callers. A query naming no repository function keeps
	// whole-identifier matching on the raw callee text for the first hop.
	resolvedTargets, interfaceMethodQuery := resolvedCallTargetIDs(g, name)
	targetIDs, targetSymbols := callTargets(g, name, resolvedTargets, interfaceMethodQuery)
	matcher := newCallTargetMatcher(g, name, exactMatch, nil, nil)
	matcher.indexImports(g)
	frontierIDs := make(map[string]bool)
	frontierByName := make(map[string][]graph.SymbolNode)
	for id := range targetIDs {
		frontierIDs[id] = true
	}
	if !interfaceMethodQuery {
		for _, symbol := range targetSymbols {
			if symbol.Kind == graph.KindFunction || symbol.Kind == graph.KindMethod {
				frontierByName[symbol.Name] = append(frontierByName[symbol.Name], symbol)
			}
		}
	}
	nameFallback := !interfaceMethodQuery && len(frontierByName) == 0
	edgeMatches := func(e graph.CallEdge) bool {
		if e.CalleeSymbolID != "" {
			return frontierIDs[e.CalleeSymbolID]
		}
		if interfaceMethodQuery {
			return false
		}
		_, calledName := splitRawCallee(e.CalleeRaw)
		for _, symbol := range frontierByName[calledName] {
			if matcher.rawCallMayTarget(e, e.CallerSymbolID, symbol) {
				return true
			}
		}
		return nameFallback && rawCalleeMatchesName(e.CalleeRaw, name, exactMatch)
	}

	seen := make(map[string]bool) // seen caller symbol IDs across all depths
	var results []Result

	for depth := 1; depth <= maxDepth; depth++ {
		frontierIDs = expandForwardingTargets(g, frontierIDs)
		nextIDs := make(map[string]bool)
		nextByName := make(map[string][]graph.SymbolNode)
		for _, c := range g.Calls {
			if c.Synthetic || (!includeTests && isTestFile(c.File)) || !edgeMatches(c) {
				continue
			}
			callerKey := c.CallerSymbolID
			if callerKey == "" {
				callerKey = c.File + ":" + c.CallerName
			}
			if seen[callerKey] {
				continue
			}
			seen[callerKey] = true
			sym, ok := symByID[c.CallerSymbolID]
			file, line := c.File, c.Line
			if ok {
				file, line = sym.File, sym.Line
			}
			results = append(results, Result{
				Kind:           "caller",
				Name:           c.CallerName,
				File:           file,
				Line:           line,
				Detail:         fmt.Sprintf("depth %d — calls %s", depth, strings.ToLower(c.CalleeRaw)),
				CallSiteFile:   c.File,
				CallSiteLine:   c.Line,
				CallSiteColumn: c.Column,
				Score:          10 - depth,
			})
			if ok {
				nextIDs[sym.ID] = true
				nextByName[sym.Name] = append(nextByName[sym.Name], sym)
			}
		}
		if len(nextIDs) == 0 {
			break
		}
		frontierIDs, frontierByName, nameFallback = nextIDs, nextByName, false
		interfaceMethodQuery = false
	}

	sortResults(results)
	return results
}

// CalleesDepth traverses the callee graph up to depth hops below name.
// depth=1 is equivalent to Callees. maxDepth is clamped to [1, 10].
//
// When the precise/CHA pass has populated CalleeSymbolID on an edge, the
// next frontier uses that ID directly — exact identity, no name conflation.
// For legacy edges without CalleeSymbolID, the BFS falls back to the
// previous behaviour: resolve callee name to all SymbolNode.ID values that
// share that short name. The fallback is intentionally over-approximating
// (false positives over false negatives) for unresolved dynamic dispatch.
func CalleesDepth(g *graph.Graph, name string, maxDepth int, includeTests bool) []Result {
	if maxDepth <= 1 {
		return Callees(g, name, includeTests, false)
	}
	if maxDepth > 10 {
		maxDepth = 10
	}

	// Multiple symbols can share the same short name (e.g., two unrelated
	// types both have a Validate method). Tracking by lowercase name was
	// last-write-wins, silently dropping all but one when resolving a
	// callee — the BFS then expanded into the wrong receiver's callees.
	// Store every matching ID; expansion below uses all of them so the
	// over-approximation goes in the safe direction (show what *could*
	// be reached) instead of the wrong direction (show one arbitrary path).
	symByName := make(map[string][]string)
	for _, s := range g.Symbols {
		key := strings.ToLower(s.Name)
		symByName[key] = append(symByName[key], s.ID)
	}

	// Find the seed symbol IDs for name, as Callees does: every documented
	// identity form (file selectors, pkg.Name, Recv.Method, IDs) matches
	// exactly first; the fuzzy substring path is only a fallback.
	nl := strings.ToLower(name)
	fqQuery := isFullyQualifiedID(name)
	seedIDs := make(map[string]bool)
	for _, s := range g.Symbols {
		if (fqQuery && s.ID == name) || matchSymbolExact(s, name) {
			seedIDs[s.ID] = true
		}
	}
	if len(seedIDs) == 0 && !fqQuery {
		for _, s := range g.Symbols {
			sname := strings.ToLower(s.Name)
			full := strings.ToLower(fmt.Sprintf("(%s).%s", s.Receiver, s.Name))
			if sname == nl || strings.Contains(full, nl) || strings.Contains(sname, nl) {
				seedIDs[s.ID] = true
			}
		}
	}

	frontier := make(map[string]bool) // current caller symbol IDs to expand
	for id := range seedIDs {
		frontier[id] = true
	}

	seen := make(map[string]bool) // seen callee raw names
	var results []Result

	for depth := 1; depth <= maxDepth; depth++ {
		frontier = expandForwardingCallees(g, frontier)
		nextFrontier := make(map[string]bool)
		for _, c := range g.Calls {
			if c.Synthetic {
				continue
			}
			if !includeTests && isTestFile(c.File) {
				continue
			}
			if !frontier[c.CallerSymbolID] {
				continue
			}
			calleeKey := strings.ToLower(c.CalleeRaw) + "|" + c.File + fmt.Sprintf("|%d|%d", c.Line, c.Column)
			if !seen[calleeKey] {
				seen[calleeKey] = true
				results = append(results, Result{
					Kind:           "callee",
					Name:           c.CalleeRaw,
					File:           c.File,
					Line:           c.Line,
					Detail:         fmt.Sprintf("depth %d — called by %s", depth, c.CallerName),
					CallSiteFile:   c.File,
					CallSiteLine:   c.Line,
					CallSiteColumn: c.Column,
					Score:          10 - depth,
				})
			}
			// Resolve callee to symbol IDs for the next frontier.
			// Prefer the precise CalleeSymbolID (exact identity, no
			// conflation). Fall back to name-resolution for legacy edges:
			// same-named symbols across different receivers/packages all
			// expand — see the symByName comment above.
			if c.CalleeSymbolID != "" {
				// Synthetic promoted-method wrappers have stable IDs without
				// SymbolNodes. Keep every resolved ID in the next frontier;
				// expandForwardingCallees transparently follows any wrapper
				// forwarding edge before the next source-depth hop.
				nextFrontier[c.CalleeSymbolID] = true
				continue
			}
			calleeLower := strings.ToLower(c.CalleeRaw)
			parts := strings.Split(calleeLower, ".")
			shortName := parts[len(parts)-1]
			if ids, ok := symByName[calleeLower]; ok {
				for _, id := range ids {
					nextFrontier[id] = true
				}
			} else if ids, ok := symByName[shortName]; ok {
				for _, id := range ids {
					nextFrontier[id] = true
				}
			}
		}
		if len(nextFrontier) == 0 {
			break
		}
		frontier = nextFrontier
	}

	sortResults(results)
	return results
}

func sortResults(results []Result) {
	for i := 1; i < len(results); i++ {
		for j := i; j > 0; j-- {
			a, b := results[j-1], results[j]
			swap := a.Score < b.Score || (a.Score == b.Score && a.Name > b.Name)
			if swap {
				results[j-1], results[j] = results[j], results[j-1]
			} else {
				break
			}
		}
	}
}

// Focus returns all files, symbols, imports, and calls associated with a specific package.
func Focus(g *graph.Graph, pkgName string) []Result {
	nl := strings.ToLower(pkgName)
	var results []Result

	// Find the package(s)
	var targetPkgs []graph.PackageNode
	for _, pkg := range g.Packages {
		if strings.ToLower(pkg.Name) == nl || strings.ToLower(pkg.Dir) == nl {
			targetPkgs = append(targetPkgs, pkg)
			results = append(results, Result{Kind: "package", Name: pkg.Name, File: pkg.Dir, Score: 10})
		}
	}

	if len(targetPkgs) == 0 {
		return results
	}

	// Make a set of files belonging to this package
	pkgFiles := make(map[string]bool)
	for _, pkg := range targetPkgs {
		for _, f := range pkg.Files {
			pkgFiles[f] = true
		}
	}

	// Add files and symbols
	for _, f := range g.Files {
		if pkgFiles[f.Path] {
			results = append(results, Result{Kind: "file", Name: f.Path, File: f.Path, Score: 9})
		}
	}

	for _, s := range g.Symbols {
		if pkgFiles[s.File] {
			name := s.Name
			if s.Receiver != "" {
				name = fmt.Sprintf("(%s).%s", s.Receiver, s.Name)
			}
			results = append(results, Result{Kind: string(s.Kind), Name: name, File: s.File, Line: s.Line, Score: 8})
		}
	}

	// Add things this package imports
	for _, imp := range g.Imports {
		if pkgFiles[imp.FromFile] {
			results = append(results, Result{Kind: "imports", Name: imp.ImportPath, File: imp.FromFile, Detail: "dependency", Score: 7})
		}
	}

	// Collect outgoing calls (callees) — deduplicated by name, filtered to real call expressions.
	// A real call expression either contains a dot (pkg.Func or method call) or starts with an
	// uppercase letter (exported symbol) or is a known Go builtin. Raw expressions that are pure
	// lowercase identifiers without a dot are almost always local variable names appearing as
	// arguments, not actual callee targets — skip them to avoid noise.
	goBuiltins := map[string]bool{
		"append": true, "len": true, "cap": true, "make": true, "new": true,
		"delete": true, "copy": true, "close": true, "panic": true, "recover": true,
		"print": true, "println": true, "error": true, "string": true,
	}
	isLikelyCallee := func(raw string) bool {
		if raw == "" {
			return false
		}
		if strings.Contains(raw, ".") {
			return true // pkg.Func or receiver.Method
		}
		if goBuiltins[raw] {
			return true
		}
		// Unexported single-word names without a dot are almost always local variables.
		if raw[0] >= 'a' && raw[0] <= 'z' {
			return false
		}
		return true // Uppercase = exported function
	}
	type calleeKey struct{ name, caller string }
	calleeCounts := make(map[string]int)   // callee name → total call count
	calleeSites := make(map[string]string) // callee name → representative caller
	callerCounts := make(map[calleeKey]bool)
	for _, c := range sourceCallSites(g.Calls) {
		if pkgFiles[c.File] {
			if !isLikelyCallee(c.CalleeRaw) {
				continue
			}
			calleeCounts[c.CalleeRaw]++
			calleeSites[c.CalleeRaw] = c.CallerName
		} else {
			for _, pkg := range targetPkgs {
				prefix := pkg.Name + "."
				if strings.HasPrefix(c.CalleeRaw, prefix) {
					callerCounts[calleeKey{c.CallerName, c.File}] = true
					break
				}
			}
		}
	}
	for name, count := range calleeCounts {
		detail := "called by " + calleeSites[name]
		if count > 1 {
			detail = fmt.Sprintf("%d calls, e.g. by %s", count, calleeSites[name])
		}
		results = append(results, Result{Kind: "callee", Name: name, Detail: detail, Score: 6})
	}
	for key := range callerCounts {
		results = append(results, Result{Kind: "caller", Name: key.name, File: key.caller, Score: 5})
	}

	sortResults(results)
	return results
}

// Implementers finds all structs that implement the given interface.
func Implementers(g *graph.Graph, interfaceName string) []Result {
	nl := strings.ToLower(interfaceName)
	var iface *graph.SymbolNode
	var results []Result
	seen := make(map[string]bool)

	for i, s := range g.Symbols {
		if s.Kind == graph.KindInterface && MatchSymbol(s, interfaceName) {
			iface = &g.Symbols[i]
			break
		}
	}

	if iface == nil || len(iface.InterfaceMethods) == 0 {
		return results
	}

	// 1. Precise Fast-Path (if --precise was used)
	if len(g.Implements) > 0 {
		for _, edge := range g.Implements {
			interfaceMatches := edge.InterfaceID != "" && strings.EqualFold(edge.InterfaceID, iface.ID)
			if edge.InterfaceID == "" {
				interfaceMatches = strings.ToLower(edge.Interface) == nl || strings.EqualFold(edge.Interface, iface.Name)
			}
			if interfaceMatches {
				// Find the concrete symbol
				for _, s := range g.Symbols {
					concreteMatches := edge.ConcreteID != "" && strings.EqualFold(edge.ConcreteID, s.ID)
					if edge.ConcreteID == "" {
						concreteMatches = s.Name == edge.Concrete
					}
					if s.Kind == graph.KindStruct && concreteMatches {
						result := Result{
							Kind:   "struct",
							Name:   s.Name,
							File:   s.File,
							Line:   s.Line,
							Detail: "implements " + iface.Name + " (type-checked)",
							Score:  10,
						}
						appendUniqueResult(&results, seen, result)
					}
				}
			}
		}
	}

	// 2. AST heuristic fallback (duck-typing). Precise package loading does not
	// include test variants, so merge test-file implementations even when the
	// type-checked production fast path found results. If precise resolution did
	// not find anything, retain the historical all-symbol heuristic fallback.
	preciseResults := len(results) > 0
	var structs []graph.SymbolNode
	for _, s := range g.Symbols {
		if s.Kind == graph.KindStruct && (!preciseResults || isTestFile(s.File)) {
			structs = append(structs, s)
		}
	}

	methodsByReceiver := make(map[string][]graph.SymbolNode)
	for _, s := range g.Symbols {
		if s.Kind == graph.KindMethod && s.Receiver != "" {
			recv := implementerReceiverKey(s)
			methodsByReceiver[recv] = append(methodsByReceiver[recv], s)
		}
	}

	for _, str := range structs {
		methods := methodsByReceiver[implementerReceiverKey(str)]
		if len(methods) < len(iface.InterfaceMethods) {
			continue
		}

		implemented := 0
		for reqName, reqSig := range iface.InterfaceMethods {
			for _, m := range methods {
				if m.Name == reqName && m.MethodSignature == reqSig {
					implemented++
					break
				}
			}
		}

		if implemented == len(iface.InterfaceMethods) {
			detail := "implements " + iface.Name
			if preciseResults && isTestFile(str.File) {
				detail += " (AST test heuristic)"
			}
			appendUniqueResult(&results, seen, Result{
				Kind:   "struct",
				Name:   str.Name,
				File:   str.File,
				Line:   str.Line,
				Detail: detail,
				Score:  10,
			})
		}
	}

	sortResults(results)
	return results
}

func implementerReceiverKey(s graph.SymbolNode) string {
	pkg := s.PackageName
	if idx := strings.Index(s.ID, "::"); idx > 0 {
		pkg = s.ID[:idx]
	} else if idx := strings.LastIndex(s.File, "/"); idx >= 0 {
		pkg = s.File[:idx] + "::" + pkg
	}
	receiver := s.Name
	if s.Receiver != "" {
		receiver = strings.TrimPrefix(s.Receiver, "*")
	}
	return strings.ToLower(pkg + "::" + receiver)
}

func appendUniqueResult(results *[]Result, seen map[string]bool, result Result) {
	key := strings.ToLower(fmt.Sprintf("%s:%d:%s", result.File, result.Line, result.Name))
	if seen[key] {
		return
	}
	seen[key] = true
	*results = append(*results, result)
}

// MatchSymbol checks if a SymbolNode matches a user query string (case-insensitively).
// It supports bare names ("Graph"), fully-qualified IDs ("pkg::Graph"), and package/receiver-qualified
// names ("graph.Graph", "(*graph.Graph).SomeMethod", "graph.Graph.SomeMethod", "(*Graph).SomeMethod").
func MatchSymbol(s graph.SymbolNode, query string) bool {
	if matched, qualified := qualifiedSymbolMatch(s, query); qualified {
		return matched
	}
	ql := strings.ToLower(query)

	// 1. Exact ID or Name match
	if strings.ToLower(s.ID) == ql || strings.ToLower(s.Name) == ql {
		return true
	}

	// 2. Exact Receiver+Method name matches
	if s.Receiver != "" {
		recName := strings.ToLower(fmt.Sprintf("%s.%s", strings.TrimPrefix(strings.TrimPrefix(s.Receiver, "*"), "("), s.Name))
		fullRecName := strings.ToLower(fmt.Sprintf("(%s).%s", s.Receiver, s.Name))
		if recName == ql || fullRecName == ql {
			return true
		}
	}

	// 3. Whole-identifier match inside the qualified ID (e.g. replacing "." with "::" for "pkg.Symbol")
	if strings.Contains(query, ".") {
		// Try converting "pkg.Symbol" to "pkg::Symbol"
		replaced := strings.ReplaceAll(ql, ".", "::")
		if idContainsWholeSelector(strings.ToLower(s.ID), replaced) {
			return true
		}

		// Also try structured dot-separated matching
		norm := strings.ReplaceAll(ql, "(", "")
		norm = strings.ReplaceAll(norm, ")", "")
		norm = strings.ReplaceAll(norm, "*", "")
		parts := strings.Split(norm, ".")

		if len(parts) == 2 {
			// Try package + name match
			if strings.ToLower(s.PackageName) == parts[0] && strings.ToLower(s.Name) == parts[1] {
				return true
			}
			// Try receiver + method match
			if s.Receiver != "" {
				rec := strings.ReplaceAll(strings.ToLower(s.Receiver), "*", "")
				if rec == parts[0] && strings.ToLower(s.Name) == parts[1] {
					return true
				}
			}
		} else if len(parts) == 3 {
			// Try package + receiver + method match
			if s.Receiver != "" {
				rec := strings.ReplaceAll(strings.ToLower(s.Receiver), "*", "")
				if strings.ToLower(s.PackageName) == parts[0] && rec == parts[1] && strings.ToLower(s.Name) == parts[2] {
					return true
				}
			}
		}
	}

	return false
}

// matchSymbolExact checks the same user-facing symbol forms as MatchSymbol,
// but never uses substring matching. In addition to bare names and canonical
// SymbolNode IDs, it accepts package- and receiver-qualified dot notation:
//
//	Run
//	cli.Run
//	Service.Run
//	(*Service).Run
//	service.Service.Run
//	(*service.Service).Run
//
// Parentheses and pointer markers describe the same receiver identity for
// lookup purposes, so normalizing them keeps value/pointer spelling ergonomic
// while the package, receiver, and symbol components still match exactly.
// selectorNormalizer and receiverNormalizer are built once: constructing a
// strings.Replacer per comparison dominated test-attribution time on large
// graphs. A strings.Replacer is safe for concurrent use.
var (
	selectorNormalizer = strings.NewReplacer("(", "", ")", "", "*", "", " ", "")
	receiverNormalizer = strings.NewReplacer("(", "", ")", "", "*", "")
)

func matchSymbolExact(s graph.SymbolNode, query string) bool {
	query = strings.TrimSpace(query)
	if matched, qualified := qualifiedSymbolMatch(s, query); qualified {
		return matched
	}
	if strings.EqualFold(s.ID, query) || strings.EqualFold(s.Name, query) {
		return true
	}
	if isFullyQualifiedID(query) {
		return false
	}

	normalize := func(value string) string {
		value = strings.ToLower(strings.TrimSpace(value))
		value = selectorNormalizer.Replace(value)
		return value
	}

	qualifiedQuery := normalize(query)
	if s.Receiver == "" {
		// pkg.Name selects a package-level symbol; a method is pkg.Recv.Name
		// or Recv.Name, so "search.Untested" never also selects
		// (*Snapshot).Untested.
		return qualifiedQuery == normalize(s.PackageName+"."+s.Name)
	}

	receiver := strings.TrimPrefix(strings.TrimSpace(s.Receiver), "*")
	return qualifiedQuery == normalize(receiver+"."+s.Name) ||
		qualifiedQuery == normalize(s.PackageName+"."+receiver+"."+s.Name)
}

// FindSymbols returns all symbols matching the given query term.
func FindSymbols(g *graph.Graph, term string) []graph.SymbolNode {
	var matches []graph.SymbolNode
	for i := range g.Symbols {
		if MatchSymbol(g.Symbols[i], term) {
			matches = append(matches, g.Symbols[i])
		}
	}
	return preferExactCase(matches, term)
}

// preferExactCase keeps the matches whose name has the query's exact letter
// case when matching ignored case and both spellings exist (Store.checkpoint
// and Store.Checkpoint): the spelled one is meant.
func preferExactCase(matches []graph.SymbolNode, term string) []graph.SymbolNode {
	if len(matches) < 2 {
		return matches
	}
	bare := suggestionBareName(term)
	if bare == "" {
		return matches
	}
	var exact []graph.SymbolNode
	for _, match := range matches {
		if match.Name == bare {
			exact = append(exact, match)
		}
	}
	if len(exact) == 0 || len(exact) == len(matches) {
		return matches
	}
	for _, match := range matches {
		// Only drop matches that differ from the query by case alone.
		if match.Name != bare && !strings.EqualFold(match.Name, bare) {
			return matches
		}
	}
	return exact
}

func matchTestTarget(target, testFunc, term string) bool {
	if strings.EqualFold(target, term) {
		return true
	}
	if term == "" {
		return true
	}
	tl := strings.ToLower(term)
	targetLower := strings.ToLower(target)
	testFuncLower := strings.ToLower(testFunc)

	// Retain both package and receiver identity for package.Receiver.Method.
	normalized := receiverNormalizer.Replace(tl)
	if parts := strings.Split(normalized, "."); len(parts) == 3 {
		if pkg, name, ok := strings.Cut(targetLower, "::"); ok {
			actual := receiverNormalizer.Replace(name)
			return (pkg == parts[0] || strings.HasSuffix(pkg, "/"+parts[0])) && actual == parts[1]+"."+parts[2]
		}
	}

	// Precise test attribution stores method targets as stable IDs such as
	// "example.com/p::(*Service).Login". Accept the natural Receiver.Method
	// query form without broadening it to another receiver with the same method.
	if wanted, wantedOK := receiverMethodSelector(tl); wantedOK {
		if actual, actualOK := receiverMethodSelector(targetLower); actualOK {
			return actual == wanted
		}
	}

	if strings.Contains(targetLower, tl) || strings.Contains(testFuncLower, tl) {
		return true
	}

	// Support dot-separated package prefix
	if strings.Contains(term, ".") {
		replaced := strings.ReplaceAll(tl, ".", "::")
		if strings.Contains(targetLower, replaced) || strings.Contains(testFuncLower, replaced) {
			return true
		}

		// Also support matching on normalized parts
		norm := strings.ReplaceAll(tl, "(", "")
		norm = strings.ReplaceAll(norm, ")", "")
		norm = strings.ReplaceAll(norm, "*", "")
		parts := strings.Split(norm, ".")

		if len(parts) == 2 {
			targetSuffix := strings.ToLower(target)
			if idx := strings.Index(targetSuffix, "::"); idx >= 0 {
				pkgPart := targetSuffix[:idx]
				symPart := targetSuffix[idx+2:]
				if (strings.HasSuffix(pkgPart, parts[0]) || strings.Contains(pkgPart, "/"+parts[0])) && strings.Contains(symPart, parts[1]) {
					return true
				}
			}
		}
	}
	return false
}

func receiverMethodSelector(value string) (string, bool) {
	if idx := strings.LastIndex(value, "::"); idx >= 0 {
		value = value[idx+2:]
	}
	value = receiverNormalizer.Replace(strings.TrimSpace(value))
	parts := strings.Split(value, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", false
	}
	return parts[0] + "." + parts[1], true
}

// Source extracts exact source lines for a named function, method, struct,
// interface, type, variable, or constant. When an ambiguous name includes both
// safe and unreadable matches, the safe matches are returned; it fails only
// when no matching source block can be read safely.
func Source(g *graph.Graph, rootDir, symbolName string) (string, error) {
	if _, ok := indexedGoFile(g, symbolName); ok {
		return FileOutline(g, rootDir, symbolName)
	}
	targets, err := sourceTargetsOrField(g, rootDir, symbolName)
	if err != nil {
		if len(targets) == 0 {
			// Not declared in the build context: a file it excludes may.
			if out, ok, inactiveErr := InactiveSource(g, rootDir, symbolName); ok {
				return out, inactiveErr
			}
		}
		return "", err
	}
	out, err := sourceBlocks(g, rootDir, symbolName, targets)
	if err == nil && len(targets) == 1 {
		if note := caseMatchNote(symbolName, targets[0]); note != "" {
			out = note + "\n" + out
		}
	}
	if err == nil {
		if note := InactiveVariantsNote(g, symbolName); note != "" {
			out = note + "\n" + out
		}
	}
	return out, err
}

// caseMatchNote says so when a selector matched a declaration whose name
// differs only in letter case, since Go names are case-sensitive and the
// caller may have meant a different, nonexistent declaration.
func caseMatchNote(selector string, target graph.SymbolNode) string {
	name := strings.TrimSpace(selector)
	if position := strings.LastIndexAny(name, ":."); position >= 0 {
		name = name[position+1:]
	}
	if name == "" || name == target.Name || !strings.EqualFold(name, target.Name) {
		return ""
	}
	return fmt.Sprintf("// note: no declaration is named %s; showing %s, whose name differs only in letter case", name, target.Name)
}

// sourceTargets resolves the declarations a source selector names, preferring
// exact and then case-sensitive matches. It fails when nothing matches.
// sourceTargetsOrField resolves symbolName like sourceTargets and, when it
// names no declaration exactly, as Type.Field: a struct selector plus one
// field. An exact Type.Field wins over a fuzzy (substring) declaration match.
func sourceTargetsOrField(g *graph.Graph, rootDir, symbolName string) ([]graph.SymbolNode, error) {
	targets, err := sourceTargets(g, symbolName)
	for _, candidate := range FindSymbols(g, symbolName) {
		if matchSymbolExact(candidate, symbolName) {
			return targets, err
		}
	}
	field, ok, fieldErr := fieldTarget(g, rootDir, symbolName)
	if !ok {
		return targets, err
	}
	if fieldErr != nil {
		return nil, fieldErr
	}
	return []graph.SymbolNode{field}, nil
}

func sourceTargets(g *graph.Graph, symbolName string) ([]graph.SymbolNode, error) {
	targets, err := sourceCandidates(g, symbolName)
	if err != nil {
		return nil, err
	}
	return singleSourceTarget(g, symbolName, targets)
}

// sourceCandidates returns the declarations a source name selects, narrowed
// to exact and same-case matches, before any ambiguity check.
func sourceCandidates(g *graph.Graph, symbolName string) ([]graph.SymbolNode, error) {
	if err := validateQualifiedSelector(symbolName); err != nil {
		return nil, err
	}
	targets := FindSymbols(g, symbolName)
	var exact []graph.SymbolNode
	for _, candidate := range targets {
		if matchSymbolExact(candidate, symbolName) {
			exact = append(exact, candidate)
		}
	}
	if len(exact) > 0 {
		targets = exact
	}
	// Go identifiers are case-sensitive: SymbolIdentity and symbolIdentity are
	// different declarations. Prefer case-sensitive name or ID matches.
	if len(targets) > 1 {
		var sameCase []graph.SymbolNode
		trimmed := strings.TrimSpace(symbolName)
		for _, candidate := range targets {
			if candidate.Name == trimmed || candidate.ID == trimmed {
				sameCase = append(sameCase, candidate)
			}
		}
		if len(sameCase) > 0 {
			targets = sameCase
		}
	}
	return targets, nil
}

// singleSourceTarget fails with a hint when targets is empty and with the
// candidate selectors when it holds more than one declaration.
func singleSourceTarget(g *graph.Graph, symbolName string, targets []graph.SymbolNode) ([]graph.SymbolNode, error) {
	if len(targets) == 0 {
		if strings.HasSuffix(symbolName, ".go") {
			return nil, fmt.Errorf("no indexed file is named or located at %s; use the repository-relative path (gograph query <declaration> prints it)", symbolName)
		}
		if hint := FileSelectorHint(g, symbolName); hint != "" {
			return nil, fmt.Errorf("symbol '%s' not found; %s", symbolName, hint)
		}
		if hint := NotFoundHint(g, symbolName); hint != "" {
			return nil, fmt.Errorf("symbol '%s' not found; %s", symbolName, hint)
		}
		return nil, fmt.Errorf("symbol '%s' not found", symbolName)
	}
	if len(targets) > 1 {
		candidates := make([]string, 0, len(targets))
		for _, target := range targets {
			candidates = append(candidates, fmt.Sprintf("%s (%s:%d; selector %s)", target.ID, target.File, target.Line, fileSelector(target)))
		}
		sort.Strings(candidates)
		return nil, fmt.Errorf("source for %q is ambiguous; select a candidate: %s", symbolName, strings.Join(candidates, "; "))
	}
	return targets, nil
}

func sourceBlocks(g *graph.Graph, rootDir, symbolName string, targets []graph.SymbolNode) (string, error) {
	var results []string
	var readErrs []error
	extractedCount := 0
	limit := 5
	sourceReader, err := sourcefs.Open(rootDir)
	if err != nil {
		return "", fmt.Errorf("open repository source root: %w", err)
	}
	defer func() { _ = sourceReader.Close() }()
	processed := 0
	for _, target := range targets {
		if extractedCount >= limit {
			results = append(results, fmt.Sprintf("// WARNING: %d other implementations of '%s' were found but omitted to save tokens. Please be more specific (e.g., Receiver.Method).", len(targets)-processed, symbolName))
			break
		}
		processed++

		data, err := sourceReader.ReadFile(target.File)
		if err != nil {
			readErrs = append(readErrs, fmt.Errorf("read source file %s: %w", target.File, err))
			continue
		}
		// Indexed line ranges belong to the bytes that were indexed. Serving
		// them from a changed file returns the wrong code without any sign of
		// it, so a changed file is refused with the remedy instead.
		if recorded := indexedFileDigest(g, target.File); recorded != "" && recorded != graph.SourceDigest(data) {
			readErrs = append(readErrs, fmt.Errorf("%s changed after the graph was built, so its indexed line range is stale; run gograph build . and retry", target.File))
			continue
		}

		lines := strings.Split(string(data), "\n")
		start := target.Line - 1
		end := target.EndLine

		if start < 0 {
			start = 0
		}
		if end > len(lines) {
			end = len(lines)
		}
		if start >= end {
			readErrs = append(readErrs, fmt.Errorf("invalid line range %d to %d for %s", target.Line, target.EndLine, target.ID))
			continue
		}

		extracted := strings.Join(lines[start:end], "\n")
		results = append(results, fmt.Sprintf("// %s (%s:%d-%d)\n%s", target.ID, target.File, target.Line, target.EndLine, extracted))
		extractedCount++
	}
	if extractedCount == 0 {
		return "", fmt.Errorf("source for %q is unavailable: %w", symbolName, errors.Join(readErrs...))
	}

	code := strings.Join(results, "\n\n---\n\n")
	const maxSourceBytes = 64 * 1024
	if len(code) > maxSourceBytes {
		return "", fmt.Errorf("source for %q is %d bytes, exceeding the %d byte budget%s", symbolName, len(code), maxSourceBytes, oversizeSourceHint(targets, len(code), maxSourceBytes))
	}
	return code, nil
}

// oversizeSourceHint names the declaration's span and a first line range that
// fits the budget, so an oversized declaration can be read in parts.
func oversizeSourceHint(targets []graph.SymbolNode, size, budget int) string {
	if len(targets) != 1 {
		return "; select one declaration (file.go:Name) or read a range with gograph source FILE:START-END"
	}
	target := targets[0]
	lines := target.EndLine - target.Line + 1
	if lines <= 1 || size <= 0 {
		return ""
	}
	perChunk := lines * budget * 9 / 10 / size
	if perChunk < 1 {
		perChunk = 1
	}
	end := target.Line + perChunk - 1
	return fmt.Sprintf("; it spans %s:%d-%d (%d lines); read it in ranges, starting with gograph source %s:%d-%d", target.File, target.Line, target.EndLine, lines, target.File, target.Line, end)
}

// Orphans finds functions and methods that are never explicitly called in the codebase.
func Orphans(g *graph.Graph) []Result {
	var results []Result
	calledNames := make(map[string]bool)

	for _, c := range g.Calls {
		parts := strings.Split(c.CalleeRaw, ".")
		calledNames[parts[len(parts)-1]] = true
		calledNames[c.CalleeRaw] = true
	}

	for _, s := range g.Symbols {
		if s.Kind != graph.KindFunction && s.Kind != graph.KindMethod {
			continue
		}
		if s.Name == "main" || s.Name == "init" {
			continue
		}

		// Check if the name is explicitly called
		if !calledNames[s.Name] {
			results = append(results, Result{
				Kind:   string(s.Kind),
				Name:   s.Name,
				File:   s.File,
				Line:   s.Line,
				Detail: "0 explicit calls found",
				Score:  5,
			})
		}
	}

	sortResults(results)
	return results
}

// Fields extracts all fields for a given struct.
func Fields(g *graph.Graph, structName string) []Result {
	var results []Result

	targets := FindSymbols(g, structName)
	for _, s := range targets {
		if s.Kind == graph.KindStruct {
			for _, f := range s.StructFields {
				detail := f.Type
				if f.Tag != "" {
					detail += " " + f.Tag
				}
				results = append(results, Result{
					Kind:   "field",
					Name:   f.Name,
					File:   s.File,
					Line:   s.Line,
					Detail: detail,
					Score:  10,
				})
			}
			break
		}
	}

	return results
}

// Impact traverses the call graph backwards to find all symbols that eventually call the target symbol.
func Impact(g *graph.Graph, name string, includeTests bool) []Result {
	return ImpactMultiple(g, []string{name}, "downstream impact of "+name, includeTests)
}

// ImpactMultiple calculates blast radius for multiple root symbols simultaneously.
//
// The BFS frontier is a mixed set of full SymbolNode.ID values (exact-identity
// match against CalleeSymbolID — no name conflation) and lowercase short
// names (substring match against CalleeRaw — legacy fallback for edges
// without CalleeSymbolID). Each newly-discovered caller is queued by its
// own SymbolNode.ID so its uplink search is performed once per symbol, even
// when many symbols share the same short name.
func ImpactMultiple(g *graph.Graph, names []string, reason string, includeTests bool) []Result {
	return ImpactWithOptions(g, names, reason, ImpactOptions{IncludeTests: includeTests})
}

// Routes extracts all HTTP REST API routes found in the codebase.
func Routes(g *graph.Graph) []Result {
	var results []Result
	for _, r := range g.Routes {
		detail := "handled by " + r.Handler
		if r.UnresolvedPath {
			detail += " [unresolved path: non-constant expression or unavailable type information; run gograph build . --precise]"
		}
		if r.ReceiverUnresolved {
			detail += " [route candidate: receiver type unresolved; run gograph build . --precise]"
		}
		if h := r.ReturnedHandler; h != nil {
			detail += fmt.Sprintf(" [factory call; returned handler %s at %s:%d]", h.Name, h.File, h.Line)
		}
		if r.DynamicHandler {
			detail += " [dynamic handler — cannot be statically resolved; factory call recorded, returned handler not resolved]"
			if g.Build != nil && g.Build.Precision == "ast" {
				detail += " [A precise build resolves statically known factory handlers; run gograph build . --precise]"
			}
		}
		results = append(results, Result{
			Kind:   "route",
			Name:   fmt.Sprintf("%s %s", r.Method, r.Path),
			File:   r.File,
			Line:   r.Line,
			Detail: detail,
			Score:  10,
		})
	}
	sortResults(results)
	return results
}

// ExternalImports tracks which files import a specific external package.
func ExternalImports(g *graph.Graph, pkg string) []Result {
	var results []Result
	nl := strings.ToLower(pkg)
	for _, i := range g.Imports {
		if strings.Contains(strings.ToLower(i.ImportPath), nl) {
			results = append(results, Result{
				Kind:   "import",
				Name:   i.ImportPath,
				File:   i.FromFile,
				Line:   0,
				Detail: "imported by " + i.FromPackage,
				Score:  10,
			})
		}
	}
	sortResults(results)
	return results
}

// SQL extracts all database SQL queries found in the codebase.
// Errors extracts all custom error messages and panics.
// Set includeTests to false to exclude errors from test files.
func Errors(g *graph.Graph, term string, includeTests bool) []Result {
	var results []Result
	nl := strings.ToLower(term)
	for _, err := range g.Errors {
		if !includeTests && isTestFile(err.File) {
			continue
		}
		if term == "" || strings.Contains(strings.ToLower(err.Message), nl) {
			results = append(results, Result{
				Kind:   "error",
				Name:   err.Message,
				File:   err.File,
				Line:   err.Line,
				Detail: "thrown by " + err.Function,
				Score:  10,
			})
		}
	}
	sortResults(results)
	return results
}

func isTestFile(path string) bool {
	return pathrank.IsTestPath(path)
}

// Embeds shows what structs embed the target struct.
func Embeds(g *graph.Graph, structName string) []Result {
	var results []Result
	for _, s := range g.Symbols {
		for _, e := range s.EmbeddedStructs {
			if e == structName || e == "*"+structName {
				results = append(results, Result{
					Kind:   "embed",
					Name:   s.Name,
					File:   s.File,
					Line:   s.Line,
					Detail: "embeds " + structName,
					Score:  10,
				})
			}
		}
	}
	sortResults(results)
	return results
}

// Public shows only the exported symbols of a package.
func Public(g *graph.Graph, pkgQuery string) []Result {
	// pkgQuery can be any of:
	//   - basename:       "service"
	//   - relative path:  "./internal/service"  or  "internal/service"
	//   - import path:    "identuum.ai/internal/service"
	// Previously only the basename matched; the other three forms returned
	// "No exported symbols found" even when the package was present in the
	// graph. Normalise the query and match against every form a symbol can
	// reasonably be identified by.
	q := strings.TrimPrefix(pkgQuery, "./")
	q = strings.TrimSuffix(q, "/")
	qLower := strings.ToLower(q)
	qBasename := qLower
	if i := strings.LastIndex(qLower, "/"); i >= 0 {
		qBasename = qLower[i+1:]
	}

	matchesPackage := func(s graph.SymbolNode) bool {
		pkgLower := strings.ToLower(s.PackageName)
		if pkgLower == qLower {
			return true // basename match: query was "service" and pkg name is "service"
		}
		if pkgLower != qBasename {
			return false
		}
		// Query is a path of some kind ("internal/service",
		// "identuum.ai/internal/service", "./internal/service"). The
		// package's short name matches the query's last segment; confirm
		// via the file's containing directory so we don't conflate two
		// same-named packages in different directories.
		//
		// File paths in graph.json are repo-relative (e.g.
		// "internal/service/admin.go"). The query may carry a module
		// prefix (e.g. "identuum.ai/internal/...") or not. Treating each
		// as a suffix of the other handles both cases:
		//   - query "internal/service" vs fileDir "internal/service"      → equal
		//   - query "identuum.ai/internal/service" vs "internal/service"  → query suffix
		//   - query "service" already handled above (basename match)
		fileDir := strings.ToLower(strings.ReplaceAll(s.File, "\\", "/"))
		if i := strings.LastIndex(fileDir, "/"); i >= 0 {
			fileDir = fileDir[:i]
		}
		if fileDir == qLower {
			return true
		}
		if strings.HasSuffix(qLower, "/"+fileDir) || strings.HasSuffix(fileDir, "/"+qLower) {
			return true
		}
		return false
	}

	var results []Result
	for _, s := range g.Symbols {
		if !matchesPackage(s) {
			continue
		}
		if len(s.Name) == 0 || s.Name[0] < 'A' || s.Name[0] > 'Z' {
			continue
		}
		results = append(results, Result{
			Kind:   string(s.Kind),
			Name:   s.Name,
			File:   s.File,
			Line:   s.Line,
			Detail: s.Signature,
			Score:  10,
		})
	}
	sortResults(results)
	return results
}

// Envs returns all environment variable reads in the graph,
// optionally filtered by a keyword term.
func Envs(g *graph.Graph, term string) []Result {
	nl := strings.ToLower(term)
	var results []Result
	for _, ev := range g.EnvReads {
		if term == "" || strings.Contains(strings.ToLower(ev.Key), nl) || strings.Contains(strings.ToLower(ev.Accessor), nl) {
			detail := fmt.Sprintf("read via %s", ev.Accessor)
			if ev.Function != "" {
				detail += " in " + ev.Function
			}
			results = append(results, Result{
				Kind:   "env",
				Name:   ev.Key,
				File:   ev.File,
				Line:   ev.Line,
				Detail: detail,
				Score:  10,
			})
		}
	}
	sortResults(results)
	return results
}

// HTTPCalls returns all detected HTTP client calls in the graph,
// optionally filtered by a keyword term (matches method, URL, or function name).
func HTTPCalls(g *graph.Graph, term string) []Result {
	nl := strings.ToLower(term)
	var results []Result
	for _, h := range g.HTTPCalls {
		if term == "" ||
			strings.Contains(strings.ToLower(h.Method), nl) ||
			strings.Contains(strings.ToLower(h.URL), nl) ||
			strings.Contains(strings.ToLower(h.FunctionName), nl) {
			detail := fmt.Sprintf("%s %s", h.Method, h.URL)
			if h.HasDynamic {
				detail += " [dynamic]"
			}
			if h.URLBase != "" {
				detail += fmt.Sprintf(" [base=%s suffix=%q static=%t]", h.URLBase, h.URLSuffix, h.URLSuffixStatic)
			}
			if h.RequestOnly {
				detail += " [request construction; dispatch unproven]"
			}
			detail += " in " + h.FunctionName
			results = append(results, Result{
				Kind:   "httpcall",
				Name:   fmt.Sprintf("%s %s", h.Method, h.URL),
				File:   h.SourceFile,
				Line:   h.SourceLine,
				Detail: detail,
				Score:  10,
			})
		}
	}
	sortResults(results)
	return results
}

// Interfaces returns all interfaces that the named struct satisfies,
// using duck-typing: a struct satisfies an interface if it has all methods
// listed in InterfaceMethods (by name). Only interfaces defined in the graph
// are checked.
func Interfaces(g *graph.Graph, structName string) []Result {
	var results []Result
	var targetStruct *graph.SymbolNode
	for i := range g.Symbols {
		if g.Symbols[i].Kind == graph.KindStruct && MatchSymbol(g.Symbols[i], structName) {
			targetStruct = &g.Symbols[i]
			break
		}
	}

	// 1. Precise Fast-Path (if --precise was used)
	if len(g.Implements) > 0 && targetStruct != nil {
		for _, edge := range g.Implements {
			concreteMatches := edge.ConcreteID != "" && strings.EqualFold(edge.ConcreteID, targetStruct.ID)
			if edge.ConcreteID == "" {
				concreteMatches = strings.EqualFold(edge.Concrete, targetStruct.Name)
			}
			if concreteMatches {
				// Find the interface symbol
				for _, s := range g.Symbols {
					interfaceMatches := edge.InterfaceID != "" && strings.EqualFold(edge.InterfaceID, s.ID)
					if edge.InterfaceID == "" {
						interfaceMatches = s.Name == edge.Interface
					}
					if s.Kind == graph.KindInterface && interfaceMatches {
						results = append(results, Result{
							Kind:   "interface",
							Name:   s.Name,
							File:   s.File,
							Line:   s.Line,
							Detail: fmt.Sprintf("%s satisfies %s (type-checked)", structName, s.Name),
							Score:  10,
						})
					}
				}
			}
		}
		if len(results) > 0 {
			sortResults(results)
			return results
		}
	}

	// 2. AST Heuristic Fallback (duck-typing)
	// Build a map of method names owned by the struct (via method receivers).
	structMethods := make(map[string]bool)
	for _, s := range g.Symbols {
		if s.Kind != graph.KindMethod {
			continue
		}
		// Receiver can be "Foo" or "*Foo".
		recv := strings.TrimPrefix(s.Receiver, "*")
		if recv == structName {
			structMethods[s.Name] = true
		}
	}

	for _, iface := range g.Symbols {
		if iface.Kind != graph.KindInterface || len(iface.InterfaceMethods) == 0 {
			continue
		}
		// Check that the struct implements every method on the interface.
		satisfied := true
		for methodName := range iface.InterfaceMethods {
			if !structMethods[methodName] {
				satisfied = false
				break
			}
		}
		if satisfied {
			results = append(results, Result{
				Kind:   "interface",
				Name:   iface.Name,
				File:   iface.File,
				Line:   iface.Line,
				Detail: fmt.Sprintf("%s satisfies %s (%d methods)", structName, iface.Name, len(iface.InterfaceMethods)),
				Score:  10,
			})
		}
	}
	sortResults(results)
	return results
}

// Concurrency returns all concurrency primitives in the graph,
// optionally filtered by a kind keyword (e.g. "goroutine", "mutex").
func Concurrency(g *graph.Graph, term string) []Result {
	nl := strings.ToLower(term)
	var results []Result
	for _, c := range g.Concurrency {
		if term == "" || strings.Contains(strings.ToLower(c.Kind), nl) || strings.Contains(strings.ToLower(c.Function), nl) {
			results = append(results, Result{
				Kind:   "concurrency",
				Name:   c.Kind,
				File:   c.File,
				Line:   c.Line,
				Detail: fmt.Sprintf("%s — %s", c.Function, c.Detail),
				Score:  10,
			})
		}
	}
	sortResults(results)
	return results
}

// Tests returns all test functions that exercise the named symbol.
// Pass an empty term to list all test edges.
// uniqueExactMethod returns the one method that term names exactly, such as
// Receiver.Method. Other spellings keep the name-based test match.
func uniqueExactMethod(g *graph.Graph, term string) (graph.SymbolNode, bool) {
	var found graph.SymbolNode
	count := 0
	for _, symbol := range g.Symbols {
		if (symbol.Kind == graph.KindFunction || symbol.Kind == graph.KindMethod) && matchSymbolExact(symbol, term) {
			found, count = symbol, count+1
		}
	}
	return found, count == 1 && found.Kind == graph.KindMethod
}

func Tests(g *graph.Graph, term string) []Result {
	// An AST graph records test targets by name only, so a resolved
	// selector also matches unresolved references that can name the symbol.
	var selected *callTargetMatcher
	var selectedSymbol graph.SymbolNode
	target, ok := qualifiedTarget(g, term)
	if !ok {
		// Receiver.Method and other exact spellings that select one
		// declaration also bind to it, so unresolved test calls are matched
		// by name and receiver type, not by their raw text.
		target, ok = uniqueExactMethod(g, term)
	}
	if ok {
		term = target.ID
		selected, selectedSymbol = newSymbolCallMatcher(g, target), target
	}
	var results []Result
	seen := make(map[string]bool)
	for _, te := range g.TestEdges {
		var matched bool
		if selected != nil {
			// A resolved declaration matches its own stable ID and unresolved
			// calls that can name it; substring matches on test or target
			// names would add unrelated tests (TestStoreRead for Manager.Read).
			matched = te.TargetSymbolID == term || te.TargetSymbolID == "" &&
				selected.rawCallMayTarget(graph.CallEdge{CalleeRaw: te.Target, QualifierType: te.QualifierType, File: te.File, Resolution: te.Resolution}, "", selectedSymbol)
		} else {
			matched = matchTestTarget(te.Target, te.TestFunc, term) || te.TargetSymbolID != "" && matchTestTarget(te.TargetSymbolID, te.TestFunc, term)
		}
		if matched {
			key := fmt.Sprintf("%s|%s|%s", te.TestFunc, te.Target, te.TargetSymbolID)
			if seen[key] {
				continue
			}
			seen[key] = true
			target := te.Target
			if te.TargetSymbolID != "" {
				target = te.TargetSymbolID
				if te.Resolution != "" {
					target += " [" + string(te.Resolution) + "]"
				}
			}
			results = append(results, Result{
				Kind:   "test",
				Name:   te.TestFunc,
				File:   te.File,
				Line:   te.Line,
				Detail: fmt.Sprintf("exercises %s", target),
				Score:  10,
			})
		}
	}
	sortResults(results)
	return results
}

// Constructors finds functions whose return signature includes the target struct type,
// indicating they are constructors or factory functions. Matches both pointer and value returns.
func Constructors(g *graph.Graph, structName string) []Result {
	var results []Result
	// Match structName preceded by *, space, or dot, and followed by comma, space, paren, or end of string.
	pattern := `(?:[* \.])` + regexp.QuoteMeta(structName) + `(?:[,) ]|$)`
	re, err := regexp.Compile(pattern)
	if err != nil {
		return results
	}

	// Unqualified pattern for same-package constructors
	var samePkgPat *regexp.Regexp
	var samePkgName string
	if parts := strings.Split(structName, "."); len(parts) == 2 {
		samePkgName = strings.ToLower(parts[0])
		patternSame := `(?:[* ])` + regexp.QuoteMeta(parts[1]) + `(?:[,) ]|$)`
		samePkgPat, _ = regexp.Compile(patternSame)
	}

	for _, s := range g.Symbols {
		if s.Kind != graph.KindFunction && s.Kind != graph.KindMethod {
			continue
		}
		sig := s.Signature
		// Find where parameters end: the last ") " separates params from return type.
		// A void function like "func Foo(g *Graph)" has no ") " (ends with ")").
		idx := strings.LastIndex(sig, ") ")
		if idx == -1 {
			// No return type — skip entirely to avoid false positives on params.
			continue
		}
		returnSig := sig[idx:]

		matched := re.MatchString(returnSig)
		if !matched && samePkgPat != nil && strings.ToLower(s.PackageName) == samePkgName {
			matched = samePkgPat.MatchString(returnSig)
		}

		if matched {
			results = append(results, Result{
				Kind:   "constructor",
				Name:   s.Name,
				File:   s.File,
				Line:   s.Line,
				Detail: "returns " + structName,
				Score:  10,
			})
		}
	}
	sortResults(results)
	return results
}

// Schema finds the Go struct that maps to a specific database table or schema name via struct tags.
func Schema(g *graph.Graph, tableName string) []Result {
	var results []Result
	nl := strings.ToLower(tableName)

	// Pre-compute the search targets to avoid string concatenation inside the loop
	targets := []string{
		`"` + nl + `"`,
		`'` + nl + `'`,
		`:` + nl + `"`,
		`:` + nl + `'`,
		`"` + nl + `,`,
		`'` + nl + `,`,
	}

	for _, s := range g.Symbols {
		if s.Kind == graph.KindStruct {
			for _, f := range s.StructFields {
				t := strings.ToLower(f.Tag)
				matched := false
				for _, target := range targets {
					if strings.Contains(t, target) {
						matched = true
						break
					}
				}
				if matched {
					results = append(results, Result{
						Kind:   "schema",
						Name:   s.Name,
						File:   s.File,
						Line:   s.Line,
						Detail: fmt.Sprintf("field %s mapped to %s", f.Name, f.Tag),
						Score:  10,
					})
					break // only report the struct once
				}
			}
		}
	}
	sortResults(results)
	return results
}

// Globals finds package-level variables, constants, and functions mutating variables.
func Globals(g *graph.Graph, pkgName string) []Result {
	var results []Result
	inPackage := globalsPackageMatcher(pkgName)
	var globalVars []graph.SymbolNode

	// Find global variables and constants in the given package
	for _, s := range g.Symbols {
		if (s.Kind == graph.KindVar || s.Kind == graph.KindConst) && inPackage(s) {
			if s.Kind == graph.KindVar {
				globalVars = append(globalVars, s)
			}
			results = append(results, Result{
				Kind:   string(s.Kind),
				Name:   s.Name,
				File:   s.File,
				Line:   s.Line,
				Detail: "package-level " + string(s.Kind) + " in " + s.PackageName,
				Score:  10,
			})
		}
	}

	// Find mutators for those variables
	for _, v := range globalVars {
		for _, m := range g.Mutations {
			// This is a heuristic: if an Ident was mutated with the same name, we list it.
			// It might have false positives with local variables shadowing the global.
			if m.Field == v.Name {
				results = append(results, Result{
					Kind:   "mutator",
					Name:   m.Function,
					File:   m.File,
					Line:   m.Line,
					Detail: "assigns to global var " + v.Name,
					Score:  8,
				})
			}
		}
	}

	sortResults(results)
	return results
}

// globalsPackageMatcher selects symbols for Globals. A term containing "/" is a
// package path: it matches the symbol's directory (repository-relative) or its
// import path exactly or as a "/"-bounded suffix. Any other term keeps the
// case-insensitive substring match on the package name.
func globalsPackageMatcher(term string) func(graph.SymbolNode) bool {
	cleaned := strings.Trim(filepath.ToSlash(filepath.Clean(term)), "/")
	if !strings.Contains(cleaned, "/") {
		nl := strings.ToLower(term)
		return func(s graph.SymbolNode) bool {
			return strings.Contains(strings.ToLower(s.PackageName), nl)
		}
	}
	return func(s graph.SymbolNode) bool {
		if filepath.ToSlash(filepath.Dir(s.File)) == cleaned {
			return true
		}
		importPath := symbolPackagePath(s.ID)
		return importPath == cleaned || strings.HasSuffix(importPath, "/"+cleaned)
	}
}

// Mocks finds structs that implement the given interface, filtered to test or mock files.
func Mocks(g *graph.Graph, interfaceName string) []Result {
	implementers := Implementers(g, interfaceName)
	var results []Result
	for _, res := range implementers {
		if isTestFile(res.File) {
			res.Kind = "mock"
			res.Detail = "mock " + res.Detail
			results = append(results, res)
		}
	}
	return results
}

// Fixtures finds test helper types and factory functions in test files for a package.
func Fixtures(g *graph.Graph, pkgName string) []Result {
	var results []Result
	// A package name matches by substring; a path (internal/app or an
	// import path) matches that package's directory or import path.
	inPackage := globalsPackageMatcher(pkgName)

	for _, s := range g.Symbols {
		if !isTestFile(s.File) {
			continue
		}
		if !inPackage(s) {
			continue
		}
		if strings.HasPrefix(s.Name, "Test") || strings.HasPrefix(s.Name, "Benchmark") || strings.HasPrefix(s.Name, "Example") {
			continue
		}

		results = append(results, Result{
			Kind:   "fixture",
			Name:   s.Name,
			File:   s.File,
			Line:   s.Line,
			Detail: string(s.Kind) + " in test file",
			Score:  10,
		})
	}

	sortResults(results)
	return results
}

// UntestedResult describes a called production function without an exact
// transitive test path. TestResolution is "possible" when one or more static
// test paths contain conservative parser or CHA edges; those remain visible
// rather than silently satisfying an exact coverage claim.
type UntestedResult struct {
	StableID          string `json:"stable_id"`
	Name              string `json:"name"`
	Kind              string `json:"kind"`
	File              string `json:"file"`
	Line              int    `json:"line"`
	CallerCount       int    `json:"caller_count"`
	PackageName       string `json:"package"`
	TestResolution    string `json:"test_resolution"`
	PossibleTestCount int    `json:"possible_test_count,omitempty"`
	// Statements and ExecutedStatements are set with a coverage profile.
	Statements         int  `json:"statements,omitempty"`
	ExecutedStatements *int `json:"executed_statements,omitempty"`
}

// Untested returns functions and methods that have at least one non-test caller
// but no exact transitive path from a test. This is distinct from Orphans (zero
// callers): untested symbols ARE used in production code but have no exact
// static test attribution.
//
// One full graph sweep — replaces N sequential 'gograph tests <sym>' calls.
func Untested(g *graph.Graph) []UntestedResult {
	return NewSnapshot(g).Untested()
}

func (snapshot *Snapshot) Untested() []UntestedResult {
	results, _ := snapshot.UntestedWith(UntestedOptions{})
	return results
}

// UntestedOptions refines Untested.
type UntestedOptions struct {
	// ExcludeInterfaceMethods skips methods that implement an interface
	// method (Error, String, MarshalJSON, ... or a repository interface the
	// receiver implements); such methods are usually reached only through
	// dynamic dispatch, which static attribution reports as possible.
	ExcludeInterfaceMethods bool
	// Coverage switches to runtime evidence: every production function with
	// statements, none of them executed, is reported, whether or not it has
	// static callers; functions executed at runtime are never reported.
	Coverage *CoverageProfile
}

// UntestedSummary counts what UntestedWith left out.
type UntestedSummary struct {
	SkippedInterfaceMethods int `json:"skipped_interface_methods"`
	ExecutedFunctions       int `json:"executed_functions,omitempty"`
	FilesWithoutProfileData int `json:"files_without_profile_data,omitempty"`
	UnmappedProfileFiles    int `json:"unmapped_profile_files,omitempty"`
}

// commonInterfaceMethods are standard-library interface methods that are
// mostly called through the interface (error, fmt.Stringer, json.Marshaler,
// sort.Interface, io.*, http.Handler, ...).
var commonInterfaceMethods = map[string]bool{
	"Error": true, "Unwrap": true, "Is": true, "As": true, "String": true, "GoString": true, "Format": true,
	"MarshalJSON": true, "UnmarshalJSON": true, "MarshalText": true, "UnmarshalText": true,
	"MarshalBinary": true, "UnmarshalBinary": true, "MarshalYAML": true, "UnmarshalYAML": true,
	"Len": true, "Less": true, "Swap": true, "Read": true, "Write": true, "Close": true,
	"ServeHTTP": true, "Scan": true, "Value": true, "LogValue": true,
}

// interfaceMethodIDs returns method symbols that implement a method of an
// interface their receiver implements, plus methods with a common
// standard-library interface method name.
func interfaceMethodIDs(g *graph.Graph) map[string]bool {
	interfaceMethods := make(map[string]map[string]bool)
	for _, symbol := range g.Symbols {
		if symbol.Kind == graph.KindInterface {
			names := make(map[string]bool, len(symbol.InterfaceMethods))
			for name := range symbol.InterfaceMethods {
				names[name] = true
			}
			interfaceMethods[symbol.ID] = names
		}
	}
	implemented := make(map[string]map[string]bool) // concrete type ID -> method names
	for _, edge := range g.Implements {
		for name := range interfaceMethods[edge.InterfaceID] {
			if implemented[edge.ConcreteID] == nil {
				implemented[edge.ConcreteID] = make(map[string]bool)
			}
			implemented[edge.ConcreteID][name] = true
		}
	}
	ids := make(map[string]bool)
	for _, symbol := range g.Symbols {
		if symbol.Kind != graph.KindMethod || symbol.Receiver == "" {
			continue
		}
		pkg, _, _ := strings.Cut(symbol.ID, "::")
		receiver := strings.Trim(symbol.Receiver, "(*)")
		if index := strings.Index(receiver, "["); index >= 0 {
			receiver = receiver[:index]
		}
		if commonInterfaceMethods[symbol.Name] || implemented[pkg+"::"+receiver][symbol.Name] {
			ids[symbol.ID] = true
		}
	}
	return ids
}

// UntestedWith returns untested functions ranked by evidence strength: no
// static test path at all before possible-only paths, then by caller count.
func (snapshot *Snapshot) UntestedWith(options UntestedOptions) ([]UntestedResult, UntestedSummary) {
	summary := UntestedSummary{}
	g := snapshot.g
	if g == nil {
		return []UntestedResult{}, summary
	}
	if options.Coverage != nil {
		summary.UnmappedProfileFiles = options.Coverage.UnmappedFiles
	}
	var skipInterface map[string]bool
	if options.ExcludeInterfaceMethods {
		skipInterface = interfaceMethodIDs(g)
	}
	filesWithoutData := make(map[string]bool)
	// Build exact and bounded-possible typed target sets. Parser-only edges
	// retain the historical name attribution fallback only when the name has one
	// production owner. Once a typed ID exists, never also apply its raw selector
	// globally: doing so would let a test of one receiver hide every same-named
	// method in the repository.
	testedIDs := make(map[string]bool)
	testedNames := make(map[string]bool)
	possibleTests := make(map[string]map[string]struct{})
	productNameCounts := make(map[string]int)
	for _, symbol := range g.Symbols {
		if (symbol.Kind == graph.KindFunction || symbol.Kind == graph.KindMethod) && !isTestFile(symbol.File) {
			productNameCounts[symbol.Name]++
		}
	}
	for _, te := range g.TestEdges {
		if te.TargetSymbolID != "" {
			if te.Resolution == graph.CallResolutionStatic || te.Resolution == graph.CallResolutionSynthetic {
				testedIDs[te.TargetSymbolID] = true
			} else {
				if possibleTests[te.TargetSymbolID] == nil {
					possibleTests[te.TargetSymbolID] = make(map[string]struct{})
				}
				possibleTests[te.TargetSymbolID][te.TestFunc] = struct{}{}
			}
			continue
		}
		testedIDs[te.Target] = true
		// Target may be a fully-qualified ID or a short name — track both.
		if idx := strings.LastIndex(te.Target, "::"); idx >= 0 {
			testedNames[te.Target[idx+2:]] = true
		} else if productNameCounts[te.Target] == 1 {
			testedNames[te.Target] = true
		}
	}
	transitiveTests := snapshot.testReachability()

	// Count distinct production source-target pairs. Synthetic promoted-method
	// wrappers forward the real source call to the declared method body.
	callerCountByID, callerCountByRaw := sourceTargetCallCounts(g.Calls, nil, func(call *graph.CallEdge) bool {
		return !isTestFile(call.File)
	})

	// Build a name→packageName lookup for display.
	pkgByID := make(map[string]string)
	for _, s := range g.Symbols {
		pkgByID[s.ID] = s.PackageName
	}

	var results []UntestedResult
	for _, s := range g.Symbols {
		if s.Kind != graph.KindFunction && s.Kind != graph.KindMethod {
			continue
		}
		// Skip test files — we only care about production symbols.
		if isTestFile(s.File) {
			continue
		}
		// Skip init/main — convention; always entry points.
		if s.Name == "main" || s.Name == "init" {
			continue
		}

		count := callerCountByID[s.ID]
		if count == 0 {
			count = bareNameCallCount(callerCountByRaw, s)
		}
		staticallyTested := testedIDs[s.ID] || testedNames[s.Name] || transitiveTests[s.ID].exactCount > 0
		var statements, executed int
		if options.Coverage != nil {
			// Runtime evidence decides; static data is supporting evidence.
			endLine := s.EndLine
			if endLine < s.Line {
				endLine = s.Line
			}
			var known bool
			statements, executed, known = options.Coverage.statementsIn(s.File, s.Line, endLine)
			if !known {
				filesWithoutData[s.File] = true
				continue
			}
			if statements == 0 {
				continue
			}
			if executed > 0 {
				summary.ExecutedFunctions++
				continue
			}
		} else if count == 0 || staticallyTested {
			// Static mode: called production code without an exact test path.
			continue
		}
		if skipInterface[s.ID] {
			summary.SkippedInterfaceMethods++
			continue
		}

		resolution := "none"
		possibleCount := 0
		if tests := possibleTests[s.ID]; len(tests) > 0 {
			resolution = "possible"
			possibleCount = len(tests)
		}
		if tests := transitiveTests[s.ID].possibleCount; tests > possibleCount {
			resolution = "possible"
			possibleCount = tests
		}
		if staticallyTested {
			resolution = "exact"
		}

		result := UntestedResult{
			StableID:          s.ID,
			Name:              s.Name,
			Kind:              string(s.Kind),
			File:              s.File,
			Line:              s.Line,
			CallerCount:       count,
			PackageName:       s.PackageName,
			TestResolution:    resolution,
			PossibleTestCount: possibleCount,
		}
		if options.Coverage != nil {
			result.Statements = statements
			result.ExecutedStatements = &executed
		}
		results = append(results, result)
	}
	summary.FilesWithoutProfileData = len(filesWithoutData)

	// Strongest evidence first: no static test path, then possible-only
	// paths (often dynamic dispatch), then exact; within each, the most
	// called functions first, then by name.
	rank := map[string]int{"none": 0, "possible": 1, "exact": 2}
	sort.SliceStable(results, func(i, j int) bool {
		a, b := results[i], results[j]
		if rank[a.TestResolution] != rank[b.TestResolution] {
			return rank[a.TestResolution] < rank[b.TestResolution]
		}
		if a.CallerCount != b.CallerCount {
			return a.CallerCount > b.CallerCount
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.StableID < b.StableID
	})
	if results == nil {
		results = []UntestedResult{}
	}
	return results, summary
}

// indexedFileDigest returns the content digest recorded for an indexed file,
// or "" when the graph predates content digests.
func indexedFileDigest(g *graph.Graph, path string) string {
	for _, file := range g.Files {
		if file.Path == path {
			return file.ContentDigest
		}
	}
	return ""
}

// dottedSymbolMatch reports whether a Receiver.Method or package.Name query
// names s, ignoring case like the rest of query: Config.Validate matches the
// Validate methods of every Config type and main.main matches package main's
// main function.
func dottedSymbolMatch(s graph.SymbolNode, term string) bool {
	if strings.ContainsAny(term, "/:") {
		return false
	}
	qualifier, name, ok := strings.Cut(term, ".")
	qualifier = strings.Trim(qualifier, "(*)")
	if !ok || qualifier == "" || name == "" || strings.Contains(name, ".") {
		return false
	}
	if !strings.EqualFold(s.Name, name) {
		return false
	}
	if s.Receiver != "" {
		return strings.EqualFold(receiverBaseName(s.Receiver), qualifier)
	}
	return strings.EqualFold(s.PackageName, qualifier)
}
