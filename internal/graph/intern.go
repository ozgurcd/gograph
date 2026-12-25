package graph

import "strings"

// ShareStrings makes equal names in the large record tables share storage. A
// decoded graph repeats every symbol ID and file name in each record that
// mentions it, which a server that keeps the graph pays for all the time. The
// names move to storage of their own: the few that are kept would otherwise
// hold on to the memory between them.
func (g *Graph) ShareStrings() {
	shared := make(map[string]string, 4*len(g.Symbols))
	const blockSize = 64 << 10
	var block strings.Builder
	store := func(name string) string {
		if block.Len()+len(name) > block.Cap() {
			block = strings.Builder{}
			block.Grow(max(blockSize, len(name)))
		}
		start := block.Len()
		block.WriteString(name)
		return block.String()[start:]
	}
	share := func(fields ...*string) {
		for _, field := range fields {
			if len(*field) == 0 {
				continue
			}
			known, ok := shared[*field]
			if !ok {
				known = store(*field)
				shared[known] = known
			}
			*field = known
		}
	}
	for i := range g.Symbols {
		symbol := &g.Symbols[i]
		share(&symbol.ID, &symbol.Name, &symbol.PackageName, &symbol.File)
	}
	for i := range g.Calls {
		call := &g.Calls[i]
		share(&call.CallerSymbolID, &call.CallerName, &call.CalleeRaw, &call.CalleeSymbolID, &call.QualifierType, &call.File)
	}
	for i := range g.TestEdges {
		edge := &g.TestEdges[i]
		share(&edge.TestFunc, &edge.Target, &edge.QualifierType, &edge.TargetSymbolID, &edge.File)
	}
	for i := range g.FieldUses {
		use := &g.FieldUses[i]
		share(&use.TypeName, &use.Package, &use.Field, &use.Function, &use.File)
	}
	for i := range g.VariableUses {
		use := &g.VariableUses[i]
		share(&use.SymbolID, &use.PackageName, &use.Name, &use.Function, &use.File)
	}
}
