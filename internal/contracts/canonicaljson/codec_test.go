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
		"map_int":   map[string]int{string([]byte{0xff, 0xfe}): 1},
		"colliding": map[testCollidingKey]int{{ID: 1, Out: "same"}: 1, {ID: 2, Out: "same"}: 2},
		"bad_tm":    map[testCollidingKey]int{{ID: 1, Out: "\xff\xfe"}: 1},
	} {
		if out, err := Marshal(val, Options{}); err == nil {
			t.Errorf("%s: expected error, got %s", name, string(out))
		}
	}
}

func TestStructAndGenericMapCanonicalParity(t *testing.T) {
	type scorePayload struct {
		Score float64 `json:"score"`
	}
	negZero := math.Copysign(0, -1)
	for _, tc := range []struct {
		name string
		val  float64
		want string
	}{
		{"whole_float", 1.0, "{\"score\":1.0}\n"},
		{"pos_zero", 0.0, "{\"score\":0.0}\n"},
		{"neg_zero", negZero, "{\"score\":-0.0}\n"},
		{"sci_neg", 1e-5, "{\"score\":1e-05}\n"},
		{"sci_pos", 1e16, "{\"score\":1e+16}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bStruct, err := MarshalCompact(scorePayload{Score: tc.val})
			if err != nil {
				t.Fatalf("MarshalCompact(struct): %v", err)
			}
			bMap, err := MarshalCompact(map[string]any{"score": tc.val})
			if err != nil {
				t.Fatalf("MarshalCompact(map): %v", err)
			}
			if string(bStruct) != tc.want {
				t.Fatalf("struct = %q, want %q", string(bStruct), tc.want)
			}
			if string(bStruct) != string(bMap) {
				t.Fatalf("struct %q != map %q", string(bStruct), string(bMap))
			}
			dStruct, err := Digest(scorePayload{Score: tc.val}, false)
			if err != nil {
				t.Fatalf("Digest(struct): %v", err)
			}
			dMap, err := Digest(map[string]any{"score": tc.val}, false)
			if err != nil {
				t.Fatalf("Digest(map): %v", err)
			}
			if dStruct != dMap {
				t.Fatalf("digest mismatch: struct=%s map=%s", dStruct, dMap)
			}
		})
	}

	// Embedded structs (including unexported embedded struct and nil embedded pointer),
	// shadowing/dominance, omitempty vs omitzero on -0.0, quoted floats, arrays vs []byte, and int-keyed maps.
	type embeddedUnexported struct {
		Promoted float64   `json:"promoted"`
		Shadowed string    `json:"shadow"`
		When     time.Time `json:"when"`
	}
	type embeddedNil struct {
		Skipped int `json:"skipped"`
	}
	type complexStruct struct {
		embeddedUnexported
		*embeddedNil
		Shadowed    string       `json:"shadow"`
		ZeroTime    time.Time    `json:"zero_time,omitzero"`
		NonZeroFlag testZeroFlag `json:"non_zero_flag,omitzero"`
		PosOmitZero float64      `json:"pos_omitzero,omitzero"`
		NegOmitEmp  float64      `json:"neg_omitemp,omitempty"`
		NegKept     float64      `json:"neg_kept"`
		QuotedFloat float64      `json:"quoted_float,string"`
		QuotedNil   *int         `json:"quoted_nil,string"`
		FixedBytes  [3]byte      `json:"fixed_bytes"`
		SliceBytes  []byte       `json:"slice_bytes"`
		IntMap      map[int]int  `json:"int_map"`
		DashLit     string       `json:"-,"`
		Num         json.Number  `json:"num"`
	}
	ts := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	got, err := Marshal(complexStruct{
		embeddedUnexported: embeddedUnexported{Promoted: 2.0, Shadowed: "inner", When: ts},
		Shadowed:           "outer",
		NonZeroFlag:        testZeroFlag(true),
		PosOmitZero:        0.0,
		NegOmitEmp:         negZero,
		NegKept:            negZero,
		QuotedFloat:        1.0,
		FixedBytes:         [3]byte{1, 2, 3},
		SliceBytes:         []byte("hi"),
		IntMap:             map[int]int{2: 20, 10: 100},
		DashLit:            "dash",
		Num:                json.Number("42"),
	}, Options{})
	if err != nil {
		t.Fatalf("Marshal(complexStruct): %v", err)
	}
	want := `{"-":"dash","fixed_bytes":[1,2,3],"int_map":{"10":100,"2":20},"neg_kept":-0.0,"non_zero_flag":true,"num":42,"promoted":2.0,"quoted_float":"1.0","quoted_nil":null,"shadow":"outer","slice_bytes":"aGk=","when":"2026-02-03T04:05:06Z"}`
	if string(got) != want {
		t.Fatalf("complexStruct mismatch:\n got=%s\nwant=%s", string(got), want)
	}

	// MarshalDisplay preserves spaced separators on structs and generic maps.
	disp, err := MarshalDisplay(scorePayload{Score: 1.0})
	if err != nil || disp != `{"score": 1.0}` {
		t.Fatalf("MarshalDisplay(struct) = (%q, %v), want %q", disp, err, `{"score": 1.0}`)
	}

	// Invalid UTF-8 in json.RawMessage must be rejected.
	if out, err := Marshal(json.RawMessage("{\"a\xff\":1}"), Options{}); err == nil {
		t.Fatalf("expected error for invalid UTF-8 json.RawMessage, got %s", string(out))
	}
}

func TestWriteJSONNumberStrictRFC8259(t *testing.T) {
	valid := []struct {
		in   json.Number
		want string
	}{
		{"0", "0"},
		{"-0", "0"},
		{"-0.0", "-0.0"},
		{"1", "1"},
		{"-42", "-42"},
		{"1.0", "1.0"},
		{"0.5", "0.5"},
		{"1e5", "100000.0"},
		{"1E-5", "1e-05"},
		{"-1.5e+2", "-150.0"},
		{"123456789012345678901234567890", "123456789012345678901234567890"},
	}
	for _, tc := range valid {
		got, err := Marshal(map[string]any{"n": tc.in}, Options{})
		if err != nil {
			t.Fatalf("valid json.Number(%q) failed: %v", tc.in, err)
		}
		want := `{"n":` + tc.want + `}`
		if string(got) != want {
			t.Fatalf("json.Number(%q) = %s, want %s", tc.in, string(got), want)
		}
	}

	invalid := []json.Number{
		"",
		"-",
		"01",
		"-01",
		"00",
		"01.5",
		"+1",
		"+0.5",
		"1_000.5",
		"1_000",
		"0x1.fp2",
		" 42 ",
		" 42",
		"42 ",
		".5",
		"1.",
		"1.e5",
		"1e",
		"1e+",
		"1e-",
		"NaN",
		"Infinity",
		"1e309",
	}
	type numHolder struct {
		N json.Number `json:"n"`
	}
	for _, bad := range invalid {
		if out, err := Marshal(map[string]any{"n": bad}, Options{}); err == nil {
			t.Errorf("map json.Number(%q): expected error, got %s", bad, string(out))
		}
		if out, err := Marshal(numHolder{N: bad}, Options{}); err == nil {
			t.Errorf("struct json.Number(%q): expected error, got %s", bad, string(out))
		}
	}
}
