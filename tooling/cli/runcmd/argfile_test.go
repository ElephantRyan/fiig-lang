package runcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fiig-lang/compiler/runtime"
	"fiig-lang/compiler/types"
)

// fiig-bench G1: a bytes argument comes from a file as it is, not as
// base64 inside -args's JSON.
func TestParseArgFiles(t *testing.T) {
	cases := []struct {
		specs    []string
		argsFile string
		want     map[string]string
		err      string
	}{
		{specs: nil, want: map[string]string{}},
		{specs: []string{"rows=rows.bin", "keys=-"}, want: map[string]string{"rows": "rows.bin", "keys": "-"}},
		{specs: []string{"path=a=b.bin"}, want: map[string]string{"path": "a=b.bin"}},
		{specs: []string{"rows"}, err: "want name=path"},
		{specs: []string{"=rows.bin"}, err: "want name=path"},
		{specs: []string{"rows="}, err: "want name=path"},
		{specs: []string{"rows=a", "rows=b"}, err: "given twice"},
		{specs: []string{"a=-", "b=-"}, err: "stdin is already read"},
		{specs: []string{"a=-"}, argsFile: "-", err: "stdin is already read"},
		{specs: []string{"a=x.bin"}, argsFile: "-", want: map[string]string{"a": "x.bin"}},
	}
	for _, c := range cases {
		got, err := parseArgFiles(c.specs, c.argsFile)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%v: err = %v, want %q", c.specs, err, c.err)
			}
			continue
		}
		if err != nil || len(got) != len(c.want) {
			t.Errorf("%v: got %v, %v", c.specs, got, err)
			continue
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%v: %s = %q, want %q", c.specs, k, got[k], v)
			}
		}
	}
}

func TestCheckArgFiles(t *testing.T) {
	params := map[string]bool{"rows": true, "limit": true}
	if err := checkArgFiles(map[string]string{"rows": "r.bin"}, params, map[string]any{"limit": 3.0}); err != nil {
		t.Errorf("merged with -args: %v", err)
	}
	if err := checkArgFiles(map[string]string{"row": "r.bin"}, params, nil); err == nil || !strings.Contains(err.Error(), `no parameter named "row"`) {
		t.Errorf("unknown name: %v", err)
	}
	if err := checkArgFiles(map[string]string{"rows": "r.bin"}, params, map[string]any{"rows": "AAE="}); err == nil || !strings.Contains(err.Error(), "both -args and -arg-file") {
		t.Errorf("conflict: %v", err)
	}
}

func TestReadArgFile(t *testing.T) {
	dir := t.TempDir()
	raw := []byte{0, 1, 0xff, '\n', 'x'}
	binPath := filepath.Join(dir, "rows.bin")
	textPath := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(binPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(textPath, []byte("héllo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bytesT := types.Primitive{Name: "bytes"}
	stringT := types.Primitive{Name: "string"}
	optional := types.Union{Members: []types.Type{bytesT, types.NoneType{}}}

	for _, tt := range []types.Type{bytesT, optional} {
		v, err := readArgFile("rows", binPath, tt, nil)
		if err != nil {
			t.Fatalf("%s: %v", tt, err)
		}
		if b, ok := v.(runtime.Bytes); !ok || string(b.B) != string(raw) {
			t.Errorf("%s: got %v", tt, v)
		}
	}
	if v, err := readArgFile("note", textPath, stringT, nil); err != nil || v != runtime.Str("héllo\n") {
		t.Errorf("string: got %v, %v", v, err)
	}
	if v, err := readArgFile("rows", "-", bytesT, strings.NewReader("from stdin")); err != nil || string(v.(runtime.Bytes).B) != "from stdin" {
		t.Errorf("stdin: got %v, %v", v, err)
	}

	errs := []struct {
		path string
		t    types.Type
		want string
	}{
		{binPath, stringT, "isn't UTF-8 text"},
		{binPath, types.Primitive{Name: "int"}, "binds only bytes or string"},
		{binPath, types.Generic{Name: "List", Args: []types.Type{bytesT}}, "binds only bytes or string"},
		{filepath.Join(dir, "missing.bin"), bytesT, "-arg-file rows"},
	}
	for _, c := range errs {
		if _, err := readArgFile("rows", c.path, c.t, nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %s: err = %v, want %q", c.path, c.t, err, c.want)
		}
	}
}
