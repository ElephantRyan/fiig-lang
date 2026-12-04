package checker

import (
	"strings"
	"testing"
)

// ADR 0155: an expect's own == or != may compare Results; anywhere else a
// Result is still M1 (ADR 0052 §2.1).
func TestAnExpectComparesResults(t *testing.T) {
	got := checkWithTests(map[string]string{"tests/results.fiig": `test comparesOutcomes {
    expect pay("a") == Ok(None);
    expect pay("b") != Err("declined");
}
`})
	if len(got) != 0 {
		t.Fatalf("want a clean build, got %v", got)
	}
	for _, src := range []string{
		"test inABool {\n    same = pay(\"a\") == Ok(None);\n    expect same;\n}\n",
		"test nested {\n    expect !(pay(\"a\") == Ok(None));\n}\n",
	} {
		got := checkWithTests(map[string]string{"tests/results.fiig": src})
		if len(got) != 1 || got[0].Rule != "M1" || !strings.Contains(got[0].Msg, "holds a Result") {
			t.Errorf("%s: got %v, want one M1", src, got)
		}
	}
}
