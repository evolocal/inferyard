package canonicaljson

import (
	"bytes"
	"cmp"
	"encoding"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"unicode/utf8"
)

var (
	jsonMarshalerType = reflect.TypeFor[json.Marshaler]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
	jsonNumberType    = reflect.TypeFor[json.Number]()
	bigIntPtrType     = reflect.TypeFor[*big.Int]()
	zeroCheckerType   = reflect.TypeFor[interface{ IsZero() bool }]()
	stringType        = reflect.TypeFor[string]()
)

const cycleCheckDepth = 64

type visitKey struct {
	ptr uintptr
	typ reflect.Type
}

func writeReflectValue(buf *bytes.Buffer, rv reflect.Value, opts Options, depth int, seen map[visitKey]struct{}) error {
	if !rv.IsValid() {
		buf.WriteString("null")
		return nil
	}
	for rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			buf.WriteString("null")
			return nil
		}
		rv = rv.Elem()
	}
	if rv.Kind() == reflect.Ptr && rv.IsNil() {
		buf.WriteString("null")
		return nil
	}

	rt := rv.Type()
	if rt == jsonNumberType {
		return writeJSONNumber(buf, json.Number(rv.String()))
	}
	if rt == bigIntPtrType && rv.CanInterface() {
		buf.WriteString(rv.Interface().(*big.Int).String())
		return nil
	}

	if handled, err := writeMarshaler(buf, rv, opts); handled {
		return err
	}

	switch rv.Kind() {
	case reflect.Bool:
		if rv.Bool() {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
		return nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		writeInt64(buf, rv.Int())
		return nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		writeUint64(buf, rv.Uint())
		return nil
	case reflect.Float32, reflect.Float64:
		return writePythonFloat(buf, rv.Float())
	case reflect.String:
		writeJSONString(buf, rv.String())
		return nil
	case reflect.Ptr:
		return withCycleCheck(rv, depth, seen, func(nextSeen map[visitKey]struct{}) error {
			return writeReflectValue(buf, rv.Elem(), opts, depth+1, nextSeen)
		})
	case reflect.Slice:
		if rv.IsNil() {
			buf.WriteString("null")
			return nil
		}
		if elem := rt.Elem(); elem.Kind() == reflect.Uint8 &&
			!reflect.PointerTo(elem).Implements(jsonMarshalerType) &&
			!reflect.PointerTo(elem).Implements(textMarshalerType) {
			var raw []byte
			if elem.PkgPath() == "" {
				raw = rv.Bytes()
			} else {
				raw = make([]byte, rv.Len())
				for i := range raw {
					raw[i] = byte(rv.Index(i).Uint())
				}
			}
			writeJSONString(buf, base64.StdEncoding.EncodeToString(raw))
			return nil
		}
		return withCycleCheck(rv, depth, seen, func(nextSeen map[visitKey]struct{}) error {
			return writeReflectSeq(buf, rv, opts, depth+1, nextSeen)
		})
	case reflect.Array:
		return writeReflectSeq(buf, rv, opts, depth+1, seen)
	case reflect.Map:
		if rv.IsNil() {
			buf.WriteString("null")
			return nil
		}
		return withCycleCheck(rv, depth, seen, func(nextSeen map[visitKey]struct{}) error {
			return writeReflectMap(buf, rv, opts, depth+1, nextSeen)
		})
	case reflect.Struct:
		return writeReflectStruct(buf, rv, opts, depth+1, seen)
	default:
		return fmt.Errorf("canonicaljson: unsupported type %s", rt)
	}
}

func withCycleCheck(rv reflect.Value, depth int, seen map[visitKey]struct{}, fn func(map[visitKey]struct{}) error) error {
	if depth < cycleCheckDepth && seen == nil {
		return fn(nil)
	}
	// Empty slices cannot participate in cycles.
	if rv.Kind() == reflect.Slice && rv.Len() == 0 {
		return fn(seen)
	}
	if seen == nil {
		seen = make(map[visitKey]struct{})
	}
	key := visitKey{ptr: rv.Pointer(), typ: rv.Type()}
	if _, exists := seen[key]; exists {
		return fmt.Errorf("canonicaljson: cyclic value of type %s", rv.Type())
	}
	seen[key] = struct{}{}
	defer delete(seen, key)
	return fn(seen)
}

func writeMarshaler(buf *bytes.Buffer, rv reflect.Value, opts Options) (bool, error) {
	rt := rv.Type()
	if rt.Implements(jsonMarshalerType) && rv.CanInterface() {
		return true, writeJSONMarshaler(buf, rv.Interface().(json.Marshaler), opts)
	}
	if rv.CanAddr() && rv.Addr().Type().Implements(jsonMarshalerType) && rv.Addr().CanInterface() {
		return true, writeJSONMarshaler(buf, rv.Addr().Interface().(json.Marshaler), opts)
	}
	if rt.Implements(textMarshalerType) && rv.CanInterface() {
		return true, writeTextMarshaler(buf, rv.Interface().(encoding.TextMarshaler))
	}
	if rv.CanAddr() && rv.Addr().Type().Implements(textMarshalerType) && rv.Addr().CanInterface() {
		return true, writeTextMarshaler(buf, rv.Addr().Interface().(encoding.TextMarshaler))
	}
	return false, nil
}

func writeJSONMarshaler(buf *bytes.Buffer, m json.Marshaler, opts Options) error {
	raw, err := m.MarshalJSON()
	if err != nil {
		return err
	}
	parsed, err := ParseStrict(raw)
	if err != nil {
		return err
	}
	return writeValue(buf, parsed, opts, 0)
}

func writeTextMarshaler(buf *bytes.Buffer, m encoding.TextMarshaler) error {
	text, err := m.MarshalText()
	if err != nil {
		return err
	}
	writeJSONString(buf, string(text))
	return nil
}

func writeReflectSeq(buf *bytes.Buffer, rv reflect.Value, opts Options, depth int, seen map[visitKey]struct{}) error {
	buf.WriteByte('[')
	n := rv.Len()
	for i := 0; i < n; i++ {
		if i > 0 {
			writeItemSep(buf, opts)
		}
		if err := writeReflectValue(buf, rv.Index(i), opts, depth, seen); err != nil {
			return err
		}
	}
	buf.WriteByte(']')
	return nil
}

func writeReflectMap(buf *bytes.Buffer, rv reflect.Value, opts Options, depth int, seen map[visitKey]struct{}) error {
	type mapEntry struct {
		key string
		val reflect.Value
	}
	entries := make([]mapEntry, 0, rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		k, err := resolveReflectMapKey(iter.Key())
		if err != nil {
			return err
		}
		if !utf8.ValidString(k) {
			return fmt.Errorf("invalid UTF-8 in JSON object key %q", k)
		}
		entries = append(entries, mapEntry{key: k, val: iter.Value()})
	}
	slices.SortFunc(entries, func(a, b mapEntry) int {
		return cmp.Compare(a.key, b.key)
	})
	for i := 1; i < len(entries); i++ {
		if entries[i].key == entries[i-1].key {
			return fmt.Errorf("duplicate JSON object key %q", entries[i].key)
		}
	}
	buf.WriteByte('{')
	for i, entry := range entries {
		if i > 0 {
			writeItemSep(buf, opts)
		}
		writeJSONString(buf, entry.key)
		writeKeySep(buf, opts)
		if err := writeReflectValue(buf, entry.val, opts, depth, seen); err != nil {
			return err
		}
	}
	buf.WriteByte('}')
	return nil
}

func resolveReflectMapKey(kv reflect.Value) (string, error) {
	kt := kv.Type()
	if kt == stringType {
		return kv.String(), nil
	}
	if kt.Implements(textMarshalerType) && kv.CanInterface() {
		if kv.Kind() == reflect.Ptr && kv.IsNil() {
			return "", nil
		}
		b, err := kv.Interface().(encoding.TextMarshaler).MarshalText()
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	switch kv.Kind() {
	case reflect.String:
		return kv.String(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(kv.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return strconv.FormatUint(kv.Uint(), 10), nil
	default:
		return "", fmt.Errorf("canonicaljson: unsupported map key type %s", kt)
	}
}

func writeReflectStruct(buf *bytes.Buffer, rv reflect.Value, opts Options, depth int, seen map[visitKey]struct{}) error {
	res := cachedStructFields(rv.Type())
	if res.err != nil {
		return res.err
	}
	buf.WriteByte('{')
	written := 0
	for _, spec := range res.fields {
		fv, ok := fieldByIndexSafe(rv, spec.index)
		if !ok {
			continue
		}
		if spec.omitEmpty && isEmptyReflectValue(fv) {
			continue
		}
		if spec.omitZero && isZeroReflectValue(fv) {
			continue
		}
		if written > 0 {
			writeItemSep(buf, opts)
		}
		writeJSONString(buf, spec.name)
		writeKeySep(buf, opts)
		if spec.quoted {
			if err := writeQuotedScalar(buf, fv); err != nil {
				return err
			}
		} else if err := writeReflectValue(buf, fv, opts, depth, seen); err != nil {
			return err
		}
		written++
	}
	buf.WriteByte('}')
	return nil
}

func fieldByIndexSafe(rv reflect.Value, index []int) (reflect.Value, bool) {
	for _, idx := range index {
		if rv.Kind() == reflect.Ptr {
			if rv.IsNil() {
				return reflect.Value{}, false
			}
			rv = rv.Elem()
		}
		rv = rv.Field(idx)
	}
	return rv, true
}

func isEmptyReflectValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Interface, reflect.Ptr:
		return v.IsNil()
	}
	return false
}

func isZeroReflectValue(v reflect.Value) bool {
	if !v.IsValid() {
		return true
	}
	if v.Kind() == reflect.Ptr && v.IsNil() {
		return true
	}
	if v.Type().Implements(zeroCheckerType) && v.CanInterface() {
		return v.Interface().(interface{ IsZero() bool }).IsZero()
	}
	if v.CanAddr() && v.Addr().Type().Implements(zeroCheckerType) && v.Addr().CanInterface() {
		return v.Addr().Interface().(interface{ IsZero() bool }).IsZero()
	}
	return v.IsZero()
}

func writeQuotedScalar(buf *bytes.Buffer, fv reflect.Value) error {
	for fv.Kind() == reflect.Interface || fv.Kind() == reflect.Ptr {
		if fv.IsNil() {
			buf.WriteString("null")
			return nil
		}
		fv = fv.Elem()
	}
	switch fv.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		if !fv.CanInterface() {
			return errors.New("canonicaljson: cannot encode unexported scalar with json ,string tag")
		}
		raw, err := json.Marshal(fv.Interface())
		if err != nil {
			return err
		}
		writeJSONString(buf, string(raw))
		return nil
	default:
		return errors.New("canonicaljson: json ,string tag only supports scalar types")
	}
}
