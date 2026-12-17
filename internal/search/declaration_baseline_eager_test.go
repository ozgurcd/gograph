package search

import (
	"context"

	"github.com/ozgurcd/gograph/internal/graph"
)

// buildDeclarationBaseline is baselineInventory with every declaration.
func buildDeclarationBaseline(ctx context.Context, root string, selections ...*graph.BuildSelection) (*graph.Graph, error) {
	var selection *graph.BuildSelection
	if len(selections) > 0 {
		selection = selections[0]
	}
	g, symbols, err := baselineInventory(ctx, root, selection)
	if err != nil {
		return nil, err
	}
	for _, file := range g.Files {
		declared, err := symbols(file.Path)
		if err != nil {
			return nil, err
		}
		g.Symbols = append(g.Symbols, declared...)
	}
	return g, nil
}
