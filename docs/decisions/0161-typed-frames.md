# ADR 0161: Typed Frames

Status: Accepted (2026-12-07, by the owner, as proposed; open question 2
settled: a tree with no lanes still runs, as values). Open question 1 is
still open.
Date: 2026-12-07
Amends: ADR 0154 §1, tier 2 (how a frame holds numbers, and where their
types come from).
Related: ADR 0115 §3 (closures, unboxed ints), ADR 0154 (tiers, gates,
§3's two engines, §5 Cost), ADR 0059 §4 (a loop checks for cancellation
every iteration), ADR 0063 (overflow faults), ADR 0048 (float faults),
ADR 0088 §4 (a transaction rerun restores locals), fiig-bench PLAN steps
2 and 3a.

## Context

ADR 0154's tier 2 target is a `while` iteration in 10 ns. Tiers 1 and 2
reached 27 ns (28 ns on 2026-12-07, Ryzen 9 7950X) and stopped. Its
results say why: the time is in a Go call per node and in reading slots
through dependent loads, and two attempts to cut calls by fusing nodes
measured no gain.

Today's compiled engine learns a number's type at run time. Every closure
takes `(in *Interp, ctx context.Context, env *Env)` and returns
`(Value, bool, *Fault)`, or for arithmetic `(int64, Value, bool, *Fault)`
with a nil `Value` meaning "an int" and `floatMark` meaning "a float".
Every slot is a 48-byte `binding` (a name, a `Value`, an int64 and three
flags), and every read of a local checks which of the three it holds.
None of that is needed: the checker already knows each local is an `int`,
and as of fiig-bench step 3a it records every expression's type
(`checker.Index.Exprs`).

A spike (`spikes/go/typedframes`) times the same loop, with its overflow
and division faults kept, in the shapes this ADR could take:

| Shape | ns an iteration |
|---|---|
| Today's engine (`compiler/runtime` `BenchmarkWhile`) | 28.2 |
| Typed closures, today's three arguments, today's cancellation check | 15.7 |
| Typed closures over a frame alone, no cancellation check | 12.6 |
| The same with a two-leaf add fused into its assignment | 11.6 |
| Typed closures over a frame carrying the Interp and a stop flag, checked every iteration | 9.8 |
| Go | 0.5 |

Two findings. Typing the closures halves the time, and fusing nodes
gains about 1 ns, which matches ADR 0154's two failed attempts. And
today's cancellation check, a `select` on `ctx.Done()`, costs about 3 ns
an iteration once a context has a deadline, as every request's does. An
atomic flag set by `context.AfterFunc` costs a fraction of that and
still checks every iteration.

## Decision (proposed)

### 1. The checker gives each expression and each local a lane

A **lane** is how the runtime holds a value: `int`, `float`, `bool`, or
`value` (anything else, a `Value`). The checker computes each value
expression's lane from its type (3a), and each local's lane from its
declared or inferred type, keyed by the node that binds it: a binding,
a parameter, a `for` variable, a pattern's name. A local whose type is a
union (`int | None`) is a `value`.

The lanes are left on the `*syntax.File` the check annotated, as the
checker already leaves a constant's value and a query's row type on the
tree for the runtime (ADR 0048 §2.4, ADR 0082 §5). `syntax` can't import
`types`, so what crosses is the lane, a small enum `syntax` owns; full
types stay in the checker's index for tier 4. Every path that runs a
program (`fiig run`, `test`, `serve`, a module's load) checks it first,
so every run has lanes. `CheckDirFiles` records them as `CheckSources`
does.

A tree the checker never saw (a runtime unit test builds some) has no
lanes. Each of its nodes compiles as a `value`, which is slower but means
the same. There is no third engine.

### 2. A frame has a lane array

A call's frame gets `nums []int64`, beside today's `slots []binding`. A
local in the `int`, `float` or `bool` lane lives only in `nums`: an int
as itself, a float by its bits, a bool as 0 or 1. A `value` local lives
in `slots`. The resolver gives each local an index in its lane's array,
reusing a closed scope's indices as it does today.

The tree walk, which a few nodes still fall back to (ADR 0154, tier 1
step 2's last part), finds a lane local by name through the scope's
names, which now record each name's lane, and boxes it when it reads it.
`concurrent` bodies copy `nums` as they copy `slots`, and a transaction
rerun restores both.

### 3. Typed closures take only the frame

An expression in a number lane compiles to `func(f *Frame) (int64,
*Fault)`, and a condition to `func(f *Frame) (bool, *Fault)`. The frame
carries the `*Interp`, the context and the stop flag (§4), so a closure
gets one argument and returns two words.

- **Locals, constants, arithmetic, bit operations, comparisons, unary
  minus, `!`, `&&` and `||`** compile typed.
- **Anything else in a number lane** (a call, a field read, `x ?? 0`) is
  compiled as today and unboxed at the edge, once.
- **`?` inside a number expression** returns early through a sentinel
  fault that carries the value. That path is rare, and keeps the common
  path at two return words.
- **Faults keep their messages.** Overflow (ADR 0063), division by zero
  and float faults (ADR 0048) go to the same message-building code
  today's `intBinary` uses, on the slow path only.

A statement whose value is a number lane writes `nums[i]` directly. A
value leaves a lane, boxed, only where something takes a `Value`: a call
to a declaration whose parameter is a `value`, a list, a record field,
a string interpolation.

### 4. Cancellation is a flag, still checked every iteration

ADR 0059 §4 has every `while` iteration, and `for` every element, check
for cancellation. That stays. What changes is the check: a top-level
call registers `context.AfterFunc(ctx, stop)` once, which sets an atomic
flag the call's frames share. A loop reads the flag, one atomic load,
instead of a `select`. A call into another declaration, and `concurrent`
bodies, share the caller's flag. A context with no deadline and no
cancel registers nothing.

### 5. Calls pass lanes

A call to a compiled declaration passes an argument in a number lane
straight into the callee's `nums`, and a number result comes back
unboxed. `calls` (ADR 0154 §4) is two calls an iteration; today each
boxes its arguments and its result.

### 6. Built in steps, each gated

1. **The checker records lanes** on the file, and `FIIG_STRICT_LANES=1`
   panics when a checked program's compiled node has none, as
   `FIIG_STRICT_SLOTS` does for slots.
2. **The frame's `nums`, typed closures and the stop flag**, for
   expressions and statements in a body.
3. **Calls pass lanes** (§5).
4. **Today's run-time lane detection goes**: `binding`'s `isInt` and
   `isFloat`, `floatMark` and `intLeaf`'s checks, once nothing compiled
   from a checked tree needs them.

Each step lands only if every ADR 0154 workload is no slower and
allocates no more, and its numbers go in this ADR's results, as ADR
0154's tiers did.

## Cost

(ADR 0154 §5)

- **Per call:** the frame gains a `nums` array, one allocation shared
  with the frame's own (ADR 0154 tier 1's size classes), 8 bytes a lane
  local. A number local no longer takes a 48-byte `binding`, so most
  frames shrink.
- **Per top-level call:** one `context.AfterFunc` registration when the
  context can be cancelled, released when the call returns. A request is
  one top-level call.
- **Per iteration:** one atomic load, replacing a `select`.
- **Per element, per operation:** nothing added. An operation on lanes
  boxes nothing.
- **Compile time:** one lane lookup per node, once per declaration
  compiled. The checker's map of lanes is per file.
- **§2:** nothing here needs a local's name at run time; it needs less of
  it than today.

## Consequences

- `while` should reach ADR 0154's tier 2 target of 10 ns, from 28. The
  spike's 9.8 ns is an upper bound on what step 2 can gain alone.
- Arithmetic-heavy code (`murmur2`, `floats`, the drivers' framing) gains
  most. Code that is mostly strings, lists and records gains only from
  §4 and §5.
- The compiled engine needs the checker's output. A tree run without a
  check still runs, but runs as values throughout.
- Tier 4 reads the same lanes, and the full types beside them.
- `binding` sheds its number fields in step 4, which simplifies the
  hottest code in the runtime.

## Alternatives considered

- **Fusing nodes into superinstructions** (a two-leaf add written into its
  assignment, a comparison into its loop). It gains about 1 ns in the
  spike and nothing measurable in ADR 0154's two attempts. It may be worth
  a later step on top of typed closures, not instead of them.
- **A register bytecode VM** (Lua 5's design). It could reach similar
  speed, but needs an instruction set, an encoder and a dispatch loop
  that ADR 0115 and ADR 0154 chose closures to avoid, and Go has no
  computed goto to make its dispatch cheap.
- **Checking cancellation every N iterations.** It is cheaper still, but
  breaks ADR 0059 §4's promise, and the atomic flag costs about as much.
- **Keeping run-time lane detection.** That is today: no checker
  dependency, but every read asks what it holds, and that is the 28 ns.
- **Waiting for tier 4.** Native code makes this moot for a release
  build, but `fiig run`, `test` and `serve` stay on the interpreter (ADR
  0154 §1, tier 4: release mode only), so the interpreter's speed still
  matters.

## Open questions

1. **The targets.** The spike suggests 10 ns for `while` is reachable.
   Should tier 2 also set targets for `calls` (§5) and `murmur2`, which
   this ADR changes most?
2. **Unchecked trees.** Should the runtime refuse a tree with no lanes,
   rather than run it as values, once every test builds its trees
   through the checker? Refusing removes a path; keeping it keeps
   runtime tests small.

## Implementation notes

### Step 1: the checker records lanes (2026-12-07)

- `syntax.Lane` and `syntax.Lanes` (`compiler/syntax/lanes.go`); a
  declaration's body block carries them in `Block.Lanes`. The checker
  fills them as it checks a callable's or a test's body, from the types it
  records for every value expression (`recordType`) and every local
  (`checkLocalName`, and a binary pattern's segment names). A local is
  keyed by the offset of the node that binds it and its name.
- The runtime's resolver takes a body's lanes when it compiles it, and
  every place it declares a local passes that local's position. Under
  `FIIG_STRICT_LANES=1`, a compiled expression or a declared local of a
  checked body with no lane is a panic. Every test in the three modules
  passes with it.
- What it found: `Ok(...)` and `Err(...)` in a `concurrent` block's body
  had no type (the body is checked with no expected type), and now have
  the Result of the side they give; a constant the checker rejects (`1 /
  0`) now has its parts recorded as unknown; and compiled code compiled
  `alias.Enum` in `alias.Enum.Variant` and `alias.Capability.call()` as
  an expression it never ran, which it no longer does.
- Nothing runs differently yet: step 2 is the first to read a lane.

`.github/perf-compare.sh` against e3fda5d, eight interleaved runs: every
workload within the 10% gate and allocations unchanged, but `bytes` +7%,
`enums` +4% and `while` +1.5% at p < 0.05, again with fourteen runs.
Profiles of `bytes` on both commits spend their time in the same
functions, none of which step 1 changed, and the same two test binaries
run alternately outside the script put `bytes` 1% faster on step 1,
`while` level and `enums` 2% slower, within their spread. Read as code
layout, not as cost; step 2's own measurement will show whether it
persists.

### Step 2: nums, typed closures, the stop flag (2026-12-08)

Built as §2-§4 say, with these choices and one change:

- **The frame is the call's `callFrame`.** Every compiled scope's `Env`
  points at it (`Env.call`), and typed code finds there the `*Interp`,
  the context (the frame's own context layer) and the stop flag (in its
  `callInfo`, where a callee finds it too). A `transaction` block, a
  `concurrent` body and a test body run under a context of their own, so
  each gets a small frame whose context layer answers every key as that
  context does.
- **Typed code** is `compile_typed.go`: `func(env *Env) (int64, *Fault)`
  for the int and float lanes, `func(env *Env) (bool, *Fault)` for the
  bool lane. Constants, locals, arithmetic, bit operations, unary minus,
  comparisons of two numbers or two bools, `!`, `&&`, `||` and
  `math.*Wrapping` are typed; anything else is compiled as before and
  unboxed at the edge. A `?` that returns early inside typed code comes
  back as a `Fault` marked `early`, carrying the value, which turns back
  into an early return where typed code meets code that isn't. Every
  fault message is the tree walk's, which the differential test checks.
- **A statement that writes a number local is typed too**, and a loop
  whose body is only those runs them without a statement closure apiece,
  checking the flag once an iteration rather than once a statement.
- **A number parameter passed on reuses the boxed value it was passed**,
  from the frame's argument array, so passing an int above the boxed-int
  cache on to another call doesn't box it again. Step 3 makes this moot
  for calls between compiled declarations.
- **The stop flag** is a `stopFlag`: the flag and the `Done` channel it
  watches. A call shares its caller's when its context's `Done` is the
  same, so one `context.AfterFunc` serves a request's whole call tree.
- **Changed from §4: a `concurrent` body watches its own context**, not
  the caller's flag. `concurrent` gives its bodies a context it cancels
  when one faults, which the caller's flag never hears of, so
  a body sharing it would not stop. A body with a cancellable context
  registers one `AfterFunc`; a call inside it shares that.
- **Frames got no larger.** Adding `nums`, the flag and the frame pointer
  first grew a call's frame from the 288-byte size class to 416, and
  `calls` ran 9% slower, almost all of it in the collector. Three changes
  took that back and more: a frame holds slots, nums or both, sized to
  what its body needs; a compiled scope's tree-walk bindings sit behind a
  pointer, kept inline only in the scopes the tree walk makes; and the
  scratch scope a compiled block runs in is a bare `Env`, 96 bytes rather
  than 288, since it binds through its slots.

Results, `.github/perf-compare.sh e493852`, ten interleaved runs on the
Ryzen 9 7950X:

| Workload | Step 1 | Step 2 | Change | B/op | allocs/op |
|---|---|---|---|---|---|
| bytes | 19.0 ms | 9.35 ms | -51% | -23% | = |
| build | 1.25 ms | 1.19 ms | -5% | = | = |
| records | 4.12 ms | 3.82 ms | ~ | = | = |
| murmur2 | 14.7 ms | 10.6 ms | -28% | -28% | -56% |
| calls | 34.9 ms | 30.5 ms | -12% | -11% | = |
| parse | 7.37 ms | 7.39 ms | ~ | = | = |
| while | 285 ms | 139 ms | -51% | -28% | = |
| json | 51.1 µs | 50.2 µs | ~ | = | = |
| floats | 27.2 ms | 17.8 ms | -35% | -22% | = |
| enums | 33.5 ms | 25.4 ms | -24% | -33% | = |
| forms | 3.32 ms | 3.46 ms | ~ | = | = |

Geomean -22%. A `while` iteration is 13.9 ns, from 28.5. With an
hour's deadline on the context, as a request has, it is 16 ns, from 45:
before, every statement `select`ed on `Done`.

ADR 0154's 10 ns target is not reached. The spike's 9.8 ns, rerun the
same day on the same machine, is 10 to 11. The step 2 loop runs the same
closures the spike does, and its profile has the same shape, all of it
in them; what makes up the other 3 to 4 ns wasn't found. Step 3 doesn't
touch the loop. Fusing a leaf into its operator (§ Alternatives) is the
lever left, worth about a nanosecond in the spike.


### Step 3: calls pass lanes (2026-12-08)

- **A call to a declaration by its bare name** (`declSite`,
  `compile_call.go`) computes an argument in a number lane typed and,
  when the callee's parameter is in the same lane, writes it into the
  callee's `nums` itself; the argument array holds `passedInNums` in its
  place, which binding skips and a read of the parameter as a value
  boxes from `nums`. Any other argument is passed as before.
- **A `return` of a number lane** leaves the number in the frame
  (`callFrame.ret`, room the `*Interp` gave up by moving to the compiled
  body) and returns `numReturn`, naming its lane. A caller in a number
  lane reads it unboxed; `callDeclValues`, which every other caller goes
  through, boxes it, so nothing outside compiled code sees it. A
  `return` in a `concurrent` or `retry` body gives the body's value, and
  one in a `transaction` block runs in the block's own frame, so those
  still box.
- Qualified calls (`alias.f(x)`, a capability's operation) still pass
  values. They go through the tree walk's argument placing, and none is
  on a workload's hot path.

Results, `.github/perf-compare.sh 78d8e82` (step 2), ten interleaved
runs: `calls` -9% with 46% fewer allocations (368,933 to 200,005 a run:
each was an int above the boxed-int cache, boxed to pass or to return),
`parse` -5%, `while` -1%, `murmur2` 9% fewer allocations, the rest
unchanged. No workload is slower or allocates more; `bytes`, `while` and
`floats` allocate 3 bytes more a run, their one call's frame holding
`ret`.

### Step 4: run-time lane detection goes (2026-12-08)

- **`binding` holds only a `Value`.** Its `n`, `isInt` and `isFloat`
  went, and with them `setLane`. A number local of a checked tree is in
  `nums` (step 2), so a slot never holds a raw number. A slot is 40 bytes,
  down from 48.
- **The `cint` path went**: `compileInt`, `intLeaf`, `intBinary`,
  `floatMark`, `cintOf` and the helpers that told an int, a float and
  anything else apart at run time, about 450 lines. What reached it was
  arithmetic and comparisons the checker typed as values (`+` on text,
  `==` on a record, decimal arithmetic) and trees the checker never saw.
  Both now compile each operand as a value and call `applyBinary`, which
  is what the tree walk does. `~`, `math.*Wrapping` and a bytes literal's
  int segment do the same, except that a segment in the int lane is
  typed.
- **A tree with no lanes still runs**, as open question 2 settled, with
  every number boxed.

Results, `.github/perf-compare.sh` against ADR 0162's branch
(`record-slots` e09843a), ten interleaved runs: `records` -18% (the
smaller slot) and `forms` -4%. The rest is unchanged, and allocations are
unchanged everywhere. `while` measures 8% slower, which is code layout.
The A/B of the two test binaries reproduces it (136 against 147 ms, three
times each), and every function in its loop, all of them unchanged by
this step, sits 32 bytes off where it was against a 64-byte boundary. The
same code measured 136 ms built as one commit and 145 built as another
(ADR 0162's results). The gate's 10% holds.
