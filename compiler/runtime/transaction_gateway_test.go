package runtime

import (
	"context"
	"strings"
	"testing"
)

// ADR 0163 §3: a gateway marked `transaction` run as the entry point, where
// no checker sees the call, faults with no transaction open; called from
// an activity's transaction block, it runs.
func TestAnEntryGatewayThatNeedsATransactionFaultsOutsideOne(t *testing.T) {
	u := universeFromSource(t, `gateway lockOrder(id: string) -> int | None requires Database transaction {
    return Database.queryOne("SELECT 1 FROM orders WHERE id = ? FOR UPDATE", id);
}`, `activity place(id: string) -> int | None {
    transaction Database {
        return lockOrder(id);
    }
}`)
	caps := NewCapabilityRegistry()
	caps.Register("Database", newFakeDatabase())
	in := newTestInterp(u, caps)

	_, fault := in.Call(context.Background(), "lockOrder", map[string]Value{"id": Str("o1")})
	if fault == nil || !strings.Contains(fault.Error(), "lockOrder requires a Database transaction") {
		t.Fatalf("fault = %v, want the ADR 0163 fault", fault)
	}
	if _, fault := in.Call(context.Background(), "place", map[string]Value{"id": Str("o1")}); fault != nil {
		t.Fatalf("place: %v", fault)
	}
}
