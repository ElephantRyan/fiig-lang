package runtime

import (
	"fmt"
	"os"

	"fiig-lang/compiler/lexer"
	"fiig-lang/compiler/syntax"
)

// ADR 0154 tier 1: the resolver gives each name a body binds a slot, as
// the body is compiled, mirroring the checker's scopes (checker/stmt.go):
// a block's bindings, a loop's variable, a match arm's pattern and an
// `expect ... is` pattern each bind in the scope compiled code makes for
// them. A name read is resolved to the slot of the innermost scope that
// has bound it so far, so a pattern's `x` in an arm and the body's `x`
// are two slots, as they are two bindings. A scope's slots are free again
// once it closes, so sibling blocks share them, and a call's frame holds
// as many as are ever open at once.
//
// ADR 0161 §2: a local the checker gave a number lane gets an entry in
// the frame's nums instead, numbered and freed the same way.
type resolver struct {
	scopes []*rscope
	next   int
	// size is the most slots ever open at once: the frame a call needs.
	size int
	// nextNum and nums are next and size for nums.
	nextNum int
	nums    int
	// params is the parameter each of the first nums holds, by its index
	// in nums: the root scope binds the parameters first and closes last.
	params []int
	// boxedReturns counts the bodies being compiled whose return gives a
	// value other than the call's, or runs in a frame of its own, where a
	// return boxes its number rather than leave it in the frame.
	boxedReturns int
	// lanes are the checker's for the body being compiled (ADR 0161 §1);
	// nil for a tree never checked, which compiles every node as a value.
	lanes *syntax.Lanes
}

// An rlocal is a local the resolver has bound: its lane, and its index in
// the frame's nums when that is a number's lane, else in its slots. at is
// -1 for a name no open scope binds.
type rlocal struct {
	at           int
	lane         syntax.Lane
	reassignable bool
}

// strictLanes makes a node of a checked body that the checker recorded no
// lane for a panic: the checker missed it. Tests set it with
// FIIG_STRICT_LANES=1, as FIIG_STRICT_SLOTS for slots.
var strictLanes = os.Getenv("FIIG_STRICT_LANES") != ""

// exprLane is e's lane, or 0 when the body has none.
func (r *resolver) exprLane(e syntax.Expr) syntax.Lane {
	if r.lanes == nil {
		return 0
	}
	l, ok := r.lanes.Exprs[e]
	if !ok && strictLanes {
		panic(fmt.Sprintf("FIIG_STRICT_LANES: the checker recorded no lane for %T at %v", e, spanStart(e)))
	}
	return l
}

// localLane is the lane of the local name the node at at binds, or 0. A
// pattern's bare name may be compared rather than bound, so required
// says whether its absence is a checker's miss.
func (r *resolver) localLane(at lexer.Pos, name string, required bool) syntax.Lane {
	if r.lanes == nil || name == "" || name == "_" {
		return 0
	}
	l, ok := r.lanes.Locals[syntax.LocalAt{Offset: at.Offset, Name: name}]
	if !ok && required && strictLanes {
		panic(fmt.Sprintf("FIIG_STRICT_LANES: the checker recorded no lane for local %s at %v", name, at))
	}
	return l
}

func spanStart(e syntax.Expr) lexer.Pos {
	if sp, ok := e.(syntax.Spanned); ok {
		start, _ := sp.Bounds()
		return start
	}
	return lexer.Pos{}
}

// An rscope is one compiled scope being resolved.
type rscope struct {
	names    *scopeNames
	start    int
	startNum int
}

// open begins a scope and returns its names, filled in as it binds.
func (r *resolver) open() *scopeNames {
	s := &rscope{names: &scopeNames{}, start: r.next, startNum: r.nextNum}
	r.scopes = append(r.scopes, s)
	return s.names
}

// close ends the innermost scope, freeing its slots and nums.
func (r *resolver) close() {
	s := r.scopes[len(r.scopes)-1]
	r.scopes = r.scopes[:len(r.scopes)-1]
	r.next, r.nextNum = s.start, s.startNum
}

// declare binds name, bound by the node at at, in the innermost scope and
// returns it: the entry it already has there, if it has one in its lane.
func (r *resolver) declare(at lexer.Pos, name string, reassignable bool) rlocal {
	return r.declareIn(name, r.localLane(at, name, true), reassignable)
}

// declareIn is declare for a local whose lane is known.
func (r *resolver) declareIn(name string, lane syntax.Lane, reassignable bool) rlocal {
	s := r.scopes[len(r.scopes)-1].names
	if j := s.find(name); j >= 0 && inNums(s.lanes[j]) == inNums(lane) && (!inNums(lane) || s.lanes[j] == lane) {
		s.reassignable[j] = reassignable
		return rlocal{at: s.slots[j], lane: s.lanes[j], reassignable: reassignable}
	}
	var at int
	if inNums(lane) {
		at = r.nextNum
		r.nextNum++
		r.nums = max(r.nums, r.nextNum)
	} else {
		at = r.next
		r.next++
		r.size = max(r.size, r.next)
	}
	s.names = append(s.names, name)
	s.slots = append(s.slots, at)
	s.lanes = append(s.lanes, lane)
	s.reassignable = append(s.reassignable, reassignable)
	return rlocal{at: at, lane: lane, reassignable: reassignable}
}

// find is the local name resolves to: the innermost open scope's that
// binds it, or one with at -1.
func (r *resolver) find(name string) rlocal {
	for i := len(r.scopes) - 1; i >= 0; i-- {
		s := r.scopes[i].names
		if j := s.find(name); j >= 0 {
			return rlocal{at: s.slots[j], lane: s.lanes[j], reassignable: s.reassignable[j]}
		}
	}
	return rlocal{at: -1}
}

// slotOf is the slot of the local name resolves to, or -1 when it has
// none: no open scope binds it, or it lives in nums. Code that reads a
// local through its slot finds one in nums by name, as the tree walk
// does; code on a hot path reads it with find.
func (r *resolver) slotOf(name string) int {
	l := r.find(name)
	if inNums(l.lane) {
		return -1
	}
	return l.at
}

// paramOf is the parameter the local l is, or -1.
func (r *resolver) paramOf(l rlocal) int {
	if inNums(l.lane) && l.at < len(r.params) {
		return r.params[l.at]
	}
	return -1
}

// isLocal is whether an open scope binds name.
func (r *resolver) isLocal(name string) bool {
	return r.find(name).at >= 0
}

// declarePattern binds every name p may bind, in the innermost scope. A
// bare name that turns out to be compared rather than bound (a variant
// written without its enum) is declared all the same: its slot stays
// empty, and a read of it goes by name.
func (r *resolver) declarePattern(p syntax.Pattern) {
	switch p := p.(type) {
	case *syntax.NamePattern:
		if len(p.Path) == 1 && p.Path[0] != "None" {
			r.declareIn(p.Path[0], r.localLane(p.Start, p.Path[0], false), false)
		}
	case *syntax.ConstructorPattern:
		for _, a := range p.Args {
			r.declarePattern(a)
		}
	case *syntax.BytesPattern:
		for _, s := range p.Segments {
			if s.Literal == nil && s.Name != "" && s.Name != "_" {
				r.declare(s.Start, s.Name, false)
			}
		}
	}
}
