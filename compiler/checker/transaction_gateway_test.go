package checker

import "testing"

// ADR 0163: a gateway marked `requires Database transaction` is called
// only inside a transaction block (C9).

const lockGateways = `gateway lockOrder(id: string) -> int | None
    requires Database transaction
{
    return Database.queryOne("SELECT 1 FROM orders WHERE id = ? FOR UPDATE", id);
}`

const plainGateway = `gateway saveOrder(id: string) -> int
    requires Database
{
    return Database.execute("INSERT INTO orders (id) VALUES (?)", id);
}`

func checkLocking(t *testing.T, srcs ...string) map[string]int {
	t.Helper()
	got := rules(Check(parseAll(t, append([]string{lockGateways, plainGateway}, srcs...)...), nil))
	return got
}

func TestAGatewayThatNeedsATransactionIsCalledInOne(t *testing.T) {
	got := checkLocking(t, `activity place(id: string) -> int {
    transaction Database {
        lockOrder(id);
        return saveOrder(id);
    }
}`)
	if got["C9"] != 0 {
		t.Fatalf("rules = %v, want no C9 inside the block", got)
	}
}

func TestAGatewayThatNeedsATransactionOutsideOneIsC9(t *testing.T) {
	got := checkLocking(t, `activity place(id: string) -> int {
    lockOrder(id);
    return saveOrder(id);
}`)
	if got["C9"] != 1 {
		t.Fatalf("rules = %v, want one C9", got)
	}
}

func TestASavepointCallIsInsideItsTransaction(t *testing.T) {
	got := checkLocking(t, `gateway claim(id: string) -> Result<int, string>
    requires Database transaction
{
    return Ok(Database.execute("UPDATE orders SET claimed = 1 WHERE id = ?", id));
}`, `activity place(id: string) -> Result<int, string> {
    transaction Database {
        claimed = savepoint claim(id);
        return claimed;
    }
}`)
	if len(got) != 0 {
		t.Fatalf("rules = %v, want no C9 for a savepoint in the block", got)
	}
}

// A readOnly block is a transaction; a marked gateway that only reads may
// be called in one.
func TestAReadOnlyBlockIsATransaction(t *testing.T) {
	got := checkLocking(t, `activity peek(id: string) -> int | None {
    transaction Database readOnly {
        return lockOrder(id);
    }
}`)
	if got["C9"] != 0 || got["C8"] != 0 {
		t.Fatalf("rules = %v, want neither C9 nor C8", got)
	}
}

// ADR 0163 open question 2: a helper is checked apart from where it is
// called, so its call is reported, and moves into the block.
func TestAnActivityHelperCallingAMarkedGatewayIsC9(t *testing.T) {
	got := checkLocking(t, `activity place(id: string) -> int {
    transaction Database {
        lock(id);
        return saveOrder(id);
    }
}

private {
    lock(id: string) -> int | None {
        return lockOrder(id);
    }
}`)
	if got["C9"] != 1 {
		t.Fatalf("rules = %v, want one C9 in the helper", got)
	}
}

func TestATestWrapsAMarkedGateway(t *testing.T) {
	got := checkLocking(t, `test locks {
    transaction Database {
        expect lockOrder("o1") is None;
    }
}`, `test forgets {
    expect lockOrder("o1") is None;
}`)
	if got["C9"] != 1 {
		t.Fatalf("rules = %v, want one C9, for the test without a block", got)
	}
}
