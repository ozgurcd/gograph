package search

import (
	"context"
	"fmt"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

type ReviewResult struct {
	DeclarationEvidence *ChangesResult `json:"declaration_evidence,omitempty"`
	Limitations         []string       `json:"limitations,omitempty"`
	Title               string         `json:"title"`
	Changes             []Result       `json:"changes"`
	Tests               []string       `json:"tests"`
	PublicAPI           string         `json:"public_api"` // "yes", "no"
	Routes              []string       `json:"routes"`
	Envs                []string       `json:"envs"`
	TouchesSQL          string         `json:"touches_sql"` // "yes", "no"
	Errors              []string       `json:"errors"`
	Message             string         `json:"message,omitempty"` // For "No modified symbols found"
	// Deleted holds each deleted declaration's former callers and tests, read
	// from the compared revision's graph when it is available.
	Deleted []DeletedDeclaration `json:"deleted,omitempty"`
}

// DeletedDeclaration is a declaration removed since the compared revision,
// with what used it there.
type DeletedDeclaration struct {
	StableID      string         `json:"stable_id"`
	File          string         `json:"file"`
	Line          int            `json:"line,omitempty"`
	FormerCallers []FormerCaller `json:"former_callers"`
	// FormerTests are the tests that reached the declaration in the compared
	// revision and still exist.
	FormerTests []string `json:"former_tests"`
	// Note explains a list that may be incomplete, for example references
	// to a constant on a graph without precise analysis.
	Note string `json:"note,omitempty"`
}

// FormerCaller is a caller (or, for a constant or variable, a referencing
// function) of a deleted declaration in the compared revision; Now is
// "changed", "deleted" or "unchanged" in the working tree.
type FormerCaller struct {
	Name     string `json:"name"`
	StableID string `json:"stable_id,omitempty"`
	File     string `json:"file"`
	Line     int    `json:"line,omitempty"`
	Now      string `json:"now"`
}

func (r *ReviewResult) String() string {
	if r.Message != "" {
		return r.Message
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Code Review for %s\n\n", r.Title)
	for _, note := range r.Limitations {
		fmt.Fprintln(&sb, note)
	}
	if len(r.Deleted) > 0 {
		for _, deleted := range r.Deleted {
			fmt.Fprintf(&sb, "   - deleted %s %s:%d\n", deleted.StableID, deleted.File, deleted.Line)
			if len(deleted.FormerCallers) == 0 {
				sb.WriteString("       former callers or users: none recorded\n")
			}
			for _, caller := range deleted.FormerCallers {
				fmt.Fprintf(&sb, "       former user %s (%s:%d): %s now\n", caller.Name, caller.File, caller.Line, caller.Now)
			}
			if len(deleted.FormerTests) > 0 {
				fmt.Fprintf(&sb, "       former tests: %s\n", strings.Join(deleted.FormerTests, ", "))
			}
			if deleted.Note != "" {
				fmt.Fprintf(&sb, "       note: %s\n", deleted.Note)
			}
		}
	} else if r.DeclarationEvidence != nil {
		for _, change := range r.DeclarationEvidence.Symbols {
			if change.Status == ChangeDeleted {
				fmt.Fprintf(&sb, "   - deleted %s %s:%d\n", change.StableID, change.File, change.Line)
			}
		}
	}
	if r.DeclarationEvidence != nil {
		for _, change := range r.DeclarationEvidence.Symbols {
			if change.Status == ChangeMoved {
				fmt.Fprintf(&sb, "   - moved %s from %s:%d to %s:%d\n", change.StableID, change.FromFile, change.FromLine, change.File, change.Line)
			}
		}
	}

	sb.WriteString("1. What changed?\n")
	for _, c := range r.Changes {
		fmt.Fprintf(&sb, "   - %s:%d %s (%s)\n", c.File, c.Line, c.Name, string(c.Kind))
	}
	sb.WriteString("\n")

	sb.WriteString("2. Tests likely needing review:\n")
	if len(r.Tests) > 0 {
		for _, tf := range r.Tests {
			fmt.Fprintf(&sb, "   - %s\n", tf)
		}
	} else {
		sb.WriteString("   - (No direct tests found)\n")
	}
	sb.WriteString("\n")

	sb.WriteString("3. Surface Area:\n")
	fmt.Fprintf(&sb, "   - Public API: %s\n", r.PublicAPI)

	if len(r.Routes) > 0 {
		if len(r.Routes) > 3 {
			fmt.Fprintf(&sb, "   - HTTP routes: %s, and %d more\n", strings.Join(r.Routes[:3], ", "), len(r.Routes)-3)
		} else {
			fmt.Fprintf(&sb, "   - HTTP routes: %s\n", strings.Join(r.Routes, ", "))
		}
	} else {
		sb.WriteString("   - HTTP routes: no\n")
	}

	if len(r.Envs) > 0 {
		if len(r.Envs) > 3 {
			fmt.Fprintf(&sb, "   - Env reads: %s, and %d more\n", strings.Join(r.Envs[:3], ", "), len(r.Envs)-3)
		} else {
			fmt.Fprintf(&sb, "   - Env reads: %s\n", strings.Join(r.Envs, ", "))
		}
	} else {
		sb.WriteString("   - Env reads: no\n")
	}

	fmt.Fprintf(&sb, "   - SQL touches: %s\n", r.TouchesSQL)

	if len(r.Errors) > 0 {
		if len(r.Errors) > 3 {
			fmt.Fprintf(&sb, "   - Error returns: %s, and %d more\n", strings.Join(r.Errors[:3], ", "), len(r.Errors)-3)
		} else {
			fmt.Fprintf(&sb, "   - Error returns: %s\n", strings.Join(r.Errors, ", "))
		}
	} else {
		sb.WriteString("   - Error returns: none detected\n")
	}

	return sb.String()
}

// ReviewUncommittedContext retains deletion evidence without pretending the
// current graph has historical call edges. Other traversal tools remain strict.
func ReviewUncommittedContext(ctx context.Context, g *graph.Graph) (*ReviewResult, error) {
	return ReviewSinceContext(ctx, g, "HEAD", "Uncommitted Changes")
}

// ReviewSinceContext reviews every declaration changed between ref and the
// working tree (committed and uncommitted), as changes --git ref reports them.
func ReviewSinceContext(ctx context.Context, g *graph.Graph, ref, title string) (*ReviewResult, error) {
	return ReviewSinceWithBaseContext(ctx, g, ref, title, nil)
}

// BaseGraphLoader returns the graph of a Git ref (the compared revision).
type BaseGraphLoader func(ctx context.Context, ref string) (*graph.Graph, error)

// ReviewSinceWithBaseContext is ReviewSinceContext that, when declarations
// were deleted and loadBase is set, reads their former callers and tests
// from the compared revision's graph.
func ReviewSinceWithBaseContext(ctx context.Context, g *graph.Graph, ref, title string, loadBase BaseGraphLoader) (*ReviewResult, error) {
	if g == nil {
		return nil, fmt.Errorf("graph is unavailable")
	}
	changes, err := ChangesByGitRefContext(ctx, g, g.Root, ref)
	if err != nil {
		return nil, err
	}
	present := *changes
	present.Symbols = nil
	deleted := false
	blank := false
	for _, change := range changes.Symbols {
		if change.Name == "_" {
			blank = true
			continue
		}
		if change.Status == ChangeDeleted {
			deleted = true
		} else {
			present.Symbols = append(present.Symbols, change)
		}
	}
	ids, err := CurrentChangedSymbolIDs(g, &present)
	if err != nil {
		return nil, err
	}
	report := Review(g, ids, title)
	for _, id := range SharedTestHelperIDs(g, ids) {
		report.Limitations = append(report.Limitations, fmt.Sprintf("%s names a helper in both the package's tests and its external test package (one stable ID); this review covers both.", id))
	}
	if deleted || blank {
		report.Title, report.Message = title, ""
		report.DeclarationEvidence = changes
		if deleted {
			var base *graph.Graph
			var baseErr error
			if loadBase != nil {
				base, baseErr = loadBase(ctx, ref)
			}
			switch {
			case base != nil:
				report.Deleted = deletedDeclarations(g, base, changes)
				report.Limitations = append(report.Limitations, "Deleted declarations (changes --git "+ref+" evidence): former callers and tests are read from the graph of "+ref+". Surface-area results describe surviving declarations only.")
			case baseErr != nil:
				report.Limitations = append(report.Limitations, fmt.Sprintf("Deleted declarations (changes --git %s evidence): the graph of %s is unavailable (%v); historical callers, tests and risk are not evaluated. Surface-area results describe surviving declarations only.", ref, ref, baseErr))
			default:
				report.Limitations = append(report.Limitations, "Deleted declarations: fallback to changes --git "+ref+" evidence; historical callers, tests and risk are not evaluated. Surface-area results describe surviving declarations only.")
			}
		}
		if blank {
			report.Limitations = append(report.Limitations, "Blank-identifier declarations: retained in changes --git "+ref+" evidence; omitted from plan/review symbol traversal because they do not bind an addressable identifier.")
		}
	}
	return report, nil
}

// Review generates a post-edit review report for modified symbols.
func Review(g *graph.Graph, symbolNames []string, title string) *ReviewResult {
	return NewSnapshot(g).Review(symbolNames, title)
}

// Review composes a change review using this immutable snapshot's derived indexes.
func (snapshot *Snapshot) Review(symbolNames []string, title string) *ReviewResult {
	g := snapshot.g
	if len(symbolNames) == 0 {
		return &ReviewResult{Message: "No modified symbols found to review."}
	}

	res := &ReviewResult{
		Title:      title,
		PublicAPI:  "no",
		TouchesSQL: "no",
	}

	var validSymbols []string
	seenIDs := map[string]bool{}
	seenDeclarations := map[string]bool{}
	symbolMap := make(map[string]*graph.SymbolNode)
	for i := range g.Symbols {
		s := &g.Symbols[i]
		symbolMap[s.ID] = s
		if _, exists := symbolMap[s.Name]; !exists {
			symbolMap[s.Name] = s
		}
	}

	for _, name := range symbolNames {
		matches := FindSymbols(g, name)
		if len(matches) == 0 {
			note := fmt.Sprintf("No indexed declaration matches %q; the review below is empty for it.", name)
			if hint := FileSelectorHint(g, name); hint != "" {
				note += " Hint: " + hint
			}
			res.Limitations = append(res.Limitations, note)
		}
		for _, sym := range matches {
			if _, exists := symbolMap[sym.ID]; !exists {
				continue
			}
			// One stable ID can name two declarations (a helper in a package's
			// tests and in its external test package): list each declaration,
			// but traverse the ID once.
			declaration := fmt.Sprintf("%s\x00%s:%d", sym.ID, sym.File, sym.Line)
			if !seenDeclarations[declaration] {
				seenDeclarations[declaration] = true
				res.Changes = append(res.Changes, Result{File: sym.File, Line: sym.Line, Name: sym.Name, Kind: string(sym.Kind)})
			}
			if !seenIDs[sym.ID] {
				seenIDs[sym.ID] = true
				validSymbols = append(validSymbols, sym.ID)
			}
		}
	}

	testFiles := make(map[string]bool)
	for _, symName := range validSymbols {
		ts := Tests(g, symName)
		for _, t := range ts {
			testFiles[t.File] = true
		}
	}
	for tf := range testFiles {
		res.Tests = append(res.Tests, tf)
	}

	for _, symName := range validSymbols {
		sym := symbolMap[symName]
		if sym.Kind == graph.KindFunction || sym.Kind == graph.KindMethod || sym.Kind == graph.KindStruct || sym.Kind == graph.KindInterface {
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
	}

	routeSet := make(map[string]bool)
	blastRadius := snapshot.Impact(validSymbols, "review", ImpactOptions{IncludeTests: true})
	blastMap := make(map[string]bool)
	for _, b := range blastRadius {
		blastMap[b.Name] = true
	}
	for _, s := range validSymbols {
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

	downstream := snapshot.downstream(validSymbols)

	envSet := make(map[string]bool)
	for _, env := range g.EnvReads {
		if downstream[env.Function] {
			if !envSet[env.Key] {
				envSet[env.Key] = true
				res.Envs = append(res.Envs, env.Key)
			}
		}
	}

	for _, key := range bodyEnvironment(g, validSymbols) {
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

	errSet := make(map[string]bool)
	for _, errEdge := range g.Errors {
		if downstream[errEdge.Function] {
			eStr := errEdge.Message
			if !errSet[eStr] {
				errSet[eStr] = true
				res.Errors = append(res.Errors, eStr)
			}
		}
	}

	return res
}
