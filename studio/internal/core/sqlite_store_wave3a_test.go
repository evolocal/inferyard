package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/store"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newRestartableTestService(t *testing.T, settingsPath, hostStatePath, ws string) *Service {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s, err := New(ctx, Options{
		SettingsPath:  settingsPath,
		HostStatePath: hostStatePath,
	})
	must(t, err)
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	if ws != "" {
		w := ws
		s.mu.Lock()
		s.settings.WorkspaceRoot = &w
		s.mu.Unlock()
	}
	return s
}

func initTestWorkspaceRoot(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	mustWriteJSON(t, filepath.Join(ws, "preparation.json"), map[string]any{"kind": "community_init.v1", "schema_version": 3}, 0o600)
	for _, sub := range []string{"models", "engines", "results", "reports", "logs"} {
		must(t, os.MkdirAll(filepath.Join(ws, sub), 0o755))
	}
	return ws
}

func TestWave3AWorkspaceDBExclusivityMigrationAndCleanup(t *testing.T) {
	ws := initTestWorkspaceRoot(t)
	cfgDir := t.TempDir()
	settingsPath := filepath.Join(cfgDir, "settings.json")
	hostPath := filepath.Join(cfgDir, "host.json")

	// Seed legacy benchmark-exclusivity.json before first Service opens workspace.db.
	legacyPath := filepath.Join(ws, exclusivitySidecarName)
	mustWriteJSON(t, legacyPath, exclusivityStore{
		Runs:    map[string]string{"legacy-run": ExclusivityExternal},
		Reports: map[string]string{"legacy-report": ExclusivityExclusive},
		Details: map[string]ExclusivityEvidence{
			"legacy-run": {Source: "tcp_probe", Port: 8080, Clients: []string{"127.0.0.1:51234"}},
		},
	}, 0o600)

	s1 := newRestartableTestService(t, settingsPath, hostPath, ws)
	// First write triggers one-time migration of legacy JSON into workspace.db.
	s1.recordRunExclusivity("fresh-run", ExclusivityExclusive)
	s1.recordReportExclusivity("fresh-report", []string{"fresh-run"})

	st1 := s1.loadExclusivityStore()
	if st1.Runs["legacy-run"] != ExclusivityExternal || st1.Reports["legacy-report"] != ExclusivityExclusive {
		t.Fatalf("migrated legacy exclusivity mismatch: %+v", st1)
	}
	if ev, ok := st1.Details["legacy-run"]; !ok || ev.Port != 8080 || len(ev.Clients) != 1 {
		t.Fatalf("migrated legacy exclusivity evidence = (%+v, %v)", ev, ok)
	}

	// Shutdown, remove legacy JSON, and restart to verify pure SQLite persistence.
	must(t, s1.Shutdown(context.Background()))
	must(t, os.Remove(legacyPath))

	s2 := newRestartableTestService(t, settingsPath, hostPath, ws)
	st2 := s2.loadExclusivityStore()
	if st2.Runs["legacy-run"] != ExclusivityExternal || st2.Runs["fresh-run"] != ExclusivityExclusive || st2.Reports["fresh-report"] != ExclusivityExclusive {
		t.Fatalf("reloaded exclusivity mismatch: %+v", st2)
	}

	// CleanWorkspaceArtifacts must clear exclusivity rows while preserving workspace.db.
	if _, apiErr := s2.CleanWorkspaceArtifacts(); apiErr != nil {
		t.Fatalf("CleanWorkspaceArtifacts: %v", apiErr)
	}
	stAfter := s2.loadExclusivityStore()
	if len(stAfter.Runs) != 0 || len(stAfter.Reports) != 0 {
		t.Fatalf("exclusivity should be empty after CleanWorkspaceArtifacts, got %+v", stAfter)
	}
	if _, err := os.Stat(filepath.Join(ws, store.WorkspaceDBFileName)); err != nil {
		t.Fatalf("workspace.db must exist after cleanup: %v", err)
	}
}

func TestWave3AWorkspaceDBSweepsLedgerSpeedAndEngines(t *testing.T) {
	ws := initTestWorkspaceRoot(t)
	cfgDir := t.TempDir()
	settingsPath := filepath.Join(cfgDir, "settings.json")
	hostPath := filepath.Join(cfgDir, "host.json")

	// Seed legacy tuning-ledger.jsonl.
	legacyLedgerDir := filepath.Join(ws, "sweeps")
	must(t, os.MkdirAll(legacyLedgerDir, 0o755))
	legacyEntry := tuning.LedgerEntry{
		Definition: tuning.LedgerDefinition, RecordedAt: "2026-01-02T00:00:00Z",
		Source: "sweep", RunID: "legacy-sw", Engine: "llama-cpp", Family: "llama-cpp",
		Model: "m-legacy", Variant: "#1:ctx=4096", Verdict: "kept",
	}
	lineRaw, err := json.Marshal(legacyEntry)
	must(t, err)
	mustWriteFile(t, filepath.Join(legacyLedgerDir, sweepLedgerFileName), append(lineRaw, '\n'), 0o600)

	// Seed managed engine directory with receipt for persistent engines cache test.
	engDir := filepath.Join(ws, "engines", "llama-cpp-b5100")
	must(t, os.MkdirAll(engDir, 0o755))
	mustWriteJSON(t, filepath.Join(engDir, legacyManagedReceiptFilenames[0]), managedEngineReceipt{
		Definition: managedEngineDefinition, Family: "llama-cpp", Version: "b5100", InstallMode: "release",
	}, 0o600)

	s1 := newRestartableTestService(t, settingsPath, hostPath, ws)

	// 1. Engines persistent cache -> cold-start hit after clearing memory cache.
	wdb1, _, err := s1.workspaceDB(true)
	must(t, err)
	rec1, ok := readManagedEngineReceiptPersistent(wdb1, engDir)
	if !ok || rec1.Version != "b5100" {
		t.Fatalf("initial managed engine receipt = (%+v, %v), want b5100/true", rec1, ok)
	}
	if n, err := wdb1.CountEngines(context.Background()); err != nil || n != 1 {
		t.Fatalf("CountEngines = (%d, %v), want (1, nil)", n, err)
	}
	must(t, wdb1.UpsertModelMeta(context.Background(), store.ModelMetaRow{
		ModelPath: filepath.Join(ws, "models", "demo.gguf"), SizeBytes: 128, MTimeNS: 99,
		CacheVersion: 3, Format: "gguf", DisplayName: "Demo", MetadataJSON: `{"status":"available"}`,
	}))

	// 2. Sweeps + single-row item update + tuning ledger import & dedup.
	sw := sweepRunnerRecord("sw-wave3a", 1000)
	sw.State = SweepStateRunning
	mustAPI(t, s1.saveSweep(&sw))

	sw.Items[0].Status = SweepItemDone
	sw.Items[0].RunID = "run-item-0"
	sw.Items[0].FinishedAt = "2026-01-03T00:01:00Z"
	sw.Items[0].Metrics = &ReportCompareMetrics{DecodeTokensPerSecond: ptr(88.2), Passed: ptr(int64(10)), Valid: ptr(int64(10))}
	mustAPI(t, s1.saveSweepItem(&sw, &sw.Items[0]))

	sw.State = SweepStateCompleted
	mustAPI(t, s1.saveSweep(&sw))
	// Calling appendSweepLedger twice for the same completed sweep must dedup cleanly.
	s1.appendSweepLedger(sw)

	// 3. Context-speed task + result persisted into workspace.db.
	planPath := filepath.Join(ws, "context-speed-operations", "cs-wave3a", "plan.json")
	batchPath := filepath.Join(ws, "results", "cs-wave3a-batch")
	must(t, os.MkdirAll(filepath.Dir(planPath), 0o755))
	must(t, os.MkdirAll(batchPath, 0o755))
	mustWriteFile(t, planPath, []byte(`{"version":1}`), 0o600)
	trialIDs := []string{"t1", "t2", "t3", "t4", "t5"}
	samples := make([]inferyard.SpeedSample, len(trialIDs))
	for i, tid := range trialIDs {
		samples[i] = inferyard.SpeedSample{TrialID: tid}
	}
	csTask := RunTask{
		TaskId: "cs-wave3a", Kind: "context_speed", State: "done", CreatedAt: "2026-01-03T00:02:00Z",
		ContextSpeed: &ContextSpeedTask{
			Stage: "done",
			Batch: &SpeedBatchRef{Path: batchPath},
			Plan:  &SpeedPlanRef{Path: planPath, SHA256: "abc123", TrialIDs: trialIDs},
		},
	}
	must(t, s1.saveSpeedTaskDB(ws, csTask))
	csResult := inferyard.ContextSpeedResult{
		ReadState: "readable",
		Source:    inferyard.SpeedSource{PlanSHA256: "abc123"},
		Samples:   samples,
	}
	must(t, s1.saveSpeedResultDB(ws, csTask.TaskId, csResult))

	// Restart Service, clear in-memory caches, and remove legacy ledger file.
	must(t, s1.Shutdown(context.Background()))
	must(t, os.RemoveAll(legacyLedgerDir))
	clearManagedEngineMemoryCache()

	s2 := newRestartableTestService(t, settingsPath, hostPath, ws)
	loadedSw, apiErr := s2.LoadSweep("sw-wave3a")
	mustAPI(t, apiErr)
	if len(loadedSw.Items) == 0 || loadedSw.Items[0].Status != SweepItemDone || loadedSw.Items[0].RunID != "run-item-0" {
		t.Fatalf("reloaded sweep items = %+v", loadedSw.Items)
	}
	entries, apiErr := s2.TuningLedgerEntries()
	mustAPI(t, apiErr)
	if len(entries) != 2 {
		t.Fatalf("reloaded tuning ledger count = %d, want 2 (legacy + deduped sw-wave3a): %+v", len(entries), entries)
	}
	canonW, _ := canonical(ws)
	canonResults, _ := canonical(filepath.Join(ws, "results"))
	speedTasks, _, _ := s2.loadSpeedTasksFromDB(canonW, canonResults)
	if len(speedTasks) != 1 || speedTasks[0].TaskId != "cs-wave3a" {
		t.Fatalf("reloaded speed tasks = %+v", speedTasks)
	}
	resLoaded, ok := s2.loadPersistedSpeedResultFromDB(ws, "cs-wave3a", speedTasks[0].ContextSpeed)
	if !ok || resLoaded.ReadState != "readable" {
		t.Fatalf("reloaded speed result = (%+v, %v)", resLoaded, ok)
	}

	// Verify cold-start engine receipt hits workspace.db.
	wdb2, _, err := s2.workspaceDB(false)
	must(t, err)
	rec2, ok := readManagedEngineReceiptPersistent(wdb2, engDir)
	if !ok || rec2.Version != "b5100" {
		t.Fatalf("cold-start engine receipt = (%+v, %v), want b5100/true", rec2, ok)
	}

	// CleanWorkspaceArtifacts must wipe sweeps/ledger/context-speed while keeping engines & models!
	if _, apiErr := s2.CleanWorkspaceArtifacts(); apiErr != nil {
		t.Fatalf("CleanWorkspaceArtifacts: %v", apiErr)
	}
	sweepsAfter, _, apiErr := s2.ListSweepsStatus()
	mustAPI(t, apiErr)
	ledgerAfter, apiErr := s2.TuningLedgerEntries()
	mustAPI(t, apiErr)
	if len(sweepsAfter) != 0 || len(ledgerAfter) != 0 {
		t.Fatalf("sweeps/ledger should be empty after CleanWorkspaceArtifacts, got %d / %d", len(sweepsAfter), len(ledgerAfter))
	}
	if leftTasks, _, _ := s2.loadSpeedTasksFromDB(canonW, canonResults); len(leftTasks) != 0 {
		t.Fatalf("context_speed_tasks should be empty after CleanWorkspaceArtifacts, got %d", len(leftTasks))
	}
	wdbAfter, _, err := s2.workspaceDB(false)
	must(t, err)
	if n, err := wdbAfter.CountModels(context.Background()); err != nil || n != 1 {
		t.Fatalf("protected models count after CleanWorkspaceArtifacts = (%d, %v), want 1", n, err)
	}
	if n, err := wdbAfter.CountEngines(context.Background()); err != nil || n != 1 {
		t.Fatalf("protected engines count after CleanWorkspaceArtifacts = (%d, %v), want 1", n, err)
	}
}

func TestWave3AStudioDBPersistenceMigrationAndCleanup(t *testing.T) {
	ws := initTestWorkspaceRoot(t)
	cfgDir := t.TempDir()
	settingsPath := filepath.Join(cfgDir, "settings.json")
	hostPath := filepath.Join(cfgDir, "host.json")
	ts := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	// Seed ALL legacy flat JSON files for one-time migration into studio.db.
	legacyChatPath := filepath.Join(cfgDir, "chat-sessions.json")
	mustWriteJSON(t, legacyChatPath, chatStoreFile{
		Version: chatStoreVersion,
		Sessions: []ChatSession{{
			ID: "chat-legacy-1", Title: "Legacy Chat", TargetID: "svc-1", UpdatedAt: ts,
			Params: DefaultChatParams(),
			Messages: []ChatMessage{
				{ID: "m1", Role: "user", Content: "hello legacy", Status: "done", CreatedAt: ts},
			},
		}},
	}, 0o600)

	legacyPresetsPath := filepath.Join(ws, "service-presets.json")
	mustWriteJSON(t, legacyPresetsPath, servicePresetStore{
		Version: 1,
		Presets: []ServicePreset{{
			PresetName: "LegacyPreset", Model: "qwen.gguf", Engine: "llama-cpp",
			ContextSize: 4096, Formal: true, LastStartedAt: "2026-01-01T00:00:00Z",
		}},
	}, 0o600)

	legacyExitsPath := exitNoticePath(ws)
	mustWriteJSON(t, legacyExitsPath, []ServiceExitNotice{{
		ID: "exit-legacy-1", ServiceID: "svc-old", Model: "qwen.gguf", Engine: "llama-cpp",
		DetectedAt: "2026-01-01T00:00:00Z", WhileAway: true,
	}}, 0o600)

	legacyNodesPath := filepath.Join(cfgDir, "nodes.json")
	mustWriteJSON(t, legacyNodesPath, map[string]any{
		"version":            1,
		"local_display_name": "Studio-Host",
		"nodes": []NodeRecord{{
			NodeID: "node-legacy-1", Transport: NodeTransportMTLS, DisplayName: "GPU Box", Hostname: "gpu.local",
			Platform: "linux/amd64", LastRemoteAddr: "10.0.0.5:8443",
		}},
	}, 0o600)

	legacyUpdateCachePath := filepath.Join(cfgDir, engineUpdateCacheFileName)
	mustWriteJSON(t, legacyUpdateCachePath, engineUpdateDiskCache{
		Version: 1,
		Entries: map[string]remoteEngineRelease{
			"llama-cpp": {Key: "llama-cpp", Family: "llama-cpp", Version: "b9999", ReleaseURL: "https://example.test/b9999"},
		},
	}, 0o600)

	s1 := newRestartableTestService(t, settingsPath, hostPath, ws)

	// 1. Chat: legacy imported + create fresh session persisted incrementally.
	chats1 := s1.ChatSnapshot().Sessions
	if len(chats1) != 1 || chats1[0].ID != "chat-legacy-1" || len(chats1[0].Messages) != 1 {
		t.Fatalf("legacy chat import = %+v", chats1)
	}
	createdChat := s1.CreateChatSession("svc-2", DefaultChatParams())
	if _, ok := s1.UpdateChatSessionTarget(createdChat.ID, "svc-2-updated"); !ok {
		t.Fatal("UpdateChatSessionTarget failed")
	}

	// 2. Service presets: legacy imported + new formal preset saved.
	presets1 := s1.RecentNodeServices(LocalNodeID)
	if len(presets1) != 1 || presets1[0].PresetName != "LegacyPreset" {
		t.Fatalf("legacy preset import = %+v", presets1)
	}
	must(t, s1.SaveServicePresetChecked(ServicePreset{
		PresetName: "SQLitePreset", Model: "llama.gguf", Engine: "llama-cpp", ContextSize: 8192, Formal: true,
	}, true))

	// 3. Service exits: legacy imported + new exit persisted.
	exits1 := s1.ExitedServiceNotices()
	if len(exits1) != 1 || exits1[0].ID != "exit-legacy-1" {
		t.Fatalf("legacy exits import = %+v", exits1)
	}
	s1.mu.Lock()
	must(t, s1.appendExitNoticeLocked(ws, ServiceExitNotice{
		ID: "exit-fresh-2", ServiceID: "svc-new", Model: "llama.gguf", Engine: "llama-cpp", DetectedAt: "2026-01-02T00:00:00Z",
	}))
	s1.mu.Unlock()

	// 4. Remote nodes: legacy imported.
	if s1.nodes == nil {
		t.Fatal("expected nodeManager initialized")
	}
	if _, apiErr := s1.Node("node-legacy-1"); apiErr != nil {
		t.Fatalf("expected node-legacy-1 migrated into studio.db: %v", apiErr)
	}

	// 5. Remote reports cache stored in studio.db.
	sdb1, err := s1.studioDB(true)
	must(t, err)
	metaJSON := `{"node_id":"node-legacy-1","node_name":"GPU Box","remote_report_id":"r-1","imported_at":"2026-01-02T00:00:00Z"}`
	studioJSON := []byte(`{"schema_version":1,"runs":[]}`)
	must(t, sdb1.upsertRemoteReport(context.Background(), remoteReportCacheRow{
		ScopeKey: normalizeStudioScopeKey(ws), NodeID: "node-legacy-1", RemoteReportID: "r-1",
		ModifiedAt: "2026-01-02T00:00:00Z", MetaJSON: metaJSON, SummaryRunsJSON: "[]", StudioJSON: studioJSON,
	}))

	// 6. KV cache: engine update cache imported from legacy JSON into studio.db kv_cache.
	s1.engineUpdater.loadCacheOnce()
	if val, ok := s1.getStudioKV(engineUpdateKVKey); !ok || !strings.Contains(val, "b9999") {
		t.Fatalf("expected engine update cache imported into studio.db kv_cache, got ok=%v val=%q", ok, val)
	}

	// Verify studio.db low-memory PRAGMAs directly.
	var jMode string
	var tempStore, mmapSize, cacheSize, autoCkpt int
	ctx := context.Background()
	must(t, sdb1.db.Writer.QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&jMode))
	must(t, sdb1.db.Writer.QueryRowContext(ctx, "PRAGMA temp_store;").Scan(&tempStore))
	must(t, sdb1.db.Writer.QueryRowContext(ctx, "PRAGMA mmap_size;").Scan(&mmapSize))
	must(t, sdb1.db.Writer.QueryRowContext(ctx, "PRAGMA cache_size;").Scan(&cacheSize))
	must(t, sdb1.db.Writer.QueryRowContext(ctx, "PRAGMA wal_autocheckpoint;").Scan(&autoCkpt))
	if !strings.EqualFold(jMode, "wal") || tempStore != 1 || mmapSize != 0 || cacheSize != -store.DefaultWriterCacheKB || autoCkpt != 0 {
		t.Fatalf("studio.db PRAGMAs mismatch: mode=%s temp=%d mmap=%d cache=%d autockpt=%d", jMode, tempStore, mmapSize, cacheSize, autoCkpt)
	}

	// Shutdown s1, delete ALL legacy JSON files, and restart s2 on the exact same dirs.
	must(t, s1.Shutdown(context.Background()))
	for _, p := range []string{legacyChatPath, legacyPresetsPath, legacyExitsPath, legacyNodesPath, legacyUpdateCachePath} {
		must(t, os.Remove(p))
	}

	s2 := newRestartableTestService(t, settingsPath, hostPath, ws)
	if chats2 := s2.ChatSnapshot().Sessions; len(chats2) != 2 {
		t.Fatalf("reloaded chats = %d, want 2: %+v", len(chats2), chats2)
	}
	if presets2 := s2.RecentNodeServices(LocalNodeID); len(presets2) != 2 {
		t.Fatalf("reloaded presets = %d, want 2: %+v", len(presets2), presets2)
	}
	if exits2 := s2.ExitedServiceNotices(); len(exits2) != 2 {
		t.Fatalf("reloaded exits = %d, want 2: %+v", len(exits2), exits2)
	}
	if snap, apiErr := s2.Node("node-legacy-1"); apiErr != nil || snap.Record.DisplayName != "GPU Box" {
		t.Fatalf("reloaded node = (%+v, %v)", snap, apiErr)
	}
	s2.engineUpdater.loadCacheOnce()
	s2.engineUpdater.mu.Lock()
	rel, hasRel := s2.engineUpdater.remote["llama-cpp"]
	s2.engineUpdater.mu.Unlock()
	if !hasRel || rel.Version != "b9999" {
		t.Fatalf("reloaded kv_cache release = (%+v, %v), want b9999", rel, hasRel)
	}

	sdb2, err := s2.studioDB(false)
	must(t, err)
	if reports2, err := sdb2.listRemoteReportSummaries(ctx, normalizeStudioScopeKey(ws), ""); err != nil || len(reports2) != 1 {
		t.Fatalf("reloaded remote_reports_cache = (%d, %v), want 1", len(reports2), err)
	}
	if _, apiErr := s2.CleanRemoteReportCache(); apiErr != nil {
		t.Fatalf("CleanRemoteReportCache: %v", apiErr)
	}
	if reportsAfter, err := sdb2.listRemoteReportSummaries(ctx, normalizeStudioScopeKey(ws), ""); err != nil || len(reportsAfter) != 0 {
		t.Fatalf("remote_reports_cache should be empty after CleanRemoteReportCache, got (%d, %v)", len(reportsAfter), err)
	}
}
