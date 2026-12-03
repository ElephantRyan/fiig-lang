package runtime

import "fiig-lang/compiler/syntax"

// ADR 0154 tier 1: the resolver gives each name a body binds a slot, as
// the body is compiled, mirroring the checker's scopes (checker/stmt.go):
// a block's bindings, a loop's variable, a match arm's pattern and an
// `expect ... is` pattern each bind in the scope compiled code makes for
// them. A name read is resolved to the slot of the innermost scope that
// has bound it so far, so a pattern's `x` in an arm and the body's `x`
// are two slots, as they are two bindings. A scope's slots are free again
// once it closes, so sibling blocks share them, and a call's frame holds
// as many as are ever open at once.
type resolver struct {
	scopes []*rscope
	next   int
	// size is the most slots ever open at once: the frame a call needs.
	size int
}

// An rscope is one compiled scope being resolved.
type rscope struct {
	names        *scopeNames
	reassignable []bool
	start        int
}

// open begins a scope and returns its names, filled in as it binds.
func (r *resolver) open() *scopeNames {
	s := &rscope{names: &scopeNames{}, start: r.next}
	r.scopes = append(r.scopes, s)
	return s.names
}

// close ends the innermost scope, freeing its slots.
func (r *resolver) close() {
	s := r.scopes[len(r.scopes)-1]
	r.scopes = r.scopes[:len(r.scopes)-1]
	r.next = s.start
}

// declare binds name in the innermost scope and returns its slot: the
// one it already has there, if it has one.
func (r *resolver) declare(name string, reassignable bool) int {
	s := r.scopes[len(r.scopes)-1]
	for i, n := range s.names.names {
		if n == name {
			s.reassignable[i] = reassignable
			return s.names.slots[i]
		}
	}
	slot := r.next
	r.next++
	r.size = max(r.size, r.next)
	s.names.names = append(s.names.names, name)
	s.names.slots = append(s.names.slots, slot)
	s.reassignable = append(s.reassignable, reassignable)
	return slot
}

// find is name's slot in the innermost scope that binds it, and whether
// that binding is reassignable; -1 when no open scope binds it.
func (r *resolver) find(name string) (int, bool) {
	for i := len(r.scopes) - 1; i >= 0; i-- {
		s := r.scopes[i]
		for j, n := range s.names.names {
			if n == name {
				return s.names.slots[j], s.reassignable[j]
			}
		}
	}
	return -1, false
}

// slotOf is find's slot alone.
func (r *resolver) slotOf(name string) int {
	i, _ := r.find(name)
	return i
}

// declarePattern binds every name p may bind, in the innermost scope. A
// bare name that turns out to be compared rather than bound (a variant
// written without its enum) is declared all the same: its slot stays
// empty, and a read of it goes by name.
func (r *resolver) declarePattern(p syntax.Pattern) {
	switch p := p.(type) {
	case *syntax.NamePattern:
		if len(p.Path) == 1 && p.Path[0] != "None" {
			r.declare(p.Path[0], false)
		}
	case *syntax.ConstructorPattern:
		for _, a := range p.Args {
			r.declarePattern(a)
		}
	case *syntax.BytesPattern:
		for _, s := range p.Segments {
			if s.Literal == nil && s.Name != "" && s.Name != "_" {
				r.declare(s.Name, false)
			}
		}
	}
}
