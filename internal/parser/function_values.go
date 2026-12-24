package parser

import "go/ast"

// FunctionValueExprs returns the expressions of n through which function
// values leave the enclosing function to be invoked by another code path:
//
//	return launcher{start: startWeb}
//	var handler = h.method
//	ready <- onReady
//	for _, c := range []testCase{{run: h.method}} {
//	launcher{start: startWeb}.run()
//
// Call arguments and assignments are extracted where they occur, keyed at the
// call and the assignment, so a call is never returned: its arguments already
// produce edges. Each value is keyed at its own position. The precise pass
// uses the same function, so both sides name the same references.
func FunctionValueExprs(n ast.Node) []ast.Expr {
	var values []ast.Expr
	switch node := n.(type) {
	case *ast.ReturnStmt:
		values = node.Results
	case *ast.ValueSpec:
		values = node.Values
	case *ast.SendStmt:
		values = []ast.Expr{node.Value}
	case *ast.RangeStmt:
		if literal := literalOperand(node.X); literal != nil {
			values = []ast.Expr{literal}
		}
	case *ast.CallExpr:
		if literal := literalOperand(node.Fun); literal != nil {
			values = []ast.Expr{literal}
		}
	}
	kept := make([]ast.Expr, 0, len(values))
	for _, value := range values {
		if _, isCall := value.(*ast.CallExpr); !isCall {
			kept = append(kept, value)
		}
	}
	return kept
}

// literalOperand is the composite literal a selector, index or slice
// expression starts from, or nil.
func literalOperand(expression ast.Expr) ast.Expr {
	for {
		switch value := expression.(type) {
		case *ast.CompositeLit:
			return value
		case *ast.ParenExpr:
			expression = value.X
		case *ast.UnaryExpr:
			expression = value.X
		case *ast.SelectorExpr:
			expression = value.X
		case *ast.IndexExpr:
			expression = value.X
		case *ast.SliceExpr:
			expression = value.X
		default:
			return nil
		}
	}
}
