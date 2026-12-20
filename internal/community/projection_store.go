package community

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

// ResolveRunShareDigest returns the canonical community share key for a local run:
// runs.run_digest when the run is indexed and sealed in its owning workspace.db
// (without reading or hashing evidence files), falling back to ManifestSHA256 otherwise.
func ResolveRunShareDigest(ctx context.Context, wsDB *store.WorkspaceDB, runDir, runID string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	trimmedDir := strings.TrimSpace(runDir)
	if trimmedDir != "" && !strings.HasPrefix(trimmedDir, "db://") {
		if _, err := os.Lstat(filepath.Join(trimmedDir, "manifest.json")); err != nil {
			return ManifestSHA256(trimmedDir)
		}
	}
	_, rec, closeFn, found := findSealedStoreRun(ctx, wsDB, trimmedDir, runID)
	if found {
		defer closeFn()
		if rec.Diagnostic {
			return "", fmt.Errorf("diagnostic_run_not_eligible")
		}
		return rec.RunDigest, nil
	}
	if trimmedDir == "" {
		return "", fmt.Errorf("missing_run_dir")
	}
	return ManifestSHA256(trimmedDir)
}

func tryProjectIndexedRunDir(ctx context.Context, runDir, runID string, opts ProjectOptions) (SubmissionPayload, string, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	wdb, rec, closeFn, found := findSealedStoreRun(ctx, opts.WorkspaceDB, runDir, runID)
	if !found {
		return SubmissionPayload{}, "", false, nil
	}
	defer closeFn()
	if rec.Diagnostic {
		return SubmissionPayload{}, "", true, fmt.Errorf("diagnostic_run_not_eligible")
	}
	if !rec.TelemetryIndexed {
		return SubmissionPayload{}, rec.RunDigest, false, nil
	}
	sub, err := ProjectStoreRun(ctx, wdb, rec.RunID, opts)
	return sub, rec.RunDigest, true, err
}

func findSealedStoreRun(ctx context.Context, provided *store.WorkspaceDB, runDir, runID string) (*store.WorkspaceDB, store.RunRecord, func(), bool) {
	if provided != nil {
		if rec, found, err := lookupSealedStoreRun(ctx, provided, runDir, runID); err == nil && found {
			return provided, rec, func() {}, true
		}
	}
	wsDir := discoverOwningWorkspaceDir(runDir)
	if wsDir == "" {
		return nil, store.RunRecord{}, func() {}, false
	}
	if provided != nil && provided.DB() != nil && canonicalDirPath(filepath.Dir(provided.DB().Path())) == canonicalDirPath(wsDir) {
		return nil, store.RunRecord{}, func() {}, false
	}
	wdb, err := store.OpenWorkspaceDB(wsDir, store.OpenOptions{
		RootDir:             wsDir,
		AllowDeleteFallback: true,
	})
	if err != nil {
		return nil, store.RunRecord{}, func() {}, false
	}
	rec, found, err := lookupSealedStoreRun(ctx, wdb, runDir, runID)
	if err != nil || !found {
		_ = wdb.Close()
		return nil, store.RunRecord{}, func() {}, false
	}
	return wdb, rec, func() { _ = wdb.Close() }, true
}

func lookupSealedStoreRun(ctx context.Context, wdb *store.WorkspaceDB, runDir, runID string) (store.RunRecord, bool, error) {
	canonDir := canonicalDirPath(runDir)
	var (
		rec   store.RunRecord
		found bool
		err   error
	)
	if canonDir != "" {
		rec, found, err = wdb.GetRunByPath(ctx, canonDir)
		if err != nil {
			return store.RunRecord{}, false, err
		}
		if !found {
			cleaned := filepath.Clean(strings.TrimSpace(runDir))
			if cleaned != "" && cleaned != canonDir {
				rec, found, err = wdb.GetRunByPath(ctx, cleaned)
				if err != nil {
					return store.RunRecord{}, false, err
				}
			}
		}
	}
	if !found && strings.TrimSpace(runID) != "" {
		cand, ok, gErr := wdb.GetRun(ctx, strings.TrimSpace(runID))
		if gErr != nil {
			return store.RunRecord{}, false, gErr
		}
		if ok && (canonDir == "" || strings.HasPrefix(cand.RunPath, "db://") || canonicalDirPath(cand.RunPath) == canonDir) {
			rec, found = cand, true
		}
	}
	if !found || !rec.Sealed || !store.IsValidHexSHA256(rec.RunDigest) {
		return store.RunRecord{}, false, nil
	}
	return rec, true, nil
}

func discoverOwningWorkspaceDir(runDir string) string {
	cur := canonicalDirPath(runDir)
	if cur == "" {
		return ""
	}
	for range 4 {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
		if isInitializedWorkspaceWithDB(cur) {
			return cur
		}
	}
	return ""
}

func isRegularNoSymlinkFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular()
}

func isInitializedWorkspaceWithDB(wsDir string) bool {
	prepPath := filepath.Join(wsDir, "preparation.json")
	dbPath := filepath.Join(wsDir, store.WorkspaceDBFileName)
	if !isRegularNoSymlinkFile(prepPath) || !isRegularNoSymlinkFile(dbPath) {
		return false
	}
	raw, err := os.ReadFile(prepPath)
	if err != nil {
		return false
	}
	var doc struct {
		Kind string `json:"kind"`
	}
	return json.Unmarshal(raw, &doc) == nil && doc.Kind == "community_init.v1"
}

func canonicalDirPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" || strings.HasPrefix(trimmed, "db://") {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return filepath.Clean(trimmed)
	}
	if resolved, rErr := filepath.EvalSymlinks(abs); rErr == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}

func resolveStoreRunBundle(ctx context.Context, wsDB *store.WorkspaceDB, run store.RunRecord) (bundleVer, suite string) {
	bundleID := strings.TrimSpace(run.BundleID)
	bundleVer = strings.TrimSpace(run.BundleVersion)
	if bundleVer == "" && run.BundleSHA256 != "" {
		if bRec, ok, err := wsDB.GetBundle(ctx, run.BundleSHA256); err == nil && ok {
			if bundleID == "" {
				bundleID = strings.TrimSpace(bRec.BundleID)
			}
			bundleVer = strings.TrimSpace(bRec.Version)
		}
	}
	if bundleVer == "" {
		// Fall back if bundle_id carried "suite · version".
		rawSuite, parsedVer := parseBundleLabelParts(bundleID)
		if parsedVer != "" {
			bundleID = rawSuite
			bundleVer = parsedVer
		}
	}
	return bundleVer, normalizeSuiteName(bundleID)
}

// ProjectStoreRun reads a sealed, non-diagnostic run directly from workspace.db (`runs` + `run_cases`,
// including inline `zh-svg-pelican` SVG extraction from `run_cases.response_text`) and projects it
// into a fully compliant community-submission.v1 payload using `runs.run_digest` as
// `source_manifest_sha256` (zero changes required on website-2, zero disk I/O).
func ProjectStoreRun(ctx context.Context, wsDB *store.WorkspaceDB, runID string, opts ProjectOptions) (SubmissionPayload, error) {
	if wsDB == nil {
		return SubmissionPayload{}, fmt.Errorf("missing_workspace_db")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	visibility, note, err := validateVisibilityAndNote(opts)
	if err != nil {
		return SubmissionPayload{}, err
	}
	run, found, err := wsDB.GetRun(ctx, runID)
	if err != nil {
		return SubmissionPayload{}, err
	}
	if !found {
		return SubmissionPayload{}, fmt.Errorf("run_not_found")
	}
	if !run.Sealed || !store.IsValidHexSHA256(run.RunDigest) {
		return SubmissionPayload{}, fmt.Errorf("run_not_sealed")
	}
	if run.Diagnostic {
		return SubmissionPayload{}, fmt.Errorf("diagnostic_run_not_eligible")
	}

	bundleVer, suite := resolveStoreRunBundle(ctx, wsDB, run)

	var cases []store.RunCaseRecord
	hasValidLat := nonNegativeFloat(run.LatencyP50MS) != nil
	hasValidCats := len(parseIndexedCategoryScores(run.CategoryScoresJSON)) > 0
	skipCases := suite != svgSuite && hasValidLat && hasValidCats
	if !skipCases {
		cases, err = wsDB.ListRunCases(ctx, runID, store.Budget{})
		if err != nil {
			return SubmissionPayload{}, err
		}
	}

	fields := extractStoreRunFields(run, cases, bundleVer, suite)
	return finalizeSubmission(run.RunDigest, fields, visibility, note, opts)
}

func extractStoreRunFields(run store.RunRecord, cases []store.RunCaseRecord, bundleVer, suite string) projectedRunFields {
	var cfg frozenConfigPayload
	if strings.TrimSpace(run.ConfigSnapshotJSON) != "" && run.ConfigSnapshotJSON != "{}" {
		_ = json.Unmarshal([]byte(run.ConfigSnapshotJSON), &cfg)
	}
	var envSnap struct {
		GPU              json.RawMessage `json:"gpu"`
		GPUModel         string          `json:"gpu_model"`
		GPUName          string          `json:"gpu_name"`
		CPUModel         string          `json:"cpu_model"`
		RAMLabel         string          `json:"ram_label"`
		MemoryTotalBytes *int64          `json:"memory_total_bytes"`
		MemTotalBytes    *int64          `json:"mem_total_bytes"`
	}
	if strings.TrimSpace(run.EnvSnapshotJSON) != "" && run.EnvSnapshotJSON != "{}" {
		_ = json.Unmarshal([]byte(run.EnvSnapshotJSON), &envSnap)
	}
	memTotal := envSnap.MemoryTotalBytes
	if memTotal == nil {
		memTotal = envSnap.MemTotalBytes
	}
	gpuLabel := extractEnvironmentGPU(envSnap.GPU)
	if gpuLabel == "" {
		gpuLabel = strings.TrimSpace(envSnap.GPUModel)
	}
	if gpuLabel == "" {
		gpuLabel = strings.TrimSpace(envSnap.GPUName)
	}

	rawModelCandidates := []string{
		cfg.Model.ArtifactID,
		cfg.Model.LocalPath,
		cfg.Model.Path,
		cfg.Model.Repo,
		run.ModelPath,
		run.ModelName,
		cfg.Model.DisplayName,
	}
	var modelCandidates []string
	for _, s := range rawModelCandidates {
		if t := strings.TrimSpace(s); t != "" {
			modelCandidates = append(modelCandidates, t)
		}
	}

	engine := strings.TrimSpace(run.EngineFamily)
	if engine == "" {
		engine = strings.TrimSpace(cfg.Engine.Family)
	}
	if engine == "" {
		engine = strings.TrimSpace(run.EngineName)
	}
	if engine == "" {
		engine = strings.TrimSpace(cfg.Engine.Adapter)
	}
	if engine == "" {
		engine = "unknown"
	}
	backend := strings.TrimSpace(run.Backend)
	if backend == "" {
		backend = strings.TrimSpace(cfg.Engine.Backend)
	}
	if backend == "" {
		backend = "unknown"
	}

	scorerVer := strings.TrimSpace(run.ScorerVersion)
	if scorerVer == "" {
		scorerVer = scoring.ScorerVersion
	}
	reasoningMode := strings.ToLower(strings.TrimSpace(run.ReasoningMode))
	if reasoningMode != "on" && reasoningMode != "off" {
		reasoningMode = strings.ToLower(strings.TrimSpace(cfg.Generation.ReasoningMode))
	}
	if reasoningMode != "on" && reasoningMode != "off" {
		reasoningMode = "off"
	}

	speedMetric, speedTPS := extractSpeed(run.DecodeTPS, run.OutputTPS)

	qualityComplete := run.Completeness == "complete" &&
		!run.Diagnostic &&
		(run.Kind == "" || run.Kind == "run") &&
		run.Relation != "resume" &&
		run.ValidCases > 0
	var passedPtr, totalPtr *int
	var passRatePtr *float64
	if qualityComplete {
		num, den := run.PassedCases, run.ValidCases
		passedPtr, totalPtr, passRatePtr = extractQuality(&num, &den, true)
	}
	catScores := extractStoreCategoryScores(run, cases, qualityComplete)

	var peakMem *int64
	if run.PeakMemoryBytes != nil && *run.PeakMemoryBytes >= 0 {
		v := *run.PeakMemoryBytes
		peakMem = &v
	}
	var peakGPU *int64
	if run.PeakGPUMemoryBytes != nil && *run.PeakGPUMemoryBytes >= 0 {
		v := *run.PeakGPUMemoryBytes
		peakGPU = &v
	}

	latP50, latP95 := nonNegativeFloat(run.LatencyP50MS), nonNegativeFloat(run.LatencyP95MS)
	if latP50 == nil && len(cases) > 0 {
		latP50, latP95 = storeCasesLatency(cases)
	}

	var ctxSize *int64
	if run.ContextSize > 0 {
		v := run.ContextSize
		ctxSize = &v
	} else if cfg.Conditions.ContextSize != nil && *cfg.Conditions.ContextSize > 0 {
		v := *cfg.Conditions.ContextSize
		ctxSize = &v
	}

	var svgs []SubmissionSVG
	if suite == svgSuite {
		svgs = storeCasesSVGs(cases)
	}

	return projectedRunFields{
		modelCandidates: modelCandidates,
		engine:          engine,
		backend:         backend,
		suite:           suite,
		bundleVersion:   bundleVer,
		scorerVersion:   scorerVer,
		reasoningMode:   reasoningMode,
		speedMetric:     speedMetric,
		speedTPS:        speedTPS,
		passed:          passedPtr,
		total:           totalPtr,
		passRate:        passRatePtr,
		categoryScores:  catScores,
		peakMemBytes:    peakMem,
		hardwareLabel:   formatHardwareLabel(gpuLabel, envSnap.CPUModel, envSnap.RAMLabel, memTotal, ""),
		metrics: reportMetrics{
			peakGPUMemBytes: peakGPU,
			decodeTPS:       positiveFloat(run.DecodeTPS),
			outputTPS:       positiveFloat(run.OutputTPS),
			latencyP50Ms:    latP50,
			latencyP95Ms:    latP95,
			contextSize:     ctxSize,
		},
		svgOutputs: svgs,
	}
}

func parseIndexedCategoryScores(raw string) map[string]CategoryScore {
	if strings.TrimSpace(raw) == "" || raw == "{}" {
		return nil
	}
	var parsed map[string]CategoryScore
	if json.Unmarshal([]byte(raw), &parsed) != nil || len(parsed) == 0 {
		return nil
	}
	return sanitizeCategoryScores(parsed, true)
}

func extractStoreCategoryScores(run store.RunRecord, cases []store.RunCaseRecord, complete bool) map[string]CategoryScore {
	if !complete {
		return nil
	}
	if out := parseIndexedCategoryScores(run.CategoryScoresJSON); len(out) > 0 {
		return out
	}
	if len(cases) == 0 {
		return nil
	}
	type agg struct{ passed, total int }
	groups := map[string]*agg{}
	for _, rc := range cases {
		if !scoredCategories[rc.Category] {
			continue
		}
		if rc.ExecutionState != "completed" && rc.ExecutionState != "failed" {
			return nil
		}
		g := groups[rc.Category]
		if g == nil {
			g = &agg{}
			groups[rc.Category] = g
		}
		g.total++
		if rc.ExecutionState == "completed" {
			if rc.QualityState == "unscorable" || (rc.QualityState != "pass" && rc.QualityState != "fail") {
				return nil
			}
			if rc.QualityState == "pass" {
				g.passed++
			}
		}
	}
	raw := make(map[string]CategoryScore, len(groups))
	for cat, g := range groups {
		if g.total > 0 {
			raw[cat] = CategoryScore{
				Passed:   g.passed,
				Total:    g.total,
				PassRate: roundCategoryPassRate(g.passed, g.total),
			}
		}
	}
	return sanitizeCategoryScores(raw, true)
}

func storeCasesLatency(cases []store.RunCaseRecord) (*float64, *float64) {
	var vals []float64
	for _, rc := range cases {
		if rc.ExecutionState != "completed" {
			continue
		}
		if rc.DurationMS != nil && !math.IsNaN(*rc.DurationMS) && !math.IsInf(*rc.DurationMS, 0) && *rc.DurationMS >= 0 {
			vals = append(vals, *rc.DurationMS)
		} else if rc.TSendNS != nil && rc.TTerminalNS != nil && *rc.TTerminalNS >= *rc.TSendNS {
			vals = append(vals, float64(*rc.TTerminalNS-*rc.TSendNS)/1e6)
		}
	}
	if len(vals) == 0 {
		return nil, nil
	}
	dist := analysis.Distribution(vals)
	return floatPtrFromAny(dist["p50"]), floatPtrFromAny(dist["p95"])
}

func storeCasesSVGs(cases []store.RunCaseRecord) []SubmissionSVG {
	outputs := make([]analysis.SVGRequestOutput, 0, len(cases))
	for _, rc := range cases {
		if rc.Category != "svg" {
			continue
		}
		insp := scoring.InspectSVGContent(rc.ResponseText)
		outputs = append(outputs, analysis.SVGRequestOutput{
			CaseID: rc.CaseID,
			Status: insp.Status,
			SVG:    insp.SVG,
			Bytes:  insp.Bytes,
		})
	}
	return selectSubmissionSVGs(outputs)
}
