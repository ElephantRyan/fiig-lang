package runcmd

import (
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"fiig-lang/compiler/runtime"
	"fiig-lang/compiler/types"
)

// argFiles is -arg-file, repeatable: each `name=path` binds the parameter
// name to the raw contents of the file at path, or of stdin for `-`
// (fiig-bench G1). It is how a `bytes` argument arrives without becoming
// base64 inside -args's JSON; a `string` takes the file as UTF-8 text, as
// a raw request body binds one (ADR 0069 §5).
type argFiles []string

func (a *argFiles) String() string     { return strings.Join(*a, ",") }
func (a *argFiles) Set(v string) error { *a = append(*a, v); return nil }

// parseArgFiles splits each `name=path`. A name given twice, an empty name
// or path, and stdin read twice (two `-`, or a `-` beside -args-file -) are
// errors.
func parseArgFiles(specs []string, argsFile string) (map[string]string, error) {
	paths := map[string]string{}
	stdin := argsFile == "-"
	for _, spec := range specs {
		name, path, ok := strings.Cut(spec, "=")
		if !ok || name == "" || path == "" {
			return nil, fmt.Errorf("-arg-file %q: want name=path", spec)
		}
		if _, dup := paths[name]; dup {
			return nil, fmt.Errorf("-arg-file: %q given twice", name)
		}
		if path == "-" {
			if stdin {
				return nil, fmt.Errorf("-arg-file %s=-: stdin is already read by another argument", name)
			}
			stdin = true
		}
		paths[name] = path
	}
	return paths, nil
}

// checkArgFiles reports a -arg-file naming no parameter, or a parameter
// -args also gives.
func checkArgFiles(paths map[string]string, params map[string]bool, rawArgs map[string]any) error {
	for name := range paths {
		if !params[name] {
			return fmt.Errorf("-arg-file: no parameter named %q", name)
		}
		if _, both := rawArgs[name]; both {
			return fmt.Errorf("argument %q given by both -args and -arg-file; use one", name)
		}
	}
	return nil
}

// readArgFile is one -arg-file's value for a parameter of type t: the
// file's bytes as they are for `bytes`, as UTF-8 text for `string`, either
// optionally `| None`. Any other type is an error, since it has no raw form.
func readArgFile(name, path string, t types.Type, stdin io.Reader) (runtime.Value, error) {
	kind := ""
	switch p := nonNone(t).(type) {
	case types.Primitive:
		kind = p.Name
	}
	if kind != "bytes" && kind != "string" {
		return nil, fmt.Errorf("-arg-file %s: the parameter is %s; a file binds only bytes or string", name, t)
	}
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, fmt.Errorf("-arg-file %s: %w", name, err)
	}
	if kind == "bytes" {
		return runtime.Bytes{B: data}, nil
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("-arg-file %s: %s isn't UTF-8 text; bind it as bytes", name, path)
	}
	return runtime.Str(data), nil
}

// nonNone is t without its None member, when t is `T | None`.
func nonNone(t types.Type) types.Type {
	u, ok := t.(types.Union)
	if !ok {
		return t
	}
	var rest []types.Type
	for _, m := range u.Members {
		if _, isNone := m.(types.NoneType); !isNone {
			rest = append(rest, m)
		}
	}
	if len(rest) == 1 {
		return rest[0]
	}
	return t
}
