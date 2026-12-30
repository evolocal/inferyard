package pages

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
	"pgregory.net/rapid"
)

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
		perm := rapid.Permutation(a).Draw(rt, "permA")
		if countCaseOutcomes(perm) != oa {
			rt.Fatalf("countCaseOutcomes not permutation-invariant")
		}
		combined := append(slices.Clone(a), b...)
		oc := countCaseOutcomes(combined)
		if oc.pass != oa.pass+ob.pass || oc.fail != oa.fail+ob.fail || oc.execFail != oa.execFail+ob.execFail {
			rt.Fatalf("countCaseOutcomes not additive: %+v + %+v != %+v", oa, ob, oc)
		}
	})
}

func TestPropReportRowMetricAggregationAndMixedBackendSubrowDedup(t *testing.T) {
	engines := []string{"", "llama-server", "mlx-lm", "vllm"}
	backends := []string{"", "metal", "cuda", "cpu"}
	layout := reportTableLayout{padX: 12, colGap: 8, engineW: 140, passW: 120, throughputW: 120, memoryW: 100, actionsW: 60}

	rapid.Check(t, func(rt *rapid.T) {
		nRuns := rapid.IntRange(1, 5).Draw(rt, "nRuns")
		runs := make([]core.ReportListRun, nRuns)
		distinctEngines := map[string]bool{}
		distinctBackends := map[string]bool{}
		wantBestPass := -1.0
		wantBestRate := ""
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
			sc := inferyard.StudioCounts{Numerator: ptr(int64(num)), Denominator: ptr(int64(den))}
			ratio := float64(num) / float64(den)
			if ratio > wantBestPass {
				wantBestPass = ratio
				wantBestRate = reportRate(sc)
			}
			spd := float64(rapid.IntRange(5, 200).Draw(rt, fmt.Sprintf("spd_%d", i)))
			rss := float64(rapid.IntRange(1, 64).Draw(rt, fmt.Sprintf("rss_%d", i))) * (1 << 30)
			if rss > wantMaxRSS {
				wantMaxRSS = rss
			}
			runs[i] = core.ReportListRun{
				Model:        "Qwen3-8B",
				Engine:       eng,
				Backend:      back,
				DecodeTPS:    ptr(spd),
				OutputTPS:    ptr(spd),
				PeakRSSBytes: ptr(rss),
				Quality:      core.ReportQuality{StudioCounts: sc, Complete: true},
			}
		}

		rep := core.UnifiedReportSummary{
			ReportRef:     "rep-agg",
			ReportSummary: core.ReportSummary{ReportId: "rep-agg", RunSummaries: runs},
		}
		s := readyState("reports")
		var wantEnginesText, wantPassText string
		tt := renderThemed(func() {
			if len(distinctEngines) > 1 {
				wantEnginesText = trf("reports.list.engines_count", "count", len(distinctEngines))
			}
			wantPassText = pick(nRuns > 1, trf("reports.list.best_inline", "value", wantBestRate), wantBestRate)
			s.renderUnifiedReportRow(rep, false, "", layout)
		}, 980, 240)
		defer tt.Close()
		settleFrames(tt)

		texts := tt.Texts()
		if len(distinctEngines) > 1 && !slices.Contains(texts, wantEnginesText) {
			rt.Fatalf("multi-engine row missing %q in %v", wantEnginesText, texts)
		}
		if !slices.Contains(texts, wantPassText) {
			rt.Fatalf("row missing pass text %q in %v", wantPassText, texts)
		}
		wantMem := fmt.Sprintf("%.2f GiB", wantMaxRSS/(1<<30))
		if !slices.Contains(texts, wantMem) {
			rt.Fatalf("row missing max RSS %q in %v", wantMem, texts)
		}
		if len(distinctBackends) == 1 {
			for b := range distinctBackends {
				lbl := core.ComputeBackendLabel(b)
				if !hasTextContaining(tt, lbl) {
					rt.Fatalf("single-backend row missing backend %q in %v", lbl, texts)
				}
			}
		}

		multiBackend := rapid.Bool().Draw(rt, "multiBackend")
		subRuns := []core.ReportListRun{
			{Model: "M1", Engine: "", Backend: "cuda", ContextSize: ptr(int64(8192))},
			{Model: "M2", Engine: "mlx-lm", Backend: pick(multiBackend, "metal", "cuda"), ContextSize: ptr(int64(8192))},
		}
		subRep := core.ReportSummary{ReportId: "rep-sub", RunSummaries: subRuns}
		subTT := renderThemed(func() {
			s.renderReportExpandedSubRows("sub-row", "rep-sub", subRep, true, true, layout)
		}, 980, 320)
		defer subTT.Close()
		settleFrames(subTT)

		cudaLabel := core.ComputeBackendLabel("cuda")
		combinedMeta := cudaLabel + " · 8K"
		if multiBackend {
			if slices.Contains(subTT.Texts(), combinedMeta) {
				rt.Fatalf("multiBackend sub-row duplicated backend %q in engMeta (%v)", cudaLabel, subTT.Texts())
			}
			if !slices.Contains(subTT.Texts(), cudaLabel) || !slices.Contains(subTT.Texts(), "8K") {
				rt.Fatalf("multiBackend sub-row missing badge %q or ctx 8K in %v", cudaLabel, subTT.Texts())
			}
		} else {
			if !slices.Contains(subTT.Texts(), combinedMeta) {
				rt.Fatalf("single-backend sub-row missing %q in %v", combinedMeta, subTT.Texts())
			}
		}
	})
}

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
		if again := s.effectiveLiveTask(got); again.State != got.State {
			rt.Fatalf("effectiveLiveTask not idempotent: %q -> %q", got.State, again.State)
		}
	})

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

func TestPropResourceSeriesFilteringSelectionFormattingAndGPUReason(t *testing.T) {
	metrics := []string{"system_mem_available", "service_rss", "service_cpu_percent", "service_gpu_memory", "temperature"}
	units := []string{"bytes", "celsius", "%", "", "W"}

	rapid.Check(t, func(rt *rapid.T) {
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

		validSeries, _ := collectResourceSeries(samples)
		for _, sr := range validSeries {
			anyFinite := slices.ContainsFunc(sr.Points, func(p core.ResourceSample) bool {
				return finite(p.Value) && p.MissingReason == nil
			})
			if !anyFinite {
				rt.Fatalf("collectResourceSeries returned series %q with zero valid finite points", sr.ID)
			}
		}

		nOpts := rapid.IntRange(1, 4).Draw(rt, "nOpts")
		var tempSamples []core.ResourceSample
		firstValidName := ""
		for i := range nOpts {
			hasVal := rapid.Bool().Draw(rt, fmt.Sprintf("optValid_%d", i))
			srcName := fmt.Sprintf("sensor-%d", i)
			pt := core.ResourceSample{
				Seq:    int64(i + 1),
				Utc:    "2026-12-20T12:00:00Z",
				Source: core.ResourceSource{Metric: "temperature", Name: srcName, Unit: "celsius"},
				Value:  ptr(math.NaN()),
			}
			if hasVal {
				pt.Value = ptr(42.5)
				if firstValidName == "" {
					firstValidName = srcName
				}
			}
			tempSamples = append(tempSamples, pt)
		}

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
			sVal = ptr(-0.001)
		case 4:
			sVal = ptr(float64(rapid.IntRange(0, 10000).Draw(rt, "posV")))
		case 5:
			sVal = ptr(float64(rapid.IntRange(1, 32).Draw(rt, "gibV")) * 1073741824.0)
		}
		if rapid.Bool().Draw(rt, "fmtMiss") {
			sMiss = ptr("sensor_unavailable")
		}
		sample := core.ResourceSample{Utc: "2026-12-20T12:00:00Z", Source: core.ResourceSource{Unit: unit}, Value: sVal, MissingReason: sMiss}

		gpuReason := rapid.SampledFrom([]string{"", "nvidia_smi_not_found", "driver_too_old"}).Draw(rt, "gpuReason")
		amdReason := rapid.SampledFrom([]string{"", "no_amd_devices", "unsupported_platform", "drm_sysfs_unavailable", "rocm_smi_failed"}).Draw(rt, "amdReason")
		gpuObj := deviceObject{
			"reason":         gpuReason,
			"vendor_reasons": map[string]any{"amd": amdReason},
		}

		s := readyState("benchmarks")
		var fmtVal, fmtUnit, missingStr, noValidStr, gpuLbl, unsupLbl, amdLbl string
		tt := renderThemed(func() {
			s.resourceViewForTask(core.RunTask{TaskId: "t-res", State: "done"}, samples)
			fmtVal, fmtUnit = formatResourceSample(sample)
			_ = formatSampleValUnit(sample)
			missingStr = tr("common.missing")
			noValidStr = tr("chart.resource.no_valid_samples")
			gpuLbl = emptyGPUReasonLabel(gpuObj)
			unsupLbl = tr("device.label.unsupported_gpu")
			amdLbl = deviceLabelFor(amdReason)
		}, 720, 480)
		defer tt.Close()
		settleFrames(tt)

		if len(validSeries) == 0 && !slices.Contains(tt.Texts(), noValidStr) {
			rt.Fatalf("zero valid series did not show %q in %v", noValidStr, tt.Texts())
		}

		tempTT := renderThemed(func() {
			s.resourceViewForTask(core.RunTask{TaskId: "t-temp", State: "done"}, tempSamples)
		}, 720, 480)
		defer tempTT.Close()
		settleFrames(tempTT)
		if firstValidName != "" {
			if !slices.Contains(tempTT.Texts(), firstValidName) {
				rt.Fatalf("temperature chart did not select first valid sensor %q in %v", firstValidName, tempTT.Texts())
			}
			lineData := resourceLineData(resourceSeries{
				ID:     firstValidName,
				Source: core.ResourceSource{Metric: "temperature", Name: firstValidName, Unit: "celsius"},
				Points: []core.ResourceSample{{Utc: "2026-12-20T12:00:00Z", Value: ptr(42.5)}},
			}, style.RGB(0, 0, 0))
			if len(lineData.Series) != 1 || len(lineData.Series[0].Values) != 1 || math.IsNaN(lineData.Series[0].Values[0]) {
				rt.Fatalf("resourceLineData dropped valid point: %+v", lineData)
			}
		} else if !slices.Contains(tempTT.Texts(), noValidStr) {
			rt.Fatalf("all-NaN temperature samples did not show empty state %q in %v", noValidStr, tempTT.Texts())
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
