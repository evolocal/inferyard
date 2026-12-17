package catalog

import (
	"math"
	"regexp"
	"strings"
	"time"
)

var categoryScoreKeyRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

func extractMatrixTrial(
	trial map[string]any,
	meta reportImportMeta,
	artifactID string,
) (*extractedEvidenceRecord, *EvidenceRejection) {
	tid := firstTrimmedStr(artifactID, trial["model"])
	status := asString(trial["status"])
	if status != "done" || trial["below_speed_floor"] == true {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "status=" + status}
	}
	speedVal, speedMetric := extractEvidenceSpeed(trial)
	passed, total, speed, ok := validEvidenceMetrics(trial["passed"], trial["total"], speedVal)
	if !ok {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "incomplete_metrics_unranked"}
	}
	runView, inputsDoc := trialCompanionContext(trial, meta)
	engine, backend, suite, bundleVer, scorerVer := resolveTrialEngineAndBackend(trial, runView, inputsDoc, meta)
	if engine == "" {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "unknown_engine"}
	}
	if backend == "" {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "missing_backend"}
	}
	if suite == "" {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "unsupported_suite"}
	}
	reasoningMode := normalizeReasoningMode(
		asMap(asMap(inputsDoc["config"])["generation"])["reasoning_mode"],
		trial["reasoning_mode"],
		meta.reasoningMode,
	)
	sourceRunID := meta.runID
	if sourceRunID == "" {
		sourceRunID = "matrix-import"
	}
	fields := map[string]any{
		"engine":         engine,
		"backends":       []string{backend},
		"suite":          suite,
		"bundle_version": bundleVer,
		"scorer_version": scorerVer,
		"speed_metric":   speedMetric,
		"peak_mem_bytes": pyOrOptInt64(optInt64(trial["peak_rss_bytes"]), optInt64(trial["peak_mem_bytes"])),
		"hardware_label": firstTrimmedStr(trial["hardware_label"], meta.hwLabel),
		"source_run_id":  sourceRunID,
	}
	rvDash := asMap(runView["dashboard"])
	addCodingScore(fields, rvDash)
	addCategoryScores(fields, rvDash)
	rvTP, rvLat := asMap(rvDash["throughput"]), asMap(rvDash["latency"])
	addReportMetricFields(fields, reportMetricCandidates{
		gpuBytes:    []any{trial["peak_gpu_mem_bytes"], rvDash["sampled_peak_gpu_memory_bytes"]},
		decodeTPS:   []any{trial["decode_tokens_per_second"], trial["decode_tps"], rvTP["decode_tokens_per_second"]},
		outputTPS:   []any{trial["output_tokens_per_second"], trial["output_tps"], rvTP["output_tokens_per_second"]},
		latencyP50:  []any{trial["latency_p50_ms"], rvLat["p50"]},
		latencyP95:  []any{trial["latency_p95_ms"], rvLat["p95"]},
		contextSize: []any{trial["context_size"], runView["context_size"]},
	})
	if reasoningMode != "" {
		fields["reasoning_mode"] = reasoningMode
	}
	rec := buildEvidenceRecord(tid, passed, total, speed, fields, meta.nowFn())
	return &rec, nil
}

func extractMatrixTrials(
	report map[string]any,
	baseDir string,
	artifactID string,
	nowFn func() time.Time,
) ([]extractedEvidenceRecord, []EvidenceRejection) {
	meta := reportImportMeta{
		suite:         firstTrimmedStr(report["suite"]),
		reasoningMode: normalizeReasoningMode(report["reasoning_mode"], readPlanReasoningMode(baseDir)),
		bundleVersion: firstTrimmedStr(report["bundle_version"]),
		scorerVersion: firstTrimmedStr(report["scorer_version"]),
		runID:         asString(report["run_id"]),
		hwLabel:       asString(report["node"]),
		baseDir:       baseDir,
		companionRuns: loadCompanionStudioRuns(report, baseDir),
		nowFn:         nowFn,
	}
	var accepted []extractedEvidenceRecord
	var rejected []EvidenceRejection
	for _, trial := range mapSlice(report["trials"]) {
		okRec, rej := extractMatrixTrial(trial, meta, artifactID)
		if okRec != nil {
			accepted = append(accepted, *okRec)
		} else if rej != nil {
			rejected = append(rejected, *rej)
		}
	}
	return accepted, rejected
}

func extractStudioRun(
	run map[string]any,
	baseDir string,
	artifactID string,
	nowFn func() time.Time,
) (*extractedEvidenceRecord, *EvidenceRejection) {
	tid := firstTrimmedStr(artifactID, run["model"])
	dashboard := asMap(run["dashboard"])
	quality := asMap(dashboard["quality"])
	if quality["complete"] == false {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "incomplete_metrics_unranked"}
	}
	speedVal, speedMetric := extractEvidenceSpeed(asMap(dashboard["throughput"]))
	passed, total, speed, ok := validEvidenceMetrics(quality["numerator"], quality["denominator"], speedVal)
	if !ok {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "incomplete_metrics_unranked"}
	}
	profile := asMap(run["profile"])
	engObj := asMap(profile["engine"])
	engine := normalizeEvidenceEngine(engObj["family"], engObj["adapter"])
	if engine == "" {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "unknown_engine"}
	}
	backend := resolveEvidenceBackend(engObj["backend"], engine)
	if backend == "" {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "missing_backend"}
	}
	facets, source := asMap(run["facets"]), asMap(run["source"])
	suite, labelVer := EvidenceSuiteVersion(firstTrimmedStr(facets["bundle_label"]))
	if suite == "" {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "unsupported_suite"}
	}
	bundleVer := firstTrimmedStr(facets["bundle_version"], labelVer, defaultBundleVersion(suite))
	scorerVer := firstTrimmedStr(
		facets["scorer_version"],
		readRunScorerVersion(source["path"], baseDir),
		defaultEvidenceScorerVersion,
	)
	machine := asMap(profile["machine"])
	inputsDoc := readRunInputsMeta(source["path"], baseDir)
	reasoningMode := normalizeReasoningMode(
		asMap(asMap(inputsDoc["config"])["generation"])["reasoning_mode"],
		facets["reasoning_mode"],
	)
	fields := map[string]any{
		"engine":         engine,
		"backends":       []string{backend},
		"suite":          suite,
		"bundle_version": bundleVer,
		"scorer_version": scorerVer,
		"speed_metric":   speedMetric,
		"peak_mem_bytes": optInt64Value(dashboard["sampled_peak_rss_bytes"]),
		"hardware_label": firstTrimmedStr(profile["title"], machine["cpu"]),
		"source_run_id":  firstTrimmedStrDefault("studio-import", source["run_id"]),
	}
	addStudioRunReportMetrics(fields, run, dashboard, inputsDoc)
	addCodingScore(fields, dashboard)
	addCategoryScores(fields, dashboard)
	if reasoningMode != "" {
		fields["reasoning_mode"] = reasoningMode
	}
	rec := buildEvidenceRecord(tid, passed, total, speed, fields, nowFn())
	return &rec, nil
}

func extractStudioRuns(
	report map[string]any,
	baseDir string,
	artifactID string,
	nowFn func() time.Time,
) ([]extractedEvidenceRecord, []EvidenceRejection) {
	runs := mapSlice(report["runs"])
	if len(runs) == 0 {
		return nil, []EvidenceRejection{{
			ArtifactID: firstTrimmedStrDefault("<unknown>", artifactID),
			Reason:     "unrecognized_report_format",
		}}
	}
	var accepted []extractedEvidenceRecord
	var rejected []EvidenceRejection
	useExplicit := ""
	if len(runs) == 1 {
		useExplicit = artifactID
	}
	for _, run := range runs {
		okRec, rej := extractStudioRun(run, baseDir, useExplicit, nowFn)
		if okRec != nil {
			accepted = append(accepted, *okRec)
		} else if rej != nil {
			rejected = append(rejected, *rej)
		}
	}
	return accepted, rejected
}

func extractTrialsFromReport(
	report map[string]any,
	baseDir string,
	artifactID string,
	nowFn func() time.Time,
) ([]extractedEvidenceRecord, []EvidenceRejection) {
	if _, ok := report["trials"].([]any); ok {
		return extractMatrixTrials(report, baseDir, artifactID, nowFn)
	}
	if _, ok := report["runs"].([]any); ok {
		return extractStudioRuns(report, baseDir, artifactID, nowFn)
	}
	return nil, []EvidenceRejection{{
		ArtifactID: firstTrimmedStrDefault("<unknown>", artifactID),
		Reason:     "unrecognized_report_format",
	}}
}

func optInt64Value(v any) any {
	if p := optInt64(v); p != nil {
		return *p
	}
	return nil
}

func addStudioRunReportMetrics(fields, run, dashboard, inputsDoc map[string]any) {
	throughput, latency := asMap(dashboard["throughput"]), asMap(dashboard["latency"])
	addReportMetricFields(fields, reportMetricCandidates{
		gpuBytes:    []any{dashboard["sampled_peak_gpu_memory_bytes"]},
		decodeTPS:   []any{throughput["decode_tokens_per_second"]},
		outputTPS:   []any{throughput["output_tokens_per_second"]},
		latencyP50:  []any{latency["p50"]},
		latencyP95:  []any{latency["p95"]},
		contextSize: []any{run["context_size"], asMap(asMap(inputsDoc["config"])["conditions"])["context_size"]},
	})
}

func addCodingScore(fields, dashboard map[string]any) {
	for _, category := range mapSlice(dashboard["categories"]) {
		if category["id"] != "coding" {
			continue
		}
		rate := asMap(category["rate"])
		passed, total := optInt64(rate["numerator"]), optInt64(rate["denominator"])
		if passed != nil && total != nil && *total > 0 && *passed >= 0 && *passed <= *total {
			fields["coding_passed"], fields["coding_total"] = *passed, *total
		}
	}
}

func addCategoryScores(fields, dashboard map[string]any) {
	scores := map[string]CategoryScore{}
	for _, category := range mapSlice(dashboard["categories"]) {
		id := strings.TrimSpace(asString(category["id"]))
		if !categoryScoreKeyRE.MatchString(id) {
			continue
		}
		rate := asMap(category["rate"])
		passed, total := optInt64(rate["numerator"]), optInt64(rate["denominator"])
		if passed == nil || total == nil || *passed < 0 || *total < 1 || *total > 100000 || *passed > *total {
			continue
		}
		if _, exists := scores[id]; !exists && len(scores) >= 16 {
			continue
		}
		scores[id] = CategoryScore{
			Passed:   int(*passed),
			Total:    int(*total),
			PassRate: math.Round(float64(*passed)/float64(*total)*10000) / 10000,
		}
	}
	if len(scores) > 0 {
		fields["category_scores"] = scores
	}
}
