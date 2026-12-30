package catalog

import (
	"bufio"
	"cmp"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"inferyard/internal/bundles"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
)

var (
	categoryScoreKeyRE          = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	evidenceReasoningModes      = map[string]string{"off": "off", "on": "on"}
	evidenceBackends            = map[string]string{"metal": "metal", "cuda": "cuda", "hip": "hip", "rocm": "hip", "cpu": "cpu"}
	legacyEvidenceEngineAliases = map[string]string{
		"prism_llama_server_v1": "llama-cpp",
		"llama_cpp_b11146_v1":   "llama-cpp",
		"ik-llama":              "llama-cpp",
		"mlx_lm_v1":             "mlx-lm",
		"vllm_v1":               "vllm",
		"omlx_v1":               "omlx",
	}
)

type ImportEvidenceOptions struct {
	ModelsDir, ArtifactID string
	Now                   func() time.Time
}
type EvidenceRejection struct {
	ArtifactID string `json:"artifact_id"`
	Reason     string `json:"reason"`
}
type ImportEvidenceResult struct {
	Imported    []string            `json:"imported"`
	Rejected    []EvidenceRejection `json:"rejected"`
	EvidenceDir string              `json:"evidence_dir"`
}
type extractedEvidenceRecord struct {
	artifactID string
	entry      map[string]any
}

func EvidenceSuiteVersion(label string) (string, string) {
	base, version, _ := strings.Cut(label, "·")
	return strings.TrimSpace(asString(bundles.CatalogEntry(strings.TrimSpace(base))["name"])), strings.TrimSpace(version)
}
func defaultBundleVersion(suite string) string {
	if _, _, doc, err := bundles.ResolveSpec(suite); err == nil && doc != nil {
		return firstTrimmedStr(doc["version"])
	}
	return ""
}
func normLower(v any) string   { return strings.ToLower(strings.TrimSpace(fmt.Sprint(v))) }
func round2(v float64) float64 { return math.RoundToEven(v*100) / 100 }
func normalizeEvidenceEngine(cands ...any) string {
	for _, raw := range cands {
		if raw == nil {
			continue
		}
		key := normLower(raw)
		if d, ok := engine.Lookup(key); ok {
			if d.ID() == "polystrata" {
				return "strata-poly"
			}
			return d.ID()
		}
		if v := legacyEvidenceEngineAliases[key]; v != "" {
			return v
		}
	}
	return ""
}
func normalizeReasoningMode(cands ...any) string {
	return firstMapped(evidenceReasoningModes, cands...)
}
func firstMapped(table map[string]string, cands ...any) string {
	for _, raw := range cands {
		if raw != nil {
			if v := table[normLower(raw)]; v != "" {
				return v
			}
		}
	}
	return ""
}
func firstTrimmedStr(values ...any) string {
	for _, v := range values {
		if s, ok := v.(string); ok {
			if t := strings.TrimSpace(s); t != "" {
				return t
			}
		}
	}
	return ""
}
func firstTruthy(values ...any) any {
	for _, v := range values {
		if v != nil && v != false && v != "" {
			return v
		}
	}
	return nil
}
func resolveEvidenceBackend(raw any, engineName string) string {
	if b := firstMapped(evidenceBackends, raw); b != "" {
		return b
	}
	if hw, ok := engine.HardwareOf(engineName); ok && hw.AppleSiliconOnly && hw.DefaultBackend != "" {
		return hw.DefaultBackend
	}
	return ""
}

func extractEvidenceSpeed(record map[string]any) (*float64, string) {
	custom := cmp.Or(firstTrimmedStr(record["speed_metric"]), "output_tps")
	for _, c := range [][2]string{
		{"decode_tokens_per_second", "decode_tps"}, {"decode_tps", "decode_tps"},
		{"output_tokens_per_second", "output_tps"}, {"output_tps", "output_tps"},
		{"speed_tps", custom}, {"tokens_per_second", "output_tps"},
	} {
		if f, ok := optFloat64(record[c[0]]); ok && f > 0 {
			if c[1] != "decode_tps" {
				c[1] = "output_tps"
			}
			return &f, c[1]
		}
	}
	return nil, "output_tps"
}

type reportMetricCandidates struct {
	gpuBytes, decodeTPS, outputTPS, latencyP50, latencyP95, contextSize []any
}

func addReportMetricFields(fields map[string]any, c reportMetricCandidates) {
	for _, spec := range []struct {
		key                string
		vals               []any
		posOnly, asIntByte bool
	}{
		{"peak_gpu_mem_bytes", c.gpuBytes, false, true}, {"decode_tps", c.decodeTPS, true, false},
		{"output_tps", c.outputTPS, true, false}, {"latency_p50_ms", c.latencyP50, false, false},
		{"latency_p95_ms", c.latencyP95, false, false},
	} {
		for _, raw := range spec.vals {
			f, ok := optFloat64(raw)
			if !ok || (spec.posOnly && f <= 0) || (!spec.posOnly && f < 0) {
				continue
			}
			if !spec.asIntByte {
				fields[spec.key] = round2(f)
			} else if f < math.MaxInt64 {
				fields[spec.key] = int64(f)
			}
			break
		}
	}
	for _, raw := range c.contextSize {
		if n := optInt64(raw); n != nil && *n >= 1 {
			fields["context_size"] = *n
			break
		}
	}
}

func catalogHasArtifact(catalogDoc map[string]any, artifactID string) bool {
	return slices.ContainsFunc(mapSlice(catalogDoc["models"]), func(fam map[string]any) bool {
		return slices.ContainsFunc(mapSlice(fam["artifacts"]), func(art map[string]any) bool { return asString(art["id"]) == artifactID })
	})
}
func toStringSlice(v any) ([]string, bool) {
	if s, ok := v.([]string); ok {
		return s, true
	}
	raw, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(raw))
	for i, item := range raw {
		if out[i], ok = item.(string); !ok {
			return nil, false
		}
	}
	return out, true
}
func upsertEvidenceEntry(entries []map[string]any, newEntry map[string]any) []map[string]any {
	newBackends, newOK := toStringSlice(newEntry["backends"])
	for i, existing := range entries {
		if exBackends, exOK := toStringSlice(existing["backends"]); exOK && newOK &&
			asString(existing["engine"]) == asString(newEntry["engine"]) && slices.Equal(exBackends, newBackends) &&
			asString(existing["suite"]) == asString(newEntry["suite"]) && asString(existing["reasoning_mode"]) == asString(newEntry["reasoning_mode"]) {
			entries[i] = newEntry
			return entries
		}
	}
	return append(entries, newEntry)
}

func ImportEvidence(reportPath string, opts ImportEvidenceOptions) (ImportEvidenceResult, error) {
	if reportPath == "" {
		return ImportEvidenceResult{}, &evidence.ContractError{Field: "report", Reason: "import-evidence requires --report"}
	}
	modelsDir, err := resolveModelsDir(opts.ModelsDir)
	if err != nil {
		return ImportEvidenceResult{}, err
	}
	reportDoc, err := readAndCheckImportReport(reportPath)
	if err != nil {
		return ImportEvidenceResult{}, err
	}
	catalogDoc, err := readJSONObject(filepath.Join(modelsDir, "catalog.json"))
	if err != nil {
		return ImportEvidenceResult{}, fmt.Errorf("parse catalog.json: %w", err)
	}
	accepted, rejected := extractTrialsFromReport(reportDoc, filepath.Dir(reportPath), opts.ArtifactID, opts.Now)
	evDir := filepath.Join(modelsDir, "evidence")
	if err := os.MkdirAll(evDir, 0o755); err != nil {
		return ImportEvidenceResult{}, err
	}
	evSchema, err := compiledEvidenceSchema()
	if err != nil {
		return ImportEvidenceResult{}, err
	}
	imported := []string{}
	for _, item := range accepted {
		aid := item.artifactID
		if !catalogHasArtifact(catalogDoc, aid) {
			rejected = append(rejected, EvidenceRejection{ArtifactID: aid, Reason: "unknown_artifact_id"})
			continue
		}
		evFile, entries := filepath.Join(evDir, aid+".json"), []map[string]any{}
		if isRegularFile(evFile) {
			existingDoc, err := readJSONObject(evFile)
			if err != nil {
				return ImportEvidenceResult{}, err
			}
			entries = mapSlice(existingDoc["entries"])
		}
		evDoc := map[string]any{"schema_version": 1, "definition": "model-evidence.v1", "artifact_id": aid, "entries": upsertEvidenceEntry(entries, item.entry)}
		if normDoc, err := normalizeJSONValue(evDoc); err != nil || evSchema.Validate(normDoc) != nil {
			rejected = append(rejected, EvidenceRejection{ArtifactID: aid, Reason: "invalid_evidence_schema"})
			continue
		}
		if err := writeJSONAtomic(evFile, evDoc); err != nil {
			return ImportEvidenceResult{}, err
		}
		imported = append(imported, aid)
	}
	return ImportEvidenceResult{Imported: imported, Rejected: rejected, EvidenceDir: evDir}, nil
}

type reportImportMeta struct {
	suite, reasoningMode, bundleVersion, scorerVersion, runID, hwLabel, baseDir string
	companionRuns                                                               map[string]map[string]any
	nowFn                                                                       func() time.Time
}

func resolveCompanionPath(raw any, baseDir string) string {
	cand := firstTrimmedStr(raw)
	if cand == "" {
		return ""
	}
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
	indexed := map[string]map[string]any{}
	for _, run := range mapSlice(readJSONObjectFile(studioPath)["runs"]) {
		if srcPath := firstTrimmedStr(asMap(run["source"])["path"]); srcPath != "" {
			indexed[srcPath] = run
			if resolved, err := evidence.ResolvePath(srcPath); err == nil && resolved != "" {
				indexed[resolved] = run
			}
		}
	}
	return indexed
}
func readRunInputsMeta(runPathRaw any, baseDir string) map[string]any {
	runPath := resolveCompanionPath(runPathRaw, baseDir)
	if info, err := os.Stat(runPath); runPath == "" || err != nil {
		return nil
	} else if info.IsDir() {
		runPath = filepath.Join(runPath, "inputs.json")
	}
	doc := readJSONObjectFile(runPath)
	if doc == nil {
		return nil
	}
	docs := asMap(doc["documents"])
	pick := func(key string) map[string]any {
		if m := asMap(asMap(docs[key])["payload"]); len(m) > 0 {
			return m
		}
		return asMap(doc[key])
	}
	return map[string]any{"config": pick("config"), "bundle": pick("bundle")}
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
	for reader := bufio.NewReader(rc); ; {
		line, rErr := reader.ReadString('\n')
		if strings.Contains(line, `"request_scored"`) {
			row, pErr := decodeJSONObjectUseNumber([]byte(line))
			if pErr != nil {
				return ""
			}
			if ver := firstTrimmedStr(asMap(row["data"])["scorer_version"]); asString(row["event_type"]) == "request_scored" && ver != "" {
				return ver
			}
		}
		if rErr != nil {
			return ""
		}
	}
}

func addDashboardScores(fields, dashboard map[string]any) {
	scores := map[string]CategoryScore{}
	for _, category := range mapSlice(dashboard["categories"]) {
		id, rate := strings.TrimSpace(asString(category["id"])), asMap(category["rate"])
		passed, total := optInt64(rate["numerator"]), optInt64(rate["denominator"])
		if passed == nil || total == nil || *passed < 0 || *total < 1 || *passed > *total {
			continue
		}
		if id == "coding" {
			fields["coding_passed"], fields["coding_total"] = *passed, *total
		}
		if categoryScoreKeyRE.MatchString(id) && *total <= 100000 {
			if _, exists := scores[id]; exists || len(scores) < 16 {
				scores[id] = CategoryScore{Passed: int(*passed), Total: int(*total), PassRate: math.Round(float64(*passed)/float64(*total)*10000) / 10000}
			}
		}
	}
	if len(scores) > 0 {
		fields["category_scores"] = scores
	}
}

type rawEvidenceSpec struct {
	tid, speedMetric, suiteLabel, hwLabel, sourceRunID, baseDir, metaBundleVer, metaScorerVer string
	passed, total                                                                             int64
	speed                                                                                     float64
	engineCands, bundleVerCands, scorerVerCands, reasoningCands                               []any
	backendRaw, peakMem, runPathRaw, explicitLaunchConfig                                     any
	engineDoc                                                                                 map[string]any
	dashboard                                                                                 map[string]any
	metrics                                                                                   reportMetricCandidates
	memoryOverride                                                                            bool
	nowFn                                                                                     func() time.Time
}

func finalizeEvidenceRecord(s rawEvidenceSpec) (*extractedEvidenceRecord, *EvidenceRejection) {
	engine := normalizeEvidenceEngine(s.engineCands...)
	if engine == "" {
		return nil, &EvidenceRejection{ArtifactID: s.tid, Reason: "unknown_engine"}
	}
	backend := resolveEvidenceBackend(s.backendRaw, engine)
	if backend == "" {
		return nil, &EvidenceRejection{ArtifactID: s.tid, Reason: "missing_backend"}
	}
	suite, labelVer := EvidenceSuiteVersion(s.suiteLabel)
	if suite == "" {
		return nil, &EvidenceRejection{ArtifactID: s.tid, Reason: "unsupported_suite"}
	}
	fields := map[string]any{
		"engine": engine, "backends": []string{backend}, "suite": suite,
		"bundle_version": cmp.Or(firstTrimmedStr(s.bundleVerCands...), labelVer, s.metaBundleVer, defaultBundleVersion(suite)),
		"scorer_version": cmp.Or(firstTrimmedStr(s.scorerVerCands...), readRunScorerVersion(s.runPathRaw, s.baseDir), s.metaScorerVer, "phase2.v3"),
		"speed_metric":   s.speedMetric, "peak_mem_bytes": s.peakMem, "hardware_label": s.hwLabel, "source_run_id": s.sourceRunID,
		"passed": s.passed, "total": s.total, "pass_rate": math.RoundToEven((float64(s.passed)/float64(s.total))*10000) / 10000,
		"speed_tps": round2(s.speed), "measured_at": nowUTC(s.nowFn).Format("2006-01-02T15:04:05.999999+00:00"),
	}
	addDashboardScores(fields, s.dashboard)
	addReportMetricFields(fields, s.metrics)
	if mode := normalizeReasoningMode(s.reasoningCands...); mode != "" {
		fields["reasoning_mode"] = mode
	}
	ctxPtr, runDir := optInt64(fields["context_size"]), resolveCompanionPath(s.runPathRaw, s.baseDir)
	if lc := extractEvidenceLaunchConfigWithOverride(engine, s.explicitLaunchConfig, s.engineDoc, ctxPtr, s.memoryOverride, runDir, s.baseDir); lc != nil {
		fields["launch_config"] = lc
	}
	return &extractedEvidenceRecord{artifactID: s.tid, entry: fields}, nil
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
	if len(runView) == 0 {
		if resolved := resolveCompanionPath(runPath, meta.baseDir); resolved != "" {
			if abs, err := evidence.ResolvePath(resolved); err == nil {
				runView = meta.companionRuns[abs]
			}
		}
	}
	var inputsDoc map[string]any
	if len(runView) == 0 || meta.reasoningMode == "" || trial["launch_config"] == nil {
		inputsDoc = readRunInputsMeta(trial["run_path"], meta.baseDir)
	}
	rvEng, inEng := asMap(asMap(runView["profile"])["engine"]), asMap(asMap(inputsDoc["config"])["engine"])
	facets, inBnd, rvDash := asMap(runView["facets"]), asMap(inputsDoc["bundle"]), asMap(runView["dashboard"])
	rvTP, rvLat := asMap(rvDash["throughput"]), asMap(rvDash["latency"])
	var peakMem any
	if a := optInt64(trial["peak_rss_bytes"]); a != nil && *a != 0 {
		peakMem = *a
	} else if b := optInt64(trial["peak_mem_bytes"]); b != nil {
		peakMem = *b
	}
	launchEngDoc := inEng
	if len(launchEngDoc) == 0 {
		launchEngDoc = rvEng
	}
	return finalizeEvidenceRecord(rawEvidenceSpec{
		tid: tid, passed: *passed, total: *total, speed: *speedVal, speedMetric: speedMetric,
		engineCands:    []any{trial["engine_family"], rvEng["family"], rvEng["adapter"], inEng["family"], inEng["adapter"], trial["engine"]},
		backendRaw:     firstTruthy(trial["backend"], rvEng["backend"], inEng["backend"]),
		suiteLabel:     firstTrimmedStr(firstTruthy(facets["bundle_label"], inBnd["bundle_id"], trial["suite"], meta.suite)),
		bundleVerCands: []any{trial["bundle_version"], inBnd["version"]}, metaBundleVer: meta.bundleVersion,
		scorerVerCands: []any{trial["scorer_version"], facets["scorer_version"]}, metaScorerVer: meta.scorerVersion,
		hwLabel: firstTrimmedStr(trial["hardware_label"], meta.hwLabel), sourceRunID: cmp.Or(meta.runID, "matrix-import"),
		peakMem: peakMem, runPathRaw: trial["run_path"], explicitLaunchConfig: firstTruthy(trial["launch_config"], runView["launch_config"]),
		engineDoc: launchEngDoc, baseDir: meta.baseDir, dashboard: rvDash, memoryOverride: asBool(trial["memory_override"]) || asBool(runView["memory_override"]), nowFn: meta.nowFn,
		metrics: reportMetricCandidates{
			gpuBytes:   []any{trial["peak_gpu_mem_bytes"], rvDash["sampled_peak_gpu_memory_bytes"]},
			decodeTPS:  []any{trial["decode_tokens_per_second"], trial["decode_tps"], rvTP["decode_tokens_per_second"]},
			outputTPS:  []any{trial["output_tokens_per_second"], trial["output_tps"], rvTP["output_tokens_per_second"]},
			latencyP50: []any{trial["latency_p50_ms"], rvLat["p50"]}, latencyP95: []any{trial["latency_p95_ms"], rvLat["p95"]},
			contextSize: []any{trial["context_size"], runView["context_size"], asMap(asMap(inputsDoc["config"])["conditions"])["context_size"]},
		},
		reasoningCands: []any{asMap(asMap(inputsDoc["config"])["generation"])["reasoning_mode"], trial["reasoning_mode"], meta.reasoningMode},
	})
}

func studioHardwareLabel(profile map[string]any) string {
	machine := asMap(profile["machine"])
	base := firstTrimmedStr(machine["cpu"], machine["gpu"], profile["title"])
	if base == "" {
		return ""
	}
	if memBytes := optInt64(machine["memory_total_bytes"]); memBytes != nil && *memBytes > 0 {
		return fmt.Sprintf("%s %dGB", base, (*memBytes+(1<<29))/(1<<30))
	}
	return base
}

func extractStudioRun(run map[string]any, baseDir, artifactID string, nowFn func() time.Time) (*extractedEvidenceRecord, *EvidenceRejection) {
	tid, dashboard := firstTrimmedStr(artifactID, run["model"]), asMap(run["dashboard"])
	quality, tp, lat := asMap(dashboard["quality"]), asMap(dashboard["throughput"]), asMap(dashboard["latency"])
	speedVal, speedMetric := extractEvidenceSpeed(tp)
	passed, total := optInt64(quality["numerator"]), optInt64(quality["denominator"])
	if quality["complete"] == false || passed == nil || total == nil || *total <= 0 || speedVal == nil {
		return nil, &EvidenceRejection{ArtifactID: tid, Reason: "incomplete_metrics_unranked"}
	}
	profile, facets, source := asMap(run["profile"]), asMap(run["facets"]), asMap(run["source"])
	engObj, inputsDoc := asMap(profile["engine"]), readRunInputsMeta(source["path"], baseDir)
	inEng := asMap(asMap(inputsDoc["config"])["engine"])
	launchEngDoc := inEng
	if len(launchEngDoc) == 0 {
		launchEngDoc = engObj
	}
	var peakMem any
	if p := optInt64(dashboard["sampled_peak_rss_bytes"]); p != nil {
		peakMem = *p
	}
	return finalizeEvidenceRecord(rawEvidenceSpec{
		tid: tid, passed: *passed, total: *total, speed: *speedVal, speedMetric: speedMetric,
		engineCands: []any{engObj["family"], engObj["adapter"]}, backendRaw: engObj["backend"],
		suiteLabel: firstTrimmedStr(facets["bundle_label"]), bundleVerCands: []any{facets["bundle_version"]},
		scorerVerCands: []any{facets["scorer_version"]}, hwLabel: studioHardwareLabel(profile),
		sourceRunID: cmp.Or(firstTrimmedStr(source["run_id"]), "studio-import"),
		peakMem:     peakMem, runPathRaw: source["path"], explicitLaunchConfig: run["launch_config"],
		engineDoc: launchEngDoc, baseDir: baseDir, dashboard: dashboard, memoryOverride: asBool(run["memory_override"]), nowFn: nowFn,
		metrics: reportMetricCandidates{
			gpuBytes: []any{dashboard["sampled_peak_gpu_memory_bytes"]}, decodeTPS: []any{tp["decode_tokens_per_second"]},
			outputTPS: []any{tp["output_tokens_per_second"]}, latencyP50: []any{lat["p50"]}, latencyP95: []any{lat["p95"]},
			contextSize: []any{run["context_size"], asMap(asMap(inputsDoc["config"])["conditions"])["context_size"]},
		},
		reasoningCands: []any{asMap(asMap(inputsDoc["config"])["generation"])["reasoning_mode"], facets["reasoning_mode"]},
	})
}

func extractTrialsFromReport(report map[string]any, baseDir, artifactID string, nowFn func() time.Time) ([]extractedEvidenceRecord, []EvidenceRejection) {
	accepted, rejected := []extractedEvidenceRecord{}, []EvidenceRejection{}
	collect := func(rec *extractedEvidenceRecord, rej *EvidenceRejection) {
		if rec != nil {
			accepted = append(accepted, *rec)
		} else if rej != nil {
			rejected = append(rejected, *rej)
		}
	}
	if _, ok := report["trials"].([]any); ok {
		planDoc := readJSONObjectFile(filepath.Join(baseDir, "matrix-plan.json"))
		meta := reportImportMeta{
			suite: firstTrimmedStr(report["suite"]), reasoningMode: normalizeReasoningMode(report["reasoning_mode"], planDoc["reasoning_mode"]),
			bundleVersion: firstTrimmedStr(report["bundle_version"]), scorerVersion: firstTrimmedStr(report["scorer_version"]),
			runID: asString(report["run_id"]), hwLabel: asString(report["node"]),
			baseDir: baseDir, companionRuns: loadCompanionStudioRuns(report, baseDir), nowFn: nowFn,
		}
		for _, trial := range mapSlice(report["trials"]) {
			collect(extractMatrixTrial(trial, meta, artifactID))
		}
		return accepted, rejected
	}
	if runs := mapSlice(report["runs"]); len(runs) > 0 {
		explicit := ""
		if len(runs) == 1 {
			explicit = artifactID
		}
		for _, run := range runs {
			collect(extractStudioRun(run, baseDir, explicit, nowFn))
		}
		return accepted, rejected
	}
	return nil, []EvidenceRejection{{ArtifactID: cmp.Or(firstTrimmedStr(artifactID), "<unknown>"), Reason: "unrecognized_report_format"}}
}
