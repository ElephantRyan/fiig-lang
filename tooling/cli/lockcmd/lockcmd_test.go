package lockcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fiig-lang/compiler/loader"
	"fiig-lang/compiler/lockfile"
)

// ADR 0153: a dependency that changed fails Check until `fiig lock`
// accepts it.
func TestLockAcceptsAChangedDependency(t *testing.T) {
	dir := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("lib/fiig.pkg.json", `{"path": "acme.lib", "kind": "library", "version": "1.0.0"}`)
	write("lib/src/Item.fiig", "model Item {\n    count: int;\n}\n")
	write("app/fiig.pkg.json", `{"path": "acme.app", "kind": "library", "version": "1.0.0", "dependencies": {"acme.lib": "1.0.0"}}`)
	app := filepath.Join(dir, "app")
	workspaces := []string{dir}

	if code := run(app, workspaces); code != 0 {
		t.Fatalf("first lock exited %d", code)
	}
	write("lib/src/Item.fiig", "model Item {\n    count: int;\n    name: string;\n}\n")
	if errs := lockfileCheck(t, app, workspaces); len(errs) != 1 || !strings.Contains(errs[0].Error(), "acme.lib 1.0.0 changed without a new version") {
		t.Fatalf("after the change, Check = %v", errs)
	}
	if code := run(app, workspaces); code != 0 {
		t.Fatalf("second lock exited %d", code)
	}
	if errs := lockfileCheck(t, app, workspaces); len(errs) > 0 {
		t.Fatalf("after fiig lock, Check = %v", errs)
	}
}

func lockfileCheck(t *testing.T, root string, workspaces []string) []error {
	t.Helper()
	loaded, errs := loader.Load(root, workspaces)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	return lockfile.Check(root, loaded.Lockfile)
}
