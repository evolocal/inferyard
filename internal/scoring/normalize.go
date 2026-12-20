package scoring

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"inferyard/internal/contracts/canonicaljson"
)

var (
	quotePairs = [][2]string{
		{`"`, `"`}, {"'", "'"}, {"“", "”"}, {"‘", "’"}, {"《", "》"}, {"「", "」"}, {"『", "』"},
	}
	mdWrappers     = []string{"**", "__", "`"}
	trailingPunct  = "。.!！?？;；"
	whitespaceRe   = regexp.MustCompile(`\s+`)
	jsonPointerRe  = regexp.MustCompile(`^(?:/(?:[^~/]|~[01])*)*$`)
	arrayIndexRe   = regexp.MustCompile(`^(?:0|[1-9][0-9]*)$`)
	numPatternStr  = `([+-]?(?:[0-9]{1,3}(?:,[0-9]{3})+(?:\.[0-9]*)?|[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?)`
)

func isCJKRune(r rune) bool {
	return (r >= 0x3400 && r <= 0x4dbf) || (r >= 0x4e00 && r <= 0x9fff) || (r >= 0xf900 && r <= 0xfaff)
}

func stripOuterMD(text string) string {
	s := strings.TrimSpace(text)
	for _, w := range mdWrappers {
		n := len(w)
		if len(s) > 2*n && strings.HasPrefix(s, w) && strings.HasSuffix(s, w) && !strings.Contains(s[n:len(s)-n], w) {
			return strings.TrimSpace(s[n : len(s)-n])
		}
	}
	return s
}

func normalizeZhStrict(text string) string {
	nfkc := norm.NFKC.String(text)
	s := stripOuterMD(strings.TrimSpace(strings.TrimRight(strings.TrimSpace(nfkc), trailingPunct)))
	for iter := 0; iter < 2; iter++ {
		prev := s
		s = strings.TrimSpace(strings.TrimRight(s, trailingPunct))
		for _, pair := range quotePairs {
			if strings.HasPrefix(s, pair[0]) && strings.HasSuffix(s, pair[1]) && len(s) >= len(pair[0])+len(pair[1]) {
				s = strings.TrimSpace(s[len(pair[0]) : len(s)-len(pair[1])])
			}
		}
		if s == prev {
			break
		}
	}
	s = whitespaceRe.ReplaceAllString(s, " ")
	return stripSpacesAdjacentToCJK(s)
}

func stripSpacesAdjacentToCJK(s string) string {
	runes := []rune(s)
	out := make([]rune, 0, len(runes))
	for i := 0; i < len(runes); i++ {
		if unicode.IsSpace(runes[i]) {
			prevCJK := len(out) > 0 && isCJKRune(out[len(out)-1])
			nextCJK := i+1 < len(runes) && isCJKRune(runes[i+1])
			if prevCJK || nextCJK {
				continue
			}
		}
		out = append(out, runes[i])
	}
	return string(out)
}

// Pointer resolves an RFC6901 JSON Pointer strictly matching contracts/bundle.py.
func Pointer(value any, path string) (any, error) {
	if !jsonPointerRe.MatchString(path) {
		return nil, fmt.Errorf("invalid JSON pointer %q", path)
	}
	if path == "" {
		return value, nil
	}
	current := value
	for _, part := range strings.Split(path, "/")[1:] {
		key := strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		switch cur := current.(type) {
		case map[string]any:
			next, ok := cur[key]
			if !ok {
				return nil, errors.New("pointer key not found")
			}
			current = next
		case []any:
			if !arrayIndexRe.MatchString(key) {
				return nil, errors.New("invalid array index")
			}
			idx, err := strconv.Atoi(key)
			if err != nil || idx < 0 || idx >= len(cur) {
				return nil, errors.New("array index out of bounds")
			}
			current = cur[idx]
		default:
			return nil, errors.New("pointer traverses non-container")
		}
	}
	return current, nil
}

// TypedEqual compares two parsed JSON values matching Python scoring.typed_equal.
func TypedEqual(left, right any, unorderedArrays bool) bool {
	if unorderedArrays {
		return canonicalSortKey(left, true) == canonicalSortKey(right, true)
	}
	lr, lNum := toExactRat(left)
	rr, rNum := toExactRat(right)
	if lNum && rNum {
		return lr.Cmp(rr) == 0
	}
	if lNum || rNum {
		return false
	}
	switch l := left.(type) {
	case nil:
		return right == nil
	case bool:
		r, ok := right.(bool)
		return ok && l == r
	case string:
		r, ok := right.(string)
		return ok && l == r
	case map[string]any:
		r, ok := right.(map[string]any)
		if !ok || len(l) != len(r) {
			return false
		}
		for k, lv := range l {
			rv, exists := r[k]
			if !exists || !TypedEqual(lv, rv, false) {
				return false
			}
		}
		return true
	case []any:
		r, ok := right.([]any)
		if !ok || len(l) != len(r) {
			return false
		}
		for i := range l {
			if !TypedEqual(l[i], r[i], false) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func canonicalSortKey(v any, unordered bool) string {
	if r, ok := toExactRat(v); ok {
		if r.Sign() == 0 {
			return "num:0"
		}
		return "num:" + r.RatString()
	}
	switch val := v.(type) {
	case nil:
		return "null"
	case bool:
		if val {
			return "bool:true"
		}
		return "bool:false"
	case string:
		s, _ := canonicaljson.Marshal(val, canonicaljson.Options{})
		return "str:" + string(s)
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		b.WriteString("dict:{")
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			ks, _ := canonicaljson.Marshal(k, canonicaljson.Options{})
			b.Write(ks)
			b.WriteByte(':')
			b.WriteString(canonicalSortKey(val[k], unordered))
		}
		b.WriteByte('}')
		return b.String()
	case []any:
		parts := make([]string, len(val))
		for i, item := range val {
			parts[i] = canonicalSortKey(item, unordered)
		}
		if unordered {
			sort.Strings(parts)
			return "bag:[" + strings.Join(parts, ",") + "]"
		}
		return "list:[" + strings.Join(parts, ",") + "]"
	default:
		return fmt.Sprintf("other:%v", v)
	}
}

func toExactRat(v any) (*big.Rat, bool) {
	switch n := v.(type) {
	case json.Number:
		r, err := ParseExactRat(string(n))
		if err != nil {
			return nil, false
		}
		return r, true
	case int:
		return big.NewRat(int64(n), 1), true
	case int64:
		return big.NewRat(n, 1), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, false
		}
		r, err := ParseExactRat(strconv.FormatFloat(n, 'g', -1, 64))
		if err != nil {
			return nil, false
		}
		return r, true
	default:
		return nil, false
	}
}

func pythonTypeName(v any) string {
	switch n := v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case map[string]any:
		return "dict"
	case []any:
		return "list"
	case int, int64:
		return "int"
	case float64:
		return "float"
	case json.Number:
		if strings.ContainsAny(string(n), ".eE") {
			return "float"
		}
		return "int"
	default:
		return "object"
	}
}

func matchesExpectedType(v any, expected string) bool {
	if expected == "number" {
		if _, ok := toExactRat(v); ok {
			return true
		}
		return false
	}
	switch expected {
	case "string":
		_, ok := v.(string)
		return ok
	case "integer":
		switch n := v.(type) {
		case int, int64:
			return true
		case json.Number:
			return !strings.ContainsAny(string(n), ".eE")
		default:
			return false
		}
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "null":
		return v == nil
	default:
		return false
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func boolField(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, _ := m[key].(bool)
	return v
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func mapField(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	v, _ := m[key].(map[string]any)
	return v
}

func optIntField(m map[string]any, key string) (int, bool) {
	if m == nil {
		return 0, false
	}
	raw, exists := m[key]
	if !exists || raw == nil {
		return 0, false
	}
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case json.Number:
		n, err := strconv.Atoi(string(v))
		return n, err == nil
	case float64:
		return int(v), true
	default:
		return 0, false
	}
}

func stringSliceField(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	raw, exists := m[key]
	if !exists || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func extractCaseFieldOrder(rawCase []byte) []string {
	var c struct {
		Category string `json:"category"`
		Rules    struct {
			Fields json.RawMessage `json:"fields"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(rawCase, &c); err != nil || c.Category != "extraction" || len(c.Rules.Fields) == 0 {
		return nil
	}
	return jsonObjectKeyOrder(c.Rules.Fields)
}

func extractBundleFieldOrders(raw []byte) map[string][]string {
	var top struct {
		Cases []json.RawMessage `json:"cases"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil
	}
	out := map[string][]string{}
	for _, rawCase := range top.Cases {
		var c struct {
			CaseID string `json:"case_id"`
		}
		if err := json.Unmarshal(rawCase, &c); err != nil || c.CaseID == "" {
			continue
		}
		if order := extractCaseFieldOrder(rawCase); len(order) > 0 {
			out[c.CaseID] = order
		}
	}
	return out
}

func jsonObjectKeyOrder(raw []byte) []string {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil
	}
	var keys []string
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return nil
		}
		key, ok := kTok.(string)
		if !ok {
			return nil
		}
		keys = append(keys, key)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil
		}
	}
	return keys
}
