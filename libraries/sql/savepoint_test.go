package sql

import (
	"context"
	"strings"
	"testing"

	"fiig-lang/compiler/checker"
	"fiig-lang/compiler/parser"
	"fiig-lang/compiler/runtime"
	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// ADR 0119 against real SQLite: a savepoint undoes one call's work and
// keeps the transaction's, and a readOnly transaction faults on a write
// and leaves its connection writable for the next caller.

var savepointSources = []string{
	`enum ImportError {
    BadQuantity(order: string)
}`,
	`model Line {
    sku: string;
    quantity: int;
}`,
	`model OrderRow {
    id: string;
    lines: List<Line>;
}`,
	`gateway importOrder(row: OrderRow) -> Result<string, ImportError>
    requires Database
{
    Database.execute("INSERT INTO orders (id) VALUES (?)", row.id);
    for (line in row.lines) {
        if (line.quantity < 1) {
            return Err(ImportError.BadQuantity(order: row.id));
        }
        Database.execute("INSERT INTO order_lines (order_id, sku, quantity) VALUES (?, ?, ?)", row.id, line.sku, line.quantity);
    }
    return Ok(row.id);
}`,
	`gateway countOrders() -> int | None
    requires Database
{
    return Database.queryOne("SELECT COUNT(*) FROM orders");
}`,
	`gateway countLines() -> int | None
    requires Database
{
    return Database.queryOne("SELECT COUNT(*) FROM order_lines");
}`,
	`gateway addOrder(id: string) -> int
    requires Database
{
    return Database.execute("INSERT INTO orders (id) VALUES (?)", id);
}`,
	`gateway sneakWrite() -> string | None
    requires Database
{
    return Database.queryOne("INSERT INTO orders (id) VALUES ('sneaky') RETURNING id");
}`,
	`activity importAll() -> int {
    rows = [
        OrderRow(id: "a", lines: [Line(sku: "x", quantity: 1)]),
        OrderRow(id: "b", lines: [Line(sku: "x", quantity: 2), Line(sku: "y", quantity: 0)]),
        OrderRow(id: "c", lines: [Line(sku: "z", quantity: 3)])
    ];
    imported: int = 0;
    transaction Database {
        for (row in rows) {
            outcome = savepoint importOrder(row);
            match (outcome) {
                Ok(_) -> {
                    imported = imported + 1;
                },
                Err(_) -> None
            }
        }
    }
    return imported;
}`,
	`activity report() -> int {
    total: int = 0;
    transaction Database serializable readOnly {
        total = (countOrders() ?? 0) + (countLines() ?? 0);
    }
    return total;
}`,
	`activity writeWhileReading() -> string {
    written: string = "";
    transaction Database readOnly {
        written = sneakWrite() ?? "";
    }
    return written;
}`,
}

func savepointInterp(t *testing.T) *runtime.Interp {
	t.Helper()
	files := make([]*syntax.File, len(savepointSources))
	for i, src := range savepointSources {
		f, errs := parser.Parse(src)
		if len(errs) > 0 {
			t.Fatalf("parse %d: %v", i, errs)
		}
		files[i] = f
	}
	if diags := checker.Check(files, nil); len(diags) > 0 {
		t.Fatalf("check: %v", diags)
	}
	u, _ := types.BuildUniverse(files)
	db := openTestDB(t)
	// One connection, so the readOnly test sees the pool hand the same one
	// back.
	db.SetMaxOpenConns(1)
	for _, stmt := range []string{
		`CREATE TABLE orders (id TEXT PRIMARY KEY)`,
		`CREATE TABLE order_lines (order_id TEXT, sku TEXT, quantity INTEGER)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { db.Exec("DROP TABLE orders"); db.Exec("DROP TABLE order_lines") })
	caps := runtime.NewCapabilityRegistry()
	caps.Register("Database", New(db))
	return runtime.New(u, caps)
}

func callInt(t *testing.T, in *runtime.Interp, name string) int64 {
	t.Helper()
	v, f := in.Call(context.Background(), name, map[string]runtime.Value{})
	if f != nil {
		t.Fatalf("%s: %v", name, f)
	}
	return int64(v.(runtime.Int))
}

func TestASavepointUndoesOneRowAndKeepsTheRest(t *testing.T) {
	in := savepointInterp(t)
	if got := callInt(t, in, "importAll"); got != 2 {
		t.Fatalf("imported %d rows, want 2", got)
	}
	// a and c, with one line each: b's order row and first line were
	// rolled back to its savepoint, and the transaction still committed.
	if got := callInt(t, in, "countOrders"); got != 2 {
		t.Errorf("%d orders, want 2", got)
	}
	if got := callInt(t, in, "countLines"); got != 2 {
		t.Errorf("%d lines, want 2", got)
	}
}

func TestAReadOnlyTransactionReadsAndRefusesAWrite(t *testing.T) {
	in := savepointInterp(t)
	callInt(t, in, "importAll")
	if got := callInt(t, in, "report"); got != 4 {
		t.Errorf("report = %d, want 4", got)
	}
	_, f := in.Call(context.Background(), "writeWhileReading", map[string]runtime.Value{})
	if f == nil || !strings.Contains(strings.ToLower(f.Message), "readonly") && !strings.Contains(strings.ToLower(f.Message), "read-only") && !strings.Contains(strings.ToLower(f.Message), "read only") {
		t.Fatalf("a write in a readOnly transaction: fault = %v, want SQLite's read-only refusal", f)
	}
	// The connection is writable again once the transaction ends.
	v, f := in.Call(context.Background(), "addOrder", map[string]runtime.Value{"id": runtime.Str("d")})
	if f != nil || !runtime.Equal(v, runtime.Int(1)) {
		t.Fatalf("a write after the readOnly transaction: %v, %v", v, f)
	}
}
