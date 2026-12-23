# Changelog

Each release's notes, newest first. A release's GitHub page shows its
section of this file. Releases before v0.1.0-alpha.4.2 have no entry.

fiig is alpha: a release may break programs. Breaking changes are batched,
so a program migrates once per release, and each is listed under
**Breaking** with what to change. `fiig fmt -w` makes the changes it can.

## v0.1.0-alpha.4.3 (unreleased)

### Added

- **A gateway can say it needs a transaction** (ADR 0163):
  `requires Database transaction`. Call it outside a
  `transaction Database { ... }` block and `fiig check` reports C9; run it
  as `fiig run`'s entry point and it faults. Outside a transaction each
  statement commits alone, so a lock taken with `SELECT ... FOR UPDATE`
  ended with its statement, silently. Marking a published gateway is a
  major version change.
- **A program writes log lines** (ADR 0159): `Log.debug`,
  `Log.info` and `Log.warn` take a string and write it to the runtime's log
  at that level, as event `program`, with the request's id. `Log` is a local
  effect like `Clock`: activities, gateways, workflows and tests call it,
  and rules, formulas and conversions stay pure (B10). A test's lines go
  nowhere (Trace G10).
- **A query key may differ from its placeholder** (ADR 0021 amended): the
  key is what the request is read by and the placeholder names the
  parameter, so `GET "/table?limit={pageSize}"` reads `?limit=` into
  `pageSize`. A key may now be a keyword; OpenAPI lists the key (Trace G9).
- **`S3.presignAt`** signs a link at a moment the caller chooses, so the
  same object's link stays the same URL and a browser's cache keeps it
  (ADR 0121, amended; Trace G6).
- **A test's `expect` compares Results**: `expect f() == Ok(value);` and
  `!=`. A `Result` is still not comparable anywhere else (ADR 0155; Trace
  G4).
- **`Database.ping()`** answers whether the database answers, as a `bool`,
  so a health check reports it down instead of faulting (ADR 0156; Trace
  G1).
- **Shared fakes**: `fake Target { ... }` in a package's `test/Fakes.fiig`
  applies to every test of the package that doesn't fake the same target
  itself, so a capability most tests should see as down, or a config they
  all need, is faked once (ADR 0157; Trace G5).
- **SQL whose shape depends on data**: a `Database` call's SQL text may
  splice a string header field of an enum, `ORDER BY ${sort.sql}`, since
  its values are constants; `fiig check -schema` prepares each text it can
  be (ADR 0158; Trace's admin sort and filter).
- **Bit operators on `int`** (ADR 0160): `&`, `|`, `^`, `~`, `<<`, `>>`
  (keeps the sign) and `>>>` (shifts in zeros), on int64's two's
  complement bits, binding tighter than comparison in Rust's order, so
  `x & mask == 0` is `(x & mask) == 0`. A shift's count outside 0 to 63 is
  a fault. `math.addWrapping`, `math.subWrapping` and `math.mulWrapping`
  wrap where `+ - *` fault, and a mask narrows them:
  `math.mulWrapping(a, b) & 0xFFFFFFFF` is a 32-bit multiply. Kafka's
  murmur2 uses them and runs about 6x faster (fiig-bench G3).
- **`fiig run -arg-file name=path`** binds a `bytes` parameter to a file's
  raw contents, or a `string` one to its UTF-8 text, instead of base64
  inside `-args`. It is repeatable and merges with `-args`; a parameter
  given by both is an error, and `-` reads stdin (fiig-bench G1).
- **`fiig run -engine compiled|walk`**, as `fiig test` has, so a program's
  run can be timed on the tree walk as well as compiled code (ADR 0154 §3,
  amended; fiig-bench G2).

### Fixed

- **`fiig serve`'s p99 latency is half what it was**: it runs Go's
  garbage collector at `GOGC=1600` unless `GOGC` or `GOMEMLIMIT` is set
  (ADR 0154, amended), and writes log lines in batches every 50 ms, with
  an error or a fault written at once (ADR 0150, amended). In fiig-bench's
  HTTP scenario: 28k to 43k requests a second, and a p99 of 13.4 ms to
  6.7 ms, 6x the p50 as Go's own servers are (fiig-bench G6).
- **`fiig serve` allocates less per request**: a model's flattened fields
  are built once, not on every JSON decode, and a request's log line is
  not built when the log level drops it. In fiig-bench's HTTP scenario
  that is 7% more requests a second, 22% more with `FIIG_LOG_LEVEL=warn`
  (fiig-bench G6, in part).
- **A bare name that a folder package declares says its qualified one**:
  `fiig serve . scoringApi` and `fiig run . rate` now end with `name it
  scoring.scoringApi` (ADR 0105), and getting-started's adapter comment
  shows `ratings.ratingsApi`, the form that works (fiig-bench G5).
- **A program can't call a database driver** (Q5, ADR 0082 §3 amended).
  Q1 keeps SQL text a literal for `Database`, but a driver such as
  `com.degeneratedevelopment.postgres`'s `Postgres` takes its SQL as a
  plain `string`, so `Postgres.execute(on, "... ${name}", values)` built a
  query from a value and passed `fiig check`. Only the runtime's
  connection pool calls a driver; a program uses `Database`.
- **A dependency on a bundled package's old name says its new one**:
  `fiig.postgres` is now `com.degeneratedevelopment.postgres`, and likewise
  `kafka`, `redis` and `s3` (ADR 0152; Trace G2).
- **A test that reads an unfaked optional config says how to read None**:
  `fake C { field: None; }`, or a line `NAME=` in the `-env-file` (Trace G6).
- **A pattern that names something it can never match is an error**: a
  pattern names `Ok`, `Err`, or an enum's variant, but `Loan(_, _)` naming a
  model, `Level.Middle` naming a variant `Level` lacks, or `Some(x)` passed
  `fiig check` and then never matched (Trace G7). A model is bound whole
  with a name and its fields read: `expect lent.loan is loan;` then
  `loan.holder`.
- **A fake reaches its package's code through a sibling package**: a test
  whose call goes into another package of the module and back into its own
  (`items.createItem` calling `search.sync`) now has its fakes, shared or
  its own, stand in for its own package's configs and groups. The checker
  called such a fake unreached (T5), and the run read the real config
  (Trace G8).
- **P4 says how to reach another package's gateway**: put it in a
  capability group and call it as `Group.op(...)`, and that inside a
  `transaction` block it joins the caller's transaction. A transaction
  could always span two packages this way; the message didn't say so
  (Trace G3).

### Faster

- **JSON decodes in one pass and encodes with less copying** (ADR 0154
  tier 3; fiig-bench PLAN step 3). `json.decode`, an HTTP request body and
  a stream element read the bytes straight into the declared type, through
  a decoder built once per type, rather than into a tree that's then walked;
  a model's fields are written without building a list of them first. On
  the benchmark's 10 KB order, decoding and encoding take a third of the
  time they did (about 152 µs to 51 µs) with 78% fewer allocations. Every
  value and every error is what it was: anything the new decoder doesn't
  handle is read the old way.
- **`fiig serve` collects garbage at `GOGC=1600`**, up from 400 (ADR 0154,
  amended again). With the faster decoder, collections were still a third
  of the p99: in fiig-bench's HTTP scenario it goes from 5.3 ms to 3.9 ms,
  with 7% more requests a second, for a heap of about 50 MB where it was
  15. `GOGC` or `GOMEMLIMIT` set by the operator still decides.
- **Ints, floats and bools run unboxed, in code typed by the checker**
  (ADR 0161 steps 2 and 3). A local the checker knows is an `int`, a
  `float` or a `bool` lives in the call's frame as a raw number, and
  arithmetic and comparisons on them run in closures that know their
  types rather than asking each value what it holds. A loop checks for
  cancellation by reading a flag rather than its context, still on every
  iteration. On the benchmark workloads: a `while` iteration from 28 ns
  to 14 (from 45 ns to 16 when the call has a deadline, as a request's
  does), reading bytes from 18 to 9 ns each, float arithmetic a third
  faster, and murmur2 a quarter faster with 56% fewer allocations. A call passes such a number
  to the function it calls, and gets one back, without boxing it, so a
  call-heavy loop allocates 46% less and runs 9% faster. No workload is
  slower or allocates more. Nothing in a program changes.
  The old code that worked out at run time whether a local held a number
  is gone, and with it a sixth of every local's slot.
- **A record holds its fields in slots, not a map** (ADR 0162). A model's
  values share one list of field names and keep only their values, and
  constructing one no longer builds a map of its arguments. Building and
  reading records is three times as fast with a tenth of the memory, JSON
  is 11% faster, and an HTTP request served by fiig code takes 20% less
  time and 24% less memory (16.3 KB to 12.4 KB). Nothing in a program
  changes. In Go, `runtime.Record`'s fields are now methods (`TypeName()`,
  `Field`, `Get`, `With`, …), and a record is built with `NewRecord`.
- **Drivers written in fiig allocate less** (fiig-bench G7). `Socket.read`
  reads into one buffer per connection and returns a copy of what arrived,
  where it made and kept a 64 KB buffer every read; an enum variant is
  built without maps of its arguments; and a call into a formulas group
  finds its member once rather than on every call. A Postgres query
  allocates a third as much (one row, 103 KB to 36 KB) and runs 25 to 30%
  faster; served under load, fiig-bench's database scenario answers 12 to
  15% more requests. Nothing in a program changes.
- **A call reuses its frame** (fiig-bench G7). A compiled body's frame,
  which holds its locals and first arguments, goes back to the body when
  the call returns, and the next call takes it; only the call's small
  context layer is new each time, since Go code a call hands its context
  to may keep it. Calls run 14% faster, enum-building 24% and murmur2 17%,
  each allocating 68 to 79% fewer bytes; a Postgres query allocates about
  half as much again (one row 35 to 19 KB, 20 rows 174 to 91 KB) and a
  20-row one runs 23% faster. Nothing in a program changes.
- **Built-in method calls and query rows allocate less** (fiig-bench G7).
  A built-in method such as `data.slice(a, b)` takes room for its
  arguments from a pool rather than a new slice each call, and a query
  matches its rows' columns to the model once per result, not once a row.
  murmur2 runs 6% faster with half the allocations; a Postgres query
  allocates 16 to 27% fewer objects, and a 20-row one runs about 7%
  faster. Nothing in a program changes.
- **A rule, formula or conversion call allocates nothing for its context.**
  Such a call touches no capability, so no Go code it reaches can keep its
  context, and the context layer lives in its reused frame. Call-heavy code
  allocates half as much and runs 12% faster, murmur2 4% and parsing 4%
  faster; a 20-row Postgres query allocates 8% fewer objects and 15% fewer
  bytes and runs 5% faster. Nothing in a program changes.
- **Calls into a formulas group or an imported enum find their target
  once per call site**, not by name on every call, and a query row's
  column that is already the field's type is kept rather than copied. A
  20-row Postgres query runs 5% faster with 5% fewer allocations. Nothing
  in a program changes.

## v0.1.0-alpha.4.2.1 (2026-12-03)

### Fixed

- **`fiig check` no longer panics** when a file imports its own package's
  formulas group and another package's capability group, and reads a field
  of a row that capability returns. The checker looked for the row's
  package among the file's groups, and an own-package group has none.
  (Hearsay G78)

## v0.1.0-alpha.4.2 (2026-12-03)

### Breaking

- **Old statement forms are errors** (ADR 0142 step 2). The forms step 1
  accepted with a rewrite (no `;`, `and`/`or`/`not`, `if` without
  parentheses) no longer parse.
- **A declaration's name is cased by its kind** (ADR 0051 §2.3, N1). `model`
  and `enum` names start uppercase; `rule`, `conversion`, `activity`,
  `gateway`, `workflow` and private helper names start lowercase.
- **The drivers are bundled packages** (ADR 0152). Rename the dependency
  and every `use`: `fiig.postgres` is `com.degeneratedevelopment.postgres`,
  and likewise `kafka`, `redis` and `s3`. Call sites don't change.
- **Formulas and rules fail with their own types** (ADR 0151). A formula
  may not fail with an error type a rule in its package fails with (K6),
  and a rule fails with a type it declares, not a primitive (F3).
- **Standard library helpers moved into groups** (ADR 0151). Add the
  group's `use` and call through it:

  | Was | Is |
  |---|---|
  | `use fiig.http;` `http.formEncode(...)`, and `pathSegment`, `isToken`, `headerValue` | `use fiig.http.syntax;` `syntax.formEncode(...)` |
  | `use fiig.time;` `time.formatIso(...)`, and `formatBasic`, `formatHttp`, `formatRfc5322`, `parseIso`, `toDateTime`, `toMillis`, `weekday` | `use fiig.time.calendar;` `calendar.formatIso(...)` |
  | `time.zeroPad` | private; no replacement |

  The protocol code of `fiig.http`, `fiig.smtp` and the drivers moved into
  groups too (ADR 0151's table). A program that called one of those
  helpers directly names its group the same way.
- **A Result bound to a name nothing reads is F1.** Read it, propagate it
  with `?`, or `match` on it.
- **A `serve` block can't name a cli adapter** (O1). fiig doesn't run cli
  adapters yet; `fiig run` runs the workflow a command names.
- **`TransactionalProvider.Begin` takes `TxOptions`** (ADR 0119), for Go
  code that implements or fakes one.
- **`fiig.stream.Delivery` has `key` and `headers`** (ADR 0118), for code
  that builds one by hand, such as a test fake.
- **Commands check the lockfile instead of rewriting it** (ADR 0153). A
  dependency whose version or contents differ from `fiig.lock.json` stops
  the load until `fiig lock <dir>` accepts it. Run `fiig lock` once after
  upgrading; it also records `source` relative to the package and drops
  `"toolchain": "dev"`.

### Added

- **Savepoints and read-only transactions** (ADR 0119):
  `savepoint f(...)` undoes one call's writes when it returns `Err`, and
  `transaction Database readOnly { ... }` refuses writes (C6, C7, C8).
- **Stream routes bind a record's key and headers** (ADR 0118):
  `traceId: string | None from header "trace-id"`, `orderKey: string from
  key` (I11).
- **Public-key signatures and `fiig.jwt`** (ADR 0146), and database
  sessions that connect only to write.
- **An application's concurrency default and maximum** (ADR 0149).
- **JSON logs** (ADR 0150): `-log-format json`, `FIIG_LOG_LEVEL`, and HTTP
  fields named as OpenTelemetry names them.
- **A formula may return a `Result`** (ADR 0151), and a `formulas` group may
  keep private helpers.
- **`fiig catalog`** reads the packages built into the toolchain.
- **`fiig lock`** resolves a program's dependencies and writes its
  lockfile (ADR 0153).
- **`fiig test -engine walk`** runs tests on the tree-walking interpreter,
  to compare with the compiled one (ADR 0154 §3).
- **A test can ask where an imported package's setting comes from**:
  `Settings.source("abs.url")` in a test names a setting a package it
  imports reads (ADR 0140 §4, Hearsay G72).

### Faster

Programs run on compiled closures with slot-addressed locals, and floats
are no longer boxed (ADR 0154, tiers 1 to 3 in part). Nothing in a
program changes. On the benchmark workloads: a `while` iteration from
52 ns to 27 ns, float arithmetic from 73 ns to 26 ns with no allocation,
parsing Postgres rows from about 30 to 65 MB/s, and reading bytes from
27 to 17 ns each. CI fails a change that allocates more on any workload,
and times each push and pull request against the commit before it.

### Bundled packages

All four are new paths at `1.0.0`: `com.degeneratedevelopment.postgres`,
`.kafka`, `.redis` and `.s3`. Kafka and Redis deliveries now carry a
record's key and headers.

### Fixed

- A lockfile no longer depends on the directory `fiig check` ran from.
- An app with a cli adapter passed `fiig check` and then failed at
  `fiig serve`; it now fails at check.
- A float can't be a stream key.
- A fake's gateway can call its test file's `private` helpers. They passed
  `fiig check` and then failed in `fiig test` (Hearsay G73).
- A run reads its own setting saves (ADR 0140 §3): a request that saves a
  setting and then reads it gets the new value, as `fiig test` already
  did. A test is now one run, like a request (Hearsay G75).
- Hovering in the editor shows the type of an expression that takes it
  from where it's used: `[]` and `[:]`, `Ok(...)` and `Err(...)`, a number
  where it lands (`24 * 60` in a decimal is a decimal), and a `match`
  used as a value. The checker now records every value expression's type,
  which a compiler to typed code needs (ADR 0154; fiig-bench PLAN step 3a).
