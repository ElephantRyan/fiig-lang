# ADR 0163: A Gateway That Needs a Transaction

Status: Accepted (2026-12-22, by the owner; open questions settled as
recommended: the keyword is `transaction`, a helper's call is reported,
the SQL hint is left for later). Implemented 2026-12-22 on alpha.4.3; see
Implementation notes.
Date: 2026-12-19
Amends: `grammar.md` (`gateway-decl` gains an optional `transaction`
after its capability), `bug-classes.md` (adds C9).
Related: fiig-lang.md §3.8 (transactions), ADR 0014 (`idempotent`), ADR
0015 (implicit transaction binding), ADR 0084 (a call outside a
transaction borrows a pooled connection), ADR 0088 (isolation and retry),
ADR 0107 (workflows call activities, not gateways), ADR 0119 (savepoints
and `readOnly`).

## Context

A pattern from a Python service: the repository takes an organisation's
calendar lock, then calls a pure decision passed in by the endpoint, then
writes. The decision stays out of the repository, but runs while the lock
is held.

fiig already writes this, and `fiig check` accepts it:

```fiig
activity createForecast(request: ForecastRequest) -> Result<Forecast, ForecastError> {
    transaction Database {
        calendar = lockCalendar(request.orgId)?;          // SELECT ... FOR UPDATE
        forecast = resolveForecast(calendar, request)?;   // rule: pure
        return Ok(insertForecast(forecast));
    }
}
```

A rule has no capability, so C1, C4 and C5 don't touch it, and an `Err`
from it rolls the transaction back, which releases the lock. The getting-
started example already calls `checkRating` inside `transaction Database`.

What fiig can't say is that `lockCalendar` is only correct inside a
transaction. Outside one, each `Database` call borrows a connection from
the pool and hands it back when the statement ends (ADR 0084), so the
row lock taken by `SELECT ... FOR UPDATE` is released at once. This
compiles and runs:

```fiig
activity createForecastUnlocked(request: ForecastRequest) -> Result<Forecast, ForecastError> {
    calendar = lockCalendar(request.orgId)?;              // lock held for no time
    forecast = resolveForecast(calendar, request)?;
    return Ok(insertForecast(forecast));
}
```

Nothing faults. Two requests can both read the calendar, both decide, and
both write: the race the lock was there to stop. The same holds for
`pg_advisory_xact_lock`, `SET LOCAL`, temporary tables `ON COMMIT DROP`,
and any read whose answer a later write in the same transaction relies
on.

### How other systems handle it

- **Spring** `@Transactional(propagation = MANDATORY)` and **EJB**
  `TransactionAttributeType.MANDATORY`: a method marked so throws at run
  time if no transaction is active. The marker is on the callee, as here,
  but the failure is found only when that path runs.
- **Django** raises `TransactionManagementError` when a
  `select_for_update()` query is evaluated in autocommit mode: the
  framework knows this query is meaningless without a transaction and
  refuses it, at run time.
- **PostgreSQL** refuses `LOCK TABLE` outside a transaction block, but
  accepts `SELECT ... FOR UPDATE` and `pg_advisory_xact_lock` and releases
  them at the statement's end, without a warning.
- **Rust's sqlx and Diesel**: a function that must run in a transaction
  takes `&mut Transaction<'_, Postgres>` rather than a pool, so the type
  checker refuses a call that has none. That is a compile-time check, but
  it needs a handle passed around, which ADR 0015 removed from fiig.
- **Rails** `lock` and `with_lock`: `Model.lock.find(id)` outside a
  transaction takes the lock and drops it at once. This is the failure
  this ADR is about, and a known Rails pitfall.

fiig can do what sqlx does without the handle. Every call to a gateway
is lexically in an activity or a test: a gateway may not call a gateway
(B3), a workflow may not call one (ADR 0107), and adapters call only
workflows. Whether a call is inside a `transaction` block is already
known where it is made, which is how C1, C4 and C8 are checked.

## Decision

### 1. `transaction` after the capability

```ebnf
gateway-decl ::= 'gateway' identifier params '->' type 'requires' identifier [ 'transaction' ] [ 'idempotent' ] block
```

```fiig
gateway lockCalendar(orgId: string) -> Result<Calendar, ForecastError> requires Database transaction {
    row: Calendar | None = Database.queryOne(
        "SELECT org_id, weeks, open_week FROM calendars WHERE org_id = ? FOR UPDATE",
        orgId
    );
    return match (row) {
        found -> Ok(found),
        None -> Err(ForecastError.NoCalendar(orgId))
    }
}
```

It reads as "requires a Database transaction". `transaction` is already a
keyword, so this adds no word to the language. It comes before
`idempotent`, the order a reader asks the questions in: what does it
touch, how, and can it be retried.

### 2. C9: called outside a transaction of its capability

The checker reports C9 for a call to a gateway marked `transaction`
that is not lexically inside a `transaction` block:

```
error: [C9] lockCalendar requires a Database transaction; call it inside `transaction Database { ... }` (ADR 0163)
```

Inside a block of a different capability, C4 already reports the call,
so C9 needs no second case. A `savepoint` call inside a transaction
block is inside it. A `readOnly` block is a transaction, so a marked
gateway that only reads may be called in one; C8 still applies to
writes.

The rule is the same in activities and tests. A test of a marked
gateway wraps its call, which `fiig check` accepts today:

```fiig
test lockedReadInATransaction {
    transaction Database {
        expect lockCalendar("org1") is Err(_);
    }
}
```

### 3. The same fault at run time

`fiig run` accepts a gateway as its entry point
(`fiig run . forecasts.lockCalendar`), and no checker sees that call. The
interpreter faults when a marked gateway starts with no transaction
active on its capability, with C9's message. Every call the checker sees
passes this check by construction, so the fault only fires for an entry
point, or for Go code calling the Interp directly.

### 4. What it doesn't do

It makes each marked gateway run in some transaction, not in the same
one as another gateway. An activity can still write
`transaction Database { insertForecast(f); }` without taking the lock
first. Making a lock unskippable needs fiig to say "these gateways are
called only together, in this order", which is a separate and larger
design. This ADR closes the quiet case: a lock that compiles, runs, and
does nothing.

## Cost

(ADR 0154 §5)

- **Checker:** one flag test per gateway call, next to C4's existing test
  of `activeTransaction`.
- **Run time:** one test per call of a marked gateway, of state the call
  already reads to join the transaction (ADR 0015). Unmarked gateways pay
  nothing.
- **Per element, §2:** nothing.

## Consequences

- Additive. No existing program changes meaning, and nothing has to be
  migrated, so this can land in any release (owner's heavy-releases
  rule covers breaking changes only).
- A library's gateway carries the marker in its signature, so an activity
  in another package is checked the same way.
- The marker is the author's claim. fiig does not read a gateway's SQL to
  decide it needs one (see Alternatives).

## Alternatives considered

- **Detect it from the SQL.** Report a gateway whose query text holds
  `FOR UPDATE`, `FOR SHARE`, `pg_advisory_xact_lock` or `SET LOCAL` and is
  called outside a transaction. That needs no marker, but it guesses
  from text, misses the read-then-write case (where nothing in the SQL
  says it needs a transaction), and is specific to each dialect. Without
  severity levels (ADR 0051) it would have to be an error, which a guess
  shouldn't be. It could later fill in a hint on the C9 message ("this
  query locks; did you mean `requires Database transaction`?") once the
  marker exists.
- **A new word: `inTransaction`, `transactional`, `mandatory`.**
  `inTransaction` reads well but adds a word. `transactional` reads as
  "opens a transaction", which is what Spring's `@Transactional` does by
  default, the opposite meaning. `mandatory` is Spring's term and means
  nothing without that background.
- **Run time only, as Spring and Django do.** It finds the mistake only
  on the path that runs, and fiig can see every call site statically.
- **A gateway that opens its own transaction.** It would hold the lock,
  but a gateway can't call the gateways that do the reading and writing
  (B3). It could do it all in one gateway body; that already compiles
  today, and still releases the lock when called outside a block.

## Open questions

1. **The keyword.** `transaction` (proposed) or `inTransaction`.
2. **Private helpers.** A helper of an activity's file is checked
   apart from where it is called. If it calls a marked gateway and is
   itself only called inside a transaction block, C9 would report it
   anyway. Proposed: report it, and the call moves into the block; the
   checker's existing transaction rules (C4, C8) should be checked for the
   same case when this is built.
3. **The hint from Alternatives**, whether to add it with this ADR or
   later.

## Implementation notes (2026-12-22)

- `GatewayDecl.Transaction`, parsed after the capability (not in a fake's
  optional `requires`). `fiig fmt` prints it with the capability, the LSP
  hover shows it, and a registry card carries it: `fiig catalog diff`
  calls marking a gateway Major (callers outside a block stop checking) and
  unmarking it Minor.
- C9 sits in `checkTransactionForGateway`, beside C4, so a call by bare
  name, by an import alias and into a capability group are all checked.
  Inside a marked gateway nothing is reported, since B3 already refuses
  its gateway calls.
- §3's fault is in `Interp.Call`, before the call starts, so the compiled
  call path is untouched.
- Open question 3, the SQL hint: C9 fires on gateways already marked, so
  a hint that a gateway's query locks has no diagnostic to ride on. It
  would need a check of its own on unmarked gateways, which Alternatives
  turned down. Not built.
