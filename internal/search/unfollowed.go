package search

import (
	"go/ast"
	"path"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

// UnfollowedPath says that a selected symbol may also be reached by a call
// the graph does not record, from a place that unselected tests reach.
type UnfollowedPath struct {
	Symbol   string `json:"symbol"`
	StableID string `json:"stable_id"`
	// Via is the method that may be called there: the symbol itself, or a
	// caller of it.
	Via    string `json:"via"`
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
	File   string `json:"file"`
	Line   int    `json:"line"`
	// Places counts the functions with such a call; File and Line name one.
	Places int `json:"places"`
	// UnselectedTests counts the tests that reach one of the places and are
	// not selected.
	UnselectedTests int `json:"unselected_tests"`
}

// unfollowedIndex finds the recorded calls that may reach a symbol.
type unfollowedIndex struct {
	calls    []graph.UnfollowedCall
	byTarget map[string][]int
	byMethod map[string][]int // any receiver, by method name
	any      []int            // any exported method
	// rootOnly marks calls that count only for a selected symbol itself.
	rootOnly map[int]bool
}

func (index *unfollowedIndex) add(call graph.UnfollowedCall, implementers map[string][]string) int {
	number := len(index.calls)
	index.calls = append(index.calls, call)
	switch {
	case call.AnyMethod && call.Method == "":
		index.any = append(index.any, number)
	case call.AnyMethod:
		index.byMethod[call.Method] = append(index.byMethod[call.Method], number)
	}
	seen := map[string]bool{}
	link := func(target string) {
		if !seen[target] {
			seen[target] = true
			index.byTarget[target] = append(index.byTarget[target], number)
		}
	}
	for _, target := range call.Targets {
		if methods, ok := implementers[target]; ok {
			for _, method := range methods {
				link(method)
			}
			continue
		}
		link(target)
	}
	return number
}

func newUnfollowedIndex(g *graph.Graph) *unfollowedIndex {
	index := &unfollowedIndex{byTarget: map[string][]int{}, byMethod: map[string][]int{}, rootOnly: map[int]bool{}}
	implementers := map[string][]string{}
	for _, call := range g.UnfollowedCalls {
		if call.Kind == graph.UnfollowedImplementers {
			implementers[call.Method] = append(implementers[call.Method], call.Targets...)
		}
	}
	for _, call := range g.UnfollowedCalls {
		if call.Kind != graph.UnfollowedImplementers {
			index.add(call, implementers)
		}
	}
	if g.Build.EffectivePrecision() == graph.PrecisionPrecise {
		return index
	}
	// Without types nothing says which methods a template calls.
	templates := map[string]bool{}
	for _, imported := range g.Imports {
		if imported.ImportPath == "text/template" || imported.ImportPath == "html/template" {
			templates[imported.FromFile] = true
		}
	}
	for _, call := range g.Calls {
		if templates[call.File] && (strings.HasSuffix(call.CalleeRaw, ".Execute") || strings.HasSuffix(call.CalleeRaw, ".ExecuteTemplate")) {
			index.rootOnly[index.add(graph.UnfollowedCall{
				Kind: graph.UnfollowedTemplate, CallerSymbolID: call.CallerSymbolID, File: call.File, Line: call.Line, AnyMethod: true,
				Detail: "this index has no type information; build it with --precise",
			}, nil)] = true
		}
	}
	return index
}

// matching lists the calls that may reach symbol directly.
func (index *unfollowedIndex) matching(symbol graph.SymbolNode, root bool) []int {
	found := append([]int(nil), index.byTarget[symbol.ID]...)
	if symbol.Kind == graph.KindMethod && ast.IsExported(symbol.Name) {
		found = append(found, index.byMethod[symbol.Name]...)
		found = append(found, index.any...)
	}
	kept := found[:0]
	for _, number := range found {
		if root || !index.rootOnly[number] {
			kept = append(kept, number)
		}
	}
	return kept
}

// unfollowedMatch is a call that may reach a selected symbol through via.
type unfollowedMatch struct {
	call  int
	via   string
	depth int
}

// unfollowedFinder collects, while tests are selected, the unfollowed calls
// that may reach each selected symbol.
type unfollowedFinder struct {
	snapshot *Snapshot
	symbols  map[string][]graph.SymbolNode
	index    *unfollowedIndex
	roots    []graph.SymbolNode
	matches  map[string]map[int]unfollowedMatch
	callers  map[string][]string // attribution nodes by calling symbol and file
}

func (snapshot *Snapshot) newUnfollowedFinder(symbols map[string][]graph.SymbolNode) *unfollowedFinder {
	return &unfollowedFinder{
		snapshot: snapshot, symbols: symbols, index: newUnfollowedIndex(snapshot.g),
		matches: map[string]map[int]unfollowedMatch{}, callers: map[string][]string{},
	}
}

// collect records the calls that may reach root through one of the symbols in
// reached, its callers at every depth.
func (finder *unfollowedFinder) collect(root graph.SymbolNode, reached map[string]reverseAttributionState) {
	if len(finder.index.calls) == 0 {
		return
	}
	found := finder.matches[root.ID]
	if found == nil {
		found = map[int]unfollowedMatch{}
		finder.matches[root.ID] = found
		finder.roots = append(finder.roots, root)
	}
	for id, state := range reached {
		symbols := finder.symbols[id]
		if len(symbols) == 0 {
			continue
		}
		for _, call := range finder.index.matching(symbols[0], id == root.ID) {
			previous, ok := found[call]
			if !ok || state.depth < previous.depth || state.depth == previous.depth && id < previous.via {
				found[call] = unfollowedMatch{call: call, via: id, depth: state.depth}
			}
		}
	}
}

// named reports whether match is outside code, known by name, that may call
// the selected symbol itself, or a call in this repository whose targets are
// not all known. The others are vaguer: reflection, a template or a call that
// reaches the symbol only through one of its callers.
func (finder *unfollowedFinder) named(root graph.SymbolNode, match unfollowedMatch) bool {
	call := finder.index.calls[match.call]
	return call.Kind == graph.UnfollowedGeneric || call.Kind == graph.UnfollowedExternal && !call.AnyMethod && match.via == root.ID
}

// report returns the calls from which a test outside selected may reach a
// root, one entry per root and kind: in paths those that are named, in notes
// the vaguer ones, whose places it adds to notePlaces. selected and deleted
// hold test keys.
func (finder *unfollowedFinder) report(selected, deleted, notePlaces map[string]bool) (paths, notes []UnfollowedPath) {
	matched := false
	for _, found := range finder.matches {
		matched = matched || len(found) > 0
	}
	if !matched {
		return nil, nil
	}
	attribution, reverse := finder.snapshot.attributionIndex()
	unselected := map[string]bool{} // attribution nodes of the tests not selected
	for node, test := range attribution.tests {
		if key := testKey(test); !selected[key] && !deleted[key] {
			unselected[node] = true
		}
	}
	// One forward walk from the unselected tests tells which calls matter.
	forward := make(map[string][]string)
	for _, link := range attribution.links {
		forward[link.from] = append(forward[link.from], link.to)
	}
	templates := finder.snapshot.templateIndex()
	for _, links := range templates {
		for _, link := range links {
			forward[link.from] = append(forward[link.from], link.to)
		}
	}
	visible := reachable(unselected, func(node string, visit func(string)) {
		for _, next := range forward[node] {
			visit(next)
		}
	})
	counted := map[string]int{} // unselected tests by set of places
	for _, root := range finder.roots {
		type group struct {
			vague bool
			kind  string
		}
		groups := map[group][]unfollowedMatch{}
		for _, match := range finder.matches[root.ID] {
			call := finder.index.calls[match.call]
			for _, node := range finder.nodes(call) {
				if visible[node] {
					key := group{vague: !finder.named(root, match), kind: call.Kind}
					groups[key] = append(groups[key], match)
					break
				}
			}
		}
		keys := make([]group, 0, len(groups))
		for key := range groups {
			keys = append(keys, key)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i].kind < keys[j].kind })
		for _, key := range keys {
			matches := groups[key]
			sort.Slice(matches, func(i, j int) bool {
				if matches[i].depth != matches[j].depth {
					return matches[i].depth < matches[j].depth
				}
				return matches[i].call < matches[j].call
			})
			places, nodes := map[string]bool{}, map[string]bool{}
			for _, match := range matches {
				call := finder.index.calls[match.call]
				place := call.CallerSymbolID + "\x00" + call.File
				places[place] = true
				if key.vague {
					notePlaces[place] = true
				}
				for _, node := range finder.nodes(call) {
					nodes[node] = true
				}
			}
			sources := make([]string, 0, len(nodes))
			for node := range nodes {
				sources = append(sources, node)
			}
			sort.Strings(sources)
			set := strings.Join(sources, "\n")
			if _, ok := counted[set]; !ok {
				for node := range reachable(nodes, func(node string, visit func(string)) {
					for _, link := range reverse[node] {
						visit(link.from)
					}
					for _, link := range templates[node] {
						visit(link.from)
					}
				}) {
					if unselected[node] {
						counted[set]++
					}
				}
			}
			call := finder.index.calls[matches[0].call]
			path := UnfollowedPath{
				Symbol: root.Name, StableID: root.ID, Via: matches[0].via, Kind: key.kind,
				Reason: unfollowedReason(root, matches[0].via, call), File: call.File, Line: call.Line,
				Places: len(places), UnselectedTests: counted[set],
			}
			if key.vague {
				notes = append(notes, path)
			} else {
				paths = append(paths, path)
			}
		}
	}
	return paths, notes
}

func unfollowedReason(root graph.SymbolNode, via string, call graph.UnfollowedCall) string {
	subject := "it"
	if via != root.ID {
		subject = "its caller " + strings.TrimPrefix(via, stableIDPackagePath(via)+"::")
	}
	switch call.Kind {
	case graph.UnfollowedExternal:
		return subject + " may be called by " + call.Detail + ", which is outside this repository"
	case graph.UnfollowedReflection:
		return subject + " may be called through reflection (" + call.Detail + ")"
	case graph.UnfollowedCallback:
		return subject + " is, or registers, a callback kept in " + call.Detail + ", which is called here"
	case graph.UnfollowedGeneric:
		return subject + " may be called through the type parameter " + call.Detail + ", whose type arguments are not all known: some packages or tests did not type-check"
	default:
		return subject + " may be called from a " + call.Kind + ": " + call.Detail
	}
}

// nodes lists the attribution nodes a call is made from: the function or test
// holding it, or the functions using the variable whose initializer does.
func (finder *unfollowedFinder) nodes(call graph.UnfollowedCall) []string {
	key := call.CallerSymbolID + "\x00" + call.File
	if known, ok := finder.callers[key]; ok {
		return known
	}
	var nodes []string
	add := func(id, file string) {
		for _, symbol := range finder.symbols[id] {
			if isTestEntrySymbol(symbol) && (file == "" || path.Clean(symbol.File) == path.Clean(file)) {
				nodes = append(nodes, testAttributionNode(symbol))
				return
			}
		}
		nodes = append(nodes, id)
	}
	symbols := finder.symbols[call.CallerSymbolID]
	if len(symbols) > 0 && symbols[0].Kind != graph.KindFunction && symbols[0].Kind != graph.KindMethod {
		for user := range finder.snapshot.declarationUsers(symbols[0]) {
			add(user, "")
		}
	} else {
		add(call.CallerSymbolID, call.File)
	}
	finder.callers[key] = nodes
	return nodes
}

// reachable returns the nodes reachable from start, start included.
func reachable(start map[string]bool, neighbors func(node string, visit func(string))) map[string]bool {
	seen := make(map[string]bool, len(start))
	queue := make([]string, 0, len(start))
	visit := func(node string) {
		if !seen[node] {
			seen[node] = true
			queue = append(queue, node)
		}
	}
	for node := range start {
		visit(node)
	}
	for head := 0; head < len(queue); head++ {
		neighbors(queue[head], visit)
	}
	return seen
}

// testKey identifies a test: an in-package and an external test package may
// each declare the same stable ID.
func testKey(symbol graph.SymbolNode) string {
	return symbol.ID + "\x00" + path.Clean(symbol.File)
}
