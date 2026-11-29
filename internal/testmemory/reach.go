package testmemory

import (
	"fmt"
	"go/ast"
	goparser "go/parser"
	"go/token"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
)

// Reason is one call in a package's import closure whose input the key cannot
// see: environment read through a computed name, a started process, or a
// database or network connection.
type Reason struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Callee string `json:"callee"`
	// Function is the symbol ID of the enclosing function; empty for a
	// package initializer.
	Function string `json:"function,omitempty"`
	// Service marks a database or network connection; otherwise the call
	// reads environment or starts a process.
	Service bool `json:"service,omitempty"`
	// Column is the call's column, when the graph records it.
	Column int `json:"column,omitempty"`
}

func (r Reason) String() string { return fmt.Sprintf("%s:%d calls %s", r.File, r.Line, r.Callee) }

// Package is the key of one package's tests and which of them it covers.
type Package struct {
	// Key is the input key every remembered test of the package is stored
	// under.
	Key string
	// Reasons lists every call in the closure whose input the key cannot see,
	// sorted by file and line; empty with TrustEnv.
	Reasons []Reason
	// Blocked, when set, explains why no test of the package is remembered
	// although the key exists: the calls run for every test (a package
	// initializer or TestMain reaches them) or the graph cannot attribute
	// them to tests.
	Blocked string

	tainted map[string]bool     // symbol IDs that may reach a reason
	tests   map[string][]string // test name -> its symbol IDs
}

// Remembers reports whether test's results may be remembered under Key: the
// test reaches none of Reasons through any call the graph records.
func (p *Package) Remembers(test string) bool {
	if p == nil || p.Key == "" {
		return false
	}
	if len(p.Reasons) == 0 {
		return true
	}
	if p.Blocked != "" {
		return false
	}
	ids := p.tests[test]
	if len(ids) == 0 {
		return false
	}
	for _, id := range ids {
		if p.tainted[id] {
			return false
		}
	}
	return true
}

// Remembered counts the given tests that Remembers accepts.
func (p *Package) Remembered(tests []string) int {
	n := 0
	for _, test := range tests {
		if p.Remembers(test) {
			n++
		}
	}
	return n
}

// Explain describes Reasons in one line: their count and the first few.
func (p *Package) Explain(limit int) string {
	if len(p.Reasons) == 0 {
		return ""
	}
	shown := p.Reasons
	if limit > 0 && len(shown) > limit {
		shown = shown[:limit]
	}
	parts := make([]string, 0, len(shown))
	for _, r := range shown {
		parts = append(parts, r.String())
	}
	text := fmt.Sprintf("%d call(s) the key cannot see: %s", len(p.Reasons), strings.Join(parts, "; "))
	if len(shown) < len(p.Reasons) {
		text += fmt.Sprintf("; and %d more", len(p.Reasons)-len(shown))
	}
	return text
}

// reasons returns every call in the closure whose input the key cannot see.
func (m *Memory) reasons(inClosure map[string]bool) []Reason {
	named := map[string]bool{}
	for _, read := range m.g.EnvReads {
		named[fmt.Sprintf("%s:%d", read.File, read.Line)] = true
	}
	seen := map[string]bool{}
	var out []Reason
	for _, call := range m.g.Calls {
		if !inClosure[path.Dir(filepath.ToSlash(call.File))] {
			continue
		}
		service := externalServiceAccessors[call.CalleeRaw]
		unnamed := unnamedEnvAccessors[call.CalleeRaw] || (namedEnvAccessors[call.CalleeRaw] && !named[fmt.Sprintf("%s:%d", call.File, call.Line)])
		if !service && !unnamed {
			continue
		}
		r := Reason{File: call.File, Line: call.Line, Callee: call.CalleeRaw, Function: call.CallerSymbolID, Service: service, Column: call.Column}
		id := fmt.Sprintf("%s:%d:%s:%s", r.File, r.Line, r.Callee, r.Function)
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Callee != b.Callee {
			return a.Callee < b.Callee
		}
		return a.Function < b.Function
	})
	return out
}

// reachIndex holds the graph relations per-test attribution walks; built once
// per Memory.
type reachIndex struct {
	symbols       map[string]*graph.SymbolNode
	dirOf         map[string]string     // symbol ID -> package dir
	byFunction    map[string]string     // dir + "\x00" + ID suffix -> symbol ID
	callers       map[string][]string   // callee symbol ID -> caller symbol IDs
	methods       map[string][]string   // type name -> method symbol IDs
	tokens        map[string][]string   // function symbol ID -> identifiers of its signature
	containers    map[string][]string   // type name -> types embedding it or holding it in a field
	literals      map[string][]string   // type name -> functions constructing it
	fieldUses     map[string][]string   // type name -> functions using its fields
	varUses       map[string][]string   // variable symbol ID -> functions using it
	initCalls     map[string][]initCall // package dir -> calls outside any function declaration
	methodsByName map[string][]string   // dir + "\x00" + method name -> method symbol IDs
}

// initCall is a call outside any function declaration: in a package-level
// initializer, or in a function literal a package variable holds.
type initCall struct {
	callee       string
	file         string
	line, column int
}

// perTestCapable reports whether the graph resolves calls well enough to
// attribute reasons to tests: precise call targets and typed test calls.
func (m *Memory) perTestCapable() bool {
	b := m.g.Build
	return b != nil && b.EffectivePrecision() == graph.PrecisionPrecise && b.EffectiveTestCallResolution() == graph.TestCallResolutionTyped
}

func receiverType(receiver string) string {
	t := strings.TrimLeft(receiver, "*")
	if i := strings.Index(t, "["); i >= 0 {
		t = t[:i]
	}
	return t
}

// localQualifiers returns the names a type expression may qualify a
// repository type with: every repository package name and every import
// alias of a repository package.
func localQualifiers(g *graph.Graph) map[string]bool {
	local := map[string]bool{}
	paths := map[string]bool{}
	for _, s := range g.Symbols {
		if s.PackageName != "" {
			local[s.PackageName] = true
		}
		if pkg, _, ok := strings.Cut(s.ID, "::"); ok {
			paths[pkg] = true
		}
	}
	for _, imp := range g.Imports {
		if imp.Alias != "" && paths[imp.ImportPath] {
			local[imp.Alias] = true
		}
	}
	return local
}

// typeTokens returns the identifiers of a type expression that may name a
// repository type: unqualified names, and names qualified by a repository
// package. testing.T or context.Context name no repository type, so a
// repository type T or Context does not match them.
func typeTokens(text string, local map[string]bool) []string {
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return r != '_' && r != '.' && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r < 0x80
	})
	var out []string
	for _, field := range fields {
		qualifier, name, qualified := strings.Cut(strings.Trim(field, "."), ".")
		if !qualified {
			if qualifier != "" {
				out = append(out, qualifier)
			}
			continue
		}
		if local[qualifier] {
			out = append(out, name[strings.LastIndex(name, ".")+1:])
		}
	}
	return out
}

func (m *Memory) reach() *reachIndex {
	if m.index != nil {
		return m.index
	}
	x := &reachIndex{
		symbols: map[string]*graph.SymbolNode{}, dirOf: map[string]string{}, byFunction: map[string]string{},
		callers: map[string][]string{}, methods: map[string][]string{}, tokens: map[string][]string{},
		containers: map[string][]string{}, literals: map[string][]string{}, fieldUses: map[string][]string{},
		varUses: map[string][]string{}, initCalls: map[string][]initCall{},
		methodsByName: map[string][]string{},
	}
	local := localQualifiers(m.g)
	for i := range m.g.Symbols {
		s := &m.g.Symbols[i]
		x.symbols[s.ID] = s
		dir := path.Dir(filepath.ToSlash(s.File))
		x.dirOf[s.ID] = dir
		if _, suffix, ok := strings.Cut(s.ID, "::"); ok {
			x.byFunction[dir+"\x00"+suffix] = s.ID
		}
		switch s.Kind {
		case graph.KindMethod:
			t := receiverType(s.Receiver)
			x.methods[t] = append(x.methods[t], s.ID)
			x.methodsByName[dir+"\x00"+s.Name] = append(x.methodsByName[dir+"\x00"+s.Name], s.ID)
			x.tokens[s.ID] = typeTokens(s.Signature, local)
		case graph.KindFunction:
			x.tokens[s.ID] = typeTokens(s.Signature, local)
		case graph.KindStruct:
			for _, embedded := range s.EmbeddedStructs {
				for _, name := range typeTokens(embedded, local) {
					x.containers[name] = append(x.containers[name], s.Name)
				}
			}
			for _, field := range s.StructFields {
				for _, name := range typeTokens(field.Type, local) {
					x.containers[name] = append(x.containers[name], s.Name)
				}
			}
		}
	}
	// Graph records name the enclosing function as declared: a method by its
	// bare name, so it stands for every method of that name in the package.
	functions := func(file, name string) []string {
		dir := path.Dir(filepath.ToSlash(file))
		ids := append([]string(nil), x.methodsByName[dir+"\x00"+name]...)
		if id := x.byFunction[dir+"\x00"+name]; id != "" {
			ids = append(ids, id)
		}
		return ids
	}
	for _, call := range m.g.Calls {
		if call.CalleeSymbolID == "" {
			continue
		}
		if call.CallerSymbolID == "" {
			dir := path.Dir(filepath.ToSlash(call.File))
			x.initCalls[dir] = append(x.initCalls[dir], initCall{callee: call.CalleeSymbolID, file: call.File, line: call.Line, column: call.Column})
			continue
		}
		x.callers[call.CalleeSymbolID] = append(x.callers[call.CalleeSymbolID], call.CallerSymbolID)
	}
	for _, edge := range m.g.Literals {
		x.literals[edge.TypeName] = append(x.literals[edge.TypeName], functions(edge.File, edge.Function)...)
	}
	for _, use := range m.g.FieldUses {
		x.fieldUses[use.TypeName] = append(x.fieldUses[use.TypeName], functions(use.File, use.Function)...)
	}
	for _, use := range m.g.VariableUses {
		x.varUses[use.SymbolID] = append(x.varUses[use.SymbolID], functions(use.File, use.Function)...)
	}
	m.index = x
	return x
}

// packageVars returns, for the Go files of dir, each package-level variable's
// symbol ID with the identifiers its type and initializer mention; such
// references run before any test and are not recorded as calls.
func (m *Memory) packageVars(dir string) (map[string][]string, error) {
	if cached, ok := m.vars[dir]; ok {
		return cached, nil
	}
	x := m.reach()
	vars := map[string][]string{}
	var held []heldLiteral
	fset := token.NewFileSet()
	for _, file := range m.filesByDir[dir] {
		parsed, err := goparser.ParseFile(fset, filepath.Join(m.root, filepath.FromSlash(file)), nil, goparser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", file, err)
		}
		for _, decl := range parsed.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				value := spec.(*ast.ValueSpec)
				var names []string
				collect := func(n ast.Node) bool {
					if id, ok := n.(*ast.Ident); ok {
						names = append(names, id.Name)
					}
					return true
				}
				if value.Type != nil {
					ast.Inspect(value.Type, collect)
				}
				for _, v := range value.Values {
					ast.Inspect(v, collect)
				}
				ids := make([]string, len(value.Names))
				for i, name := range value.Names {
					id := ""
					if pkgID := m.symbolPackage(dir); pkgID != "" {
						id = pkgID + "::" + name.Name
					}
					if id == "" || x.symbols[id] == nil {
						// A variable the graph does not hold (blank, or in an
						// external test package) is keyed by position.
						id = fmt.Sprintf("%s:%s", file, name.Name)
					}
					ids[i] = id
					vars[id] = append(vars[id], names...)
				}
				for i, v := range value.Values {
					holders := ids
					if len(value.Values) == len(ids) {
						holders = ids[i : i+1]
					}
					for _, lit := range heldLiterals(v) {
						start, end := fset.Position(lit.Pos()), fset.Position(lit.End())
						for _, id := range holders {
							held = append(held, heldLiteral{
								variable: id, file: file,
								startLine: start.Line, startColumn: start.Column,
								endLine: end.Line, endColumn: end.Column,
							})
						}
					}
				}
			}
		}
	}
	m.vars[dir] = vars
	m.held[dir] = held
	return vars, nil
}

// heldLiteral is a function literal a package variable's initializer stores
// without calling it: its body runs only when code calls the variable.
type heldLiteral struct {
	variable               string // variable ID as packageVars keys it
	file                   string
	startLine, startColumn int
	endLine, endColumn     int
}

func (h heldLiteral) contains(file string, line, column int) bool {
	if h.file != file {
		return false
	}
	if line < h.startLine || line > h.endLine {
		return false
	}
	if column <= 0 {
		// Without a column, a call on a boundary line may lie outside.
		return line > h.startLine && line < h.endLine
	}
	if line == h.startLine && column < h.startColumn {
		return false
	}
	if line == h.endLine && column >= h.endColumn {
		return false
	}
	return true
}

// heldLiterals returns the function literals expr stores without calling:
// the expression itself, or elements of composite literals, through
// parentheses and address-of. A literal under any call may run during
// initialization and is not returned.
func heldLiterals(expr ast.Expr) []*ast.FuncLit {
	switch e := expr.(type) {
	case *ast.FuncLit:
		return []*ast.FuncLit{e}
	case *ast.ParenExpr:
		return heldLiterals(e.X)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return heldLiterals(e.X)
		}
	case *ast.KeyValueExpr:
		return append(heldLiterals(e.Key), heldLiterals(e.Value)...)
	case *ast.CompositeLit:
		var out []*ast.FuncLit
		for _, elt := range e.Elts {
			out = append(out, heldLiterals(elt)...)
		}
		return out
	}
	return nil
}

// heldBy returns the IDs of the package variables in dir holding a function
// literal that contains file:line:column; packageVars must have run for dir.
func (m *Memory) heldBy(dir, file string, line, column int) []string {
	var out []string
	for _, h := range m.held[dir] {
		if h.contains(file, line, column) {
			out = append(out, h.variable)
		}
	}
	return out
}

// variableName returns the declared name of a variable ID as packageVars
// keys it: "pkg::Name" or "file:Name".
func variableName(id string) string {
	if i := strings.LastIndex(id, "::"); i >= 0 {
		return id[i+2:]
	}
	if i := strings.LastIndex(id, ":"); i >= 0 {
		return id[i+1:]
	}
	return id
}

// symbolPackage returns the symbol ID prefix of the package in dir.
func (m *Memory) symbolPackage(dir string) string {
	for importPath, d := range m.byImport {
		if d == dir {
			return importPath
		}
	}
	return ""
}

// attribute decides which tests of the package in testDir reach p.Reasons.
// A function reaches a reason when a recorded call path leads to it, when it
// constructs, holds or calls a method of a type whose method reaches one
// (code outside the repository may call that method through an interface),
// or when it uses a package variable whose type or initializer names one.
func (m *Memory) attribute(p *Package, dirs []string, testDir string) error {
	if len(p.Reasons) == 0 {
		return nil
	}
	if !m.perTestCapable() {
		p.Blocked = "the graph is not built with --precise, so the calls cannot be attributed to tests"
		return nil
	}
	x := m.reach()
	inClosure := map[string]bool{}
	for _, d := range dirs {
		inClosure[d] = true
	}
	tainted := map[string]bool{}
	taintedTypes := map[string]bool{}
	taintedNames := map[string]bool{}
	var queue []string
	mark := func(id string) {
		if id != "" && !tainted[id] && inClosure[x.dirOf[id]] {
			tainted[id] = true
			queue = append(queue, id)
		}
	}
	vars := map[string][]string{}
	for _, d := range dirs {
		dv, err := m.packageVars(d)
		if err != nil {
			return err
		}
		for id, names := range dv {
			vars[id] = names
		}
	}
	taintedVars := map[string]bool{}
	// taintVar marks a package variable that may reach a reason, the
	// functions using it, and its name for initializers referring to it.
	taintVar := func(id, name string) bool {
		if taintedVars[id] {
			return true
		}
		taintedVars[id] = true
		taintedNames[variableName(id)] = true
		for _, user := range x.varUses[id] {
			mark(user)
		}
		if x.symbols[id] == nil {
			p.Blocked = fmt.Sprintf("package variable %s refers to %s, which reaches a call the key cannot see", id, name)
			return false
		}
		return true
	}
	for _, r := range p.Reasons {
		if r.Function != "" && x.symbols[r.Function] != nil {
			mark(r.Function)
			continue
		}
		holders := m.heldBy(path.Dir(filepath.ToSlash(r.File)), r.File, r.Line, r.Column)
		if len(holders) == 0 {
			p.Blocked = r.String() + " in a package initializer, which runs for every test"
			return nil
		}
		for _, id := range holders {
			if !taintVar(id, r.Callee) {
				return nil
			}
		}
	}
	var markType func(string)
	markType = func(t string) {
		if t == "" || taintedTypes[t] {
			return
		}
		taintedTypes[t] = true
		taintedNames[t] = true
		for _, id := range x.methods[t] {
			mark(id)
		}
		for _, id := range x.literals[t] {
			mark(id)
		}
		for _, id := range x.fieldUses[t] {
			mark(id)
		}
		for _, container := range x.containers[t] {
			markType(container)
		}
	}
	for {
		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]
			s := x.symbols[id]
			if s != nil {
				taintedNames[s.Name] = true
				if s.Kind == graph.KindMethod {
					markType(receiverType(s.Receiver))
				}
			}
			for _, caller := range x.callers[id] {
				mark(caller)
			}
		}
		changed := false
		for id, tokens := range x.tokens {
			if tainted[id] || !inClosure[x.dirOf[id]] {
				continue
			}
			for _, t := range tokens {
				if taintedTypes[t] {
					mark(id)
					changed = true
					break
				}
			}
		}
		for id, names := range vars {
			if taintedVars[id] {
				continue
			}
			for _, name := range names {
				if taintedNames[name] {
					changed = true
					if !taintVar(id, name) {
						return nil
					}
					break
				}
			}
		}
		for _, d := range dirs {
			for _, call := range x.initCalls[d] {
				if !tainted[call.callee] {
					continue
				}
				for _, id := range m.heldBy(d, call.file, call.line, call.column) {
					if !taintedVars[id] {
						changed = true
						if !taintVar(id, call.callee) {
							return nil
						}
					}
				}
			}
		}
		if !changed && len(queue) == 0 {
			break
		}
	}
	for _, d := range dirs {
		for _, call := range x.initCalls[d] {
			if tainted[call.callee] && len(m.heldBy(d, call.file, call.line, call.column)) == 0 {
				p.Blocked = fmt.Sprintf("a package initializer in %s calls %s, which reaches a call the key cannot see", d, call.callee)
				return nil
			}
		}
	}
	p.tests = map[string][]string{}
	for id, s := range x.symbols {
		if s.Kind != graph.KindFunction || x.dirOf[id] != testDir || !strings.HasSuffix(s.File, "_test.go") {
			continue
		}
		if s.Name == "TestMain" && tainted[id] {
			p.Blocked = "TestMain reaches a call the key cannot see"
			return nil
		}
		p.tests[s.Name] = append(p.tests[s.Name], id)
	}
	p.tainted = tainted
	return nil
}
