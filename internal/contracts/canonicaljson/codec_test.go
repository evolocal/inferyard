package canonicaljson

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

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
