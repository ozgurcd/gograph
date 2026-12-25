package search

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/sourcefs"
)

// ComplexityResult holds the cyclomatic complexity score for a single function.
type ComplexityResult struct {
	// Symbol is the fully-qualified symbol ID (e.g. "(Server).Start").
	Symbol string `json:"symbol"`
	// File is the source file containing the function.
	File string `json:"file"`
	// Line is the line number of the function declaration.
	Line int `json:"line"`
	// Score is the cyclomatic complexity estimate, or -1 when repository source
	// could not be read and parsed safely.
	// A score of 1 means a single straight-line path (no branches).
	// Each branch-inducing construct adds 1.
	Score int `json:"score"`
	// Label is a human-readable severity: "LOW", "MEDIUM", "HIGH", "VERY HIGH",
	// or "UNKNOWN" when Score is -1.
	Label string `json:"label"`
}

// complexityLabel converts a numeric score to a severity label using
// widely-accepted McCabe cyclomatic complexity thresholds.
func complexityLabel(score int) string {
	switch {
	case score <= 5:
		return "LOW"
	case score <= 10:
		return "MEDIUM"
	case score <= 20:
		return "HIGH"
	default:
		return "VERY HIGH"
	}
}

// countComplexity walks an AST function body and counts branch-inducing nodes.
// Starting value is 1 (the function itself always has at least one path).
// Each of the following increments the score by 1:
//   - if / else if
//   - for / range
//   - switch case clause (each non-default case)
//   - select case clause (each non-default case)
//   - && and || binary expressions (short-circuit paths)
//   - return inside a non-tail position (early return)
func countComplexity(body *ast.BlockStmt) int {
	if body == nil {
		return 1
	}
	score := 1
	ast.Inspect(body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.IfStmt:
			score++ // the if branch
		case *ast.ForStmt:
			score++
		case *ast.RangeStmt:
			score++
		case *ast.CaseClause:
			// Each non-default case in a switch adds a path.
			if v.List != nil {
				score++
			}
		case *ast.CommClause:
			// Each non-default case in a select adds a path.
			if v.Comm != nil {
				score++
			}
		case *ast.BinaryExpr:
			// Short-circuit operators create additional paths.
			if v.Op.String() == "&&" || v.Op.String() == "||" {
				score++
			}
		}
		return true
	})
	return score
}

// Complexity estimates the cyclomatic complexity of all functions/methods in
// the graph that match the given name (case-insensitive substring). It parses
// the source files on demand to inspect the AST. Pass an empty term to score
// all functions; the results are sorted highest-score first. A function whose
// source cannot be read or parsed safely is retained with Score -1 and Label
// UNKNOWN.
func Complexity(g *graph.Graph, term string) []ComplexityResult {
	tl := strings.ToLower(term)
	sourceReader, sourceRootErr := sourcefs.Open(g.Root)
	if sourceReader != nil {
		defer func() { _ = sourceReader.Close() }()
	}

	// Each file is parsed once, and only the scores of its functions are kept,
	// by line: the syntax trees of a repository outweigh its graph.
	type fileScores struct {
		byLine map[int]int
		err    error
	}
	scored := make(map[string]fileScores)

	readScores := func(path string) (map[int]int, error) {
		if sourceRootErr != nil {
			return nil, sourceRootErr
		}
		data, err := sourceReader.ReadFile(path)
		if err != nil {
			return nil, err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, data, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		scores := make(map[int]int)
		for _, decl := range file.Decls {
			if function, ok := decl.(*ast.FuncDecl); ok && function.Body != nil {
				scores[fset.Position(function.Pos()).Line] = countComplexity(function.Body)
			}
		}
		return scores, nil
	}
	scoresOf := func(path string) (map[int]int, error) {
		scores, ok := scored[path]
		if !ok {
			scores.byLine, scores.err = readScores(path)
			scored[path] = scores
		}
		return scores.byLine, scores.err
	}

	var results []ComplexityResult

	for _, sym := range g.Symbols {
		if sym.Kind != graph.KindFunction && sym.Kind != graph.KindMethod {
			continue
		}
		// Build display name for this symbol.
		displayName := sym.Name
		if sym.Receiver != "" {
			displayName = "(" + sym.Receiver + ")." + sym.Name
		}

		// Filter by term if provided.
		if tl != "" && !strings.Contains(strings.ToLower(displayName), tl) &&
			!strings.Contains(strings.ToLower(sym.ID), tl) {
			continue
		}

		// Parse the source file.
		scores, err := scoresOf(sym.File)
		if err != nil {
			// If we can't parse the file, report complexity as -1.
			results = append(results, ComplexityResult{
				Symbol: displayName,
				File:   sym.File,
				Line:   sym.Line,
				Score:  -1,
				Label:  "UNKNOWN",
			})
			continue
		}

		// Find the matching function declaration by line number.
		score, found := scores[sym.Line]
		if !found {
			score = 1
		}

		results = append(results, ComplexityResult{
			Symbol: displayName,
			File:   sym.File,
			Line:   sym.Line,
			Score:  score,
			Label:  complexityLabel(score),
		})
	}

	// Sort by score descending (highest complexity first).
	for i := 1; i < len(results); i++ {
		for j := i; j > 0 && results[j].Score > results[j-1].Score; j-- {
			results[j], results[j-1] = results[j-1], results[j]
		}
	}
	return results
}

// ComplexityFilter narrows a complexity report.
type ComplexityFilter struct {
	// NoTests drops functions declared in _test.go files.
	NoTests bool
	// Path keeps functions in this repository-relative directory or file
	// and below.
	Path string
	// Top keeps the N highest after filtering; 0 keeps all.
	Top int
}

// FilterComplexity applies filter to results, which stay sorted.
func FilterComplexity(results []ComplexityResult, filter ComplexityFilter) []ComplexityResult {
	prefix := strings.Trim(path.Clean(strings.ReplaceAll(filter.Path, "\\", "/")), "/")
	if filter.Path == "" || prefix == "." {
		prefix = ""
	}
	kept := make([]ComplexityResult, 0, len(results))
	for _, result := range results {
		file := path.Clean(strings.ReplaceAll(result.File, "\\", "/"))
		if filter.NoTests && isTestFile(file) {
			continue
		}
		if prefix != "" && file != prefix && !strings.HasPrefix(file, prefix+"/") {
			continue
		}
		kept = append(kept, result)
		if filter.Top > 0 && len(kept) == filter.Top {
			break
		}
	}
	return kept
}
