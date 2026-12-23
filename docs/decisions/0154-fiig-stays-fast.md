# ADR 0154: fiig Stays Fast

Status: Accepted (2026-12-02, by the owner; open questions 1 to 3 still open).
Amended 2026-12-07 (alpha.4.3, fiig-bench G2): `fiig run` takes `-engine`
too, so a benchmark of a real program can time both engines. Amended
2026-12-07 (fiig-bench G6, the owner's choice): `fiig serve` sets Go's GC
target to 400 unless `GOGC` or `GOMEMLIMIT` is set. At Go's 100 a
server's few-MB live heap was collected ~290 times a second, and the
requests a collection caught made a p99 12x the p50; at 400 it is 6x, as
Go's own servers measure, with 54% more requests a second. Amended
2026-12-07 (fiig-bench PLAN step 1, the owner's choice): the target is
1600. After the tier 3 JSON decoder, collections were still a third of
the p99: 5.3 ms at 400, 3.9 ms at 1600, 3.6 ms with the collector off,
and 7% more requests a second. The heap of the bench's server grows to
about 50 MB between collections, from 15.
Date: 2026-12-02
Amends: ADR 0115 (a faster interpreter): finishes its §3, and takes its
"compiling fiig to Go" alternative out of reserve.
Answers: enterprise audit §3.4 and EA-37 (CPU-bound performance);
improvement idea E1 (`fiig build`).
Related: ADR 0042 (drivers and protocols in fiig), ADR 0058 (bytes and
binary patterns), ADR 0063 (overflow faults), ADR 0093 (list forms),
ADR 0116 (compression in Go), ADR 0054 (depth limit), ADR 0059 (deadline
stops).

## Context

The enterprise audit measured a 10-million-iteration `while` loop at about
0.5 s. Rerun on `alpha.4.2` (AMD Ryzen 9 7950X):

```fiig
rule count(n: int) -> int {
    i: int = 0;
    sum: int = 0;
    while (i < n) {
        sum = sum + i % 7;
        i = i + 1;
    }
    return sum;
}
```

52 ns an iteration, nothing allocated inside the loop. That is Python's
speed, and about 50x Go's. The CPU profile:

| Cost | Share |
|---|---|
| Finding a local by name (`Env.lookup`: the cached position, parent hops, a string compare) | ~37% |
| Writing a local back by name | ~16% |
| Reading ints, boxing into `Value`, a Go call per node | ~40% |
| The add, modulo and compare | ~4% |

ADR 0115 got the interpreter from 222 ms to 26 ms on its bytes workload,
but stopped before its §3: compiled code still uses the tree walk's
name-keyed `Env`, because nodes that aren't compiled fall back to the tree
walk and need names. Names are now the largest single cost.

Speed matters more for fiig than for most interpreted languages. ADR 0042
puts the Postgres, Redis and Kafka drivers in fiig, so a service that only
waits on a database still parses every reply in the interpreter: the
`parse` workload reads binary patterns at about 38 MB/s a core. "Fine for
I/O-bound services" holds only while that number is high enough.

This ADR decides two things: the order of work that makes fiig fast, and
what keeps it fast once it is.

## Decision

### 1. Four tiers, built in order

Each tier lands only if every benchmark workload (§4) is no slower, and
its numbers go in this ADR's results section, as ADR 0115 did.

**Tier 1: slots, and fewer fallbacks.**

1. **Slots and frames** (ADR 0115 §3). Each place a body binds a name
   (a binding, a `for` variable, a pattern's name) gets an index when the
   declaration is compiled; a call allocates one frame sized for every
   one of them; nested blocks reuse slots. A compiled read is `frame[i]`:
   no name, no hops, no atomic cache.

   Each compiled scope also records which slots its names are in, so a
   node compiled code still hands to the tree walk finds the same locals
   by name. So slots don't wait for every node to be compiled, and the
   tree walk and compiled code still see one set of locals.

   One slot per distinct name, as CPython does, isn't enough: the
   checker refuses a binding that shadows a name, but a pattern or a
   `for` variable may, so an arm's `x` and the body's `x` need two slots.
2. **Compile what still falls back**, most used first. Counted over the
   repository's fiig code on 2026-12-02, about one expression in ten
   fell back. Leaving out tests' `expect`, the most common were enum and
   config reads, capability and group calls, field chains (`a.b.c`),
   model construction, `match` as a value, `copy` and `append`, and
   unary minus.
3. **The tree walk retires from running code** once nothing falls back.
   It stays only as long as §3's differential tests need a second engine
   to compare against, and is deleted when the native tier (tier 4) takes
   that role. `Env` stays for adapters' response mappings, built from a
   frame when asked for.

Step 2 started before step 1 because it is small and helps either way:
a node that no longer falls back needs no scope made for it.

Target: `while` at 25 ns an iteration or less; `calls` at 200 ns a call
or less (408 ns today).

**Tier 2: typed slots.** fiig is statically typed, so the compiler can
know each local's type before the program runs, which is something
Python's interpreter can't do without a JIT. A frame gets a second array,
`[]int64`, for `int`, `bool` and `float` locals (a float stored by its
bits). Arithmetic and comparisons on them read and write raw numbers and
never box. A value boxes only when it leaves for something that takes a
`Value`: a call to a declaration not yet typed, a list, a record field.

This needs the checker to record a type for each local binding and each
arithmetic expression, which ADR 0115 put off ("Typed closures from the
checker's types"). Recording it is this tier's first step. Overflow
faults (ADR 0063) and float faults (ADR 0048) keep their messages.

Target: `while` at 10 ns an iteration or less; `bytes` at 8 ns a byte or
less; `parse` at 100 MB/s or more.

**Tier 3: more work per step.** An interpreter's cost is per step, so an
operation that does a lot of work in one step pays it once. NumPy is fast
from Python for this reason. Three places are worth it now:

- **Binary patterns** (ADR 0058). `<<len: i32be, body: bytes(len), ...>>`
  compiles to one Go matcher per pattern, reading every segment in one
  step. This is what drivers spend their time in.
- **List forms** (ADR 0093). `filter`, `map`, `sum` and `groupBy` over a
  body that is a field read or a comparison run as one Go loop, with no
  per-element call into the body.
- **Prelude kernels**, as `compress` (ADR 0116) and `crypto` already are:
  a named operation with a Go body, added by fiig itself, never by a user
  (ADR 0042: no FFI). Vector arithmetic over `List<float>` is the obvious
  next one, decided when the numerics work starts.

**Tier 4: `fiig build --native`.** ADR 0115 kept compiling fiig to Go in
reserve; this ADR takes it out. Its shape, with details for its own ADR:

- **Release mode only.** `fiig run`, `fiig test`, `fiig serve` and the
  editor never wait for a Go build. Dart works this way: a JIT while
  developing, ahead-of-time compiled code for release, from one front end.
- **Same front end, same runtime.** The parser, checker and tier-2 types
  are shared; the generated Go calls `compiler/runtime` for values,
  faults, capabilities, adapters and `serve`. Only the bodies are new.
- **Per declaration, with the interpreter inside.** A declaration every
  node of which the native compiler handles is compiled; the rest run in
  the interpreter, linked into the same binary. That lets tier 4 grow one
  node kind at a time, as mypyc does for Python, and lets the artifact E1
  asked for (one file holding the program and its runtime) exist before
  everything compiles.
- **A builder image.** The Go toolchain is in a `fiig-builder` image used
  by CI; the image a service runs in stays toolchain-free.

Target: within 3x of hand-written Go on every workload.

Tiers 1 to 3 change nothing a program can observe, so each can land in
any release. Tier 4 adds a command.

### 2. No construct may need a local's name at run time

The rule that keeps slots and native code possible: the meaning of every
construct is fixed when the program loads. So fiig doesn't add `eval`,
reflection over locals, lookup of a local by a computed name, or anything
whose type is decided by what arrives at run time. fiig has none of
these today; the rule records why it shouldn't gain them.

### 3. One meaning, checked across engines

Erlang's native compiler, HiPE, was removed in OTP 24: it was a second
implementation that drifted from the interpreter and that few people could
maintain. Its replacement, BeamAsm, shares the loader and is tested on
the same suite. fiig follows the second shape:

- **A differential test.** `TestCompiledBodiesMatchTheTreeWalk` grows into
  a suite that runs every `fiig test` in the repository (examples, the
  standard library, `test/scenarios`) under each engine and compares
  results, fault messages, fault stacks and trace spans. It runs in CI.
- **Engines are chosen by a flag** (`-engine walk|compiled|native`) on
  `fiig test`, so a difference can be reproduced from the command line,
  and on `fiig run` (amended, fiig-bench G2), so a benchmark of a real
  program can time each engine.
- **At most two engines at a time.** The tree walk retires as tier 4
  arrives (§1, tier 1 step 3). With one maintainer (enterprise audit
  §8.3), a third engine is a cost the project can't carry.

### 4. Speed is checked on every change

- **The suite grows.** ADR 0115's six workloads, plus: `while` (the loop
  above), `json` (decoding and encoding a 10 KB body into a model),
  `request` (one HTTP request through `fiig serve`, from accept to reply,
  with a rule, a conversion and JSON), and `floats` (a loop over a
  million floats). Each stands for something a real program does.
- **Allocations are a hard gate.** Allocations per run are deterministic,
  so they need no statistics. `compiler/runtime/testdata/bench.json`
  records each workload's allocations; CI fails if a change raises one,
  and a change that must raise one updates the file, so the increase
  shows in the diff and is reviewed.
- **Time is compared on the same machine.** Wall time on a shared CI
  runner is noisy. A CI job runs the suite on the change and its base,
  interleaved, ten times each, and compares them with `benchstat`; it
  fails on a workload more than 10% slower with p < 0.05. Rust's
  compiler runs a check like this on every merged change (rustc-perf).
- **Counts that layout doesn't move** (added 2026-12-22, fiig-bench PLAN
  §6). Buffer copies are gated exactly beside allocations
  (`testdata/copies.json`), and a second CI step counts each workload's
  instructions an iteration with Cachegrind on the change and its base
  (`.github/perf-instructions.sh`), failing one more than 2% over. Wall
  time moved up to 7% between builds of the same code; on identical code
  the instruction count moves under 0.25%. The allocation gate measures
  with the collector off, since a collection mid-run empties the
  runtime's `sync.Pool`s and costs allocations a steady state doesn't pay.
- **A history.** Each release's numbers are added to this ADR's results
  section, so a slow drift across releases is visible even when no single
  change tripped the gate.

### 5. Every ADR says what it costs

An ADR that adds or changes something a program runs gets a **Cost**
section: what it allocates, whether that is per element or per call, and
whether it needs anything §2 rules out. A feature that would make a tier
impossible says so, and the decision is made knowing it.

## Consequences

- fiig's speed becomes a checked property, like its types: a change that
  makes it slower fails CI or shows in a reviewed diff.
- Tiers 1 and 2 should bring CPU-bound loops from Python's speed to about
  Lua's interpreter; tier 4 to within a small factor of Go.
- Tier 1 removes the fallback path, which also removes the chance that a
  compiled body and the tree walk see different scopes.
- The checker records types it computes and throws away today (tier 2).
- The project carries a native code generator (tier 4), kept honest by
  §3's differential suite.

## Alternatives considered

- **A JIT** (LuaJIT, V8, PyPy). The fastest interpreters do this, but it
  is the largest piece of machinery of all, and Go can't easily generate
  and run machine code. fiig's static types get much of what a JIT
  speculates for, without it.
- **A bytecode VM in place of closures.** ADR 0115 chose closures; with
  slots and typed slots, a closure interpreter reaches similar speed
  without an instruction set, an encoder or a disassembler.
- **Native only, no interpreter.** It removes an engine but puts a Go
  build into every `fiig test` and editor check, which ADR 0115 ruled out.
- **Compiling to WebAssembly or LLVM.** Either loses `compiler/runtime`:
  values, faults, capabilities and `serve` would be rewritten for the new
  target. Go source reuses all of it.
- **Kernels only (tier 3, no tiers 1, 2, 4).** It speeds what fiig
  provides but leaves user code at Python's speed; and with no FFI, users
  can't add their own kernels.
- **No gate, numbers by hand.** That is how it works today, and how the
  `while` loop's speed went unrecorded until the audit measured it.

## Open questions

1. **Where the time gate runs.** GitHub's shared runners (free, noisier,
   so a 10% threshold may need widening) or a self-hosted runner on the
   owner's server (steady, but a machine to keep up).
2. **The targets.** Are 25 ns, then 10 ns, a `while` iteration and
   100 MB/s of `parse` the right bars, or should tier 2's be set after
   tier 1's numbers are in?
3. **When tier 4 starts.** After tiers 1 to 3 land and are measured, or
   alongside them, given that it is the largest piece.

## Results

To be filled in tier by tier, as ADR 0115's were. Compare a tier with
`.github/perf-compare.sh`, which times both commits on the same machine,
not with these numbers across days: the machine was shared while they
were taken.

### Baseline (2026-12-02, `alpha.4.2` at 2da47ea, AMD Ryzen 9 7950X)

`go test ./compiler/runtime -run '^$' -bench . -benchmem -count 5`,
median; allocations from `testdata/bench.json`.

| Workload | Time per run | Allocations per run |
|---|---|---|
| bytes (1 MiB) | 28.5 ms (27 ns a byte) | 5 |
| build (10,000 each) | 2.46 ms | 40,137 |
| records (10,000) | 8.13 ms | 59,751 |
| murmur2 (10,000 keys) | 224 ms | 1,460,415 |
| calls (100,000) | 102 ms | 368,934 |
| parse (10,000 DataRows) | 15.8 ms (28 MB/s) | 110,002 |
| while (10M iterations) | 520 to 630 ms (52 to 63 ns an iteration) | 6 |
| json (10 KB, decoded and encoded) | 344 us (21 MB/s) | 3,551 |
| floats (1M) | 72.9 ms (73 ns a float) | 1,999,004 |

`floats` allocates twice a float: a float isn't cached as small ints are,
so each `x * x` and each new `sum` is boxed. Tier 2 removes both.

### Tier 1, step 2, first part: `match` values, unary minus, map literals, field chains

Compiled: `match` used as a value, unary `-`, map literals, a field read
on any expression (`a.b.c`, `f(x).name`), and a method called on a
local's field (`order.items.length()`). A name that isn't a local still
goes to the tree walk, since it may be an enum, a config, a group or an
imported package.

`.github/perf-compare.sh` against 2da47ea, six interleaved runs each:

| Workload | Before | After | Change |
|---|---|---|---|
| murmur2 | 129 ms | 99.3 ms | -23% |
| build | 2.14 ms | 1.86 ms | -13% |
| bytes | 26.0 ms | 25.7 ms | -1% |
| records, calls, parse | | | no significant change |

murmur2's allocations fell from 1,460,415 to 1,361,325 a run.

### Tier 1, step 1: slots

A body's locals are slots in its call's frame (`resolve.go`,
`env.go`). The resolver gives every name a body binds a slot as the
body is compiled: parameters first, then each block's bindings, each
loop's variable and each arm's pattern names, in scopes that mirror the
checker's, so a pattern's `x` and an outer `x` are two slots. A closed
scope's slots are reused by the next. Compiled code reads and writes
`slots[i]`; each compiled scope also carries its names and their slots,
so a node that still falls back to the tree walk finds the same locals
by name. `FIIG_STRICT_SLOTS=1` makes a name bound in a compiled scope
without a slot a panic; every test in the three modules passes with it.

Two changes keep calls from paying for it:

- **A frame sized to its body.** A frame and its slots are one
  allocation, in size classes of 1, 2, 4, 8 and 16 slots, and
  parameters go straight into the first slots.
- **No inline bindings in a call's root scope.** The four bindings an
  `Env` kept inside itself moved to the scopes the tree walk makes
  (`inlineEnv`), since a compiled call's locals are slots. The frame
  for a body with one local is 264 bytes (Go's 288-byte size class),
  where every frame was 368 (384) before.

And three that shorten the hottest paths: an int operand is read from its
slot without a call, a binding writes its slot without a second closure,
and a comparison or an addition whose left operand is a local reads it
directly.

`.github/perf-compare.sh` against 53af8b4, eight interleaved runs each:

| Workload | Before | After | Change |
|---|---|---|---|
| while | 501 ms (50 ns an iteration) | 264 ms (26 ns) | -47% |
| bytes | 25.4 ms | 17.3 ms (16 ns a byte) | -32% |
| calls | 37.0 ms | 30.1 ms | -19% |
| floats | 60.5 ms | 49.6 ms | -18% |
| build | 1.82 ms | 1.54 ms | -15% |
| records | 4.90 ms | 4.57 ms | -7% |
| parse | 12.1 ms | 11.4 ms | -6% |
| murmur2, json | | | no significant change |

`while` is at tier 1's target of 25 ns within noise. What is left in it
is a Go call per node and the boxing tier 2 removes.

### Tier 1, step 2, second part: construction, `copy`, `append`, enums, qualified calls, map loops

- **Model construction, `copy` and `append`** run their arguments
  compiled. The tree walk and compiled code share one implementation of
  each, which takes the way to evaluate an argument as a function
  (`argEval`).
- **An enum variant read by name** (`Level.Low`) is built once per place
  it is written, the first time it runs, rather than looked up and built
  every time. A config field is still read every time.
- **A call through a name that isn't a local** (a capability, a group,
  a `formulas` group, an enum's variant with fields, an imported
  package) is dispatched as the tree walk dispatches it, with its
  arguments compiled: each dispatch function has a `...With` form taking
  an `argEval`, and the tree walk's form calls it with `evalExpr`.
- **`for (key, value in m)`** over a map or a batch runs its body
  compiled; it ran in the tree walk before.

A new workload, `enums`, chooses an enum value and matches on it 100,000
times: 40 ms and 4 allocations an iteration before this part, 26 ms and
2 after.

`.github/perf-compare.sh` against d8e969f, eight interleaved runs each:

| Workload | Before | After | Change |
|---|---|---|---|
| build | 1.55 ms | 1.20 ms | -23% |
| records | 4.62 ms | 3.73 ms | -19% |
| while | 264 ms | 269 ms | +1.5% |
| the rest | | | no significant change |

Allocations a run fell from 40,136 to 30,136 for `build` and from 59,750
to 50,005 for `records`.

### Tier 1, step 2, third part: list forms, `sorted`, `json`

The list forms (`filter`, `map`, `count`, `any`, `all`, `groupBy`,
`sum`, `max`, `min` and their `OrNone` forms, `mapErr`) and `sorted` run
their bodies compiled, each in a scope of its own holding the form's
variable. The tree walk and compiled code share each form's logic
(`listFormOver`, `mapErrOver`, `sortedOver`) and differ only in how the
body is evaluated. `json.encode` and `json.decode` take their argument
compiled.

A new workload, `forms`, filters, maps, sums, groups and sorts 10,000
orders. Against ea2ae27, with the same workload: 4.93 ms and 57,029
allocations a run before, 2.95 ms and 11,852 after (-40%). The other
workloads didn't change.

### Tier 1, step 2, fourth part: transactions, `savepoint`, `retry`, `concurrent`

A transaction block, a `savepoint` call, and a `retry` or `concurrent`
body run compiled. As with the list forms, the tree walk and compiled
code share the logic (`transactionWith`, `savepointWith`, `retryWith`,
`concurrentWith`) and differ in how the body runs. A transaction rerun
(ADR 0088 §4) restores reassignable locals from slots as from any
scope.

`concurrent` bodies run at once, in goroutines of their own, so each
gets a copy of its call's slots and a scope of its own over them: a body
reads the locals around it and binds its own, and the checker's R3 stops
it writing one it shares, so no two goroutines write the same slot.

No workload exercises these, and none of the existing ones changed
against 6b2a700. What changes is that a transaction's block, which a
real program's writes run in, no longer runs in the tree walk.

### Tier 1, step 2, last part: the remaining calls, and tests

`HttpResponse(...)`, a Database query the checker typed (ADR 0082 §5) and
a call that handles conflicts (ADR 0087) take their arguments compiled,
through the same `...With` forms. A `test` block's body runs compiled
too, so `fiig test` runs a project's tests at the speed its code runs.

Still handed to the tree walk: `expect` (its condition, in tests),
a test's `calls(...)`, and the expressions evaluated outside any body:
an adapter's response mapping and principal binder, and a setting's
default and condition. Each is one expression, evaluated once per
request or once at startup, not a body run in a loop. Retiring the tree
walk from running code (step 3) means compiling these too, and is left
until a workload shows it matters.

### Tier 2: floats in slots, unboxed

Ints were already stored unboxed in slots (ADR 0115 §3), so what tier 2
had left to remove was the boxing of floats: every float an arithmetic
expression produced, and every float a binding stored, was a heap
allocation.

A slot holds a float as its bits, with `isFloat` set, as it holds an
int. The closures that compile arithmetic (`cint`) produce an int64 and
a value; the value is nil for an int, and now `floatMark` for a float
whose bits are in the int64. `+ - * / %` and the comparisons run on two
floats without boxing, with `applyBinary`'s division and overflow faults
(ADR 0048 §2.3). A float boxes only when it leaves for something that
takes a `Value`. `floatMark` is never a value a program sees: `boxed` and
`binding.setLane` turn it into a `Float`.

This differs from §1 in how the types are known: at run time, by the
lane each value arrives in, as ints already were, not from types the
checker records. It needed no checker change and gets the boxing §1 was
after. Recording types in the checker stays available if a later step
needs a type before a value exists.

The int path pays nothing for it: a leaf tries its int read first
(`readInt`) and reads a float only when that fails. A first version read
both at once and made `while`, `parse` and `enums` 4 to 7% slower; the
timing gate in §4 caught it before it landed.

`.github/perf-compare.sh` against d0895ac, eight interleaved runs each:

| Workload | Before | After | Change |
|---|---|---|---|
| floats | 49.2 ms (49 ns a float) | 25.6 ms (26 ns) | -48% |
| the rest | | | no significant change |

`floats` allocates 6 times a run, down from 1,999,004.

### Tier 3, first part: binary patterns and built-in methods

- **A binary pattern in a match arm is compiled** (`compile_bytes.go`):
  each segment's encoding, literal and size are worked out once, a size
  reads the segments before it by position rather than by name, an int
  segment stays an int64, and a match writes each name's slot directly.
  A size is a small tree a method walks, not closures: passing the
  segments read so far to a closure moved them to the heap on every
  match, which a first version did, and the allocation gate caught.
- **A built-in method call resolves its method once per call site** and
  for each kind of value it meets, rather than looking up its signature
  and its Go body by name on every call. `MethodsOfKind("List")` builds a
  new map each time it is asked, so a list method's call allocated a map
  before this.

`.github/perf-compare.sh` against 234cb73, sixteen interleaved runs:

| Workload | Before | After | Change |
|---|---|---|---|
| parse | 12.2 ms (38 MB/s) | 7.12 ms (65 MB/s) | -41% |
| murmur2 | 92.2 ms | 81.2 ms | -12% |
| the rest | | | no significant change |

### §3 and §5 built

- **`fiig test -engine compiled|walk`** chooses what runs each body;
  `walk` is the tree walk compiled code is compared against.
- **Every `testcmd` test runs on both engines** and fails if any result
  but its duration differs between them. That covers every package the
  toolchain ships (`TestTheStandardLibraryPassesItsTests`) and every
  failing-test report the suite checks; a deliberately broken string
  interpolation in compiled code shows as three standard library tests
  that pass on the tree walk and fail compiled.
- **CONTRIBUTING.md** asks for a Cost section in an ADR that changes
  what a program runs, and describes the allocation record, the timing
  script, `FIIG_STRICT_SLOTS` and `-engine walk`.

### Tier 3, second part: a JSON decoder per type (2026-12-07)

fiig-bench's HTTP tier put fiig's per-request cost mostly in JSON. A body
was read twice: `readJSON` built a tree of the whole of it, then
`decodeJSON` walked the tree against the type, resolving each model
field's type in its declaring package on every field of every call
(`fieldType` builds an imports map each time), and building every
field's error path whether or not there was an error.

- **A decoder per type** (`jsoncodec.go`), built the first time a type is
  decoded and kept on the `Interp`: a model's field types are resolved
  then, once. It reads the bytes straight into Values. It handles models,
  lists, `T | None`, `int`, `string` and `bool`; any other type inside
  (a Map, an enum, a float) is read into a tree and through `decodeJSON`
  for that value only.
- **It never fails.** Input it doesn't handle, input that isn't JSON or
  doesn't fit, makes it give up, and the caller reads the whole input the
  old way, so every error, its offset and its path, is exactly the old
  one. `TestTheJSONDecoderMatchesTheTwoPassOne` checks both paths agree,
  value or error, on thirty inputs.
- `json.decode`, an HTTP request body and a stream element go through it.
  The HTTP adapter tries it where it used to read the body, so a syntax
  error is still the same 400 before any argument is bound.
- **Encoding**: a model's fields are written directly, not gathered into
  a slice of members first; a list without a closure per element; an int
  appended into the buffer; a run of plain ASCII in a string in one piece.
- `readJSON`'s strings: one with no escape is copied in one piece rather
  than a byte at a time through a builder, which the old path gains too.

`.github/perf-compare.sh` against 4558db5, eight interleaved runs:

| Workload | Before | After | Change |
|---|---|---|---|
| json (10 KB, decoded and encoded) | 48.6 MiB/s (about 152 µs) | 145.5 MiB/s (about 51 µs) | +199% |
| json allocations a run | 3,357 | 750 | -78% |
| the rest | | | no significant change |

### Where this leaves the targets (2026-12-03)

| Target | Before this ADR | Now | Met |
|---|---|---|---|
| Tier 1: `while` at 25 ns an iteration | 52 ns | 27 ns | about |
| Tier 1: `calls` at 200 ns an iteration (two calls) | 408 ns | about 300 ns | no |
| Tier 2: `while` at 10 ns | 52 ns | 27 ns | no |
| Tier 2: `bytes` at 8 ns a byte | 27 ns | 17 ns | no |
| Tier 2: `parse` at 100 MB/s | 28 to 38 MB/s | 65 MB/s | no |

Every workload is faster than it was or unchanged, and a float no longer
allocates. What is left between the closure interpreter and tier 2's
targets is not boxing or names any more: profiles of `while` put the time
in reading slots through a chain of dependent loads, one Go call per
node. Two attempts to remove calls (fusing a comparison into its
condition, and a two-leaf binding into one closure) measured no
different and were not kept. Closing the rest is the native tier (tier
4), or a register-style frame typed from the checker's types; either is
its own ADR. Open question 3, when tier 4 starts, is still the owner's.
ADR 0161 (Accepted, 2026-12-07) builds the second: lanes from the
checker's types, and closures over a typed frame. ADR 0162 (Accepted,
2026-12-13) gives records slots instead of maps, which tier 4's Go
structs would also have done.

Not built: tier 3's list forms as single Go loops (their bodies already
run compiled, so little is left), vector kernels (with the numerics
work, as §1 says), and compiling the few expressions still evaluated
outside any body (§1, tier 1, step 3).
