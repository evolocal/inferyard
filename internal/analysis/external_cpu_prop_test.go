package analysis

import (
	"errors"
	"math"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

// TestPropReduceExternalCPURejectsNonPositiveIntervalForMultiSample verifies INF-696-analysis-02:
// For every intervalMS <= 0 and any valid external-CPU sample slice with len(samples) > 1,
// reduceExternalCPU returns a non-nil *EvidenceError with Code == "invalid_telemetry_interval".
func TestPropReduceExternalCPURejectsNonPositiveIntervalForMultiSample(t *testing.T) {
	ep := testExternalCPUEndpoint()
	rapid.Check(t, func(t *rapid.T) {
		intervalMS := rapid.Int64Range(-1_000_000, 0).Draw(t, "intervalMS")
		n := rapid.IntRange(2, 16).Draw(t, "n")
		macos := rapid.Bool().Draw(t, "macos")

		rows := make([]map[string]any, 0, n)
		var ts int64 = 1_000_000_000
		var busy, idle, svc int64 = 100_000, 500_000, 10_000
		for range n {
			ts += rapid.Int64Range(1_000_000, 50_000_000).Draw(t, "dt")
			if macos {
				busy += rapid.Int64Range(0, 20).Draw(t, "macBusyQ") * 10_000
				idle += rapid.Int64Range(1, 20).Draw(t, "macIdleQ") * 10_000
				rows = append(rows, testMacOSExternalCPURow(ts-50_000, ts, busy, 0, idle, svc, nil))
			} else {
				busy += rapid.Int64Range(0, 20).Draw(t, "linBusy")
				idle += rapid.Int64Range(1, 20).Draw(t, "linIdle")
				rows = append(rows, testLinuxExternalCPURow(ts-50_000, ts, busy, idle, svc, nil))
			}
		}

		_, err := reduceExternalCPU(rows, ep, intervalMS, 0, false)
		var evErr *EvidenceError
		if err == nil || !errors.As(err, &evErr) || evErr.Code != "invalid_telemetry_interval" {
			t.Fatalf("reduceExternalCPU(n=%d, intervalMS=%d) = %v, want *EvidenceError(invalid_telemetry_interval)", n, intervalMS, err)
		}
	})
}

// TestPropAssessExternalCPUPolicyFrozenRequiresBothFiniteBounds verifies INF-696-analysis-03:
// Whenever policy is nil OR either max_external_interval_seconds or max_external_cpu_percent
// fails strictFiniteFloat, every assessed request window includes "external_load_tolerance_not_frozen"
// and never triggers bogus zero-defaulted interval/tolerance violations; when both are finite,
// "external_load_tolerance_not_frozen" is absent.
func TestPropAssessExternalCPUPolicyFrozenRequiresBothFiniteBounds(t *testing.T) {
	badValGen := rapid.SampledFrom([]any{
		nil,
		math.NaN(),
		math.Inf(1),
		math.Inf(-1),
		"10",
		"5.5",
		true,
		false,
		map[string]any{},
		[]any{1.0},
	})

	rapid.Check(t, func(t *rapid.T) {
		valPct := rapid.Float64Range(1.0, 25.0).Draw(t, "valPct")
		reduction := map[string]any{
			"intervals": []map[string]any{
				{
					"start_ns":       int64(1_000_000_000),
					"end_ns":         int64(2_000_000_000),
					"value_percent":  valPct,
					"missing_reason": nil,
				},
			},
		}
		reqCount := rapid.IntRange(1, 4).Draw(t, "reqCount")
		requests := make([]map[string]any, reqCount)
		for i := range reqCount {
			start := int64(1_100_000_000) + int64(i)*100_000_000
			requests[i] = map[string]any{
				"request_id":      "req",
				"execution_state": "completed",
				"t_send_ns":       start,
				"t_terminal_ns":   start + 50_000_000,
			}
		}

		policyMode := rapid.SampledFrom([]string{
			"nil", "missing_interval", "missing_cpu", "bad_interval", "bad_cpu", "both_bad", "both_valid",
		}).Draw(t, "policyMode")

		var policy map[string]any
		wantFrozen := false
		switch policyMode {
		case "nil":
			policy = nil
		case "missing_interval":
			policy = map[string]any{"max_external_cpu_percent": rapid.Float64Range(1.0, 80.0).Draw(t, "cpu")}
		case "missing_cpu":
			policy = map[string]any{"max_external_interval_seconds": rapid.Float64Range(0.1, 10.0).Draw(t, "sec")}
		case "bad_interval":
			policy = map[string]any{
				"max_external_interval_seconds": badValGen.Draw(t, "badSec"),
				"max_external_cpu_percent":      rapid.Float64Range(1.0, 80.0).Draw(t, "goodCpu"),
			}
		case "bad_cpu":
			policy = map[string]any{
				"max_external_interval_seconds": rapid.Float64Range(0.1, 10.0).Draw(t, "goodSec"),
				"max_external_cpu_percent":      badValGen.Draw(t, "badCpu"),
			}
		case "both_bad":
			policy = map[string]any{
				"max_external_interval_seconds": badValGen.Draw(t, "badSec2"),
				"max_external_cpu_percent":      badValGen.Draw(t, "badCpu2"),
			}
		case "both_valid":
			wantFrozen = true
			policy = map[string]any{
				"max_external_interval_seconds": rapid.Float64Range(0.1, 10.0).Draw(t, "validSec"),
				"max_external_cpu_percent":      rapid.Float64Range(0.0, 100.0).Draw(t, "validCpu"),
			}
		}

		assessed := AssessExternalCPUWindows(reduction, requests, policy)
		rows := asMapSlice(assessed["requests"])
		if len(rows) != reqCount {
			t.Fatalf("assessed request rows = %d, want %d", len(rows), reqCount)
		}
		for i, row := range rows {
			reasons, _ := row["reasons"].([]string)
			hasNotFrozen := slices.Contains(reasons, "external_load_tolerance_not_frozen")
			if !wantFrozen {
				if !hasNotFrozen {
					t.Fatalf("row[%d] missing external_load_tolerance_not_frozen for policyMode=%s policy=%#v reasons=%v", i, policyMode, policy, reasons)
				}
				if slices.Contains(reasons, "external_load_interval_too_wide") || slices.Contains(reasons, "external_load_frozen_tolerance_exceeded") {
					t.Fatalf("row[%d] triggered bogus threshold violation when policy not frozen (%s): reasons=%v", i, policyMode, reasons)
				}
			} else if hasNotFrozen {
				t.Fatalf("row[%d] unexpectedly flagged external_load_tolerance_not_frozen for valid policy=%#v: reasons=%v", i, policy, reasons)
			}
		}
	})
}

// TestPropMacOSExternalCPUSubResolutionCoalescing verifies INF-CORE-8afa7d8c-01:
// macOS 100Hz host_statistics intervals require >= 100,000 us (10 ticks) before
// emitting a valid external CPU percentage; every valid emitted interval is finite
// in [0, 100], preserves len(intervals) == len(records), exact valid_intervals count,
// and exact observed_max_percent.
func TestPropMacOSExternalCPUSubResolutionCoalescing(t *testing.T) {
	ep := testExternalCPUEndpoint()
	rapid.Check(t, func(t *rapid.T) {
		intervalMS := rapid.Int64Range(50, 500).Draw(t, "intervalMS")
		rawGapNS := intervalMS * 2_000_000
		n := rapid.IntRange(2, 24).Draw(t, "n")
		usePolicyCap := rapid.Bool().Draw(t, "usePolicyCap")
		var policyMaxNS float64
		if usePolicyCap {
			policyMaxNS = float64(rapid.Int64Range(intervalMS, intervalMS*10).Draw(t, "polMS")) * 1e6
		}

		rows := make([]map[string]any, 0, n)
		var ts int64 = 1_000_000_000
		var user, sys, idle, svc int64 = 500_000, 200_000, 1_000_000, 50_000
		rows = append(rows, testMacOSExternalCPURow(ts-50_000, ts, user, sys, idle, svc, nil))

		for i := 1; i < n; i++ {
			dt := rapid.Int64Range(1_000_000, rawGapNS).Draw(t, "dt")
			ts += dt
			// Mix sub-resolution (0..9 quanta = 0..90,000 us) and full-resolution (10..30 quanta).
			var totalQ int64
			if rapid.Bool().Draw(t, "subRes") {
				totalQ = rapid.Int64Range(0, 9).Draw(t, "subQ")
			} else {
				totalQ = rapid.Int64Range(10, 30).Draw(t, "fullQ")
			}
			userQ := rapid.Int64Range(0, totalQ).Draw(t, "userQ")
			sysQ := rapid.Int64Range(0, totalQ-userQ).Draw(t, "sysQ")
			idleQ := totalQ - userQ - sysQ
			busyDelta := (userQ + sysQ) * 10_000
			var svcDelta int64
			if busyDelta > 0 {
				svcDelta = rapid.Int64Range(0, busyDelta).Draw(t, "svcDelta")
			}
			user += userQ * 10_000
			sys += sysQ * 10_000
			idle += idleQ * 10_000
			svc += svcDelta
			rows = append(rows, testMacOSExternalCPURow(ts-50_000, ts, user, sys, idle, svc, nil))
		}

		red, err := reduceExternalCPU(rows, ep, intervalMS, policyMaxNS, usePolicyCap)
		if err != nil {
			t.Fatalf("reduceExternalCPU(macos) error: %v", err)
		}

		samples, _, macos, err := parseExternalCPURecords(rows, ep)
		if err != nil || !macos {
			t.Fatalf("parseExternalCPURecords failed: err=%v macos=%v", err, macos)
		}
		idxByAt := make(map[int64]int, len(samples))
		for i, s := range samples {
			idxByAt[s.at] = i
		}

		intervals := asMapSlice(red["intervals"])
		if len(intervals) != len(rows) {
			t.Fatalf("len(intervals) = %d, want %d", len(intervals), len(rows))
		}

		validCount := 0
		var wantMax *float64
		for i, iv := range intervals {
			endNS, okEnd := strictInt(iv["end_ns"])
			if !okEnd || endNS != samples[i].at {
				t.Fatalf("interval[%d].end_ns = %v, want %d", i, iv["end_ns"], samples[i].at)
			}
			if iv["value_percent"] == nil {
				continue
			}
			pct, okPct := strictFiniteFloat(iv["value_percent"])
			if !okPct || pct < 0 || pct > 100 {
				t.Fatalf("interval[%d].value_percent = %v, want finite in [0, 100]", i, iv["value_percent"])
			}
			validCount++
			if wantMax == nil || pct > *wantMax {
				v := pct
				wantMax = &v
			}
			startNS, okStart := strictInt(iv["start_ns"])
			if !okStart {
				t.Fatalf("valid interval[%d] has non-int start_ns: %v", i, iv["start_ns"])
			}
			startIdx, okSI := idxByAt[startNS]
			if !okSI || startIdx >= i {
				t.Fatalf("valid interval[%d] invalid startIdx=%d (ok=%v)", i, startIdx, okSI)
			}
			totalTicks, _, reason := computeExternalCPUSpan(samples[startIdx], samples[i], true)
			if reason != "" {
				t.Fatalf("valid interval[%d] (%d->%d) has unexpected span reason %q", i, startIdx, i, reason)
			}
			if totalTicks < minMacOSExternalCPUTicks {
				t.Fatalf("macOS valid interval[%d] (%d->%d) emitted with only %d us (< %d us)", i, startIdx, i, totalTicks, minMacOSExternalCPUTicks)
			}
		}

		if gotValid, _ := strictInt(red["valid_intervals"]); int(gotValid) != validCount {
			t.Fatalf("valid_intervals = %v, want %d", red["valid_intervals"], validCount)
		}
		if wantMax == nil {
			if red["observed_max_percent"] != nil {
				t.Fatalf("observed_max_percent = %v, want nil when valid_intervals == 0", red["observed_max_percent"])
			}
		} else {
			gotMax, ok := strictFiniteFloat(red["observed_max_percent"])
			if !ok || gotMax != *wantMax {
				t.Fatalf("observed_max_percent = %v, want %v", red["observed_max_percent"], *wantMax)
			}
		}
	})
}

// TestPropExternalCPUSubResolutionDPPartitionInvariants verifies INF-CORE-7000aca9-01:
// On arbitrary Linux streams with gaps, missing samples, boot_id changes, counter
// regressions, and policy caps:
// (1) len(intervals) == len(records) with matching end_ns order;
// (2) every valid interval is in [0,100], accumulates >= 10 ticks, and multi-step
//     coalesced bins never exceed maxCoalesceNS;
// (3) coalescing never crosses a missing sample, boot_id/hz change, raw gap,
//     counter regression, or standalone full-resolution step;
// (4) whenever a contiguous sub-resolution run admits a full-coverage partition
//     into valid bins within maxCoalesceNS, backward-DP rebalancing produces zero
//     trailing below_resolution_interval rows.
func TestPropExternalCPUSubResolutionDPPartitionInvariants(t *testing.T) {
	ep := testExternalCPUEndpoint()

	t.Run("MixedLinuxStreamsCoalescingBoundaries", func(t *testing.T) {
		rapid.Check(t, func(t *rapid.T) {
			intervalMS := rapid.Int64Range(20, 200).Draw(t, "intervalMS")
			rawGapNS := intervalMS * 2_000_000
			usePolicyCap := rapid.Bool().Draw(t, "usePolicyCap")
			var policyMaxNS float64
			if usePolicyCap {
				policyMaxNS = float64(rapid.Int64Range(intervalMS, intervalMS*10).Draw(t, "polMS")) * 1e6
			}
			maxCoalesceNS := float64(max(rawGapNS, defaultCoalesceSpanCapNS))
			if usePolicyCap && policyMaxNS < maxCoalesceNS {
				maxCoalesceNS = policyMaxNS
			}

			n := rapid.IntRange(2, 24).Draw(t, "n")
			rows := make([]map[string]any, 0, n)
			var ts int64 = 1_000_000_000
			var busy, idle, svc int64 = 500, 2000, 100
			bootID := "boot-1"

			for i := 0; i < n; i++ {
				kind := rapid.SampledFrom([]string{
					"sub", "sub", "sub", "full", "missing", "gap", "boot_change", "regress",
				}).Draw(t, "stepKind")
				if i == 0 {
					kind = "sub"
				}
				dt := rapid.Int64Range(2_000_000, rawGapNS).Draw(t, "dt")
				if kind == "gap" {
					dt = rawGapNS + rapid.Int64Range(1_000_000, 50_000_000).Draw(t, "extraGap")
				}
				ts += dt
				if kind == "missing" {
					rows = append(rows, map[string]any{
						"source":                 ExternalCPULinuxSource,
						"phase":                  "formal",
						"request_id":             nil,
						"read_started_ns":        ts - 50_000,
						"read_finished_ns":       ts,
						"server_pid":             int64(4242),
						"process_start_ticks":    int64(9999),
						"host_ticks":             nil,
						"service_ticks":          nil,
						"missing_reason":         "proc_unreadable",
					})
					continue
				}
				if kind == "boot_change" {
					if bootID == "boot-1" {
						bootID = "boot-2"
					} else {
						bootID = "boot-1"
					}
				}
				if kind == "regress" && busy > 5 {
					busy -= 5
				} else {
					var tot int64
					if kind == "full" {
						tot = rapid.Int64Range(10, 40).Draw(t, "fullTicks")
					} else {
						tot = rapid.Int64Range(0, 9).Draw(t, "subTicks")
					}
					bDelta := rapid.Int64Range(0, tot).Draw(t, "bDelta")
					iDelta := tot - bDelta
					var sDelta int64
					if bDelta > 0 {
						sDelta = rapid.Int64Range(0, bDelta).Draw(t, "sDelta")
					}
					busy += bDelta
					idle += iDelta
					svc += sDelta
				}
				row := testLinuxExternalCPURow(ts-50_000, ts, busy, idle, svc, nil)
				row["boot_id"] = bootID
				rows = append(rows, row)
			}

			red, err := reduceExternalCPU(rows, ep, intervalMS, policyMaxNS, usePolicyCap)
			if err != nil {
				t.Fatalf("reduceExternalCPU error: %v", err)
			}
			samples, _, _, err := parseExternalCPURecords(rows, ep)
			if err != nil {
				t.Fatalf("parseExternalCPURecords error: %v", err)
			}
			idxByAt := make(map[int64]int, len(samples))
			for i, s := range samples {
				idxByAt[s.at] = i
			}
			intervals := asMapSlice(red["intervals"])
			if len(intervals) != len(rows) {
				t.Fatalf("len(intervals) = %d, want %d", len(intervals), len(rows))
			}

			for i, iv := range intervals {
				if endNS, _ := strictInt(iv["end_ns"]); endNS != samples[i].at {
					t.Fatalf("interval[%d].end_ns = %d, want %d", i, endNS, samples[i].at)
				}
				if iv["value_percent"] == nil {
					continue
				}
				pct, okPct := strictFiniteFloat(iv["value_percent"])
				if !okPct || pct < 0 || pct > 100 {
					t.Fatalf("interval[%d].value_percent = %v out of [0,100]", i, iv["value_percent"])
				}
				startNS, _ := strictInt(iv["start_ns"])
				startIdx := idxByAt[startNS]
				totalTicks, _, reason := computeExternalCPUSpan(samples[startIdx], samples[i], false)
				if reason != "" || totalTicks < minExternalCPUTicks {
					t.Fatalf("valid interval[%d] (%d->%d) ticks=%d reason=%q", i, startIdx, i, totalTicks, reason)
				}
				if i-startIdx > 1 {
					if float64(samples[i].at-samples[startIdx].at) > maxCoalesceNS {
						t.Fatalf("coalesced interval (%d->%d) width=%d > maxCoalesceNS=%.0f", startIdx, i, samples[i].at-samples[startIdx].at, maxCoalesceNS)
					}
					for m := startIdx; m < i; m++ {
						if !isSubResolutionStep(samples[m], samples[m+1], rawGapNS, false) {
							t.Fatalf("coalesced interval (%d->%d) crossed non-sub-resolution step %d->%d", startIdx, i, m, m+1)
						}
					}
				}
			}
		})
	})

	t.Run("BackwardDPZeroTrailingBelowResolutionWhenCoverable", func(t *testing.T) {
		rapid.Check(t, func(t *rapid.T) {
			intervalMS := int64(50)
			rawGapNS := intervalMS * 2_000_000
			maxCoalesceNS := float64(rapid.Int64Range(150, 600).Draw(t, "capMS")) * 1e6

			n := rapid.IntRange(3, 18).Draw(t, "steps")
			rows := make([]map[string]any, 0, n+1)
			var ts int64 = 1_000_000_000
			var busy, idle, svc int64 = 100, 1000, 10
			rows = append(rows, testLinuxExternalCPURow(ts-50_000, ts, busy, idle, svc, nil))
			for range n {
				ts += rapid.Int64Range(10_000_000, rawGapNS).Draw(t, "dt")
				tot := rapid.Int64Range(1, 9).Draw(t, "subTicks")
				bDelta := rapid.Int64Range(0, tot).Draw(t, "bDelta")
				var sDelta int64
				if bDelta > 0 {
					sDelta = rapid.Int64Range(0, bDelta).Draw(t, "sDelta")
				}
				busy += bDelta
				idle += tot - bDelta
				svc += sDelta
				rows = append(rows, testLinuxExternalCPURow(ts-50_000, ts, busy, idle, svc, nil))
			}

			samples, _, _, err := parseExternalCPURecords(rows, ep)
			if err != nil {
				t.Fatalf("parseExternalCPURecords: %v", err)
			}
			// Independent reference DP checking whether [0..n] admits a full-coverage valid partition.
			coverable := make([]bool, n+1)
			coverable[n] = true
			for j := n - 1; j >= 0; j-- {
				for k := j + 1; k <= n; k++ {
					if float64(samples[k].at-samples[j].at) > maxCoalesceNS {
						break
					}
					if !coverable[k] {
						continue
					}
					tot, _, r := computeExternalCPUSpan(samples[j], samples[k], false)
					if r == "" && tot >= minExternalCPUTicks {
						coverable[j] = true
						break
					}
				}
			}

			red, err := reduceExternalCPU(rows, ep, intervalMS, maxCoalesceNS, true)
			if err != nil {
				t.Fatalf("reduceExternalCPU: %v", err)
			}
			if coverable[0] {
				for i, iv := range asMapSlice(red["intervals"]) {
					if asString(iv["missing_reason"]) == "below_resolution_interval" {
						t.Fatalf("coverable sub-resolution run produced below_resolution_interval at row %d", i)
					}
				}
			}
		})
	})
}
