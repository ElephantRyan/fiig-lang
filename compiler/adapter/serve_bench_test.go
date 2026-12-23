package adapter

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"fiig-lang/compiler/checker"
	"fiig-lang/compiler/parser"
	"fiig-lang/compiler/runtime"
	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// fiig-bench's HTTP scenario (http/scenario.md there): one POST decodes a
// ten-item order, a rule totals it, and the result goes back as JSON. Its
// allocations a request are what drives how often fiig serve collects
// garbage, which is most of its p99 (ADR 0154 tier 3).
var scoringProgram = []string{
	`adapter http scoringApi {
    POST "/score" -> score(order: Order)
            consumes "application/json"
            produces "application/json" {
        Ok(result) -> 200 result,
        Err(error) -> 400 describeScoreError(error)
    }
}`,
	`workflow score(order: Order) -> Result<Scored, ScoreError> {
    return scoreOrder(order);
}`,
	`rule scoreOrder(order: Order) -> Result<Scored, ScoreError> {
    if (order.items.length() == 0) {
        return Err(ScoreError.Invalid("items", "must not be empty"));
    }

    quantity: int = 0;
    totalCents: int = 0;
    for (item in order.items) {
        if (item.quantity < 1) {
            return Err(ScoreError.Invalid("quantity", "must be at least 1"));
        }

        if (item.priceCents < 0) {
            return Err(ScoreError.Invalid("priceCents", "must not be negative"));
        }

        quantity = quantity + item.quantity;
        totalCents = totalCents + item.quantity * item.priceCents;
    }

    tier: string = "bronze";
    if (totalCents >= 100000) {
        tier = "gold";
    } else if (totalCents >= 20000) {
        tier = "silver";
    }

    return Ok(Scored(id: order.id, quantity: quantity, totalCents: totalCents, tier: tier));
}`,
	`model Order {
    id: string;
    items: List<Item>;
}`,
	`model Item {
    sku: string;
    quantity: int;
    priceCents: int;
}`,
	`model Scored {
    id: string;
    quantity: int;
    totalCents: int;
    tier: string;
}`,
	`enum ScoreError {
    Invalid(field: string, reason: string)
}`,
	`conversion describeScoreError(error: ScoreError) -> string {
    return match (error) {
        ScoreError.Invalid(field, reason) -> "${field} ${reason}"
    }
}`,
}

func scoringBody() string {
	var b strings.Builder
	b.WriteString(`{"id": "order-17", "items": [`)
	for i := range 10 {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, `{"sku": "SKU-%05d", "quantity": %d, "priceCents": %d}`, i, i%4+1, 1299+i*250)
	}
	b.WriteString("]}")
	return b.String()
}

func BenchmarkScoringRequest(b *testing.B) {
	h := checkedHandler(b, scoringProgram...)
	body := scoringBody()
	b.ReportAllocs()
	for b.Loop() {
		req := httptest.NewRequest(http.MethodPost, "/score", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
	}
}

// checkedHandler is handlerWithLimits for a program the checker has seen
// first, as fiig serve's has: the checker records each expression's lane,
// and without them nothing compiles typed (ADR 0161).
func checkedHandler(b *testing.B, srcs ...string) http.Handler {
	var files []*syntax.File
	var ad *syntax.AdapterDecl
	for _, src := range srcs {
		f, errs := parser.Parse(src)
		if len(errs) > 0 {
			b.Fatalf("parse: %v", errs)
		}
		files = append(files, f)
		for _, d := range f.Decls {
			if a, ok := d.(*syntax.AdapterDecl); ok {
				ad = a
			}
		}
	}
	if diags := checker.Check(files, nil); len(diags) > 0 {
		b.Fatalf("check: %v", diags)
	}
	u, _ := types.BuildUniverse(files)
	h, err := HTTPHandlerWithLimits(ad, u, runtime.New(u, runtime.NewCapabilityRegistry()), DefaultLimits())
	if err != nil {
		b.Fatal(err)
	}
	return h
}
