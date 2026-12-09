package runtime

import (
	"context"
	"math"
	"strings"
	"sync"
	"sync/atomic"

	"fiig-lang/compiler/syntax"
)

// ADR 0115 §4: a declaration's body is turned into Go closures once, the
// first time it is called, rather than walked node by node on every run.
// A closure does what evalStmt or evalExpr would for its node, in the same
// Env, so the two agree by construction; a node this file doesn't compile
// gets a closure that hands it to them. Arithmetic and comparisons work on
// int64 while both operands are ints, so an expression boxes only the
// value it finally produces, and constants are boxed once, here.

// A cstmt runs one statement, with evalStmt's results.
type cstmt func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault)

// A cexpr evaluates one expression, with evalExpr's results.
type cexpr func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault)

// cblock is a compiled block. names is what it binds in a scope of its
// own, nil when it binds nothing and so runs in its parent's.
type cblock struct {
	stmts []cstmt
	names *scopeNames
	// typed is the statements as typed code, when every one writes a
	// number-lane local (ADR 0161 §3): a loop whose body is only those
	// runs them directly.
	typed []ctstmt
}

// A ctstmt is a statement that writes a number-lane local, as typed code
// that takes only the Env (ADR 0161 §3).
type ctstmt func(env *Env) *Fault

// runTyped is run for a block whose statements are all typed. The loop
// running it checks the stop flag each iteration (ADR 0059 §4), and a
// call a statement makes checks it on entry, so it checks no more.
func (b *cblock) runTyped(env *Env) *Fault {
	for _, s := range b.typed {
		if f := s(env); f != nil {
			return f
		}
	}
	return nil
}

// cbody is a declaration's body compiled: its block, the names its root
// scope binds (the parameters first), how many slots a call needs (ADR
// 0154 tier 1), and how many nums, and where each parameter goes (ADR
// 0161 §2).
type cbody struct {
	block  *cblock
	names  *scopeNames
	size   int
	nums   int
	params []rlocal
	// in is the Interp it is compiled for, which typed code hands nodes
	// that aren't typed to (ADR 0161 §3).
	in *Interp
	// frames are frames for calls of it that have returned, for the next
	// call to reuse (fiig-bench G7).
	frames sync.Pool
}

// run is evalBlock. Each statement first checks the stop flag (ADR 0161
// §4).
func (b *cblock) run(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
	stop := env.call.stop
	for _, s := range b.stmts {
		if stop.set.Load() {
			return nil, false, env.cancelled()
		}
		val, returned, fault := s(in, ctx, env)
		if fault != nil {
			return nil, false, fault
		}
		if returned {
			return val, true, nil
		}
	}
	return nil, false, nil
}

// in runs b as a nested block of env's: in a child scope when it binds
// names, as evalBlock(ctx, b, env.Child(), ...) does, but reused.
func (b *cblock) in(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
	if b.names != nil {
		env = env.scratch(b.names)
	}
	return b.run(in, ctx, env)
}

// compiledBody is body compiled, once per Interp, with params bound
// first in its root scope.
func (in *Interp) compiledBody(params []syntax.Param, body *syntax.Block) *cbody {
	if c, ok := in.compiled.Load(body); ok {
		return c.(*cbody)
	}
	r := &resolver{lanes: body.Lanes}
	names := r.open()
	locals := make([]rlocal, len(params))
	for i, p := range params {
		locals[i] = r.declare(p.Start, p.Name, false)
		// A frame holds as many arguments as passed, for this.
		if inNums(locals[i].lane) && len(params) <= frameArgs {
			r.params = append(r.params, i)
		}
	}
	block := compileStmts(body, true, r)
	r.close()
	c, _ := in.compiled.LoadOrStore(body, &cbody{block: block, names: names, size: r.size, nums: r.nums, params: locals, in: in})
	return c.(*cbody)
}

// compiledTestBody is a test's body compiled, once per Interp: a block
// with no parameters that produces nothing (ADR 0154 tier 1).
func (in *Interp) compiledTestBody(body *syntax.Block) *cbody {
	if c, ok := in.compiled.Load(body); ok {
		return c.(*cbody)
	}
	// A test returns nothing, so nothing in it returns a number unboxed.
	r := &resolver{lanes: body.Lanes, boxedReturns: 1}
	names := r.open()
	block := compileStmts(body, false, r)
	r.close()
	c, _ := in.compiled.LoadOrStore(body, &cbody{block: block, names: names, size: r.size, nums: r.nums, in: in})
	return c.(*cbody)
}

// compileBlock is a nested block, in a scope of its own.
func compileBlock(b *syntax.Block, producing bool, r *resolver) *cblock {
	names := r.open()
	out := compileStmts(b, producing, r)
	r.close()
	if len(names.names) > 0 {
		out.names = names
	}
	return out
}

// compileStmts is b's statements, binding in the innermost open scope.
func compileStmts(b *syntax.Block, producing bool, r *resolver) *cblock {
	out := &cblock{stmts: make([]cstmt, len(b.Stmts))}
	typed := make([]ctstmt, 0, len(b.Stmts))
	for i, s := range b.Stmts {
		if binding, ok := s.(*syntax.Binding); ok {
			if t := compileNumBinding(binding, r); t != nil {
				typed = append(typed, t)
				out.stmts[i] = func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
					if f := t(env); f != nil {
						return untyped(f)
					}
					return nil, false, nil
				}
				continue
			}
		}
		out.stmts[i] = compileStmt(s, producing && i == len(b.Stmts)-1, r)
	}
	if len(typed) == len(b.Stmts) && len(typed) > 0 {
		out.typed = typed
	}
	return out
}

func compileStmt(s syntax.Stmt, producingHere bool, r *resolver) cstmt {
	switch s := s.(type) {
	case *syntax.Binding:
		return compileBinding(s, r)
	case *syntax.ExprStmt:
		value := compileExpr(s.Value, r)
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			val, earlyReturn, fault := value(in, ctx, env)
			if fault != nil {
				return nil, false, fault
			}
			if earlyReturn || producingHere {
				return val, true, nil
			}
			return nil, false, nil
		}
	case *syntax.ReturnStmt:
		if s.Value == nil {
			return func(*Interp, context.Context, *Env) (Value, bool, *Fault) { return None{}, true, nil }
		}
		if lane := r.exprLane(s.Value); inNums(lane) && r.boxedReturns == 0 {
			// ADR 0161 §5: the number goes back unboxed, in the frame.
			value, mark := lanedNum(s.Value, lane, r), Value(numReturn(lane))
			return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
				n, fault := value(env)
				if fault != nil {
					return untyped(fault)
				}
				env.call.ret = n
				return mark, true, nil
			}
		}
		value := compileExpr(s.Value, r)
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			val, _, fault := value(in, ctx, env)
			if fault != nil {
				return nil, false, fault
			}
			return val, true, nil
		}
	case *syntax.BreakStmt:
		jump := Value(loopJump{label: s.Label, brk: true})
		return func(*Interp, context.Context, *Env) (Value, bool, *Fault) { return jump, true, nil }
	case *syntax.ContinueStmt:
		jump := Value(loopJump{label: s.Label})
		return func(*Interp, context.Context, *Env) (Value, bool, *Fault) { return jump, true, nil }
	case *syntax.IfStmt:
		return compileIf(s, producingHere, r)
	case *syntax.WhileStmt:
		return compileWhile(s, r)
	case *syntax.ForStmt:
		return compileFor(s, r)
	case *syntax.MatchStmt:
		return compileMatch(s, producingHere, r)
	case *syntax.TransactionStmt:
		return compileTransaction(s, producingHere, r)
	case *syntax.ExpectStmt:
		// `expect x is Pattern` binds the pattern's names in this scope.
		if s.Pattern != nil {
			r.declarePattern(s.Pattern)
		}
	}
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		return in.evalStmt(ctx, s, env, producingHere)
	}
}

// compileBinding is a binding statement: a declaration binds in env's own
// scope, and any other binding reassigns the reassignable local it names
// or else binds, as evalStmt does. A local in a number lane is
// compileNumBinding's, written to nums from typed code (ADR 0161 §3).
func compileBinding(s *syntax.Binding, r *resolver) cstmt {
	name, typed := s.Name, s.Type != nil
	found := r.find(name)
	reassigns := !typed && found.at >= 0 && found.reassignable
	lane := found.lane
	if !reassigns {
		lane = r.localLane(s.Start, name, true)
	}
	value := compileExpr(s.Value, r)
	slot := found.at
	if !reassigns {
		slot = r.declareIn(name, lane, typed).at
	}
	// The closure writes the slot itself, rather than through another
	// closure, since a binding runs on every loop iteration.
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		val, earlyReturn, fault := value(in, ctx, env)
		if fault != nil {
			return nil, false, fault
		}
		if earlyReturn {
			return val, true, nil
		}
		at := &env.slots[slot]
		if !reassigns {
			at.name, at.reassignable = name, typed
		}
		at.v = val
		return nil, false, nil
	}
}

// compileNumBinding is a binding of a local in a number lane, which writes
// its nums entry from typed code (ADR 0161 §3), or nil for any other.
func compileNumBinding(s *syntax.Binding, r *resolver) ctstmt {
	name, typed := s.Name, s.Type != nil
	found := r.find(name)
	reassigns := !typed && found.at >= 0 && found.reassignable
	lane := found.lane
	if !reassigns {
		lane = r.localLane(s.Start, name, true)
	}
	if !inNums(lane) {
		return nil
	}
	// The value can't see the name it binds, so it is compiled first.
	value := lanedNum(s.Value, lane, r)
	if !reassigns {
		found = r.declareIn(name, lane, typed)
	}
	at := found.at
	return func(env *Env) *Fault {
		n, fault := value(env)
		if fault != nil {
			return fault
		}
		env.nums[at] = n
		return nil
	}
}

// compileCond is evalCond, typed (ADR 0161 §3): whether the condition
// holds, or an early return from it, which untyped turns back into one.
func compileCond(e syntax.Expr, r *resolver) cbool {
	return boolOf(e, "condition did not evaluate to a boolean (got %s)", r)
}

func compileIf(s *syntax.IfStmt, producingHere bool, r *resolver) cstmt {
	conds := []cbool{compileCond(s.Cond, r)}
	blocks := []*cblock{compileBlock(s.Then, producingHere, r)}
	for _, ei := range s.ElseIfs {
		conds = append(conds, compileCond(ei.Cond, r))
		blocks = append(blocks, compileBlock(ei.Then, producingHere, r))
	}
	var otherwise *cblock
	if s.Else != nil {
		otherwise = compileBlock(s.Else, producingHere, r)
	}
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		for i, cond := range conds {
			ok, fault := cond(env)
			if fault != nil {
				return untyped(fault)
			}
			if ok {
				return blocks[i].in(in, ctx, env)
			}
		}
		if otherwise != nil {
			return otherwise.in(in, ctx, env)
		}
		return nil, false, nil
	}
}

func compileWhile(s *syntax.WhileStmt, r *resolver) cstmt {
	cond := compileCond(s.Cond, r)
	body := compileBlock(s.Body, false, r)
	label := s.Label
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		// One scope for the body, emptied each iteration (ADR 0115 §3).
		bodyEnv := env
		if body.names != nil {
			bodyEnv = env.scratch(body.names)
		}
		stop := env.call.stop
		for {
			// ADR 0059 §4, read as a flag (ADR 0161 §4).
			if stop.set.Load() {
				return nil, false, env.cancelled()
			}
			ok, fault := cond(env)
			if fault != nil {
				return untyped(fault)
			}
			if !ok {
				return nil, false, nil
			}
			if body.names != nil {
				bodyEnv.reset()
			}
			if body.typed != nil {
				// Typed statements can't break, continue or return.
				if fault := body.runTyped(bodyEnv); fault != nil {
					return untyped(fault)
				}
				continue
			}
			val, jumped, fault := body.run(in, ctx, bodyEnv)
			if exit, out, outJumped, outFault := loopExit(val, jumped, fault, label); exit {
				return out, outJumped, outFault
			}
		}
	}
}

func compileFor(s *syntax.ForStmt, r *resolver) cstmt {
	iterable := compileExpr(s.Iterable, r)
	// The loop variable and the body's names share one scope.
	names := r.open()
	varLocal, valueLocal := r.declare(s.Start, s.Var, false), rlocal{at: -1}
	if s.Value != "" {
		valueLocal = r.declare(s.Start, s.Value, false)
	}
	varSlot, numVar := varLocal.at, inNums(varLocal.lane)
	body := compileStmts(s.Body, false, r)
	r.close()
	name, valueName, label := s.Var, s.Value, s.Label
	// pairs is evalPairFor: `for (key, value in m)` over a map or a batch
	// (ADR 0065 §7, ADR 0148), with `_` left unbound.
	pairs := func(in *Interp, ctx context.Context, env *Env, entries []pair) (Value, bool, *Fault) {
		bodyEnv := env.scratch(names)
		stop := env.call.stop
		for _, en := range entries {
			if stop.set.Load() {
				return nil, false, bodyEnv.cancelled()
			}
			bodyEnv.reset()
			if name != "_" {
				bodyEnv.setLocal(varLocal, name, en.k)
			}
			if valueLocal.at >= 0 && valueName != "_" {
				bodyEnv.setLocal(valueLocal, valueName, en.v)
			}
			val, jumped, fault := body.run(in, ctx, bodyEnv)
			if exit, out, outJumped, outFault := loopExit(val, jumped, fault, label); exit {
				return out, outJumped, outFault
			}
		}
		return nil, false, nil
	}
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		iterVal, earlyReturn, fault := iterable(in, ctx, env)
		if fault != nil || earlyReturn {
			return iterVal, earlyReturn, fault
		}
		var count int
		var list []Value
		var data []byte
		switch it := iterVal.(type) {
		case Map:
			return pairs(in, ctx, env, mapPairs(it))
		case BatchResult:
			return pairs(in, ctx, env, batchPairs(it))
		case List:
			list, count = it.Elems, len(it.Elems)
		case Bytes:
			// ADR 0058 §1: each byte as an int, read in place.
			data, count = it.B, len(it.B)
		default:
			return nil, false, Faultf("for ... in iterable is not a List or bytes (got %s)", iterVal)
		}
		// One scope for the variable and the body, emptied each iteration.
		bodyEnv := env.scratch(names)
		stop := env.call.stop
		for i := range count {
			// ADR 0059 §4, read as a flag (ADR 0161 §4).
			if stop.set.Load() {
				return nil, false, bodyEnv.cancelled()
			}
			bodyEnv.reset()
			if numVar {
				if list != nil {
					bodyEnv.nums[varSlot] = mustUnbox(varLocal.lane, name, list[i])
				} else {
					bodyEnv.nums[varSlot] = int64(data[i])
				}
				if body.typed != nil {
					if fault := body.runTyped(bodyEnv); fault != nil {
						return untyped(fault)
					}
					continue
				}
				val, jumped, fault := body.run(in, ctx, bodyEnv)
				if exit, out, outJumped, outFault := loopExit(val, jumped, fault, label); exit {
					return out, outJumped, outFault
				}
				continue
			}
			v := &bodyEnv.slots[varSlot]
			v.name = name
			if list != nil {
				v.v = list[i]
			} else {
				v.v = intValue(int64(data[i]))
			}
			val, jumped, fault := body.run(in, ctx, bodyEnv)
			if exit, out, outJumped, outFault := loopExit(val, jumped, fault, label); exit {
				return out, outJumped, outFault
			}
		}
		return nil, false, nil
	}
}

func compileMatch(s *syntax.MatchStmt, producingHere bool, r *resolver) cstmt {
	subject := compileExpr(s.Subject, r)
	arms, ok := compileArms(s, producingHere, r)
	if !ok {
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			return in.evalStmt(ctx, s, env, producingHere)
		}
	}
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		v, earlyReturn, fault := subject(in, ctx, env)
		if fault != nil {
			return nil, false, fault
		}
		if earlyReturn {
			return v, true, nil
		}
		// One scope for the arms, emptied before each is tried (ADR 0115 §3).
		for _, a := range arms {
			armEnv := env.scratch(a.names)
			matched := false
			if a.bytes != nil {
				matched = a.bytes.match(v, armEnv)
			} else {
				matched = MatchPattern(a.pattern, v, armEnv)
			}
			if !matched {
				continue
			}
			if a.block != nil {
				return a.block.run(in, ctx, armEnv)
			}
			val, earlyReturn, fault := a.expr(in, ctx, armEnv)
			if fault != nil {
				return nil, false, fault
			}
			if earlyReturn || producingHere {
				return val, true, nil
			}
			return nil, false, nil
		}
		return nil, false, Faultf("no match arm matched %s", v)
	}
}

// A carm is a compiled match arm: its pattern, the names it binds, and
// its value or its block, which runs in the arm's scope.
type carm struct {
	pattern syntax.Pattern
	// bytes is pattern compiled, when it is a binary pattern.
	bytes *cpattern
	names *scopeNames
	expr  cexpr
	block *cblock
}

// compileArms is s's arms, each in a scope of its own holding what its
// pattern binds; false for an arm body this doesn't compile.
func compileArms(s *syntax.MatchStmt, producing bool, r *resolver) ([]carm, bool) {
	arms := make([]carm, len(s.Arms))
	for i, a := range s.Arms {
		arms[i].pattern = a.Pattern
		arms[i].names = r.open()
		r.declarePattern(a.Pattern)
		if bp, ok := a.Pattern.(*syntax.BytesPattern); ok {
			arms[i].bytes = compileBytesPattern(bp, r)
		}
		switch body := a.Body.(type) {
		case syntax.ExprBody:
			arms[i].expr = compileExpr(body.Expr, r)
		case *syntax.Block:
			arms[i].block = compileStmts(body, producing, r)
		default:
			r.close()
			return nil, false
		}
		r.close()
	}
	return arms, true
}

// constExpr is a closure producing v, boxed once.
func constExpr(v Value) cexpr {
	return func(*Interp, context.Context, *Env) (Value, bool, *Fault) { return v, false, nil }
}

// compileExpr is e compiled for a context that takes a Value. A node in
// a number or the bool lane that typed code computes itself is computed
// typed and boxed once, here (ADR 0161 §3); a constant is boxed once,
// when it is compiled.
func compileExpr(e syntax.Expr, r *resolver) cexpr {
	if _, isName := e.(*syntax.Ident); isName {
		return compileValue(e, r)
	}
	if _, isConst := constValue(e); !isConst {
		switch lane := r.exprLane(e); lane {
		case syntax.LaneInt, syntax.LaneFloat:
			if c := typedNum(e, lane, r); c != nil {
				return boxNum(c, lane)
			}
		case syntax.LaneBool:
			if c := typedBool(e, r); c != nil {
				return boxBool(c)
			}
		}
	}
	return compileValue(e, r)
}

// compileValue is e compiled as a value, as the tree walk evaluates it.
func compileValue(e syntax.Expr, r *resolver) cexpr {
	r.exprLane(e)
	if v, ok := constValue(e); ok {
		return constExpr(v)
	}
	switch e := e.(type) {
	case *syntax.Ident:
		switch e.Name {
		case "None":
			return constExpr(None{})
		case "true", "false":
			return constExpr(Bool(e.Name == "true"))
		}
		if l := r.find(e.Name); inNums(l.lane) {
			if p := r.paramOf(l); p >= 0 {
				// A parameter is never reassigned, so the value it was
				// passed is its value, already boxed.
				lane, at := l.lane, l.at
				return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
					if v := env.call.args[p]; v != passedInNums {
						return v, false, nil
					}
					return boxLane(lane, env.nums[at]), false, nil
				}
			}
			at, lane := l.at, l.lane
			return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
				return boxLane(lane, env.nums[at]), false, nil
			}
		}
		name, at := e.Name, r.slotOf(e.Name)
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			if b := env.local(at, name); b != nil {
				return b.value(), false, nil
			}
			// A group used as a value, or an undefined name.
			return in.evalExpr(ctx, e, env)
		}
	case *syntax.StringLit:
		return compileString(e, r)
	case *syntax.ParenExpr:
		return compileExpr(e.Inner, r)
	case *syntax.NotExpr:
		operand := compileExpr(e.Operand, r)
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			v, earlyReturn, fault := operand(in, ctx, env)
			if fault != nil || earlyReturn {
				return v, earlyReturn, fault
			}
			b, ok := v.(Bool)
			if !ok {
				return nil, false, Faultf("`not` operand is not a boolean (got %s)", v)
			}
			return Bool(!b), false, nil
		}
	case *syntax.TryExpr:
		operand := compileExpr(e.Operand, r)
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			v, earlyReturn, fault := operand(in, ctx, env)
			if fault != nil || earlyReturn {
				return v, earlyReturn, fault
			}
			rv, ok := v.(Result)
			if !ok {
				return nil, false, Faultf("`?` operand is not a Result (got %s)", v)
			}
			if rv.Ok {
				return rv.Value, false, nil
			}
			return rv, true, nil
		}
	case *syntax.ListLit:
		elems := make([]cexpr, len(e.Elems))
		for i, el := range e.Elems {
			elems[i] = compileExpr(el, r)
		}
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			out := make([]Value, len(elems))
			for i, el := range elems {
				v, earlyReturn, fault := el(in, ctx, env)
				if fault != nil || earlyReturn {
					return v, earlyReturn, fault
				}
				out[i] = v
			}
			return List{Elems: out}, false, nil
		}
	case *syntax.BinaryExpr:
		return compileBinary(e, r)
	case *syntax.NegExpr:
		return compileNeg(e, r)
	case *syntax.BitNotExpr:
		operand := compileExpr(e.Operand, r)
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			v, earlyReturn, fault := operand(in, ctx, env)
			if fault != nil || earlyReturn {
				return v, earlyReturn, fault
			}
			n, ok := v.(Int)
			if !ok {
				return nil, false, Faultf("`~` operand is not an int (got %s)", v)
			}
			return intValue(^int64(n)), false, nil
		}
	case *syntax.MatchExpr:
		return compileMatchValue(e.Match, r)
	case *syntax.MapLit:
		return compileMapLit(e, r)
	case *syntax.ListForm:
		return compileListForm(e, r)
	case *syntax.RetryExpr:
		if c := compileRetry(e, r); c != nil {
			return c
		}
	case *syntax.ConcurrentExpr:
		if c := compileConcurrent(e, r); c != nil {
			return c
		}
	case *syntax.SavepointExpr:
		call := compileExpr(e.Call, r)
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			return savepointWith(ctx, e, func(ctx context.Context) (Value, bool, *Fault) {
				return call(in, ctx, env)
			})
		}
	case *syntax.SortedExpr:
		return compileSorted(e, r)
	case *syntax.BytesLit:
		return compileBytesLit(e, r)
	case *syntax.FieldAccess:
		return compileFieldAccess(e, r)
	case *syntax.CallExpr:
		if c := compileCall(e, r); c != nil {
			return c
		}
	}
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		return in.evalExpr(ctx, e, env)
	}
}

// compileBytesLit is evalBytesLit, with each int segment's value computed
// as an int64 and the buffer sized for the fixed-width segments up front.
func compileBytesLit(e *syntax.BytesLit, r *resolver) cexpr {
	segs := e.Segments
	var head cexpr
	if len(segs) > 0 && segs[0].Encoding.Kind == syntax.SegBytes {
		head, segs = compileExpr(segs[0].Value, r), segs[1:]
	}
	type segment struct {
		enc   syntax.Encoding
		num   cnum // an int segment's value, typed (ADR 0161 §3)
		value cexpr
	}
	compiled := make([]segment, len(segs))
	fixed := 0
	for i, seg := range segs {
		compiled[i].enc = seg.Encoding
		if seg.Encoding.Kind == syntax.SegInt {
			fixed += seg.Encoding.Bits
			if lane := r.exprLane(seg.Value); lane == syntax.LaneInt {
				compiled[i].num = lanedNum(seg.Value, lane, r)
				continue
			}
		}
		compiled[i].value = compileExpr(seg.Value, r)
	}
	fixed = (fixed + 7) / 8
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		var start Bytes
		if head != nil {
			v, earlyReturn, fault := head(in, ctx, env)
			if fault != nil || earlyReturn {
				return v, earlyReturn, fault
			}
			b, ok := v.(Bytes)
			if !ok {
				return nil, false, Faultf("bytes segment value is not bytes (got %s)", v)
			}
			start = b
		}
		w := bitWriter{buf: make([]byte, 0, fixed)}
		for _, seg := range compiled {
			switch seg.enc.Kind {
			case syntax.SegInt:
				var n int64
				if seg.num != nil {
					var f *Fault
					if n, f = seg.num(env); f != nil {
						return untyped(f)
					}
				} else {
					v, earlyReturn, fault := seg.value(in, ctx, env)
					if fault != nil || earlyReturn {
						return v, earlyReturn, fault
					}
					i, ok := v.(Int)
					if !ok {
						return nil, false, Faultf("%s segment value is not an int (got %s)", seg.enc.Name, v)
					}
					n = int64(i)
				}
				if !intFits(n, seg.enc) {
					return nil, false, Faultf("%d does not fit in %s", n, seg.enc.Name)
				}
				w.writeInt(n, seg.enc)
			case syntax.SegBytes:
				v, earlyReturn, fault := seg.value(in, ctx, env)
				if fault != nil || earlyReturn {
					return v, earlyReturn, fault
				}
				b, ok := v.(Bytes)
				if !ok {
					return nil, false, Faultf("bytes segment value is not bytes (got %s)", v)
				}
				w.writeBytes(b.B)
			case syntax.SegUTF8:
				v, earlyReturn, fault := seg.value(in, ctx, env)
				if fault != nil || earlyReturn {
					return v, earlyReturn, fault
				}
				str, ok := v.(Str)
				if !ok {
					return nil, false, Faultf("utf8 segment value is not a string (got %s)", v)
				}
				w.writeBytes([]byte(str))
			}
		}
		if w.nbits%8 != 0 {
			return nil, false, Faultf("binary expression is %d bits, not whole bytes", w.nbits)
		}
		if head == nil {
			return Bytes{B: w.buf}, false, nil
		}
		return growBytes(start, w.buf), false, nil
	}
}

func compileString(e *syntax.StringLit, r *resolver) cexpr {
	parts := make([]cexpr, len(e.Parts))
	interpolated := false
	for i, part := range e.Parts {
		if part.Interp != nil {
			parts[i] = compileExpr(part.Interp, r)
			interpolated = true
		}
	}
	if !interpolated {
		var sb strings.Builder
		for _, part := range e.Parts {
			sb.WriteString(part.Text)
		}
		return constExpr(Str(sb.String()))
	}
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		var sb strings.Builder
		for i, part := range e.Parts {
			if parts[i] == nil {
				sb.WriteString(part.Text)
				continue
			}
			v, earlyReturn, fault := parts[i](in, ctx, env)
			if fault != nil || earlyReturn {
				return v, earlyReturn, fault
			}
			sb.WriteString(v.String())
		}
		return Str(sb.String()), false, nil
	}
}

// compileFieldAccess reads a field. A local's field is read directly; a
// name that isn't a local (a config, an enum, a group) and an imported
// package's enum go to evalFieldAccess; any other target is compiled, and
// its field read as evalFieldAccess reads one.
func compileFieldAccess(e *syntax.FieldAccess, r *resolver) cexpr {
	walk := func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		return in.evalFieldAccess(ctx, e, env)
	}
	field := e.Field
	switch target := e.Target.(type) {
	case *syntax.Ident:
		name, at := target.Name, r.slotOf(target.Name)
		if at < 0 {
			// Not a local: an enum's variant, or a config's field. A
			// variant is the same value every time, so it is built once
			// (ADR 0154 tier 1); a config is read every time.
			var variant atomic.Pointer[Value]
			return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
				if v := variant.Load(); v != nil {
					return *v, false, nil
				}
				v, earlyReturn, fault := walk(in, ctx, env)
				if fault == nil && !earlyReturn && in.namesEnum(ctx, name) {
					variant.Store(&v)
				}
				return v, earlyReturn, fault
			}
		}
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			if b := env.local(at, name); b != nil {
				if rec, ok := b.v.(Record); ok {
					if f, ok := rec.Field(field); ok {
						return f, false, nil
					}
				}
			}
			return walk(in, ctx, env)
		}
	case *syntax.FieldAccess:
		// `alias.Enum.Variant` names an imported enum's variant; `a.b.c`
		// reads fields. Which it is depends on whether the root is a local.
		root, isName := target.Target.(*syntax.Ident)
		at := -1
		if isName {
			at = r.slotOf(root.Name)
		}
		if isName && at < 0 {
			// The root isn't a local, so `root.x` is no value to compile:
			// `alias.Enum` names a type.
			return walk
		}
		value := compileExpr(target, r)
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			if isName && env.local(at, root.Name) == nil {
				return walk(in, ctx, env)
			}
			v, earlyReturn, fault := value(in, ctx, env)
			if fault != nil || earlyReturn {
				return v, earlyReturn, fault
			}
			return in.fieldOf(ctx, v, field)
		}
	}
	value := compileExpr(e.Target, r)
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		v, earlyReturn, fault := value(in, ctx, env)
		if fault != nil || earlyReturn {
			return v, earlyReturn, fault
		}
		return in.fieldOf(ctx, v, field)
	}
}

// namesEnum is whether name, read as evalFieldAccess reads a name that
// isn't a local, is an enum: not a config group, and an enum declaration.
func (in *Interp) namesEnum(ctx context.Context, name string) bool {
	sc := in.scope(ctx)
	if g, ok := sc.groups[name]; ok && g.Config != nil {
		return false
	}
	decl, found := sc.universe.Lookup(name)
	if !found {
		return false
	}
	_, isEnum := decl.(*syntax.EnumDecl)
	return isEnum
}

// compileNeg is unary minus, as evalExpr does it.
func compileNeg(e *syntax.NegExpr, r *resolver) cexpr {
	operand := compileExpr(e.Operand, r)
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		v, earlyReturn, fault := operand(in, ctx, env)
		if fault != nil || earlyReturn {
			return v, earlyReturn, fault
		}
		switch n := v.(type) {
		case Float:
			neg, _ := finite(-float64(n))
			return Float(neg), false, nil
		case Decimal:
			return Decimal{n.Neg()}, false, nil
		case Int:
			neg, ok := intNeg(int64(n))
			if !ok {
				return nil, false, Faultf("integer overflow at %s: -(%d) does not fit in int", e.Start, n)
			}
			return intValue(neg), false, nil
		}
		return nil, false, Faultf("unary `-` operand is not a number (got %s)", v)
	}
}

// compileMatchValue is evalMatchValue: a match used as a value.
func compileMatchValue(s *syntax.MatchStmt, r *resolver) cexpr {
	subject := compileExpr(s.Subject, r)
	arms, ok := compileArms(s, false, r)
	if !ok {
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			return in.evalMatchValue(ctx, s, env)
		}
	}
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		v, earlyReturn, fault := subject(in, ctx, env)
		if fault != nil || earlyReturn {
			return v, earlyReturn, fault
		}
		for _, a := range arms {
			armEnv := env.scratch(a.names)
			matched := false
			if a.bytes != nil {
				matched = a.bytes.match(v, armEnv)
			} else {
				matched = MatchPattern(a.pattern, v, armEnv)
			}
			if !matched {
				continue
			}
			if a.expr != nil {
				return a.expr(in, ctx, armEnv)
			}
			val, earlyReturn, fault := a.block.run(in, ctx, armEnv)
			if fault != nil || earlyReturn {
				return val, earlyReturn, fault
			}
			return nil, false, Faultf("a match arm used as a value ended without a value")
		}
		return nil, false, Faultf("no match arm matched %s", v)
	}
}

// compileTransaction is evalTransaction with its block compiled: a rerun
// restores the reassignable locals from slots as from any scope.
func compileTransaction(s *syntax.TransactionStmt, producingHere bool, r *resolver) cstmt {
	// The block runs in a frame of its own (runUnder), so a return in it
	// boxes its value.
	r.boxedReturns++
	block := compileBlock(s.Body, producingHere, r)
	r.boxedReturns--
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		return in.transactionWith(ctx, s, env, func(txCtx context.Context) (Value, bool, *Fault) {
			// The block's typed code runs under txCtx too (ADR 0161 §3).
			txEnv := env.scratch(block.names)
			if release := txEnv.runUnder(txCtx, nil, env); release != nil {
				defer release()
			}
			return block.run(in, txCtx, txEnv)
		})
	}
}

// compileProducingBody is runProducingBody's body compiled, or nil for
// one this doesn't compile.
func compileProducingBody(body syntax.Body, r *resolver) cexpr {
	// A return in it gives the body's value, not the call's.
	r.boxedReturns++
	defer func() { r.boxedReturns-- }()
	switch body := body.(type) {
	case syntax.ExprBody:
		return compileExpr(body.Expr, r)
	case *syntax.Block:
		block := compileBlock(body, true, r)
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			return block.in(in, ctx, env)
		}
	}
	return nil
}

// compileRetry is evalRetry with its attempts and body compiled.
func compileRetry(e *syntax.RetryExpr, r *resolver) cexpr {
	attempts := compileExpr(e.Attempts, r)
	body := compileProducingBody(e.Body, r)
	if body == nil {
		return nil
	}
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		n, earlyReturn, fault := attempts(in, ctx, env)
		if fault != nil || earlyReturn {
			return n, earlyReturn, fault
		}
		return in.retryWith(ctx, n, func() (Value, bool, *Fault) {
			return body(in, ctx, env)
		})
	}
}

// compileConcurrent is evalConcurrent with its iterable and body compiled.
// The bodies run at once, each in a goroutine of its own, so each gets a
// copy of the call's slots: a body reads the locals around it and binds
// its own, and never writes one it shares (the checker's R3).
func compileConcurrent(e *syntax.ConcurrentExpr, r *resolver) cexpr {
	iterable := compileExpr(e.Iterable, r)
	names := r.open()
	local := r.declare(e.Start, e.Var, false)
	body := compileProducingBody(e.Body, r)
	r.close()
	if body == nil {
		return nil
	}
	name := e.Var
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		return in.concurrentWith(ctx, e, env, func(ctx context.Context) (Value, bool, *Fault) {
			return iterable(in, ctx, env)
		}, func(ctx context.Context, key Value) (Value, *Fault) {
			bodyEnv := &Env{parent: env, slots: make([]binding, len(env.slots)), names: names}
			copy(bodyEnv.slots, env.slots)
			if len(env.nums) > 0 {
				bodyEnv.nums = append([]int64(nil), env.nums...)
			}
			// A body runs under a context of its own, which the others'
			// faults cancel, so it watches that (ADR 0161 §4).
			if release := bodyEnv.runUnder(ctx, nil, env); release != nil {
				defer release()
			}
			bodyEnv.setLocal(local, name, key)
			v, _, fault := body(in, ctx, bodyEnv)
			return v, fault
		})
	}
}

// compileListForm is evalListForm: the body runs compiled, in a scope of
// its own binding the form's variable, emptied for each element.
func compileListForm(e *syntax.ListForm, r *resolver) cexpr {
	iterable := compileExpr(e.Iterable, r)
	names := r.open()
	local := r.declare(e.Start, e.Var, false)
	body := compileExpr(e.Body, r)
	r.close()
	name := e.Var
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		v, earlyReturn, fault := iterable(in, ctx, env)
		if fault != nil || earlyReturn {
			return v, earlyReturn, fault
		}
		eval := func(elem Value) (Value, bool, *Fault) {
			bodyEnv := env.scratch(names)
			bodyEnv.setLocal(local, name, elem)
			return body(in, ctx, bodyEnv)
		}
		if e.Form == "mapErr" {
			return mapErrOver(v, eval)
		}
		list, ok := v.(List)
		if !ok {
			return nil, false, Faultf("%s takes a List, got %s", e.Form, v)
		}
		return in.listFormOver(e, list.Elems, eval)
	}
}

// compileSorted is evalSorted: the keys run compiled, in a scope of their
// own binding the form's variable, emptied for each element.
func compileSorted(e *syntax.SortedExpr, r *resolver) cexpr {
	iterable := compileExpr(e.Iterable, r)
	names := r.open()
	local := r.declare(e.Start, e.Var, false)
	keys := make([]cexpr, len(e.Keys))
	for i, k := range e.Keys {
		keys[i] = compileExpr(k.Key, r)
	}
	r.close()
	name := e.Var
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		v, earlyReturn, fault := iterable(in, ctx, env)
		if fault != nil || earlyReturn {
			return v, earlyReturn, fault
		}
		list, ok := v.(List)
		if !ok {
			return nil, false, Faultf("sorted takes a List, got %s", v)
		}
		return sortedOver(e, list.Elems, func(elem Value, into []Value) (Value, bool, *Fault) {
			keyEnv := env.scratch(names)
			keyEnv.setLocal(local, name, elem)
			for j, key := range keys {
				v, earlyReturn, fault := key(in, ctx, keyEnv)
				if fault != nil || earlyReturn {
					return v, earlyReturn, fault
				}
				into[j] = v
			}
			return nil, false, nil
		})
	}
}

// compileMapLit is a map literal, as evalExpr builds one: a repeated key
// is a fault (ADR 0065 §5).
func compileMapLit(e *syntax.MapLit, r *resolver) cexpr {
	keys := make([]cexpr, len(e.Entries))
	values := make([]cexpr, len(e.Entries))
	for i, en := range e.Entries {
		keys[i], values[i] = compileExpr(en.Key, r), compileExpr(en.Value, r)
	}
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		m := Map{}
		for i := range keys {
			k, earlyReturn, fault := keys[i](in, ctx, env)
			if fault != nil || earlyReturn {
				return k, earlyReturn, fault
			}
			v, earlyReturn, fault := values[i](in, ctx, env)
			if fault != nil || earlyReturn {
				return v, earlyReturn, fault
			}
			if _, dup := m.Get(k); dup {
				return nil, false, Faultf("the map literal at %s repeats the key %s; build a map with repeated keys with put", e.Start, k)
			}
			m = m.Put(k, v)
		}
		return m, false, nil
	}
}

func compileBinary(e *syntax.BinaryExpr, r *resolver) cexpr {
	switch e.Op {
	case syntax.OpAnd, syntax.OpOr, syntax.OpDefault:
		left, right := compileExpr(e.Left, r), compileExpr(e.Right, r)
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			l, earlyReturn, fault := left(in, ctx, env)
			if fault != nil || earlyReturn {
				return l, earlyReturn, fault
			}
			if e.Op == syntax.OpDefault {
				// ADR 0099: the right side runs only when the left is None.
				if _, isNone := l.(None); !isNone {
					return l, false, nil
				}
				return right(in, ctx, env)
			}
			lb, ok := l.(Bool)
			if !ok {
				return nil, false, Faultf("%s operand is not a boolean (got %s)", e.Op, l)
			}
			if e.Op == syntax.OpAnd && !bool(lb) {
				return Bool(false), false, nil
			}
			if e.Op == syntax.OpOr && bool(lb) {
				return Bool(true), false, nil
			}
			r, earlyReturn, fault := right(in, ctx, env)
			if fault != nil || earlyReturn {
				return r, earlyReturn, fault
			}
			rb, ok := r.(Bool)
			if !ok {
				return nil, false, Faultf("%s operand is not a boolean (got %s)", e.Op, r)
			}
			return rb, false, nil
		}
	case syntax.OpAdd, syntax.OpSub, syntax.OpMul, syntax.OpDiv, syntax.OpMod,
		syntax.OpBitAnd, syntax.OpBitOr, syntax.OpBitXor, syntax.OpShl, syntax.OpShr, syntax.OpUshr,
		syntax.OpEq, syntax.OpNe, syntax.OpLt, syntax.OpLe, syntax.OpGt, syntax.OpGe:
		// A number's arithmetic or comparison is typed (ADR 0161 §3); what
		// reaches here is on values, or in a tree the checker didn't see.
		left, right := compileExpr(e.Left, r), compileExpr(e.Right, r)
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			l, earlyReturn, fault := left(in, ctx, env)
			if fault != nil || earlyReturn {
				return l, earlyReturn, fault
			}
			rv, earlyReturn, fault := right(in, ctx, env)
			if fault != nil || earlyReturn {
				return rv, earlyReturn, fault
			}
			return in.applyBinary(e, l, rv)
		}
	}
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		return in.evalBinary(ctx, e, env)
	}
}

// compareFloats is a comparison of two floats, which are never NaN (ADR
// 0048 §2.3).
func compareFloats(op syntax.BinaryOp, a, b float64) bool {
	switch op {
	case syntax.OpEq:
		return a == b
	case syntax.OpNe:
		return a != b
	case syntax.OpLt:
		return a < b
	case syntax.OpLe:
		return a <= b
	case syntax.OpGt:
		return a > b
	}
	return a >= b
}

// compareInts is a comparison of two ints.
func compareInts(op syntax.BinaryOp, a, b int64) bool {
	switch op {
	case syntax.OpEq:
		return a == b
	case syntax.OpNe:
		return a != b
	case syntax.OpLt:
		return a < b
	case syntax.OpLe:
		return a <= b
	case syntax.OpGt:
		return a > b
	}
	return a >= b
}

// floatBits and floatOf move a float into and out of an int64, as nums
// holds one (ADR 0161 §2).
func floatBits(f float64) int64 { return int64(math.Float64bits(f)) }
func floatOf(n int64) float64   { return math.Float64frombits(uint64(n)) }

// Boxing an int above 255 into a Value allocates, so the ints programs
// count, index, and measure with most are boxed once, at start-up, as
// CPython and the JVM cache theirs (ADR 0115 §4).
const (
	smallIntMin = -1024
	smallIntEnd = 1 << 16
)

var smallInts = func() []Value {
	out := make([]Value, smallIntEnd-smallIntMin)
	for i := range out {
		out[i] = Int(i + smallIntMin)
	}
	return out
}()

// intValue is Int(n) as a Value, without allocating when n is small.
func intValue(n int64) Value {
	if n >= smallIntMin && n < smallIntEnd {
		return smallInts[n-smallIntMin]
	}
	return Int(n)
}
