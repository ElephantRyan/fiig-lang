package runtime

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"strings"
	"testing"

	"fiig-lang/compiler/checker"
	"fiig-lang/compiler/parser"
	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// ADR 0115 §2 and ADR 0154 §4: the workloads the interpreter's speed is
// judged by. Run with
//
//	go test ./compiler/runtime -run '^$' -bench . -benchmem
//
// and compare against the numbers in ADR 0154's results section. Each
// workload's allocations are also checked on every test run, against
// testdata/bench.json (alloc_gate_test.go).

// A workloadRun is a workload ready to call: entry with args, on in.
// bytes is the input's size, for workloads measured in bytes a second.
type workloadRun struct {
	in    *Interp
	entry string
	args  map[string]Value
	bytes int64
}

// workloads is every workload, by the name the benchmarks and
// testdata/bench.json use.
var workloads = []struct {
	name  string
	build func(testing.TB) workloadRun
}{
	{"bytes", workloadBytes},
	{"build", workloadBuild},
	{"records", workloadRecords},
	{"murmur2", workloadMurmur2},
	{"calls", workloadCalls},
	{"parse", workloadParse},
	{"while", workloadWhile},
	{"json", workloadJson},
	{"floats", workloadFloats},
	{"enums", workloadEnums},
	{"forms", workloadForms},
}

func BenchmarkBytes(b *testing.B)   { benchWorkload(b, workloadBytes) }
func BenchmarkBuild(b *testing.B)   { benchWorkload(b, workloadBuild) }
func BenchmarkRecords(b *testing.B) { benchWorkload(b, workloadRecords) }
func BenchmarkMurmur2(b *testing.B) { benchWorkload(b, workloadMurmur2) }
func BenchmarkCalls(b *testing.B)   { benchWorkload(b, workloadCalls) }
func BenchmarkParse(b *testing.B)   { benchWorkload(b, workloadParse) }
func BenchmarkWhile(b *testing.B)   { benchWorkload(b, workloadWhile) }
func BenchmarkJson(b *testing.B)    { benchWorkload(b, workloadJson) }
func BenchmarkFloats(b *testing.B)  { benchWorkload(b, workloadFloats) }
func BenchmarkEnums(b *testing.B)   { benchWorkload(b, workloadEnums) }
func BenchmarkForms(b *testing.B)   { benchWorkload(b, workloadForms) }

func benchWorkload(b *testing.B, build func(testing.TB) workloadRun) {
	w := build(b)
	if w.bytes > 0 {
		b.SetBytes(w.bytes)
	}
	benchCall(b, w.in, w.entry, w.args)
}

// run calls the workload once, failing tb on a fault or an Err, so a
// workload can't get cheaper by failing early.
func (w workloadRun) run(tb testing.TB) {
	v, f := w.in.Call(context.Background(), w.entry, w.args)
	if f != nil {
		tb.Fatalf("%s: %s", w.entry, f.Message)
	}
	if r, ok := v.(Result); ok && !r.Ok {
		tb.Fatalf("%s: %s", w.entry, r)
	}
}

// benchInterp parses and checks srcs as one package and returns an
// interpreter for it.
func benchInterp(b testing.TB, srcs ...string) *Interp {
	b.Helper()
	var files []*syntax.File
	for _, s := range srcs {
		f, errs := parser.Parse(s)
		if len(errs) > 0 {
			b.Fatalf("parse: %v", errs)
		}
		files = append(files, f)
	}
	universe, conflicts := types.BuildUniverse(files)
	if len(conflicts) > 0 {
		b.Fatalf("name conflicts: %+v", conflicts)
	}
	if diags := checker.Check(files, nil); len(diags) > 0 {
		b.Fatalf("check: %v", diags)
	}
	return newTestInterp(universe, nil)
}

func benchCall(b *testing.B, in *Interp, name string, args map[string]Value) {
	b.Helper()
	for b.Loop() {
		v, f := in.Call(context.Background(), name, args)
		if f != nil {
			b.Fatalf("%s: %s", name, f.Message)
		}
		if r, ok := v.(Result); ok && !r.Ok {
			b.Fatalf("%s: %s", name, r)
		}
	}
}

// bytes: one add and one modulo a byte, over 1 MiB.
func workloadBytes(b testing.TB) workloadRun {
	data := make([]byte, 1<<20)
	for i := range data {
		data[i] = byte(i)
	}
	in := benchInterp(b, `rule walk(data: bytes) -> int {
    sum: int = 0;
    for (b in data) {
        sum = (sum + b) % 65521;
    }
    return sum;
}`)
	size := int64(len(data))
	return workloadRun{in: in, entry: "walk", args: map[string]Value{"data": Bytes{B: data}}, bytes: size}
}

// build: appending 10,000 elements to a list and 10,000 bytes to bytes.
func workloadBuild(b testing.TB) workloadRun {
	in := benchInterp(b, `rule build(n: int) -> int {
    list: List<int> = [];
    data: bytes = <<>>;
    i: int = 0;
    while (i < n) {
        list = append(list, i);
        data = <<data: bytes, i % 256: u8>>;
        i = i + 1;
    }
    return list.length() + data.length();
}`)
	return workloadRun{in: in, entry: "build", args: map[string]Value{"n": Int(10_000)}}
}

// records: building 10,000 models and reading their fields.
func workloadRecords(b testing.TB) workloadRun {
	in := benchInterp(b, `model Point {
    x: int;
    y: int;
}`, `rule records(n: int) -> int {
    total: int = 0;
    i: int = 0;
    while (i < n) {
        p = Point(x: i, y: i + 1);
        total = total + p.x * p.y % 7;
        i = i + 1;
    }
    return total;
}`)
	return workloadRun{in: in, entry: "records", args: map[string]Value{"n": Int(10_000)}}
}

// murmur2: com.degeneratedevelopment.kafka's partitioner (ADR 0113 §3), over 10,000 keys.
func workloadMurmur2(b testing.TB) workloadRun {
	data, err := os.ReadFile("../stdlib/bundled/kafka/src/Codec.fiig")
	if err != nil {
		b.Fatal(err)
	}
	// The codec group's murmur2 and its two helpers, as one conversion
	// and its private block, so the benchmark needs nothing else of the
	// package.
	src := string(data)
	block := func(start string) string {
		i := strings.Index(src, start)
		if i < 0 {
			b.Fatalf("Codec.fiig has no %q", start)
		}
		return src[i : i+strings.Index(src[i:], "\n    }\n")+7]
	}
	murmur := "conversion " + strings.TrimPrefix(block("    formula murmur2("), "    formula ")
	murmur = strings.ReplaceAll(murmur, "\n    ", "\n")
	helpers := "private {\n" + block("    mul32(") + "\n" + block("    xor32(") + "}\n"
	in := benchInterp(b, murmur+"\n"+helpers, `activity hashAll(keys: List<bytes>) -> int {
    total: int = 0;
    for (key in keys) {
        total = (total + murmur2(key)) % 1000000007;
    }
    return total;
}`)
	keys := make([]Value, 10_000)
	for i := range keys {
		keys[i] = Bytes{B: []byte(fmt.Sprintf("customer-%d", i))}
	}
	return workloadRun{in: in, entry: "hashAll", args: map[string]Value{"keys": List{Elems: keys}}}
}

// calls: an activity calling a conversion calling a private helper,
// 100,000 times.
func workloadCalls(b testing.TB) workloadRun {
	in := benchInterp(b, `conversion step(n: int) -> int {
    return twice(n) + 1;
}

private {
    twice(n: int) -> int {
        return n * 2;
    }
}`, `activity calls(n: int) -> int {
    total: int = 0;
    i: int = 0;
    while (i < n) {
        total = (total + step(i)) % 1000003;
        i = i + 1;
    }
    return total;
}`)
	return workloadRun{in: in, entry: "calls", args: map[string]Value{"n": Int(100_000)}}
}

// parse: decoding 10,000 Postgres DataRow messages of three columns with
// binary patterns, the way com.degeneratedevelopment.postgres reads a result.
func workloadParse(b testing.TB) workloadRun {
	var stream []byte
	for i := range 10_000 {
		cols := [][]byte{[]byte(fmt.Sprint(i)), []byte("customer name"), []byte("2026-11-20")}
		body := binary.BigEndian.AppendUint16(nil, uint16(len(cols)))
		for _, c := range cols {
			body = binary.BigEndian.AppendUint32(body, uint32(len(c)))
			body = append(body, c...)
		}
		stream = append(stream, 'D')
		stream = binary.BigEndian.AppendUint32(stream, uint32(len(body)+4))
		stream = append(stream, body...)
	}
	in := benchInterp(b, `rule rows(stream: bytes) -> int {
    rest: bytes = stream;
    width: int = 0;
    while (rest.length() > 0) {
        match (rest) {
            <<68: u8, length: i32be, body: bytes(length - 4), more: bytes>> -> {
                cols: bytes = body.slice(2, body.length());
                while (cols.length() > 0) {
                    match (cols) {
                        <<n: i32be, value: bytes(n), after: bytes>> -> {
                            width = width + value.length();
                            cols = after;
                        },
                        _ -> {
                            return 0 - 1;
                        }
                    }
                }
                rest = more;
            },
            _ -> {
                return 0 - 1;
            }
        }
    }
    return width;
}`)
	size := int64(len(stream))
	return workloadRun{in: in, entry: "rows", args: map[string]Value{"stream": Bytes{B: stream}}, bytes: size}
}

// while: a counting loop over locals, 10 million times; the loop the
// enterprise audit measured (ADR 0154).
func workloadWhile(b testing.TB) workloadRun {
	in := benchInterp(b, `rule count(n: int) -> int {
    i: int = 0;
    sum: int = 0;
    while (i < n) {
        sum = sum + i % 7;
        i = i + 1;
    }
    return sum;
}`)
	return workloadRun{in: in, entry: "count", args: map[string]Value{"n": Int(10_000_000)}}
}

// json: decoding a 10 KB body into a model and encoding it again, as a
// request handler does.
func workloadJson(b testing.TB) workloadRun {
	var body strings.Builder
	body.WriteString(`{"id": "order-1", "items": [`)
	for i := range 100 {
		if i > 0 {
			body.WriteString(", ")
		}
		fmt.Fprintf(&body, `{"sku": "SKU-%05d", "quantity": %d, "note": "gift wrap, leave at the door"}`, i, i%9+1)
	}
	body.WriteString("]}")
	in := benchInterp(b, `model Item {
    sku: string;
    quantity: int;
    note: string;
}`, `model Order {
    id: string;
    items: List<Item>;
}`, `rule roundTrip(body: bytes) -> Result<int, JsonError> {
    order: Order = json.decode(body)?;
    return Ok(json.encode(order).length());
}`)
	data := []byte(body.String())
	return workloadRun{in: in, entry: "roundTrip", args: map[string]Value{"body": Bytes{B: data}}, bytes: int64(len(data))}
}

// floats: a sum of squares over a million floats.
func workloadFloats(b testing.TB) workloadRun {
	xs := make([]Value, 1_000_000)
	for i := range xs {
		xs[i] = Float(float64(i%1000) / 8)
	}
	in := benchInterp(b, `rule squares(xs: List<float>) -> float {
    sum: float = 0.0;
    for (x in xs) {
        sum = sum + x * x;
    }
    return sum;
}`)
	return workloadRun{in: in, entry: "squares", args: map[string]Value{"xs": List{Elems: xs}}}
}

// enums: choosing an enum value and matching on it, 100,000 times, as
// code that dispatches on a status does.
func workloadEnums(b testing.TB) workloadRun {
	in := benchInterp(b, `enum Level {
    Low,
    Mid,
    High
}`, `rule levels(n: int) -> int {
    total: int = 0;
    i: int = 0;
    while (i < n) {
        level = match (i % 3) {
            0 -> Level.Low,
            1 -> Level.Mid,
            _ -> Level.High
        };
        total = total + score(level);
        i = i + 1;
    }
    return total;
}

private {
    score(level: Level) -> int {
        return match (level) {
            Level.Low -> 1,
            Level.Mid -> 2,
            Level.High -> 3
        }
    }
}`)
	return workloadRun{in: in, entry: "levels", args: map[string]Value{"n": Int(100_000)}}
}

// forms: list forms over 10,000 orders: filtering, mapping, summing,
// grouping and sorting, as a report does.
func workloadForms(b testing.TB) workloadRun {
	orders := make([]Value, 10_000)
	for i := range orders {
		orders[i] = Record{TypeName: "Order", Fields: map[string]Value{
			"region": Str([]string{"north", "south", "east"}[i%3]), "quantity": Int(int64(i%7 + 1)), "cents": Int(int64(i%500 + 99)),
		}}
	}
	in := benchInterp(b, `model Order {
    region: string;
    quantity: int;
    cents: int;
}`, `rule report(orders: List<Order>) -> int {
    big = filter(o in orders): o.quantity * o.cents > 1000;
    totals = map(o in big): o.quantity * o.cents;
    regions = groupBy(o in orders): o.region;
    top = sorted(o in big): o.cents descending then o.quantity;
    north = count(o in orders): o.region == "north";
    total = sum(t in totals): t;
    return total + regions.length() + top.length() + north;
}`)
	return workloadRun{in: in, entry: "report", args: map[string]Value{"orders": List{Elems: orders}}}
}

// BenchmarkCallsTraced is BenchmarkCalls with a tracer that wants only
// gateway spans, as fiig serve's does at info (ADR 0150 §3a): none of
// these calls is a gateway, so it should cost what BenchmarkCalls does.
func BenchmarkCallsTraced(b *testing.B) {
	in := benchInterp(b, `conversion step(n: int) -> int {
    return twice(n) + 1;
}

private {
    twice(n: int) -> int {
        return n * 2;
    }
}`, `activity calls(n: int) -> int {
    total: int = 0;
    i: int = 0;
    while (i < n) {
        total = (total + step(i)) % 1000003;
        i = i + 1;
    }
    return total;
}`)
	in.Tracer = gatewaysOnly{}
	benchCall(b, in, "calls", map[string]Value{"n": Int(100_000)})
}

// BenchmarkGatewayCallsTraced is the cost a traced gateway call pays: a
// span per call, recorded into a request's counts.
func BenchmarkGatewayCallsTraced(b *testing.B) {
	for _, traced := range []bool{false, true} {
		name := "untraced"
		if traced {
			name = "traced"
		}
		b.Run(name, func(b *testing.B) {
			in := benchInterp(b, `gateway step(n: int) -> int requires Socket {
    return n + 1;
}`, `activity calls(n: int) -> int {
    total: int = 0;
    i: int = 0;
    while (i < n) {
        total = (total + step(i)) % 1000003;
        i = i + 1;
    }
    return total;
}`)
			if traced {
				in.Tracer = gatewaysOnly{}
			}
			benchCall(b, in, "calls", map[string]Value{"n": Int(10_000)})
		})
	}
}

type gatewaysOnly struct{}

func (gatewaysOnly) Wants(kind SpanKind) bool { return kind == SpanGateway }

func (gatewaysOnly) RecordSpan(ctx context.Context, s Span) { _ = ctx.Value(gatewaysOnly{}) }
