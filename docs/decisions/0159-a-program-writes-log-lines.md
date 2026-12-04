# ADR 0159: A Program Writes Log Lines

Status: Accepted (2026-12-04, by the owner). Implemented 2026-12-04 on alpha.4.3.
Date: 2026-12-04
Answers: ADR 0150 open question 1; Trace GAPS G10.
Amends: ADR 0042 (the closed primitive set gains `Log`), ADR 0068 §4 (local
effects), ADR 0150 §3 (a level is the runtime's to choose).
Related: ADR 0051 (no severity for diagnostics), ADR 0128 (request ids).

## Context

ADR 0150 gave the runtime a log an aggregator can read, and left a
program's own lines open until a program showed what was missing. Trace
has: when a password reset mail fails, the request still answers 202,
since the answer must not say whether the email has an account. Nothing
failed as far as the runtime knows, so nothing is logged, and an operator
never hears that mail is down. Trace keeps the error in a database column,
which someone has to know to query.

ADR 0150 named the cost: as a capability only a gateway could write a line,
and as a built-in a rule couldn't stay pure.

## Decision

1. **`Log` is a primitive and a local effect**, like `Clock` and `Random`
   (ADR 0068 §4): called directly, never named in `requires`, never listed
   in a manifest. Writing to the runtime's log can't be written in fiig, so
   it meets ADR 0042's bar.
2. **Three operations, each `(text: string) -> None`:** `Log.debug`,
   `Log.info`, `Log.warn`. There is no `Log.error`: an error is a fault,
   which the runtime writes. A program that logs has handled what happened,
   so the most it says is that an operator should look.
3. **Activities, gateways, workflows and tests may call it; rules,
   formulas and conversions may not** (B10). A workflow can't read `Clock`
   because a value that changes from call to call would make it
   unrepeatable; a log line returns nothing, so that reason doesn't apply,
   and a workflow is where a handled failure usually is (Trace's is). A rule
   stays pure: it returns what happened, and its caller logs.
4. **The line goes to the runtime's log, at its level, as event
   `program`.** Text format: `log warn: <text> id=<request id>`. JSON
   format: `msg` is the text, with `level`, `event`, `service`, `version`,
   and the request's `requestId` and `trace_id`/`span_id` when the call is
   part of a request. `FIIG_LOG_LEVEL` filters it like any other line.
5. **A test writes nothing.** `fiig test` output stays the tests' results.
6. **A secret stays the program's choice.** A `Secret` doesn't interpolate
   into text without `.reveal()`, so logging one is written on purpose.

## Alternatives considered

**A. A capability a gateway requires** (ADR 0150's first reading). Every
message would need a one-line gateway, and the workflow that handled the
failure would call it. That keeps one rule (effects in gateways), but
`Clock` and `Random` already showed a local effect is the right shape for
something on the machine the program runs on.

**B. Log every `Err` a gateway returns, even when the request succeeds.**
Most `Err`s are expected (a lookup that finds nothing), so the log would
fill with lines nobody wants, and the program has no say in which matter.

**C. Audit records only.** ADR 0150 suggested domain events may belong in
a table the program writes. Trace does that too, but a table isn't where
an operator's alerts read from.

## Consequences

- `log`/`warn` lines from a program can be alerted on by event `program`.
- ADR 0150 §3's "the runtime chooses the level" now covers runtime lines
  only.
- Open: whether a failed test should print the lines its run wrote, and
  whether a line should carry fields (`Log.warn("mail failed", to: ...)`)
  beside its text. Wait for a program that needs either.
