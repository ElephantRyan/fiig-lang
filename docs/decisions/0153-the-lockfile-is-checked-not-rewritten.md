# ADR 0153: The Lockfile Is Checked, Not Rewritten

Status: Accepted (2026-12-03, by the owner). Implemented 2026-12-03.
Date: 2026-12-02
Amends: ADR 0033 §4 (the lockfile is written fresh on every run), ADR 0138
§2 (what the `toolchain` field pins).
Answers: enterprise audit EA-01 (second half); Hearsay GAPS G76.
Related: ADR 0032 (versions), ADR 0037 (package sources, no fetch).

## Context

`fiig.lock.json` records each dependency's version and a sha256 of its
source (ADR 0033 §4). Every command that loads a program writes it again,
and nothing reads it back. So it records whatever was there last, and
checks nothing:

- **A changed dependency goes unnoticed.** A library's checkout moves
  (a `git pull`, an edit in a shared workspace) and the next `fiig check`
  quietly records the new hash. The enterprise audit found 23 entries
  across 11 example lockfiles that no longer matched their packages: the
  syntax sweeps changed `shop-kernel` and others, and nothing noticed.
- **Two toolchains fight over it** (G76). A release writes `"toolchain":
  "v0.1.0-alpha.3"`, a local build writes `"dev"`, and the file shows as
  changed whenever both touch a checkout.

It looks like a supply-chain control and isn't one. Today every
dependency comes from a directory on disk (ADR 0037 has no fetch), so the
risk is less a hostile registry than a dependency changing under a program
without anyone choosing it. When fiig can fetch, the same check becomes
the one that matters.

### How others do it

| | Ordinary build | Writes the lock | On a mismatch |
|---|---|---|---|
| Go (since 1.16) | reads `go.sum` only | `go mod tidy`, `go get` | build fails, names the module |
| Cargo | updates `Cargo.lock` when the manifest changes | any build; `--locked` forbids it | with `--locked`, fails |
| npm | `npm install` updates the lock | `npm install` | `npm ci` fails |

Go made builds read-only after years of `go build` silently editing
`go.sum`, for the reason above: a file every command rewrites records
nothing anyone chose.

## Decision

### 1. Commands read the lockfile; `fiig lock` writes it

`check`, `run`, `serve`, `test`, `migrate`, `openapi`, `config` and
`catalog` read `fiig.lock.json` and never write it, with one exception:
when a package has no lockfile, the first of them to load it writes one,
so a new program needs no extra step.

`fiig lock <dir>` resolves the program and writes the file. It is the one
way to accept a change.

### 2. What is compared

For each dependency that has a hash (not a builtin, ADR 0138 §2):

| The lockfile | What loaded | Result |
|---|---|---|
| has it, same version and hash | | fine |
| has it, same version, another hash | | error: the package changed without a new version |
| has it at another version | | error: the dependency moved |
| lacks it | | error: a new dependency, not yet locked |
| has it | nothing needs it | fine; `fiig lock` drops it |

Each error names the package, the recorded and the found version or hash,
and says to run `fiig lock` if the change is intended. `source` isn't
compared: it says where a package was found, not what it is.

### 3. The `toolchain` field

`fiig lock` records the toolchain that ran it, and a `dev` build records
nothing. No command compares it: a builtin's code is the running
toolchain's (ADR 0138 §2), and a deployment pins its toolchain where it
runs (Hearsay's `FIIG_IMAGE`). The field says which release last locked
the program, and changes only when someone runs `fiig lock`.

### 4. Where it applies

Only to the package being loaded. A dependency's own lockfile isn't read,
as with Go's `go.sum` of a dependency. A bundled package keeps no lockfile
(ADR 0152).

## Consequences

- A program whose dependencies changed since it was last locked stops
  loading until someone runs `fiig lock` and commits the result. In CI
  that is the point; in a workspace under active development, it is one
  command after changing a dependency.
- The first release with this fails every program whose lockfile is
  stale, which the audit suggests is most of them with workspace
  dependencies. It belongs in a release that already breaks programs, and
  CHANGELOG lists it under **Breaking** with "run `fiig lock`".
- Hearsay depends only on `fiig.http`, a builtin with no hash, so nothing
  changes for it except the `toolchain` noise ending.
- cmd/fiig's `TestCorpusTestsPass` loads every example module as `fiig
  test` does, so a stale example lockfile fails CI instead of waiting for
  an audit. (A comment in `compiler/checker` named a
  `TestCorpusModulesCheck` that never existed; it now names this test.)

## Alternatives considered

- **Keep rewriting** (today). Costs nothing and checks nothing.
- **Cargo's `--locked`**: rewrite by default, verify when asked. CI must
  remember the flag, and a developer's machine never verifies. Go tried
  that default first and reversed it.
- **Verify only in `serve` and `test`.** Fewer surprises while editing, but
  `fiig check` passing on code `fiig serve` refuses is the kind of
  disagreement the audit flagged for cli adapters (EA-03).

## Resolved questions

1. **A lockfile error has no diagnostic code.** It is a loading error, like
   an ambiguous dependency, not a bug in the program.
2. **No `fiig lock -check`.** Every command already verifies as it loads,
   so CI's `fiig check` or `fiig test` fails on a stale lockfile; a second
   way to verify could disagree with the first. Go has no such flag either
   (`go mod verify` checks the module cache, not `go.sum`). It can be added
   later without breaking anything.

## Implementation notes

- `compiler/lockfile`: `Check` compares and writes only a missing file;
  `Write` records no toolchain for a dev build.
- `tooling/cli/lockcmd` is `fiig lock`. `check`, `run`, `test` and
  `migrate` call `Check` where they called `Write`; `serve`, `openapi`,
  `config` and `catalog` call it too. The editor's loader doesn't.
- Every example lockfile was rewritten by `fiig lock`, which dropped
  `"toolchain": "dev"`.
