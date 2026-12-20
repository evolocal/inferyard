package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
)

var errRunSealed = errors.New("store: run is sealed")

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// RunRecord represents one structured benchmark run row in workspace.db `runs`.
type RunRecord struct {
	RunID              string
	BatchID            string
	RunPath            string
	RunDigest          string
	BundleID           string
	BundleVersion      string
	BundleSHA256       string
	ModelName          string
	ModelPath          string
	ServedModel        string
	EngineName         string
	EngineFamily       string
	Backend            string
	ContextSize        int64
	ReasoningMode      string
	Kind               string
	Relation           string
	ParentRunID        string
	TrialID            string
	PlanSHA256         string
	ExecutionMode      string
	Diagnostic         bool
	ScorerVersion      string
	Status             string
	Completeness       string
	StopReason         string
	Sealed             bool
	TelemetryIndexed   bool
	ResumableByEvents  bool
	IsContextSpeed     bool
	PassedCases        int64
	ValidCases         int64
	TotalCases         int64
	PassRate           *float64
	DecodeTPS          *float64
	OutputTPS          *float64
	PrefillTPS         *float64
	LatencyP50MS       *float64
	LatencyP95MS       *float64
	PeakMemoryBytes    *int64
	PeakGPUMemoryBytes *int64
	StartedAt          string
	FinishedAt         string
	L05StatsJSON       string
	StartupParamsJSON  string
	EnvSnapshotJSON    string
	ConfigSnapshotJSON string
	LimitationsJSON    string
	CategoryScoresJSON string
	PlanTrialsJSON     string
	SummaryJSON        string
	SourceMTimeNS      int64
	UpdatedAt          string
}

// RunCaseRecord represents one formal case execution & scoring row in workspace.db `run_cases`.
type RunCaseRecord struct {
	RunID            string
	Ord              int
	CaseID           string
	RequestID        string
	Category         string
	ExecutionState   string
	QualityState     string
	Passed           *bool
	PromptTokens     *int64
	CompletionTokens *int64
	TTFTMS           *float64
	DecodeTPS        *float64
	OutputTPS        *float64
	DurationMS       *float64
	TSendNS          *int64
	TFirstContentNS  *int64
	TFirstAnswerNS   *int64
	TTerminalNS      *int64
	TokenSource      string
	TokenScope       string
	RawFinishReason  string
	ErrorCategory    string
	Redacted         bool
	ResponseText     string
	ReasoningText    string
	ScoreDetailJSON  string
	TimingsJSON      string
	PayloadJSON      string
}

// RunTelemetryRecord represents one scalar telemetry sample in workspace.db `run_telemetry`.
type RunTelemetryRecord struct {
	RunID       string
	Seq         int64
	RecordedAt  string
	Phase       string
	RequestID   string
	MetricName  string
	Source      string
	ClockID     string
	MonotonicNS *int64
	CPUPct      *float64
	RSSBytes    *int64
	VRAMBytes   *int64
	GPUUtilPct  *float64
	PowerWatts  *float64
	PayloadJSON string
}

// RunSealParams supplies aggregate metrics and snapshots when sealing a run in workspace.db.
type RunSealParams struct {
	RunID              string
	Status             string
	Completeness       string
	StopReason         string
	PassedCases        int64
	ValidCases         int64
	TotalCases         int64
	PassRate           *float64
	DecodeTPS          *float64
	OutputTPS          *float64
	PrefillTPS         *float64
	LatencyP50MS       *float64
	LatencyP95MS       *float64
	PeakMemoryBytes    *int64
	PeakGPUMemoryBytes *int64
	FinishedAt         string
	ScorerVersion      string
	BundleVersion      string
	TelemetryIndexed   bool
	ResumableByEvents  bool
	L05StatsJSON       string
	StartupParamsJSON  string
	EnvSnapshotJSON    string
	ConfigSnapshotJSON string
	LimitationsJSON    string
	CategoryScoresJSON string
	SummaryJSON        string
	SourceMTimeNS      int64
	// RunDigest optionally supplies a pre-validated 64-hex digest. When empty, SealRun
	// computes it deterministically over stable run and case fields via ComputeRunDigest.
	RunDigest string
}

// RunListOptions filters and bounds ListRuns queries.
type RunListOptions struct {
	Budget              Budget
	Offset              int
	Limit               int
	BatchID             string
	OnlyStandalone      bool
	SealedOnly          bool
	ExcludeContextSpeed bool
}

// RunCaseScoreUpdate updates scoring columns for a single case during lightweight offline rescore.
type RunCaseScoreUpdate struct {
	Ord             int
	CaseID          string
	QualityState    string
	Passed          *bool
	ScoreDetailJSON string
}

const runColumns = `
	run_id, batch_id, run_path, run_digest,
	bundle_id, bundle_version, bundle_sha256,
	model_name, model_path, served_model,
	engine_name, engine_family, backend,
	context_size, reasoning_mode,
	kind, relation, parent_run_id, trial_id, plan_sha256, execution_mode,
	diagnostic, scorer_version,
	status, completeness, stop_reason, sealed, telemetry_indexed, resumable_by_events, is_context_speed,
	passed_cases, valid_cases, total_cases, pass_rate,
	decode_tps, output_tps, prefill_tps,
	latency_p50_ms, latency_p95_ms, peak_memory_bytes, peak_gpu_memory_bytes,
	started_at, finished_at,
	l05_stats_json, startup_params_json, env_snapshot_json, config_snapshot_json,
	limitations_json, category_scores_json, plan_trials_json, summary_json,
	source_mtime_ns, updated_at`

func normalizeRunDefaults(r *RunRecord) {
	if r.RunPath == "" && r.RunID != "" {
		r.RunPath = "db://runs/" + r.RunID
	}
	if r.Kind == "" {
		r.Kind = "run"
	}
	if r.L05StatsJSON == "" {
		r.L05StatsJSON = "{}"
	}
	if r.StartupParamsJSON == "" {
		r.StartupParamsJSON = "{}"
	}
	if r.EnvSnapshotJSON == "" {
		r.EnvSnapshotJSON = "{}"
	}
	if r.ConfigSnapshotJSON == "" {
		r.ConfigSnapshotJSON = "{}"
	}
	if r.LimitationsJSON == "" {
		r.LimitationsJSON = "[]"
	}
	if r.CategoryScoresJSON == "" {
		r.CategoryScoresJSON = "{}"
	}
	if r.PlanTrialsJSON == "" {
		r.PlanTrialsJSON = "[]"
	}
	if r.SummaryJSON == "" {
		r.SummaryJSON = "{}"
	}
	if r.UpdatedAt == "" {
		r.UpdatedAt = nowUTC()
	}
}

func scanRunRow(scan func(dest ...any) error) (RunRecord, error) {
	var r RunRecord
	var diagInt, sealedInt, telemetryIndexedInt, resumableInt, ctxSpeedInt int
	var passRate, decodeTPS, outputTPS, prefillTPS, latP50, latP95 sql.NullFloat64
	var peakMem, peakGPU sql.NullInt64
	err := scan(
		&r.RunID, &r.BatchID, &r.RunPath, &r.RunDigest,
		&r.BundleID, &r.BundleVersion, &r.BundleSHA256,
		&r.ModelName, &r.ModelPath, &r.ServedModel,
		&r.EngineName, &r.EngineFamily, &r.Backend,
		&r.ContextSize, &r.ReasoningMode,
		&r.Kind, &r.Relation, &r.ParentRunID, &r.TrialID, &r.PlanSHA256, &r.ExecutionMode,
		&diagInt, &r.ScorerVersion,
		&r.Status, &r.Completeness, &r.StopReason, &sealedInt, &telemetryIndexedInt, &resumableInt, &ctxSpeedInt,
		&r.PassedCases, &r.ValidCases, &r.TotalCases, &passRate,
		&decodeTPS, &outputTPS, &prefillTPS,
		&latP50, &latP95, &peakMem, &peakGPU,
		&r.StartedAt, &r.FinishedAt,
		&r.L05StatsJSON, &r.StartupParamsJSON, &r.EnvSnapshotJSON, &r.ConfigSnapshotJSON,
		&r.LimitationsJSON, &r.CategoryScoresJSON, &r.PlanTrialsJSON, &r.SummaryJSON,
		&r.SourceMTimeNS, &r.UpdatedAt,
	)
	if err != nil {
		return RunRecord{}, err
	}
	r.Diagnostic = diagInt != 0
	r.Sealed = sealedInt != 0
	r.TelemetryIndexed = telemetryIndexedInt != 0
	r.ResumableByEvents = resumableInt != 0
	r.IsContextSpeed = ctxSpeedInt != 0
	r.PassRate = nullFloatPtr(passRate)
	r.DecodeTPS = nullFloatPtr(decodeTPS)
	r.OutputTPS = nullFloatPtr(outputTPS)
	r.PrefillTPS = nullFloatPtr(prefillTPS)
	r.LatencyP50MS = nullFloatPtr(latP50)
	r.LatencyP95MS = nullFloatPtr(latP95)
	r.PeakMemoryBytes = nullInt64Ptr(peakMem)
	r.PeakGPUMemoryBytes = nullInt64Ptr(peakGPU)
	return r, nil
}

// ComputeRunDigest computes a deterministic 64-character lowercase hex SHA-256 over the
// stable immutable execution fields of a run and its ordered cases (aligned with
// website-2's 64-hex source_manifest_sha256 contract; intentionally independent of mutable
// rescoring outputs so re-scoring preserves already-submitted idempotency keys).
func ComputeRunDigest(run RunRecord, cases []RunCaseRecord) (string, error) {
	sorted := make([]RunCaseRecord, len(cases))
	copy(sorted, cases)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Ord != sorted[j].Ord {
			return sorted[i].Ord < sorted[j].Ord
		}
		return sorted[i].CaseID < sorted[j].CaseID
	})
	caseDocs := make([]map[string]any, len(sorted))
	for i, c := range sorted {
		caseDocs[i] = map[string]any{
			"ord":               c.Ord,
			"case_id":           c.CaseID,
			"category":          c.Category,
			"execution_state":   c.ExecutionState,
			"raw_finish_reason": c.RawFinishReason,
			"error_category":    c.ErrorCategory,
			"redacted":          c.Redacted,
			"response_text":     c.ResponseText,
			"reasoning_text":    c.ReasoningText,
			"prompt_tokens":     c.PromptTokens,
			"completion_tokens": c.CompletionTokens,
			"t_send_ns":         c.TSendNS,
			"t_terminal_ns":     c.TTerminalNS,
		}
	}
	startupJSON, err := canonicalJSONString(run.StartupParamsJSON, "{}")
	if err != nil {
		return "", fmt.Errorf("store: startup_params_json: %w", err)
	}
	configJSON, err := canonicalJSONString(run.ConfigSnapshotJSON, "{}")
	if err != nil {
		return "", fmt.Errorf("store: config_snapshot_json: %w", err)
	}
	envJSON, err := canonicalJSONString(run.EnvSnapshotJSON, "{}")
	if err != nil {
		return "", fmt.Errorf("store: env_snapshot_json: %w", err)
	}
	l05JSON, err := canonicalJSONString(run.L05StatsJSON, "{}")
	if err != nil {
		return "", fmt.Errorf("store: l05_stats_json: %w", err)
	}
	limitsJSON, err := canonicalJSONString(run.LimitationsJSON, "[]")
	if err != nil {
		return "", fmt.Errorf("store: limitations_json: %w", err)
	}
	doc := map[string]any{
		"digest_version":       1,
		"run_id":               run.RunID,
		"bundle_id":            run.BundleID,
		"bundle_version":       run.BundleVersion,
		"bundle_sha256":        run.BundleSHA256,
		"model_name":           run.ModelName,
		"model_path":           run.ModelPath,
		"engine_name":          run.EngineName,
		"engine_family":        run.EngineFamily,
		"backend":              run.Backend,
		"context_size":         run.ContextSize,
		"reasoning_mode":       run.ReasoningMode,
		"kind":                 run.Kind,
		"relation":             run.Relation,
		"parent_run_id":        run.ParentRunID,
		"trial_id":             run.TrialID,
		"plan_sha256":          run.PlanSHA256,
		"diagnostic":           run.Diagnostic,
		"stop_reason":          run.StopReason,
		"completeness":         run.Completeness,
		"startup_params_json":  startupJSON,
		"config_snapshot_json": configJSON,
		"env_snapshot_json":    envJSON,
		"l05_stats_json":       l05JSON,
		"limitations_json":     limitsJSON,
		"cases":                caseDocs,
	}
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		return "", fmt.Errorf("store: marshal run digest payload: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func canonicalJSONString(raw, fallback string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		trimmed = fallback
	}
	parsed, err := canonicaljson.ParseStrict([]byte(trimmed))
	if err != nil {
		return "", fmt.Errorf("invalid JSON: %w", err)
	}
	out, err := canonicaljson.MarshalCompact(parsed)
	if err != nil {
		return "", fmt.Errorf("marshal canonical JSON: %w", err)
	}
	return string(out), nil
}

// IsValidHexSHA256 reports whether s is a 64-character lowercase hexadecimal string.
func IsValidHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// BeginRun inserts an initial unsealed run row before requests start executing.
func (w *WorkspaceDB) BeginRun(ctx context.Context, r RunRecord) error {
	r.Sealed = false
	if r.Status == "" {
		r.Status = "running"
	}
	if r.StartedAt == "" {
		r.StartedAt = nowUTC()
	}
	return w.UpsertRun(ctx, r)
}

// UpsertRun inserts or replaces one structured run row in workspace.db `runs`.
func (w *WorkspaceDB) UpsertRun(ctx context.Context, r RunRecord) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if strings.TrimSpace(r.RunID) == "" {
		return errors.New("store: run_id is required")
	}
	normalizeRunDefaults(&r)
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		return upsertRunTx(ctx, tx, r)
	})
}

func upsertRunTx(ctx context.Context, tx *sql.Tx, r RunRecord) error {
	var conflictRunID string
	var conflictSealed int
	err := tx.QueryRowContext(ctx, `SELECT run_id, sealed FROM runs WHERE run_path = ? AND run_id <> ?;`, r.RunPath, r.RunID).Scan(&conflictRunID, &conflictSealed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		if conflictSealed != 0 {
			return fmt.Errorf("%w: cannot replace sealed run %q at run_path %q", errRunSealed, conflictRunID, r.RunPath)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM runs WHERE run_id = ? AND sealed = 0;`, conflictRunID); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO runs (
			run_id, batch_id, run_path, run_digest,
			bundle_id, bundle_version, bundle_sha256,
			model_name, model_path, served_model,
			engine_name, engine_family, backend,
			context_size, reasoning_mode,
			kind, relation, parent_run_id, trial_id, plan_sha256, execution_mode,
			diagnostic, scorer_version,
			status, completeness, stop_reason, sealed, telemetry_indexed, resumable_by_events, is_context_speed,
			passed_cases, valid_cases, total_cases, pass_rate,
			decode_tps, output_tps, prefill_tps,
			latency_p50_ms, latency_p95_ms, peak_memory_bytes, peak_gpu_memory_bytes,
			started_at, finished_at,
			l05_stats_json, startup_params_json, env_snapshot_json, config_snapshot_json,
			limitations_json, category_scores_json, plan_trials_json, summary_json,
			source_mtime_ns, updated_at
		) VALUES (
			?, ?, ?, ?,
			?, ?, ?,
			?, ?, ?,
			?, ?, ?,
			?, ?,
			?, ?, ?, ?, ?, ?,
			?, ?,
			?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?,
			?, ?, ?,
			?, ?, ?, ?,
			?, ?,
			?, ?, ?, ?,
			?, ?, ?, ?,
			?, ?
		)
		ON CONFLICT(run_id) DO UPDATE SET
			batch_id = excluded.batch_id,
			run_path = excluded.run_path,
			run_digest = CASE WHEN excluded.run_digest <> '' THEN excluded.run_digest ELSE runs.run_digest END,
			bundle_id = excluded.bundle_id,
			bundle_version = excluded.bundle_version,
			bundle_sha256 = excluded.bundle_sha256,
			model_name = excluded.model_name,
			model_path = excluded.model_path,
			served_model = excluded.served_model,
			engine_name = excluded.engine_name,
			engine_family = excluded.engine_family,
			backend = excluded.backend,
			context_size = excluded.context_size,
			reasoning_mode = excluded.reasoning_mode,
			kind = excluded.kind,
			relation = excluded.relation,
			parent_run_id = excluded.parent_run_id,
			trial_id = excluded.trial_id,
			plan_sha256 = excluded.plan_sha256,
			execution_mode = excluded.execution_mode,
			diagnostic = excluded.diagnostic,
			scorer_version = excluded.scorer_version,
			status = excluded.status,
			completeness = excluded.completeness,
			stop_reason = excluded.stop_reason,
			sealed = excluded.sealed,
			telemetry_indexed = MAX(runs.telemetry_indexed, excluded.telemetry_indexed),
			resumable_by_events = excluded.resumable_by_events,
			is_context_speed = excluded.is_context_speed,
			passed_cases = excluded.passed_cases,
			valid_cases = excluded.valid_cases,
			total_cases = excluded.total_cases,
			pass_rate = excluded.pass_rate,
			decode_tps = excluded.decode_tps,
			output_tps = excluded.output_tps,
			prefill_tps = excluded.prefill_tps,
			latency_p50_ms = excluded.latency_p50_ms,
			latency_p95_ms = excluded.latency_p95_ms,
			peak_memory_bytes = excluded.peak_memory_bytes,
			peak_gpu_memory_bytes = excluded.peak_gpu_memory_bytes,
			started_at = CASE WHEN excluded.started_at <> '' THEN excluded.started_at ELSE runs.started_at END,
			finished_at = excluded.finished_at,
			l05_stats_json = excluded.l05_stats_json,
			startup_params_json = excluded.startup_params_json,
			env_snapshot_json = excluded.env_snapshot_json,
			config_snapshot_json = excluded.config_snapshot_json,
			limitations_json = excluded.limitations_json,
			category_scores_json = excluded.category_scores_json,
			plan_trials_json = excluded.plan_trials_json,
			summary_json = excluded.summary_json,
			source_mtime_ns = excluded.source_mtime_ns,
			updated_at = excluded.updated_at
		WHERE runs.sealed = 0;
	`,
		r.RunID, r.BatchID, r.RunPath, r.RunDigest,
		r.BundleID, r.BundleVersion, r.BundleSHA256,
		r.ModelName, r.ModelPath, r.ServedModel,
		r.EngineName, r.EngineFamily, r.Backend,
		r.ContextSize, r.ReasoningMode,
		r.Kind, r.Relation, r.ParentRunID, r.TrialID, r.PlanSHA256, r.ExecutionMode,
		boolToInt(r.Diagnostic), r.ScorerVersion,
		r.Status, r.Completeness, r.StopReason, boolToInt(r.Sealed), boolToInt(r.TelemetryIndexed), boolToInt(r.ResumableByEvents), boolToInt(r.IsContextSpeed),
		r.PassedCases, r.ValidCases, r.TotalCases, r.PassRate,
		r.DecodeTPS, r.OutputTPS, r.PrefillTPS,
		r.LatencyP50MS, r.LatencyP95MS, r.PeakMemoryBytes, r.PeakGPUMemoryBytes,
		r.StartedAt, r.FinishedAt,
		r.L05StatsJSON, r.StartupParamsJSON, r.EnvSnapshotJSON, r.ConfigSnapshotJSON,
		r.LimitationsJSON, r.CategoryScoresJSON, r.PlanTrialsJSON, r.SummaryJSON,
		r.SourceMTimeNS, r.UpdatedAt,
	)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		existing, found, err := getRunWithQuerier(ctx, tx, r.RunID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("store: upsert run %q affected no rows", r.RunID)
		}
		if existing.Sealed {
			sameRun := r.Sealed &&
				(r.RunDigest == "" || r.RunDigest == existing.RunDigest) &&
				(r.StartedAt == "" || r.StartedAt == existing.StartedAt) &&
				(existing.TelemetryIndexed || !r.TelemetryIndexed) &&
				sameRunContent(existing, r)
			if sameRun {
				return nil
			}
			return fmt.Errorf("%w: cannot overwrite or unseal run %q", errRunSealed, r.RunID)
		}
		return fmt.Errorf("store: upsert run %q affected no rows", r.RunID)
	}
	return nil
}

func sameRunContent(a, b RunRecord) bool {
	return a.BatchID == b.BatchID &&
		a.RunPath == b.RunPath &&
		a.BundleID == b.BundleID &&
		a.BundleVersion == b.BundleVersion &&
		a.BundleSHA256 == b.BundleSHA256 &&
		a.ModelName == b.ModelName &&
		a.ModelPath == b.ModelPath &&
		a.ServedModel == b.ServedModel &&
		a.EngineName == b.EngineName &&
		a.EngineFamily == b.EngineFamily &&
		a.Backend == b.Backend &&
		a.ContextSize == b.ContextSize &&
		a.ReasoningMode == b.ReasoningMode &&
		a.Kind == b.Kind &&
		a.Relation == b.Relation &&
		a.ParentRunID == b.ParentRunID &&
		a.TrialID == b.TrialID &&
		a.PlanSHA256 == b.PlanSHA256 &&
		a.ExecutionMode == b.ExecutionMode &&
		a.Diagnostic == b.Diagnostic &&
		a.ScorerVersion == b.ScorerVersion &&
		a.Status == b.Status &&
		a.Completeness == b.Completeness &&
		a.StopReason == b.StopReason &&
		a.ResumableByEvents == b.ResumableByEvents &&
		a.IsContextSpeed == b.IsContextSpeed &&
		a.PassedCases == b.PassedCases &&
		a.ValidCases == b.ValidCases &&
		a.TotalCases == b.TotalCases &&
		equalFloatPtr(a.PassRate, b.PassRate) &&
		equalFloatPtr(a.DecodeTPS, b.DecodeTPS) &&
		equalFloatPtr(a.OutputTPS, b.OutputTPS) &&
		equalFloatPtr(a.PrefillTPS, b.PrefillTPS) &&
		equalFloatPtr(a.LatencyP50MS, b.LatencyP50MS) &&
		equalFloatPtr(a.LatencyP95MS, b.LatencyP95MS) &&
		equalInt64Ptr(a.PeakMemoryBytes, b.PeakMemoryBytes) &&
		equalInt64Ptr(a.PeakGPUMemoryBytes, b.PeakGPUMemoryBytes) &&
		a.FinishedAt == b.FinishedAt &&
		a.L05StatsJSON == b.L05StatsJSON &&
		a.StartupParamsJSON == b.StartupParamsJSON &&
		a.EnvSnapshotJSON == b.EnvSnapshotJSON &&
		a.ConfigSnapshotJSON == b.ConfigSnapshotJSON &&
		a.LimitationsJSON == b.LimitationsJSON &&
		a.CategoryScoresJSON == b.CategoryScoresJSON &&
		a.PlanTrialsJSON == b.PlanTrialsJSON &&
		a.SummaryJSON == b.SummaryJSON &&
		a.SourceMTimeNS == b.SourceMTimeNS
}

func equalFloatPtr(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// UpsertRunCaseWithTelemetry commits one finished case row and its associated scalar telemetry
// rows in a single outer-boundary write transaction and triggers bounded WAL truncation (512 KiB).
// Must NEVER be called while an inference request is in flight ([t_send_ns, t_terminal_ns]).
func (w *WorkspaceDB) UpsertRunCaseWithTelemetry(ctx context.Context, c RunCaseRecord, telemetry []RunTelemetryRecord) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if strings.TrimSpace(c.RunID) == "" || strings.TrimSpace(c.CaseID) == "" {
		return errors.New("store: run_id and case_id are required")
	}
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := upsertRunCaseTx(ctx, tx, c); err != nil {
			return err
		}
		for _, t := range telemetry {
			if err := insertTelemetryTx(ctx, tx, c.RunID, t); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	_, _ = w.db.MaybeCheckpoint(ctx, DefaultWALTruncateThresholdBytes)
	return nil
}

// UpsertRunCases writes a batch of run_cases rows in a single transaction (used for lazy backfill
// of external CLI runs or syncing missing unexecuted rows at trial seal time).
func (w *WorkspaceDB) UpsertRunCases(ctx context.Context, cases []RunCaseRecord) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if len(cases) == 0 {
		return nil
	}
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, c := range cases {
			if err := upsertRunCaseTx(ctx, tx, c); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	_, _ = w.db.MaybeCheckpoint(ctx, DefaultWALTruncateThresholdBytes)
	return nil
}

func upsertRunCaseTx(ctx context.Context, tx *sql.Tx, c RunCaseRecord) error {
	if c.ScoreDetailJSON == "" {
		c.ScoreDetailJSON = "{}"
	}
	if c.TimingsJSON == "" {
		c.TimingsJSON = "{}"
	}
	if c.PayloadJSON == "" {
		c.PayloadJSON = "{}"
	}
	var passedVal any
	if c.Passed != nil {
		passedVal = boolToInt(*c.Passed)
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO run_cases (
			run_id, ord, case_id, request_id, category,
			execution_state, quality_state, passed,
			prompt_tokens, completion_tokens,
			ttft_ms, decode_tps, output_tps, duration_ms,
			t_send_ns, t_first_content_ns, t_first_answer_ns, t_terminal_ns,
			token_source, token_scope, raw_finish_reason, error_category, redacted,
			response_text, reasoning_text, score_detail_json, timings_json, payload_json
		) VALUES (
			?, ?, ?, ?, ?,
			?, ?, ?,
			?, ?,
			?, ?, ?, ?,
			?, ?, ?, ?,
			?, ?, ?, ?, ?,
			?, ?, ?, ?, ?
		)
		ON CONFLICT(run_id, ord) DO UPDATE SET
			case_id = excluded.case_id,
			request_id = excluded.request_id,
			category = excluded.category,
			execution_state = excluded.execution_state,
			quality_state = excluded.quality_state,
			passed = excluded.passed,
			prompt_tokens = excluded.prompt_tokens,
			completion_tokens = excluded.completion_tokens,
			ttft_ms = excluded.ttft_ms,
			decode_tps = excluded.decode_tps,
			output_tps = excluded.output_tps,
			duration_ms = excluded.duration_ms,
			t_send_ns = excluded.t_send_ns,
			t_first_content_ns = excluded.t_first_content_ns,
			t_first_answer_ns = excluded.t_first_answer_ns,
			t_terminal_ns = excluded.t_terminal_ns,
			token_source = excluded.token_source,
			token_scope = excluded.token_scope,
			raw_finish_reason = excluded.raw_finish_reason,
			error_category = excluded.error_category,
			redacted = excluded.redacted,
			response_text = excluded.response_text,
			reasoning_text = excluded.reasoning_text,
			score_detail_json = excluded.score_detail_json,
			timings_json = excluded.timings_json,
			payload_json = excluded.payload_json;
	`,
		c.RunID, c.Ord, c.CaseID, c.RequestID, c.Category,
		c.ExecutionState, c.QualityState, passedVal,
		c.PromptTokens, c.CompletionTokens,
		c.TTFTMS, c.DecodeTPS, c.OutputTPS, c.DurationMS,
		c.TSendNS, c.TFirstContentNS, c.TFirstAnswerNS, c.TTerminalNS,
		c.TokenSource, c.TokenScope, c.RawFinishReason, c.ErrorCategory, boolToInt(c.Redacted),
		c.ResponseText, c.ReasoningText, c.ScoreDetailJSON, c.TimingsJSON, c.PayloadJSON,
	)
	return err
}

// AppendRunTelemetry appends scalar telemetry samples for a run in a single transaction
// at an outer request/trial boundary.
func (w *WorkspaceDB) AppendRunTelemetry(ctx context.Context, runID string, rows []RunTelemetryRecord) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if len(rows) == 0 {
		return nil
	}
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, t := range rows {
			if err := insertTelemetryTx(ctx, tx, runID, t); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	_, _ = w.db.MaybeCheckpoint(ctx, DefaultWALTruncateThresholdBytes)
	return nil
}

// ReplaceRunTelemetry atomically replaces all run_telemetry rows for runID within one
// write transaction so full sealed-run backfill never leaves stale tail rows behind.
func (w *WorkspaceDB) ReplaceRunTelemetry(ctx context.Context, runID string, rows []RunTelemetryRecord) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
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
	if err != nil {
		return err
	}
	_, _ = w.db.MaybeCheckpoint(ctx, DefaultWALTruncateThresholdBytes)
	return nil
}

func insertTelemetryTx(ctx context.Context, tx *sql.Tx, fallbackRunID string, t RunTelemetryRecord) error {
	rid := t.RunID
	if rid == "" {
		rid = fallbackRunID
	}
	if t.PayloadJSON == "" {
		t.PayloadJSON = "{}"
	}
	if t.RecordedAt == "" {
		t.RecordedAt = nowUTC()
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO run_telemetry (
			run_id, seq, recorded_at, phase, request_id, metric_name, source, clock_id, monotonic_ns,
			cpu_pct, rss_bytes, vram_bytes, gpu_util_pct, power_watts, payload_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(run_id, seq) DO UPDATE SET
			recorded_at = excluded.recorded_at,
			phase = excluded.phase,
			request_id = excluded.request_id,
			metric_name = excluded.metric_name,
			source = excluded.source,
			clock_id = excluded.clock_id,
			monotonic_ns = excluded.monotonic_ns,
			cpu_pct = excluded.cpu_pct,
			rss_bytes = excluded.rss_bytes,
			vram_bytes = excluded.vram_bytes,
			gpu_util_pct = excluded.gpu_util_pct,
			power_watts = excluded.power_watts,
			payload_json = excluded.payload_json;
	`,
		rid, t.Seq, t.RecordedAt, t.Phase, t.RequestID, t.MetricName, t.Source, t.ClockID, t.MonotonicNS,
		t.CPUPct, t.RSSBytes, t.VRAMBytes, t.GPUUtilPct, t.PowerWatts, t.PayloadJSON,
	)
	return err
}

// SealRun persists final summary metrics, snapshots (L05, startup params, env, config, limitations),
// computes a deterministic 64-hex run_digest (when not explicitly provided), marks sealed=1,
// truncates WAL, and shrinks SQLite cache memory.
func (w *WorkspaceDB) SealRun(ctx context.Context, p RunSealParams) (string, error) {
	if w == nil || w.db == nil {
		return "", ErrClosed
	}
	if strings.TrimSpace(p.RunID) == "" {
		return "", errors.New("store: run_id is required to seal")
	}
	digest := strings.ToLower(strings.TrimSpace(p.RunDigest))
	if digest != "" && !IsValidHexSHA256(digest) {
		return "", fmt.Errorf("store: invalid run_digest %q", p.RunDigest)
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
			computed, err = ComputeRunDigest(merged, cases)
			if err != nil {
				return err
			}
		}
		merged.RunDigest = computed
		normalizeRunDefaults(&merged)
		if existing.Sealed {
			sameForReseal := merged.Sealed &&
				merged.RunDigest == existing.RunDigest &&
				merged.StartedAt == existing.StartedAt &&
				(!existing.TelemetryIndexed || merged.TelemetryIndexed) &&
				sameRunContent(existing, merged)
			if !sameForReseal {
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
	_, _, _, _ = w.db.CheckpointTruncate(ctx)
	_ = w.db.ShrinkMemory(ctx)
	return sealedDigest, nil
}

func applyRunSealParams(existing RunRecord, p RunSealParams) RunRecord {
	merged := existing
	if p.Status != "" {
		merged.Status = p.Status
	}
	if p.Completeness != "" {
		merged.Completeness = p.Completeness
	}
	if p.StopReason != "" {
		merged.StopReason = p.StopReason
	}
	merged.PassedCases = p.PassedCases
	merged.ValidCases = p.ValidCases
	merged.TotalCases = p.TotalCases
	merged.PassRate = p.PassRate
	merged.DecodeTPS = p.DecodeTPS
	merged.OutputTPS = p.OutputTPS
	merged.PrefillTPS = p.PrefillTPS
	merged.LatencyP50MS = p.LatencyP50MS
	merged.LatencyP95MS = p.LatencyP95MS
	merged.PeakMemoryBytes = p.PeakMemoryBytes
	merged.PeakGPUMemoryBytes = p.PeakGPUMemoryBytes
	if p.FinishedAt != "" {
		merged.FinishedAt = p.FinishedAt
	} else if merged.FinishedAt == "" {
		merged.FinishedAt = nowUTC()
	}
	if p.ScorerVersion != "" {
		merged.ScorerVersion = p.ScorerVersion
	}
	if p.BundleVersion != "" {
		merged.BundleVersion = p.BundleVersion
	}
	if p.TelemetryIndexed {
		merged.TelemetryIndexed = true
	}
	merged.ResumableByEvents = p.ResumableByEvents
	if p.L05StatsJSON != "" {
		merged.L05StatsJSON = p.L05StatsJSON
	}
	if p.StartupParamsJSON != "" {
		merged.StartupParamsJSON = p.StartupParamsJSON
	}
	if p.EnvSnapshotJSON != "" {
		merged.EnvSnapshotJSON = p.EnvSnapshotJSON
	}
	if p.ConfigSnapshotJSON != "" {
		merged.ConfigSnapshotJSON = p.ConfigSnapshotJSON
	}
	if p.LimitationsJSON != "" {
		merged.LimitationsJSON = p.LimitationsJSON
	}
	if p.CategoryScoresJSON != "" {
		merged.CategoryScoresJSON = p.CategoryScoresJSON
	}
	if p.SummaryJSON != "" {
		merged.SummaryJSON = p.SummaryJSON
	}
	if p.SourceMTimeNS > 0 {
		merged.SourceMTimeNS = p.SourceMTimeNS
	}
	merged.Sealed = true
	merged.UpdatedAt = nowUTC()
	return merged
}

// GetRun retrieves one run row by run_id.
func (w *WorkspaceDB) GetRun(ctx context.Context, runID string) (RunRecord, bool, error) {
	if w == nil || w.db == nil {
		return RunRecord{}, false, ErrClosed
	}
	return getRunWithQuerier(ctx, w.db.Reader, runID)
}

func getRunWithQuerier(ctx context.Context, q rowQuerier, runID string) (RunRecord, bool, error) {
	row := q.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE run_id = ?;`, runID)
	rec, err := scanRunRow(row.Scan)
	if err == sql.ErrNoRows {
		return RunRecord{}, false, nil
	}
	if err != nil {
		return RunRecord{}, false, err
	}
	return rec, true, nil
}

// GetRunByPath retrieves one run row by its canonical run_path.
func (w *WorkspaceDB) GetRunByPath(ctx context.Context, runPath string) (RunRecord, bool, error) {
	if w == nil || w.db == nil {
		return RunRecord{}, false, ErrClosed
	}
	row := w.db.Reader.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE run_path = ?;`, runPath)
	rec, err := scanRunRow(row.Scan)
	if err == sql.ErrNoRows {
		return RunRecord{}, false, nil
	}
	if err != nil {
		return RunRecord{}, false, err
	}
	return rec, true, nil
}

// ListRuns returns structured run rows matching opts with explicit row/byte Budget enforcement.
func (w *WorkspaceDB) ListRuns(ctx context.Context, opts RunListOptions) ([]RunRecord, error) {
	if w == nil || w.db == nil {
		return nil, ErrClosed
	}
	var conds []string
	var args []any
	if opts.BatchID != "" {
		conds = append(conds, "batch_id = ?")
		args = append(args, opts.BatchID)
	} else if opts.OnlyStandalone {
		conds = append(conds, "batch_id = ''")
	}
	if opts.SealedOnly {
		conds = append(conds, "sealed = 1")
	}
	if opts.ExcludeContextSpeed {
		conds = append(conds, "is_context_speed = 0")
	}
	q := `SELECT ` + runColumns + ` FROM runs`
	if len(conds) > 0 {
		q += ` WHERE ` + strings.Join(conds, " AND ")
	}
	q += ` ORDER BY started_at DESC, finished_at DESC, run_id DESC`
	if opts.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, opts.Limit)
		if opts.Offset > 0 {
			q += ` OFFSET ?`
			args = append(args, opts.Offset)
		}
	} else if opts.Offset > 0 {
		q += ` LIMIT -1 OFFSET ?`
		args = append(args, opts.Offset)
	}
	q += `;`

	rows, err := w.db.Reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	tracker := NewBudgetTracker(opts.Budget)
	var out []RunRecord
	for rows.Next() {
		rec, err := scanRunRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		approx := int64(len(rec.RunID) + len(rec.RunPath) + len(rec.SummaryJSON) + len(rec.ConfigSnapshotJSON) +
			len(rec.EnvSnapshotJSON) + len(rec.StartupParamsJSON) + len(rec.L05StatsJSON) + len(rec.CategoryScoresJSON) + 256)
		if err := tracker.AddRow(approx); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// ListRunCases returns all cases of runID ordered by ord ASC, enforcing budget.
func (w *WorkspaceDB) ListRunCases(ctx context.Context, runID string, budget Budget) ([]RunCaseRecord, error) {
	if w == nil || w.db == nil {
		return nil, ErrClosed
	}
	return listRunCasesWithQuerier(ctx, w.db.Reader, runID, budget)
}

func listRunCasesWithQuerier(ctx context.Context, q rowQuerier, runID string, budget Budget) ([]RunCaseRecord, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT
			run_id, ord, case_id, request_id, category,
			execution_state, quality_state, passed,
			prompt_tokens, completion_tokens,
			ttft_ms, decode_tps, output_tps, duration_ms,
			t_send_ns, t_first_content_ns, t_first_answer_ns, t_terminal_ns,
			token_source, token_scope, raw_finish_reason, error_category, redacted,
			response_text, reasoning_text, score_detail_json, timings_json, payload_json
		FROM run_cases
		WHERE run_id = ?
		ORDER BY ord ASC;
	`, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	tracker := NewBudgetTracker(budget)
	var out []RunCaseRecord
	for rows.Next() {
		var c RunCaseRecord
		var passedNull, promptTok, compTok, tSend, tFirstC, tFirstA, tTerm sql.NullInt64
		var ttft, decTPS, outTPS, durMS sql.NullFloat64
		var redactedInt int
		if err := rows.Scan(
			&c.RunID, &c.Ord, &c.CaseID, &c.RequestID, &c.Category,
			&c.ExecutionState, &c.QualityState, &passedNull,
			&promptTok, &compTok,
			&ttft, &decTPS, &outTPS, &durMS,
			&tSend, &tFirstC, &tFirstA, &tTerm,
			&c.TokenSource, &c.TokenScope, &c.RawFinishReason, &c.ErrorCategory, &redactedInt,
			&c.ResponseText, &c.ReasoningText, &c.ScoreDetailJSON, &c.TimingsJSON, &c.PayloadJSON,
		); err != nil {
			return nil, err
		}
		if passedNull.Valid {
			b := passedNull.Int64 != 0
			c.Passed = &b
		}
		c.PromptTokens = nullInt64Ptr(promptTok)
		c.CompletionTokens = nullInt64Ptr(compTok)
		c.TTFTMS = nullFloatPtr(ttft)
		c.DecodeTPS = nullFloatPtr(decTPS)
		c.OutputTPS = nullFloatPtr(outTPS)
		c.DurationMS = nullFloatPtr(durMS)
		c.TSendNS = nullInt64Ptr(tSend)
		c.TFirstContentNS = nullInt64Ptr(tFirstC)
		c.TFirstAnswerNS = nullInt64Ptr(tFirstA)
		c.TTerminalNS = nullInt64Ptr(tTerm)
		c.Redacted = redactedInt != 0
		approx := int64(len(c.CaseID) + len(c.ResponseText) + len(c.ReasoningText) + len(c.ScoreDetailJSON) + len(c.TimingsJSON) + len(c.PayloadJSON) + 192)
		if err := tracker.AddRow(approx); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListRunTelemetry returns scalar telemetry samples of runID ordered by seq ASC, enforcing budget.
func (w *WorkspaceDB) ListRunTelemetry(ctx context.Context, runID string, budget Budget) ([]RunTelemetryRecord, error) {
	if w == nil || w.db == nil {
		return nil, ErrClosed
	}
	rows, err := w.db.Reader.QueryContext(ctx, `
		SELECT
			run_id, seq, recorded_at, phase, request_id, metric_name, source, clock_id, monotonic_ns,
			cpu_pct, rss_bytes, vram_bytes, gpu_util_pct, power_watts, payload_json
		FROM run_telemetry
		WHERE run_id = ?
		ORDER BY seq ASC;
	`, runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	tracker := NewBudgetTracker(budget)
	var out []RunTelemetryRecord
	for rows.Next() {
		var t RunTelemetryRecord
		var monoNS, rss, vram sql.NullInt64
		var cpuPct, gpuUtil, power sql.NullFloat64
		if err := rows.Scan(
			&t.RunID, &t.Seq, &t.RecordedAt, &t.Phase, &t.RequestID, &t.MetricName, &t.Source, &t.ClockID, &monoNS,
			&cpuPct, &rss, &vram, &gpuUtil, &power, &t.PayloadJSON,
		); err != nil {
			return nil, err
		}
		t.MonotonicNS = nullInt64Ptr(monoNS)
		t.CPUPct = nullFloatPtr(cpuPct)
		t.RSSBytes = nullInt64Ptr(rss)
		t.VRAMBytes = nullInt64Ptr(vram)
		t.GPUUtilPct = nullFloatPtr(gpuUtil)
		t.PowerWatts = nullFloatPtr(power)
		if err := tracker.AddRow(int64(len(t.PayloadJSON) + 128)); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// UpdateRunScores atomically applies offline rescore results to run_cases and runs without
// altering runs.run_digest (preserving already-submitted community idempotency keys).
func (w *WorkspaceDB) UpdateRunScores(
	ctx context.Context,
	runID string,
	scorerVersion string,
	passed, valid, total int64,
	passRate *float64,
	categoryScoresJSON string,
	summaryJSON string,
	updates []RunCaseScoreUpdate,
) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	if strings.TrimSpace(runID) == "" {
		return errors.New("store: run_id is required")
	}
	if categoryScoresJSON == "" {
		categoryScoresJSON = "{}"
	}
	ts := nowUTC()
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		var res sql.Result
		var err error
		if summaryJSON != "" {
			res, err = tx.ExecContext(ctx, `
				UPDATE runs
				SET scorer_version = ?, passed_cases = ?, valid_cases = ?, total_cases = ?,
				    pass_rate = ?, category_scores_json = ?, summary_json = ?, updated_at = ?
				WHERE run_id = ?;
			`, scorerVersion, passed, valid, total, passRate, categoryScoresJSON, summaryJSON, ts, runID)
		} else {
			res, err = tx.ExecContext(ctx, `
				UPDATE runs
				SET scorer_version = ?, passed_cases = ?, valid_cases = ?, total_cases = ?,
				    pass_rate = ?, category_scores_json = ?, updated_at = ?
				WHERE run_id = ?;
			`, scorerVersion, passed, valid, total, passRate, categoryScoresJSON, ts, runID)
		}
		if err != nil {
			return err
		}
		runAffected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if runAffected == 0 {
			return fmt.Errorf("store: run %q not found", runID)
		}
		for _, u := range updates {
			var passedVal any
			if u.Passed != nil {
				passedVal = boolToInt(*u.Passed)
			}
			detail := u.ScoreDetailJSON
			if detail == "" {
				detail = "{}"
			}
			caseRes, err := tx.ExecContext(ctx, `
				UPDATE run_cases
				SET quality_state = ?, passed = ?, score_detail_json = ?
				WHERE run_id = ? AND ord = ? AND case_id = ?;
			`, u.QualityState, passedVal, detail, runID, u.Ord, u.CaseID)
			if err != nil {
				return err
			}
			affected, err := caseRes.RowsAffected()
			if err != nil {
				return err
			}
			if affected == 0 {
				return fmt.Errorf("store: run_case not found for run_id=%q ord=%d case_id=%q", runID, u.Ord, u.CaseID)
			}
		}
		return nil
	})
}

// DeleteRun removes a run row (and cascades run_cases + run_telemetry).
func (w *WorkspaceDB) DeleteRun(ctx context.Context, runID string) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM runs WHERE run_id = ?;`, runID)
		return err
	})
}

// DeleteRunByPath removes a run row matching runPath (and cascades run_cases + run_telemetry).
func (w *WorkspaceDB) DeleteRunByPath(ctx context.Context, runPath string) error {
	if w == nil || w.db == nil {
		return ErrClosed
	}
	return w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM runs WHERE run_path = ?;`, runPath)
		return err
	})
}

func nullFloatPtr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	f := v.Float64
	return &f
}

func nullInt64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}
