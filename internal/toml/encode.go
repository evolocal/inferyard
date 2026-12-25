package toml

import (
	"bytes"
	"encoding"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()

// Encoder writes Go values as canonical TOML v1.0.0 text.
type Encoder struct {
	w      io.Writer
	Indent string
}

// NewEncoder returns a new Encoder that writes to w with a default two-space indent.
func NewEncoder(w io.Writer) *Encoder {
	return &Encoder{w: w, Indent: "  "}
}

// Encode writes the TOML encoding of v to the underlying writer.
func (enc *Encoder) Encode(v any) error {
	if enc == nil || enc.w == nil {
		return fmt.Errorf("toml: nil encoder or writer")
	}
	if v == nil {
		return fmt.Errorf("toml: cannot encode nil")
	}
	rv, ok := unwrapValue(reflect.ValueOf(v))
	if !ok || !isTableValue(rv) {
		return fmt.Errorf("toml: top-level value must be a struct or map, got %T", v)
	}
	var buf bytes.Buffer
	st := &encodeState{buf: &buf, indent: enc.Indent}
	if err := st.encodeTable(nil, rv, false, 0); err != nil {
		return err
	}
	_, err := enc.w.Write(buf.Bytes())
	return err
}

type encodeState struct {
	buf    *bytes.Buffer
	indent string
}

type encodeEntry struct {
	key string
	val reflect.Value
}

func unwrapValue(rv reflect.Value) (reflect.Value, bool) {
	for rv.IsValid() {
		switch rv.Kind() {
		case reflect.Interface, reflect.Pointer:
			if rv.IsNil() {
				return reflect.Value{}, false
			}
			// Preserve pointer receiver for TextMarshaler / time.Time if needed.
			if rv.Type() == timeType || rv.Type().Implements(textMarshalerType) {
				if rv.Kind() == reflect.Pointer && rv.Elem().Type() == timeType {
					return rv.Elem(), true
				}
				return rv, true
			}
			rv = rv.Elem()
		default:
			return rv, true
		}
	}
	return reflect.Value{}, false
}

func isTimeValue(rv reflect.Value) bool {
	return rv.IsValid() && rv.Type() == timeType
}

func isTextMarshalerValue(rv reflect.Value) (encoding.TextMarshaler, bool) {
	if !rv.IsValid() || rv.Type() == timeType {
		return nil, false
	}
	if rv.Type().Implements(textMarshalerType) {
		if rv.Kind() == reflect.Pointer && rv.IsNil() {
			return nil, false
		}
		return rv.Interface().(encoding.TextMarshaler), true
	}
	if rv.CanAddr() && rv.Addr().Type().Implements(textMarshalerType) {
		return rv.Addr().Interface().(encoding.TextMarshaler), true
	}
	return nil, false
}

func isTableValue(rv reflect.Value) bool {
	if !rv.IsValid() || isTimeValue(rv) {
		return false
	}
	if _, ok := isTextMarshalerValue(rv); ok {
		return false
	}
	return rv.Kind() == reflect.Map || rv.Kind() == reflect.Struct
}

func isTableArray(rv reflect.Value) bool {
	if !rv.IsValid() || (rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array) || rv.Len() == 0 {
		return false
	}
	for i := 0; i < rv.Len(); i++ {
		elem, ok := unwrapValue(rv.Index(i))
		if !ok || !isTableValue(elem) {
			return false
		}
	}
	return true
}

func isEmptyValue(rv reflect.Value) bool {
	if !rv.IsValid() {
		return true
	}
	if rv.Type() == timeType {
		return rv.Interface().(time.Time).IsZero()
	}
	switch rv.Kind() {
	case reflect.Bool:
		return !rv.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return rv.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return rv.Float() == 0
	case reflect.String, reflect.Slice, reflect.Map, reflect.Array:
		return rv.Len() == 0
	case reflect.Pointer, reflect.Interface:
		return rv.IsNil()
	case reflect.Struct:
		return rv.IsZero()
	}
	return false
}

func fieldByIndexExisting(v reflect.Value, index []int) (reflect.Value, bool) {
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

func extractTableEntries(rv reflect.Value) ([]encodeEntry, error) {
	var entries []encodeEntry
	switch rv.Kind() {
	case reflect.Map:
		if rv.IsNil() {
			return nil, nil
		}
		kt := rv.Type().Key()
		isStrKey := kt.Kind() == reflect.String
		isTextKey := !isStrKey && kt.Implements(textMarshalerType)
		if !isStrKey && !isTextKey {
			return nil, fmt.Errorf("toml: map key type %s must be string or encoding.TextMarshaler", kt)
		}
		for it := rv.MapRange(); it.Next(); {
			var k string
			if isStrKey {
				k = it.Key().String()
			} else {
				raw, err := it.Key().Interface().(encoding.TextMarshaler).MarshalText()
				if err != nil {
					return nil, fmt.Errorf("toml: marshal map key: %w", err)
				}
				k = string(raw)
			}
			if !utf8.ValidString(k) {
				return nil, fmt.Errorf("toml: invalid UTF-8 map key")
			}
			val := it.Value()
			if unwrapped, ok := unwrapValue(val); ok {
				if (unwrapped.Kind() == reflect.Map || unwrapped.Kind() == reflect.Slice) && unwrapped.IsNil() {
					continue
				}
				entries = append(entries, encodeEntry{key: k, val: unwrapped})
			}
		}

	case reflect.Struct:
		fields := collectStructFields(rv.Type())
		for _, spec := range fields {
			if !utf8.ValidString(spec.name) {
				return nil, fmt.Errorf("toml: invalid UTF-8 struct tag %q", spec.name)
			}
			fv, ok := fieldByIndexExisting(rv, spec.index)
			if !ok {
				continue
			}
			if spec.omitempty && isEmptyValue(fv) {
				continue
			}
			unwrapped, ok := unwrapValue(fv)
			if !ok {
				continue
			}
			if (unwrapped.Kind() == reflect.Map || unwrapped.Kind() == reflect.Slice) && unwrapped.IsNil() {
				continue
			}
			entries = append(entries, encodeEntry{key: spec.name, val: unwrapped})
		}

	default:
		return nil, fmt.Errorf("toml: expected struct or map, got %s", rv.Type())
	}

	slices.SortFunc(entries, func(a, b encodeEntry) int {
		return strings.Compare(a.key, b.key)
	})
	return entries, nil
}

func (st *encodeState) encodeTable(path []string, rv reflect.Value, forceHeader bool, depth int) error {
	if depth > maxNestingDepth {
		return fmt.Errorf("toml: maximum encoding depth exceeded")
	}
	entries, err := extractTableEntries(rv)
	if err != nil {
		return err
	}

	var inlineEntries, subTables, tableArrays []encodeEntry
	for _, e := range entries {
		switch {
		case isTableValue(e.val):
			subTables = append(subTables, e)
		case isTableArray(e.val):
			tableArrays = append(tableArrays, e)
		default:
			inlineEntries = append(inlineEntries, e)
		}
	}

	keyIndent := ""
	if len(path) > 0 {
		needHeader := forceHeader || len(inlineEntries) > 0 || (len(subTables) == 0 && len(tableArrays) == 0)
		if needHeader {
			if st.buf.Len() > 0 {
				st.buf.WriteByte('\n')
			}
			hdrIndent := strings.Repeat(st.indent, len(path)-1)
			st.buf.WriteString(hdrIndent)
			if forceHeader {
				st.buf.WriteString("[[")
				st.buf.WriteString(Key(path).String())
				st.buf.WriteString("]]\n")
			} else {
				st.buf.WriteByte('[')
				st.buf.WriteString(Key(path).String())
				st.buf.WriteString("]\n")
			}
		}
		keyIndent = strings.Repeat(st.indent, len(path))
	}

	for _, e := range inlineEntries {
		st.buf.WriteString(keyIndent)
		st.buf.WriteString(formatKeySegment(e.key))
		st.buf.WriteString(" = ")
		if err := st.encodeInlineValue(e.val, depth+1); err != nil {
			return err
		}
		st.buf.WriteByte('\n')
	}

	for _, e := range subTables {
		childPath := append(append([]string(nil), path...), e.key)
		if err := st.encodeTable(childPath, e.val, false, depth+1); err != nil {
			return err
		}
	}

	for _, e := range tableArrays {
		childPath := append(append([]string(nil), path...), e.key)
		for i := 0; i < e.val.Len(); i++ {
			elem, _ := unwrapValue(e.val.Index(i))
			if err := st.encodeTable(childPath, elem, true, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func (st *encodeState) encodeInlineValue(rv reflect.Value, depth int) error {
	if depth > maxNestingDepth {
		return fmt.Errorf("toml: maximum encoding depth exceeded")
	}
	rv, ok := unwrapValue(rv)
	if !ok {
		return fmt.Errorf("toml: nil value cannot be encoded in TOML")
	}
	if isTimeValue(rv) {
		st.buf.WriteString(rv.Interface().(time.Time).Format(time.RFC3339Nano))
		return nil
	}
	if tm, ok := isTextMarshalerValue(rv); ok {
		raw, err := tm.MarshalText()
		if err != nil {
			return fmt.Errorf("toml: marshal text: %w", err)
		}
		s, err := formatBasicString(string(raw))
		if err != nil {
			return err
		}
		st.buf.WriteString(s)
		return nil
	}

	switch rv.Kind() {
	case reflect.Bool:
		st.buf.WriteString(strconv.FormatBool(rv.Bool()))
		return nil

	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		st.buf.WriteString(strconv.FormatInt(rv.Int(), 10))
		return nil

	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		u := rv.Uint()
		if u > math.MaxInt64 {
			return fmt.Errorf("toml: unsigned integer %d exceeds int64 range", u)
		}
		st.buf.WriteString(strconv.FormatUint(u, 10))
		return nil

	case reflect.Float32:
		st.buf.WriteString(formatFloat(rv.Float(), 32))
		return nil

	case reflect.Float64:
		st.buf.WriteString(formatFloat(rv.Float(), 64))
		return nil

	case reflect.String:
		s, err := formatBasicString(rv.String())
		if err != nil {
			return err
		}
		st.buf.WriteString(s)
		return nil

	case reflect.Slice, reflect.Array:
		st.buf.WriteByte('[')
		for i := 0; i < rv.Len(); i++ {
			if i > 0 {
				st.buf.WriteString(", ")
			}
			if err := st.encodeInlineValue(rv.Index(i), depth+1); err != nil {
				return err
			}
		}
		st.buf.WriteByte(']')
		return nil

	case reflect.Map, reflect.Struct:
		entries, err := extractTableEntries(rv)
		if err != nil {
			return err
		}
		st.buf.WriteByte('{')
		for i, e := range entries {
			if i > 0 {
				st.buf.WriteString(", ")
			}
			st.buf.WriteString(formatKeySegment(e.key))
			st.buf.WriteString(" = ")
			if err := st.encodeInlineValue(e.val, depth+1); err != nil {
				return err
			}
		}
		st.buf.WriteByte('}')
		return nil

	default:
		return fmt.Errorf("toml: unsupported value type %s", rv.Type())
	}
}

func formatFloat(f float64, bitSize int) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	s := strconv.FormatFloat(f, 'g', -1, bitSize)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

func formatKeySegment(k string) string {
	if len(k) > 0 {
		bare := true
		for i := 0; i < len(k); i++ {
			if !isBareKeyByte(k[i]) {
				bare = false
				break
			}
		}
		if bare {
			return k
		}
	}
	s, err := formatBasicString(k)
	if err != nil {
		return strconv.Quote(k)
	}
	return s
}

func formatBasicString(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("toml: invalid UTF-8 string")
	}
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch ch {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if ch < 0x20 || ch == 0x7F {
				fmt.Fprintf(&b, `\u%04X`, ch)
			} else {
				b.WriteByte(ch)
			}
		}
	}
	b.WriteByte('"')
	return b.String(), nil
}
