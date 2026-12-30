package cli

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/search"
	"github.com/ozgurcd/gograph/internal/sourcefs"
)

// retiredSymbolsFile is the declarations sidecar v1.7.38 wrote. Sections of
// graph.json replace it; a publication removes a leftover copy.
const retiredSymbolsFile = ".gograph/graph.symbols.json"

// The large members of graph.json that most queries never read. A command
// names the ones it does not need; every other member is always loaded, so a
// new member reaches all commands by default.
const (
	sectionCalls         = "calls"
	sectionFieldUses     = "field_uses"
	sectionFlowFunctions = "flow_functions"
	sectionLiterals      = "literals"
	sectionMutations     = "mutations"
	sectionSymbols       = "symbols"
	sectionTestEdges     = "test_edges"
	sectionVariableUses  = "variable_uses"
)

// loadGraphWithout loads the graph of root for a query that does not read the
// named members. It is loadGraph whenever the shortcut does not apply.
func loadGraphWithout(root string, omit ...string) (*graph.Graph, error) {
	if g := loadGraphSections(root, func(name string) bool { return !slices.Contains(omit, name) }, nil); g != nil {
		return g, nil
	}
	return loadGraph(root)
}

// loadQueryGraph loads the graph of the working directory for a query. Only the
// flow command reads the flow records, a fifth of a large index.
func loadQueryGraph() (*graph.Graph, error) {
	return loadGraphWithout(".", sectionFlowFunctions)
}

// loadFlowGraph loads what a flow analysis with these options reads. The calls
// go to the options and not to the graph.
func loadFlowGraph(options *search.FlowOptions) (*graph.Graph, error) {
	omitted := []string{sectionFieldUses, sectionTestEdges, sectionVariableUses, sectionSymbols, sectionMutations, sectionLiterals}
	calls := search.NewFlowCalls(*options)
	if g := loadGraphSections(".", func(name string) bool { return !slices.Contains(omitted, name) }, calls.Add); g != nil {
		g.FlowFunctions = g.FlowFunctions.OnDisk()
		options.Calls = calls
		return g, nil
	}
	return loadGraph(".")
}

// loadGraphSections returns a graph holding only the members want selects, or
// nil when the full load has to decide: the sidecar is missing, has no
// sections or describes another graph.json, --rev selects another tree, or the
// graph is stale and the full load would rebuild it. A partial graph must
// never reach a build, which reuses the records of the graph it is given.
func loadGraphSections(root string, want func(string) bool, readCall func(*graph.CallEdge)) *graph.Graph {
	meta, recorded := partialGraphSource(root)
	if meta == nil || len(recorded.Sections) == 0 {
		return nil
	}
	stale, usable := partialFreshness(meta)
	if !usable {
		return nil
	}
	defer startPhase("index load", "needed parts of "+indexDetail(meta.Root))()
	g := decodeRecordedSections(meta.Root, recorded, want, readCall)
	if g != nil {
		rememberPartialGraph(g, stale)
	}
	return g
}

// decodeRecordedSections reads the members want selects from the graph.json
// that recorded describes, or returns nil when it cannot.
func decodeRecordedSections(absRoot string, recorded *graphMeta, want func(string) bool, readCall func(*graph.CallEdge)) *graph.Graph {
	reader, err := sourcefs.Open(absRoot)
	if err != nil {
		return nil
	}
	defer func() { _ = reader.Close() }()
	var g *graph.Graph
	err = reader.WithRegularFile(graphFile, graph.MaxArtifactBytes, func(file *os.File) error {
		info, err := file.Stat()
		if err != nil {
			return err
		}
		if info.Size() != recorded.GraphSize || info.ModTime().UnixNano() != recorded.GraphModTime {
			return errors.New("graph.json was replaced")
		}
		// Members do not overlap, so their ranges never exceed the file.
		remaining := info.Size()
		for _, section := range recorded.Sections {
			if section.Length < 0 || section.Length > remaining {
				return errors.New("graph sections exceed graph.json")
			}
			remaining -= section.Length
		}
		g, err = graph.DecodeSections(file, recorded.Sections, want, readCall)
		return err
	})
	if err != nil || !g.UsesCurrentSourcePolicy() {
		return nil
	}
	g.Root = absRoot
	return g
}

// loadGraphFiles returns a graph holding only files and build metadata, read
// from the sidecar alone, under the conditions of loadGraphSections.
func loadGraphFiles(root string) *graph.Graph {
	meta, _ := partialGraphSource(root)
	if meta == nil {
		return nil
	}
	stale, usable := partialFreshness(meta)
	if !usable {
		return nil
	}
	rememberPartialGraph(meta, stale)
	return meta
}

func partialGraphSource(root string) (*graph.Graph, *graphMeta) {
	if queryRev != "" {
		return nil, nil
	}
	if root == "." {
		root = workingProjectRoot()
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, nil
	}
	return loadGraphMetaSections(absRoot)
}

// partialFreshness checks the files meta records. It reports false when the
// graph is stale or outdated and the full load may rebuild it.
func partialFreshness(meta *graph.Graph) (search.StaleResult, bool) {
	checked := startPhase("freshness check", "")
	stale := search.StaleForQuery(meta, meta.Root, queryBuildTags)
	checked()
	return stale, !stale.IsStale && !analysisOutdated(meta) || !autoRefresh.enabled || autoRefresh.done
}

func rememberPartialGraph(g *graph.Graph, stale search.StaleResult) {
	outputGraph.Lock()
	outputGraph.graph, outputGraph.stale = g, &stale
	outputGraph.Unlock()
}

// loadSourceGraph returns a graph that holds only what the source command
// reads, or nil when the full graph is needed.
func loadSourceGraph(withSymbols bool) *graph.Graph {
	if !withSymbols {
		return loadGraphFiles(".")
	}
	return loadGraphSections(".", func(name string) bool {
		return slices.Contains([]string{"version", "generated_at", "files", "symbols", "build", "inactive_files"}, name)
	}, nil)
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
