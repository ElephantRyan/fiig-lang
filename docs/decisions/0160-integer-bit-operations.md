# ADR 0160: Integer Bit Operations

Status: Accepted (2026-12-07, by the owner; open questions settled as
proposed: Rust's precedence, `>>>` as an operator, `<<` drops bits, the
rest later). Implemented 2026-12-07 on alpha.4.3, with §4's third point
amended (see Implementation notes).
Date: 2026-12-07
Answers: fiig-bench GAPS G3.
Amends: `grammar.md` (expression operators and precedence), ADR 0019
(arithmetic operators are fixed and int-only; this adds bit operators on
the same terms).
Related: ADR 0042 (drivers and protocols in fiig), ADR 0049 (formulas and
the `math` group), ADR 0058 (bytes, binary patterns, hex literals), ADR
0063 (overflow faults), ADR 0085 (`bytes.xor`), ADR 0113 §3 (murmur2),
ADR 0142 §3 (`&&`, `||`, `!`), ADR 0154 (speed; §5 Cost).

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
protocol headers), and packing ids such as UUIDv7. They sit in the
innermost loops of those drivers, so their cost per operation matters.

### What the grammar has today

- `&`, `^` and `~` are unused: the lexer reports each as an unexpected
  character. `&&` is a token.
- `|` is a token (`Pipe`) used only in types, `T | None`. `||` is a token.
- `<<` is a token (`LShift`) that opens a binary literal or pattern, in
  the position where a value starts. The closing `>>` is two `>` tokens.
  A segment's value is any expression.
- `&&`, `||` and `!` are the logical operators (ADR 0142 §3). `not` is a
  keyword the parser reports as `!`'s old spelling.
- Precedence today, tightest first: unary `!` and `-`; `* / %`; `+ -`;
  comparison (non-associative); `&&`; `||`.
- Hex literals (`0x5bd1e995`, ADR 0058) already exist, so masks and
  constants can be written as they're specified.

### How other languages do it

| | AND / OR / XOR / NOT | Shifts | Wrapping multiply |
|---|---|---|---|
| Go | `& \| ^ ^x` (and `&^`) | `<< >>`; a negative count panics, a count of 64 or more shifts every bit out | wraps by default |
| Java | `& \| ^ ~` | `<< >> >>>`; count masked to 6 bits, so `1L << 64 == 1` | wraps by default |
| Rust | `& \| ^ !` | `<< >>`; a count of 64 or more panics in debug | `wrapping_mul`, since `*` panics on overflow in debug |
| Swift | `& \| ^ ~` | `<< >>`; an oversized count gives 0 (or -1) | `&* &+ &-`, since `*` traps on overflow |
| Python | `& \| ^ ~` | `<< >>`, on unbounded ints | none; mask by hand |
| Kotlin | infix named `and or xor inv` | `shl shr ushr` | wraps by default |
| Erlang | named operators `band bor bxor bnot` | `bsl bsr` | none; bignums |
| Elm | `Bitwise.and/or/xor/complement` functions | `shiftLeftBy`, `shiftRightBy`, `shiftRightZfBy` | none |

Most languages use C's symbols. Kotlin, Erlang and Elm name the
operations instead, judging bit work too rare to spend symbols on. The
hash, checksum and protocol code fiig's drivers port is almost all
written in C, Java or Go, so the symbols are also what that code looks
like where it comes from.

Rust and Swift are closest to ADR 0063: arithmetic overflow is an error,
and wrapping is a separately named operation.

### What a named form costs today

A formula call is not free in the current interpreter. A 3-million-
iteration loop on alpha.4.3 (bench-gaps at 7bca4c6, `fiig run`, the
compiled engine), identical but for the loop body:

| Body | Time |
|---|---|
| `total = total + i % 7;` | ~125 ms |
| `total = total + math.floorMod(i, 7);` | ~450 ms |

That's about 100 ns more per formula call than per operator: an operator
is one compiled node over two numbers, while a `math.` call goes through
the general formula-call path. Teaching the compiler to turn chosen
formulas into operator nodes would close the gap, but that's further
work, and murmur2 makes several of these calls per 4-byte block.

## Decision (proposed)

### 1. Seven operators on `int`

| Operator | Meaning | Like |
|---|---|---|
| `a & b` | AND | every C-family language |
| `a \| b` | OR | |
| `a ^ b` | XOR | |
| `~a` | NOT (unary) | C, Java, Python, Swift |
| `a << n` | shift left | |
| `a >> n` | shift right, keeping the sign | Go's and Java's `>>` on a signed int |
| `a >>> n` | shift right, shifting in zeros | Java's and JavaScript's `>>>` |

- **`int` only.** They work on int64's two's complement bits, as Go,
  Java and Rust do, and as Python does for any value that fits. So
  `~5 == -6`, `-1 >>> 60 == 15`, and negative numbers are not an error.
- **Not on `bool`.** `a & b` on two `bool`s is a type error that points
  to `&&`, which short-circuits. Java and C# allow `&` on booleans as a
  non-short-circuiting AND, which is a common source of confusion and
  nothing fiig needs.
- **Not on `bytes`.** `bytes.xor` (ADR 0085) stays as it is: XOR over two
  byte strings is a different operation, with its own length rule.
- **`>>>` exists because `int` is signed.** Go and Rust get a zero-filling
  shift from their unsigned types. fiig has none (ADR 0042 keeps the
  primitive set closed), so it takes Java's operator, made for the same
  situation.
- **`~`, not `!`.** Rust uses `!` for both, but in fiig `!` is the logical
  NOT of ADR 0142 §3. Keeping them apart keeps the type of `!x` obvious.

### 2. Shift rules

- **A count outside 0 to 63 is a fault** that names the count. That is
  Rust's rule. Java masks the count to six bits, so `1L << 64` is `1`, a
  wrong number nothing reports, which is what ADR 0063 exists to rule out.
  Go and Swift return 0 or -1, which is defensible, but a hash with a
  miscounted shift is better caught than silently constant.
- **`<<` drops the bits shifted out of the top**, as every language above
  does. It is a bit operation, not multiplication: `a * 2^n` keeps
  faulting on overflow, and code that wants a checked shift multiplies.
- **A constant shift is folded**, so `1 << 70` is a compile error, as
  ADR 0063 §3 does for any constant outside int64.

### 3. Precedence: Rust's

Tightest first:

| Level | Operators |
|---|---|
| unary | `!` `-` `~` |
| multiplicative | `*` `/` `%` |
| additive | `+` `-` |
| shift | `<<` `>>` `>>>` |
| AND | `&` |
| XOR | `^` |
| OR | `\|` |
| comparison | `==` `!=` `<` `<=` `>` `>=` |
| logical | `&&`, then `\|\|` |

All bit operators bind tighter than comparison, so `x & mask == 0` means
`(x & mask) == 0`. C, and Java after it, put `&` below `==`, so the same
line there means `x & (mask == 0)`. Go and Rust both fixed this. Between
the two, Rust's order also keeps C's and Java's order for shifts against
arithmetic: `a + b << 2` is `(a + b) << 2` in C, Java, Rust and here, but
`a + (b << 2)` in Go. Code ported from C or Java reads the same.

### 4. Parsing next to binary patterns

- **`<<` after an operand is a shift; where a value starts it opens a
  binary literal.** The two positions never overlap, so `a << 3` and
  `<<a: u8>>` both parse as they do in the reader's head.
- **`>>` and `>>>` are adjacent `>` tokens** after an operand, read as
  one operator only when nothing separates them. Types are untouched:
  `List<List<int>>` still closes with two `>`.
- **Inside a binary literal's segment, a shift needs no parentheses**
  (amended at implementation). A segment's value always ends at its `:`,
  and the closing `>>` comes after the encoding, never after a value, so
  `<<h >> 13: u32be>>` reads one way only. The proposal asked for
  `<<(h >> 13): u32be>>`; that rule guarded against an ambiguity the
  grammar doesn't have.

### 5. Wrapping arithmetic stays named

`math.addWrapping(a, b)`, `math.subWrapping(a, b)` and
`math.mulWrapping(a, b)` wrap at int64, two's complement. They are ADR
0063's `addOrNone` family again: `+ - *` stay safe, and the other
behaviour has its own name. A narrower width is a mask, since the low 32
bits of a product don't depend on the bits above them:
`math.mulWrapping(a, b) & 0xFFFFFFFF` is a 32-bit multiply. There is no
`mul32`: one width plus a mask covers every width.

They are formulas rather than Swift's `&* &+ &-` because `&-` would lex
`x & -x`, the usual idiom for a number's lowest set bit, as a wrapping
subtract. They are rarer than the bit operators (murmur2 has one per
step), and the compiler lowers these three formulas to operator nodes,
so they don't pay §Context's formula-call cost.

### 6. murmur2 is rewritten

The bundled Kafka codec's murmur2 drops `xor32` and `mul32`; fiig-bench's
port can follow, so the gain is measured there too. Its step, beside the
Java client it copies:

```fiig
k = math.mulWrapping(k, m) & 0xFFFFFFFF;    // k *= m;
k = k ^ (k >>> 24);                         // k ^= k >>> r;
k = math.mulWrapping(k, m) & 0xFFFFFFFF;    // k *= m;
```

## Cost

(ADR 0154 §5)

- **Per operation:** one compiled node over two `int`s, the same as `%`
  today, plus a range check of the count for a shift. The result is boxed
  as `+`'s is until tier 2's typed slots hold it raw. Today's XOR
  allocates three byte strings and matches a pattern.
- **Wrapping formulas:** lowered to operator nodes (§5), so the same.
- **Per element:** nothing. No operation has a loop inside.
- **§2:** nothing here needs a local's name at run time. Each operator has
  static `int` operands, so tier 2 and tier 4 can compile one to a single
  machine instruction (plus the count check).
- **Compile time:** seven more operators in the parser's precedence chain,
  three more levels. Expression parsing goes a few calls deeper.

## Consequences

- Hashes, checksums, varints and flag words can be written directly in
  fiig, as the C, Java or Go they're ported from reads. UUIDv7 (ADR
  0068's open item) is unblocked.
- murmur2 loses its byte-string XOR and its split multiply.
- `compiler/lexer` gains `&`, `^`, `~`; `compiler/parser` gains the shift,
  AND, XOR and OR levels and §4's rules; `compiler/checker` types them as
  `int`-only; `compiler/runtime` evaluates and compiles them, with ADR
  0063's constant folding; `fiig fmt` spaces them as other binary
  operators; `grammar.md`, the tour and the IntelliJ highlighter list
  them.
- The `math` table gains three wrapping formulas, with their compiled
  lowering; `TestEveryMathFormulaIsImplemented` keeps the table and the
  runtime in step.

## Alternatives considered

- **Formulas for everything:** `math.bitAnd`, `math.bitXor`,
  `math.shiftLeft(a, by: n)` and so on, as Elm does. This was this ADR's
  first recommendation. It needs no grammar change and avoids §4. It was
  set aside for speed: §Context measured a formula call at about 100 ns
  more than an operator, and these operations are inner-loop work. Two
  smaller reasons: ported code reads further from its source, and every
  other symbol-using language's readers expect the operators.
- **Methods on `int`,** `a.bitXor(b)`, like `bytes.xor`. `int` has no
  methods today, and they would carry the formula-call cost too.
- **Kernels only,** `math.xor32` and `math.mul32`. Enough for murmur2 and
  nothing else: CRC needs AND and shifts, varints need shifts and OR.
- **Go's precedence** (`&` with `*`, `| ^` with `+`): fewer levels, but
  `a + b << 2` would mean something different from the C or Java it was
  ported from.
- **Swift's wrapping operators `&+ &- &*`:** see §5, `x & -x`.
- **Unsigned or fixed-width integer types** (`u32`, `i32`). The full
  answer to "32-bit arithmetic", but ADR 0042 keeps the primitive set
  closed, and integer width is a larger question than this gap. Masks
  over int64 cover the protocols above.
- **Wrapping by default** (Go, Java). ADR 0063 rejected it for every
  arithmetic operator; nothing here changes that reason.

## Open questions

Settled at acceptance, as proposed:

1. **Precedence:** Rust's (§3), not Go's.
2. **`>>>`** is an operator, not `math.shiftRightUnsigned`.
3. **`<<` drops bits** (§2); no checked form for now.
4. **Rotations, `bitCount`, `leadingZeros`/`trailingZeros`** wait until a
   driver needs one, as `math` formulas.

## Implementation notes (2026-12-07)

- `compiler/lexer` reads `&`, `^` and `~`; `<<` stays one token and `>>`
  stays two. `compiler/parser` adds `parseBitOr`, `parseBitXor`,
  `parseBitAnd` and `parseShift` between comparison and `+ -`, and
  `shiftOp` reads `>>` and `>>>` only from `>` tokens that touch. `~x` is
  its own node, `syntax.BitNotExpr`. The parser's hint for `&` ("write
  `&&`") became the checker's A1 for `&` or `|` on two bools.
- `compiler/constant` folds the operators over integer constants with
  big.Int, whose infinite two's complement agrees with int64 wherever the
  result fits. A constant shift count outside 0 to 63, `1 << 63` (outside
  int64), or a fractional operand is a compile error.
- `compiler/runtime`: `intArith` takes the bit operators, so compiled
  code's int lanes run them with no new paths, and `intFault` words a bad
  shift count. `compileWrapping` runs the three Wrapping formulas as
  operators. `TestCompiledBodiesMatchTheTreeWalk` gained bit operators and
  a shift-count fault.
- `fiig fmt` prints them; `tooling/textmategen` and the IntelliJ lexer
  colour `&`, `^` and `~` as operators. The IntelliJ lexer still colours
  every `<<` as a binary literal's bracket, a shift's too: it has no
  parser to tell the two apart.
- Kafka's `Utils.murmur2` vectors (`test/scenarios/Encoding.fiig`) pass
  unchanged.

### Results

`go test ./compiler/runtime -run '^$' -bench Murmur2 -benchmem -count 5`,
10,000 keys, AMD Ryzen 9 7950X, the machine shared, so best of five:

| | Time per run | Allocations per run |
|---|---|---|
| Before (9158b2a) | 86 ms | 1,351,324 |
| After | 14 ms | 247,796 |

About 6x faster, with 5.5x fewer allocations; `testdata/bench.json`
records the new count. The `while` workload is unchanged.
