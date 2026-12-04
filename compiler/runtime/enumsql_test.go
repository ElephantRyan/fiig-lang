package runtime

import (
	"context"
	"testing"
)

// ADR 0158: a query that splices an enum's header field sends the variant's
// text, and still binds its values.
func TestASplicedEnumFieldIsTheVariantsText(t *testing.T) {
	src := []string{
		"enum ItemSort(sql: string) {\n    ByName(sql: \"lower(name), id\"),\n    Newest(sql: \"created_at DESC\")\n}",
		"gateway deleteFirst(sort: ItemSort, owner: string) -> int requires Database {\n    return Database.execute(\"DELETE FROM item WHERE id IN (SELECT id FROM item WHERE owner = ? ORDER BY ${sort.sql} LIMIT 1)\", owner);\n}",
		"activity deleteNewest(owner: string) -> int {\n    return deleteFirst(ItemSort.Newest, owner);\n}",
	}
	for _, walk := range []bool{false, true} {
		var sent []Value
		in := checkedInterp(t, src...)
		in.walkOnly = walk
		in.Capabilities.Register("Database", FuncProvider{"execute": func(_ context.Context, args []Value) (Value, *Fault) {
			sent = args
			return Int(1), nil
		}})
		if _, fault := in.Call(context.Background(), "deleteNewest", map[string]Value{"owner": Str("o1")}); fault != nil {
			t.Fatalf("walk %v: %v", walk, fault)
		}
		want := "DELETE FROM item WHERE id IN (SELECT id FROM item WHERE owner = ? ORDER BY created_at DESC LIMIT 1)"
		if len(sent) != 2 || sent[0] != Str(want) || sent[1] != Str("o1") {
			t.Errorf("walk %v: sent %v, want %q and o1", walk, sent, want)
		}
	}
}
