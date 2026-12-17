package analysis

import (
	"testing"
)

func testLinuxExternalCPURow(rs, rf, busy, idle, svc int64, reqID any) map[string]any {
	return map[string]any{
		"source":                 ExternalCPULinuxSource,
		"phase":                  "formal",
		"request_id":             reqID,
		"read_started_ns":        rs,
		"read_finished_ns":       rf,
		"server_pid":             int64(4242),
		"process_start_ticks":    int64(9999),
		"boot_id":                "boot-1",
		"clock_ticks_per_second": int64(100),
		"host_ticks":             []any{busy, int64(0), int64(0), idle, int64(0), int64(0), int64(0), int64(0)},
		"service_ticks":          svc,
		"missing_reason":         nil,
	}
}

func testExternalCPUEndpoint() map[string]any {
	return map[string]any{
		"server_pid":          int64(4242),
		"process_start_ticks": int64(9999),
	}
}

func TestReduceExternalCPUCoalescesShortRequestEndWindowsAndPreservesCoverage(t *testing.T) {
	ep := testExternalCPUEndpoint()
	var (
		rows     []map[string]any
		requests []map[string]any
		busy     int64 = 1000
		idle     int64 = 9000
		svc      int64 = 100
		tNS      int64 = 1_000_000_000
	)
	// Baseline before requests.
	rows = append(rows, testLinuxExternalCPURow(tNS-50_000, tNS, busy, idle, svc, nil))

	// Simulate 40 rapid 5ms fake-engine requests on a 4-vCPU Linux VM (USER_HZ=100):
	// total over 200ms = 80 ticks (2 ticks per 5ms), true external load = 12.5% (10/80),
	// plus an initial 2ms window and a trailing 2ms window where a single CLI tick
	// lands in a 1-tick window (raw 1/1 = 100% quantization spike).
	tNS += 2_000_000
	busy += 1 // 1/1 = 100% raw spike in 2ms window
	rows = append(rows, testLinuxExternalCPURow(tNS-50_000, tNS, busy, idle, svc, "req-0"))
	requests = append(requests, map[string]any{
		"request_id":      "req-0",
		"execution_state": "completed",
		"t_send_ns":       tNS - 1_500_000,
		"t_terminal_ns":   tNS - 100_000,
	})

	for i := 1; i <= 40; i++ {
		reqStart := tNS + 100_000
		tNS += 5_000_000
		reqEnd := tNS - 100_000
		// Every 4th request (20ms): 1 external busy tick + 7 idle ticks (12.5% load).
		// Other requests: 2 idle ticks (0% external load).
		if i%4 == 0 {
			busy += 1
			idle += 1
		} else {
			idle += 2
		}
		reqID := "req-mid"
		rows = append(rows, testLinuxExternalCPURow(tNS-50_000, tNS, busy, idle, svc, reqID))
		requests = append(requests, map[string]any{
			"request_id":      reqID,
			"execution_state": "completed",
			"t_send_ns":       reqStart,
			"t_terminal_ns":   reqEnd,
		})
	}

	// Trailing 2ms tail request right after the 202ms mark with 1/1 = 100% raw tick spike.
	tailStart := tNS + 100_000
	tNS += 2_000_000
	tailEnd := tNS - 100_000
	busy += 1
	rows = append(rows, testLinuxExternalCPURow(tNS-50_000, tNS, busy, idle, svc, "req-tail"))
	requests = append(requests, map[string]any{
		"request_id":      "req-tail",
		"execution_state": "completed",
		"t_send_ns":       tailStart,
		"t_terminal_ns":   tailEnd,
	})

	red, err := ReduceExternalCPU(rows, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU: %v", err)
	}
	maxPct, ok := strictFiniteFloat(red["observed_max_percent"])
	if !ok {
		t.Fatalf("expected valid observed_max_percent, got %#v", red["observed_max_percent"])
	}
	if maxPct >= 25.0 {
		t.Fatalf("observed_max_percent = %.2f%%, want < 25%% after coalescing 1-tick quantization spikes", maxPct)
	}

	win := AssessExternalCPUWindows(red, requests, map[string]any{
		"max_external_cpu_percent":      25.0,
		"max_external_interval_seconds": 1.0,
	})
	if !asBool(win["all_requests_eligible"]) {
		t.Fatalf("expected all requests covered and eligible after coalescing, got %#v", win["requests"])
	}
}

func TestReduceExternalCPUPreservesSustainedHighLoadAcrossCoalescedWindows(t *testing.T) {
	ep := testExternalCPUEndpoint()
	var (
		rows       []map[string]any
		busy int64 = 1000
		idle int64 = 9000
		svc  int64 = 100
		tNS  int64 = 1_000_000_000
	)
	rows = append(rows, testLinuxExternalCPURow(tNS-50_000, tNS, busy, idle, svc, nil))
	// 50 rapid 5ms samples (250ms total) with genuine 75% sustained external load (3 busy, 1 idle per 2 samples).
	for i := 1; i <= 50; i++ {
		tNS += 5_000_000
		if i%2 == 0 {
			busy += 3
			idle += 1
		}
		rows = append(rows, testLinuxExternalCPURow(tNS-50_000, tNS, busy, idle, svc, "req"))
	}

	red, err := ReduceExternalCPU(rows, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU: %v", err)
	}
	maxPct, ok := strictFiniteFloat(red["observed_max_percent"])
	if !ok {
		t.Fatalf("expected valid observed_max_percent, got %#v", red["observed_max_percent"])
	}
	if maxPct < 70.0 || maxPct > 80.0 {
		t.Fatalf("observed_max_percent = %.2f%%, want ~75%% for genuine sustained load", maxPct)
	}
}

func TestReduceExternalCPUDoesNotMaskRegressionOrGapInsideShortBurst(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)
	rows := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+2_000_000, tNS+2_050_000, 1005, 9005, 100, "r1"),
		// Counter regression on an intermediate 2ms sample must still be reported.
		testLinuxExternalCPURow(tNS+4_000_000, tNS+4_050_000, 1002, 9010, 100, "r2"),
		// Sampling gap (> 400ms for intervalMS=200) after a short sample must still be reported.
		testLinuxExternalCPURow(tNS+500_000_000, tNS+500_050_000, 1050, 9200, 100, "r3"),
	}

	red, err := ReduceExternalCPU(rows, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU: %v", err)
	}
	ivs := asMapSlice(red["intervals"])
	if len(ivs) != 4 {
		t.Fatalf("intervals len = %d, want 4", len(ivs))
	}
	if got := asString(ivs[2]["missing_reason"]); got != "counter_regression" {
		t.Fatalf("interval[2] missing_reason = %q, want counter_regression", got)
	}
	if got := asString(ivs[3]["missing_reason"]); got != "sampling_gap" {
		t.Fatalf("interval[3] missing_reason = %q, want sampling_gap", got)
	}
}

func TestReduceExternalCPUIsolatedSubResolutionLinuxIntervalReportsMissing(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)
	// Only 2 samples, 2ms apart, 1 host tick -> cannot coalesce forward or backward.
	tiny := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+2_000_000, tNS+2_050_000, 1001, 9000, 100, "r1"),
	}
	redTiny, err := ReduceExternalCPU(tiny, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU tiny: %v", err)
	}
	if redTiny["observed_max_percent"] != nil {
		t.Fatalf("expected nil observed_max_percent for isolated 1-tick interval, got %#v", redTiny["observed_max_percent"])
	}
	ivs := asMapSlice(redTiny["intervals"])
	if got := asString(ivs[1]["missing_reason"]); got != "below_resolution_interval" {
		t.Fatalf("interval[1] missing_reason = %q, want below_resolution_interval", got)
	}

	// Contrast: 2 samples with high counter resolution (1000 ticks, e.g. boundary pair) still emits valid pct.
	resolved := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+48_000_000, tNS+48_050_000, 1010, 9990, 105, "r1"),
	}
	redRes, err := ReduceExternalCPU(resolved, ep, 5000)
	if err != nil {
		t.Fatalf("ReduceExternalCPU resolved: %v", err)
	}
	maxPct, ok := strictFiniteFloat(redRes["observed_max_percent"])
	if !ok || maxPct < 0.4 || maxPct > 0.6 {
		t.Fatalf("expected ~0.5%% for resolved 2-sample boundary pair, got %#v", redRes["observed_max_percent"])
	}
}

func testMacOSExternalCPURow(rs, rf, user, sys, idle, svc int64, reqID any) map[string]any {
	return map[string]any{
		"source":                 ExternalCPUMacOSSource,
		"phase":                  "formal",
		"request_id":             reqID,
		"read_started_ns":        rs,
		"read_finished_ns":       rf,
		"server_pid":             int64(4242),
		"process_start_ticks":    int64(9999),
		"boot_id":                "boot-mac-1",
		"clock_ticks_per_second": int64(ExternalCPUMacOSTicksPerSecond),
		"host_ticks":             []any{user, int64(0), sys, idle},
		"service_ticks":          svc,
		"missing_reason":         nil,
	}
}

func TestReduceExternalCPUShortSkewCoalescesWhileFullWindowSkewRemainsReported(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)

	// Case 1: 1-tick sequential /proc read skew inside a 2ms window resolves across the 100ms span.
	shortSkew := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		// busyDelta=0, svcDelta=1 in 2ms (total=1) -> transient sequential read skew.
		testLinuxExternalCPURow(tNS+2_000_000, tNS+2_050_000, 1000, 9001, 101, "r1"),
		// By 100ms (total=40): host busy caught up (+10), service (+6), external = 4/40 = 10%.
		testLinuxExternalCPURow(tNS+100_000_000, tNS+100_050_000, 1010, 9030, 106, "r2"),
	}
	redShort, err := ReduceExternalCPU(shortSkew, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU shortSkew: %v", err)
	}
	maxPct, ok := strictFiniteFloat(redShort["observed_max_percent"])
	if !ok || maxPct < 9.9 || maxPct > 10.1 {
		t.Fatalf("shortSkew observed_max_percent = %#v, want ~10%%", redShort["observed_max_percent"])
	}

	// Case 2: persistent skew over a full-resolution window must NOT be clamped or hidden.
	fullSkew := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+150_000_000, tNS+150_050_000, 1010, 9050, 120, "r1"),
	}
	redFull, err := ReduceExternalCPU(fullSkew, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU fullSkew: %v", err)
	}
	ivs := asMapSlice(redFull["intervals"])
	if got := asString(ivs[1]["missing_reason"]); got != "host_process_counter_skew" {
		t.Fatalf("fullSkew missing_reason = %q, want host_process_counter_skew", got)
	}
}

func TestReduceExternalCPUSingleVCPUNormalIntervalAndSamplingGapBoundary(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)

	// 1-vCPU Linux VM with intervalMS=200 (maxSpanNS=400ms): 205ms windows yield 19 ticks each.
	// Neither can coalesce forward without exceeding maxSpanNS (410ms > 400ms), yet 19 >= 10 must emit valid pct.
	singleVCPU := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+205_000_000, tNS+205_050_000, 1002, 9017, 100, "r1"),
		testLinuxExternalCPURow(tNS+410_000_000, tNS+410_050_000, 1004, 9034, 100, "r2"),
	}
	red1, err := ReduceExternalCPU(singleVCPU, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU singleVCPU: %v", err)
	}
	if valid, _ := strictInt(red1["valid_intervals"]); valid != 2 {
		t.Fatalf("singleVCPU valid_intervals = %d, want 2 (intervals=%#v)", valid, red1["intervals"])
	}

	// Sampling gap boundary: S0=0ms, S1=50ms (10 ticks < 20), S2=420ms (S2-S1=370ms <= 400ms, S2-S0=420ms > 400ms).
	// S1 must NOT coalesce forward across maxSpanNS into S2, so S2 remains valid instead of a false sampling_gap.
	boundary := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+50_000_000, tNS+50_050_000, 1001, 9009, 100, "r1"),
		testLinuxExternalCPURow(tNS+420_000_000, tNS+420_050_000, 1011, 9140, 100, "r2"),
	}
	redB, err := ReduceExternalCPU(boundary, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU boundary: %v", err)
	}
	ivs := asMapSlice(redB["intervals"])
	if got := asString(ivs[2]["missing_reason"]); got != "" {
		t.Fatalf("boundary interval[2] missing_reason = %q, want valid interval without false sampling_gap", got)
	}
}

func TestReduceExternalCPUMacOSCoalescesShortBurstsAndPreservesIsolatedPair(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)

	// Burst of 2ms macOS samples with an isolated 100% micro-burst inside the first 2ms,
	// averaging to 5% external CPU over 120ms.
	var (
		rows       []map[string]any
		user int64 = 1_000_000
		idle int64 = 9_000_000
		svc  int64 = 100_000
	)
	rows = append(rows, testMacOSExternalCPURow(tNS, tNS+50_000, user, 0, idle, svc, nil))
	// 2ms micro-burst: 100% external for 2ms (8_000 us on 4 cores).
	tNS += 2_000_000
	user += 8_000
	rows = append(rows, testMacOSExternalCPURow(tNS, tNS+50_000, user, 0, idle, svc, "r0"))
	// Remaining 59 * 2ms = 118ms mostly idle.
	for i := 1; i <= 59; i++ {
		tNS += 2_000_000
		idle += 8_000
		rows = append(rows, testMacOSExternalCPURow(tNS, tNS+50_000, user, 0, idle, svc, "r"))
	}
	redMac, err := ReduceExternalCPU(rows, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU macOS burst: %v", err)
	}
	maxPct, ok := strictFiniteFloat(redMac["observed_max_percent"])
	if !ok || maxPct >= 10.0 {
		t.Fatalf("macOS burst observed_max_percent = %#v, want < 10%% after coalescing", redMac["observed_max_percent"])
	}

	// Isolated 2-sample macOS boundary pair (48ms apart) still emits valid percentage.
	pair := []map[string]any{
		testMacOSExternalCPURow(1_000_000_000, 1_000_050_000, 1_000_000, 0, 9_000_000, 100_000, nil),
		testMacOSExternalCPURow(1_048_000_000, 1_048_050_000, 1_010_000, 0, 9_182_000, 105_000, "r1"),
	}
	redPair, err := ReduceExternalCPU(pair, ep, 5000)
	if err != nil {
		t.Fatalf("ReduceExternalCPU macOS pair: %v", err)
	}
	if _, ok := strictFiniteFloat(redPair["observed_max_percent"]); !ok {
		t.Fatalf("expected valid observed_max_percent for isolated macOS pair, got %#v", redPair["observed_max_percent"])
	}
}
