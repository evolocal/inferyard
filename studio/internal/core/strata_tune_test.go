package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/preparation"
	"inferyard/internal/store"
	"inferyard/internal/tuning"
)

func setupStrataTestWorkspace(t *testing.T) (ws string, s *Service, engName, modelName, baseCfg string) {
	t.Helper()
	ws = initTestWorkspace(t)
	engDir := filepath.Join(ws, "engines", "strata-v0.2.40")
	termDir := filepath.Join(engDir, "terminal")
	must(t, os.MkdirAll(filepath.Join(termDir, "serve"), 0o755))
	must(t, os.MkdirAll(filepath.Join(engDir, "bin"), 0o755))
	pyPath := filepath.Join(engDir, "bin", "python")
	strataBin := filepath.Join(engDir, "bin", "strata")
	if runtime.GOOS == "windows" {
		pyPath += ".exe"
		strataBin += ".exe"
	}
	mustWriteFile(t, pyPath, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	mustWriteFile(t, strataBin, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	mustWriteFile(t, filepath.Join(termDir, "serve", "server.py"), []byte("# stub\n"), 0o600)

	dataDir := filepath.Join(ws, "strata-data")
	modelDir := filepath.Join(dataDir, "models", "qwen4-pack")
	must(t, os.MkdirAll(modelDir, 0o755))
	mustWriteFile(t, filepath.Join(modelDir, "tokenizer_config.json"), []byte(`{}`), 0o600)
	baseCfg = filepath.Join(modelDir, "strata-qwen4.json")
	cfgDoc := map[string]any{
		"exe":        strataBin,
		"cwd":        engDir,
		"model_name": "Qwen4-35B-A3B",
		"args":       []string{"--pack", modelDir, "--max-context", "8192", "--prefill", "4096"},
	}
	rawCfg, _ := json.Marshal(cfgDoc)
	mustWriteFile(t, baseCfg, rawCfg, 0o600)

	instDoc := map[string]any{
		"definition":        config.LocalInstallationDefinition,
		"schema_version":    3,
		"family":            "strata",
		"executable":        pyPath,
		"working_directory": engDir,
		"data_dir":          dataDir,
		"runtime_roots":     []string{engDir},
		"environment":       map[string]string{},
	}
	rawInst, _ := json.Marshal(instDoc)
	mustWriteFile(t, filepath.Join(engDir, "installation.json"), rawInst, 0o600)

	s = newTestService(t, ws)
	reg := s.Registry()
	for _, e := range reg.Engines {
		if e.Family == "strata" {
			engName = e.Name
			break
		}
	}
	for _, m := range reg.Models {
		if strings.Contains(strings.ToLower(m.Name), "qwen4") || strings.Contains(m.Path, "qwen4-pack") {
			modelName = m.Name
			break
		}
	}
	if engName == "" || modelName == "" {
		t.Fatalf("failed to discover test strata assets: eng=%q model=%q reg=%+v", engName, modelName, reg)
	}
	return ws, s, engName, modelName, baseCfg
}

func waitStrataJobTerminal(t *testing.T, s *Service, timeout time.Duration) *StrataAutoTuneJob {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if j := s.StrataAutoTuneJobState(); j != nil && j.State != StrataTuneStateRunning && j.State != StrataTuneStateBenchmarking {
			return j
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for strata auto-tune job: %+v", s.StrataAutoTuneJobState())
	return nil
}

func TestStrataAutoTunePlanRunProgressCancelAndAutoBenchmark(t *testing.T) {
	ws, s, engName, modelName, baseCfg := setupStrataTestWorkspace(t)

	// Non-Strata engine must be rejected for PlanStrataAutoTune.
	if _, err := s.PlanStrataAutoTune(t.Context(), "missing-engine", modelName, 8192, tuning.StrataTuneOptions{}); err == nil || err.Code != "not_found" {
		t.Fatalf("expected not_found for unknown engine, got %+v", err)
	}
	// Remote node rejected with friendly local-only error.
	if _, err := s.StartStrataAutoTune(t.Context(), StrataAutoTuneRequest{NodeID: "remote-1", Engine: engName, Model: modelName}); err == nil || err.Code != "strata_tune_local_only" {
		t.Fatalf("expected strata_tune_local_only, got %+v", err)
	}

	estMin := 8.5
	gain := 14.2
	baseTok, tunedTok := 28.5, 32.55
	var progressSeen []tuning.StrataTuneProgress
	var progMu sync.Mutex
	var benchCalledWith *tuning.StrataTuneOverlay

	restore := s.SetTestStrataAutoTuneHooks(&StrataAutoTuneHooks{
		ResolveBaseConfig: func(_ context.Context, _ map[string]any, _ string, ctxSize int64, _ string) (string, int64, error) {
			return baseCfg, ctxSize, nil
		},
		PlanTune: func(_ context.Context, _ map[string]any, _ string, opts tuning.StrataTuneOptions) (tuning.StrataTunePlan, error) {
			return tuning.StrataTunePlan{
				Supported: true, Mode: opts.Mode, Use: opts.Use, Goal: opts.Goal, EstimatedMinutes: &estMin,
				Try:     []tuning.StrataTunePlanArm{{Name: "kv_grow", Knob: "--kv-grow", Value: true, AnswerClass: "exact"}},
				Skipped: []tuning.StrataTunePlanSkipped{{Name: "kv_q8", Reason: "requires allow_small_differences"}},
			}, nil
		},
		RunTune: func(ctx context.Context, _ map[string]any, _ string, _ tuning.StrataTuneOptions, onProgress func(tuning.StrataTuneProgress)) (tuning.StrataTuneResult, error) {
			p1 := tuning.StrataTuneProgress{Phase: "baseline", Step: 1, TotalSteps: 2, ElapsedSeconds: 5, Message: "measuring baseline"}
			onProgress(p1)
			progMu.Lock()
			progressSeen = append(progressSeen, p1)
			progMu.Unlock()
			p2 := tuning.StrataTuneProgress{Phase: "evaluating", Step: 2, TotalSteps: 2, ElapsedSeconds: 10, CurrentArm: "kv_grow", BestGainPct: &gain}
			onProgress(p2)
			progMu.Lock()
			progressSeen = append(progressSeen, p2)
			progMu.Unlock()
			return tuning.StrataTuneResult{
				Outcome: "tuned", Supported: true, GainPct: &gain, BaseDecodeTokS: &baseTok, ChosenDecodeTokS: &tunedTok,
				AnswerClass: "exact",
				Overlay: tuning.StrataTuneOverlay{
					Source: "strata_auto", AnswerClass: "exact", Mode: "quick", GainPct: &gain,
					Args:       map[string]any{"--kv-grow": true, "--prefill": int64(8192)},
					Env:        map[string]string{"STRATA_CUDA_GRAPHS": "1"},
					PerRequest: map[string]any{"draft_len": int64(4)},
				},
			}, nil
		},
		RunFormalBenchmark: func(_ context.Context, job StrataAutoTuneJob) (string, string, string, *ReportCompareMetrics, *ApiError) {
			if job.Result != nil {
				benchCalledWith = cloneStrataTuneOverlay(&job.Result.Overlay)
			}
			runDir := filepath.Join(ws, "results", "run-tuned-1")
			repPath := filepath.Join(ws, "reports", "rep-tuned-1.studio.json")
			return "run-tuned-1", runDir, repPath, &ReportCompareMetrics{
				Passed: ptr(int64(104)), Valid: ptr(int64(120)), QualityComplete: ptr(true),
				DecodeTokensPerSecond: ptr(32.5), PeakMemoryBytes: ptr(18.0 * float64(1<<30)),
			}, nil
		},
	})
	defer restore()

	// 1. PlanStrataAutoTune returns plan cleanly.
	plan, apiErr := s.PlanStrataAutoTune(t.Context(), engName, modelName, 8192, tuning.StrataTuneOptions{Mode: "quick", Use: "coding", Goal: "speed"})
	if apiErr != nil || !plan.Supported || len(plan.Try) != 1 || len(plan.Skipped) != 1 {
		t.Fatalf("PlanStrataAutoTune: plan=%+v err=%+v", plan, apiErr)
	}

	// 2. StartStrataAutoTune with AutoBenchmark=true runs tune, writes tuned config, and runs formal benchmark.
	started, apiErr := s.StartStrataAutoTune(t.Context(), StrataAutoTuneRequest{
		Engine: engName, Model: modelName, ContextSize: 8192,
		Options: tuning.StrataTuneOptions{Mode: "quick", Use: "chat", Goal: "speed"}, AutoBenchmark: true,
	})
	if apiErr != nil || started.State != StrataTuneStateRunning {
		t.Fatalf("StartStrataAutoTune: job=%+v err=%+v", started, apiErr)
	}
	final := waitStrataJobTerminal(t, s, 5*time.Second)
	if final.State != StrataTuneStateDone || final.Result == nil || final.RunID != "run-tuned-1" || final.Metrics == nil || *final.Metrics.Passed != 104 {
		t.Fatalf("unexpected final job: %+v", final)
	}
	if final.TunedConfigPath == "" {
		t.Fatal("expected materialized TunedConfigPath")
	}
	rawTuned, err := os.ReadFile(final.TunedConfigPath)
	if err != nil {
		t.Fatalf("read tuned config: %v", err)
	}
	var tunedDoc map[string]any
	must(t, json.Unmarshal(rawTuned, &tunedDoc))
	if envMap, _ := tunedDoc["env"].(map[string]any); envMap["STRATA_CUDA_GRAPHS"] != "1" {
		t.Fatalf("tuned config missing env: %+v", tunedDoc)
	}
	if benchCalledWith == nil || benchCalledWith.Args["--kv-grow"] != true {
		t.Fatalf("benchmark did not receive tuned overlay: %+v", benchCalledWith)
	}
	progMu.Lock()
	gotProg := len(progressSeen)
	progMu.Unlock()
	if gotProg < 2 {
		t.Fatalf("expected >= 2 progress updates, got %d", gotProg)
	}

	// 3. SaveStrataAutoTunePreset persists overlay + enforces overwrite protection + reloads from SQLite.
	saved, apiErr := s.SaveStrataAutoTunePreset(final.ID, "strata-fast", false)
	if apiErr != nil || saved.StrataTuning == nil || saved.StrataTuning.Env["STRATA_CUDA_GRAPHS"] != "1" {
		t.Fatalf("SaveStrataAutoTunePreset: %+v err=%+v", saved, apiErr)
	}
	if _, dupErr := s.SaveStrataAutoTunePreset(final.ID, "strata-fast", false); dupErr == nil || dupErr.Code != "conflict" {
		t.Fatalf("expected conflict on duplicate preset name, got %+v", dupErr)
	}
	if _, owErr := s.SaveStrataAutoTunePreset(final.ID, "strata-fast", true); owErr != nil {
		t.Fatalf("expected overwrite=true to succeed, got %+v", owErr)
	}
	reloaded := s.RecentServices()
	idx := slices.IndexFunc(reloaded, func(p ServicePreset) bool { return p.PresetName == "strata-fast" })
	if idx < 0 || reloaded[idx].StrataTuning == nil || reloaded[idx].StrataTuning.Env["STRATA_CUDA_GRAPHS"] != "1" || reloaded[idx].StrataTuning.AnswerClass != "exact" {
		t.Fatalf("reloaded preset missing StrataTuning: %+v", reloaded)
	}

	// 4. CancelStrataAutoTune cancels an in-flight job cleanly.
	startedCh := make(chan struct{})
	restoreCancel := s.SetTestStrataAutoTuneHooks(&StrataAutoTuneHooks{
		ResolveBaseConfig: func(_ context.Context, _ map[string]any, _ string, ctxSize int64, _ string) (string, int64, error) {
			return baseCfg, ctxSize, nil
		},
		RunTune: func(ctx context.Context, _ map[string]any, _ string, _ tuning.StrataTuneOptions, _ func(tuning.StrataTuneProgress)) (tuning.StrataTuneResult, error) {
			close(startedCh)
			<-ctx.Done()
			return tuning.StrataTuneResult{Outcome: "cancelled", Supported: true}, nil
		},
	})
	defer restoreCancel()
	cancelJob, apiErr := s.StartStrataAutoTune(t.Context(), StrataAutoTuneRequest{Engine: engName, Model: modelName, ContextSize: 8192})
	if apiErr != nil {
		t.Fatalf("start cancel test job: %+v", apiErr)
	}
	<-startedCh
	if err := s.CancelStrataAutoTune(cancelJob.ID); err != nil {
		t.Fatalf("CancelStrataAutoTune: %+v", err)
	}
	cancelled := waitStrataJobTerminal(t, s, 5*time.Second)
	if cancelled.State != StrataTuneStateCancelled {
		t.Fatalf("expected cancelled state, got %+v", cancelled)
	}
}

func TestStrataAutoTuneDeferredBenchmarkAndServePlanOverlay(t *testing.T) {
	ws, s, engName, modelName, baseCfg := setupStrataTestWorkspace(t)
	s.sweepTarget = &fakeSweepTarget{online: true, runPassRate: 0.9, decodeTPS: 34.0}
	gain := 11.0
	restore := s.SetTestStrataAutoTuneHooks(&StrataAutoTuneHooks{
		ResolveBaseConfig: func(_ context.Context, _ map[string]any, _ string, ctxSize int64, _ string) (string, int64, error) {
			return baseCfg, ctxSize, nil
		},
		RunTune: func(_ context.Context, _ map[string]any, _ string, _ tuning.StrataTuneOptions, _ func(tuning.StrataTuneProgress)) (tuning.StrataTuneResult, error) {
			return tuning.StrataTuneResult{
				Outcome: "tuned", Supported: true, GainPct: &gain, AnswerClass: "placement",
				Overlay: tuning.StrataTuneOverlay{
					Source: "strata_auto", AnswerClass: "placement", GainPct: &gain,
					Args: map[string]any{"--kv-grow": true, "--prefill": int64(8192)},
					Env:  map[string]string{"STRATA_CUDA_GRAPHS": "1"},
				},
			}, nil
		},
	})
	defer restore()

	// Run without AutoBenchmark first, then invoke BenchmarkStrataAutoTuneJob (uses defaultRunStrataTuneBenchmark -> fakeSweepTarget).
	job, apiErr := s.StartStrataAutoTune(t.Context(), StrataAutoTuneRequest{Engine: engName, Model: modelName, ContextSize: 8192, AutoBenchmark: false})
	if apiErr != nil {
		t.Fatalf("StartStrataAutoTune: %+v", apiErr)
	}
	tuned := waitStrataJobTerminal(t, s, 5*time.Second)
	if tuned.State != StrataTuneStateDone || tuned.RunPath != "" {
		t.Fatalf("expected done without benchmark yet, got %+v", tuned)
	}
	if _, err := s.BenchmarkStrataAutoTuneJob(t.Context(), job.ID, false); err != nil {
		t.Fatalf("BenchmarkStrataAutoTuneJob: %+v", err)
	}
	benched := waitStrataJobTerminal(t, s, 5*time.Second)
	if benched.State != StrataTuneStateDone || benched.RunPath == "" || benched.Metrics == nil || *benched.Metrics.DecodeTokensPerSecond != 34.0 {
		t.Fatalf("expected deferred benchmark metrics, got %+v", benched)
	}
	if ft := s.sweepTarget.(*fakeSweepTarget); len(ft.stopped) == 0 {
		t.Fatal("expected benchmark service to be cleanly stopped after formal run")
	}

	// Verify PrepareServePlanTyped threads StrataTune overlay into materialized strata-serve-*.json.
	outDir := filepath.Join(ws, "serve", "strata-overlay-check")
	instPath := filepath.Join(ws, "engines", "strata-v0.2.40", "installation.json")
	plan, err := preparation.PrepareServePlanTyped(t.Context(), preparation.ServePrepareOptions{
		ModelPath:        baseCfg,
		OutDir:           outDir,
		InstallationPath: instPath,
		ContextSize:      8192,
		SkipWritePlan:    true,
		StrataTune: &tuning.StrataTuneOverlay{
			Source: "strata_auto", AnswerClass: "exact", GainPct: &gain,
			Args:       map[string]any{"--kv-grow": true, "--prefill": int64(8192)},
			Env:        map[string]string{"STRATA_CUDA_GRAPHS": "1"},
			PerRequest: map[string]any{"draft_len": int64(4)},
		},
	})
	if err != nil {
		t.Fatalf("PrepareServePlanTyped: %v", err)
	}
	cfgIdx := slices.Index(plan.Argv, "--config")
	if cfgIdx < 0 || cfgIdx+1 >= len(plan.Argv) {
		t.Fatalf("missing --config in plan argv: %v", plan.Argv)
	}
	rawMat, err := os.ReadFile(plan.Argv[cfgIdx+1])
	if err != nil {
		t.Fatalf("read materialized config: %v", err)
	}
	var mat map[string]any
	must(t, json.Unmarshal(rawMat, &mat))
	envMap, _ := mat["env"].(map[string]any)
	sampling, _ := mat["sampling"].(map[string]any)
	stMap, _ := sampling["strata_tune"].(map[string]any)
	prov, _ := mat["inferyard_tuning"].(map[string]any)
	if envMap["STRATA_CUDA_GRAPHS"] != "1" || stMap["draft_len"] != float64(4) || prov["answer_class"] != "exact" {
		t.Fatalf("materialized strata-serve json missing overlay fields: %+v", mat)
	}

	// Verify SQLite v1 -> v2 schema migration preserves existing rows and adds strata_tuning_json.
	migDir := t.TempDir()
	dbPath := filepath.Join(migDir, StudioDBFileName)
	rawDB, err := store.Open(dbPath, store.OpenOptions{RootDir: migDir})
	must(t, err)
	must(t, rawDB.WriteTx(t.Context(), func(tx *sql.Tx) error {
		_, e := tx.ExecContext(t.Context(), `CREATE TABLE service_presets (scope_key TEXT NOT NULL, node_id TEXT NOT NULL, model TEXT NOT NULL, engine TEXT NOT NULL, preset_name TEXT NOT NULL, port INTEGER NOT NULL DEFAULT 0, lan_access INTEGER NOT NULL DEFAULT 0, context_size INTEGER NOT NULL DEFAULT 0, gpu_layers INTEGER, threads INTEGER, extra_args_json TEXT NOT NULL DEFAULT '[]', formal INTEGER NOT NULL DEFAULT 0, last_started_at TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL, PRIMARY KEY (scope_key, node_id, model, engine, preset_name));
INSERT INTO service_presets VALUES ('scope1', '', 'old-model', 'llama-cpp', 'legacy', 0, 0, 8192, NULL, NULL, '[]', 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
PRAGMA user_version = 1;`)
		return e
	}))
	_ = rawDB.Close()

	migrated, err := openStudioDB(migDir)
	if err != nil {
		t.Fatalf("openStudioDB migration v1->v2 failed: %v", err)
	}
	defer func() { _ = migrated.Close() }()
	presets, err := migrated.listServicePresets(t.Context(), "scope1", "")
	if err != nil || len(presets) != 1 || presets[0].PresetName != "legacy" || presets[0].StrataTuning != nil {
		t.Fatalf("migrated v1 presets mismatch: %+v err=%v", presets, err)
	}
	_, err = migrated.saveServicePreset(t.Context(), "scope1", ServicePreset{
		PresetName: "v2-tuned", Model: modelName, Engine: engName, ContextSize: 16384,
		StrataTuning: &tuning.StrataTuneOverlay{Source: "strata_auto", AnswerClass: "exact", Args: map[string]any{"--kv-grow": true}},
	}, true)
	if err != nil {
		t.Fatalf("save v2 preset after migration: %v", err)
	}
	presets2, err := migrated.listServicePresets(t.Context(), "scope1", "")
	if err != nil || len(presets2) != 2 {
		t.Fatalf("expected 2 presets after v2 save, got %+v err=%v", presets2, err)
	}
}

func setupSplashTestWorkspace(t *testing.T) (ws string, s *Service, engName, modelName, splashBin, modelPath string) {
	t.Helper()
	ws = initTestWorkspace(t)
	engDir := filepath.Join(ws, "engines", "splash-1.9.1")
	must(t, os.MkdirAll(engDir, 0o755))
	splashBin = filepath.Join(engDir, "splash")
	mustWriteFile(t, splashBin, []byte("#!/bin/sh\necho 'Splash 1.9.1'\n"), 0o755)
	mustWriteFile(t, filepath.Join(engDir, "release.json"), []byte(`{"version":"1.9.1"}`), 0o600)
	mustWriteFile(t, filepath.Join(engDir, "runtime-receipt.json"), []byte(`{"engine_binary":"splash"}`), 0o600)

	modelDir := filepath.Join(ws, "models")
	must(t, os.MkdirAll(modelDir, 0o755))
	modelPath = filepath.Join(modelDir, "Qwen3-8B-Q4_K_M.gguf")
	mustWriteFile(t, modelPath, buildCoreTestGGUF("qwen3"), 0o600)

	s = newTestService(t, ws)
	s.postSetupWG.Wait()
	reg := s.Registry()
	for _, e := range reg.Engines {
		if e.Family == "splash" {
			engName = e.Name
			splashBin = e.Path
			break
		}
	}
	for _, m := range reg.Models {
		if strings.Contains(m.Name, "Qwen3-8B") {
			modelName = m.Name
			modelPath = m.Path
			break
		}
	}
	if engName == "" || modelName == "" {
		t.Fatalf("failed to discover test splash assets: eng=%q model=%q reg=%+v", engName, modelName, reg)
	}
	return ws, s, engName, modelName, splashBin, modelPath
}

func TestSplashAutoTunePlanRunBenchmarkPresetAndCancel(t *testing.T) {
	_, s, engName, modelName, splashBin, modelPath := setupSplashTestWorkspace(t)

	// Remote node rejected with friendly local-only error naming Splash.
	if _, err := s.StartStrataAutoTune(t.Context(), StrataAutoTuneRequest{NodeID: "remote-1", Engine: engName, Model: modelName}); err == nil || err.Code != "strata_tune_local_only" || !strings.Contains(err.Message, "Splash") {
		t.Fatalf("expected strata_tune_local_only mentioning Splash, got %+v", err)
	}

	ft := &fakeSweepTarget{online: true, runPassRate: 0.92, decodeTPS: 48.5}
	s.sweepTarget = ft

	estMin := 4.0
	gain := 12.5
	baseTok, tunedTok := 43.1, 48.5
	var plannedReq tuning.SplashTuneRequest
	var runReq tuning.SplashTuneRequest
	var progressSeen []tuning.AutoTuneProgress
	var progMu sync.Mutex

	restore := s.SetTestStrataAutoTuneHooks(&StrataAutoTuneHooks{
		ResolveBaseConfig: func(context.Context, map[string]any, string, int64, string) (string, int64, error) {
			t.Fatal("ResolveBaseConfig must not be called for Splash auto-tune")
			return "", 0, nil
		},
		PlanSplash: func(_ context.Context, req tuning.SplashTuneRequest) (tuning.AutoTunePlan, error) {
			plannedReq = req
			return tuning.AutoTunePlan{
				Supported: true, Mode: req.Options.Mode, Use: req.Options.Use, Goal: req.Options.Goal, EstimatedMinutes: &estMin,
				Try: []tuning.AutoTunePlanArm{
					{Name: "kv_bf16", Knob: "--kv-format", Value: "bf16", AnswerClass: "exact"},
					{Name: "disable_ane", Knob: "--disable-ane", Value: true, AnswerClass: "placement"},
				},
				Skipped: []tuning.AutoTunePlanSkipped{{Name: "kv_nvfp4", Reason: "Qwen4-35B-A3B only"}},
			}, nil
		},
		RunSplash: func(_ context.Context, req tuning.SplashTuneRequest, onProgress func(tuning.AutoTuneProgress)) (tuning.AutoTuneResult, error) {
			runReq = req
			p1 := tuning.AutoTuneProgress{Phase: "baseline", Step: 1, TotalSteps: 3, ElapsedSeconds: 4, Message: "measuring baseline"}
			onProgress(p1)
			progMu.Lock()
			progressSeen = append(progressSeen, p1)
			progMu.Unlock()
			p2 := tuning.AutoTuneProgress{Phase: "evaluating", Step: 2, TotalSteps: 3, ElapsedSeconds: 9, CurrentArm: "kv_bf16", BestGainPct: &gain}
			onProgress(p2)
			progMu.Lock()
			progressSeen = append(progressSeen, p2)
			progMu.Unlock()
			return tuning.AutoTuneResult{
				Outcome: "tuned", Supported: true, GainPct: &gain, BaseDecodeTokS: &baseTok, ChosenDecodeTokS: &tunedTok,
				AnswerClass: "placement",
				Overlay: tuning.AutoTuneOverlay{
					Source: "splash_auto", AnswerClass: "placement", Mode: "quick", GainPct: &gain,
					Args: map[string]any{"--kv-format": "bf16", "--disable-ane": true},
				},
			}, nil
		},
	})
	defer restore()

	// 1. PlanStrataAutoTune dispatches to Splash without Strata runtime config.
	plan, apiErr := s.PlanStrataAutoTune(t.Context(), engName, modelName, 16384, tuning.AutoTuneOptions{Mode: "quick", Use: "coding", Goal: "speed", AllowSmallDifferences: true, AllowLossy: true})
	if apiErr != nil || !plan.Supported || len(plan.Try) != 2 || len(plan.Skipped) != 1 {
		t.Fatalf("PlanStrataAutoTune(splash): plan=%+v err=%+v", plan, apiErr)
	}
	if plannedReq.Executable != splashBin || plannedReq.ModelPath != modelPath || plannedReq.ContextSize != 16384 || !plannedReq.Options.AllowLossy {
		t.Fatalf("unexpected SplashTuneRequest in plan: %+v", plannedReq)
	}

	// 2. StartStrataAutoTune runs Splash worker, propagates Family & AllowLossy, skips Strata JSON write.
	started, apiErr := s.StartStrataAutoTune(t.Context(), StrataAutoTuneRequest{
		Engine: engName, Model: modelName, ContextSize: 16384,
		Options: tuning.AutoTuneOptions{Mode: "quick", Use: "chat", Goal: "speed", AllowSmallDifferences: true},
		AllowLossy: true, AutoBenchmark: false,
	})
	if apiErr != nil || started.State != StrataTuneStateRunning || started.Family != "splash" {
		t.Fatalf("StartStrataAutoTune(splash): job=%+v err=%+v", started, apiErr)
	}
	tuned := waitStrataJobTerminal(t, s, 5*time.Second)
	if tuned.State != StrataTuneStateDone || tuned.Family != "splash" || tuned.TunedConfigPath != "" || tuned.Result == nil {
		t.Fatalf("unexpected Splash tuned job: %+v", tuned)
	}
	if !runReq.Options.AllowLossy || runReq.Executable != splashBin || runReq.ModelPath != modelPath {
		t.Fatalf("unexpected SplashTuneRequest in run: %+v", runReq)
	}
	progMu.Lock()
	gotProg := len(progressSeen)
	progMu.Unlock()
	if gotProg < 2 {
		t.Fatalf("expected >= 2 Splash progress updates, got %d", gotProg)
	}

	// 3. BenchmarkStrataAutoTuneJob starts Splash with CLI ExtraArgs (no StrataTuning) and forwards AutoTune provenance to StartRun.
	if _, err := s.BenchmarkStrataAutoTuneJob(t.Context(), tuned.ID, false); err != nil {
		t.Fatalf("BenchmarkStrataAutoTuneJob(splash): %+v", err)
	}
	benched := waitStrataJobTerminal(t, s, 5*time.Second)
	if benched.State != StrataTuneStateDone || benched.RunPath == "" || benched.Metrics == nil || *benched.Metrics.DecodeTokensPerSecond != 48.5 {
		t.Fatalf("unexpected Splash benchmarked job: %+v", benched)
	}
	wantCLI := []string{"--disable-ane", "--kv-format", "bf16"}
	if ft.lastStartServiceReq.StrataTuning != nil || !slices.Equal(ft.lastStartServiceReq.ExtraArgs, wantCLI) {
		t.Fatalf("StartService req for Splash mismatch: ExtraArgs=%v StrataTuning=%+v", ft.lastStartServiceReq.ExtraArgs, ft.lastStartServiceReq.StrataTuning)
	}
	if !slices.Equal(ft.lastStartRunReq.ExtraArgs, wantCLI) || ft.lastStartRunReq.AutoTune == nil ||
		ft.lastStartRunReq.AutoTune.Source != "splash_auto" || ft.lastStartRunReq.AutoTune.AnswerClass != "placement" ||
		ft.lastStartRunReq.AutoTune.Mode != "quick" || ft.lastStartRunReq.AutoTune.GainPct == nil || *ft.lastStartRunReq.AutoTune.GainPct != 12.5 {
		t.Fatalf("StartRun req for Splash missing ExtraArgs/AutoTune provenance: %+v", ft.lastStartRunReq)
	}

	// 4. SaveStrataAutoTunePreset defaults to "splash-tuned" and persists ExtraArgs cleanly into SQLite & drawer parser.
	saved, apiErr := s.SaveStrataAutoTunePreset(tuned.ID, "", false)
	if apiErr != nil || saved.PresetName != "splash-tuned" || saved.StrataTuning != nil || !slices.Equal(saved.ExtraArgs, wantCLI) {
		t.Fatalf("SaveStrataAutoTunePreset(splash): %+v err=%+v", saved, apiErr)
	}
	reloaded := s.RecentServices()
	idx := slices.IndexFunc(reloaded, func(p ServicePreset) bool { return p.PresetName == "splash-tuned" })
	if idx < 0 || reloaded[idx].StrataTuning != nil || !slices.Equal(reloaded[idx].ExtraArgs, wantCLI) {
		t.Fatalf("reloaded Splash preset mismatch: %+v", reloaded)
	}
	parsed := ParseDrawerRunParams("splash", StandaloneStartRequest{ExtraArgs: reloaded[idx].ExtraArgs})
	if parsed.SplashKVFormat != "bf16" || parsed.SplashDisableANE != "on" || len(parsed.ExtraArgs) != 0 {
		t.Fatalf("Splash saved preset did not round-trip into drawer params: %+v", parsed)
	}

	// 5. CancelStrataAutoTune cancels an in-flight Splash job cleanly.
	startedCh := make(chan struct{})
	restoreCancel := s.SetTestStrataAutoTuneHooks(&StrataAutoTuneHooks{
		RunSplash: func(ctx context.Context, _ tuning.SplashTuneRequest, _ func(tuning.AutoTuneProgress)) (tuning.AutoTuneResult, error) {
			close(startedCh)
			<-ctx.Done()
			return tuning.AutoTuneResult{Outcome: "cancelled", Supported: true}, nil
		},
	})
	defer restoreCancel()
	cancelJob, apiErr := s.StartStrataAutoTune(t.Context(), StrataAutoTuneRequest{Engine: engName, Model: modelName, ContextSize: 8192})
	if apiErr != nil {
		t.Fatalf("start cancel splash job: %+v", apiErr)
	}
	<-startedCh
	if err := s.CancelStrataAutoTune(cancelJob.ID); err != nil {
		t.Fatalf("CancelStrataAutoTune(splash): %+v", err)
	}
	cancelled := waitStrataJobTerminal(t, s, 5*time.Second)
	if cancelled.State != StrataTuneStateCancelled {
		t.Fatalf("expected cancelled Splash job, got %+v", cancelled)
	}
}

func TestPrepareLocalCandidatesForwardsAutoTuneProvenance(t *testing.T) {
	ws, s, engName, modelName, _, _ := setupSplashTestWorkspace(t)
	bundlePath := filepath.Join(ws, "bundles", "zh-core.json")
	mustWriteFile(t, bundlePath, []byte(`{"bundle_id":"zh-core","version":"1","cases":[]}`), 0o600)

	origCreate := createLocalCandidates
	var capturedOpts preparation.CreateCandidateOptions
	createLocalCandidates = func(_ context.Context, opts preparation.CreateCandidateOptions) (map[string]any, error) {
		capturedOpts = opts
		return nil, context.Canceled
	}
	t.Cleanup(func() { createLocalCandidates = origCreate })

	gain := 9.5
	_, _ = s.PrepareLocalCandidates(t.Context(), LocalCandidateRequest{
		ModelName:  modelName,
		EngineName: engName,
		Bundles:    []string{"zh-core"},
		ExtraArgs:  []string{"--kv-format", "bf16"},
		AutoTune: &tuning.AutoTuneOverlay{
			Source: "splash_auto", AnswerClass: "exact", Mode: "quick", GainPct: &gain,
		},
	})
	if !slices.Equal(capturedOpts.ExtraArgs, []string{"--kv-format", "bf16"}) {
		t.Fatalf("PrepareLocalCandidates ExtraArgs = %v, want [--kv-format bf16]", capturedOpts.ExtraArgs)
	}
	if capturedOpts.AutoTune == nil || capturedOpts.AutoTune.Source != "splash_auto" || capturedOpts.AutoTune.AnswerClass != "exact" || capturedOpts.AutoTune.Mode != "quick" || capturedOpts.AutoTune.GainPct == nil || *capturedOpts.AutoTune.GainPct != 9.5 {
		t.Fatalf("PrepareLocalCandidates did not forward AutoTune provenance: %+v", capturedOpts.AutoTune)
	}
}
