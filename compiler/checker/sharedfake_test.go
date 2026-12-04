package checker

import (
	"strings"
	"testing"
)

// ADR 0157: a package's shared fakes live in its Fakes.fiig and are checked
// once there. A second one of a target is T4; one anywhere else, or a test
// in Fakes.fiig, is T2; one a test doesn't reach isn't T5.
func TestSharedFakes(t *testing.T) {
	ledger := "fake Ledger {\n    gateway record(entry: string) -> Result<None, string> {\n        return Ok(None);\n    }\n}\n"
	got := checkWithTests(map[string]string{
		"tests/Fakes.fiig": ledger,
		"tests/pays.fiig":  "test paysWithTheSharedFake {\n    expect pay(\"a\") == Ok(None);\n    expect calls(Ledger.record) == 1;\n}\n",
		"tests/other.fiig": "test reachesNoLedger {\n    expect double(2) == 4;\n}\n",
	})
	if len(got) != 0 {
		t.Fatalf("want a clean build, got %v", got)
	}
	for _, tc := range []struct {
		name     string
		extra    map[string]string
		rule     string
		fragment string
	}{
		{"two shared fakes of one target", map[string]string{
			"tests/Fakes.fiig": ledger + "\n" + ledger,
		}, "T4", "already has a shared fake"},
		{"a shared fake in a test's file", map[string]string{
			"tests/pays.fiig": ledger + "\ntest a {\n    expect pay(\"a\") == Ok(None);\n}\n",
		}, "T2", "lives in its package's Fakes.fiig"},
		{"a test in Fakes.fiig", map[string]string{
			"tests/Fakes.fiig": ledger + "\ntest a {\n    expect true;\n}\n",
		}, "T2", "holds only shared fakes"},
		{"a shared fake outside test/", map[string]string{
			"rules/shared.fiig": ledger + "\nrule triple(n: int) -> int {\n    return n * 3;\n}\n",
		}, "T2", "legal only in a test file"},
		{"a shared fake of the wrong shape", map[string]string{
			"tests/Fakes.fiig": "fake Ledger {\n    entry: \"x\";\n}\n",
		}, "T4", "which has operations, not values"},
	} {
		got := checkWithTests(tc.extra)
		found := false
		for _, d := range got {
			found = found || (d.Rule == tc.rule && strings.Contains(d.Msg, tc.fragment))
		}
		if !found {
			t.Errorf("%s: got %v, want a %s containing %q", tc.name, got, tc.rule, tc.fragment)
		}
	}
}
