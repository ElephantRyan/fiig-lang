package runtime

import (
	"fmt"
	"math"
	"os"
)

// Env is a lexical scope of local bindings. Declarations aren't closures —
// a rule/conversion/activity/gateway/workflow body only ever sees its own parameters and
// whatever it binds itself, never a caller's locals — so every call starts
// a brand new root Env (see Interp.Call in interp.go); Child is only used
// for nested scopes within one call (if/match-arm/transaction/for bodies),
// mirroring checker.childEnv's scoping rule but via parent-chained lookup
// instead of a copy. The only name a scope may change is a reassignable
// local (ADR 0053), and Reassign walks up to the scope that owns it.
//
// ADR 0115 §3: a scope's bindings are a short list, searched from the
// newest, not a hash map. Most scopes hold a few names, so a new scope is
// one allocation, with its first envInline bindings beside the Env itself,
// and a lookup compares a few strings rather than hashing one. A scope
// that grows past envIndexed names gets an index.
//
// ADR 0154 tier 1: a compiled body's locals live in slots, one array per
// call that every scope of the call shares. The resolver (resolve.go)
// gives each name a body binds a slot when the body is compiled, so
// compiled code reads and writes slots[i] and never searches. A compiled
// scope also carries names, the slots of the names bound in it, so the
// tree walk, which some nodes still fall back to, finds those locals by
// name in the same slots compiled code uses. A scope the tree walk makes
// (Child) has no names and keeps its bindings in vars, as before.
type Env struct {
	vars []binding
	// index is vars by name, built once vars passes envIndexed.
	index  map[string]int
	parent *Env
	// spare is the child scope scratch hands out, kept for reuse.
	spare *Env
	// slots are the call's locals, shared by its compiled scopes; names
	// says which of them are bound in this scope.
	slots []binding
	names *scopeNames
}

// binding is one name in a scope. reassignable marks one declared with a
// type (ADR 0053). Compiled code stores an int unboxed, in n with isInt
// set and v nil, so arithmetic on locals never boxes (ADR 0115 §3), and a
// float the same way, its bits in n with isFloat set (ADR 0154 tier 2).
type binding struct {
	name         string
	v            Value
	n            int64
	isInt        bool
	isFloat      bool
	reassignable bool
}

// value is b's value, boxed if it is held as an int or a float.
func (b *binding) value() Value {
	if b.isInt {
		return intValue(b.n)
	}
	if b.isFloat {
		return Float(math.Float64frombits(uint64(b.n)))
	}
	return b.v
}

// setLane stores what a cint produced: an int or a float unboxed, or v.
func (b *binding) setLane(n int64, v Value) {
	switch v.(type) {
	case nil:
		b.v, b.n, b.isInt, b.isFloat = nil, n, true, false
	case floatMarkValue:
		b.v, b.n, b.isInt, b.isFloat = nil, n, false, true
	default:
		b.v, b.n, b.isInt, b.isFloat = v, 0, false, false
	}
}

// bound is whether b holds a value: a slot is empty until its name is
// bound, and emptied again when its scope is entered again.
func (b *binding) bound() bool {
	return b.v != nil || b.isInt || b.isFloat
}

// scopeNames is the names a compiled scope binds and the slot of each.
type scopeNames struct {
	names []string
	slots []int
}

// slotOf is name's slot in this scope, or -1.
func (s *scopeNames) slotOf(name string) int {
	for i, n := range s.names {
		if n == name {
			return s.slots[i]
		}
	}
	return -1
}

// strictSlots makes binding a name a compiled scope didn't declare a
// panic rather than a binding the tree walk alone can see: the resolver
// missed a name. Tests set it with FIIG_STRICT_SLOTS=1.
var strictSlots = os.Getenv("FIIG_STRICT_SLOTS") != ""

const (
	envInline  = 4
	envIndexed = 16
)

// inlineEnv is an Env and room for its first bindings, allocated together.
// A call's root scope doesn't use it: its locals are slots (ADR 0154 tier
// 1), so the frame holds a bare Env.
type inlineEnv struct {
	Env
	inline [envInline]binding
}

// NewEnv creates a fresh root scope.
func NewEnv() *Env {
	e := &inlineEnv{}
	e.vars = e.inline[:0]
	return &e.Env
}

// Child creates a nested scope — bindings made in it don't leak back out
// once the block ends, since the parent's own bindings are never written to.
func (e *Env) Child() *Env {
	c := &inlineEnv{}
	c.parent = e
	c.vars = c.inline[:0]
	return &c.Env
}

// scratch is a child scope of e for a nested block of compiled code,
// binding names: the same one each time, emptied (ADR 0115 §3). A scope's
// nested blocks run one after another, never two at once, and nothing
// outlives its block: fiig has no closures, and compiled code runs only in
// a call's own frame, which no other goroutine runs in.
func (e *Env) scratch(names *scopeNames) *Env {
	c := e.spare
	if c == nil {
		c = e.Child()
		e.spare = c
	}
	c.slots, c.names = e.slots, names
	c.reset()
	return c
}

// reset empties e's own bindings, so a loop's next iteration reuses the
// scope its body ran in rather than allocating another (ADR 0115 §3).
// Nothing outlives the block a scope is for: fiig has no closures, and a
// concurrent expression waits for every body before it returns.
func (e *Env) reset() {
	if len(e.vars) > 0 {
		clear(e.vars)
		e.vars = e.vars[:0]
		e.index = nil
	}
	if e.names != nil {
		for _, i := range e.names.slots {
			e.slots[i] = binding{}
		}
	}
}

// local is the binding compiled code reads for name, which the resolver
// put in slot i (-1 when name isn't a local there): the slot when it is
// bound, else whatever a search by name finds, else nil. It is small
// enough to inline, so a bound slot costs no call.
func (e *Env) local(i int, name string) *binding {
	if uint(i) < uint(len(e.slots)) {
		if b := &e.slots[i]; b.v != nil || b.isInt || b.isFloat {
			return b
		}
	}
	return e.unbound(i, name)
}

// unbound is local for a name whose slot is empty or that has none.
func (e *Env) unbound(i int, name string) *binding {
	if i < 0 {
		return nil
	}
	return e.lookup(name)
}

// own is name's binding in e's own scope, or nil.
func (e *Env) own(name string) *binding {
	if e.names != nil {
		if i := e.names.slotOf(name); i >= 0 {
			if b := &e.slots[i]; b.bound() {
				return b
			}
			return nil
		}
	}
	if i := e.find(name); i >= 0 {
		return &e.vars[i]
	}
	return nil
}

// lookup is name's binding in e or an enclosing scope, or nil.
func (e *Env) lookup(name string) *binding {
	for cur := e; cur != nil; cur = cur.parent {
		if b := cur.own(name); b != nil {
			return b
		}
	}
	return nil
}

// find is name's position in e's own vars, or -1.
func (e *Env) find(name string) int {
	if e.index != nil {
		if i, ok := e.index[name]; ok {
			return i
		}
		return -1
	}
	for i := len(e.vars) - 1; i >= 0; i-- {
		if e.vars[i].name == name {
			return i
		}
	}
	return -1
}

// Get looks up name in e or any enclosing scope.
func (e *Env) Get(name string) (Value, bool) {
	if b := e.lookup(name); b != nil {
		return b.value(), true
	}
	return nil, false
}

// Bind introduces or overwrites name in e's own scope (never an enclosing
// one) — what a `Binding` statement does.
func (e *Env) Bind(name string, v Value) {
	e.set(name, v, false)
}

// BindReassignable introduces name in e's own scope as a reassignable local,
// the `name: Type = expr` form (ADR 0053).
func (e *Env) BindReassignable(name string, v Value) {
	e.set(name, v, true)
}

func (e *Env) set(name string, v Value, reassignable bool) {
	e.put(binding{name: name, v: v, reassignable: reassignable})
}

// put stores b in e's own scope, replacing any binding of its name: in
// its slot when the scope is compiled and declares it.
func (e *Env) put(b binding) {
	name := b.name
	if e.names != nil {
		if i := e.names.slotOf(name); i >= 0 {
			e.slots[i] = b
			return
		}
		if strictSlots {
			panic(fmt.Sprintf("a compiled scope binds %q, which the resolver gave no slot", name))
		}
	}
	if i := e.find(name); i >= 0 {
		e.vars[i] = b
		return
	}
	e.vars = append(e.vars, b)
	if e.index != nil {
		e.index[name] = len(e.vars) - 1
	} else if len(e.vars) > envIndexed {
		e.index = make(map[string]int, 2*len(e.vars))
		for i, b := range e.vars {
			e.index[b.name] = i
		}
	}
}

// envSnapshot is the reassignable locals visible from an Env, by scope.
type envSnapshot []struct {
	scope *Env
	vars  []binding
}

// snapshot records every reassignable local visible from e, so a rerun
// transaction block starts from them (ADR 0088 §4). Values are immutable,
// so recording each binding is enough.
func (e *Env) snapshot() envSnapshot {
	var out envSnapshot
	for cur := e; cur != nil; cur = cur.parent {
		var vars []binding
		if cur.names != nil {
			for _, i := range cur.names.slots {
				if b := cur.slots[i]; b.bound() && b.reassignable {
					vars = append(vars, b)
				}
			}
		}
		for _, b := range cur.vars {
			if b.reassignable {
				vars = append(vars, b)
			}
		}
		if len(vars) > 0 {
			out = append(out, struct {
				scope *Env
				vars  []binding
			}{cur, vars})
		}
	}
	return out
}

// restore puts back what snapshot recorded.
func (e *Env) restore(s envSnapshot) {
	for _, scope := range s {
		for _, b := range scope.vars {
			scope.scope.put(b)
		}
	}
}

// Reassign sets name to v in the scope that owns it and reports true. It
// reports false, leaving everything unchanged, when that binding is immutable
// or no scope binds name. The checker rejects both cases before run time, so
// a false here means the caller should bind the name instead.
func (e *Env) Reassign(name string, v Value) bool {
	b := e.lookup(name)
	if b == nil || !b.reassignable {
		return false
	}
	b.setLane(0, v)
	return true
}
