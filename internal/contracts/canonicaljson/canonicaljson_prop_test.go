package canonicaljson

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

type propNamedFloat64 float64
type propNamedFloat32 float32
type propZeroFlag bool

func (z propZeroFlag) IsZero() bool { return !bool(z) }

type propEmbedBase struct {
	BaseF float64 `json:"base_f"`
}

type propTextKey struct {
	ID  int
	Out string
}

func (k propTextKey) MarshalText() ([]byte, error) { return []byte(k.Out), nil }

type propCycleNode struct {
	ID   int            `json:"id"`
	Next *propCycleNode `json:"next,omitempty"`
	Alt  *propCycleNode `json:"alt,omitempty"`
}

var propAmbiguousEmbedType = func() reflect.Type {
	embA := reflect.StructOf([]reflect.StructField{
		{Name: "Clash", Type: reflect.TypeOf(0), Tag: `json:"clash"`},
	})
	embB := reflect.StructOf([]reflect.StructField{
		{Name: "Clash", Type: reflect.TypeOf(0), Tag: `json:"clash"`},
		{Name: "Ignored", Type: reflect.TypeOf(0), Tag: `json:"-"`},
	})
	return reflect.StructOf([]reflect.StructField{
		{Name: "A", Type: embA, Anonymous: true},
		{Name: "B", Type: embB, Anonymous: true},
		{Name: "Keep", Type: reflect.TypeOf(0.0), Tag: `json:"keep"`},
	})
}()

func drawFiniteFloat64(t *rapid.T, label string) float64 {
	kind := rapid.IntRange(0, 5).Draw(t, label+"_kind")
	switch kind {
	case 0:
		return 0.0
	case 1:
		return math.Copysign(0, -1)
	case 2:
		return float64(rapid.Int64Range(-1_000_000, 1_000_000).Draw(t, label+"_whole"))
	case 3:
		return rapid.Float64Range(-1e12, 1e12).Draw(t, label+"_mid")
	case 4:
		exp := rapid.IntRange(-20, 25).Draw(t, label+"_exp")
		mant := rapid.Float64Range(-9.9, 9.9).Draw(t, label+"_mant")
		v := mant * math.Pow10(exp)
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return 1.5
		}
		return v
	default:
		return float64(rapid.IntRange(-10, 10).Draw(t, label+"_small"))
	}
}

func drawFiniteFloat32(t *rapid.T, label string) float32 {
	kind := rapid.IntRange(0, 3).Draw(t, label+"_kind")
	switch kind {
	case 0:
		return float32(0.0)
	case 1:
		return float32(math.Copysign(0, -1))
	case 2:
		return float32(rapid.Int32Range(-10000, 10000).Draw(t, label+"_whole"))
	default:
		return rapid.Float32Range(-1e6, 1e6).Draw(t, label+"_range")
	}
}

func assertKeysStrictlySorted(t *rapid.T, raw []byte) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var walk func()
	walk = func() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatalf("decode token failed: %v", err)
		}
		d, ok := tok.(json.Delim)
		if !ok {
			return
		}
		switch d {
		case '{':
			var prev string
			first := true
			for dec.More() {
				kTok, err := dec.Token()
				if err != nil {
					t.Fatalf("decode key failed: %v", err)
				}
				k, ok := kTok.(string)
				if !ok {
					t.Fatalf("expected string key, got %T", kTok)
				}
				if !first && prev >= k {
					t.Fatalf("object keys not strictly sorted: %q >= %q in %s", prev, k, string(raw))
				}
				prev = k
				first = false
				walk()
			}
			if _, err := dec.Token(); err != nil {
				t.Fatalf("decode object end failed: %v", err)
			}
		case '[':
			for dec.More() {
				walk()
			}
			if _, err := dec.Token(); err != nil {
				t.Fatalf("decode array end failed: %v", err)
			}
		}
	}
	walk()
	if _, err := dec.Token(); err != io.EOF {
		t.Fatalf("unexpected trailing token: %v", err)
	}
}

// TestPropCanonicalJSONReflectFloatSemanticsAndRoundtrip covers INF-696-canonicaljson-01.
func TestPropCanonicalJSONReflectFloatSemanticsAndRoundtrip(t *testing.T) {
	type propPayload struct {
		propEmbedBase
		F64         float64            `json:"f64"`
		F32         float32            `json:"f32"`
		NegZero     float64            `json:"neg_zero"`
		Named64     propNamedFloat64   `json:"named64"`
		Named32     propNamedFloat32   `json:"named32"`
		I64         int64              `json:"i64"`
		U64         uint64             `json:"u64"`
		BigInt      *big.Int           `json:"big_int"`
		Num         json.Number        `json:"num"`
		RawBytes    []byte             `json:"raw_bytes"`
		OmitInt     int                `json:"omit_int,omitempty"`
		OmitZero    propZeroFlag       `json:"omit_zero,omitzero"`
		QuotedInt   int64              `json:"quoted_int,string"`
		MapF        map[string]float64 `json:"map_f"`
		SliceF32    []float32          `json:"slice_f32"`
		unexported  float64
	}

	rapid.Check(t, func(rt *rapid.T) {
		f64 := drawFiniteFloat64(rt, "f64")
		f32 := drawFiniteFloat32(rt, "f32")
		baseF := drawFiniteFloat64(rt, "base_f")
		named64 := propNamedFloat64(drawFiniteFloat64(rt, "named64"))
		named32 := propNamedFloat32(drawFiniteFloat32(rt, "named32"))
		i64 := rapid.Int64().Draw(rt, "i64")
		u64 := rapid.Uint64().Draw(rt, "u64")
		bigDigits := rapid.StringMatching(`-?[1-9][0-9]{18,28}`).Draw(rt, "big_int")
		bi, ok := new(big.Int).SetString(bigDigits, 10)
		if !ok {
			rt.Fatalf("bad big int %q", bigDigits)
		}
		numInt := rapid.Int64().Draw(rt, "num_int")
		rawBytes := rapid.SliceOfN(rapid.Byte(), 0, 16).Draw(rt, "raw_bytes")
		omitInt := rapid.IntRange(0, 2).Draw(rt, "omit_int")
		omitZero := propZeroFlag(rapid.Bool().Draw(rt, "omit_zero"))
		quotedInt := rapid.Int64Range(-10000, 10000).Draw(rt, "quoted_int")

		mapSize := rapid.IntRange(0, 5).Draw(rt, "map_size")
		mapF := make(map[string]float64, mapSize)
		for i := 0; i < mapSize; i++ {
			k := rapid.StringMatching(`[a-z][a-z0-9_]{0,6}`).Draw(rt, "mk")
			mapF[k] = drawFiniteFloat64(rt, "mv")
		}
		sliceLen := rapid.IntRange(0, 5).Draw(rt, "slice_len")
		sliceF32 := make([]float32, sliceLen)
		for i := 0; i < sliceLen; i++ {
			sliceF32[i] = drawFiniteFloat32(rt, "sv")
		}

		opts := Options{
			TrailingNewline:  rapid.Bool().Draw(rt, "trailing_nl"),
			SpacedSeparators: rapid.Bool().Draw(rt, "spaced_sep"),
		}
		val := propPayload{
			propEmbedBase: propEmbedBase{BaseF: baseF},
			F64:           f64,
			F32:           f32,
			NegZero:       math.Copysign(0, -1),
			Named64:       named64,
			Named32:       named32,
			I64:           i64,
			U64:           u64,
			BigInt:        bi,
			Num:           json.Number(strconv.FormatInt(numInt, 10)),
			RawBytes:      rawBytes,
			OmitInt:       omitInt,
			OmitZero:      omitZero,
			QuotedInt:     quotedInt,
			MapF:          mapF,
			SliceF32:      sliceF32,
			unexported:    math.NaN(), // unexported fields must be ignored
		}

		encoded, err := Marshal(val, opts)
		if err != nil {
			rt.Fatalf("Marshal finite struct failed: %v", err)
		}
		assertKeysStrictlySorted(rt, encoded)

		parsed, err := ParseStrict(encoded)
		if err != nil {
			rt.Fatalf("ParseStrict failed on %s: %v", string(encoded), err)
		}
		obj, ok := parsed.(map[string]any)
		if !ok {
			rt.Fatalf("expected object, got %T", parsed)
		}

		// Every float64/float32 field (including whole numbers and -0.0) must parse back as float64, not integer json.Number.
		for _, field := range []string{"base_f", "f64", "f32", "neg_zero", "named64", "named32"} {
			if _, isFloat := obj[field].(float64); !isFloat {
				rt.Fatalf("field %q parsed as %T (%v), want float64 in %s", field, obj[field], obj[field], string(encoded))
			}
		}
		if nz := obj["neg_zero"].(float64); nz != 0 || !math.Signbit(nz) {
			rt.Fatalf("neg_zero signbit lost: got %v in %s", nz, string(encoded))
		}
		if _, hasOmitInt := obj["omit_int"]; hasOmitInt != (omitInt != 0) {
			rt.Fatalf("omit_int presence=%v want %v", hasOmitInt, omitInt != 0)
		}
		if _, hasOmitZero := obj["omit_zero"]; hasOmitZero != bool(omitZero) {
			rt.Fatalf("omit_zero presence=%v want %v", hasOmitZero, bool(omitZero))
		}
		if qStr, ok := obj["quoted_int"].(string); !ok || qStr != strconv.FormatInt(quotedInt, 10) {
			rt.Fatalf("quoted_int=%v want %q", obj["quoted_int"], strconv.FormatInt(quotedInt, 10))
		}

		// Idempotence: Marshal(ParseStrict(Marshal(v))) == Marshal(v).
		reEncoded, err := Marshal(parsed, opts)
		if err != nil {
			rt.Fatalf("re-Marshal failed: %v", err)
		}
		if !bytes.Equal(encoded, reEncoded) {
			rt.Fatalf("canonical idempotence mismatch:\n  first=%s\n second=%s", string(encoded), string(reEncoded))
		}

		// Same-depth colliding embedded fields cancel out cleanly.
		av := reflect.New(propAmbiguousEmbedType).Elem()
		av.Field(0).Field(0).SetInt(rapid.Int64Range(-100, 100).Draw(rt, "ambig_a"))
		av.Field(1).Field(0).SetInt(rapid.Int64Range(-100, 100).Draw(rt, "ambig_b"))
		av.Field(2).SetFloat(f64)
		ambigRaw, err := Marshal(av.Interface(), Options{})
		if err != nil {
			rt.Fatalf("Marshal ambiguous embed failed: %v", err)
		}
		ambigParsed, err := ParseStrict(ambigRaw)
		if err != nil {
			rt.Fatalf("ParseStrict ambiguous embed failed: %v", err)
		}
		ambigObj := ambigParsed.(map[string]any)
		if _, exists := ambigObj["clash"]; exists {
			rt.Fatalf("ambiguous embedded field 'clash' leaked into %s", string(ambigRaw))
		}
		if _, ok := ambigObj["keep"].(float64); !ok {
			rt.Fatalf("expected float64 'keep' in %s", string(ambigRaw))
		}

		// Non-finite floats in any nested struct, slice, or map must return an error.
		badFloat := rapid.SampledFrom([]float64{math.NaN(), math.Inf(1), math.Inf(-1)}).Draw(rt, "bad_float")
		loc := rapid.IntRange(0, 4).Draw(rt, "bad_loc")
		var badVal any
		switch loc {
		case 0:
			badVal = struct{ X float64 }{X: badFloat}
		case 1:
			badVal = struct{ Inner []float32 }{Inner: []float32{1.0, float32(badFloat)}}
		case 2:
			badVal = map[string]float64{"ok": 1.0, "bad": badFloat}
		case 3:
			badVal = map[string]any{"nested": []any{struct{ N propNamedFloat64 }{N: propNamedFloat64(badFloat)}}}
		default:
			badVal = []float64{0.0, badFloat}
		}
		if out, err := Marshal(badVal, opts); err == nil {
			rt.Fatalf("expected error for non-finite float %v at loc=%d, got %s", badFloat, loc, string(out))
		}
	})
}

func drawInvalidUTF8(t *rapid.T, label string) string {
	prefix := rapid.StringN(0, 4, -1).Draw(t, label+"_pre")
	badSeq := rapid.SampledFrom([]string{
		"\x80", "\xff", "\xfe", "\xc0\xaf", "\xe2\x82", "\xf0\x9f\x98", "\xed\xa0\x80",
	}).Draw(t, label+"_bad")
	suffix := rapid.StringN(0, 4, -1).Draw(t, label+"_suf")
	return prefix + badSeq + suffix
}

// TestPropCanonicalJSONRejectsInvalidUTF8AndDuplicateKeys covers INF-696-canonicaljson-02.
func TestPropCanonicalJSONRejectsInvalidUTF8AndDuplicateKeys(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 5).Draw(rt, "n")
		injectBadUTF8 := rapid.Bool().Draw(rt, "inject_bad_utf8")
		injectCollision := rapid.Bool().Draw(rt, "inject_collision")

		keys := make([]string, n)
		for i := 0; i < n; i++ {
			keys[i] = rapid.StringN(0, 12, -1).Draw(rt, "k")
		}
		badIdx := rapid.IntRange(0, n-1).Draw(rt, "bad_idx")
		if injectBadUTF8 {
			keys[badIdx] = drawInvalidUTF8(rt, "invalid_key")
		}

		anyMap := make(map[string]any, n)
		strMap := make(map[string]string, n)
		fltMap := make(map[string]float64, n)
		anyInvalid := false
		for i, k := range keys {
			if !utf8.ValidString(k) {
				anyInvalid = true
			}
			anyMap[k] = i
			strMap[k] = "v"
			fltMap[k] = float64(i)
		}

		for name, container := range map[string]any{
			"map[string]any":     anyMap,
			"map[string]string":  strMap,
			"map[string]float64": fltMap,
		} {
			out, err := Marshal(container, Options{})
			if anyInvalid {
				if err == nil {
					rt.Fatalf("%s: expected invalid UTF-8 key error, got %s", name, string(out))
				}
			} else {
				if err != nil {
					rt.Fatalf("%s: unexpected error for valid UTF-8 keys: %v", name, err)
				}
				if _, pErr := ParseStrict(out); pErr != nil {
					rt.Fatalf("%s: ParseStrict failed on %s: %v", name, string(out), pErr)
				}
			}
		}

		// TextMarshaler map keys: reject invalid UTF-8 or duplicate marshaled keys.
		tm := make(map[propTextKey]int, n+1)
		seenText := make(map[string]bool, n+1)
		hasDupText := false
		hasInvalidText := false
		for i, k := range keys {
			if !utf8.ValidString(k) {
				hasInvalidText = true
			}
			if seenText[k] {
				hasDupText = true
			}
			seenText[k] = true
			tm[propTextKey{ID: i, Out: k}] = i
		}
		if injectCollision {
			dupKey := keys[0]
			tm[propTextKey{ID: n + 100, Out: dupKey}] = n + 100
			hasDupText = true
		}
		out, err := Marshal(tm, Options{})
		if hasInvalidText || hasDupText {
			if err == nil {
				rt.Fatalf("TextMarshaler map: expected error (invalidUTF8=%v dup=%v), got %s", hasInvalidText, hasDupText, string(out))
			}
		} else {
			if err != nil {
				rt.Fatalf("TextMarshaler map: unexpected error: %v", err)
			}
			if _, pErr := ParseStrict(out); pErr != nil {
				rt.Fatalf("TextMarshaler map: ParseStrict failed: %v", pErr)
			}
		}

		// Struct tag names with invalid UTF-8 must be rejected by computeStructFields.
		badTagName := drawInvalidUTF8(rt, "bad_tag")
		// Remove commas so parseJSONTag keeps the invalid UTF-8 bytes in the tag name.
		badTagName = strings.ReplaceAll(badTagName, ",", "")
		if !utf8.ValidString(badTagName) {
			st := reflect.StructOf([]reflect.StructField{
				{Name: "F", Type: reflect.TypeOf(0), Tag: reflect.StructTag("json:" + strconv.Quote(badTagName))},
			})
			res := computeStructFields(st)
			if res.err == nil {
				rt.Fatalf("computeStructFields accepted invalid UTF-8 tag %q", badTagName)
			}
		}
	})
}

// TestPropCanonicalJSONDetectsCyclesAndAllowsSharedDAGs covers INF-696-canonicaljson-03.
func TestPropCanonicalJSONDetectsCyclesAndAllowsSharedDAGs(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		depth := rapid.IntRange(1, 80).Draw(rt, "depth")
		containerKind := rapid.IntRange(0, 2).Draw(rt, "kind") // 0=ptr, 1=slice, 2=map
		makeCycle := rapid.Bool().Draw(rt, "make_cycle")
		var root any
		switch containerKind {
		case 0:
			nodes := make([]*propCycleNode, depth)
			for i := 0; i < depth; i++ {
				nodes[i] = &propCycleNode{ID: i}
				if i > 0 {
					nodes[i-1].Next = nodes[i]
				}
			}
			if makeCycle {
				nodes[depth-1].Next = nodes[rapid.IntRange(0, depth-1).Draw(rt, "cycle_target")]
			} else {
				sharedLeaf := &propCycleNode{ID: 999}
				nodes[depth-1].Next, nodes[depth-1].Alt = sharedLeaf, sharedLeaf
				if depth >= 2 {
					nodes[0].Alt = sharedLeaf
				}
			}
			root = nodes[0]
		case 1:
			s := make([][]any, depth)
			for i := 0; i < depth; i++ {
				s[i] = make([]any, 1)
			}
			for i := 0; i < depth-1; i++ {
				s[i][0] = s[i+1]
			}
			if makeCycle {
				s[depth-1][0] = s[rapid.IntRange(0, depth-1).Draw(rt, "cycle_target")]
			} else {
				sharedLeaf := []any{"leaf", 1}
				s[depth-1][0] = sharedLeaf
				s[depth-1] = append(s[depth-1], sharedLeaf)
			}
			root = s[0]
		default:
			m := make([]map[string]any, depth)
			for i := 0; i < depth; i++ {
				m[i] = map[string]any{}
			}
			for i := 0; i < depth-1; i++ {
				m[i]["next"] = m[i+1]
			}
			if makeCycle {
				m[depth-1]["next"] = m[rapid.IntRange(0, depth-1).Draw(rt, "cycle_target")]
			} else {
				sharedLeaf := map[string]any{"k": "v"}
				m[depth-1]["a"], m[depth-1]["b"] = sharedLeaf, sharedLeaf
			}
			root = m[0]
		}
		out, err := Marshal(root, Options{})
		if makeCycle {
			if err == nil {
				rt.Fatalf("cyclic kind=%d depth=%d succeeded: %s", containerKind, depth, string(out))
			}
			return
		}
		if err != nil {
			rt.Fatalf("acyclic DAG kind=%d depth=%d failed: %v", containerKind, depth, err)
		}
		if _, pErr := ParseStrict(out); pErr != nil {
			rt.Fatalf("ParseStrict acyclic DAG kind=%d depth=%d failed: %v", containerKind, depth, pErr)
		}
	})
}
