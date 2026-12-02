package search

import (
	"fmt"
	"sort"

	"github.com/ozgurcd/gograph/internal/graph"
)

// enclosingDeclarationID returns the function or method of g whose body
// holds file:line, or "".
func enclosingDeclarationID(g *graph.Graph, file string, line int) string {
	for _, symbol := range g.Symbols {
		if symbol.File == file && (symbol.Kind == graph.KindFunction || symbol.Kind == graph.KindMethod) && symbol.Line <= line && line <= symbol.EndLine {
			return symbol.ID
		}
	}
	return ""
}

// maxDeletedEvidence bounds the former callers and tests listed per deleted
// declaration; the rest is counted.
const maxDeletedEvidence = 20

// deletedDeclarations reads, from the compared revision's graph base, the
// callers and tests of each declaration that changes reports deleted, and
// says what became of each caller in the working tree g.
func deletedDeclarations(g, base *graph.Graph, changes *ChangesResult) []DeletedDeclaration {
	changed := map[string]bool{}
	for _, change := range changes.Symbols {
		if change.Status == ChangeModified || change.Status == ChangeNew || change.Status == ChangeMoved {
			changed[change.StableID] = true
		}
	}
	current := map[string]bool{}
	for _, symbol := range g.Symbols {
		current[symbol.ID] = true
	}
	baseByPosition := map[string]graph.SymbolNode{}
	baseKind := map[string]graph.SymbolKind{}
	for _, symbol := range base.Symbols {
		baseByPosition[fmt.Sprintf("%s:%d", symbol.File, symbol.Line)] = symbol
		baseKind[symbol.ID] = symbol.Kind
	}
	baseSnapshot := NewSnapshot(base)
	var out []DeletedDeclaration
	for _, change := range changes.Symbols {
		if change.Status != ChangeDeleted || change.StableID == "" || change.Name == "_" {
			continue
		}
		deleted := DeletedDeclaration{StableID: change.StableID, File: change.File, Line: change.Line, FormerCallers: []FormerCaller{}, FormerTests: []string{}}
		if kind := baseKind[change.StableID]; (kind == graph.KindConst || kind == graph.KindVar) && (base.Build == nil || !base.Build.PreciseRequested()) {
			deleted.Note = "references to constants and variables are recorded only by a precise build (gograph build . --precise)"
		}
		seen := map[string]bool{}
		for _, result := range Callers(base, change.StableID, true, true) {
			caller := FormerCaller{Name: result.Name, File: result.File, Line: result.Line}
			if symbol, ok := baseByPosition[fmt.Sprintf("%s:%d", result.File, result.Line)]; ok {
				caller.StableID = symbol.ID
			}
			key := caller.StableID + "\x00" + caller.File
			if seen[key] {
				continue
			}
			seen[key] = true
			switch {
			case caller.StableID != "" && changed[caller.StableID]:
				caller.Now = "changed"
			case caller.StableID != "" && !current[caller.StableID]:
				caller.Now = "deleted"
			default:
				caller.Now = "unchanged"
			}
			deleted.FormerCallers = append(deleted.FormerCallers, caller)
		}
		// Constants and variables are referenced, not called: their former
		// users come from the recorded references.
		for _, use := range base.VariableUses {
			if use.SymbolID != change.StableID {
				continue
			}
			caller := FormerCaller{Name: use.Function, File: use.File, Line: use.Line, StableID: enclosingDeclarationID(base, use.File, use.Line)}
			key := caller.StableID + "\x00" + caller.Name + "\x00" + caller.File
			if seen[key] {
				continue
			}
			seen[key] = true
			switch {
			case caller.StableID != "" && changed[caller.StableID]:
				caller.Now = "changed"
			case caller.StableID != "" && !current[caller.StableID]:
				caller.Now = "deleted"
			default:
				caller.Now = "unchanged"
			}
			deleted.FormerCallers = append(deleted.FormerCallers, caller)
		}
		sort.Slice(deleted.FormerCallers, func(i, j int) bool {
			a, b := deleted.FormerCallers[i], deleted.FormerCallers[j]
			if a.File != b.File {
				return a.File < b.File
			}
			return a.Line < b.Line
		})
		if len(deleted.FormerCallers) > maxDeletedEvidence {
			deleted.FormerCallers = deleted.FormerCallers[:maxDeletedEvidence]
		}
		attribution, best := baseSnapshot.reverseTestReach(change.StableID)
		var tests []string
		listed := map[string]bool{}
		for id := range best {
			// Attribution keys tests by identity, kind, package and file; the
			// node carries the stable ID that the working tree is checked for.
			test, ok := attribution.tests[id]
			if !ok || !current[test.ID] || listed[test.ID] {
				continue
			}
			listed[test.ID] = true
			tests = append(tests, test.Name)
		}
		sort.Strings(tests)
		if len(tests) > maxDeletedEvidence {
			tests = append(tests[:maxDeletedEvidence], fmt.Sprintf("and %d more", len(tests)-maxDeletedEvidence))
		}
		if tests != nil {
			deleted.FormerTests = tests
		}
		out = append(out, deleted)
	}
	return out
}
