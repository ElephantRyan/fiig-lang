package typedframes

import (
	"math/bits"
	"testing"
)

// The loop: i := 0; sum := 0; while (i < n) { sum = sum + i % 7; i = i + 1 }
// with overflow faults on + and a zero check on %, as fiig has.

type Fault struct{ msg string }

var overflow = &Fault{"overflow"}

type frame struct {
	ints []int64
}

// B: typed closures, one per node.
type iexpr func(f *frame) (int64, *Fault)
type bexpr func(f *frame) (bool, *Fault)
type stmt func(f *frame) *Fault

func local(i int) iexpr   { return func(f *frame) (int64, *Fault) { return f.ints[i], nil } }
func konst(c int64) iexpr { return func(*frame) (int64, *Fault) { return c, nil } }
func add(l, r iexpr) iexpr {
	return func(f *frame) (int64, *Fault) {
		a, fa := l(f)
		if fa != nil {
			return 0, fa
		}
		b, fb := r(f)
		if fb != nil {
			return 0, fb
		}
		s := a + b
		if (a^s)&(b^s) < 0 {
			return 0, overflow
		}
		return s, nil
	}
}
func mod(l, r iexpr) iexpr {
	return func(f *frame) (int64, *Fault) {
		a, fa := l(f)
		if fa != nil {
			return 0, fa
		}
		b, fb := r(f)
		if fb != nil {
			return 0, fb
		}
		if b == 0 {
			return 0, &Fault{"division by zero"}
		}
		return a % b, nil
	}
}
func less(l, r iexpr) bexpr {
	return func(f *frame) (bool, *Fault) {
		a, fa := l(f)
		if fa != nil {
			return false, fa
		}
		b, fb := r(f)
		if fb != nil {
			return false, fb
		}
		return a < b, nil
	}
}
func assign(i int, v iexpr) stmt {
	return func(f *frame) *Fault {
		n, fa := v(f)
		if fa != nil {
			return fa
		}
		f.ints[i] = n
		return nil
	}
}
func while(cond bexpr, body []stmt) stmt {
	return func(f *frame) *Fault {
		for {
			ok, fa := cond(f)
			if fa != nil {
				return fa
			}
			if !ok {
				return nil
			}
			for _, s := range body {
				if fa := s(f); fa != nil {
					return fa
				}
			}
		}
	}
}

// C: the same, with leaves read in place (a node whose operands are a
// local or a constant reads them itself), as the current engine's intLeaf.
type leaf struct {
	slot    int
	c       int64
	isConst bool
}

func (l leaf) get(f *frame) int64 {
	if l.isConst {
		return l.c
	}
	return f.ints[l.slot]
}
func addLeaf(l leaf, r iexpr) iexpr {
	return func(f *frame) (int64, *Fault) {
		a := l.get(f)
		b, fb := r(f)
		if fb != nil {
			return 0, fb
		}
		s := a + b
		if (a^s)&(b^s) < 0 {
			return 0, overflow
		}
		return s, nil
	}
}
func addLeaves(l, r leaf) iexpr {
	return func(f *frame) (int64, *Fault) {
		a, b := l.get(f), r.get(f)
		s := a + b
		if (a^s)&(b^s) < 0 {
			return 0, overflow
		}
		return s, nil
	}
}
func modLeaves(l, r leaf) iexpr {
	return func(f *frame) (int64, *Fault) {
		a, b := l.get(f), r.get(f)
		if b == 0 {
			return 0, &Fault{"division by zero"}
		}
		return a % b, nil
	}
}
func lessLeaves(l, r leaf) bexpr {
	return func(f *frame) (bool, *Fault) { return l.get(f) < r.get(f), nil }
}

// D: C, plus an assignment of a two-leaf add fused into one closure, and
// a while whose condition is two leaves compared in the loop itself.
func assignAddLeaves(i int, l, r leaf) stmt {
	return func(f *frame) *Fault {
		a, b := l.get(f), r.get(f)
		s, c := bits.Add64(uint64(a), uint64(b), 0)
		_ = c
		if (a^int64(s))&(b^int64(s)) < 0 {
			return overflow
		}
		f.ints[i] = int64(s)
		return nil
	}
}
func whileLess(l, r leaf, body []stmt) stmt {
	return func(f *frame) *Fault {
		for l.get(f) < r.get(f) {
			for _, s := range body {
				if fa := s(f); fa != nil {
					return fa
				}
			}
		}
		return nil
	}
}

const N = 10_000_000

func run(b *testing.B, loop stmt) {
	for range b.N {
		f := &frame{ints: make([]int64, 3)} // i, sum, n
		f.ints[2] = N
		if fa := loop(f); fa != nil {
			b.Fatal(fa.msg)
		}
		if f.ints[1] != 29999994 {
			b.Fatal(f.ints[1])
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/N, "ns/iter")
}

const I, SUM, NN = 0, 1, 2

func BenchmarkB_TypedClosures(b *testing.B) {
	run(b, while(less(local(I), local(NN)), []stmt{
		assign(SUM, add(local(SUM), mod(local(I), konst(7)))),
		assign(I, add(local(I), konst(1))),
	}))
}

func BenchmarkC_TypedLeaves(b *testing.B) {
	i, sum, n, seven, one := leaf{slot: I}, leaf{slot: SUM}, leaf{slot: NN}, leaf{c: 7, isConst: true}, leaf{c: 1, isConst: true}
	run(b, while(lessLeaves(i, n), []stmt{
		assign(SUM, addLeaf(sum, modLeaves(i, seven))),
		assign(I, addLeaves(i, one)),
	}))
}

func BenchmarkD_Fused(b *testing.B) {
	i, sum, n, seven, one := leaf{slot: I}, leaf{slot: SUM}, leaf{slot: NN}, leaf{c: 7, isConst: true}, leaf{c: 1, isConst: true}
	run(b, whileLess(i, n, []stmt{
		assign(SUM, addLeaf(sum, modLeaves(i, seven))),
		assignAddLeaves(I, i, one),
	}))
}

func BenchmarkGo(b *testing.B) {
	for range b.N {
		var i, sum int64
		n := int64(N)
		for i < n {
			sum += i % 7
			i++
		}
		if sum != 29999994 {
			b.Fatal(sum)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/N, "ns/iter")
}
