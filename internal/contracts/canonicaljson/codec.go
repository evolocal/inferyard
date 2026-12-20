package canonicaljson

import (
	"bytes"
	"crypto/sha256"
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
	"unicode/utf8"
)

const maxPooledBufferCap = 256 * 1024

var bufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 512))
	},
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
	if depth >= cycleCheckDepth {
		return writeReflectValue(buf, reflect.ValueOf(v), opts, depth, nil)
	}
	switch val := v.(type) {
	case nil:
		buf.WriteString("null")
		return nil
	case bool:
		if val {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
		return nil
	case string:
		writeJSONString(buf, val)
		return nil
	case json.Number:
		return writeJSONNumber(buf, val)
	case int:
		writeInt64(buf, int64(val))
		return nil
	case int64:
		writeInt64(buf, val)
		return nil
	case int32:
		writeInt64(buf, int64(val))
		return nil
	case int16:
		writeInt64(buf, int64(val))
		return nil
	case int8:
		writeInt64(buf, int64(val))
		return nil
	case uint:
		writeUint64(buf, uint64(val))
		return nil
	case uint64:
		writeUint64(buf, val)
		return nil
	case uint32:
		writeUint64(buf, uint64(val))
		return nil
	case uint16:
		writeUint64(buf, uint64(val))
		return nil
	case uint8:
		writeUint64(buf, uint64(val))
		return nil
	case *big.Int:
		if val == nil {
			buf.WriteString("null")
			return nil
		}
		buf.WriteString(val.String())
		return nil
	case float64:
		return writePythonFloat(buf, val)
	case float32:
		return writePythonFloat(buf, float64(val))
	case []any:
		return writeSlice(buf, val, opts, depth+1)
	case []int64:
		return writeInt64Slice(buf, val, opts)
	case []int:
		return writeIntSlice(buf, val, opts)
	case []uint32:
		return writeUint32Slice(buf, val, opts)
	case []uint64:
		return writeUint64Slice(buf, val, opts)
	case []string:
		return writeStringSlice(buf, val, opts)
	case []float64:
		return writeFloat64Slice(buf, val, opts)
	case []map[string]any:
		return writeMapSlice(buf, val, opts, depth+1)
	case map[string]any:
		return writeObject(buf, val, opts, depth+1)
	case map[string]string:
		return writeStringMap(buf, val, opts)
	default:
		return writeReflectValue(buf, reflect.ValueOf(v), opts, depth, nil)
	}
}

func writeSlice(buf *bytes.Buffer, items []any, opts Options, depth int) error {
	if items == nil {
		buf.WriteString("null")
		return nil
	}
	buf.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			writeItemSep(buf, opts)
		}
		if err := writeValue(buf, item, opts, depth); err != nil {
			return err
		}
	}
	buf.WriteByte(']')
	return nil
}

func writeInt64Slice(buf *bytes.Buffer, items []int64, opts Options) error {
	if items == nil {
		buf.WriteString("null")
		return nil
	}
	buf.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			writeItemSep(buf, opts)
		}
		writeInt64(buf, item)
	}
	buf.WriteByte(']')
	return nil
}

func writeIntSlice(buf *bytes.Buffer, items []int, opts Options) error {
	if items == nil {
		buf.WriteString("null")
		return nil
	}
	buf.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			writeItemSep(buf, opts)
		}
		writeInt64(buf, int64(item))
	}
	buf.WriteByte(']')
	return nil
}

func writeUint32Slice(buf *bytes.Buffer, items []uint32, opts Options) error {
	if items == nil {
		buf.WriteString("null")
		return nil
	}
	buf.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			writeItemSep(buf, opts)
		}
		writeUint64(buf, uint64(item))
	}
	buf.WriteByte(']')
	return nil
}

func writeUint64Slice(buf *bytes.Buffer, items []uint64, opts Options) error {
	if items == nil {
		buf.WriteString("null")
		return nil
	}
	buf.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			writeItemSep(buf, opts)
		}
		writeUint64(buf, item)
	}
	buf.WriteByte(']')
	return nil
}

func writeStringSlice(buf *bytes.Buffer, items []string, opts Options) error {
	if items == nil {
		buf.WriteString("null")
		return nil
	}
	buf.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			writeItemSep(buf, opts)
		}
		writeJSONString(buf, item)
	}
	buf.WriteByte(']')
	return nil
}

func writeFloat64Slice(buf *bytes.Buffer, items []float64, opts Options) error {
	if items == nil {
		buf.WriteString("null")
		return nil
	}
	buf.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			writeItemSep(buf, opts)
		}
		if err := writePythonFloat(buf, item); err != nil {
			return err
		}
	}
	buf.WriteByte(']')
	return nil
}

func writeMapSlice(buf *bytes.Buffer, items []map[string]any, opts Options, depth int) error {
	if items == nil {
		buf.WriteString("null")
		return nil
	}
	buf.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			writeItemSep(buf, opts)
		}
		if err := writeObject(buf, item, opts, depth+1); err != nil {
			return err
		}
	}
	buf.WriteByte(']')
	return nil
}

func writeObject(buf *bytes.Buffer, obj map[string]any, opts Options, depth int) error {
	if obj == nil {
		buf.WriteString("null")
		return nil
	}
	var stackKeys [16]string
	var keys []string
	if len(obj) <= len(stackKeys) {
		keys = stackKeys[:0]
	} else {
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
		if err := writeValue(buf, obj[k], opts, depth); err != nil {
			return err
		}
	}
	buf.WriteByte('}')
	return nil
}

func writeStringMap(buf *bytes.Buffer, obj map[string]string, opts Options) error {
	if obj == nil {
		buf.WriteString("null")
		return nil
	}
	var stackKeys [16]string
	var keys []string
	if len(obj) <= len(stackKeys) {
		keys = stackKeys[:0]
	} else {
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
		writeJSONString(buf, obj[k])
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
				var esc [6]byte
				esc[0] = '\\'
				esc[1] = 'u'
				esc[2] = '0'
				esc[3] = '0'
				esc[4] = hexDigits[b>>4]
				esc[5] = hexDigits[b&0x0f]
				buf.Write(esc[:])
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

func writeJSONNumber(buf *bytes.Buffer, n json.Number) error {
	raw := strings.TrimSpace(string(n))
	if raw == "" {
		return errors.New("empty json number")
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
	neg := math.Signbit(f)
	absF := math.Abs(f)
	// Shortest round-trip scientific form: d[.ddd]e±dd
	var sciBuf [32]byte
	sci := strconv.AppendFloat(sciBuf[:0], absF, 'e', -1, 64)
	eIdx := bytes.IndexByte(sci, 'e')
	if eIdx < 0 {
		return fmt.Errorf("unexpected float representation %q", string(sci))
	}
	mantissa := sci[:eIdx]
	expBytes := sci[eIdx+1:]
	exp, err := parseSmallSignedInt(expBytes)
	if err != nil {
		return err
	}
	if neg {
		buf.WriteByte('-')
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
	writeFixedPythonFloat(buf, digits, exp)
	return nil
}

func parseSmallSignedInt(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, errors.New("empty exponent")
	}
	sign := 1
	i := 0
	if b[0] == '-' {
		sign = -1
		i = 1
	} else if b[0] == '+' {
		i = 1
	}
	if i >= len(b) {
		return 0, fmt.Errorf("invalid exponent %q", string(b))
	}
	val := 0
	for ; i < len(b); i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("invalid exponent %q", string(b))
		}
		val = val*10 + int(c-'0')
	}
	return sign * val, nil
}

func writeFixedPythonFloat(buf *bytes.Buffer, digits []byte, exp int) {
	if exp < 0 {
		buf.WriteString("0.")
		for i := 0; i < -exp-1; i++ {
			buf.WriteByte('0')
		}
		buf.Write(digits)
		return
	}
	intLen := exp + 1
	if intLen >= len(digits) {
		buf.Write(digits)
		for i := len(digits); i < intLen; i++ {
			buf.WriteByte('0')
		}
		buf.WriteString(".0")
		return
	}
	buf.Write(digits[:intLen])
	buf.WriteByte('.')
	buf.Write(digits[intLen:])
}
