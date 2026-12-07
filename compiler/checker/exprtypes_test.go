package checker_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"unicode"

	"fiig-lang/compiler/checker"
	"fiig-lang/compiler/layout"
	"fiig-lang/compiler/loader"
	"fiig-lang/compiler/manifest"
	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// ADR 0154 step 3a (fiig-bench PLAN): a compiler that lowers fiig to typed
// code reads every value expression's type from the check, as Go's
// compiler reads go/types.Info. These tests check the corpus, the example
// modules and the standard library's fiig packages, and fail on any value
// expression the index has no type for.

func TestEveryLooseCorpusExpressionHasAType(t *testing.T) {
	root := repoDir(t, "examples")
	skip := map[string]bool{"invalid-programs": true}
	manifests, _ := filepath.Glob(filepath.Join(root, "*", manifest.Filename))
	for _, m := range manifests {
		skip[filepath.Base(filepath.Dir(m))] = true
	}
	sources := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() && skip[rel] {
			return filepath.SkipDir
		}
		if d.IsDir() || filepath.Ext(path) != ".fiig" {
			return nil
		}
		src, err := os.ReadFile(path)
		sources[rel] = string(src)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	diags, checked := checker.CheckSources(sources, nil, "", nil)
	if len(diags) > 0 {
		t.Fatalf("the corpus has diagnostics: %v", diags[0])
	}
	reportUntyped(t, "examples", sources, checked)
}

func TestEveryModuleExpressionHasAType(t *testing.T) {
	examples := repoDir(t, "examples")
	var roots []string
	manifests, _ := filepath.Glob(filepath.Join(examples, "*", manifest.Filename))
	for _, m := range manifests {
		roots = append(roots, filepath.Dir(m))
	}
	stdlib := repoDir(t, filepath.Join("compiler", "stdlib"))
	_ = filepath.WalkDir(stdlib, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == manifest.Filename {
			roots = append(roots, filepath.Dir(path))
		}
		return err
	})
	if len(roots) < 20 {
		t.Fatalf("found %d modules; expected the examples' and the standard library's", len(roots))
	}
	// The toolchain's own packages (`fiig.*`) load only as dependencies,
	// so they're checked last, against what the other modules loaded.
	sort.SliceStable(roots, func(i, j int) bool { return !toolchainModule(roots[i]) && toolchainModule(roots[j]) })
	known := types.Packages{}
	for _, root := range roots {
		name, _ := filepath.Rel(filepath.Dir(examples), root)
		t.Run(filepath.ToSlash(name), func(t *testing.T) {
			checkModuleTypes(t, root, examples, known)
		})
	}
}

func toolchainModule(root string) bool {
	m, _ := manifest.Load(root)
	return m != nil && strings.HasPrefix(m.Path, "fiig.")
}

// checkModuleTypes checks each package of the module at root as the
// editor does, against its dependencies and, for its tests, its sibling
// packages.
func checkModuleTypes(t *testing.T, root, workspace string, known types.Packages) {
	m, errs := manifest.Load(root)
	if len(errs) > 0 {
		t.Fatalf("manifest: %v", errs[0])
	}
	loaded := &loader.Loaded{Packages: known}
	if !toolchainModule(root) {
		loaded, errs = loader.Load(root, []string{workspace})
		if len(errs) > 0 {
			t.Fatalf("load: %v", errs[0])
		}
		for path, pkg := range loaded.Packages {
			known[path] = pkg
		}
	}
	pkgs, errs := layout.Packages(os.DirFS(root))
	if len(errs) > 0 {
		t.Fatalf("layout: %v", errs[0])
	}
	for _, p := range pkgs {
		deps, siblings := loaded.Packages, types.Packages{}
		if toolchainModule(root) {
			// What it depends on, which is what the others loaded, less
			// itself.
			deps = types.Packages{}
			for path, pkg := range known {
				if path != layout.PathOf(m.Path, p.Folder) {
					deps[path] = pkg
				}
			}
		}
		for _, mp := range loaded.Module {
			if mp.Layout.Folder == p.Folder {
				deps = mp.Package.Dependencies
			} else {
				siblings[mp.Package.Path] = mp.Package
			}
		}
		sources := map[string]string{}
		for _, rel := range append(append([]string{}, p.Sources...), p.Tests...) {
			src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
			if err != nil {
				t.Fatal(err)
			}
			sources[rel] = string(src)
		}
		diags, checked := checker.CheckSourcesWithSiblings(sources, deps, siblings, layout.PathOf(m.Path, p.Folder), m.Provides)
		if len(diags) > 0 {
			t.Fatalf("package %q has diagnostics: %v", p.Folder, diags[0])
		}
		reportUntyped(t, p.Folder, sources, checked)
	}
}

// reportUntyped fails t for every value expression in checked with no
// recorded type. A callee names what's called, and a qualifier
// (`Enum.Variant`, `json.decode`, a group's or a setting's name) the thing
// after its dot: neither is a value.
func reportUntyped(t *testing.T, where string, sources map[string]string, checked map[string]*checker.Checked) {
	t.Helper()
	rels := make([]string, 0, len(checked))
	for rel := range checked {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	missing, typed := 0, 0
	defer func() { t.Logf("%s: %d files, %d typed expressions", where, len(rels), typed) }()
	for _, rel := range rels {
		c := checked[rel]
		aliases := map[string]bool{}
		for _, imp := range c.File.Imports {
			alias := imp.Alias
			if alias == "" {
				alias = imp.Path[len(imp.Path)-1]
			}
			aliases[alias] = true
		}
		names := map[syntax.Expr]bool{}
		syntax.Inspect(c.File, func(node any) {
			switch n := node.(type) {
			case *syntax.CallExpr:
				names[n.Callee] = true
				if id, ok := n.Callee.(*syntax.Ident); ok && id.Name == "calls" {
					for _, a := range n.Args {
						names[a.Value] = true // the double a test counts (ADR 0091)
					}
				}
			case *syntax.Route:
				names[n.Workflow] = true
			case *syntax.FieldAccess:
				switch target := n.Target.(type) {
				case *syntax.Ident:
					if qualifier(target.Name, aliases) {
						names[target] = true
					}
				case *syntax.FieldAccess:
					// `http.Method.Get`: http.Method names a type.
					if id, ok := target.Target.(*syntax.Ident); ok && aliases[id.Name] && qualifier(target.Field, nil) {
						names[target] = true
					}
				}
			}
		})
		lines := strings.Split(sources[rel], "\n")
		syntax.Inspect(c.File, func(node any) {
			e, ok := node.(syntax.Expr)
			if !ok || names[e] {
				return
			}
			if _, ok := c.Index.Exprs[e]; ok {
				typed++
				return
			}
			missing++
			if missing > 20 {
				return
			}
			at := fmt.Sprintf("%s/%s", where, rel)
			if sp, ok := e.(syntax.Spanned); ok {
				start, _ := sp.Bounds()
				at = fmt.Sprintf("%s:%d:%d", at, start.Line, start.Column)
				if start.Line > 0 && start.Line <= len(lines) {
					at += ": " + strings.TrimSpace(lines[start.Line-1])
				}
			}
			t.Errorf("%T has no type, at %s", e, at)
		})
	}
	if missing > 20 {
		t.Errorf("and %d more", missing-20)
	}
}

func qualifier(name string, aliases map[string]bool) bool {
	return aliases[name] || types.IsPreludeGroup(name) || name != "" && unicode.IsUpper(rune(name[0]))
}

// repoDir is rel under the repository root, found above the test's
// directory.
func repoDir(t *testing.T, rel string) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		candidate := filepath.Join(dir, rel)
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no %s above %s", rel, dir)
		}
		dir = parent
	}
}

// An expression whose type comes from where it lands is recorded with
// that type: `[]` as the list it's declared to be, Ok(x) as the Result
// it builds, a constant as the type it lands in, every part of it
// included, and a match as the value its position wants.
func TestContextGivesAnExpressionItsType(t *testing.T) {
	src := `rule landed(flag: bool) -> Result<decimal, Problem> {
    names: List<string> = [];
    seconds: decimal = 24 * 60;
    label: string | None = match (flag) {
        true -> "yes",
        false -> None
    };
    return Ok(seconds);
}`
	diags, checked := checker.CheckSources(map[string]string{"landed.fiig": src, "problem.fiig": "enum Problem {\n    Never\n}"}, nil, "", nil)
	if len(diags) > 0 {
		t.Fatalf("diagnostics: %v", diags)
	}
	got := map[string]string{}
	for e, ty := range checked["landed.fiig"].Index.Exprs {
		sp, ok := e.(syntax.Spanned)
		if !ok {
			continue
		}
		start, end := sp.Bounds()
		text := src[start.Offset:end.Offset]
		if strings.Contains(text, "\n") {
			text = text[:strings.Index(text, "\n")]
		}
		got[text] = ty.String()
	}
	for text, want := range map[string]string{
		"[]":             "List<string>",
		"24 * 60":        "decimal",
		"24":             "decimal",
		"match (flag) {": "string | None",
		"Ok(seconds)":    "Result<decimal, Problem>",
		"seconds":        "decimal",
		`"yes"`:          "string",
	} {
		if got[text] != want {
			t.Errorf("%s: got %q, want %s", text, got[text], want)
		}
	}
}

// ADR 0161 §1: a checked declaration's body carries each local's and each
// value expression's lane, whether or not anyone asked for an index.
func TestACheckedBodyCarriesItsLanes(t *testing.T) {
	src := `rule lanes(n: int, label: string) -> bool {
    total: float = 0.0;
    for (i in [1, 2]) {
        total = total + 1.5;
    }
    done = n > 2;
    return done;
}`
	diags, checked := checker.CheckSources(map[string]string{"lanes.fiig": src}, nil, "", nil)
	if len(diags) > 0 {
		t.Fatalf("diagnostics: %v", diags)
	}
	body := checked["lanes.fiig"].File.Decls[0].(*syntax.RuleDecl).Body
	if body.Lanes == nil {
		t.Fatal("the body has no lanes")
	}
	locals := map[string]syntax.Lane{}
	for at, lane := range body.Lanes.Locals {
		locals[at.Name] = lane
	}
	for name, want := range map[string]syntax.Lane{
		"n": syntax.LaneInt, "label": syntax.LaneValue, "total": syntax.LaneFloat,
		"i": syntax.LaneInt, "done": syntax.LaneBool,
	} {
		if locals[name] != want {
			t.Errorf("local %s: lane %s, want %s", name, locals[name], want)
		}
	}
	exprs := map[string]syntax.Lane{}
	for e, lane := range body.Lanes.Exprs {
		start, end := e.(syntax.Spanned).Bounds()
		exprs[src[start.Offset:end.Offset]] = lane
	}
	for text, want := range map[string]syntax.Lane{
		"total + 1.5": syntax.LaneFloat, "1.5": syntax.LaneFloat, "n > 2": syntax.LaneBool,
		"[1, 2]": syntax.LaneValue, "2": syntax.LaneInt,
	} {
		if exprs[text] != want {
			t.Errorf("%s: lane %s, want %s", text, exprs[text], want)
		}
	}
}
