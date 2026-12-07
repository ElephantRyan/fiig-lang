package typedframes

import (
	"context"
	"testing"
	"time"
)

type Interp struct{ x int }

// E: B with the real engine's arguments, and a cancellation check each
// iteration against a context with a deadline.
type iexpr2 func(in *Interp, ctx context.Context, f *frame) (int64, *Fault)
type bexpr2 func(in *Interp, ctx context.Context, f *frame) (bool, *Fault)
type stmt2 func(in *Interp, ctx context.Context, f *frame) *Fault

func local2(i int) iexpr2 {
	return func(_ *Interp, _ context.Context, f *frame) (int64, *Fault) { return f.ints[i], nil }
}
func konst2(c int64) iexpr2 {
	return func(*Interp, context.Context, *frame) (int64, *Fault) { return c, nil }
}
func add2(l, r iexpr2) iexpr2 {
	return func(in *Interp, ctx context.Context, f *frame) (int64, *Fault) {
		a, fa := l(in, ctx, f)
		if fa != nil {
			return 0, fa
		}
		b, fb := r(in, ctx, f)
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
func mod2(l, r iexpr2) iexpr2 {
	return func(in *Interp, ctx context.Context, f *frame) (int64, *Fault) {
		a, fa := l(in, ctx, f)
		if fa != nil {
			return 0, fa
		}
		b, fb := r(in, ctx, f)
		if fb != nil {
			return 0, fb
		}
		if b == 0 {
			return 0, &Fault{"division by zero"}
		}
		return a % b, nil
	}
}
func less2(l, r iexpr2) bexpr2 {
	return func(in *Interp, ctx context.Context, f *frame) (bool, *Fault) {
		a, fa := l(in, ctx, f)
		if fa != nil {
			return false, fa
		}
		b, fb := r(in, ctx, f)
		if fb != nil {
			return false, fb
		}
		return a < b, nil
	}
}
func assign2(i int, v iexpr2) stmt2 {
	return func(in *Interp, ctx context.Context, f *frame) *Fault {
		n, fa := v(in, ctx, f)
		if fa != nil {
			return fa
		}
		f.ints[i] = n
		return nil
	}
}
func cancelled(ctx context.Context) *Fault {
	done := ctx.Done()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return &Fault{"cancelled"}
	default:
		return nil
	}
}
func while2(cond bexpr2, body []stmt2) stmt2 {
	return func(in *Interp, ctx context.Context, f *frame) *Fault {
		for {
			if fa := cancelled(ctx); fa != nil {
				return fa
			}
			ok, fa := cond(in, ctx, f)
			if fa != nil {
				return fa
			}
			if !ok {
				return nil
			}
			for _, s := range body {
				if fa := s(in, ctx, f); fa != nil {
					return fa
				}
			}
		}
	}
}

func BenchmarkE_RealArgsAndCancel(b *testing.B) {
	loop := while2(less2(local2(I), local2(NN)), []stmt2{
		assign2(SUM, add2(local2(SUM), mod2(local2(I), konst2(7)))),
		assign2(I, add2(local2(I), konst2(1))),
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	in := &Interp{}
	for range b.N {
		f := &frame{ints: make([]int64, 3)}
		f.ints[2] = N
		if fa := loop(in, ctx, f); fa != nil {
			b.Fatal(fa.msg)
		}
		if f.ints[1] != 29999994 {
			b.Fatal(f.ints[1])
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/N, "ns/iter")
}
