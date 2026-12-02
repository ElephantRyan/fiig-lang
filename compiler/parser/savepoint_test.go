package parser

import (
	"strings"
	"testing"

	"fiig-lang/compiler/syntax"
)

// ADR 0119 §1: `readOnly` after the isolation and before retry, and a
// savepoint wraps one call.
func TestATransactionHeaderAndASavepointParse(t *testing.T) {
	f, errs := Parse("activity a() -> int {\n    transaction Database serializable readOnly retry(attempts: 2) {\n        x = savepoint importOrder(1);\n    }\n    return 0;\n}")
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	tx := f.Decls[0].(*syntax.ActivityDecl).Body.Stmts[0].(*syntax.TransactionStmt)
	if !tx.ReadOnly || tx.Isolation != "serializable" || tx.Attempts != 2 {
		t.Errorf("header = %+v", tx)
	}
	sp, ok := tx.Body.Stmts[0].(*syntax.Binding).Value.(*syntax.SavepointExpr)
	if !ok || sp.Call.Callee.(*syntax.Ident).Name != "importOrder" {
		t.Errorf("value = %#v, want a savepoint of importOrder", tx.Body.Stmts[0].(*syntax.Binding).Value)
	}
}

func TestSavepointAndReadOnlyMistakes(t *testing.T) {
	for src, want := range map[string]string{
		"transaction Database readOnly serializable {\n    }":       "write the isolation level before `readOnly`",
		"transaction Database retry(attempts: 2) readOnly {\n    }": "write `readOnly` before `retry`",
		"x = savepoint importOrder;":                                "a savepoint wraps one call",
		"x = savepoint { importOrder(1); };":                        "a savepoint wraps one call",
	} {
		_, errs := Parse("activity a() -> int {\n    " + src + "\n    return 0;\n}")
		if len(errs) == 0 || !strings.Contains(errs[0].Msg, want) || !strings.Contains(errs[0].Msg, "ADR 0119") {
			t.Errorf("%q: errs = %v, want first naming %q", src, errs, want)
		}
	}
}
