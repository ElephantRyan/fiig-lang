package runtime

import (
	"math"

	"fiig-lang/compiler/syntax"
)

// intArith applies an int operator, reporting false when the true result
// doesn't fit in int64 (ADR 0063 §1), or a shift's count is out of range
// (ADR 0160 §2). For `/` the only such case is
// MinInt64 / -1; `%` can't overflow, since MinInt64 % -1 is 0, the true
// result. The caller has already rejected a zero divisor.
func intArith(op syntax.BinaryOp, l, r int64) (int64, bool) {
	switch op {
	case syntax.OpAdd:
		s := l + r
		// Overflow happened exactly when both operands share a sign the
		// sum doesn't.
		return s, (l >= 0) != (r >= 0) || (s >= 0) == (l >= 0)
	case syntax.OpSub:
		d := l - r
		return d, (l >= 0) == (r >= 0) || (d >= 0) == (l >= 0)
	case syntax.OpMul:
		if l == 0 || r == 0 {
			return 0, true
		}
		p := l * r
		if (l == -1 && r == math.MinInt64) || (r == -1 && l == math.MinInt64) || p/r != l {
			return p, false
		}
		return p, true
	case syntax.OpDiv:
		if l == math.MinInt64 && r == -1 {
			return 0, false
		}
		return l / r, true
	case syntax.OpMod:
		return l % r, true
	case syntax.OpBitAnd:
		return l & r, true
	case syntax.OpBitOr:
		return l | r, true
	case syntax.OpBitXor:
		return l ^ r, true
	case syntax.OpShl, syntax.OpShr, syntax.OpUshr:
		// ADR 0160 §2: a count outside 0 to 63 is a fault, never masked;
		// `<<` drops the bits shifted out of the top.
		if r < 0 || r > 63 {
			return 0, false
		}
		switch op {
		case syntax.OpShl:
			return l << r, true
		case syntax.OpShr:
			return l >> r, true
		}
		return int64(uint64(l) >> r), true
	}
	return 0, false
}

// intFault is the fault for an int operator intArith refused: a shift's
// count out of range (ADR 0160 §2), or overflow (ADR 0063 §1).
func intFault(e *syntax.BinaryExpr, l, r int64) *Fault {
	if syntax.IsBitOp(e.Op) {
		return Faultf("shift count out of range at %s: %d %s %d needs a count from 0 to 63", e.Start, l, e.Op, r)
	}
	return Faultf("integer overflow at %s: %d %s %d does not fit in int", e.Start, l, e.Op, r)
}

// intNeg is unary `-`; MinInt64 is its one overflowing input.
func intNeg(n int64) (int64, bool) {
	return -n, n != math.MinInt64
}

// wrapping is `+`, `-` or `*` on int64's two's complement, keeping the low
// 64 bits where intArith reports overflow: math.addWrapping and its
// siblings (ADR 0160 §5).
func wrapping(op syntax.BinaryOp, l, r int64) int64 {
	switch op {
	case syntax.OpAdd:
		return l + r
	case syntax.OpSub:
		return l - r
	}
	return l * r
}

// wrappingOps maps each Wrapping formula to its operator.
var wrappingOps = map[string]syntax.BinaryOp{
	"addWrapping": syntax.OpAdd,
	"subWrapping": syntax.OpSub,
	"mulWrapping": syntax.OpMul,
}
