package runtime

import (
	"context"
	"math"
	"strings"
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

// A cint evaluates an expression that is usually an int: v is nil when it
// produced the int n, and otherwise holds what it produced, the value of
// an early return, or nothing beside a fault.
type cint func(in *Interp, ctx context.Context, env *Env) (n int64, v Value, ret bool, f *Fault)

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
}

// run is evalBlock. Each statement first checks the stop flag (ADR 0161
// §4).
func (b *cblock) run(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
	stop := env.call.info.stop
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
// or else binds, as evalStmt does. An int from arithmetic is stored
// unboxed. A local in a number lane is written to nums, from typed code
// (ADR 0161 §3).
func compileBinding(s *syntax.Binding, r *resolver) cstmt {
	name, typed := s.Name, s.Type != nil
	found := r.find(name)
	reassigns := !typed && found.at >= 0 && found.reassignable
	lane := found.lane
	if !reassigns {
		lane = r.localLane(s.Start, name, true)
	}
	var ivalue cint
	var value cexpr
	arithmetic := isArithmetic(s.Value)
	if arithmetic {
		ivalue = compileInt(s.Value, r)
	} else {
		value = compileExpr(s.Value, r)
	}
	slot := found.at
	if !reassigns {
		slot = r.declareIn(name, lane, typed).at
	}
	// Each closure writes the slot itself, rather than through another
	// closure, since a binding runs on every loop iteration.
	if arithmetic {
		value := ivalue
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			n, v, earlyReturn, fault := value(in, ctx, env)
			if fault != nil {
				return nil, false, fault
			}
			if earlyReturn {
				return v, true, nil
			}
			at := &env.slots[slot]
			if !reassigns {
				at.name, at.reassignable = name, typed
			}
			at.setLane(n, v)
			return nil, false, nil
		}
	}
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
		at.v, at.n, at.isInt, at.isFloat = val, 0, false, false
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

// isArithmetic is whether e is arithmetic, so usually an int.
func isArithmetic(e syntax.Expr) bool {
	for {
		paren, ok := e.(*syntax.ParenExpr)
		if !ok {
			break
		}
		e = paren.Inner
	}
	b, ok := e.(*syntax.BinaryExpr)
	if !ok {
		return false
	}
	switch b.Op {
	case syntax.OpAdd, syntax.OpSub, syntax.OpMul, syntax.OpDiv, syntax.OpMod,
		syntax.OpBitAnd, syntax.OpBitOr, syntax.OpBitXor, syntax.OpShl, syntax.OpShr, syntax.OpUshr:
		return true
	}
	return false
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
		stop := env.call.info.stop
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
		stop := env.call.info.stop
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
		stop := env.call.info.stop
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
				v.n, v.isInt = int64(data[i]), true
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
		operand := compileInt(e.Operand, r)
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			n, v, earlyReturn, fault := operand(in, ctx, env)
			if fault != nil || earlyReturn {
				return v, earlyReturn, fault
			}
			if v != nil {
				return nil, false, Faultf("`~` operand is not an int (got %s)", v)
			}
			return intValue(^n), false, nil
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
		n     cint
		value cexpr
	}
	compiled := make([]segment, len(segs))
	fixed := 0
	for i, seg := range segs {
		compiled[i].enc = seg.Encoding
		if seg.Encoding.Kind == syntax.SegInt {
			compiled[i].n = compileInt(seg.Value, r)
			fixed += seg.Encoding.Bits
		} else {
			compiled[i].value = compileExpr(seg.Value, r)
		}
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
				n, v, earlyReturn, fault := seg.n(in, ctx, env)
				if fault != nil || earlyReturn {
					return v, earlyReturn, fault
				}
				if v != nil {
					return nil, false, Faultf("%s segment value is not an int (got %s)", seg.enc.Name, boxed(n, v))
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
					if f, ok := rec.Fields[field]; ok {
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
		syntax.OpBitAnd, syntax.OpBitOr, syntax.OpBitXor, syntax.OpShl, syntax.OpShr, syntax.OpUshr:
		arith := compileInt(e, r)
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			n, v, earlyReturn, fault := arith(in, ctx, env)
			if fault != nil || earlyReturn {
				return v, earlyReturn, fault
			}
			return boxed(n, v), false, nil
		}
	case syntax.OpEq, syntax.OpNe, syntax.OpLt, syntax.OpLe, syntax.OpGt, syntax.OpGe:
		left, right := compileInt(e.Left, r), compileInt(e.Right, r)
		op := e.Op
		general := func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			ln, lv, earlyReturn, fault := left(in, ctx, env)
			if fault != nil || earlyReturn {
				return lv, earlyReturn, fault
			}
			rn, rv, earlyReturn, fault := right(in, ctx, env)
			if fault != nil || earlyReturn {
				return rv, earlyReturn, fault
			}
			if lv == nil && rv == nil {
				return Bool(compareInts(op, ln, rn)), false, nil
			}
			if isFloatLane(lv) && isFloatLane(rv) {
				return Bool(compareFloats(op, floatOf(ln), floatOf(rn))), false, nil
			}
			return in.applyBinary(e, boxed(ln, lv), boxed(rn, rv))
		}
		l, lok := intLeafOf(e.Left, r)
		rl, rok := intLeafOf(e.Right, r)
		if !lok || !rok {
			return general
		}
		// `i < n`: both operands a local or a constant, read here rather
		// than through a closure each; general handles anything else.
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			if ln, lok := l.readInt(env); lok {
				if rn, rok := rl.readInt(env); rok {
					return Bool(compareInts(op, ln, rn)), false, nil
				}
			}
			ln, lv, lok := l.read(env)
			rn, rv, rok := rl.read(env)
			if lok && rok {
				if isFloatLane(lv) && isFloatLane(rv) {
					return Bool(compareFloats(op, floatOf(ln), floatOf(rn))), false, nil
				}
			}
			return general(in, ctx, env)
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

// intBinary is e's arithmetic on operands already evaluated, in int64
// when both are ints (v nil), with applyBinary's overflow and division
// faults, and by applyBinary otherwise.
func (in *Interp) intBinary(e *syntax.BinaryExpr, ln int64, lv Value, rn int64, rv Value) (int64, Value, bool, *Fault) {
	if lv == nil && rv == nil {
		if (e.Op == syntax.OpDiv || e.Op == syntax.OpMod) && rn == 0 {
			return 0, nil, false, Faultf("division by zero")
		}
		n, ok := intArith(e.Op, ln, rn)
		if !ok {
			return 0, nil, false, intFault(e, ln, rn)
		}
		return n, nil, false, nil
	}
	if syntax.IsBitOp(e.Op) {
		// Bit operators are int only (ADR 0160); applyBinary says what
		// else arrived.
		v, _, fault := in.applyBinary(e, boxed(ln, lv), boxed(rn, rv))
		if fault != nil {
			return 0, nil, false, fault
		}
		n, v := lane(v)
		return n, v, false, nil
	}
	if isFloatLane(lv) && isFloatLane(rv) {
		// applyBinary's float arithmetic, unboxed (ADR 0154 tier 2).
		l, r := floatOf(ln), floatOf(rn)
		if (e.Op == syntax.OpDiv || e.Op == syntax.OpMod) && r == 0 {
			return 0, nil, false, Faultf("division by zero")
		}
		f, ok := floatArith(e.Op, l, r)
		if !ok {
			return 0, nil, false, Faultf("float overflow at %s: %s %s %s is beyond float's range", e.Start, Float(l), e.Op, Float(r))
		}
		return floatBits(f), floatMark, false, nil
	}
	v, _, fault := in.applyBinary(e, boxed(ln, lv), boxed(rn, rv))
	if fault != nil {
		return 0, nil, false, fault
	}
	n, v := lane(v)
	return n, v, false, nil
}

// An intLeaf is an operand that is a local or a number constant.
type intLeaf struct {
	name    string
	at      int
	c       int64
	isConst bool
	// isFloat says the constant c holds a float's bits.
	isFloat bool
}

func intLeafOf(e syntax.Expr, r *resolver) (intLeaf, bool) {
	if v, ok := constValue(e); ok {
		n, lv := lane(v)
		return intLeaf{c: n, isConst: true, isFloat: isFloatLane(lv)}, lv == nil || isFloatLane(lv)
	}
	if id, ok := e.(*syntax.Ident); ok && id.Name != "None" && id.Name != "true" && id.Name != "false" && !inNums(r.find(id.Name).lane) {
		return intLeaf{name: id.Name, at: r.slotOf(id.Name)}, true
	}
	return intLeaf{}, false
}

// read is the leaf's number as a cint gives one, an int (v nil) or a
// float (v floatMark), or false when it isn't a bound number.
func (l *intLeaf) read(env *Env) (int64, Value, bool) {
	if l.isConst {
		if l.isFloat {
			return l.c, floatMark, true
		}
		return l.c, nil, true
	}
	// Env.local, written out: this is the hottest read there is.
	if uint(l.at) < uint(len(env.slots)) {
		b := &env.slots[l.at]
		if b.isInt {
			return b.n, nil, true
		}
		if b.isFloat {
			return b.n, floatMark, true
		}
		if b.v != nil {
			return leafLane(b.v)
		}
	}
	b := env.unbound(l.at, l.name)
	if b == nil {
		return 0, nil, false
	}
	if b.isInt {
		return b.n, nil, true
	}
	if b.isFloat {
		return b.n, floatMark, true
	}
	return leafLane(b.v)
}

// readInt is the leaf's int, or false when it isn't a bound int: read's
// int case alone, tried first, so int arithmetic pays nothing for floats.
func (l *intLeaf) readInt(env *Env) (int64, bool) {
	if l.isConst {
		return l.c, !l.isFloat
	}
	if uint(l.at) < uint(len(env.slots)) {
		if b := &env.slots[l.at]; b.isInt {
			return b.n, true
		} else if b.v != nil {
			n, ok := b.v.(Int)
			return int64(n), ok
		} else if b.isFloat {
			return 0, false
		}
	}
	b := env.unbound(l.at, l.name)
	if b == nil || !b.isInt {
		if b != nil {
			n, ok := b.v.(Int)
			return int64(n), ok
		}
		return 0, false
	}
	return b.n, true
}

// leafLane is a bound value as a leaf reads it.
func leafLane(v Value) (int64, Value, bool) {
	switch x := v.(type) {
	case Int:
		return int64(x), nil, true
	case Float:
		return floatBits(float64(x)), floatMark, true
	}
	return 0, nil, false
}

// isFloatLane is whether a cint's value says it produced a float.
func isFloatLane(v Value) bool {
	_, ok := v.(floatMarkValue)
	return ok
}

// boxed is a cint's result as a Value.
func boxed(n int64, v Value) Value {
	switch v.(type) {
	case nil:
		return intValue(n)
	case floatMarkValue:
		return Float(floatOf(n))
	}
	return v
}

// floatMark, as a cint's value, says n holds a float's bits rather than an
// int: a float that isn't boxed until it leaves for something that takes
// a Value (ADR 0154 tier 2). It is never a value a program sees: boxed and
// binding.setLane turn it into a Float.
var floatMark Value = floatMarkValue{}

type floatMarkValue struct{}

func (floatMarkValue) isValue()       {}
func (floatMarkValue) String() string { return "<float lane>" }

// floatBits and floatOf move a float into and out of a cint's n.
func floatBits(f float64) int64 { return int64(math.Float64bits(f)) }
func floatOf(n int64) float64   { return math.Float64frombits(uint64(n)) }

// lane is v in a cint's terms: an int or a float unboxed, anything else
// as itself.
func lane(v Value) (int64, Value) {
	switch x := v.(type) {
	case Int:
		return int64(x), nil
	case Float:
		return floatBits(float64(x)), floatMark
	}
	return 0, v
}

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

// compileInt compiles e for a context that wants an int: arithmetic stays
// in int64 while both operands are ints, with applyBinary's overflow and
// division faults, and goes to applyBinary for anything else.
func compileInt(e syntax.Expr, r *resolver) cint {
	if _, isConst := constValue(e); !isConst {
		if lane := r.exprLane(e); lane == syntax.LaneInt || lane == syntax.LaneFloat {
			if c := typedNum(e, lane, r); c != nil {
				return cintOf(c, lane)
			}
		}
	}
	r.exprLane(e)
	if v, ok := constValue(e); ok {
		if n, isInt := v.(Int); isInt {
			c := int64(n)
			return func(*Interp, context.Context, *Env) (int64, Value, bool, *Fault) { return c, nil, false, nil }
		}
		n, lv := lane(v)
		return func(*Interp, context.Context, *Env) (int64, Value, bool, *Fault) { return n, lv, false, nil }
	}
	switch e := e.(type) {
	case *syntax.Ident:
		if e.Name == "None" || e.Name == "true" || e.Name == "false" || inNums(r.find(e.Name).lane) {
			break
		}
		name, at := e.Name, r.slotOf(e.Name)
		return func(in *Interp, ctx context.Context, env *Env) (int64, Value, bool, *Fault) {
			b := env.local(at, name)
			if b == nil {
				v, earlyReturn, fault := in.evalExpr(ctx, e, env)
				if fault != nil || earlyReturn {
					return 0, v, earlyReturn, fault
				}
				n, v := lane(v)
				return n, v, false, nil
			}
			if b.isInt {
				return b.n, nil, false, nil
			}
			if b.isFloat {
				return b.n, floatMark, false, nil
			}
			n, v := lane(b.v)
			return n, v, false, nil
		}
	case *syntax.ParenExpr:
		return compileInt(e.Inner, r)
	case *syntax.BinaryExpr:
		switch e.Op {
		case syntax.OpAdd, syntax.OpSub, syntax.OpMul, syntax.OpDiv, syntax.OpMod,
			syntax.OpBitAnd, syntax.OpBitOr, syntax.OpBitXor, syntax.OpShl, syntax.OpShr, syntax.OpUshr:
			left, right := compileInt(e.Left, r), compileInt(e.Right, r)
			general := func(in *Interp, ctx context.Context, env *Env) (int64, Value, bool, *Fault) {
				ln, lv, earlyReturn, fault := left(in, ctx, env)
				if fault != nil || earlyReturn {
					return 0, lv, earlyReturn, fault
				}
				rn, rv, earlyReturn, fault := right(in, ctx, env)
				if fault != nil || earlyReturn {
					return 0, rv, earlyReturn, fault
				}
				return in.intBinary(e, ln, lv, rn, rv)
			}
			divides := e.Op == syntax.OpDiv || e.Op == syntax.OpMod
			l, lok := intLeafOf(e.Left, r)
			r, rok := intLeafOf(e.Right, r)
			if !rok && lok {
				// `sum + i % 7`: the left operand read here, the right
				// through its closure.
				return func(in *Interp, ctx context.Context, env *Env) (int64, Value, bool, *Fault) {
					ln, lok := l.readInt(env)
					var lv Value
					if !lok {
						if ln, lv, lok = l.read(env); !lok {
							return general(in, ctx, env)
						}
					}
					rn, rv, earlyReturn, fault := right(in, ctx, env)
					if fault != nil || earlyReturn {
						return 0, rv, earlyReturn, fault
					}
					if lv == nil && rv == nil && (rn != 0 || !divides) {
						if n, ok := intArith(e.Op, ln, rn); ok {
							return n, nil, false, nil
						}
					}
					return in.intBinary(e, ln, lv, rn, rv)
				}
			}
			if !rok {
				return general
			}
			if !lok {
				// `(a + b) % m`: the right operand read here, the left
				// through its closure, which runs once whatever happens.
				return func(in *Interp, ctx context.Context, env *Env) (int64, Value, bool, *Fault) {
					ln, lv, earlyReturn, fault := left(in, ctx, env)
					if fault != nil || earlyReturn {
						return 0, lv, earlyReturn, fault
					}
					if rn, rok := r.readInt(env); lv == nil && rok {
						if rn != 0 || !divides {
							if n, ok := intArith(e.Op, ln, rn); ok {
								return n, nil, false, nil
							}
						}
						return in.intBinary(e, ln, nil, rn, nil)
					}
					if rn, rv, rok := r.read(env); rok {
						return in.intBinary(e, ln, lv, rn, rv)
					}
					rn, rv, earlyReturn, fault := right(in, ctx, env)
					if fault != nil || earlyReturn {
						return 0, rv, earlyReturn, fault
					}
					return in.intBinary(e, ln, lv, rn, rv)
				}
			}
			// Both operands are a local or a constant, read here rather
			// than through a closure each; general handles anything that
			// isn't an int.
			return func(in *Interp, ctx context.Context, env *Env) (int64, Value, bool, *Fault) {
				if ln, lok := l.readInt(env); lok {
					if rn, rok := r.readInt(env); rok {
						if rn != 0 || !divides {
							if n, ok := intArith(e.Op, ln, rn); ok {
								return n, nil, false, nil
							}
						}
						return in.intBinary(e, ln, nil, rn, nil)
					}
				}
				ln, lv, lok := l.read(env)
				rn, rv, rok := r.read(env)
				if lok && rok {
					return in.intBinary(e, ln, lv, rn, rv)
				}
				return general(in, ctx, env)
			}
		}
	}
	value := compileExpr(e, r)
	return func(in *Interp, ctx context.Context, env *Env) (int64, Value, bool, *Fault) {
		v, earlyReturn, fault := value(in, ctx, env)
		if fault != nil || earlyReturn {
			return 0, v, earlyReturn, fault
		}
		n, v := lane(v)
		return n, v, false, nil
	}
}
