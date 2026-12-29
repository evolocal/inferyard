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
	explicitExtras := RunDigestExtras{
		StartupParamsJSON:  " { } ",
		ConfigSnapshotJSON: "{}\n",
		EnvSnapshotJSON:    "{}",
		L05StatsJSON:       "{}",
		LimitationsJSON:    " [ ] ",
	}

	passT, passF := true, false
	casesA := []RunCaseRecord{
		{RunID: "r-digest", Ord: 0, CaseID: "c0", ExecutionState: "completed", Passed: &passF, QualityState: "fail", ResponseText: "ok"},
		{RunID: "r-digest", Ord: 1, CaseID: "c1", ExecutionState: "completed", Passed: &passT, QualityState: "pass", ResponseText: "ok2"},
	}
	casesRescored := []RunCaseRecord{casesA[1], casesA[0]}
	casesRescored[1].Passed = &passT
	casesRescored[1].QualityState = "pass"
	casesRescored[1].ScoreDetailJSON = `{"rescored":true}`

	d1, err := ComputeRunDigest(base, RunDigestExtras{}, casesA)
	if err != nil || !IsValidHexSHA256(d1) {
		t.Fatalf("ComputeRunDigest(base): %q err=%v", d1, err)
	}
	d2, err := ComputeRunDigest(base, explicitExtras, casesRescored)
	if err != nil || d1 != d2 {
		t.Fatalf("digest mismatch across whitespace/rescore/order: %q vs %q err=%v", d1, d2, err)
	}
	if _, err := ComputeRunDigest(base, RunDigestExtras{StartupParamsJSON: "{not-json"}, nil); err == nil {
		t.Fatal("expected error for malformed JSON in ComputeRunDigest")
	}
}

func TestRunsLifecycleSealingProtectionSharedBlobsAndPagination(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wdb.Close() }()

	runPath := filepath.Join(ws, "results", "r1")
	envJSON := `{"cpu_model":"Apple M3 Max","memory_total_bytes":68719476736}`
	cfgJSON := `{"model":{"display_name":"Qwen3-4B"},"engine":{"family":"llama-cpp","backend":"metal"},"conditions":{"context_size":8192}}`
	if err := wdb.BeginRun(ctx, RunRecord{
		RunID: "r1", RunPath: runPath, ModelName: "Qwen3-4B", EngineName: "llama-cpp",
		TelemetryIndexed: true, StartedAt: "2026-04-01T10:00:00Z",
		EnvSnapshotJSON: envJSON, ConfigSnapshotJSON: cfgJSON,
	}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertRun(ctx, RunRecord{
		RunID: "r1", RunPath: runPath, ModelName: "Qwen3-4B", EngineName: "llama-cpp",
		Status: "finalizing", TelemetryIndexed: false, StartedAt: "2026-04-01T10:00:00Z",
		EnvSnapshotJSON: envJSON, ConfigSnapshotJSON: cfgJSON,
	}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := wdb.GetRun(ctx, "r1"); err != nil || !ok || got.Status != "finalizing" || !got.TelemetryIndexed {
		t.Fatalf("unsealed update state unexpected: ok=%v got=%+v err=%v", ok, got, err)
	}

	rss1 := int64(1 << 30)
	dec := 45.2
	tx, err := wdb.DB().Writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	sealParams := RunSealParams{
		RunID: "r1", Status: "complete", Completeness: "complete", StopReason: "plan_finished",
		TotalCases: 2, FinishedAt: "2026-04-01T10:01:00Z", TelemetryIndexed: true, DecodeTPS: &dec, PeakMemoryBytes: &rss1,
		EnvSnapshotJSON: envJSON, ConfigSnapshotJSON: cfgJSON,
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

	if err := wdb.BeginRun(ctx, RunRecord{
		RunID: "r-heal", RunPath: filepath.Join(ws, "results", "r-heal"), ModelName: "Qwen3-4B", EngineName: "llama-cpp",
		StartedAt: "2026-04-01T11:00:00Z", EnvSnapshotJSON: envJSON, ConfigSnapshotJSON: cfgJSON,
	}); err != nil {
		t.Fatal(err)
	}
	healSeal := RunSealParams{
		RunID: "r-heal", Status: "complete", Completeness: "complete", StopReason: "plan_finished",
		FinishedAt: "2026-04-01T11:01:00Z", TelemetryIndexed: false, EnvSnapshotJSON: envJSON, ConfigSnapshotJSON: cfgJSON,
	}
	dHeal, err := wdb.SealRun(ctx, healSeal)
	if err != nil {
		t.Fatal(err)
	}
	unindexed, _, _ := wdb.GetRun(ctx, "r-heal")
	flip := unindexed
	flip.TelemetryIndexed = true
	if err := wdb.UpsertRun(ctx, flip); !errors.Is(err, errRunSealed) {
		t.Fatalf("UpsertRun telemetry flip on sealed = %v, want errRunSealed", err)
	}
	healSeal.TelemetryIndexed = true
	if d2, err := wdb.SealRun(ctx, healSeal); err != nil || d2 != dHeal {
		t.Fatalf("SealRun telemetry heal = (%q, %v)", d2, err)
	}
	if healed, ok, err := wdb.GetRun(ctx, "r-heal"); err != nil || !ok || !healed.TelemetryIndexed {
		t.Fatalf("healed run unexpected: ok=%v run=%+v err=%v", ok, healed, err)
	}

	var blobCnt int
	if err := wdb.DB().Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM shared_blobs;`).Scan(&blobCnt); err != nil || blobCnt != 2 {
		t.Fatalf("expected 2 deduplicated shared_blobs (env + cfg) across 2 identical runs, got %d (err=%v)", blobCnt, err)
	}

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
	if err != nil || len(p2) != 1 || p2[0].RunID != "r-heal" {
		t.Fatalf("ListRuns page2: %+v err=%v", p2, err)
	}

	if err := wdb.DeleteRun(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	if err := wdb.DeleteRun(ctx, "r-heal"); err != nil {
		t.Fatal(err)
	}
	if err := wdb.DB().Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM shared_blobs;`).Scan(&blobCnt); err != nil || blobCnt != 0 {
		t.Fatalf("expected orphan shared_blobs pruned after DeleteRun, got %d (err=%v)", blobCnt, err)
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
			if _, err := wdb.SealRun(ctx, RunSealParams{
				RunID: "r-valid", Status: "complete", Completeness: "complete", DecodeTPS: &v,
			}); err == nil {
				t.Fatalf("SealRun(%s DecodeTPS) expected error", nf.name)
			}
		})
	}

	gotRun, found, err := wdb.GetRun(ctx, "r-valid")
	if err != nil || !found || gotRun.Sealed {
		t.Fatalf("r-valid unexpected state: found=%v sealed=%v err=%v", found, gotRun.Sealed, err)
	}
}
