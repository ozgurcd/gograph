package parser

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/printer"
	"go/scanner"
	"go/token"

	"github.com/ozgurcd/gograph/internal/graph"
)

// declarationDigest ignores position/formatting changes but retains tokens and
// literal values. Comments are not executable declarations; their edits remain
// visible in ChangedFiles without falsely marking every function as modified.
func declarationDigest(fset *token.FileSet, node ast.Node) string {
	var source bytes.Buffer
	if err := printer.Fprint(&source, fset, node); err != nil {
		return ""
	}
	set := token.NewFileSet()
	file := set.AddFile("declaration", -1, source.Len())
	var scan scanner.Scanner
	scan.Init(file, source.Bytes(), nil, 0)
	var tokens bytes.Buffer
	type lexeme struct {
		tok     token.Token
		literal string
	}
	var lexemes []lexeme
	for {
		_, tok, lit := scan.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.ILLEGAL {
			return ""
		}
		// Explicit and automatically inserted semicolons have identical meaning.
		if tok == token.SEMICOLON {
			lit = ";"
		}
		lexemes = append(lexemes, lexeme{tok, lit})
	}
	for i, item := range lexemes {
		// Go permits omitting a semicolon immediately before ')' or '}'.
		if item.tok == token.SEMICOLON && i+1 < len(lexemes) && (lexemes[i+1].tok == token.RBRACE || lexemes[i+1].tok == token.RPAREN) {
			continue
		}
		fmt.Fprintf(&tokens, "%d:%q;", item.tok, item.literal)
	}
	return graph.SourceDigest(tokens.Bytes())
}

// constDeclarationDigest fingerprints one constant spec of a group. A spec
// with no type and no values repeats the previous spec's type and values, and
// a value that mentions iota depends on the spec's index. Those inputs are
// part of the digest; unrelated siblings are not, so adding or editing another
// constant in the same group leaves this constant's digest unchanged.
func constDeclarationDigest(fset *token.FileSet, spec, previous *ast.ValueSpec, iota int) string {
	own := declarationDigest(fset, spec)
	if own == "" {
		return ""
	}
	parts := "spec:" + own
	source := spec
	if len(spec.Values) == 0 && spec.Type == nil && previous != nil {
		repeated := declarationDigest(fset, previous)
		if repeated == "" {
			return ""
		}
		parts += ";repeats:" + repeated
		source = previous
	}
	if valuesUseIota(source.Values) {
		parts += fmt.Sprintf(";iota:%d", iota)
	}
	return graph.SourceDigest([]byte(parts))
}

func valuesUseIota(values []ast.Expr) bool {
	found := false
	for _, value := range values {
		ast.Inspect(value, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok && ident.Name == "iota" {
				found = true
			}
			return !found
		})
	}
	return found
}
