package runtime

import (
	"context"
	"sync/atomic"

	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// ADR 0115 §4: the calls fiig code makes most, compiled: `Ok(x)` and
// `Err(x)`, a call to a declaration by its bare name, and a built-in
// method on a local value, `data.slice(a, b)`. compileCall returns nil
// for any other call, which evalCall handles.
func compileCall(e *syntax.CallExpr, r *resolver) cexpr {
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
		return compileDeclCall(e, callee.Name, args, fallback)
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
			return compileMethodCall(e, target.Name, callee.Field, args, compileQualified(e, callee, args), r)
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
				return qualified // the root isn't a local: no value to compile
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

// compileDeclCall is evalIdentCall's call to a declaration: the name is
// resolved in the running scope each time, as evalIdentCall does, and the
// compiled arguments go straight into the callee's frame. A name that
// resolves to anything but a callable declaration (a model, an enum, a
// formulas group's member) goes to evalCall.
func compileDeclCall(e *syntax.CallExpr, name string, args []cexpr, fallback cexpr) cexpr {
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		sc := in.scope(ctx)
		if sc.group != nil && sc.group.Member(name) != nil {
			return fallback(in, ctx, env)
		}
		decl, found := sc.universe.Lookup(name)
		if !found {
			return fallback(in, ctx, env)
		}
		if constructible(decl) {
			return constructDeclWith(decl, name, e.Args, func(i int) (Value, bool, *Fault) { return args[i](in, ctx, env) })
		}
		if _, isEnum := decl.(*syntax.EnumDecl); isEnum {
			return fallback(in, ctx, env)
		}
		params, _, _, ok := callableShape(decl)
		if !ok {
			return nil, false, Faultf("%q is not callable", name)
		}
		fr, vals := in.newCallFrame(decl, len(params))
		posIdx := 0
		for i, a := range e.Args {
			v, earlyReturn, fault := args[i](in, ctx, env)
			if fault != nil || earlyReturn {
				return v, earlyReturn, fault
			}
			if a.Name != "" {
				j := 0
				for j < len(params) && params[j].Name != a.Name {
					j++
				}
				if j == len(params) {
					return nil, false, Faultf("no parameter named %q", a.Name)
				}
				vals[j] = v
				continue
			}
			for posIdx < len(params) && vals[posIdx] != nil {
				posIdx++
			}
			if posIdx >= len(params) {
				return nil, false, Faultf("too many arguments")
			}
			vals[posIdx] = v
			posIdx++
		}
		v, f := in.callDeclValues(ctx, in.localScope(sc, name), name, decl, vals, fr)
		if f != nil {
			return nil, false, f
		}
		return v, false, nil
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
	argVals := make([]Value, len(args))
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
	left, right := compileInt(e.Args[0].Value, r), compileInt(e.Args[1].Value, r)
	return func(in *Interp, ctx context.Context, env *Env) (Value, bool, *Fault) {
		ln, lv, earlyReturn, fault := left(in, ctx, env)
		if fault != nil || earlyReturn {
			return lv, earlyReturn, fault
		}
		rn, rv, earlyReturn, fault := right(in, ctx, env)
		if fault != nil || earlyReturn {
			return rv, earlyReturn, fault
		}
		if lv != nil || rv != nil {
			return nil, false, Faultf("math.%s takes two ints, not %s and %s", member, boxed(ln, lv), boxed(rn, rv))
		}
		return intValue(wrapping(op, ln, rn)), false, nil
	}
}
