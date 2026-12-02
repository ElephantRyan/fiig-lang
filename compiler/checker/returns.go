package checker

import "fiig-lang/compiler/syntax"

// ADR 0142 §2: a value leaves a function only through `return`. A body's
// last line is never its value, so a function with a result type that can
// reach its end is an error.

// checkEnds reports a body that can end without `return`. A last bare
// expression or bare `match` gets its own message, naming the `return`
// that was the implicit value before ADR 0142.
func (c *checker) checkEnds(body *syntax.Block, what string) {
	if n := len(body.Stmts); n > 0 {
		switch last := body.Stmts[n-1].(type) {
		case *syntax.ExprStmt:
			c.report(last.Start, "", "a value leaves a %s only through `return`: write `return` before this line (ADR 0142 §2)", what)
			return
		case *syntax.MatchStmt:
			if !matchLeaves(last) {
				c.report(last.Start, "", "a value leaves a %s only through `return`: write `return match (...) { ... }` (ADR 0142 §2)", what)
				return
			}
		}
	}
	if !blockLeaves(body) {
		_, end := body.Bounds()
		c.report(end, "", "this %s can end without returning a value: every path ends with `return` (ADR 0142 §2)", what)
	}
}

// blockLeaves is whether every path through b ends with `return`.
func blockLeaves(b *syntax.Block) bool {
	for _, s := range b.Stmts {
		if stmtLeaves(s) {
			return true
		}
	}
	return false
}

func stmtLeaves(s syntax.Stmt) bool {
	switch s := s.(type) {
	case *syntax.ReturnStmt:
		return true
	case *syntax.IfStmt:
		if s.Else == nil || !blockLeaves(s.Then) || !blockLeaves(s.Else) {
			return false
		}
		for _, ei := range s.ElseIfs {
			if !blockLeaves(ei.Then) {
				return false
			}
		}
		return true
	case *syntax.MatchStmt:
		return matchLeaves(s)
	case *syntax.TransactionStmt:
		return blockLeaves(s.Body)
	case *syntax.WhileStmt:
		// `while (true)` with no `break` in it ends only by `return`.
		return isTrue(s.Cond) && !hasBreak(s.Body)
	}
	return false
}

// matchLeaves is whether every arm of a `match` statement is a block that
// leaves; the checker's exhaustiveness rule covers the arms it doesn't
// list.
func matchLeaves(m *syntax.MatchStmt) bool {
	if len(m.Arms) == 0 {
		return false
	}
	for _, arm := range m.Arms {
		b, ok := arm.Body.(*syntax.Block)
		if !ok || !blockLeaves(b) {
			return false
		}
	}
	return true
}

func isTrue(e syntax.Expr) bool {
	for {
		p, ok := e.(*syntax.ParenExpr)
		if !ok {
			break
		}
		e = p.Inner
	}
	id, ok := e.(*syntax.Ident)
	return ok && id.Name == "true"
}

// hasBreak is whether any `break` is inside b, at any depth: a labelled
// one may leave an outer loop, so any is counted.
func hasBreak(b *syntax.Block) bool {
	if b == nil {
		return false
	}
	for _, s := range b.Stmts {
		switch s := s.(type) {
		case *syntax.BreakStmt:
			return true
		case *syntax.IfStmt:
			if hasBreak(s.Then) || hasBreak(s.Else) {
				return true
			}
			for _, ei := range s.ElseIfs {
				if hasBreak(ei.Then) {
					return true
				}
			}
		case *syntax.ForStmt:
			if hasBreak(s.Body) {
				return true
			}
		case *syntax.WhileStmt:
			if hasBreak(s.Body) {
				return true
			}
		case *syntax.TransactionStmt:
			if hasBreak(s.Body) {
				return true
			}
		case *syntax.MatchStmt:
			for _, arm := range s.Arms {
				if ab, ok := arm.Body.(*syntax.Block); ok && hasBreak(ab) {
					return true
				}
			}
		}
	}
	return false
}
