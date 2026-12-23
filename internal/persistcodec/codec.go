// Package persistcodec provides a deterministic compact binary codec for
// persisted actor domain values. It supports the concrete data shapes used by
// internal domain state (structs, maps with string keys, slices, pointers,
// primitives) with cached per-type schemas.
package persistcodec

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"sync"
	"time"
)

const maxAlloc = 1 << 28

var (
	ErrUnsupported = errors.New("persistcodec: unsupported kind")
	ErrMalformed   = errors.New("persistcodec: malformed payload")
	timeType       = reflect.TypeOf(time.Time{})
)

// Marshal encodes v into a deterministic binary representation.
func Marshal(v any) ([]byte, error) {
	if v == nil {
		return nil, ErrUnsupported
	}
	e := encoder{out: make([]byte, 0, 4096)}
	if err := e.value(reflect.ValueOf(v)); err != nil {
		return nil, err
	}
	return e.out, nil
}

// Unmarshal decodes data into out, which must be a non-nil pointer.
func Unmarshal(data []byte, out any) error {
	rv := reflect.ValueOf(out)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return errors.New("persistcodec: out must be a non-nil pointer")
	}
	d := decoder{buf: data}
	s := schemaFor(rv.Type().Elem())
	if err := d.value(rv.Elem(), s); err != nil {
		return err
	}
	if d.off != len(d.buf) {
		return fmt.Errorf("%w: %d trailing bytes", ErrMalformed, len(d.buf)-d.off)
	}
	return nil
}

type kindCode uint8

const (
	kindBool kindCode = iota
	kindInt
	kindUint
	kindFloat32
	kindFloat64
	kindString
	kindBytes
	kindSlice
	kindArray
	kindMap
	kindPtr
	kindStruct
	kindUnsupported
)

type structField struct {
	index  int
	name   string
	schema *typeSchema
}

type typeSchema struct {
	typ     reflect.Type
	kind    kindCode
	elem    *typeSchema
	fields  []structField
	errText string
}

var schemaCache sync.Map // map[reflect.Type]*typeSchema

func schemaFor(t reflect.Type) *typeSchema {
	if cached, ok := schemaCache.Load(t); ok {
		return cached.(*typeSchema)
	}
	s := buildSchema(t)
	actual, _ := schemaCache.LoadOrStore(t, s)
	return actual.(*typeSchema)
}

func buildSchema(t reflect.Type) *typeSchema {
	s := &typeSchema{typ: t}
	if t == timeType {
		s.kind = kindUnsupported
		s.errText = "time.Time requires explicit persisted fields"
		return s
	}
	switch t.Kind() {
	case reflect.Bool:
		s.kind = kindBool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		s.kind = kindInt
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		s.kind = kindUint
	case reflect.Float32:
		s.kind = kindFloat32
	case reflect.Float64:
		s.kind = kindFloat64
	case reflect.String:
		s.kind = kindString
	case reflect.Pointer:
		s.kind = kindPtr
		s.elem = schemaFor(t.Elem())
	case reflect.Slice:
		elem := schemaFor(t.Elem())
		if t.Elem().Kind() == reflect.Uint8 {
			s.kind = kindBytes
		} else {
			s.kind = kindSlice
			s.elem = elem
		}
	case reflect.Array:
		s.kind = kindArray
		s.elem = schemaFor(t.Elem())
	case reflect.Map:
		s.kind = kindMap
		if t.Key().Kind() != reflect.String {
			s.errText = fmt.Sprintf("map key kind %s", t.Key().Kind())
			break
		}
		s.elem = schemaFor(t.Elem())
	case reflect.Struct:
		s.kind = kindStruct
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			if sf.PkgPath != "" || sf.Tag.Get("persist") == "-" {
				continue
			}
			s.fields = append(s.fields, structField{
				index:  i,
				name:   sf.Name,
				schema: schemaFor(sf.Type),
			})
		}
	default:
		s.kind = kindUnsupported
		s.errText = t.Kind().String()
	}
	return s
}

type encoder struct {
	out []byte
}

func (e *encoder) value(v reflect.Value) error {
	return e.encode(v, schemaFor(v.Type()))
}

func (e *encoder) encode(v reflect.Value, s *typeSchema) error { //nolint:gocognit,funlen // Exhaustive tagless schema encoder keeps framing linear per kind.
	switch s.kind {
	case kindBool:
		if v.Bool() {
			e.out = append(e.out, 1)
		} else {
			e.out = append(e.out, 0)
		}
	case kindInt:
		e.out = binary.AppendVarint(e.out, v.Int())
	case kindUint:
		e.out = binary.AppendUvarint(e.out, v.Uint())
	case kindFloat32:
		e.out = binary.LittleEndian.AppendUint32(e.out, math.Float32bits(float32(v.Float())))
	case kindFloat64:
		e.out = binary.LittleEndian.AppendUint64(e.out, math.Float64bits(v.Float()))
	case kindString:
		e.appendString(v.String())
	case kindBytes:
		if v.IsNil() {
			e.out = binary.AppendUvarint(e.out, 0)
			return nil
		}
		b := v.Bytes()
		e.out = binary.AppendUvarint(e.out, uint64(len(b))+1)
		e.out = append(e.out, b...)
	case kindPtr:
		if v.IsNil() {
			e.out = append(e.out, 0)
			return nil
		}
		e.out = append(e.out, 1)
		return e.encode(v.Elem(), s.elem)
	case kindSlice:
		if v.IsNil() {
			e.out = binary.AppendUvarint(e.out, 0)
			return nil
		}
		e.out = binary.AppendUvarint(e.out, uint64(v.Len())+1) //nolint:gosec // Len is non-negative; +1 preserves nil-vs-empty distinction.
		for i := 0; i < v.Len(); i++ {
			if err := e.encode(v.Index(i), s.elem); err != nil {
				return fmt.Errorf("%s[%d]: %w", s.typ.String(), i, err)
			}
		}
	case kindArray:
		for i := 0; i < v.Len(); i++ {
			if err := e.encode(v.Index(i), s.elem); err != nil {
				return fmt.Errorf("%s[%d]: %w", s.typ.String(), i, err)
			}
		}
	case kindMap:
		if s.errText != "" {
			return fmt.Errorf("%w: map key kind %s", ErrUnsupported, s.errText)
		}
		if v.IsNil() {
			e.out = binary.AppendUvarint(e.out, 0)
			return nil
		}
		type entry struct {
			key string
			val reflect.Value
		}
		entries := make([]entry, 0, v.Len())
		iter := v.MapRange()
		for iter.Next() {
			entries = append(entries, entry{key: iter.Key().String(), val: iter.Value()})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].key < entries[j].key })
		e.out = binary.AppendUvarint(e.out, uint64(len(entries))+1)
		for _, ent := range entries {
			e.appendString(ent.key)
			if err := e.encode(ent.val, s.elem); err != nil {
				return fmt.Errorf("%s[%q]: %w", s.typ.String(), ent.key, err)
			}
		}
	case kindStruct:
		for _, f := range s.fields {
			if err := e.encode(v.Field(f.index), f.schema); err != nil {
				return fmt.Errorf("%s.%s: %w", s.typ.Name(), f.name, err)
			}
		}
	default:
		if s.errText != "" && s.kind == kindUnsupported {
			return fmt.Errorf("%w: %s", ErrUnsupported, s.errText)
		}
		return fmt.Errorf("%w: %s", ErrUnsupported, s.typ.Kind())
	}
	return nil
}

func (e *encoder) appendString(s string) {
	e.out = binary.AppendUvarint(e.out, uint64(len(s)))
	e.out = append(e.out, s...)
}

type decoder struct {
	buf []byte
	off int
}

func (d *decoder) byte() (byte, error) {
	if d.off >= len(d.buf) {
		return 0, ErrMalformed
	}
	b := d.buf[d.off]
	d.off++
	return b, nil
}

func (d *decoder) uvarint() (uint64, error) {
	if d.off >= len(d.buf) {
		return 0, ErrMalformed
	}
	v, n := binary.Uvarint(d.buf[d.off:])
	if n <= 0 {
		return 0, ErrMalformed
	}
	d.off += n
	return v, nil
}

func (d *decoder) varint() (int64, error) {
	if d.off >= len(d.buf) {
		return 0, ErrMalformed
	}
	v, n := binary.Varint(d.buf[d.off:])
	if n <= 0 {
		return 0, ErrMalformed
	}
	d.off += n
	return v, nil
}

func (d *decoder) length() (int, error) {
	n, err := d.uvarint()
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return -1, nil
	}
	if n-1 > maxAlloc {
		return 0, ErrMalformed
	}
	return int(n - 1), nil
}

func (d *decoder) value(v reflect.Value, s *typeSchema) error { //nolint:gocognit,funlen // Exhaustive tagless schema decoder keeps bounds checks linear per kind.
	switch s.kind {
	case kindBool:
		b, err := d.byte()
		if err != nil {
			return err
		}
		if b > 1 {
			return ErrMalformed
		}
		v.SetBool(b == 1)
	case kindInt:
		n, err := d.varint()
		if err != nil {
			return err
		}
		if v.OverflowInt(n) {
			return ErrMalformed
		}
		v.SetInt(n)
	case kindUint:
		n, err := d.uvarint()
		if err != nil {
			return err
		}
		if v.OverflowUint(n) {
			return ErrMalformed
		}
		v.SetUint(n)
	case kindFloat32:
		if d.off+4 > len(d.buf) {
			return ErrMalformed
		}
		bits := binary.LittleEndian.Uint32(d.buf[d.off:])
		d.off += 4
		v.SetFloat(float64(math.Float32frombits(bits)))
	case kindFloat64:
		if d.off+8 > len(d.buf) {
			return ErrMalformed
		}
		bits := binary.LittleEndian.Uint64(d.buf[d.off:])
		d.off += 8
		v.SetFloat(math.Float64frombits(bits))
	case kindString:
		str, err := d.readString()
		if err != nil {
			return err
		}
		v.SetString(str)
	case kindBytes:
		n, err := d.length()
		if err != nil {
			return err
		}
		if n < 0 {
			v.SetZero()
			return nil
		}
		if d.off+n > len(d.buf) {
			return ErrMalformed
		}
		buf := make([]byte, n)
		copy(buf, d.buf[d.off:d.off+n])
		d.off += n
		v.SetBytes(buf)
	case kindPtr:
		flag, err := d.byte()
		if err != nil {
			return err
		}
		if flag == 0 {
			v.SetZero()
			return nil
		}
		if flag != 1 {
			return ErrMalformed
		}
		elem := reflect.New(s.elem.typ)
		if err := d.value(elem.Elem(), s.elem); err != nil {
			return err
		}
		v.Set(elem)
	case kindSlice:
		n, err := d.length()
		if err != nil {
			return err
		}
		if n < 0 {
			v.SetZero()
			return nil
		}
		if n > maxAlloc {
			return ErrMalformed
		}
		slice := reflect.MakeSlice(s.typ, n, n)
		for i := 0; i < n; i++ {
			if err := d.value(slice.Index(i), s.elem); err != nil {
				return fmt.Errorf("%s[%d]: %w", s.typ.String(), i, err)
			}
		}
		v.Set(slice)
	case kindArray:
		for i := 0; i < v.Len(); i++ {
			if err := d.value(v.Index(i), s.elem); err != nil {
				return fmt.Errorf("%s[%d]: %w", s.typ.String(), i, err)
			}
		}
	case kindMap:
		if s.errText != "" {
			return fmt.Errorf("%w: map key kind %s", ErrUnsupported, s.errText)
		}
		n, err := d.length()
		if err != nil {
			return err
		}
		if n < 0 {
			v.SetZero()
			return nil
		}
		if n > maxAlloc {
			return ErrMalformed
		}
		m := reflect.MakeMapWithSize(s.typ, n)
		vv := reflect.New(s.elem.typ).Elem()
		for i := 0; i < n; i++ {
			key, err := d.readString()
			if err != nil {
				return err
			}
			vv.SetZero()
			if err := d.value(vv, s.elem); err != nil {
				return fmt.Errorf("%s[%q]: %w", s.typ.String(), key, err)
			}
			m.SetMapIndex(reflect.ValueOf(key), vv)
		}
		v.Set(m)
	case kindStruct:
		for _, f := range s.fields {
			if err := d.value(v.Field(f.index), f.schema); err != nil {
				return fmt.Errorf("%s.%s: %w", s.typ.Name(), f.name, err)
			}
		}
	default:
		if s.errText != "" && s.kind == kindUnsupported {
			return fmt.Errorf("%w: %s", ErrUnsupported, s.errText)
		}
		return fmt.Errorf("%w: %s", ErrUnsupported, s.typ.Kind())
	}
	return nil
}

func (d *decoder) readString() (string, error) {
	n, err := d.uvarint()
	if err != nil {
		return "", err
	}
	if d.off < 0 || d.off > len(d.buf) || n > maxAlloc || n > uint64(len(d.buf)-d.off) { //nolint:gosec // len-off is non-negative after the preceding bounds check.
		return "", ErrMalformed
	}
	str := string(d.buf[d.off : d.off+int(n)])
	d.off += int(n)
	return str, nil
}
