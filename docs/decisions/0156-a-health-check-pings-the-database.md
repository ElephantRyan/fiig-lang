# ADR 0156: A Health Check Pings the Database

Status: Accepted (2026-12-03, by the owner). Implemented 2026-12-03 on alpha.4.3.
Date: 2026-12-03
Amends: ADR 0082 §1 (Database's operations), ADR 0087 §2 (a lost
connection is a fault).
Answers: Trace GAPS G1.
Related: ADR 0150 (structured logs).

## Context

Trace's `GET /health` reports each dependency: `{"search": "up",
"storage": "down", ...}`. It can't report the database. A `Database`
call faults when the connection is lost (only conflicts are values, ADR
0087 §2), and a fault ends the request, so with Postgres stopped the
health check is a bare 500 that says nothing about search or storage
either.

ADR 0087 kept a lost connection a fault for a reason that still holds:
a program in the middle of its work has nothing to decide about it, and
the request should fail. A health check is the one caller whose whole job
is to ask.

## Decision

1. **`Database.ping() -> bool`.** It takes nothing and answers whether the
   database answers `SELECT 1`, on the call's transaction's connection
   inside a `transaction Database { }`, else as any call would reach it.
2. **Every way it can fail to answer is `false`**: refused, timed out,
   the pool's deadline, an aborted transaction. The reason is logged as a
   warning (`fiig: Database.ping: ...`, ADR 0150), since the program gets
   only a bool and an operator needs the why.
3. **A database nothing provides is still a fault.** That is the host's
   configuration, not the database's state, and a test that reaches
   `Database` unprovided says so as it does today.
4. **It is an ordinary `Database` call otherwise**: a gateway that
   `requires Database` makes it (B10, P7), and it binds nothing (Q1 and Q2
   have nothing to check). The runtime makes it from the provider's own
   `execute`, so every provider, the SQLite one and the drivers written in
   fiig, has it with no change.

```fiig
gateway databaseUp() -> bool requires Database {
    return Database.ping();
}
```

## Alternatives considered

- **`DatabaseConflict.Unavailable`, opted into by context.** Rejected: a
  lost connection isn't a conflict, the name would say otherwise, and a
  new variant breaks every exhaustive `match` on the enum (A9) for a case
  only health checks want.
- **`Result<None, DatabaseDown>`.** It carries the reason, but a health
  check's answer is up or down, and the reason belongs in the log, where
  an operator reads it, not in a response a load balancer reads.
- **Precedent.** Go's `database/sql` has `DB.PingContext`, JDBC has
  `Connection.isValid(timeout)`, and Spring Boot's database health
  indicator runs a validation query: each is a separate operation for
  asking, not a change to how a failed query behaves.

## Consequences

- `types.DatabaseOps` has `ping`; the checker refuses arguments to it.
- `compiler/runtime/ping.go`; `TestPingAnswersWhetherTheDatabaseAnswers`
  (both engines) and two cases in `TestDatabaseMisuse`.
- `known-limitations.md` names it under "Only conflicts are values".
