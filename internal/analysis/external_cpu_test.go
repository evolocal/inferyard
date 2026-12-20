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

	// Simulate 41 rapid fake-engine requests on a 4-vCPU Linux VM (USER_HZ=100):
	// 2ms initial request (1/1 = 100% raw spike), 39 × 5ms requests (78 ticks, 7 busy),
	// and a 2ms trailing request (1/1 = 100% raw spike), totaling 199ms / 80 ticks (9/80 = 11.25% load).
	tNS += 2_000_000
	busy += 1 // 1/1 = 100% raw spike in 2ms window
	rows = append(rows, testLinuxExternalCPURow(tNS-50_000, tNS, busy, idle, svc, "req-0"))
	requests = append(requests, map[string]any{
		"request_id":      "req-0",
		"execution_state": "completed",
		"t_send_ns":       tNS - 1_500_000,
		"t_terminal_ns":   tNS - 100_000,
	})

	for i := 1; i <= 39; i++ {
		reqStart := tNS + 100_000
		tNS += 5_000_000
		reqEnd := tNS - 100_000
		// Every 5th request (25ms): 1 external busy tick + 1 idle tick (10% steady external load).
		// Other requests: 2 idle ticks.
		if i%5 == 0 {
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
		"max_external_interval_seconds": 0.15,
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

func TestReduceExternalCPUPreservesAdjacentFullResolutionHighLoadAndSkew(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)

	// 1. 80ms low load (32 ticks) followed by 120ms high load (48 ticks, 62.5%) must NOT be diluted.
	forwardRows := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+80_000_000, tNS+80_050_000, 1000, 9032, 100, "r1"),
		testLinuxExternalCPURow(tNS+200_000_000, tNS+200_050_000, 1030, 9050, 100, "r2"),
	}
	redFwd, err := ReduceExternalCPU(forwardRows, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU forwardRows: %v", err)
	}
	if maxPct, ok := strictFiniteFloat(redFwd["observed_max_percent"]); !ok || maxPct < 62.4 || maxPct > 62.6 {
		t.Fatalf("forwardRows observed_max_percent = %#v, want 62.5%%", redFwd["observed_max_percent"])
	}

	// 2. 120ms high load (48 ticks, 62.5%) followed by 80ms low load (32 ticks) must NOT be diluted.
	tailRows := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+120_000_000, tNS+120_050_000, 1030, 9018, 100, "r1"),
		testLinuxExternalCPURow(tNS+200_000_000, tNS+200_050_000, 1030, 9050, 100, "r2"),
	}
	redTail, err := ReduceExternalCPU(tailRows, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU tailRows: %v", err)
	}
	if maxPct, ok := strictFiniteFloat(redTail["observed_max_percent"]); !ok || maxPct < 62.4 || maxPct > 62.6 {
		t.Fatalf("tailRows observed_max_percent = %#v, want 62.5%%", redTail["observed_max_percent"])
	}

	// 3. Standalone 120ms 50% window followed by a trailing 2ms 1-tick tail must NOT fold back and drop below 50%.
	standalonePlusTinyTail := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+120_000_000, tNS+120_050_000, 1024, 9024, 100, "r1"),
		testLinuxExternalCPURow(tNS+122_000_000, tNS+122_050_000, 1024, 9025, 100, "r2"),
	}
	redTinyTail, err := ReduceExternalCPU(standalonePlusTinyTail, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU standalonePlusTinyTail: %v", err)
	}
	if maxPct, ok := strictFiniteFloat(redTinyTail["observed_max_percent"]); !ok || maxPct < 49.9 || maxPct > 50.1 {
		t.Fatalf("standalonePlusTinyTail observed_max_percent = %#v, want 50.0%%", redTinyTail["observed_max_percent"])
	}

	// 4. 50ms normal (20 ticks) followed by 150ms full-window skew (60 ticks, busy+14, svc+15) must report skew.
	skew50 := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+50_000_000, tNS+50_050_000, 1002, 9018, 100, "r1"),
		testLinuxExternalCPURow(tNS+200_000_000, tNS+200_050_000, 1016, 9064, 115, "r2"),
	}
	redSkew50, err := ReduceExternalCPU(skew50, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU skew50: %v", err)
	}
	if got := asString(asMapSlice(redSkew50["intervals"])[2]["missing_reason"]); got != "host_process_counter_skew" {
		t.Fatalf("skew50 interval[2] missing_reason = %q, want host_process_counter_skew", got)
	}

	// 5. Even a sub-resolution 5ms prefix (2 ticks, busy+2) followed by 150ms full-window skew must NOT mask skew.
	skew5 := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+5_000_000, tNS+5_050_000, 1002, 9000, 100, "r1"),
		testLinuxExternalCPURow(tNS+155_000_000, tNS+155_050_000, 1016, 9046, 115, "r2"),
	}
	redSkew5, err := ReduceExternalCPU(skew5, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU skew5: %v", err)
	}
	if got := asString(asMapSlice(redSkew5["intervals"])[2]["missing_reason"]); got != "host_process_counter_skew" {
		t.Fatalf("skew5 interval[2] missing_reason = %q, want host_process_counter_skew", got)
	}
}

func TestReduceExternalCPUShortIntervalPreservesContinuousLoadAndRejectsRealGap(t *testing.T) {
	ep := testExternalCPUEndpoint()
	var (
		rows       []map[string]any
		busy int64 = 1000
		idle int64 = 9000
		svc  int64 = 100
		tNS  int64 = 1_000_000_000
	)
	// 2-vCPU, USER_HZ=100, intervalMS=20 (4 ticks per 20ms step, rawGapNS=40ms):
	// continuous 1-second 75% external load (3 busy, 1 idle per 20ms) with zero sampling gaps.
	startNS := tNS
	rows = append(rows, testLinuxExternalCPURow(tNS-50_000, tNS, busy, idle, svc, nil))
	for i := 1; i <= 50; i++ {
		tNS += 20_000_000
		busy += 3
		idle += 1
		rows = append(rows, testLinuxExternalCPURow(tNS-50_000, tNS, busy, idle, svc, "r"))
	}
	endNS := tNS

	red, err := ReduceExternalCPU(rows, ep, 20)
	if err != nil {
		t.Fatalf("ReduceExternalCPU 2cpu-20ms: %v", err)
	}
	if valid, _ := strictInt(red["valid_intervals"]); valid == 0 {
		t.Fatalf("expected valid_intervals > 0 for continuous 20ms stream, got 0")
	}
	if maxPct, ok := strictFiniteFloat(red["observed_max_percent"]); !ok || maxPct < 74.9 || maxPct > 75.1 {
		t.Fatalf("2cpu-20ms observed_max_percent = %#v, want 75.0%%", red["observed_max_percent"])
	}
	win := AssessExternalCPUWindows(red, []map[string]any{{
		"request_id":      "req-full",
		"execution_state": "completed",
		"t_send_ns":       startNS + 1_000_000,
		"t_terminal_ns":   endNS - 1_000_000,
	}}, map[string]any{
		"max_external_cpu_percent":      80.0,
		"max_external_interval_seconds": 0.15,
	})
	if !asBool(win["all_requests_eligible"]) {
		t.Fatalf("expected 100%% request coverage for continuous 20ms stream, got %#v", win["requests"])
	}

	// Real adjacent gap (> 2*intervalMS = 40ms) inside a 20ms stream must still report sampling_gap.
	gapRows := []map[string]any{
		testLinuxExternalCPURow(startNS, startNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(startNS+20_000_000, startNS+20_050_000, 1003, 9001, 100, "r1"),
		testLinuxExternalCPURow(startNS+90_000_000, startNS+90_050_000, 1012, 9006, 100, "r2"),
	}
	redGap, err := ReduceExternalCPU(gapRows, ep, 20)
	if err != nil {
		t.Fatalf("ReduceExternalCPU gapRows: %v", err)
	}
	if got := asString(asMapSlice(redGap["intervals"])[2]["missing_reason"]); got != "sampling_gap" {
		t.Fatalf("gapRows interval[2] missing_reason = %q, want sampling_gap", got)
	}
}

func TestReduceExternalCPURespectsFrozenMaxExternalIntervalSeconds(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)

	// 1. 1-vCPU 100ms (10 ticks) + 100ms (10 ticks) under max_external_interval_seconds=0.15.
	oneCPU := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+100_000_000, tNS+100_050_000, 1001, 9009, 100, "r1"),
		testLinuxExternalCPURow(tNS+200_000_000, tNS+200_050_000, 1002, 9018, 100, "r2"),
	}
	pol150 := map[string]any{"max_external_cpu_percent": 25.0, "max_external_interval_seconds": 0.15}
	pMax, hasPMax := policyMaxExternalIntervalNS(pol150)
	red1, err := reduceExternalCPU(oneCPU, ep, 200, pMax, hasPMax)
	if err != nil {
		t.Fatalf("reduceExternalCPU oneCPU: %v", err)
	}
	win1 := AssessExternalCPUWindows(red1, []map[string]any{{
		"request_id":      "req-1cpu",
		"execution_state": "completed",
		"t_send_ns":       tNS + 1_000_000,
		"t_terminal_ns":   tNS + 199_000_000,
	}}, pol150)
	if !asBool(win1["all_requests_eligible"]) {
		t.Fatalf("1-vCPU 100ms+100ms lost coverage under 0.15s policy: %#v", win1["requests"])
	}

	// 2. 4-vCPU 120ms (48 ticks) + 80ms (32 ticks) under max_external_interval_seconds=0.15.
	fourCPU := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+120_000_000, tNS+120_050_000, 1005, 9043, 100, "r1"),
		testLinuxExternalCPURow(tNS+200_000_000, tNS+200_050_000, 1008, 9072, 100, "r2"),
	}
	red4, err := reduceExternalCPU(fourCPU, ep, 200, pMax, hasPMax)
	if err != nil {
		t.Fatalf("reduceExternalCPU fourCPU: %v", err)
	}
	win4 := AssessExternalCPUWindows(red4, []map[string]any{{
		"request_id":      "req-4cpu",
		"execution_state": "completed",
		"t_send_ns":       tNS + 1_000_000,
		"t_terminal_ns":   tNS + 199_000_000,
	}}, pol150)
	if !asBool(win4["all_requests_eligible"]) {
		t.Fatalf("4-vCPU 120ms+80ms lost coverage under 0.15s policy: %#v", win4["requests"])
	}

	// 3. 2-vCPU 20ms stream under tight max_external_interval_seconds=0.08 must never emit intervals > 80ms.
	var rows20 []map[string]any
	var busy, idle int64 = 1000, 9000
	cur := tNS
	rows20 = append(rows20, testLinuxExternalCPURow(cur-50_000, cur, busy, idle, 100, nil))
	for i := 1; i <= 5; i++ {
		cur += 20_000_000
		busy += 1
		idle += 3
		rows20 = append(rows20, testLinuxExternalCPURow(cur-50_000, cur, busy, idle, 100, "r"))
	}
	pol80 := map[string]any{"max_external_cpu_percent": 30.0, "max_external_interval_seconds": 0.08}
	pMax80, hasPMax80 := policyMaxExternalIntervalNS(pol80)
	red20, err := reduceExternalCPU(rows20, ep, 20, pMax80, hasPMax80)
	if err != nil {
		t.Fatalf("reduceExternalCPU rows20: %v", err)
	}
	for _, iv := range asMapSlice(red20["intervals"]) {
		if iv["value_percent"] == nil {
			continue
		}
		a, _ := strictInt(iv["start_ns"])
		b, _ := strictInt(iv["end_ns"])
		if float64(b-a) > pMax80 {
			t.Fatalf("emitted interval width %dns exceeded frozen policy max %.0fns", b-a, pMax80)
		}
	}

	// 4. Verify MeasurementContext preserves 100% full-request coverage by rebalancing
	// trailing boundaries inside continuous sub-resolution runs under tight policy caps:
	// (a) 1-vCPU, 8 × 40ms under 0.17s -> 160ms + 160ms;
	// (b) 2-vCPU, 50 × 20ms (last +0.2ms) under 0.10s -> 14×60ms + 80ms + 80.2ms;
	// (c) 2-vCPU, 8 × 20ms under 0.08s -> 80ms + 80ms.
	tightCases := []struct {
		name          string
		intervalMS    int64
		steps         int
		stepNS        int64
		lastExtraNS   int64
		maxIntervalS  float64
		wantMaxCPUPct float64
	}{
		{name: "1cpu_8x40ms_0.17s", intervalMS: 40, steps: 8, stepNS: 40_000_000, maxIntervalS: 0.17, wantMaxCPUPct: 75.0},
		{name: "2cpu_50x20ms_jitter_0.10s", intervalMS: 20, steps: 50, stepNS: 20_000_000, lastExtraNS: 200_000, maxIntervalS: 0.10, wantMaxCPUPct: 75.0},
		{name: "2cpu_8x20ms_0.08s", intervalMS: 20, steps: 8, stepNS: 20_000_000, maxIntervalS: 0.08, wantMaxCPUPct: 75.0},
	}
	for _, tc := range tightCases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				rows       []map[string]any
				b    int64 = 1000
				id   int64 = 9000
				ts   int64 = tNS
			)
			rows = append(rows, testLinuxExternalCPURow(ts-50_000, ts, b, id, 100, nil))
			for i := 1; i <= tc.steps; i++ {
				ts += tc.stepNS
				if i == tc.steps {
					ts += tc.lastExtraNS
				}
				b += 3
				id += 1
				rows = append(rows, testLinuxExternalCPURow(ts-50_000, ts, b, id, 100, "r"))
			}
			pol := map[string]any{
				"max_external_cpu_percent":      80.0,
				"max_external_interval_seconds": tc.maxIntervalS,
			}
			mc, err := MeasurementContext(MeasurementContextInput{
				ExternalCPULog: SealedArtifact{Sealed: true, Records: rows},
				Config: map[string]any{
					"endpoint":  ep,
					"telemetry": map[string]any{"interval_ms": tc.intervalMS},
				},
				Requests: []map[string]any{{
					"request_id":      "req-full-span",
					"execution_state": "completed",
					"t_send_ns":       tNS + 1_000_000,
					"t_terminal_ns":   ts - 1_000_000,
				}},
				PerformancePolicy: pol,
			})
			if err != nil {
				t.Fatalf("MeasurementContext(%s): %v", tc.name, err)
			}
			mcExt := asMap(mc["external_cpu"])
			maxPct, ok := strictFiniteFloat(mcExt["observed_max_percent"])
			if !ok || maxPct < tc.wantMaxCPUPct-0.1 || maxPct > tc.wantMaxCPUPct+0.1 {
				t.Fatalf("%s observed_max_percent = %#v, want %.1f%%", tc.name, mcExt["observed_max_percent"], tc.wantMaxCPUPct)
			}
			maxAllowedNS := tc.maxIntervalS * 1e9
			for _, iv := range asMapSlice(mcExt["intervals"]) {
				if iv["value_percent"] == nil {
					continue
				}
				a, _ := strictInt(iv["start_ns"])
				bEnd, _ := strictInt(iv["end_ns"])
				if float64(bEnd-a) > maxAllowedNS {
					t.Fatalf("%s emitted interval width %dns > %.0fns", tc.name, bEnd-a, maxAllowedNS)
				}
			}
			mcReqs := asMap(mc["external_cpu_requests"])
			if !asBool(mcReqs["all_requests_eligible"]) {
				t.Fatalf("%s expected 100%% full-request coverage and eligibility, got %#v", tc.name, mcReqs["requests"])
			}
		})
	}
}

func TestReduceExternalCPUDoesNotMaskRegressionOrGapInsideShortBurst(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)
	rows := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+2_000_000, tNS+2_050_000, 1002, 9002, 100, "r1"),
		// Counter regression on an intermediate 2ms sample must still be reported.
		testLinuxExternalCPURow(tNS+4_000_000, tNS+4_050_000, 1001, 9004, 100, "r2"),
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

	// Contrast: 2 samples with >= 10 ticks (e.g. boundary pair) still emits valid pct.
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

func TestReduceExternalCPUShortSkewCoalescesInsideBurstWhileFullWindowSkewRemainsReported(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)

	// Case 1: 1-tick sequential /proc read skew inside a rapid sub-resolution burst resolves across the coalesced span.
	shortSkew := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		// busyDelta=0, svcDelta=1 in 2ms (total=1) -> transient sequential read skew.
		testLinuxExternalCPURow(tNS+2_000_000, tNS+2_050_000, 1000, 9001, 101, "r1"),
		// Subsequent 5ms sub-resolution steps bring cumulative total to 10 ticks (busy+3, svc+2 -> external 1/10 = 10%).
		testLinuxExternalCPURow(tNS+7_000_000, tNS+7_050_000, 1001, 9002, 101, "r2"),
		testLinuxExternalCPURow(tNS+12_000_000, tNS+12_050_000, 1002, 9004, 102, "r3"),
		testLinuxExternalCPURow(tNS+17_000_000, tNS+17_050_000, 1003, 9007, 102, "r4"),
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

	// Case 3: persistent unresolvable skew inside a sub-resolution prefix reports skew and recovers on clean suffix.
	skewPrefix := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+20_000_000, tNS+20_050_000, 1001, 9003, 150, "r1"),
		testLinuxExternalCPURow(tNS+40_000_000, tNS+40_050_000, 1002, 9006, 150, "r2"),
		testLinuxExternalCPURow(tNS+60_000_000, tNS+60_050_000, 1003, 9009, 150, "r3"),
		testLinuxExternalCPURow(tNS+80_000_000, tNS+80_050_000, 1004, 9012, 150, "r4"),
	}
	redPrefix, err := ReduceExternalCPU(skewPrefix, ep, 20)
	if err != nil {
		t.Fatalf("ReduceExternalCPU skewPrefix: %v", err)
	}
	prefixIvs := asMapSlice(redPrefix["intervals"])
	if got := asString(prefixIvs[1]["missing_reason"]); got != "host_process_counter_skew" {
		t.Fatalf("skewPrefix interval[1] missing_reason = %q, want host_process_counter_skew", got)
	}
	if valid, _ := strictInt(redPrefix["valid_intervals"]); valid != 1 {
		t.Fatalf("skewPrefix expected clean suffix recovery (valid_intervals=1), got %d (intervals=%#v)", valid, prefixIvs)
	}
}

func TestReduceExternalCPUSingleVCPUNormalIntervalAndSamplingGapBoundary(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)

	// 1-vCPU Linux VM with intervalMS=200: 205ms windows yield 19 ticks each (>= 10 -> standalone valid).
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

	// Sampling gap boundary: S0=0ms, S1=50ms (10 ticks >= 10), S2=420ms (S2-S1=370ms <= 400ms, S2-S0=420ms > 400ms).
	// S1 emits directly so S2 remains valid instead of a false sampling_gap.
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

func TestReduceExternalCPUMacOSPreservesMicrosecondIntervalsDirectly(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)

	// Resolved macOS intervals (>= 10 ticks = 100,000 us at 100Hz HOST_CPU_LOAD_INFO)
	// must be preserved directly without being diluted by adjacent low-load intervals:
	// 80,000 us busy + 40,000 us idle - 5,000 us service = 75,000 / 120,000 = 62.5%.
	rows := []map[string]any{
		testMacOSExternalCPURow(tNS, tNS+50_000, 1_000_000, 0, 9_000_000, 100_000, nil),
		testMacOSExternalCPURow(tNS+30_000_000, tNS+30_050_000, 1_080_000, 0, 9_040_000, 105_000, "r1"),
		testMacOSExternalCPURow(tNS+80_000_000, tNS+80_050_000, 1_080_000, 0, 9_240_000, 105_000, "r2"),
	}
	redMac, err := ReduceExternalCPU(rows, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU macOS: %v", err)
	}
	if valid, _ := strictInt(redMac["valid_intervals"]); valid != 2 {
		t.Fatalf("macOS valid_intervals = %d, want 2", valid)
	}
	if maxPct, ok := strictFiniteFloat(redMac["observed_max_percent"]); !ok || maxPct < 62.4 || maxPct > 62.6 {
		t.Fatalf("macOS observed_max_percent = %#v, want 62.5%% preserved directly", redMac["observed_max_percent"])
	}
}

func TestReduceExternalCPUMacOSCoalescesSubResolution100HzTicks(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)

	// 1. Reproduce real XNU HOST_CPU_LOAD_INFO 100Hz (10,000 us/tick) trailing flushes:
	// a 70-tick normal sample (~10% busy), followed by a stray 2-tick fragment (1 sys / 1 idle = 50% raw spike),
	// followed by a 0-tick idle gap and the next 1-second batch refresh (~7% busy).
	strayBurst := []map[string]any{
		testMacOSExternalCPURow(tNS, tNS+50_000, 1_000_000, 500_000, 9_000_000, 100_000, nil),
		testMacOSExternalCPURow(tNS+50_000_000, tNS+50_050_000, 1_050_000, 520_000, 9_630_000, 100_400, "r1"),
		// Stray 2-tick trailing flush: +10,000 us sys, +10,000 us idle, 0 service delta
		// (raw 50.0% quantization spike, which hits the >=50% severe_external_cpu pause threshold).
		testMacOSExternalCPURow(tNS+100_000_000, tNS+100_050_000, 1_050_000, 530_000, 9_640_000, 100_400, "r2"),
		// Frozen HOST_CPU_LOAD_INFO window (tot=0) before next batch update.
		testMacOSExternalCPURow(tNS+150_000_000, tNS+150_050_000, 1_050_000, 530_000, 9_640_000, 100_600, "r3"),
		// Next full batch refresh: +40,000 us user, +30,000 us sys, +930,000 us idle (100 ticks, ~7% busy).
		testMacOSExternalCPURow(tNS+200_000_000, tNS+200_050_000, 1_090_000, 560_000, 10_570_000, 101_000, "r4"),
	}
	redStray, err := ReduceExternalCPU(strayBurst, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU strayBurst: %v", err)
	}
	maxStray, ok := strictFiniteFloat(redStray["observed_max_percent"])
	if !ok {
		t.Fatalf("strayBurst observed_max_percent = %#v, want valid float", redStray["observed_max_percent"])
	}
	if maxStray >= 20.0 {
		t.Fatalf("strayBurst observed_max_percent = %.2f%%, want < 20%% (2-tick 100Hz fragment must not spike to 50%%)", maxStray)
	}

	// 2. Rapid sub-resolution 100Hz macOS steps with genuine 75% sustained load coalesce and preserve 75%.
	var (
		sustained  []map[string]any
		user int64 = 1_000_000
		idle int64 = 9_000_000
		svc  int64 = 100_000
		cur  int64 = tNS
	)
	sustained = append(sustained, testMacOSExternalCPURow(cur-50_000, cur, user, 0, idle, svc, nil))
	for i := 1; i <= 10; i++ {
		cur += 20_000_000
		user += 30_000 // 3 ticks busy
		idle += 10_000 // 1 tick idle (40,000 us < 100,000 us per step, 75% sustained)
		sustained = append(sustained, testMacOSExternalCPURow(cur-50_000, cur, user, 0, idle, svc, "r"))
	}
	redSustained, err := ReduceExternalCPU(sustained, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU sustained: %v", err)
	}
	maxSust, ok := strictFiniteFloat(redSustained["observed_max_percent"])
	if !ok || maxSust < 74.9 || maxSust > 75.1 {
		t.Fatalf("sustained observed_max_percent = %#v, want 75.0%%", redSustained["observed_max_percent"])
	}

	// 3. Isolated 1-tick macOS spike (10,000 us busy, 0 idle = 100% raw) reports below_resolution_interval.
	isolated := []map[string]any{
		testMacOSExternalCPURow(tNS, tNS+50_000, 1_000_000, 0, 9_000_000, 100_000, nil),
		testMacOSExternalCPURow(tNS+20_000_000, tNS+20_050_000, 1_010_000, 0, 9_000_000, 100_000, "r1"),
	}
	redIso, err := ReduceExternalCPU(isolated, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU isolated: %v", err)
	}
	if redIso["observed_max_percent"] != nil {
		t.Fatalf("isolated 1-tick observed_max_percent = %#v, want nil", redIso["observed_max_percent"])
	}
	if got := asString(asMapSlice(redIso["intervals"])[1]["missing_reason"]); got != "below_resolution_interval" {
		t.Fatalf("isolated interval[1] missing_reason = %q, want below_resolution_interval", got)
	}

	// 4. Exact 10-tick boundary (100,000 us: 60,000 us busy + 40,000 us idle - 500 us service = 59.5%)
	// must emit standalone without coalescing into the following idle window.
	exactTen := []map[string]any{
		testMacOSExternalCPURow(tNS, tNS+50_000, 16_383_950_000, 0, 9_000_000, 100_000, nil),
		testMacOSExternalCPURow(tNS+50_000_000, tNS+50_050_000, 16_384_010_000, 0, 9_040_000, 100_500, "r1"),
		testMacOSExternalCPURow(tNS+100_000_000, tNS+100_050_000, 16_384_010_000, 0, 9_240_000, 100_500, "r2"),
	}
	redTen, err := ReduceExternalCPU(exactTen, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU exactTen: %v", err)
	}
	if valid, _ := strictInt(redTen["valid_intervals"]); valid != 2 {
		t.Fatalf("exactTen valid_intervals = %d, want 2", valid)
	}
	if maxTen, ok := strictFiniteFloat(redTen["observed_max_percent"]); !ok || maxTen < 59.4 || maxTen > 59.6 {
		t.Fatalf("exactTen observed_max_percent = %#v, want 59.5%%", redTen["observed_max_percent"])
	}
}

func TestReduceExternalCPUMacOSZeroHostRunPreservesServiceTicks(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)

	// 1. Reproduce XNU HOST_CPU_LOAD_INFO ~1s batch freeze: 19 consecutive 50ms samples with
	// unchanged host_ticks while a CPU-heavy service accumulates 7,500,000 us of service_ticks,
	// followed by the 1s batch flush (+8,000,000 us busy, +6,000,000 us idle, +100,000 us service).
	// True external CPU across the full flush is (8,000,000 - 7,600,000) / 14,000,000 = 2.86%,
	// not (8,000,000 - 100,000) / 14,000,000 = 56.43% (which falsely triggers severe_external_cpu).
	rows := []map[string]any{
		testMacOSExternalCPURow(tNS, tNS+50_000, 1_000_000, 500_000, 9_000_000, 100_000, nil),
	}
	svc := int64(100_000)
	cur := tNS
	for range 19 {
		cur += 55_000_000 // 19 * 55ms = 1045ms total jitter past 1.0s
		svc += 394_736    // ~7,500,000 us accumulated across frozen host_ticks window
		rows = append(rows, testMacOSExternalCPURow(cur, cur+50_000, 1_000_000, 500_000, 9_000_000, svc, "r"))
	}
	cur += 15_000_000 // 1060ms since anchor
	svc = 100_000 + 7_600_000
	rows = append(rows, testMacOSExternalCPURow(cur, cur+50_000, 6_000_000, 3_500_000, 15_000_000, svc, "r"))

	red, err := ReduceExternalCPU(rows, ep, 500)
	if err != nil {
		t.Fatalf("ReduceExternalCPU frozen host batch: %v", err)
	}
	if valid, _ := strictInt(red["valid_intervals"]); valid != 1 {
		t.Fatalf("valid_intervals = %d, want 1", valid)
	}
	maxPct, ok := strictFiniteFloat(red["observed_max_percent"])
	if !ok || maxPct < 2.8 || maxPct > 2.9 {
		t.Fatalf("observed_max_percent = %#v, want ~2.86%% (must subtract full frozen-window service_ticks)", red["observed_max_percent"])
	}
	ivs := asMapSlice(red["intervals"])
	if len(ivs) != len(rows) {
		t.Fatalf("intervals len = %d, want %d", len(ivs), len(rows))
	}
	if got := asString(ivs[1]["missing_reason"]); got != "coalesced_sub_resolution" {
		t.Fatalf("interval[1] missing_reason = %q, want coalesced_sub_resolution", got)
	}
	last := ivs[len(ivs)-1]
	if startNS, _ := strictInt(last["start_ns"]); startNS != tNS+25_000 {
		t.Fatalf("flush interval start_ns = %d, want anchor %d", startNS, tNS+25_000)
	}

	// 2. A preceding sub-resolution 2-tick fragment must not consume the trailing frozen-host run
	// and drop its service_ticks, and a permissive 2s frozen policy must not clamp the 1.06s window.
	prefixedRows := append(
		[]map[string]any{testMacOSExternalCPURow(tNS-50_000_000, tNS-49_950_000, 1_000_000, 490_000, 8_990_000, 100_000, "r")},
		rows...,
	)
	for _, tc := range []struct {
		name   string
		input  []map[string]any
		policy map[string]any
	}{
		{name: "two_tick_prefix", input: prefixedRows},
		{name: "permissive_2s_policy", input: rows, policy: map[string]any{"max_external_interval_seconds": 2.0, "max_external_cpu_percent": 25.0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mc, err := MeasurementContext(MeasurementContextInput{
				ExternalCPULog: SealedArtifact{Sealed: true, Records: tc.input},
				Config: map[string]any{
					"endpoint":  ep,
					"telemetry": map[string]any{"interval_ms": int64(500)},
				},
				Requests: []map[string]any{{
					"request_id":      "r",
					"execution_state": "completed",
					"t_send_ns":       tNS + 25_000,
					"t_terminal_ns":   cur + 25_000,
				}},
				PerformancePolicy: tc.policy,
			})
			if err != nil {
				t.Fatalf("MeasurementContext: %v", err)
			}
			mcRed := asMap(mc["external_cpu"])
			mcIvs := asMapSlice(mcRed["intervals"])
			if len(mcIvs) != len(tc.input) {
				t.Fatalf("intervals len = %d, want %d", len(mcIvs), len(tc.input))
			}
			gotPeak, ok := strictFiniteFloat(mcRed["observed_max_percent"])
			if !ok || gotPeak < 2.8 || gotPeak > 2.9 {
				t.Fatalf("observed_max_percent = %#v, want ~2.86%%", mcRed["observed_max_percent"])
			}
			reqRow := asMapSlice(asMap(mc["external_cpu_requests"])["requests"])[0]
			if cov, ok := strictFiniteFloat(reqRow["coverage_ratio"]); !ok || cov < 0.999 {
				t.Fatalf("coverage_ratio = %#v, want 1.0 (reasons=%v)", reqRow["coverage_ratio"], reqRow["reasons"])
			}
		})
	}

	// 3. Respect strict frozen policy max_external_interval_seconds: when anchor->flush exceeds
	// policy width (200ms), do not coalesce across the policy boundary.
	redPol, err := reduceExternalCPU(rows, ep, 500, 200_000_000, true)
	if err != nil {
		t.Fatalf("reduceExternalCPU with strict policy: %v", err)
	}
	polIvs := asMapSlice(redPol["intervals"])
	lastPol := polIvs[len(polIvs)-1]
	startPol, _ := strictInt(lastPol["start_ns"])
	endPol, _ := strictInt(lastPol["end_ns"])
	if float64(endPol-startPol) > 200_000_000 {
		t.Fatalf("strict policy flush span = %d ns, exceeded 200ms cap", endPol-startPol)
	}

	// 4. Sampling gap or counter regression immediately after a frozen host run must still be reported.
	gapRows := []map[string]any{
		testMacOSExternalCPURow(tNS, tNS+50_000, 1_000_000, 0, 9_000_000, 100_000, nil),
		testMacOSExternalCPURow(tNS+50_000_000, tNS+50_050_000, 1_000_000, 0, 9_000_000, 120_000, "r1"),
		testMacOSExternalCPURow(tNS+600_000_000, tNS+600_050_000, 1_100_000, 0, 9_900_000, 150_000, "r2"), // 550ms > 400ms rawGap
	}
	redGap, err := ReduceExternalCPU(gapRows, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU gap after zero-host run: %v", err)
	}
	if got := asString(asMapSlice(redGap["intervals"])[2]["missing_reason"]); got != "sampling_gap" {
		t.Fatalf("gap interval missing_reason = %q, want sampling_gap", got)
	}

	regRows := []map[string]any{
		testMacOSExternalCPURow(tNS, tNS+50_000, 1_000_000, 0, 9_000_000, 100_000, nil),
		testMacOSExternalCPURow(tNS+50_000_000, tNS+50_050_000, 1_000_000, 0, 9_000_000, 120_000, "r1"),
		testMacOSExternalCPURow(tNS+100_000_000, tNS+100_050_000, 1_100_000, 0, 9_900_000, 110_000, "r2"), // service regressed
	}
	redReg, err := ReduceExternalCPU(regRows, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU regression after zero-host run: %v", err)
	}
	if got := asString(asMapSlice(redReg["intervals"])[2]["missing_reason"]); got != "counter_regression" {
		t.Fatalf("regression interval missing_reason = %q, want counter_regression", got)
	}
}

func TestExternalCPURejectsNonPositiveIntervalAndIncompletePolicy(t *testing.T) {
	ep := testExternalCPUEndpoint()
	tNS := int64(1_000_000_000)
	rows := []map[string]any{
		testLinuxExternalCPURow(tNS, tNS+50_000, 1000, 9000, 100, nil),
		testLinuxExternalCPURow(tNS+100_000_000, tNS+100_050_000, 1001, 9009, 100, "r1"),
	}
	if _, err := ReduceExternalCPU(rows, ep, 0); err == nil || err.Error() != "invalid_telemetry_interval" {
		t.Fatalf("ReduceExternalCPU(intervalMS=0) err = %v, want invalid_telemetry_interval", err)
	}
	if _, err := ReduceExternalCPU(rows, ep, -10); err == nil || err.Error() != "invalid_telemetry_interval" {
		t.Fatalf("ReduceExternalCPU(intervalMS=-10) err = %v, want invalid_telemetry_interval", err)
	}

	red, err := ReduceExternalCPU(rows, ep, 200)
	if err != nil {
		t.Fatalf("ReduceExternalCPU: %v", err)
	}
	reqs := []map[string]any{{
		"request_id":      "r1",
		"execution_state": "completed",
		"t_send_ns":       tNS + 1_000_000,
		"t_terminal_ns":   tNS + 99_000_000,
	}}
	for _, pol := range []map[string]any{
		{"max_external_cpu_percent": 25.0},
		{"max_external_interval_seconds": 0.5},
		{},
	} {
		win := AssessExternalCPUWindows(red, reqs, pol)
		if asBool(win["all_requests_eligible"]) {
			t.Fatalf("expected incomplete policy %#v to be ineligible", pol)
		}
		reasons := asMapSlice(win["requests"])[0]["reasons"].([]string)
		found := false
		for _, r := range reasons {
			if r == "external_load_tolerance_not_frozen" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected external_load_tolerance_not_frozen for policy %#v, got %v", pol, reasons)
		}
	}
}
