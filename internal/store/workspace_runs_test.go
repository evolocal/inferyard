package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestUpsertRunProtectsSealedRunAndMonotonicTelemetry(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	base := RunRecord{
		RunID:            "r1",
		RunPath:          filepath.Join(ws, "results", "r1"),
		ModelName:        "Qwen3-4B",
		EngineName:       "llama-cpp",
		Status:           "running",
		Completeness:     "incomplete",
		TelemetryIndexed: true,
		StartedAt:        "2026-04-01T10:00:00Z",
	}
	if err := wdb.UpsertRun(ctx, base); err != nil {
		t.Fatalf("initial UpsertRun: %v", err)
	}

	// Unsealed updates must keep telemetry_indexed monotonic (1 -> 0 ignored).
	unsealedUpdate := base
	unsealedUpdate.Status = "finalizing"
	unsealedUpdate.TelemetryIndexed = false
	if err := wdb.UpsertRun(ctx, unsealedUpdate); err != nil {
		t.Fatalf("unsealed UpsertRun: %v", err)
	}
	got, found, err := wdb.GetRun(ctx, "r1")
	if err != nil || !found {
		t.Fatalf("GetRun(r1): found=%v err=%v", found, err)
	}
	if got.Status != "finalizing" || !got.TelemetryIndexed {
		t.Fatalf("unsealed update unexpected state: status=%q telemetry_indexed=%v", got.Status, got.TelemetryIndexed)
	}

	digest, err := wdb.SealRun(ctx, RunSealParams{
		RunID:            "r1",
		Status:           "complete",
		Completeness:     "complete",
		StopReason:       "plan_finished",
		FinishedAt:       "2026-04-01T10:01:00Z",
		TelemetryIndexed: true,
	})
	if err != nil || !IsValidHexSHA256(digest) {
		t.Fatalf("SealRun(r1): digest=%q err=%v", digest, err)
	}
	sealed, found, err := wdb.GetRun(ctx, "r1")
	if err != nil || !found {
		t.Fatalf("GetRun(r1) after seal: found=%v err=%v", found, err)
	}

	// Attempt to unseal via UpsertRun / BeginRun must fail closed.
	if err := wdb.BeginRun(ctx, sealed); !errors.Is(err, errRunSealed) {
		t.Fatalf("BeginRun on sealed run = %v, want errRunSealed", err)
	}

	// Attempt to overwrite status on sealed run must fail closed.
	mutStatus := sealed
	mutStatus.Status = "failed"
	if err := wdb.UpsertRun(ctx, mutStatus); !errors.Is(err, errRunSealed) {
		t.Fatalf("UpsertRun status mutation on sealed run = %v, want errRunSealed", err)
	}

	// Attempt to overwrite run_digest on sealed run must fail closed.
	mutDigest := sealed
	mutDigest.RunDigest = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if err := wdb.UpsertRun(ctx, mutDigest); !errors.Is(err, errRunSealed) {
		t.Fatalf("UpsertRun digest mutation on sealed run = %v, want errRunSealed", err)
	}

	// Non-mutating UpsertRun with TelemetryIndexed=false must not regress 1 -> 0.
	nonRegress := sealed
	nonRegress.TelemetryIndexed = false
	if err := wdb.UpsertRun(ctx, nonRegress); err != nil {
		t.Fatalf("non-mutating UpsertRun with TelemetryIndexed=false failed: %v", err)
	}

	after, found, err := wdb.GetRun(ctx, "r1")
	if err != nil || !found {
		t.Fatalf("GetRun(r1) final: found=%v err=%v", found, err)
	}
	if !after.Sealed || !after.TelemetryIndexed || after.Status != "complete" || after.RunDigest != digest {
		t.Fatalf("sealed run mutated: %+v (want sealed=true telemetry_indexed=true status=complete digest=%s)", after, digest)
	}

	// UpsertRun must not claim success when attempting to flip telemetry_indexed 0 -> 1 on a sealed row.
	if err := wdb.UpsertRun(ctx, RunRecord{
		RunID:            "r1-unindexed",
		RunPath:          filepath.Join(ws, "results", "r1-unindexed"),
		Status:           "complete",
		Sealed:           true,
		TelemetryIndexed: false,
	}); err != nil {
		t.Fatalf("seed sealed unindexed run: %v", err)
	}
	unindexed, found, err := wdb.GetRun(ctx, "r1-unindexed")
	if err != nil || !found {
		t.Fatalf("GetRun(r1-unindexed): found=%v err=%v", found, err)
	}
	flip := unindexed
	flip.TelemetryIndexed = true
	if err := wdb.UpsertRun(ctx, flip); !errors.Is(err, errRunSealed) {
		t.Fatalf("UpsertRun telemetry flip on sealed row = %v, want errRunSealed", err)
	}
}

func TestUpsertRunRejectsCollidingRunPathForSealedRun(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	sealedPath := filepath.Join(ws, "results", "shared-sealed")
	if err := wdb.BeginRun(ctx, RunRecord{
		RunID:     "r1",
		RunPath:   sealedPath,
		StartedAt: "2026-04-01T10:00:00Z",
	}); err != nil {
		t.Fatalf("BeginRun(r1): %v", err)
	}
	if err := wdb.UpsertRunCaseWithTelemetry(ctx, RunCaseRecord{
		RunID:          "r1",
		Ord:            0,
		CaseID:         "c1",
		ExecutionState: "completed",
		ResponseText:   "ok",
	}, []RunTelemetryRecord{
		{RunID: "r1", Seq: 0, Phase: "request", MetricName: "rss", RecordedAt: "2026-04-01T10:00:01Z"},
	}); err != nil {
		t.Fatalf("UpsertRunCaseWithTelemetry(r1): %v", err)
	}
	if _, err := wdb.SealRun(ctx, RunSealParams{
		RunID:            "r1",
		Status:           "complete",
		Completeness:     "complete",
		FinishedAt:       "2026-04-01T10:01:00Z",
		TelemetryIndexed: true,
	}); err != nil {
		t.Fatalf("SealRun(r1): %v", err)
	}

	if err := wdb.UpsertRun(ctx, RunRecord{
		RunID:     "r2",
		RunPath:   sealedPath,
		Status:    "running",
		StartedAt: "2026-04-02T10:00:00Z",
	}); !errors.Is(err, errRunSealed) {
		t.Fatalf("UpsertRun(r2) colliding sealed run_path = %v, want errRunSealed", err)
	}

	if _, found, err := wdb.GetRun(ctx, "r1"); err != nil || !found {
		t.Fatalf("sealed run r1 missing after colliding UpsertRun: found=%v err=%v", found, err)
	}
	if cases, err := wdb.ListRunCases(ctx, "r1", Budget{}); err != nil || len(cases) != 1 {
		t.Fatalf("r1 cases damaged: len=%d err=%v", len(cases), err)
	}
	if tel, err := wdb.ListRunTelemetry(ctx, "r1", Budget{}); err != nil || len(tel) != 1 {
		t.Fatalf("r1 telemetry damaged: len=%d err=%v", len(tel), err)
	}
	if _, found, err := wdb.GetRun(ctx, "r2"); err != nil || found {
		t.Fatalf("conflicting r2 must not be inserted: found=%v err=%v", found, err)
	}

	// Colliding run_path with an unsealed row must still recycle cleanly.
	unsealedPath := filepath.Join(ws, "results", "shared-unsealed")
	if err := wdb.BeginRun(ctx, RunRecord{RunID: "u1", RunPath: unsealedPath, StartedAt: "2026-04-01T10:00:00Z"}); err != nil {
		t.Fatalf("BeginRun(u1): %v", err)
	}
	if err := wdb.BeginRun(ctx, RunRecord{RunID: "u2", RunPath: unsealedPath, StartedAt: "2026-04-02T10:00:00Z"}); err != nil {
		t.Fatalf("BeginRun(u2) replacing unsealed u1: %v", err)
	}
	if _, found, err := wdb.GetRun(ctx, "u1"); err != nil || found {
		t.Fatalf("expected unsealed u1 replaced, found=%v err=%v", found, err)
	}
	if _, found, err := wdb.GetRun(ctx, "u2"); err != nil || !found {
		t.Fatalf("expected u2 present, found=%v err=%v", found, err)
	}
}

func TestSealRunAtomicSingleTxAndRejectsMutatingReseal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	if err := wdb.BeginRun(ctx, RunRecord{
		RunID:     "r-tx",
		RunPath:   filepath.Join(ws, "results", "r-tx"),
		StartedAt: "2026-04-01T10:00:00Z",
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}
	if err := wdb.UpsertRunCaseWithTelemetry(ctx, RunCaseRecord{
		RunID:          "r-tx",
		Ord:            0,
		CaseID:         "c0",
		ExecutionState: "completed",
		ResponseText:   "first",
	}, nil); err != nil {
		t.Fatalf("UpsertRunCaseWithTelemetry(c0): %v", err)
	}

	// Hold an uncommitted write transaction that inserts case ord=1. Because SealRun reads
	// existing/cases inside its own WriteTx, it must wait for commit and seal over both cases.
	tx, err := wdb.DB().Writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if err := upsertRunCaseTx(ctx, tx, RunCaseRecord{
		RunID:          "r-tx",
		Ord:            1,
		CaseID:         "c1",
		ExecutionState: "completed",
		ResponseText:   "second",
	}); err != nil {
		_ = tx.Rollback()
		t.Fatalf("upsertRunCaseTx(c1): %v", err)
	}

	sealParams := RunSealParams{
		RunID:            "r-tx",
		Status:           "complete",
		Completeness:     "complete",
		StopReason:       "plan_finished",
		TotalCases:       2,
		FinishedAt:       "2026-04-01T10:01:00Z",
		TelemetryIndexed: true,
	}
	type sealResult struct {
		digest string
		err    error
	}
	done := make(chan sealResult, 1)
	go func() {
		d, sErr := wdb.SealRun(ctx, sealParams)
		done <- sealResult{digest: d, err: sErr}
	}()

	select {
	case res := <-done:
		_ = tx.Rollback()
		t.Fatalf("SealRun returned before uncommitted writer finished (digest=%q err=%v)", res.digest, res.err)
	case <-time.After(60 * time.Millisecond):
	}

	if err := tx.Commit(); err != nil {
		t.Fatalf("tx.Commit: %v", err)
	}
	res := <-done
	if res.err != nil || !IsValidHexSHA256(res.digest) {
		t.Fatalf("SealRun: digest=%q err=%v", res.digest, res.err)
	}

	gotRun, found, err := wdb.GetRun(ctx, "r-tx")
	if err != nil || !found {
		t.Fatalf("GetRun(r-tx): found=%v err=%v", found, err)
	}
	gotCases, err := wdb.ListRunCases(ctx, "r-tx", Budget{})
	if err != nil || len(gotCases) != 2 {
		t.Fatalf("ListRunCases(r-tx): len=%d err=%v", len(gotCases), err)
	}
	wantDigest, err := ComputeRunDigest(gotRun, gotCases)
	if err != nil {
		t.Fatalf("ComputeRunDigest: %v", err)
	}
	if res.digest != wantDigest || gotRun.RunDigest != wantDigest {
		t.Fatalf("torn run_digest: seal=%q stored=%q want=%q", res.digest, gotRun.RunDigest, wantDigest)
	}

	// Identical re-seal is idempotent.
	if d2, err := wdb.SealRun(ctx, sealParams); err != nil || d2 != wantDigest {
		t.Fatalf("identical re-seal = (%q, %v), want (%q, nil)", d2, err, wantDigest)
	}

	// Re-seal with TelemetryIndexed=false must preserve telemetry_indexed=1.
	keepIndexed := sealParams
	keepIndexed.TelemetryIndexed = false
	if d2, err := wdb.SealRun(ctx, keepIndexed); err != nil || d2 != wantDigest {
		t.Fatalf("non-regressing re-seal = (%q, %v), want (%q, nil)", d2, err, wantDigest)
	}
	if check, _, _ := wdb.GetRun(ctx, "r-tx"); !check.TelemetryIndexed {
		t.Fatalf("expected telemetry_indexed to remain true after re-seal with false")
	}

	// Mutating re-seal attempts must fail closed.
	mutStatus := sealParams
	mutStatus.Status = "failed"
	if _, err := wdb.SealRun(ctx, mutStatus); !errors.Is(err, errRunSealed) {
		t.Fatalf("re-seal with different status = %v, want errRunSealed", err)
	}
	mutCases := sealParams
	mutCases.PassedCases = 1
	if _, err := wdb.SealRun(ctx, mutCases); !errors.Is(err, errRunSealed) {
		t.Fatalf("re-seal with different passed_cases = %v, want errRunSealed", err)
	}
	mutSummary := sealParams
	mutSummary.SummaryJSON = `{"tampered":true}`
	if _, err := wdb.SealRun(ctx, mutSummary); !errors.Is(err, errRunSealed) {
		t.Fatalf("re-seal with different summary_json = %v, want errRunSealed", err)
	}
	mutDigest := sealParams
	mutDigest.RunDigest = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	if _, err := wdb.SealRun(ctx, mutDigest); !errors.Is(err, errRunSealed) {
		t.Fatalf("re-seal with different run_digest = %v, want errRunSealed", err)
	}

	// Legacy sealed row with telemetry_indexed=0 may advance 0 -> 1 when all else matches.
	if _, err := wdb.DB().Writer.ExecContext(ctx, `UPDATE runs SET telemetry_indexed = 0 WHERE run_id = ?;`, "r-tx"); err != nil {
		t.Fatalf("reset telemetry_indexed: %v", err)
	}
	if d2, err := wdb.SealRun(ctx, sealParams); err != nil || d2 != wantDigest {
		t.Fatalf("re-seal advancing telemetry_indexed = (%q, %v), want (%q, nil)", d2, err, wantDigest)
	}
	if healed, _, _ := wdb.GetRun(ctx, "r-tx"); !healed.TelemetryIndexed || healed.RunDigest != wantDigest {
		t.Fatalf("expected telemetry_indexed=true and digest preserved, got %+v", healed)
	}

	// If underlying run_cases changed after sealing, re-seal must detect digest mismatch and reject.
	if _, err := wdb.DB().Writer.ExecContext(ctx, `UPDATE run_cases SET response_text = 'corrupted' WHERE run_id = ? AND ord = 0;`, "r-tx"); err != nil {
		t.Fatalf("mutate run_cases: %v", err)
	}
	if _, err := wdb.SealRun(ctx, sealParams); !errors.Is(err, errRunSealed) {
		t.Fatalf("re-seal after case mutation = %v, want errRunSealed", err)
	}
}
