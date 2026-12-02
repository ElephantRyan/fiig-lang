package checker

import (
	"strings"
	"testing"
)

// ADR 0119: savepoints (C6, C7) and read-only transactions (C8).

const savepointGateways = `gateway importOrder(id: string) -> Result<string, string>
    requires Database
{
    Database.execute("INSERT INTO orders (id) VALUES (?)", id);
    return Ok(id);
}`

const savepointReader = `gateway countOrders() -> int | None
    requires Database
{
    return Database.queryOne("SELECT COUNT(*) FROM orders");
}`

// writesThroughHelper writes in a private helper, which C8 follows.
const savepointHelperWriter = `gateway touch(id: string) -> int
    requires Database
{
    return bump(id);
}

private {
    bump(id: string) -> int {
        return Database.execute("UPDATE orders SET seen = 1 WHERE id = ?", id);
    }
}`

func checkActivity(t *testing.T, body string) []Diagnostic {
	t.Helper()
	return Check(parseAll(t, savepointGateways, savepointReader, savepointHelperWriter,
		"activity run(ids: List<string>) -> int {\n"+body+"\n}"), nil)
}

func TestASavepointInATransactionChecks(t *testing.T) {
	diags := checkActivity(t, `    kept: int = 0;
    transaction Database {
        for (id in ids) {
            outcome = savepoint importOrder(id);
            match (outcome) {
                Ok(_) -> {
                    kept = kept + 1;
                },
                Err(_) -> None
            }
            typed: Result<string, string> = savepoint importOrder(id);
            match (typed) {
                Ok(_) -> None,
                Err(_) -> None
            }
        }
    }
    total: int = 0;
    transaction Database serializable readOnly retry(attempts: 2) {
        total = countOrders() ?? 0;
    }
    return kept + total;`)
	if len(diags) != 0 {
		t.Fatalf("diags = %+v", diags)
	}
}

func TestSavepointMistakes(t *testing.T) {
	for _, tc := range []struct {
		name, body, rule, msg string
	}{
		{"outside a transaction is C6", `    outcome = savepoint importOrder("a");
    return 0;`, "C6", "outside a transaction block"},
		{"in a concurrent body is C7", `    transaction Database {
        results = concurrent(id in ids): savepoint importOrder(id);
    }
    return 0;`, "C7", "inside a concurrent body"},
		{"not a statement's whole value", `    transaction Database {
        match (savepoint importOrder("a")) {
            Ok(_) -> None,
            Err(_) -> None
        }
    }
    return 0;`, "", "a statement's whole value"},
		{"alone, its Result is dropped", `    transaction Database {
        savepoint importOrder("a");
    }
    return 0;`, "F1", "left unhandled"},
		{"a call with no Result", `    transaction Database {
        n = savepoint countOrders();
    }
    return 0;`, "", "wraps a call that returns a Result"},
		{"readOnly calling a writer is C8", `    transaction Database readOnly {
        outcome = importOrder("a");
    }
    return 0;`, "C8", `may not call "importOrder"`},
		{"readOnly calling a helper's writer is C8", `    transaction Database readOnly {
        n = touch("a");
    }
    return 0;`, "C8", `may not call "touch"`},
	} {
		diags := checkActivity(t, tc.body)
		found := false
		for _, d := range diags {
			if d.Rule == tc.rule && strings.Contains(d.Msg, tc.msg) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no %q diagnostic containing %q in %+v", tc.name, tc.rule, tc.msg, diags)
		}
	}
}

// A gateway's own readOnly block may not call its capability's execute.
func TestAReadOnlyGatewayMayNotExecute(t *testing.T) {
	diags := Check(parseAll(t, `gateway sneak(id: string) -> int
    requires Database
{
    n: int = 0;
    transaction Database readOnly {
        n = Database.execute("DELETE FROM orders WHERE id = ?", id);
    }
    return n;
}`), nil)
	if rules(diags)["C8"] != 1 {
		t.Fatalf("diags = %+v, want one C8", diags)
	}
}
