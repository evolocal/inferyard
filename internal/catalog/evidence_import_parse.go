package catalog

import (
	"bufio"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"inferyard/internal/evidence"
)

var categoryScoreKeyRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

type reportImportMeta struct {
	suite, reasoningMode, bundleVersion, scorerVersion, runID, hwLabel, baseDir string
	companionRuns                                                               map[string]map[string]any
	nowFn                                                                       func() time.Time
}

func resolveCompanionPath(raw any, baseDir string) string {
	text := firstTrimmedStr(raw)
	if text == "" {
		return ""
	}
	cand := text
	if !filepath.IsAbs(cand) {
		cand = evidence.JoinRaw(baseDir, cand)
	}
	if _, err := os.Stat(cand); err == nil {
		return cand
	}
	return ""
}

func loadCompanionStudioRuns(report map[string]any, baseDir string) map[string]map[string]any {
	studioPath := resolveCompanionPath(report["studio_report"], baseDir)
	if !isRegularFile(studioPath) {
		studioPath = filepath.Join(baseDir, "report", "studio.json")
	}
	doc := readJSONObjectFile(studioPath)
	indexed := map[string]map[string]any{}
	for _, run := range mapSlice(doc["runs"]) {
		srcPath := firstTrimmedStr(asMap(run["source"])["path"])
		if srcPath == "" {
			continue
		}
		indexed[srcPath] = run
		if resolved, err := evidence.ResolvePath(srcPath); err == nil && resolved != "" {
			indexed[resolved] = run
		}
	}
	return indexed
}

func readRunInputsMeta(runPathRaw any, baseDir string) map[string]any {
	runPath := resolveCompanionPath(runPathRaw, baseDir)
	if runPath == "" {
		return nil
	}
	if info, err := os.Stat(runPath); err == nil && info.IsDir() {
		runPath = filepath.Join(runPath, "inputs.json")
	}
	doc := readJSONObjectFile(runPath)
	if doc == nil {
		return nil
	}
	documents := asMap(doc["documents"])
	cfg := asMap(asMap(documents["config"])["payload"])
	if len(cfg) == 0 {
		cfg = asMap(doc["config"])
	}
	bnd := asMap(asMap(documents["bundle"])["payload"])
	if len(bnd) == 0 {
		bnd = asMap(doc["bundle"])
	}
	return map[string]any{"config": cfg, "bundle": bnd}
}

func readRunScorerVersion(runPathRaw any, baseDir string) string {
	runDir := resolveCompanionPath(runPathRaw, baseDir)
	if info, err := os.Stat(runDir); runDir == "" || err != nil || !info.IsDir() {
		return ""
	}
	rc, _, err := evidence.OpenLog(runDir, "events.jsonl")
	if err != nil {
		return ""
	}
	defer rc.Close()
	reader := bufio.NewReader(rc)
	for {
		line, rErr := reader.ReadString('\n')
		if strings.Contains(line, `"request_scored"`) {
			row, pErr := decodeJSONObjectUseNumber([]byte(line))
			if pErr != nil {
				return ""
			}
			if asString(row["event_type"]) == "request_scored" {
				if ver := firstTrimmedStr(asMap(row["data"])["scorer_version"]); ver != "" {
					return ver
				}
			}
		}
		if rErr == io.EOF || rErr != nil {
			return ""
		}
	}
}

func firstTruthy(values ...any) any {
	for _, v := range values {
		switch x := v.(type) {
		case nil:
		case bool:
			if x {
				return v
			}
		case string:
			if x != "" {
				return v
			}
		default:
			return v
		}
	}
	return nil
}

func buildEvidenceRecord(artifactID string, passed, total int64, speed float64, fields map[string]any, now time.Time) extractedEvidenceRecord {
	fields["passed"] = passed
	fields["total"] = total
	fields["pass_rate"] = math.RoundToEven((float64(passed)/float64(total))*10000) / 10000
	fields["speed_tps"] = round2(speed)
	fields["measured_at"] = now.UTC().Format("2006-01-02T15:04:05.999999+00:00")
	return extractedEvidenceRecord{artifactID: artifactID, entry: fields}
}

func addDashboardScores(fields, dashboard map[string]any) {
	scores := map[string]CategoryScore{}
	for _, category := range mapSlice(dashboard["categories"]) {
		id := strings.TrimSpace(asString(category["id"]))
		rate := asMap(category["rate"])
		passed, total := optInt64(rate["numerator"]), optInt64(rate["denominator"])
		if passed == nil || total == nil || *passed < 0 || *total < 1 || *passed > *total {
			continue
		}
		if id == "coding" {
			fields["coding_passed"], fields["coding_total"] = *passed, *total
		}
		if categoryScoreKeyRE.MatchString(id) && *total <= 100000 {
			if _, exists := scores[id]; exists || len(scores) < 16 {
				scores[id] = CategoryScore{
					Passed:   int(*passed),
					Total:    int(*total),
					PassRate: math.Round(float64(*passed)/float64(*total)*10000) / 10000,
				}
			}
		}
	}
	if len(scores) > 0 {
		fields["category_scores"] = scores
	}
}

func extractMatrixTrial(trial map[string]any, meta reportImportMeta, artifactID string) (*extractedEvidenceRecord, *EvidenceRejection) {
	tid := firstTrimmedStr(artifactID, trial["model"])
	if status := asString(trial["status"]); status != "done" || trial["below_speed_floor"] == true {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "status=" + status}
	}
	speedVal, speedMetric := extractEvidenceSpeed(trial)
	passed, total := optInt64(trial["passed"]), optInt64(trial["total"])
	if passed == nil || total == nil || *total <= 0 || speedVal == nil {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "incomplete_metrics_unranked"}
	}
	runPath := firstTrimmedStr(trial["run_path"])
	runView := meta.companionRuns[runPath]
	if len(runView) == 0 && runPath != "" {
		if resolved := resolveCompanionPath(runPath, meta.baseDir); resolved != "" {
			if abs, err := evidence.ResolvePath(resolved); err == nil {
				runView = meta.companionRuns[abs]
			}
		}
	}
	var inputsDoc map[string]any
	if len(runView) == 0 || meta.reasoningMode == "" {
		inputsDoc = readRunInputsMeta(trial["run_path"], meta.baseDir)
	}
	rvEng, inEng := asMap(asMap(runView["profile"])["engine"]), asMap(asMap(inputsDoc["config"])["engine"])
	engine := normalizeEvidenceEngine(trial["engine_family"], rvEng["family"], rvEng["adapter"], inEng["family"], inEng["adapter"], trial["engine"])
	if engine == "" {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "unknown_engine"}
	}
	backend := resolveEvidenceBackend(firstTruthy(trial["backend"], rvEng["backend"], inEng["backend"]), engine)
	if backend == "" {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "missing_backend"}
	}
	facets, inBnd := asMap(runView["facets"]), asMap(inputsDoc["bundle"])
	suite, labelVer := EvidenceSuiteVersion(firstTrimmedStr(firstTruthy(facets["bundle_label"], inBnd["bundle_id"], trial["suite"], meta.suite)))
	if suite == "" {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "unsupported_suite"}
	}
	var peakMem any
	if a := optInt64(trial["peak_rss_bytes"]); a != nil && *a != 0 {
		peakMem = *a
	} else if b := optInt64(trial["peak_mem_bytes"]); b != nil {
		peakMem = *b
	}
	fields := map[string]any{
		"engine": engine, "backends": []string{backend}, "suite": suite,
		"bundle_version": firstTrimmedStr(trial["bundle_version"], inBnd["version"], labelVer, meta.bundleVersion, defaultBundleVersion(suite)),
		"scorer_version": firstTrimmedStr(trial["scorer_version"], facets["scorer_version"], readRunScorerVersion(trial["run_path"], meta.baseDir), meta.scorerVersion, defaultEvidenceScorerVersion),
		"speed_metric":   speedMetric, "peak_mem_bytes": peakMem,
		"hardware_label": firstTrimmedStr(trial["hardware_label"], meta.hwLabel),
		"source_run_id":  firstNonEmpty(meta.runID, "matrix-import"),
	}
	rvDash := asMap(runView["dashboard"])
	addDashboardScores(fields, rvDash)
	rvTP, rvLat := asMap(rvDash["throughput"]), asMap(rvDash["latency"])
	addReportMetricFields(fields, reportMetricCandidates{
		gpuBytes:    []any{trial["peak_gpu_mem_bytes"], rvDash["sampled_peak_gpu_memory_bytes"]},
		decodeTPS:   []any{trial["decode_tokens_per_second"], trial["decode_tps"], rvTP["decode_tokens_per_second"]},
		outputTPS:   []any{trial["output_tokens_per_second"], trial["output_tps"], rvTP["output_tokens_per_second"]},
		latencyP50:  []any{trial["latency_p50_ms"], rvLat["p50"]},
		latencyP95:  []any{trial["latency_p95_ms"], rvLat["p95"]},
		contextSize: []any{trial["context_size"], runView["context_size"]},
	})
	if mode := normalizeReasoningMode(asMap(asMap(inputsDoc["config"])["generation"])["reasoning_mode"], trial["reasoning_mode"], meta.reasoningMode); mode != "" {
		fields["reasoning_mode"] = mode
	}
	rec := buildEvidenceRecord(tid, *passed, *total, *speedVal, fields, meta.nowFn())
	return &rec, nil
}

func extractStudioRun(run map[string]any, baseDir, artifactID string, nowFn func() time.Time) (*extractedEvidenceRecord, *EvidenceRejection) {
	tid := firstTrimmedStr(artifactID, run["model"])
	dashboard := asMap(run["dashboard"])
	quality := asMap(dashboard["quality"])
	speedVal, speedMetric := extractEvidenceSpeed(asMap(dashboard["throughput"]))
	passed, total := optInt64(quality["numerator"]), optInt64(quality["denominator"])
	if quality["complete"] == false || passed == nil || total == nil || *total <= 0 || speedVal == nil {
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
	inputsDoc := readRunInputsMeta(source["path"], baseDir)
	var peakMem any
	if p := optInt64(dashboard["sampled_peak_rss_bytes"]); p != nil {
		peakMem = *p
	}
	fields := map[string]any{
		"engine": engine, "backends": []string{backend}, "suite": suite,
		"bundle_version": firstTrimmedStr(facets["bundle_version"], labelVer, defaultBundleVersion(suite)),
		"scorer_version": firstTrimmedStr(facets["scorer_version"], readRunScorerVersion(source["path"], baseDir), defaultEvidenceScorerVersion),
		"speed_metric":   speedMetric, "peak_mem_bytes": peakMem,
		"hardware_label": firstTrimmedStr(profile["title"], asMap(profile["machine"])["cpu"]),
		"source_run_id":  firstNonEmpty(firstTrimmedStr(source["run_id"]), "studio-import"),
	}
	tp, lat := asMap(dashboard["throughput"]), asMap(dashboard["latency"])
	addReportMetricFields(fields, reportMetricCandidates{
		gpuBytes:    []any{dashboard["sampled_peak_gpu_memory_bytes"]},
		decodeTPS:   []any{tp["decode_tokens_per_second"]},
		outputTPS:   []any{tp["output_tokens_per_second"]},
		latencyP50:  []any{lat["p50"]},
		latencyP95:  []any{lat["p95"]},
		contextSize: []any{run["context_size"], asMap(asMap(inputsDoc["config"])["conditions"])["context_size"]},
	})
	addDashboardScores(fields, dashboard)
	if mode := normalizeReasoningMode(asMap(asMap(inputsDoc["config"])["generation"])["reasoning_mode"], facets["reasoning_mode"]); mode != "" {
		fields["reasoning_mode"] = mode
	}
	rec := buildEvidenceRecord(tid, *passed, *total, *speedVal, fields, nowFn())
	return &rec, nil
}

func extractTrialsFromReport(report map[string]any, baseDir, artifactID string, nowFn func() time.Time) ([]extractedEvidenceRecord, []EvidenceRejection) {
	var accepted []extractedEvidenceRecord
	var rejected []EvidenceRejection
	if _, ok := report["trials"].([]any); ok {
		planDoc := readJSONObjectFile(filepath.Join(baseDir, "matrix-plan.json"))
		meta := reportImportMeta{
			suite: firstTrimmedStr(report["suite"]),
			reasoningMode: normalizeReasoningMode(report["reasoning_mode"], planDoc["reasoning_mode"]),
			bundleVersion: firstTrimmedStr(report["bundle_version"]), scorerVersion: firstTrimmedStr(report["scorer_version"]),
			runID: asString(report["run_id"]), hwLabel: asString(report["node"]),
			baseDir: baseDir, companionRuns: loadCompanionStudioRuns(report, baseDir), nowFn: nowFn,
		}
		for _, trial := range mapSlice(report["trials"]) {
			if rec, rej := extractMatrixTrial(trial, meta, artifactID); rec != nil {
				accepted = append(accepted, *rec)
			} else if rej != nil {
				rejected = append(rejected, *rej)
			}
		}
		return accepted, rejected
	}
	if runs := mapSlice(report["runs"]); len(runs) > 0 {
		explicit := ""
		if len(runs) == 1 {
			explicit = artifactID
		}
		for _, run := range runs {
			if rec, rej := extractStudioRun(run, baseDir, explicit, nowFn); rec != nil {
				accepted = append(accepted, *rec)
			} else if rej != nil {
				rejected = append(rejected, *rej)
			}
		}
		return accepted, rejected
	}
	return nil, []EvidenceRejection{{ArtifactID: firstNonEmpty(firstTrimmedStr(artifactID), "<unknown>"), Reason: "unrecognized_report_format"}}
}
