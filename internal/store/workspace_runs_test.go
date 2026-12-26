package store

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"testing"
	"time"
)

func TestComputeRunDigestCanonicalAndRescoreIndependent(t *testing.T) {
	base := RunRecord{RunID: "r-digest", ModelName: "Qwen3", EngineName: "llama-cpp"}
	explicit := base
	explicit.StartupParamsJSON, explicit.ConfigSnapshotJSON = " { } ", "{}\n"
	explicit.EnvSnapshotJSON, explicit.L05StatsJSON, explicit.LimitationsJSON = "{}", "{}", " [ ] "

	passT, passF := true, false
	casesA := []RunCaseRecord{
		{RunID: "r-digest", Ord: 0, CaseID: "c0", ExecutionState: "completed", Passed: &passF, QualityState: "fail", ResponseText: "ok"},
		{RunID: "r-digest", Ord: 1, CaseID: "c1", ExecutionState: "completed", Passed: &passT, QualityState: "pass", ResponseText: "ok2"},
	}
	casesRescored := []RunCaseRecord{casesA[1], casesA[0]}
	casesRescored[1].Passed = &passT
	casesRescored[1].QualityState = "pass"
	casesRescored[1].ScoreDetailJSON = `{"rescored":true}`

	d1, err := ComputeRunDigest(base, casesA)
	if err != nil || !IsValidHexSHA256(d1) {
		t.Fatalf("ComputeRunDigest(base): %q err=%v", d1, err)
	}
	d2, err := ComputeRunDigest(explicit, casesRescored)
	if err != nil || d1 != d2 {
		t.Fatalf("digest mismatch across whitespace/rescore/order: %q vs %q err=%v", d1, d2, err)
	}
	bad := base
	bad.StartupParamsJSON = "{not-json"
	if _, err := ComputeRunDigest(bad, nil); err == nil {
		t.Fatal("expected error for malformed JSON in ComputeRunDigest")
	}
}

func TestRunsLifecycleSealingProtectionAndPagination(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wdb.Close() }()

	runPath := filepath.Join(ws, "results", "r1")
	if err := wdb.BeginRun(ctx, RunRecord{
		RunID: "r1", RunPath: runPath, ModelName: "Qwen3-4B", EngineName: "llama-cpp",
		TelemetryIndexed: true, StartedAt: "2026-04-01T10:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	// Unsealed update must keep telemetry_indexed monotonic (1 -> 0 ignored).
	if err := wdb.UpsertRun(ctx, RunRecord{
		RunID: "r1", RunPath: runPath, ModelName: "Qwen3-4B", EngineName: "llama-cpp",
		Status: "finalizing", TelemetryIndexed: false, StartedAt: "2026-04-01T10:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := wdb.GetRun(ctx, "r1"); err != nil || !ok || got.Status != "finalizing" || !got.TelemetryIndexed {
		t.Fatalf("unsealed update state unexpected: ok=%v got=%+v err=%v", ok, got, err)
	}

	passTrue := true
	rss1, toks := int64(1<<30), int64(64)
	ttft, dec := 12.5, 45.2
	if err := wdb.UpsertRunCaseWithTelemetry(ctx, RunCaseRecord{
		RunID: "r1", Ord: 0, CaseID: "c0", ExecutionState: "completed", QualityState: "pass",
		Passed: &passTrue, CompletionTokens: &toks, TTFTMS: &ttft, DecodeTPS: &dec, ResponseText: "ok",
	}, []RunTelemetryRecord{
		{RunID: "r1", Seq: 1, Phase: "request", MetricName: "rss", RSSBytes: &rss1, RecordedAt: "2026-04-01T10:00:01Z"},
	}); err != nil {
		t.Fatal(err)
	}

	// Hold an uncommitted write tx inserting ord=1 to prove SealRun waits and seals atomically.
	tx, err := wdb.DB().Writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := upsertRunCaseTx(ctx, tx, RunCaseRecord{RunID: "r1", Ord: 1, CaseID: "c1", ExecutionState: "completed", ResponseText: "second"}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	sealParams := RunSealParams{
		RunID: "r1", Status: "complete", Completeness: "complete", StopReason: "plan_finished",
		TotalCases: 2, FinishedAt: "2026-04-01T10:01:00Z", TelemetryIndexed: true, DecodeTPS: &dec, PeakMemoryBytes: &rss1,
	}
	type sealRes struct {
		digest string
		err    error
	}
	done := make(chan sealRes, 1)
	go func() {
		d, e := wdb.SealRun(ctx, sealParams)
		done <- sealRes{d, e}
	}()
	select {
	case res := <-done:
		_ = tx.Rollback()
		t.Fatalf("SealRun returned before uncommitted writer committed: %+v", res)
	case <-time.After(50 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	res := <-done
	if res.err != nil || !IsValidHexSHA256(res.digest) {
		t.Fatalf("SealRun: %+v", res)
	}

	sealed, ok, err := wdb.GetRun(ctx, "r1")
	if err != nil || !ok || !sealed.Sealed || sealed.RunDigest != res.digest || sealed.PeakMemoryBytes == nil || *sealed.PeakMemoryBytes != rss1 {
		t.Fatalf("GetRun after seal: ok=%v run=%+v err=%v", ok, sealed, err)
	}
	cases, err := wdb.ListRunCases(ctx, "r1", Budget{})
	if err != nil || len(cases) != 2 || cases[0].Passed == nil || !*cases[0].Passed {
		t.Fatalf("ListRunCases: %+v err=%v", cases, err)
	}
	if tel, err := wdb.ListRunTelemetry(ctx, "r1", Budget{}); err != nil || len(tel) != 1 || *tel[0].RSSBytes != rss1 {
		t.Fatalf("ListRunTelemetry: %+v err=%v", tel, err)
	}
	wantDigest, err := ComputeRunDigest(sealed, cases)
	if err != nil || wantDigest != res.digest {
		t.Fatalf("torn run_digest: got %q want %q err=%v", res.digest, wantDigest, err)
	}

	// Sealed run protection: unseal, overwrite, colliding run_path, mutating re-seal all fail closed.
	if err := wdb.BeginRun(ctx, sealed); !errors.Is(err, errRunSealed) {
		t.Fatalf("BeginRun on sealed = %v, want errRunSealed", err)
	}
	mut := sealed
	mut.Status = "failed"
	if err := wdb.UpsertRun(ctx, mut); !errors.Is(err, errRunSealed) {
		t.Fatalf("UpsertRun mutation on sealed = %v, want errRunSealed", err)
	}
	if err := wdb.UpsertRun(ctx, RunRecord{RunID: "r-collide", RunPath: runPath, Status: "running"}); !errors.Is(err, errRunSealed) {
		t.Fatalf("colliding run_path on sealed = %v, want errRunSealed", err)
	}
	// Identical re-seal and non-regressing telemetry_indexed=false succeed.
	keep := sealParams
	keep.TelemetryIndexed = false
	if d2, err := wdb.SealRun(ctx, keep); err != nil || d2 != res.digest {
		t.Fatalf("non-regressing re-seal = (%q, %v)", d2, err)
	}
	mutSeal := sealParams
	mutSeal.Status = "failed"
	if _, err := wdb.SealRun(ctx, mutSeal); !errors.Is(err, errRunSealed) {
		t.Fatalf("mutating re-seal = %v, want errRunSealed", err)
	}
	// Legacy sealed row with telemetry_indexed=0 allows ReplaceRunTelemetry backfill and heals 0 -> 1 via SealRun,
	// but still rejects UpsertRun, case mutations, and AppendRunTelemetry.
	if _, err := wdb.DB().Writer.ExecContext(ctx, `UPDATE runs SET telemetry_indexed = 0 WHERE run_id = 'r1';`); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertRun(ctx, sealed); !errors.Is(err, errRunSealed) {
		t.Fatalf("UpsertRun telemetry flip on sealed = %v, want errRunSealed", err)
	}
	if err := wdb.UpsertRunCases(ctx, []RunCaseRecord{{RunID: "r1", Ord: 0, CaseID: "c0", ExecutionState: "failed"}}); !errors.Is(err, errRunSealed) {
		t.Fatalf("UpsertRunCases on sealed unindexed = %v, want errRunSealed", err)
	}
	if err := wdb.UpsertRunCaseWithTelemetry(ctx, RunCaseRecord{RunID: "r1", Ord: 0, CaseID: "c0", ExecutionState: "failed"}, nil); !errors.Is(err, errRunSealed) {
		t.Fatalf("UpsertRunCaseWithTelemetry on sealed unindexed = %v, want errRunSealed", err)
	}
	if err := wdb.AppendRunTelemetry(ctx, "r1", []RunTelemetryRecord{{RunID: "r1", Seq: 2, MetricName: "rss", RSSBytes: &rss1}}); !errors.Is(err, errRunSealed) {
		t.Fatalf("AppendRunTelemetry on sealed unindexed = %v, want errRunSealed", err)
	}
	if err := wdb.ReplaceRunTelemetry(ctx, "r1", []RunTelemetryRecord{
		{RunID: "r1", Seq: 1, Phase: "request", MetricName: "rss", RSSBytes: &rss1, RecordedAt: "2026-04-01T10:00:01Z"},
	}); err != nil {
		t.Fatalf("ReplaceRunTelemetry backfill on sealed unindexed = %v, want nil", err)
	}
	if d2, err := wdb.SealRun(ctx, sealParams); err != nil || d2 != res.digest {
		t.Fatalf("SealRun telemetry heal = (%q, %v)", d2, err)
	}

	// Colliding unsealed run_path recycles cleanly, and ListRuns paginates in reverse chronological order.
	uPath := filepath.Join(ws, "results", "unsealed")
	if err := wdb.BeginRun(ctx, RunRecord{RunID: "u1", RunPath: uPath, StartedAt: "2026-04-02T10:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.BeginRun(ctx, RunRecord{RunID: "u2", RunPath: uPath, StartedAt: "2026-04-03T10:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := wdb.GetRun(ctx, "u1"); ok {
		t.Fatal("expected unsealed u1 replaced")
	}
	p1, err := wdb.ListRuns(ctx, RunListOptions{Limit: 1, Offset: 0})
	if err != nil || len(p1) != 1 || p1[0].RunID != "u2" {
		t.Fatalf("ListRuns page1: %+v err=%v", p1, err)
	}
	p2, err := wdb.ListRuns(ctx, RunListOptions{Limit: 1, Offset: 1})
	if err != nil || len(p2) != 1 || p2[0].RunID != "r1" {
		t.Fatalf("ListRuns page2: %+v err=%v", p2, err)
	}
	// Sealed run with telemetry_indexed=1 rejects ReplaceRunTelemetry and preserves telemetry.
	if err := wdb.ReplaceRunTelemetry(ctx, "r1", nil); !errors.Is(err, errRunSealed) {
		t.Fatalf("ReplaceRunTelemetry on sealed indexed = %v, want errRunSealed", err)
	}
	if tel, err := wdb.ListRunTelemetry(ctx, "r1", Budget{}); err != nil || len(tel) != 1 {
		t.Fatalf("sealed telemetry modified unexpectedly: got %v err=%v", tel, err)
	}
	// Unsealed run allows AppendRunTelemetry and ReplaceRunTelemetry(nil).
	if err := wdb.AppendRunTelemetry(ctx, "u2", []RunTelemetryRecord{{Seq: 1, MetricName: "rss", RSSBytes: &rss1}}); err != nil {
		t.Fatalf("AppendRunTelemetry on unsealed = %v", err)
	}
	if err := wdb.ReplaceRunTelemetry(ctx, "u2", nil); err != nil {
		t.Fatalf("ReplaceRunTelemetry(nil) on unsealed = %v", err)
	}
	if tel, err := wdb.ListRunTelemetry(ctx, "u2", Budget{}); err != nil || len(tel) != 0 {
		t.Fatalf("expected empty telemetry on unsealed after ReplaceRunTelemetry(nil), got %v err=%v", tel, err)
	}
}

func TestSealedRunCasesAndTelemetryImmutability(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, AllowDeleteFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wdb.Close() }()

	const sealedID = "run-sealed-immutable"
	const unsealedID = "run-unsealed-peer"
	if err := wdb.BeginRun(ctx, RunRecord{RunID: sealedID, ModelName: "m1", EngineName: "llama-cpp", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.BeginRun(ctx, RunRecord{RunID: unsealedID, ModelName: "m1", EngineName: "llama-cpp", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	passTrue, passFalse := true, false
	toks, fakeToks := int64(42), int64(999999)
	rss := int64(1024)
	if err := wdb.UpsertRunCases(ctx, []RunCaseRecord{{
		RunID: sealedID, Ord: 0, CaseID: "c1", ExecutionState: "completed", QualityState: "pass",
		Passed: &passTrue, CompletionTokens: &toks, ResponseText: "original answer",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.ReplaceRunTelemetry(ctx, sealedID, []RunTelemetryRecord{{
		RunID: sealedID, Seq: 1, MetricName: "service_rss", RSSBytes: &rss,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.ReplaceRunTelemetry(ctx, unsealedID, []RunTelemetryRecord{{
		RunID: unsealedID, Seq: 1, MetricName: "service_rss", RSSBytes: &rss,
	}}); err != nil {
		t.Fatal(err)
	}

	digest, err := wdb.SealRun(ctx, RunSealParams{
		RunID: sealedID, Status: "complete", Completeness: "complete", StopReason: "plan_finished",
		PassedCases: 1, ValidCases: 1, TotalCases: 1, TelemetryIndexed: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	tamperedCase := RunCaseRecord{
		RunID: sealedID, Ord: 0, CaseID: "c1", ExecutionState: "failed", QualityState: "fail",
		Passed: &passFalse, CompletionTokens: &fakeToks, ResponseText: "TAMPERED",
	}
	if err := wdb.UpsertRunCases(ctx, []RunCaseRecord{tamperedCase}); !errors.Is(err, errRunSealed) {
		t.Fatalf("UpsertRunCases on sealed = %v, want errRunSealed", err)
	}
	// Mixed batch with an unsealed run followed by a sealed run must roll back atomically.
	if err := wdb.UpsertRunCases(ctx, []RunCaseRecord{
		{RunID: unsealedID, Ord: 0, CaseID: "u0", ExecutionState: "completed", ResponseText: "should rollback"},
		tamperedCase,
	}); !errors.Is(err, errRunSealed) {
		t.Fatalf("mixed UpsertRunCases = %v, want errRunSealed", err)
	}
	if uCases, err := wdb.ListRunCases(ctx, unsealedID, Budget{}); err != nil || len(uCases) != 0 {
		t.Fatalf("mixed UpsertRunCases did not roll back unsealed case: %+v err=%v", uCases, err)
	}
	if err := wdb.UpsertRunCaseWithTelemetry(ctx, tamperedCase, nil); !errors.Is(err, errRunSealed) {
		t.Fatalf("UpsertRunCaseWithTelemetry on sealed = %v, want errRunSealed", err)
	}
	// Cross-run telemetry smuggling via unsealed primary run_id must also fail closed and roll back.
	if err := wdb.UpsertRunCaseWithTelemetry(ctx, RunCaseRecord{
		RunID: unsealedID, Ord: 0, CaseID: "u0", ExecutionState: "completed",
	}, []RunTelemetryRecord{{RunID: sealedID, Seq: 2, MetricName: "service_rss", RSSBytes: &rss}}); !errors.Is(err, errRunSealed) {
		t.Fatalf("cross-run UpsertRunCaseWithTelemetry = %v, want errRunSealed", err)
	}
	if err := wdb.AppendRunTelemetry(ctx, sealedID, []RunTelemetryRecord{{Seq: 2, MetricName: "service_rss", RSSBytes: &rss}}); !errors.Is(err, errRunSealed) {
		t.Fatalf("AppendRunTelemetry on sealed = %v, want errRunSealed", err)
	}
	if err := wdb.AppendRunTelemetry(ctx, unsealedID, []RunTelemetryRecord{{RunID: sealedID, Seq: 2, MetricName: "service_rss", RSSBytes: &rss}}); !errors.Is(err, errRunSealed) {
		t.Fatalf("cross-run AppendRunTelemetry = %v, want errRunSealed", err)
	}
	if err := wdb.ReplaceRunTelemetry(ctx, sealedID, nil); !errors.Is(err, errRunSealed) {
		t.Fatalf("ReplaceRunTelemetry(nil) on sealed = %v, want errRunSealed", err)
	}
	if err := wdb.ReplaceRunTelemetry(ctx, sealedID, []RunTelemetryRecord{{Seq: 9, MetricName: "service_rss", RSSBytes: &rss}}); !errors.Is(err, errRunSealed) {
		t.Fatalf("ReplaceRunTelemetry(rows) on sealed = %v, want errRunSealed", err)
	}
	if err := wdb.ReplaceRunTelemetry(ctx, unsealedID, []RunTelemetryRecord{{RunID: sealedID, Seq: 9, MetricName: "service_rss", RSSBytes: &rss}}); !errors.Is(err, errRunSealed) {
		t.Fatalf("cross-run ReplaceRunTelemetry = %v, want errRunSealed", err)
	}
	if uTel, err := wdb.ListRunTelemetry(ctx, unsealedID, Budget{}); err != nil || len(uTel) != 1 {
		t.Fatalf("cross-run ReplaceRunTelemetry did not roll back unsealed telemetry: %+v err=%v", uTel, err)
	}

	runAfter, found, err := wdb.GetRun(ctx, sealedID)
	if err != nil || !found {
		t.Fatalf("GetRun: found=%v err=%v", found, err)
	}
	casesAfter, err := wdb.ListRunCases(ctx, sealedID, Budget{})
	if err != nil || len(casesAfter) != 1 || casesAfter[0].ResponseText != "original answer" {
		t.Fatalf("sealed cases tampered: %+v err=%v", casesAfter, err)
	}
	telAfter, err := wdb.ListRunTelemetry(ctx, sealedID, Budget{})
	if err != nil || len(telAfter) != 1 || telAfter[0].Seq != 1 {
		t.Fatalf("sealed telemetry tampered: %+v err=%v", telAfter, err)
	}
	recomputed, err := ComputeRunDigest(runAfter, casesAfter)
	if err != nil || recomputed != digest {
		t.Fatalf("sealed RunDigest mismatch: got %q want %q err=%v", recomputed, digest, err)
	}
}

func TestReplaceRunCasesAtomicAndSealedProtection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, AllowDeleteFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wdb.Close() }()

	if err := wdb.BeginRun(ctx, RunRecord{RunID: "u-shrink", ModelName: "m", EngineName: "e"}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertRunCases(ctx, []RunCaseRecord{
		{RunID: "u-shrink", Ord: 0, CaseID: "c0", ExecutionState: "completed"},
		{RunID: "u-shrink", Ord: 1, CaseID: "c1-stale", ExecutionState: "completed"},
		{RunID: "u-shrink", Ord: 2, CaseID: "c2-stale", ExecutionState: "completed"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.ReplaceRunCases(ctx, "u-shrink", []RunCaseRecord{
		{Ord: 0, CaseID: "c0", ExecutionState: "completed", ResponseText: "fresh"},
	}); err != nil {
		t.Fatalf("ReplaceRunCases shrink: %v", err)
	}
	gotCases, err := wdb.ListRunCases(ctx, "u-shrink", Budget{})
	if err != nil || len(gotCases) != 1 || gotCases[0].CaseID != "c0" || gotCases[0].ResponseText != "fresh" {
		t.Fatalf("unexpected cases after shrink: %+v err=%v", gotCases, err)
	}

	// Empty replacement wipes stale rows on an unsealed run.
	if err := wdb.BeginRun(ctx, RunRecord{RunID: "u-wipe", ModelName: "m", EngineName: "e"}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertRunCases(ctx, []RunCaseRecord{
		{RunID: "u-wipe", Ord: 0, CaseID: "stale-0", ExecutionState: "completed"},
		{RunID: "u-wipe", Ord: 1, CaseID: "stale-1", ExecutionState: "completed"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.ReplaceRunCases(ctx, "u-wipe", nil); err != nil {
		t.Fatalf("ReplaceRunCases(nil) on unsealed: %v", err)
	}
	if wiped, err := wdb.ListRunCases(ctx, "u-wipe", Budget{}); err != nil || len(wiped) != 0 {
		t.Fatalf("expected 0 cases after empty replace: %+v err=%v", wiped, err)
	}

	// Sealed run rejects ReplaceRunCases (non-empty and empty), even when telemetry_indexed=0.
	if _, err := wdb.SealRun(ctx, RunSealParams{
		RunID: "u-shrink", Status: "complete", Completeness: "complete", StopReason: "plan_finished",
		TotalCases: 1, TelemetryIndexed: false,
	}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.ReplaceRunCases(ctx, "u-shrink", nil); !errors.Is(err, errRunSealed) {
		t.Fatalf("ReplaceRunCases(nil) on sealed unindexed = %v, want errRunSealed", err)
	}
	if err := wdb.ReplaceRunCases(ctx, "u-shrink", []RunCaseRecord{
		{RunID: "u-shrink", Ord: 0, CaseID: "c0", ExecutionState: "failed"},
	}); !errors.Is(err, errRunSealed) {
		t.Fatalf("ReplaceRunCases(rows) on sealed unindexed = %v, want errRunSealed", err)
	}
	// Cross-run smuggling through an unsealed run must fail closed without wiping target rows.
	if err := wdb.UpsertRunCases(ctx, []RunCaseRecord{
		{RunID: "u-wipe", Ord: 0, CaseID: "keep", ExecutionState: "completed"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.ReplaceRunCases(ctx, "u-wipe", []RunCaseRecord{
		{RunID: "u-shrink", Ord: 0, CaseID: "smuggle", ExecutionState: "failed"},
	}); !errors.Is(err, errRunSealed) {
		t.Fatalf("cross-run ReplaceRunCases = %v, want errRunSealed", err)
	}
	if kept, err := wdb.ListRunCases(ctx, "u-wipe", Budget{}); err != nil || len(kept) != 1 || kept[0].CaseID != "keep" {
		t.Fatalf("failed ReplaceRunCases did not roll back: %+v err=%v", kept, err)
	}
	if sealedCases, err := wdb.ListRunCases(ctx, "u-shrink", Budget{}); err != nil || len(sealedCases) != 1 || sealedCases[0].ResponseText != "fresh" {
		t.Fatalf("sealed cases modified: %+v err=%v", sealedCases, err)
	}
}

func TestRejectNonFiniteFloatsInWorkspaceRuns(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, AllowDeleteFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wdb.Close() }()

	if err := wdb.BeginRun(ctx, RunRecord{RunID: "r-valid", ModelName: "m", EngineName: "e"}); err != nil {
		t.Fatal(err)
	}
	okFloat := 12.5
	if err := wdb.UpsertRunCases(ctx, []RunCaseRecord{{
		RunID: "r-valid", Ord: 0, CaseID: "c0", ExecutionState: "completed", TTFTMS: &okFloat,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.AppendRunTelemetry(ctx, "r-valid", []RunTelemetryRecord{{
		RunID: "r-valid", Seq: 1, MetricName: "cpu", CPUPct: &okFloat,
	}}); err != nil {
		t.Fatal(err)
	}

	nonFinite := []struct {
		name string
		val  float64
	}{
		{"NaN", math.NaN()},
		{"+Inf", math.Inf(1)},
		{"-Inf", math.Inf(-1)},
	}

	for _, nf := range nonFinite {
		v := nf.val
		t.Run(nf.name, func(t *testing.T) {
			if err := wdb.BeginRun(ctx, RunRecord{RunID: "r-bad-" + nf.name, PassRate: &v}); err == nil {
				t.Fatalf("BeginRun(%s PassRate) expected error", nf.name)
			}
			if _, found, err := wdb.GetRun(ctx, "r-bad-"+nf.name); err != nil || found {
				t.Fatalf("rejected BeginRun persisted row: found=%v err=%v", found, err)
			}
			for _, rec := range []RunRecord{
				{RunID: "r-valid", DecodeTPS: &v},
				{RunID: "r-valid", OutputTPS: &v},
				{RunID: "r-valid", PrefillTPS: &v},
				{RunID: "r-valid", LatencyP50MS: &v},
				{RunID: "r-valid", LatencyP95MS: &v},
			} {
				if err := wdb.UpsertRun(ctx, rec); err == nil {
					t.Fatalf("UpsertRun(%+v) expected error", rec)
				}
			}
			for _, c := range []RunCaseRecord{
				{RunID: "r-valid", Ord: 1, CaseID: "c1", TTFTMS: &v},
				{RunID: "r-valid", Ord: 1, CaseID: "c1", DecodeTPS: &v},
				{RunID: "r-valid", Ord: 1, CaseID: "c1", OutputTPS: &v},
				{RunID: "r-valid", Ord: 1, CaseID: "c1", DurationMS: &v},
			} {
				if err := wdb.UpsertRunCases(ctx, []RunCaseRecord{
					{RunID: "r-valid", Ord: 2, CaseID: "c2", ExecutionState: "completed"},
					c,
				}); err == nil {
					t.Fatalf("UpsertRunCases(%+v) expected error", c)
				}
				if err := wdb.UpsertRunCaseWithTelemetry(ctx, c, nil); err == nil {
					t.Fatalf("UpsertRunCaseWithTelemetry(bad case %+v) expected error", c)
				}
				if err := wdb.ReplaceRunCases(ctx, "r-valid", []RunCaseRecord{c}); err == nil {
					t.Fatalf("ReplaceRunCases(%+v) expected error", c)
				}
			}
			for _, tel := range []RunTelemetryRecord{
				{RunID: "r-valid", Seq: 2, MetricName: "cpu", CPUPct: &v},
				{RunID: "r-valid", Seq: 2, MetricName: "gpu", GPUUtilPct: &v},
				{RunID: "r-valid", Seq: 2, MetricName: "pwr", PowerWatts: &v},
			} {
				if err := wdb.UpsertRunCaseWithTelemetry(ctx, RunCaseRecord{
					RunID: "r-valid", Ord: 3, CaseID: "c3", ExecutionState: "completed",
				}, []RunTelemetryRecord{tel}); err == nil {
					t.Fatalf("UpsertRunCaseWithTelemetry(bad tel %+v) expected error", tel)
				}
				if err := wdb.AppendRunTelemetry(ctx, "r-valid", []RunTelemetryRecord{tel}); err == nil {
					t.Fatalf("AppendRunTelemetry(%+v) expected error", tel)
				}
				if err := wdb.ReplaceRunTelemetry(ctx, "r-valid", []RunTelemetryRecord{tel}); err == nil {
					t.Fatalf("ReplaceRunTelemetry(%+v) expected error", tel)
				}
			}
			if _, err := wdb.SealRun(ctx, RunSealParams{
				RunID: "r-valid", Status: "complete", Completeness: "complete", DecodeTPS: &v,
			}); err == nil {
				t.Fatalf("SealRun(%s DecodeTPS) expected error", nf.name)
			}
		})
	}

	// Verify none of the rejected writes modified or deleted existing data.
	gotRun, found, err := wdb.GetRun(ctx, "r-valid")
	if err != nil || !found || gotRun.Sealed {
		t.Fatalf("r-valid unexpected state: found=%v sealed=%v err=%v", found, gotRun.Sealed, err)
	}
	if cases, err := wdb.ListRunCases(ctx, "r-valid", Budget{}); err != nil || len(cases) != 1 || cases[0].CaseID != "c0" {
		t.Fatalf("existing cases altered after rejected writes: %+v err=%v", cases, err)
	}
	if tel, err := wdb.ListRunTelemetry(ctx, "r-valid", Budget{}); err != nil || len(tel) != 1 || tel[0].Seq != 1 {
		t.Fatalf("existing telemetry altered after rejected writes: %+v err=%v", tel, err)
	}
}
