package format

import "testing"

// ADR 0119: fiig fmt keeps `readOnly` in its place and a savepoint as written.
func TestFormatKeepsSavepointsAndReadOnly(t *testing.T) {
	src := "activity a(ids: List<string>) -> int {\n    transaction Database serializable readOnly retry(attempts: 2) {\n        for (id in ids) {\n            outcome = savepoint importOrder(id);\n        }\n    }\n\n    return 0;\n}\n"
	got, errs := Format(src)
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	if got != src {
		t.Errorf("got\n%s\nwant\n%s", got, src)
	}
}
