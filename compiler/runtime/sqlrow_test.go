package runtime

import (
	"strings"
	"testing"

	"fiig-lang/compiler/types"
)

// ADR 0082 §6-§7 and ADR 0094: a query's rows read into the row type by
// column name, ignoring case and underscores, each value by its field's
// type.

func rowUniverse(t *testing.T) (*types.Universe, types.Type) {
	t.Helper()
	u := universeFromSource(t, `model Parcel {
    id: string;
    weight: decimal;
    grams: float;
    count: int;
    note: string | None;
    state: ParcelState;
    fragile: bool;
    label: bytes;
}`, `enum ParcelState {
    Packed,
    Sent from json "sent"
}`)
	d, _ := u.Lookup("Parcel")
	return u, types.Named{Name: "Parcel", Decl: d}
}

func parcelRow() Record {
	return NewRecord("", nil, map[string]Value{
		"id":      Str("p1"),
		"weight":  Str("19.90"),
		"grams":   Int(250),
		"count":   Int(2),
		"note":    None{},
		"state":   Bytes{B: []byte("sent")},
		"fragile": Int(1),
		"label":   Bytes{B: []byte{0xff, 0x00}},
	})
}

func TestReadRowFillsAModel(t *testing.T) {
	u, parcel := rowUniverse(t)
	v, err := readRow(parcelRow(), parcel, universeFields(u))
	if err != nil {
		t.Fatal(err)
	}
	rec := v.(Record)
	if rec.TypeName() != "Parcel" || rec.Decl() == nil {
		t.Fatalf("got %#v, want a Parcel", v)
	}
	if got := rec.Get("weight").(Decimal).String(); got != "19.90" {
		t.Errorf("weight = %s, want 19.90 with its scale", got)
	}
	if got := rec.Get("grams"); got != Value(Float(250)) {
		t.Errorf("grams = %v, want 250.0", got)
	}
	if got := rec.Get("state").(EnumValue).Variant; got != "Sent" {
		t.Errorf("state = %s, want Sent", got)
	}
	if got := rec.Get("fragile"); got != Value(Bool(true)) {
		t.Errorf("fragile = %v", got)
	}
	if _, isNone := rec.Get("note").(None); !isNone {
		t.Errorf("note = %v, want None", rec.Get("note"))
	}
}

func TestReadRowRefusals(t *testing.T) {
	u, parcel := rowUniverse(t)
	cases := []struct {
		col      string
		v        Value
		fragment string
	}{
		{"weight", Float(19.9), `column "weight" holds REAL 19.9, but Parcel.weight is decimal; a REAL can't be read as a decimal exactly`},
		{"count", Float(3), `holds REAL 3.0, but Parcel.count is int`},
		{"count", Str("3"), `holds TEXT "3", but Parcel.count is int`},
		{"id", None{}, `holds NULL, but Parcel.id is string; only a ` + "`T | None`" + ` field reads NULL`},
		{"id", Bytes{B: []byte{0xff}}, `holds a BLOB of 1 bytes`},
		{"fragile", Int(2), `holds INTEGER 2, but Parcel.fragile is bool`},
		{"state", Str("Sent"), `its variants are spelled Packed, sent`},
		{"weight", Str("heavy"), `it isn't a number`},
		{"grams", Int(1 << 60), `it isn't exact in binary64`},
	}
	for _, tc := range cases {
		row := parcelRow()
		row = row.With(tc.col, tc.v)
		_, err := readRow(row, parcel, universeFields(u))
		if err == nil || !strings.Contains(err.Error(), tc.fragment) {
			t.Errorf("%s = %v: err = %v, want %q", tc.col, tc.v, err, tc.fragment)
		}
	}
}

func TestReadRowChecksColumnsBothWays(t *testing.T) {
	u, parcel := rowUniverse(t)
	missing := parcelRow()
	fields := missing.Fields()
	delete(fields, "label")
	missing = NewRecord("", nil, fields)
	if _, err := readRow(missing, parcel, universeFields(u)); err == nil || !strings.Contains(err.Error(), "Parcel.label has no column") {
		t.Errorf("err = %v, want a missing column", err)
	}
	extra := parcelRow()
	extra = extra.With("key_hash", Str("x"))
	if _, err := readRow(extra, parcel, universeFields(u)); err == nil || !strings.Contains(err.Error(), `column "key_hash" has no field in Parcel`) {
		t.Errorf("err = %v, want an extra column", err)
	}
}

func TestReadRowOneColumn(t *testing.T) {
	v, err := readRow(NewRecord("", nil, map[string]Value{"COUNT(*)": Int(3)}), types.Primitive{Name: "int"}, nil)
	if err != nil || v != Value(Int(3)) {
		t.Fatalf("got %v, %v", v, err)
	}
	_, err = readRow(NewRecord("", nil, map[string]Value{"a": Int(1), "b": Int(2)}), types.Primitive{Name: "int"}, nil)
	if err == nil || !strings.Contains(err.Error(), "returns 2 columns") {
		t.Fatalf("err = %v, want two columns refused", err)
	}
}

// ADR 0094: snake_case, upper case, and Postgres's folded aliases fill a
// camelCase field; an exact name wins; two columns for one field fault.
func TestReadRowMatchesIgnoringCaseAndUnderscores(t *testing.T) {
	u := universeFromSource(t, `model Rating {
    userId: string;
    createdAt: int;
    score: int;
}`)
	d, _ := u.Lookup("Rating")
	rating := types.Named{Name: "Rating", Decl: d}
	for _, cols := range [][3]string{
		{"user_id", "created_at", "score"},
		{"USER_ID", "CREATED_AT", "SCORE"},
		{"userid", "createdat", "score"},
		{"userId", "createdAt", "score"},
	} {
		row := NewRecord("", nil, map[string]Value{cols[0]: Str("u1"), cols[1]: Int(7), cols[2]: Int(9)})
		v, err := readRow(row, rating, universeFields(u))
		if err != nil {
			t.Fatalf("%v: %v", cols, err)
		}
		if got := v.(Record).Get("userId"); got != Value(Str("u1")) {
			t.Errorf("%v: userId = %v", cols, got)
		}
	}
	both := NewRecord("", nil, map[string]Value{"user_id": Str("a"), "userid": Str("b"), "created_at": Int(1), "score": Int(1)})
	if _, err := readRow(both, rating, universeFields(u)); err == nil || !strings.Contains(err.Error(), `columns "user_id" and "userid" both fill Rating.userId`) {
		t.Errorf("err = %v, want two columns for one field", err)
	}
	missing := NewRecord("", nil, map[string]Value{"user_id": Str("a"), "score": Int(1)})
	if _, err := readRow(missing, rating, universeFields(u)); err == nil || !strings.Contains(err.Error(), "Rating.createdAt has no column (looked for createdAt or created_at)") {
		t.Errorf("err = %v, want the spellings looked for", err)
	}
}

// Hearsay: an optional field with no column says how to give it one.
func TestAMissingOptionalColumnSaysSelectNull(t *testing.T) {
	u := universeFromSource(t, `model Row {
    id: string;
    via: string | None;
}`)
	d, _ := u.Lookup("Row")
	row := NewRecord("", nil, map[string]Value{"id": Str("r1")})
	_, err := readRow(row, types.Named{Name: "Row", Decl: d}, universeFields(u))
	if err == nil || !strings.Contains(err.Error(), "select NULL AS via") {
		t.Fatalf("err = %v, want the NULL AS hint", err)
	}
}

// fiig-bench G7: a query's rows share a shape, which readQuery matches to
// the model once; it reads what readRow reads and refuses what it refuses.
func TestAQueryReadsItsRowsAsReadRowDoes(t *testing.T) {
	u := universeFromSource(t, `model Rating {
    userId: string;
    createdAt: int;
    score: int;
}`)
	d, _ := u.Lookup("Rating")
	rating := types.Named{Name: "Rating", Decl: d}
	in := New(u, nil)
	rows := func(names []string, vals ...[]Value) List {
		shape := ShapeNamed("", names)
		list := List{}
		for _, row := range vals {
			list.Elems = append(list.Elems, RecordOf(shape, row))
		}
		return list
	}
	for _, c := range []struct {
		names []string
		vals  [][]Value
	}{
		{[]string{"user_id", "created_at", "score"}, [][]Value{{Str("u1"), Int(7), Int(9)}, {Str("u2"), Int(8), Int(10)}}},
		{[]string{"userId", "createdAt", "score"}, [][]Value{{Str("u1"), Int(7), Int(9)}}},
		{[]string{"user_id", "userid", "score"}, [][]Value{{Str("a"), Str("b"), Int(1)}}},
		{[]string{"user_id", "score"}, [][]Value{{Str("a"), Int(1)}}},
		{[]string{"user_id", "created_at", "score", "extra"}, [][]Value{{Str("a"), Int(1), Int(2), Int(3)}}},
		{[]string{"user_id", "created_at", "score"}, [][]Value{{Str("a"), Str("late"), Int(2)}}},
		{[]string{"user_id", "created_at", "score"}, [][]Value{{Str("a"), nil, Int(2)}}},
	} {
		list := rows(c.names, c.vals...)
		got, fault := in.readQuery("queryMany", list, rating)
		for i, e := range list.Elems {
			want, err := readRow(e.(Record), rating, universeFields(u))
			if err != nil {
				if fault == nil || !strings.Contains(fault.Error(), err.Error()) {
					t.Errorf("%v: fault = %v, want %v", c.names, fault, err)
				}
				break
			}
			if fault != nil {
				t.Fatalf("%v: %v", c.names, fault)
			}
			if r := got.(List).Elems[i]; !Equal(r, want) || r.(Record).Shape() != want.(Record).Shape() {
				t.Errorf("%v row %d: got %v, want %v", c.names, i, r, want)
			}
		}
	}
}
