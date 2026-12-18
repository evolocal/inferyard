package e2e

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/store"
	"inferyard/studio/internal/core"
)

type realLifecycleSpec struct {
	Name                string
	EnvFlag             string
	SkipMsg             string
	IsolateHome         bool
	StartTimeout        time.Duration
	BenchmarkTimeout    time.Duration
	Family              string
	BudgetContexts      []int64
	StandaloneCtx       int64
	MinMeasuredGB       float64
	CheckHealth         func(body string) bool
	ModelDeleteScope    string
	EngineDeleteScope   string
	CheckEngineBytesPos bool

	PreService    func(t *testing.T, env *Env)
	Stage         func(t *testing.T, ctx context.Context, svc *core.Service, env *Env, realHome string) (cleanupEngineDir string)
	MatchAssets   func(reg core.Registry, checks core.EngineCheckOverview) (core.ModelAsset, core.EngineAsset)
	CheckAssets   func(t *testing.T, svc *core.Service, model core.ModelAsset, engine core.EngineAsset)
	RunBenchmark  func(t *testing.T, ctx context.Context, svc *core.Service, env *Env, model core.ModelAsset, engine core.EngineAsset)
	PostDeleteMod func(t *testing.T, model core.ModelAsset)
}

func runRealEngineLifecycle(t *testing.T, spec realLifecycleSpec) {
	if os.Getenv(spec.EnvFlag) != "1" {
		t.Skip(spec.SkipMsg)
	}
	var realHome string
	if spec.IsolateHome {
		var err error
		realHome, err = os.UserHomeDir()
		if err != nil || strings.TrimSpace(realHome) == "" {
			t.Fatalf("resolve real HOME: %v", err)
		}
		isolatedHome := filepath.Join(t.TempDir(), "home")
		if err := os.MkdirAll(isolatedHome, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", isolatedHome)
	}

	env := NewEnv(t, "")
	env.Options.EngineStartTimeout = spec.StartTimeout
	if spec.PreService != nil {
		spec.PreService(t, env)
	}
	ctx := context.Background()
	service := newTestService(t, env, 45*time.Second, false)
	runWizard(t, service, ctx, "inferyard init --out "+quote(env.Workspace))

	engineRootDir := spec.Stage(t, ctx, service, env, realHome)
	_ = service.RefreshAssets()
	_ = service.RefreshDevice()
	service.VerifyEngines()

	waitUntil(t, 45*time.Second, 150*time.Millisecond, "device snapshot was not populated", func() bool {
		dev := service.Device()
		return !dev.Refreshing && len(dev.Snapshot) > 0
	})

	var modelAsset core.ModelAsset
	var engineAsset core.EngineAsset
	waitUntil(t, 60*time.Second, 200*time.Millisecond, spec.Name+" model/engine did not reach eligible state", func() bool {
		modelAsset, engineAsset = spec.MatchAssets(service.Registry(), service.EngineChecks())
		if modelAsset.Name != "" && engineAsset.Name != "" {
			return true
		}
		service.VerifyEngines()
		return false
	})
	if !modelAsset.Deletable || !engineAsset.Deletable {
		t.Fatalf("staged workspace %s assets must be deletable: model=%+v engine=%+v", spec.Name, modelAsset, engineAsset)
	}
	if spec.CheckAssets != nil {
		spec.CheckAssets(t, service, modelAsset, engineAsset)
	}

	for _, checkCtx := range spec.BudgetContexts {
		budget := service.CheckServiceMemoryBudget(modelAsset.Name, engineAsset.Name, checkCtx)
		t.Logf("memory budget (ctx=%d): %+v", checkCtx, budget)
		if !budget.Known || !budget.Enough {
			t.Fatalf("CheckServiceMemoryBudget(ctx=%d) rejected local %s model: %+v", checkCtx, spec.Name, budget)
		}
	}

	gpuLayers, threads := -1, 4
	started, apiErr := service.StartStandalone(ctx, core.StandaloneStartRequest{
		Model: modelAsset.Name, Engine: engineAsset.Name, ContextSize: spec.StandaloneCtx,
		GPULayers: &gpuLayers, Threads: &threads,
	})
	if apiErr != nil {
		t.Fatalf("StartStandalone #1 failed: %+v", apiErr)
	}
	waitEngineRunning(t, service, spec.StartTimeout)
	running := service.Engine()
	if running.Family != spec.Family || running.Origin != core.EngineOriginStandalone || running.ServedModel == "" {
		t.Fatalf("unexpected running %s standalone state: %+v", spec.Name, running)
	}

	statusCode, healthBody := httpGetBody(t, running.Endpoint+"/health")
	if statusCode != http.StatusOK || !spec.CheckHealth(string(healthBody)) {
		t.Fatalf("unexpected /health: status=%d body=%s", statusCode, string(healthBody))
	}
	probeRes := service.TestServiceEndpoint(ctx, running.Endpoint+"/v1", running.ServedModel)
	t.Logf("TestServiceEndpoint result: %+v", probeRes)
	if !probeRes.OK || probeRes.StatusCode != http.StatusOK || strings.TrimSpace(probeRes.Reply) == "" {
		logs, _ := service.ServiceLogTail(running.ServiceID, 40)
		t.Fatalf("TestServiceEndpoint failed or returned empty reply: %+v\nservice logs:\n%s", probeRes, strings.Join(logs, "\n"))
	}

	var measuredGB float64
	waitUntil(t, 12*time.Second, 250*time.Millisecond, "live RuntimeMemoryGB below minimum", func() bool {
		if st, ok := service.ManagedService(started.ServiceID); ok && st.RuntimeMemoryGB != nil {
			measuredGB = *st.RuntimeMemoryGB
			return measuredGB >= spec.MinMeasuredGB
		}
		return false
	})

	checkOwnerInDB := func(wantPresent bool) {
		t.Helper()
		wdb, err := store.OpenWorkspaceDB(env.Workspace, store.OpenOptions{RootDir: env.Workspace, AllowDeleteFallback: true})
		if err != nil {
			t.Fatalf("OpenWorkspaceDB: %v", err)
		}
		defer func() { _ = wdb.Close() }()
		_, found, err := wdb.GetServiceOwner(ctx, started.ServiceID)
		if err != nil {
			t.Fatalf("GetServiceOwner(%s): %v", started.ServiceID, err)
		}
		if wantPresent && !found {
			t.Fatalf("expected standalone owner row %s in workspace.db", started.ServiceID)
		}
		if !wantPresent && found {
			t.Fatalf("expected standalone owner row %s removed from workspace.db after stop", started.ServiceID)
		}
	}
	checkOwnerInDB(true)
	stopStandalone := func(n int) {
		if _, stopErr := service.StopManagedService(started.ServiceID); stopErr != nil {
			t.Fatalf("StopManagedService #%d failed: %+v", n, stopErr)
		}
		waitManagedServiceStopped(t, service, started.ServiceID, 45*time.Second)
	}
	stopStandalone(1)
	checkOwnerInDB(false)

	planMark := markCachedServePlan(t, env.Workspace)
	if _, apiErr := service.StartStandalone(ctx, core.StandaloneStartRequest{
		Model: modelAsset.Name, Engine: engineAsset.Name, ContextSize: spec.StandaloneCtx,
	}); apiErr != nil {
		t.Fatalf("StartStandalone #2 (cached plan) failed: %+v", apiErr)
	}
	waitEngineRunning(t, service, spec.StartTimeout)
	assertServePlanReused(t, env.Workspace, planMark)
	stopStandalone(2)

	lanPort := freePortInt(t)
	if _, apiErr := service.StartStandalone(ctx, core.StandaloneStartRequest{
		Model: modelAsset.Name, Engine: engineAsset.Name, ContextSize: spec.StandaloneCtx,
		Port: lanPort, LANAccess: true,
	}); apiErr != nil {
		t.Fatalf("StartStandalone #3 (LAN + custom port) failed: %+v", apiErr)
	}
	waitEngineRunning(t, service, spec.StartTimeout)
	lanRunning := service.Engine()
	if !lanRunning.LANAccess || lanRunning.Port != lanPort {
		t.Fatalf("expected LANAccess=true port=%d, got %+v", lanPort, lanRunning)
	}
	if lanProbe := service.TestServiceEndpoint(ctx, lanRunning.Endpoint+"/v1", lanRunning.ServedModel); !lanProbe.OK {
		t.Fatalf("LAN TestServiceEndpoint failed: %+v", lanProbe)
	}
	stopStandalone(3)

	spec.RunBenchmark(t, ctx, service, env, modelAsset, engineAsset)
	waitTasksTerminal(t, service, spec.BenchmarkTimeout)
	doneTasks := service.RunTasks()
	doneTask := doneTasks[len(doneTasks)-1]
	if doneTask.RunPath == nil || doneTask.Exit == nil || doneTask.Exit.Completeness == nil || *doneTask.Exit.Completeness != "complete" {
		t.Fatalf("unexpected benchmark task completion: %+v", doneTask)
	}
	if _, stopErr := service.StopEngine(); stopErr != nil {
		t.Fatalf("StopEngine after benchmark failed: %+v", stopErr)
	}
	waitEngineStopped(t, service, 45*time.Second)

	report, apiErr := service.CreateReport(core.CreateReportRequest{RunPaths: []string{*doneTask.RunPath}})
	if apiErr != nil {
		t.Fatalf("CreateReport failed: %+v", apiErr)
	}
	if idx, idxErr := service.ReportIndex(report.ReportId); idxErr != nil || idx == nil || len(idx.Runs) != 1 {
		t.Fatalf("ReportIndex(%s) failed: idx=%+v err=%+v", report.ReportId, idx, idxErr)
	}
	assertReportExists(t, env.Workspace)

	deleteChecked := func(kind, name, wantScope string, checkPosBytes bool) core.AssetDeleteInfo {
		info, dErr := service.InspectDeleteAsset(kind, name)
		if dErr != nil {
			t.Fatalf("InspectDeleteAsset(%s) failed: %+v", kind, dErr)
		}
		if info.Scope != wantScope || (checkPosBytes && (info.ReclaimableBytes == nil || *info.ReclaimableBytes <= 0)) {
			t.Fatalf("unexpected %s delete inspection: %+v", kind, info)
		}
		if dErr := service.DeleteManagedAssetVerified(kind, name, info.TargetPath, info.Fingerprint); dErr != nil {
			t.Fatalf("DeleteManagedAssetVerified(%s) failed: %+v", kind, dErr)
		}
		return info
	}
	modDel := deleteChecked("model", modelAsset.Name, spec.ModelDeleteScope, true)
	if _, err := os.Stat(modDel.TargetPath); !os.IsNotExist(err) {
		t.Fatalf("expected staged %s model removed at %s, stat err=%v", spec.Name, modDel.TargetPath, err)
	}
	if spec.PostDeleteMod != nil {
		spec.PostDeleteMod(t, modelAsset)
	}
	deleteChecked("engine", engineAsset.Name, spec.EngineDeleteScope, spec.CheckEngineBytesPos)
	if _, err := os.Stat(engineRootDir); !os.IsNotExist(err) {
		t.Fatalf("expected staged %s engine dir removed at %s, stat err=%v", spec.Name, engineRootDir, err)
	}
}
