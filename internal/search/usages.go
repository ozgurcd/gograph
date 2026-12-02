package search

import (
	"path/filepath"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

// WithoutTestFiles drops results located in test files (the --no-tests
// filter for commands whose search has no test switch of its own).
func WithoutTestFiles(results []Result) []Result {
	kept := results[:0:0]
	for _, result := range results {
		if !isTestFile(result.File) {
			kept = append(kept, result)
		}
	}
	return kept
}

// Usages finds every place a named type is referenced in the codebase:
// function/method parameter types, return types, struct fields, and interface
// method signatures. Case-insensitive. Run before changing an interface or
// type — the results show the full blast radius beyond just the implementers.
func Usages(g *graph.Graph, typeName string) []Result {
	if target, ok := qualifiedTarget(g, typeName); ok {
		if target.Kind == graph.KindStruct || target.Kind == graph.KindInterface || target.Kind == graph.KindType {
			return []Result{{Kind: "limit", Name: target.Name, File: target.File, Line: target.Line,
				Detail: "usages file-selector limit: type-reference records contain lexical type spellings, not declaration identities; use the documented type-name query and inspect its heuristic results. File-qualified variables and constants remain supported."}}
		}
		typeName = target.ID
	} else if rows, isField := fieldUsages(g, typeName); isField {
		return rows
	}
	nl := strings.ToLower(typeName)
	var results []Result
	for _, use := range g.VariableUses {
		if !strings.EqualFold(typeName, use.Name) && !strings.EqualFold(typeName, use.PackageName+"."+use.Name) && !strings.EqualFold(typeName, use.SymbolID) {
			continue
		}
		kind := "variable"
		for _, symbol := range g.Symbols {
			if symbol.ID == use.SymbolID && symbol.Kind == graph.KindConst {
				kind = string(symbol.Kind)
				break
			}
		}
		results = append(results, Result{Kind: kind, Name: use.SymbolID,
			File: use.File, Line: use.Line, Detail: "referenced in " + use.Function, Score: 10})
	}

	parts := strings.Split(nl, ".")
	hasDot := len(parts) == 2
	originalParts := strings.Split(strings.TrimSpace(typeName), ".")

	// A variable or constant with no same-named type is referenced, not
	// spelled in signatures: matching signatures would only find parameter
	// names (errUnavailable bool for ErrUnavailable).
	base := originalParts[len(originalParts)-1]
	isType, isValue, exactType := false, false, false
	for _, sym := range g.Symbols {
		if !strings.EqualFold(sym.Name, base) {
			continue
		}
		switch sym.Kind {
		case graph.KindStruct, graph.KindInterface, graph.KindType:
			isType = true
			exactType = exactType || sym.Name == base
		case graph.KindVar, graph.KindConst:
			isValue = true
		}
	}
	if isValue && !isType {
		sortResults(results)
		return results
	}
	// Go identifiers are case-sensitive: when a type has exactly this
	// spelling, a differently cased word (a parameter named config for type
	// Config) is not a use of it.
	matchType := func(text, lowerTarget string) bool {
		if !exactType {
			return containsTypeName(strings.ToLower(text), lowerTarget)
		}
		target := base
		if strings.Contains(lowerTarget, ".") && len(originalParts) == 2 {
			target = originalParts[0] + "." + originalParts[1]
		}
		return containsTypeName(text, target)
	}

	for _, sym := range g.Symbols {
		targetType := nl
		if hasDot {
			if strings.ToLower(sym.PackageName) == parts[0] {
				targetType = parts[1]
			} else {
				targetType = parts[0] + "." + parts[1]
			}
		}

		switch sym.Kind {
		case graph.KindFunction, graph.KindMethod:
			if sym.Signature == "" {
				continue
			}
			if !matchType(sym.Signature, targetType) {
				continue
			}
			// Skip the definition of the type itself if it appears in its own sig.
			if strings.EqualFold(sym.Name, typeName) {
				continue
			}
			detail := classifySignatureUsage(sym.Signature, typeName)
			results = append(results, Result{
				Kind:   string(sym.Kind),
				Name:   sym.ID,
				File:   sym.File,
				Line:   sym.Line,
				Detail: detail,
				Score:  10,
			})

		case graph.KindStruct:
			for _, field := range sym.StructFields {
				if matchType(field.Type, targetType) {
					results = append(results, Result{
						Kind:   "field",
						Name:   sym.Name + "." + field.Name,
						File:   sym.File,
						Line:   sym.Line,
						Detail: "field type: " + field.Type,
						Score:  10,
					})
				}
			}

		case graph.KindInterface:
			for methodName, methodSig := range sym.InterfaceMethods {
				if matchType(methodSig, targetType) {
					results = append(results, Result{
						Kind:   "iface_method",
						Name:   sym.Name + "." + methodName,
						File:   sym.File,
						Line:   sym.Line,
						Detail: "interface method: " + methodSig,
						Score:  10,
					})
				}
			}
		}
	}

	// Composite construction is a type usage too. Keep the focused literals
	// command, but merge its rows here so a broad usages query does not omit
	// dependency-injection/config structs initialized as Foo{...}.
	results = append(results, Literals(g, typeName)...)
	results = append(results, typeRefUsages(g, typeName)...)

	sortResults(results)
	return results
}

// typeRefUsages lists type assertions and type switch cases that spell
// typeName (T, or pkg.T; a bare T also matches another package's pkg.T).
func typeRefUsages(g *graph.Graph, typeName string) []Result {
	nl := strings.ToLower(typeName)
	parts := strings.Split(nl, ".")
	var results []Result
	for _, ref := range g.TypeRefs {
		refType := strings.ToLower(ref.TypeName)
		matched := refType == nl
		if !matched && len(parts) == 2 && refType == parts[1] {
			matched = strings.EqualFold(filepath.Base(filepath.Dir(ref.File)), parts[0])
		}
		if !matched && len(parts) == 1 {
			if dot := strings.LastIndex(refType, "."); dot >= 0 && refType[dot+1:] == nl {
				matched = true
			}
		}
		if !matched {
			continue
		}
		label := "type assertion"
		if ref.Context == "type_switch" {
			label = "type switch case"
		}
		results = append(results, Result{
			Kind:   ref.Context,
			Name:   ref.TypeName,
			File:   ref.File,
			Line:   ref.Line,
			Detail: label + " in " + ref.Function,
			Score:  10,
		})
	}
	return results
}

// containsTypeName reports whether s contains typeName as a standalone type
// identifier — not as a substring of a longer identifier like TypeNameImpl.
func containsTypeName(s, typeName string) bool {
	for len(s) >= len(typeName) {
		idx := strings.Index(s, typeName)
		if idx < 0 {
			return false
		}
		end := idx + len(typeName)
		okBefore := idx == 0 || !isIdentRune(s[idx-1])
		okAfter := end >= len(s) || !isIdentRune(s[end])
		if okBefore && okAfter {
			return true
		}
		s = s[idx+1:]
	}
	return false
}

func isIdentRune(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// classifySignatureUsage returns a human-readable label describing where
// typeName appears within a function signature string.
func classifySignatureUsage(sig, typeName string) string {
	nl := strings.ToLower(typeName)

	// Find the opening paren of the parameter list. For methods the signature
	// is "func (Recv).Name(params) returns"; for functions "func Name(params)".
	// We want the paren that opens the named parameter list, not the receiver.
	// Strategy: find the last '(' before we start counting returns.
	paramStart := strings.LastIndex(sig[:max(strings.Index(sig, ")")+1, 1)], "(")

	inParams := false
	inReturn := false

	if paramStart >= 0 {
		// Find the matching closing paren at the same depth.
		depth := 0
		paramEnd := -1
		for i := paramStart; i < len(sig); i++ {
			if sig[i] == '(' {
				depth++
			} else if sig[i] == ')' {
				depth--
				if depth == 0 {
					paramEnd = i
					break
				}
			}
		}
		if paramEnd >= 0 {
			paramsPart := strings.ToLower(sig[paramStart : paramEnd+1])
			returnPart := strings.ToLower(sig[paramEnd+1:])
			inParams = containsTypeName(paramsPart, nl)
			inReturn = containsTypeName(returnPart, nl)
		}
	}

	switch {
	case inParams && inReturn:
		return "param and return type"
	case inParams:
		return "param type"
	case inReturn:
		return "return type"
	default:
		return "in signature: " + sig
	}
}
