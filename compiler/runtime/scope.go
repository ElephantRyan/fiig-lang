package runtime

import (
	"context"
	"sync/atomic"

	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// scope is which package's own Universe and import aliases are active
// for whatever declaration's body is currently executing — the runtime
// counterpart of compiler/checker's own callInScope (Milestone 6, ADR
// 0032's follow-up): an unqualified call never changes it (fiig has no
// implicit cross-package reference, so a bare name always means
// "declared in this same package"), matching the checker's own
// behavior exactly; a qualified call into an imported package's own
// declaration swaps to that package's Universe/Imports for the
// duration of its body, then the caller's own scope is restored.
type scope struct {
	universe *types.Universe
	imports  map[string]*types.Package
	// groups is the capability-group imports (`use acme.http.Client`, ADR
	// 0043) active alongside imports.
	groups map[string]*types.GroupRef
	// group is the formulas group whose member is executing, so a bare call
	// in its body may name a sibling member (ADR 0049 §2.1); nil otherwise.
	group *syntax.FormulasDecl
}

// callInfo is what a declaration call puts in its context: the scope its
// body resolves names in, and its call depth (ADR 0054 §6), in one value
// so a call adds one context layer rather than two (ADR 0115 §5). stop
// is the flag its compiled code checks, and stopDone the Done it
// watches, so a call under the same cancellation shares it (ADR 0161
// §4).
type callInfo struct {
	sc       scope
	depth    int
	stop     *atomic.Bool
	stopDone <-chan struct{}
}

type callKey struct{}

// callFrame is what one declaration call allocates, as one allocation
// (ADR 0115 §3, §5): the context layer carrying its scope and depth, its
// body's root scope, and room for its first arguments. Nothing holds a
// frame past its call, since fiig has no closures.
type callFrame struct {
	callCtx
	env  Env
	args [frameArgs]Value
	// body is the compiled body the call runs, nil when bodies are
	// walked; its locals are env's slots (ADR 0154 tier 1) and nums (ADR
	// 0161 §2).
	body *cbody
	// state and stopped are env's frame state and, when the call watches
	// its context itself, its stop flag (ADR 0161 §3-§4).
	state   frameState
	stopped atomic.Bool
}

const frameArgs = 4

// Frames that hold their slots and nums, so a call's frame and its
// locals are one allocation sized to the body (ADR 0154 tier 1, ADR 0161
// §2), by whichever of the two it needs more of.
type (
	frame1 struct {
		callFrame
		nums  [1]int64
		store [1]binding
	}
	frame2 struct {
		callFrame
		nums  [2]int64
		store [2]binding
	}
	frame4 struct {
		callFrame
		nums  [4]int64
		store [4]binding
	}
	frame8 struct {
		callFrame
		nums  [8]int64
		store [8]binding
	}
	frame16 struct {
		callFrame
		nums  [16]int64
		store [16]binding
	}
)

// newCallFrame is a frame for a call of decl with n parameters, and the
// slice its arguments go in, inside the frame when they fit.
func (in *Interp) newCallFrame(decl syntax.Decl, n int) (*callFrame, []Value) {
	var body *cbody
	if !in.walkOnly {
		if params, b, _, ok := callableShape(decl); ok && b != nil {
			body = in.compiledBody(params, b)
		}
	}
	size, nums := 0, 0
	if body != nil {
		size, nums = body.size, body.nums
	}
	var fr *callFrame
	switch need := max(size, nums); {
	case need == 0:
		fr = &callFrame{}
	case need <= 1:
		f := &frame1{}
		fr = &f.callFrame
		fr.env.slots, fr.env.nums = f.store[:size], f.nums[:nums]
	case need <= 2:
		f := &frame2{}
		fr = &f.callFrame
		fr.env.slots, fr.env.nums = f.store[:size], f.nums[:nums]
	case need <= 4:
		f := &frame4{}
		fr = &f.callFrame
		fr.env.slots, fr.env.nums = f.store[:size], f.nums[:nums]
	case need <= 8:
		f := &frame8{}
		fr = &f.callFrame
		fr.env.slots, fr.env.nums = f.store[:size], f.nums[:nums]
	case need <= 16:
		f := &frame16{}
		fr = &f.callFrame
		fr.env.slots, fr.env.nums = f.store[:size], f.nums[:nums]
	default:
		fr = &callFrame{}
		fr.env.slots, fr.env.nums = make([]binding, size), make([]int64, nums)
	}
	fr.body = body
	if body != nil {
		fr.env.names = body.names
	}
	if n <= frameArgs {
		return fr, fr.args[:n]
	}
	return fr, make([]Value, n)
}

// callCtx is a call's context layer: it answers callKey with its own
// callInfo and passes every other key, and its deadline and cancellation,
// to the caller's context, as context.WithValue would.
type callCtx struct {
	context.Context
	info callInfo
	// done is the caller's Done, read once per call rather than through
	// every context layer below on every check (ADR 0115 §5).
	done <-chan struct{}
}

func (c *callCtx) Done() <-chan struct{} { return c.done }

func (c *callCtx) Value(key any) any {
	if _, ok := key.(callKey); ok {
		return &c.info
	}
	return c.Context.Value(key)
}

// withScope is ctx with s active, at ctx's call depth.
func withScope(ctx context.Context, s scope) context.Context {
	return context.WithValue(ctx, callKey{}, &callInfo{sc: s, depth: callDepth(ctx)})
}

// scope returns ctx's active scope, falling back to this Interp's own
// root package when none has been set yet — EvalExpr (compiler/adapter
// evaluating a route's response-mapping value) is the one caller that
// never goes through Call first, and every program without package
// context (every one before Milestone 6's package-aware execution)
// never sets one at all, so this is exactly today's existing behavior
// for both.
func (in *Interp) scope(ctx context.Context) scope {
	if c, ok := ctx.Value(callKey{}).(*callInfo); ok {
		return c.sc
	}
	return scope{universe: in.Universe}
}
