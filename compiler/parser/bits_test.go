package parser

import (
	"testing"

	"fiig-lang/compiler/syntax"
)

// grouped writes e with every operator's operands in parentheses, so a
// test can see how precedence grouped it.
func grouped(e syntax.Expr) string {
	switch e := e.(type) {
	case *syntax.BinaryExpr:
		return "(" + grouped(e.Left) + " " + string(e.Op) + " " + grouped(e.Right) + ")"
	case *syntax.BitNotExpr:
		return "~" + grouped(e.Operand)
	case *syntax.NegExpr:
		return "-" + grouped(e.Operand)
	case *syntax.ParenExpr:
		return grouped(e.Inner)
	case *syntax.Ident:
		return e.Name
	case *syntax.IntLit:
		return e.Text
	}
	return "?"
}

func returned(t *testing.T, expr string) syntax.Expr {
	t.Helper()
	f, errs := Parse("rule r(a: int, b: int, c: int) -> int {\n    return " + expr + ";\n}")
	if len(errs) != 0 {
		t.Fatalf("%s: errs = %v", expr, errs)
	}
	return f.Decls[0].(*syntax.RuleDecl).Body.Stmts[0].(*syntax.ReturnStmt).Value
}

// ADR 0160 §3: Rust's precedence. Bit operators bind tighter than
// comparison, shifts looser than arithmetic, then `&`, `^`, `|`.
func TestBitOperatorPrecedence(t *testing.T) {
	cases := []struct{ src, want string }{
		{"a & b == c", "((a & b) == c)"},
		{"a + b << 2", "((a + b) << 2)"},
		{"a << 1 & b", "((a << 1) & b)"},
		{"a | b ^ c & 1", "(a | (b ^ (c & 1)))"},
		{"a >> 2 >>> 1", "((a >> 2) >>> 1)"},
		{"~a & -b", "(~a & -b)"},
		{"a * b >> c % 3", "((a * b) >> (c % 3))"},
		{"(a | b) & c", "((a | b) & c)"},
	}
	for _, c := range cases {
		if got := grouped(returned(t, c.src)); got != c.want {
			t.Errorf("%s = %s, want %s", c.src, got, c.want)
		}
	}
}

// ADR 0160 §4: `>>` and `>>>` are adjacent `>` tokens after an operand; a
// type still closes with two, and a segment's value ends at its `:`, so a
// shift needs no parentheses there.
func TestShiftsBesideAnglesAndPatterns(t *testing.T) {
	if _, errs := Parse("rule r(a: int) -> int {\n    return a > > 1;\n}"); len(errs) == 0 {
		t.Errorf("`a > > 1` parsed; a shift's `>` tokens must touch")
	}
	src := `rule r(h: int) -> bytes {
    xs: List<List<int>> = [[h >> 1]];
    return <<h >> 13: u32be, h << 2: u8, ~h: u8>>;
}`
	f, errs := Parse(src)
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	lit := f.Decls[0].(*syntax.RuleDecl).Body.Stmts[1].(*syntax.ReturnStmt).Value.(*syntax.BytesLit)
	want := []string{"(h >> 13)", "(h << 2)", "~h"}
	for i, seg := range lit.Segments {
		if got := grouped(seg.Value); got != want[i] {
			t.Errorf("segment %d = %s, want %s", i, got, want[i])
		}
	}
}
