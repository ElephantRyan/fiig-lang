package runtime

import (
	"context"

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
// is the flag its compiled code checks, which a call under the same
// cancellation shares (ADR 0161 §4). forward marks a layer that answers
// callKey as the context under it does (runUnder's).
type callInfo struct {
	sc      scope
	stop    *stopFlag
	depth   int32
	forward bool
}

type callKey struct{}

// callFrame is what one declaration call uses (ADR 0115 §3, §5): the
// context layer carrying its scope and depth, its body's root scope, and
// room for its first arguments. Nothing in fiig holds a frame past its
// call, since fiig has no closures, so a compiled body's frames are
// reused (fiig-bench G7). The context layer is the exception: Go code the
// call hands it to may keep it (database/sql's rows watch it until they
// close), so a call that can reach such code allocates its own. A rule,
// formula or conversion can't: it touches no capability (B10), so it uses
// own, the layer kept in its frame.
//
// ADR 0161 §3: the frame is also what a compiled scope's typed code
// reads besides its locals, through Env.call: the Interp, the context,
// the stop flag (its context's, kept here too so a loop reads it without
// going through the context), and the arguments as passed, whose boxed
// values a number parameter passed on reuses. The Interp is its body's,
// which is compiled for one.
type callFrame struct {
	ctx  *callCtx
	own  callCtx
	stop *stopFlag
	env  Env
	args [frameArgs]Value
	// body is the compiled body the call runs, nil when bodies are
	// walked; its locals are env's slots (ADR 0154 tier 1) and nums (ADR
	// 0161 §2).
	body *cbody
	// ret is the number a body returns unboxed (ADR 0161 §5).
	ret int64
}

// numReturn, as the value a compiled body returns, says it returned a
// number of the lane it names, unboxed, in its frame's ret (ADR 0161 §5).
// It never leaves compiled code and callDeclValues: callDeclValues boxes
// it, and a call in a number lane reads ret.
type numReturn syntax.Lane

func (numReturn) isValue()         {}
func (r numReturn) String() string { return "<returned " + syntax.Lane(r).String() + ">" }

// passedInNums, as an argument, says the caller put it in the callee's
// nums itself (ADR 0161 §5).
var passedInNums Value = laneArg{}

type laneArg struct{}

func (laneArg) isValue()       {}
func (laneArg) String() string { return "<argument in nums>" }

const frameArgs = 4

// Frames that hold their slots, their nums, or both, so a call's frame
// and its locals are one allocation sized to the body (ADR 0154 tier 1,
// ADR 0161 §2). A frame with both is sized by whichever it needs more
// of. nums come last, after every pointer, so the collector never scans
// them.
type (
	frame1 struct {
		callFrame
		store [1]binding
	}
	frame2 struct {
		callFrame
		store [2]binding
	}
	frame4 struct {
		callFrame
		store [4]binding
	}
	frame8 struct {
		callFrame
		store [8]binding
	}
	frame16 struct {
		callFrame
		store [16]binding
	}
	// walkFrame is a frame for a body the tree walk runs, which binds its
	// parameters in its root scope's vars.
	walkFrame struct {
		callFrame
		own    envVars
		inline [frameArgs]binding
	}
	nums1 struct {
		callFrame
		nums [1]int64
	}
	nums2 struct {
		callFrame
		nums [2]int64
	}
	nums4 struct {
		callFrame
		nums [4]int64
	}
	nums8 struct {
		callFrame
		nums [8]int64
	}
	nums16 struct {
		callFrame
		nums [16]int64
	}
	both2 struct {
		callFrame
		store [2]binding
		nums  [2]int64
	}
	both4 struct {
		callFrame
		store [4]binding
		nums  [4]int64
	}
	both8 struct {
		callFrame
		store [8]binding
		nums  [8]int64
	}
	both16 struct {
		callFrame
		store [16]binding
		nums  [16]int64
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
		if fr, ok := body.frames.Get().(*callFrame); ok {
			if n <= frameArgs {
				return fr, fr.args[:n]
			}
			return fr, make([]Value, n)
		}
		size, nums = body.size, body.nums
	}
	var fr *callFrame
	switch need := max(size, nums); {
	case body == nil:
		f := &walkFrame{}
		f.own.list = f.inline[:0]
		f.env.vars = &f.own
		fr = &f.callFrame
	case need == 0:
		fr = &callFrame{}
	case need > 16:
		fr = &callFrame{}
		fr.env.slots, fr.env.nums = make([]binding, size), make([]int64, nums)
	case nums == 0:
		fr = slotFrame(size)
	case size == 0:
		fr = numFrame(nums)
	default:
		fr = bothFrame(size, nums)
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

// release gives fr back to its body for another call to reuse, once its
// caller has read what the call returned (fiig-bench G7): fiig has no
// closures and a concurrent expression waits for its bodies. Its locals,
// arguments and context are cleared so it keeps nothing alive; its child
// scopes are kept, which scratch resets as it hands them out. A frame
// the tree walk runs isn't reused.
func (fr *callFrame) release() {
	body := fr.body
	if body == nil {
		return
	}
	clear(fr.env.slots)
	fr.env.vars = nil
	fr.args = [frameArgs]Value{}
	fr.ctx, fr.stop = nil, nil
	fr.own = callCtx{}
	fr.ret = 0
	body.frames.Put(fr)
}

// slotFrame is a frame for size slots and no nums, 1 to 16.
func slotFrame(size int) *callFrame {
	switch {
	case size <= 1:
		f := &frame1{}
		f.env.slots = f.store[:size]
		return &f.callFrame
	case size <= 2:
		f := &frame2{}
		f.env.slots = f.store[:size]
		return &f.callFrame
	case size <= 4:
		f := &frame4{}
		f.env.slots = f.store[:size]
		return &f.callFrame
	case size <= 8:
		f := &frame8{}
		f.env.slots = f.store[:size]
		return &f.callFrame
	}
	f := &frame16{}
	f.env.slots = f.store[:size]
	return &f.callFrame
}

// numFrame is a frame for nums and no slots, 1 to 16.
func numFrame(nums int) *callFrame {
	switch {
	case nums <= 1:
		f := &nums1{}
		f.env.nums = f.nums[:nums]
		return &f.callFrame
	case nums <= 2:
		f := &nums2{}
		f.env.nums = f.nums[:nums]
		return &f.callFrame
	case nums <= 4:
		f := &nums4{}
		f.env.nums = f.nums[:nums]
		return &f.callFrame
	case nums <= 8:
		f := &nums8{}
		f.env.nums = f.nums[:nums]
		return &f.callFrame
	}
	f := &nums16{}
	f.env.nums = f.nums[:nums]
	return &f.callFrame
}

// bothFrame is a frame for size slots and nums, the larger 1 to 16.
func bothFrame(size, nums int) *callFrame {
	switch need := max(size, nums); {
	case need <= 2:
		f := &both2{}
		f.env.slots, f.env.nums = f.store[:size], f.nums[:nums]
		return &f.callFrame
	case need <= 4:
		f := &both4{}
		f.env.slots, f.env.nums = f.store[:size], f.nums[:nums]
		return &f.callFrame
	case need <= 8:
		f := &both8{}
		f.env.slots, f.env.nums = f.store[:size], f.nums[:nums]
		return &f.callFrame
	}
	f := &both16{}
	f.env.slots, f.env.nums = f.store[:size], f.nums[:nums]
	return &f.callFrame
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
	if _, ok := key.(callKey); ok && !c.info.forward {
		return &c.info
	}
	return c.Context.Value(key)
}

// withScope is ctx with s active, at ctx's call depth.
func withScope(ctx context.Context, s scope) context.Context {
	return context.WithValue(ctx, callKey{}, &callInfo{sc: s, depth: int32(callDepth(ctx))})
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
