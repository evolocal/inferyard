package analysis

import (
	"errors"
	"math"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func propExternalCPUEndpoint() map[string]any {
	return map[string]any{"server_pid": int64(4242), "process_start_ticks": int64(9999)}
}

func propLinuxExternalCPURow(rs, rf, busy, idle, svc int64, reqID any) map[string]any {
	return map[string]any{
		"source": ExternalCPULinuxSource, "phase": "formal", "request_id": reqID,
		"read_started_ns": rs, "read_finished_ns": rf,
		"server_pid": int64(4242), "process_start_ticks": int64(9999),
		"boot_id": "boot-1", "clock_ticks_per_second": int64(100),
		"host_ticks":    []any{busy, int64(0), int64(0), idle, int64(0), int64(0), int64(0), int64(0)},
		"service_ticks": svc, "missing_reason": nil,
	}
}

func propMacOSExternalCPURow(rs, rf, user, sys, idle, svc int64, reqID any) map[string]any {
	return map[string]any{
		"source": ExternalCPUMacOSSource, "phase": "formal", "request_id": reqID,
		"read_started_ns": rs, "read_finished_ns": rf,
		"server_pid": int64(4242), "process_start_ticks": int64(9999),
		"boot_id": "boot-mac-1", "clock_ticks_per_second": int64(ExternalCPUMacOSTicksPerSecond),
		"host_ticks":    []any{user, int64(0), sys, idle},
		"service_ticks": svc, "missing_reason": nil,
	}
}

func TestPropReduceExternalCPURejectsNonPositiveIntervalForMultiSample(t *testing.T) {
	ep := propExternalCPUEndpoint()
	rapid.Check(t, func(rt *rapid.T) {
		intervalMS := rapid.Int64Range(-1_000_000, 0).Draw(rt, "intervalMS")
		n := rapid.IntRange(2, 16).Draw(rt, "n")
		macos := rapid.Bool().Draw(rt, "macos")

		rows := make([]map[string]any, 0, n)
		var ts int64 = 1_000_000_000
		var busy, idle, svc int64 = 100_000, 500_000, 10_000
		for range n {
			ts += rapid.Int64Range(1_000_000, 50_000_000).Draw(rt, "dt")
			if macos {
				busy += rapid.Int64Range(0, 20).Draw(rt, "macBusyQ") * 10_000
				idle += rapid.Int64Range(1, 20).Draw(rt, "macIdleQ") * 10_000
				rows = append(rows, propMacOSExternalCPURow(ts-50_000, ts, busy, 0, idle, svc, nil))
			} else {
				busy += rapid.Int64Range(0, 20).Draw(rt, "linBusy")
				idle += rapid.Int64Range(1, 20).Draw(rt, "linIdle")
				rows = append(rows, propLinuxExternalCPURow(ts-50_000, ts, busy, idle, svc, nil))
			}
		}

		_, err := reduceExternalCPU(rows, ep, intervalMS, 0, false)
		var evErr *EvidenceError
		if err == nil || !errors.As(err, &evErr) || evErr.Code != "invalid_telemetry_interval" {
			rt.Fatalf("reduceExternalCPU(n=%d, intervalMS=%d) = %v, want *EvidenceError(invalid_telemetry_interval)", n, intervalMS, err)
		}
	})
}

func TestPropAssessExternalCPUPolicyFrozenRequiresBothFiniteBounds(t *testing.T) {
	badValGen := rapid.SampledFrom([]any{
		nil, math.NaN(), math.Inf(1), math.Inf(-1), "10", "5.5", true, false, map[string]any{}, []any{1.0},
	})

	rapid.Check(t, func(rt *rapid.T) {
		valPct := rapid.Float64Range(1.0, 25.0).Draw(rt, "valPct")
		reduction := map[string]any{
			"intervals": []map[string]any{{
				"start_ns": int64(1_000_000_000), "end_ns": int64(2_000_000_000),
				"value_percent": valPct, "missing_reason": nil,
			}},
		}
		reqCount := rapid.IntRange(1, 4).Draw(rt, "reqCount")
		requests := make([]map[string]any, reqCount)
		for i := range reqCount {
			start := int64(1_100_000_000) + int64(i)*100_000_000
			requests[i] = map[string]any{
				"request_id": "req", "execution_state": "completed",
				"t_send_ns": start, "t_terminal_ns": start + 50_000_000,
			}
		}

		policyMode := rapid.SampledFrom([]string{
			"nil", "missing_interval", "missing_cpu", "bad_interval", "bad_cpu", "both_bad", "both_valid",
		}).Draw(rt, "policyMode")

		var policy map[string]any
		wantFrozen := false
		switch policyMode {
		case "nil":
			policy = nil
		case "missing_interval":
			policy = map[string]any{"max_external_cpu_percent": rapid.Float64Range(1.0, 80.0).Draw(rt, "cpu")}
		case "missing_cpu":
			policy = map[string]any{"max_external_interval_seconds": rapid.Float64Range(0.1, 10.0).Draw(rt, "sec")}
		case "bad_interval":
			policy = map[string]any{
				"max_external_interval_seconds": badValGen.Draw(rt, "badSec"),
				"max_external_cpu_percent":      rapid.Float64Range(1.0, 80.0).Draw(rt, "goodCpu"),
			}
		case "bad_cpu":
			policy = map[string]any{
				"max_external_interval_seconds": rapid.Float64Range(0.1, 10.0).Draw(rt, "goodSec"),
				"max_external_cpu_percent":      badValGen.Draw(rt, "badCpu"),
			}
		case "both_bad":
			policy = map[string]any{
				"max_external_interval_seconds": badValGen.Draw(rt, "badSec2"),
				"max_external_cpu_percent":      badValGen.Draw(rt, "badCpu2"),
			}
		case "both_valid":
			wantFrozen = true
			policy = map[string]any{
				"max_external_interval_seconds": rapid.Float64Range(0.1, 10.0).Draw(rt, "validSec"),
				"max_external_cpu_percent":      rapid.Float64Range(0.0, 100.0).Draw(rt, "validCpu"),
			}
		}

		assessed := AssessExternalCPUWindows(reduction, requests, policy)
		rows := asMapSlice(assessed["requests"])
		if len(rows) != reqCount {
			rt.Fatalf("assessed request rows = %d, want %d", len(rows), reqCount)
		}
		for i, row := range rows {
			reasons, _ := row["reasons"].([]string)
			hasNotFrozen := slices.Contains(reasons, "external_load_tolerance_not_frozen")
			if !wantFrozen {
				if !hasNotFrozen {
					rt.Fatalf("row[%d] missing external_load_tolerance_not_frozen for policyMode=%s policy=%#v reasons=%v", i, policyMode, policy, reasons)
				}
				if slices.Contains(reasons, "external_load_interval_too_wide") || slices.Contains(reasons, "external_load_frozen_tolerance_exceeded") {
					rt.Fatalf("row[%d] triggered bogus threshold violation when policy not frozen (%s): reasons=%v", i, policyMode, reasons)
				}
			} else if hasNotFrozen {
				rt.Fatalf("row[%d] unexpectedly flagged external_load_tolerance_not_frozen for valid policy=%#v: reasons=%v", i, policy, reasons)
			}
		}
	})
}

func TestPropMacOSExternalCPUSubResolutionCoalescing(t *testing.T) {
	ep := propExternalCPUEndpoint()
	rapid.Check(t, func(rt *rapid.T) {
		intervalMS := rapid.Int64Range(50, 500).Draw(rt, "intervalMS")
		rawGapNS := intervalMS * 2_000_000
		n := rapid.IntRange(2, 24).Draw(rt, "n")
		usePolicyCap := rapid.Bool().Draw(rt, "usePolicyCap")
		var policyMaxNS float64
		if usePolicyCap {
			policyMaxNS = float64(rapid.Int64Range(intervalMS, intervalMS*10).Draw(rt, "polMS")) * 1e6
		}

		rows := make([]map[string]any, 0, n)
		var ts int64 = 1_000_000_000
		var user, sys, idle, svc int64 = 500_000, 200_000, 1_000_000, 50_000
		rows = append(rows, propMacOSExternalCPURow(ts-50_000, ts, user, sys, idle, svc, nil))

		for i := 1; i < n; i++ {
			ts += rapid.Int64Range(1_000_000, rawGapNS).Draw(rt, "dt")
			var totalQ int64
			if rapid.Bool().Draw(rt, "subRes") {
				totalQ = rapid.Int64Range(0, 9).Draw(rt, "subQ")
			} else {
				totalQ = rapid.Int64Range(10, 30).Draw(rt, "fullQ")
			}
			userQ := rapid.Int64Range(0, totalQ).Draw(rt, "userQ")
			sysQ := rapid.Int64Range(0, totalQ-userQ).Draw(rt, "sysQ")
			idleQ := totalQ - userQ - sysQ
			busyDelta := (userQ + sysQ) * 10_000
			var svcDelta int64
			if busyDelta > 0 {
				svcDelta = rapid.Int64Range(0, busyDelta).Draw(rt, "svcDelta")
			}
			user += userQ * 10_000
			sys += sysQ * 10_000
			idle += idleQ * 10_000
			svc += svcDelta
			rows = append(rows, propMacOSExternalCPURow(ts-50_000, ts, user, sys, idle, svc, nil))
		}

		red, err := reduceExternalCPU(rows, ep, intervalMS, policyMaxNS, usePolicyCap)
		if err != nil {
			rt.Fatalf("reduceExternalCPU(macos) error: %v", err)
		}
		samples, _, macos, err := parseExternalCPURecords(rows, ep)
		if err != nil || !macos {
			rt.Fatalf("parseExternalCPURecords failed: err=%v macos=%v", err, macos)
		}
		idxByAt := make(map[int64]int, len(samples))
		for i, s := range samples {
			idxByAt[s.at] = i
		}
		intervals := asMapSlice(red["intervals"])
		if len(intervals) != len(rows) {
			rt.Fatalf("len(intervals) = %d, want %d", len(intervals), len(rows))
		}

		validCount := 0
		var wantMax *float64
		for i, iv := range intervals {
			endNS, okEnd := strictInt(iv["end_ns"])
			if !okEnd || endNS != samples[i].at {
				rt.Fatalf("interval[%d].end_ns = %v, want %d", i, iv["end_ns"], samples[i].at)
			}
			if iv["value_percent"] == nil {
				continue
			}
			pct, okPct := strictFiniteFloat(iv["value_percent"])
			if !okPct || pct < 0 || pct > 100 {
				rt.Fatalf("interval[%d].value_percent = %v, want finite in [0, 100]", i, iv["value_percent"])
			}
			validCount++
			if wantMax == nil || pct > *wantMax {
				v := pct
				wantMax = &v
			}
			startNS, okStart := strictInt(iv["start_ns"])
			if !okStart {
				rt.Fatalf("valid interval[%d] has non-int start_ns: %v", i, iv["start_ns"])
			}
			startIdx, okSI := idxByAt[startNS]
			if !okSI || startIdx >= i {
				rt.Fatalf("valid interval[%d] invalid startIdx=%d (ok=%v)", i, startIdx, okSI)
			}
			totalTicks, _, reason := extCPUSpan(samples[startIdx], samples[i], ExternalCPUMacOSSource)
			if reason != "" {
				rt.Fatalf("valid interval[%d] (%d->%d) has unexpected span reason %q", i, startIdx, i, reason)
			}
			if totalTicks < minMacOSExternalCPUTicks {
				rt.Fatalf("macOS valid interval[%d] (%d->%d) emitted with only %d us (< %d us)", i, startIdx, i, totalTicks, minMacOSExternalCPUTicks)
			}
		}

		if gotValid, _ := strictInt(red["valid_intervals"]); int(gotValid) != validCount {
			rt.Fatalf("valid_intervals = %v, want %d", red["valid_intervals"], validCount)
		}
		if wantMax == nil {
			if red["observed_max_percent"] != nil {
				rt.Fatalf("observed_max_percent = %v, want nil when valid_intervals == 0", red["observed_max_percent"])
			}
		} else {
			gotMax, ok := strictFiniteFloat(red["observed_max_percent"])
			if !ok || gotMax != *wantMax {
				rt.Fatalf("observed_max_percent = %v, want %v", red["observed_max_percent"], *wantMax)
			}
		}
	})
}

func TestPropExternalCPUSubResolutionDPPartitionInvariants(t *testing.T) {
	ep := propExternalCPUEndpoint()

	t.Run("MixedLinuxStreamsCoalescingBoundaries", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			intervalMS := rapid.Int64Range(20, 200).Draw(rt, "intervalMS")
			rawGapNS := intervalMS * 2_000_000
			usePolicyCap := rapid.Bool().Draw(rt, "usePolicyCap")
			var policyMaxNS float64
			if usePolicyCap {
				policyMaxNS = float64(rapid.Int64Range(intervalMS, intervalMS*10).Draw(rt, "polMS")) * 1e6
			}
			maxCoalesceNS := float64(max(rawGapNS, defaultCoalesceSpanCapNS))
			if usePolicyCap && policyMaxNS < maxCoalesceNS {
				maxCoalesceNS = policyMaxNS
			}

			n := rapid.IntRange(2, 24).Draw(rt, "n")
			rows := make([]map[string]any, 0, n)
			var ts int64 = 1_000_000_000
			var busy, idle, svc int64 = 500, 2000, 100
			bootID := "boot-1"

			for i := 0; i < n; i++ {
				kind := rapid.SampledFrom([]string{
					"sub", "sub", "sub", "full", "missing", "gap", "boot_change", "regress",
				}).Draw(rt, "stepKind")
				if i == 0 {
					kind = "sub"
				}
				dt := rapid.Int64Range(2_000_000, rawGapNS).Draw(rt, "dt")
				if kind == "gap" {
					dt = rawGapNS + rapid.Int64Range(1_000_000, 50_000_000).Draw(rt, "extraGap")
				}
				ts += dt
				if kind == "missing" {
					rows = append(rows, map[string]any{
						"source": ExternalCPULinuxSource, "phase": "formal", "request_id": nil,
						"read_started_ns": ts - 50_000, "read_finished_ns": ts,
						"server_pid": int64(4242), "process_start_ticks": int64(9999),
						"host_ticks": nil, "service_ticks": nil, "missing_reason": "proc_unreadable",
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
						tot = rapid.Int64Range(10, 40).Draw(rt, "fullTicks")
					} else {
						tot = rapid.Int64Range(0, 9).Draw(rt, "subTicks")
					}
					bDelta := rapid.Int64Range(0, tot).Draw(rt, "bDelta")
					iDelta := tot - bDelta
					var sDelta int64
					if bDelta > 0 {
						sDelta = rapid.Int64Range(0, bDelta).Draw(rt, "sDelta")
					}
					busy += bDelta
					idle += iDelta
					svc += sDelta
				}
				row := propLinuxExternalCPURow(ts-50_000, ts, busy, idle, svc, nil)
				row["boot_id"] = bootID
				rows = append(rows, row)
			}

			red, err := reduceExternalCPU(rows, ep, intervalMS, policyMaxNS, usePolicyCap)
			if err != nil {
				rt.Fatalf("reduceExternalCPU error: %v", err)
			}
			samples, _, _, err := parseExternalCPURecords(rows, ep)
			if err != nil {
				rt.Fatalf("parseExternalCPURecords error: %v", err)
			}
			idxByAt := make(map[int64]int, len(samples))
			for i, s := range samples {
				idxByAt[s.at] = i
			}
			intervals := asMapSlice(red["intervals"])
			if len(intervals) != len(rows) {
				rt.Fatalf("len(intervals) = %d, want %d", len(intervals), len(rows))
			}

			for i, iv := range intervals {
				if endNS, _ := strictInt(iv["end_ns"]); endNS != samples[i].at {
					rt.Fatalf("interval[%d].end_ns = %d, want %d", i, endNS, samples[i].at)
				}
				if iv["value_percent"] == nil {
					continue
				}
				pct, okPct := strictFiniteFloat(iv["value_percent"])
				if !okPct || pct < 0 || pct > 100 {
					rt.Fatalf("interval[%d].value_percent = %v out of [0,100]", i, iv["value_percent"])
				}
				startNS, _ := strictInt(iv["start_ns"])
				startIdx := idxByAt[startNS]
				totalTicks, _, reason := extCPUSpan(samples[startIdx], samples[i], ExternalCPULinuxSource)
				if reason != "" || totalTicks < minExternalCPUTicks {
					rt.Fatalf("valid interval[%d] (%d->%d) ticks=%d reason=%q", i, startIdx, i, totalTicks, reason)
				}
				if i-startIdx > 1 {
					if float64(samples[i].at-samples[startIdx].at) > maxCoalesceNS {
						rt.Fatalf("coalesced interval (%d->%d) width=%d > maxCoalesceNS=%.0f", startIdx, i, samples[i].at-samples[startIdx].at, maxCoalesceNS)
					}
					for m := startIdx; m < i; m++ {
						if !isSubResStep(samples[m], samples[m+1], rawGapNS, ExternalCPULinuxSource) {
							rt.Fatalf("coalesced interval (%d->%d) crossed non-sub-resolution step %d->%d", startIdx, i, m, m+1)
						}
					}
				}
			}
		})
	})

	t.Run("BackwardDPZeroTrailingBelowResolutionWhenCoverable", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			intervalMS := int64(50)
			rawGapNS := intervalMS * 2_000_000
			maxCoalesceNS := float64(rapid.Int64Range(150, 600).Draw(rt, "capMS")) * 1e6

			n := rapid.IntRange(3, 18).Draw(rt, "steps")
			rows := make([]map[string]any, 0, n+1)
			var ts int64 = 1_000_000_000
			var busy, idle, svc int64 = 100, 1000, 10
			rows = append(rows, propLinuxExternalCPURow(ts-50_000, ts, busy, idle, svc, nil))
			for range n {
				ts += rapid.Int64Range(10_000_000, rawGapNS).Draw(rt, "dt")
				tot := rapid.Int64Range(1, 9).Draw(rt, "subTicks")
				bDelta := rapid.Int64Range(0, tot).Draw(rt, "bDelta")
				var sDelta int64
				if bDelta > 0 {
					sDelta = rapid.Int64Range(0, bDelta).Draw(rt, "sDelta")
				}
				busy += bDelta
				idle += tot - bDelta
				svc += sDelta
				rows = append(rows, propLinuxExternalCPURow(ts-50_000, ts, busy, idle, svc, nil))
			}

			samples, _, _, err := parseExternalCPURecords(rows, ep)
			if err != nil {
				rt.Fatalf("parseExternalCPURecords: %v", err)
			}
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
					tot, _, r := extCPUSpan(samples[j], samples[k], ExternalCPULinuxSource)
					if r == "" && tot >= minExternalCPUTicks {
						coverable[j] = true
						break
					}
				}
			}

			red, err := reduceExternalCPU(rows, ep, intervalMS, maxCoalesceNS, true)
			if err != nil {
				rt.Fatalf("reduceExternalCPU: %v", err)
			}
			if coverable[0] {
				for i, iv := range asMapSlice(red["intervals"]) {
					if asString(iv["missing_reason"]) == "below_resolution_interval" {
						rt.Fatalf("coverable sub-resolution run produced below_resolution_interval at row %d", i)
					}
				}
			}
		})
	})
}
