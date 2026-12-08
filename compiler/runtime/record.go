package runtime

import (
	"sort"
	"strings"
	"sync"

	"fiig-lang/compiler/syntax"
)

// Record is a model instance or an anonymous structural record — most commonly
// the shape a simulated capability call hands back (get_customer.fiig's
// `row`), which has no declared type at all (TypeName() == "").
//
// ADR 0162: its fields are slots, by index in its Shape, which records of
// one model share; a nil slot is a field the record doesn't have. Build one
// with NewRecord, or RecordOf where the shape is at hand.
type Record struct {
	shape *Shape
	vals  []Value
}

// A Shape is the field names a record has, in order, and its type: a
// model's, in the model's declared (flattened, ADR 0045) order, or an
// anonymous record's, in name order. Records of one shape share it, so a
// read that has found a field's index once reads that index after.
type Shape struct {
	TypeName string
	// Decl is the model a model instance was built or decoded as, so the
	// JSON encoder writes its fields in declared order by their JSON names
	// (ADR 0073 §6); nil for an anonymous record. Equal ignores it.
	Decl  *syntax.ModelDecl
	Names []string
	// own is the slot of Decl.Fields[j], -1 for an embedded one.
	own []int
}

// slotOf is the slot of Decl.Fields[j], named name.
func (s *Shape) slotOf(j int, name string) int {
	if s.own != nil {
		return s.own[j]
	}
	return s.Index(name)
}

// Index is name's slot, or -1.
func (s *Shape) Index(name string) int {
	for i, n := range s.Names {
		if n == name {
			return i
		}
	}
	return -1
}

var (
	modelShapes sync.Map // *syntax.ModelDecl -> *Shape
	otherShapes sync.Map // typeName + "\x00" + names joined by "\x00" -> *Shape
)

// ShapeOf is the shape of decl's instances: its flattened fields, in
// declared order.
func ShapeOf(decl *syntax.ModelDecl) *Shape {
	if s, ok := modelShapes.Load(decl); ok {
		return s.(*Shape)
	}
	all := decl.AllFields()
	names := make([]string, len(all))
	for i, f := range all {
		names[i] = f.Name
	}
	shape := &Shape{TypeName: decl.Name, Decl: decl, Names: names, own: make([]int, len(decl.Fields))}
	for j, f := range decl.Fields {
		shape.own[j] = -1
		if !f.Embedded {
			shape.own[j] = shape.Index(f.Name)
		}
	}
	s, _ := modelShapes.LoadOrStore(decl, shape)
	return s.(*Shape)
}

// shapeNamed is the shape of a record of typeName with names, sorted and
// shared.
func shapeNamed(typeName string, decl *syntax.ModelDecl, names []string) *Shape {
	sort.Strings(names)
	key := typeName + "\x00" + strings.Join(names, "\x00")
	if s, ok := otherShapes.Load(key); ok && s.(*Shape).Decl == decl {
		return s.(*Shape)
	}
	s := &Shape{TypeName: typeName, Decl: decl, Names: names}
	if decl == nil {
		got, _ := otherShapes.LoadOrStore(key, s)
		return got.(*Shape)
	}
	return s
}

// ShapeNamed is the shape of a record of typeName, of no model, with
// names: one shape for every such record, its names sorted. names is not
// kept.
func ShapeNamed(typeName string, names []string) *Shape {
	return shapeNamed(typeName, nil, append([]string(nil), names...))
}

// emptyRecord is a record whose shape has names and which has none of
// them yet: a config's, which set fills as it is read.
func emptyRecord(names []string) Record {
	s := ShapeNamed("", names)
	return Record{shape: s, vals: make([]Value, len(s.Names))}
}

// set gives r field name, which its shape has, in place: every copy of r
// sees it.
func (r Record) set(name string, v Value) {
	r.vals[r.shape.Index(name)] = v
}

// RecordOf is a record of shape with vals, one per name, which it keeps.
func RecordOf(shape *Shape, vals []Value) Record {
	return Record{shape: shape, vals: vals}
}

// NewRecord is a record of typeName with fields: decl's shape when decl
// names every field, and a shape of its own otherwise.
func NewRecord(typeName string, decl *syntax.ModelDecl, fields map[string]Value) Record {
	if decl != nil {
		s := ShapeOf(decl)
		if s.TypeName == typeName {
			vals := make([]Value, len(s.Names))
			found := 0
			for i, n := range s.Names {
				if v, ok := fields[n]; ok {
					vals[i] = v
					found++
				}
			}
			if found == len(fields) {
				return Record{shape: s, vals: vals}
			}
		}
	}
	names := make([]string, 0, len(fields))
	for n := range fields {
		names = append(names, n)
	}
	s := shapeNamed(typeName, decl, names)
	vals := make([]Value, len(s.Names))
	for i, n := range s.Names {
		vals[i] = fields[n]
	}
	return Record{shape: s, vals: vals}
}

func (Record) isValue() {}

// TypeName is the record's model's name, or "" for an anonymous record.
func (r Record) TypeName() string {
	if r.shape == nil {
		return ""
	}
	return r.shape.TypeName
}

// Decl is the model the record was built or decoded as, or nil.
func (r Record) Decl() *syntax.ModelDecl {
	if r.shape == nil {
		return nil
	}
	return r.shape.Decl
}

// Shape is the record's shape, nil for the zero Record.
func (r Record) Shape() *Shape { return r.shape }

// Field is the record's field name.
func (r Record) Field(name string) (Value, bool) {
	if r.shape == nil {
		return nil, false
	}
	if i := r.shape.Index(name); i >= 0 && r.vals[i] != nil {
		return r.vals[i], true
	}
	return nil, false
}

// Get is the record's field name, nil when it has none.
func (r Record) Get(name string) Value {
	v, _ := r.Field(name)
	return v
}

// At is slot i, nil when the record doesn't have that field.
func (r Record) At(i int) Value { return r.vals[i] }

// Len is how many fields the record has.
func (r Record) Len() int {
	n := 0
	for _, v := range r.vals {
		if v != nil {
			n++
		}
	}
	return n
}

// Each calls fn with each field, in its shape's order.
func (r Record) Each(fn func(name string, v Value)) {
	if r.shape == nil {
		return
	}
	for i, v := range r.vals {
		if v != nil {
			fn(r.shape.Names[i], v)
		}
	}
}

// Names is the record's field names, sorted.
func (r Record) Names() []string {
	names := make([]string, 0, len(r.vals))
	r.Each(func(n string, _ Value) { names = append(names, n) })
	sort.Strings(names)
	return names
}

// Fields is the record's fields as a new map.
func (r Record) Fields() map[string]Value {
	m := make(map[string]Value, len(r.vals))
	r.Each(func(n string, v Value) { m[n] = v })
	return m
}

// With is the record with field name set to v, a field it has or a new
// one; r is unchanged.
func (r Record) With(name string, v Value) Record {
	if r.shape != nil {
		if i := r.shape.Index(name); i >= 0 {
			vals := make([]Value, len(r.vals))
			copy(vals, r.vals)
			vals[i] = v
			return Record{shape: r.shape, vals: vals}
		}
	}
	fields := r.Fields()
	fields[name] = v
	return NewRecord(r.TypeName(), r.Decl(), fields)
}

func (r Record) String() string {
	names := r.Names()
	parts := make([]string, len(names))
	for i, n := range names {
		v, _ := r.Field(n)
		parts[i] = n + ": " + v.String()
	}
	return r.TypeName() + "{" + strings.Join(parts, ", ") + "}"
}

// equalRecords is Equal on two records: the same type and fields.
func equalRecords(a, b Record) bool {
	if a.TypeName() != b.TypeName() {
		return false
	}
	if a.shape == b.shape {
		if len(a.vals) > 0 && &a.vals[0] == &b.vals[0] {
			return true
		}
		for i, av := range a.vals {
			bv := b.vals[i]
			if (av == nil) != (bv == nil) || av != nil && !Equal(av, bv) {
				return false
			}
		}
		return true
	}
	if a.Len() != b.Len() {
		return false
	}
	same := true
	a.Each(func(n string, av Value) {
		if bv, ok := b.Field(n); !same || !ok || !Equal(av, bv) {
			same = false
		}
	})
	return same
}
