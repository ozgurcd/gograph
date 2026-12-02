package search

import (
	"fmt"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

type PlanResult struct {
	Title      string   `json:"title"`
	ReadFirst  []Result `json:"read_first"`
	Tests      []string `json:"tests"`
	PublicAPI  string   `json:"public_api"` // "yes", "no"
	Routes     []string `json:"routes"`
	Envs       []string `json:"envs"`
	TouchesSQL string   `json:"touches_sql"` // "yes", "no"
	// NextCommands are the exact commands to run next: tests to execute and
	// the full blast radius.
	NextCommands []string `json:"next_commands,omitempty"`
	// Hint explains an empty plan for a file-qualified selector that matched
	// nothing (a method without its receiver, a wrong file, an unknown path).
	Hint string `json:"hint,omitempty"`
}

// PlanNextCommands returns the follow-up commands for a plan of one symbol,
// or of the uncommitted change when symbol is empty.
func PlanNextCommands(symbol string) []string {
	if symbol == "" {
		return []string{
			"gograph tests --uncommitted --format go-test --max-depth 3",
			"gograph impact --uncommitted",
		}
	}
	quoted := symbol
	if strings.ContainsAny(quoted, " '\"$*()|&;<>") {
		quoted = "'" + strings.ReplaceAll(quoted, "'", `'"'"'`) + "'"
	}
	return []string{
		"gograph tests " + quoted + " --format go-test --max-depth 3",
		"gograph tests " + quoted + " --transitive",
		"gograph impact " + quoted,
	}
}

// ContextForPlanResult resolves a location-bearing ReadFirst row back to its
// canonical symbol before building context. Plan rows intentionally use the
// compact Result shape, so re-querying row.Name alone can conflate unrelated
// same-named symbols from different packages. The file and declaration line
// retain enough identity to recover the stable SymbolNode ID.
//
// The returned string is the canonical ID when resolution succeeds, or the
// original display name when a legacy/incomplete graph has no matching symbol.
func ContextForPlanResult(g *graph.Graph, rootDir string, row Result) (string, *ContextResult) {
	if symbol := symbolForPlanResult(g, row); symbol != nil && symbol.ID != "" {
		if result := Context(g, rootDir, symbol.ID, true); result != nil {
			return symbol.ID, result
		}
	}
	return row.Name, Context(g, rootDir, row.Name, false)
}

func symbolForPlanResult(g *graph.Graph, row Result) *graph.SymbolNode {
	var locationMatches []*graph.SymbolNode
	for i := range g.Symbols {
		symbol := &g.Symbols[i]
		if symbol.File != row.File || (row.Line > 0 && symbol.Line != row.Line) {
			continue
		}
		locationMatches = append(locationMatches, symbol)
	}
	for _, symbol := range locationMatches {
		if matchSymbolExact(*symbol, row.Name) {
			return symbol
		}
	}

	// Older call edges can retain the caller's file but only the call-site
	// line. Fall back to exact display-name matching within that file.
	var fileMatch *graph.SymbolNode
	for i := range g.Symbols {
		symbol := &g.Symbols[i]
		if symbol.File != row.File || !matchSymbolExact(*symbol, row.Name) {
			continue
		}
		if fileMatch != nil {
			return nil
		}
		fileMatch = symbol
	}
	return fileMatch
}

func (r *PlanResult) String() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Change plan for %s\n\n", r.Title)

	// 1. Read first
	sb.WriteString("1. Read first:\n")
	if len(r.ReadFirst) > 0 {
		limit := len(r.ReadFirst)
		if limit > 15 {
			limit = 15
		}
		for i := 0; i < limit; i++ {
			c := r.ReadFirst[i]
			fmt.Fprintf(&sb, "   - %s:%d %s\n", c.File, c.Line, c.Name)
		}
		if len(r.ReadFirst) > 15 {
			fmt.Fprintf(&sb, "   ... and %d more\n", len(r.ReadFirst)-15)
		}
	} else {
		sb.WriteString("   - (No source or callers found)\n")
		if r.Hint != "" {
			fmt.Fprintf(&sb, "   - hint: %s\n", r.Hint)
		}
	}
	sb.WriteString("\n")

	// 2. Update likely affected tests
	sb.WriteString("2. Update likely affected tests:\n")
	if len(r.Tests) > 0 {
		for _, tf := range r.Tests {
			fmt.Fprintf(&sb, "   - %s\n", tf)
		}
	} else {
		sb.WriteString("   - (No direct tests found)\n")
	}
	sb.WriteString("\n")

	// 3. Risk Profile
	sb.WriteString("3. Risk:\n")
	fmt.Fprintf(&sb, "   - Public API: %s\n", r.PublicAPI)

	// Check Routes
	if len(r.Routes) > 0 {
		if len(r.Routes) > 3 {
			fmt.Fprintf(&sb, "   - Called by HTTP route: %s, and %d more\n", strings.Join(r.Routes[:3], ", "), len(r.Routes)-3)
		} else {
			fmt.Fprintf(&sb, "   - Called by HTTP route: %s\n", strings.Join(r.Routes, ", "))
		}
	} else {
		sb.WriteString("   - Called by HTTP route: no\n")
	}

	// Check Envs
	if len(r.Envs) > 0 {
		if len(r.Envs) > 3 {
			fmt.Fprintf(&sb, "   - Reads env: %s, and %d more\n", strings.Join(r.Envs[:3], ", "), len(r.Envs)-3)
		} else {
			fmt.Fprintf(&sb, "   - Reads env: %s\n", strings.Join(r.Envs, ", "))
		}
	} else {
		sb.WriteString("   - Reads env: no\n")
	}

	fmt.Fprintf(&sb, "   - Touches SQL: %s\n", r.TouchesSQL)

	for _, command := range r.NextCommands {
		fmt.Fprintf(&sb, "\nnext: %s", command)
	}
	if len(r.NextCommands) > 0 {
		sb.WriteString("\n")
	}
	return sb.String()
}

// Plan generates an operational change plan for one or more symbols.
func Plan(g *graph.Graph, symbolNames []string, title string) *PlanResult {
	return NewSnapshot(g).Plan(symbolNames, title)
}

// Plan composes a change plan using this immutable snapshot's derived indexes.
func (snapshot *Snapshot) Plan(symbolNames []string, title string) *PlanResult {
	g := snapshot.g
	res := &PlanResult{
		Title:      title,
		PublicAPI:  "no",
		TouchesSQL: "no",
	}

	readSet := make(map[string]bool)
	// testTerms holds the stable IDs of the declarations each selector
	// resolved to, so tests are attributed to those declarations and not to
	// every test whose name or target merely contains the selector text.
	var testTerms []string

	// A file selector plans every declaration in that file.
	var expanded []string
	for _, symName := range symbolNames {
		if len(FindSymbols(g, symName)) == 0 {
			if declarations := fileSelectorSymbols(g, symName); len(declarations) > 0 {
				for _, declaration := range declarations {
					expanded = append(expanded, declaration.ID)
				}
				continue
			}
		}
		expanded = append(expanded, symName)
	}
	symbolNames = expanded

	for _, symName := range symbolNames {
		// Find symbol
		matches := FindSymbols(g, symName)
		for _, s := range matches {
			if s.ID != "" {
				testTerms = append(testTerms, s.ID)
			}
		}
		for _, s := range matches {
			line := fmt.Sprintf("%s:%d %s", s.File, s.Line, s.Name)
			if !readSet[line] {
				readSet[line] = true
				res.ReadFirst = append(res.ReadFirst, Result{File: s.File, Line: s.Line, Name: s.Name})
			}
		}
		// Find immediate callers
		for _, s := range matches {
			callers := Callers(g, s.ID, true, false)
			for _, c := range callers {
				line := fmt.Sprintf("%s:%d %s", c.File, c.Line, c.Name)
				if !readSet[line] {
					readSet[line] = true
					res.ReadFirst = append(res.ReadFirst, c)
				}
			}
		}
	}
	if len(res.ReadFirst) == 0 && len(symbolNames) == 1 {
		res.Hint = FileSelectorHint(g, symbolNames[0])
	}

	testFiles := make(map[string]bool)
	for _, term := range testTerms {
		ts := Tests(g, term)
		for _, t := range ts {
			testFiles[t.File] = true
		}
	}
	for tf := range testFiles {
		res.Tests = append(res.Tests, tf)
	}
	sort.Strings(res.Tests)

	// Check Public API
	for _, symName := range symbolNames {
		if len(symName) > 0 {
			parts := strings.Split(symName, "::")
			short := parts[len(parts)-1]
			parts2 := strings.Split(short, ".")
			name := parts2[len(parts2)-1]
			if len(name) > 0 && name[0] >= 'A' && name[0] <= 'Z' {
				res.PublicAPI = "yes"
				break
			}
		}
	}

	// Check Routes
	routeSet := make(map[string]bool)
	blastRadius := snapshot.Impact(symbolNames, "plan", ImpactOptions{IncludeTests: true})
	blastMap := make(map[string]bool)
	for _, b := range blastRadius {
		blastMap[b.Name] = true
	}
	for _, s := range symbolNames {
		blastMap[s] = true
	}

	for _, route := range g.Routes {
		if blastMap[route.Handler] {
			rt := fmt.Sprintf("%s %s", route.Method, route.Path)
			if !routeSet[rt] {
				routeSet[rt] = true
				res.Routes = append(res.Routes, rt)
			}
		}
	}

	// Check Envs and SQL via downstream BFS
	downstream := snapshot.downstream(symbolNames)

	envSet := make(map[string]bool)
	for _, env := range g.EnvReads {
		if downstream[env.Function] {
			if !envSet[env.Key] {
				envSet[env.Key] = true
				res.Envs = append(res.Envs, env.Key)
			}
		}
	}

	for _, key := range bodyEnvironment(g, symbolNames) {
		if !envSet[key] {
			envSet[key] = true
			res.Envs = append(res.Envs, key)
		}
	}

	for _, sql := range g.SQLs {
		if downstream[sql.Function] {
			res.TouchesSQL = "yes"
			break
		}
	}

	return res
}

// fileSelectorSymbols returns the declarations of an indexed Go file named by
// a repository-relative path or a unique base name, so plan accepts a file
// selector and plans every declaration in it.
func fileSelectorSymbols(g *graph.Graph, term string) []graph.SymbolNode {
	resolved, err := ResolveFileBasename(g, term)
	if err != nil {
		return nil
	}
	file, ok := indexedGoFile(g, resolved)
	if !ok {
		return nil
	}
	var symbols []graph.SymbolNode
	for _, symbol := range g.Symbols {
		if symbol.File == file {
			symbols = append(symbols, symbol)
		}
	}
	return symbols
}
