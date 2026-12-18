package reporting

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/store"
)

// ErrStoreRunIncomplete indicates a run is not yet fully populated in workspace.db
// (e.g., an older disk-only run without structured cases/summary), signaling callers
// to fall back to BuildStudioReportContext on disk.
var ErrStoreRunIncomplete = errors.New("reporting: run not fully indexed in workspace.db")

// BuildStudioReportFromStore constructs and schema-validates a studio.json v3 document
// directly from structured rows in workspace.db (`runs`, `run_cases`, `run_telemetry`, `bundles`)
// with ZERO disk `.jsonl.gz` decompression.
// Each item in runKeys may be either a canonical run_path or a run_id.
func BuildStudioReportFromStore(
	ctx context.Context,
	wsDB *store.WorkspaceDB,
	runKeys []string,
) (map[string]any, []TrialTuningSnapshot, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if wsDB == nil {
		return nil, nil, ErrStoreRunIncomplete
	}
	if len(runKeys) == 0 || len(runKeys) > 100 {
		return nil, nil, evidence.NewEvidenceError("report_requires_1_to_100_trials")
	}

	runs := make([]map[string]any, 0, len(runKeys))
	tuningSnaps := make([]TrialTuningSnapshot, 0, len(runKeys))
	seen := make(map[string]bool, len(runKeys))

	for _, key := range runKeys {
		if ctx != nil && ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		td, tuningSnap, err := loadTrialDataFromStore(ctx, wsDB, key)
		if err != nil {
			return nil, nil, err
		}
		rid := asString(td.SourceRef["run_id"])
		if seen[rid] {
			return nil, nil, evidence.NewEvidenceError("duplicate_report_run")
		}
		seen[rid] = true
		runs = append(runs, buildRunView(td))
		tuningSnaps = append(tuningSnaps, tuningSnap)
	}

	doc := map[string]any{
		"schema_version": analysis.SchemaVersion,
		"kind":           StudioReportKind,
		"runs":           runs,
	}
	if err := validateStudioReportDoc(doc); err != nil {
		return nil, nil, err
	}
	return doc, tuningSnaps, nil
}

// WriteStudioReportWithStoreContext builds studio.json v3 directly from workspace.db
// (0 disk .jsonl.gz decompression) when all source runs are indexed and sealed in wsDB,
// falling back seamlessly to disk reduction if any run is unindexed or modified externally.
// When outDir != "", it atomically writes outDir/studio.json and returns the compact JSON bytes.
func WriteStudioReportWithStoreContext(
	ctx context.Context,
	wsDB *store.WorkspaceDB,
	roots []string,
	outDir string,
) (StudioReportResult, []byte, error) {
	var (
		doc         map[string]any
		tuningSnaps []TrialTuningSnapshot
		err         error
	)
	if wsDB != nil {
		doc, tuningSnaps, err = BuildStudioReportFromStore(ctx, wsDB, roots)
		if errors.Is(err, ErrStoreRunIncomplete) {
			doc, tuningSnaps, err = buildStudioReportContextDetailed(ctx, roots)
		}
	} else {
		doc, tuningSnaps, err = buildStudioReportContextDetailed(ctx, roots)
	}
	if err != nil {
		return StudioReportResult{}, nil, err
	}
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		return StudioReportResult{}, nil, err
	}
	if ctx != nil && ctx.Err() != nil {
		return StudioReportResult{}, nil, ctx.Err()
	}
	reportPath := ""
	if outDir != "" {
		if err := WriteFiles(outDir, roots, map[string][]byte{"studio.json": raw}); err != nil {
			return StudioReportResult{}, nil, err
		}
		reportPath = filepath.Join(outDir, "studio.json")
	}
	runs := asMapSlice(doc["runs"])
	var typedReport *StudioReport
	if parsed, tErr := StudioReportFromMap(doc); tErr == nil {
		typedReport = &parsed
	}
	return StudioReportResult{
		Document:    doc,
		Report:      typedReport,
		TrialTuning: tuningSnaps,
		ReportPath:  reportPath,
		Runs:        len(runs),
		Limitations: []string{"runs_are_not_pooled", "local_private_report_not_public_export"},
		Details: map[string]any{
			"runs":   len(runs),
			"report": reportPath,
		},
	}, raw, nil
}

func loadTrialDataFromStore(ctx context.Context, wsDB *store.WorkspaceDB, key string) (*analysis.TrialData, TrialTuningSnapshot, error) {
	rec, found, err := wsDB.GetRunByPath(ctx, key)
	if err != nil {
		return nil, TrialTuningSnapshot{}, err
	}
	if !found {
		rec, found, err = wsDB.GetRun(ctx, key)
		if err != nil {
			return nil, TrialTuningSnapshot{}, err
		}
	}
	if !found || !rec.Sealed || rec.IsContextSpeed {
		return nil, TrialTuningSnapshot{}, ErrStoreRunIncomplete
	}
	if rec.SourceMTimeNS > 0 && rec.RunPath != "" && !strings.HasPrefix(rec.RunPath, "db://") {
		if mtime := analysis.RunDirSignatureMTime(rec.RunPath); mtime > rec.SourceMTimeNS {
			return nil, TrialTuningSnapshot{}, ErrStoreRunIncomplete
		}
	}

	summaryDoc := parseStrictJSONMap(rec.SummaryJSON)
	configDoc := parseStrictJSONMap(rec.ConfigSnapshotJSON)
	if len(summaryDoc) == 0 || summaryDoc["completion_rate"] == nil || summaryDoc["stop_reason"] == nil || len(configDoc) == 0 {
		return nil, TrialTuningSnapshot{}, ErrStoreRunIncomplete
	}

	bundleRec, foundBundle, err := wsDB.GetBundle(ctx, rec.BundleSHA256)
	if err != nil {
		return nil, TrialTuningSnapshot{}, err
	}
	if !foundBundle && rec.BundleID != "" {
		bundleRec, foundBundle, err = wsDB.GetBundleByID(ctx, rec.BundleID, rec.BundleVersion)
		if err != nil {
			return nil, TrialTuningSnapshot{}, err
		}
	}
	if !foundBundle || len(bundleRec.PayloadJSON) == 0 {
		return nil, TrialTuningSnapshot{}, ErrStoreRunIncomplete
	}
	bundleDoc := parseStrictJSONMap(string(bundleRec.PayloadJSON))
	if len(bundleDoc) == 0 {
		return nil, TrialTuningSnapshot{}, ErrStoreRunIncomplete
	}

	cases, err := wsDB.ListRunCases(ctx, rec.RunID, store.Budget{})
	if err != nil {
		return nil, TrialTuningSnapshot{}, err
	}
	if len(cases) == 0 && rec.TotalCases > 0 {
		return nil, TrialTuningSnapshot{}, ErrStoreRunIncomplete
	}

	telemetry, err := wsDB.ListRunTelemetry(ctx, rec.RunID, store.Budget{})
	if err != nil {
		return nil, TrialTuningSnapshot{}, err
	}
	if !rec.TelemetryIndexed && len(telemetry) == 0 {
		return nil, TrialTuningSnapshot{}, ErrStoreRunIncomplete
	}

	requests := make([]map[string]any, len(cases))
	for i, c := range cases {
		requests[i] = storeCaseToRequestMap(c)
	}
	samples := storeTelemetryToSamples(telemetry)

	envStart := parseStrictJSONMap(rec.EnvSnapshotJSON)
	if envStart == nil {
		envStart = map[string]any{}
	}
	startupParams := parseStrictJSONMap(rec.StartupParamsJSON)

	td := &analysis.TrialData{
		Root:             rec.RunPath,
		Run:              map[string]any{"run_id": rec.RunID, "diagnostic": rec.Diagnostic, "kind": rec.Kind, "relation": rec.Relation},
		Config:           configDoc,
		Bundle:           bundleDoc,
		Requests:         requests,
		Samples:          samples,
		Summary:          summaryDoc,
		ManifestSealed:   rec.Sealed,
		EnvironmentStart: envStart,
		SourceRef: map[string]any{
			"run_id": rec.RunID,
			"path":   rec.RunPath,
		},
	}

	snap := TrialTuningSnapshot{
		RunID:             rec.RunID,
		StartupParameters: startupParams,
	}
	if rawMC, ok := summaryDoc["measurement_context"].(map[string]any); ok && len(rawMC) > 0 {
		snap.MeasurementContext = rawMC
	}
	return td, snap, nil
}

func storeCaseToRequestMap(c store.RunCaseRecord) map[string]any {
	row := map[string]any{}
	if extra := parseStrictJSONMap(c.PayloadJSON); len(extra) > 0 {
		for k, v := range extra {
			row[k] = v
		}
	}
	row["case_id"] = c.CaseID
	row["category"] = c.Category
	row["execution_state"] = c.ExecutionState
	row["quality_state"] = c.QualityState
	if c.RequestID != "" {
		row["request_id"] = c.RequestID
	}
	if c.ResponseText != "" {
		row["content"] = c.ResponseText
	} else if _, exists := row["content"]; !exists {
		row["content"] = ""
	}
	if c.ReasoningText != "" {
		row["reasoning"] = c.ReasoningText
	}
	if c.RawFinishReason != "" {
		row["raw_finish_reason"] = c.RawFinishReason
	}
	if c.ErrorCategory != "" {
		row["error_category"] = c.ErrorCategory
	}
	if c.TSendNS != nil {
		row["t_send_ns"] = *c.TSendNS
	}
	if c.TFirstContentNS != nil {
		row["t_first_content_ns"] = *c.TFirstContentNS
	}
	if c.TFirstAnswerNS != nil {
		row["t_first_answer_ns"] = *c.TFirstAnswerNS
	}
	if c.TTerminalNS != nil {
		row["t_terminal_ns"] = *c.TTerminalNS
	}
	if c.CompletionTokens != nil {
		row["completion_tokens"] = *c.CompletionTokens
	}
	if c.TokenSource != "" {
		row["token_source"] = c.TokenSource
	}
	if c.TokenScope != "" {
		row["token_scope"] = c.TokenScope
	}
	if scoreMap := parseStrictJSONMap(c.ScoreDetailJSON); len(scoreMap) > 0 {
		row["score"] = scoreMap
	}
	if _, hasTimings := row["engine_timings"]; !hasTimings && strings.TrimSpace(c.TimingsJSON) != "" && c.TimingsJSON != "{}" {
		var raw any
		if parsed, err := canonicaljson.ParseStrict([]byte(c.TimingsJSON)); err == nil {
			raw = parsed
		}
		switch v := raw.(type) {
		case []any:
			row["engine_timings"] = v
		case map[string]any:
			if len(v) > 0 {
				if et, ok := v["engine_timings"]; ok {
					row["engine_timings"] = et
				} else {
					row["engine_timings"] = []any{v}
				}
			}
		}
	}
	return row
}

func storeTelemetryToSamples(rows []store.RunTelemetryRecord) []map[string]any {
	if len(rows) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(rows))
	for _, t := range rows {
		if m := parseStrictJSONMap(t.PayloadJSON); len(m) > 0 && m["metric_name"] != nil {
			out = append(out, m)
			continue
		}
		if t.MetricName == "" {
			continue
		}
		var val any
		switch t.MetricName {
		case "service_rss":
			if t.RSSBytes != nil {
				val = float64(*t.RSSBytes)
			}
		case "service_gpu_memory":
			if t.VRAMBytes != nil {
				val = float64(*t.VRAMBytes)
			}
		case "system_mem_available":
			if t.RSSBytes != nil {
				val = float64(*t.RSSBytes)
			}
		}
		row := map[string]any{
			"seq":         t.Seq,
			"phase":       t.Phase,
			"request_id":  t.RequestID,
			"metric_name": t.MetricName,
			"source":      t.Source,
			"clock_id":    t.ClockID,
			"value":       val,
		}
		if t.MonotonicNS != nil {
			row["monotonic_ns"] = *t.MonotonicNS
		}
		out = append(out, row)
	}
	return out
}

func parseStrictJSONMap(raw string) map[string]any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return nil
	}
	if parsed, err := canonicaljson.ParseStrict([]byte(trimmed)); err == nil {
		if m, ok := parsed.(map[string]any); ok {
			return m
		}
	}
	var fallback map[string]any
	if err := json.Unmarshal([]byte(trimmed), &fallback); err == nil {
		return fallback
	}
	return nil
}
