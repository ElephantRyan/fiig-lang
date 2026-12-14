# ADR 0162: Records Hold Their Fields in Slots

Status: Accepted (2026-12-13, by the owner, as proposed).
Date: 2026-12-08
Amends: ADR 0154 §1 (a record's representation, which tier 4 would have
changed by generating Go structs).
Related: ADR 0154 (tiers, gates, §5 Cost), ADR 0161 (typed frames), ADR
0045 (embedding flattens a model's fields), ADR 0073 §6 (a model's JSON
fields in declared order), ADR 0023 (`copy`), fiig-bench PLAN §1 (serving
allocation).

## Context

A record, a model value or an anonymous row, was a Go map from field
name to value. A map of a few fields costs about 300 bytes and two
allocations. Model construction also built a second map of the supplied
arguments and threw it away. fiig-bench's HTTP scenario measured 16 KB
allocated a request, 3.7 KB of it in records, and found garbage
collection a third of the p99 (PLAN §1). Tier 4 (models as generated Go
structs) would fix this as a side effect, but it is the owner's call and
a long way off.

Nothing a program can see depends on records being maps. A model's fields
are fixed by its declaration, and `copy` replaces fields rather than
adding them.

## Decision

### 1. A record is a shape and a slice of slots

`runtime.Record` is a pointer to a **Shape** and a `[]Value`, one slot
per name in the shape. A Shape is the type name, the model (nil for an
anonymous record) and the field names in order:

- **A model's shape** is its flattened fields in declared order
  (`ModelDecl.AllFields`, ADR 0045), so the JSON encoder's order and the
  slot order agree. All records of a model share one Shape, built on first
  use.
- **A record of no model** (a capability's row, a driver's row, an
  `HttpResponse`, untyped JSON) gets a shape from its type name and its
  field names, sorted. Records with the same names share it.
- **A nil slot** is a field the record lacks, as a missing map key was.

### 2. Nothing a program sees changes

Equality and hashing are by type name and fields, whatever the shapes,
so two records that were equal as maps still are. `String` still lists
the fields in name order. Construction, `copy`, field reads, JSON both
ways, SQL rows and config records keep every value and every fault
message.

### 3. Hot paths fill slots directly

- Model construction maps each argument to its field's slot through
  indexes precomputed on the Shape, with no map.
- JSON decoding (ADR 0154 tier 3's decoder and the tree decoder) and SQL
  row reading write each field into its slot.
- A compiled call site keeps the shape it last constructed.
- `HttpResponse`'s shape is built once, and a driver's result set builds
  one shape for all its rows.

Cold paths (tests, tooling, config reading) use `NewRecord(type, model,
map)`, which puts a map into slots.

### 4. The Go API

`Record`'s exported fields become methods: `TypeName()`, `Decl()`,
`Field(name) (Value, bool)`, `Get(name)`, `Len()`, `Each`, `Names()`,
`Fields()` (a fresh map) and `With(name, v)` (a copy). The constructors
are `NewRecord`, `RecordOf(shape, vals)`, `ShapeOf(model)` and
`ShapeNamed(type, names)`. Every user is in this repository (the
adapters, `libraries/sql`, tooling), and all of them are moved over.

## Consequences

- Records cost a 32-byte header and 16 bytes a field, in two allocations,
  instead of about 300 bytes plus a throwaway map for each one
  constructed.
- A field is read by a linear search of the shape's names, which for the
  handful of fields a model has is as fast as a map lookup. A compiled
  read could cache the slot per shape, as ADR 0161 does for locals. That
  is left for when a workload shows field reads.
- Config records are filled in place as they are read, through an
  unexported `set`, which every copy sees, as the map did.

## Results (2026-12-08, Ryzen 9 7950X, against `checker-types` 4e32e02)

`.github/perf-compare.sh`, 10 runs:

| Workload | Time | Bytes | Allocations |
|---|---|---|---|
| records | −67% (3.60 → 1.20 ms) | −91% | 50,005 → 20,005 |
| json | −11% | −43% | 729 → 628 |
| forms | −8% | = | = |
| geomean | −10% | −24% | −9% |

`while` (+6%) and `murmur2` (+4%) are reproducibly slower and build no
records. Their profiles show the same functions doing the same work, with
the same allocations, and every one of their hot functions moved 32 bytes
against a 64-byte boundary. That is code layout, not this change, and both
are inside the gate's 10%.

`compiler/adapter` `BenchmarkScoringRequest`, a whole HTTP request served
by fiig code, 5 runs:

| | Before | After |
|---|---|---|
| Time | 11.2 µs | 9.0 µs (−20%) |
| Bytes | 16,299 | 12,428 (−24%) |
| Allocations | 125 | 110 |

The allocation gate (`testdata/bench.json`) records `records` at 20,005
and `json` at 628.
