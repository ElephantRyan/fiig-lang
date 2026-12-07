package syntax

// ADR 0161 §1: a lane is how the runtime holds a value. The checker works
// each one out from the types it gives every value expression and every
// local, and leaves them on the body of the declaration it checked, as it
// leaves a constant's value on the tree; the runtime reads them when it
// compiles that body. syntax can't import types, so what crosses is the
// lane, not the type.

// Lane is an int, a float or a bool held as a raw number, or any other
// value. The zero Lane is none: nothing was recorded.
type Lane uint8

const (
	LaneValue Lane = iota + 1
	LaneInt
	LaneFloat
	LaneBool
)

func (l Lane) String() string {
	switch l {
	case LaneValue:
		return "value"
	case LaneInt:
		return "int"
	case LaneFloat:
		return "float"
	case LaneBool:
		return "bool"
	}
	return "none"
}

// LocalAt names a local by the node that binds it: the node's start
// offset in its file, and the name, since one node may bind two (`for
// (key, value in m)`).
type LocalAt struct {
	Offset int
	Name   string
}

// Lanes are one declaration body's lanes: each value expression's, and
// each local's.
type Lanes struct {
	Exprs  map[Expr]Lane
	Locals map[LocalAt]Lane
}

// NewLanes is an empty Lanes.
func NewLanes() *Lanes {
	return &Lanes{Exprs: map[Expr]Lane{}, Locals: map[LocalAt]Lane{}}
}
