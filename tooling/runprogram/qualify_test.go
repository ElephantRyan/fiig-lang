package runprogram

import (
	"strings"
	"testing"

	"fiig-lang/compiler/parser"
	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

func universeOf(t *testing.T, src string) *types.Universe {
	t.Helper()
	f, errs := parser.Parse(src)
	if len(errs) > 0 {
		t.Fatalf("parse: %v", errs)
	}
	u, _ := types.BuildUniverse([]*syntax.File{f})
	return u
}

// fiig-bench G5: a bare name that a folder package declares gets the
// qualified name to write, since a folder's declarations are always named
// with their folder (ADR 0105).
func TestFolderNamesSayWhatToWrite(t *testing.T) {
	packages := types.Packages{
		"acme.app.scoring": {Universe: universeOf(t, "rule score(n: int) -> int {\n    return n;\n}")},
		"acme.app.ratings": {Universe: universeOf(t, "rule score(n: int) -> int {\n    return n;\n}")},
		"acme.app.search":  {Universe: universeOf(t, "rule find(n: int) -> int {\n    return n;\n}")},
		"other.lib":        {Universe: universeOf(t, "rule score(n: int) -> int {\n    return n;\n}")},
	}
	got := FolderNames(packages, "acme.app", "score", IsCallable)
	if strings.Join(got, " ") != "ratings.score scoring.score" {
		t.Errorf("got %v, want the two folders, not the dependency", got)
	}
	if msg := DidYouMean(got); !strings.Contains(msg, "name one of ratings.score, scoring.score") {
		t.Errorf("two: %q", msg)
	}
	if msg := DidYouMean(FolderNames(packages, "acme.app", "find", IsCallable)); !strings.Contains(msg, "so name it search.find") {
		t.Errorf("one: %q", msg)
	}
	if got := FolderNames(packages, "acme.app", "find", IsAdapter); len(got) != 0 {
		t.Errorf("a rule isn't an adapter: %v", got)
	}
	if DidYouMean(nil) != "" || FolderNames(packages, "", "score", IsCallable) != nil {
		t.Errorf("no candidates should add nothing")
	}
}
