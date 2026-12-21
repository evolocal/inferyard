package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
)

type stagedBonsai struct {
	EngineDir        string   `json:"engine_dir"`
	EngineBin        string   `json:"engine_bin"`
	ChosenModelPath  string   `json:"chosen_model_path"`
	ChosenModelName  string   `json:"chosen_model_name"`
	ChosenSourceJSON string   `json:"chosen_source_json"`
	AllModels        []string `json:"all_models"`
}
type stagedPolystrata struct {
	InstPath   string `json:"inst_path"`
	WorkDir    string `json:"work_dir"`
	DataDir    string `json:"data_dir"`
	ChosenPath string `json:"chosen_path"`
}

func runPythonStager(t *testing.T, scriptName, workspace, realHome string, out any) {
	t.Helper()
	names := []string{"python3", "python"}
	if runtime.GOOS == "windows" {
		names = []string{"python.exe", "python3.exe"}
	}
	var py string
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			py = p
			break
		}
	}
	require(t, py != "", "python interpreter required to invoke studio/tests/ui stager scripts")
	script, snapPath := filepath.Join(repoRoot(t), "studio", "tests", "ui", scriptName), filepath.Join(t.TempDir(), scriptName+".snapshot.json")
	args := []string{script, "--workspace", workspace, "--snapshot-out", snapPath}
	if realHome != "" {
		args = append(args, "--home", realHome)
	}
	rawOut, err := exec.Command(py, args...).Output()
	if err != nil {
		var stderr string
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("python stager %s failed: %v\nstdout: %s\nstderr: %s", scriptName, err, string(rawOut), stderr)
	}
	mustOK(t, json.Unmarshal(rawOut, out), "decode stager %s", scriptName)
	t.Cleanup(func() {
		if verifyOut, vErr := exec.Command(py, script, "--verify", snapPath).CombinedOutput(); vErr != nil {
			t.Errorf("host immutability verification (%s) failed: %v\n%s", scriptName, vErr, string(verifyOut))
		}
	})
}

type realLifecycleSpec struct {
	Name, EnvFlag, SkipMsg, Family, ModelDeleteScope, EngineDeleteScope string
	IsolateHome, CheckEngineBytesPos                                    bool
	StartTimeout, BenchmarkTimeout                                      time.Duration
	BudgetContexts                                                      []int64
	StandaloneCtx                                                       int64
	MinMeasuredGB                                                       float64
	CheckHealth                                                         func(string) bool
	PreService                                                          func(*testing.T, *Env)
	Stage                                                               func(*testing.T, context.Context, *core.Service, *Env, string) string
	MatchAssets                                                         func(core.Registry, core.EngineCheckOverview) (core.ModelAsset, core.EngineAsset)
	CheckAssets                                                         func(*testing.T, *core.Service, core.ModelAsset, core.EngineAsset)
	RunBenchmark                                                        func(*testing.T, context.Context, *core.Service, *Env, core.ModelAsset, core.EngineAsset)
	PostDeleteMod                                                       func(*testing.T, core.ModelAsset)
}

func runRealEngineLifecycle(t *testing.T, spec realLifecycleSpec) {
	if os.Getenv(spec.EnvFlag) != "1" {
		t.Skip(spec.SkipMsg)
	}
	var realHome string
	if spec.IsolateHome {
		var err error
		realHome, err = os.UserHomeDir()
		require(t, err == nil && strings.TrimSpace(realHome) != "", "resolve real HOME: %v", err)
		isolatedHome := filepath.Join(t.TempDir(), "home")
		mustOK(t, os.MkdirAll(isolatedHome, 0o700), "mkdir isolated home")
		t.Setenv("HOME", isolatedHome)
	}
	env := NewEnv(t, "")
	env.Options.EngineStartTimeout = spec.StartTimeout
	if spec.PreService != nil {
		spec.PreService(t, env)
	}
	ctx := context.Background()
	svc := newTestService(t, env, 45*time.Second, false)
	runWizard(t, svc, ctx, "inferyard init --out "+quote(env.Workspace))

	engineRootDir := spec.Stage(t, ctx, svc, env, realHome)
	_ = svc.RefreshAssets()
	_ = svc.RefreshDevice()
	svc.VerifyEngines()
	waitUntil(t, 45*time.Second, 150*time.Millisecond, "device snapshot", func() bool { d := svc.Device(); return !d.Refreshing && len(d.Snapshot) > 0 })

	var modelAsset core.ModelAsset
	var engineAsset core.EngineAsset
	waitUntil(t, 60*time.Second, 200*time.Millisecond, spec.Name+" assets eligible", func() bool {
		modelAsset, engineAsset = spec.MatchAssets(svc.Registry(), svc.EngineChecks())
		if modelAsset.Name != "" && engineAsset.Name != "" {
			return true
		}
		svc.VerifyEngines()
		return false
	})
	require(t, modelAsset.Deletable && engineAsset.Deletable, "staged %s assets must be deletable", spec.Name)
	if spec.CheckAssets != nil {
		spec.CheckAssets(t, svc, modelAsset, engineAsset)
	}
	for _, checkCtx := range spec.BudgetContexts {
		b := svc.CheckServiceMemoryBudget(modelAsset.Name, engineAsset.Name, checkCtx)
		require(t, b.Known && b.Enough, "CheckServiceMemoryBudget(ctx=%d) rejected %s: %+v", checkCtx, spec.Name, b)
	}

	gpuLayers, threads := -1, 4
	started, apiErr := svc.StartStandalone(ctx, core.StandaloneStartRequest{Model: modelAsset.Name, Engine: engineAsset.Name, ContextSize: spec.StandaloneCtx, GPULayers: &gpuLayers, Threads: &threads})
	mustAPI(t, apiErr, "StartStandalone #1")
	waitEngineState(t, svc, "running", spec.StartTimeout)
	running := svc.Engine()
	require(t, running.Family == spec.Family && running.Origin == core.EngineOriginStandalone && running.ServedModel != "", "unexpected running %s: %+v", spec.Name, running)
	sc, body := httpGetBody(t, running.Endpoint+"/health")
	require(t, sc == http.StatusOK && spec.CheckHealth(string(body)), "unexpected /health: status=%d body=%s", sc, string(body))
	if probe := svc.TestServiceEndpoint(ctx, running.Endpoint+"/v1", running.ServedModel); !probe.OK || probe.StatusCode != http.StatusOK || strings.TrimSpace(probe.Reply) == "" {
		logs, _ := svc.ServiceLogTail(running.ServiceID, 40)
		t.Fatalf("TestServiceEndpoint failed: %+v\nlogs:\n%s", probe, strings.Join(logs, "\n"))
	}
	waitUntil(t, 12*time.Second, 250*time.Millisecond, "live RuntimeMemoryGB", func() bool {
		st, ok := svc.ManagedService(started.ServiceID)
		return ok && st.RuntimeMemoryGB != nil && *st.RuntimeMemoryGB >= spec.MinMeasuredGB
	})

	assertServiceOwnerInDB(t, ctx, env.Workspace, started.ServiceID, true, "")
	stopStandalone := func(n int) {
		_, stopErr := svc.StopManagedService(started.ServiceID)
		mustAPI(t, stopErr, "StopManagedService #%d", n)
		waitManagedServiceState(t, svc, started.ServiceID, "stopped_all", 45*time.Second)
	}
	stopStandalone(1)
	assertServiceOwnerInDB(t, ctx, env.Workspace, started.ServiceID, false, "")

	planMark := markCachedServePlan(t, env.Workspace)
	_, apiErr = svc.StartStandalone(ctx, core.StandaloneStartRequest{Model: modelAsset.Name, Engine: engineAsset.Name, ContextSize: spec.StandaloneCtx})
	mustAPI(t, apiErr, "StartStandalone #2")
	waitEngineState(t, svc, "running", spec.StartTimeout)
	assertServePlanReused(t, env.Workspace, planMark)
	stopStandalone(2)

	lanPort := freePortInt(t)
	_, apiErr = svc.StartStandalone(ctx, core.StandaloneStartRequest{Model: modelAsset.Name, Engine: engineAsset.Name, ContextSize: spec.StandaloneCtx, Port: lanPort, LANAccess: true})
	mustAPI(t, apiErr, "StartStandalone #3 (LAN)")
	waitEngineState(t, svc, "running", spec.StartTimeout)
	lanRun := svc.Engine()
	require(t, lanRun.LANAccess && lanRun.Port == lanPort, "expected LANAccess=true port=%d, got %+v", lanPort, lanRun)
	require(t, svc.TestServiceEndpoint(ctx, lanRun.Endpoint+"/v1", lanRun.ServedModel).OK, "LAN TestServiceEndpoint failed")
	stopStandalone(3)

	spec.RunBenchmark(t, ctx, svc, env, modelAsset, engineAsset)
	waitTasksTerminal(t, svc, spec.BenchmarkTimeout)
	doneTasks := svc.RunTasks()
	doneTask := doneTasks[len(doneTasks)-1]
	require(t, doneTask.RunPath != nil && doneTask.Exit != nil && doneTask.Exit.Completeness != nil && *doneTask.Exit.Completeness == "complete", "unexpected benchmark completion: %+v", doneTask)
	_, apiErr = svc.StopEngine()
	mustAPI(t, apiErr, "StopEngine after benchmark")
	waitEngineState(t, svc, "stopped", 45*time.Second)

	report, apiErr := svc.CreateReport(core.CreateReportRequest{RunPaths: []string{*doneTask.RunPath}})
	mustAPI(t, apiErr, "CreateReport")
	idx, idxErr := svc.ReportIndex(report.ReportId)
	require(t, idxErr == nil && idx != nil && len(idx.Runs) == 1, "ReportIndex(%s) failed: idx=%+v err=%+v", report.ReportId, idx, idxErr)
	assertReportExists(t, env.Workspace)

	deleteChecked := func(kind, name, wantScope string, checkPosBytes bool) core.AssetDeleteInfo {
		info, dErr := svc.InspectDeleteAsset(kind, name)
		mustAPI(t, dErr, "InspectDeleteAsset(%s)", kind)
		require(t, info.Scope == wantScope && (!checkPosBytes || (info.ReclaimableBytes != nil && *info.ReclaimableBytes > 0)), "unexpected %s delete: %+v", kind, info)
		mustAPI(t, svc.DeleteManagedAssetVerified(kind, name, info.TargetPath, info.Fingerprint), "DeleteManagedAssetVerified(%s)", kind)
		return info
	}
	modDel := deleteChecked("model", modelAsset.Name, spec.ModelDeleteScope, true)
	_, err := os.Stat(modDel.TargetPath)
	require(t, os.IsNotExist(err), "expected %s model removed at %s", spec.Name, modDel.TargetPath)
	if spec.PostDeleteMod != nil {
		spec.PostDeleteMod(t, modelAsset)
	}
	deleteChecked("engine", engineAsset.Name, spec.EngineDeleteScope, spec.CheckEngineBytesPos)
	_, err = os.Stat(engineRootDir)
	require(t, os.IsNotExist(err), "expected %s engine dir removed at %s", spec.Name, engineRootDir)
}

func TestBonsaiRealLifecycle(t *testing.T) {
	var staged stagedBonsai
	var canonChosen, canonBin string
	runRealEngineLifecycle(t, realLifecycleSpec{
		Name: "Bonsai", EnvFlag: "INFERYARD_BONSAI_E2E", SkipMsg: "skipping real-machine Bonsai E2E (set INFERYARD_BONSAI_E2E=1 to run)",
		IsolateHome: true, StartTimeout: 3 * time.Minute, BenchmarkTimeout: 10 * time.Minute, Family: "llama-cpp",
		BudgetContexts: []int64{4096, 16384}, StandaloneCtx: 4096, MinMeasuredGB: 3.0, ModelDeleteScope: "standard", EngineDeleteScope: "standard", CheckEngineBytesPos: true,
		CheckHealth: func(body string) bool { return strings.Contains(body, "ok") },
		Stage: func(t *testing.T, _ context.Context, _ *core.Service, env *Env, realHome string) string {
			runPythonStager(t, "bonsai_stage.py", env.Workspace, realHome, &staged)
			canonChosen, canonBin = evalPath(staged.ChosenModelPath), evalPath(staged.EngineBin)
			return staged.EngineDir
		},
		MatchAssets: func(reg core.Registry, checks core.EngineCheckOverview) (ma core.ModelAsset, ea core.EngineAsset) {
			for _, m := range reg.Models {
				if m.Format == "gguf" && m.Available && (evalPath(m.Path) == canonChosen || m.Path == staged.ChosenModelPath) {
					ma = m
				}
			}
			for _, e := range reg.Engines {
				if e.Family == "llama-cpp" && (evalPath(e.Path) == canonBin || e.Path == staged.EngineBin) && checks.Engines[e.Name].State == core.EngineCheckEligible {
					ea = e
				}
			}
			return
		},
		CheckAssets: func(t *testing.T, _ *core.Service, m core.ModelAsset, e core.EngineAsset) {
			require(t, strings.EqualFold(m.Architecture, "qwen35") && m.ContextLength != nil && *m.ContextLength >= 16384, "unexpected Bonsai GGUF: %+v", m)
			require(t, e.Distribution == "PrismML" && e.Managed, "expected managed PrismML engine: %+v", e)
		},
		RunBenchmark: func(t *testing.T, ctx context.Context, svc *core.Service, env *Env, model core.ModelAsset, _ core.EngineAsset) {
			preflightDir, candDir, boundDir := filepath.Join(env.Workspace, "preflight", "device-bonsai"), filepath.Join(env.Workspace, "candidates", "zh-svg-pelican-1"), filepath.Join(env.Workspace, "bound", "zh-svg-pelican-1")
			devRes, devErr := svc.WizardExecute(ctx, core.WizardRequest{ModelName: model.Name, Command: commandOf([]string{"device-check", "--json", "--out", preflightDir})})
			require(t, devErr == nil && devRes.ExitCode == 0, "device-check failed: err=%+v res=%+v", devErr, devRes)
			args := []string{"config", "create", "--workspace", env.Workspace, "--bundle", "zh-svg-pelican", "--engine", staged.EngineBin, "--preflight", filepath.Join(preflightDir, "device-preflight.json"), "--out", candDir}
			if staged.ChosenSourceJSON != "" {
				args = append(args, "--model-source", staged.ChosenSourceJSON)
			}
			runWizard(t, svc, ctx, commandOf(args))
			candToml := filepath.Join(candDir, "candidate.toml")
			_, apiErr := svc.StartEngine(candToml)
			mustAPI(t, apiErr, "StartEngine(%s)", candToml)
			waitEngineState(t, svc, "running", 3*time.Minute)
			benchEng := svc.Engine()
			runWizard(t, svc, ctx, commandOf([]string{"config", "bind", "--candidate", candToml, "--pid", strconv.FormatInt(benchEng.Pid, 10), "--endpoint", benchEng.Endpoint, "--out", boundDir}))
			allowSingle := true
			tasks, apiErr := svc.StartRuns(core.StartRunsRequest{ConfigPaths: []string{filepath.Join(boundDir, "config.toml")}, AllowSingleBundle: &allowSingle})
			require(t, apiErr == nil && len(tasks) == 1, "StartRuns failed: tasks=%+v err=%+v", tasks, apiErr)
		},
	})
}

func TestPolystrataRealLifecycle(t *testing.T) {
	var staged stagedPolystrata
	runRealEngineLifecycle(t, realLifecycleSpec{
		Name: "PolyStrata", EnvFlag: "INFERYARD_POLYSTRATA_E2E", SkipMsg: "skipping real-machine PolyStrata E2E (set INFERYARD_POLYSTRATA_E2E=1 to run)",
		StartTimeout: 5 * time.Minute, BenchmarkTimeout: 25 * time.Minute, Family: "polystrata",
		BudgetContexts: []int64{8192, 32768}, StandaloneCtx: 8192, MinMeasuredGB: 1.0, ModelDeleteScope: "polystrata_model", EngineDeleteScope: "polystrata_engine",
		CheckHealth: func(body string) bool {
			return strings.Contains(body, `"loaded":true`) || strings.Contains(body, `"loaded": true`)
		},
		PreService: func(t *testing.T, env *Env) {
			writeJSONFile(t, env.Settings, map[string]any{"engine_installations": []string{filepath.Join(filepath.Dir(env.Settings), "stale-polystrata", "installation.json")}})
		},
		Stage: func(t *testing.T, ctx context.Context, svc *core.Service, env *Env, _ string) string {
			runPythonStager(t, "polystrata_stage.py", env.Workspace, "", &staged)
			_, apiErr := svc.RegisterEngineInstallation(ctx, staged.InstPath)
			mustAPI(t, apiErr, "RegisterEngineInstallation(%s)", staged.InstPath)
			return staged.WorkDir
		},
		MatchAssets: func(reg core.Registry, checks core.EngineCheckOverview) (ma core.ModelAsset, ea core.EngineAsset) {
			for _, m := range reg.Models {
				if m.Format == "strata_pack" && m.Available {
					ma = m
				}
			}
			for _, e := range reg.Engines {
				if e.Family == "polystrata" && e.Kind == "local_installation" && checks.Engines[e.Name].State == core.EngineCheckEligible {
					ea = e
				}
			}
			return
		},
		CheckAssets: func(t *testing.T, svc *core.Service, _ core.ModelAsset, _ core.EngineAsset) {
			for _, m := range svc.Registry().Models {
				require(t, m.Format != "gguf", "raw GGUF shard leaked into Registry: %+v", m)
			}
		},
		RunBenchmark: func(t *testing.T, ctx context.Context, svc *core.Service, _ *Env, model core.ModelAsset, engine core.EngineAsset) {
			updateSettings(t, svc, map[string]any{"reasoning_mode": core.ReasoningModeOn})
			cands, apiErr := svc.PrepareLocalCandidates(ctx, core.LocalCandidateRequest{ModelName: model.Name, EngineName: engine.Name, Bundles: []string{"zh-svg-pelican"}})
			mustAPI(t, apiErr, "PrepareLocalCandidates")
			tasks, apiErr := svc.StartCandidateRuns(core.CandidateRunsRequest{Candidates: cands, AllowSingleBundle: true})
			require(t, apiErr == nil && len(tasks) == 1, "StartCandidateRuns failed: tasks=%+v err=%+v", tasks, apiErr)
		},
		PostDeleteMod: func(t *testing.T, model core.ModelAsset) {
			for _, covered := range model.CoveredPaths {
				if rel, err := filepath.Rel(staged.DataDir, covered); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					_, statErr := os.Stat(covered)
					require(t, os.IsNotExist(statErr), "expected covered PolyStrata weight removed at %s", covered)
				}
			}
		},
	})
}
