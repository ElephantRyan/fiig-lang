package checker

import (
	"fmt"
	"strings"

	"fiig-lang/compiler/lexer"
	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// ADR 0049: the `formula` tier, grouped into `formulas` groups.
//
// A formula is pure computation every kind may call and that calls only
// formulas (§2.3). A group is addressable only through an import, even from
// its own package (§2.5), and its members call each other unqualified. The
// bug classes:
//
//   - K3: retired by ADR 0151; a formula may return a Result.
//   - K4: a formula has a `requires` clause (§2.2 restriction 1).
//   - K5: a formula has no body. Only the prelude math group's members
//     have none, and they are a table (compiler/types), not source.
//   - K6: a formula fails with an error a rule in its package fails with
//     (ADR 0151 §7); see checkFormulaErrors.
//   - B11: a formula calls something other than a formula (§2.2
//     restriction 2), through the ordinary composition matrix.

// bindOwnFormulas binds the file's imports of its own package's formulas
// groups (`use acme.geometry.vector` inside acme.geometry), which §2.5
// requires just as for another package's group. ResolveFileGroups can't see
// them, since a package is never among the packages it imports. With the
// package's path known, the import must name it; without one (the examples/
// corpus checked as one universe), an import no loaded package accounts for
// binds to a same-named local group, as mayBeTheImportedGroup does for G4.
func (c *checker) bindOwnFormulas(file *syntax.File, packages types.Packages) {
	for _, imp := range file.Imports {
		if len(imp.Path) < 2 {
			continue
		}
		alias := importAlias(imp)
		if _, bound := c.groups[alias]; bound {
			continue
		}
		prefix := strings.Join(imp.Path[:len(imp.Path)-1], ".")
		if c.ownPath != "" && prefix != c.ownPath {
			continue
		}
		if _, isPackage := packages[prefix]; isPackage {
			continue
		}
		if _, isPackage := packages[strings.Join(imp.Path, ".")]; isPackage {
			continue
		}
		d, found := c.universe.Lookup(imp.Path[len(imp.Path)-1])
		if g, ok := d.(*syntax.FormulasDecl); found && ok {
			if c.groups == nil {
				c.groups = map[string]*types.GroupRef{}
			}
			c.groups[alias] = &types.GroupRef{Formulas: g}
		}
	}
}

// formulasImport returns the formulas group a bare name is imported as in
// this file, if it is one.
func (c *checker) formulasImport(name string) (*types.GroupRef, bool) {
	g, ok := c.groups[name]
	if !ok || g.Formulas == nil {
		return nil, false
	}
	return g, true
}

// checkFormulasDecl checks a formulas group: its name, and each member as a
// formula (K4, K5), with the group in scope so members call each other
// unqualified.
func (c *checker) checkFormulasDecl(d *syntax.FormulasDecl) {
	if isUpper(d.Name) {
		c.report(d.Start, "N1", "formulas group %q must start lowercase; a call site reads it where a package alias goes, `%s.member(...)` (ADR 0049 §2.1, ADR 0050 §2.6)", d.Name, d.Name)
	}
	c.group = d
	c.callerKind = kindFormula
	seen := map[string]bool{}
	for _, f := range d.Members {
		if isUpper(f.Name) {
			c.report(f.Start, "N2", "formula %s.%s must start lowercase; it is an operation (ADR 0043 §6a)", d.Name, f.Name)
		}
		if seen[f.Name] {
			c.report(f.Start, "", "formulas group %s declares %q twice", d.Name, f.Name)
		}
		seen[f.Name] = true
		if f.Requires != "" {
			c.report(f.Start, "K4", "formula %s.%s may not require a capability (%s); a formula is pure, so it reaches nothing outside the program — that is a gateway's job (ADR 0049 §2.2)", d.Name, f.Name, f.Requires)
		}
		if f.Body == nil {
			c.report(f.Start, "K5", "formula %s.%s has no body; only the prelude math group's members, which the compiler supplies, have none (ADR 0049 §2.1)", d.Name, f.Name)
		}
		// A formula may return a Result (ADR 0151, retiring K3): a parser
		// or a decoder has a reason to give and no judgment in it.
		c.checkCallable(f.Params, f.ReturnType, f.Body)
	}
	c.group = nil
}

// callFormula checks `group.member(args)`: a call to a formula through its
// group (via is the name the caller imported it as). Every kind may call a
// formula (§2.3); scope is the package that declares the group, nil for the
// caller's own.
func (c *checker) callFormula(g *types.GroupRef, via, member string, args []syntax.Arg, start lexer.Pos, env map[string]types.Type) types.Type {
	f := g.Formulas.Member(member)
	if f == nil {
		c.report(start, "", "formulas group %s has no formula %q", via, member)
		for _, a := range args {
			c.inferExpr(a.Value, env)
		}
		return types.Unknown{}
	}
	name := via + "." + member
	c.checkEffect(f, kindFormula, name, start)
	c.checkArgs(f.Params, g.Package, args, name, start, env)
	return c.resolveIn(g.Package, f.ReturnType)
}

// callSibling checks a bare call, inside a formulas group, to another
// member of the same group (§2.1): the one place a formula resolves
// unqualified.
func (c *checker) callSibling(f *syntax.FormulaDecl, args []syntax.Arg, start lexer.Pos, env map[string]types.Type) types.Type {
	c.checkArgs(f.Params, nil, args, f.Name, start, env)
	return c.resolve(f.ReturnType)
}

// checkFormulaErrors is F3 and K6 (ADR 0151 §8, §7): a rule's error is a
// declared type, not a primitive, and a formula may not fail the way a rule
// in its own package fails. A formula every kind may call that
// returns a rule's error is a decision in a formula's clothes, the way
// around rule isolation (ADR 0029) a rule could call. A formula's error
// that only describes a format (DateError, PgError, an app's own CsvError)
// is the reason ADR 0151 lets it fail at all, and a package with no rules,
// every driver and the standard library, has nothing to compare against.
// Files are checked together, since a rule and a formula are in different
// files by §3.9; test files hold neither.
func checkFormulaErrors(files []*syntax.File, universe *types.Universe, packages types.Packages) map[*syntax.File][]Diagnostic {
	errorOf := func(f *syntax.File, t syntax.Type) types.Type {
		q, ok := t.(*syntax.QualifiedType)
		if !ok || len(q.Path) != 1 || q.Path[0] != "Result" || len(q.Args) != 2 {
			return nil
		}
		scope := universe
		if len(f.Decls) > 0 {
			if s := universe.ScopeOf(f.Decls[0]); s != nil {
				scope = s
			}
		}
		rt, ok := types.ResolveWithImports(q.Args[1], scope, universesOf(ResolveFileImports(f, packages)))
		if _, unknown := rt.(types.Unknown); !ok || unknown {
			return nil
		}
		return rt
	}
	type ruleError struct {
		rule string
		err  types.Type
	}
	var ruleErrors []ruleError
	out := map[*syntax.File][]Diagnostic{}
	// F3 (ADR 0151 §8): a rule's error is a type its callers can match on.
	// A primitive one is a domain error not named yet, and if K6 compared
	// it, every formula's string error would collide with it.
	addRule := func(f *syntax.File, name string, ret syntax.Type, at lexer.Pos) {
		e := errorOf(f, ret)
		if e == nil {
			return
		}
		if p, primitive := e.(types.Primitive); primitive {
			out[f] = append(out[f], Diagnostic{Rule: "F3", At: at, Msg: fmt.Sprintf(
				"%s fails with %s, and a rule's error is a type its callers can match on, not a %s: declare an enum for the ways this decision fails (`enum NoteError { Blank(id: string) }`) and return one of its variants (ADR 0151 §8)",
				name, p, p)})
			return
		}
		ruleErrors = append(ruleErrors, ruleError{name, e})
	}
	for _, f := range files {
		if f == nil || f.Tests || len(f.Decls) == 0 {
			continue
		}
		r, ok := f.Decls[0].(*syntax.RuleDecl)
		if !ok {
			continue
		}
		addRule(f, "rule "+r.Name, r.ReturnType, r.Start)
		if f.Private != nil {
			for _, m := range f.Private.Members {
				if h, ok := m.(*syntax.HelperDecl); ok {
					addRule(f, "rule "+r.Name+"'s helper "+h.Name, h.ReturnType, h.Start)
				}
			}
		}
	}
	if len(ruleErrors) == 0 {
		return out
	}
	check := func(f *syntax.File, name string, ret syntax.Type, at lexer.Pos) {
		e := errorOf(f, ret)
		if e == nil {
			return
		}
		for _, re := range ruleErrors {
			if types.Equal(e, re.err) {
				out[f] = append(out[f], Diagnostic{Rule: "K6", At: at, Msg: fmt.Sprintf(
					"%s fails with %s, which is what %s fails with: a formula that fails the way a rule fails is a decision every rule could call, around rule isolation. Check it in the rule, or have the activity pass the answer in; a formula's own error describes a format, not a decision (ADR 0151 §7)",
					name, e, re.rule)})
				return
			}
		}
	}
	for _, f := range files {
		if f == nil || f.Tests || len(f.Decls) == 0 {
			continue
		}
		g, ok := f.Decls[0].(*syntax.FormulasDecl)
		if !ok {
			continue
		}
		for _, m := range g.Members {
			check(f, "formula "+g.Name+"."+m.Name, m.ReturnType, m.Start)
		}
		if f.Private != nil {
			for _, m := range f.Private.Members {
				if h, ok := m.(*syntax.HelperDecl); ok {
					check(f, "formulas group "+g.Name+"'s helper "+h.Name, h.ReturnType, h.Start)
				}
			}
		}
	}
	return out
}
