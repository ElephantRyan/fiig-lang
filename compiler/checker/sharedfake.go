package checker

import (
	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// ADR 0157: a test file's shared fakes, `fake Target { ... }` before its
// first test, apply to every test of the package that doesn't fake the
// same target itself.

// ShareFakes resolves each test file's shared fakes in that file's own
// scope, recording the target on the fake, and gives every test of files
// all of them. It returns T4 for two shared fakes of one target, by file.
// A shared fake outside a test file is T2, reported by the file's check,
// and isn't shared.
func ShareFakes(files []*syntax.File, universe *types.Universe, packages types.Packages) map[*syntax.File][]Diagnostic {
	out := map[*syntax.File][]Diagnostic{}
	var shared []*syntax.FakeDecl
	seen := map[string]bool{}
	for _, f := range files {
		if !f.Tests || len(f.Fakes) == 0 {
			continue
		}
		imports, groups := ResolveFileImports(f, packages), ResolveFileGroups(f, packages)
		for _, fake := range f.Fakes {
			kind, group, config, _ := ResolveFake(fake.Target, universe, imports, groups)
			fake.Group, fake.Config = group, config
			id := fakeTarget{kind: kind, group: group, config: config}.identity(fake.TargetName())
			if seen[id] {
				c := &checker{}
				c.report(fake.Start, "T4", "%s already has a shared fake in this package; one target has one (ADR 0157)", fake.TargetName())
				out[f] = append(out[f], c.diags...)
				continue
			}
			seen[id] = true
			shared = append(shared, fake)
		}
	}
	for _, f := range files {
		if !f.Tests {
			continue
		}
		for _, d := range f.Decls {
			if t, ok := d.(*syntax.TestDecl); ok {
				t.Shared = shared
			}
		}
	}
	return out
}

// sharedTarget is a shared fake's target as ShareFakes recorded it.
func sharedTarget(f *syntax.FakeDecl) (fakeTarget, bool) {
	switch {
	case f.Group != nil:
		return fakeTarget{kind: fakeGroup, group: f.Group}, true
	case f.Config != nil:
		return fakeTarget{kind: fakeConfig, config: f.Config}, true
	case f.TargetName() == "Clock":
		return fakeTarget{kind: fakeClock}, true
	case f.TargetName() == "Random":
		return fakeTarget{kind: fakeRandom}, true
	}
	return fakeTarget{}, false
}

// checkSharedFakes checks a file's shared fakes once, in the file's own
// scope, as a test's own fakes are checked (T4, T7); outside a test file
// they are T2.
func (c *checker) checkSharedFakes(file *syntax.File, universe *types.Universe) {
	if len(file.Fakes) == 0 {
		return
	}
	if !file.Tests {
		c.report(file.Fakes[0].Start, "T2", "a shared fake is legal only in a test file, under test/ (ADR 0157)")
		return
	}
	c.callerKind = kindTest
	c.fakes, c.fakeOps = map[string]fakeTarget{}, map[string]bool{}
	for _, f := range file.Fakes {
		c.universe = universe
		if len(f.Gateways) > 0 {
			c.universe = universe.ScopeOf(f.Gateways[0])
		}
		c.checkFake(f, c.resolveFake(f))
	}
	c.universe = universe
}

// addSharedFakes gives the test being checked the shared fakes it doesn't
// fake itself; seen is the identities of its own.
func (c *checker) addSharedFakes(d *syntax.TestDecl, seen map[string]bool) {
	for _, f := range d.Shared {
		t, ok := sharedTarget(f)
		if !ok {
			continue
		}
		id := t.identity(f.TargetName())
		if seen[id] {
			continue
		}
		seen[id] = true
		c.fakes[f.TargetName()] = t
		for _, g := range f.Gateways {
			c.fakeOps[f.TargetName()+"."+g.Name] = true
		}
	}
}
