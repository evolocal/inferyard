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
	"slices"
	"strconv"
	"strings"
	"sync"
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
		return marshalViaStrictRoundtrip(buf, v, opts, depth)
	}
	return nil
}

func marshalViaStrictRoundtrip(buf *bytes.Buffer, v any, opts Options, depth int) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	parsed, err := ParseStrict(raw)
	if err != nil {
		return err
	}
	return writeValue(buf, parsed, opts, depth+1)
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
