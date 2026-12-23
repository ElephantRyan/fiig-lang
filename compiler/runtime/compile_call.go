package runtime

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"unsafe"

	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// ADR 0115 §4: the calls fiig code makes most, compiled: `Ok(x)` and
// `Err(x)`, a call to a declaration by its bare name, and a built-in
// method on a local value, `data.slice(a, b)`. compileCall returns nil
// for any other call, which evalCall handles.
func compileCall(e *syntax.CallExpr, r *resolver) cexpr {
	if site := declSiteOf(e, r); site != nil {
		return site.value()
	}
	args := make([]cexpr, len(e.Args))
	for i, a := range e.Args {
		args[i] = compileExpr(a.Value, r)
	}
	fallback := func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		return in.evalCall(ctx, e, env)
	}
	switch callee := e.Callee.(type) {
	case *syntax.Ident:
		switch callee.Name {
		case "Ok", "Err":
			if len(args) != 1 {
				return nil
			}
			ok, arg := callee.Name == "Ok", args[0]
			return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
				v, earlyReturn, fault := arg(in, ctx, env)
				if fault != nil || earlyReturn {
					return v, earlyReturn, fault
				}
				return Result{Ok: ok, Value: v}, false, nil
			}
		case "copy":
			return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
				return copyWith(e, func(i int) (Value, bool, *Fault) { return args[i](in, ctx, env) })
			}
		case "append":
			return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
				vals := make([]Value, len(args))
				for i, a := range args {
					v, earlyReturn, fault := a(in, ctx, env)
					if fault != nil || earlyReturn {
						return v, earlyReturn, fault
					}
					vals[i] = v
				}
				return appendValues(e, vals)
			}
		case types.HttpResponseName:
			return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
				return httpResponseWith(e, func(i int) (Value, bool, *Fault) { return args[i](in, ctx, env) })
			}
		case "calls":
			return nil
		}
		return nil
	case *syntax.FieldAccess:
		if target, ok := callee.Target.(*syntax.Ident); ok && target.Name == types.MathGroup {
			if wrap := compileWrapping(e, callee.Field, r); wrap != nil {
				return wrap
			}
		}
		if target, ok := callee.Target.(*syntax.Ident); ok && target.Name == types.JsonGroup {
			// json.decode reads into the type the checker recorded on the
			// call, which DecodeInto holds too (ADR 0073 §2).
			at, member := r.slotOf(target.Name), callee.Field
			return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
				if env.local(at, target.Name) != nil {
					return fallback(in, ctx, env)
				}
				return in.callJsonWith(e, member, func(i int) (Value, bool, *Fault) { return args[i](in, ctx, env) })
			}
		}
		if e.HandlesConflicts {
			return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
				return in.handlingConflictsWith(ctx, e, callee, env, func(i int) (Value, bool, *Fault) { return args[i](in, ctx, env) })
			}
		}
		if into, typed := e.DecodeInto.(types.Type); typed {
			// ADR 0082 §5: a Database query the checker typed reads its rows
			// into the row type it recorded, as evalCall does.
			field := callee.Field
			return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
				v, earlyReturn, f := in.evalQualifiedCallWith(ctx, callee, e.Args, env, func(i int) (Value, bool, *Fault) { return args[i](in, ctx, env) })
				if f == nil && !earlyReturn {
					return in.readQueryResult(field, v, into)
				}
				return v, earlyReturn, f
			}
		}
		if e.DecodeInto != nil {
			return nil
		}
		switch target := callee.Target.(type) {
		case *syntax.Ident:
			qualified := compileGroupCall(e, target.Name, callee.Field, args, compileQualified(e, callee, args))
			return compileMethodCall(e, target.Name, callee.Field, args, qualified, r)
		case *syntax.BytesLit, *syntax.CallExpr, *syntax.ListLit, *syntax.ParenExpr, *syntax.StringLit:
			return compileValueMethodCall(e, compileExpr(target, r), callee.Field, args, r)
		case *syntax.FieldAccess:
			// `order.items.length()` calls a method on a field, but
			// `alias.Capability.call()` names an imported capability:
			// which it is depends on whether the root is a local.
			root, isName := target.Target.(*syntax.Ident)
			if !isName {
				return nil
			}
			qualified := compileQualified(e, callee, args)
			at := r.slotOf(root.Name)
			if at < 0 {
				// The root isn't a local: no value to compile, but it may
				// name an imported enum's variant (`db.SqlValue.Int(...)`).
				return compileImportedVariant(e, root.Name, target.Field, callee.Field, args, qualified)
			}
			method := compileValueMethodCall(e, compileExpr(target, r), callee.Field, args, r)
			return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
				if env.local(at, root.Name) == nil {
					return qualified(in, ctx, env)
				}
				return method(in, ctx, env)
			}
		}
	}
	return nil
}

// compileImportedVariant is a call `alias.Enum.Variant(args)`, which
// evalQualifiedCallWith resolves by name each time: the site keeps the
// variant it found while alias names the same package, and anything else
// goes to qualified.
func compileImportedVariant(e *syntax.CallExpr, alias, enum, variant string, args []cexpr, qualified cexpr) cexpr {
	type found struct {
		universe *types.Universe
		decl     *syntax.EnumDecl
		variant  syntax.EnumVariant
	}
	last := new(atomic.Pointer[found])
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		pkg, ok := in.scope(ctx).imports[alias]
		if !ok {
			return qualified(in, ctx, env)
		}
		f := last.Load()
		if f == nil || f.universe != pkg.Universe {
			decl, ok := pkg.Universe.Lookup(enum)
			enumDecl, isEnum := decl.(*syntax.EnumDecl)
			if !ok || !isEnum {
				return qualified(in, ctx, env)
			}
			at := slices.IndexFunc(enumDecl.Variants, func(v syntax.EnumVariant) bool { return v.Name == variant })
			if at < 0 {
				return qualified(in, ctx, env)
			}
			f = &found{universe: pkg.Universe, decl: enumDecl, variant: enumDecl.Variants[at]}
			last.Store(f)
		}
		return in.constructEnumWith(ctx, f.decl, f.variant, e.Args, env, func(i int) (Value, bool, *Fault) {
			return args[i](in, ctx, env)
		})
	}
}

// compileQualified is evalQualifiedCall with the arguments compiled: a
// call through a name that isn't a local (a capability, a group, an enum,
// an imported package), dispatched as the tree walk dispatches it.
func compileQualified(e *syntax.CallExpr, callee *syntax.FieldAccess, args []cexpr) cexpr {
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		return in.evalQualifiedCallWith(ctx, callee, e.Args, env, func(i int) (Value, bool, *Fault) {
			return args[i](in, ctx, env)
		})
	}
}

// A declSite is evalIdentCall's call to a declaration, compiled (ADR 0115
// §4): the name is resolved in the running scope each time, as
// evalIdentCall does, and the arguments go straight into the callee's
// frame. A name that resolves to anything but a callable declaration (a
// model, an enum, a formulas group's member) goes to evalCall.
//
// ADR 0161 §5: an argument in a number lane is computed typed and, when
// the callee's parameter is in the same lane, written into its nums
// unboxed; a callee that returns a number leaves it in its frame, which a
// caller that takes a number reads unboxed.
type declSite struct {
	e        *syntax.CallExpr
	name     string
	args     []carg
	fallback cexpr
	// shape is the last model this site constructed's shape (ADR 0162),
	// so it needn't look it up each time.
	shape atomic.Pointer[Shape]
}

// A carg is a call's argument: typed when its lane is a number's (num),
// and as a value when it isn't or is a constant, boxed once (val).
type carg struct {
	num  cnum
	lane syntax.Lane
	val  cexpr
}

// value is a's value, boxed if it is typed.
func (a *carg) value(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
	if a.val != nil {
		return a.val(in, ctx, env)
	}
	n, f := a.num(env)
	if f != nil {
		return untyped(f)
	}
	return boxLane(a.lane, n), false, nil
}

// declSiteOf is e compiled as a call to a declaration by its bare name, or
// nil when e calls something else.
func declSiteOf(e *syntax.CallExpr, r *resolver) *declSite {
	callee, ok := e.Callee.(*syntax.Ident)
	if !ok {
		return nil
	}
	switch callee.Name {
	case "Ok", "Err", "copy", "append", types.HttpResponseName, "calls":
		return nil
	}
	site := &declSite{e: e, name: callee.Name, args: make([]carg, len(e.Args))}
	for i, a := range e.Args {
		lane := r.exprLane(a.Value)
		if _, isConst := constValue(a.Value); isConst || !inNums(lane) {
			site.args[i].val = compileExpr(a.Value, r)
		}
		if inNums(lane) {
			site.args[i].num, site.args[i].lane = lanedNum(a.Value, lane, r), lane
		}
	}
	site.fallback = func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		return in.evalCall(ctx, e, env)
	}
	return site
}

// call makes the call: its value, which is numReturn when the callee
// returned the number n unboxed.
func (s *declSite) call(in *Interp, ctx context.Context, env *Env) (v Value, n int64, earlyReturn bool, fault *Fault) {
	sc := in.scope(ctx)
	if sc.group != nil && sc.group.Member(s.name) != nil {
		v, earlyReturn, fault = s.fallback(in, ctx, env)
		return v, 0, earlyReturn, fault
	}
	decl, found := sc.universe.Lookup(s.name)
	if !found {
		v, earlyReturn, fault = s.fallback(in, ctx, env)
		return v, 0, earlyReturn, fault
	}
	if m, isModel := decl.(*syntax.ModelDecl); isModel {
		shape := s.shape.Load()
		if shape == nil || shape.Decl != m {
			shape = ShapeOf(m)
			s.shape.Store(shape)
		}
		v, earlyReturn, fault = constructModel(m, shape, s.e.Args, func(i int) (Value, bool, *Fault) { return s.args[i].value(in, ctx, env) })
		return v, 0, earlyReturn, fault
	}
	if _, isEnum := decl.(*syntax.EnumDecl); isEnum {
		v, earlyReturn, fault = s.fallback(in, ctx, env)
		return v, 0, earlyReturn, fault
	}
	params, _, _, ok := callableShape(decl)
	if !ok {
		return nil, 0, false, Faultf("%q is not callable", s.name)
	}
	fr, vals := in.newCallFrame(decl, len(params))
	body := fr.body
	posIdx := 0
	for i, a := range s.e.Args {
		j := posIdx
		if a.Name != "" {
			j = 0
			for j < len(params) && params[j].Name != a.Name {
				j++
			}
			if j == len(params) {
				return nil, 0, false, Faultf("no parameter named %q", a.Name)
			}
		} else {
			for j < len(params) && vals[j] != nil {
				j++
			}
			if j >= len(params) {
				return nil, 0, false, Faultf("too many arguments")
			}
			posIdx = j + 1
		}
		arg := &s.args[i]
		if arg.num != nil && body != nil {
			if l := body.params[j]; l.lane == arg.lane {
				n, f := arg.num(env)
				if f != nil {
					v, earlyReturn, fault = untyped(f)
					return v, 0, earlyReturn, fault
				}
				fr.env.nums[l.at] = n
				vals[j] = passedInNums
				continue
			}
		}
		v, earlyReturn, fault := arg.value(in, ctx, env)
		if fault != nil || earlyReturn {
			return v, 0, earlyReturn, fault
		}
		vals[j] = v
	}
	v, fault = in.callDeclLanes(ctx, in.localScope(sc, s.name), s.name, decl, vals, fr)
	n = fr.ret
	fr.release()
	if fault != nil {
		return nil, 0, false, fault
	}
	return v, n, false, nil
}

// value is the call where a Value is wanted.
func (s *declSite) value() cexpr {
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		v, n, earlyReturn, fault := s.call(in, ctx, env)
		if r, ok := v.(numReturn); ok {
			return boxLane(syntax.Lane(r), n), false, nil
		}
		return v, earlyReturn, fault
	}
}

// compileGroupCall is `group.member(args)` for a target that isn't a local:
// when target names a formulas group, the member is called with the
// compiled arguments, rather than through evalQualifiedCall, which checks
// target against every other kind of name, searches the group for the
// member, and builds the call's name on every call (fiig-bench G7).
// Anything else target names goes to qualified. Unlike a bare call it
// doesn't share declSite.call, which every bare call runs: a group call in
// that function made `calls` about 5% slower.
func compileGroupCall(e *syntax.CallExpr, target, member string, args []cexpr, qualified cexpr) cexpr {
	switch target {
	case types.MathGroup, types.CryptoGroup, types.CompressGroup, types.JsonGroup:
		return qualified
	}
	name, last := target+"."+member, new(atomic.Pointer[groupMember])
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		sc := in.scope(ctx)
		m := last.Load()
		if m == nil || m.universe != sc.universe || mapID(m.groups) != mapID(sc.groups) {
			g, out, same, ok := in.resolveFormulasGroup(sc, target)
			if !ok {
				return qualified(in, ctx, env)
			}
			f := g.Member(member)
			if f == nil {
				return qualified(in, ctx, env)
			}
			m = &groupMember{group: g, decl: f, universe: sc.universe, groups: sc.groups, sc: out, same: same}
			last.Store(m)
		}
		g := m.group
		if !m.same {
			sc = m.sc
		}
		sc.group = g
		return in.evalDeclCallWith(ctx, sc, name, m.decl, e.Args, env, func(i int) (Value, bool, *Fault) {
			return args[i](in, ctx, env)
		})
	}
}

// A groupMember is the member a group call site last called, and the
// scope it ran in, so the site needn't find the group and search it again
// while its caller's universe and groups are the ones it was found from:
// they are all resolveFormulasGroup reads besides the Interp's own, which
// a compiled body has one of. same says the scope is the caller's.
type groupMember struct {
	group    *syntax.FormulasDecl
	decl     *syntax.FormulaDecl
	universe *types.Universe
	groups   map[string]*types.GroupRef
	sc       scope
	same     bool
}

// mapID is m's identity: a map value is a pointer to its table.
func mapID(m map[string]*types.GroupRef) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&m))
}

// num is the call where a number of lane is wanted: unboxed when the
// callee returned it so.
func (s *declSite) num(lane syntax.Lane) cnum {
	return func(env *Env) (int64, *Fault) {
		v, n, earlyReturn, fault := s.call(env.call.body.in, env.call.ctx, env)
		if fault != nil {
			return 0, fault
		}
		if earlyReturn {
			return 0, returning(v)
		}
		if r, ok := v.(numReturn); ok {
			if syntax.Lane(r) == lane {
				return n, nil
			}
			v = boxLane(syntax.Lane(r), n)
		}
		n, ok := unboxLane(lane, v)
		if !ok {
			return 0, Faultf("expected %s, got %s", lane, v)
		}
		return n, nil
	}
}

// compileMethodCall is evalQualifiedCall's built-in method on a local
// value. A target that isn't a local, or holds a capability group, goes to
// evalCall, which reads a capability, a group, or a prelude group by name.
func compileMethodCall(e *syntax.CallExpr, target, method string, args []cexpr, fallback cexpr, r *resolver) cexpr {
	at, named, site := r.slotOf(target), hasNamedArg(e.Args), new(atomic.Pointer[methodSite])
	if l := r.find(target); inNums(l.lane) {
		// An int, a float or a bool, in nums (ADR 0161 §2).
		at, lane := l.at, l.lane
		return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
			return builtinCall(in, ctx, env, e, boxLane(lane, env.nums[at]), method, args, named, site)
		}
	}
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		b := env.local(at, target)
		if b == nil {
			return fallback(in, ctx, env)
		}
		t := b.value()
		if _, isProvider := t.(Provider); isProvider {
			return fallback(in, ctx, env)
		}
		return builtinCall(in, ctx, env, e, t, method, args, named, site)
	}
}

// compileValueMethodCall is evalQualifiedCall's built-in method on a value
// that isn't a name: `<<a: u32be>>.xor(m)`, `data.slice(0, 4).length()`.
func compileValueMethodCall(e *syntax.CallExpr, target cexpr, method string, args []cexpr, r *resolver) cexpr {
	named, site := hasNamedArg(e.Args), new(atomic.Pointer[methodSite])
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		t, earlyReturn, fault := target(in, ctx, env)
		if fault != nil || earlyReturn {
			return t, earlyReturn, fault
		}
		if p, isProvider := t.(Provider); isProvider {
			return in.callProvider(ctx, p, method, e.Args, env)
		}
		return builtinCall(in, ctx, env, e, t, method, args, named, site)
	}
}

// A methodSite is what a built-in method call resolved to for a target of
// one kind: the method's shape and its Go body, looked up by name once
// rather than on every call (ADR 0154 tier 3).
type methodSite struct {
	kind     string
	params   int
	required int
	names    []string
	fn       builtinFunc
}

// resolveMethod is kind's method, or nil when there isn't one, which
// evalBuiltinMethod then reports.
func resolveMethod(kind, method string) *methodSite {
	sigs, ok := types.MethodsOfKind(kind)
	if !ok {
		return nil
	}
	m, ok := sigs[method]
	if !ok {
		return nil
	}
	fn := builtinMethods[kind][method]
	if fn == nil {
		return nil
	}
	return &methodSite{kind: kind, params: len(m.Params), required: m.Required(), names: m.ParamNames(), fn: fn}
}

// builtinCall evaluates a built-in method's arguments, places them as
// placeArgs does, and calls it on t, through what site last resolved for
// t's kind.
func builtinCall(in *Interp, ctx context.Context, env *Env, e *syntax.CallExpr, t Value, method string, args []cexpr, named bool, site *atomic.Pointer[methodSite]) (Value, bool, *Fault) {
	var argVals []Value
	if n := len(args); n > 0 && n <= len(builtinArgs{}) {
		buf := builtinArgPool.Get().(*builtinArgs)
		defer buf.release()
		argVals = buf[:n:n]
	} else {
		argVals = make([]Value, n)
	}
	for i, a := range args {
		v, earlyReturn, fault := a(in, ctx, env)
		if fault != nil || earlyReturn {
			return v, earlyReturn, fault
		}
		argVals[i] = v
	}
	kind := methodKind(t)
	ms := site.Load()
	if ms == nil || ms.kind != kind {
		if ms = resolveMethod(kind, method); ms != nil {
			site.Store(ms)
		}
	}
	if ms != nil {
		if named {
			var fault *Fault
			if argVals, fault = placeArgs(kind+"."+method, ms.names, ms.required, e.Args, argVals); fault != nil {
				return nil, false, fault
			}
		} else {
			for len(argVals) < ms.params && len(argVals) >= ms.required {
				argVals = append(argVals, None{})
			}
		}
		if len(argVals) != ms.params {
			return nil, false, Faultf("%s.%s takes %d argument(s), got %d", kind, method, ms.params, len(argVals))
		}
		v, f := ms.fn(t, argVals)
		if f != nil {
			return nil, false, f
		}
		return v, false, nil
	}
	if sigs, ok := types.MethodsOfKind(kind); ok {
		if m, found := sigs[method]; found {
			if named {
				var fault *Fault
				if argVals, fault = placeArgs(kind+"."+method, m.ParamNames(), m.Required(), e.Args, argVals); fault != nil {
					return nil, false, fault
				}
			} else {
				// placeArgs without names: missing optional arguments are None.
				for len(argVals) < len(m.Params) && len(argVals) >= m.Required() {
					argVals = append(argVals, None{})
				}
			}
		}
	}
	v, f := evalBuiltinMethod(t, method, argVals)
	if f != nil {
		return nil, false, f
	}
	return v, false, nil
}

// builtinArgs is room for a built-in method's arguments. No built-in keeps
// the slice it is passed, so builtinCall takes it from builtinArgPool and
// gives it back after the call, rather than allocating one per call
// (fiig-bench G7).
type builtinArgs [4]Value

var builtinArgPool = sync.Pool{New: func() any { return new(builtinArgs) }}

func (b *builtinArgs) release() {
	*b = builtinArgs{}
	builtinArgPool.Put(b)
}

func hasNamedArg(args []syntax.Arg) bool {
	for _, a := range args {
		if a.Name != "" {
			return true
		}
	}
	return false
}

// compileWrapping is math.addWrapping, subWrapping or mulWrapping run as
// an operator, in int64, with no formula call (ADR 0160 §5): hashes call
// them in their innermost loop. nil for any other member, or for
// arguments named out of order, which callMath binds.
func compileWrapping(e *syntax.CallExpr, member string, r *resolver) cexpr {
	op, ok := wrappingOps[member]
	if !ok || len(e.Args) != 2 {
		return nil
	}
	if a, b := e.Args[0].Name, e.Args[1].Name; (a != "" && a != "a") || (b != "" && b != "b") {
		return nil
	}
	left, right := compileExpr(e.Args[0].Value, r), compileExpr(e.Args[1].Value, r)
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		lv, earlyReturn, fault := left(in, ctx, env)
		if fault != nil || earlyReturn {
			return lv, earlyReturn, fault
		}
		rv, earlyReturn, fault := right(in, ctx, env)
		if fault != nil || earlyReturn {
			return rv, earlyReturn, fault
		}
		ln, lok := lv.(Int)
		rn, rok := rv.(Int)
		if !lok || !rok {
			return nil, false, Faultf("math.%s takes two ints, not %s and %s", member, lv, rv)
		}
		return intValue(wrapping(op, int64(ln), int64(rn))), false, nil
	}
}
