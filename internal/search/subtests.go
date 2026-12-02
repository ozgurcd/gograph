package search

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

// SubtestRunPattern is the go test -run pattern that selects exactly one
// subtest: each level anchored and regexp-quoted ("^TestX$/^a_b$/^c$").
func SubtestRunPattern(testName, path string) string {
	parts := []string{"^" + regexp.QuoteMeta(testName) + "$"}
	for _, level := range strings.Split(path, "/") {
		parts = append(parts, "^"+regexp.QuoteMeta(level)+"$")
	}
	return strings.Join(parts, "/")
}

func subtestResult(subtest graph.Subtest) Result {
	return Result{
		Kind:     "subtest",
		StableID: subtest.TestID,
		Name:     subtest.TestName + "/" + subtest.Path,
		File:     subtest.File,
		Line:     subtest.Line,
		Detail:   fmt.Sprintf("subtest of %s; go test -run '%s'", subtest.TestName, SubtestRunPattern(subtest.TestName, subtest.Path)),
		Score:    1,
	}
}

// subtestMatches lists literal subtests whose name or full path contains any
// term (case-insensitive).
func subtestMatches(g *graph.Graph, terms []string) []Result {
	var out []Result
	for _, subtest := range g.Subtests {
		if subtest.Dynamic {
			continue
		}
		full := strings.ToLower(subtest.TestName + "/" + subtest.Path)
		for _, term := range terms {
			if term != "" && strings.Contains(full, strings.ToLower(term)) {
				out = append(out, subtestResult(subtest))
				break
			}
		}
	}
	return out
}

// ResolveSubtest resolves "TestName/sub/path" to its test function and
// literal subtest. ok is false when selector has no "/" or its first part
// names no test with recorded subtests, so the caller treats it as a
// symbol; err explains a test whose subtest path is not recorded.
func ResolveSubtest(g *graph.Graph, selector string) (graph.SymbolNode, graph.Subtest, bool, error) {
	slash := strings.Index(selector, "/")
	if slash <= 0 || slash == len(selector)-1 || strings.Contains(selector, ".go:") {
		return graph.SymbolNode{}, graph.Subtest{}, false, nil
	}
	testName, path := selector[:slash], strings.ReplaceAll(selector[slash+1:], " ", "_")
	var known []string
	dynamic := 0
	var match *graph.Subtest
	var testID string
	for i, subtest := range g.Subtests {
		if subtest.TestName != testName {
			continue
		}
		testID = subtest.TestID
		if subtest.Dynamic {
			dynamic++
			continue
		}
		known = append(known, subtest.Path)
		if subtest.Path == path && match == nil {
			match = &g.Subtests[i]
		}
	}
	if testID == "" {
		return graph.SymbolNode{}, graph.Subtest{}, false, nil
	}
	var test graph.SymbolNode
	for _, symbol := range g.Symbols {
		if symbol.ID == testID {
			test = symbol
			break
		}
	}
	if match == nil {
		sort.Strings(known)
		note := ""
		if dynamic > 0 {
			note = fmt.Sprintf("; %d t.Run call(s) with a computed name are not listed", dynamic)
		}
		return test, graph.Subtest{}, true, fmt.Errorf("%s has no literal subtest %q; recorded subtests: %s%s", testName, path, strings.Join(known, ", "), note)
	}
	return test, *match, true, nil
}
