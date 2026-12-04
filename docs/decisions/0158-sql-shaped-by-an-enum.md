# ADR 0158: SQL Shaped by an Enum

Status: Accepted (2026-12-03, by the owner). Implemented 2026-12-03 on alpha.4.3.
Date: 2026-12-03
Answers: ADR 0082 open question 1; improvement idea C2; Trace's
anticipated admin sort and filter (M8).
Amends: ADR 0082 §3 (Q1).
Related: ADR 0046 §4 (enum headers, constant values), ADR 0131
(`fiig check -schema`).

## Context

Q1 keeps every `Database` call's SQL text a literal, so no value reaches
it: values are bound to placeholders. That leaves no way to write a query
whose shape the user picks, a table sorted by the column they clicked. A
placeholder binds a value, not an identifier (`ORDER BY ?` sorts by a
constant), so the column can't be bound either. Today a program writes one
gateway per sort order.

An enum with a header already holds a fixed table of constants (ADR 0046
§4a): every value its header fields take is a literal in the source.

## Decision

1. **Q1 admits `${x.field}` in SQL text** when `x`'s type is an enum with a
   header and `field` is one of its `string` fields. Anything else spliced
   is still Q1.

   ```fiig
   enum ItemSort(sql: string) {
       ByName(sql: "lower(i.name), i.id"),
       Newest(sql: "i.created_at DESC, i.id")
   }

   gateway listItems(workspaceId: string, sort: ItemSort) -> List<ItemSummary>
           requires Database {
       return Database.queryMany(
           "SELECT i.id, i.name FROM item i WHERE i.workspace_id = ? ORDER BY ${sort.sql}",
           workspaceId
       );
   }
   ```

2. **Why it is safe.** A value of an enum type is one of its variants,
   however it was made (from JSON, a route's text form, `ItemSort(code:
   raw)`), and each variant's header values are constants written in the
   source. So the query is one of a fixed set of texts, all of them in the
   program, and no value a user sends reaches it. The splice is the
   variant's text, not an escaped value.
3. **`fiig check -schema` prepares every text** the call can be, one per
   combination of the variants it splices, up to 64; a typo in one
   variant's SQL is found like any other (Q4).
4. **Values are still bound.** The splice chooses SQL; `?` still carries
   every value.

## Alternatives considered

- **A separately named unsafe operation**, Prisma's `$queryRawUnsafe`.
  Rejected: it reopens the hole Q1 closes, and a name is only a warning.
- **The enum's own text form** (`${sort}`, ADR 0080). Rejected: the text
  form is what JSON and routes read, so the column name would leak into
  the API, and renaming a column would break clients.
- **A query builder.** A second way to write SQL, for one case.
- **Precedent.** Ecto's `order_by: ^field` takes an atom the program
  validated against a list; jOOQ sorts by a `Field` object, not a string;
  Google's `TrustedSqlString` and Go's `safesql` admit only text built from
  compile-time constants, which is this rule's shape.

## Consequences

- `CallExpr.SQLTexts`, set by the checker; `schemacheck.Queries` reads it.
- `TestSQLSplicesAnEnumsHeaderField`, `TestASplicedEnumFieldIsTheVariantsText`
  (both engines), `TestEachTextAnEnumSpliceMakesIsPrepared`.
- The checker's untyped `Database` call path now records on the call
  itself, not a copy, which had dropped the record.
