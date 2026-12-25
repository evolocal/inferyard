package matrix

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/store"
)

const (
	matrixDBFileName            = "matrix.db"
	matrixDBOpTimeout           = 5 * time.Second
	matrixLedgerMigratedMetaKey = "migrated:tuning_ledger"
)

type matrixState struct {
	StartedAt      string
	Trials         map[string]map[string]any
	Smoke          map[string]map[string]any
	CaseQualities  map[string]map[string]string
	LedgerRecorded map[string]bool
}

type matrixStateStore struct {
	db                           *store.WorkspaceDB
	owned                        bool
	matrixID, outDir, planSHA256 string
}

func matrixDBPath(outDir string) string { return filepath.Join(outDir, NodeStateDir, matrixDBFileName) }

func resolveMatrixID(plan map[string]any, outDir string) string {
	if rid := strings.TrimSpace(asString(plan["run_id"])); rid != "" {
		return rid
	}
	return filepath.Base(filepath.Clean(outDir))
}

func computePlanSHA256(effectivePlan map[string]any) string {
	raw, err := canonicaljson.Marshal(normalizePlanNumbers(effectivePlan), canonicaljson.Options{})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func cleanMatrixOutDir(outDir string) string {
	if resolved, err := evidence.ResolvePath(outDir); err == nil && resolved != "" {
		return resolved
	}
	return filepath.Clean(outDir)
}

func openMatrixStateStore(outDir, matrixID, planSHA string, provided *store.WorkspaceDB) (*matrixStateStore, error) {
	normDir := cleanMatrixOutDir(outDir)
	if provided != nil {
		return &matrixStateStore{db: provided, matrixID: matrixID, outDir: normDir, planSHA256: planSHA}, nil
	}
	if err := os.MkdirAll(filepath.Join(outDir, NodeStateDir), 0o755); err != nil {
		return nil, err
	}
	wdb, err := store.OpenWorkspaceDBAt(matrixDBPath(outDir), store.OpenOptions{SynchronousFull: true, AllowDeleteFallback: true})
	if err != nil {
		return nil, err
	}
	return &matrixStateStore{db: wdb, owned: true, matrixID: matrixID, outDir: normDir, planSHA256: planSHA}, nil
}

func (s *matrixStateStore) Close() {
	if s != nil && s.owned && s.db != nil {
		_ = s.db.Close()
		s.db = nil
	}
}

func withMatrixDBTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil || ctx.Err() != nil {
		return context.WithTimeout(context.Background(), matrixDBOpTimeout)
	}
	return context.WithTimeout(ctx, matrixDBOpTimeout)
}

func (s *matrixStateStore) loadState(ctx context.Context) (*matrixState, bool, error) {
	if s == nil || s.db == nil {
		return nil, false, nil
	}
	opCtx, cancel := withMatrixDBTimeout(ctx)
	defer cancel()
	runRow, found, err := s.db.GetMatrixRun(opCtx, s.matrixID)
	if err != nil {
		return nil, false, err
	}
	if !found {
		if runRow, found, err = s.db.GetMatrixRunByOutputDir(opCtx, s.outDir); err != nil || !found {
			return nil, false, err
		}
	}
	if (s.planSHA256 != "" || runRow.PlanSHA256 != "") && runRow.PlanSHA256 != s.planSHA256 {
		return nil, false, &MatrixBlockedError{Reason: "matrix_plan_mismatch"}
	}
	st := newMatrixState("")
	if strings.TrimSpace(runRow.PayloadJSON) != "" {
		parsed, err := canonicaljson.ParseStrict([]byte(runRow.PayloadJSON))
		if err != nil {
			return nil, false, err
		}
		if doc, ok := parsed.(map[string]any); ok {
			st.StartedAt = asString(doc["started_at"])
			for k, v := range asMap(doc["smoke"]) {
				if m := asMap(v); m != nil {
					st.Smoke[k] = m
				}
			}
			for k, v := range asMap(doc["ledger_recorded"]) {
				if asBool(v) {
					st.LedgerRecorded[k] = true
				}
			}
		}
	}
	trialRows, err := s.db.ListMatrixTrials(opCtx, runRow.MatrixID)
	if err != nil {
		return nil, false, err
	}
	for _, tr := range trialRows {
		if strings.TrimSpace(tr.PayloadJSON) == "" {
			continue
		}
		parsed, err := canonicaljson.ParseStrict([]byte(tr.PayloadJSON))
		if err != nil {
			return nil, false, err
		}
		obj, ok := parsed.(map[string]any)
		if !ok {
			continue
		}
		rec := asMap(obj["record"])
		if rec == nil {
			rec = obj
		}
		normalizeAgentBenchTrialFields(rec)
		st.Trials[tr.TrialID] = rec
		if cqMap := asMap(obj["case_qualities"]); len(cqMap) > 0 {
			qual := make(map[string]string, len(cqMap))
			for cid, qv := range cqMap {
				if qs := asString(qv); qs != "" {
					qual[cid] = qs
				}
			}
			if len(qual) > 0 {
				st.CaseQualities[tr.TrialID] = qual
			}
		}
	}
	return st, true, nil
}

func (s *matrixStateStore) runRow(status string, st *matrixState) (store.MatrixRunRow, error) {
	raw, err := json.Marshal(struct {
		StartedAt      string                    `json:"started_at"`
		Smoke          map[string]map[string]any `json:"smoke,omitempty"`
		LedgerRecorded map[string]bool           `json:"ledger_recorded,omitempty"`
	}{st.StartedAt, st.Smoke, st.LedgerRecorded})
	if err != nil {
		return store.MatrixRunRow{}, err
	}
	return store.MatrixRunRow{
		MatrixID: s.matrixID, OutputDir: s.outDir, Status: status,
		PlanSHA256: s.planSHA256, CreatedAt: st.StartedAt, PayloadJSON: string(raw),
	}, nil
}

func (s *matrixStateStore) trialRow(trialID string, rec map[string]any, cq map[string]string) (store.MatrixTrialRow, error) {
	raw, err := json.Marshal(struct {
		Record        map[string]any    `json:"record"`
		CaseQualities map[string]string `json:"case_qualities,omitempty"`
	}{rec, cq})
	if err != nil {
		return store.MatrixTrialRow{}, err
	}
	return store.MatrixTrialRow{
		MatrixID: s.matrixID, TrialID: trialID, Attempt: 1,
		Status: asString(rec["status"]), RunID: asString(rec["run_id"]), PayloadJSON: string(raw),
	}, nil
}

func (s *matrixStateStore) saveAll(ctx context.Context, status string, st *matrixState, trials []Trial) error {
	if s == nil || s.db == nil {
		return nil
	}
	runRow, err := s.runRow(status, st)
	if err != nil {
		return err
	}
	rows := make([]store.MatrixTrialRow, 0, len(trials))
	for _, tr := range trials {
		if rec := st.Trials[tr.TrialID]; rec != nil {
			row, err := s.trialRow(tr.TrialID, rec, st.CaseQualities[tr.TrialID])
			if err != nil {
				return err
			}
			rows = append(rows, row)
		}
	}
	opCtx, cancel := withMatrixDBTimeout(ctx)
	defer cancel()
	return s.db.UpsertMatrixRunWithTrials(opCtx, runRow, rows)
}

func (s *matrixStateStore) saveRunHeader(ctx context.Context, status string, st *matrixState) error {
	if s == nil || s.db == nil {
		return nil
	}
	row, err := s.runRow(status, st)
	if err != nil {
		return err
	}
	opCtx, cancel := withMatrixDBTimeout(ctx)
	defer cancel()
	return s.db.UpsertMatrixRun(opCtx, row)
}

func (s *matrixStateStore) saveTrial(ctx context.Context, trialID string, rec map[string]any, cq map[string]string) error {
	if s == nil || s.db == nil {
		return nil
	}
	row, err := s.trialRow(trialID, rec, cq)
	if err != nil {
		return err
	}
	opCtx, cancel := withMatrixDBTimeout(ctx)
	defer cancel()
	return s.db.UpsertMatrixTrial(opCtx, row)
}

func readMatrixProgressFromDB(outDir string) (any, bool) {
	dbPath := matrixDBPath(outDir)
	if !isRegularNoSymlinkFile(dbPath) {
		return nil, false
	}
	wdb, err := store.OpenWorkspaceDBAt(dbPath, store.OpenOptions{AllowDeleteFallback: true, Integrity: store.CheckNone})
	if err != nil {
		return nil, false
	}
	defer func() { _ = wdb.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	runRow, found, err := wdb.GetMatrixRunByOutputDir(ctx, cleanMatrixOutDir(outDir))
	if err != nil || !found {
		runRow, found, err = wdb.GetMatrixRunByOutputDir(ctx, filepath.Clean(outDir))
	}
	if err != nil || !found {
		if planDoc := readOptionalJSONDict(filepath.Join(outDir, "matrix-plan.json")); planDoc != nil {
			if rid := strings.TrimSpace(asString(planDoc["run_id"])); rid != "" {
				runRow, found, err = wdb.GetMatrixRun(ctx, rid)
			}
		}
		if err != nil || !found {
			return nil, false
		}
	}
	trials, err := wdb.ListMatrixTrials(ctx, runRow.MatrixID)
	if err != nil {
		return nil, false
	}
	counts := map[string]int{"done": 0, "failed": 0, "smoke_blocked": 0, "running": 0, "pending": 0}
	for _, tr := range trials {
		if _, ok := counts[tr.Status]; ok {
			counts[tr.Status]++
		}
	}
	return counts, true
}

func newMatrixState(startedAt string) *matrixState {
	return &matrixState{
		StartedAt:      startedAt,
		Trials:         map[string]map[string]any{},
		Smoke:          map[string]map[string]any{},
		CaseQualities:  map[string]map[string]string{},
		LedgerRecorded: map[string]bool{},
	}
}

// readLegacyStateFile provides minimal read-only compatibility when an external caller seeds
// only legacy state.json without matrix.db (writes always go exclusively to SQLite matrix.db).
func readLegacyStateFile(path string) (*matrixState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, err
	}
	doc, ok := parsed.(map[string]any)
	if !ok {
		return nil, errors.New("invalid state.json")
	}
	st := newMatrixState(asString(doc["started_at"]))
	for k, v := range asMap(doc["trials"]) {
		if m := asMap(v); m != nil {
			normalizeAgentBenchTrialFields(m)
			st.Trials[k] = m
		}
	}
	for k, v := range asMap(doc["smoke"]) {
		if m := asMap(v); m != nil {
			st.Smoke[k] = m
		}
	}
	return st, nil
}

func openOutput(ctx context.Context, plan map[string]any, outDir string, deps MatrixDeps) (*matrixState, *matrixStateStore, map[string]any, error) {
	effective := make(map[string]any, len(plan)+1)
	for k, v := range plan {
		effective[k] = v
	}
	effective["reasoning_mode"] = effectiveReasoningMode(plan)
	planSHA, matrixID := computePlanSHA256(effective), resolveMatrixID(plan, outDir)

	frozenPath := filepath.Join(outDir, "matrix-plan.json")
	if info, err := os.Stat(frozenPath); err == nil && info.Mode().IsRegular() {
		rawFrozen, err := os.ReadFile(frozenPath)
		if err != nil {
			return nil, nil, nil, err
		}
		parsedFrozen, err := canonicaljson.ParseStrict(rawFrozen)
		if err != nil {
			return nil, nil, nil, &MatrixBlockedError{Reason: "matrix_plan_mismatch"}
		}
		a, err1 := canonicaljson.Marshal(normalizePlanNumbers(parsedFrozen), canonicaljson.Options{})
		b, err2 := canonicaljson.Marshal(normalizePlanNumbers(effective), canonicaljson.Options{})
		if err1 != nil || err2 != nil || !bytes.Equal(a, b) {
			return nil, nil, nil, &MatrixBlockedError{Reason: "matrix_plan_mismatch"}
		}
		// Idempotent re-entry on a completed (including --prune-raw) run preserves its summary without recreating matrix.db.
		if preserved, ok := loadPreservedCompleteSummary(outDir, asString(plan["run_id"])); ok {
			return nil, nil, preserved, nil
		}
		ms, err := openMatrixStateStore(outDir, matrixID, planSHA, deps.Store)
		if err != nil {
			return nil, nil, nil, err
		}
		st, found, err := ms.loadState(ctx)
		if err != nil {
			ms.Close()
			return nil, nil, nil, err
		}
		if found {
			return st, ms, nil, nil
		}
		if legacy, lErr := readLegacyStateFile(filepath.Join(outDir, "state.json")); lErr == nil {
			return legacy, ms, nil, nil
		} else {
			ms.Close()
			return nil, nil, nil, lErr
		}
	}

	if entries, err := os.ReadDir(outDir); err == nil {
		for _, entry := range entries {
			if !privateEntries[entry.Name()] {
				return nil, nil, nil, &MatrixBlockedError{Reason: "output_not_empty"}
			}
		}
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, nil, nil, err
	}
	if err := writePrettyJSON(frozenPath, effective); err != nil {
		return nil, nil, nil, err
	}
	ms, err := openMatrixStateStore(outDir, matrixID, planSHA, deps.Store)
	if err != nil {
		return nil, nil, nil, err
	}
	return newMatrixState(nowISO(deps.Now)), ms, nil, nil
}

func nowISO(nowFn func() time.Time) string {
	if nowFn == nil {
		nowFn = time.Now
	}
	return nowFn().UTC().Format(time.RFC3339)
}

func logMatrix(w io.Writer, msg string) {
	if w == nil {
		w = os.Stderr
	}
	_, _ = fmt.Fprintf(w, "[matrix] %s\n", msg)
}

func writePrettyJSON(path string, value any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return err
	}
	return evidence.AtomicBytes(path, buf.Bytes())
}

func nullableNonEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func normalizeAgentBenchTrialFields(m map[string]any) {
	if !isAgentBenchSuite(asString(m["suite"])) {
		return
	}
	for _, ck := range []string{"prefill_tokens_per_second", "prefill_time_seconds", "prompt_tokens", "valid_samples", "agent_id", "scenario_id", "context_tier", "agent_metrics"} {
		if _, exists := m[ck]; !exists {
			m[ck] = nil
		}
	}
}

func buildTrialParams(plan map[string]any, trial Trial, suite string) map[string]any {
	params := map[string]any{
		"model_path": trial.Model.Path, "model_name": trial.Model.Name,
		"engine_path": trial.Engine.Path, "engine_name": trial.Engine.Name,
		"bundles": []string{suite}, "context_size": trial.ContextSize,
		"reasoning_mode": effectiveReasoningMode(plan),
	}
	if trial.Engine.Family != "" {
		params["engine_family"] = trial.Engine.Family
	}
	if trial.GPULayers != nil {
		params["gpu_layers"] = *trial.GPULayers
	}
	if len(trial.ExtraArgs) > 0 {
		params["extra_args"] = cloneStrings(trial.ExtraArgs)
	}
	if trial.AgentID != "" {
		params["agent_id"] = trial.AgentID
	}
	if trial.ScenarioID != "" {
		params["scenario_id"] = trial.ScenarioID
	}
	if trial.Repeats > 0 {
		params["repeats"] = trial.Repeats
	}
	return params
}

func nextAttemptDir(root string) (string, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	highest := 0
	for _, entry := range entries {
		if suffix, ok := strings.CutPrefix(entry.Name(), "attempt-"); ok {
			if n, err := strconv.Atoi(suffix); err == nil && n > highest {
				highest = n
			}
		}
	}
	return filepath.Join(root, fmt.Sprintf("attempt-%d", highest+1)), nil
}

func normalizePlanNumbers(v any) any {
	switch val := v.(type) {
	case map[string]any:
		if val == nil {
			return nil
		}
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = normalizePlanNumbers(item)
		}
		return out
	case []any:
		if val == nil {
			return nil
		}
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = normalizePlanNumbers(item)
		}
		return out
	case float64:
		if !isFiniteFloat(val) || math.Trunc(val) != val {
			return val
		}
		if val == 0 {
			return int64(0)
		}
		if i, acc := new(big.Float).SetFloat64(val).Int(nil); acc == big.Exact {
			return i
		}
		return val
	default:
		return v
	}
}

func evalSpeed(trial Trial, metrics map[string]any) (any, any) {
	for _, metric := range []string{"decode_tokens_per_second", "output_tokens_per_second"} {
		if val, ok := asFloat64(metrics[metric]); ok {
			if trial.MinSpeedTPS != nil {
				return metric, val < *trial.MinSpeedTPS
			}
			return metric, nil
		}
	}
	return nil, nil
}

func initialTrialRecord(plan map[string]any, trial Trial) map[string]any {
	extra := append([]string{}, trial.ExtraArgs...)
	suite := asString(plan["suite"])
	rec := map[string]any{
		"trial_id": trial.TrialID, "group": trial.Group, "engine": trial.Engine.Name,
		"model": trial.Model.Name, "context_size": trial.ContextSize, "variant": trial.Variant,
		"extra_args": extra, "suite": suite, "status": "pending", "reason": nil,
		"passed": nil, "total": nil, "decode_tokens_per_second": nil, "output_tokens_per_second": nil,
		"speed_metric": nil, "below_speed_floor": nil, "peak_rss_bytes": nil, "run_path": nil,
	}
	normalizeAgentBenchTrialFields(rec)
	return rec
}
