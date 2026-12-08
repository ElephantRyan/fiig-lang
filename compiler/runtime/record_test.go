package runtime

import (
	"testing"

	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// ADR 0162: a record is its shape and slots. A model's records share one
// shape; a record is equal to, and hashes as, any other of the same type
// and fields, whatever its shape.
func TestRecordsShareTheirModelsShape(t *testing.T) {
	u, _ := types.BuildUniverse([]*syntax.File{mustParseFile(t, "model Point {\n    x: int;\n    y: int;\n}")})
	decl, _ := u.Lookup("Point")
	point := decl.(*syntax.ModelDecl)

	a := NewRecord("Point", point, map[string]Value{"x": Int(1), "y": Int(2)})
	b := NewRecord("Point", point, map[string]Value{"y": Int(2), "x": Int(1)})
	if a.Shape() != ShapeOf(point) || b.Shape() != a.Shape() {
		t.Fatalf("shapes %p and %p, want both %p", a.Shape(), b.Shape(), ShapeOf(point))
	}
	if got := a.Shape().Names; len(got) != 2 || got[0] != "x" || got[1] != "y" {
		t.Errorf("Names = %v, want [x y], in declared order", got)
	}

	// The same fields with no model: another shape, but equal.
	loose := NewRecord("Point", nil, map[string]Value{"x": Int(1), "y": Int(2)})
	if loose.Shape() == a.Shape() {
		t.Error("a record with no model has its model's shape")
	}
	if !Equal(a, loose) || !Equal(loose, a) || hashValue(a) != hashValue(loose) {
		t.Errorf("%s and %s: equal %v, hashes %x and %x", a, loose, Equal(a, loose), hashValue(a), hashValue(loose))
	}
	if Equal(a, NewRecord("Point", point, map[string]Value{"x": Int(1), "y": Int(3)})) {
		t.Error("records with different fields are equal")
	}
	if Equal(a, NewRecord("Other", nil, map[string]Value{"x": Int(1), "y": Int(2)})) {
		t.Error("records of different types are equal")
	}
	if Equal(a, NewRecord("Point", nil, map[string]Value{"x": Int(1)})) {
		t.Error("a record equals one with fewer fields")
	}

	// With copies: a is unchanged, and the copy keeps the shape.
	c := a.With("x", Int(9))
	if a.Get("x") != Int(1) || c.Get("x") != Int(9) || c.Shape() != a.Shape() {
		t.Errorf("With: a = %s, c = %s", a, c)
	}
	// A field the shape lacks: a new shape, and still a Point.
	d := a.With("z", Int(3))
	if d.Get("z") != Int(3) || d.TypeName() != "Point" || d.Len() != 3 || a.Len() != 2 {
		t.Errorf("With a new field: a = %s, d = %s", a, d)
	}
	if got, want := d.String(), "Point{x: 1, y: 2, z: 3}"; got != want {
		t.Errorf("String = %q, want %q", got, want)
	}
	if _, ok := a.Field("z"); ok {
		t.Error("a has a field it was never given")
	}
}

// Anonymous records of the same fields share one shape, in name order.
func TestAnonymousRecordsShareAShape(t *testing.T) {
	a := NewRecord("", nil, map[string]Value{"b": Int(1), "a": Int(2)})
	b := NewRecord("", nil, map[string]Value{"a": Int(3), "b": Int(4)})
	if a.Shape() != b.Shape() {
		t.Errorf("shapes %p and %p, want one", a.Shape(), b.Shape())
	}
	if got := a.Shape().Names; got[0] != "a" || got[1] != "b" {
		t.Errorf("Names = %v, want [a b]", got)
	}
	var zero Record
	if zero.Len() != 0 || zero.TypeName() != "" || zero.Get("a") != nil {
		t.Error("the zero Record has fields")
	}
}
