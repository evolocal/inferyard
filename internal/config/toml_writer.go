package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

const (
	DefaultTOMLComment = "Unbound candidate; bind an externally started service."
	BoundTOMLComment   = "Bound to an external service; run performs current probes."
)

// RenderTOML deterministically renders doc to valid TOML with round-trip verification.
func RenderTOML(doc map[string]any) (string, error) {
	return RenderTOMLWithComment(doc, DefaultTOMLComment)
}

// RenderTOMLWithComment renders doc with an explicit header comment and verifies round-trip equivalence.
func RenderTOMLWithComment(doc map[string]any, comment string) (string, error) {
	if !utf8.ValidString(comment) || strings.ContainsFunc(comment, func(r rune) bool { return r == 0x7f || (r < 0x20 && r != '\t') }) {
		return "", errors.New("invalid TOML header comment")
	}
	norm, err := normalizeTOMLMap(doc, "$")
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	buf.WriteString("# " + comment + "\n")
	enc := toml.NewEncoder(&buf)
	enc.Indent = ""
	if err := enc.Encode(norm); err != nil {
		return "", fmt.Errorf("encode TOML: %w", err)
	}
	rendered := buf.String()
	if err := verifyTOMLRoundTripNormalized(rendered, norm); err != nil {
		return "", fmt.Errorf("configuration serialization mismatch: %w", err)
	}
	return rendered, nil
}

// VerifyTOMLRoundTrip parses rendered TOML and verifies semantic equality against expected.
func VerifyTOMLRoundTrip(rendered string, expected map[string]any) error {
	norm, err := normalizeTOMLMap(expected, "$")
	if err != nil {
		return err
	}
	return verifyTOMLRoundTripNormalized(rendered, norm)
}

// WriteVerifiedTOML renders, round-trip verifies, and atomically writes doc exclusively.
func WriteVerifiedTOML(path string, doc map[string]any) error {
	return WriteVerifiedTOMLWithComment(path, doc, DefaultTOMLComment)
}

// WriteVerifiedTOMLWithComment renders with comment, verifies round-trip, and writes atomically without overwrite.
func WriteVerifiedTOMLWithComment(path string, doc map[string]any, comment string) error {
	if path == "" || strings.ContainsRune(path, 0) {
		return errors.New("invalid TOML output path")
	}
	rendered, err := RenderTOMLWithComment(doc, comment)
	if err != nil {
		return err
	}
	return writeFileAtomicExclusive(path, []byte(rendered))
}

func verifyTOMLRoundTripNormalized(rendered string, expected map[string]any) error {
	if !utf8.ValidString(rendered) {
		return errors.New("rendered TOML is not valid UTF-8")
	}
	var decoded map[string]any
	if _, err := toml.Decode(rendered, &decoded); err != nil {
		return fmt.Errorf("decode rendered TOML: %w", err)
	}
	if decoded == nil {
		decoded = map[string]any{}
	}
	if !reflect.DeepEqual(normalizeTOMLValue(decoded), expected) {
		return errors.New("decoded TOML does not match expected document")
	}
	return nil
}

func normalizeTOMLInput(v any, loc string) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, fmt.Errorf("%s: nil value is not supported in TOML", loc)
	case bool:
		return x, nil
	case string:
		if !utf8.ValidString(x) {
			return nil, fmt.Errorf("%s: invalid UTF-8 string", loc)
		}
		return x, nil
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, *big.Int:
		if bi, ok := x.(*big.Int); ok && bi == nil {
			return nil, fmt.Errorf("%s: nil integer is not supported in TOML", loc)
		}
		iv, ok := asInt64(x)
		if !ok {
			return nil, fmt.Errorf("%s: integer exceeds TOML int64 range", loc)
		}
		return iv, nil
	case float64, float32:
		if f, ok := asFloat64(x); ok {
			return f, nil
		}
		return nil, fmt.Errorf("%s: non-finite float is not supported in TOML", loc)
	case json.Number:
		raw := strings.TrimSpace(string(x))
		if strings.ContainsAny(raw, ".eE") {
			f, err := strconv.ParseFloat(raw, 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return nil, fmt.Errorf("%s: invalid or non-finite float %q", loc, raw)
			}
			return f, nil
		}
		iv, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: invalid TOML integer %q: %w", loc, raw, err)
		}
		return iv, nil
	case map[string]any:
		return normalizeTOMLMap(x, loc)
	case map[string]string:
		return normalizeTOMLMap(x, loc)
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice {
		if rv.IsNil() {
			return nil, fmt.Errorf("%s: nil slice is not supported in TOML", loc)
		}
		out := make([]any, rv.Len())
		for i := range out {
			item, err := normalizeTOMLInput(rv.Index(i).Interface(), fmt.Sprintf("%s[%d]", loc, i))
			if err != nil {
				return nil, err
			}
			out[i] = item
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s: unsupported TOML value type %T", loc, v)
}

func normalizeTOMLMap[V any](m map[string]V, loc string) (map[string]any, error) {
	if m == nil {
		return nil, fmt.Errorf("%s: nil map is not supported in TOML", loc)
	}
	out := make(map[string]any, len(m))
	for k, val := range m {
		if !utf8.ValidString(k) {
			return nil, fmt.Errorf("%s: invalid UTF-8 key", loc)
		}
		v, err := normalizeTOMLInput(val, loc+"."+k)
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

func writeFileAtomicExclusive(path string, data []byte) error {
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("refusing to overwrite existing path %q: %w", path, os.ErrExist)
	} else if !os.IsNotExist(err) {
		return err
	}
	dir := filepath.Dir(path)
	if info, err := os.Stat(dir); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("parent path %q is not a directory", dir)
	}
	tmp, err := os.CreateTemp(dir, ".toml-*.tmp")
	if err != nil {
		return err
	}
	tmpPath, keep := tmp.Name(), false
	defer func() {
		if !keep {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if cErr := tmp.Close(); err == nil {
		err = cErr
	}
	if err != nil {
		return err
	}
	renameSafe := func() error {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("refusing to overwrite %q: %w", path, os.ErrExist)
		}
		return os.Rename(tmpPath, path)
	}
	if runtime.GOOS == "windows" {
		if err := renameSafe(); err != nil {
			return err
		}
	} else if err := os.Link(tmpPath, path); err == nil {
		_ = os.Remove(tmpPath)
	} else if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("refusing to overwrite %q: %w", path, os.ErrExist)
	} else if err := renameSafe(); err != nil {
		return err
	}
	keep = true
	if runtime.GOOS != "windows" {
		if df, err := os.Open(dir); err == nil {
			_ = df.Sync()
			_ = df.Close()
		}
	}
	return nil
}
