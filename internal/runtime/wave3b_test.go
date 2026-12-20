package runtime

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/community"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/hostlock"
	"inferyard/internal/reporting"
	"inferyard/internal/store"
)

func TestWave3BEndToEndWorkspaceDBReportRescoreAndCommunity(t *testing.T) {
	ctx := context.Background()
	env := setupPrismTestEnv(t, 1)
	// Use community-recognized suite name "zh-smoke-v3" so ProjectStoreRun passes suite allowlist.
	bRaw, err := os.ReadFile(filepath.Join(env.dir, "bundle.json"))
	if err != nil {
		t.Fatal(err)
	}
	bParsed, err := canonicaljson.ParseStrict(bRaw)
	if err != nil {
		t.Fatal(err)
	}
	bMap := bParsed.(map[string]any)
	bMap["bundle_id"] = "zh-smoke-v3"
	bBytes, _ := canonicaljson.MarshalCompact(bMap)
	if err := os.WriteFile(filepath.Join(env.dir, "bundle.json"), bBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	lockPath := filepath.Join(env.lockDir, hostlock.LockFileName)
	statePath := filepath.Join(env.lockDir, hostlock.StateFileName)

	run1 := ExecuteSingleRun(ctx, SingleRunOptions{
		ConfigPath:     env.configPath,
		LockPath:       lockPath,
		StatePath:      statePath,
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
		WorkspaceDB:    wdb,
	})
	if run1.ExitCode != 0 || run1.Status != "finished" || run1.Completeness != "complete" || run1.RunID == nil || run1.EvidenceDir == nil {
		t.Fatalf("run1 failed: %+v", run1)
	}

	// Second run using the same bundle must deduplicate to 1 row in bundles table.
	run2 := ExecuteSingleRun(ctx, SingleRunOptions{
		ConfigPath:     env.configPath,
		OutputRoot:     filepath.Join(env.dir, "runs-2"),
		LockPath:       lockPath,
		StatePath:      statePath,
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
		WorkspaceDB:    wdb,
	})
	if run2.ExitCode != 0 || run2.RunID == nil {
		t.Fatalf("run2 failed: %+v", run2)
	}
	bundleCount, err := wdb.CountBundles(ctx)
	if err != nil || bundleCount != 1 {
		t.Fatalf("expected 1 deduplicated bundle row across 2 runs, got %d (err=%v)", bundleCount, err)
	}

	// Verify runs, run_cases, run_telemetry, and deterministic run_digest in workspace.db.
	storedRun, found, err := wdb.GetRun(ctx, *run1.RunID)
	if err != nil || !found {
		t.Fatalf("GetRun(%s): found=%v err=%v", *run1.RunID, found, err)
	}
	if !storedRun.Sealed || !store.IsValidHexSHA256(storedRun.RunDigest) {
		t.Fatalf("expected sealed run with 64-hex run_digest, got sealed=%v digest=%q", storedRun.Sealed, storedRun.RunDigest)
	}
	if storedRun.PassedCases != 2 || storedRun.ValidCases != 2 || storedRun.TotalCases != 2 {
		t.Fatalf("unexpected run totals: passed=%d valid=%d total=%d", storedRun.PassedCases, storedRun.ValidCases, storedRun.TotalCases)
	}
	storedCases, err := wdb.ListRunCases(ctx, *run1.RunID, store.Budget{})
	if err != nil || len(storedCases) != 2 {
		t.Fatalf("ListRunCases: len=%d err=%v", len(storedCases), err)
	}
	storedTel, err := wdb.ListRunTelemetry(ctx, *run1.RunID, store.Budget{})
	if err != nil || len(storedTel) == 0 {
		t.Fatalf("expected telemetry rows persisted in workspace.db, got len=%d err=%v", len(storedTel), err)
	}

	// Delete disk events.jsonl.gz to prove BuildStudioReportFromStore needs 0 disk decompression.
	_ = os.Remove(filepath.Join(*run1.EvidenceDir, "events.jsonl.gz"))
	_ = os.Remove(filepath.Join(*run1.EvidenceDir, "events.jsonl"))
	reportDoc, tuningSnaps, err := reporting.BuildStudioReportFromStore(ctx, wdb, []string{*run1.RunID})
	if err != nil {
		t.Fatalf("BuildStudioReportFromStore: %v", err)
	}
	if len(asMapSlice(reportDoc["runs"])) != 1 || len(tuningSnaps) != 1 {
		t.Fatalf("unexpected store report runs=%d tuning=%d", len(asMapSlice(reportDoc["runs"])), len(tuningSnaps))
	}

	// Community submission reads directly from workspace.db with source_manifest_sha256 == run_digest.
	sub, err := community.ProjectStoreRun(ctx, wdb, *run1.RunID, community.ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStoreRun: %v", err)
	}
	if sub.SourceManifestSHA256 != storedRun.RunDigest {
		t.Fatalf("community source_manifest_sha256=%q want run_digest=%q", sub.SourceManifestSHA256, storedRun.RunDigest)
	}

	// Offline rescore in workspace.db updates scores in ms and preserves run_digest.
	origDigest := storedRun.RunDigest
	rescoreRes, err := analysis.RescoreRunInStoreWithScorer(ctx, wdb, *run1.RunID, "custom.wave3b", func(caseDoc map[string]any, answer string, policy map[string]any, version, finishReason string) (map[string]any, error) {
		qs := "pass"
		if asString(caseDoc["case_id"]) == "math-02" {
			qs = "fail"
		}
		return map[string]any{"category": asString(caseDoc["category"]), "quality_state": qs, "scorer": version}, nil
	})
	if err != nil {
		t.Fatalf("RescoreRunInStoreWithScorer: %v", err)
	}
	if rescoreRes.Passed != 1 || rescoreRes.Valid != 2 || rescoreRes.RunDigest != origDigest {
		t.Fatalf("unexpected rescore result: %+v", rescoreRes)
	}
}

func TestWave3BTrialScopedHostLockReducesWritesAndKeepsDirtyOnFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	ctx := context.Background()
	env := setupPrismTestEnv(t, 1)

	// Expand bundle to 5 formal math cases (+ 1 warmup + 2 probe requests = 8 requests total).
	cases := make([]any, 0, 5)
	for i := 1; i <= 5; i++ {
		prompt := fmt.Sprintf("计算%d+%d米", i, i)
		ans := fmt.Sprintf("%d米", i*2)
		env.server.answers[prompt] = ans
		cases = append(cases, map[string]any{
			"case_id":          fmt.Sprintf("math-%02d", i),
			"category":         "math",
			"prompt":           prompt,
			"reference_answer": ans,
			"rules":            map[string]any{"expected": i * 2, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0},
		})
	}
	bundleRaw, err := os.ReadFile(filepath.Join(env.dir, "bundle.json"))
	if err != nil {
		t.Fatal(err)
	}
	parsedB, err := canonicaljson.ParseStrict(bundleRaw)
	if err != nil {
		t.Fatal(err)
	}
	bundleMap := parsedB.(map[string]any)
	bundleMap["cases"] = cases
	newBundleBytes, _ := canonicaljson.MarshalCompact(bundleMap)
	if err := os.WriteFile(filepath.Join(env.dir, "bundle.json"), newBundleBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	loaded, err := loadSingleConfig(ctx, SingleRunOptions{ConfigPath: env.configPath})
	if err != nil {
		t.Fatalf("loadSingleConfig: %v", err)
	}
	plan, err := config.CompileSinglePlan(loaded.Config, loaded.Bundle, "")
	if err != nil {
		t.Fatalf("CompileSinglePlan: %v", err)
	}
	trialID := asString(asMapSlice(plan["trials"])[0]["trial_id"])

	// 1. Clean 5-case trial (8 total HTTP requests) must write host-state.json ONLY TWICE (1 MarkDirty + 1 MarkClean).
	lockPath := filepath.Join(env.lockDir, hostlock.LockFileName)
	statePath := filepath.Join(env.lockDir, hostlock.StateFileName)
	lock, err := hostlock.Acquire(lockPath, statePath)
	if err != nil {
		t.Fatalf("hostlock.Acquire: %v", err)
	}
	deps := &TrialDependencies{
		Preflight:   env.mockPreflight(),
		Sampler:     mockMemorySampler,
		Environment: mockEnvSnapshot,
		LockPath:    lockPath,
		StatePath:   statePath,
	}
	out, err := RunTrial(ctx, TrialOptions{
		Plan:         plan,
		TrialID:      trialID,
		Loaded:       loaded,
		OutputRoot:   filepath.Join(env.dir, "runs-clean"),
		Dependencies: deps,
		HostLock:     lock,
	})
	_ = lock.Release()
	if err != nil || out.Code != 0 {
		t.Fatalf("clean 5-case RunTrial failed: code=%d err=%v", out.Code, err)
	}
	if writes := lock.WriteCount(); writes != 2 {
		t.Fatalf("expected trial-scoped hostlock to perform exactly 2 host-state.json writes (1 MarkDirty + 1 MarkClean) across 8 requests, got %d", writes)
	}
	stAfterClean, err := hostlock.ReadStateFile(statePath)
	if err != nil || stAfterClean == nil || stAfterClean.Dirty {
		t.Fatalf("expected clean host-state.json after successful trial, got state=%+v err=%v", stAfterClean, err)
	}

	// 2. Mid-trial failure where service remains busy (idle cannot be confirmed) MUST keep dirty=true on disk
	// and block any subsequent run without explicit dirty recovery.
	var (
		mu       sync.Mutex
		reqCount int
	)
	env.server.onChat = func(w http.ResponseWriter, r *http.Request, body map[string]any) bool {
		mu.Lock()
		reqCount++
		n := reqCount
		mu.Unlock()
		if n >= 4 {
			// Force server busy + error on mid-trial request so clean idle cannot be observed.
			env.server.mu.Lock()
			env.server.slotsBusy = true
			env.server.mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"simulated_crash"}`))
			return true
		}
		return false
	}

	failRes := ExecuteSingleRun(ctx, SingleRunOptions{
		ConfigPath:     env.configPath,
		OutputRoot:     filepath.Join(env.dir, "runs-fail"),
		LockPath:       lockPath,
		StatePath:      statePath,
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
	})
	if failRes.ExitCode == 0 {
		t.Fatalf("expected failing mid-trial run to exit non-zero, got %+v", failRes)
	}
	stAfterFail, err := hostlock.ReadStateFile(statePath)
	if err != nil || stAfterFail == nil || !stAfterFail.Dirty {
		t.Fatalf("expected dirty=true preserved in host-state.json after unconfirmed-idle failure, got state=%+v err=%v", stAfterFail, err)
	}
	if adm := hostlock.CheckAdmission(lockPath, statePath); adm.Allowed || !adm.Dirty || adm.Reason != "host_state_dirty" {
		t.Fatalf("expected hostlock.CheckAdmission blocked with host_state_dirty, got %+v", adm)
	}

	// Subsequent run without recovery while dirty/busy MUST be strictly blocked (exit 2).
	env.server.onChat = nil
	blocked := ExecuteSingleRun(ctx, SingleRunOptions{
		ConfigPath:     env.configPath,
		OutputRoot:     filepath.Join(env.dir, "runs-blocked"),
		LockPath:       lockPath,
		StatePath:      statePath,
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
	})
	if blocked.ExitCode != 2 {
		t.Fatalf("expected subsequent run blocked (exit 2) while dirty & unconfirmed idle, got %+v", blocked)
	}
}
