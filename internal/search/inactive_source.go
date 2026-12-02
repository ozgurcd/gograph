package search

import (
	"fmt"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/sourcefs"
)

// InactiveSource prints the declarations of files the build context leaves
// out that a selector names: a bare name (Name, Receiver.Name or stable ID)
// or file.go:Name for one inactive file. ok is false when nothing inactive
// matches, so the caller keeps its own answer.
func InactiveSource(g *graph.Graph, rootDir, selector string) (string, bool, error) {
	name, file := selector, ""
	if position := strings.LastIndex(selector, ".go:"); position >= 0 {
		file, name = selector[:position+3], selector[position+4:]
	}
	symbols, files := InactiveSymbols(g, name)
	var blocks []string
	reader, err := sourcefs.Open(rootDir)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = reader.Close() }()
	matched := false
	for i, s := range symbols {
		if file != "" && files[i].Path != file {
			continue
		}
		matched = true
		data, err := reader.ReadFile(files[i].Path)
		if err != nil {
			return "", true, fmt.Errorf("read source file %s: %w", files[i].Path, err)
		}
		if graph.SourceDigest(data) != files[i].ContentDigest {
			return "", true, fmt.Errorf("%s changed after the graph was built, so its indexed line range is stale; run gograph build . and retry", files[i].Path)
		}
		lines := strings.Split(string(data), "\n")
		start, end := s.Line-1, s.EndLine
		if start < 0 {
			start = 0
		}
		if end > len(lines) {
			end = len(lines)
		}
		if start >= end {
			return "", true, fmt.Errorf("invalid line range %d to %d for %s", s.Line, s.EndLine, s.ID)
		}
		blocks = append(blocks, fmt.Sprintf("// %s (%s:%d-%d) inactive: %s; build constraints exclude this file from the graph's build context, so it has no callers, tests or impact here\n%s",
			s.ID, files[i].Path, s.Line, s.EndLine, files[i].Constraint, strings.Join(lines[start:end], "\n")))
	}
	if !matched {
		return "", false, nil
	}
	return strings.Join(blocks, "\n\n---\n\n"), true, nil
}

// InactiveVariantsNote names inactive declarations that share a name the
// active graph resolved, so other-platform variants are not missed. Empty
// when there are none.
func InactiveVariantsNote(g *graph.Graph, symbolName string) string {
	symbols, files := InactiveSymbols(g, symbolName)
	if len(symbols) == 0 {
		return ""
	}
	variants := make([]string, 0, len(symbols))
	for i, s := range symbols {
		variants = append(variants, fmt.Sprintf("%s (%s)", fileSelector(graph.SymbolNode{Name: s.Name, Receiver: s.Receiver, File: files[i].Path}), files[i].Constraint))
	}
	return "// note: also declared in files excluded by build constraints: " + strings.Join(variants, ", ")
}
