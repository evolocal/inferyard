package matrix

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/store"
	"inferyard/internal/tuning"
)

// INF-696-matrix-01: matrix_state_load_rejects_any_plan_sha_mismatch
func TestPropMatrixStateLoadRejectsAnyPlanSHAMismatch(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	wdb, err := store.OpenWorkspaceDBAt(filepath.Join(tmp, "matrix.db"), store.OpenOptions{AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDBAt: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	hexGen := rapid.StringMatching(`[0-9a-f]{64}`)
	iter := 0

	rapid.Check(t, func(rt *rapid.T) {
		iter++
		shaA := hexGen.Draw(rt, "shaA")
		shaB := hexGen.Draw(rt, "shaB")
		pool := []string{"", shaA, shaB}
		storedSHA := rapid.SampledFrom(pool).Draw(rt, "storedSHA")
		expectedSHA := rapid.SampledFrom(pool).Draw(rt, "expectedSHA")

		mxID := fmt.Sprintf("mx-%d", iter)
		outDir := filepath.Join(tmp, mxID)
		if err := wdb.UpsertMatrixRun(ctx, store.MatrixRunRow{
			MatrixID:    mxID,
			OutputDir:   outDir,
			Status:      "running",
			PlanSHA256:  storedSHA,
			PayloadJSON: `{"started_at":"2026-12-20T00:00:00Z"}`,
		}); err != nil {
			rt.Fatalf("UpsertMatrixRun: %v", err)
		}

		ms := &matrixStateStore{
			db:       wdb,
			matrixID: mxID,
			outDir:   filepath.Clean(outDir),
			planSHA:  expectedSHA,
		}
		st, found, loadErr := ms.loadState(ctx)
		if storedSHA != expectedSHA {
			reason, blocked := IsBlocked(loadErr)
			if !blocked || reason != "matrix_plan_mismatch" {
				rt.Fatalf("stored=%q expected=%q: got (found=%v, err=%v), want MatrixBlockedError(matrix_plan_mismatch)", storedSHA, expectedSHA, found, loadErr)
			}
			return
		}
		if loadErr != nil || !found || st == nil {
			rt.Fatalf("stored==expected (%q): got (st=%v, found=%v, err=%v), want success", storedSHA, st, found, loadErr)
		}
	})
}

// INF-696-matrix-02: matrix_encode_trial_row_uses_run_id_not_run_path
func TestPropMatrixEncodeTrialRowUsesRunIDNotRunPath(t *testing.T) {
	idGen := rapid.StringMatching(`[a-z0-9_-]{1,16}`)
	statuses := []string{"pending", "running", "done", "failed", "smoke_blocked"}

	rapid.Check(t, func(rt *rapid.T) {
		mxID := "mx-" + idGen.Draw(rt, "mxID")
		trialID := "tr-" + idGen.Draw(rt, "trialID")
		hasRunID := rapid.Bool().Draw(rt, "hasRunID")
		runID := ""
		if hasRunID {
			runID = "run-" + idGen.Draw(rt, "runID")
		}
		runPath := "/tmp/matrix/" + idGen.Draw(rt, "runPath") + "/run-dir"
		if runPath == runID {
			runPath += "-path"
		}
		status := rapid.SampledFrom(statuses).Draw(rt, "status")

		var cq map[string]string
		if rapid.Bool().Draw(rt, "hasCQ") {
			cq = rapid.MapOfN(rapid.StringMatching(`case-[0-9]{1,2}`), rapid.SampledFrom([]string{"pass", "fail", "unscorable"}), 1, 4).Draw(rt, "cq")
		}

		rec := map[string]any{
			"trial_id": trialID,
			"status":   status,
			"run_path": runPath,
		}
		if hasRunID {
			rec["run_id"] = runID
		}

		ms := &matrixStateStore{matrixID: mxID}
		row, err := ms.encodeTrialRow(trialID, rec, cq)
		if err != nil {
			rt.Fatalf("encodeTrialRow: %v", err)
		}
		if row.MatrixID != mxID {
			rt.Fatalf("row.MatrixID=%q, want %q", row.MatrixID, mxID)
		}
		if row.TrialID != trialID {
			rt.Fatalf("row.TrialID=%q, want %q", row.TrialID, trialID)
		}
		if row.Status != status {
			rt.Fatalf("row.Status=%q, want %q", row.Status, status)
		}
		if row.RunID != runID {
			rt.Fatalf("row.RunID=%q, want %q (must never equal run_path %q)", row.RunID, runID, runPath)
		}
		if row.RunID == runPath {
			rt.Fatalf("row.RunID leaked run_path %q", runPath)
		}

		var decoded matrixTrialPayload
		if err := json.Unmarshal([]byte(row.PayloadJSON), &decoded); err != nil {
			rt.Fatalf("unmarshal PayloadJSON: %v", err)
		}
		if asString(decoded.Record["run_path"]) != runPath || asString(decoded.Record["status"]) != status {
			rt.Fatalf("decoded payload record mismatch: %+v", decoded.Record)
		}
		if len(cq) > 0 && !reflect.DeepEqual(decoded.CaseQualities, cq) {
			rt.Fatalf("decoded CaseQualities=%+v, want %+v", decoded.CaseQualities, cq)
		}
	})
}

// INF-696-matrix-03: merge_case_qualities_identity_match_permutation_invariant
func TestPropMergeCaseQualitiesIdentityMatchPermutationInvariant(t *testing.T) {
	tmp := t.TempDir()
	qualVals := []string{"pass", "fail", "unscorable"}
	iter := 0

	rapid.Check(t, func(rt *rapid.T) {
		iter++
		n := rapid.IntRange(1, 8).Draw(rt, "nTrials")
		iterDir := filepath.Join(tmp, fmt.Sprintf("iter-%d", iter))
		if err := os.MkdirAll(iterDir, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}

		type trialSpec struct {
			tid        string
			runID      string
			runPath    string
			matchByID  bool
			present    bool
			qualities  map[string]string
		}

		specs := make([]trialSpec, n)
		records := make([]map[string]any, n)
		canonicalRuns := make([]map[string]any, 0, n+2)

		for i := 0; i < n; i++ {
			tid := fmt.Sprintf("t-%d", i)
			rid := fmt.Sprintf("run-%d-%d", iter, i)
			rp := filepath.Join(iterDir, "runs", fmt.Sprintf("dir-%d", i))
			matchByID := rapid.Bool().Draw(rt, fmt.Sprintf("matchByID_%d", i))
			present := rapid.Bool().Draw(rt, fmt.Sprintf("present_%d", i))

			qm := map[string]string{
				"c0": rapid.SampledFrom(qualVals).Draw(rt, fmt.Sprintf("q0_%d", i)),
				"c1": rapid.SampledFrom(qualVals).Draw(rt, fmt.Sprintf("q1_%d", i)),
			}
			specs[i] = trialSpec{
				tid: tid, runID: rid, runPath: rp, matchByID: matchByID, present: present, qualities: qm,
			}

			rec := map[string]any{
				"trial_id": tid,
				"status":   "done",
				"run_path": rp,
			}
			if matchByID {
				rec["run_id"] = rid
				// Use a distinct run_path on rec to prove run_id matching works without path equality.
				rec["run_path"] = filepath.Join(iterDir, "other", fmt.Sprintf("other-%d", i))
			}
			records[i] = rec

			if present {
				reportPathVal := rp
				if !matchByID && rapid.Bool().Draw(rt, fmt.Sprintf("relPath_%d", i)) {
					// Use relative path from reportDir to exercise normalizeReportRunPath.
					reportPathVal = filepath.Join(".", "runs", fmt.Sprintf("dir-%d", i))
				}
				canonicalRuns = append(canonicalRuns, map[string]any{
					"source": map[string]any{"run_id": rid, "path": reportPathVal},
					"requests": []any{
						map[string]any{"case_id": "c0", "quality": qm["c0"]},
						map[string]any{"case_id": "c1", "quality": qm["c1"]},
					},
				})
			}
		}

		// Optionally add extra unrelated runs.
		extraCount := rapid.IntRange(0, 3).Draw(rt, "extraRuns")
		for e := 0; e < extraCount; e++ {
			canonicalRuns = append(canonicalRuns, map[string]any{
				"source": map[string]any{"run_id": fmt.Sprintf("extra-%d", e), "path": filepath.Join(iterDir, "extra", fmt.Sprintf("e-%d", e))},
				"requests": []any{
					map[string]any{"case_id": "c0", "quality": "unscorable"},
				},
			})
		}

		// Write canonical order report and a random permutation of the same runs.
		perm := rapid.Permutation(canonicalRuns).Draw(rt, "permRuns")

		writeReport := func(name string, runs []map[string]any) string {
			anyRuns := make([]any, len(runs))
			for i, r := range runs {
				anyRuns[i] = r
			}
			raw, err := json.Marshal(map[string]any{"runs": anyRuns})
			if err != nil {
				rt.Fatalf("marshal report: %v", err)
			}
			p := filepath.Join(iterDir, name)
			if err := os.WriteFile(p, raw, 0o600); err != nil {
				rt.Fatalf("write report: %v", err)
			}
			return p
		}

		repCanon := writeReport("studio-canon.json", canonicalRuns)
		repPerm := writeReport("studio-perm.json", perm)

		gotCanon := mergeCaseQualitiesFromReport(records, nil, repCanon)
		gotPerm := mergeCaseQualitiesFromReport(records, nil, repPerm)

		if !reflect.DeepEqual(gotCanon, gotPerm) {
			rt.Fatalf("permutation invariance violated:\ncanon=%+v\nperm=%+v", gotCanon, gotPerm)
		}
		for _, sp := range specs {
			if sp.present {
				if !reflect.DeepEqual(gotPerm[sp.tid], sp.qualities) {
					rt.Fatalf("trial %s got qualities %+v, want %+v", sp.tid, gotPerm[sp.tid], sp.qualities)
				}
			} else if _, exists := gotPerm[sp.tid]; exists {
				rt.Fatalf("absent trial %s unexpectedly matched qualities %+v", sp.tid, gotPerm[sp.tid])
			}
		}

		// Duplicate ambiguity rejection: duplicate first trial's matching key with conflicting qualities.
		dupTarget := specs[0]
		dupSrc := map[string]any{"run_id": dupTarget.runID, "path": filepath.Join(iterDir, "dup-other")}
		if !dupTarget.matchByID {
			dupSrc = map[string]any{"run_id": "dup-id-1", "path": dupTarget.runPath}
		}
		dupSrc2 := map[string]any{"run_id": dupTarget.runID, "path": filepath.Join(iterDir, "dup-other-2")}
		if !dupTarget.matchByID {
			dupSrc2 = map[string]any{"run_id": "dup-id-2", "path": dupTarget.runPath}
		}
		dupRuns := []map[string]any{
			{"source": dupSrc, "requests": []any{map[string]any{"case_id": "c0", "quality": "pass"}}},
			{"source": dupSrc2, "requests": []any{map[string]any{"case_id": "c0", "quality": "fail"}}},
		}
		repDup := writeReport("studio-dup.json", dupRuns)
		gotDup := mergeCaseQualitiesFromReport(records[:1], nil, repDup)
		if _, leaked := gotDup[dupTarget.tid]; leaked {
			rt.Fatalf("ambiguous duplicate key misattributed qualities to %s: %+v", dupTarget.tid, gotDup[dupTarget.tid])
		}
	})
}

// INF-696-matrix-05: matrix_tuning_ledger_fails_closed_and_clears_migration_marker_on_error
func TestPropMatrixTuningLedgerFailsClosedAndClearsMigrationMarker(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	wdb, err := store.OpenWorkspaceDBAt(filepath.Join(tmp, "shared.db"), store.OpenOptions{AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDBAt: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	closedDB, err := store.OpenWorkspaceDBAt(filepath.Join(tmp, "closed.db"), store.OpenOptions{AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDBAt closed: %v", err)
	}
	_ = closedDB.Close()

	setFailTrigger := func(enable bool) error {
		return wdb.DB().WriteTx(ctx, func(tx *sql.Tx) error {
			if enable {
				_, e := tx.ExecContext(ctx, `
					CREATE TRIGGER IF NOT EXISTS fail_tuning_insert
					BEFORE INSERT ON tuning_ledger
					BEGIN
						SELECT RAISE(ABORT, 'injected_ledger_failure');
					END;
				`)
				return e
			}
			_, e := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS fail_tuning_insert;`)
			return e
		})
	}
	resetDB := func() error {
		return wdb.DB().WriteTx(ctx, func(tx *sql.Tx) error {
			if _, e := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS fail_tuning_insert;`); e != nil {
				return e
			}
			if _, e := tx.ExecContext(ctx, `DELETE FROM tuning_ledger;`); e != nil {
				return e
			}
			_, e := tx.ExecContext(ctx, `DELETE FROM meta_kv WHERE key = ?;`, matrixLedgerMigratedMetaKey)
			return e
		})
	}

	iter := 0
	rapid.Check(t, func(rt *rapid.T) {
		iter++
		if err := resetDB(); err != nil {
			rt.Fatalf("resetDB: %v", err)
		}
		iterDir := filepath.Join(tmp, fmt.Sprintf("ledger-%d", iter))
		if err := os.MkdirAll(iterDir, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}
		ledgerPath := filepath.Join(iterDir, tuningLedgerFilename)

		nEntries := rapid.IntRange(1, 8).Draw(rt, "nEntries")
		entries := make([]tuning.LedgerEntry, nEntries)
		for i := 0; i < nEntries; i++ {
			ctxSize := int64(4096 * (i + 1))
			entries[i] = tuning.LedgerEntry{
				Definition:  tuning.LedgerDefinition,
				RecordedAt:  "2026-12-20T00:00:00Z",
				Source:      "matrix",
				RunID:       fmt.Sprintf("run-%d", iter),
				Engine:      "llama",
				Family:      "llama-cpp",
				Model:       "m",
				ContextSize: &ctxSize,
				Variant:     fmt.Sprintf("var-%d", i),
				Verdict:     "baseline",
			}
		}
		if err := tuning.AppendLedger(ledgerPath, entries); err != nil {
			rt.Fatalf("AppendLedger: %v", err)
		}

		var stderr bytes.Buffer
		deps := MatrixDeps{Stderr: &stderr}

		// 1. Closed DB during migration fails closed.
		msClosed := &matrixStateStore{db: closedDB, matrixID: fmt.Sprintf("mx-%d", iter), outDir: iterDir}
		if _, _, ok := loadExistingMatrixLedgerCounts(ctx, ledgerPath, msClosed, deps); ok {
			rt.Fatalf("loadExistingMatrixLedgerCounts succeeded on closed DB")
		}

		// 2. Failing AppendTuningLedgerRows during migration fails closed AND does NOT mark migration complete.
		if err := setFailTrigger(true); err != nil {
			rt.Fatalf("enable trigger: %v", err)
		}
		ms := &matrixStateStore{db: wdb, matrixID: fmt.Sprintf("mx-%d", iter), outDir: iterDir}
		if _, _, ok := loadExistingMatrixLedgerCounts(ctx, ledgerPath, ms, deps); ok {
			rt.Fatalf("loadExistingMatrixLedgerCounts succeeded despite failing SQLite insert trigger")
		}
		if val, has, _ := wdb.GetMeta(ctx, matrixLedgerMigratedMetaKey); has && val == "1" {
			rt.Fatalf("migration marker set to '1' despite AppendTuningLedgerRows failure")
		}

		// 3. Drop trigger -> healthy migration succeeds and imports all nEntries rows.
		if err := setFailTrigger(false); err != nil {
			rt.Fatalf("disable trigger: %v", err)
		}
		counts, hasRows, ok := loadExistingMatrixLedgerCounts(ctx, ledgerPath, ms, deps)
		if !ok || !hasRows || len(counts) != nEntries {
			rt.Fatalf("healthy migration got ok=%v hasRows=%v len(counts)=%d, want true/true/%d", ok, hasRows, len(counts), nEntries)
		}
		if val, has, _ := wdb.GetMeta(ctx, matrixLedgerMigratedMetaKey); !has || val != "1" {
			rt.Fatalf("expected migration marker '1' after healthy migration, got has=%v val=%q", has, val)
		}

		// 4. Enable trigger -> appendMatrixTuningLedger fails SQLite append and MUST clear migration marker to "0".
		if err := setFailTrigger(true); err != nil {
			rt.Fatalf("re-enable trigger: %v", err)
		}
		nNew := rapid.IntRange(1, 4).Draw(rt, "nNew")
		trials := make([]Trial, nNew)
		records := make([]map[string]any, nNew)
		for i := 0; i < nNew; i++ {
			tid := fmt.Sprintf("new-trial-%d", i)
			trials[i] = Trial{
				TrialID:     tid,
				Engine:      EngineSpec{Name: "llama", Family: "llama-cpp"},
				Model:       ModelSpec{Name: "m"},
				ContextSize: 8192,
				Variant:     fmt.Sprintf("new-var-%d", i),
			}
			records[i] = map[string]any{
				"trial_id":     tid,
				"engine":       "llama",
				"model":        "m",
				"context_size": int64(8192),
				"variant":      fmt.Sprintf("new-var-%d", i),
				"status":       "done",
			}
		}
		summary := map[string]any{"run_id": fmt.Sprintf("run-%d", iter), "finished_at": "2026-12-20T01:00:00Z"}
		st := &matrixState{LedgerRecorded: map[string]bool{}}
		appendMatrixTuningLedger(ctx, iterDir, summary, trials, records, st, ms, deps)

		val, has, mErr := wdb.GetMeta(ctx, matrixLedgerMigratedMetaKey)
		if mErr != nil || !has || val != "0" {
			rt.Fatalf("expected migration marker cleared to '0' after SQLite append failure, got has=%v val=%q err=%v", has, val, mErr)
		}

		// 5. Drop trigger -> subsequent healthy loadExistingMatrixLedgerCounts re-syncs from JSONL with zero lost rows.
		if err := setFailTrigger(false); err != nil {
			rt.Fatalf("disable trigger for resync: %v", err)
		}
		resyncCounts, resyncHas, resyncOK := loadExistingMatrixLedgerCounts(ctx, ledgerPath, ms, deps)
		if !resyncOK || !resyncHas || len(resyncCounts) != nEntries+nNew {
			rt.Fatalf("resync got ok=%v has=%v len=%d, want true/true/%d", resyncOK, resyncHas, len(resyncCounts), nEntries+nNew)
		}
		dbRows, listErr := wdb.ListTuningLedgerRows(ctx, store.Budget{})
		if listErr != nil || len(dbRows) != nEntries+nNew {
			rt.Fatalf("ListTuningLedgerRows after resync got len=%d err=%v, want %d", len(dbRows), listErr, nEntries+nNew)
		}
	})
}
