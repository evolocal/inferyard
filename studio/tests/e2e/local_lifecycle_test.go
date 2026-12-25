package e2e

import (
	"bufio"
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func WriteCandidate(t *testing.T, workspace, bundle string, assets *FakeAssets, binaryPath, port string) string {
	t.Helper()
	bundlePath := filepath.Join(workspace, "bundles", bundle+".json")
	rawBundle, err := os.ReadFile(bundlePath)
	mustOK(t, err, "read bundle %s", bundlePath)
	var b struct{ Version string }
	require(t, json.Unmarshal(rawBundle, &b) == nil && b.Version != "", "bundle version unreadable %s", bundlePath)
	dir := filepath.Join(workspace, "candidates", bundle+"-e2e")
	candPath := filepath.Join(dir, "candidate.toml")
	_, statErr := os.Stat(candPath)
	require(t, os.IsNotExist(statErr), "candidate already exists: %s", dir)
	writeFile(t, candPath, []byte(formatSchemaV3TOML(schemaV3TOMLParams{
		DeviceID: "E2E-CHAIN", ModelDisplayName: DisplayName, ModelRepo: "fake/e2e", ModelRev: "e2e",
		ModelPath: assets.Model, TemplatePath: assets.Template, TemplateSHA: assets.TemplateSHA256,
		EngineRelease: "e2e-fake-engine", BinaryPath: binaryPath, BinarySHA: sha256File(t, binaryPath),
		ManifestPath: assets.Manifest, StartupArgsJSON: string(mustJSON(StartupArgs(assets.Model, assets.Params, port))),
		EndpointURL: "http://127.0.0.1:" + port, ServerPID: 1, StartTicks: 1,
		BundlePath: bundlePath, BundleVersion: b.Version, OutputRoot: filepath.Join(workspace, "results"),
		BackgroundLoad: "e2e chain test", ContextSize: 4096, Threads: 4, MaxTokens: 128, Seed: 42,
		Temperature: 0.7, TopP: 0.8, TopK: 20, MinAvailMem: 268435456,
		ExtraConditions: "allow_unknown_environment = true\nenvironment_admission = { definition = \"environment-admission.v2\", required_fields = [] }\n",
	})), 0o600)
	writeJSONFile(t, filepath.Join(dir, "preparation.json"), map[string]any{
		"kind": "config_candidate.v1", "schema_version": 3, "candidate": candPath, "bundle": bundlePath,
		"out": dir, "model": assets.Model, "template": assets.Template, "mode": "cpu",
		"ready_to_run": false, "model_requests_sent": 0, "limitations": []string{},
	})
	return dir
}

func TestChainBindRunReport(t *testing.T) {
	allowParallel(t)
	env, ctx := NewEnv(t, ""), context.Background()
	svc := newTestService(t, env, 30*time.Second, false)
	runWizard(t, svc, ctx, "inferyard init --out "+quote(env.Workspace))
	eff := svc.Settings().Effective
	require(t, eff.ResultsRoot != nil && *eff.ResultsRoot == env.Results && eff.ModelsRoot != nil && *eff.ModelsRoot == env.Models, "effective roots mismatch: %+v", eff)

	assets := writeFakeAssets(t)
	binary, err := os.Executable()
	mustOK(t, err, "os.Executable")
	writeJSONFile(t, assets.Manifest, map[string]string{filepath.Base(binary): sha256File(t, binary)})
	placeFakeModel(t, env.Models, assets.Model)
	port, engineRunning := fmt.Sprint(freePortInt(t)), false

	for step := range 40 {
		p, apiErr := svc.Progress(ctx)
		mustAPI(t, apiErr, "progress")
		require(t, p.ExitCode == 0 && p.Progress != nil, "progress blocked, exit %d: %+v", p.ExitCode, p)
		progress := p.Progress
		if progress.DefaultScopeComplete {
			break
		}
		switch progress.NextAction {
		case "device_check", "report":
			runWizard(t, svc, ctx, *progress.NextCommand)
		case "prepare_candidate":
			for _, b := range progress.Bundles {
				if b.CandidatePath == nil {
					WriteCandidate(t, progress.Workspace, b.Bundle, assets, binary, port)
				}
			}
		case "bind":
			if !engineRunning {
				var cand string
				for _, b := range progress.Bundles {
					if b.Phase == "bound_missing" && b.CandidatePath != nil {
						cand = *b.CandidatePath
						break
					}
				}
				require(t, cand != "", "no bound_missing bundle with candidate")
				_, apiErr = svc.StartEngine(cand)
				mustAPI(t, apiErr, "start engine")
				waitEngineState(t, svc, "running", 60*time.Second)
				engineRunning = true
			}
			eng := svc.Engine()
			for _, b := range progress.Bundles {
				if b.Phase == "bound_missing" && b.NextCommand != nil {
					runWizard(t, svc, ctx, bindCommand(t, *b.NextCommand, eng.Pid, eng.Endpoint))
				}
			}
		case "run":
			runWizard(t, svc, ctx, *progress.NextCommand)
			waitTasksTerminal(t, svc, 10*time.Minute)
		default:
			t.Fatalf("unexpected next_action %q", progress.NextAction)
		}
		require(t, step != 39, "chain did not finish within 40 steps")
	}

	final, apiErr := svc.Progress(ctx)
	require(t, apiErr == nil && final.Progress != nil && final.Progress.DefaultScopeComplete, "default scope not complete: %+v", final)
	for _, b := range final.Progress.Bundles {
		want := "run_missing"
		if slices.Contains(inferyard.DefaultBundles, b.Bundle) {
			want = "run_complete"
		}
		if b.Phase != want {
			t.Errorf("bundle %s phase %q, want %s", b.Bundle, b.Phase, want)
		}
	}
	assertReportExists(t, final.Progress.Workspace)
}

func runWizard(t *testing.T, svc *core.Service, ctx context.Context, command string) {
	t.Helper()
	res, apiErr := svc.WizardExecute(ctx, core.WizardRequest{Command: command})
	mustAPI(t, apiErr, "wizard %q", command)
	require(t, res.ExitCode == 0, "wizard %q exit %d limitations %v", command, res.ExitCode, res.Limitations)
}
func placeFakeModel(t *testing.T, modelsRoot, modelPath string) {
	t.Helper()
	data, err := os.ReadFile(modelPath)
	mustOK(t, err, "read %s", modelPath)
	writeFile(t, filepath.Join(modelsRoot, filepath.Base(modelPath)), data, 0o600)
}
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
func commandOf(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = quote(a)
	}
	return "inferyard " + strings.Join(out, " ")
}
func bindCommand(t *testing.T, nextCommand string, pid int64, endpoint string) string {
	t.Helper()
	args, err := inferyard.SplitCommand(nextCommand)
	mustOK(t, err, "SplitCommand")
	for _, kv := range [][2]string{{"--pid", strconv.FormatInt(pid, 10)}, {"--endpoint", endpoint}} {
		if idx := slices.Index(args, kv[0]); idx >= 0 && idx+1 < len(args) {
			args[idx+1] = kv[1]
		} else {
			args = append(args, kv[0], kv[1])
		}
	}
	return commandOf(args)
}
func waitTasksTerminal(t *testing.T, svc *core.Service, timeout time.Duration) {
	t.Helper()
	waitUntil(t, timeout, 500*time.Millisecond, "run tasks terminal", func() bool {
		tasks := svc.RunTasks()
		if len(tasks) == 0 {
			return false
		}
		for _, task := range tasks {
			if task.State != "done" && task.State != "failed" && task.State != "cancelled" {
				return false
			}
		}
		last := tasks[len(tasks)-1]
		require(t, last.State == "done" && last.Exit != nil && last.Exit.ExitCode == 0, "run task state %s exit %+v err %+v", last.State, last.Exit, last.Error)
		return true
	})
}
func assertReportExists(t *testing.T, workspace string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(workspace, "reports"))
	mustOK(t, err, "read reports dir")
	for _, entry := range entries {
		if entry.IsDir() {
			if _, err := os.Stat(filepath.Join(workspace, "reports", entry.Name(), "studio.json")); err == nil {
				_, htmlErr := os.Stat(filepath.Join(workspace, "reports", entry.Name(), "report.html"))
				require(t, os.IsNotExist(htmlErr), "retired report.html written alongside studio.json")
				return
			}
		}
	}
	t.Fatal("no studio.json report produced")
}

func TestWindowsCommunityProfileParsing(t *testing.T) {
	allowParallel(t)
	profile, _ := loadWindowsCommunityProfile(t)
	require(t, profile.Libraries["llama-server.exe"] != "", "missing llama-server.exe digest in %q", profile.Profile)
	var exeBytes int64
	for _, m := range profile.Members {
		require(t, m.Role != "" && m.Path != "", "empty member: %+v", m)
		if filepath.ToSlash(m.Role+"/"+m.Path) == filepath.ToSlash(profile.EngineBinary) {
			exeBytes = m.Bytes
		}
	}
	require(t, exeBytes > 0, "profile %q missing engine binary %q", profile.Profile, profile.EngineBinary)
}

func TestStandaloneServeLifecycle(t *testing.T) {
	allowParallel(t)
	env, ctx := NewEnv(t, ""), context.Background()
	assets := writeFakeAssets(t)
	placeFakeModel(t, env.Models, assets.Model)
	wantModelPath := evalPath(filepath.Join(env.Models, filepath.Base(assets.Model)))
	if runtime.GOOS == "windows" {
		setupWindowsCommunityFake(t, env.Workspace)
	} else {
		stageFakeEngineBinary(t, filepath.Join(env.Workspace, "engines", "fake-llama", "llama-server"), "standalone")
	}
	svc := newTestService(t, env, 30*time.Second, false)
	updateSettings(t, svc, map[string]any{"workspace_root": env.Workspace})
	_ = svc.RefreshAssets()
	require(t, svc.ServeSupported(ctx), "expected built-in Studio core to support standalone serve")
	modelName, engineName := discoverFakeAssets(t, svc, func(m core.ModelAsset) bool { return strings.HasSuffix(m.Name, ".gguf") })

	const wantCtx int64 = 2048
	st, apiErr := svc.StartStandalone(ctx, core.StandaloneStartRequest{Model: modelName, Engine: engineName, ContextSize: wantCtx})
	mustAPI(t, apiErr, "StartStandalone")
	require(t, st.Origin == core.EngineOriginStandalone, "origin=%q want standalone", st.Origin)
	waitEngineState(t, svc, "running", 30*time.Second)
	running := svc.Engine()

	var modelsResp struct{ Data []struct{ ID string } }
	httpGetJSON(t, running.Endpoint+"/v1/models", &modelsResp)
	require(t, len(modelsResp.Data) == 1 && modelsResp.Data[0].ID == DisplayName, "unexpected /v1/models: %+v", modelsResp)
	var props struct {
		ModelPath string `json:"model_path"`
		Settings  struct {
			NCtx int64 `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	httpGetJSON(t, running.Endpoint+"/props", &props)
	require(t, props.Settings.NCtx == wantCtx && filepath.Clean(evalPath(props.ModelPath)) == filepath.Clean(wantModelPath), "fake engine args mismatch: %+v", props)

	serviceID := core.ServiceIDFor(modelName, engineName)
	assertServiceOwnerInDB(t, ctx, env.Workspace, serviceID, true, `"origin":"standalone"`)
	_, legacyErr := os.Stat(filepath.Join(env.Workspace, "engine-owners", serviceID+".json"))
	require(t, os.IsNotExist(legacyErr), "expected no legacy disk owner file")

	_, apiErr = svc.StopEngine()
	mustAPI(t, apiErr, "StopEngine")
	waitEngineState(t, svc, "stopped", 15*time.Second)
	assertServiceOwnerInDB(t, ctx, env.Workspace, serviceID, false, "")

	planMark := markCachedServePlan(t, env.Workspace)
	_, apiErr = svc.StartStandalone(ctx, core.StandaloneStartRequest{Model: modelName, Engine: engineName, ContextSize: wantCtx})
	mustAPI(t, apiErr, "2nd StartStandalone")
	waitEngineState(t, svc, "running", 30*time.Second)
	assertServePlanReused(t, env.Workspace, planMark)
	_, apiErr = svc.StopEngine()
	mustAPI(t, apiErr, "2nd StopEngine")
}

func assertEndpointHTTP(t *testing.T, endpoint string, wantAlive bool) {
	t.Helper()
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(endpoint + "/v1/models")
	if err == nil {
		_ = resp.Body.Close()
	}
	if wantAlive {
		require(t, err == nil && resp.StatusCode == http.StatusOK, "expected %s alive, err=%v resp=%v", endpoint, err, resp)
	} else if err == nil {
		t.Fatalf("expected %s dead after stop, got HTTP %d", endpoint, resp.StatusCode)
	}
}
func startStandaloneOrFail(t *testing.T, svc *core.Service, model, engine string, port int) core.EngineState {
	t.Helper()
	st, apiErr := svc.StartStandalone(context.Background(), core.StandaloneStartRequest{Model: model, Engine: engine, ContextSize: 4096, Port: port})
	mustAPI(t, apiErr, "StartStandalone(%s)", model)
	return st
}

func TestStandaloneMultiServiceAndAdoption(t *testing.T) {
	env, svc1, engineName, models := setupLocalNodeFakeWorkspace(t, []string{"Multi-A.gguf", "Multi-B.gguf"})
	updateSettings(t, svc1, map[string]any{"keep_services_on_quit": true})
	var trackedPIDs []int64
	t.Cleanup(func() {
		for _, pid := range trackedPIDs {
			if pid > 0 {
				if proc, err := os.FindProcess(int(pid)); err == nil {
					_ = proc.Kill()
				}
			}
		}
	})

	stA, stB := startStandaloneOrFail(t, svc1, models[0], engineName, 0), startStandaloneOrFail(t, svc1, models[1], engineName, 0)
	trackedPIDs = []int64{stA.Pid, stB.Pid}
	runA, runB := waitManagedServiceState(t, svc1, stA.ServiceID, "running", 30*time.Second), waitManagedServiceState(t, svc1, stB.ServiceID, "running", 30*time.Second)
	trackedPIDs = []int64{runA.Pid, runB.Pid}
	require(t, runA.Pid > 0 && runB.Pid > 0 && runA.Pid != runB.Pid && runA.Port > 0 && runB.Port > 0 && runA.Port != runB.Port, "distinct PIDs/ports: A=%+v B=%+v", runA, runB)
	assertEndpointHTTP(t, runA.Endpoint, true)
	assertEndpointHTTP(t, runB.Endpoint, true)

	shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	_ = svc1.Shutdown(shutCtx)
	cancel()
	assertEndpointHTTP(t, runA.Endpoint, true)
	assertEndpointHTTP(t, runB.Endpoint, true)

	svc2 := newTestService(t, env, 15*time.Second, true)
	var adopted []core.EngineState
	waitUntil(t, 15*time.Second, 100*time.Millisecond, "2 adopted services", func() bool { adopted = svc2.ManagedServices(); return len(adopted) == 2 })
	gotByID := map[string]core.EngineState{}
	for _, st := range adopted {
		gotByID[st.ServiceID] = st
	}
	require(t, gotByID[runA.ServiceID].Pid == runA.Pid && gotByID[runA.ServiceID].Port == runA.Port && gotByID[runB.ServiceID].Pid == runB.Pid && gotByID[runB.ServiceID].Port == runB.Port, "adopted mismatch: %+v", gotByID)

	stopOne := func(idx int, id, endpoint string) {
		_, apiErr := svc2.StopManagedService(id)
		mustAPI(t, apiErr, "StopManagedService %s", id)
		waitManagedServiceState(t, svc2, id, "gone", 15*time.Second)
		trackedPIDs[idx] = 0
		assertEndpointHTTP(t, endpoint, false)
	}
	stopOne(0, runA.ServiceID, runA.Endpoint)
	assertEndpointHTTP(t, runB.Endpoint, true)
	stopOne(1, runB.ServiceID, runB.Endpoint)
	require(t, len(svc2.ManagedServices()) == 0, "expected 0 remaining services, got %+v", svc2.ManagedServices())
}

func runSingleSVGBenchmark(t *testing.T, svc *core.Service, engineName, modelName string, live core.EngineState) core.RunTask {
	t.Helper()
	cands, apiErr := svc.PrepareLocalCandidates(context.Background(), core.LocalCandidateRequest{ModelName: modelName, EngineName: engineName, Bundles: []string{"zh-svg-pelican"}, ServicePID: live.Pid, Endpoint: live.Endpoint, ReasoningMode: core.ReasoningModeOff})
	mustAPI(t, apiErr, "PrepareLocalCandidates")
	existing := live
	tasks, apiErr := svc.StartCandidateRuns(core.CandidateRunsRequest{Candidates: cands, AllowSingleBundle: true, ExistingService: &existing})
	require(t, apiErr == nil && len(tasks) == 1, "StartCandidateRuns: tasks=%+v err=%+v", tasks, apiErr)
	var found core.RunTask
	waitUntil(t, 2*time.Minute, 100*time.Millisecond, "run task "+tasks[0].TaskId, func() bool {
		for _, task := range svc.RunTasks() {
			if task.TaskId == tasks[0].TaskId && (task.State == "done" || task.State == "failed" || task.State == "cancelled") {
				found = task
				return true
			}
		}
		return false
	})
	return found
}

func TestReportCreateAndCompareRealCLI(t *testing.T) {
	allowParallel(t)
	_, svc, engineName, models := setupLocalNodeFakeWorkspace(t, []string{"Report-Model.gguf"})
	st := startStandaloneOrFail(t, svc, models[0], engineName, freePortInt(t))
	defer func() { _, _ = svc.StopManagedService(st.ServiceID) }()
	live := waitManagedServiceState(t, svc, st.ServiceID, "running", 30*time.Second)

	t1, t2 := runSingleSVGBenchmark(t, svc, engineName, models[0], live), runSingleSVGBenchmark(t, svc, engineName, models[0], live)
	require(t, t1.State == "done" && t2.State == "done" && t1.RunPath != nil && t2.RunPath != nil, "expected 2 completed runs: t1=%+v t2=%+v", t1, t2)
	combined, apiErr := svc.CreateReport(core.CreateReportRequest{RunPaths: []string{*t1.RunPath, *t2.RunPath}})
	require(t, apiErr == nil && len(combined.RunIds) == 2 && !combined.Unreadable, "CreateReport combined: %+v err=%+v", combined, apiErr)
	idx, iErr := svc.ReportIndex(combined.Path)
	require(t, iErr == nil && idx != nil && len(idx.Runs) == 2, "ReportIndex combined: %+v err=%+v", idx, iErr)
	rep1, apiErr := svc.CreateReport(core.CreateReportRequest{RunPaths: []string{*t1.RunPath}})
	mustAPI(t, apiErr, "CreateReport rep1")
	rep2, apiErr := svc.CreateReport(core.CreateReportRequest{RunPaths: []string{*t2.RunPath}})
	mustAPI(t, apiErr, "CreateReport rep2")
	cmp, apiErr := svc.CompareReports(rep1.Path, rep2.Path)
	require(t, apiErr == nil && len(cmp.Runs) == 1 && cmp.Runs[0].Left != nil && cmp.Runs[0].Right != nil &&
		cmp.Runs[0].SpeedMetric != "" && cmp.Runs[0].SpeedupRatio != nil && *cmp.Runs[0].SpeedupRatio > 0 &&
		cmp.Runs[0].Left.Rate == nil && cmp.Runs[0].Right.Rate == nil, "unexpected CompareReports: %+v err=%+v", cmp, apiErr)
}

func TestDirtyHostRecoveryRealCLI(t *testing.T) {
	allowParallel(t)
	env, svc, engineName, models := setupLocalNodeFakeWorkspace(t, []string{"Dirty-A.gguf", "Dirty-B.gguf"})
	portA, portB := freePortInt(t), freePortInt(t)
	for portB == portA {
		portB = freePortInt(t)
	}
	stA, stB := startStandaloneOrFail(t, svc, models[0], engineName, portA), startStandaloneOrFail(t, svc, models[1], engineName, portB)
	defer func() { _, _ = svc.StopManagedService(stA.ServiceID); _, _ = svc.StopManagedService(stB.ServiceID) }()
	liveA, liveB := waitManagedServiceState(t, svc, stA.ServiceID, "running", 30*time.Second), waitManagedServiceState(t, svc, stB.ServiceID, "running", 30*time.Second)

	writeDirty := func(token string, target core.EngineState) {
		writeJSONFile(t, env.Options.HostStatePath, map[string]any{
			"schema_version": 1, "dirty": true, "dirty_token": token, "run_id": "run-prior-dirty", "kind": "run",
			"endpoint": target.Endpoint, "server_pid": target.Pid, "process_start_ticks": target.StartTicks, "request_id": "req-1",
		})
	}
	writeDirty("tok-still-alive", liveB)
	blocked := runSingleSVGBenchmark(t, svc, engineName, models[0], liveA)
	hasDirtyReason := (blocked.Error != nil && slices.Contains(blocked.Error.Limitations, "dirty_service_requires_bound_recovery")) ||
		(blocked.Exit != nil && slices.Contains(blocked.Exit.Limitations, "dirty_service_requires_bound_recovery"))
	require(t, blocked.State == "failed" && hasDirtyReason, "expected dirty_service_requires_bound_recovery: %+v", blocked)

	_, apiErr := svc.StopManagedService(liveB.ServiceID)
	mustAPI(t, apiErr, "StopManagedService B")
	waitManagedServiceState(t, svc, liveB.ServiceID, "gone", 15*time.Second)

	writeDirty("tok-dead-proc", liveB)
	recovered := runSingleSVGBenchmark(t, svc, engineName, models[0], liveA)
	require(t, recovered.State == "done" && recovered.RunPath != nil && *recovered.RunPath != "", "expected auto-recovery done: %+v", recovered)
	rc, physName, err := evidence.OpenLog(*recovered.RunPath, "observations.jsonl")
	mustOK(t, err, "open observations.jsonl")
	defer rc.Close()
	foundRecovery := false
	for sc := bufio.NewScanner(rc); sc.Scan(); {
		var obs struct {
			Kind    string
			Payload struct {
				DirtyToken     string `json:"dirty_token"`
				OldProcessGone bool   `json:"old_process_gone"`
				OldRunID       string `json:"old_run_id"`
			}
		}
		if json.Unmarshal(sc.Bytes(), &obs) == nil && obs.Kind == "recovery" && obs.Payload.DirtyToken == "tok-dead-proc" && obs.Payload.OldProcessGone && obs.Payload.OldRunID == "run-prior-dirty" {
			foundRecovery = true
			break
		}
	}
	require(t, foundRecovery, "expected recovery observation in %s", filepath.Join(*recovered.RunPath, physName))
	var hostAfter struct{ Dirty bool }
	rawAfter, err := os.ReadFile(env.Options.HostStatePath)
	require(t, err == nil && json.Unmarshal(rawAfter, &hostAfter) == nil && !hostAfter.Dirty, "expected dirty=false: %s err=%v", string(rawAfter), err)
}

// --- Local & Remote Sweep E2E ---

func setupLocalNodeFakeWorkspace(t *testing.T, modelFiles []string) (*Env, *core.Service, string, []string) {
	t.Helper()
	cli, ctx := ResolveCLI(t), context.Background()
	env := NewEnv(t, cli)
	env.Options.SweepNoiseAssessor = func(sig tuning.NoiseSignals) tuning.NoiseAssessment {
		sig.ExternalCPUMaxPct = nil
		return tuning.AssessNoise(sig)
	}
	if out, err := env.CommandContext(ctx, cli, "init", "--out", env.Workspace).CombinedOutput(); err != nil {
		t.Fatalf("inferyard init failed: %v\n%s", err, string(out))
	}
	for _, fname := range modelFiles {
		writeFile(t, filepath.Join(env.Models, fname), fakeGGUFNamed(strings.TrimSuffix(fname, filepath.Ext(fname)), 65536), 0o600)
	}
	engBin := filepath.Join(env.Workspace, "engines", "fake-llama", exeName("llama-server"))
	stageFakeEngineBinary(t, engBin, "node")

	svc := newTestService(t, env, 20*time.Second, true)
	updateSettings(t, svc, map[string]any{"workspace_root": env.Workspace})
	_, apiErr := svc.InitAndRegisterLocalEngine(ctx, core.InitLocalEngineRequest{Family: "llama-cpp", Executable: engBin})
	mustAPI(t, apiErr, "InitAndRegisterLocalEngine")
	_ = svc.RefreshAssets()

	var engineName string
	discovered := make([]string, len(modelFiles))
	waitUntil(t, 30*time.Second, 100*time.Millisecond, "assets discovered", func() bool {
		reg := svc.Registry()
		if reg.Refreshing || len(reg.Engines) == 0 {
			return false
		}
		engineName = reg.Engines[0].Name
		for i, eng := range reg.Engines {
			if eng.Kind == "local_installation" {
				engineName = eng.Name
				for j := range i {
					require(t, reg.Engines[j].Kind != "legacy_binary", "bare binary %q sorted ahead of local_installation %q", reg.Engines[j].Name, eng.Name)
				}
				break
			}
		}
		matched := 0
		for i, fname := range modelFiles {
			for _, m := range reg.Models {
				if m.Available && (m.Name == fname || filepath.Base(m.Path) == fname) {
					discovered[i], matched = m.Name, matched+1
					break
				}
			}
		}
		return matched == len(modelFiles)
	})
	return env, svc, engineName, discovered
}

func waitSweepTerminal(t *testing.T, svc *core.Service, sweepID string, timeout time.Duration) core.SweepRecord {
	t.Helper()
	var rec core.SweepRecord
	waitUntil(t, timeout, 150*time.Millisecond, "sweep "+sweepID+" terminal", func() bool {
		var apiErr *core.ApiError
		rec, apiErr = svc.LoadSweep(sweepID)
		mustAPI(t, apiErr, "LoadSweep(%s)", sweepID)
		return rec.State != core.SweepStateRunning
	})
	return rec
}

func TestSweepRealLifecycleComboAndCrashResume(t *testing.T) {
	t.Run("GridAndCrashResume", runSweepGridAndCrashResume)
	t.Run("ComboFunnel", func(t *testing.T) { runSweepComboFunnel(t, core.ReasoningModeOn) })
	t.Run("ComboWithoutThinking", func(t *testing.T) { runSweepComboFunnel(t, core.ReasoningModeOff) })
}

func runSweepGridAndCrashResume(t *testing.T) {
	env, svc, engineName, models := setupLocalNodeFakeWorkspace(t, []string{"Fake-Alpha.gguf"})
	ctx := context.Background()
	gridReq := core.SweepStartRequest{
		Base:          core.StandaloneStartRequest{Model: models[0], Engine: engineName, ContextSize: 4096},
		Axes:          []core.SweepAxis{{Field: core.RunParamFlashAttn, Values: []string{"on", "off"}}, {Field: core.RunParamKVCacheType, Values: []string{"f16", "q8_0"}}},
		ReasoningMode: core.ReasoningModeOn, SpeedFloorTPS: 10,
	}
	plan, apiErr := svc.PlanSweep(core.SweepPlanRequest{Base: gridReq.Base, Axes: gridReq.Axes})
	require(t, apiErr == nil && len(plan.Items) == 4, "PlanSweep: items=%d err=%+v", len(plan.Items), apiErr)
	started, apiErr := svc.StartSweep(ctx, gridReq)
	mustAPI(t, apiErr, "StartSweep grid")
	final := waitSweepTerminal(t, svc, started.ID, 3*time.Minute)
	require(t, final.State == core.SweepStateCompleted, "grid sweep state = %s; items=%+v", final.State, final.Items)

	doneCount, excludedInvalid := 0, 0
	for _, it := range final.Items {
		if it.Values[core.RunParamFlashAttn] == "off" && it.Values[core.RunParamKVCacheType] == "q8_0" {
			require(t, it.Status == core.SweepItemExcluded && it.Reason == core.SweepExcludeInvalidCombo, "expected invalid_combo: %+v", it)
			excludedInvalid++
			continue
		}
		require(t, it.Status == core.SweepItemDone && it.RunID != "" && it.ReportPath != "" && it.Metrics != nil, "expected done item: %+v err=%#v", it, it.Error)
		_, err := os.Stat(filepath.Join(it.ReportPath, "studio.json"))
		mustOK(t, err, "missing studio.json for item %d", it.Index)
		doneCount++
	}
	require(t, doneCount == 3 && excludedInvalid == 1 && final.Recommendation != nil && final.Recommendation.Index != nil, "grid summary mismatch: done=%d excl=%d rec=%+v", doneCount, excludedInvalid, final.Recommendation)

	winner := final.Items[*final.Recommendation.Index]
	preset := core.ServicePreset{PresetName: "sweep-winner", Model: winner.Request.Model, Engine: winner.Request.Engine, ContextSize: winner.Request.ContextSize, ExtraArgs: winner.Request.ExtraArgs}
	mustOK(t, svc.SaveNodeServicePresetChecked(core.LocalNodeID, preset, false), "SaveNodeServicePresetChecked initial")
	require(t, svc.SaveNodeServicePresetChecked(core.LocalNodeID, preset, false) != nil, "expected duplicate preset save to fail")

	resumed := final
	resumed.ID, resumed.State, resumed.Recommendation = "sweep-crash-resume-e2e", core.SweepStateInterrupted, nil
	origItem0RunID := resumed.Items[0].RunID
	resumed.Items[1] = core.SweepItem{Index: resumed.Items[1].Index, Values: resumed.Items[1].Values, Request: resumed.Items[1].Request, Status: core.SweepItemPending}
	writeJSONFile(t, filepath.Join(env.Workspace, "sweeps", resumed.ID, "sweep.json"), resumed)

	shut1, cancel1 := context.WithTimeout(ctx, 15*time.Second)
	_ = svc.Shutdown(shut1)
	cancel1()

	svc2 := newTestService(t, env, 20*time.Second, true)
	_ = svc2.RefreshAssets()
	waitUntil(t, 20*time.Second, 100*time.Millisecond, "registry populate", func() bool {
		reg := svc2.Registry()
		return !reg.Refreshing && len(reg.Engines) > 0 && len(reg.Models) > 0
	})
	_, apiErr = svc2.ContinueSweep(ctx, resumed.ID, false)
	mustAPI(t, apiErr, "ContinueSweep")
	after := waitSweepTerminal(t, svc2, resumed.ID, 3*time.Minute)
	require(t, after.State == core.SweepStateCompleted && after.Items[0].RunID == origItem0RunID && after.Items[1].Status == core.SweepItemDone && after.Items[1].RunID != "", "resumed sweep mismatch: %+v", after)
}

func runSweepComboFunnel(t *testing.T, mode string) {
	_, svc, engineName, models := setupLocalNodeFakeWorkspace(t, []string{"Fake-Alpha.gguf", "Fake-Beta.gguf"})
	comboStart, apiErr := svc.StartSweep(context.Background(), core.SweepStartRequest{
		Combo: &core.SweepComboRequest{
			Engines: []string{engineName}, Models: models, ContextSize: 4096, PromoteK: 1,
			Round2Axes: []core.SweepFamilyAxes{{Family: "llama-cpp", Axes: []core.SweepAxis{{Field: core.RunParamFlashAttn, Values: []string{"on", "off"}}}}},
		},
		ReasoningMode: mode, SpeedFloorTPS: 10,
	})
	mustAPI(t, apiErr, "StartSweep combo")
	final := waitSweepTerminal(t, svc, comboStart.ID, 6*time.Minute)
	require(t, final.State == core.SweepStateCompleted && final.Combo != nil && final.ReasoningMode == mode, "unexpected combo sweep: %+v", final)
	r1Done, r2Done := 0, 0
	for _, it := range final.Items {
		require(t, it.Status == core.SweepItemDone && it.Metrics != nil && it.ReportPath != "", "expected completed combo item: %+v", it)
		if it.Round == 1 {
			r1Done++
		} else if it.Round == 2 && it.Parent != nil {
			r2Done++
		}
	}
	if mode == core.ReasoningModeOff {
		require(t, r1Done == 2 && r2Done == 0 && len(final.Combo.Promoted) == 0 && final.Recommendation == nil, "thinking off should only measure 2 pairs: %+v", final)
		return
	}
	require(t, r1Done == 2 && r2Done == 2 && len(final.Combo.Promoted) == 1 && final.Recommendation != nil && final.Recommendation.Index != nil, "combo rounds: r1=%d r2=%d promoted=%v", r1Done, r2Done, final.Combo.Promoted)
}

func TestRemoteNodeSweepLifecycle(t *testing.T) {
	allowParallel(t)
	ctx := context.Background()
	re := startPairedLoopbackNode(t, "Unified-UX-Node")
	svc, nodeID, agentOut := re.svc, re.nodeID, re.agentOut
	stageRemoteFakeModel(t, re.stateDir, "Remote-Sweep.gguf", DisplayName, 65536)
	stageRemoteFakeEngine(t, re.stateDir, "llama-cpp-b9000", "b9000", "https://github.com/ggml-org/llama.cpp/releases/download/b9000/llama.tar.gz")
	_, apiErr := svc.RefreshNodeAssets(ctx, nodeID)
	mustAPI(t, apiErr, "RefreshNodeAssets\nagent:\n%s", agentOut.String())
	started, apiErr := svc.StartSweep(ctx, core.SweepStartRequest{
		NodeID: nodeID, Base: core.StandaloneStartRequest{Model: DisplayName, Engine: "llama-cpp · b9000", ContextSize: 4096},
		Axes: []core.SweepAxis{{Field: core.RunParamFlashAttn, Values: []string{"on"}}}, ReasoningMode: core.ReasoningModeOn, SpeedFloorTPS: 10,
	})
	mustAPI(t, apiErr, "StartSweep remote\nagent:\n%s", agentOut.String())
	final := waitSweepTerminal(t, svc, started.ID, 3*time.Minute)
	require(t, final.State == core.SweepStateCompleted && len(final.Items) == 1 && final.Items[0].Status == core.SweepItemDone && final.Recommendation != nil && final.Recommendation.Index != nil,
		"remote sweep unexpected: state=%s items=%+v rec=%+v\nagent:\n%s", final.State, final.Items, final.Recommendation, agentOut.String())
	synced := waitAutoSyncedRemoteReport(t, svc, nodeID, agentOut)
	require(t, synced.IsRemote && synced.VerifiedFromRaw, "expected VerifiedFromRaw remote report, got %+v", synced)
}

// --- Agent Interaction E2E ---

func TestAgentBenchPublicCLI(t *testing.T) {
	if strings.TrimSpace(os.Getenv("STUDIO_AGENT_E2E_ROOT")) == "" {
		allowParallel(t)
	}
	env := NewEnv(t, ResolveCLI(t))
	root := evalPath(envOr("STUDIO_AGENT_E2E_ROOT", t.TempDir()))
	output, work, binDir := filepath.Join(root, "output"), filepath.Join(root, "fixture"), filepath.Join(root, "bin")
	mustOK(t, os.MkdirAll(output, 0o700), "mkdir output")
	mustOK(t, os.MkdirAll(work, 0o700), "mkdir work")
	stageFakeDimaBinary(t, binDir)
	extraPath := binDir + string(os.PathListSeparator) + os.Getenv("PATH")

	runWithPath := func(args ...string) (int, []byte, map[string]any, string) {
		cmd := env.CommandContext(t.Context(), env.CLIPath, args...)
		cmd.Env = withEnv(cmd.Env, "PATH", extraPath)
		var stderrBuf syncBuffer
		cmd.Stderr = &stderrBuf
		stdout, err := cmd.Output()
		exitCode := 0
		if err != nil {
			var exitErr *exec.ExitError
			require(t, errors.As(err, &exitErr), "exec %v failed: %v", args, err)
			exitCode = exitErr.ExitCode()
		}
		var parsed map[string]any
		mustOK(t, json.Unmarshal(stdout, &parsed), "CLI %v non-JSON stdout (exit=%d stderr=%s):\n%s", args, exitCode, stderrBuf.String(), string(stdout))
		return exitCode, stdout, parsed, stderrBuf.String()
	}

	drvCode, _, drvResp, drvErr := runWithPath("agent-bench", "drivers")
	require(t, drvCode == 0 && drvResp["status"] == "listed", "agent-bench drivers failed: code=%d resp=%+v stderr=%s", drvCode, drvResp, drvErr)
	drvDetails, _ := drvResp["details"].(map[string]any)
	drvList, _ := drvDetails["drivers"].([]any)
	require(t, len(drvList) >= 2, "expected dima and codex in drivers: %+v", drvResp)

	// Reject unsupported 64K tier.
	badCode, _, _, _ := runWithPath("agent-bench", "run", "--agent", "dima", "--endpoint", "http://127.0.0.1:18080/v1", "--model", "m", "--context-size", "65536")
	require(t, badCode == 2, "expected exit 2 for unsupported 64K tier, got %d", badCode)

	const nCtx = 131072
	server := newFakeAgentEngine(t, filepath.Join(work, "fixture-model.gguf"), nCtx)
	runOut := filepath.Join(work, "agent-runs")
	runCode, _, runResp, runErr := runWithPath(
		"agent-bench", "run",
		"--agent", "dima",
		"--endpoint", server.srv.URL,
		"--model", "synthetic-agent-model",
		"--context-size", strconv.Itoa(nCtx),
		"--engine-family", "llama-cpp",
		"--out", runOut,
	)
	require(t, runCode == 0 || runCode == 3, "agent-bench run failed: code=%d resp=%+v stderr=%s", runCode, runResp, runErr)
	runDir := ""
	if det, ok := runResp["details"].(map[string]any); ok {
		if rd, _ := det["run_dir"].(string); rd != "" {
			runDir = rd
		}
	}
	if runDir == "" {
		entries, err := os.ReadDir(runOut)
		mustOK(t, err, "readdir %s", runOut)
		for _, ent := range entries {
			if ent.IsDir() {
				runDir = filepath.Join(runOut, ent.Name())
				break
			}
		}
	}
	require(t, runDir != "" && server.RequestCount() >= 2, "expected sealed runDir and >=2 turns: dir=%q reqs=%d", runDir, server.RequestCount())

	beforeHashes, htmlCount := walkTreeStats(t, runDir)
	beforeCalls := server.CallsSnapshot()
	resCode, raw, _, resErr := runWithPath("agent-bench", "results", "--run", runDir)
	require(t, resCode == 0, "agent-bench results failed: code=%d stderr=%s stdout=%s", resCode, resErr, string(raw))
	afterHashes, _ := walkTreeStats(t, runDir)
	require(t, maps.Equal(beforeHashes, afterHashes) && slices.Equal(beforeCalls, server.CallsSnapshot()) && htmlCount == 0, "agent-bench results invariant failed")
	writeFile(t, filepath.Join(output, "result.json"), raw, 0o600)

	result, err := inferyard.ParseAgentInteractionResult(raw)
	mustOK(t, err, "Studio rejected real CLI agent_interaction_result.v1")
	require(t, result.ReadState == agentbench.ReadStateReadable && result.Sealed && result.Metrics != nil &&
		result.Metrics.AgentID == "dima" && result.Metrics.ContextTier == nCtx && result.Metrics.PrimaryTurns >= 1,
		"unexpected agent-bench projection: %+v", result)
}

func TestStartAgentBenchFreshWorkspace(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("agent-bench local engine fixture requires darwin or windows")
	}
	env := NewEnv(t, "")
	binDir := filepath.Join(t.TempDir(), "agent-bin")
	stageFakeDimaBinary(t, binDir)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	writeFile(t, filepath.Join(env.Models, "fake-agent-262k.gguf"), append(fakeGGUFWithContext(262144), make([]byte, 4096)...), 0o600)
	if runtime.GOOS == "windows" {
		setupWindowsCommunityFake(t, env.Workspace)
	} else {
		engDir := filepath.Join(env.Workspace, "engines", "fake-llama")
		stageFakeEngineBinary(t, filepath.Join(engDir, "llama-server"), "standalone")
		writeFile(t, filepath.Join(engDir, "libggml-metal.dylib"), []byte("metal-stub"), 0o644)
	}
	svc := newTestService(t, env, 30*time.Second, false)
	updateSettings(t, svc, map[string]any{"workspace_root": env.Workspace})
	_ = svc.RefreshAssets()
	modelName, engineName := discoverFakeAssets(t, svc, func(m core.ModelAsset) bool { return m.Name == "fake-agent-262k.gguf" })
	waitUntil(t, 30*time.Second, 25*time.Millisecond, "device/registry idle", func() bool { return !svc.Device().Refreshing && !svc.Registry().Refreshing })

	drivers := svc.DetectAgentDrivers(t.Context())
	require(t, slices.ContainsFunc(drivers, func(d inferyard.AgentDriverInfo) bool { return d.ID == "dima" && d.Available }), "expected dima driver available: %+v", drivers)

	started, apiErr := svc.StartAgentBench(core.StartAgentBenchRequest{
		Model:   modelName,
		Engine:  engineName,
		AgentID: "dima",
		Context: inferyard.AgentInteractionTier128K,
	})
	mustAPI(t, apiErr, "StartAgentBench")
	waitUntil(t, 60*time.Second, 50*time.Millisecond, "agent-bench done", func() bool {
		for _, task := range svc.RunTasks() {
			if task.TaskId != started.TaskId {
				continue
			}
			require(t, task.State != "failed", "agent-bench failed: err=%+v exit=%+v", task.Error, task.Exit)
			if task.State == "done" {
				return true
			}
		}
		return false
	})

	res, rErr := svc.ReadAgentBench(t.Context(), started.TaskId)
	mustAPI(t, rErr, "ReadAgentBench")
	require(t, res.ReadState == agentbench.ReadStateReadable && res.Sealed && res.Metrics != nil && res.Metrics.PrimaryTurns >= 1, "unexpected ReadAgentBench result: %+v", res)

	turns, tErr := svc.ReadAgentBenchTurns(t.Context(), started.TaskId)
	mustAPI(t, tErr, "ReadAgentBenchTurns")
	require(t, len(turns) >= 1, "expected at least 1 recorded turn, got %d", len(turns))

	hist, hErr := svc.AgentBenchHistory()
	mustAPI(t, hErr, "AgentBenchHistory")
	require(t, slices.ContainsFunc(hist, func(row core.RunTask) bool { return row.TaskId == started.TaskId && row.Kind == "agent_bench" }), "task missing from history: %+v", hist)
}

func walkTreeStats(t *testing.T, root string) (map[string]string, int) {
	t.Helper()
	hashes, htmlCount := map[string]string{}, 0
	mustOK(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return wErr
		}
		if filepath.Ext(p) == ".html" {
			htmlCount++
		}
		rel, err := filepath.Rel(root, p)
		data, rErr := os.ReadFile(p)
		if err != nil || rErr != nil {
			return cmp.Or(err, rErr)
		}
		hashes[filepath.ToSlash(rel)] = hex.EncodeToString(sha256Of(data))
		return nil
	}), "walk %s", root)
	return hashes, htmlCount
}
