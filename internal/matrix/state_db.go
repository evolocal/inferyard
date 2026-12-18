package matrix

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/store"
)

const (
	matrixDBFileName            = "matrix.db"
	matrixDBOpTimeout           = 5 * time.Second
	matrixLedgerMigratedMetaKey = "migrated:tuning_ledger"
)

type matrixRunPayload struct {
	StartedAt      string                    `json:"started_at"`
	Smoke          map[string]map[string]any `json:"smoke,omitempty"`
	LedgerRecorded map[string]bool           `json:"ledger_recorded,omitempty"`
}

type matrixTrialPayload struct {
	Record        map[string]any    `json:"record"`
	CaseQualities map[string]string `json:"case_qualities,omitempty"`
}

// matrixStateStore persists matrix run headers, per-trial single-row checkpoints,
// and tuning-ledger dedup rows in SQLite (either a caller-provided WorkspaceDB or
// an owned <outDir>/.node-state/matrix.db).
type matrixStateStore struct {
	db       *store.WorkspaceDB
	owned    bool
	matrixID string
	outDir   string
	planSHA  string
}

func matrixDBPath(outDir string) string {
	return filepath.Join(outDir, NodeStateDir, matrixDBFileName)
}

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

func openMatrixStateStore(outDir, matrixID, planSHA string, provided *store.WorkspaceDB) (*matrixStateStore, error) {
	if provided != nil {
		return &matrixStateStore{
			db:       provided,
			owned:    false,
			matrixID: matrixID,
			outDir:   filepath.Clean(outDir),
			planSHA:  planSHA,
		}, nil
	}
	stateDir := filepath.Join(outDir, NodeStateDir)
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return nil, err
	}
	wdb, err := store.OpenWorkspaceDBAt(matrixDBPath(outDir), store.OpenOptions{
		SynchronousFull:     true,
		AllowDeleteFallback: true,
	})
	if err != nil {
		return nil, err
	}
	return &matrixStateStore{
		db:       wdb,
		owned:    true,
		matrixID: matrixID,
		outDir:   filepath.Clean(outDir),
		planSHA:  planSHA,
	}, nil
}

func (s *matrixStateStore) Close() {
	if s == nil || !s.owned || s.db == nil {
		return
	}
	_ = s.db.Close()
	s.db = nil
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
		runRow, found, err = s.db.GetMatrixRunByOutputDir(opCtx, s.outDir)
		if err != nil {
			return nil, false, err
		}
	}
	if !found {
		return nil, false, nil
	}
	if s.planSHA != "" && runRow.PlanSHA256 != "" && runRow.PlanSHA256 != s.planSHA {
		return nil, false, &MatrixBlockedError{Reason: "matrix_plan_mismatch"}
	}

	var hdr matrixRunPayload
	if strings.TrimSpace(runRow.PayloadJSON) != "" {
		parsed, pErr := canonicaljson.ParseStrict([]byte(runRow.PayloadJSON))
		if pErr != nil {
			return nil, false, pErr
		}
		if doc, ok := parsed.(map[string]any); ok {
			hdr.StartedAt = asString(doc["started_at"])
			hdr.Smoke = map[string]map[string]any{}
			for k, v := range asMap(doc["smoke"]) {
				if m := asMap(v); m != nil {
					hdr.Smoke[k] = m
				}
			}
			hdr.LedgerRecorded = map[string]bool{}
			for k, v := range asMap(doc["ledger_recorded"]) {
				if asBool(v) {
					hdr.LedgerRecorded[k] = true
				}
			}
		}
	}
	if hdr.Smoke == nil {
		hdr.Smoke = map[string]map[string]any{}
	}
	if hdr.LedgerRecorded == nil {
		hdr.LedgerRecorded = map[string]bool{}
	}

	st := &matrixState{
		StartedAt:      hdr.StartedAt,
		Trials:         map[string]map[string]any{},
		Smoke:          hdr.Smoke,
		CaseQualities:  map[string]map[string]string{},
		LedgerRecorded: hdr.LedgerRecorded,
	}

	trialRows, err := s.db.ListMatrixTrials(opCtx, runRow.MatrixID)
	if err != nil {
		return nil, false, err
	}
	for _, tr := range trialRows {
		if strings.TrimSpace(tr.PayloadJSON) == "" {
			continue
		}
		parsed, pErr := canonicaljson.ParseStrict([]byte(tr.PayloadJSON))
		if pErr != nil {
			return nil, false, pErr
		}
		obj, ok := parsed.(map[string]any)
		if !ok {
			continue
		}
		rec := asMap(obj["record"])
		if rec == nil {
			// Fallback if payload_json stored the trial record directly.
			rec = obj
		}
		normalizeContextSpeedTrialFields(rec)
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

func (s *matrixStateStore) encodeRunRow(status string, st *matrixState) (store.MatrixRunRow, error) {
	payload := matrixRunPayload{
		StartedAt:      st.StartedAt,
		Smoke:          st.Smoke,
		LedgerRecorded: st.LedgerRecorded,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return store.MatrixRunRow{}, err
	}
	return store.MatrixRunRow{
		MatrixID:    s.matrixID,
		OutputDir:   s.outDir,
		Status:      status,
		PlanSHA256:  s.planSHA,
		CreatedAt:   st.StartedAt,
		PayloadJSON: string(raw),
	}, nil
}

func (s *matrixStateStore) encodeTrialRow(trialID string, rec map[string]any, cq map[string]string) (store.MatrixTrialRow, error) {
	payload := matrixTrialPayload{
		Record:        rec,
		CaseQualities: cq,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return store.MatrixTrialRow{}, err
	}
	return store.MatrixTrialRow{
		MatrixID:    s.matrixID,
		TrialID:     trialID,
		Attempt:     1,
		Status:      asString(rec["status"]),
		RunID:       asString(rec["run_path"]),
		PayloadJSON: string(raw),
	}, nil
}

func (s *matrixStateStore) saveAll(ctx context.Context, status string, st *matrixState, trials []Trial) error {
	if s == nil || s.db == nil {
		return nil
	}
	runRow, err := s.encodeRunRow(status, st)
	if err != nil {
		return err
	}
	trialRows := make([]store.MatrixTrialRow, 0, len(trials))
	for _, tr := range trials {
		rec := st.Trials[tr.TrialID]
		if rec == nil {
			continue
		}
		row, err := s.encodeTrialRow(tr.TrialID, rec, st.CaseQualities[tr.TrialID])
		if err != nil {
			return err
		}
		trialRows = append(trialRows, row)
	}
	opCtx, cancel := withMatrixDBTimeout(ctx)
	defer cancel()
	return s.db.UpsertMatrixRunWithTrials(opCtx, runRow, trialRows)
}

func (s *matrixStateStore) saveRunHeader(ctx context.Context, status string, st *matrixState) error {
	if s == nil || s.db == nil {
		return nil
	}
	runRow, err := s.encodeRunRow(status, st)
	if err != nil {
		return err
	}
	opCtx, cancel := withMatrixDBTimeout(ctx)
	defer cancel()
	return s.db.UpsertMatrixRun(opCtx, runRow)
}

func (s *matrixStateStore) saveTrial(ctx context.Context, trialID string, rec map[string]any, cq map[string]string) error {
	if s == nil || s.db == nil {
		return nil
	}
	row, err := s.encodeTrialRow(trialID, rec, cq)
	if err != nil {
		return err
	}
	opCtx, cancel := withMatrixDBTimeout(ctx)
	defer cancel()
	return s.db.UpsertMatrixTrial(opCtx, row)
}

func withMatrixDBTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil || ctx.Err() != nil {
		return context.WithTimeout(context.Background(), matrixDBOpTimeout)
	}
	return context.WithTimeout(ctx, matrixDBOpTimeout)
}

func matrixDBExists(outDir string) bool {
	info, err := os.Lstat(matrixDBPath(outDir))
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular()
}

// readMatrixProgressFromDB reads live trial state counts directly from <outDir>/.node-state/matrix.db
// without creating the database or mutating state.json.
func readMatrixProgressFromDB(outDir string) (any, bool) {
	dbPath := matrixDBPath(outDir)
	if !matrixDBExists(outDir) {
		return nil, false
	}
	wdb, err := store.OpenWorkspaceDBAt(dbPath, store.OpenOptions{
		AllowDeleteFallback: true,
		Integrity:           store.CheckNone,
	})
	if err != nil {
		return nil, false
	}
	defer func() { _ = wdb.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	runRow, found, err := wdb.GetMatrixRunByOutputDir(ctx, filepath.Clean(outDir))
	if err != nil || !found {
		// Try matching by run_id from matrix-plan.json if output directory path differs (e.g. symlink).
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
	counts := make(map[string]int, len(mcpTrialStates))
	for _, st := range mcpTrialStates {
		counts[st] = 0
	}
	for _, tr := range trials {
		if _, ok := counts[tr.Status]; ok {
			counts[tr.Status]++
		}
	}
	return counts, true
}

func loadExistingMatrixStateFromDiskOrDB(
	ctx context.Context,
	outDir, matrixID, planSHA string,
	provided *store.WorkspaceDB,
) (*matrixState, *matrixStateStore, error) {
	// 1. Check caller-provided WorkspaceDB or existing .node-state/matrix.db without creating new dirs.
	if provided != nil {
		ms, err := openMatrixStateStore(outDir, matrixID, planSHA, provided)
		if err != nil {
			return nil, nil, err
		}
		if st, found, err := ms.loadState(ctx); err != nil {
			return nil, nil, err
		} else if found {
			return st, ms, nil
		}
		// One-time legacy state.json fallback into provided WorkspaceDB.
		if st, err := loadMatrixState(filepath.Join(outDir, "state.json")); err == nil {
			return st, ms, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		return nil, ms, os.ErrNotExist
	}

	if matrixDBExists(outDir) {
		ms, err := openMatrixStateStore(outDir, matrixID, planSHA, nil)
		if err != nil {
			return nil, nil, err
		}
		st, found, err := ms.loadState(ctx)
		if err != nil {
			ms.Close()
			return nil, nil, err
		}
		if found {
			return st, ms, nil
		}
		// DB exists but has no run row yet: fall back to legacy state.json if present.
		if legacy, lErr := loadMatrixState(filepath.Join(outDir, "state.json")); lErr == nil {
			return legacy, ms, nil
		} else {
			ms.Close()
			return nil, nil, lErr
		}
	}

	// 2. Neither provided DB nor .node-state/matrix.db exists: read legacy/pruned state.json.
	st, err := loadMatrixState(filepath.Join(outDir, "state.json"))
	if err != nil {
		return nil, nil, err
	}
	return st, nil, nil
}
