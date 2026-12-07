package runprogram

import (
	"fmt"
	"sort"
	"strings"

	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// FolderNames is every `folder.name` in the module whose folder package
// declares name as a kind matches, relative to the module, sorted: what a
// bare name given to fiig run or fiig serve should have been (ADR 0105;
// fiig-bench G5). A folder package's declarations are always named with
// their folder, so a bare name never reaches one, however unique.
func FolderNames(packages types.Packages, modulePath, name string, matches func(syntax.Decl) bool) []string {
	if modulePath == "" {
		return nil
	}
	var out []string
	for path, pkg := range packages {
		folder, inModule := strings.CutPrefix(path, modulePath+".")
		if !inModule || pkg.Universe == nil {
			continue
		}
		if d, found := pkg.Universe.Lookup(name); found && matches(d) {
			out = append(out, folder+"."+name)
		}
	}
	sort.Strings(out)
	return out
}

// DidYouMean is a not-found message's ending for FolderNames' candidates:
// "" when there are none.
func DidYouMean(candidates []string) string {
	switch len(candidates) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("; it's in a folder package, so name it %s (ADR 0105)", candidates[0])
	}
	return fmt.Sprintf("; folder packages have one each, so name one of %s (ADR 0105)", strings.Join(candidates, ", "))
}

// IsCallable reports whether d is one of the five declaration kinds fiig
// run calls.
func IsCallable(d syntax.Decl) bool {
	switch d.(type) {
	case *syntax.RuleDecl, *syntax.ConversionDecl, *syntax.ActivityDecl, *syntax.GatewayDecl, *syntax.WorkflowDecl:
		return true
	}
	return false
}

// IsAdapter reports whether d is an adapter, which fiig serve serves.
func IsAdapter(d syntax.Decl) bool {
	_, ok := d.(*syntax.AdapterDecl)
	return ok
}
