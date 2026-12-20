package runtime

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/community"
	"inferyard/internal/contracts/canonicaljson"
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

func TestCommunitySubmissionEntryPointsParityIntegrityAndFallback(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	ctx := context.Background()
	env := setupPrismTestEnv(t, 1)

	// Set community-supported suite name "zh-smoke-v3".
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
	bOut, err := canonicaljson.MarshalCompact(bObj)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, bOut, 0o600); err != nil {
		t.Fatal(err)
	}

	ws := filepath.Join(t.TempDir(), "ws")
	if _, err := provisioning.InitWorkspace(ctx, provisioning.InitWorkspaceOptions{
		OutDir:  ws,
		Bundles: []string{"zh-smoke"},
	}); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	res := ExecuteSingleRun(ctx, SingleRunOptions{
		ConfigPath:     env.configPath,
		OutputRoot:     filepath.Join(ws, "results"),
		LockPath:       filepath.Join(env.lockDir, hostlock.LockFileName),
		StatePath:      filepath.Join(env.lockDir, hostlock.StateFileName),
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
		WorkspaceDB:    wdb,
	})
	if res.ExitCode != 0 || res.RunID == nil || res.EvidenceDir == nil {
		t.Fatalf("ExecuteSingleRun failed: %+v", res)
	}
	runID, runDir := *res.RunID, *res.EvidenceDir

	storedRun, found, err := wdb.GetRun(ctx, runID)
	if err != nil || !found || !storedRun.Sealed || !store.IsValidHexSHA256(storedRun.RunDigest) {
		t.Fatalf("expected sealed run with valid digest, found=%v run=%+v err=%v", found, storedRun, err)
	}
	if storedRun.OutputTPS == nil || *storedRun.OutputTPS <= 0 {
		t.Fatalf("expected non-nil positive OutputTPS in workspace.db, got %v", storedRun.OutputTPS)
	}
	if storedRun.PeakMemoryBytes == nil || *storedRun.PeakMemoryBytes <= 0 {
		t.Fatalf("expected non-nil positive PeakMemoryBytes in workspace.db, got %v", storedRun.PeakMemoryBytes)
	}

	// Copy the sealed run outside any workspace to get the canonical file-based baseline.
	standaloneDir := filepath.Join(t.TempDir(), "standalone-run")
	copyRunDirFiles(t, runDir, standaloneDir)
	fileSub, err := community.ProjectRunDir(standaloneDir, community.ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectRunDir(standalone): %v", err)
	}
	fileManifestSHA, err := community.ManifestSHA256(standaloneDir)
	if err != nil {
		t.Fatalf("ManifestSHA256(standalone): %v", err)
	}
	if fileSub.SourceManifestSHA256 != fileManifestSHA {
		t.Fatalf("standalone fallback digest = %q, want manifest sha %q", fileSub.SourceManifestSHA256, fileManifestSHA)
	}

	// 1. CLI SubmitRunDir --dry-run (discovers owning workspace.db automatically).
	cliRes, err := community.SubmitRunDir(ctx, runDir, community.ProjectOptions{Visibility: "public"}, true, nil)
	if err != nil {
		t.Fatalf("SubmitRunDir dry-run: %v", err)
	}
	// 2. Direct ProjectStoreRun.
	directSub, err := community.ProjectStoreRun(ctx, wdb, runID, community.ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStoreRun: %v", err)
	}
	// 3. Studio report share path (ProjectStudioRun).
	repDoc, _, err := reporting.BuildStudioReportFromStore(ctx, wdb, []string{runID})
	if err != nil {
		t.Fatalf("BuildStudioReportFromStore: %v", err)
	}
	typedRep, err := reporting.StudioReportFromMap(repDoc)
	if err != nil {
		t.Fatalf("StudioReportFromMap: %v", err)
	}
	studioIn := community.StudioRunInputFromReportRun(typedRep.Runs[0])
	reportSub, err := community.ProjectStudioRun(runDir, studioIn, community.ProjectOptions{
		Visibility:  "public",
		WorkspaceDB: wdb,
		RunID:       runID,
	})
	if err != nil {
		t.Fatalf("ProjectStudioRun: %v", err)
	}
	// 4. Studio UI share digest resolver (both with explicit WorkspaceDB and via workspace discovery).
	for _, dbArg := range []*store.WorkspaceDB{wdb, nil} {
		digest, err := community.ResolveRunShareDigest(ctx, dbArg, runDir, runID)
		if err != nil || digest != storedRun.RunDigest {
			t.Fatalf("ResolveRunShareDigest(db=%v) = (%q, %v), want %q", dbArg != nil, digest, err, storedRun.RunDigest)
		}
	}

	for name, sub := range map[string]community.SubmissionPayload{
		"cli":    cliRes.Submission,
		"direct": directSub,
		"report": reportSub,
	} {
		if sub.SourceManifestSHA256 != storedRun.RunDigest {
			t.Fatalf("%s source_manifest_sha256=%q want run_digest=%q", name, sub.SourceManifestSHA256, storedRun.RunDigest)
		}
		if sub.OutputTPS == nil || fileSub.OutputTPS == nil || math.Abs(*sub.OutputTPS-*fileSub.OutputTPS) > 1e-6 {
			t.Fatalf("%s output_tps=%v want file-based %v", name, sub.OutputTPS, fileSub.OutputTPS)
		}
		if sub.PeakMemBytes == nil || fileSub.PeakMemBytes == nil || *sub.PeakMemBytes != *fileSub.PeakMemBytes {
			t.Fatalf("%s peak_mem_bytes=%v want file-based %v", name, sub.PeakMemBytes, fileSub.PeakMemBytes)
		}
	}

	// 5. Diagnostic run in workspace.db must still be rejected across all entry points.
	diagRes := ExecuteSingleRun(ctx, SingleRunOptions{
		ConfigPath:     env.configPath,
		OutputRoot:     filepath.Join(ws, "results"),
		Diagnostic:     true,
		LockPath:       filepath.Join(env.lockDir, hostlock.LockFileName),
		StatePath:      filepath.Join(env.lockDir, hostlock.StateFileName),
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
		WorkspaceDB:    wdb,
	})
	if diagRes.EvidenceDir == nil || diagRes.RunID == nil {
		t.Fatalf("diagnostic ExecuteSingleRun missing outputs: %+v", diagRes)
	}
	if _, err := community.ProjectRunDir(*diagRes.EvidenceDir, community.ProjectOptions{Visibility: "public"}); err == nil || !strings.Contains(err.Error(), "diagnostic_run_not_eligible") {
		t.Fatalf("expected diagnostic_run_not_eligible from ProjectRunDir, got %v", err)
	}
	if _, err := community.ResolveRunShareDigest(ctx, wdb, *diagRes.EvidenceDir, *diagRes.RunID); err == nil || !strings.Contains(err.Error(), "diagnostic_run_not_eligible") {
		t.Fatalf("expected diagnostic_run_not_eligible from ResolveRunShareDigest, got %v", err)
	}

	// 5b. Un-rebuilt legacy row (telemetry_indexed=0, stale NULL metrics) submitted directly
	// without running Studio/InspectWorkspace first must keep run_digest AND extract valid
	// output_tps/peak_mem_bytes from the already-verified sealed disk evidence.
	if _, err := wdb.DB().Writer.ExecContext(ctx,
		`UPDATE runs SET telemetry_indexed = 0, output_tps = NULL, peak_memory_bytes = NULL WHERE run_id = ?;`,
		runID,
	); err != nil {
		t.Fatalf("simulate legacy un-rebuilt row: %v", err)
	}
	legacyCLIRes, err := community.SubmitRunDir(ctx, runDir, community.ProjectOptions{Visibility: "public"}, true, nil)
	if err != nil {
		t.Fatalf("SubmitRunDir on un-rebuilt legacy row: %v", err)
	}
	staleReportIn := studioIn
	staleReportIn.SampledPeakRSSBytes = nil
	staleReportIn.OutputTokensPerSecond = nil
	legacyReportSub, err := community.ProjectStudioRun(runDir, staleReportIn, community.ProjectOptions{
		Visibility:  "public",
		WorkspaceDB: wdb,
		RunID:       runID,
	})
	if err != nil {
		t.Fatalf("ProjectStudioRun on un-rebuilt legacy row: %v", err)
	}
	for name, sub := range map[string]community.SubmissionPayload{
		"legacy-cli":    legacyCLIRes.Submission,
		"legacy-report": legacyReportSub,
	} {
		if sub.SourceManifestSHA256 != storedRun.RunDigest {
			t.Fatalf("%s source_manifest_sha256=%q want run_digest=%q", name, sub.SourceManifestSHA256, storedRun.RunDigest)
		}
		if sub.OutputTPS == nil || fileSub.OutputTPS == nil || math.Abs(*sub.OutputTPS-*fileSub.OutputTPS) > 1e-6 {
			t.Fatalf("%s output_tps=%v want file-based %v", name, sub.OutputTPS, fileSub.OutputTPS)
		}
		if sub.PeakMemBytes == nil || fileSub.PeakMemBytes == nil || *sub.PeakMemBytes != *fileSub.PeakMemBytes {
			t.Fatalf("%s peak_mem_bytes=%v want file-based %v", name, sub.PeakMemBytes, fileSub.PeakMemBytes)
		}
	}

	// 6. Tampering a sealed original file on disk MUST fail submission even when indexed in workspace.db.
	inputsPath := filepath.Join(runDir, "inputs.json")
	origInputs, err := os.ReadFile(inputsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inputsPath, append(origInputs, ' '), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := community.SubmitRunDir(ctx, runDir, community.ProjectOptions{Visibility: "public"}, true, nil); err == nil || !strings.Contains(err.Error(), "original_evidence_hash_mismatch") {
		t.Fatalf("expected tampered evidence rejection from SubmitRunDir, got %v", err)
	}
	if _, err := community.ProjectStudioRun(runDir, studioIn, community.ProjectOptions{Visibility: "public", WorkspaceDB: wdb}); err == nil || !strings.Contains(err.Error(), "original_evidence_hash_mismatch") {
		t.Fatalf("expected tampered evidence rejection from ProjectStudioRun, got %v", err)
	}
}
