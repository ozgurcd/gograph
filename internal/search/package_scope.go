package search

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

// PackageScope is the set of indexed files that belong to the packages a
// --package value names. The value may be a package name ("cli"), a
// repository-relative directory ("internal/cli", "./internal/cli") or an
// import path ("example.com/m/internal/cli"). A name can match several
// directories; every match is kept and listed by Dirs so callers can say so.
type PackageScope struct {
	Query string
	Dirs  []string
	files map[string]bool
}

// ResolvePackageScope matches query against the graph's packages. It fails
// when no indexed package matches, so a filter never silently empties a
// result list.
func ResolvePackageScope(g *graph.Graph, query string) (PackageScope, error) {
	q := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(query), "./"), "/")
	if q == "" {
		return PackageScope{}, fmt.Errorf("--package requires a package name, directory or import path")
	}
	// A directory's package nodes can carry an external test package name
	// (x_test), so declared package names are collected from its symbols too.
	names := map[string]map[string]bool{}
	for _, s := range g.Symbols {
		dir := path.Dir(strings.ReplaceAll(s.File, "\\", "/"))
		if names[dir] == nil {
			names[dir] = map[string]bool{}
		}
		names[dir][strings.TrimSuffix(s.PackageName, "_test")] = true
	}
	scope := PackageScope{Query: query, files: map[string]bool{}}
	seen := map[string]bool{}
	for _, pkg := range g.Packages {
		dir := strings.ReplaceAll(pkg.Dir, "\\", "/")
		matched := dir == q || pkg.ImportPathBestEffort == q ||
			strings.HasSuffix(q, "/"+dir) || strings.TrimSuffix(pkg.Name, "_test") == q || names[dir][q]
		if !matched {
			continue
		}
		for _, file := range pkg.Files {
			scope.files[strings.ReplaceAll(file, "\\", "/")] = true
		}
		if !seen[dir] {
			seen[dir] = true
			scope.Dirs = append(scope.Dirs, dir)
		}
	}
	if len(scope.Dirs) == 0 {
		return PackageScope{}, fmt.Errorf("no indexed package matches --package %q; give a package name, a directory such as internal/x, or an import path", query)
	}
	sort.Strings(scope.Dirs)
	return scope, nil
}

// Contains reports whether file belongs to the scope.
func (s PackageScope) Contains(file string) bool {
	return s.files[strings.ReplaceAll(file, "\\", "/")]
}

// Note says which directories a package name matched when it matched more
// than one, and is empty otherwise.
func (s PackageScope) Note() string {
	if len(s.Dirs) < 2 {
		return ""
	}
	return fmt.Sprintf("--package %q matched %d packages: %s", s.Query, len(s.Dirs), strings.Join(s.Dirs, ", "))
}

// Filter keeps the results whose file belongs to the scope.
func (s PackageScope) Filter(results []Result) []Result {
	kept := results[:0:0]
	for _, result := range results {
		if s.Contains(result.File) {
			kept = append(kept, result)
		}
	}
	return kept
}

// FilterWithNote filters results and returns the notes a caller must show:
// a package name that matched several directories, and a filter that
// removed every row (so "no results" is not mistaken for no matches at all).
func (s PackageScope) FilterWithNote(results []Result) ([]Result, string) {
	kept := s.Filter(results)
	var notes []string
	if note := s.Note(); note != "" {
		notes = append(notes, note)
	}
	if len(kept) == 0 && len(results) > 0 {
		notes = append(notes, fmt.Sprintf("%d matching row(s) lie outside --package %q", len(results), s.Query))
	}
	return kept, strings.Join(notes, "; ")
}

// Declarations lists every declared symbol, in the same form query prints,
// whose file keep accepts. It backs query with a --path or --package scope
// and no search term.
func Declarations(g *graph.Graph, keep func(file string) bool) []Result {
	var results []Result
	for _, s := range g.Symbols {
		if !keep(s.File) {
			continue
		}
		name := s.Name
		if s.Receiver != "" {
			name = fmt.Sprintf("(%s).%s", s.Receiver, s.Name)
		}
		results = append(results, Result{Kind: string(s.Kind), StableID: s.ID, Name: name, File: s.File, Line: s.Line, Detail: string(s.Kind), Score: 1})
	}
	for _, file := range g.InactiveFiles {
		if !keep(file.Path) {
			continue
		}
		for _, s := range file.Symbols {
			results = append(results, inactiveResult(s, file))
		}
	}
	for _, subtest := range g.Subtests {
		if !subtest.Dynamic && keep(subtest.File) {
			results = append(results, subtestResult(subtest))
		}
	}
	sortResults(results)
	return results
}

// InactiveResolution marks results from files the build context leaves out.
const InactiveResolution = "inactive"

// inactiveResult renders a declaration of an inactive file the way query
// prints declarations, labelled with the constraint that selects it.
func inactiveResult(s graph.SymbolNode, file graph.InactiveFile) Result {
	name := s.Name
	if s.Receiver != "" {
		name = fmt.Sprintf("(%s).%s", s.Receiver, s.Name)
	}
	return Result{
		ResolutionStatus: InactiveResolution,
		Kind:             string(s.Kind),
		StableID:         s.ID,
		Name:             name,
		File:             file.Path,
		Line:             s.Line,
		Detail:           fmt.Sprintf("%s, inactive: %s (not in this graph's call graph)", s.Kind, file.Constraint),
		Score:            1,
	}
}

// InactiveSymbols returns the inactive declarations named symbolName (Name,
// Receiver.Name or stable ID) with their files.
func InactiveSymbols(g *graph.Graph, symbolName string) ([]graph.SymbolNode, []graph.InactiveFile) {
	trimmed := strings.TrimSpace(symbolName)
	var symbols []graph.SymbolNode
	var files []graph.InactiveFile
	for _, file := range g.InactiveFiles {
		for _, s := range file.Symbols {
			if s.Name == trimmed || s.ID == trimmed || (s.Receiver != "" && strings.TrimPrefix(s.Receiver, "*")+"."+s.Name == strings.TrimPrefix(trimmed, "*")) {
				symbols = append(symbols, s)
				files = append(files, file)
			}
		}
	}
	return symbols, files
}

// SourceInPackage prints the declarations named symbolName whose file belongs
// to scope. It fails, naming where the symbol is declared, when none does.
func SourceInPackage(g *graph.Graph, rootDir, symbolName string, scope PackageScope) (string, error) {
	candidates, err := sourceCandidates(g, symbolName)
	if err != nil {
		return "", err
	}
	if len(candidates) == 0 {
		// Not a declaration: a Type.Field selector may still resolve.
		if candidates, err = sourceTargetsOrField(g, rootDir, symbolName); err != nil {
			return "", err
		}
	}
	var kept []graph.SymbolNode
	var elsewhere []string
	for _, candidate := range candidates {
		if scope.Contains(candidate.File) {
			kept = append(kept, candidate)
		} else {
			elsewhere = append(elsewhere, candidate.File)
		}
	}
	if len(kept) == 0 && len(elsewhere) > 0 {
		return "", fmt.Errorf("%q is not declared in --package %q; it is declared in %s", symbolName, scope.Query, strings.Join(elsewhere, ", "))
	}
	if kept, err = singleSourceTarget(g, symbolName, kept); err != nil {
		return "", err
	}
	return sourceBlocks(g, rootDir, symbolName, kept)
}

// UpstreamCallersOf keeps the impact results (upstream callers of some
// symbol) that call target directly, matched by declaration position.
func UpstreamCallersOf(g *graph.Graph, results []Result, target, upstreamOf string, includeTests bool) []Result {
	direct := map[string]bool{}
	for _, caller := range Callers(g, target, includeTests, true) {
		direct[fmt.Sprintf("%s:%d", caller.File, caller.Line)] = true
	}
	kept := results[:0:0]
	for _, result := range results {
		if direct[fmt.Sprintf("%s:%d", result.File, result.Line)] {
			result.Detail = "calls " + target + " and is upstream of " + upstreamOf
			kept = append(kept, result)
		}
	}
	return kept
}
