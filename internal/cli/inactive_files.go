package cli

import (
	"fmt"
	"go/build/constraint"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/buildctx"
	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/parser"
	"github.com/ozgurcd/gograph/internal/scanner"
	"github.com/ozgurcd/gograph/internal/search"
	"github.com/ozgurcd/gograph/internal/sourcefs"
)

// indexInactiveFiles records the declarations of Go files that the build
// context's constraints leave out, so they can be found by name. A file whose
// digest matches the previous graph's entry is reused without parsing. Read
// or parse failures are reported and the file is skipped; they do not make
// the graph incomplete, because inactive files never feed the call graph.
func indexInactiveFiles(g *graph.Graph, absRoot string, reader *sourcefs.Reader, config buildctx.Config, inactive []string, previous *graph.Graph) {
	reusable := map[string]graph.InactiveFile{}
	if previous != nil {
		for _, file := range previous.InactiveFiles {
			reusable[file.Path] = file
		}
	}
	// A file whose package differs from its directory's active package (a
	// `package main` tool beside a library) is not a variant of that package.
	activePackages := map[string]map[string]bool{}
	for _, file := range g.Files {
		dir := filepath.ToSlash(filepath.Dir(graphFileRelative(absRoot, file.Path)))
		if activePackages[dir] == nil {
			activePackages[dir] = map[string]bool{}
		}
		activePackages[dir][strings.TrimSuffix(file.PackageName, "_test")] = true
	}
	fset := token.NewFileSet()
	importPaths := map[string]string{}
	for _, path := range inactive {
		rel, err := filepath.Rel(absRoot, path)
		if err != nil {
			continue
		}
		rel = filepath.ToSlash(filepath.Clean(rel))
		source, err := reader.ReadFile(rel)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  note: inactive file %s not indexed: %v\n", rel, err)
			continue
		}
		digest := graph.SourceDigest(source)
		dir := filepath.Dir(rel)
		if !scanner.InactiveVariant(source, activePackages[filepath.ToSlash(dir)]) {
			// An ignore tool, or another package beside this one: not a
			// variant of the directory's package. The freshness check skips
			// it by the same rule.
			continue
		}
		constraintText := fileConstraint(rel, source)
		if old, ok := reusable[rel]; ok && old.ContentDigest == digest {
			g.InactiveFiles = append(g.InactiveFiles, old)
			continue
		}
		importPath, seen := importPaths[dir]
		if !seen {
			importPath = bestEffortImportPath(absRoot, dir, config)
			importPaths[dir] = importPath
		}
		result, err := parser.ParseSource(fset, path, source, rel, importPath)
		if err != nil {
			// Recorded without declarations so the freshness check does not
			// see it as new on every query.
			fmt.Fprintf(os.Stderr, "  note: inactive file %s not indexed: %v\n", rel, err)
			g.InactiveFiles = append(g.InactiveFiles, graph.InactiveFile{Path: rel, ContentDigest: digest, Constraint: constraintText})
			continue
		}
		g.InactiveFiles = append(g.InactiveFiles, graph.InactiveFile{
			Path:          rel,
			PackageName:   result.File.PackageName,
			ContentDigest: digest,
			Constraint:    constraintText,
			Symbols:       result.Symbols,
		})
	}
	sort.Slice(g.InactiveFiles, func(i, j int) bool { return g.InactiveFiles[i].Path < g.InactiveFiles[j].Path })
	if g.Build != nil {
		g.Build.InactiveIndexed = true
	}
}

// fileConstraint names what selects a file: its //go:build expression, else
// the GOOS its file name carries, else "build constraints".
func fileConstraint(rel string, source []byte) string {
	for _, line := range strings.Split(string(source), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "//") && !constraint.IsGoBuild(line) {
			continue
		}
		if constraint.IsGoBuild(line) {
			if expr, err := constraint.Parse(line); err == nil {
				return expr.String()
			}
			return strings.TrimSpace(strings.TrimPrefix(line, "//go:build"))
		}
		break // the header ends at the first non-comment line
	}
	if goos := fileNameGOOS(rel); goos != "" {
		return goos
	}
	return "build constraints"
}

// recordNestedModules stores the nested module directories the walk skipped
// and names each with the commands that index and query it.
func recordNestedModules(g *graph.Graph, absRoot string, nested []string) {
	for _, dir := range nested {
		rel, err := filepath.Rel(absRoot, dir)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") || !containsGoFile(dir) {
			// A module without Go files (a docs theme, for example) loses
			// nothing by being skipped.
			continue
		}
		g.Build.NestedModules = append(g.Build.NestedModules, filepath.ToSlash(rel))
	}
	sort.Strings(g.Build.NestedModules)
	if len(g.Build.NestedModules) > 0 && !quietBuildProgress {
		fmt.Fprintf(os.Stderr, "  note: %s; %s\n", nestedModulesSummary(g.Build.NestedModules), nestedModuleHint(g.Build.NestedModules[0]))
	}
}

// containsGoFile reports whether dir holds a .go file at any depth, without
// following links.
func containsGoFile(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !entry.IsDir() && entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".go") {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func nestedModulesSummary(dirs []string) string {
	return fmt.Sprintf("not indexed: %d nested module(s) with their own go.mod (%s)", len(dirs), strings.Join(dirs, ", "))
}

// nestedModuleHint gives the commands that index and query one nested module.
func nestedModuleHint(dir string) string {
	return fmt.Sprintf("index one with `gograph build %s` and query it with `--path %s` (for example `gograph query <term> --path %s`)", dir, dir, dir)
}

// nestedModuleOf returns the nested module directory that holds rel, if any.
func nestedModuleOf(g *graph.Graph, rel string) string {
	if g == nil || g.Build == nil {
		return ""
	}
	rel = filepath.ToSlash(filepath.Clean(rel))
	for _, dir := range g.Build.NestedModules {
		if rel == dir || strings.HasPrefix(rel, dir+"/") {
			return dir
		}
	}
	return ""
}

// outsideGraphHints explains an empty answer whose name lives outside this
// graph: only in files excluded by build constraints, or possibly in a
// nested module the graph does not contain.
func outsideGraphHints(g *graph.Graph, name string) []string {
	if g == nil || strings.TrimSpace(name) == "" {
		return nil
	}
	var hints []string
	if symbols, files := search.InactiveSymbols(g, name); len(symbols) > 0 {
		places := make([]string, 0, len(files))
		platform := ""
		for _, file := range files {
			places = append(places, file.Path+" ("+file.Constraint+")")
			if platform == "" && knownGOOS[file.Constraint] {
				platform = file.Constraint
			}
		}
		rebuild := "a graph for that platform or tags (GOOS=<os> or --tags)"
		if platform != "" {
			rebuild = "GOOS=" + platform + " gograph build ."
		}
		hints = append(hints, fmt.Sprintf("%q is declared only in files excluded by build constraints: %s; they have no call graph here (gograph source %s prints it); for its callers and tests build %s", name, strings.Join(places, ", "), name, rebuild))
	}
	if len(hints) == 0 && g.Build != nil && len(g.Build.NestedModules) > 0 {
		hints = append(hints, fmt.Sprintf("this graph does not contain nested module(s) %s; %s", strings.Join(g.Build.NestedModules, ", "), nestedModuleHint(g.Build.NestedModules[0])))
	}
	return hints
}

// inactiveConstraint returns the recorded constraint of an inactive file, or
// "" when rel is not one.
func inactiveConstraint(g *graph.Graph, rel string) string {
	rel = filepath.ToSlash(filepath.Clean(rel))
	for _, file := range g.InactiveFiles {
		if file.Path == rel {
			return file.Constraint
		}
	}
	return ""
}
