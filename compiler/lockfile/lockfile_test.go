package lockfile

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fiig-lang/compiler/version"
)

func TestHashFilesDeterministicRegardlessOfMapOrder(t *testing.T) {
	a := HashFiles(map[string][]byte{"b.fiig": []byte("B"), "a.fiig": []byte("A")})
	b := HashFiles(map[string][]byte{"a.fiig": []byte("A"), "b.fiig": []byte("B")})
	if a != b {
		t.Fatalf("want the same hash regardless of map iteration order, got %q and %q", a, b)
	}
}

func TestHashFilesDiffersOnContentChange(t *testing.T) {
	a := HashFiles(map[string][]byte{"a.fiig": []byte("A")})
	b := HashFiles(map[string][]byte{"a.fiig": []byte("B")})
	if a == b {
		t.Fatal("want different hashes for different content")
	}
}

func TestWriteLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	lf := &Lockfile{Dependencies: []Entry{
		{Path: "standard.time", Version: "1.0.0", Hash: "sha256:abc", Source: "examples/standard-time"},
		{Path: "company.time", Version: "2.4.0", Hash: "sha256:def", Source: "examples/company-time"},
	}}
	if err := Write(dir, lf); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Dependencies) != 2 {
		t.Fatalf("got %+v", got)
	}
	// Write sorts by Path, so company.time (written second above) should
	// come first on disk.
	if got.Dependencies[0].Path != "company.time" || got.Dependencies[1].Path != "standard.time" {
		t.Fatalf("want sorted by path, got %+v", got.Dependencies)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(t.TempDir()); err == nil {
		t.Fatal("want an error for a missing lockfile")
	}
}

// TestWriteRecordsToolchain: the lockfile names the release that wrote
// it, whatever the caller's Lockfile held, and a dev build names none
// (ADR 0153 §3).
func TestWriteRecordsToolchain(t *testing.T) {
	defer func(v string) { version.Version = v }(version.Version)
	for _, tc := range []struct{ build, want string }{{"v0.1.0-alpha.9", "v0.1.0-alpha.9"}, {"dev", ""}} {
		version.Version = tc.build
		root := t.TempDir()
		if err := Write(root, &Lockfile{Toolchain: "stale"}); err != nil {
			t.Fatal(err)
		}
		lf, err := Load(root)
		if err != nil {
			t.Fatal(err)
		}
		if lf.Toolchain != tc.want {
			t.Errorf("%s build: toolchain = %q, want %q", tc.build, lf.Toolchain, tc.want)
		}
	}
}

// ADR 0138 §2 (Hearsay GAPS G62): a builtin's bytes are pinned by the
// toolchain, so its entry carries no hash and a newer toolchain build
// doesn't rewrite the file; a package from a workspace keeps its hash.
func TestWriteOmitsTheHashOfABuiltin(t *testing.T) {
	dir := t.TempDir()
	lf := &Lockfile{Dependencies: []Entry{
		{Path: "fiig.http", Version: "1.0.0", Hash: "sha256:aaaa", Source: "builtin:http"},
		{Path: "acme.client", Version: "2.0.0", Hash: "sha256:bbbb", Source: "../acme-client"},
	}}
	if err := Write(dir, lf); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if h := got.Dependencies[1].Hash; h != "" {
		t.Errorf("fiig.http hash = %q, want none", h)
	}
	if h := got.Dependencies[0].Hash; h != "sha256:bbbb" {
		t.Errorf("acme.client hash = %q, want sha256:bbbb", h)
	}
	if lf.Dependencies[0].Hash != "sha256:aaaa" {
		t.Error("Write changed its caller's entries")
	}
}

// Hearsay GAPS G62: a checkout that turned the file's LFs into CRLFs keeps
// it byte for byte when nothing in it changed, and gets LFs when something did.
func TestWriteLeavesAnUnchangedFileAlone(t *testing.T) {
	dir := t.TempDir()
	lf := &Lockfile{Dependencies: []Entry{{Path: "acme.client", Version: "2.0.0", Source: "../acme-client"}}}
	if err := Write(dir, lf); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, Filename)
	written, _ := os.ReadFile(path)
	crlf := bytes.ReplaceAll(written, []byte("\n"), []byte("\r\n"))
	if err := os.WriteFile(path, crlf, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(dir, lf); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, crlf) {
		t.Errorf("an unchanged file was rewritten:\n%q", got)
	}
	lf.Dependencies[0].Version = "2.1.0"
	if err := Write(dir, lf); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); bytes.Contains(got, []byte("\r")) || !bytes.Contains(got, []byte("2.1.0")) {
		t.Errorf("a changed file wasn't written: %q", got)
	}
}

// ADR 0153: Check writes a missing lockfile, and otherwise only compares.
func TestCheckWritesAMissingLockfile(t *testing.T) {
	dir := t.TempDir()
	loaded := &Lockfile{Dependencies: []Entry{{Path: "acme.client", Version: "2.0.0", Hash: "sha256:bbbb", Source: "../acme-client"}}}
	if errs := Check(dir, loaded); len(errs) > 0 {
		t.Fatal(errs)
	}
	got, err := Load(dir)
	if err != nil || len(got.Dependencies) != 1 || got.Dependencies[0].Hash != "sha256:bbbb" {
		t.Fatalf("lockfile = %+v, %v", got, err)
	}
}

func TestCheckComparesWithoutWriting(t *testing.T) {
	recorded := &Lockfile{Dependencies: []Entry{
		{Path: "acme.client", Version: "2.0.0", Hash: "sha256:bbbb", Source: "../acme-client"},
		{Path: "acme.gone", Version: "1.0.0", Hash: "sha256:cccc", Source: "../acme-gone"},
		{Path: "fiig.http", Version: "1.0.0", Source: "builtin:http"},
	}}
	cases := []struct {
		name   string
		loaded Entry
		want   string
	}{
		{"same", Entry{Path: "acme.client", Version: "2.0.0", Hash: "sha256:bbbb", Source: "../elsewhere"}, ""},
		{"builtin", Entry{Path: "fiig.http", Version: "1.1.0", Hash: "sha256:dddd", Source: "builtin:http"}, ""},
		{"changed", Entry{Path: "acme.client", Version: "2.0.0", Hash: "sha256:eeee", Source: "../acme-client"}, "acme.client 2.0.0 changed without a new version (locked sha256:bbbb, found sha256:eeee)"},
		{"moved", Entry{Path: "acme.client", Version: "2.1.0", Hash: "sha256:bbbb", Source: "../acme-client"}, "acme.client is locked at 2.0.0 but 2.1.0 loaded"},
		{"new", Entry{Path: "acme.extra", Version: "1.0.0", Hash: "sha256:ffff", Source: "../acme-extra"}, "acme.extra 1.0.0 is a new dependency, not yet locked"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := Write(dir, recorded); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(filepath.Join(dir, Filename))
			errs := Check(dir, &Lockfile{Dependencies: []Entry{tc.loaded}})
			switch {
			case tc.want == "" && len(errs) > 0:
				t.Errorf("want no error, got %v", errs)
			case tc.want != "" && (len(errs) != 1 || !strings.Contains(errs[0].Error(), tc.want) || !strings.Contains(errs[0].Error(), "fiig lock")):
				t.Errorf("want one error containing %q and naming fiig lock, got %v", tc.want, errs)
			}
			if after, _ := os.ReadFile(filepath.Join(dir, Filename)); !bytes.Equal(before, after) {
				t.Error("Check changed an existing lockfile")
			}
		})
	}
}
