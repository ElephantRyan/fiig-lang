package types

import (
	"reflect"

	"fiig-lang/compiler/syntax"
)

// Twins maps each top-level declaration of package path, as some package
// in packages was built against it, to the declaration of the same name
// and kind in universe, the package path itself as its tests are checked
// and run. A module's package is parsed once for its siblings and again
// with its tests (ADR 0105), so a test whose call goes into a sibling and
// back into its own package reaches the first parse; the twin is what the
// test's fakes name (Trace G8). nil when path is "" or no package was
// built against another parse.
func Twins(universe *Universe, path string, packages Packages) map[syntax.Decl]syntax.Decl {
	if path == "" || universe == nil {
		return nil
	}
	root := universe.Root()
	var twins map[syntax.Decl]syntax.Decl
	seen := map[*Package]bool{}
	var walk func(Packages)
	walk = func(pkgs Packages) {
		for _, p := range pkgs {
			if p == nil || seen[p] {
				continue
			}
			seen[p] = true
			if p.Path == path && p.Universe != nil && p.Universe != root {
				for name, d := range p.Universe.Decls {
					own, ok := root.Decls[name]
					if !ok || root.Ambiguous[name] || reflect.TypeOf(own) != reflect.TypeOf(d) {
						continue
					}
					if twins == nil {
						twins = map[syntax.Decl]syntax.Decl{}
					}
					twins[d] = own
				}
			}
			walk(p.Dependencies)
		}
	}
	walk(packages)
	return twins
}
