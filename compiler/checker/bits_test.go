package checker

import "testing"

// ADR 0160 §1: bit operators are int only, `~` included, and `&` or `|`
// on bools points to `&&` and `||`.
func TestBitOperatorsAreIntOnly(t *testing.T) {
	ok := checkSrc(t, `rule r(a: int, b: int) -> List<int> {
    mask = 0xFFFFFFFF;
    return [a & b, a | 1, 0x0F ^ b, ~a, a << 3, b >> 1, a >>> 60, math.mulWrapping(a, b) & mask];
}`, `rule low(a: int) -> bool {
    return a & 0xF == 0xA;
}`)
	if len(ok) != 0 {
		t.Fatalf("diags = %v, want none", ok)
	}
	wantDiag(t, checkSrc(t, "rule r(a: bool, b: bool) -> bool {\n    return a & b;\n}"), "A1", "for bools write `&&`")
	wantDiag(t, checkSrc(t, "rule r(a: bool, b: bool) -> bool {\n    return a | b;\n}"), "A1", "for bools write `||`")
	wantDiag(t, checkSrc(t, "rule r(a: float) -> int {\n    return 1 << a;\n}"), "A1", "got float, expected int")
	wantDiag(t, checkSrc(t, "rule r(s: string) -> int {\n    return ~s;\n}"), "A1", "`~` is on int only")
	wantDiag(t, checkSrc(t, "rule r(a: int) -> int {\n    return a ^ 1.5;\n}"), "A1", "not a whole number")
}

// ADR 0160 §2: a constant shift is folded, so a count outside 0 to 63, or
// a result outside int64, is a compile error.
func TestConstantBitExpressionsFold(t *testing.T) {
	if diags := checkSrc(t, "rule r() -> List<int> {\n    return [1 << 62, ~0, 0xFF ^ 0x0F, -1 >>> 1];\n}"); len(diags) != 0 {
		t.Fatalf("diags = %v", diags)
	}
	wantDiag(t, checkSrc(t, "rule r() -> int {\n    return 1 << 64;\n}"), "", "shift count 64 is outside 0 to 63")
	wantDiag(t, checkSrc(t, "rule r() -> int {\n    return 1 << 63;\n}"), "", "does not fit in int")
	wantDiag(t, checkSrc(t, "rule r() -> int {\n    return 1.5 & 3;\n}"), "", "takes integers")
}
