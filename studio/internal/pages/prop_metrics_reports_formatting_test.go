package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"pgregory.net/rapid"
)

// INF-SUI1-1d107f8b-29: countCaseOutcomes disjoint partition, execFail priority, permutation invariance, and additivity.
func TestPropCaseOutcomesDisjointPartitionAndAdditivity(t *testing.T) {
	states := []string{"running", "done", "failed", "skipped", "cancelled", "other"}
	qualities := []string{"", "pass", "passed", "fail", "failed", "unknown"}

	drawCases := func(rt *rapid.T, prefix string) []core.CaseProgress {
		n := rapid.IntRange(0, 12).Draw(rt, prefix+"_n")
		out := make([]core.CaseProgress, n)
		for i := range n {
			st := rapid.SampledFrom(states).Draw(rt, fmt.Sprintf("%s_st_%d", prefix, i))
			q := rapid.SampledFrom(qualities).Draw(rt, fmt.Sprintf("%s_q_%d", prefix, i))
			var qp *string
			if q != "" {
				qp = ptr(q)
			}
			out[i] = core.CaseProgress{State: st, QualityState: qp}
		}
		return out
	}

	rapid.Check(t, func(rt *rapid.T) {
		a := drawCases(rt, "a")
		b := drawCases(rt, "b")
		oa, ob := countCaseOutcomes(a), countCaseOutcomes(b)
		if oa.pass+oa.fail+oa.execFail > len(a) {
			rt.Fatalf("partition overflow: %+v > len=%d", oa, len(a))
		}
		// Exact model verification for slice a.
		var want caseOutcomes
		for _, item := range a {
			if item.State == "failed" {
				want.execFail++
				continue
			}
			switch emptyText(item.QualityState) {
			case "pass", "passed":
				want.pass++
			case "fail", "failed":
				want.fail++
			}
		}
		if oa != want {
			rt.Fatalf("countCaseOutcomes=%+v want=%+v", oa, want)
		}
		// Permutation invariance.
		perm := rapid.Permutation(a).Draw(rt, "permA")
		if countCaseOutcomes(perm) != oa {
			rt.Fatalf("countCaseOutcomes not permutation-invariant")
		}
		// Additivity over slice concatenation.
		combined := append(slices.Clone(a), b...)
		oc := countCaseOutcomes(combined)
		if oc.pass != oa.pass+ob.pass || oc.fail != oa.fail+ob.fail || oc.execFail != oa.execFail+ob.execFail {
			rt.Fatalf("countCaseOutcomes not additive: %+v + %+v != %+v", oa, ob, oc)
		}
	})
}

// INF-SUI1-235a93df-70: summarizeReportRowMetrics aggregation and prepareReportSubRunVisual mixed-backend deduplication.
func TestPropReportRowMetricAggregationAndMixedBackendSubrowDedup(t *testing.T) {
	engines := []string{"", "llama-server", "mlx-lm", "vllm"}
	backends := []string{"", "metal", "cuda", "cpu"}

	var fn func()
	tt := renderThemed(func() {
		if fn != nil {
			fn()
		}
	}, 400, 120)
	defer tt.Close()

	rapid.Check(t, func(rt *rapid.T) {
		nRuns := rapid.IntRange(0, 6).Draw(rt, "nRuns")
		runs := make([]core.ReportListRun, nRuns)
		distinctEngines := map[string]bool{}
		distinctBackends := map[string]bool{}
		wantBestPass := -1.0
		wantMaxRSS := -1.0

		for i := range nRuns {
			eng := rapid.SampledFrom(engines).Draw(rt, fmt.Sprintf("eng_%d", i))
			back := rapid.SampledFrom(backends).Draw(rt, fmt.Sprintf("back_%d", i))
			if eng != "" {
				distinctEngines[eng] = true
			}
			if back != "" {
				distinctBackends[back] = true
			}
			num := rapid.IntRange(0, 10).Draw(rt, fmt.Sprintf("num_%d", i))
			den := rapid.IntRange(1, 10).Draw(rt, fmt.Sprintf("den_%d", i))
			if num > den {
				num = den
			}
			ratio := float64(num) / float64(den)
			if ratio > wantBestPass {
				wantBestPass = ratio
			}
			spd := float64(rapid.IntRange(5, 200).Draw(rt, fmt.Sprintf("spd_%d", i)))
			rss := float64(rapid.IntRange(1, 64).Draw(rt, fmt.Sprintf("rss_%d", i))) * (1 << 30)
			if rss > wantMaxRSS {
				wantMaxRSS = rss
			}
			runs[i] = core.ReportListRun{
				Engine:       eng,
				Backend:      back,
				DecodeTPS:    ptr(spd),
				OutputTPS:    ptr(spd),
				PeakRSSBytes: ptr(rss),
				Quality:      core.ReportQuality{StudioCounts: inferyard.StudioCounts{Numerator: ptr(int64(num)), Denominator: ptr(int64(den))}, Complete: true},
			}
		}

		rep := core.ReportSummary{ReportId: "rep-agg", RunSummaries: runs}
		multiBackend := rapid.Bool().Draw(rt, "multiBackend")
		subRun := core.ReportListRun{Engine: "", Backend: "cuda", ContextSize: ptr(int64(8192))}

		var m reportAggregateMetrics
		var vis reportSubRunVisual
		fn = func() {
			m = summarizeReportRowMetrics(rep)
			vis = prepareReportSubRunVisual(reportSubRunRowSpec{
				rowKey: "r", idx: 0, totalRuns: max(1, nRuns), multiBackend: multiBackend, run: subRun,
			})
		}
		bumpTestTester(tt)
		tt.Frame()

		if m.engineCount != len(distinctEngines) {
			rt.Fatalf("engineCount=%d want=%d", m.engineCount, len(distinctEngines))
		}
		if nRuns > 0 {
			if m.isBest != (nRuns > 1) {
				rt.Fatalf("isBest=%v want=%v (nRuns=%d)", m.isBest, nRuns > 1, nRuns)
			}
			if (m.backend != "") != (len(distinctBackends) == 1) {
				rt.Fatalf("backend=%q with %d distinct backends", m.backend, len(distinctBackends))
			}
			if math.Abs(m.passRatio-wantBestPass) > 1e-9 {
				rt.Fatalf("passRatio=%v want=%v", m.passRatio, wantBestPass)
			}
			wantMem := fmt.Sprintf("%.2f GiB", wantMaxRSS/(1<<30))
			if m.memText != wantMem {
				rt.Fatalf("memText=%q want=%q", m.memText, wantMem)
			}
		}
		// Mixed-backend sub-row with empty Engine must NOT duplicate backend label in engMeta.
		cudaLabel := core.ComputeBackendLabel("cuda")
		if multiBackend && strings.Contains(vis.engMeta, cudaLabel) {
			rt.Fatalf("multiBackend sub-row duplicated backend %q in engMeta=%q", cudaLabel, vis.engMeta)
		}
		if !multiBackend && !strings.Contains(vis.engMeta, cudaLabel) {
			rt.Fatalf("single-backend sub-row dropped backend %q from engMeta=%q", cudaLabel, vis.engMeta)
		}
	})
}

// INF-SUI1-e1f7da0c-78: effectiveLiveTask promotion & idempotence; renderRunningSweeps absorbs active sweep child tasks.
func TestPropEffectiveLiveTaskPromotionAndSweepTaskAbsorption(t *testing.T) {
	states := []string{"starting", "running", "queued", "done", "failed", "cancelled"}

	rapid.Check(t, func(rt *rapid.T) {
		state := rapid.SampledFrom(states).Draw(rt, "state")
		queued := rapid.Bool().Draw(rt, "queued")
		prepStage := rapid.SampledFrom([]string{"", "starting_engine", "binding"}).Draw(rt, "prepStage")
		doneCnt := rapid.IntRange(0, 5).Draw(rt, "doneCnt")
		hasCase := rapid.Bool().Draw(rt, "hasCase")

		s := readyState("benchmarks")
		task := core.RunTask{TaskId: "t-live", State: state, Queued: queued, PreparationStage: prepStage}
		var curCase *string
		if hasCase {
			curCase = ptr("case-1")
		}
		s.tasks = []core.RunTask{task}
		s.activeRunDetail = &core.RunTaskDetail{
			Task:     task,
			Progress: &core.RunProgress{Done: int64(doneCnt), CurrentCaseId: curCase},
		}
		s.runProgress = s.activeRunDetail.Progress

		got := s.effectiveLiveTask(task)
		wantPromote := state == "starting" && !queued && prepStage == "" && (doneCnt > 0 || hasCase)
		if wantPromote {
			if got.State != "running" {
				rt.Fatalf("expected starting promoted to running, got %q", got.State)
			}
		} else if got.State != state {
			rt.Fatalf("unexpected state change %q -> %q (queued=%v prep=%q done=%d case=%v)",
				state, got.State, queued, prepStage, doneCnt, hasCase)
		}
		// Idempotence.
		if again := s.effectiveLiveTask(got); again.State != got.State {
			rt.Fatalf("effectiveLiveTask not idempotent: %q -> %q", got.State, again.State)
		}
	})

	// Sweep child task absorption in renderRunningSweeps.
	rapid.Check(t, func(rt *rapid.T) {
		nSweeps := rapid.IntRange(1, 3).Draw(rt, "nSweeps")
		s := readyState("benchmarks")
		var tasks []core.RunTask
		var expectedAbsorbed []string
		for i := range nSweeps {
			sid := fmt.Sprintf("sw-%d", i)
			tid := fmt.Sprintf("task-sw-%d", i)
			s.sweeps = append(s.sweeps, core.SweepRecord{
				ID:    sid,
				State: core.SweepStateRunning,
				Items: []core.SweepItem{{TaskID: tid}},
			})
			tasks = append(tasks, core.RunTask{TaskId: tid, State: "running", SweepID: sid})
			expectedAbsorbed = append(expectedAbsorbed, tid)
		}
		s.markSweepsChanged()
		// Add a standalone non-sweep task that must NOT be absorbed.
		tasks = append(tasks, core.RunTask{TaskId: "task-standalone", State: "running"})

		var absorbed map[string]bool
		tt := renderThemed(func() {
			staggerColumn("prop-sweeps", 4, func(items *design.StaggerList) {
				_, absorbed = s.renderRunningSweeps(items, tasks, s.buildSweepRunLookup())
			})
		}, 600, 300)
		defer tt.Close()
		tt.Frame()

		for _, tid := range expectedAbsorbed {
			if !absorbed[tid] {
				rt.Fatalf("running sweep task %q not absorbed: %v", tid, absorbed)
			}
		}
		if absorbed["task-standalone"] {
			rt.Fatalf("standalone task wrongly absorbed by renderRunningSweeps")
		}
	})
}

// INF-SUI1-6406ca1a-79 & INF-SUI2-7b0b568b-01 & INF-SUI2-90a46a11-10:
// finite resource filtering, visibleResourceMetrics, defaultResourceSeries preference, sample formatting precision, and GPU reason precedence.
func TestPropResourceSeriesFilteringSelectionFormattingAndGPUReason(t *testing.T) {
	metrics := []string{"system_mem_available", "service_rss", "service_cpu_percent", "service_gpu_memory", "temperature"}
	units := []string{"bytes", "celsius", "%", "", "W"}

	var fn func()
	tt := renderThemed(func() {
		if fn != nil {
			fn()
		}
	}, 400, 120)
	defer tt.Close()

	rapid.Check(t, func(rt *rapid.T) {
		// 1. INF-SUI1-6406ca1a-79: seriesHasValidSample & visibleResourceMetrics hide all-invalid metrics.
		nPts := rapid.IntRange(1, 8).Draw(rt, "nPts")
		var samples []core.ResourceSample
		for i := range nPts {
			met := rapid.SampledFrom(metrics).Draw(rt, fmt.Sprintf("met_%d", i))
			kind := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("vk_%d", i))
			var val *float64
			var miss *string
			switch kind {
			case 0:
				val = nil
			case 1:
				val = ptr(math.NaN())
			case 2:
				val = ptr(math.Inf(1))
			case 3:
				val = ptr(math.Inf(-1))
			case 4:
				v := float64(rapid.IntRange(1, 1000).Draw(rt, fmt.Sprintf("fv_%d", i)))
				val = &v
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("hasMiss_%d", i)) {
				miss = ptr("sensor_unavailable")
			}
			samples = append(samples, core.ResourceSample{
				Seq:           int64(i + 1),
				Utc:           "2026-12-20T12:00:00Z",
				Source:        core.ResourceSource{Metric: met, Name: met + "-src", Unit: "bytes"},
				Value:         val,
				MissingReason: miss,
			})
		}

		allSeries := resourceSeriesData(samples)
		var validSeries []resourceSeries
		for _, sr := range allSeries {
			hasValid := seriesHasValidSample(sr)
			anyFinite := slices.ContainsFunc(sr.points, func(p core.ResourceSample) bool {
				return finite(p.Value) && p.MissingReason == nil
			})
			if hasValid && !anyFinite {
				rt.Fatalf("seriesHasValidSample=true despite zero valid finite points")
			}
			if hasValid {
				validSeries = append(validSeries, sr)
			}
		}

		// 2. INF-SUI2-7b0b568b-01: defaultResourceSeries prefers first option with valid finite values, else options[0].
		nOpts := rapid.IntRange(1, 5).Draw(rt, "nOpts")
		opts := make([]resourceSeries, nOpts)
		firstValidIdx := -1
		for i := range nOpts {
			hasVal := rapid.Bool().Draw(rt, fmt.Sprintf("optValid_%d", i))
			pt := core.ResourceSample{Utc: "2026-12-20T12:00:00Z", Value: ptr(math.NaN())}
			if hasVal {
				pt.Value = ptr(42.5)
				if firstValidIdx < 0 {
					firstValidIdx = i
				}
			}
			opts[i] = resourceSeries{
				id:     fmt.Sprintf("opt-%d", i),
				source: core.ResourceSource{Metric: "temperature", Name: fmt.Sprintf("s%d", i), Unit: "celsius"},
				points: []core.ResourceSample{pt},
			}
		}
		chosen, chosenData := defaultResourceSeries(opts, style.RGB(0, 0, 0))
		if firstValidIdx >= 0 {
			if chosen.id != opts[firstValidIdx].id || !chartHasValues(chosenData) {
				rt.Fatalf("defaultResourceSeries picked %q want first valid %q", chosen.id, opts[firstValidIdx].id)
			}
		} else if chosen.id != opts[0].id {
			rt.Fatalf("defaultResourceSeries with no valid series picked %q want options[0]=%q", chosen.id, opts[0].id)
		}

		// 3. INF-SUI2-90a46a11-10: formatResourceSample precision, non-finite guard, no "-0.00", unit scaling.
		unit := rapid.SampledFrom(units).Draw(rt, "fmtUnit")
		vMode := rapid.IntRange(0, 5).Draw(rt, "vMode")
		var sVal *float64
		var sMiss *string
		switch vMode {
		case 0:
			sVal = nil
		case 1:
			sVal = ptr(math.NaN())
		case 2:
			sVal = ptr(math.Inf(1))
		case 3:
			sVal = ptr(-0.001) // must NOT render "-0.00"
		case 4:
			sVal = ptr(float64(rapid.IntRange(0, 10000).Draw(rt, "posV")))
		case 5:
			sVal = ptr(float64(rapid.IntRange(1, 32).Draw(rt, "gibV")) * 1073741824.0)
		}
		if rapid.Bool().Draw(rt, "fmtMiss") {
			sMiss = ptr("sensor_unavailable")
		}
		sample := core.ResourceSample{Utc: "2026-12-20T12:00:00Z", Source: core.ResourceSource{Unit: unit}, Value: sVal, MissingReason: sMiss}

		// 4. INF-SUI1-6406ca1a-79: emptyGPUReasonLabel AMD precedence.
		gpuReason := rapid.SampledFrom([]string{"", "nvidia_smi_not_found", "driver_too_old"}).Draw(rt, "gpuReason")
		amdReason := rapid.SampledFrom([]string{"", "no_amd_devices", "unsupported_platform", "drm_sysfs_unavailable", "rocm_smi_failed"}).Draw(rt, "amdReason")
		gpuObj := deviceObject{
			"reason":         gpuReason,
			"vendor_reasons": map[string]any{"amd": amdReason},
		}

		var visMetrics []resourceMetric
		var fmtVal, fmtUnit, missingStr, gpuLbl, unsupLbl, amdLbl string
		fn = func() {
			visMetrics = visibleResourceMetrics(validSeries)
			fmtVal, fmtUnit = formatResourceSample(sample)
			_ = formatResourceDetail(sample)
			missingStr = tr("common.missing")
			gpuLbl = emptyGPUReasonLabel(gpuObj)
			unsupLbl = tr("device.label.unsupported_gpu")
			amdLbl = deviceLabelFor(amdReason)
		}
		bumpTestTester(tt)
		tt.Frame()

		if len(validSeries) == 0 && len(visMetrics) != 0 {
			rt.Fatalf("visibleResourceMetrics non-empty when zero valid series: %+v", visMetrics)
		}
		switch unit {
		case "bytes":
			if fmtUnit != "GiB" {
				rt.Fatalf("unit bytes mapped to %q want GiB", fmtUnit)
			}
		case "celsius":
			if fmtUnit != "°C" {
				rt.Fatalf("unit celsius mapped to %q want °C", fmtUnit)
			}
		}
		if !finite(sVal) || sMiss != nil {
			if fmtVal != missingStr || strings.Contains(fmtVal, "NaN") || strings.Contains(fmtVal, "Inf") {
				rt.Fatalf("non-finite/missing formatted as %q want %q", fmtVal, missingStr)
			}
		} else {
			if fmtVal == "-0.00" || strings.Contains(fmtVal, "NaN") || strings.Contains(fmtVal, "Inf") {
				rt.Fatalf("invalid formatted value %q", fmtVal)
			}
			parts := strings.Split(fmtVal, ".")
			if len(parts) != 2 || len(parts[1]) != 2 {
				rt.Fatalf("formatted value %q does not have exactly 2 decimal places", fmtVal)
			}
		}

		// GPU reason check.
		if gpuReason == "" && gpuLbl != "" {
			rt.Fatalf("empty GPU reason returned %q", gpuLbl)
		}
		if gpuReason == "nvidia_smi_not_found" {
			if amdReason == "rocm_smi_failed" {
				if gpuLbl != amdLbl {
					rt.Fatalf("AMD probe error masked: got %q want %q", gpuLbl, amdLbl)
				}
			} else if gpuLbl != unsupLbl {
				rt.Fatalf("expected unsupported_gpu fallback %q, got %q", unsupLbl, gpuLbl)
			}
		}
	})
}
