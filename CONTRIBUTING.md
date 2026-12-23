# Contributing

fiig is alpha and has one maintainer. Bug reports, failing programs and
questions are welcome as issues. For a change to the language, open an
issue before writing code: most changes start as a decision record.

## How the language changes

Every design decision is an ADR in [docs/decisions/](docs/decisions/), one
file per decision, numbered in order. A new one starts as **Proposed**; the
maintainer decides when it is **Accepted**. An ADR that changes an earlier
one says so in its header (`Amends:`, `Supersedes:`), and the earlier one's
status points back to it.

An ADR that adds or changes something a program runs has a **Cost**
section (ADR 0154 §5): what it allocates, whether that is per element or
per call, and whether it needs to look up a local by name, or a type, at
run time, which would rule out the interpreter's slots or a native build.

A new compile-time check gets a code in
[bug-classes.md](docs/specification/bug-classes.md) and a test that shows
it firing. fiig has no warnings (ADR 0051): a check is an error, or it
doesn't exist.

## Building and testing

The repository has three Go modules. All three must pass:

```
go test ./...
cd cmd/fiig && go test ./...
cd libraries/sql && go test ./...
```

Go code is formatted with `gofmt`, and `.fiig` files with `fiig fmt -w`.

The interpreter's speed is checked too (ADR 0154 §4).
`compiler/runtime/testdata/bench.json` records each workload's
allocations, and `testdata/copies.json` the times a growing list or bytes
value had to copy, and `go test` fails when one moves; rerun with
`-update-bench` when the change is meant, so the new number is in the
diff. CI times every change against its base with
`.github/perf-compare.sh`, and counts each workload's instructions with
`.github/perf-instructions.sh` (Valgrind's Cachegrind, Linux), failing a
workload 2% over its base; you can run both locally. After a change to
how locals are resolved, run the tests with `FIIG_STRICT_SLOTS=1`, which
makes a name bound without a slot a panic. After a change to the checker
or to what the runtime compiles, run them with `FIIG_STRICT_LANES=1`,
which makes a checked node the checker gave no lane (ADR 0161) a panic.
`fiig test -engine walk`
runs a package's tests on the tree walk to compare against.
The examples are part of the test suite: every program under `examples/`
must check clean, and every program under `examples/invalid-programs/`
must produce the diagnostics it was written for.

Some tests need a live service (Postgres, Kafka) and skip without one.

## Commits and branches

- Work for the next release goes on its branch, `alpha.X.Y`, not `main`
  ([docs/releasing.md](docs/releasing.md)).
- A commit's title says what the commit does, in a sentence, and the
  commit contains that. A design recorded without its implementation says
  so ("Propose ...", "ADR NNNN, Proposed").
- A breaking change goes in [CHANGELOG.md](CHANGELOG.md) under the next
  release's **Breaking** heading, with what a program must change.

## Security

Report a vulnerability privately; see [SECURITY.md](SECURITY.md).
