package jsonschema

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/big"
	"slices"
	"strconv"
)

const maxRatExponent = 10000

func UnmarshalJSON(r io.Reader) (any, error) {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("unexpected trailing JSON token")
		}
		return nil, err
	}
	return doc, nil
}

func isValidJSONNumber(s string) (int, bool) {
	n := len(s)
	if n == 0 {
		return 0, false
	}
	i := 0
	if s[i] == '-' {
		i++
		if i >= n {
			return 0, false
		}
	}
	if s[i] == '0' {
		i++
	} else if s[i] >= '1' && s[i] <= '9' {
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	} else {
		return 0, false
	}
	if i < n && s[i] == '.' {
		i++
		if i >= n || s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	exp := 0
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		i++
		sign := 1
		if i < n && (s[i] == '+' || s[i] == '-') {
			if s[i] == '-' {
				sign = -1
			}
			i++
		}
		if i >= n || s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		for i < n && s[i] >= '0' && s[i] <= '9' {
			if exp <= maxRatExponent {
				exp = exp*10 + int(s[i]-'0')
			}
			i++
		}
		exp *= sign
	}
	if i != n {
		return 0, false
	}
	return exp, true
}

func parseNumberRat(raw string) (*big.Rat, bool) {
	exp, ok := isValidJSONNumber(raw)
	if !ok || exp > maxRatExponent || exp < -maxRatExponent {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(raw)
	return r, ok
}

func toBigRat(v any) (*big.Rat, bool) {
	switch n := v.(type) {
	case json.Number:
		return parseNumberRat(string(n))
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, false
		}
		return new(big.Rat).SetString(strconv.FormatFloat(n, 'g', -1, 64))
	case float32:
		f := float64(n)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
		return new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 32))
	case int:
		return new(big.Rat).SetInt64(int64(n)), true
	case int8:
		return new(big.Rat).SetInt64(int64(n)), true
	case int16:
		return new(big.Rat).SetInt64(int64(n)), true
	case int32:
		return new(big.Rat).SetInt64(int64(n)), true
	case int64:
		return new(big.Rat).SetInt64(n), true
	case uint:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(uint64(n))), true
	case uint8:
		return new(big.Rat).SetInt64(int64(n)), true
	case uint16:
		return new(big.Rat).SetInt64(int64(n)), true
	case uint32:
		return new(big.Rat).SetInt64(int64(n)), true
	case uint64:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(n)), true
	case *big.Int:
		if n == nil {
			return nil, false
		}
		return new(big.Rat).SetInt(n), true
	case *big.Rat:
		if n == nil {
			return nil, false
		}
		return new(big.Rat).Set(n), true
	case *big.Float:
		if n == nil || n.IsInf() {
			return nil, false
		}
		r, _ := n.Rat(nil)
		return r, r != nil
	default:
		return nil, false
	}
}

func toNonNegInt(v any) (int, bool) {
	r, ok := toBigRat(v)
	if !ok || !r.IsInt() || r.Sign() < 0 {
		return 0, false
	}
	num := r.Num()
	if !num.IsInt64() {
		return 0, false
	}
	iv := num.Int64()
	if iv < 0 || iv > int64(math.MaxInt) {
		return 0, false
	}
	return int(iv), true
}

func jsonTypeOf(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	default:
		if r, ok := toBigRat(x); ok {
			if r.IsInt() {
				return "integer"
			}
			return "number"
		}
		return ""
	}
}

func jsonEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	switch va := a.(type) {
	case bool:
		vb, ok := b.(bool)
		return ok && va == vb
	case string:
		vb, ok := b.(string)
		return ok && va == vb
	case []any:
		vb, ok := b.([]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for i := range va {
			if !jsonEqual(va[i], vb[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		vb, ok := b.(map[string]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for k, elemA := range va {
			elemB, exists := vb[k]
			if !exists || !jsonEqual(elemA, elemB) {
				return false
			}
		}
		return true
	default:
		ra, okA := toBigRat(a)
		rb, okB := toBigRat(b)
		if okA && okB {
			return ra.Cmp(rb) == 0
		}
		return false
	}
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
