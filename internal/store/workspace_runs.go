package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
)

var errRunSealed = errors.New("store: run is sealed")

type floatField struct {
	name string
	val  *float64
}

func validateFiniteFloats(fields ...floatField) error {
	for _, f := range fields {
		if f.val != nil && (math.IsNaN(*f.val) || math.IsInf(*f.val, 0)) {
			return fmt.Errorf("store: %s must be finite, got %v", f.name, *f.val)
		}
	}
	return nil
}

type RunRecord struct {
	RunID, BatchID, RunPath, RunDigest                                     string
	BundleID, BundleVersion, BundleSHA256                                  string
	ModelName, ModelPath, ServedModel                                      string
	EngineName, EngineFamily, Backend                                      string
	ContextSize                                                            int64
	ReasoningMode, Kind, Relation, ParentRunID, TrialID, PlanSHA256        string
	ExecutionMode                                                          string
	Diagnostic                                                             bool
	ScorerVersion, Status, Completeness, StopReason                        string
	Sealed, TelemetryIndexed, ResumableByEvents, IsAgentBench              bool
	AgentID, AgentMetricsJSON                                              string
	PassedCases, ValidCases, TotalCases                                    int64
	PassRate, DecodeTPS, OutputTPS, PrefillTPS, LatencyP50MS, LatencyP95MS *float64
	PeakMemoryBytes, PeakGPUMemoryBytes                                    *int64
	StartedAt, FinishedAt                                                  string
	L05StatsJSON, StartupParamsJSON, EnvSnapshotJSON, ConfigSnapshotJSON   string
	LimitationsJSON, CategoryScoresJSON, PlanTrialsJSON, SummaryJSON       string
	SourceMTimeNS                                                          int64
	UpdatedAt                                                              string
}

type RunCaseRecord struct {
	RunID                                                                  string
	Ord                                                                    int
	CaseID, RequestID, Category, ExecutionState, QualityState              string
	Passed                                                                 *bool
	PromptTokens, CompletionTokens                                         *int64
	TTFTMS, DecodeTPS, OutputTPS, DurationMS                               *float64
	TSendNS, TFirstContentNS, TFirstAnswerNS, TTerminalNS                  *int64
	TokenSource, TokenScope, RawFinishReason, ErrorCategory                string
	Redacted                                                               bool
	ResponseText, ReasoningText, ScoreDetailJSON, TimingsJSON, PayloadJSON string
}

type RunTelemetryRecord struct {
	RunID                                            string
	Seq                                              int64
	RecordedAt, Phase, RequestID, MetricName, Source string
	ClockID                                          string
	MonotonicNS                                      *int64
	CPUPct                                           *float64
	RSSBytes, VRAMBytes                              *int64
	GPUUtilPct, PowerWatts                           *float64
	PayloadJSON                                      string
}

type RunSealParams struct {
	RunID, Status, Completeness, StopReason                                string
	PassedCases, ValidCases, TotalCases                                    int64
	PassRate, DecodeTPS, OutputTPS, PrefillTPS, LatencyP50MS, LatencyP95MS *float64
	PeakMemoryBytes, PeakGPUMemoryBytes                                    *int64
	FinishedAt, ScorerVersion, BundleVersion                               string
	TelemetryIndexed, ResumableByEvents                                    bool
	L05StatsJSON, StartupParamsJSON, EnvSnapshotJSON, ConfigSnapshotJSON   string
	LimitationsJSON, CategoryScoresJSON, SummaryJSON                       string
	AgentID, AgentMetricsJSON                                              string
	SourceMTimeNS                                                          int64
	RunDigest                                                              string
}

type RunListOptions struct {
	Budget                                                       Budget
	Offset, Limit                                                int
	BatchID                                                      string
	OnlyStandalone, SealedOnly, ExcludeAgentBench, OnlyAgentBench bool
}

var (
	runCols = []string{
		"run_id", "batch_id", "run_path", "run_digest", "bundle_id", "bundle_version", "bundle_sha256",
		"model_name", "model_path", "served_model", "engine_name", "engine_family", "backend",
		"context_size", "reasoning_mode", "kind", "relation", "parent_run_id", "trial_id", "plan_sha256",
		"execution_mode", "diagnostic", "scorer_version", "status", "completeness", "stop_reason",
		"sealed", "telemetry_indexed", "resumable_by_events", "is_agent_bench", "agent_id", "agent_metrics_json",
		"passed_cases", "valid_cases", "total_cases", "pass_rate", "decode_tps", "output_tps", "prefill_tps",
		"latency_p50_ms", "latency_p95_ms", "peak_memory_bytes", "peak_gpu_memory_bytes",
		"started_at", "finished_at", "l05_stats_json", "startup_params_json", "env_snapshot_json",
		"config_snapshot_json", "limitations_json", "category_scores_json", "plan_trials_json",
		"summary_json", "source_mtime_ns", "updated_at",
	}
	runSelectCols = strings.Join(runCols, ", ")
	upsertRunSQL  = buildUpsertSQL("runs", runCols, []string{"run_id"}, map[string]string{
		"run_digest":        "CASE WHEN excluded.run_digest <> '' THEN excluded.run_digest ELSE runs.run_digest END",
		"telemetry_indexed": "MAX(runs.telemetry_indexed, excluded.telemetry_indexed)",
		"started_at":        "CASE WHEN excluded.started_at <> '' THEN excluded.started_at ELSE runs.started_at END",
	}, "runs.sealed = 0")

	caseCols = []string{
		"run_id", "ord", "case_id", "request_id", "category", "execution_state", "quality_state", "passed",
		"prompt_tokens", "completion_tokens", "ttft_ms", "decode_tps", "output_tps", "duration_ms",
		"t_send_ns", "t_first_content_ns", "t_first_answer_ns", "t_terminal_ns",
		"token_source", "token_scope", "raw_finish_reason", "error_category", "redacted",
		"response_text", "reasoning_text", "score_detail_json", "timings_json", "payload_json",
	}
	caseSelectCols = strings.Join(caseCols, ", ")
	upsertCaseSQL  = buildUpsertSQL("run_cases", caseCols, []string{"run_id", "ord"}, nil, "")

	telemetryCols = []string{
		"run_id", "seq", "recorded_at", "phase", "request_id", "metric_name", "source", "clock_id",
		"monotonic_ns", "cpu_pct", "rss_bytes", "vram_bytes", "gpu_util_pct", "power_watts", "payload_json",
	}
	telemetrySelectCols = strings.Join(telemetryCols, ", ")
	upsertTelemetrySQL  = buildUpsertSQL("run_telemetry", telemetryCols, []string{"run_id", "seq"}, nil, "")
)

func (r *RunRecord) fieldPtrs() []any {
	return []any{
		&r.RunID, &r.BatchID, &r.RunPath, &r.RunDigest, &r.BundleID, &r.BundleVersion, &r.BundleSHA256,
		&r.ModelName, &r.ModelPath, &r.ServedModel, &r.EngineName, &r.EngineFamily, &r.Backend,
		&r.ContextSize, &r.ReasoningMode, &r.Kind, &r.Relation, &r.ParentRunID, &r.TrialID, &r.PlanSHA256,
		&r.ExecutionMode, &r.Diagnostic, &r.ScorerVersion, &r.Status, &r.Completeness, &r.StopReason,
		&r.Sealed, &r.TelemetryIndexed, &r.ResumableByEvents, &r.IsAgentBench, &r.AgentID, &r.AgentMetricsJSON,
		&r.PassedCases, &r.ValidCases, &r.TotalCases, &r.PassRate, &r.DecodeTPS, &r.OutputTPS, &r.PrefillTPS,
		&r.LatencyP50MS, &r.LatencyP95MS, &r.PeakMemoryBytes, &r.PeakGPUMemoryBytes,
		&r.StartedAt, &r.FinishedAt, &r.L05StatsJSON, &r.StartupParamsJSON, &r.EnvSnapshotJSON,
		&r.ConfigSnapshotJSON, &r.LimitationsJSON, &r.CategoryScoresJSON, &r.PlanTrialsJSON,
		&r.SummaryJSON, &r.SourceMTimeNS, &r.UpdatedAt,
	}
}

func (c *RunCaseRecord) fieldPtrs() []any {
	return []any{
		&c.RunID, &c.Ord, &c.CaseID, &c.RequestID, &c.Category, &c.ExecutionState, &c.QualityState, &c.Passed,
		&c.PromptTokens, &c.CompletionTokens, &c.TTFTMS, &c.DecodeTPS, &c.OutputTPS, &c.DurationMS,
		&c.TSendNS, &c.TFirstContentNS, &c.TFirstAnswerNS, &c.TTerminalNS,
		&c.TokenSource, &c.TokenScope, &c.RawFinishReason, &c.ErrorCategory, &c.Redacted,
		&c.ResponseText, &c.ReasoningText, &c.ScoreDetailJSON, &c.TimingsJSON, &c.PayloadJSON,
	}
}

func (t *RunTelemetryRecord) fieldPtrs() []any {
	return []any{
		&t.RunID, &t.Seq, &t.RecordedAt, &t.Phase, &t.RequestID, &t.MetricName, &t.Source, &t.ClockID,
		&t.MonotonicNS, &t.CPUPct, &t.RSSBytes, &t.VRAMBytes, &t.GPUUtilPct, &t.PowerWatts, &t.PayloadJSON,
	}
}

func normalizeRunDefaults(r *RunRecord) {
	if r.RunPath == "" && r.RunID != "" {
		r.RunPath = "db://runs/" + r.RunID
	}
	r.Kind = defStr(r.Kind, "run")
	r.AgentMetricsJSON = defStr(r.AgentMetricsJSON, "{}")
	r.L05StatsJSON, r.StartupParamsJSON = defStr(r.L05StatsJSON, "{}"), defStr(r.StartupParamsJSON, "{}")
	r.EnvSnapshotJSON, r.ConfigSnapshotJSON = defStr(r.EnvSnapshotJSON, "{}"), defStr(r.ConfigSnapshotJSON, "{}")
	r.LimitationsJSON, r.CategoryScoresJSON = defStr(r.LimitationsJSON, "[]"), defStr(r.CategoryScoresJSON, "{}")
	r.PlanTrialsJSON, r.SummaryJSON = defStr(r.PlanTrialsJSON, "[]"), defStr(r.SummaryJSON, "{}")
	r.UpdatedAt = defStr(r.UpdatedAt, nowUTC())
}

func sameRunContent(a, b RunRecord) bool {
	a.RunID, a.RunDigest, a.StartedAt, a.Sealed, a.TelemetryIndexed, a.UpdatedAt = "", "", "", false, false, ""
	b.RunID, b.RunDigest, b.StartedAt, b.Sealed, b.TelemetryIndexed, b.UpdatedAt = "", "", "", false, false, ""
	return reflect.DeepEqual(a, b)
}

func ComputeRunDigest(run RunRecord, cases []RunCaseRecord) (string, error) {
	sorted := append([]RunCaseRecord(nil), cases...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Ord != sorted[j].Ord {
			return sorted[i].Ord < sorted[j].Ord
		}
		return sorted[i].CaseID < sorted[j].CaseID
	})
	caseDocs := make([]map[string]any, len(sorted))
	for i, c := range sorted {
		caseDocs[i] = map[string]any{
			"ord": c.Ord, "case_id": c.CaseID, "category": c.Category, "execution_state": c.ExecutionState,
			"raw_finish_reason": c.RawFinishReason, "error_category": c.ErrorCategory, "redacted": c.Redacted,
			"response_text": c.ResponseText, "reasoning_text": c.ReasoningText,
			"prompt_tokens": c.PromptTokens, "completion_tokens": c.CompletionTokens,
			"t_send_ns": c.TSendNS, "t_terminal_ns": c.TTerminalNS,
		}
	}
	doc := map[string]any{
		"digest_version": 1, "run_id": run.RunID,
		"bundle_id": run.BundleID, "bundle_version": run.BundleVersion, "bundle_sha256": run.BundleSHA256,
		"model_name": run.ModelName, "model_path": run.ModelPath,
		"engine_name": run.EngineName, "engine_family": run.EngineFamily, "backend": run.Backend,
		"context_size": run.ContextSize, "reasoning_mode": run.ReasoningMode,
		"kind": run.Kind, "relation": run.Relation, "parent_run_id": run.ParentRunID,
		"trial_id": run.TrialID, "plan_sha256": run.PlanSHA256, "diagnostic": run.Diagnostic,
		"stop_reason": run.StopReason, "completeness": run.Completeness, "cases": caseDocs,
	}
	for _, s := range [][3]string{
		{"startup_params_json", run.StartupParamsJSON, "{}"},
		{"config_snapshot_json", run.ConfigSnapshotJSON, "{}"},
		{"env_snapshot_json", run.EnvSnapshotJSON, "{}"},
		{"l05_stats_json", run.L05StatsJSON, "{}"},
		{"limitations_json", run.LimitationsJSON, "[]"},
	} {
		trimmed := defStr(strings.TrimSpace(s[1]), s[2])
		parsed, err := canonicaljson.ParseStrict([]byte(trimmed))
		if err != nil {
			return "", fmt.Errorf("store: %s: invalid JSON: %w", s[0], err)
		}
		out, err := canonicaljson.MarshalCompact(parsed)
		if err != nil {
			return "", fmt.Errorf("store: %s: marshal canonical JSON: %w", s[0], err)
		}
		doc[s[0]] = string(out)
	}
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		return "", fmt.Errorf("store: marshal run digest payload: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func IsValidHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		if c := s[i]; !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func (r RunRecord) validateFloats() error {
	return validateFiniteFloats(
		floatField{"pass_rate", r.PassRate}, floatField{"decode_tps", r.DecodeTPS},
		floatField{"output_tps", r.OutputTPS}, floatField{"prefill_tps", r.PrefillTPS},
		floatField{"latency_p50_ms", r.LatencyP50MS}, floatField{"latency_p95_ms", r.LatencyP95MS},
	)
}

func (c RunCaseRecord) validateFloats() error {
	return validateFiniteFloats(
		floatField{"ttft_ms", c.TTFTMS}, floatField{"decode_tps", c.DecodeTPS},
		floatField{"output_tps", c.OutputTPS}, floatField{"duration_ms", c.DurationMS},
	)
}

func (t RunTelemetryRecord) validateFloats() error {
	return validateFiniteFloats(
		floatField{"cpu_pct", t.CPUPct}, floatField{"gpu_util_pct", t.GPUUtilPct},
		floatField{"power_watts", t.PowerWatts},
	)
}

func (p RunSealParams) validateFloats() error {
	return validateFiniteFloats(
		floatField{"pass_rate", p.PassRate}, floatField{"decode_tps", p.DecodeTPS},
		floatField{"output_tps", p.OutputTPS}, floatField{"prefill_tps", p.PrefillTPS},
		floatField{"latency_p50_ms", p.LatencyP50MS}, floatField{"latency_p95_ms", p.LatencyP95MS},
	)
}

func (w *WorkspaceDB) BeginRun(ctx context.Context, r RunRecord) error {
	r.Sealed, r.Status, r.StartedAt = false, defStr(r.Status, "running"), defStr(r.StartedAt, nowUTC())
	return w.UpsertRun(ctx, r)
}

func (w *WorkspaceDB) UpsertRun(ctx context.Context, r RunRecord) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	if strings.TrimSpace(r.RunID) == "" {
		return errors.New("store: run_id is required")
	}
	if err := r.validateFloats(); err != nil {
		return err
	}
	normalizeRunDefaults(&r)
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error { return upsertRunTx(ctx, tx, r) })
}

func upsertRunTx(ctx context.Context, tx *sql.Tx, r RunRecord) error {
	var conflictID string
	var conflictSealed int
	if err := tx.QueryRowContext(ctx, `SELECT run_id, sealed FROM runs WHERE run_path = ? AND run_id <> ?;`, r.RunPath, r.RunID).Scan(&conflictID, &conflictSealed); err == nil {
		if conflictSealed != 0 {
			return fmt.Errorf("%w: cannot replace sealed run %q at run_path %q", errRunSealed, conflictID, r.RunPath)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM runs WHERE run_id = ? AND sealed = 0;`, conflictID); err != nil {
			return err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	res, err := tx.ExecContext(ctx, upsertRunSQL, valsFromPtrs(r.fieldPtrs())...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	existing, found, err := getRunWithQuerier(ctx, tx, r.RunID)
	if err != nil {
		return err
	}
	if found && existing.Sealed {
		if r.Sealed && (r.RunDigest == "" || r.RunDigest == existing.RunDigest) &&
			(r.StartedAt == "" || r.StartedAt == existing.StartedAt) &&
			(existing.TelemetryIndexed || !r.TelemetryIndexed) && sameRunContent(existing, r) {
			return nil
		}
		return fmt.Errorf("%w: cannot overwrite or unseal run %q", errRunSealed, r.RunID)
	}
	return fmt.Errorf("store: upsert run %q affected no rows", r.RunID)
}

func checkRunMutableTx(ctx context.Context, tx *sql.Tx, runID string, allowUnindexedTelemetry bool) error {
	var sealed, telIndexed int
	err := tx.QueryRowContext(ctx, `SELECT sealed, telemetry_indexed FROM runs WHERE run_id = ?;`, runID).Scan(&sealed, &telIndexed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if sealed != 0 && (!allowUnindexedTelemetry || telIndexed != 0) {
		return fmt.Errorf("%w: cannot modify sealed run %q", errRunSealed, runID)
	}
	return nil
}

func (w *WorkspaceDB) UpsertRunCaseWithTelemetry(ctx context.Context, c RunCaseRecord, telemetry []RunTelemetryRecord) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	if strings.TrimSpace(c.RunID) == "" || strings.TrimSpace(c.CaseID) == "" {
		return errors.New("store: run_id and case_id are required")
	}
	if err := c.validateFloats(); err != nil {
		return err
	}
	for _, t := range telemetry {
		if err := t.validateFloats(); err != nil {
			return err
		}
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := upsertRunCaseTx(ctx, tx, c); err != nil {
			return err
		}
		checked := map[string]bool{c.RunID: true}
		for _, t := range telemetry {
			targetRunID := defStr(t.RunID, c.RunID)
			if !checked[targetRunID] {
				if err := checkRunMutableTx(ctx, tx, targetRunID, false); err != nil {
					return err
				}
				checked[targetRunID] = true
			}
			if err := insertTelemetryTx(ctx, tx, c.RunID, t); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *WorkspaceDB) UpsertRunCases(ctx context.Context, cases []RunCaseRecord) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	if len(cases) == 0 {
		return nil
	}
	for _, c := range cases {
		if err := c.validateFloats(); err != nil {
			return err
		}
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		checked := make(map[string]bool, 1)
		for _, c := range cases {
			if !checked[c.RunID] {
				if err := checkRunMutableTx(ctx, tx, c.RunID, false); err != nil {
					return err
				}
				checked[c.RunID] = true
			}
			if err := upsertRunCaseUncheckedTx(ctx, tx, c); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *WorkspaceDB) ReplaceRunCases(ctx context.Context, runID string, cases []RunCaseRecord) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	if strings.TrimSpace(runID) == "" {
		return errors.New("store: run_id is required")
	}
	for _, c := range cases {
		if err := c.validateFloats(); err != nil {
			return err
		}
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := checkRunMutableTx(ctx, tx, runID, false); err != nil {
			return err
		}
		for _, c := range cases {
			if c.RunID != "" && c.RunID != runID {
				if err := checkRunMutableTx(ctx, tx, c.RunID, false); err != nil {
					return err
				}
				return fmt.Errorf("store: case run_id %q does not match %q", c.RunID, runID)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM run_cases WHERE run_id = ?;`, runID); err != nil {
			return err
		}
		for _, c := range cases {
			c.RunID = defStr(c.RunID, runID)
			if err := upsertRunCaseUncheckedTx(ctx, tx, c); err != nil {
				return err
			}
		}
		return nil
	})
}

func upsertRunCaseTx(ctx context.Context, tx *sql.Tx, c RunCaseRecord) error {
	if err := checkRunMutableTx(ctx, tx, c.RunID, false); err != nil {
		return err
	}
	return upsertRunCaseUncheckedTx(ctx, tx, c)
}

func upsertRunCaseUncheckedTx(ctx context.Context, tx *sql.Tx, c RunCaseRecord) error {
	c.ScoreDetailJSON, c.TimingsJSON, c.PayloadJSON = defStr(c.ScoreDetailJSON, "{}"), defStr(c.TimingsJSON, "{}"), defStr(c.PayloadJSON, "{}")
	_, err := tx.ExecContext(ctx, upsertCaseSQL, valsFromPtrs(c.fieldPtrs())...)
	return err
}

func (w *WorkspaceDB) AppendRunTelemetry(ctx context.Context, runID string, rows []RunTelemetryRecord) error {
	if err := w.checkOpen(); err != nil || len(rows) == 0 {
		return err
	}
	for _, t := range rows {
		if err := t.validateFloats(); err != nil {
			return err
		}
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		checked := make(map[string]bool, 1)
		for _, t := range rows {
			targetRunID := defStr(t.RunID, runID)
			if !checked[targetRunID] {
				if err := checkRunMutableTx(ctx, tx, targetRunID, false); err != nil {
					return err
				}
				checked[targetRunID] = true
			}
			if err := insertTelemetryTx(ctx, tx, runID, t); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *WorkspaceDB) ReplaceRunTelemetry(ctx context.Context, runID string, rows []RunTelemetryRecord) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	for _, t := range rows {
		if err := t.validateFloats(); err != nil {
			return err
		}
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := checkRunMutableTx(ctx, tx, runID, true); err != nil {
			return err
		}
		checked := map[string]bool{runID: true}
		for _, t := range rows {
			targetRunID := defStr(t.RunID, runID)
			if !checked[targetRunID] {
				if err := checkRunMutableTx(ctx, tx, targetRunID, true); err != nil {
					return err
				}
				checked[targetRunID] = true
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM run_telemetry WHERE run_id = ?;`, runID); err != nil {
			return err
		}
		for _, t := range rows {
			if err := insertTelemetryTx(ctx, tx, runID, t); err != nil {
				return err
			}
		}
		return nil
	})
}

func insertTelemetryTx(ctx context.Context, tx *sql.Tx, fallbackRunID string, t RunTelemetryRecord) error {
	t.RunID, t.RecordedAt, t.PayloadJSON = defStr(t.RunID, fallbackRunID), defStr(t.RecordedAt, nowUTC()), defStr(t.PayloadJSON, "{}")
	_, err := tx.ExecContext(ctx, upsertTelemetrySQL, valsFromPtrs(t.fieldPtrs())...)
	return err
}

func (w *WorkspaceDB) SealRun(ctx context.Context, p RunSealParams) (string, error) {
	if err := w.checkOpen(); err != nil {
		return "", err
	}
	if strings.TrimSpace(p.RunID) == "" {
		return "", errors.New("store: run_id is required to seal")
	}
	digest := strings.ToLower(strings.TrimSpace(p.RunDigest))
	if digest != "" && !IsValidHexSHA256(digest) {
		return "", fmt.Errorf("store: invalid run_digest %q", p.RunDigest)
	}
	if err := p.validateFloats(); err != nil {
		return "", err
	}
	var sealedDigest string
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		existing, found, err := getRunWithQuerier(ctx, tx, p.RunID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("store: run %q not found", p.RunID)
		}
		cases, err := listRunCasesWithQuerier(ctx, tx, p.RunID, Budget{})
		if err != nil {
			return err
		}
		merged := applyRunSealParams(existing, p)
		computed := digest
		if computed == "" {
			if computed, err = ComputeRunDigest(merged, cases); err != nil {
				return err
			}
		}
		merged.RunDigest = computed
		normalizeRunDefaults(&merged)
		if existing.Sealed {
			if !(merged.RunDigest == existing.RunDigest && merged.StartedAt == existing.StartedAt &&
				(!existing.TelemetryIndexed || merged.TelemetryIndexed) && sameRunContent(existing, merged)) {
				return fmt.Errorf("%w: cannot re-seal run %q with different data", errRunSealed, p.RunID)
			}
			if !existing.TelemetryIndexed && merged.TelemetryIndexed {
				if _, err := tx.ExecContext(ctx, `UPDATE runs SET telemetry_indexed = 1, updated_at = ? WHERE run_id = ? AND sealed = 1;`, merged.UpdatedAt, p.RunID); err != nil {
					return err
				}
			}
			sealedDigest = existing.RunDigest
			return nil
		}
		if err := upsertRunTx(ctx, tx, merged); err != nil {
			return err
		}
		sealedDigest = computed
		return nil
	})
	if err != nil {
		return "", err
	}
	_ = w.db.ReleaseMemoryForModel(ctx)
	return sealedDigest, nil
}

func applyRunSealParams(m RunRecord, p RunSealParams) RunRecord {
	m.Status, m.Completeness, m.StopReason = defStr(p.Status, m.Status), defStr(p.Completeness, m.Completeness), defStr(p.StopReason, m.StopReason)
	m.PassedCases, m.ValidCases, m.TotalCases = p.PassedCases, p.ValidCases, p.TotalCases
	m.PassRate, m.DecodeTPS, m.OutputTPS, m.PrefillTPS = p.PassRate, p.DecodeTPS, p.OutputTPS, p.PrefillTPS
	m.LatencyP50MS, m.LatencyP95MS, m.PeakMemoryBytes, m.PeakGPUMemoryBytes = p.LatencyP50MS, p.LatencyP95MS, p.PeakMemoryBytes, p.PeakGPUMemoryBytes
	m.FinishedAt = defStr(p.FinishedAt, defStr(m.FinishedAt, nowUTC()))
	m.ScorerVersion, m.BundleVersion = defStr(p.ScorerVersion, m.ScorerVersion), defStr(p.BundleVersion, m.BundleVersion)
	m.TelemetryIndexed, m.ResumableByEvents = m.TelemetryIndexed || p.TelemetryIndexed, p.ResumableByEvents
	m.L05StatsJSON, m.StartupParamsJSON = defStr(p.L05StatsJSON, m.L05StatsJSON), defStr(p.StartupParamsJSON, m.StartupParamsJSON)
	m.EnvSnapshotJSON, m.ConfigSnapshotJSON = defStr(p.EnvSnapshotJSON, m.EnvSnapshotJSON), defStr(p.ConfigSnapshotJSON, m.ConfigSnapshotJSON)
	m.LimitationsJSON, m.CategoryScoresJSON, m.SummaryJSON = defStr(p.LimitationsJSON, m.LimitationsJSON), defStr(p.CategoryScoresJSON, m.CategoryScoresJSON), defStr(p.SummaryJSON, m.SummaryJSON)
	m.AgentID, m.AgentMetricsJSON = defStr(p.AgentID, m.AgentID), defStr(p.AgentMetricsJSON, m.AgentMetricsJSON)
	if p.SourceMTimeNS > 0 {
		m.SourceMTimeNS = p.SourceMTimeNS
	}
	m.Sealed, m.UpdatedAt = true, nowUTC()
	return m
}

func getRunWithQuerier(ctx context.Context, q rowQuerier, runID string) (RunRecord, bool, error) {
	return queryOne(ctx, q, `SELECT `+runSelectCols+` FROM runs WHERE run_id = ?;`, func(row *sql.Row) (RunRecord, error) {
		var r RunRecord
		return r, row.Scan(r.fieldPtrs()...)
	}, runID)
}

func (w *WorkspaceDB) GetRun(ctx context.Context, runID string) (RunRecord, bool, error) {
	if err := w.checkOpen(); err != nil {
		return RunRecord{}, false, err
	}
	return getRunWithQuerier(ctx, w.db.Reader, runID)
}

func (w *WorkspaceDB) GetRunByPath(ctx context.Context, runPath string) (RunRecord, bool, error) {
	if err := w.checkOpen(); err != nil {
		return RunRecord{}, false, err
	}
	return queryOne(ctx, w.db.Reader, `SELECT `+runSelectCols+` FROM runs WHERE run_path = ?;`, func(row *sql.Row) (RunRecord, error) {
		var r RunRecord
		return r, row.Scan(r.fieldPtrs()...)
	}, runPath)
}

func (w *WorkspaceDB) ListRuns(ctx context.Context, opts RunListOptions) ([]RunRecord, error) {
	if err := w.checkOpen(); err != nil {
		return nil, err
	}
	var conds []string
	var args []any
	if opts.BatchID != "" {
		conds, args = append(conds, "batch_id = ?"), append(args, opts.BatchID)
	} else if opts.OnlyStandalone {
		conds = append(conds, "batch_id = ''")
	}
	if opts.SealedOnly {
		conds = append(conds, "sealed = 1")
	}
	if opts.ExcludeAgentBench {
		conds = append(conds, "is_agent_bench = 0")
	} else if opts.OnlyAgentBench {
		conds = append(conds, "is_agent_bench = 1")
	}
	q := `SELECT ` + runSelectCols + ` FROM runs`
	if len(conds) > 0 {
		q += ` WHERE ` + strings.Join(conds, " AND ")
	}
	q += ` ORDER BY started_at DESC, finished_at DESC, run_id DESC`
	if opts.Limit > 0 {
		q, args = q+` LIMIT ?`, append(args, opts.Limit)
		if opts.Offset > 0 {
			q, args = q+` OFFSET ?`, append(args, opts.Offset)
		}
	} else if opts.Offset > 0 {
		q, args = q+` LIMIT -1 OFFSET ?`, append(args, opts.Offset)
	}
	return queryList(ctx, w.db.Reader, opts.Budget, q+";", func(rows *sql.Rows) (RunRecord, int64, error) {
		var r RunRecord
		err := rows.Scan(r.fieldPtrs()...)
		sz := int64(len(r.RunID) + len(r.RunPath) + len(r.SummaryJSON) + len(r.ConfigSnapshotJSON) +
			len(r.EnvSnapshotJSON) + len(r.StartupParamsJSON) + len(r.L05StatsJSON) + len(r.CategoryScoresJSON) + 256)
		return r, sz, err
	}, args...)
}

func (w *WorkspaceDB) ListRunCases(ctx context.Context, runID string, budget Budget) ([]RunCaseRecord, error) {
	if err := w.checkOpen(); err != nil {
		return nil, err
	}
	return listRunCasesWithQuerier(ctx, w.db.Reader, runID, budget)
}

func listRunCasesWithQuerier(ctx context.Context, q rowQuerier, runID string, budget Budget) ([]RunCaseRecord, error) {
	return queryList(ctx, q, budget, `SELECT `+caseSelectCols+` FROM run_cases WHERE run_id = ? ORDER BY ord ASC;`, func(rows *sql.Rows) (RunCaseRecord, int64, error) {
		var c RunCaseRecord
		err := rows.Scan(c.fieldPtrs()...)
		sz := int64(len(c.CaseID) + len(c.ResponseText) + len(c.ReasoningText) + len(c.ScoreDetailJSON) + len(c.TimingsJSON) + len(c.PayloadJSON) + 192)
		return c, sz, err
	}, runID)
}

func (w *WorkspaceDB) ListRunTelemetry(ctx context.Context, runID string, budget Budget) ([]RunTelemetryRecord, error) {
	if err := w.checkOpen(); err != nil {
		return nil, err
	}
	return queryList(ctx, w.db.Reader, budget, `SELECT `+telemetrySelectCols+` FROM run_telemetry WHERE run_id = ? ORDER BY seq ASC;`, func(rows *sql.Rows) (RunTelemetryRecord, int64, error) {
		var t RunTelemetryRecord
		err := rows.Scan(t.fieldPtrs()...)
		return t, int64(len(t.PayloadJSON) + 128), err
	}, runID)
}

func (w *WorkspaceDB) DeleteRun(ctx context.Context, runID string) error {
	return w.execWrite(ctx, `DELETE FROM runs WHERE run_id = ?;`, runID)
}
