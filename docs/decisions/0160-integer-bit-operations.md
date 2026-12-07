# ADR 0160: Integer Bit Operations

Status: Proposed
Date: 2026-12-07
Answers: fiig-bench GAPS G3.
Related: ADR 0042 (drivers and protocols in fiig), ADR 0049 (formulas and
the `math` group), ADR 0055 (named arguments as the swap defense), ADR 0058
(bytes, binary patterns, hex literals), ADR 0063 (overflow faults), ADR 0085
(`bytes.xor`), ADR 0113 §3 (murmur2), ADR 0154 (speed; §5 Cost).

## Context

fiig has no AND, OR, XOR, NOT or shift on `int`, and since ADR 0063 no
wrapping arithmetic either: `*` past int64 faults. Code that needs them
spells them out:

- **Kafka's murmur2** (`compiler/stdlib/bundled/kafka/src/Codec.fiig`, ADR
  0113 §3) builds XOR from two 4-byte binary patterns and `bytes.xor`, a
  shift as division by a power of two, and a wrapping 32-bit multiply from
  16-bit halves so no product passes 2^49:

  ```fiig
  xor32(a: int, b: int) -> int {
      return match (<<a: u32be>>.xor(<<b: u32be>>)) {
          <<value: u32be>> -> value,
          _ -> 0
      }
  }
  ```

  Each XOR allocates three byte strings and runs a pattern match.
  fiig-bench measured murmur2 at about 6x Python's time on alpha.4.2.1,
  the workload where fiig is furthest behind; ADR 0115's results already
  named this XOR as one of the things holding murmur2 back.
- **ADR 0068** left UUID version 7 open because assembling it "needs bit
  operations fiig lacks". **ADR 0085** added `bytes.xor` for SCRAM because
  per-byte arithmetic XOR would cost more than the query.

ADR 0042 puts drivers and protocols in fiig, and they are where these
operations live: hashes (murmur2, FNV, CRC32, Adler-32), varints
(protobuf, Kafka's record format), flag words (Postgres, Kafka and Redis
protocol headers), and packing ids such as UUIDv7. Application code rarely
needs them.

### What the grammar has today

- `&`, `^` and `~` are unused: the lexer reports each as an unexpected
  character.
- `|` is a token (`Pipe`) used in types, `T | None`.
- `<<` is a token (`LShift`) that opens a binary literal or pattern. The
  closing `>>` is two `>` tokens, and an expression segment holds any
  expression, so `<<h >> 13: u32be>>` would be ambiguous.
- `&&`, `||` and `!` are the logical operators (ADR 0142 §3). `not` is a
  keyword the parser reports as `!`'s old spelling.
- Hex literals (`0x5bd1e995`, ADR 0058) already exist, so masks and
  constants can be written as they're specified.

### How other languages do it

| | AND / OR / XOR / NOT | Shifts | Wrapping multiply |
|---|---|---|---|
| Go | `& \| ^ ^x` (and `&^`) | `<< >>`; a negative count panics, a count of 64 or more shifts every bit out | wraps by default |
| Java | `& \| ^ ~` | `<< >> >>>`; count masked to 6 bits, so `1L << 64 == 1` | wraps by default |
| Rust | `& \| ^ !` | `<< >>`; a count of 64 or more panics in debug | `wrapping_mul`, since `*` panics on overflow in debug |
| Python | `& \| ^ ~` | `<< >>`, on unbounded ints | none; mask by hand |
| Kotlin | infix named `and or xor inv` | `shl shr ushr` | wraps by default |
| Erlang | named operators `band bor bxor bnot` | `bsl bsr` | none; bignums |
| Elm | `Bitwise.and/or/xor/complement` functions | `shiftLeftBy`, `shiftRightBy`, `shiftRightZfBy` | none |
| Haskell | `.&. .\|.`, `xor`, `complement` (Data.Bits) | `shiftL`, `shiftR` | wraps for fixed-width types |

Two groups. C's heirs (Go, Java, Rust, Python, C#) use symbols. Languages
that judged bit work too rare to spend symbols on (Kotlin, Erlang, Elm)
name them. Kotlin's named forms also keep `and`/`or` clear of `&&`/`||`,
the same mix-up fiig would have beside its own logical operators.
Erlang is relevant here because fiig's binary patterns come from Erlang,
and Erlang also names its integer bit operators.

Rust is the closest in spirit to ADR 0063: arithmetic overflow is an
error, and wrapping is a separately named operation.

## Options

### A. Operators: `&`, `|`, `^`, `~`, and shifts

What most programmers expect, and the shortest code.

- `<<` and `>>` conflict with binary literals and patterns (above). Shifts
  would need other spellings (`shl`/`shr` as keywords, or formulas), which
  leaves a mixed set.
- `|` would become an expression operator as well as a type separator.
  That's workable, since a type and an expression never share a position,
  but `x is T | None`-shaped code and the formatter would have to keep
  them apart.
- It adds precedence levels to a deliberately small expression grammar,
  and C's classic trap with them (`x & mask == 0` parses as
  `x & (mask == 0)`), which Go fixed by putting `&` above `==`.
- An operator still needs a named form for wrapping arithmetic, so it
  doesn't remove the need for formulas.

### B. Prelude formulas in the `math` group (recommended)

```fiig
math.bitAnd(a, b)              math.bitNot(a)
math.bitOr(a, b)               math.shiftLeft(a, by: n)
math.bitXor(a, b)              math.shiftRight(a, by: n)          // sign kept
                               math.shiftRightUnsigned(a, by: n)  // zeros in
math.mulWrapping(a, b)         math.addWrapping(a, b)   math.subWrapping(a, b)
```

- They are formulas (ADR 0049): pure, callable from rules, in the group
  every other integer operation beyond `+ - * / %` already lives in
  (`math.abs`, `math.floorMod`, `math.addOrNone`).
- `bit` names keep them apart from `&&`/`||`/`!`, and from the keyword
  `not`.
- The shift count is named, `by:`, since `shiftLeft(a, n)` swaps silently
  (ADR 0055).
- The wrapping forms are ADR 0063's `addOrNone` family again: the default
  operator stays safe, and the other behaviour has its own name.
- No lexer or parser change, and nothing for the formatter or editor
  tooling to learn.

murmur2's step becomes:

```fiig
k = math.bitAnd(math.mulWrapping(k, m), 0xFFFFFFFF);
k = math.bitXor(k, math.shiftRight(k, by: 24));
```

That is longer than `k = (k * m) & 0xFFFFFFFF;`. The code that needs it
is a handful of driver functions, though, which a reader can see at a
glance are doing bit work.

### C. Methods on `int`, like `bytes.xor`

`a.bitXor(b)`, `k.shiftRight(by: 24)`. It matches `bytes.xor` (ADR 0085)
and chains left to right. But `int` has no methods today: every integer
operation is in `math`, so this would open a second home for them.
`bytes.xor` stays as it is either way, because it works on byte strings.

### D. Tier-3 kernels only: `math.xor32`, `math.mul32`

The smallest change, and enough for murmur2. It covers nothing else (CRC
needs AND and shifts, varints need shifts and OR), so every new protocol
would ask for another kernel. ADR 0154 tier 3 is for doing more work per
step, not for filling in missing primitives.

## Decision (proposed)

Option B:

1. **`math.bitAnd`, `math.bitOr` and `math.bitXor`** take two `int`s;
   **`math.bitNot`** takes one. They work on int64's two's complement
   bits, as Go, Java and Rust do (and as Python does for any value that
   fits), so `math.bitNot(5) == -6`, and negative numbers are not an
   error.
2. **`math.shiftLeft(a, by: n)`, `math.shiftRight(a, by: n)`,
   `math.shiftRightUnsigned(a, by: n)`.** `shiftRight` keeps the sign
   (Go's `>>` on a signed int, Java's `>>`); `shiftRightUnsigned` shifts in
   zeros (Java's `>>>`). A count outside 0 to 63 is a fault naming the
   count. That is Rust's rule, not Java's silent masking, for ADR 0063's
   reason: a masked count is a wrong number nothing reports. `shiftLeft`
   drops the bits shifted out, as every language above does. It is a bit
   operation, not multiplication; `a * 2^n` keeps faulting on overflow.
3. **`math.addWrapping`, `math.subWrapping`, `math.mulWrapping`** wrap at
   int64, two's complement. A narrower width is a mask:
   `math.bitAnd(math.mulWrapping(a, b), 0xFFFFFFFF)` is a 32-bit multiply,
   because the low 32 bits of a product don't depend on the bits above
   them. No `mul32`: one width plus a mask covers every width.
4. **A constant argument is folded.** `math.shiftLeft(1, by: 70)` is a
   compile error, as ADR 0063 §3 does for constants outside int64.
5. **The bundled Kafka codec's murmur2 is rewritten** with these, and
   fiig-bench's murmur2 port with it, so the gain is measured.

## Cost

(ADR 0154 §5)

- **Per call:** one formula call. Each returns an `int`, boxed as `+`'s
  result is today, until tier 2's typed slots hold it raw. No byte strings and no pattern match, where today's XOR allocates three
  byte strings and matches one pattern.
- **Per element:** nothing. None of these operations has a loop inside.
- **§2:** nothing they do needs a local's name at run time. They are
  fixed-arity formulas with static `int` types, so tier 2's typed slots
  and tier 4's native code can each compile a call to one machine
  instruction (plus the count check, for a shift).
- **Option A would cost the same at run time.** The difference between A
  and B is all grammar and tooling, not speed. Calls through the `math`
  table can be specialized into operation nodes when compiled, the way
  tier 3 does for list forms.

## Consequences

- Hashes, checksums, varints and flag words can be written directly in
  fiig, which ADR 0042's drivers need. UUIDv7 (ADR 0068's open item) is
  unblocked.
- murmur2 loses its byte-string XOR and its split multiply.
- The `math` group's table gains nine formulas (`compiler/types/math.go`,
  `compiler/runtime/math.go`); `TestEveryMathFormulaIsImplemented` keeps
  the two in step.
- No grammar change. A later ADR can still add operators over the same
  meanings if driver code shows the formulas are too noisy, and the
  semantics above (count faults, two's complement, wrapping named
  separately) would carry over unchanged.

## Alternatives considered

The options above: operators (A), methods on `int` (C) and kernels only
(D). Also:

- **A `bits` (or `Bitwise`) prelude group, as Elm does,** instead of
  `math`. It reads well (`bits.xor(a, b)`) and lets the names drop their
  `bit` prefix, but it adds a new prelude name that a package's own
  `bits` would collide with (ADR 0050), and it splits integer operations
  across two groups. See open question 2.
- **Unsigned or fixed-width integer types** (`u32`, `i32`). That would be
  the full answer to murmur2's "32-bit arithmetic", but ADR 0042 keeps the
  primitive set closed, and integer width is a larger question than this
  gap. Masks over int64 cover the protocols above
  without a new type.
- **Wrapping by default** (Go, Java). ADR 0063 rejected it for every
  arithmetic operator; nothing here changes that reason.

## Open questions

1. **Operators or formulas** (A or B). The recommendation is B, for the
   `<<` conflict and because bit work is rare outside drivers. A is what
   most readers expect, and the semantics in §1-§4 hold under either.
2. **`math.bitXor` or a `bits` group's `bits.xor`.**
3. **`shiftLeft` dropping bits** (§2), or faulting when a set bit leaves
   the top, as a checked shift. Dropping is what hashes need. A checked
   form could be `math.shiftLeftOrNone`, in the `addOrNone` style.
4. **More now or later:** `rotateLeft`/`rotateRight` (murmur3, xxHash),
   `bitCount`, `leadingZeros`/`trailingZeros` (varint sizing). The
   proposal holds them until a driver needs one.
