package search

import (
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
}

func newSymbolResolver(symbols []graph.SymbolNode) symbolResolver {
	r := symbolResolver{symbols: symbols, prepared: make([]preparedSymbol, len(symbols))}
	for i, symbol := range symbols {
		r.prepared[i] = prepareSymbol(symbol)
	}
	return r
}

func (r symbolResolver) unique(query string) (string, bool) {
	q := prepareSymbolQuery(query)
	index := -1
	for i, symbol := range r.prepared {
		if symbol.matches(q) {
			if index >= 0 {
				return "", false
			}
			index = i
		}
	}
	if index < 0 {
		return "", false
	}
	return r.symbols[index].ID, true
}
