package typedframes

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// F: typed closures taking only the frame; the frame carries the Interp
// and a stop flag that context.AfterFunc sets, read every iteration.
type tframe struct {
	ints []int64
	in   *Interp
	stop *atomic.Bool
}
type ie func(f *tframe) (int64, *Fault)
type be func(f *tframe) (bool, *Fault)
type st func(f *tframe) *Fault

func lF(i int) ie   { return func(f *tframe) (int64, *Fault) { return f.ints[i], nil } }
func kF(c int64) ie { return func(*tframe) (int64, *Fault) { return c, nil } }
func addF(l, r ie) ie {
	return func(f *tframe) (int64, *Fault) {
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
func modF(l, r ie) ie {
	return func(f *tframe) (int64, *Fault) {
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
func lessF(l, r ie) be {
	return func(f *tframe) (bool, *Fault) {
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
func setF(i int, v ie) st {
	return func(f *tframe) *Fault {
		n, fa := v(f)
		if fa != nil {
			return fa
		}
		f.ints[i] = n
		return nil
	}
}
func whileF(cond be, body []st) st {
	return func(f *tframe) *Fault {
		for {
			if f.stop.Load() {
				return &Fault{"cancelled"}
			}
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

func BenchmarkF_FrameOnlyAtomicStop(b *testing.B) {
	loop := whileF(lessF(lF(I), lF(NN)), []st{
		setF(SUM, addF(lF(SUM), modF(lF(I), kF(7)))),
		setF(I, addF(lF(I), kF(1))),
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	in := &Interp{}
	for range b.N {
		var stop atomic.Bool
		release := context.AfterFunc(ctx, func() { stop.Store(true) })
		f := &tframe{ints: make([]int64, 3), in: in, stop: &stop}
		f.ints[2] = N
		if fa := loop(f); fa != nil {
			b.Fatal(fa.msg)
		}
		release()
		if f.ints[1] != 29999994 {
			b.Fatal(f.ints[1])
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/N, "ns/iter")
}

func TestStopFlagStopsTheLoop(t *testing.T) {
	loop := whileF(lessF(lF(I), lF(NN)), []st{setF(I, addF(lF(I), kF(0)))}) // never ends
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	var stop atomic.Bool
	defer context.AfterFunc(ctx, func() { stop.Store(true) })()
	f := &tframe{ints: []int64{0, 0, 1}, stop: &stop}
	if fa := loop(f); fa == nil || fa.msg != "cancelled" {
		t.Fatal(fa)
	}
}
