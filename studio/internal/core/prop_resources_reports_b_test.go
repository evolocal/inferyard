package core

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"pgregory.net/rapid"
)

func TestPropAppendResourcesWindowAndAssociativity(t *testing.T) {
	sources := []ResourceSource{
		{Metric: "system_mem_available", Collector: "c1", Name: "host"},
		{Metric: "service_rss", Collector: "c1", Name: "proc"},
		{Metric: "temperature", Collector: "c1", Name: "gpu0"},
		{Metric: "service_cpu_percent", Collector: "c1", Name: "proc"},
		{Metric: "service_gpu_memory", Collector: "c1", Name: "gpu0"},
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 1600).Draw(rt, "streamLen")
		numSrc := rapid.IntRange(1, len(sources)).Draw(rt, "numSrc")
		stream := make([]ResourceSample, n)
		for i := 0; i < n; i++ {
			src := sources[rapid.IntRange(0, numSrc-1).Draw(rt, fmt.Sprintf("s_%d", i))]
			stream[i] = ResourceSample{
				Source:         src,
				Seq:            int64(i + 1),
				ReadStartedNs:  int64(i * 1000),
				ReadFinishedNs: int64(i*1000 + 50),
			}
		}

		oneShot := appendResources(nil, append([]ResourceSample(nil), stream...))
		if len(oneShot) > maxTotalResourceSamples {
			rt.Fatalf("oneShot len %d > %d", len(oneShot), maxTotalResourceSamples)
		}
		counts := map[ResourceSource]int{}
		for i, pt := range oneShot {
			counts[pt.Source]++
			if counts[pt.Source] > resourceWindow {
				rt.Fatalf("source %+v count %d > %d", pt.Source, counts[pt.Source], resourceWindow)
			}
			if i > 0 && oneShot[i-1].Seq >= pt.Seq {
				rt.Fatalf("non-increasing seq %d >= %d", oneShot[i-1].Seq, pt.Seq)
			}
		}

		keptSeqs := make(map[int64]bool, len(oneShot))
		for _, pt := range oneShot {
			keptSeqs[pt.Seq] = true
		}
		if len(oneShot) > 0 {
			minKeptBySrc := map[ResourceSource]int64{}
			for _, pt := range oneShot {
				if cur, ok := minKeptBySrc[pt.Source]; !ok || pt.Seq < cur {
					minKeptBySrc[pt.Source] = pt.Seq
				}
			}
			for _, pt := range stream {
				if minSeq, ok := minKeptBySrc[pt.Source]; ok && pt.Seq > minSeq && !keptSeqs[pt.Seq] {
					rt.Fatalf("newer sample seq=%d of source %+v dropped while older seq=%d kept", pt.Seq, pt.Source, minSeq)
				}
			}
		}

		numChunks := rapid.IntRange(1, 6).Draw(rt, "numChunks")
		var chunked []ResourceSample
		pos := 0
		for c := 0; c < numChunks && pos < len(stream); c++ {
			end := len(stream)
			if c < numChunks-1 {
				end = rapid.IntRange(pos, len(stream)).Draw(rt, fmt.Sprintf("split_%d", c))
			}
			chunk := append([]ResourceSample(nil), stream[pos:end]...)
			chunked = appendResources(chunked, chunk)
			pos = end
		}
		if !reflect.DeepEqual(chunked, oneShot) {
			rt.Fatalf("chunked appendResources len=%d differs from oneShot len=%d", len(chunked), len(oneShot))
		}
	})
}

func TestPropCPUTickDiffValidationAndApplyResourceMap(t *testing.T) {
	idKeys := []string{"collector", "clock_id", "source", "server_pid", "process_start_ticks", "boot_id", "clock_ticks_per_second"}

	rapid.Check(t, func(rt *rapid.T) {
		hz := rapid.SampledFrom([]float64{-1, 0, 100, 1000}).Draw(rt, "hz")
		maxGap := rapid.Int64Range(1000, 10_000_000_000).Draw(rt, "maxGap")
		oldStart := rapid.Int64Range(0, 10_000_000).Draw(rt, "oldStart")
		oldDur := rapid.Int64Range(-10, 5000).Draw(rt, "oldDur")
		oldEnd := oldStart + oldDur
		startDelta := rapid.Int64Range(-50, 2_000_000).Draw(rt, "startDelta")
		start := oldEnd + startDelta
		curDur := rapid.Int64Range(-10, 5000).Draw(rt, "curDur")
		end := start + curDur

		oldVal := float64(rapid.IntRange(0, 10000).Draw(rt, "oldVal"))
		curVal := oldVal + float64(rapid.IntRange(-5, 500).Draw(rt, "valDelta"))
		oldUser := float64(rapid.IntRange(0, 5000).Draw(rt, "oldUser"))
		curUser := oldUser + float64(rapid.IntRange(-2, 300).Draw(rt, "userDelta"))
		oldSys := float64(rapid.IntRange(0, 5000).Draw(rt, "oldSys"))
		curSys := oldSys + float64(rapid.IntRange(-2, 300).Draw(rt, "sysDelta"))

		prevMissing := rapid.Bool().Draw(rt, "prevMissing")
		curMissing := rapid.Bool().Draw(rt, "curMissing")
		mismatchIdx := rapid.IntRange(-1, len(idKeys)-1).Draw(rt, "mismatchIdx")

		prev := object{
			"collector": "procfs", "clock_id": "monotonic", "source": "s0",
			"server_pid": float64(1234), "process_start_ticks": float64(555),
			"boot_id": "boot-1", "clock_ticks_per_second": hz,
			"value": oldVal, "read_started_ns": float64(oldStart), "read_finished_ns": float64(oldEnd),
			"raw_cpu": map[string]any{"user_ticks": oldUser, "system_ticks": oldSys},
		}
		if prevMissing {
			prev["missing_reason"] = "unreadable"
		}
		cur := object{
			"collector": "procfs", "clock_id": "monotonic", "source": "s0",
			"server_pid": float64(1234), "process_start_ticks": float64(555),
			"boot_id": "boot-1", "clock_ticks_per_second": hz,
			"value": curVal, "read_started_ns": float64(start), "read_finished_ns": float64(end),
			"raw_cpu": map[string]any{"user_ticks": curUser, "system_ticks": curSys},
		}
		if curMissing {
			cur["missing_reason"] = "permission_denied"
		}
		if mismatchIdx >= 0 {
			k := idKeys[mismatchIdx]
			if k == "server_pid" || k == "process_start_ticks" || k == "clock_ticks_per_second" {
				cur[k] = float64(99999)
			} else {
				cur[k] = "changed-" + k
			}
		}

		var prevArg object = prev
		if rapid.Bool().Draw(rt, "nilPrev") {
			prevArg = nil
		}

		val, reason := cpuPercent(cur, prevArg, maxGap)

		var wantReason string
		switch {
		case curMissing:
			wantReason = "permission_denied"
		case prevArg == nil || prevMissing:
			wantReason = "baseline_required"
		case mismatchIdx >= 0:
			wantReason = "source_changed"
		case hz <= 0:
			wantReason = "invalid_counter"
		case end < start || oldEnd < oldStart || start < oldEnd:
			wantReason = "overlapping_counter_reads"
		case curVal < oldVal || curUser < oldUser || curSys < oldSys:
			wantReason = "counter_reset"
		default:
			delta := float64(start+end-oldStart-oldEnd) / 2
			if delta <= 0 || delta > float64(maxGap) {
				wantReason = "sampling_gap"
			}
		}

		if wantReason != "" {
			if val != nil || str(reason) != wantReason {
				rt.Fatalf("cpuPercent = (%v, %q), want (nil, %q)", val, str(reason), wantReason)
			}
		} else {
			if reason != nil || val == nil || math.IsNaN(*val) || math.IsInf(*val, 0) || *val < 0 {
				rt.Fatalf("expected valid non-negative cpuPercent, got (%v, %v)", val, reason)
			}
		}

		agg := newAggregate(nil)
		metric := rapid.SampledFrom([]string{"system_mem_available", "service_rss", "temperature", "service_gpu_memory", "service_cpu_ticks", "unknown_metric"}).Draw(rt, "metric")
		hasReason := rapid.Bool().Draw(rt, "hasReason")
		m := object{
			"metric_name": metric, "capture": "periodic",
			"collector": "c", "source": "s", "clock_id": "m",
			"read_started_ns": int64(100), "read_finished_ns": int64(200),
			"value": float64(42.5),
		}
		if hasReason {
			m["missing_reason"] = "sensor_unavailable"
		}
		pt, ok := agg.applyResourceMap(1, m)
		if metric == "unknown_metric" {
			if ok {
				rt.Fatalf("unknown metric unexpectedly accepted")
			}
			return
		}
		if !ok {
			rt.Fatalf("valid metric %q unexpectedly rejected", metric)
		}
		if pt.MissingReason != nil && pt.Value != nil {
			rt.Fatalf("applyResourceMap returned non-nil Value %v alongside MissingReason %q", *pt.Value, *pt.MissingReason)
		}
	})
}

func TestPropReportReferenceResolutionConfinement(t *testing.T) {
	base := t.TempDir()
	ws := initTestWorkspace(t)
	reportsRoot := filepath.Join(ws, "reports")
	outsideDir := filepath.Join(base, "outside-secret")
	must(t, os.MkdirAll(outsideDir, 0o755))

	writeStudioReportFixture(t, outsideDir, "run-prop", "Qwen3-8B.gguf", "zh-core", 10, 10, 42.0, 2e9, nil)
	escapeLink := filepath.Join(reportsRoot, "escape-link")
	requireSymlink(t, outsideDir, escapeLink)

	fileEscapeDir := filepath.Join(reportsRoot, "file-escape")
	must(t, os.MkdirAll(fileEscapeDir, 0o755))
	requireSymlink(t, filepath.Join(outsideDir, "studio.json"), filepath.Join(fileEscapeDir, "studio.json"))

	s := newTestService(t, ws)
	canonReportsRoot, err := canonical(reportsRoot)
	must(t, err)

	rapid.Check(t, func(rt *rapid.T) {
		reportID := "rep-" + rapid.StringMatching(`[a-z0-9]{3,10}`).Draw(rt, "reportID")
		repDir := filepath.Join(reportsRoot, reportID)
		writeStudioReportFixture(t, repDir, "run-prop", "Qwen3-8B.gguf", "zh-core", 10, 10, 42.0, 2e9, nil)

		relResolved, apiErr := s.resolveReportStudioJSON(reportID)
		if apiErr != nil {
			rt.Fatalf("valid relative report %q rejected: %+v", reportID, apiErr)
		}
		if !withinCanonicalDir(canonReportsRoot, relResolved) {
			rt.Fatalf("resolved path %q escaped reportsRoot %q", relResolved, canonReportsRoot)
		}
		absResolved, apiErr := s.resolveReportStudioJSON(repDir)
		if apiErr != nil {
			rt.Fatalf("valid absolute report %q rejected: %+v", repDir, apiErr)
		}
		if absResolved != relResolved {
			rt.Fatalf("relative (%q) != absolute (%q)", relResolved, absResolved)
		}
		idx, apiErr := s.ReportIndex(repDir)
		if apiErr != nil || idx == nil {
			rt.Fatalf("ReportIndex(%q) failed: %+v", repDir, apiErr)
		}

		badRef := rapid.SampledFrom([]string{
			"",
			".",
			"..",
			"../outside-secret",
			reportID + "/../outside-secret",
			reportID + "/./studio.json",
			reportID + "\\studio.json",
			reportID + "\x00",
			"/etc/passwd",
			outsideDir,
			escapeLink,
			"escape-link",
			"file-escape",
			fileEscapeDir,
			filepath.Join(reportsRoot, "..", "outside-secret"),
		}).Draw(rt, "badRef")

		if gotPath, badErr := s.resolveReportStudioJSON(badRef); badErr == nil {
			rt.Fatalf("resolveReportStudioJSON(%q) unexpectedly succeeded with %q", badRef, gotPath)
		}
		if gotPath, badErr := s.ReportFile(badRef); badErr == nil {
			rt.Fatalf("ReportFile(%q) unexpectedly succeeded with %q", badRef, gotPath)
		}
	})
}
