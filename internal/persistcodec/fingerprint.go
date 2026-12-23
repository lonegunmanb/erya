package persistcodec

import (
	"hash/maphash"
	"math"
	"reflect"
)

var fpSeed = maphash.MakeSeed()

type fpAcc struct {
	a uint64
	b uint64
}

func mixFP(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return x
}

func (a *fpAcc) seq(x uint64) {
	a.a = mixFP(a.a ^ x ^ 0x9e3779b97f4a7c15)
	a.b = mixFP(a.b + x + 0x517cc1b727220a95)
}

func (a *fpAcc) combine(e fpAcc) {
	a.a += mixFP(e.a)
	a.b ^= mixFP(e.b + 0x94d049bb133111eb)
}

// Fingerprint returns a deterministic structural hash of v. Map entries are
// combined order-independently while slices remain order-sensitive. It shares
// the same reflection schema cache as Marshal/Unmarshal so it stays cheap for
// large persisted actor states.
func Fingerprint(v any) uint64 {
	if v == nil {
		return 0
	}
	acc := fpAcc{a: 0x243f6a8885a308d3, b: 0x13198a2e03707344}
	fpValue(&acc, reflect.ValueOf(v), schemaFor(reflect.TypeOf(v)))
	return mixFP(acc.a ^ mixFP(acc.b))
}

func fpValue(acc *fpAcc, v reflect.Value, s *typeSchema) {
	switch s.kind {
	case kindBool:
		if v.Bool() {
			acc.seq(1)
		} else {
			acc.seq(0)
		}
	case kindInt:
		acc.seq(uint64(v.Int()))
	case kindUint:
		acc.seq(v.Uint())
	case kindFloat32:
		acc.seq(uint64(math.Float32bits(float32(v.Float()))))
	case kindFloat64:
		acc.seq(math.Float64bits(v.Float()))
	case kindString:
		acc.seq(maphash.String(fpSeed, v.String()))
	case kindBytes:
		if v.IsNil() {
			acc.seq(0x1111)
			return
		}
		b := v.Bytes()
		acc.seq(maphash.Bytes(fpSeed, b) ^ uint64(len(b))<<32 ^ 0x2222)
	case kindPtr:
		if v.IsNil() {
			acc.seq(0x3333)
			return
		}
		acc.seq(0x4444)
		fpValue(acc, v.Elem(), s.elem)
	case kindSlice:
		if v.IsNil() {
			acc.seq(0x5555)
			return
		}
		acc.seq(0x6666 ^ uint64(v.Len()))
		for i := 0; i < v.Len(); i++ {
			fpValue(acc, v.Index(i), s.elem)
		}
	case kindArray:
		acc.seq(0x7777 ^ uint64(v.Len()))
		for i := 0; i < v.Len(); i++ {
			fpValue(acc, v.Index(i), s.elem)
		}
	case kindMap:
		if v.IsNil() {
			acc.seq(0x8888)
			return
		}
		acc.seq(0x9999 ^ uint64(v.Len()))
		iter := v.MapRange()
		for iter.Next() {
			entry := fpAcc{a: 0xaaaaaaaaaaaaaaaa, b: 0xbbbbbbbbbbbbbbbb}
			entry.seq(maphash.String(fpSeed, iter.Key().String()))
			fpValue(&entry, iter.Value(), s.elem)
			acc.combine(entry)
		}
	case kindStruct:
		for _, f := range s.fields {
			fpValue(acc, v.Field(f.index), f.schema)
		}
	default:
		acc.seq(uint64(s.kind))
	}
}

// Hash is a streaming structural hasher used by hot persisted-state codecs to
// avoid reflection overhead while preserving order-independent map mixing.
type Hash struct {
	acc fpAcc
}

// NewHash starts a structural hash with the same domain separation as Fingerprint.
func NewHash() *Hash {
	return &Hash{acc: fpAcc{a: 0x243f6a8885a308d3, b: 0x13198a2e03707344}}
}

// Str hashes a string value.
func (h *Hash) Str(s string) {
	h.acc.seq(maphash.String(fpSeed, s))
}

// U64 hashes a uint64 value.
func (h *Hash) U64(v uint64) {
	h.acc.seq(v)
}

// I64 hashes an int value.
func (h *Hash) I64(v int) {
	h.acc.seq(uint64(v))
}

// Bool hashes a boolean value.
func (h *Hash) Bool(v bool) {
	if v {
		h.acc.seq(1)
	} else {
		h.acc.seq(0)
	}
}

// Entry hashes one map entry and combines it order-independently.
func (h *Hash) Entry(fn func(*Hash)) {
	e := Hash{acc: fpAcc{a: 0xaaaaaaaaaaaaaaaa, b: 0xbbbbbbbbbbbbbbbb}}
	fn(&e)
	h.acc.combine(e.acc)
}

// StartEntry begins an order-independent map entry hash without allocating a
// closure for hot persisted-state fingerprints.
func (h *Hash) StartEntry() Hash {
	return Hash{acc: fpAcc{a: 0xaaaaaaaaaaaaaaaa, b: 0xbbbbbbbbbbbbbbbb}}
}

// CombineEntry folds a completed map entry into h.
func (h *Hash) CombineEntry(e *Hash) {
	h.acc.combine(e.acc)
}

// Add hashes v through the reflection schema cache.
func (h *Hash) Add(v any) {
	if v == nil {
		h.acc.seq(0)
		return
	}
	fpValue(&h.acc, reflect.ValueOf(v), schemaFor(reflect.TypeOf(v)))
}

// Sum returns the final structural hash.
func (h *Hash) Sum() uint64 {
	return mixFP(h.acc.a ^ mixFP(h.acc.b))
}
