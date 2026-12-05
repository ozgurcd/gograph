package search

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/sourcefs"
)

// LockScopeReport lists every Lock/RLock call in one function and what runs
// lexically between it and its release.
type LockScopeReport struct {
	Function  string      `json:"function"`
	File      string      `json:"file"`
	StartLine int         `json:"start_line"`
	EndLine   int         `json:"end_line"`
	Locks     []LockScope `json:"locks"`
}

// LockScope is one Lock or RLock call. Release is "unlock", "deferred" (held
// until the function returns) or "none" (not released in this function).
type LockScope struct {
	Lock string `json:"lock"`
	// Via names the helper function that takes the lock for this function
	// (lockContext(ctx, &m.mu)); empty for a direct Lock/RLock/TryLock call.
	Via         string     `json:"via,omitempty"`
	Line        int        `json:"line"`
	Release     string     `json:"release"`
	ReleaseLine int        `json:"release_line,omitempty"`
	UnlockLines []int      `json:"unlock_lines,omitempty"`
	EndLine     int        `json:"end_line"`
	Calls       []LockCall `json:"calls"`
}

// LockCall is a call that appears between a lock and its release.
type LockCall struct {
	Call string `json:"call"`
	Line int    `json:"line"`
}

type lockSite struct {
	mutex    string
	verb     string
	unlock   string
	pos      token.Pos
	end      token.Pos
	line     int
	deferred bool
	via      string
	// blockEnd is the end of the innermost block or case clause holding an
	// unlock; a call after the unlock and before blockEnd runs unlocked.
	blockEnd token.Pos
}

// LockScopes parses the named function's body at query time and reports, for
// each mutex Lock/RLock call, how far the lock reaches and the calls inside.
// Spans are lexical: a branch that unlocks early still counts as one span up
// to the last matching unlock before the next lock of the same mutex, but a
// call that follows an unlock in the same block (an early-return branch, for
// example) is not listed under the lock.
func LockScopes(g *graph.Graph, rootDir, term string) (LockScopeReport, error) {
	if g == nil {
		return LockScopeReport{}, fmt.Errorf("graph is unavailable")
	}
	targets, err := sourceTargets(g, term)
	if err != nil {
		return LockScopeReport{}, err
	}
	target := targets[0]
	if target.Kind != graph.KindFunction && target.Kind != graph.KindMethod {
		return LockScopeReport{}, fmt.Errorf("%s is a %s; lock scopes need a function or method", target.ID, target.Kind)
	}
	reader, err := sourcefs.Open(rootDir)
	if err != nil {
		return LockScopeReport{}, fmt.Errorf("open repository source root: %w", err)
	}
	defer func() { _ = reader.Close() }()
	data, err := reader.ReadFile(target.File)
	if err != nil {
		return LockScopeReport{}, fmt.Errorf("read source file %s: %w", target.File, err)
	}
	if recorded := indexedFileDigest(g, target.File); recorded != "" && recorded != graph.SourceDigest(data) {
		return LockScopeReport{}, fmt.Errorf("%s changed after the graph was built; run gograph build . and retry", target.File)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, target.File, data, parser.SkipObjectResolution)
	if err != nil {
		return LockScopeReport{}, fmt.Errorf("parse %s: %w", target.File, err)
	}
	var fn *ast.FuncDecl
	for _, decl := range file.Decls {
		candidate, ok := decl.(*ast.FuncDecl)
		if !ok || candidate.Body == nil || candidate.Name.Name != target.Name {
			continue
		}
		if line := fset.Position(candidate.Name.Pos()).Line; line >= target.Line && line <= target.EndLine {
			fn = candidate
			break
		}
	}
	if fn == nil {
		return LockScopeReport{}, fmt.Errorf("no body for %s at %s:%d", target.ID, target.File, target.Line)
	}
	report := LockScopeReport{
		Function:  target.ID,
		File:      target.File,
		StartLine: fset.Position(fn.Pos()).Line,
		EndLine:   fset.Position(fn.End()).Line,
		Locks:     []LockScope{},
	}

	var locks, unlocks []lockSite
	type callSite struct {
		text string
		pos  token.Pos
		line int
	}
	var calls []callSite
	type helperCall struct {
		call     *ast.CallExpr
		arg      int
		mutex    string
		line     int
		deferred bool
	}
	var helperCalls []helperCall
	type block struct{ pos, end token.Pos }
	var blocks []block
	deferredCalls := map[*ast.CallExpr]bool{}
	var walk func(n ast.Node, deferred bool)
	walk = func(n ast.Node, deferred bool) {
		ast.Inspect(n, func(node ast.Node) bool {
			switch x := node.(type) {
			case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
				blocks = append(blocks, block{pos: x.Pos(), end: x.End()})
			case *ast.DeferStmt:
				deferredCalls[x.Call] = true
				// A deferred closure releases at return too.
				if lit, ok := x.Call.Fun.(*ast.FuncLit); ok {
					walk(lit.Body, true)
					for _, arg := range x.Call.Args {
						walk(arg, deferred)
					}
					return false
				}
			case *ast.CallExpr:
				line := fset.Position(x.Pos()).Line
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok && len(x.Args) == 0 {
					mutex := types.ExprString(sel.X)
					switch sel.Sel.Name {
					case "Lock", "RLock", "TryLock", "TryRLock":
						verb := sel.Sel.Name
						locks = append(locks, lockSite{mutex: mutex, verb: verb, unlock: unlockFor(verb), pos: x.Pos(), end: x.End(), line: line})
						return true
					case "Unlock", "RUnlock":
						unlocks = append(unlocks, lockSite{mutex: mutex, unlock: sel.Sel.Name, pos: x.Pos(), end: x.End(), line: line, deferred: deferred || deferredCalls[x]})
						return true
					}
				}
				for i, arg := range x.Args {
					if unary, ok := arg.(*ast.UnaryExpr); ok && unary.Op == token.AND {
						helperCalls = append(helperCalls, helperCall{call: x, arg: i, mutex: types.ExprString(unary.X), line: line, deferred: deferred || deferredCalls[x]})
					}
				}
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
					// A method call may lock or release a mutex field of its
					// receiver (m.lock()); arg -1 marks the receiver.
					helperCalls = append(helperCalls, helperCall{call: x, arg: -1, mutex: types.ExprString(sel.X), line: line, deferred: deferred || deferredCalls[x]})
				}
				calls = append(calls, callSite{text: callText(x.Fun), pos: x.Pos(), line: line})
			}
			return true
		})
	}
	walk(fn.Body, false)
	helpers := lockHelperResolver{g: g, reader: reader, cache: map[string]helperEffect{}}
	// releaseCalls holds the unlock helper calls, which are releases rather
	// than calls made under the lock.
	releaseCalls := map[token.Pos]bool{}
	receiver := ""
	if fn.Recv != nil {
		receiver = parameterName(fn.Recv, 0)
	}
	for _, helper := range helperCalls {
		lparen := fset.Position(helper.call.Lparen)
		calleeID := helpers.calleeID(target, receiver, helper.call, lparen)
		effect := helpers.effect(calleeID, helper.arg)
		mutex := helper.mutex
		if effect.field != "" {
			mutex += "." + effect.field
		}
		site := lockSite{mutex: mutex, pos: helper.call.Pos(), end: helper.call.End(), line: helper.line, via: callText(helper.call.Fun)}
		switch effect.verb {
		case "Lock", "RLock":
			site.verb, site.unlock = effect.verb, unlockFor(effect.verb)
			locks = append(locks, site)
		case "Unlock", "RUnlock":
			site.unlock, site.deferred = effect.verb, helper.deferred
			unlocks = append(unlocks, site)
			releaseCalls[helper.call.Pos()] = true
		}
	}
	for i := range unlocks {
		for _, b := range blocks {
			if b.pos <= unlocks[i].pos && unlocks[i].end <= b.end && (unlocks[i].blockEnd == 0 || b.end-b.pos < unlocks[i].blockEnd-b.pos) {
				unlocks[i].blockEnd = b.end
			}
		}
	}
	sort.Slice(locks, func(i, j int) bool { return locks[i].pos < locks[j].pos })

	for i, lock := range locks {
		limit := fn.Body.End()
		for _, next := range locks[i+1:] {
			if next.mutex == lock.mutex {
				limit = next.pos
				break
			}
		}
		scope := LockScope{Lock: lock.mutex + "." + lock.verb, Via: lock.via, Line: lock.line, Calls: []LockCall{}}
		end := lock.end
		deferredLine := 0
		for _, unlock := range unlocks {
			if unlock.mutex != lock.mutex || unlock.unlock != lock.unlock || unlock.pos <= lock.pos || unlock.pos >= limit {
				continue
			}
			if unlock.deferred {
				if deferredLine == 0 {
					deferredLine = unlock.line
				}
				continue
			}
			scope.UnlockLines = append(scope.UnlockLines, unlock.line)
			if unlock.pos > end {
				end = unlock.pos
			}
		}
		switch {
		case deferredLine != 0:
			scope.Release, scope.ReleaseLine, end = "deferred", deferredLine, limit
			scope.UnlockLines = nil
		case len(scope.UnlockLines) > 0:
			scope.Release, scope.ReleaseLine = "unlock", scope.UnlockLines[len(scope.UnlockLines)-1]
		default:
			scope.Release, end = "none", limit
		}
		scope.EndLine = fset.Position(end).Line
		if end == fn.Body.End() {
			scope.EndLine = report.EndLine
		}
		for _, call := range calls {
			if call.pos <= lock.end || call.pos >= end || releaseCalls[call.pos] || releasedBefore(unlocks, lock, limit, call.pos) {
				continue
			}
			scope.Calls = append(scope.Calls, LockCall{Call: call.text, Line: call.line})
		}
		report.Locks = append(report.Locks, scope)
	}
	return report, nil
}

// releasedBefore reports whether a non-deferred unlock of lock, before limit,
// precedes pos in the same block, so the call at pos runs after the release.
func releasedBefore(unlocks []lockSite, lock lockSite, limit, pos token.Pos) bool {
	for _, unlock := range unlocks {
		if unlock.deferred || unlock.mutex != lock.mutex || unlock.unlock != lock.unlock || unlock.pos <= lock.pos || unlock.pos >= limit {
			continue
		}
		if unlock.end <= pos && pos < unlock.blockEnd {
			return true
		}
	}
	return false
}

// unlockFor names the call that releases a lock taken by verb.
func unlockFor(verb string) string {
	if strings.HasSuffix(verb, "RLock") {
		return "RUnlock"
	}
	return "Unlock"
}

// lockHelperResolver recognizes one level of lock helpers: an indexed
// function that locks the mutex passed to it (lockContext(ctx, &m.mu)) and
// does not defer its release, so the caller holds the lock after the call.
type lockHelperResolver struct {
	g      *graph.Graph
	reader *sourcefs.Reader
	cache  map[string]helperEffect
}

// calleeID returns the indexed target of a call: the resolved call edge at
// its position, else a bare call to a function of the caller's package, or a
// call on the caller's own receiver (receiver names it) to a method of the
// same receiver type.
func (r lockHelperResolver) calleeID(caller graph.SymbolNode, receiver string, call *ast.CallExpr, lparen token.Position) string {
	for _, edge := range r.g.Calls {
		if edge.CalleeSymbolID != "" && edge.File == caller.File && edge.Line == lparen.Line && edge.Column == lparen.Column {
			return edge.CalleeSymbolID
		}
	}
	separator := strings.LastIndex(caller.ID, "::")
	if separator <= 0 {
		return ""
	}
	pkg := caller.ID[:separator+2]
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return pkg + fun.Name
	case *ast.SelectorExpr:
		x, ok := fun.X.(*ast.Ident)
		if !ok || receiver == "" || x.Name != receiver {
			return ""
		}
		receiverType := strings.Trim(caller.Receiver, "(*)")
		for _, symbol := range r.g.Symbols {
			if symbol.Kind == graph.KindMethod && symbol.Name == fun.Sel.Name && strings.HasPrefix(symbol.ID, pkg) && strings.Trim(symbol.Receiver, "(*)") == receiverType {
				return symbol.ID
			}
		}
	}
	return ""
}

// helperEffect is what a lock helper leaves behind for its caller: a lock
// (verb "Lock" or "RLock") or a release (verb "Unlock" or "RUnlock") of the
// mutex it was given, or of field of its receiver.
type helperEffect struct {
	verb  string
	field string
}

// effect returns what the helper calleeID does to the mutex passed as
// argument arg, or, with arg < 0, to a mutex field of its receiver. A helper
// that both locks and defers the release leaves nothing behind.
func (r lockHelperResolver) effect(calleeID string, arg int) helperEffect {
	if calleeID == "" {
		return helperEffect{}
	}
	key := fmt.Sprintf("%s#%d", calleeID, arg)
	if cached, ok := r.cache[key]; ok {
		return cached
	}
	result := helperEffect{}
	defer func() { r.cache[key] = result }()
	fn := r.declaration(calleeID, arg < 0)
	if fn == nil {
		return result
	}
	// owner reports whether a Lock/Unlock receiver expression is the helper's
	// mutex, and for a receiver helper which field of the receiver it is.
	var owner func(expr string) (string, bool)
	if arg >= 0 {
		param := parameterName(fn.Type.Params, arg)
		if param == "" {
			return result
		}
		owner = func(expr string) (string, bool) { return "", expr == param }
	} else {
		receiver := parameterName(fn.Recv, 0)
		if receiver == "" || receiver == "_" {
			return result
		}
		owner = func(expr string) (string, bool) {
			if !strings.HasPrefix(expr, receiver+".") {
				return "", false
			}
			return strings.TrimPrefix(expr, receiver+"."), true
		}
	}
	lockVerb, unlockVerb, field := "", "", ""
	deferredUnlock := map[string]bool{}
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if _, ok := node.(*ast.FuncLit); ok {
			return false
		}
		if deferStmt, ok := node.(*ast.DeferStmt); ok {
			if sel, ok := deferStmt.Call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Unlock" || sel.Sel.Name == "RUnlock") {
				if f, ok := owner(types.ExprString(sel.X)); ok {
					deferredUnlock[f] = true
				}
			}
			return false
		}
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || len(call.Args) != 0 {
			return true
		}
		f, ok := owner(types.ExprString(sel.X))
		if !ok || (field != "" && f != field) {
			return true
		}
		switch sel.Sel.Name {
		case "Lock", "TryLock":
			field = f
			if lockVerb == "" {
				lockVerb = "Lock"
			}
		case "RLock", "TryRLock":
			field, lockVerb = f, "RLock"
		case "Unlock", "RUnlock":
			field, unlockVerb = f, sel.Sel.Name
		}
		return true
	})
	switch {
	case lockVerb != "" && !deferredUnlock[field]:
		result = helperEffect{verb: lockVerb, field: field}
	case lockVerb == "" && unlockVerb != "":
		result = helperEffect{verb: unlockVerb, field: field}
	}
	return result
}

// declaration parses the indexed function (or, with method set, method)
// calleeID from current source; nil when it is not indexed, changed after
// the build or unreadable.
func (r lockHelperResolver) declaration(calleeID string, method bool) *ast.FuncDecl {
	kind := graph.KindFunction
	if method {
		kind = graph.KindMethod
	}
	var symbol graph.SymbolNode
	for _, candidate := range r.g.Symbols {
		if candidate.ID == calleeID && candidate.Kind == kind {
			symbol = candidate
			break
		}
	}
	if symbol.ID == "" {
		return nil
	}
	data, err := r.reader.ReadFile(symbol.File)
	if err != nil {
		return nil
	}
	if recorded := indexedFileDigest(r.g, symbol.File); recorded != "" && recorded != graph.SourceDigest(data) {
		return nil
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, symbol.File, data, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Name.Name != symbol.Name || (fn.Recv != nil) != method {
			continue
		}
		if line := fset.Position(fn.Name.Pos()).Line; line >= symbol.Line && (symbol.EndLine == 0 || line <= symbol.EndLine) {
			return fn
		}
	}
	return nil
}

// parameterName returns the name of the parameter at index, counting each
// name of a grouped declaration (a, b *sync.Mutex) separately.
func parameterName(params *ast.FieldList, index int) string {
	if params == nil {
		return ""
	}
	position := 0
	for _, field := range params.List {
		names := len(field.Names)
		if names == 0 {
			names = 1
		}
		if index < position+names {
			if len(field.Names) == 0 {
				return ""
			}
			return field.Names[index-position].Name
		}
		position += names
	}
	return ""
}

func callText(fun ast.Expr) string {
	if _, ok := fun.(*ast.FuncLit); ok {
		return "func literal"
	}
	return types.ExprString(fun)
}

// FormatLockScopes renders a LockScopeReport as plain text.
func FormatLockScopes(report LockScopeReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s:%d-%d)\n", report.Function, report.File, report.StartLine, report.EndLine)
	if len(report.Locks) == 0 {
		b.WriteString("no Lock/RLock calls in this function\n")
		return b.String()
	}
	for _, scope := range report.Locks {
		lock := scope.Lock + "()"
		if scope.Via != "" {
			lock += " via " + scope.Via
		}
		switch scope.Release {
		case "deferred":
			fmt.Fprintf(&b, "%s line %d: held until return (deferred unlock at line %d), lines %d-%d\n", lock, scope.Line, scope.ReleaseLine, scope.Line, scope.EndLine)
		case "unlock":
			lines := make([]string, len(scope.UnlockLines))
			for i, line := range scope.UnlockLines {
				lines[i] = fmt.Sprint(line)
			}
			label := "line"
			if len(lines) > 1 {
				label = "lines"
			}
			fmt.Fprintf(&b, "%s line %d: unlocked at %s %s, lines %d-%d\n", lock, scope.Line, label, strings.Join(lines, ", "), scope.Line, scope.EndLine)
		default:
			fmt.Fprintf(&b, "%s line %d: not released in this function, lines %d-%d\n", lock, scope.Line, scope.Line, scope.EndLine)
		}
		if len(scope.Calls) == 0 {
			b.WriteString("  no calls under the lock\n")
			continue
		}
		for _, call := range scope.Calls {
			fmt.Fprintf(&b, "  %d: %s()\n", call.Line, call.Call)
		}
	}
	return b.String()
}
