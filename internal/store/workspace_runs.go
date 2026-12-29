package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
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
	EnvSnapshotJSON, ConfigSnapshotJSON, CategoryScoresJSON                string
	PlanTrialsJSON, SVGOutputsJSON, SummaryJSON                            string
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

type RunDigestExtras struct {
	StartupParamsJSON, ConfigSnapshotJSON, EnvSnapshotJSON, L05StatsJSON, LimitationsJSON string
}

type RunSealParams struct {
	RunID, Status, Completeness, StopReason                                string
	PassedCases, ValidCases, TotalCases                                    int64
	PassRate, DecodeTPS, OutputTPS, PrefillTPS, LatencyP50MS, LatencyP95MS *float64
	PeakMemoryBytes, PeakGPUMemoryBytes                                    *int64
	FinishedAt, ScorerVersion, BundleVersion                               string
	TelemetryIndexed, ResumableByEvents                                    bool
	EnvSnapshotJSON, ConfigSnapshotJSON, CategoryScoresJSON                string
	SVGOutputsJSON, SummaryJSON                                            string
	AgentID, AgentMetricsJSON                                              string
	SourceMTimeNS                                                          int64
	RunDigest                                                              string
}

type RunListOptions struct {
	Budget                                                        Budget
	Offset, Limit                                                 int
	BatchID                                                       string
	OnlyStandalone, SealedOnly, ExcludeAgentBench, OnlyAgentBench bool
}

type packedRunMeta struct {
	RunDigest          string          `json:"rd,omitempty"`
	BundleID           string          `json:"bi,omitempty"`
	BundleVersion      string          `json:"bv,omitempty"`
	BundleSHA256       string          `json:"bs,omitempty"`
	ModelName          string          `json:"mn,omitempty"`
	ModelPath          string          `json:"mp,omitempty"`
	ServedModel        string          `json:"sm,omitempty"`
	EngineName         string          `json:"en,omitempty"`
	EngineFamily       string          `json:"ef,omitempty"`
	Backend            string          `json:"bk,omitempty"`
	ContextSize        int64           `json:"cs,omitempty"`
	ReasoningMode      string          `json:"rm,omitempty"`
	Kind               string          `json:"kd,omitempty"`
	Relation           string          `json:"rl,omitempty"`
	ParentRunID        string          `json:"pr,omitempty"`
	TrialID            string          `json:"ti,omitempty"`
	PlanSHA256         string          `json:"ps,omitempty"`
	ExecutionMode      string          `json:"em,omitempty"`
	Diagnostic         bool            `json:"dg,omitempty"`
	ScorerVersion      string          `json:"sv,omitempty"`
	Status             string          `json:"st,omitempty"`
	Completeness       string          `json:"cm,omitempty"`
	StopReason         string          `json:"sr,omitempty"`
	TelemetryIndexed   bool            `json:"tx,omitempty"`
	ResumableByEvents  bool            `json:"re,omitempty"`
	AgentID            string          `json:"ai,omitempty"`
	AgentMetrics       json.RawMessage `json:"am,omitempty"`
	PassedCases        int64           `json:"pc,omitempty"`
	ValidCases         int64           `json:"vc,omitempty"`
	TotalCases         int64           `json:"tc,omitempty"`
	PassRate           *float64        `json:"pa,omitempty"`
	DecodeTPS          *float64        `json:"dt,omitempty"`
	OutputTPS          *float64        `json:"ot,omitempty"`
	PrefillTPS         *float64        `json:"pt,omitempty"`
	LatencyP50MS       *float64        `json:"l5,omitempty"`
	LatencyP95MS       *float64        `json:"l9,omitempty"`
	PeakMemoryBytes    *int64          `json:"pm,omitempty"`
	PeakGPUMemoryBytes *int64          `json:"pg,omitempty"`
	PlanTrials         json.RawMessage `json:"pl,omitempty"`
	SVGOutputs         json.RawMessage `json:"sg,omitempty"`
	Summary            json.RawMessage `json:"su,omitempty"`
	SourceMTimeNS      int64           `json:"mt,omitempty"`
	UpdatedAt          string          `json:"ua,omitempty"`
}

func encodeRunMetaBlob(r RunRecord) ([]byte, error) {
	m := packedRunMeta{
		RunDigest: r.RunDigest, BundleID: r.BundleID, BundleVersion: r.BundleVersion, BundleSHA256: r.BundleSHA256,
		ModelName: r.ModelName, ModelPath: r.ModelPath, ServedModel: r.ServedModel,
		EngineName: r.EngineName, EngineFamily: r.EngineFamily, Backend: r.Backend,
		ContextSize: r.ContextSize, ReasoningMode: r.ReasoningMode, Kind: r.Kind, Relation: r.Relation,
		ParentRunID: r.ParentRunID, TrialID: r.TrialID, PlanSHA256: r.PlanSHA256, ExecutionMode: r.ExecutionMode,
		Diagnostic: r.Diagnostic, ScorerVersion: r.ScorerVersion, Status: r.Status,
		Completeness: r.Completeness, StopReason: r.StopReason,
		TelemetryIndexed: r.TelemetryIndexed, ResumableByEvents: r.ResumableByEvents,
		AgentID: r.AgentID, AgentMetrics: jsonRawOrNil(r.AgentMetricsJSON, "{}"),
		PassedCases: r.PassedCases, ValidCases: r.ValidCases, TotalCases: r.TotalCases,
		PassRate: r.PassRate, DecodeTPS: r.DecodeTPS, OutputTPS: r.OutputTPS, PrefillTPS: r.PrefillTPS,
		LatencyP50MS: r.LatencyP50MS, LatencyP95MS: r.LatencyP95MS,
		PeakMemoryBytes: r.PeakMemoryBytes, PeakGPUMemoryBytes: r.PeakGPUMemoryBytes,
		PlanTrials: jsonRawOrNil(r.PlanTrialsJSON, "[]"),
		SVGOutputs: jsonRawOrNil(r.SVGOutputsJSON, "[]"),
		SourceMTimeNS: r.SourceMTimeNS, UpdatedAt: r.UpdatedAt,
	}
	if r.IsAgentBench {
		m.Summary = jsonRawOrNil(r.SummaryJSON, "{}")
	}
	raw, err := marshalJSONNoEscape(m)
	if err != nil {
		return nil, err
	}
	return deflateDict(raw)
}

func decodeRunRow(runID, runPath, batchID string, sealed, isAgent bool, startedAt, finishedAt, envJSON, cfgJSON, catJSON string, metaBlob []byte) (RunRecord, error) {
	raw, err := inflateDict(metaBlob)
	if err != nil {
		return RunRecord{}, fmt.Errorf("store: inflate run %s: %w", runID, err)
	}
	var m packedRunMeta
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &m); err != nil {
			return RunRecord{}, fmt.Errorf("store: unmarshal run %s: %w", runID, err)
		}
	}
	r := RunRecord{
		RunID: runID, BatchID: batchID, RunPath: runPath, RunDigest: m.RunDigest,
		BundleID: m.BundleID, BundleVersion: m.BundleVersion, BundleSHA256: m.BundleSHA256,
		ModelName: m.ModelName, ModelPath: m.ModelPath, ServedModel: m.ServedModel,
		EngineName: m.EngineName, EngineFamily: m.EngineFamily, Backend: m.Backend,
		ContextSize: m.ContextSize, ReasoningMode: m.ReasoningMode, Kind: defStr(m.Kind, "run"),
		Relation: m.Relation, ParentRunID: m.ParentRunID, TrialID: m.TrialID, PlanSHA256: m.PlanSHA256,
		ExecutionMode: m.ExecutionMode, Diagnostic: m.Diagnostic, ScorerVersion: m.ScorerVersion,
		Status: m.Status, Completeness: m.Completeness, StopReason: m.StopReason,
		Sealed: sealed, TelemetryIndexed: m.TelemetryIndexed, ResumableByEvents: m.ResumableByEvents,
		IsAgentBench: isAgent, AgentID: m.AgentID, AgentMetricsJSON: rawJSONOrDefault(m.AgentMetrics, "{}"),
		PassedCases: m.PassedCases, ValidCases: m.ValidCases, TotalCases: m.TotalCases,
		PassRate: m.PassRate, DecodeTPS: m.DecodeTPS, OutputTPS: m.OutputTPS, PrefillTPS: m.PrefillTPS,
		LatencyP50MS: m.LatencyP50MS, LatencyP95MS: m.LatencyP95MS,
		PeakMemoryBytes: m.PeakMemoryBytes, PeakGPUMemoryBytes: m.PeakGPUMemoryBytes,
		StartedAt: startedAt, FinishedAt: finishedAt,
		EnvSnapshotJSON: defStr(envJSON, "{}"), ConfigSnapshotJSON: defStr(cfgJSON, "{}"),
		CategoryScoresJSON: defStr(catJSON, "{}"), PlanTrialsJSON: rawJSONOrDefault(m.PlanTrials, "[]"),
		SVGOutputsJSON: rawJSONOrDefault(m.SVGOutputs, ""),
		SummaryJSON:    rawJSONOrDefault(m.Summary, "{}"),
		SourceMTimeNS:  m.SourceMTimeNS, UpdatedAt: m.UpdatedAt,
	}
	return r, nil
}

func normalizeRunDefaults(r *RunRecord) {
	if r.RunPath == "" && r.RunID != "" {
		r.RunPath = "db://runs/" + r.RunID
	}
	r.Kind = defStr(r.Kind, "run")
	r.AgentMetricsJSON = defStr(r.AgentMetricsJSON, "{}")
	r.EnvSnapshotJSON = compactEnvSnapshotJSON(r.EnvSnapshotJSON)
	r.ConfigSnapshotJSON = compactConfigSnapshotJSON(r.ConfigSnapshotJSON)
	r.CategoryScoresJSON = compactCategoryScoresJSON(r.CategoryScoresJSON)
	r.PlanTrialsJSON = defStr(r.PlanTrialsJSON, "[]")
	r.SVGOutputsJSON = rawJSONOrDefault(jsonRawOrNil(r.SVGOutputsJSON, "[]"), "")
	if !r.IsAgentBench {
		r.SummaryJSON = "{}"
	} else {
		r.SummaryJSON = defStr(r.SummaryJSON, "{}")
	}
	r.UpdatedAt = defStr(r.UpdatedAt, nowUTC())
}

func sameRunContent(a, b RunRecord) bool {
	normalizeRunDefaults(&a)
	normalizeRunDefaults(&b)
	a.RunID, a.RunDigest, a.StartedAt, a.Sealed, a.TelemetryIndexed, a.UpdatedAt = "", "", "", false, false, ""
	b.RunID, b.RunDigest, b.StartedAt, b.Sealed, b.TelemetryIndexed, b.UpdatedAt = "", "", "", false, false, ""
	return reflect.DeepEqual(a, b)
}

func ComputeRunDigest(run RunRecord, extras RunDigestExtras, cases []RunCaseRecord) (string, error) {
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
	cfgJSON := defStr(extras.ConfigSnapshotJSON, run.ConfigSnapshotJSON)
	envJSON := defStr(extras.EnvSnapshotJSON, run.EnvSnapshotJSON)
	for _, s := range [][3]string{
		{"startup_params_json", extras.StartupParamsJSON, "{}"},
		{"config_snapshot_json", cfgJSON, "{}"},
		{"env_snapshot_json", envJSON, "{}"},
		{"l05_stats_json", extras.L05StatsJSON, "{}"},
		{"limitations_json", extras.LimitationsJSON, "[]"},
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

func insertRunV6Tx(ctx context.Context, tx *sql.Tx, r RunRecord) error {
	normalizeRunDefaults(&r)
	envID, err := putSharedBlobTx(ctx, tx, []byte(r.EnvSnapshotJSON))
	if err != nil {
		return err
	}
	cfgID, err := putSharedBlobTx(ctx, tx, []byte(r.ConfigSnapshotJSON))
	if err != nil {
		return err
	}
	catID, err := putSharedBlobTx(ctx, tx, []byte(r.CategoryScoresJSON))
	if err != nil {
		return err
	}
	metaBlob, err := encodeRunMetaBlob(r)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO runs (run_id, run_path, batch_id, sealed, is_agent_bench, started_at, finished_at, env_blob_id, cfg_blob_id, cat_blob_id, meta_blob) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(run_id) DO UPDATE SET run_path=excluded.run_path, batch_id=excluded.batch_id, sealed=excluded.sealed, is_agent_bench=excluded.is_agent_bench, started_at=excluded.started_at, finished_at=excluded.finished_at, env_blob_id=excluded.env_blob_id, cfg_blob_id=excluded.cfg_blob_id, cat_blob_id=excluded.cat_blob_id, meta_blob=excluded.meta_blob;`,
		r.RunID, r.RunPath, r.BatchID, boolToInt(r.Sealed), boolToInt(r.IsAgentBench), r.StartedAt, r.FinishedAt, envID, cfgID, catID, metaBlob)
	return err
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
	existing, found, err := getRunWithQuerier(ctx, tx, r.RunID)
	if err != nil {
		return err
	}
	if found {
		if existing.Sealed {
			if r.Sealed && (r.RunDigest == "" || r.RunDigest == existing.RunDigest) &&
				(r.StartedAt == "" || r.StartedAt == existing.StartedAt) &&
				(existing.TelemetryIndexed || !r.TelemetryIndexed) && sameRunContent(existing, r) {
				return nil
			}
			return fmt.Errorf("%w: cannot overwrite or unseal run %q", errRunSealed, r.RunID)
		}
		if r.RunDigest == "" {
			r.RunDigest = existing.RunDigest
		}
		r.TelemetryIndexed = existing.TelemetryIndexed || r.TelemetryIndexed
		if r.StartedAt == "" {
			r.StartedAt = existing.StartedAt
		}
	}
	return insertRunV6Tx(ctx, tx, r)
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
		merged := applyRunSealParams(existing, p)
		computed := digest
		if computed == "" {
			if computed, err = ComputeRunDigest(merged, RunDigestExtras{
				ConfigSnapshotJSON: p.ConfigSnapshotJSON,
				EnvSnapshotJSON:    p.EnvSnapshotJSON,
			}, nil); err != nil {
				return err
			}
		}
		merged.RunDigest = computed
		normalizeRunDefaults(&merged)
		if existing.Sealed {
			backfill := !existing.TelemetryIndexed && merged.TelemetryIndexed
			if !(merged.RunDigest == existing.RunDigest && merged.StartedAt == existing.StartedAt &&
				(!existing.TelemetryIndexed || merged.TelemetryIndexed) && sameRunContent(existing, merged)) {
				return fmt.Errorf("%w: cannot re-seal run %q with different data", errRunSealed, p.RunID)
			}
			if backfill {
				if err := insertRunV6Tx(ctx, tx, merged); err != nil {
					return err
				}
			}
			sealedDigest = existing.RunDigest
			return nil
		}
		if err := insertRunV6Tx(ctx, tx, merged); err != nil {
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
	m.EnvSnapshotJSON, m.ConfigSnapshotJSON = defStr(p.EnvSnapshotJSON, m.EnvSnapshotJSON), defStr(p.ConfigSnapshotJSON, m.ConfigSnapshotJSON)
	m.CategoryScoresJSON = defStr(p.CategoryScoresJSON, m.CategoryScoresJSON)
	m.SVGOutputsJSON = defStr(p.SVGOutputsJSON, m.SVGOutputsJSON)
	if m.IsAgentBench {
		m.SummaryJSON = defStr(p.SummaryJSON, m.SummaryJSON)
	}
	m.AgentID, m.AgentMetricsJSON = defStr(p.AgentID, m.AgentID), defStr(p.AgentMetricsJSON, m.AgentMetricsJSON)
	if p.SourceMTimeNS > 0 {
		m.SourceMTimeNS = p.SourceMTimeNS
	}
	m.Sealed, m.UpdatedAt = true, nowUTC()
	return m
}

type rawRunRow struct {
	runID, runPath, batchID    string
	sealed, isAgent            bool
	startedAt, finishedAt      string
	envID, cfgID, catID        int64
	metaBlob                   []byte
}

func scanSingleRun(ctx context.Context, q rowQuerier, query string, arg any) (RunRecord, bool, error) {
	var rr rawRunRow
	err := q.QueryRowContext(ctx, query, arg).Scan(
		&rr.runID, &rr.runPath, &rr.batchID, &rr.sealed, &rr.isAgent,
		&rr.startedAt, &rr.finishedAt, &rr.envID, &rr.cfgID, &rr.catID, &rr.metaBlob,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return RunRecord{}, false, nil
	}
	if err != nil {
		return RunRecord{}, false, err
	}
	blobs, err := loadSharedBlobsMap(ctx, q, []int64{rr.envID, rr.cfgID, rr.catID})
	if err != nil {
		return RunRecord{}, false, err
	}
	rec, err := decodeRunRow(rr.runID, rr.runPath, rr.batchID, rr.sealed, rr.isAgent, rr.startedAt, rr.finishedAt, blobs[rr.envID], blobs[rr.cfgID], blobs[rr.catID], rr.metaBlob)
	return rec, err == nil, err
}

const runRowSelect = `SELECT run_id, run_path, batch_id, sealed, is_agent_bench, started_at, finished_at, env_blob_id, cfg_blob_id, cat_blob_id, meta_blob FROM runs`

func getRunWithQuerier(ctx context.Context, q rowQuerier, runID string) (RunRecord, bool, error) {
	return scanSingleRun(ctx, q, runRowSelect+` WHERE run_id = ?;`, runID)
}

func (w *WorkspaceDB) GetRun(ctx context.Context, runID string) (RunRecord, bool, error) {
	var out RunRecord
	var found bool
	err := w.withReadTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, found, err = getRunWithQuerier(ctx, tx, runID)
		return err
	})
	return out, found, err
}

func (w *WorkspaceDB) GetRunByPath(ctx context.Context, runPath string) (RunRecord, bool, error) {
	var out RunRecord
	var found bool
	err := w.withReadTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, found, err = scanSingleRun(ctx, tx, runRowSelect+` WHERE run_path = ?;`, runPath)
		return err
	})
	return out, found, err
}

func (w *WorkspaceDB) ListRuns(ctx context.Context, opts RunListOptions) ([]RunRecord, error) {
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
	q := runRowSelect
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
	var out []RunRecord
	err := w.withReadTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, q+";", args...)
		if err != nil {
			return err
		}
		var rawRows []rawRunRow
		var blobIDs []int64
		for rows.Next() {
			var rr rawRunRow
			if err := rows.Scan(&rr.runID, &rr.runPath, &rr.batchID, &rr.sealed, &rr.isAgent,
				&rr.startedAt, &rr.finishedAt, &rr.envID, &rr.cfgID, &rr.catID, &rr.metaBlob); err != nil {
				_ = rows.Close()
				return err
			}
			rawRows = append(rawRows, rr)
			blobIDs = append(blobIDs, rr.envID, rr.cfgID, rr.catID)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
		blobs, err := loadSharedBlobsMap(ctx, tx, blobIDs)
		if err != nil {
			return err
		}
		bc := budgetCounter{limit: opts.Budget}
		out = make([]RunRecord, 0, len(rawRows))
		for _, rr := range rawRows {
			rec, err := decodeRunRow(rr.runID, rr.runPath, rr.batchID, rr.sealed, rr.isAgent, rr.startedAt, rr.finishedAt, blobs[rr.envID], blobs[rr.cfgID], blobs[rr.catID], rr.metaBlob)
			if err != nil {
				return err
			}
			sz := int64(len(rec.RunID) + len(rec.RunPath) + len(rec.SummaryJSON) + len(rec.ConfigSnapshotJSON) + len(rec.EnvSnapshotJSON) + len(rec.CategoryScoresJSON) + 256)
			if err := bc.add(sz); err != nil {
				return err
			}
			out = append(out, rec)
		}
		return nil
	})
	return out, err
}

func (w *WorkspaceDB) DeleteRun(ctx context.Context, runID string) error {
	if err := w.checkOpen(); err != nil {
		return err
	}
	if err := w.db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM runs WHERE run_id = ?;`, runID); err != nil {
			return err
		}
		return pruneOrphanSharedBlobsTx(ctx, tx)
	}); err != nil {
		return err
	}
	_ = w.db.withOpenRLock(func() error {
		_, _ = w.db.Writer.ExecContext(ctx, "PRAGMA incremental_vacuum(256);")
		return nil
	})
	return nil
}
