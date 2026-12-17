package search

import (
	"context"
	"fmt"
	"go/token"
	"path/filepath"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/moduleinventory"
	sourceparser "github.com/ozgurcd/gograph/internal/parser"
	"github.com/ozgurcd/gograph/internal/sourcefs"
)

// baselineSymbols parses the declarations of one baseline file.
type baselineSymbols func(rel string) ([]graph.SymbolNode, error)

// baselineInventory inventories the Go files of an extracted baseline tree
// with their digests. Declarations are parsed on request while the tree
// exists: a comparison needs only those of files that changed.
func baselineInventory(ctx context.Context, root string, selection *graph.BuildSelection) (*graph.Graph, baselineSymbols, error) {
	config, paths, errs := changesSelection(ctx, root, selection)
	if len(errs) > 0 {
		return nil, nil, fmt.Errorf("baseline source selection: %v", errs)
	}
	g := &graph.Graph{Root: root, Build: &graph.BuildMetadata{Selection: graph.CaptureBuildSelection(config.BuildContext())}}
	g.Build.Selection.ExcludeDirs = config.ExcludeDirs()
	for _, path := range paths {
		g.Packages = append(g.Packages, graph.PackageNode{Dir: filepath.Dir(graphFileRelative(root, path))})
	}
	modules, err := moduleinventory.Discover(root, g.Packages)
	if err != nil {
		return nil, nil, err
	}
	g.Modules = modules
	reader, err := sourcefs.Open(root)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = reader.Close() }()
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		rel := graphFileRelative(root, path)
		data, err := reader.ReadFile(rel)
		if err != nil {
			return nil, nil, err
		}
		g.Files = append(g.Files, graph.FileNode{Path: rel, ContentDigest: graph.SourceDigest(data)})
	}
	importPath := importPathLookup(g, root)
	return g, func(rel string) ([]graph.SymbolNode, error) {
		reader, err := sourcefs.Open(root)
		if err != nil {
			return nil, err
		}
		defer func() { _ = reader.Close() }()
		data, err := reader.ReadFile(rel)
		if err != nil {
			return nil, err
		}
		parsed, err := sourceparser.ParseSource(token.NewFileSet(), rel, data, rel, importPath(rel))
		if err != nil {
			return nil, err
		}
		return parsed.Symbols, nil
	}, nil
}
