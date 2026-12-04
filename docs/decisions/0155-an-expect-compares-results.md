# ADR 0155: An `expect` Compares Results

Status: Accepted (2026-12-03, by the owner). Implemented 2026-12-03 on alpha.4.3.
Date: 2026-12-03
Amends: ADR 0052 §2.1 (a `Result` is not comparable).
Answers: Trace GAPS G4.
Related: ADR 0091 (`fiig test`, `expect ... is`).

## Context

ADR 0052 §2.1 made a `Result` not comparable at any depth: a `Result` is
an outcome to handle, and `a == b` would be one more way to look at one
without handling it. In a program that holds. In a test it costs a line
and a name for every success checked:

```fiig
expect createAccount(signUp) is Ok(created);
expect created == identity;
```

where Trace wanted `expect createAccount(signUp) == Ok(identity);`. An
`Err` with a known variant already fits one line as a pattern
(`expect f() is Err(WorkspaceError.NotFound)`), so the cost falls on
`Ok` with a value, which is most tests.

An `expect` doesn't look at a `Result` without handling it: asserting the
outcome is the handling, and a wrong one fails the test, showing it.

## Decision

1. **A test's `expect a == b` and `expect a != b` may compare Results.**
   The comparison must be the `expect`'s whole condition. Inside it, the
   rest of ADR 0052 still holds: both sides have one type (M2), and a
   `float`, handle or capability value anywhere in either is still M1.
2. **Everywhere else a `Result` is still not comparable** (M1): in a
   program, in a test's binding (`same = f() == Ok(1)`), and nested in an
   `expect`'s condition (`expect !(f() == Ok(1))`). A map key still may
   not hold one.
3. **Equality is structural**: the same variant, and equal values inside,
   as for an enum with payloads. A failure shows both sides.

## Alternatives considered

- **Make `Result` comparable everywhere** (Rust derives `PartialEq` for
  `Result`; Elixir compares `{:ok, x}` tuples). Rejected: ADR 0052's reason
  is about programs, and nothing in the corpus wants it there.
- **A helper, `expect f() is Ok(== identity)`.** A new pattern form for one
  case; `==` is already what a reader expects, and what Rust's
  `assert_eq!(f(), Ok(x))` and ExUnit's `assert f() == {:ok, x}` read as.

## Consequences

- `TestAnExpectComparesResults` in `compiler/checker` and in
  `tooling/cli/testcmd` (both engines).
- Bug class M1's `Result` half names the exception.
