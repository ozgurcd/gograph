package search

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/sourcefs"
)

// maxSourceLinesBytes is the budget for one line-range answer, the same as a
// whole source answer.
const maxSourceLinesBytes = 64 * 1024

// SourceLines returns file lines start..end (1-based, inclusive) of what term
// names. A term that is an indexed .go file path selects a region of that
// file, including package clause, imports and comments. Any other term is a
// source selector for one declaration; the range is limited to that
// declaration's lines, so a region of a body too large for Source can be read.
// Reads use the confined repository reader and refuse files changed since the
// graph was built.
func SourceLines(g *graph.Graph, rootDir, term string, start, end int) (string, error) {
	if start < 1 || end < start {
		return "", fmt.Errorf("invalid line range %d-%d: use START-END with 1 <= START <= END", start, end)
	}
	if g == nil {
		return "", fmt.Errorf("graph is unavailable")
	}
	label, file, first, last := "", "", 0, 0
	if indexed, ok := indexedGoFile(g, term); ok {
		label, file = indexed, indexed
	} else {
		targets, err := sourceTargetsOrField(g, rootDir, term)
		if err != nil {
			return "", err
		}
		target := targets[0]
		label, file, first, last = target.ID, target.File, target.Line, target.EndLine
		if start > last || end < first {
			return "", fmt.Errorf("lines %d-%d are outside %s, which spans %s:%d-%d (--lines takes file line numbers; for one region per declaration use selectors such as %s:%d-%d)", start, end, target.ID, target.File, first, last, target.File, first, last)
		}
		start, end = max(start, first), min(end, last)
	}

	reader, err := sourcefs.Open(rootDir)
	if err != nil {
		return "", fmt.Errorf("open repository source root: %w", err)
	}
	defer func() { _ = reader.Close() }()
	data, err := reader.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("read source file %s: %w", file, err)
	}
	if recorded := indexedFileDigest(g, file); recorded != "" && recorded != graph.SourceDigest(data) {
		return "", fmt.Errorf("%s changed after the graph was built, so its indexed lines are stale; run gograph build . and retry", file)
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if start > len(lines) {
		return "", fmt.Errorf("%s has %d lines; line %d is past the end", file, len(lines), start)
	}
	end = min(end, len(lines))
	code := fmt.Sprintf("// %s (%s:%d-%d)\n%s", label, file, start, end, strings.Join(lines[start-1:end], "\n"))
	if len(code) > maxSourceLinesBytes {
		return "", fmt.Errorf("lines %d-%d of %s are %d bytes, exceeding the %d byte budget; request a smaller range", start, end, file, len(code), maxSourceLinesBytes)
	}
	return code, nil
}

// indexedGoFile reports whether term names a .go file in the graph, by its
// repository-relative path.
func indexedGoFile(g *graph.Graph, term string) (string, bool) {
	if !strings.HasSuffix(term, ".go") {
		return "", false
	}
	cleaned := strings.TrimPrefix(path.Clean(strings.ReplaceAll(term, "\\", "/")), "./")
	for _, f := range g.Files {
		if f.Path == cleaned {
			return f.Path, true
		}
	}
	return "", false
}

// ResolveFileBasename rewrites a bare file name ("journal.go", also
// "journal.go:LINE" and "journal.go:START-END") to the repository-relative
// path of the one indexed file with that name. A term that already names an
// indexed file, has a directory, or is not a .go file is returned unchanged;
// a name shared by several indexed files is an error listing them.
func ResolveFileBasename(g *graph.Graph, term string) (string, error) {
	file, rest := term, ""
	if position := strings.LastIndex(term, ".go:"); position >= 0 {
		file, rest = term[:position+3], term[position+3:]
		// file.go:Name selectors already match a file-name suffix; only
		// line forms (file.go:LINE, file.go:START-END) are rewritten.
		if strings.Trim(rest, ":0123456789-") != "" {
			return term, nil
		}
	}
	if g == nil || !strings.HasSuffix(file, ".go") || strings.ContainsAny(file, `/\`) {
		return term, nil
	}
	if _, ok := indexedGoFile(g, file); ok {
		return term, nil
	}
	var matches []string
	for _, f := range g.Files {
		if path.Base(f.Path) == file {
			matches = append(matches, f.Path)
		}
	}
	switch len(matches) {
	case 0:
		return term, nil
	case 1:
		return matches[0] + rest, nil
	}
	sort.Strings(matches)
	return "", fmt.Errorf("%s matches %d indexed files; use the repository-relative path: %s", file, len(matches), strings.Join(matches, ", "))
}

// ParseLineRange parses START-END, 1-based and inclusive.
// FileLineSelector reports whether term is path/file.go:START-END, a file
// region selector. A Go identifier cannot start with a digit, so this never
// shadows the file.go:Name declaration selector.
func FileLineSelector(term string) (string, int, int, bool) {
	position := strings.LastIndex(term, ".go:")
	if position < 0 {
		return "", 0, 0, false
	}
	file, rest := term[:position+3], term[position+4:]
	if rest == "" || rest[0] < '0' || rest[0] > '9' {
		return "", 0, 0, false
	}
	start, end, err := ParseLineRange(rest)
	if err != nil {
		return "", 0, 0, false
	}
	return file, start, end, true
}

func ParseLineRange(value string) (int, int, error) {
	first, last, ok := strings.Cut(value, "-")
	start, startErr := strconv.Atoi(strings.TrimSpace(first))
	end, endErr := strconv.Atoi(strings.TrimSpace(last))
	if !ok || startErr != nil || endErr != nil || start < 1 || end < start {
		return 0, 0, fmt.Errorf("invalid line range %q: use START-END with 1 <= START <= END", value)
	}
	return start, end, nil
}

// FileLineAt reports whether term is path/file.go:LINE, one line of a file.
func FileLineAt(term string) (string, int, bool) {
	position := strings.LastIndex(term, ".go:")
	if position < 0 {
		return "", 0, false
	}
	line, err := strconv.Atoi(term[position+4:])
	if err != nil || line < 1 || strings.ContainsAny(term[position+4:], "+- ") {
		return "", 0, false
	}
	return term[:position+3], line, true
}

// SourceAtLine returns the innermost declaration of file that spans line,
// headed by a comment naming the line, or the line alone when no declaration
// spans it.
func SourceAtLine(g *graph.Graph, rootDir, file string, line int) (string, error) {
	indexed, ok := indexedGoFile(g, file)
	if !ok {
		return "", fmt.Errorf("%s is not an indexed Go file", file)
	}
	var best *graph.SymbolNode
	for i := range g.Symbols {
		s := &g.Symbols[i]
		if s.File != indexed || s.Line > line || s.EndLine < line {
			continue
		}
		if best == nil || s.EndLine-s.Line < best.EndLine-best.Line {
			best = s
		}
	}
	if best == nil {
		return SourceLines(g, rootDir, indexed, line, line)
	}
	code, err := Source(g, rootDir, FileSelector(*best))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("// %s:%d is in %s (lines %d-%d)\n%s", indexed, line, best.ID, best.Line, best.EndLine, code), nil
}
