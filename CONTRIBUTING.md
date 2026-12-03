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
