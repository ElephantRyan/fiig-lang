package parser

import (
	"strings"
	"testing"

	"fiig-lang/compiler/syntax"
)

// ADR 0118 §1: a stream route's argument may come from a header or the
// element's key, which has no name.
func TestParseStreamRouteHeaderAndKey(t *testing.T) {
	f, errs := Parse(`adapter stream OrderIntake {
    source "orders" group "intake" from earliest key orderId -> placeOrder(order: OrderPlaced, traceId: string | None from header "trace-id", orderKey: string from key) {
        Ok(_) -> ack,
        Err(_) -> deadLetter "orders.failed"
    }
}`)
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	route := f.Decls[0].(*syntax.AdapterDecl).Routes[0]
	if len(route.Args) != 3 {
		t.Fatalf("got %d args, want 3", len(route.Args))
	}
	if a := route.Args[0]; a.Source != "" {
		t.Errorf("order = %+v, want no source", a)
	}
	if a := route.Args[1]; a.Source != "header" || a.SourceName != "trace-id" {
		t.Errorf("traceId = %+v", a)
	}
	if a := route.Args[2]; a.Source != "key" || a.SourceName != "" {
		t.Errorf("orderKey = %+v", a)
	}
	if route.Key == nil || route.Key.Name != "orderId" {
		t.Errorf("route key = %+v", route.Key)
	}
	if _, errs := Parse(`adapter stream A {
    source "s" group "g" from earliest -> w(p: bytes, k: string from partition) {
        _ -> ack
    }
}`); len(errs) == 0 || !strings.Contains(errs[0].Msg, "expected 'header', 'cookie', or 'key' after 'from'") {
		t.Errorf("errs = %v", errs)
	}
}
