package runtime

import (
	"context"
	"fmt"
	"math"
	"os"
	"sync/atomic"

	"fiig-lang/compiler/syntax"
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
//
// ADR 0161 §2-§4: a compiled call's int, float and bool locals live in
// nums, unboxed, rather than in slots, and every compiled scope carries
// what typed code reads besides its locals: the stop flag its loops check,
// and the call's Interp and context. A compiled call's root scope has no
// vars of its own, so they are kept beside the scopes that use them,
// which keeps a call's frame small.
type Env struct {
	// vars are the bindings the tree walk makes in this scope, nil for a
	// compiled call's root scope until something binds a name there that
	// the resolver gave no slot.
	vars   *envVars
	parent *Env
	// spare is the child scope scratch hands out, kept for reuse.
	spare *Env
	// slots are the call's locals, shared by its compiled scopes; names
	// says which of them are bound in this scope.
	slots []binding
	names *scopeNames
	// nums are the call's locals in a number lane, shared as slots are:
	// an int as itself, a float by its bits, a bool as 0 or 1.
	nums []int64
	// call is the frame compiled code runs in: what typed code reads
	// besides its locals (ADR 0161 §3).
	call *callFrame
}

// A stopFlag is set once the context it watches, whose Done is done, is
// (ADR 0161 §4).
type stopFlag struct {
	set  atomic.Bool
	done <-chan struct{}
}

// neverStop is the stop flag of code whose context can't be cancelled:
// nothing sets it.
var neverStop stopFlag

// watch is the stop flag for compiled code running under ctx: shared,
// when ctx's cancellation is the one shared already watches; nothing to
// watch, when ctx can't be cancelled; otherwise a new flag, which
// context.AfterFunc sets once ctx is done. release ends the watch, and is
// nil when there is none to end.
func watch(ctx context.Context, shared *stopFlag) (stop *stopFlag, release func() bool) {
	done := ctx.Done()
	switch {
	case done == nil:
		return &neverStop, nil
	case shared != nil && shared.done == done:
		return shared, nil
	}
	own := &stopFlag{done: done}
	return own, context.AfterFunc(ctx, func() { own.set.Store(true) })
}

// runUnder readies e, a scope of compiled code, to run under ctx rather
// than its call's own context: in a frame of its own, whose context layer
// answers every key as ctx does, with around's body and arguments (or
// body, and none), and a stop flag shared with around's when ctx's
// cancellation is the same. release ends the watch, if one began.
func (e *Env) runUnder(ctx context.Context, body *cbody, around *Env) (release func() bool) {
	fr := &callFrame{callCtx: callCtx{Context: ctx, info: callInfo{forward: true}, done: ctx.Done()}, body: body}
	var shared *stopFlag
	if around != nil {
		fr.body, fr.args = around.call.body, around.call.args
		shared = around.call.info.stop
	} else if c, ok := ctx.Value(callKey{}).(*callInfo); ok {
		shared = c.stop
	}
	fr.info.stop, release = watch(ctx, shared)
	e.call = fr
	return release
}

// cancelled is the fault for compiled code that found its stop flag set.
func (e *Env) cancelled() *Fault {
	return Faultf("cancelled: %v", e.call.Err())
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

// scopeNames is the names a compiled scope binds: each one's lane and its
// index, in the call's slots or, for a number lane, in its nums (ADR 0161
// §2), and whether a number-lane local is reassignable, which a slot's
// binding says for itself.
type scopeNames struct {
	names        []string
	slots        []int
	lanes        []syntax.Lane
	reassignable []bool
}

// find is name's position in this scope, the newest when it is declared
// twice, or -1.
func (s *scopeNames) find(name string) int {
	for i := len(s.names) - 1; i >= 0; i-- {
		if s.names[i] == name {
			return i
		}
	}
	return -1
}

// inNums is whether a local in lane l lives in nums.
func inNums(l syntax.Lane) bool { return l > syntax.LaneValue }

// boxLane is a nums entry of lane l as a Value.
func boxLane(l syntax.Lane, n int64) Value {
	switch l {
	case syntax.LaneFloat:
		return Float(floatOf(n))
	case syntax.LaneBool:
		return Bool(n != 0)
	}
	return intValue(n)
}

// unboxLane is v as a nums entry of lane l, or false when v isn't of l.
func unboxLane(l syntax.Lane, v Value) (int64, bool) {
	switch x := v.(type) {
	case Int:
		return int64(x), l == syntax.LaneInt
	case Float:
		return floatBits(float64(x)), l == syntax.LaneFloat
	case Bool:
		if x {
			return 1, l == syntax.LaneBool
		}
		return 0, l == syntax.LaneBool
	}
	return 0, false
}

// mustUnbox is unboxLane for a value bound to a local the checker gave
// lane l: anything else is the checker's miss, not the program's.
func mustUnbox(l syntax.Lane, name string, v Value) int64 {
	n, ok := unboxLane(l, v)
	if !ok {
		panic(fmt.Sprintf("the %s local %q was bound to %s", l, name, v))
	}
	return n
}

// setLocal binds l, the local named name, to v.
func (e *Env) setLocal(l rlocal, name string, v Value) {
	if inNums(l.lane) {
		e.nums[l.at] = mustUnbox(l.lane, name, v)
		return
	}
	e.slots[l.at] = binding{name: name, v: v}
}

// strictSlots makes binding a name a compiled scope didn't declare a
// panic rather than a binding the tree walk alone can see: the resolver
// missed a name. Tests set it with FIIG_STRICT_SLOTS=1.
var strictSlots = os.Getenv("FIIG_STRICT_SLOTS") != ""

const (
	envInline  = 4
	envIndexed = 16
)

// envVars is a scope's own bindings, searched from the newest, and an
// index of them by name once they pass envIndexed.
type envVars struct {
	list  []binding
	index map[string]int
}

// inlineEnv is an Env and room for its first bindings, allocated together.
// A compiled call's root scope doesn't use it: its locals are slots (ADR
// 0154 tier 1), so the frame holds a bare Env.
type inlineEnv struct {
	Env
	own    envVars
	inline [envInline]binding
}

// NewEnv creates a fresh root scope.
func NewEnv() *Env {
	e := &inlineEnv{}
	e.own.list = e.inline[:0]
	e.vars = &e.own
	return &e.Env
}

// Child creates a nested scope — bindings made in it don't leak back out
// once the block ends, since the parent's own bindings are never written to.
func (e *Env) Child() *Env {
	c := &inlineEnv{}
	c.parent = e
	c.own.list = c.inline[:0]
	c.vars = &c.own
	return &c.Env
}

// scratch is a child scope of e for a nested block of compiled code,
// binding names: the same one each time, emptied (ADR 0115 §3). A scope's
// nested blocks run one after another, never two at once, and nothing
// outlives its block: fiig has no closures, and compiled code runs only in
// a call's own frame, which no other goroutine runs in. It binds in
// slots, so it has no vars until the tree walk binds a name in it that
// the resolver gave no slot.
func (e *Env) scratch(names *scopeNames) *Env {
	c := e.spare
	if c == nil {
		c = &Env{parent: e}
		e.spare = c
	}
	c.slots, c.names, c.nums, c.call = e.slots, names, e.nums, e.call
	c.reset()
	return c
}

// reset empties e's own bindings, so a loop's next iteration reuses the
// scope its body ran in rather than allocating another (ADR 0115 §3).
// Nothing outlives the block a scope is for: fiig has no closures, and a
// concurrent expression waits for every body before it returns. A local
// in nums is never read before it is bound (the checker's scopes), so
// it is left as it is.
func (e *Env) reset() {
	if v := e.vars; v != nil && len(v.list) > 0 {
		clear(v.list)
		v.list = v.list[:0]
		v.index = nil
	}
	if e.names != nil {
		for j, i := range e.names.slots {
			if !inNums(e.names.lanes[j]) {
				e.slots[i] = binding{}
			}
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

// own is name's binding in e's own scope, or nil. A local in nums has no
// binding, so one is made holding its value boxed; Get and Reassign read
// and write nums without one.
func (e *Env) own(name string) *binding {
	if e.names != nil {
		if j := e.names.find(name); j >= 0 {
			i := e.names.slots[j]
			if l := e.names.lanes[j]; inNums(l) {
				return &binding{name: name, v: boxLane(l, e.nums[i]), reassignable: e.names.reassignable[j]}
			}
			if b := &e.slots[i]; b.bound() {
				return b
			}
			return nil
		}
	}
	if i := e.find(name); i >= 0 {
		return &e.vars.list[i]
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

// numLocal is the scope of e's or an enclosing scope's that binds name in
// nums, and its position there; nil when name, found first, isn't in
// nums, or no scope binds it.
func (e *Env) numLocal(name string) (*Env, int) {
	for cur := e; cur != nil; cur = cur.parent {
		if cur.names != nil {
			if j := cur.names.find(name); j >= 0 {
				if inNums(cur.names.lanes[j]) {
					return cur, j
				}
				if cur.slots[cur.names.slots[j]].bound() {
					return nil, -1
				}
			}
		}
		if cur.find(name) >= 0 {
			return nil, -1
		}
	}
	return nil, -1
}

// find is name's position in e's own vars, or -1.
func (e *Env) find(name string) int {
	v := e.vars
	if v == nil {
		return -1
	}
	if v.index != nil {
		if i, ok := v.index[name]; ok {
			return i
		}
		return -1
	}
	for i := len(v.list) - 1; i >= 0; i-- {
		if v.list[i].name == name {
			return i
		}
	}
	return -1
}

// Get looks up name in e or any enclosing scope.
func (e *Env) Get(name string) (Value, bool) {
	if s, j := e.numLocal(name); s != nil {
		return boxLane(s.names.lanes[j], s.nums[s.names.slots[j]]), true
	}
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
// its slot, or its nums entry, when the scope is compiled and declares it.
func (e *Env) put(b binding) {
	name := b.name
	if e.names != nil {
		if j := e.names.find(name); j >= 0 {
			if l := e.names.lanes[j]; inNums(l) {
				e.nums[e.names.slots[j]] = mustUnbox(l, name, b.value())
				return
			}
			e.slots[e.names.slots[j]] = b
			return
		}
		if strictSlots {
			panic(fmt.Sprintf("a compiled scope binds %q, which the resolver gave no slot", name))
		}
	}
	if i := e.find(name); i >= 0 {
		e.vars.list[i] = b
		return
	}
	if e.vars == nil {
		e.vars = &envVars{}
	}
	v := e.vars
	v.list = append(v.list, b)
	if v.index != nil {
		v.index[name] = len(v.list) - 1
	} else if len(v.list) > envIndexed {
		v.index = make(map[string]int, 2*len(v.list))
		for i, b := range v.list {
			v.index[b.name] = i
		}
	}
}

// envSnapshot is the reassignable locals visible from an Env, by scope,
// and the call's nums.
type envSnapshot struct {
	scopes []struct {
		scope *Env
		vars  []binding
	}
	nums []int64
}

// snapshot records every reassignable local visible from e, so a rerun
// transaction block starts from them (ADR 0088 §4). Values are immutable,
// so recording each binding is enough. The call's nums are recorded
// whole: the entries the block's own scopes use are bound again when it
// reruns (ADR 0161 §2).
func (e *Env) snapshot() envSnapshot {
	var out envSnapshot
	if len(e.nums) > 0 {
		out.nums = append([]int64(nil), e.nums...)
	}
	for cur := e; cur != nil; cur = cur.parent {
		var vars []binding
		if cur.names != nil {
			for j, i := range cur.names.slots {
				if inNums(cur.names.lanes[j]) {
					continue
				}
				if b := cur.slots[i]; b.bound() && b.reassignable {
					vars = append(vars, b)
				}
			}
		}
		if cur.vars != nil {
			for _, b := range cur.vars.list {
				if b.reassignable {
					vars = append(vars, b)
				}
			}
		}
		if len(vars) > 0 {
			out.scopes = append(out.scopes, struct {
				scope *Env
				vars  []binding
			}{cur, vars})
		}
	}
	return out
}

// restore puts back what snapshot recorded.
func (e *Env) restore(s envSnapshot) {
	copy(e.nums, s.nums)
	for _, scope := range s.scopes {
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
	if s, j := e.numLocal(name); s != nil {
		if !s.names.reassignable[j] {
			return false
		}
		s.nums[s.names.slots[j]] = mustUnbox(s.names.lanes[j], name, v)
		return true
	}
	b := e.lookup(name)
	if b == nil || !b.reassignable {
		return false
	}
	b.setLane(0, v)
	return true
}
