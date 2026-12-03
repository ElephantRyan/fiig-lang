package format

import (
	"strings"
	"testing"
)

// ADR 0118: fiig fmt writes a stream route's header and key arguments.
func TestFormatKeepsStreamHeaderAndKeyArguments(t *testing.T) {
	src := `adapter stream OrderIntake {
    source "orders" group "intake" from earliest key orderId -> placeOrder(order: OrderPlaced, traceId: string | None from header "trace-id", orderKey: string from key) {
        Ok(_) -> ack,
        Err(_) -> deadLetter "orders.failed"
    }
    source "raw" group "intake" from latest -> keep(b: bytes, k: bytes | None from key) {
        _ -> ack
    }
}
`
	got, errs := Format(src)
	if len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
	again, _ := Format(got)
	if again != got {
		t.Errorf("not stable:\n%s\nthen\n%s", got, again)
	}
	for _, want := range []string{`traceId: string | None from header "trace-id"`, "orderKey: string from key", "k: bytes | None from key"} {
		if !strings.Contains(got, want) {
			t.Errorf("formatted source lacks %q:\n%s", want, got)
		}
	}
}
