# Getting started

This builds and runs `examples/getting-started`, a small ratings service:
a model, a validation rule, two SQLite gateways, a migration, and an HTTP
adapter. You need the `fiig` binary and nothing else; SQLite is built in.

A program is a module: `fiig.pkg.json` at its root, its code in `src/`, and
its tests in `test/`, where each test file sits at the same path as the
file it tests (ADRs 0102, 0105). Each file holds one declaration and is
named after it: `rule createValidRating` is `src/ratings/CreateValidRating.fiig`
(ADR 0104). An application keeps its code in folders, one per domain, and
each folder under `src/` is a package of its own (ADR 0108); this example
is one domain, `ratings`.

## 1. Install

Download the archive for your platform from the release page, unpack it,
and put `fiig` (`fiig.exe` on Windows) on your `PATH`. Check it:

```
fiig version
```

The archive includes this guide's example under `examples/getting-started`.
To build from source instead, with Go 1.26:

```
cd cmd/fiig
go build -o fiig .
```

## 2. Check the program

```
cd examples/getting-started
fiig check .
```

No output means every file type-checks. `fiig` refuses to run or serve a
program that doesn't.

## 3. Rate something

`caps.json` connects the `Database` capability to a SQLite file,
`ratings.db`, created on first use. The table is
`migrations/0001_create_ratings.sql`: `fiig run` and `fiig serve` apply a
migration the first time they start, and record it in the database's
`fiig_migrations` table (ADR 0096). To change the schema later, add
`0002_...sql`; a migration that has run is never edited.

```
fiig run -caps caps.json -args '{"input": {"item": "dune", "score": 9, "note": "great"}}' . ratings.rate
fiig run -caps caps.json -args '{"item": "dune"}' . ratings.readRating
```

The last command prints `Ok(Rating{item: dune, note: great, score: 9})`. A
score of 11 comes back as `Err(RatingError.Invalid(score, must be from 1
to 10))`, a value the program handles, not an exception.

On Windows PowerShell, quote the JSON with single quotes and double every
inner double quote, or put the arguments in a variable.

Arguments can also come from a file, `-args-file args.json`, or from stdin,
`-args-file -`. Use one of these for a password or a token, so it isn't on
the command line where `ps` and shell history can see it.

A `bytes` or `string` parameter can take a file's raw contents instead,
`-arg-file data=rows.bin`, so a binary input doesn't become base64 inside
the JSON. It is repeatable, mixes with `-args`, and `-` reads stdin.

## 4. Serve it over HTTP

```
fiig serve -caps caps.json . ratings.ratingsApi
```

From another terminal:

```
curl -X POST localhost:8080/ratings -H 'Content-Type: application/json' -d '{"item": "hyperion", "score": 8, "note": "dense"}'
curl localhost:8080/ratings/hyperion
curl localhost:8080/ratings/nope
```

The first two return the rating with status 200; the last returns `"no
rating for nope"` with status 404, the mapping written in
`src/ratings/RatingsApi.fiig`. The route declares `consumes
"application/json"`, so a POST without that `Content-Type` is a 415.

## 5. See an error

In `src/ratings/RecordRating.fiig`, delete the `?` after
`createValidRating(input)`, then check again:

```
fiig check .
```

```
src/ratings/RecordRating.fiig:4:26: [A1] type mismatch: got Result<Rating, RatingError>, expected Rating
```

`createValidRating` can fail, and the program no longer says what happens
when it does, so it doesn't compile. Every diagnostic carries a bug-class
code; `docs/specification/bug-classes.md` lists them, and
`examples/invalid-programs` holds a program for each. Put the `?` back.

## 6. Test it

`test/` holds tests written in fiig. `test/ratings/FindRating.fiig` tests
`src/ratings/FindRating.fiig`, and a file holds as many tests as it needs.
`test/scenarios/` is for a test that checks more than one entry point.
Each test gets its own in-memory database with the migrations applied, so
the gateways run their real SQL:

```
fiig test -v .
```

```
ok   ratingAboveTenIsRefused (test/ratings/CreateValidRating.fiig:2)
ok   badBatchStoresNothing (test/ratings/FindRating.fiig:3)
ok   savedRatingIsFound (test/ratings/FindRating.fiig:15)
ok   rateThenRead (test/scenarios/RateThenRead.fiig:3)
4 passed, 0 failed
```

`expect found == ...` checks a value; `expect result is Err(problem)`
checks a shape and binds what's inside. Change `"great"` to `"grand"` in
`test/ratings/FindRating.fiig` and run it again to see a failure
with both sides printed. ADR 0091 has the rest, including `fake` blocks
that stand in for a capability.

## Next

- `docs/specification/tour.md`: the language in one pass.
- `docs/deploying.md`: running a program as a service or a container.
- `docs/modular-monolith.md`: several domains in one application.
- `docs/known-limitations.md`: what this alpha does not do yet.
