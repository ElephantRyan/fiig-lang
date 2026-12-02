package checker

import (
	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// ADR 0119: savepoints (C6, C7) and read-only transactions (C8).

// markSavepointPlace records the savepoint that is s's whole value, if
// there is one: a binding's, a return's, or a statement on its own (§2).
func (c *checker) markSavepointPlace(s syntax.Stmt) {
	var value syntax.Expr
	switch s := s.(type) {
	case *syntax.Binding:
		value = s.Value
	case *syntax.ReturnStmt:
		value = s.Value
	case *syntax.ExprStmt:
		value = s.Value
	}
	c.savepointPlace, _ = value.(*syntax.SavepointExpr)
}

// checkSavepoint checks `savepoint call(...)` and returns its type, the
// call's Result. expected is what its position wants, nil when nothing
// does.
func (c *checker) checkSavepoint(sp *syntax.SavepointExpr, expected types.Type, env map[string]types.Type) types.Type {
	if c.savepointPlace != sp {
		c.report(sp.Start, "", "a savepoint is a statement's whole value: bind it (`imported = savepoint importOrder(row);`) and match on the name (ADR 0119 §2)")
	}
	switch {
	case c.activeTransaction == "":
		c.report(sp.Start, "C6", "savepoint is outside a transaction block; a savepoint is part of the transaction around it, so it goes inside `transaction Database { ... }` (ADR 0119 §2)")
	case c.inConcurrent:
		c.report(sp.Start, "C7", "savepoint is inside a concurrent body; a transaction's savepoints are one stack on its one connection, which parallel bodies would interleave (ADR 0119 §2)")
	}
	if expected != nil && !isUnknown(expected) {
		if !isResult(expected) {
			c.report(sp.Start, "A1", "type mismatch: a savepoint's value is the Result its call returns, but %s is expected (ADR 0119 §3)", expected)
		}
		c.checkExpected(sp.Call, expected, env)
		return expected
	}
	t := c.inferExpr(sp.Call, env)
	if !isUnknown(t) && !isResult(t) {
		c.report(sp.Start, "", "a savepoint wraps a call that returns a Result, which says whether to keep its work; this one returns %s (ADR 0119 §3)", t)
		return types.Unknown{}
	}
	return t
}

func isResult(t types.Type) bool {
	g, ok := t.(types.Generic)
	return ok && g.Name == "Result" && len(g.Args) == 2
}

// gatewayWrites reports whether gw calls capability.execute, in its own
// body or in a private helper of its file it calls (ADR 0054).
func (c *checker) gatewayWrites(gw *syntax.GatewayDecl, capability string) bool {
	scope := c.universe.ScopeOf(gw)
	seen := map[*syntax.Block]bool{}
	var writes func(b *syntax.Block) bool
	writes = func(b *syntax.Block) bool {
		if b == nil || seen[b] {
			return false
		}
		seen[b] = true
		found := false
		var helpers []*syntax.Block
		syntax.WalkBlockExprs(b, func(e syntax.Expr) {
			call, ok := e.(*syntax.CallExpr)
			if !ok {
				return
			}
			switch callee := call.Callee.(type) {
			case *syntax.FieldAccess:
				if target, ok := callee.Target.(*syntax.Ident); ok && target.Name == capability && callee.Field == "execute" {
					found = true
				}
			case *syntax.Ident:
				if h, ok := scope.Decls[callee.Name].(*syntax.HelperDecl); ok && scope.Parent != nil {
					helpers = append(helpers, h.Body)
				}
			}
		})
		if found {
			return true
		}
		for _, h := range helpers {
			if writes(h) {
				return true
			}
		}
		return false
	}
	return writes(gw.Body)
}
