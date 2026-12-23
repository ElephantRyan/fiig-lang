package format

import "testing"

// ADR 0163: `transaction` prints after the capability, before `idempotent`.
func TestFormatAGatewayThatNeedsATransaction(t *testing.T) {
	src := "gateway lockOrder(id: string) -> int | None requires Database transaction idempotent {\n" +
		"    return Database.queryOne(\"SELECT 1 FROM orders WHERE id = ? FOR UPDATE\", id);\n" +
		"}\n"
	once, errs := Format(src)
	if len(errs) > 0 {
		t.Fatalf("format errors: %v", errs)
	}
	if once != src {
		t.Errorf("got:\n%s\nwant:\n%s", once, src)
	}
}
