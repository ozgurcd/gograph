package search

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

// ResolveTestSelection resolves one term to the declaration whose tests are
// selected: a product function or method, a test, a type, variable or
// constant, or a test helper, in that order. The error of an ambiguous or
// unknown term says how to select it.
func ResolveTestSelection(g *graph.Graph, term, packageName string) (SelectionInput, error) {
	var products []SymbolIdentity
	for _, match := range IdentityInPackage(g, term, packageName).Matches {
		if !isTestFile(match.File) && (match.Kind == graph.KindFunction || match.Kind == graph.KindMethod) {
			products = append(products, match)
		}
	}
	if len(products) == 1 {
		return SelectionInput{StableID: products[0].StableID, Name: products[0].Name, File: products[0].File}, nil
	}
	if len(products) > 1 {
		var candidates []string
		for _, match := range products {
			candidates = append(candidates, fmt.Sprintf("%s [package=%s] %s:%d selector %s", match.StableID, match.Package, match.File, match.Line, match.Selector))
		}
		return SelectionInput{}, fmt.Errorf("product symbol %q is ambiguous; retry with a stable ID and, when IDs collide, --package: %s", term, strings.Join(candidates, "; "))
	}
	for _, group := range []struct {
		symbols   []graph.SymbolNode
		ambiguous string
	}{
		// A test function is not a product symbol, but naming one asks for it.
		{testEntriesInPackage(ResolveTestEntries(g, term), packageName), "test function %q is ambiguous; retry with a file selector or --package: %s"},
		// A type, variable or constant selects the tests of its uses.
		{ResolveDeclarations(g, term, packageName), "%q is ambiguous; retry with a stable ID, a file selector or --package: %s"},
		// A test helper selects the tests that reach it.
		{ResolveTestHelpers(g, term, packageName), "test helper %q is ambiguous; retry with a file selector or --package: %s"},
	} {
		switch len(group.symbols) {
		case 0:
			continue
		case 1:
			symbol := group.symbols[0]
			return SelectionInput{StableID: symbol.ID, Name: symbol.Name, File: symbol.File}, nil
		}
		var candidates []string
		for _, symbol := range group.symbols {
			candidates = append(candidates, fmt.Sprintf("%s [package=%s] %s:%d selector %s", symbol.ID, symbol.PackageName, symbol.File, symbol.Line, FileSelector(symbol)))
		}
		sort.Strings(candidates)
		return SelectionInput{}, fmt.Errorf(group.ambiguous, term, strings.Join(candidates, "; "))
	}
	if hint := FileSelectorHint(g, term); hint != "" {
		return SelectionInput{}, fmt.Errorf("product symbol %q was not found; %s", term, hint)
	}
	return SelectionInput{}, fmt.Errorf("product symbol %q was not found; use gograph identity <name> to resolve its stable ID", term)
}

func testEntriesInPackage(entries []graph.SymbolNode, packageName string) []graph.SymbolNode {
	if packageName == "" {
		return entries
	}
	var kept []graph.SymbolNode
	for _, entry := range entries {
		importPath, _, _ := strings.Cut(entry.ID, "::")
		if entry.PackageName == packageName || importPath == packageName {
			kept = append(kept, entry)
		}
	}
	return kept
}

// SelectTestsForTerms selects the tests of several symbols from one graph,
// with a root per symbol. A term that does not resolve is reported as
// unselected and makes the selection partial; it is an error only when no
// term resolves.
func (snapshot *Snapshot) SelectTestsForTerms(terms []string, packageName string, exactOnly bool, maxDepth int) (TestSelection, error) {
	var inputs []SelectionInput
	var unresolved []UnselectedRoot
	var failures []error
	for _, term := range terms {
		input, err := ResolveTestSelection(snapshot.g, term, packageName)
		if _, _, isSubtest, _ := ResolveSubtest(snapshot.g, term); err != nil && isSubtest {
			err = fmt.Errorf("%q is a subtest; select it on its own", term)
		}
		if err != nil {
			unresolved = append(unresolved, UnselectedRoot{Name: term, Reason: err.Error()})
			failures = append(failures, err)
			continue
		}
		inputs = append(inputs, input)
	}
	if len(inputs) == 0 {
		return TestSelection{}, errors.Join(failures...)
	}
	selection := snapshot.SelectTestsWithin(strings.Join(terms, " "), inputs, exactOnly, maxDepth)
	if len(unresolved) > 0 {
		selection.Unselected = append(selection.Unselected, unresolved...)
		selection.Status = "partial"
	}
	return selection, nil
}
