package checker

import (
	"strings"
	"testing"

	"fiig-lang/compiler/parser"
)

// ADR 0111: stream routes, bug classes I1-I4.

const streamModels = `model OrderPlaced {
    orderId: string;
    quantity: int;
    lines: List<string>;
    weight: float;
}`

const streamErrors = `enum OrderError {
    OutOfStock(sku: string),
    Invalid(reason: string)
}`

const placeOrder = `workflow placeOrder(order: OrderPlaced) -> Result<None, OrderError> {
    return Ok(None);
}`

const placeRaw = `workflow placeRaw(payload: bytes) -> Result<None, OrderError> {
    return Ok(None);
}`

const placeTraced = `workflow placeTraced(order: OrderPlaced, traceId: string | None, orderKey: string, raw: bytes | None, count: int) -> Result<None, OrderError> {
    return Ok(None);
}`

func checkStream(t *testing.T, adapter string) []Diagnostic {
	t.Helper()
	return checkSrc(t, streamModels, streamErrors, placeOrder, placeRaw, placeTraced, adapter)
}

// ADR 0118: the arguments other than the element come from a header or
// the key, as string or bytes, either optional (I11), and the route binds
// every parameter (I3).
func TestStreamRoutesBindHeadersAndTheKey(t *testing.T) {
	good := `adapter stream Intake {
    source "orders" group "intake" from earliest key orderId -> placeTraced(
        traceId: string | None from header "trace-id",
        order: OrderPlaced,
        orderKey: string from key,
        raw: bytes | None from header "raw",
        count: int from header "count"
    ) {
        _ -> ack
    }
}`
	diags := checkStream(t, good)
	// count is int, which a header can't hold; everything else checks.
	if len(diags) != 1 {
		t.Fatalf("diags = %v, want only count's I11", diags)
	}
	wantDiag(t, diags, "I11", `"count" comes from header "count", which is bytes as the source carried it, so it is string (read as UTF-8) or bytes`)

	cases := []struct{ name, route, rule, fragment string }{
		{"two elements", `source "orders" group "intake" from earliest key orderId -> placeTraced(order: OrderPlaced, traceId: string | None, orderKey: string from key, raw: bytes | None from key, count: int from key) { _ -> ack }`, "I3", "binds exactly one element, the argument without `from`, and this one binds 2"},
		{"no element", `source "orders" group "intake" from earliest -> placeRaw(payload: bytes from key) { _ -> ack }`, "I3", "this one binds 0"},
		{"a parameter unbound", `source "orders" group "intake" from earliest key orderId -> placeTraced(order: OrderPlaced, orderKey: string from key) { _ -> ack }`, "I3", "workflow placeTraced takes 5 parameter(s), and the route binds 2"},
		{"a key it can't hold", `source "orders" group "intake" from earliest key orderId -> placeTraced(order: OrderPlaced, traceId: string | None from header "t", orderKey: string from key, raw: bytes | None from header "r", count: int from key) { _ -> ack }`, "I11", `"count" comes from the element's key`},
		{"an empty header name", `source "orders" group "intake" from earliest key orderId -> placeTraced(order: OrderPlaced, traceId: string | None from header "", orderKey: string from key, raw: bytes | None from header "r", count: int from key) { _ -> ack }`, "I11", "comes from a header with no name"},
		{"a cookie", `source "orders" group "intake" from earliest key orderId -> placeTraced(order: OrderPlaced, traceId: string | None from cookie "t", orderKey: string from key, raw: bytes | None from header "r", count: int from key) { _ -> ack }`, "", "a stream has no cookies"},
		{"types disagree", `source "orders" group "intake" from earliest key orderId -> placeTraced(order: OrderPlaced, traceId: string from header "t", orderKey: string from key, raw: bytes | None from header "r", count: int from key) { _ -> ack }`, "A1", `route argument "traceId" is string, but placeTraced's parameter is string | None`},
		{"given twice", `source "orders" group "intake" from earliest key orderId -> placeTraced(order: OrderPlaced, orderKey: string from key, orderKey: string from key) { _ -> ack }`, "", `route argument "orderKey" is given twice`},
		{"a principal", `source "orders" group "intake" from earliest key orderId -> placeOrder(order: OrderPlaced, me) { _ -> ack }`, "", "a stream route has no principal"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			diags := checkStream(t, "adapter stream Intake {\n    "+c.route+"\n}")
			found := false
			for _, d := range diags {
				found = found || (d.Rule == c.rule && strings.Contains(d.Msg, c.fragment))
			}
			if !found {
				t.Errorf("diags = %v, want %s containing %q", diags, c.rule, c.fragment)
			}
		})
	}
}

func TestStreamRoutesCheck(t *testing.T) {
	good := []string{
		`adapter stream Intake {
    source "orders" group "intake" from earliest key orderId -> placeOrder(order: OrderPlaced) {
        Ok(_) -> ack,
        Err(OrderError.OutOfStock(_)) -> retry(attempts: 5) else deadLetter "orders.failed",
        Err(OrderError.Invalid(reason)) -> deadLetter "orders.invalid"
    }
}`,
		`adapter stream Intake {
    source "orders" group "intake" from earliest key quantity -> placeOrder(order: OrderPlaced) {
        Ok(_) -> ack,
        Err(_) -> halt
    }
}`,
		`adapter stream Raw {
    source "raw" group "intake" from earliest -> placeRaw(payload: bytes) {
        _ -> ack
    }
}`,
	}
	for _, src := range good {
		if diags := checkStream(t, src); len(diags) > 0 {
			t.Errorf("diags = %v for\n%s", diags, src)
		}
	}
}

func TestStreamRouteBugClasses(t *testing.T) {
	cases := []struct{ name, route, rule, fragment string }{
		{"no key", `source "orders" group "intake" from earliest -> placeOrder(order: OrderPlaced) { _ -> ack }`, "I1", "names the field that identifies an element"},
		{"key isn't a field", `source "orders" group "intake" from earliest key id -> placeOrder(order: OrderPlaced) { _ -> ack }`, "I1", `key "id" isn't a field of OrderPlaced`},
		{"key text can't carry", `source "orders" group "intake" from earliest key lines -> placeOrder(order: OrderPlaced) { _ -> ack }`, "I1", `key "lines" is List<string>`},
		{"key is a float", `source "orders" group "intake" from earliest key weight -> placeOrder(order: OrderPlaced) { _ -> ack }`, "I1", `a float is never a key`},
		{"key on bytes", `source "raw" group "intake" from earliest key id -> placeRaw(payload: bytes) { _ -> ack }`, "I1", "has no fields, so the route has no key"},
		{"no mapping", `source "orders" group "intake" from earliest key orderId -> placeOrder(order: OrderPlaced);`, "I2", "has no mapping"},
		{"missing variant", `source "orders" group "intake" from earliest key orderId -> placeOrder(order: OrderPlaced) {
            Ok(_) -> ack,
            Err(OrderError.Invalid(_)) -> halt
        }`, "I2", "doesn't say what happens to Err(OutOfStock)"},
		{"missing Ok", `source "orders" group "intake" from earliest key orderId -> placeOrder(order: OrderPlaced) { Err(_) -> halt }`, "I2", "doesn't say what happens to Ok"},
		{"no attempts", `source "orders" group "intake" from earliest key orderId -> placeOrder(order: OrderPlaced) {
            Ok(_) -> ack,
            Err(_) -> retry(attempts: 0)
        }`, "I2", "the limit is at least 1"},
		{"two arguments", `source "orders" group "intake" from earliest key orderId -> placeOrder(order: OrderPlaced, extra: int) { _ -> ack }`, "I3", "binds exactly one element"},
	}
	cases = append(cases,
		struct{ name, route, rule, fragment string }{"no group", `source "orders" from earliest key orderId -> placeOrder(order: OrderPlaced) { _ -> ack }`, "I8", "names no consumer group"},
		struct{ name, route, rule, fragment string }{"no start", `source "orders" group "intake" key orderId -> placeOrder(order: OrderPlaced) { _ -> ack }`, "I8", "doesn't say where a new group starts"},
	)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			diags := checkStream(t, "adapter stream Intake {\n    "+c.route+"\n}")
			found := false
			for _, d := range diags {
				found = found || (d.Rule == c.rule && strings.Contains(d.Msg, c.fragment))
			}
			if !found {
				t.Errorf("diags = %v, want %s containing %q", diags, c.rule, c.fragment)
			}
		})
	}
}

func TestStreamElementMustBeAModelOrBytes(t *testing.T) {
	diags := checkSrc(t, streamErrors, `workflow count(n: int) -> Result<None, OrderError> {
    return Ok(None);
}`, `adapter stream Counts {
    source "counts" group "intake" from earliest -> count(n: int) { _ -> ack }
}`)
	wantDiag(t, diags, "I4", `the element "n" is int`)
}

func TestStreamMappingTakesOnlyDispositions(t *testing.T) {
	_, errs := parser.Parse(`adapter stream Intake {
    source "orders" group "intake" from earliest key orderId -> placeOrder(order: OrderPlaced) {
        Ok(_) -> 200
    }
}`)
	if len(errs) == 0 || !strings.Contains(errs[0].Msg, "expected 'ack', 'retry', 'halt', or 'deadLetter'") {
		t.Errorf("errs = %v", errs)
	}
}
