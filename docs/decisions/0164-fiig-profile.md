# ADR 0164: Profiling a fiig Program

Status: Proposed
Date: 2026-12-23
Related: ADR 0150 (structured logs; fiig serve's gateway tracer), ADR
0154 (fiig stays fast; §4 gates, §5 Cost), fiig-bench PLAN §6 (measuring
tools from Blood), fiig-bench GAPS G7 (the driver profile).

## Context

When a fiig program is slow, nothing tells its author which declaration
the time goes to. `fiig run -trace` prints the call tree with each call's
time, which answers "what ran" for one call but doesn't add up a
thousand. Go's pprof attributes the time to the interpreter's own
functions (`callDeclLanes`, `cblock.run`), not to the author's.

fiig-bench found the cost in fiig's Postgres driver twice by adding pprof
labels per fiig call by hand (G7 and its second round), and both times
the labels found what to fix. Blood (a native LLVM language) ships
`profile --lines`, `--alloc` and `--callers` with its compiler. fiig's
author shouldn't need to patch the interpreter to get the same answer.

The constraint is fiig-bench G7's: one extra branch in the bare call path
(`declSite.call`) cost the `calls` workload 5%. A profiler that costs
something when it is off is paid by every program, so it can't add a
branch there.

## Decision (proposed)

### 1. `fiig profile`

```
fiig profile [run flags] <root> <declName>
fiig profile -serve [serve flags] -duration 30s <root> [<adapter>...]
```

It runs the declaration as `fiig run` does, or serves as `fiig serve`
does for `-duration` (the author sends the load), then prints one row per
declaration:

```
declaration                       calls     total      self   self/call
postgres.wire.dataRow              2000   183.4 ms   61.2 ms    30.6 us
postgres.wire.columnValue         80000    98.7 ms   98.7 ms     1.2 us
...
```

`total` is the time inside the declaration and everything it calls; `self`
excludes its callees. `-callers NAME` lists who called NAME and how much
of its time each caller accounts for. `-json` writes the rows for tools.

### 2. Built on the spans fiig already has

Every call already has a span when a tracer wants it (`Interp.tracing`,
`startSpan`, `finishSpan`): its name, kind, parent and start and end
times. A profile is a tracer that adds spans up: self time is a span's
duration less its children's, and callers come from parent IDs. The
check that skips spans when no tracer is set is already in every call,
so a program that isn't profiled runs exactly the code it runs today.

### 3. What it doesn't do (yet)

- **Lines.** Per-line times need a hook per statement, which the compiled
  engine doesn't have, and adding one is the branch the constraint rules
  out. A later ADR could add it to `-engine walk` only, which is already
  slower and is what `fiig test -engine walk` compares against.
- **Allocations by declaration.** Go reports allocations per goroutine,
  not per call, without sampling all of them. `-alloc` could later run
  under Go's heap profiler with a pprof label per declaration, set by the
  same tracer.
- **CPU rather than wall time.** A span measures wall time, so a gateway
  waiting on its database shows that wait as its own time. For a request
  that is the answer the author usually wants (where the time went). A
  CPU view would label goroutines per declaration and run Go's CPU
  profiler, as G7 did by hand; a later `-cpu` flag.

## Cost

(ADR 0154 §5)

- **Off:** nothing. The branch that skips spans is already in every call.
- **On:** each call gets a span: two clock reads, one context layer, and
  a map update. Measured on 2026-12-23 (`alpha.4.3` 7e01fcd, a counting
  tracer, ten runs): `calls`, where every iteration is a call, 26 ms to
  56 ms (2.1x), with five more allocations a call; `murmur2` +30%; `parse`
  unchanged. A profile slows the program it measures by the share of its
  time spent entering and leaving calls, which is also what makes those
  calls worth seeing.

## Consequences

- An author finds a slow declaration without reading the interpreter.
- fiig serve's gateway tracer (ADR 0150 §4) and a profile can't both be
  set today; `-serve` replaces the serve tracer with one that does both.
- A per-line profile stays out until a design that costs nothing off.

## Alternatives considered

- **Go's pprof with labels per call, always on.** Labels cost a context
  and `SetGoroutineLabels` per call, which is the per-call cost that
  can't be paid when off.
- **A build tag (`fiig-profile`).** Costs nothing off, but the author
  needs a second binary, and the spans already exist.
- **Sampling the interpreter's stack and mapping it to fiig names.** Go
  frames don't carry the fiig declaration, so this needs the labels
  anyway.

## Open questions

1. Is wall time the right default, with CPU behind `-cpu`, or the
   reverse?
2. Should `fiig test -profile` exist, to profile a test suite?
