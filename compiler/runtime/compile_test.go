package runtime

import (
	"context"
	"testing"

	"fiig-lang/compiler/checker"
	"fiig-lang/compiler/parser"
	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// ADR 0115 §1, §4: compiled bodies give exactly what the tree walk gives,
// values and fault messages both. Each program runs both ways.
func TestCompiledBodiesMatchTheTreeWalk(t *testing.T) {
	cases := []struct {
		name string
		src  []string
		call string
		args map[string]Value
	}{
		{"arithmetic", []string{`rule f(a: int, b: int) -> int {
    return (a + b) * (a - b) / 3 % 7;
}`}, "f", map[string]Value{"a": Int(100), "b": Int(41)}},
		{"overflow", []string{`rule f(a: int) -> int {
    return a * a;
}`}, "f", map[string]Value{"a": Int(1 << 40)}},
		{"bit operators", []string{`rule f(a: int, b: int) -> List<int> {
    n: int = a;
    n = n ^ (n >>> 7) & b | ~a;
    return [a & b, a | b, a ^ b, ~a, a << 4, a >> 3, a >>> 3, n, math.mulWrapping(a, b) & 0xFFFFFFFF, math.addWrapping(a, b), math.subWrapping(b, a)];
}`}, "f", map[string]Value{"a": Int(-123456789), "b": Int(0x5bd1e995)}},
		{"shift count fault", []string{`rule f(a: int, n: int) -> int {
    return a >>> n;
}`}, "f", map[string]Value{"a": Int(1), "n": Int(-1)}},
		{"division by zero", []string{`rule f(a: int) -> int {
    return 10 % a;
}`}, "f", map[string]Value{"a": Int(0)}},
		{"floats", []string{`rule f(a: float, b: float) -> float {
    return a * b + 0.5;
}`}, "f", map[string]Value{"a": Float(1.5), "b": Float(4)}},
		{"comparisons", []string{`rule f(a: int, s: string) -> List<bool> {
    return [a < 3, a <= 3, a > 3, a >= 3, a == 3, a != 3, s == "x", s < "y", !(a == 3) || false];
}`}, "f", map[string]Value{"a": Int(3), "s": Str("x")}},
		{"strings", []string{`rule f(n: int) -> string {
    return "n is ${n + 1}, plain";
}`}, "f", map[string]Value{"n": Int(41)}},
		{"if chain", []string{`rule f(n: int) -> string {
    if (n < 0) {
        return "negative";
    } else if (n == 0) {
        label = "zero";
        return label;
    } else {
        return "positive";
    }
}`}, "f", map[string]Value{"n": Int(0)}},
		{"while, break, continue", []string{`rule f(n: int) -> int {
    total: int = 0;
    i: int = 0;
    outer: while (i < n) {
        i = i + 1;
        if (i % 2 == 0) {
            continue;
        }
        j: int = 0;
        while (j < 10) {
            j = j + 1;
            if (j == 3) {
                continue outer;
            }
            total = total + j;
        }
        if (i > 7) {
            break;
        }
    }
    return total * 100 + i;
}`}, "f", map[string]Value{"n": Int(20)}},
		{"for over a list, bytes and a map", []string{`rule f(xs: List<int>, data: bytes) -> int {
    total: int = 0;
    for (x in xs) {
        total = total + x;
    }
    for (b in data) {
        total = total * 2 + b;
    }
    m: Map<string, int> = ["a": 1, "b": 2];
    for (k, v in m) {
        total = total + v;
    }
    return total;
}`}, "f", map[string]Value{"xs": intList(1, 2, 3), "data": Bytes{B: []byte{1, 2}}}},
		{"match", []string{`rule f(r: Result<int, string>) -> string {
    return match (r) {
        Ok(n) -> {
            if (n > 1) {
                return "big";
            }
            return "small";
        },
        Err(reason) -> reason
    }
}`}, "f", map[string]Value{"r": Result{Ok: true, Value: Int(5)}}},
		{"try", []string{`conversion f(r: Result<int, string>) -> Result<int, string> {
    n = r?;
    return Ok(n + 1);
}`}, "f", map[string]Value{"r": Result{Ok: false, Value: Str("no")}}},
		{"calls with named arguments", []string{`conversion f(a: int) -> int {
    return g(b: a, a: 1) + g(a, 2);
}`, `rule g(a: int, b: int) -> int {
    return a * 10 + b;
}`}, "f", map[string]Value{"a": Int(7)}},
		{"recursion", []string{`conversion fib(n: int) -> int {
    if (n < 2) {
        return n;
    }
    return fib(n - 1) + fib(n - 2);
}`}, "fib", map[string]Value{"n": Int(15)}},
		{"methods", []string{`rule f(data: bytes, s: string) -> int {
    return data.slice(1, 3).length() + data.at(0) + s.length();
}`}, "f", map[string]Value{"data": Bytes{B: []byte{9, 8, 7, 6}}, "s": Str("four")}},
		{"a method fault", []string{`rule f(data: bytes) -> int {
    return data.at(10);
}`}, "f", map[string]Value{"data": Bytes{B: []byte{1}}}},
		{"records", []string{`model P {
    x: int;
    y: int;
}`, `rule f(n: int) -> int {
    p = P(x: n, y: n + 1);
    return p.x * p.y;
}`}, "f", map[string]Value{"n": Int(6)}},
		// Slots (ADR 0115 §3): a name found at a different place on a
		// later run, and ints held unboxed then read as values.
		{"slots across callers", []string{`conversion f(a: int) -> int {
    total: int = 0;
    for (x in [1, 2, 3]) {
        total = total + g(b: x, a: a) + g(a, x);
    }
    return total;
}`, `rule g(a: int, b: int) -> int {
    c = a * 10;
    return c + b;
}`}, "f", map[string]Value{"a": Int(7)}},
		{"slots across match arms", []string{`rule f(rs: List<Result<int, string>>) -> string {
    out: string = "";
    n: int = 0;
    for (r in rs) {
        match (r) {
            Ok(v) -> {
                n = n + v;
                out = "${out}${v},";
            },
            Err(reason) -> {
                out = "${out}${reason}:${n},";
            }
        }
    }
    return out;
}`}, "f", map[string]Value{"rs": List{Elems: []Value{
			Result{Ok: true, Value: Int(1)}, Result{Ok: false, Value: Str("a")},
			Result{Ok: true, Value: Int(70000)}, Result{Ok: false, Value: Str("b")}}}}},
		{"unboxed ints as values", []string{`rule f(data: bytes) -> List<int> {
    sum: int = 0;
    seen: List<int> = [];
    for (b in data) {
        sum = sum * 31 + b;
        seen = append(seen, sum);
        seen = append(seen, b);
    }
    if ([sum, 1] == seen) {
        return seen;
    }
    return [sum, sum % 7];
}`}, "f", map[string]Value{"data": Bytes{B: []byte{200, 3, 255, 0, 17}}}},
		{"arithmetic on locals and constants", []string{`rule f(a: int, x: float) -> List<string> {
    big = a * 1000000000;
    return ["${(a + 1) % 7}", "${(a * 3) / 2}", "${(x + 1.5) * 2.0}", "${a % 5 + a / 3}"];
}`}, "f", map[string]Value{"a": Int(40), "x": Float(0.25)}},
		{"a left operand that faults", []string{`rule f(a: int) -> int {
    return (a * a) % 9;
}`}, "f", map[string]Value{"a": Int(1 << 40)}},
		{"division by a zero local", []string{`rule f(a: int, z: int) -> int {
    return (a + 1) / z;
}`}, "f", map[string]Value{"a": Int(4), "z": Int(0)}},
		{"overflow on locals", []string{`rule f(a: int) -> int {
    b = a;
    return a * b;
}`}, "f", map[string]Value{"a": Int(1 << 40)}},
		{"bytes literals", []string{`rule f(n: int, s: string, tail: bytes) -> List<bytes> {
    framed = <<68: u8, n + 4: i32be, s: utf8, tail: bytes>>;
    grown = <<framed: bytes, n: u16le, n % 256: u8>>;
    bits = <<1: u1, 5: u3, n % 16: u4, n: i64le>>;
    return [framed, grown, bits, <<>>, <<grown: bytes>>];
}`}, "f", map[string]Value{"n": Int(300), "s": Str("héllo"), "tail": Bytes{B: []byte{1, 2, 3}}}},
		{"a value that does not fit", []string{`rule f(n: int) -> bytes {
    return <<1: u8, n: u8>>;
}`}, "f", map[string]Value{"n": Int(256)}},
		{"growing bytes in a loop", []string{`rule f(n: int) -> bytes {
    data: bytes = <<>>;
    i: int = 0;
    while (i < n) {
        data = <<data: bytes, i: u16be, (i * 7) % 256: u8>>;
        i = i + 1;
    }
    return data;
}`}, "f", map[string]Value{"n": Int(40)}},
		{"binary patterns", []string{`rule f(stream: bytes) -> List<int> {
    out: List<int> = [];
    rest: bytes = stream;
    while (rest.length() > 0) {
        match (rest) {
            <<68: u8, length: i32be, body: bytes(length - 4), more: bytes>> -> {
                match (body) {
                    <<a: u16le, b: i8, "ok": utf8, c: u1, d: u7>> -> {
                        out = append(out, a + b + c + d);
                    },
                    _ -> {
                        out = append(out, body.length());
                    }
                }
                rest = more;
            },
            _ -> {
                return [0 - 1];
            }
        }
    }
    return out;
}`}, "f", map[string]Value{"stream": Bytes{B: []byte{
			'D', 0, 0, 0, 10, 0x34, 0x12, 0xff, 'o', 'k', 0x85,
			'D', 0, 0, 0, 6, 9, 9,
			'D', 0, 0, 0, 3}}}},
		{"methods on values", []string{`rule f(a: int, b: int, data: bytes) -> List<int> {
    x = 0;
    return match (<<a: u32be>>.xor(<<b: u32be>>)) {
        <<v: u32be>> -> {
            return [v, data.slice(1, 3).length(), [1, 2, 3].length(), (data).at(0), "four".length()];
        },
        _ -> {
            return [x];
        }
    }
}`}, "f", map[string]Value{"a": Int(0xF0F0F0F0), "b": Int(0x12345678), "data": Bytes{B: []byte{5, 6, 7, 8}}}},
		{"many locals", []string{`rule f(n: int) -> int {
    a1 = n + 1;
    a2 = a1 + 1;
    a3 = a2 + 1;
    a4 = a3 + 1;
    a5 = a4 + 1;
    a6 = a5 + 1;
    a7 = a6 + 1;
    a8 = a7 + 1;
    a9 = a8 + 1;
    a10 = a9 + 1;
    a11 = a10 + 1;
    a12 = a11 + 1;
    a13 = a12 + 1;
    a14 = a13 + 1;
    a15 = a14 + 1;
    a16 = a15 + 1;
    a17 = a16 + 1;
    a18 = a17 + 1;
    t: int = 0;
    i: int = 0;
    while (i < 3) {
        t = t + a1 + a18 + i;
        i = i + 1;
    }
    return t;
}`}, "f", map[string]Value{"n": Int(5)}},
		// ADR 0154 tier 1: slots, and the fast paths on them.
		{"a local and an expression", []string{`rule f(a: int, b: int, x: float, y: float, s: string, t: string) -> List<string> {
    return ["${a + b * 2}", "${a - (b % 3)}", "${x + y * 2.0}", "${a < b}", "${s == t}", "${s < t}", "${x <= y}"];
}`}, "f", map[string]Value{"a": Int(10), "b": Int(4), "x": Float(1.5), "y": Float(0.25), "s": Str("ab"), "t": Str("ab")}},
		{"a local and an expression that overflows", []string{`rule f(a: int, b: int) -> int {
    return a + b * 4;
}`}, "f", map[string]Value{"a": Int(1), "b": Int(1 << 62)}},
		{"a local divided by an expression that is zero", []string{`rule f(a: int, b: int) -> int {
    return a / (b - b);
}`}, "f", map[string]Value{"a": Int(7), "b": Int(3)}},
		{"shadowing patterns and loop variables", []string{`rule f(xs: List<int>, r: Result<int, string>) -> List<int> {
    x: int = 100;
    out: List<int> = [];
    for (x in xs) {
        out = append(out, x);
    }
    match (r) {
        Ok(x) -> {
            out = append(out, x);
        },
        Err(_) -> {
            out = append(out, 0);
        }
    }
    x = x + 1;
    return append(out, x);
}`}, "f", map[string]Value{"xs": List{Elems: []Value{Int(1), Int(2)}}, "r": Result{Ok: true, Value: Int(7)}}},
		{"sibling blocks share slots", []string{`rule f(n: int) -> List<int> {
    out: List<int> = [];
    if (n > 0) {
        a = n * 2;
        out = append(out, a);
    }
    if (n > 1) {
        b = n * 3;
        out = append(out, b);
    }
    i: int = 0;
    while (i < n) {
        c = i * i;
        out = append(out, c);
        i = i + 1;
    }
    return out;
}`}, "f", map[string]Value{"n": Int(3)}},
		{"construction, copy and append", []string{`model Stamp {
    at: int;
}`, `model Line {
    Stamp;
    sku: string;
    quantity: int;
    note: string | None;
}`, `rule f(n: int, xs: List<int>) -> List<string> {
    stamp = Stamp(at: n * 1000);
    a = Line(stamp, sku: "s-${n}", quantity: n + 1, note: "gift");
    b = Line(Stamp: stamp, sku: "t", quantity: n - 1);
    c = copy(a, quantity: a.quantity * 3, note: None);
    ys = append(xs, n * 2);
    zs = append(list: ys, element: 9);
    return ["${a}", "${b}", "${c}", "${c.at}", "${zs}", "${xs}"];
}`}, "f", map[string]Value{"n": Int(4), "xs": List{Elems: []Value{Int(1)}}}},
		{"enum variants read again and again", []string{`enum Level {
    Low,
    High
}`, `rule f(n: int) -> List<string> {
    out: List<string> = [];
    i: int = 0;
    while (i < n) {
        level = match (i % 2) {
            0 -> Level.Low,
            _ -> Level.High
        };
        same = level == Level.Low;
        out = append(out, "${level} ${same}");
        i = i + 1;
    }
    return out;
}`}, "f", map[string]Value{"n": Int(5)}},
		{"group calls and variants with fields", []string{`enum Shape {
    Square(side: int),
    Dot
}`, `rule f(n: int, data: bytes) -> List<string> {
    s = Shape.Square(side: n + 1);
    d = Shape.Dot;
    sum = math.addOrNone(n * 2, 9223372036854775807);
    rest = math.floorMod(0 - n * 3, 4);
    less = math.subOrNone(n, 100);
    return ["${s}", "${d}", "${sum}", "${rest}", "${less}", "${math.addOrNone(n, 1)}",
        "${crypto.sha256(<<data: bytes, n: u8>>).length()}", "${compress.gzip(data).length() > 0}"];
}`}, "f", map[string]Value{"n": Int(5), "data": Bytes{B: []byte("abc")}}},
		{"loops over a map", []string{`rule f(m: Map<string, int>) -> List<string> {
    out: List<string> = [];
    total: int = 0;
    for (k, v in m) {
        if (v == 2) {
            continue;
        }
        doubled = v * 2;
        total = total + doubled;
        out = append(out, "${k}=${doubled}");
    }
    for (_, v in m) {
        if (v > 2) {
            break;
        }
        out = append(out, "${v}");
    }
    return append(out, "${total}");
}`}, "f", map[string]Value{"m": Map{}.Put(Str("a"), Int(1)).Put(Str("b"), Int(2)).Put(Str("c"), Int(3)).Put(Str("d"), Int(4))}},
		{"list forms", []string{`rule f(xs: List<int>, fs: List<float>, words: List<string>, ok: Result<int, string>, bad: Result<int, string>) -> List<string> {
    x = 1000;
    evens = filter(x in xs): x % 2 == 0;
    squares = map(n in xs): n * n;
    nested = map(a in xs): count(b in xs): b < a;
    byParity = groupBy(n in xs): n % 2;
    longest = maxOrNone(w in words): w.length();
    none: List<int> = [];
    sorted1 = sorted(w in words): w.length() then w descending;
    return ["${evens}", "${squares}", "${nested}", "${byParity}", "${count(n in xs): n > 2}",
        "${any(n in xs): n == 3}", "${all(n in xs): n > 0}", "${sum(n in xs): n * 2}",
        "${sum(v in fs): v / 2.0}", "${max(n in xs): 0 - n}", "${min(w in words): w}", "${longest}",
        "${minOrNone(n in none): n}", "${sum(n in none): n}", "${mapErr(e in ok): e.length()}",
        "${mapErr(e in bad): e.length()}", "${sorted1}", "${x}"];
}`}, "f", map[string]Value{
			"xs": List{Elems: []Value{Int(3), Int(1), Int(4), Int(1), Int(5)}}, "fs": List{Elems: []Value{Float(1.5), Float(2)}},
			"words": List{Elems: []Value{Str("pear"), Str("fig"), Str("kiwi"), Str("apple")}},
			"ok":    Result{Ok: true, Value: Int(1)}, "bad": Result{Ok: false, Value: Str("broken")}}},
		{"the max of an empty list", []string{`rule f(xs: List<int>) -> int {
    return max(n in xs): n;
}`}, "f", map[string]Value{"xs": List{}}},
		{"json", []string{`model Item {
    sku: string;
    quantity: int;
}`, `rule f(good: bytes, bad: bytes) -> List<string> {
    a: Result<Item, JsonError> = json.decode(good);
    b: Result<Item, JsonError> = json.decode(bad);
    return ["${a}", "${b}", "${json.encode(Item(sku: "x", quantity: 2)).utf8()}"];
}`}, "f", map[string]Value{"good": Bytes{B: []byte(`{"sku": "a", "quantity": 3}`)}, "bad": Bytes{B: []byte(`{"sku": 4}`)}}},
		{"concurrent bodies", []string{`rule f(xs: List<int>, base: int) -> List<string> {
    scale = base * 10;
    batch: BatchResult<int, int, string> = concurrent(x in xs, limit: 3): {
        doubled = x * 2 + scale;
        if (doubled % 3 == 0) {
            return Err("thirds ${doubled}");
        }
        return Ok(doubled);
    };
    out: List<string> = [];
    for (key, outcome in batch) {
        out = append(out, "${key}: ${outcome}");
    }
    return out;
}`}, "f", map[string]Value{"xs": List{Elems: []Value{Int(1), Int(2), Int(3), Int(4), Int(5), Int(6), Int(7)}}, "base": Int(1)}},
		{"HttpResponse", []string{`rule f(n: int) -> List<HttpResponse<string>> {
    return [HttpResponse(status: 200 + n, body: "n ${n}"), HttpResponse(201)];
}`}, "f", map[string]Value{"n": Int(4)}},
		// ADR 0154 tier 3: binary patterns compiled.
		{"binary patterns, compiled", []string{`rule f(inputs: List<bytes>) -> List<string> {
    out: List<string> = [];
    for (data in inputs) {
        word = match (data) {
            <<n: u8, body: bytes(n - 1), rest: bytes>> -> "sized ${n} ${body.length()} ${rest.length()}",
            <<"GET ": utf8, len: u8, path: utf8(len)>> -> "get ${path}",
            <<a: u8, b: u8, c: u8, d: u8, e: u8, f: u8, g: u8, h: u8, i: u8, j: u16be>> -> "ten ${a + j}",
            <<big: i64be, half: bytes(big / 0)>> -> "never",
            <<w: i32be, tail: bytes(0 - w)>> -> "negated ${w} ${tail.length()}",
            _ -> "none"
        };
        out = append(out, word);
    }
    return out;
}`}, "f", map[string]Value{"inputs": List{Elems: []Value{
			Bytes{B: []byte{3, 'a', 'b', 'c', 'd'}},
			Bytes{B: []byte{0, 'x'}},
			Bytes{B: []byte("GET \x06/items")},
			Bytes{B: []byte("PUT \x02/x")},
			Bytes{B: []byte{'G', 'E', 'T', ' ', 1, 0xff}},
			Bytes{B: []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 0xff, 0xff}},
			Bytes{B: []byte{0xff, 0xff, 0xff, 0xfe, 'p', 'q'}},
			Bytes{B: []byte{0, 0, 0, 0, 0, 0, 0, 9}},
		}}}},
		// ADR 0154 tier 2: floats in slots, unboxed.
		{"floats unboxed", []string{`rule f(x: float, y: float, xs: List<float>) -> List<string> {
    sum: float = 0.0;
    big: float = 1.0;
    for (v in xs) {
        sum = sum + v * v - y / 4.0;
        big = big * v;
    }
    half = sum / 2.0;
    neg = 0.0 - half;
    zero = 0.0 * neg;
    return ["${sum}", "${half}", "${neg}", "${zero}", "${big}", "${sum < half}", "${x > y}", "${x <= 1.5}",
        "${x % 1.0}", "${sum + 1.5}", "${2.5 * x}"];
}`}, "f", map[string]Value{"x": Float(1.5), "y": Float(0.5), "xs": List{Elems: []Value{Float(1.25), Float(-2), Float(3.5)}}}},
		{"a float that overflows", []string{`rule f(x: float) -> float {
    y: float = x;
    i: int = 0;
    while (i < 3) {
        y = y * y;
        i = i + 1;
    }
    return y;
}`}, "f", map[string]Value{"x": Float(1e200)}},
		{"a float divided by zero", []string{`rule f(x: float, z: float) -> float {
    return x / (z - z);
}`}, "f", map[string]Value{"x": Float(1), "z": Float(2)}},
		{"a float local divided by a zero local", []string{`rule f(x: float, z: float) -> float {
    return x % z;
}`}, "f", map[string]Value{"x": Float(1), "z": Float(0)}},
		// ADR 0154 tier 1: nodes compiled since ADR 0115.
		{"unary minus", []string{`rule f(a: int, x: float) -> List<string> {
    return ["${-a}", "${-(a + 1)}", "${-x}", "${-(-a)}"];
}`}, "f", map[string]Value{"a": Int(70000), "x": Float(2.5)}},
		{"unary minus overflow", []string{`rule f(a: int) -> int {
    b = a - 1;
    return -(b - 9223372036854775807);
}`}, "f", map[string]Value{"a": Int(0)}},
		{"match values", []string{`enum Shade {
    Light,
    Dark
}`, `rule f(n: int, s: Shade) -> List<string> {
    word = match (n % 3) {
        0 -> "fizz",
        1 -> "one",
        other -> "${other} left"
    };
    shade = match (s) {
        Shade.Light -> "light",
        Shade.Dark -> "dark"
    };
    return [word, shade, label(n)];
}

private {
    label(n: int) -> string {
        return match (n > 10) {
            true -> {
                big = n * 2;
                return "big ${big}";
            },
            false -> "small"
        }
    }
}`}, "f", map[string]Value{"n": Int(14), "s": EnumValue{TypeName: "Shade", Variant: "Dark"}}},
		{"map literals", []string{`rule f(a: string, b: string) -> Map<string, int> {
    return [a: 1, b: 2, "${a}${b}": 3];
}`}, "f", map[string]Value{"a": Str("x"), "b": Str("y")}},
		{"a repeated map key", []string{`rule f(a: string, b: string) -> Map<string, int> {
    return [a: 1, b: 2];
}`}, "f", map[string]Value{"a": Str("x"), "b": Str("x")}},
		{"field chains", []string{`model Inner {
    n: int;
    tags: List<string>;
}`, `model Outer {
    inner: Inner;
    name: string;
}`, `rule f(k: int) -> List<int> {
    o = Outer(inner: Inner(n: k, tags: ["a", "b"]), name: "outer");
    return [o.inner.n, o.inner.tags.length(), o.name.length(), Outer(inner: o.inner, name: "x").inner.n + 1];
}`}, "f", map[string]Value{"k": Int(7)}},
		// ADR 0161 §3: typed code, and where it meets code that isn't.
		{"a ? inside arithmetic", []string{`conversion f(rs: List<Result<int, string>>) -> Result<int, string> {
    total: int = 0;
    for (r in rs) {
        total = total + (r?) * 2;
    }
    return Ok(total);
}`}, "f", map[string]Value{"rs": List{Elems: []Value{Result{Ok: true, Value: Int(3)}, Result{Ok: false, Value: Str("bad")}, Result{Ok: true, Value: Int(4)}}}}},
		{"a ? inside a condition", []string{`conversion f(r: Result<int, string>, s: Result<bool, string>) -> Result<string, string> {
    i: int = 0;
    while (i < (r?) && !(s?)) {
        i = i + 1;
    }
    if (i > (r?) - 1) {
        return Ok("ran ${i}");
    }
    return Ok("short");
}`}, "f", map[string]Value{"r": Result{Ok: true, Value: Int(4)}, "s": Result{Ok: false, Value: Str("no")}}},
		{"bool locals", []string{`rule f(n: int, flag: bool) -> List<string> {
    done: bool = false;
    i: int = 0;
    seen = !flag;
    while (!done) {
        i = i + 1;
        done = i >= n || (flag && i == 2);
        both = done == seen;
    }
    return ["${i}", "${done}", "${seen}", "${done != flag}"];
}`}, "f", map[string]Value{"n": Int(5), "flag": Bool(true)}},
		{"an int parameter passed on", []string{`conversion f(n: int, x: float) -> List<string> {
    return ["${g(n)}", "${g(n + 1)}", "${h(x)}", "${n}"];
}

private {
    g(m: int) -> int {
        return m;
    }

    h(y: float) -> float {
        return y * 2.0;
    }
}`}, "f", map[string]Value{"n": Int(1 << 40), "x": Float(0.75)}},
		// ADR 0161 §5: calls pass numbers, and get them back, unboxed.
		{"numbers passed and returned", []string{`conversion f(n: int, x: float, r: Result<int, string>) -> Result<List<string>, string> {
    total: int = 0;
    i: int = 0;
    while (i < n) {
        total = total + scaled(by: i, base: total % 7) + maybe(i);
        i = i + 1;
    }
    half = halve(x) * 2.0;
    return Ok(["${total}", "${half}", "${even(total)}", "${even(n) && even(total + 1)}", "${scaled(2, (r?) + 1)}", "${firstAbove(n, 3)}", "${maybe(None)}"]);
}

private {
    scaled(base: int, by: int) -> int {
        return base * 10 + by;
    }

    maybe(n: int | None) -> int {
        return n ?? 100;
    }

    halve(y: float) -> float {
        return y / 2.0;
    }

    even(n: int) -> bool {
        return n % 2 == 0;
    }

    firstAbove(n: int, floor: int) -> int {
        i: int = 0;
        while (i < n) {
            if (i > floor) {
                return i * 1000;
            }
            i = i + 1;
        }
        return 0 - 1;
    }
}`}, "f", map[string]Value{"n": Int(6), "x": Float(3.5), "r": Result{Ok: true, Value: Int(70000)}}},
		{"a callee that faults or returns early", []string{`conversion f(n: int, r: Result<int, string>) -> Result<int, string> {
    a = (g(r)?) + 1;
    return Ok(a + h(n));
}

private {
    g(r: Result<int, string>) -> Result<int, string> {
        v = r?;
        return Ok(v);
    }

    h(n: int) -> int {
        return n * n;
    }
}`, `rule unused() -> int {
    return 0;
}`}, "f", map[string]Value{"n": Int(1 << 40), "r": Result{Ok: true, Value: Int(1)}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var files []*syntax.File
			for _, s := range c.src {
				f, errs := parser.Parse(s)
				if len(errs) > 0 {
					t.Fatalf("parse: %v", errs)
				}
				files = append(files, f)
			}
			universe, _ := types.BuildUniverse(files)
			if diags := checker.Check(files, nil); len(diags) > 0 {
				t.Fatalf("check: %v", diags)
			}
			run := func(walk bool) (Value, *Fault) {
				in := newTestInterp(universe, nil)
				in.walkOnly = walk
				// Twice, so the second run reads the slots the first set.
				first, firstFault := in.Call(context.Background(), c.call, c.args)
				v, f := in.Call(context.Background(), c.call, c.args)
				if (firstFault == nil) != (f == nil) || (f == nil && !Equal(first, v)) {
					t.Fatalf("a second run gave %v / %v, the first %v / %v", v, f, first, firstFault)
				}
				return v, f
			}
			walked, walkFault := run(true)
			compiled, compiledFault := run(false)
			if (walkFault == nil) != (compiledFault == nil) {
				t.Fatalf("tree walk %v / %v, compiled %v / %v", walked, walkFault, compiled, compiledFault)
			}
			if walkFault != nil {
				if walkFault.Message != compiledFault.Message {
					t.Fatalf("fault: tree walk %q, compiled %q", walkFault.Message, compiledFault.Message)
				}
				return
			}
			if !Equal(walked, compiled) || walked.String() != compiled.String() {
				t.Fatalf("tree walk %s, compiled %s", walked, compiled)
			}
		})
	}
}
