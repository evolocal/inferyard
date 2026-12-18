package canonicaljson

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"strconv"
)

// ParseStrict decodes JSON rejecting duplicate object keys, trailing tokens,
// and non-finite/overflowing floats (e.g. 1e309), returning IEEE-754 float64
// for JSON floats and exact json.Number for JSON integers to match Python json.loads.
func ParseStrict(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	val, err := parseStrictValue(dec, 0)
	if err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("unexpected trailing data in JSON")
	}
	return val, nil
}

func parseStrictValue(dec *json.Decoder, depth int) (any, error) {
	if depth > 128 {
		return nil, errors.New("json nesting limit exceeded")
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if num, isNum := tok.(json.Number); isNum {
		return normalizeParsedNumber(num)
	}
	delim, isDelim := tok.(json.Delim)
	if !isDelim {
		return tok, nil
	}
	switch delim {
	case '{':
		return parseStrictObject(dec, depth+1)
	case '[':
		return parseStrictArray(dec, depth+1)
	default:
		return nil, fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
}

func hasFloatIndicator(raw string) bool {
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '.', 'e', 'E':
			return true
		}
	}
	return false
}

func normalizeParsedNumber(num json.Number) (any, error) {
	raw := string(num)
	if hasFloatIndicator(raw) {
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("non-finite JSON float %q", raw)
		}
		return f, nil
	}
	if _, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return num, nil
	} else if !errors.Is(err, strconv.ErrRange) {
		return nil, fmt.Errorf("invalid JSON integer %q", raw)
	}
	if _, ok := new(big.Int).SetString(raw, 10); !ok {
		return nil, fmt.Errorf("invalid JSON integer %q", raw)
	}
	return num, nil
}

func parseStrictObject(dec *json.Decoder, depth int) (map[string]any, error) {
	obj := map[string]any{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, fmt.Errorf("expected string key in JSON object, got %T", keyTok)
		}
		if _, exists := obj[key]; exists {
			return nil, fmt.Errorf("duplicate JSON object key %q", key)
		}
		val, err := parseStrictValue(dec, depth)
		if err != nil {
			return nil, err
		}
		obj[key] = val
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := endTok.(json.Delim); !ok || d != '}' {
		return nil, fmt.Errorf("expected closing '}', got %v", endTok)
	}
	return obj, nil
}

func parseStrictArray(dec *json.Decoder, depth int) ([]any, error) {
	items := []any{}
	for dec.More() {
		val, err := parseStrictValue(dec, depth)
		if err != nil {
			return nil, err
		}
		items = append(items, val)
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := endTok.(json.Delim); !ok || d != ']' {
		return nil, fmt.Errorf("expected closing ']', got %v", endTok)
	}
	return items, nil
}
