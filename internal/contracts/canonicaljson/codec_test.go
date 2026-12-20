package canonicaljson

import (
	"encoding/json"
	"math"
	"math/big"
	"reflect"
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
	doc, ok := parsed.(map[string]any)
	if !ok {
		t.Fatal("expected object for zh-core.json")
	}
	noReviews := make(map[string]any, len(doc))
	for k, v := range doc {
		if k != "review_records" {
			noReviews[k] = v
		}
	}
	bundleDigest, err := Digest(noReviews, false)
	if err != nil {
		t.Fatal(err)
	}
	docDigest, err := Digest(noReviews, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(bundleDigest, "b5a36959") {
		t.Errorf("zh-core bundle digest (no LF) = %s, want prefix b5a36959", bundleDigest)
	}
	if !strings.HasPrefix(docDigest, "695672ff") {
		t.Errorf("zh-core document digest (with LF) = %s, want prefix 695672ff", docDigest)
	}
	// Ensure json.Number preserves big int inside Marshal.
	b, err := Marshal(json.Number("9007199254740993"), Options{})
	if err != nil || string(b) != "9007199254740993" {
		t.Errorf("big int json.Number = %q, err=%v", string(b), err)
	}
}

func TestFastPathsBigIntSlicesAndStringEscapingParity(t *testing.T) {
	// int64 boundaries, uint64 max, and >64-bit big.Int fallback in ParseStrict + Marshal.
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

	// Native slice & map types (including nil vs empty) without strict roundtrip fallback.
	var nilI64 []int64
	doc := map[string]any{
		"i64":      []int64{-5, 0, 42, math.MaxInt64},
		"i64_nil":  nilI64,
		"i64_emp":  []int64{},
		"u32":      []uint32{0, 1, math.MaxUint32},
		"f64":      []float64{0.0, math.Copysign(0, -1), 1.0, 12.345, 1e-5, 1e16},
		"str":      []string{"plain", "中文\"\\\b\f\n\r\t\x00\x1f", string([]byte{'a', 0xff, 'b'})},
		"maps":     []map[string]any{{"z": int32(1), "a": uint16(2)}},
		"str_map":  map[string]string{"b": "2", "a": "1"},
	}
	got, err := Marshal(doc, Options{})
	if err != nil {
		t.Fatalf("Marshal native slices: %v", err)
	}
	wantDoc := `{"f64":[0.0,-0.0,1.0,12.345,1e-05,1e+16],"i64":[-5,0,42,9223372036854775807],"i64_emp":[],"i64_nil":null,"maps":[{"a":2,"z":1}],"str":["plain","中文\"\\\b\f\n\r\t\u0000\u001f","a` + "\uFFFD" + `b"],"str_map":{"a":"1","b":"2"},"u32":[0,1,4294967295]}`
	if string(got) != wantDoc {
		t.Fatalf("native slices mismatch:\n got=%s\nwant=%s", string(got), wantDoc)
	}

	// Verify []int64 marshal avoids strict roundtrip allocations.
	cpuRow := map[string]any{
		"source": "proc", "phase": "formal",
		"read_started_ns": int64(1000), "read_finished_ns": int64(1050),
		"host_ticks": []int64{10, 20, 30, 40, 50, 60, 70, 80},
	}
	// Warm pool.
	if _, err := MarshalCompact(cpuRow); err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(200, func() {
		_, _ = MarshalCompact(cpuRow)
	})
	if allocs > 5 {
		t.Fatalf("MarshalCompact(external-cpu row with []int64) used %.1f allocs/op, want <= 5 (no strict roundtrip)", allocs)
	}

	// Large payload (>256 KiB) must still serialize accurately without poisoning the buffer pool.
	huge := map[string]any{"blob": strings.Repeat("abcdefgh", 40*1024)}
	hugeOut, err := MarshalCompact(huge)
	if err != nil {
		t.Fatalf("MarshalCompact(huge): %v", err)
	}
	if len(hugeOut) < 320*1024 {
		t.Fatalf("unexpected huge length: %d", len(hugeOut))
	}
}

func BenchmarkMarshalCompactExternalCPU(b *testing.B) {
	cpuRow := map[string]any{
		"seq": int64(42), "phase": "formal", "source": "proc_stat",
		"read_started_ns": int64(1700000000123456), "read_finished_ns": int64(1700000000123789),
		"host_ticks": []int64{101, 202, 303, 404, 505, 606, 707, 808},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := MarshalCompact(cpuRow); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseStrictEventRow(b *testing.B) {
	raw := []byte(`{"clock_id":"clock-1","data":{"content":"hello world","finish_reason":"stop","t_first_token_ns":1050000000,"t_send_ns":1000000000,"t_terminal_ns":1250000000},"event_type":"request_finished","experiment_id":"exp-1","monotonic_ns":1250000000,"phase":"formal","request_id":"req-0001","run_id":"run-1","seq":12,"trial_id":"trial-1","utc":"2026-01-01T00:00:01Z"}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ParseStrict(raw); err != nil {
			b.Fatal(err)
		}
	}
}

type testValMarshaler struct{ V float64 }

func (m testValMarshaler) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct{ F float64 }{F: m.V})
}

type testPtrMarshaler struct{ V float64 }

func (m *testPtrMarshaler) MarshalJSON() ([]byte, error) {
	return []byte(`{"z":1.0,"a":-0.0}`), nil
}

type testTextKey struct{ S string }

func (k testTextKey) MarshalText() ([]byte, error) { return []byte(k.S), nil }

type testZeroFlag bool

func (z testZeroFlag) IsZero() bool { return !bool(z) }

type testNamedFloat float64
type testNamedFloat32 float32
type testNamedByte byte
type testNamedMap map[string]float64

type testHiddenEmbed struct {
	HiddenF float64
}

func TestReflectFloatPrecisionAndSemantics(t *testing.T) {
	negZero := math.Copysign(0, -1)
	negZero32 := float32(math.Copysign(0, -1))
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	type embeddedBase struct {
		Base float64 `json:"base"`
	}
	type payload struct {
		embeddedBase
		testHiddenEmbed
		NilEmbed    *embeddedBase
		X           float64         `json:"x"`
		NegZero     float64         `json:"neg_zero"`
		F32         float32         `json:"f32"`
		NegF32      float32         `json:"neg_f32"`
		Named       testNamedFloat  `json:"named"`
		Named32     testNamedFloat32 `json:"named32"`
		Num         json.Number     `json:"num"`
		Big         *big.Int        `json:"big"`
		Bytes       []byte          `json:"bytes"`
		NamedBytes  []testNamedByte `json:"named_bytes"`
		Raw         json.RawMessage `json:"raw"`
		RawNil      json.RawMessage `json:"raw_nil"`
		Time        time.Time       `json:"time"`
		ValM        testValMarshaler
		PtrM        *testPtrMarshaler
		NilPtrM     *testPtrMarshaler
		OmitInt     int          `json:"omit_int,omitempty"`
		OmitZero    testZeroFlag `json:"omit_zero,omitzero"`
		Quoted      int          `json:"quoted,string"`
		Dash        string       `json:"-"`
		LiteralDash string       `json:"-,"`
		MapF        map[string]float64
		NamedMap    testNamedMap
		SliceF32    []float32
		ArrF64      [2]float64
		unexported  float64
	}
	bigVal, _ := new(big.Int).SetString("123456789012345678901234567890", 10)
	in := payload{
		embeddedBase:    embeddedBase{Base: 2.0},
		testHiddenEmbed: testHiddenEmbed{HiddenF: 3.0},
		X:               1.0,
		NegZero:         negZero,
		F32:             1.0,
		NegF32:          negZero32,
		Named:           testNamedFloat(4.0),
		Named32:         testNamedFloat32(negZero32),
		Num:             json.Number("9007199254740993"),
		Big:             bigVal,
		Bytes:           []byte("hi"),
		NamedBytes:      []testNamedByte("hi"),
		Raw:             json.RawMessage(`{"b":1.0,"a":-0.0}`),
		Time:            ts,
		ValM:            testValMarshaler{V: 5.5},
		PtrM:            &testPtrMarshaler{V: 9},
		Quoted:          7,
		Dash:            "skip",
		LiteralDash:     "keep",
		MapF:            map[string]float64{"X": 1.0, "Z": negZero},
		NamedMap:        testNamedMap{"k": 1.0},
		SliceF32:        []float32{1.0, negZero32},
		ArrF64:          [2]float64{1.0, negZero},
		unexported:      99,
	}
	got, err := Marshal(in, Options{})
	if err != nil {
		t.Fatalf("Marshal(struct): %v", err)
	}
	want := `{"-":"keep","ArrF64":[1.0,-0.0],"HiddenF":3.0,"MapF":{"X":1.0,"Z":-0.0},"NamedMap":{"k":1.0},"NilEmbed":null,"NilPtrM":null,"PtrM":{"a":-0.0,"z":1.0},"SliceF32":[1.0,-0.0],"ValM":{"F":5.5},"base":2.0,"big":123456789012345678901234567890,"bytes":"aGk=","f32":1.0,"named":4.0,"named32":-0.0,"named_bytes":"aGk=","neg_f32":-0.0,"neg_zero":-0.0,"num":9007199254740993,"quoted":"7","raw":{"a":-0.0,"b":1.0},"raw_nil":null,"time":"2026-01-02T03:04:05Z","x":1.0}`
	if string(got) != want {
		t.Fatalf("Marshal(struct) mismatch:\n got=%s\nwant=%s", string(got), want)
	}

	// Ambiguous embedded fields sharing a json tag cancel out (built via StructOf to satisfy go vet).
	embA := reflect.StructOf([]reflect.StructField{{Name: "Dup", Type: reflect.TypeOf(0), Tag: `json:"dup"`}})
	embB := reflect.StructOf([]reflect.StructField{
		{Name: "Dup", Type: reflect.TypeOf(0), Tag: `json:"dup"`},
		{Name: "Extra", Type: reflect.TypeOf(0), Tag: `json:"-"`},
	})
	ambig := reflect.StructOf([]reflect.StructField{
		{Name: "A", Type: embA, Anonymous: true},
		{Name: "B", Type: embB, Anonymous: true},
		{Name: "Keep", Type: reflect.TypeOf(0.0), Tag: `json:"keep"`},
	})
	av := reflect.New(ambig).Elem()
	av.Field(0).Field(0).SetInt(1)
	av.Field(1).Field(0).SetInt(2)
	av.Field(2).SetFloat(1.0)
	if ambigGot, err := Marshal(av.Interface(), Options{}); err != nil || string(ambigGot) != `{"keep":1.0}` {
		t.Fatalf("ambiguous embed = %q, err=%v; want {\"keep\":1.0}", string(ambigGot), err)
	}

	// Reject non-finite float inside struct, map, and []float32.
	for name, bad := range map[string]any{
		"struct": struct{ X float64 }{X: math.NaN()},
		"map":    map[string]float64{"X": math.Inf(1)},
		"f32":    []float32{float32(math.Inf(-1))},
	} {
		if _, err := Marshal(bad, Options{}); err == nil {
			t.Errorf("expected error for non-finite float in %s", name)
		}
	}

	// Non-addressable pointer-receiver marshaler must not invoke MarshalJSON (matches encoding/json).
	gotVal, err := Marshal(struct{ P testPtrMarshaler }{P: testPtrMarshaler{V: 1.0}}, Options{})
	if err != nil {
		t.Fatalf("Marshal(non-addr ptr marshaler): %v", err)
	}
	if string(gotVal) != `{"P":{"V":1.0}}` {
		t.Fatalf("Marshal(non-addr ptr marshaler) = %s, want {\"P\":{\"V\":1.0}}", string(gotVal))
	}

	// Cyclic pointer, map, and slice must return errors instead of overflowing the stack.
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
}

func TestRejectsInvalidUTF8AndCollidingObjectKeys(t *testing.T) {
	cases := map[string]any{
		"map_any_dup":     map[string]any{"\x80": 1, "\x81": 2},
		"map_any_single":  map[string]any{"\xff": 1},
		"map_str":         map[string]string{"\x80": "a", "\x81": "b"},
		"map_float":       map[string]float64{"\x80": 1.0},
		"named_map_str":   testNamedMap{"\x80": 1.0},
		"text_key_utf8":   map[testTextKey]int{{S: "\x80"}: 1},
	}
	for name, val := range cases {
		if out, err := Marshal(val, Options{}); err == nil {
			t.Errorf("%s: expected error for invalid UTF-8 key, got %s", name, string(out))
		}
	}
	if out, err := Marshal(map[testCollidingKey]int{{ID: 1, Out: "same"}: 1, {ID: 2, Out: "same"}: 2}, Options{}); err == nil {
		t.Errorf("colliding TextMarshaler keys: expected error, got %s", string(out))
	}
}

type testCollidingKey struct {
	ID  int
	Out string
}

func (k testCollidingKey) MarshalText() ([]byte, error) { return []byte(k.Out), nil }
