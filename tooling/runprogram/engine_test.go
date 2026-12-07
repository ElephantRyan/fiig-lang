package runprogram

import (
	"flag"
	"io"
	"strings"
	"testing"
)

// ADR 0154 §3: -engine is compiled by default, walk on request, and
// anything else is a usage error; fiig test and fiig run share it
// (fiig-bench G2).
func TestEngineFlag(t *testing.T) {
	cases := []struct {
		argv []string
		walk bool
		err  string
	}{
		{argv: nil},
		{argv: []string{"-engine", "compiled"}},
		{argv: []string{"-engine", "walk"}, walk: true},
		{argv: []string{"-engine", "native"}, err: `-engine is compiled or walk, not "native"`},
	}
	for _, c := range cases {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var e Engine
		fs.Var(&e, "engine", EngineUsage)
		err := fs.Parse(c.argv)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%v: err = %v, want %q", c.argv, err, c.err)
			}
			continue
		}
		if err != nil || e.Walk() != c.walk {
			t.Errorf("%v: walk = %v, %v; want %v", c.argv, e.Walk(), err, c.walk)
		}
	}
}
