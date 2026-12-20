package runtime

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/analysis"
	"inferyard/internal/community"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/provisioning"
	"inferyard/internal/reporting"
	"inferyard/internal/store"
)

func copyRunDirFiles(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(src, ent.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, ent.Name()), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWorkspaceDBEndToEndReportCommunityAndFallback(t *testing.T) {
	ctx := context.Background()
	env := setupPrismTestEnv(t, 1)

	bPath := filepath.Join(env.dir, "bundle.json")
	bRaw, err := os.ReadFile(bPath)
	if err != nil {
		t.Fatal(err)
	}
	bObj, err := canonicaljson.ParseStrict(bRaw)
	if err != nil {
		t.Fatal(err)
	}
	bObj.(map[string]any)["bundle_id"] = "zh-smoke-v3"
	bOut, _ := canonicaljson.MarshalCompact(bObj)
	_ = os.WriteFile(bPath, bOut, 0o600)

	ws := filepath.Join(t.TempDir(), "ws")
	if _, err := provisioning.InitWorkspace(ctx, provisioning.InitWorkspaceOptions{OutDir: ws, Bundles: []string{"zh-smoke"}}); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	lockPath := filepath.Join(env.lockDir, hostlock.LockFileName)
	statePath := filepath.Join(env.lockDir, hostlock.StateFileName)
	run1 := ExecuteSingleRun(ctx, SingleRunOptions{
		ConfigPath: env.configPath, OutputRoot: filepath.Join(ws, "results"),
		LockPath: lockPath, StatePath: statePath,
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot, WorkspaceDB: wdb,
	})
	if run1.ExitCode != 0 || run1.Status != "finished" || run1.Completeness != "complete" || run1.RunID == nil || run1.EvidenceDir == nil {
		t.Fatalf("run1 failed: %+v", run1)
	}
	runID, runDir := *run1.RunID, *run1.EvidenceDir

	// Second run using the same bundle deduplicates to 1 row in bundles table.
	run2 := ExecuteSingleRun(ctx, SingleRunOptions{
		ConfigPath: env.configPath, OutputRoot: filepath.Join(ws, "results-2"),
		LockPath: lockPath, StatePath: statePath,
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot, WorkspaceDB: wdb,
	})
	if run2.ExitCode != 0 || run2.RunID == nil {
		t.Fatalf("run2 failed: %+v", run2)
	}
	if n, err := wdb.CountBundles(ctx); err != nil || n != 1 {
		t.Fatalf("expected 1 deduplicated bundle row, got %d (err=%v)", n, err)
	}

	storedRun, found, err := wdb.GetRun(ctx, runID)
	if err != nil || !found || !storedRun.Sealed || !store.IsValidHexSHA256(storedRun.RunDigest) {
		t.Fatalf("expected sealed run with valid digest: found=%v run=%+v err=%v", found, storedRun, err)
	}
	if storedRun.PassedCases != 2 || storedRun.ValidCases != 2 || storedRun.TotalCases != 2 ||
		storedRun.OutputTPS == nil || *storedRun.OutputTPS <= 0 ||
		storedRun.PeakMemoryBytes == nil || *storedRun.PeakMemoryBytes <= 0 {
		t.Fatalf("unexpected stored run metrics: %+v", storedRun)
	}
	if cases, err := wdb.ListRunCases(ctx, runID, store.Budget{}); err != nil || len(cases) != 2 {
		t.Fatalf("ListRunCases: len=%d err=%v", len(cases), err)
	}
	if tel, err := wdb.ListRunTelemetry(ctx, runID, store.Budget{}); err != nil || len(tel) == 0 {
		t.Fatalf("ListRunTelemetry: len=%d err=%v", len(tel), err)
	}

	// Copy before removing events.jsonl.gz so standalone baseline & CLI/Studio parity can be checked.
	standaloneDir := filepath.Join(t.TempDir(), "standalone-run")
	copyRunDirFiles(t, runDir, standaloneDir)
	fileSub, err := community.ProjectRunDir(standaloneDir, community.ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectRunDir(standalone): %v", err)
	}
	fileManifestSHA, err := community.ManifestSHA256(standaloneDir)
	if err != nil || fileSub.SourceManifestSHA256 != fileManifestSHA {
		t.Fatalf("standalone fallback digest=%q want=%q err=%v", fileSub.SourceManifestSHA256, fileManifestSHA, err)
	}

	// BuildStudioReportFromStore must work without reading events.jsonl.gz from disk.
	evGzPath := filepath.Join(runDir, "events.jsonl.gz")
	evGzBackup, _ := os.ReadFile(evGzPath)
	_ = os.Remove(evGzPath)
	_ = os.Remove(filepath.Join(runDir, "events.jsonl"))
	reportDoc, tuningSnaps, err := reporting.BuildStudioReportFromStore(ctx, wdb, []string{runID})
	if err != nil || len(asMapSlice(reportDoc["runs"])) != 1 || len(tuningSnaps) != 1 {
		t.Fatalf("BuildStudioReportFromStore: err=%v runs=%d tuning=%d", err, len(asMapSlice(reportDoc["runs"])), len(tuningSnaps))
	}
	if len(evGzBackup) > 0 {
		_ = os.WriteFile(evGzPath, evGzBackup, 0o600)
	}

	cliRes, err := community.SubmitRunDir(ctx, runDir, community.ProjectOptions{Visibility: "public"}, true, nil)
	if err != nil {
		t.Fatalf("SubmitRunDir: %v", err)
	}
	directSub, err := community.ProjectStoreRun(ctx, wdb, runID, community.ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStoreRun: %v", err)
	}
	typedRep, err := reporting.StudioReportFromMap(reportDoc)
	if err != nil {
		t.Fatalf("StudioReportFromMap: %v", err)
	}
	studioIn := community.StudioRunInputFromReportRun(typedRep.Runs[0])
	reportSub, err := community.ProjectStudioRun(runDir, studioIn, community.ProjectOptions{Visibility: "public", WorkspaceDB: wdb, RunID: runID})
	if err != nil {
		t.Fatalf("ProjectStudioRun: %v", err)
	}
	for _, dbArg := range []*store.WorkspaceDB{wdb, nil} {
		if digest, err := community.ResolveRunShareDigest(ctx, dbArg, runDir, runID); err != nil || digest != storedRun.RunDigest {
			t.Fatalf("ResolveRunShareDigest(db=%v) = (%q, %v), want %q", dbArg != nil, digest, err, storedRun.RunDigest)
		}
	}

	assertSubParity := func(name string, sub community.SubmissionPayload) {
		t.Helper()
		if sub.SourceManifestSHA256 != storedRun.RunDigest {
			t.Fatalf("%s source_manifest_sha256=%q want %q", name, sub.SourceManifestSHA256, storedRun.RunDigest)
		}
		if sub.OutputTPS == nil || fileSub.OutputTPS == nil || math.Abs(*sub.OutputTPS-*fileSub.OutputTPS) > 1e-6 {
			t.Fatalf("%s output_tps=%v want %v", name, sub.OutputTPS, fileSub.OutputTPS)
		}
		if sub.PeakMemBytes == nil || fileSub.PeakMemBytes == nil || *sub.PeakMemBytes != *fileSub.PeakMemBytes {
			t.Fatalf("%s peak_mem_bytes=%v want %v", name, sub.PeakMemBytes, fileSub.PeakMemBytes)
		}
	}
	assertSubParity("cli", cliRes.Submission)
	assertSubParity("direct", directSub)
	assertSubParity("report", reportSub)

	// Diagnostic runs remain rejected across entry points.
	diagRes := ExecuteSingleRun(ctx, SingleRunOptions{
		ConfigPath: env.configPath, OutputRoot: filepath.Join(ws, "results"), Diagnostic: true,
		LockPath: lockPath, StatePath: statePath,
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot, WorkspaceDB: wdb,
	})
	if diagRes.EvidenceDir == nil || diagRes.RunID == nil {
		t.Fatalf("diagnostic run missing outputs: %+v", diagRes)
	}
	if _, err := community.ProjectRunDir(*diagRes.EvidenceDir, community.ProjectOptions{Visibility: "public"}); err == nil || !strings.Contains(err.Error(), "diagnostic_run_not_eligible") {
		t.Fatalf("expected diagnostic_run_not_eligible, got %v", err)
	}
	if _, err := community.ResolveRunShareDigest(ctx, wdb, *diagRes.EvidenceDir, *diagRes.RunID); err == nil || !strings.Contains(err.Error(), "diagnostic_run_not_eligible") {
		t.Fatalf("expected diagnostic_run_not_eligible from ResolveRunShareDigest, got %v", err)
	}

	// Legacy un-rebuilt row (telemetry_indexed=0, NULL metrics) falls back to verified disk metrics while keeping run_digest.
	if _, err := wdb.DB().Writer.ExecContext(ctx, `UPDATE runs SET telemetry_indexed = 0, output_tps = NULL, peak_memory_bytes = NULL WHERE run_id = ?;`, runID); err != nil {
		t.Fatalf("simulate legacy row: %v", err)
	}
	legacyCLI, err := community.SubmitRunDir(ctx, runDir, community.ProjectOptions{Visibility: "public"}, true, nil)
	if err != nil {
		t.Fatalf("SubmitRunDir legacy: %v", err)
	}
	staleIn := studioIn
	staleIn.SampledPeakRSSBytes, staleIn.OutputTokensPerSecond = nil, nil
	legacyRep, err := community.ProjectStudioRun(runDir, staleIn, community.ProjectOptions{Visibility: "public", WorkspaceDB: wdb, RunID: runID})
	if err != nil {
		t.Fatalf("ProjectStudioRun legacy: %v", err)
	}
	assertSubParity("legacy-cli", legacyCLI.Submission)
	assertSubParity("legacy-report", legacyRep)

	// Tampering a sealed original file on disk fails submission even when indexed in workspace.db.
	inputsPath := filepath.Join(runDir, "inputs.json")
	origInputs, _ := os.ReadFile(inputsPath)
	_ = os.WriteFile(inputsPath, append(origInputs, ' '), 0o600)
	if _, err := community.SubmitRunDir(ctx, runDir, community.ProjectOptions{Visibility: "public"}, true, nil); err == nil || !strings.Contains(err.Error(), "original_evidence_hash_mismatch") {
		t.Fatalf("expected tampered rejection from SubmitRunDir, got %v", err)
	}
	if _, err := community.ProjectStudioRun(runDir, studioIn, community.ProjectOptions{Visibility: "public", WorkspaceDB: wdb}); err == nil || !strings.Contains(err.Error(), "original_evidence_hash_mismatch") {
		t.Fatalf("expected tampered rejection from ProjectStudioRun, got %v", err)
	}
}

func TestTrialScopedHostLockTwoWritesAndDirtyOnFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	ctx := context.Background()
	env := setupPrismTestEnv(t, 1)

	cases := make([]any, 0, 5)
	for i := 1; i <= 5; i++ {
		prompt, ans := fmt.Sprintf("计算%d+%d米", i, i), fmt.Sprintf("%d米", i*2)
		env.server.answers[prompt] = ans
		cases = append(cases, map[string]any{
			"case_id": fmt.Sprintf("math-%02d", i), "category": "math",
			"prompt": prompt, "reference_answer": ans,
			"rules": map[string]any{"expected": i * 2, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0},
		})
	}
	bRaw, _ := os.ReadFile(env.bundlePath)
	bParsed, _ := canonicaljson.ParseStrict(bRaw)
	bParsed.(map[string]any)["cases"] = cases
	bBytes, _ := canonicaljson.MarshalCompact(bParsed)
	_ = os.WriteFile(env.bundlePath, bBytes, 0o644)

	loaded, err := loadSingleConfig(ctx, SingleRunOptions{ConfigPath: env.configPath})
	if err != nil {
		t.Fatalf("loadSingleConfig: %v", err)
	}
	plan, err := config.CompileSinglePlan(loaded.Config, loaded.Bundle, "")
	if err != nil {
		t.Fatalf("CompileSinglePlan: %v", err)
	}
	trialID := asString(asMapSlice(plan["trials"])[0]["trial_id"])

	lockPath := filepath.Join(env.lockDir, hostlock.LockFileName)
	statePath := filepath.Join(env.lockDir, hostlock.StateFileName)
	lock, err := hostlock.Acquire(lockPath, statePath)
	if err != nil {
		t.Fatalf("hostlock.Acquire: %v", err)
	}
	out, err := RunTrial(ctx, TrialOptions{
		Plan: plan, TrialID: trialID, Loaded: loaded, OutputRoot: filepath.Join(env.dir, "runs-clean"),
		Dependencies: &TrialDependencies{
			Preflight: env.mockPreflight(), Sampler: mockMemorySampler, Environment: mockEnvSnapshot,
			LockPath: lockPath, StatePath: statePath,
		},
		HostLock: lock,
	})
	_ = lock.Release()
	if err != nil || out.Code != 0 {
		t.Fatalf("clean 5-case RunTrial failed: code=%d err=%v", out.Code, err)
	}
	if writes := lock.WriteCount(); writes != 2 {
		t.Fatalf("expected exactly 2 host-state writes across 8 requests, got %d", writes)
	}
	if st, err := hostlock.ReadStateFile(statePath); err != nil || st == nil || st.Dirty {
		t.Fatalf("expected clean state after trial: state=%+v err=%v", st, err)
	}

	// Mid-trial busy failure keeps dirty=true and blocks subsequent runs.
	var mu sync.Mutex
	var reqCount int
	env.server.onChat = func(w http.ResponseWriter, _ *http.Request, _ map[string]any) bool {
		mu.Lock()
		reqCount++
		n := reqCount
		mu.Unlock()
		if n >= 4 {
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
		ConfigPath: env.configPath, OutputRoot: filepath.Join(env.dir, "runs-fail"),
		LockPath: lockPath, StatePath: statePath,
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot,
	})
	if failRes.ExitCode == 0 {
		t.Fatalf("expected non-zero exit on mid-trial crash, got %+v", failRes)
	}
	if st, err := hostlock.ReadStateFile(statePath); err != nil || st == nil || !st.Dirty {
		t.Fatalf("expected dirty=true after unconfirmed-idle failure: %+v err=%v", st, err)
	}
	if adm := hostlock.CheckAdmission(lockPath, statePath); adm.Allowed || !adm.Dirty || adm.Reason != "host_state_dirty" {
		t.Fatalf("expected host_state_dirty admission block, got %+v", adm)
	}
	env.server.onChat = nil
	blocked := ExecuteSingleRun(ctx, SingleRunOptions{
		ConfigPath: env.configPath, OutputRoot: filepath.Join(env.dir, "runs-blocked"),
		LockPath: lockPath, StatePath: statePath,
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot,
	})
	if blocked.ExitCode != 2 {
		t.Fatalf("expected subsequent run blocked (exit 2) while dirty, got %+v", blocked)
	}
}

func TestTrialTeardownWorkspaceStoreAndDeadlineInvariants(t *testing.T) {
	// 1. classifyError: wrapped/joined UnsupportedFormatError always sets code=2/unsupported_format and rethrows,
	// even if ctx is cancelled, deadline expired, and safetyReason is set.
	cCtx, cancel := context.WithCancel(context.Background())
	cancel()
	dl := NewTrialDeadline(time.Now(), 10.0, nil)
	dl.Expire()
	for _, err := range []error{
		&evidence.UnsupportedFormatError{Artifact: "bundle", SavedVersion: 99, SupportedVersions: []int{3}},
		fmt.Errorf("wrap: %w", errors.Join(errors.New("sibling"), &evidence.UnsupportedFormatError{Artifact: "plan", SavedVersion: 9, SupportedVersions: []int{3}})),
	} {
		tr := &trialRun{safetyReason: "thermal_limit", deadline: dl}
		rethrow, outErr := tr.classifyError(cCtx, err)
		if !rethrow || !errors.Is(outErr, err) || tr.code != 2 || tr.reason != "unsupported_format" {
			t.Fatalf("classifyError(%v) = (%v, %v) code=%d reason=%q", err, rethrow, outErr, tr.code, tr.reason)
		}
	}

	// 2. persistCaseToWorkspaceDB & syncMissingCasesFromTrialData DecodeTPS gating + closed DB markWriteFailed.
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()
	closedDB, err := store.OpenWorkspaceDBAt(filepath.Join(ws, "closed.db"), store.OpenOptions{AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDBAt: %v", err)
	}
	_ = closedDB.Close()

	for i, tc := range []struct {
		def string
		ebv bool
	}{
		{timing.Definition, false},
		{timing.Definition, true},
		{timing.ServerDefinition, false},
		{timing.StrataDefinition, false},
		{timing.OMLXDefinition, false},
	} {
		runID := fmt.Sprintf("20261220T010000Z-%032x", i+1)
		j := openMinimalTestJournal(t, filepath.Join(ws, "runs"), runID, "", nil)
		if err := wdb.BeginRun(context.Background(), store.RunRecord{RunID: runID, RunPath: j.Dir(), Status: "running"}); err != nil {
			t.Fatalf("BeginRun: %v", err)
		}
		timingRec := map[string]any{
			"definition": tc.def, "final": true, "speculative": false, "missing_reason": nil,
			"cache_n": int64(0), "prompt_n": int64(16), "predicted_n": int64(20), "prompt_ms": 10.0, "predicted_ms": 100.0,
		}
		if tc.def == timing.StrataDefinition || tc.def == timing.OMLXDefinition {
			timingRec["predicted_per_second"] = 200.0
		}
		buf := newTelemetryBuffer(runID)
		rq := &TrialRequests{Store: j, WorkspaceDB: wdb, TelemetryBuffer: buf}
		rq.persistCaseToWorkspaceDB(
			map[string]any{"case_id": "c1", "category": "math"},
			map[string]any{"execution_state": "completed", "t_send_ns": int64(100), "t_terminal_ns": int64(1000), "completion_tokens": int64(20)},
			nil, "req-1", 0, false, []map[string]any{timingRec},
		)
		if buf.hadWriteFailure() {
			t.Fatalf("case %d: healthy persist marked writeFailed", i)
		}
		before, _ := wdb.ListRunCases(context.Background(), runID, store.Budget{})
		if tc.def == timing.Definition && before[0].DecodeTPS != nil {
			t.Fatalf("case %d: prematurely computed DecodeTPS for unverified %q", i, tc.def)
		}
		tr := &trialRun{store: j}
		tr.syncMissingCasesFromTrialData(context.Background(), wdb, &analysis.TrialData{
			Requests: []map[string]any{{
				"case_id": "c1", "request_id": "req-1", "category": "math",
				"execution_state": "completed", "engine_build_verified": tc.ebv, "engine_timings": []any{timingRec},
			}},
		})
		after, _ := wdb.ListRunCases(context.Background(), runID, store.Budget{})
		wantPos := tc.ebv || tc.def != timing.Definition
		if wantPos && (after[0].DecodeTPS == nil || *after[0].DecodeTPS <= 0) {
			t.Fatalf("case %d (%s ebv=%v): expected positive DecodeTPS, got %v", i, tc.def, tc.ebv, after[0].DecodeTPS)
		}
		if !wantPos && after[0].DecodeTPS != nil {
			t.Fatalf("case %d (%s ebv=false): expected nil DecodeTPS, got %v", i, tc.def, *after[0].DecodeTPS)
		}
	}

	// Closed DB with 0 telemetry rows must still mark writeFailed.
	jClosed := openMinimalTestJournal(t, filepath.Join(ws, "runs"), "20261220T010000Z-"+strings.Repeat("f", 32), "", nil)
	bufClosed := newTelemetryBuffer(jClosed.RunID())
	(&TrialRequests{Store: jClosed, WorkspaceDB: closedDB, TelemetryBuffer: bufClosed}).persistCaseToWorkspaceDB(
		map[string]any{"case_id": "c1", "category": "qa"}, map[string]any{"execution_state": "completed"}, nil, "req-1", 0, false, nil,
	)
	if !bufClosed.hadWriteFailure() {
		t.Fatal("expected markWriteFailed on closed DB with 0 telemetry rows")
	}

	// 3. buildSealParamsFromTrial with td==nil never yields "complete".
	for _, reason := range []string{"", "plan_finished", "user_cancelled", "timeout", "safety_tripped"} {
		tr := &trialRun{store: jClosed, reason: reason, cfg: map[string]any{}, bundle: map[string]any{"version": "1.0.0"}, selected: []string{"c1"}}
		p := buildSealParamsFromTrial(tr, nil)
		wantStatus := "partial"
		if reason == "user_cancelled" {
			wantStatus = "cancelled"
		}
		if p.Completeness != "incomplete" || p.Status != wantStatus {
			t.Fatalf("reason=%q: got (%q, %q), want (incomplete, %q)", reason, p.Completeness, p.Status, wantStatus)
		}
	}

	// 4. TrialDeadline nil-profile safety & monotonic expiry.
	for _, useNil := range []bool{true, false} {
		startedAt := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
		curNow := startedAt
		var prof *SingleProfile
		wantReason := "trial_wall_budget_exhausted"
		if !useNil {
			prof = &SingleProfile{Now: func() time.Time { return curNow }}
			wantReason = "single_wall_budget_exhausted"
		} else {
			live := NewTrialDeadline(time.Now().Add(time.Hour), 10, nil)
			if live.Reason() != wantReason || live.Expired() || live.Check() != nil {
				t.Fatalf("untouched nil-profile deadline unexpected state")
			}
		}
		d := NewTrialDeadline(startedAt, 5.0, prof)
		if useNil {
			d.nowFn = func() time.Time { return curNow }
		}
		tCtx, stop := d.Start(context.Background())
		defer stop()
		curNow = startedAt.Add(3 * time.Second)
		if err := d.Check(); err != nil || d.Expired() {
			t.Fatalf("useNil=%v: expired early at 3s: %v", useNil, err)
		}
		curNow = startedAt.Add(6 * time.Second)
		if err := d.Check(); !errors.Is(err, context.Canceled) || !d.Expired() {
			t.Fatalf("useNil=%v: expected context.Canceled at 6s, got %v", useNil, err)
		}
		d.Expire()
		select {
		case <-tCtx.Done():
		case <-time.After(100 * time.Millisecond):
			t.Fatalf("useNil=%v: trialCtx not cancelled on Expire()", useNil)
		}
	}
}
