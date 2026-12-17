package search

import (
	"iter"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

// Prepared forms preserve MatchSymbol's exact transformations, including its
// whole-identifier and Unicode behavior. This resolver is local to one immutable
// impact-index build; it neither changes public enumeration nor retains graphs.
type preparedSymbol struct {
	original                                                graph.SymbolNode
	id, name, pkg, receiverName, fullReceiverName, receiver string
	hasReceiver                                             bool
}

type symbolQuery struct {
	raw, lower, replaced string
	parts                []string
	dotted               bool
}

func prepareSymbolQuery(query string) symbolQuery {
	q := symbolQuery{raw: query, lower: strings.ToLower(query), dotted: strings.Contains(query, ".")}
	if q.dotted {
		q.replaced = strings.ReplaceAll(q.lower, ".", "::")
		norm := strings.ReplaceAll(q.lower, "(", "")
		norm = strings.ReplaceAll(norm, ")", "")
		norm = strings.ReplaceAll(norm, "*", "")
		q.parts = strings.Split(norm, ".")
	}
	return q
}

// idContainsWholeSelector reports whether the lowercased ID contains the
// pkg::Name form of a dotted query as whole identifiers: exec.Command
// matches os/exec::Command but neither os/exec::CommandContext nor
// example.com/myexec::Command.
func idContainsWholeSelector(id, selector string) bool {
	if selector == "" {
		return false
	}
	for offset := 0; offset <= len(id)-len(selector); {
		index := strings.Index(id[offset:], selector)
		if index < 0 {
			return false
		}
		start, end := offset+index, offset+index+len(selector)
		if !identifierByteAt(id, start-1) && !identifierByteAt(id, end) {
			return true
		}
		offset = start + 1
	}
	return false
}

// identifierByteAt reports whether id[i] can continue a Go identifier;
// non-ASCII bytes count as identifier bytes so Unicode names stay whole.
func identifierByteAt(id string, i int) bool {
	if i < 0 || i >= len(id) {
		return false
	}
	c := id[i]
	return c == '_' || c >= 0x80 || ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

func prepareSymbol(s graph.SymbolNode) preparedSymbol {
	p := preparedSymbol{id: strings.ToLower(s.ID), name: strings.ToLower(s.Name), pkg: strings.ToLower(s.PackageName), hasReceiver: s.Receiver != ""}
	p.original = s
	if p.hasReceiver {
		p.receiverName = strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(s.Receiver, "*"), "(") + "." + s.Name)
		p.fullReceiverName = strings.ToLower("(" + s.Receiver + ")." + s.Name)
		p.receiver = strings.ReplaceAll(strings.ToLower(s.Receiver), "*", "")
	}
	return p
}

func (s preparedSymbol) matches(q symbolQuery) bool {
	if matched, qualified := qualifiedSymbolMatch(s.original, q.raw); qualified {
		return matched
	}
	if s.id == q.lower || s.name == q.lower {
		return true
	}
	if s.hasReceiver && (s.receiverName == q.lower || s.fullReceiverName == q.lower) {
		return true
	}
	if !q.dotted {
		return false
	}
	if idContainsWholeSelector(s.id, q.replaced) {
		return true
	}
	if len(q.parts) == 2 {
		return (s.pkg == q.parts[0] || (s.hasReceiver && s.receiver == q.parts[0])) && s.name == q.parts[1]
	}
	return len(q.parts) == 3 && s.hasReceiver && s.pkg == q.parts[0] && s.receiver == q.parts[1] && s.name == q.parts[2]
}

type symbolResolver struct {
	symbols  []graph.SymbolNode
	prepared []preparedSymbol
	// names and words index prepared by the only spellings a query without a
	// path or "::" can match: a complete name, and a whole identifier of the ID.
	names map[string][]int
	words map[string][]int
}

func newSymbolResolver(symbols []graph.SymbolNode) symbolResolver {
	r := symbolResolver{
		symbols: symbols, prepared: make([]preparedSymbol, len(symbols)),
		names: make(map[string][]int, len(symbols)), words: make(map[string][]int, len(symbols)),
	}
	add := func(index map[string][]int, key string, i int) {
		if list := index[key]; len(list) == 0 || list[len(list)-1] != i {
			index[key] = append(list, i)
		}
	}
	for i, symbol := range symbols {
		p := prepareSymbol(symbol)
		r.prepared[i] = p
		add(r.names, p.id, i)
		add(r.names, p.name, i)
		if p.hasReceiver {
			add(r.names, p.receiverName, i)
			add(r.names, p.fullReceiverName, i)
		}
		for word := range identifierWords(p.id) {
			add(r.words, word, i)
		}
	}
	return r
}

// identifierWords yields the maximal identifiers of id, using the boundaries
// of idContainsWholeSelector.
func identifierWords(id string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for start := 0; start < len(id); {
			end := start
			for identifierByteAt(id, end) {
				end++
			}
			if end > start && !yield(id[start:end]) {
				return
			}
			start = end + 1
		}
	}
}

// candidates returns lists that together hold every prepared symbol q can
// match, or false when q needs a full scan.
func (r symbolResolver) candidates(q symbolQuery) ([][]int, bool) {
	if strings.Contains(q.raw, "/") || strings.Contains(q.raw, "::") || strings.Contains(q.raw, ".go:") {
		return nil, false
	}
	lists := [][]int{r.names[q.lower]}
	if !q.dotted {
		return lists, true
	}
	// An ID containing the selector as whole identifiers holds each of its
	// words, so the rarest word bounds the search.
	var rarest []int
	found := false
	for word := range identifierWords(q.replaced) {
		if list := r.words[word]; !found || len(list) < len(rarest) {
			rarest, found = list, true
		}
	}
	if !found {
		return nil, false
	}
	return append(lists, rarest, r.names[q.parts[len(q.parts)-1]]), true
}

// unique returns the ID of the only symbol query matches.
func (r symbolResolver) unique(query string) (string, bool) {
	q := prepareSymbolQuery(query)
	index := -1
	// visit reports false once a second symbol matches.
	visit := func(i int) bool {
		if i == index || !r.prepared[i].matches(q) {
			return true
		}
		if index >= 0 {
			return false
		}
		index = i
		return true
	}
	if lists, ok := r.candidates(q); ok {
		for _, list := range lists {
			for _, i := range list {
				if !visit(i) {
					return "", false
				}
			}
		}
	} else {
		for i := range r.prepared {
			if !visit(i) {
				return "", false
			}
		}
	}
	if index < 0 {
		return "", false
	}
	return r.symbols[index].ID, true
}
