package runtime

import (
	"context"
	"slices"
	"strings"
	"sync"

	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// evalCall dispatches a CallExpr. The callee shape decides what kind of
// call this is, mirroring compiler/checker/expr.go's inferCall: a
// FieldAccess callee is either an enum-variant constructor, a capability
// call, or a builtin method call (evalQualifiedCall); a bare Ident callee
// is Ok/Err/copy, a model constructor, or an ordinary declared call.
func (in *Interp) evalCall(ctx context.Context, e *syntax.CallExpr, env *Env) (Value, bool, *Fault) {
	if fa, ok := e.Callee.(*syntax.FieldAccess); ok {
		if target, ok := fa.Target.(*syntax.Ident); ok && target.Name == types.JsonGroup {
			if _, isLocal := env.Get(target.Name); !isLocal {
				return in.callJson(ctx, e, fa.Field, env)
			}
		}
		if e.HandlesConflicts {
			return in.evalHandlingConflicts(ctx, e, fa, env)
		}
		v, earlyReturn, f := in.evalQualifiedCall(ctx, fa, e.Args, env)
		// ADR 0082 §5: a Database query the checker typed reads its rows
		// into the row type it recorded.
		if into, typed := e.DecodeInto.(types.Type); typed && f == nil && !earlyReturn {
			return in.readQueryResult(fa.Field, v, into)
		}
		return v, earlyReturn, f
	}
	ident, ok := e.Callee.(*syntax.Ident)
	if !ok {
		return nil, false, Faultf("unsupported call target %T", e.Callee)
	}
	return in.evalIdentCall(ctx, e, ident, env)
}

func (in *Interp) evalIdentCall(ctx context.Context, e *syntax.CallExpr, ident *syntax.Ident, env *Env) (Value, bool, *Fault) {
	switch ident.Name {
	case types.HttpResponseName:
		return in.evalHttpResponse(ctx, e, env)
	case "Ok", "Err":
		if len(e.Args) != 1 {
			return nil, false, Faultf("%s(...) takes exactly one argument", ident.Name)
		}
		v, earlyReturn, fault := in.evalExpr(ctx, e.Args[0].Value, env)
		if fault != nil || earlyReturn {
			return v, earlyReturn, fault
		}
		return Result{Ok: ident.Name == "Ok", Value: v}, false, nil
	case "copy":
		return in.evalCopy(ctx, e, env)
	case "append":
		return in.evalAppend(ctx, e, env)
	case "calls":
		if testRunOf(ctx) != nil {
			return in.evalCalls(ctx, e)
		}
	}

	sc := in.scope(ctx)
	if sc.group != nil {
		if f := sc.group.Member(ident.Name); f != nil {
			return in.evalDeclCall(ctx, sc, sc.group.Name+"."+ident.Name, f, e.Args, env)
		}
	}
	decl, found := sc.universe.Lookup(ident.Name)
	if !found {
		return nil, false, Faultf("undefined name %q", ident.Name)
	}
	if constructible(decl) {
		return in.constructDecl(ctx, decl, ident.Name, e.Args, env)
	}
	if enumDecl, ok := decl.(*syntax.EnumDecl); ok {
		return in.lookupByKeyIn(ctx, ctx, enumDecl, e.Args, env)
	}
	// An unqualified call never crosses a package boundary (fiig has no
	// implicit cross-package reference), so decl's body runs in the
	// caller's package. It does run with decl's own file's imports, though,
	// not the caller's: in the root package two files may import different
	// things (localScope).
	return in.evalDeclCall(ctx, in.localScope(sc, ident.Name), ident.Name, decl, e.Args, env)
}

// evalHttpResponse builds the prelude's HttpResponse<B> (ADR 0069 §3): a
// record whose left-out fields are None.
func (in *Interp) evalHttpResponse(ctx context.Context, e *syntax.CallExpr, env *Env) (Value, bool, *Fault) {
	return httpResponseWith(e, func(i int) (Value, bool, *Fault) {
		return in.evalExpr(ctx, e.Args[i].Value, env)
	})
}

// httpResponseWith is evalHttpResponse with each argument evaluated by
// eval (ADR 0154 tier 1).
func httpResponseWith(e *syntax.CallExpr, eval argEval) (Value, bool, *Fault) {
	supplied, early, earlyReturn, fault := argsSupplied(e.Args, types.HttpResponseFieldNames, eval)
	if fault != nil || earlyReturn {
		return early, earlyReturn, fault
	}
	shape := httpResponseShape()
	vals := make([]Value, len(shape.Names))
	for _, n := range types.HttpResponseFieldNames {
		v, ok := supplied[n]
		if !ok {
			if n == "status" {
				return nil, false, Faultf("HttpResponse requires field \"status\"")
			}
			v = None{}
		}
		vals[shape.Index(n)] = v
	}
	return RecordOf(shape, vals), false, nil
}

// httpResponseShape is every HttpResponse's shape.
var httpResponseShape = sync.OnceValue(func() *Shape {
	return ShapeNamed(types.HttpResponseName, types.HttpResponseFieldNames)
})

// constructible reports whether decl is a model, constructed
// by calling its own name — the one shape decl.(syntax.Decl) can be
// that callableShape doesn't cover.
func constructible(decl syntax.Decl) bool {
	switch decl.(type) {
	case *syntax.ModelDecl:
		return true
	default:
		return false
	}
}

// constructDecl builds a Record from a model construction call —
// shared by an unqualified construction (evalIdentCall) and a qualified
// one (callDeclInPackage, e.g. `time.Instant(...)` inside
// company.time's own addBusinessDays, constructing standard.time's
// model under its own alias for it).
func (in *Interp) constructDecl(ctx context.Context, decl syntax.Decl, displayName string, args []syntax.Arg, env *Env) (Value, bool, *Fault) {
	return constructDeclWith(decl, displayName, args, func(i int) (Value, bool, *Fault) {
		return in.evalExpr(ctx, args[i].Value, env)
	})
}

// An argEval evaluates a call's argument i: the tree walk's evalExpr, or
// compiled code's closure for it (ADR 0154 tier 1).
type argEval func(i int) (Value, bool, *Fault)

// constructDeclWith is constructDecl with each argument evaluated by eval.
func constructDeclWith(decl syntax.Decl, displayName string, args []syntax.Arg, eval argEval) (Value, bool, *Fault) {
	switch decl := decl.(type) {
	case *syntax.ModelDecl:
		return constructModel(decl, ShapeOf(decl), args, eval)
	default:
		return nil, false, Faultf("%q is not constructible", displayName)
	}
}

// constructModel is constructDeclWith for a model, whose shape is shape:
// each argument straight into its field's slot (ADR 0162).
func constructModel(decl *syntax.ModelDecl, shape *Shape, args []syntax.Arg, eval argEval) (Value, bool, *Fault) {
	var buf [8]Value
	supplied := buf[:0]
	if len(decl.Fields) > len(buf) {
		supplied = make([]Value, 0, len(decl.Fields))
	}
	supplied = supplied[:len(decl.Fields)]
	posIdx := 0
	for i, a := range args {
		v, earlyReturn, fault := eval(i)
		if fault != nil || earlyReturn {
			return v, earlyReturn, fault
		}
		if a.Name != "" {
			j := 0
			for j < len(decl.Fields) && decl.Fields[j].Name != a.Name {
				j++
			}
			if j == len(decl.Fields) {
				return nil, false, Faultf("no parameter named %q", a.Name)
			}
			supplied[j] = v
			continue
		}
		for posIdx < len(decl.Fields) && supplied[posIdx] != nil {
			posIdx++
		}
		if posIdx >= len(decl.Fields) {
			return nil, false, Faultf("too many arguments")
		}
		supplied[posIdx] = v
		posIdx++
	}
	vals := make([]Value, len(shape.Names))
	var extra map[string]Value // an embedded field the shape lacks: an unflattened model
	// A record is flat (ADR 0045): an embedded model's fields are merged
	// in first, so an explicit field of the same name — which shadows
	// the promoted one — is written over it.
	for j, f := range decl.Fields {
		if !f.Embedded {
			continue
		}
		if supplied[j] == nil {
			return nil, false, Faultf("%s requires field %q", decl.Name, f.Name)
		}
		inner, isRec := supplied[j].(Record)
		if !isRec {
			return nil, false, Faultf("%s: embedded %q must be given a %s value", decl.Name, f.Name, f.Name)
		}
		inner.Each(func(k string, fv Value) {
			if i := shape.Index(k); i >= 0 {
				vals[i] = fv
				return
			}
			if extra == nil {
				extra = map[string]Value{}
			}
			extra[k] = fv
		})
	}
	for j, f := range decl.Fields {
		if f.Embedded {
			continue
		}
		v := supplied[j]
		if v == nil {
			// The checker lets an optional field be left out (A3 is
			// only for required ones); it is None.
			if !syntax.AdmitsNone(f.Type) {
				return nil, false, Faultf("%s requires field %q", decl.Name, f.Name)
			}
			v = None{}
		}
		if i := shape.slotOf(j, f.Name); i >= 0 {
			vals[i] = v
			continue
		}
		if extra == nil {
			extra = map[string]Value{}
		}
		extra[f.Name] = v
	}
	if extra != nil {
		rec := RecordOf(shape, vals)
		for k, v := range extra {
			rec = rec.With(k, v)
		}
		return rec, false, nil
	}
	return RecordOf(shape, vals), false, nil
}

// callDeclInPackage looks up field (a bare name) in pkg's own Universe
// and calls it with a fresh scope built from pkg's own Universe/Imports
// — the runtime counterpart of compiler/checker's callInScope. pkg.
// Imports is already flattened across every file in that package
// (compiler/checker.BuildPackage / compiler/loader), the same
// simplification the checker itself already accepts once a call
// crosses into an imported package (only the direct entry point —
// Call, below — gets full per-file alias precision); nothing here is
// less precise than the checker already is for the identical program.
func (in *Interp) callDeclInPackage(ctx context.Context, pkg *types.Package, alias, field string, args []syntax.Arg, env *Env) (Value, bool, *Fault) {
	return in.callDeclInPackageWith(ctx, pkg, alias, field, args, env, func(i int) (Value, bool, *Fault) {
		return in.evalExpr(ctx, args[i].Value, env)
	})
}

// callDeclInPackageWith is callDeclInPackage with each argument evaluated by eval (ADR
// 0154 tier 1).
func (in *Interp) callDeclInPackageWith(ctx context.Context, pkg *types.Package, alias, field string, args []syntax.Arg, env *Env, eval argEval) (Value, bool, *Fault) {
	decl, found := pkg.Universe.Lookup(field)
	if !found {
		return nil, false, Faultf("package %q has no declaration %q", alias, field)
	}
	if constructible(decl) {
		return in.constructDecl(ctx, decl, alias+"."+field, args, env)
	}
	if enumDecl, ok := decl.(*syntax.EnumDecl); ok {
		return in.lookupByKeyIn(ctx, withScope(ctx, packageScope(pkg)), enumDecl, args, env)
	}
	params, _, _, ok := callableShape(decl)
	if !ok {
		return nil, false, Faultf("%q is not callable", field)
	}
	fr, vals := in.newCallFrame(decl, len(params))
	supplied, early, earlyReturn, fault := paramArgs(args, params, vals, eval)
	if fault != nil || earlyReturn {
		return early, earlyReturn, fault
	}
	if _, isWorkflow := decl.(*syntax.WorkflowDecl); isWorkflow {
		// A gateway calling another package's workflow (ADR 0079 §1): the
		// workflow runs for its own package, whose bindings its gateways
		// use (§6a).
		ctx = WithDomain(ctx, pkg.Path)
	}
	v, f := in.callDeclValues(ctx, packageScope(pkg), alias+"."+field, decl, supplied, fr)
	fr.release()
	if f != nil {
		return nil, false, f
	}
	return v, false, nil
}

func (in *Interp) evalDeclCall(ctx context.Context, sc scope, name string, decl syntax.Decl, args []syntax.Arg, env *Env) (Value, bool, *Fault) {
	return in.evalDeclCallWith(ctx, sc, name, decl, args, env, func(i int) (Value, bool, *Fault) {
		return in.evalExpr(ctx, args[i].Value, env)
	})
}

// evalDeclCallWith is evalDeclCall with each argument evaluated by eval (ADR
// 0154 tier 1).
func (in *Interp) evalDeclCallWith(ctx context.Context, sc scope, name string, decl syntax.Decl, args []syntax.Arg, env *Env, eval argEval) (Value, bool, *Fault) {
	params, _, _, ok := callableShape(decl)
	if !ok {
		return nil, false, Faultf("%q is not callable", name)
	}
	fr, vals := in.newCallFrame(decl, len(params))
	supplied, early, earlyReturn, fault := paramArgs(args, params, vals, eval)
	if fault != nil || earlyReturn {
		return early, earlyReturn, fault
	}
	v, f := in.callDeclValues(ctx, sc, name, decl, supplied, fr)
	fr.release()
	if f != nil {
		return nil, false, f
	}
	return v, false, nil
}

// evalQualifiedCall handles `Target.Field(args)`.
func (in *Interp) evalQualifiedCall(ctx context.Context, fa *syntax.FieldAccess, args []syntax.Arg, env *Env) (Value, bool, *Fault) {
	return in.evalQualifiedCallWith(ctx, fa, args, env, func(i int) (Value, bool, *Fault) {
		return in.evalExpr(ctx, args[i].Value, env)
	})
}

// evalQualifiedCallWith is evalQualifiedCall with each argument evaluated by eval (ADR
// 0154 tier 1).
func (in *Interp) evalQualifiedCallWith(ctx context.Context, fa *syntax.FieldAccess, args []syntax.Arg, env *Env, eval argEval) (Value, bool, *Fault) {
	if enumDecl, ok := in.importedEnum(ctx, fa.Target, env); ok {
		return in.constructVariantWith(ctx, enumDecl, fa.Field, args, env, eval)
	}
	targetIdent, ok := fa.Target.(*syntax.Ident)
	if ok {
		// A local binding (`email.contains("@")`) is a builtin method call
		// on that value, handled below — never a capability call — unless it
		// holds a provider (ADR 0043 §4).
		if v, isLocal := env.Get(targetIdent.Name); isLocal {
			if p, isProvider := v.(Provider); isProvider {
				return in.callProviderWith(ctx, p, fa.Field, args, env, eval)
			}
			ok = false
		}
	}
	if ok {
		if targetIdent.Name == types.MathGroup {
			return in.callMathWith(ctx, fa, args, env, eval)
		}
		if targetIdent.Name == types.CryptoGroup {
			return in.callCryptoWith(ctx, fa, args, env, eval)
		}
		if targetIdent.Name == types.CompressGroup {
			return in.callCompressWith(ctx, fa, args, env, eval)
		}
		sc := in.scope(ctx)
		if g, gsc, isFormulas := in.formulasGroup(sc, targetIdent.Name); isFormulas {
			return in.callFormulaWith(ctx, g, gsc, targetIdent.Name, fa.Field, args, env, eval)
		}
		if p, isGroup := in.groupValue(sc, targetIdent.Name); isGroup {
			return in.callProviderWith(ctx, p, fa.Field, args, env, eval)
		}
		if decl, found := sc.universe.Lookup(targetIdent.Name); found {
			enumDecl, ok := decl.(*syntax.EnumDecl)
			if !ok {
				return nil, false, Faultf("%q is not an enum type", targetIdent.Name)
			}
			for _, v := range enumDecl.Variants {
				if v.Name == fa.Field {
					return in.constructEnumWith(ctx, enumDecl, v, args, env, eval)
				}
			}
			// ADR 0129: `Level.values()`, every variant in order.
			if fa.Field == "values" && len(args) == 0 {
				all := make([]Value, 0, len(enumDecl.Variants))
				for _, v := range enumDecl.Variants {
					ev, _, fault := in.constructEnum(ctx, enumDecl, v, nil, env)
					if fault != nil {
						return nil, false, fault
					}
					all = append(all, ev)
				}
				return List{Elems: all}, false, nil
			}
			return nil, false, Faultf("%s has no variant %q", targetIdent.Name, fa.Field)
		}
		// targetIdent.Name is a package alias (Milestone 6, ADR 0032/
		// 0038) — a call into that package's own declaration, executed
		// under its own Universe/Imports (callDeclInPackage), not the
		// caller's.
		if pkg, found := sc.imports[targetIdent.Name]; found {
			return in.callDeclInPackageWith(ctx, pkg, targetIdent.Name, fa.Field, args, env, eval)
		}
		// Neither a declared name nor a known import alias — a
		// capability call (Database.queryOne(...)), the only other shape
		// this grammar position is attested to mean.
		argVals, early, earlyReturn, fault := argsPositional(args, eval)
		if fault != nil || earlyReturn {
			return early, earlyReturn, fault
		}
		// ADR 0015: implicit transaction binding — if this call is running
		// inside a `transaction <targetIdent.Name> { ... }` block, it joins
		// that transaction instead of going through the plain provider, so
		// it sees the transaction's own uncommitted writes.
		if ops, typed := types.PrimitiveOps(targetIdent.Name); typed {
			if m, found := ops[fa.Field]; found {
				if argVals, fault = placeArgs(targetIdent.Name+"."+fa.Field, m.ParamNames(), m.Required(), args, argVals); fault != nil {
					return nil, false, fault
				}
			}
		}
		if targetIdent.Name == types.DatabaseName && fa.Field == "ping" {
			return in.pingDatabase(ctx)
		}
		var v Value
		var f *Fault
		if tx, ok := lookupActiveTx(ctx, targetIdent.Name); ok {
			v, f = tx.Call(ctx, fa.Field, argVals)
		} else {
			v, f = in.Capabilities.Call(ctx, targetIdent.Name, fa.Field, argVals)
		}
		if f != nil {
			return nil, false, f
		}
		return v, false, nil
	}

	// Target isn't a bare identifier (e.g. `input.name.isBlank()`) — a
	// builtin method call on the evaluated target value.
	target, earlyReturn, fault := in.evalExpr(ctx, fa.Target, env)
	if fault != nil || earlyReturn {
		return target, earlyReturn, fault
	}
	if p, isProvider := target.(Provider); isProvider {
		return in.callProviderWith(ctx, p, fa.Field, args, env, eval)
	}
	argVals, early, earlyReturn, fault := argsPositional(args, eval)
	if fault != nil || earlyReturn {
		return early, earlyReturn, fault
	}
	if sigs, ok := types.MethodsOfKind(methodKind(target)); ok {
		if m, found := sigs[fa.Field]; found {
			if argVals, fault = placeArgs(methodKind(target)+"."+fa.Field, m.ParamNames(), m.Required(), args, argVals); fault != nil {
				return nil, false, fault
			}
		}
	}
	v, f := evalBuiltinMethod(target, fa.Field, argVals)
	if f != nil {
		return nil, false, f
	}
	return v, false, nil
}

func (in *Interp) constructEnum(ctx context.Context, enumDecl *syntax.EnumDecl, variant syntax.EnumVariant, args []syntax.Arg, env *Env) (Value, bool, *Fault) {
	return in.constructEnumWith(ctx, enumDecl, variant, args, env, func(i int) (Value, bool, *Fault) {
		return in.evalExpr(ctx, args[i].Value, env)
	})
}

// constructEnumWith is constructEnum with each argument evaluated by eval (ADR
// 0154 tier 1).
func (in *Interp) constructEnumWith(ctx context.Context, enumDecl *syntax.EnumDecl, variant syntax.EnumVariant, args []syntax.Arg, env *Env, eval argEval) (Value, bool, *Fault) {
	enumName := enumDecl.Name
	if enumDecl.Header != nil {
		consts, fault := in.headerConstants(ctx, enumDecl, variant)
		if fault != nil {
			return nil, false, fault
		}
		return EnumValue{TypeName: enumName, Variant: variant.Name, Consts: consts, Decl: enumDecl}, false, nil
	}
	fields, early, earlyReturn, fault := variantFields(variant, args, eval)
	if fault != nil || earlyReturn {
		return early, earlyReturn, fault
	}
	for i, f := range variant.Fields {
		if fields[i] == nil {
			return nil, false, Faultf("%s.%s requires field %q", enumName, variant.Name, f.Name)
		}
	}
	return EnumValue{TypeName: enumName, Variant: variant.Name, Fields: fields, Decl: enumDecl}, false, nil
}

// variantFields evaluates args in order into variant's fields, as
// argsSupplied would, but straight into their places: a named argument
// into its field, a positional one into the first not yet taken. A field
// no argument supplies is nil. A variant's fields are few, so finding one
// by name is a scan, and nothing is allocated but the fields themselves
// (fiig-bench G7).
func variantFields(variant syntax.EnumVariant, args []syntax.Arg, eval argEval) ([]Value, Value, bool, *Fault) {
	fields := make([]Value, len(variant.Fields))
	next := 0
	for i, a := range args {
		v, earlyReturn, fault := eval(i)
		if fault != nil || earlyReturn {
			return nil, v, earlyReturn, fault
		}
		if a.Name != "" {
			j := slices.IndexFunc(variant.Fields, func(f syntax.Field) bool { return f.Name == a.Name })
			if j < 0 {
				return nil, nil, false, Faultf("no parameter named %q", a.Name)
			}
			fields[j] = v
			continue
		}
		for next < len(fields) && fields[next] != nil {
			next++
		}
		if next >= len(fields) {
			return nil, nil, false, Faultf("too many arguments")
		}
		fields[next] = v
		next++
	}
	return fields, nil, false, nil
}

// evalCopy implements `copy(base, field: value, ...)` (docs/specification/
// ownership.md, ADR 0023): a new Record sharing base's fields except for
// the explicitly named overrides.
func (in *Interp) evalCopy(ctx context.Context, e *syntax.CallExpr, env *Env) (Value, bool, *Fault) {
	if len(e.Args) == 0 {
		return nil, false, Faultf("copy(...) requires a base value as its first argument")
	}
	return copyWith(e, func(i int) (Value, bool, *Fault) {
		return in.evalExpr(ctx, e.Args[i].Value, env)
	})
}

// copyWith is evalCopy with each argument evaluated by eval.
func copyWith(e *syntax.CallExpr, eval argEval) (Value, bool, *Fault) {
	if len(e.Args) == 0 {
		return nil, false, Faultf("copy(...) requires a base value as its first argument")
	}
	base, earlyReturn, fault := eval(0)
	if fault != nil || earlyReturn {
		return base, earlyReturn, fault
	}
	rec, ok := base.(Record)
	if !ok {
		return nil, false, Faultf("copy(...) base is not a record (got %s)", base)
	}
	for i, a := range e.Args[1:] {
		if a.Name == "" {
			return nil, false, Faultf("copy(...) overrides must be named")
		}
		if _, exists := rec.Field(a.Name); !exists {
			return nil, false, Faultf("%s has no field %q", rec.TypeName(), a.Name)
		}
		v, earlyReturn, fault := eval(i + 1)
		if fault != nil || earlyReturn {
			return v, earlyReturn, fault
		}
		rec = rec.With(a.Name, v)
	}
	return rec, false, nil
}

// evalArgs matches args against names by name or position (mirroring
// compiler/checker/expr.go's matchArgs), evaluating each argument
// expression left to right as written.
func (in *Interp) evalArgs(ctx context.Context, env *Env, args []syntax.Arg, names []string) (map[string]Value, Value, bool, *Fault) {
	return argsSupplied(args, names, func(i int) (Value, bool, *Fault) {
		return in.evalExpr(ctx, args[i].Value, env)
	})
}

// argsSupplied is evalArgs with each argument evaluated by eval.
func argsSupplied(args []syntax.Arg, names []string, eval argEval) (map[string]Value, Value, bool, *Fault) {
	nameSet := make(map[string]bool, len(names))
	for _, n := range names {
		nameSet[n] = true
	}
	supplied := map[string]Value{}
	posIdx := 0
	for i, a := range args {
		v, earlyReturn, fault := eval(i)
		if fault != nil || earlyReturn {
			return nil, v, earlyReturn, fault
		}
		if a.Name != "" {
			if !nameSet[a.Name] {
				return nil, nil, false, Faultf("no parameter named %q", a.Name)
			}
			supplied[a.Name] = v
			continue
		}
		for posIdx < len(names) {
			if _, taken := supplied[names[posIdx]]; !taken {
				break
			}
			posIdx++
		}
		if posIdx >= len(names) {
			return nil, nil, false, Faultf("too many arguments")
		}
		supplied[names[posIdx]] = v
		posIdx++
	}
	return supplied, nil, false, nil
}

// evalParamArgs is evalArgs for a declaration's params, filling vals
// (newCallFrame's, all nil) in parameter order and leaving nil one not
// supplied, with no maps built (ADR 0115 §5).
func (in *Interp) evalParamArgs(ctx context.Context, env *Env, args []syntax.Arg, params []syntax.Param, vals []Value) ([]Value, Value, bool, *Fault) {
	return paramArgs(args, params, vals, func(i int) (Value, bool, *Fault) {
		return in.evalExpr(ctx, args[i].Value, env)
	})
}

// paramArgs is evalParamArgs with each argument evaluated by eval.
func paramArgs(args []syntax.Arg, params []syntax.Param, vals []Value, eval argEval) ([]Value, Value, bool, *Fault) {
	posIdx := 0
	for j, a := range args {
		v, earlyReturn, fault := eval(j)
		if fault != nil || earlyReturn {
			return nil, v, earlyReturn, fault
		}
		if a.Name != "" {
			i := 0
			for i < len(params) && params[i].Name != a.Name {
				i++
			}
			if i == len(params) {
				return nil, nil, false, Faultf("no parameter named %q", a.Name)
			}
			vals[i] = v
			continue
		}
		for posIdx < len(params) && vals[posIdx] != nil {
			posIdx++
		}
		if posIdx >= len(params) {
			return nil, nil, false, Faultf("too many arguments")
		}
		vals[posIdx] = v
		posIdx++
	}
	return vals, nil, false, nil
}

// evalArgsPositional evaluates args in order with no name matching — used
// for capability/builtin-method calls, neither of which has a declared
// parameter list to match against.
func (in *Interp) evalArgsPositional(ctx context.Context, args []syntax.Arg, env *Env) ([]Value, Value, bool, *Fault) {
	return argsPositional(args, func(i int) (Value, bool, *Fault) {
		return in.evalExpr(ctx, args[i].Value, env)
	})
}

// argsPositional is evalArgsPositional with each argument evaluated by eval.
func argsPositional(args []syntax.Arg, eval argEval) ([]Value, Value, bool, *Fault) {
	vals := make([]Value, len(args))
	for i := range args {
		v, earlyReturn, fault := eval(i)
		if fault != nil || earlyReturn {
			return nil, v, earlyReturn, fault
		}
		vals[i] = v
	}
	return vals, nil, false, nil
}

// placeArgs orders a builtin call's argument values, which are in source
// order, by the builtin's parameters when any argument is named (ADR 0068
// §5), and passes None for each optional parameter left out (ADR 0074 §5),
// so a builtin always receives one value per parameter. The checker
// reports arguments that don't bind before a run.
func placeArgs(subject string, params []string, required int, args []syntax.Arg, vals []Value) ([]Value, *Fault) {
	argNames := make([]string, len(args))
	named := false
	for i, a := range args {
		argNames[i] = a.Name
		named = named || a.Name != ""
	}
	if !named {
		for len(vals) < len(params) && len(vals) >= required {
			vals = append(vals, None{})
		}
		return vals, nil
	}
	at, ok := types.BindArgsOptional(params, required, argNames)
	if !ok {
		return nil, Faultf("%s's arguments don't bind to its parameters (%s)", subject, strings.Join(params, ", "))
	}
	placed := make([]Value, len(at))
	for i, ai := range at {
		if ai < 0 {
			placed[i] = None{}
			continue
		}
		placed[i] = vals[ai]
	}
	return placed, nil
}
