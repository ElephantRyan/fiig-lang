package runtime

import (
	"unicode/utf8"

	"fiig-lang/compiler/syntax"
	"fiig-lang/compiler/types"
)

// ADR 0154 tier 3: a JSON decoder built once per type. decodeJSON reads a
// body twice: readJSON builds a tree of the whole of it, and decodeJSON walks
// the tree against the type, resolving every field's type again on every
// call. A jsonDec reads the bytes straight into Values, with each model's
// field types resolved once, when its decoder is built.
//
// The fast path only ever succeeds. Anything it doesn't handle, or input
// that isn't JSON or doesn't fit, makes it give up, and the caller decodes
// again the old way, so every error, and every value of a type it doesn't
// handle, is exactly what readJSON and decodeJSON produce.

// A jsonDec decodes one value at r.at. ok false means "decode this the old
// way": the input may still be fine.
type jsonDec interface {
	decode(r *jsonReader, depth int) (v Value, ok bool)
}

// decodeJSONBytes is readJSON then decodeJSON, through t's jsonDec when the
// bytes are JSON that fits t.
func (in *Interp) decodeJSONBytes(data []byte, t types.Type) (Value, error) {
	if v, ok := in.DecodeBodyFast(data, t); ok {
		return v, nil
	}
	raw, err := readJSON(data)
	if err != nil {
		return nil, err
	}
	return decodeJSON(raw, t, in.fieldType, "")
}

// DecodeBodyFast decodes data into t with t's jsonDec. ok is true only when
// data is JSON that fits t, and the value is then what ReadJSON then
// DecodeBodyJSON would give; ok false says nothing about data, and the
// caller reads it the old way, for the old way's errors.
func (in *Interp) DecodeBodyFast(data []byte, t types.Type) (Value, bool) {
	if !utf8.Valid(data) {
		return nil, false
	}
	r := &jsonReader{data: data}
	r.space()
	v, ok := in.jsonDecoder(t).decode(r, 0)
	if !ok {
		return nil, false
	}
	r.space()
	return v, r.at == len(data)
}

// jsonDecoder is t's decoder, built the first time t is asked for and kept
// when t has a key (jsonDecoderKey).
func (in *Interp) jsonDecoder(t types.Type) jsonDec {
	key, cacheable := jsonDecoderKey(t)
	if cacheable {
		if d, ok := in.jsonDecoders.Load(key); ok {
			return d.(jsonDec)
		}
	}
	in.jsonBuildMu.Lock()
	defer in.jsonBuildMu.Unlock()
	d := in.buildJSONDecoder(t, map[*syntax.ModelDecl]*modelDec{})
	if cacheable {
		in.jsonDecoders.Store(key, d)
	}
	return d
}

// jsonDecoderKey is a comparable key for t, when t is made only of the
// shapes buildJSONDecoder handles itself.
func jsonDecoderKey(t types.Type) (any, bool) {
	type listKey struct{ elem any }
	type optionalKey struct{ inner any }
	switch t := t.(type) {
	case types.Primitive:
		return t.Name, true
	case types.Named:
		if _, ok := t.Decl.(*syntax.ModelDecl); ok {
			return t.Decl, true
		}
	case types.Generic:
		if t.Name == "List" && len(t.Args) == 1 {
			if k, ok := jsonDecoderKey(t.Args[0]); ok {
				return listKey{k}, true
			}
		}
	case types.Union:
		if inner, ok := optionalOf(t); ok {
			if k, ok := jsonDecoderKey(inner); ok {
				return optionalKey{k}, true
			}
		}
	}
	return nil, false
}

// optionalOf is T for `T | None`.
func optionalOf(u types.Union) (types.Type, bool) {
	var inner types.Type
	hasNone := false
	for _, m := range u.Members {
		if _, isNone := m.(types.NoneType); isNone {
			hasNone = true
			continue
		}
		if inner != nil {
			return nil, false
		}
		inner = m
	}
	return inner, hasNone && inner != nil
}

// buildJSONDecoder builds t's decoder. models holds the models being built,
// so a model that holds itself (`children: List<Node>`) refers to its own
// decoder. in.jsonBuildMu is held.
func (in *Interp) buildJSONDecoder(t types.Type, models map[*syntax.ModelDecl]*modelDec) jsonDec {
	switch t := t.(type) {
	case types.Primitive:
		switch t.Name {
		case "int":
			return intDec{}
		case "string":
			return stringDec{}
		case "bool":
			return boolDec{}
		}
	case types.Named:
		if decl, ok := t.Decl.(*syntax.ModelDecl); ok {
			return in.buildModelDecoder(decl, models)
		}
	case types.Generic:
		if t.Name == "List" && len(t.Args) == 1 {
			return listDec{elem: in.buildJSONDecoder(t.Args[0], models)}
		}
	case types.Union:
		if inner, ok := optionalOf(t); ok {
			return optionalDec{inner: in.buildJSONDecoder(inner, models)}
		}
	}
	return treeDec{in: in, t: t}
}

func (in *Interp) buildModelDecoder(decl *syntax.ModelDecl, models map[*syntax.ModelDecl]*modelDec) jsonDec {
	if d, ok := in.jsonDecoders.Load(any(decl)); ok {
		return d.(jsonDec)
	}
	if d, ok := models[decl]; ok {
		return d
	}
	d := &modelDec{decl: decl, byName: map[string]int{}}
	models[decl] = d
	all := decl.AllFields()
	d.fast = len(all) <= 64 // seen is a uint64
	for i, f := range all {
		ft, ok := in.fieldType(decl, f.Type)
		if !ok {
			d.fast = false
			continue
		}
		d.fields = append(d.fields, modelField{name: f.Name, optional: IsOptional(ft), dec: in.buildJSONDecoder(ft, models)})
		d.byName[f.JSONName()] = i
	}
	if len(d.fields) != len(all) {
		d.fast = false
	}
	in.jsonDecoders.Store(any(decl), jsonDec(d))
	return d
}

// treeDec decodes a value of a type no other decoder handles the old way:
// read into a tree, then decodeJSON.
type treeDec struct {
	in *Interp
	t  types.Type
}

func (d treeDec) decode(r *jsonReader, depth int) (Value, bool) {
	raw, err := r.value(depth)
	if err != nil {
		return nil, false
	}
	v, err := decodeJSON(raw, d.t, d.in.fieldType, "")
	return v, err == nil
}

type intDec struct{}

func (intDec) decode(r *jsonReader, _ int) (Value, bool) {
	n := jsonNumberLength(r.data[r.at:])
	if n == 0 {
		return nil, false
	}
	text := r.data[r.at : r.at+n]
	v, ok := plainInt(text)
	if !ok {
		i, err := jsonInt(string(text))
		if err != nil {
			return nil, false
		}
		v = i
	}
	r.at += n
	return intValue(v), true
}

// plainInt reads text written as plain digits, with an optional minus and
// at most 18 of them, so it can't overflow; ok false for anything else,
// which jsonInt reads.
func plainInt(text []byte) (int64, bool) {
	neg := len(text) > 0 && text[0] == '-'
	digits := text
	if neg {
		digits = text[1:]
	}
	if len(digits) == 0 || len(digits) > 18 {
		return 0, false
	}
	var n int64
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	if neg {
		n = -n
	}
	return n, true
}

type stringDec struct{}

func (stringDec) decode(r *jsonReader, _ int) (Value, bool) {
	if r.at >= len(r.data) || r.data[r.at] != '"' {
		return nil, false
	}
	s, err := r.string()
	if err != nil {
		return nil, false
	}
	return Str(s), true
}

type boolDec struct{}

func (boolDec) decode(r *jsonReader, _ int) (Value, bool) {
	switch {
	case r.literal("true"):
		return Bool(true), true
	case r.literal("false"):
		return Bool(false), true
	}
	return nil, false
}

// literal reads text at r.at, reporting whether it was there.
func (r *jsonReader) literal(text string) bool {
	if len(r.data)-r.at < len(text) || string(r.data[r.at:r.at+len(text)]) != text {
		return false
	}
	r.at += len(text)
	return true
}

type optionalDec struct{ inner jsonDec }

func (d optionalDec) decode(r *jsonReader, depth int) (Value, bool) {
	if r.literal("null") {
		return None{}, true
	}
	return d.inner.decode(r, depth)
}

type listDec struct{ elem jsonDec }

func (d listDec) decode(r *jsonReader, depth int) (Value, bool) {
	if depth > maxJSONDepth || r.at >= len(r.data) || r.data[r.at] != '[' {
		return nil, false
	}
	r.at++
	elems := make([]Value, 0, 8) // most lists a request carries are short
	r.space()
	if r.at < len(r.data) && r.data[r.at] == ']' {
		r.at++
		return List{Elems: elems}, true
	}
	for {
		r.space()
		v, ok := d.elem.decode(r, depth+1)
		if !ok {
			return nil, false
		}
		elems = append(elems, v)
		r.space()
		if r.at < len(r.data) && r.data[r.at] == ',' {
			r.at++
			continue
		}
		if r.at < len(r.data) && r.data[r.at] == ']' {
			r.at++
			return List{Elems: elems[:len(elems):len(elems)]}, true
		}
		return nil, false
	}
}

// modelDec decodes a model's object. fast is false when it can't: a field
// whose type doesn't resolve, which decodeJSON reports, or more fields
// than seen can count.
type modelDec struct {
	decl   *syntax.ModelDecl
	fields []modelField
	byName map[string]int // a field's JSON name, to its index in fields
	fast   bool
}

type modelField struct {
	name     string
	optional bool
	dec      jsonDec
}

func (d *modelDec) decode(r *jsonReader, depth int) (Value, bool) {
	if !d.fast || depth > maxJSONDepth || r.at >= len(r.data) || r.data[r.at] != '{' {
		return nil, false
	}
	r.at++
	fields := make(map[string]Value, len(d.fields))
	var seen uint64
	var unknown []string // members the model doesn't have, for the duplicate check
	r.space()
	if r.at < len(r.data) && r.data[r.at] == '}' {
		r.at++
	} else {
		for {
			r.space()
			name, ok := r.plainName()
			if !ok {
				return nil, false
			}
			r.space()
			if r.at >= len(r.data) || r.data[r.at] != ':' {
				return nil, false
			}
			r.at++
			r.space()
			if i, known := d.byName[string(name)]; known {
				if seen&(1<<i) != 0 {
					return nil, false // a duplicate: readJSON's error
				}
				seen |= 1 << i
				v, ok := d.fields[i].dec.decode(r, depth+1)
				if !ok {
					return nil, false
				}
				fields[d.fields[i].name] = v
			} else {
				n := string(name)
				for _, u := range unknown {
					if u == n {
						return nil, false
					}
				}
				unknown = append(unknown, n)
				if _, err := r.value(depth + 1); err != nil {
					return nil, false
				}
			}
			r.space()
			if r.at < len(r.data) && r.data[r.at] == ',' {
				r.at++
				continue
			}
			if r.at < len(r.data) && r.data[r.at] == '}' {
				r.at++
				break
			}
			return nil, false
		}
	}
	for i, f := range d.fields {
		if seen&(1<<i) == 0 {
			if !f.optional {
				return nil, false // decodeJSON names the missing field
			}
			fields[f.name] = None{}
		}
	}
	return Record{TypeName: d.decl.Name, Fields: fields, Decl: d.decl}, true
}

// plainName reads a member name with no escapes in it, returning its bytes
// without copying them; ok false for anything else, which readJSON reads.
func (r *jsonReader) plainName() ([]byte, bool) {
	if r.at >= len(r.data) || r.data[r.at] != '"' {
		return nil, false
	}
	for i := r.at + 1; i < len(r.data); i++ {
		switch c := r.data[i]; {
		case c == '"':
			name := r.data[r.at+1 : i]
			r.at = i + 1
			return name, true
		case c == '\\' || c < 0x20:
			return nil, false
		}
	}
	return nil, false
}
