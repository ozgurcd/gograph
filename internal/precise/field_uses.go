package precise

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"sort"

	"github.com/ozgurcd/gograph/internal/graph"
	"golang.org/x/tools/go/packages"
)

// fieldUses collects every type-checked struct-field selector and keyed
// composite-literal element in the graph's selected files. It replaces any
// previous field uses, because precise enrichment recomputes them each run.
type fieldUses struct {
	files *sourceFiles
	uses  []graph.FieldUse
	aside *setAside[graph.FieldUse] // further ones, or nil
	done  map[string]bool           // files; a test variant holds those of its package again
}

func (fields *fieldUses) add(pkg *packages.Package) {
	if pkg.TypesInfo == nil || pkg.Fset == nil {
		return
	}
	seen := make(map[graph.FieldUse]bool)
	add := func(use graph.FieldUse) {
		if use.TypeName != "" && !seen[use] {
			seen[use] = true
			fields.uses = append(fields.uses, use)
		}
	}
	for _, file := range pkg.Syntax {
		rel, selected := fields.files.resolvedPath(pkg, file)
		if !selected || fields.done[rel] {
			continue
		}
		if fields.done == nil {
			fields.done = map[string]bool{}
		}
		fields.done[rel] = true
		for _, declaration := range file.Decls {
			function := ""
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				function = fn.Name.Name
				if fn.Recv != nil && len(fn.Recv.List) > 0 {
					function = "(" + types.ExprString(fn.Recv.List[0].Type) + ")." + function
				}
			}
			collectDeclarationFieldUses(pkg, declaration, rel, function, add)
		}
	}
}

// setAside moves the uses found so far to a temporary file.
func (fields *fieldUses) setAside() {
	fields.aside = setAsideRecords(fields.uses, true)
	fields.uses = nil
}

func (fields *fieldUses) close() {
	fields.aside.close()
}

func (fields *fieldUses) apply(g *graph.Graph) error {
	uses := fields.uses
	if fields.aside != nil {
		uses = slices.Grow(uses, fields.aside.count)
		var err error
		for use := range fields.aside.each(&err) {
			uses = append(uses, use)
		}
		if err != nil {
			return err
		}
	}
	sort.Slice(uses, func(i, j int) bool {
		left, right := uses[i], uses[j]
		if left.File != right.File {
			return left.File < right.File
		}
		if left.Line != right.Line {
			return left.Line < right.Line
		}
		if left.Column != right.Column {
			return left.Column < right.Column
		}
		return left.Access < right.Access
	})
	g.FieldUses = slices.Clip(uses)
	return nil
}

func collectDeclarationFieldUses(pkg *packages.Package, declaration ast.Decl, file, function string, add func(graph.FieldUse)) {
	access := make(map[*ast.SelectorExpr]string)
	position := func(pos token.Pos) (int, int) {
		p := pkg.Fset.Position(pos)
		return p.Line, p.Column
	}
	ast.Inspect(declaration, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				if selector, ok := ast.Unparen(lhs).(*ast.SelectorExpr); ok {
					access[selector] = "write"
				}
			}
		case *ast.IncDecStmt:
			if selector, ok := ast.Unparen(n.X).(*ast.SelectorExpr); ok {
				access[selector] = "write"
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				if selector, ok := ast.Unparen(n.X).(*ast.SelectorExpr); ok {
					access[selector] = "address"
				}
			}
		case *ast.CompositeLit:
			structType, owner, ownerPackage := compositeStruct(pkg.TypesInfo.TypeOf(n))
			if structType == nil {
				return true
			}
			for _, element := range n.Elts {
				pair, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := pair.Key.(*ast.Ident)
				if !ok {
					continue
				}
				for index := 0; index < structType.NumFields(); index++ {
					if structType.Field(index).Name() == key.Name {
						line, column := position(key.Pos())
						add(graph.FieldUse{TypeName: owner, Package: ownerPackage, Field: key.Name, Access: "literal", Function: function, File: file, Line: line, Column: column})
						break
					}
				}
			}
		case *ast.SelectorExpr:
			selection := pkg.TypesInfo.Selections[n]
			if selection == nil || selection.Kind() != types.FieldVal {
				return true
			}
			owner, ownerPackage := fieldOwner(selection.Recv(), selection.Index())
			kind := access[n]
			if kind == "" {
				kind = "read"
			}
			line, column := position(n.Sel.Pos())
			add(graph.FieldUse{TypeName: owner, Package: ownerPackage, Field: n.Sel.Name, Access: kind, Function: function, File: file, Line: line, Column: column})
		}
		return true
	})
}

// fieldOwner follows a field selection's embedding path and names the struct
// type that declares the selected field.
func fieldOwner(receiver types.Type, path []int) (string, string) {
	current := receiver
	for step, index := range path {
		current = types.Unalias(current)
		if pointer, ok := current.(*types.Pointer); ok {
			current = types.Unalias(pointer.Elem())
		}
		structType, ok := current.Underlying().(*types.Struct)
		if !ok || index >= structType.NumFields() {
			return "", ""
		}
		if step == len(path)-1 {
			return namedTypeIdentity(current)
		}
		current = structType.Field(index).Type()
	}
	return "", ""
}

func compositeStruct(value types.Type) (*types.Struct, string, string) {
	if value == nil {
		return nil, "", ""
	}
	value = types.Unalias(value)
	if pointer, ok := value.(*types.Pointer); ok {
		value = types.Unalias(pointer.Elem())
	}
	structType, ok := value.Underlying().(*types.Struct)
	if !ok {
		return nil, "", ""
	}
	name, path := namedTypeIdentity(value)
	return structType, name, path
}

func namedTypeIdentity(value types.Type) (string, string) {
	named, ok := value.(*types.Named)
	if !ok || named.Obj() == nil {
		return "", ""
	}
	object := named.Origin().Obj()
	if object.Pkg() == nil {
		return object.Name(), ""
	}
	return object.Name(), object.Pkg().Path()
}
