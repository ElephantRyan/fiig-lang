package runtime

import (
	"unicode/utf8"

	"fiig-lang/compiler/syntax"
)

// ADR 0154 tier 3: a binary pattern compiled once, as a match arm is
// compiled, rather than read segment by segment on every match. It does
// what matchBytesPattern does, in the same order with the same outcomes,
// with three differences in how: a size reads the segments before it by
// position, not by name; an int segment is held as an int64, not boxed;
// and a match writes each name's slot directly, ints unboxed.

// A cpattern is a compiled binary pattern.
type cpattern struct {
	segs []cseg
}

// A cseg is one segment: its encoding, its literal if it has one, its
// size if it has one, and where what it reads goes.
type cseg struct {
	enc     syntax.Encoding
	literal syntax.Expr
	litLen  int64
	size    *csize
	// local is the local its name binds; at is -1 for `_` or a literal.
	local rlocal
	name  string
}

// A patVal is what a segment read: an int, or a bytes or utf8 view.
type patVal struct {
	n     int64
	v     Value
	isInt bool
}

// compileBytesPattern compiles p, whose names r has declared in the arm's
// scope.
func compileBytesPattern(p *syntax.BytesPattern, r *resolver) *cpattern {
	out := &cpattern{segs: make([]cseg, len(p.Segments))}
	// Each name read so far and its segment's position, for sizes.
	at := map[string]int{}
	for i, seg := range p.Segments {
		c := cseg{enc: seg.Encoding, literal: seg.Literal, local: rlocal{at: -1}, name: seg.Name}
		if seg.Encoding.Kind != syntax.SegInt {
			switch {
			case seg.Encoding.Size != nil:
				c.size = compileSize(seg.Encoding.Size, at)
			case seg.Literal != nil:
				c.litLen = int64(len(literalText(seg.Literal)))
			}
		}
		if seg.Literal == nil && seg.Name != "_" && seg.Name != "" {
			c.local = r.find(seg.Name)
			at[seg.Name] = i
		}
		out.segs[i] = c
	}
	return out
}

// A csize is a segment's size, computed from the segments read before
// it, as evalSize computes it. It is a tree a method walks rather than
// closures, so the segments read so far stay on the stack.
type csize struct {
	op    sizeOp
	n     int64
	ok    bool
	at    int
	binop syntax.BinaryOp
	l, r  *csize
}

type sizeOp uint8

const (
	sizeConst sizeOp = iota
	sizeRead
	sizeNeg
	sizeBinary
)

// compileSize is evalSize compiled: a name is the segment at its
// position, so reading it is an index.
func compileSize(e syntax.Expr, at map[string]int) *csize {
	if v, ok := constValue(e); ok {
		n, isInt := v.(Int)
		return &csize{op: sizeConst, n: int64(n), ok: isInt}
	}
	switch e := e.(type) {
	case *syntax.IntLit:
		n, err := syntax.IntValue(e.Text)
		return &csize{op: sizeConst, n: n, ok: err == nil}
	case *syntax.Ident:
		if i, ok := at[e.Name]; ok {
			return &csize{op: sizeRead, at: i}
		}
	case *syntax.ParenExpr:
		return compileSize(e.Inner, at)
	case *syntax.NegExpr:
		return &csize{op: sizeNeg, l: compileSize(e.Operand, at)}
	case *syntax.BinaryExpr:
		return &csize{op: sizeBinary, binop: e.Op, l: compileSize(e.Left, at), r: compileSize(e.Right, at)}
	}
	return &csize{op: sizeConst}
}

// eval is the size, or false for a non-match.
func (s *csize) eval(read []patVal) (int64, bool) {
	switch s.op {
	case sizeRead:
		if read[s.at].isInt {
			return read[s.at].n, true
		}
		n, ok := read[s.at].v.(Int)
		return int64(n), ok
	case sizeNeg:
		n, ok := s.l.eval(read)
		if !ok {
			return 0, false
		}
		return intNeg(n)
	case sizeBinary:
		l, ok1 := s.l.eval(read)
		r, ok2 := s.r.eval(read)
		if !ok1 || !ok2 {
			return 0, false
		}
		if (s.binop == syntax.OpDiv || s.binop == syntax.OpMod) && r == 0 {
			return 0, false
		}
		return intArith(s.binop, l, r)
	}
	return s.n, s.ok
}

// match is matchBytesPattern for p: whether v matches, and if it does,
// each name's value in its slot of env.
func (p *cpattern) match(v Value, env *Env) bool {
	b, ok := v.(Bytes)
	if !ok {
		return false
	}
	r := bitReader{data: b.B}
	var inline [8]patVal
	read := inline[:0]
	if len(p.segs) > len(inline) {
		read = make([]patVal, 0, len(p.segs))
	}
	for _, seg := range p.segs {
		enc := seg.enc
		var pv patVal
		if enc.Kind == syntax.SegInt {
			if r.remaining() < enc.Bits {
				return false
			}
			pv = patVal{n: r.readInt(enc), isInt: true}
		} else {
			var n int64
			switch {
			case seg.size != nil:
				size, ok := seg.size.eval(read)
				if !ok {
					return false
				}
				n = size
			case seg.literal != nil:
				n = seg.litLen
			default:
				n = int64(r.remaining() / 8)
			}
			if n < 0 || n > int64(r.remaining()/8) || r.pos%8 != 0 {
				return false
			}
			start := r.pos / 8
			view := b.B[start : start+int(n) : start+int(n)]
			r.pos += 8 * int(n)
			if enc.Kind == syntax.SegUTF8 {
				if !utf8.Valid(view) {
					return false
				}
				pv = patVal{v: Str(view)}
			} else {
				pv = patVal{v: Bytes{B: view}}
			}
		}
		if seg.literal != nil {
			lit := pv.v
			if pv.isInt {
				lit = Int(pv.n)
			}
			if !literalMatches(seg.literal, lit) {
				return false
			}
		}
		read = append(read, pv)
	}
	if r.remaining() != 0 {
		return false
	}
	for i, seg := range p.segs {
		if seg.local.at < 0 {
			continue
		}
		switch pv := read[i]; {
		case inNums(seg.local.lane):
			env.nums[seg.local.at] = pv.n
		case pv.isInt:
			env.slots[seg.local.at] = binding{name: seg.name, n: pv.n, isInt: true}
		default:
			env.slots[seg.local.at] = binding{name: seg.name, v: pv.v}
		}
	}
	return true
}
