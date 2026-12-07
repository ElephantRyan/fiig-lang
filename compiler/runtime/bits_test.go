package runtime

import (
	"math"
	"strings"
	"testing"
)

// ADR 0160: bit operators on int64's two's complement bits, shift counts
// from 0 to 63, and wrapping arithmetic by name.

func TestBitOperatorsMatchGo(t *testing.T) {
	src := `rule calc(a: int, b: int) -> int {
    return EXPR;
}
`
	values := []int64{0, 1, -1, 26, -27, 0x5bd1e995, math.MaxInt64, math.MinInt64}
	ops := []struct {
		expr string
		want func(a, b int64) int64
	}{
		{"a & b", func(a, b int64) int64 { return a & b }},
		{"a | b", func(a, b int64) int64 { return a | b }},
		{"a ^ b", func(a, b int64) int64 { return a ^ b }},
		{"~a", func(a, b int64) int64 { return ^a }},
		{"a << 13", func(a, b int64) int64 { return a << 13 }},
		{"a >> 13", func(a, b int64) int64 { return a >> 13 }},
		{"a >>> 13", func(a, b int64) int64 { return int64(uint64(a) >> 13) }},
		{"math.mulWrapping(a, b)", func(a, b int64) int64 { return a * b }},
		{"math.addWrapping(a, b)", func(a, b int64) int64 { return a + b }},
		{"math.subWrapping(a, b)", func(a, b int64) int64 { return a - b }},
	}
	for _, op := range ops {
		prog := strings.Replace(src, "EXPR", op.expr, 1)
		for _, a := range values {
			for _, b := range values {
				v, fault := run(t, prog, "calc", map[string]Value{"a": Int(a), "b": Int(b)})
				if want := op.want(a, b); fault != nil || v != Int(want) {
					t.Errorf("%s with a=%d b=%d = %v, %v; want %d", op.expr, a, b, v, fault, want)
				}
			}
		}
	}
}

// §2: a count outside 0 to 63 faults, naming the operator and where,
// rather than masking the count as Java does.
func TestShiftCountOutOfRangeFaults(t *testing.T) {
	src := "rule shift(a: int, n: int) -> int {\n    return a << n;\n}\n"
	for _, n := range []int64{-1, 64, 1000} {
		_, fault := run(t, src, "shift", map[string]Value{"a": Int(1), "n": Int(n)})
		if fault == nil || !strings.Contains(fault.Message, "shift count out of range at 2:12") {
			t.Errorf("1 << %d: fault = %v, want a shift count fault at 2:12", n, fault)
		}
	}
	if v, fault := run(t, src, "shift", map[string]Value{"a": Int(1), "n": Int(63)}); fault != nil || v != Int(math.MinInt64) {
		t.Errorf("1 << 63 = %v, %v; want MinInt64, the top bit", v, fault)
	}
}
