package search

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/baseline"
	"github.com/ozgurcd/gograph/internal/graph"
)

// safeGitRef is a positive allowlist for git refs to prevent shell injection.
// Allows alphanumeric characters, dots, slashes, hyphens, tildes, and carets.
var safeGitRef = regexp.MustCompile(`^[A-Za-z0-9._/\-~^]+$`)

// CurrentChangeSelectionContract is shared by CLI help and MCP discovery.
const CurrentChangeSelectionContract = "Uncommitted modes compare declarations against HEAD, including selected untracked Go files. Traversal consumers refuse deleted declarations requiring historical caller evidence. Review instead lists deleted declarations' former callers and tests from the HEAD graph. Incomplete comparisons and missing/ambiguous current identities remain errors, except a test helper shared with the external _test package (covered together). Rebuild before traversing newly added symbols."

// ChangesByGitRef compares current declarations to a confined historical
// baseline, including additions and deletions inside surviving files. It uses
// the graph's recorded file selection when available, not ambient build tags.
//
// root is the absolute path to the repository root.
func ChangesByGitRef(g *graph.Graph, root, ref string) (*ChangesResult, error) {
	return ChangesByGitRefContext(context.Background(), g, root, ref)
}

// ChangesByGitRefContext compares a safely extracted historical declaration
// baseline without running dependency downloads, package compilation or hooks.
func ChangesByGitRefContext(ctx context.Context, g *graph.Graph, root, ref string) (*ChangesResult, error) {
	return ChangesFromRepositoryContext(ctx, g, root, root, ref)
}

// ChangesFromRepositoryContext extracts ref from the repository that holds
// repoRoot and compares it with the tree at root. They differ for --rev,
// whose tree is a standalone repository without the project's history.
func ChangesFromRepositoryContext(ctx context.Context, g *graph.Graph, repoRoot, root, ref string) (*ChangesResult, error) {
	if ref == "" || strings.HasPrefix(ref, "-") || !safeGitRef.MatchString(ref) {
		return nil, fmt.Errorf("invalid git ref %q", ref)
	}
	var result *ChangesResult
	// Compare while the extracted tree exists: the comparison parses the
	// baseline declarations of changed files from it.
	_, err := baseline.Build(ctx, repoRoot, ref, func(path string) (*graph.Graph, error) {
		before, symbols, err := baselineInventory(ctx, path, graphSelection(g))
		if err != nil {
			return nil, err
		}
		result, err = changesContext(ctx, before, root, symbols)
		return before, err
	})
	if err != nil {
		return nil, fmt.Errorf("build declaration baseline for %s: %w", ref, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result.GraphAge = g.GeneratedAt
	return result, nil
}

// UncommittedSymbols compares declarations to HEAD. It refuses incomplete or
// unrepresentable selections instead of silently losing deleted declarations.
func UncommittedSymbols(g *graph.Graph) ([]string, error) {
	return UncommittedSymbolsContext(context.Background(), g)
}

// UncommittedSymbolsContext uses the same confined declaration comparison as
// changes --git HEAD, including build selection and current-source validation.
func UncommittedSymbolsContext(ctx context.Context, g *graph.Graph) ([]string, error) {
	if g == nil {
		return nil, fmt.Errorf("graph is unavailable")
	}
	root := g.Root
	if root == "" {
		root = "."
	}
	changes, err := ChangesByGitRefContext(ctx, g, root, "HEAD")
	if err != nil {
		return nil, err
	}
	return CurrentChangedSymbolIDs(g, changes)
}

// ErrGraphStale marks a changed declaration the loaded graph does not contain.
var ErrGraphStale = errors.New("graph is stale")

// CurrentChangedSymbolIDs is the gate for consumers that traverse only the
// current graph. A historical declaration census can explain deletions; it does
// not contain historical call edges and cannot prove a deleted symbol's impact.
func CurrentChangedSymbolIDs(g *graph.Graph, changes *ChangesResult) ([]string, error) {
	if g == nil || changes == nil {
		return nil, fmt.Errorf("graph or change evaluation is unavailable")
	}
	if changes.Evaluation != "complete" {
		return nil, fmt.Errorf("cannot traverse incomplete changes: %s", strings.Join(changes.Diagnostics, "; "))
	}
	present := make(map[string][]graph.SymbolNode)
	for _, symbol := range g.Symbols {
		present[symbol.ID] = append(present[symbol.ID], symbol)
	}
	seen := make(map[string]bool)
	var ids []string
	for _, change := range changes.Symbols {
		// Blank declarations (including interface assertions) do not bind a
		// usable identifier. Their repeated package::_ IDs cannot be traversed.
		// Keep them in the declaration census, but omit them from symbol plans.
		if change.Name == "_" {
			continue
		}
		if change.Status == ChangeDeleted {
			return nil, fmt.Errorf("deleted declaration %q requires historical caller evidence; inspect changes --git HEAD (or the selected ref); current-graph traversal cannot evaluate deletions", change.StableID)
		}
		if change.Status != ChangeNew && change.Status != ChangeModified && change.Status != ChangeMoved {
			return nil, fmt.Errorf("cannot traverse %s declaration %q", change.Status, change.StableID)
		}
		matches := present[change.StableID]
		if change.StableID == "" || len(matches) == 0 {
			return nil, fmt.Errorf("changed declaration %q is absent from the graph: the graph predates this edit (%w); run `gograph build` in the repository root and retry", change.StableID, ErrGraphStale)
		}
		if len(matches) > 1 && externalTestTwins(matches, change.PackageName) {
			// A test helper declared in a package's own tests and in its
			// external _test package shares one stable ID; traversal covers
			// both (review says so) instead of refusing.
		} else if len(matches) != 1 || change.PackageName != "" && matches[0].PackageName != change.PackageName {
			return nil, fmt.Errorf("changed declaration %q has ambiguous graph identity; inspect changes for file/package details", change.StableID)
		}
		if !seen[change.StableID] {
			seen[change.StableID] = true
			ids = append(ids, change.StableID)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// externalTestTwins reports whether declarations sharing one stable ID are
// all in _test.go files of one package and its external test package (x and
// x_test), with changedPackage among them.
func externalTestTwins(matches []graph.SymbolNode, changedPackage string) bool {
	base := ""
	found := changedPackage == ""
	for _, match := range matches {
		if !strings.HasSuffix(match.File, "_test.go") {
			return false
		}
		name := strings.TrimSuffix(match.PackageName, "_test")
		if base == "" {
			base = name
		} else if name != base {
			return false
		}
		if match.PackageName == changedPackage {
			found = true
		}
	}
	return found
}

// SharedTestHelperIDs lists the ids that name more than one declaration
// because a package's tests and its external test package declare the same
// helper.
func SharedTestHelperIDs(g *graph.Graph, ids []string) []string {
	count := map[string]int{}
	for _, symbol := range g.Symbols {
		count[symbol.ID]++
	}
	var shared []string
	for _, id := range ids {
		if count[id] > 1 {
			shared = append(shared, id)
		}
	}
	return shared
}
