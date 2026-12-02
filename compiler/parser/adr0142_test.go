package parser

import (
	"strings"
	"testing"

	"fiig-lang/compiler/syntax"
)

// ADR 0142, step 1 (§5): the new forms parse beside the old ones.
func TestTheNewStatementSyntaxParses(t *testing.T) {
	src := `rule r(a: bool, b: bool, items: List<int>, n: int | None) -> int {
    x = 1;
    if (a && !b || b) {
        return x;
    }
    for (item in items) {
        x = item;
    }
    outer: for (k, v in [1: 2]) {
        break outer;
    }
    while (a) {
        continue;
    }
    match (n) {
        None -> 0,
        given -> given
    }
    return n ?? x;
}`
	f, errs := Parse(src)
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	body := f.Decls[0].(*syntax.RuleDecl).Body
	if len(body.Stmts) != 7 {
		t.Fatalf("got %d statements, want 7", len(body.Stmts))
	}
	cond := body.Stmts[1].(*syntax.IfStmt).Cond.(*syntax.ParenExpr).Inner.(*syntax.BinaryExpr)
	if cond.Op != syntax.OpOr || !cond.Symbol {
		t.Errorf("`a && !b || b` parsed as %+v, want `||` at the top", cond)
	}
	and := cond.Left.(*syntax.BinaryExpr)
	if and.Op != syntax.OpAnd || !and.Symbol || !and.Right.(*syntax.NotExpr).Bang {
		t.Errorf("left of `||` is %+v, want `a && !b`", and)
	}
	ret := body.Stmts[6].(*syntax.ReturnStmt).Value.(*syntax.BinaryExpr)
	if ret.Op != syntax.OpDefault {
		t.Errorf("`n ?? x` parsed as %s", ret.Op)
	}
}

// Step 2 (§5): each old form is an error that names its replacement.
func TestTheOldFormsAreErrors(t *testing.T) {
	for src, want := range map[string]string{
		"rule r(a: bool) -> bool {\n    x = 1\n    return a;\n}":                                             "a statement ends with `;`",
		"rule r(a: bool, b: bool) -> bool {\n    return a and b;\n}":                                         "`and` is now `&&`",
		"rule r(a: bool, b: bool) -> bool {\n    return a or b;\n}":                                          "`or` is now `||`, or `??`",
		"rule r(a: bool) -> bool {\n    return not a;\n}":                                                    "`not` is now `!`",
		"rule r(a: bool) -> int {\n    if a {\n        return 1;\n    }\n    return 0;\n}":                   "`if` takes its condition in parentheses",
		"rule r(a: bool) -> int {\n    while a {\n        return 1;\n    }\n    return 0;\n}":                "`while` takes its condition in parentheses",
		"rule r(a: bool) -> int {\n    return match a {\n        _ -> 1\n    }\n}":                           "`match` takes its condition in parentheses",
		"rule r(xs: List<int>) -> int {\n    for x in xs {\n        return x;\n    }\n    return 0;\n}":      "a `for` takes its head in parentheses",
		"rule r(a: bool, b: bool) -> int {\n    if (a) && (b) {\n        return 1;\n    }\n    return 0;\n}": "one pair of parentheses",
	} {
		_, errs := Parse(src)
		if len(errs) != 1 || !strings.Contains(errs[0].Msg, want) || !strings.Contains(errs[0].Msg, "ADR 0142") {
			t.Errorf("%q: errs = %v, want one naming %q", src, errs, want)
		}
	}
}

// `f()??x` is a default, while `f()? ?? x` propagates first.
func TestADefaultAfterATry(t *testing.T) {
	f, errs := Parse("rule r(f: int) -> int {\n    a = f()??3;\n    b = f()? ?? 3;\n    return a;\n}")
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	stmts := f.Decls[0].(*syntax.RuleDecl).Body.Stmts
	if b := stmts[0].(*syntax.Binding).Value.(*syntax.BinaryExpr); b.Op != syntax.OpDefault {
		t.Errorf("f()??3 is %s, want ??", b.Op)
	}
	if b := stmts[1].(*syntax.Binding).Value.(*syntax.BinaryExpr); b.Op != syntax.OpDefault {
		t.Errorf("f()? ?? 3 is %s, want ??", b.Op)
	} else if _, ok := b.Left.(*syntax.TryExpr); !ok {
		t.Errorf("f()? ?? 3: left is %T, want the `?`", b.Left)
	}
}

// `??` beside `&&` or `||` needs parentheses (ADR 0142 §3).
func TestADefaultBesideLogicNeedsParentheses(t *testing.T) {
	for _, body := range []string{"a ?? b || c", "a || b ?? c", "a && b ?? c"} {
		_, errs := Parse("rule r(a: bool | None, b: bool, c: bool) -> bool {\n    return " + body + ";\n}")
		if len(errs) != 1 || !strings.Contains(errs[0].Msg, "needs parentheses") {
			t.Errorf("%s: errs = %v", body, errs)
		}
	}
	if _, errs := Parse("rule r(a: bool | None, b: bool, c: bool) -> bool {\n    return (a ?? b) || c;\n}"); len(errs) != 0 {
		t.Errorf("errs = %v", errs)
	}
}
