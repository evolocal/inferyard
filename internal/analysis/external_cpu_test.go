package analysis

import (
	"slices"
	"testing"
)

func mkExtRec(source string, atNS int64, host []int64, svc int64, hz int64, boot string, miss any) map[string]any {
	r := map[string]any{
		"source": source, "read_started_ns": atNS, "read_finished_ns": atNS,
		"server_pid": int64(42), "process_start_ticks": int64(100), "phase": "formal", "request_id": "req-1",
	}
	if miss != nil {
		r["missing_reason"] = miss
		return r
	}
	r["host_ticks"], r["service_ticks"], r["boot_id"], r["clock_ticks_per_second"] = host, svc, boot, hz
	return r
}

func TestReduceExternalCPULinuxMacOSCoalesceAndErrors(t *testing.T) {
	ep := map[string]any{"server_pid": int64(42), "process_start_ticks": int64(100)}

	// Linux normal + sub-resolution DP coalescing.
	recs := []map[string]any{
		mkExtRec(ExternalCPULinuxSource, 0, []int64{0, 0, 0, 0, 0, 0, 0, 0}, 0, 100, "b1", nil),
		mkExtRec(ExternalCPULinuxSource, 200_000_000, []int64{4, 0, 0, 1, 0, 0, 0, 0}, 1, 100, "b1", nil),
		mkExtRec(ExternalCPULinuxSource, 400_000_000, []int64{8, 0, 0, 2, 0, 0, 0, 0}, 2, 100, "b1", nil),
		mkExtRec(ExternalCPULinuxSource, 600_000_000, []int64{18, 0, 0, 12, 0, 0, 0, 0}, 4, 100, "b1", nil),
	}
	red, err := reduceExternalCPU(recs, ep, 200, 0, false)
	if err != nil {
		t.Fatalf("reduceExternalCPU linux: %v", err)
	}
	ivs := asMapSlice(red["intervals"])
	if len(ivs) != 4 || ivs[0]["missing_reason"] != "baseline_only" || ivs[1]["missing_reason"] != "coalesced_sub_resolution" ||
		ivs[2]["value_percent"] != 60.0 || ivs[3]["value_percent"] != 40.0 || red["observed_max_percent"] != 60.0 {
		t.Fatalf("unexpected linux intervals: %#v", ivs)
	}

	// macOS zero-host flush across consecutive zero-host ticks.
	macRecs := []map[string]any{
		mkExtRec(ExternalCPUMacOSSource, 0, []int64{0, 0, 0, 0}, 0, ExternalCPUMacOSTicksPerSecond, "m1", nil),
		mkExtRec(ExternalCPUMacOSSource, 200_000_000, []int64{0, 0, 0, 0}, 0, ExternalCPUMacOSTicksPerSecond, "m1", nil),
		mkExtRec(ExternalCPUMacOSSource, 400_000_000, []int64{200_000, 0, 0, 800_000}, 100_000, ExternalCPUMacOSTicksPerSecond, "m1", nil),
	}
	mRed, err := reduceExternalCPU(macRecs, ep, 200, 0, false)
	if err != nil {
		t.Fatalf("reduceExternalCPU macOS: %v", err)
	}
	mIvs := asMapSlice(mRed["intervals"])
	if mIvs[1]["missing_reason"] != "coalesced_sub_resolution" || mIvs[2]["value_percent"] != 10.0 {
		t.Fatalf("unexpected macOS flush: %#v", mIvs)
	}

	// Counter skew, regression, sampling gap, boot change, missing sample.
	edgeRecs := []map[string]any{
		mkExtRec(ExternalCPULinuxSource, 0, []int64{100, 0, 0, 100, 0, 0, 0, 0}, 50, 100, "b1", nil),
		mkExtRec(ExternalCPULinuxSource, 100_000_000, []int64{110, 0, 0, 110, 0, 0, 0, 0}, 70, 100, "b1", nil),   // skew: svc +20 > busy +10
		mkExtRec(ExternalCPULinuxSource, 200_000_000, []int64{105, 0, 0, 110, 0, 0, 0, 0}, 70, 100, "b1", nil),   // regression
		mkExtRec(ExternalCPULinuxSource, 1_000_000_000, []int64{200, 0, 0, 200, 0, 0, 0, 0}, 70, 100, "b1", nil), // sampling gap (>400ms)
		mkExtRec(ExternalCPULinuxSource, 1_100_000_000, []int64{220, 0, 0, 220, 0, 0, 0, 0}, 70, 100, "b2", nil), // boot changed
		mkExtRec(ExternalCPULinuxSource, 1_200_000_000, nil, 0, 100, "b2", "proc_unreadable"),
	}
	eRed, err := reduceExternalCPU(edgeRecs, ep, 200, 0, false)
	if err != nil {
		t.Fatalf("edge reduceExternalCPU: %v", err)
	}
	eIvs := asMapSlice(eRed["intervals"])
	want := []any{"baseline_only", "host_process_counter_skew", "counter_regression", "sampling_gap", "counter_identity_changed", "proc_unreadable"}
	for i, w := range want {
		if eIvs[i]["missing_reason"] != w || eIvs[i]["value_percent"] != nil {
			t.Fatalf("interval[%d] = %#v, want reason %v with nil value", i, eIvs[i], w)
		}
	}
	// PID binding mismatch fails hard.
	if _, err := reduceExternalCPU(recs[:1], map[string]any{"server_pid": int64(99), "process_start_ticks": int64(100)}, 200, 0, false); err == nil {
		t.Fatal("expected PID binding mismatch error")
	}
}

func TestExternalCPUWindowsAndMeasurementContext(t *testing.T) {
	red := map[string]any{"intervals": []map[string]any{
		{"start_ns": int64(0), "end_ns": int64(500_000_000), "value_percent": 5.0},
		{"start_ns": int64(500_000_000), "end_ns": int64(1_000_000_000), "value_percent": 15.0},
	}}
	reqs := []map[string]any{{"request_id": "r1", "execution_state": "completed", "t_send_ns": int64(100_000_000), "t_terminal_ns": int64(900_000_000)}}
	pol := map[string]any{"max_external_interval_seconds": 1.0, "max_external_cpu_percent": 20.0}
	okWin := AssessExternalCPUWindows(red, reqs, pol)
	if okWin["all_requests_eligible"] != true {
		t.Fatalf("expected eligible window: %#v", okWin)
	}
	badWin := AssessExternalCPUWindows(red, reqs, map[string]any{"max_external_interval_seconds": 1.0, "max_external_cpu_percent": 10.0})
	if badWin["all_requests_eligible"] != false || !slices.Contains(asMapSlice(badWin["requests"])[0]["reasons"].([]string), "external_load_frozen_tolerance_exceeded") {
		t.Fatalf("expected tolerance exceeded: %#v", badWin)
	}

	// Power policy validation & Darwin MeasurementContext with swap detection.
	pp := map[string]any{"source": PowerPolicySource, "ac_online": true, "low_power_mode": int64(0), "power_mode_supported": true, "power_mode": int64(2)}
	if !ValidPowerPolicy(pp) || ValidPowerPolicy(map[string]any{"source": "bad"}) {
		t.Fatal("ValidPowerPolicy mismatch")
	}
	if !RequiresEnvMatch(map[string]any{}, "epp") || RequiresEnvMatch(map[string]any{"require_epp_match": false}, "epp") {
		t.Fatal("RequiresEnvMatch mismatch")
	}
	snap := func(swapOut int64) map[string]any {
		return map[string]any{
			"platform": "Darwin", "ac_online": true, "profile": "performance", "macos_power_policy": pp,
			"kernel": "24.0", "architecture": "arm64", "cpu_model": "Apple M3", "logical_cpus": int64(8),
			"memory_total_bytes": int64(16_000_000_000), "swap_pages": map[string]any{"pswpin": int64(0), "pswpout": swapOut},
		}
	}
	mc, err := MeasurementContext(MeasurementContextInput{
		Start:          SealedArtifact{Sealed: true, Snapshot: snap(10)},
		End:            SealedArtifact{Sealed: true, Snapshot: snap(15)}, // swap activity!
		EnvironmentLog: SealedArtifact{Sealed: true, Records: []map[string]any{{"monotonic_ns": int64(500_000_000), "snapshot": snap(10)}}},
		ScheduleLog:    SealedArtifact{Sealed: true, Records: []map[string]any{{"scheduled_ns": int64(0), "actual_ns": int64(1), "late_ns": int64(1), "collector_work_ns": int64(10)}}},
		ExternalCPULog: SealedArtifact{Sealed: true, Records: []map[string]any{
			mkExtRec(ExternalCPUMacOSSource, 0, []int64{0, 0, 0, 0}, 0, ExternalCPUMacOSTicksPerSecond, "m1", nil),
			mkExtRec(ExternalCPUMacOSSource, 1_000_000_000, []int64{100_000, 0, 0, 900_000}, 50_000, ExternalCPUMacOSTicksPerSecond, "m1", nil),
		}},
		Config: map[string]any{
			"conditions": map[string]any{"macos_power_policy": pp},
			"telemetry":  map[string]any{"interval_ms": int64(500)},
			"endpoint":   map[string]any{"server_pid": int64(42), "process_start_ticks": int64(100)},
		},
		PerformancePolicy: pol,
		Requests:          reqs,
	})
	if err != nil {
		t.Fatalf("MeasurementContext: %v", err)
	}
	envReasons := asMap(mc["environment"])["reasons"].([]string)
	if !slices.Contains(envReasons, "system_swap_activity:pswpout") || asMap(mc["environment_qualification"])["eligible"] != false {
		t.Fatalf("expected swap activity disqualification: %#v", mc["environment"])
	}
}
