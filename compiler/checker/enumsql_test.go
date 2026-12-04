package checker

import (
	"strings"
	"testing"

	"fiig-lang/compiler/syntax"
)

// ADR 0158: Q1 lets SQL text splice an enum's string header field, whose
// values are constants, and records every text the call can be.
func TestSQLSplicesAnEnumsHeaderField(t *testing.T) {
	sortEnum := `enum ShipmentSort(sql: string, rank: int) {
    ByWeight(sql: "weight DESC", rank: 1),
    ByNote(sql: "lower(note), id", rank: 2)
}`
	clean := `gateway sorted(sort: ShipmentSort, dir: ShipmentSort) -> List<Shipment>
    requires Database
{
    return Database.queryMany("SELECT * FROM shipments ORDER BY ${sort.sql}, ${dir.sql} LIMIT ?", 10);
}`
	files := parseAll(t, shipmentModel, shipStateEnum, sortEnum, clean)
	if diags := Check(files, nil); len(diags) != 0 {
		t.Fatalf("want a clean build, got %v", diags)
	}
	var texts []string
	syntax.WalkBlockExprs(files[3].Decls[0].(*syntax.GatewayDecl).Body, func(e syntax.Expr) {
		if call, ok := e.(*syntax.CallExpr); ok && call.SQLTexts != nil {
			texts = call.SQLTexts
		}
	})
	if len(texts) != 4 || texts[0] != "SELECT * FROM shipments ORDER BY weight DESC, weight DESC LIMIT ?" || texts[3] != "SELECT * FROM shipments ORDER BY lower(note), id, lower(note), id LIMIT ?" {
		t.Errorf("SQLTexts = %q, want the four combinations", texts)
	}

	for _, body := range []string{
		`    rows: List<Shipment> = Database.queryMany("SELECT * FROM shipments ORDER BY ${sort}");
    return rows.length();`,
		`    rows: List<Shipment> = Database.queryMany("SELECT * FROM shipments ORDER BY ${sort.rank}");
    return rows.length();`,
		`    rows: List<Shipment> = Database.queryMany("SELECT * FROM shipments ORDER BY ${id}");
    return rows.length();`,
	} {
		src := strings.Replace(gatewayWith(body), "g(id: string)", "g(id: string, sort: ShipmentSort)", 1)
		diags := Check(parseAll(t, shipmentModel, shipStateEnum, sortEnum, src), nil)
		if len(diags) != 1 || diags[0].Rule != "Q1" {
			t.Errorf("%s\ndiags = %v, want one Q1", body, diags)
		}
	}
}
