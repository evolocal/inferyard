package canonicaljson

import (
	"encoding/json"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	"inferyard/internal/embedded"
)

func TestRejectsDuplicateKeysAndNonFinite(t *testing.T) {
	if _, err := ParseStrict([]byte(`{"a":1,"a":2}`)); err == nil {
		t.Fatal("expected error for duplicate JSON keys")
	}
	if _, err := ParseStrict([]byte(`{"a":1} trailing`)); err == nil {
		t.Fatal("expected error for trailing JSON data")
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := Marshal(bad, Options{}); err == nil {
			t.Errorf("expected error for non-finite float %v", bad)
		}
	}
}

func TestZhCoreDigestsMatchPythonBaseline(t *testing.T) {
	raw, err := embedded.BenchmarksFS().Open("benchmarks/bundles/zh-core.json")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var buf strings.Builder
	var tmp [4096]byte
	for {
		n, rErr := raw.Read(tmp[:])
		if n > 0 {
			buf.Write(tmp[:n])
		}
		if rErr != nil {
			break
		}
	}
	parsed, err := ParseStrict([]byte(buf.String()))
	if err != nil {
		t.Fatal(err)
	}
	doc := parsed.(map[string]any)
	noReviews := make(map[string]any, len(doc))
	for k, v := range doc {
		if k != "review_records" {
			noReviews[k] = v
		}
	}
	bundleDigest, err := Digest(noReviews, false)
	if err != nil || !strings.HasPrefix(bundleDigest, "b5a36959") {
		t.Fatalf("zh-core bundle digest = %s, err=%v, want prefix b5a36959", bundleDigest, err)
	}
	docDigest, err := Digest(noReviews, true)
	if err != nil || !strings.HasPrefix(docDigest, "695672ff") {
		t.Fatalf("zh-core doc digest = %s, err=%v, want prefix 695672ff", docDigest, err)
	}
	if b, err := Marshal(json.Number("9007199254740993"), Options{}); err != nil || string(b) != "9007199254740993" {
		t.Errorf("big int json.Number = %q, err=%v", string(b), err)
	}
}

func TestFastPathsBigIntSlicesAndStringEscapingParity(t *testing.T) {
	raw := `{"a":-9223372036854775808,"b":9223372036854775807,"c":18446744073709551615,"d":1234567890123456789012345678901234567890,"e":-1234567890123456789012345678901234567890,"f":0,"g":-0}`
	parsed, err := ParseStrict([]byte(raw))
	if err != nil {
		t.Fatalf("ParseStrict big ints: %v", err)
	}
	encoded, err := Marshal(parsed, Options{})
	if err != nil {
		t.Fatalf("Marshal big ints: %v", err)
	}
	want := `{"a":-9223372036854775808,"b":9223372036854775807,"c":18446744073709551615,"d":1234567890123456789012345678901234567890,"e":-1234567890123456789012345678901234567890,"f":0,"g":0}`
	if string(encoded) != want {
		t.Fatalf("big int roundtrip mismatch:\n got=%s\nwant=%s", string(encoded), want)
	}

	var nilI64 []int64
	doc := map[string]any{
		"html":    "<tag>&ok",
		"i64":     []int64{-5, 0, 42, math.MaxInt64},
		"i64_nil": nilI64,
		"i64_emp": []int64{},
		"u32":     []uint32{0, 1, math.MaxUint32},
		"f64":     []float64{0.0, math.Copysign(0, -1), 1.0, 12.345, 1e-5, 1e16},
		"str":     []string{"plain", "中文\"\\\b\f\n\r\t\x00\x1f", string([]byte{'a', 0xff, 'b'})},
		"maps":    []map[string]any{{"z": int32(1), "a": uint16(2)}},
		"str_map": map[string]string{"b": "2", "a": "1"},
	}
	got, err := Marshal(doc, Options{})
	if err != nil {
		t.Fatalf("Marshal native slices: %v", err)
	}
	wantDoc := `{"f64":[0.0,-0.0,1.0,12.345,1e-05,1e+16],"html":"<tag>&ok","i64":[-5,0,42,9223372036854775807],"i64_emp":[],"i64_nil":null,"maps":[{"a":2,"z":1}],"str":["plain","中文\"\\\b\f\n\r\t\u0000\u001f","a` + "\uFFFD" + `b"],"str_map":{"a":"1","b":"2"},"u32":[0,1,4294967295]}`
	if string(got) != wantDoc {
		t.Fatalf("native slices mismatch:\n got=%s\nwant=%s", string(got), wantDoc)
	}

	// Verify []int64 marshal avoids strict roundtrip allocations.
	cpuRow := map[string]any{
		"source": "proc", "phase": "formal",
		"read_started_ns": int64(1000), "read_finished_ns": int64(1050),
		"host_ticks": []int64{10, 20, 30, 40, 50, 60, 70, 80},
	}
	if _, err := MarshalCompact(cpuRow); err != nil {
		t.Fatal(err)
	}
	if allocs := testing.AllocsPerRun(200, func() { _, _ = MarshalCompact(cpuRow) }); allocs > 5 {
		t.Fatalf("MarshalCompact([]int64 row) used %.1f allocs/op, want <= 5", allocs)
	}

	huge := map[string]any{"blob": strings.Repeat("abcdefgh", 40*1024)}
	if hugeOut, err := MarshalCompact(huge); err != nil || len(hugeOut) < 320*1024 {
		t.Fatalf("MarshalCompact(huge): len=%d err=%v", len(hugeOut), err)
	}
}

type testZeroFlag bool

func (z testZeroFlag) IsZero() bool { return !bool(z) }

type testCollidingKey struct {
	ID  int
	Out string
}

func (k testCollidingKey) MarshalText() ([]byte, error) { return []byte(k.Out), nil }

func TestStructRoundtripCyclesAndInvalidKeys(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	bigVal, _ := new(big.Int).SetString("123456789012345678901234567890", 10)
	type payload struct {
		B        string          `json:"b"`
		A        float64         `json:"a"`
		Big      *big.Int        `json:"big"`
		Bytes    []byte          `json:"bytes"`
		Raw      json.RawMessage `json:"raw"`
		Time     time.Time       `json:"time"`
		OmitInt  int             `json:"omit_int,omitempty"`
		OmitZero testZeroFlag    `json:"omit_zero,omitzero"`
		Quoted   int             `json:"quoted,string"`
		Dash     string          `json:"-"`
	}
	got, err := Marshal(payload{
		B: "<ok>&", A: 1.5, Big: bigVal, Bytes: []byte("hi"),
		Raw: json.RawMessage(`{"z":1.0,"a":-0.0}`), Time: ts, Quoted: 7, Dash: "skip",
	}, Options{})
	if err != nil {
		t.Fatalf("Marshal(struct): %v", err)
	}
	want := `{"a":1.5,"b":"<ok>&","big":123456789012345678901234567890,"bytes":"aGk=","quoted":"7","raw":{"a":-0.0,"z":1.0},"time":"2026-01-02T03:04:05Z"}`
	if string(got) != want {
		t.Fatalf("Marshal(struct) mismatch:\n got=%s\nwant=%s", string(got), want)
	}

	// Non-finite float inside struct, map, slice.
	for name, bad := range map[string]any{
		"struct": struct{ X float64 }{X: math.NaN()},
		"map":    map[string]float64{"X": math.Inf(1)},
		"f32":    []float32{float32(math.Inf(-1))},
	} {
		if _, err := Marshal(bad, Options{}); err == nil {
			t.Errorf("expected error for non-finite float in %s", name)
		}
	}

	// Cyclic pointer, map, and slice must return errors.
	type node struct {
		Next *node `json:"next"`
	}
	n := &node{}
	n.Next = n
	if _, err := Marshal(n, Options{}); err == nil {
		t.Error("expected error for cyclic struct pointer")
	}
	cyclicMap := map[string]any{}
	cyclicMap["self"] = cyclicMap
	if _, err := Marshal(cyclicMap, Options{}); err == nil {
		t.Error("expected error for cyclic map")
	}
	cyclicSlice := []any{nil}
	cyclicSlice[0] = cyclicSlice
	if _, err := Marshal(cyclicSlice, Options{}); err == nil {
		t.Error("expected error for cyclic slice")
	}

	// Invalid UTF-8 map keys and colliding TextMarshaler keys.
	for name, val := range map[string]any{
		"map_any":   map[string]any{"\x80": 1},
		"map_str":   map[string]string{"\x80": "a"},
		"map_float": map[string]float64{"\x80": 1.0},
		"colliding": map[testCollidingKey]int{{ID: 1, Out: "same"}: 1, {ID: 2, Out: "same"}: 2},
	} {
		if out, err := Marshal(val, Options{}); err == nil {
			t.Errorf("%s: expected error, got %s", name, string(out))
		}
	}
}
