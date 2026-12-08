package runtime

import (
	"context"
	"math"

	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// ADR 0161 §3: an expression the checker gave a number lane compiles to a
// closure that takes only the Env and returns its number unboxed, and one
// in the bool lane to one that returns a bool. The Env carries what such
// a closure needs besides its locals (env.go). Locals, constants,
// arithmetic, bit operations, comparisons, unary minus, `!`, `&&` and
// `||` compile typed; any other node in a number lane is compiled as a
// value and unboxed at the edge, once. A `?` that returns early inside a
// typed expression comes back as a fault that carries the value returned,
// which untyped turns back into an early return where typed code meets
// code that isn't.

// A cnum evaluates an expression in the int or the float lane: an int as
// itself, a float by its bits.
type cnum func(env *Env) (int64, *Fault)

// A cbool evaluates an expression in the bool lane.
type cbool func(env *Env) (bool, *Fault)

// returning is what a typed closure returns for a node that returned
// early with v. It never leaves compiled code as a fault.
func returning(v Value) *Fault { return &Fault{early: true, returned: v} }

// untyped is a typed closure's fault in a cexpr's terms: an early return,
// or the fault.
func untyped(f *Fault) (Value, bool, *Fault) {
	if f.early {
		return f.returned, true, nil
	}
	return nil, false, f
}

// numOf is e, which lands in lane (int or float), compiled typed: typed
// throughout where it can be, else as a value, unboxed at the edge.
func numOf(e syntax.Expr, lane syntax.Lane, r *resolver) cnum {
	if c := typedNum(e, lane, r); c != nil {
		return c
	}
	value := compileValue(e, r)
	return func(env *Env) (int64, *Fault) {
		v, earlyReturn, fault := value(env.call.body.in, &env.call.callCtx, env)
		if fault != nil {
			return 0, fault
		}
		if earlyReturn {
			return 0, returning(v)
		}
		n, ok := unboxLane(lane, v)
		if !ok {
			return 0, Faultf("expected %s, got %s", lane, v)
		}
		return n, nil
	}
}

// boolOf is e, a condition or a bool operand, compiled typed, with
// notBool the fault when the value it is given isn't a bool.
func boolOf(e syntax.Expr, notBool string, r *resolver) cbool {
	if c := typedBool(e, r); c != nil {
		return c
	}
	value := compileValue(e, r)
	return func(env *Env) (bool, *Fault) {
		v, earlyReturn, fault := value(env.call.body.in, &env.call.callCtx, env)
		if fault != nil {
			return false, fault
		}
		if earlyReturn {
			return false, returning(v)
		}
		b, ok := v.(Bool)
		if !ok {
			return false, Faultf(notBool, v)
		}
		return bool(b), nil
	}
}

// lanedNum is e compiled for a local in lane, a bool as 0 or 1.
func lanedNum(e syntax.Expr, lane syntax.Lane, r *resolver) cnum {
	if lane != syntax.LaneBool {
		return numOf(e, lane, r)
	}
	b := boolOf(e, "expected bool, got %s", r)
	return func(env *Env) (int64, *Fault) {
		v, f := b(env)
		if v {
			return 1, f
		}
		return 0, f
	}
}

// typedNum is e compiled typed throughout its top node, or nil when e
// isn't in lane or isn't a node typed code computes itself.
func typedNum(e syntax.Expr, lane syntax.Lane, r *resolver) cnum {
	if r.exprLane(e) != lane {
		return nil
	}
	if v, ok := constValue(e); ok {
		n, ok := unboxLane(lane, v)
		if !ok {
			return nil
		}
		return func(*Env) (int64, *Fault) { return n, nil }
	}
	switch e := e.(type) {
	case *syntax.ParenExpr:
		return typedNum(e.Inner, lane, r)
	case *syntax.Ident:
		l := r.find(e.Name)
		if l.at < 0 || l.lane != lane {
			return nil
		}
		at := l.at
		return func(env *Env) (int64, *Fault) { return env.nums[at], nil }
	case *syntax.BinaryExpr:
		if !isArithOp(e.Op) || r.exprLane(e.Left) != lane || r.exprLane(e.Right) != lane {
			return nil
		}
		left, right := numOf(e.Left, lane, r), numOf(e.Right, lane, r)
		if lane == syntax.LaneFloat {
			if syntax.IsBitOp(e.Op) {
				return nil
			}
			return floatOp(e, left, right)
		}
		return intOp(e, left, right)
	case *syntax.NegExpr:
		if r.exprLane(e.Operand) != lane {
			return nil
		}
		operand := numOf(e.Operand, lane, r)
		if lane == syntax.LaneFloat {
			return func(env *Env) (int64, *Fault) {
				n, f := operand(env)
				if f != nil {
					return 0, f
				}
				neg, _ := finite(-floatOf(n))
				return floatBits(neg), nil
			}
		}
		return func(env *Env) (int64, *Fault) {
			n, f := operand(env)
			if f != nil {
				return 0, f
			}
			neg, ok := intNeg(n)
			if !ok {
				return 0, Faultf("integer overflow at %s: -(%d) does not fit in int", e.Start, n)
			}
			return neg, nil
		}
	case *syntax.BitNotExpr:
		if lane != syntax.LaneInt || r.exprLane(e.Operand) != lane {
			return nil
		}
		operand := numOf(e.Operand, lane, r)
		return func(env *Env) (int64, *Fault) {
			n, f := operand(env)
			return ^n, f
		}
	case *syntax.CallExpr:
		if c := typedWrapping(e, lane, r); c != nil {
			return c
		}
		if site := declSiteOf(e, r); site != nil {
			return site.num(lane)
		}
	}
	return nil
}

// typedWrapping is math.addWrapping, subWrapping or mulWrapping on two
// ints, as compileWrapping runs them, typed; nil for any other call.
func typedWrapping(e *syntax.CallExpr, lane syntax.Lane, r *resolver) cnum {
	callee, ok := e.Callee.(*syntax.FieldAccess)
	if !ok || lane != syntax.LaneInt {
		return nil
	}
	target, ok := callee.Target.(*syntax.Ident)
	if !ok || target.Name != types.MathGroup || r.isLocal(target.Name) {
		return nil
	}
	op, ok := wrappingOps[callee.Field]
	if !ok || len(e.Args) != 2 {
		return nil
	}
	if a, b := e.Args[0].Name, e.Args[1].Name; (a != "" && a != "a") || (b != "" && b != "b") {
		return nil
	}
	if r.exprLane(e.Args[0].Value) != lane || r.exprLane(e.Args[1].Value) != lane {
		return nil
	}
	left, right := numOf(e.Args[0].Value, lane, r), numOf(e.Args[1].Value, lane, r)
	return func(env *Env) (int64, *Fault) {
		a, f := left(env)
		if f != nil {
			return 0, f
		}
		b, f := right(env)
		if f != nil {
			return 0, f
		}
		return wrapping(op, a, b), nil
	}
}

func isArithOp(op syntax.BinaryOp) bool {
	switch op {
	case syntax.OpAdd, syntax.OpSub, syntax.OpMul, syntax.OpDiv, syntax.OpMod,
		syntax.OpBitAnd, syntax.OpBitOr, syntax.OpBitXor, syntax.OpShl, syntax.OpShr, syntax.OpUshr:
		return true
	}
	return false
}

// intOp is e's int arithmetic on left and right, with intBinary's
// overflow and division faults.
func intOp(e *syntax.BinaryExpr, left, right cnum) cnum {
	switch e.Op {
	case syntax.OpAdd:
		return func(env *Env) (int64, *Fault) {
			a, f := left(env)
			if f != nil {
				return 0, f
			}
			b, f := right(env)
			if f != nil {
				return 0, f
			}
			s := a + b
			if (a^s)&(b^s) < 0 {
				return 0, intFault(e, a, b)
			}
			return s, nil
		}
	case syntax.OpSub:
		return func(env *Env) (int64, *Fault) {
			a, f := left(env)
			if f != nil {
				return 0, f
			}
			b, f := right(env)
			if f != nil {
				return 0, f
			}
			d := a - b
			if (a^b)&(a^d) < 0 {
				return 0, intFault(e, a, b)
			}
			return d, nil
		}
	case syntax.OpMul:
		return func(env *Env) (int64, *Fault) {
			a, f := left(env)
			if f != nil {
				return 0, f
			}
			b, f := right(env)
			if f != nil {
				return 0, f
			}
			n, ok := intArith(syntax.OpMul, a, b)
			if !ok {
				return 0, intFault(e, a, b)
			}
			return n, nil
		}
	case syntax.OpDiv:
		return func(env *Env) (int64, *Fault) {
			a, f := left(env)
			if f != nil {
				return 0, f
			}
			b, f := right(env)
			if f != nil {
				return 0, f
			}
			if b == 0 {
				return 0, Faultf("division by zero")
			}
			if a == math.MinInt64 && b == -1 {
				return 0, intFault(e, a, b)
			}
			return a / b, nil
		}
	case syntax.OpMod:
		// `%` can't overflow: MinInt64 % -1 is 0, the true result.
		return func(env *Env) (int64, *Fault) {
			a, f := left(env)
			if f != nil {
				return 0, f
			}
			b, f := right(env)
			if f != nil {
				return 0, f
			}
			if b == 0 {
				return 0, Faultf("division by zero")
			}
			return a % b, nil
		}
	}
	op := e.Op
	return func(env *Env) (int64, *Fault) {
		a, f := left(env)
		if f != nil {
			return 0, f
		}
		b, f := right(env)
		if f != nil {
			return 0, f
		}
		n, ok := intArith(op, a, b)
		if !ok {
			return 0, intFault(e, a, b)
		}
		return n, nil
	}
}

// floatOp is e's float arithmetic on left and right, with intBinary's
// division and overflow faults.
func floatOp(e *syntax.BinaryExpr, left, right cnum) cnum {
	op, divides := e.Op, e.Op == syntax.OpDiv || e.Op == syntax.OpMod
	return func(env *Env) (int64, *Fault) {
		a, f := left(env)
		if f != nil {
			return 0, f
		}
		b, f := right(env)
		if f != nil {
			return 0, f
		}
		l, r := floatOf(a), floatOf(b)
		if divides && r == 0 {
			return 0, Faultf("division by zero")
		}
		out, ok := floatArith(op, l, r)
		if !ok {
			return 0, Faultf("float overflow at %s: %s %s %s is beyond float's range", e.Start, Float(l), op, Float(r))
		}
		return floatBits(out), nil
	}
}

// typedBool is e compiled typed throughout its top node, or nil when e
// isn't in the bool lane or isn't a node typed code computes itself.
func typedBool(e syntax.Expr, r *resolver) cbool {
	if r.exprLane(e) != syntax.LaneBool {
		return nil
	}
	switch e := e.(type) {
	case *syntax.ParenExpr:
		return typedBool(e.Inner, r)
	case *syntax.Ident:
		switch e.Name {
		case "true":
			return func(*Env) (bool, *Fault) { return true, nil }
		case "false":
			return func(*Env) (bool, *Fault) { return false, nil }
		}
		l := r.find(e.Name)
		if l.at < 0 || l.lane != syntax.LaneBool {
			return nil
		}
		at := l.at
		return func(env *Env) (bool, *Fault) { return env.nums[at] != 0, nil }
	case *syntax.NotExpr:
		operand := boolOf(e.Operand, "`not` operand is not a boolean (got %s)", r)
		return func(env *Env) (bool, *Fault) {
			b, f := operand(env)
			return !b, f
		}
	case *syntax.BinaryExpr:
		return typedCompare(e, r)
	case *syntax.CallExpr:
		if site := declSiteOf(e, r); site != nil {
			n := site.num(syntax.LaneBool)
			return func(env *Env) (bool, *Fault) {
				v, f := n(env)
				return v != 0, f
			}
		}
	}
	return nil
}

// typedCompare is `&&`, `||`, or a comparison of two numbers or two bools,
// typed; nil for anything else.
func typedCompare(e *syntax.BinaryExpr, r *resolver) cbool {
	ll, rl := r.exprLane(e.Left), r.exprLane(e.Right)
	switch e.Op {
	case syntax.OpAnd, syntax.OpOr:
		notBool := string(e.Op) + " operand is not a boolean (got %s)"
		left, right := boolOf(e.Left, notBool, r), boolOf(e.Right, notBool, r)
		and := e.Op == syntax.OpAnd
		return func(env *Env) (bool, *Fault) {
			a, f := left(env)
			if f != nil || a != and {
				return a, f
			}
			return right(env)
		}
	case syntax.OpEq, syntax.OpNe, syntax.OpLt, syntax.OpLe, syntax.OpGt, syntax.OpGe:
	default:
		return nil
	}
	if ll != rl {
		return nil
	}
	switch ll {
	case syntax.LaneInt:
		return intCompare(e.Op, numOf(e.Left, ll, r), numOf(e.Right, rl, r))
	case syntax.LaneFloat:
		left, right, op := numOf(e.Left, ll, r), numOf(e.Right, rl, r), e.Op
		return func(env *Env) (bool, *Fault) {
			a, f := left(env)
			if f != nil {
				return false, f
			}
			b, f := right(env)
			if f != nil {
				return false, f
			}
			return compareFloats(op, floatOf(a), floatOf(b)), nil
		}
	case syntax.LaneBool:
		if e.Op != syntax.OpEq && e.Op != syntax.OpNe {
			return nil
		}
		notBool := "comparison operand is not a boolean (got %s)"
		left, right, eq := boolOf(e.Left, notBool, r), boolOf(e.Right, notBool, r), e.Op == syntax.OpEq
		return func(env *Env) (bool, *Fault) {
			a, f := left(env)
			if f != nil {
				return false, f
			}
			b, f := right(env)
			if f != nil {
				return false, f
			}
			return (a == b) == eq, nil
		}
	}
	return nil
}

// intCompare is a comparison of two ints, one closure an operator.
func intCompare(op syntax.BinaryOp, left, right cnum) cbool {
	operands := func(env *Env) (int64, int64, *Fault) {
		a, f := left(env)
		if f != nil {
			return 0, 0, f
		}
		b, f := right(env)
		return a, b, f
	}
	switch op {
	case syntax.OpLt:
		return func(env *Env) (bool, *Fault) {
			a, f := left(env)
			if f != nil {
				return false, f
			}
			b, f := right(env)
			return a < b, f
		}
	case syntax.OpLe:
		return func(env *Env) (bool, *Fault) {
			a, f := left(env)
			if f != nil {
				return false, f
			}
			b, f := right(env)
			return a <= b, f
		}
	}
	return func(env *Env) (bool, *Fault) {
		a, b, f := operands(env)
		return compareInts(op, a, b), f
	}
}

// boxNum is a typed number as a cexpr's value.
func boxNum(c cnum, lane syntax.Lane) cexpr {
	if lane == syntax.LaneFloat {
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			n, f := c(env)
			if f != nil {
				return untyped(f)
			}
			return Float(floatOf(n)), false, nil
		}
	}
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		n, f := c(env)
		if f != nil {
			return untyped(f)
		}
		return intValue(n), false, nil
	}
}

// boxBool is a typed bool as a cexpr's value.
func boxBool(c cbool) cexpr {
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		b, f := c(env)
		if f != nil {
			return untyped(f)
		}
		return Bool(b), false, nil
	}
}

// cintOf is a typed number as a cint gives one.
func cintOf(c cnum, lane syntax.Lane) cint {
	var mark Value
	if lane == syntax.LaneFloat {
		mark = floatMark
	}
	return func(in *Interp, ctx context.Context, env *Env) (int64, Value, bool, *Fault) {
		n, f := c(env)
		if f != nil {
			v, earlyReturn, f := untyped(f)
			return 0, v, earlyReturn, f
		}
		return n, mark, false, nil
	}
}
