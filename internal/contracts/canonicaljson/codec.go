package canonicaljson

import (
	"bytes"
	"crypto/sha256"
	"encoding"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	maxPooledBufferCap = 256 * 1024
	maxNestingDepth    = 128
)

var bufPool = sync.Pool{
	New: func() any { return bytes.NewBuffer(make([]byte, 0, 512)) },
}

func getBuffer() *bytes.Buffer {
	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	return buf
}

func putBuffer(buf *bytes.Buffer) {
	if buf.Cap() <= maxPooledBufferCap {
		buf.Reset()
		bufPool.Put(buf)
	}
}

// Options controls canonical JSON serialization semantics matching Python json.dumps.
type Options struct {
	// TrailingNewline appends '\n' (true for json_bytes/messages_sha256, false for bundle content_hash).
	TrailingNewline bool
	// SpacedSeparators uses ", " and ": " instead of "," and ":" (matching scoring _display).
	SpacedSeparators bool
}

// Marshal encodes v using compact canonical JSON (separators=(",", ":"), sort_keys=True, ensure_ascii=False).
func Marshal(v any, opts Options) ([]byte, error) {
	buf := getBuffer()
	defer putBuffer(buf)
	if err := writeValue(buf, v, opts, 0); err != nil {
		return nil, err
	}
	if opts.TrailingNewline {
		buf.WriteByte('\n')
	}
	out := make([]byte, buf.Len())
	copy(out, buf.Bytes())
	return out, nil
}

// MarshalCompact encodes v with compact separators and trailing LF (Python json_bytes).
func MarshalCompact(v any) ([]byte, error) {
	return Marshal(v, Options{TrailingNewline: true})
}

// MarshalDisplay encodes v with Python default json.dumps separators (", ", ": ") and no trailing LF.
func MarshalDisplay(v any) (string, error) {
	buf := getBuffer()
	defer putBuffer(buf)
	if err := writeValue(buf, v, Options{SpacedSeparators: true}, 0); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// Digest returns lowercase SHA-256 hex over compact canonical JSON of v.
func Digest(v any, trailingNewline bool) (string, error) {
	buf := getBuffer()
	defer putBuffer(buf)
	if err := writeValue(buf, v, Options{TrailingNewline: trailingNewline}, 0); err != nil {
		return "", err
	}
	if trailingNewline {
		buf.WriteByte('\n')
	}
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:]), nil
}

func writeInt64(buf *bytes.Buffer, n int64) {
	var tmp [32]byte
	buf.Write(strconv.AppendInt(tmp[:0], n, 10))
}

func writeUint64(buf *bytes.Buffer, n uint64) {
	var tmp [32]byte
	buf.Write(strconv.AppendUint(tmp[:0], n, 10))
}

func writeValue(buf *bytes.Buffer, v any, opts Options, depth int) error {
	if depth > maxNestingDepth {
		return errors.New("canonicaljson: nesting limit or cycle exceeded")
	}
	switch val := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if val {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case string:
		writeJSONString(buf, val)
	case json.Number:
		return writeJSONNumber(buf, val)
	case int:
		writeInt64(buf, int64(val))
	case int64:
		writeInt64(buf, val)
	case int32:
		writeInt64(buf, int64(val))
	case int16:
		writeInt64(buf, int64(val))
	case int8:
		writeInt64(buf, int64(val))
	case uint:
		writeUint64(buf, uint64(val))
	case uint64:
		writeUint64(buf, val)
	case uint32:
		writeUint64(buf, uint64(val))
	case uint16:
		writeUint64(buf, uint64(val))
	case uint8:
		writeUint64(buf, uint64(val))
	case *big.Int:
		if val == nil {
			buf.WriteString("null")
		} else {
			buf.WriteString(val.String())
		}
	case float64:
		return writePythonFloat(buf, val)
	case float32:
		return writePythonFloat(buf, float64(val))
	case []any:
		return writeSlice(buf, val, opts, func(x any) error { return writeValue(buf, x, opts, depth+1) })
	case []int64:
		return writeSlice(buf, val, opts, func(x int64) error { writeInt64(buf, x); return nil })
	case []int:
		return writeSlice(buf, val, opts, func(x int) error { writeInt64(buf, int64(x)); return nil })
	case []uint32:
		return writeSlice(buf, val, opts, func(x uint32) error { writeUint64(buf, uint64(x)); return nil })
	case []uint64:
		return writeSlice(buf, val, opts, func(x uint64) error { writeUint64(buf, x); return nil })
	case []string:
		return writeSlice(buf, val, opts, func(x string) error { writeJSONString(buf, x); return nil })
	case []float64:
		return writeSlice(buf, val, opts, func(x float64) error { return writePythonFloat(buf, x) })
	case []float32:
		return writeSlice(buf, val, opts, func(x float32) error { return writePythonFloat(buf, float64(x)) })
	case []map[string]any:
		return writeSlice(buf, val, opts, func(x map[string]any) error {
			return writeMap(buf, x, opts, func(v any) error { return writeValue(buf, v, opts, depth+2) })
		})
	case map[string]any:
		return writeMap(buf, val, opts, func(x any) error { return writeValue(buf, x, opts, depth+1) })
	case map[string]string:
		return writeMap(buf, val, opts, func(x string) error { writeJSONString(buf, x); return nil })
	case map[string]float64:
		return writeMap(buf, val, opts, func(x float64) error { return writePythonFloat(buf, x) })
	default:
		return writeReflectValue(buf, reflect.ValueOf(v), opts, depth)
	}
	return nil
}

var (
	jsonMarshalerType = reflect.TypeFor[json.Marshaler]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
	zeroerType        = reflect.TypeFor[interface{ IsZero() bool }]()
	jsonNumberType    = reflect.TypeFor[json.Number]()
	bigIntPtrType     = reflect.TypeFor[*big.Int]()
	structFieldsCache sync.Map // map[reflect.Type]*cachedStructFields
)

type structFieldInfo struct {
	name      string
	tagged    bool
	index     []int
	omitEmpty bool
	omitZero  bool
	quoted    bool
}

type cachedStructFields struct {
	fields []structFieldInfo
	err    error
}

func writeReflectValue(buf *bytes.Buffer, rv reflect.Value, opts Options, depth int) error {
	if depth > maxNestingDepth {
		return errors.New("canonicaljson: nesting limit or cycle exceeded")
	}
	if !rv.IsValid() {
		buf.WriteString("null")
		return nil
	}
	if rv.Kind() == reflect.Pointer && rv.IsNil() {
		buf.WriteString("null")
		return nil
	}
	if rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			buf.WriteString("null")
			return nil
		}
		return writeValue(buf, rv.Elem().Interface(), opts, depth+1)
	}
	if rv.Type() == jsonNumberType {
		return writeJSONNumber(buf, rv.Interface().(json.Number))
	}
	if rv.Type() == bigIntPtrType {
		buf.WriteString(rv.Interface().(*big.Int).String())
		return nil
	}
	if rv.Type().Implements(jsonMarshalerType) {
		return writeJSONMarshaler(buf, rv.Interface().(json.Marshaler), opts, depth)
	}
	if rv.Kind() != reflect.Pointer && rv.CanAddr() && reflect.PointerTo(rv.Type()).Implements(jsonMarshalerType) {
		return writeJSONMarshaler(buf, rv.Addr().Interface().(json.Marshaler), opts, depth)
	}
	if rv.Type().Implements(textMarshalerType) {
		return writeTextMarshaler(buf, rv.Interface().(encoding.TextMarshaler))
	}
	if rv.Kind() != reflect.Pointer && rv.CanAddr() && reflect.PointerTo(rv.Type()).Implements(textMarshalerType) {
		return writeTextMarshaler(buf, rv.Addr().Interface().(encoding.TextMarshaler))
	}
	switch rv.Kind() {
	case reflect.Bool:
		if rv.Bool() {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		writeInt64(buf, rv.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		writeUint64(buf, rv.Uint())
	case reflect.Float32, reflect.Float64:
		return writePythonFloat(buf, rv.Float())
	case reflect.String:
		writeJSONString(buf, rv.String())
	case reflect.Pointer:
		return writeReflectValue(buf, rv.Elem(), opts, depth+1)
	case reflect.Slice:
		if rv.IsNil() {
			buf.WriteString("null")
			return nil
		}
		if elem := rv.Type().Elem(); elem.Kind() == reflect.Uint8 {
			elemPtr := reflect.PointerTo(elem)
			if !elemPtr.Implements(jsonMarshalerType) && !elemPtr.Implements(textMarshalerType) {
				buf.WriteByte('"')
				if rv.Len() > 0 {
					buf.WriteString(base64.StdEncoding.EncodeToString(rv.Bytes()))
				}
				buf.WriteByte('"')
				return nil
			}
		}
		return writeReflectSequence(buf, rv, opts, depth)
	case reflect.Array:
		return writeReflectSequence(buf, rv, opts, depth)
	case reflect.Map:
		return writeReflectMap(buf, rv, opts, depth)
	case reflect.Struct:
		return writeReflectStruct(buf, rv, opts, depth)
	default:
		return fmt.Errorf("canonicaljson: unsupported type %s", rv.Type())
	}
	return nil
}

func writeJSONMarshaler(buf *bytes.Buffer, m json.Marshaler, opts Options, depth int) error {
	raw, err := m.MarshalJSON()
	if err != nil {
		return err
	}
	if !utf8.Valid(raw) {
		return errors.New("canonicaljson: MarshalJSON returned invalid UTF-8")
	}
	parsed, err := ParseStrict(raw)
	if err != nil {
		return err
	}
	return writeValue(buf, parsed, opts, depth+1)
}

func writeTextMarshaler(buf *bytes.Buffer, m encoding.TextMarshaler) error {
	raw, err := m.MarshalText()
	if err != nil {
		return err
	}
	writeJSONString(buf, string(raw))
	return nil
}

func writeReflectSequence(buf *bytes.Buffer, rv reflect.Value, opts Options, depth int) error {
	buf.WriteByte('[')
	n := rv.Len()
	for i := 0; i < n; i++ {
		if i > 0 {
			writeItemSep(buf, opts)
		}
		if err := writeReflectValue(buf, rv.Index(i), opts, depth+1); err != nil {
			return err
		}
	}
	buf.WriteByte(']')
	return nil
}

func writeReflectMap(buf *bytes.Buffer, rv reflect.Value, opts Options, depth int) error {
	if rv.IsNil() {
		buf.WriteString("null")
		return nil
	}
	type mapEntry struct {
		key string
		val reflect.Value
	}
	entries := make([]mapEntry, 0, rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		ks, err := mapKeyString(iter.Key())
		if err != nil {
			return err
		}
		entries = append(entries, mapEntry{key: ks, val: iter.Value()})
	}
	slices.SortFunc(entries, func(a, b mapEntry) int {
		return strings.Compare(a.key, b.key)
	})
	buf.WriteByte('{')
	for i, e := range entries {
		if i > 0 {
			if e.key == entries[i-1].key {
				return fmt.Errorf("duplicate JSON object key %q", e.key)
			}
			writeItemSep(buf, opts)
		}
		writeJSONString(buf, e.key)
		writeKeySep(buf, opts)
		if err := writeReflectValue(buf, e.val, opts, depth+1); err != nil {
			return err
		}
	}
	buf.WriteByte('}')
	return nil
}

func mapKeyString(k reflect.Value) (string, error) {
	if k.Kind() == reflect.Pointer && k.IsNil() {
		if k.Type().Implements(textMarshalerType) {
			return "", nil
		}
		return "", fmt.Errorf("canonicaljson: unsupported map key type %s", k.Type())
	}
	if k.Type().Implements(textMarshalerType) {
		raw, err := k.Interface().(encoding.TextMarshaler).MarshalText()
		if err != nil {
			return "", err
		}
		s := string(raw)
		if !utf8.ValidString(s) {
			return "", fmt.Errorf("invalid UTF-8 in JSON object key %q", s)
		}
		return s, nil
	}
	switch k.Kind() {
	case reflect.String:
		s := k.String()
		if !utf8.ValidString(s) {
			return "", fmt.Errorf("invalid UTF-8 in JSON object key %q", s)
		}
		return s, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(k.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return strconv.FormatUint(k.Uint(), 10), nil
	default:
		return "", fmt.Errorf("canonicaljson: unsupported map key type %s", k.Type())
	}
}

func writeReflectStruct(buf *bytes.Buffer, rv reflect.Value, opts Options, depth int) error {
	cached := getStructFields(rv.Type())
	if cached.err != nil {
		return cached.err
	}
	buf.WriteByte('{')
	written := 0
	for _, f := range cached.fields {
		fv, ok := fieldByIndex(rv, f.index)
		if !ok {
			continue
		}
		if f.omitEmpty && isEmptyValue(fv) {
			continue
		}
		if f.omitZero && isZeroValue(fv) {
			continue
		}
		if written > 0 {
			writeItemSep(buf, opts)
		}
		written++
		writeJSONString(buf, f.name)
		writeKeySep(buf, opts)
		var err error
		if f.quoted {
			err = writeQuotedValue(buf, fv, opts, depth+1)
		} else {
			err = writeReflectValue(buf, fv, opts, depth+1)
		}
		if err != nil {
			return err
		}
	}
	buf.WriteByte('}')
	return nil
}

func writeQuotedValue(buf *bytes.Buffer, rv reflect.Value, opts Options, depth int) error {
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			buf.WriteString("null")
			return nil
		}
		depth++
		if depth > maxNestingDepth {
			return errors.New("canonicaljson: nesting limit or cycle exceeded")
		}
		rv = rv.Elem()
	}
	sub := getBuffer()
	defer putBuffer(sub)
	if err := writeReflectValue(sub, rv, opts, depth); err != nil {
		return err
	}
	writeJSONString(buf, sub.String())
	return nil
}

func fieldByIndex(rv reflect.Value, index []int) (reflect.Value, bool) {
	v := rv
	for _, i := range index {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return reflect.Value{}, false
			}
			v = v.Elem()
		}
		v = v.Field(i)
	}
	return v, true
}

func isEmptyValue(v reflect.Value) bool {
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
	case reflect.Interface, reflect.Pointer:
		return v.IsNil()
	}
	return false
}

func isZeroValue(v reflect.Value) bool {
	switch {
	case v.Kind() == reflect.Interface && v.Type().Implements(zeroerType):
		return v.IsNil() ||
			(v.Elem().Kind() == reflect.Pointer && v.Elem().IsNil()) ||
			v.Interface().(interface{ IsZero() bool }).IsZero()
	case v.Kind() == reflect.Pointer && v.Type().Implements(zeroerType):
		return v.IsNil() || v.Interface().(interface{ IsZero() bool }).IsZero()
	case v.Type().Implements(zeroerType):
		return v.Interface().(interface{ IsZero() bool }).IsZero()
	case v.Kind() != reflect.Pointer && reflect.PointerTo(v.Type()).Implements(zeroerType):
		if !v.CanAddr() {
			v2 := reflect.New(v.Type()).Elem()
			v2.Set(v)
			v = v2
		}
		return v.Addr().Interface().(interface{ IsZero() bool }).IsZero()
	}
	return v.IsZero()
}

func isQuotableType(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		if t.Implements(jsonMarshalerType) || t.Implements(textMarshalerType) {
			return false
		}
		t = t.Elem()
	}
	if t.Implements(jsonMarshalerType) || t.Implements(textMarshalerType) {
		return false
	}
	switch t.Kind() {
	case reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64,
		reflect.String:
		return true
	}
	return false
}

func isValidJSONTag(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", c):
		case !unicode.IsLetter(c) && !unicode.IsDigit(c):
			return false
		}
	}
	return true
}

func tagHasOption(tagOpts, opt string) bool {
	for tagOpts != "" {
		var name string
		name, tagOpts, _ = strings.Cut(tagOpts, ",")
		if name == opt {
			return true
		}
	}
	return false
}

func getStructFields(t reflect.Type) *cachedStructFields {
	if v, ok := structFieldsCache.Load(t); ok {
		return v.(*cachedStructFields)
	}
	computed := computeStructFields(t)
	actual, _ := structFieldsCache.LoadOrStore(t, computed)
	return actual.(*cachedStructFields)
}

func computeStructFields(t reflect.Type) *cachedStructFields {
	type scanType struct {
		typ   reflect.Type
		index []int
	}
	current := []scanType{}
	next := []scanType{{typ: t}}
	var count, nextCount map[reflect.Type]int
	visited := map[reflect.Type]bool{}
	var fields []structFieldInfo

	for len(next) > 0 {
		current, next = next, current[:0]
		count, nextCount = nextCount, map[reflect.Type]int{}
		for _, f := range current {
			if visited[f.typ] {
				continue
			}
			visited[f.typ] = true
			for i := 0; i < f.typ.NumField(); i++ {
				sf := f.typ.Field(i)
				isUnexported := sf.PkgPath != ""
				if sf.Anonymous {
					ft := sf.Type
					if ft.Kind() == reflect.Pointer {
						ft = ft.Elem()
					}
					if isUnexported && ft.Kind() != reflect.Struct {
						continue
					}
				} else if isUnexported {
					continue
				}
				tag := sf.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, tagOpts, _ := strings.Cut(tag, ",")
				if !utf8.ValidString(name) {
					return &cachedStructFields{err: fmt.Errorf("invalid UTF-8 in JSON struct tag %q", name)}
				}
				if !isValidJSONTag(name) {
					name = ""
				}
				index := make([]int, len(f.index)+1)
				copy(index, f.index)
				index[len(f.index)] = i

				ft := sf.Type
				if ft.Name() == "" && ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				if name == "" && sf.Anonymous && ft.Kind() == reflect.Struct {
					nextCount[ft]++
					if nextCount[ft] == 1 {
						next = append(next, scanType{typ: ft, index: index})
					}
					continue
				}
				if isUnexported {
					continue
				}
				tagged := name != ""
				if name == "" {
					name = sf.Name
				}
				fi := structFieldInfo{
					name:      name,
					tagged:    tagged,
					index:     index,
					omitEmpty: tagHasOption(tagOpts, "omitempty"),
					omitZero:  tagHasOption(tagOpts, "omitzero"),
					quoted:    tagHasOption(tagOpts, "string") && isQuotableType(sf.Type),
				}
				fields = append(fields, fi)
				if count[f.typ] > 1 {
					fields = append(fields, fi)
				}
			}
		}
	}

	slices.SortFunc(fields, func(a, b structFieldInfo) int {
		if c := strings.Compare(a.name, b.name); c != 0 {
			return c
		}
		if len(a.index) != len(b.index) {
			if len(a.index) < len(b.index) {
				return -1
			}
			return 1
		}
		if a.tagged != b.tagged {
			if a.tagged {
				return -1
			}
			return 1
		}
		return 0
	})

	out := fields[:0]
	for advance, i := 0, 0; i < len(fields); i += advance {
		fi := fields[i]
		advance = 1
		for i+advance < len(fields) && fields[i+advance].name == fi.name {
			advance++
		}
		if advance == 1 {
			out = append(out, fi)
			continue
		}
		if dominant, ok := dominantStructField(fields[i : i+advance]); ok {
			out = append(out, dominant)
		}
	}
	return &cachedStructFields{fields: out}
}

func dominantStructField(fields []structFieldInfo) (structFieldInfo, bool) {
	length := len(fields[0].index)
	tagged := -1
	for i, f := range fields {
		if len(f.index) > length {
			fields = fields[:i]
			break
		}
		if f.tagged {
			if tagged >= 0 {
				return structFieldInfo{}, false
			}
			tagged = i
		}
	}
	if tagged >= 0 {
		return fields[tagged], true
	}
	if len(fields) > 1 {
		return structFieldInfo{}, false
	}
	return fields[0], true
}

func writeSlice[T any](buf *bytes.Buffer, items []T, opts Options, writeElem func(T) error) error {
	if items == nil {
		buf.WriteString("null")
		return nil
	}
	buf.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			writeItemSep(buf, opts)
		}
		if err := writeElem(item); err != nil {
			return err
		}
	}
	buf.WriteByte(']')
	return nil
}

func writeMap[V any](buf *bytes.Buffer, obj map[string]V, opts Options, writeVal func(V) error) error {
	if obj == nil {
		buf.WriteString("null")
		return nil
	}
	var stackKeys [16]string
	keys := stackKeys[:0]
	if len(obj) > len(stackKeys) {
		keys = make([]string, 0, len(obj))
	}
	for k := range obj {
		if !utf8.ValidString(k) {
			return fmt.Errorf("invalid UTF-8 in JSON object key %q", k)
		}
		keys = append(keys, k)
	}
	slices.Sort(keys)
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			writeItemSep(buf, opts)
		}
		writeJSONString(buf, k)
		writeKeySep(buf, opts)
		if err := writeVal(obj[k]); err != nil {
			return err
		}
	}
	buf.WriteByte('}')
	return nil
}

func writeItemSep(buf *bytes.Buffer, opts Options) {
	if opts.SpacedSeparators {
		buf.WriteString(", ")
	} else {
		buf.WriteByte(',')
	}
}

func writeKeySep(buf *bytes.Buffer, opts Options) {
	if opts.SpacedSeparators {
		buf.WriteString(": ")
	} else {
		buf.WriteByte(':')
	}
}

func writeJSONString(buf *bytes.Buffer, s string) {
	const hexDigits = "0123456789abcdef"
	buf.WriteByte('"')
	start := 0
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			if b >= 0x20 && b != '"' && b != '\\' {
				i++
				continue
			}
			if start < i {
				buf.WriteString(s[start:i])
			}
			switch b {
			case '"':
				buf.WriteString(`\"`)
			case '\\':
				buf.WriteString(`\\`)
			case '\b':
				buf.WriteString(`\b`)
			case '\f':
				buf.WriteString(`\f`)
			case '\n':
				buf.WriteString(`\n`)
			case '\r':
				buf.WriteString(`\r`)
			case '\t':
				buf.WriteString(`\t`)
			default:
				buf.Write([]byte{'\\', 'u', '0', '0', hexDigits[b>>4], hexDigits[b&0x0f]})
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			if start < i {
				buf.WriteString(s[start:i])
			}
			buf.WriteString("\uFFFD")
			i++
			start = i
			continue
		}
		i += size
	}
	if start < len(s) {
		buf.WriteString(s[start:])
	}
	buf.WriteByte('"')
}

func isValidJSONNumber(s string) bool {
	n := len(s)
	if n == 0 {
		return false
	}
	i := 0
	if s[i] == '-' {
		i++
		if i == n {
			return false
		}
	}
	if s[i] == '0' {
		i++
	} else if s[i] >= '1' && s[i] <= '9' {
		i++
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	} else {
		return false
	}
	if i < n && s[i] == '.' {
		i++
		if i == n || s[i] < '0' || s[i] > '9' {
			return false
		}
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < n && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if i == n || s[i] < '0' || s[i] > '9' {
			return false
		}
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	return i == n
}

func writeJSONNumber(buf *bytes.Buffer, n json.Number) error {
	raw := string(n)
	if !isValidJSONNumber(raw) {
		return fmt.Errorf("invalid json number %q", raw)
	}
	if hasFloatIndicator(raw) {
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return fmt.Errorf("invalid json float %q: %w", raw, err)
		}
		return writePythonFloat(buf, f)
	}
	if iv, err := strconv.ParseInt(raw, 10, 64); err == nil {
		writeInt64(buf, iv)
		return nil
	} else if !errors.Is(err, strconv.ErrRange) {
		return fmt.Errorf("invalid json integer %q", raw)
	}
	if raw[0] != '-' {
		if uv, err := strconv.ParseUint(raw, 10, 64); err == nil {
			writeUint64(buf, uv)
			return nil
		}
	}
	bi, ok := new(big.Int).SetString(raw, 10)
	if !ok {
		return fmt.Errorf("invalid json integer %q", raw)
	}
	buf.WriteString(bi.String())
	return nil
}

// writePythonFloat formats f matching CPython's PyOS_double_to_string / json.dumps repr(float).
func writePythonFloat(buf *bytes.Buffer, f float64) error {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return errors.New("non-finite float is not allowed in canonical JSON")
	}
	if f == 0 {
		if math.Signbit(f) {
			buf.WriteString("-0.0")
		} else {
			buf.WriteString("0.0")
		}
		return nil
	}
	if math.Signbit(f) {
		buf.WriteByte('-')
	}
	var sciBuf [32]byte
	sci := strconv.AppendFloat(sciBuf[:0], math.Abs(f), 'e', -1, 64)
	eIdx := bytes.IndexByte(sci, 'e')
	if eIdx < 0 {
		return fmt.Errorf("unexpected float representation %q", string(sci))
	}
	mantissa, expBytes := sci[:eIdx], sci[eIdx+1:]
	exp, err := strconv.Atoi(string(expBytes))
	if err != nil {
		return fmt.Errorf("invalid exponent %q", string(expBytes))
	}
	if exp < -4 || exp >= 16 {
		buf.Write(mantissa)
		buf.WriteByte('e')
		buf.Write(expBytes)
		return nil
	}
	var digBuf [32]byte
	digits := digBuf[:0]
	for _, b := range mantissa {
		if b != '.' {
			digits = append(digits, b)
		}
	}
	if exp < 0 {
		buf.WriteString("0.")
		for i := 0; i < -exp-1; i++ {
			buf.WriteByte('0')
		}
		buf.Write(digits)
		return nil
	}
	intLen := exp + 1
	if intLen >= len(digits) {
		buf.Write(digits)
		for i := len(digits); i < intLen; i++ {
			buf.WriteByte('0')
		}
		buf.WriteString(".0")
		return nil
	}
	buf.Write(digits[:intLen])
	buf.WriteByte('.')
	buf.Write(digits[intLen:])
	return nil
}
