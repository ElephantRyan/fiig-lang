package runtime

import (
	"fmt"
	"strings"
	"testing"

	"fiig-lang/compiler/types"
)

// ADR 0154 tier 3: a type's JSON decoder must give exactly what readJSON
// and decodeJSON give, the same value or the same error, whether it
// decodes an input itself or gives up and leaves it to them.

var codecProgram = []string{
	`model Order {
    id: string;
    items: List<Item>;
    note: string | None;
    rush: bool;
    region: Region;
    tags: Map<string, int>;
}`,
	`model Item {
    sku: string from json "sku-code";
    quantity: int;
    price: decimal;
    weight: float;
}`,
	`model Node {
    name: string;
    children: List<Node>;
}`,
	`enum Region {
    US,
    EU
}`,
}

func TestTheJSONDecoderMatchesTheTwoPassOne(t *testing.T) {
	in := benchInterp(t, codecProgram...)
	named := func(name string) types.Type {
		d, ok := in.Universe.Lookup(name)
		if !ok {
			t.Fatalf("no %s", name)
		}
		return types.Named{Name: name, Decl: d}
	}
	item := `{"sku-code": "A-1", "quantity": 3, "price": 12.50, "weight": 0.5}`
	order := func(extra string) string {
		return `{"id": "o-1", "items": [` + item + `], "rush": true, "region": "EU", "tags": {"b": 2, "a": 1}` + extra + `}`
	}
	cases := []struct {
		t     types.Type
		input string
	}{
		// Decoded by the new decoder.
		{named("Order"), order("")},
		{named("Order"), order(`, "note": "leave it"`)},
		{named("Order"), order(`, "note": null`)},
		{named("Order"), order(`, "unknown": {"deep": [1, 2, {"x": null}]}`)},
		{named("Order"), " \n" + order("") + "\t "},
		{named("Item"), `{"quantity": -12, "sku-code": "esc\"apedé\n", "price": 1, "weight": 2}`},
		{named("Item"), `{"sku-code": "A", "quantity": 3.0, "price": 1, "weight": 2}`},
		{named("Item"), `{"sku-code": "A", "quantity": 1e3, "price": 1, "weight": 2}`},
		{named("Item"), `{"sku-code": "A", "quantity": 9223372036854775807, "price": 1, "weight": 2}`},
		{named("Node"), `{"name": "root", "children": [{"name": "a", "children": []}, {"name": "b", "children": [{"name": "c", "children": []}]}]}`},
		{types.Generic{Name: "List", Args: []types.Type{named("Item")}}, `[` + item + `, ` + item + `]`},
		{types.Generic{Name: "List", Args: []types.Type{types.Primitive{Name: "int"}}}, `[]`},
		{types.Union{Members: []types.Type{types.Primitive{Name: "string"}, types.NoneType{}}}, `null`},

		// Each an error, which the two-pass decoder reports.
		{named("Order"), order(`, "id": "again"`)},
		{named("Order"), order(`, "x": 1, "x": 2`)},
		{named("Order"), `{"id": "o-1"}`},
		{named("Order"), order("") + ` trailing`},
		{named("Order"), order(`,`)},
		{named("Order"), `[1, 2]`},
		{named("Item"), `{"sku-code": "A", "quantity": 2.5, "price": 1, "weight": 2}`},
		{named("Item"), `{"sku-code": "A", "quantity": 99999999999999999999, "price": 1, "weight": 2}`},
		{named("Item"), `{"sku-code": 7, "quantity": 1, "price": 1, "weight": 2}`},
		{named("Item"), `{"sku-code": "A", "quantity": "1", "price": 1, "weight": 2}`},
		{named("Item"), `{"sku-code": "bad \x01 control", "quantity": 1, "price": 1, "weight": 2}`},
		{named("Item"), "{\"sku-code\": \"bad \xff utf8\", \"quantity\": 1, \"price\": 1, \"weight\": 2}"},
		{named("Item"), `{"sku-code": "A", "quantity": 1, "price": 1, "weight": 2}`},
		{named("Node"), `{"name": "root", "children": [{"name": "a"}]}`},
		{named("Order"), ``},
		{named("Order"), strings.Repeat(`[`, 20000)},
	}
	for i, c := range cases {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			got, gotErr := in.decodeJSONBytes([]byte(c.input), c.t)
			var want Value
			raw, wantErr := readJSON([]byte(c.input))
			if wantErr == nil {
				want, wantErr = decodeJSON(raw, c.t, in.fieldType, "")
			}
			if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
				t.Fatalf("error %v, want %v", gotErr, wantErr)
			}
			if wantErr == nil && !Equal(got, want) {
				t.Fatalf("decoded\n  %s\nwant\n  %s", got, want)
			}
		})
	}
}

// TestTheJSONDecoderDecodesItself checks the new decoder takes the inputs
// it's for, rather than passing every one to the two-pass decoder.
func TestTheJSONDecoderDecodesItself(t *testing.T) {
	in := benchInterp(t, codecProgram...)
	d, _ := in.Universe.Lookup("Node")
	dec := in.jsonDecoder(types.Named{Name: "Node", Decl: d})
	r := &jsonReader{data: []byte(`{"name": "a", "children": [{"name": "b", "children": []}]}`)}
	if _, ok := dec.decode(r, 0); !ok {
		t.Fatal("Node's decoder gave up on a plain Node")
	}
	if _, isModel := dec.(*modelDec); !isModel {
		t.Fatalf("Node's decoder is a %T", dec)
	}
}
