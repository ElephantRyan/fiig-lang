# ADR 0157: Shared Fakes

Status: Accepted (2026-12-03, by the owner). Implemented 2026-12-03 on alpha.4.3.
A fake, shared or a test's own, also stands in for its target when the test
reaches it through a sibling package that calls back into the test's own
(Trace G8, 2026-12-04).
Date: 2026-12-03
Amends: ADR 0091 §4 (a fake is a test's own), ADR 0102 §3 (a test file
mirrors a source file).
Answers: Trace GAPS G5.

## Context

A fake belongs to one test (ADR 0091 §4). When Trace's item workflows
started indexing into search after each write, every one of ~30 tests that
writes an item reached the search gateway: first its config (`this test
reads SearchConfig.key, which it doesn't fake`), then `Socket`. Faking it
meant editing every one of those tests. Trace's workaround points search
at `http://127.0.0.1:1` through `-env-file` and `-caps`, so plain `fiig
test .` now fails 16 tests.

What those tests want to say is once, for the package: "search is down
here, unless a test says otherwise".

## Decision

1. **A package's shared fakes live in its `Fakes.fiig`**, in the package's
   test folder (`test/Fakes.fiig` for the module's root package and
   `test/scenarios/`, `test/items/Fakes.fiig` for `src/items/`, and
   `tests/Fakes.fiig` for a package with no manifest). It holds only
   `fake Target { ... }` blocks, written exactly as a test's are. It
   mirrors no source file (ADR 0102 §3).
2. **Each applies to every test of the package** that doesn't fake the
   same target itself. A test's own fake replaces the shared one whole,
   not field by field or operation by operation, so a test reads one fake
   per target.
3. **It is resolved and runs in its own file**: its target and the code
   in its operations use `Fakes.fiig`'s own `use` lines, so a test's file
   needn't import what the shared fake names.
4. **Checks.** A shared fake is checked once, in `Fakes.fiig`, as a test's
   own fake is (T4, T7). Two shared fakes of one target is T4. A shared
   fake anywhere else, or a test in `Fakes.fiig`, is T2. A shared fake a
   test doesn't reach isn't T5 for that test, since it serves every test;
   a test that reaches an operation a shared fake lacks is T6, reported at
   the test. `calls(Target.op)` counts a shared fake's calls, per test.

```fiig
// test/items/Fakes.fiig: search is down in every items test.
fake SearchConfig {
    url: "http://search.invalid";
    key: "test";
}

fake search.SearchApi {
    gateway index(workspaceId: string) -> Result<None, SearchError> {
        return Err(SearchError.Unreachable(reason: "down in tests"));
    }
}
```

## Alternatives considered

- **A capability a test isn't given is unreachable, not missing**
  (Trace's second suggestion). It would turn `Socket` into a refusal
  without a fake, but not config, which a test still reads first, and it
  makes a test that forgot a fake pass quietly.
- **Shared fakes in any test file.** Then a reader of a test can't tell
  where a fake it doesn't see came from. One file per package is the one
  place to look, as pytest's `conftest.py` is.
- **Merging a test's fake into the shared one.** Fewer lines in the test,
  but a reader would combine two fakes in their head to know what runs.
- **Precedent.** pytest's `conftest.py` fixtures (autouse) and Go's
  package-level test helpers are shared per directory; JUnit's
  `@BeforeEach` in a base class, per class hierarchy, which fiig has none
  of.

## Consequences

- `syntax.File.Fakes`, `TestDecl.Shared`; the parser takes a top-level
  `fake` before a file's first declaration, and `fiig fmt` keeps it.
- `checker.ShareFakes`, run by every package check, so `fiig test` runs on
  the same trees; the runtime installs a test's shared fakes after its
  own, in their file's scope.
- `layout`: a test folder's `Fakes.fiig` belongs to its package.
- `TestSharedFakes`, `TestFormatKeepsSharedFakes`,
  `TestASharedFakeAppliesToEveryTest` (both engines).
