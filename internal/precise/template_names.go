package precise

import (
	"go/token"
	"go/types"
	"regexp"
	"sort"
	"strings"
	"text/template/parse"
)

// maxTemplateTypes bounds the types one template's data is followed through.
const maxTemplateTypes = 3000

var templateFieldName = regexp.MustCompile(`\.(\p{Lu}[\p{L}\p{Nd}_]*)`)

// templateNames returns the exported field and method names a template text
// uses. Text that does not parse (a piece of a longer one) is searched for
// names inside its actions.
func templateNames(text string, delims [2]string) []string {
	left, right := delims[0], delims[1]
	if left == "" {
		left = "{{"
	}
	if right == "" {
		right = "}}"
	}
	if !strings.Contains(text, left) {
		return nil
	}
	names := map[string]bool{}
	tree := parse.New("template")
	tree.Mode = parse.SkipFuncCheck
	set := map[string]*parse.Tree{}
	if _, err := tree.Parse(text, left, right, set); err == nil {
		if tree.Root != nil {
			collectTemplateNames(tree.Root, names)
		}
		for _, defined := range set {
			if defined.Root != nil {
				collectTemplateNames(defined.Root, names)
			}
		}
	} else {
		for _, piece := range strings.Split(text, left)[1:] {
			action, _, _ := strings.Cut(piece, right)
			for _, match := range templateFieldName.FindAllStringSubmatch(action, -1) {
				names[match[1]] = true
			}
		}
	}
	return sortedNames(names)
}

func sortedNames(names map[string]bool) []string {
	sorted := make([]string, 0, len(names))
	for name := range names {
		if token.IsExported(name) {
			sorted = append(sorted, name)
		}
	}
	sort.Strings(sorted)
	return sorted
}

func collectTemplateNames(node parse.Node, names map[string]bool) {
	add := func(idents []string) {
		for _, ident := range idents {
			names[ident] = true
		}
	}
	pipe := func(node *parse.PipeNode) {
		if node != nil {
			collectTemplateNames(node, names)
		}
	}
	list := func(node *parse.ListNode) {
		if node != nil {
			collectTemplateNames(node, names)
		}
	}
	switch node := node.(type) {
	case *parse.ListNode:
		for _, child := range node.Nodes {
			collectTemplateNames(child, names)
		}
	case *parse.ActionNode:
		pipe(node.Pipe)
	case *parse.PipeNode:
		for _, command := range node.Cmds {
			for _, argument := range command.Args {
				collectTemplateNames(argument, names)
			}
		}
	case *parse.IfNode:
		pipe(node.Pipe)
		list(node.List)
		list(node.ElseList)
	case *parse.RangeNode:
		pipe(node.Pipe)
		list(node.List)
		list(node.ElseList)
	case *parse.WithNode:
		pipe(node.Pipe)
		list(node.List)
		list(node.ElseList)
	case *parse.TemplateNode:
		pipe(node.Pipe)
	case *parse.ChainNode:
		collectTemplateNames(node.Node, names)
		add(node.Field)
	case *parse.FieldNode:
		add(node.Ident)
	case *parse.VariableNode:
		add(node.Ident[1:])
	}
}

// templateTypes finds the methods a template can call on its data.
type templateTypes struct {
	symbols map[string]bool // graph symbol IDs
	named   []*types.Named  // repository types that may implement an interface
	// fieldTypes and resultTypes return the types held by an interface-typed
	// field or method result; nil when only declared types are known.
	fieldTypes  func(*types.Var) ([]types.Type, bool)
	resultTypes func(*types.Func) ([]types.Type, bool)
}

type templateMethods struct {
	targets  map[string]bool // stable IDs of repository methods
	matched  map[string]bool // names found on some type
	complete bool            // no value of unknown type was met
}

// methods follows names (or, when names is nil, every exported field and
// method) from the start types through fields, method results and elements.
// Which value a name applies to is not tracked, so a name matches on every
// type reached: the result may name too much, not too little.
func (lookup *templateTypes) methods(start []types.Type, names []string) templateMethods {
	found := templateMethods{targets: map[string]bool{}, matched: map[string]bool{}, complete: true}
	seen := map[types.Type]bool{}
	var queue []types.Type
	push := func(t types.Type) {
		if t == nil || seen[t] {
			return
		}
		if len(seen) >= maxTemplateTypes {
			found.complete = false
			return
		}
		seen[t] = true
		queue = append(queue, t)
	}
	pushAll := func(all []types.Type, complete bool) {
		found.complete = found.complete && complete
		for _, t := range all {
			push(t)
		}
	}
	useMethod := func(name string, method *types.Func) {
		found.matched[name] = true
		if id := typesFunctionSymbolID(method.Origin()); lookup.symbols[id] {
			found.targets[id] = true
		}
		signature := method.Type().(*types.Signature)
		if signature.Results().Len() == 0 {
			return
		}
		result := signature.Results().At(0).Type()
		if isEmptyInterface(result) {
			if lookup.resultTypes == nil {
				found.complete = false
				return
			}
			pushAll(lookup.resultTypes(method))
			return
		}
		push(result)
	}
	useField := func(name string, field *types.Var) {
		found.matched[name] = true
		if isInterfaceType(field.Type()) {
			if lookup.fieldTypes != nil {
				held, complete := lookup.fieldTypes(field.Origin())
				pushAll(held, complete || !isEmptyInterface(field.Type()))
			} else if isEmptyInterface(field.Type()) {
				found.complete = false
			}
		}
		push(field.Type())
	}
	for _, t := range start {
		push(t)
	}
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		if names == nil && !lookup.declared(t) {
			if _, isNamed := types.Unalias(t).(*types.Named); isNamed {
				continue // a library type calls no repository method
			}
		}
		if names == nil {
			lookup.everyMember(t, useField, useMethod)
		}
		for _, name := range names {
			object, _, _ := types.LookupFieldOrMethod(t, true, nil, name)
			switch member := object.(type) {
			case *types.Func:
				useMethod(name, member)
			case *types.Var:
				useField(name, member)
			}
		}
		if isInterfaceType(t) && !isEmptyInterface(t) {
			for _, implementation := range lookup.implementers(t.Underlying().(*types.Interface)) {
				push(implementation)
			}
		}
		switch container := t.Underlying().(type) {
		case *types.Pointer:
			push(container.Elem())
		case *types.Slice:
			push(container.Elem())
		case *types.Array:
			push(container.Elem())
		case *types.Chan:
			push(container.Elem())
		case *types.Map:
			push(container.Key())
			push(container.Elem())
		case *types.Signature:
			if container.Results().Len() > 0 {
				push(container.Results().At(0).Type())
			}
			if container.Params().Len() == 1 {
				if yield, ok := container.Params().At(0).Type().Underlying().(*types.Signature); ok {
					for i := range yield.Params().Len() {
						push(yield.Params().At(i).Type())
					}
				}
			}
		}
	}
	return found
}

func isEmptyInterface(t types.Type) bool {
	contract, ok := t.Underlying().(*types.Interface)
	return ok && contract.NumMethods() == 0
}

// declared reports whether t is a named type of the repository.
func (lookup *templateTypes) declared(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	return ok && lookup.symbols[typeObjectID(named.Origin().Obj())]
}

func (lookup *templateTypes) everyMember(t types.Type, useField func(string, *types.Var), useMethod func(string, *types.Func)) {
	receiver := t
	if _, ok := t.Underlying().(*types.Pointer); !ok && !isInterfaceType(t) {
		receiver = types.NewPointer(t)
	}
	methods := types.NewMethodSet(receiver)
	for i := range methods.Len() {
		if method, ok := methods.At(i).Obj().(*types.Func); ok && method.Exported() {
			useMethod(method.Name(), method)
		}
	}
	if structure, ok := t.Underlying().(*types.Struct); ok {
		for i := range structure.NumFields() {
			if field := structure.Field(i); field.Exported() {
				useField(field.Name(), field)
			}
		}
	}
}

func (lookup *templateTypes) implementers(contract *types.Interface) []types.Type {
	var out []types.Type
	for _, named := range lookup.named {
		if pointer := types.NewPointer(named); types.Implements(pointer, contract) {
			out = append(out, pointer)
		}
	}
	return out
}

// repositoryTypeIDs lists the named types t is built from, so the data types
// found in production code can be found again among the test packages.
func repositoryTypeIDs(all []types.Type) []string {
	ids := map[string]bool{}
	seen := map[types.Type]bool{}
	var visit func(types.Type)
	visit = func(t types.Type) {
		t = types.Unalias(t)
		if seen[t] {
			return
		}
		seen[t] = true
		switch value := t.(type) {
		case *types.Named:
			if id := typeObjectID(value.Origin().Obj()); id != "" {
				ids[id] = true
			}
		case *types.Pointer:
			visit(value.Elem())
		case *types.Slice:
			visit(value.Elem())
		case *types.Array:
			visit(value.Elem())
		case *types.Map:
			visit(value.Elem())
		case *types.Struct:
			for i := range value.NumFields() {
				visit(value.Field(i).Type())
			}
		}
	}
	for _, t := range all {
		visit(t)
	}
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)
	return sorted
}
