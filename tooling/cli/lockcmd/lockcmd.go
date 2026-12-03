// Package lockcmd is `fiig lock`: it resolves a program's dependencies and
// writes its lockfile. It is the one command that changes an existing
// lockfile; every other command compares with it (ADR 0153), as Go builds
// read go.sum and `go mod tidy` writes it. It doesn't check the program.
//
// Usage:
//
//	fiig lock [-workspace DIR]... <root>
package lockcmd

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"fiig-lang/compiler/loader"
	"fiig-lang/compiler/lockfile"
)

// stringList is a repeatable flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

func Main(name string, args []string) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	var workspaces stringList
	fs.Var(&workspaces, "workspace", "directory to search for root's package dependencies (compiler/loader); repeatable")
	fs.Parse(args)
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: "+name+" [-workspace DIR]... <root>")
		os.Exit(2)
	}
	os.Exit(run(fs.Arg(0), workspaces))
}

func run(root string, workspaces []string) int {
	if !loader.Wanted(root, workspaces) {
		fmt.Fprintf(os.Stderr, "%s has no dependencies to lock\n", root)
		return 0
	}
	loaded, errs := loader.Load(root, workspaces)
	if len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(os.Stderr, "error:", e)
		}
		return 1
	}
	if err := lockfile.Write(root, loaded.Lockfile); err != nil {
		fmt.Fprintln(os.Stderr, "error writing lockfile:", err)
		return 1
	}
	return 0
}
