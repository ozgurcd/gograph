package cli

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/rootfind"
	"github.com/ozgurcd/gograph/internal/search"
	"github.com/ozgurcd/gograph/internal/sourcefs"
)

// graphSymbolsFile holds the declarations of graph.json, a small part of it.
// With graph.meta.json it answers `gograph source`, the most frequent query,
// without decoding the call graph.
const graphSymbolsFile = ".gograph/graph.symbols.json"

// graphSymbols, like graphMeta, is valid only for the graph.json whose size
// and modification time it records.
type graphSymbols struct {
	GraphSize    int64                `json:"graph_size"`
	GraphModTime int64                `json:"graph_mod_time_unix_nano"`
	Symbols      []graph.SymbolNode   `json:"symbols"`
	Inactive     []graph.InactiveFile `json:"inactive_files,omitempty"`
}

// writeGraphSymbols records the declarations of the graph.json just published
// under absRoot. Failure only costs speed: the file is removed and queries
// decode graph.json.
func writeGraphSymbols(absRoot string, g *graph.Graph) {
	path := filepath.Join(absRoot, graphSymbolsFile)
	info, err := os.Lstat(filepath.Join(absRoot, graphFile))
	if err != nil || !info.Mode().IsRegular() {
		_ = os.Remove(path)
		return
	}
	data, err := json.Marshal(graphSymbols{
		GraphSize: info.Size(), GraphModTime: info.ModTime().UnixNano(),
		Symbols: g.Symbols, Inactive: g.InactiveFiles,
	})
	if err != nil {
		_ = os.Remove(path)
		return
	}
	temp, err := stageBytes(path, data, 0o640)
	if err != nil {
		_ = os.Remove(path)
		return
	}
	if err := os.Rename(temp, path); err != nil {
		_ = os.Remove(temp)
		_ = os.Remove(path)
	}
}

// addGraphSymbols fills g, loaded by loadGraphMeta, with the declarations of
// absRoot's graph.json. It reports false when the file does not describe the
// current graph.json.
func addGraphSymbols(absRoot string, g *graph.Graph) bool {
	reader, err := sourcefs.Open(absRoot)
	if err != nil {
		return false
	}
	defer func() { _ = reader.Close() }()
	var stored graphSymbols
	decode := func(input io.Reader) error {
		return jsonv2.UnmarshalRead(input, &stored, json.DefaultOptionsV1())
	}
	if err := reader.StreamRegularFileLimit(graphSymbolsFile, graph.MaxArtifactBytes, decode); err != nil {
		return false
	}
	info, err := os.Lstat(filepath.Join(absRoot, graphFile))
	if err != nil || !info.Mode().IsRegular() || info.Size() != stored.GraphSize || info.ModTime().UnixNano() != stored.GraphModTime {
		return false
	}
	g.Symbols, g.InactiveFiles = stored.Symbols, stored.Inactive
	return true
}

// loadSourceGraph returns a graph that holds only what the source command
// reads: files, build metadata and, when withSymbols is set, declarations. It
// returns nil when the sidecars cannot stand in for graph.json: they are
// missing or describe another graph, --rev selects another tree, or the graph
// is stale and the full load would rebuild it. A partial graph must never
// reach a build, which reuses the records of the graph it is given.
func loadSourceGraph(withSymbols bool) *graph.Graph {
	if queryRev != "" {
		return nil
	}
	absRoot, err := filepath.Abs(rootfind.FindRepositoryRoot())
	if err != nil {
		return nil
	}
	g := loadGraphMeta(absRoot)
	if g == nil || (withSymbols && !addGraphSymbols(absRoot, g)) {
		return nil
	}
	rememberOutputGraph(g)
	if autoRefresh.enabled && !autoRefresh.done && loadedGraphStale(g).IsStale {
		resetOutputGraph()
		return nil
	}
	return g
}

// readsFileLines reports whether every selector names a file and a line
// range, which needs no declarations.
func readsFileLines(terms []string, lines *[2]int) bool {
	for _, term := range terms {
		if _, _, _, ok := search.FileLineSelector(term); !ok && (lines == nil || !strings.HasSuffix(term, ".go")) {
			return false
		}
	}
	return true
}
