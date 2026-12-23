# ADR 0165: How the Interpreter Holds a Value

Status: Proposed
Date: 2026-12-23
Related: ADR 0115 (closures, unboxed ints), ADR 0154 (tiers; tier 4,
native code), ADR 0161 (typed frames: numbers already unboxed), ADR 0162
(records hold fields in slots), fiig-bench GAPS G7, fiig-bench PLAN §5.

## Context

The interpreter holds every value as a Go interface, `runtime.Value`. An
interface holds one machine word, so a value larger than a pointer is
copied to the heap when it becomes a Value: a string (two words), a
`Bytes` view (four), a `Record` (four), a `List` (four), an enum value
(nine). ADR 0161 took ints, floats and bools out of Values where the
checker knows the type; everything else still pays this box.

After G7's two rounds and the call-context fix (`alpha.4.3` 7e01fcd,
d132683), what a database query and a JSON request allocate is mostly
these boxes. A 20-row Postgres read (`BenchmarkPostgres/page`) allocates
1,626 objects. The largest groups:

| Source | Allocations a query |
|---|---|
| `bytes.slice(a, b)`'s result, a view boxed as a Value | 171 |
| a binary pattern's matched `bytes` view | 163 |
| `bytes.utf8()`'s string | 130 |
| `append` to a list | 110 |
| an enum variant (its fields, then its box) | 160 |
| a model or row record (its values, then its box) | about 160 |

`/score` (one JSON request of ten items, `BenchmarkScoringRequest`, now
checked as `fiig serve` checks it) allocates 107 objects; 22 are its
eleven models (values and box) and 21 its eleven strings (copy and box).

No change inside the current representation removes a box: Go allocates
it whenever a value wider than a word is stored in an interface.

## Options

A spike (2026-12-23, Go 1.26, Ryzen 9 7950X, five runs each) measured
each option on the operation it targets:

| Operation | Today | Option A | Option B |
|---|---|---|---|
| build a 4-field record | 2 allocations, 96 B, ~52 ns | 1, 96 B, ~53 ns | 1, 96 B |
| take a 16-byte view | 1 allocation, 32 B, ~23 ns | 1, 24 B, ~20 ns | 0, ~1.2 ns |

### A. Pointer-shaped records, lists and enums

`Record`, `List` and `EnumValue` become pointers to a header whose values
follow it in one allocation, for the common sizes, as call frames already
are (`frame1` to `frame16`). A pointer fits in an interface, so the box
goes away and the values slice with it: two allocations become one.

The spike shows what that buys: half the allocations, the same bytes,
and no measurable time. Views and strings don't change, since a pointer
to a view header is still an allocation. It touches every type assertion
on the three types (about 230 mentions in `compiler/runtime`, and the
providers, drivers and adapters that build them).

### B. A tagged value

`Value` becomes a 24-byte struct, not an interface: a kind, a 64-bit
word, and a pointer. An int, float or bool is its word; a string is its
data pointer with its length in the word; a bytes view is its buffer
with offset and length packed in the word; a record, list or enum is a
pointer to its header. Nothing that fits in the three fields allocates,
so views, strings and small values stop allocating at all; the spike's
view is about 20 times faster.

It is a rewrite of everything that holds a Value: about 18,500 lines of
`compiler/runtime`, the providers and drivers, the adapters, and
`libraries/sql`, plus every Go function a fiig built-in calls. It also
fixes the runtime's API for generated code: tier 4 (ADR 0154 §1) would
emit Go that calls the runtime with Values, and whatever a Value is then
is what that code is written against.

### C. Leave it

Take what remains of the per-call cost first, and leave boxing until
tier 4.

## Recommendation

Not A: its gain is in allocation counts, not in time, and the spike
shows no time change. Decide B together with tier 4, as its first step:
tier 4 has to fix the runtime's Value API anyway, and doing B before it
means rewriting the runtime twice. Until then, C.

## Cost

(ADR 0154 §5)

- **A:** no change per element; one allocation fewer per record, list or
  enum.
- **B:** a Value grows from 16 to 24 bytes (slots, lists, frames all hold
  them), and a view, string or small value no longer allocates. Lists and
  records of values grow by half in memory; whether that costs more than
  the boxes it removes needs B's own measurements.

## Open questions

1. Is B tier 4's first step (recommended), or a step of its own before
   it?
2. Does B keep a 4 GiB limit on one bytes value (an offset and a length
   packed in 64 bits), or spend a second word?
