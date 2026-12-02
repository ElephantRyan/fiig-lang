package parser

import (
	"strings"
	"testing"
)

// ADR 0145: items take `;` and alternatives `,`. Since ADR 0142 §5's
// second step, leaving one out is an error at the end of the token before
// it.
func TestItemAndAlternativeSeparators(t *testing.T) {
	newForm := "use acme.payments;\n\n" +
		"enum Region { US, EU, APAC }\n"
	if _, errs := Parse(newForm); len(errs) > 0 {
		t.Fatalf("new form: %v", errs)
	}

	oldForm := "use acme.payments\n\n" +
		"enum Region {\n    US\n    EU\n}\n"
	_, errs := Parse(oldForm)
	want := []struct {
		line, col int
		text      string
	}{{1, 18, "expected `;`"}, {4, 7, "expected `,`"}}
	if len(errs) != len(want) {
		t.Fatalf("errs = %v, want %d", errs, len(want))
	}
	for i, w := range want {
		e := errs[i]
		if e.At.Line != w.line || e.At.Column != w.col || !strings.Contains(e.Msg, w.text) {
			t.Errorf("errs[%d] = %v, want %q at %d:%d", i, e, w.text, w.line, w.col)
		}
	}

	// A route with a response mapping, a block arm, and a declaration end
	// in `}`, and ask for nothing after it.
	braced := "adapter http api {\n    GET \"/a\" -> a() produces \"application/json\" {\n        Ok(x) -> 200 x\n    }\n}\n"
	if _, errs := Parse(braced); len(errs) != 0 {
		t.Errorf("braced: %v", errs)
	}
}
