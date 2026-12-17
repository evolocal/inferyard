package pages

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/preparation"
	"inferyard/studio/internal/core"
)

func setupMLXFormalLaunchFixture(t *testing.T) (modelDir, instPath, stateDir string, installation map[string]any) {
	t.Helper()
	tmp := t.TempDir()
	modelDir = filepath.Join(tmp, "qwen3-mlx")
	cfgBytes, err := json.Marshal(map[string]any{
		"model_type":              "qwen3",
		"max_position_embeddings": 131072,
		"quantization":            map[string]any{"bits": 4, "group_size": 64},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(modelDir, "config.json"), cfgBytes)
	writeTestFile(t, filepath.Join(modelDir, "model.safetensors"), []byte("weights"))

	pyPath := filepath.Join(tmp, "venv", "bin", "python")
	writeTestFile(t, pyPath, []byte("#!/bin/sh\nexit 0\n"))
	if err := os.Chmod(pyPath, 0o755); err != nil {
		t.Fatal(err)
	}
	instDir := filepath.Join(tmp, "mlx-inst")
	installation = map[string]any{
		"schema_version":    3,
		"definition":        "local-engine-installation.v1",
		"family":            "mlx-lm",
		"executable":        pyPath,
		"working_directory": instDir,
		"runtime_roots":     []string{instDir},
		"environment":       map[string]string{},
	}
	instBytes, err := json.Marshal(installation)
	if err != nil {
		t.Fatal(err)
	}
	instPath = filepath.Join(instDir, "installation.json")
	writeTestFile(t, instPath, instBytes)
	stateDir = filepath.Join(tmp, "state")
	return modelDir, instPath, stateDir, installation
}

func assertFormalMLXLaunchArgv(t *testing.T, label string, argv []string, wantCtx string, wantExtra ...string) {
	t.Helper()
	scriptPath, ok := preparation.FormalMLXScriptPath(argv)
	if !ok || !preparation.IsFormalMLXArgv(argv) {
		t.Fatalf("%s: expected formal mlx_server.py argv, got %v", label, argv)
	}
	if info, err := os.Stat(scriptPath); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("%s: materialized mlx_server.py missing at %q: %v", label, scriptPath, err)
	}
	if slices.Contains(argv, "mlx_lm.server") || slices.Contains(argv, "-m") {
		t.Fatalf("%s: formal launch must not use -m / mlx_lm.server: %v", label, argv)
	}
	if slices.Contains(argv, "--max-tokens") {
		t.Fatalf("%s: formal launch must strip --max-tokens: %v", label, argv)
	}
	for _, tok := range append([]string{"--max-model-len", wantCtx}, wantExtra...) {
		if !slices.Contains(argv, tok) {
			t.Fatalf("%s: expected %q in formal argv %v", label, tok, argv)
		}
	}
}

func prepareMLXPlanFromRequest(t *testing.T, req core.StandaloneStartRequest, modelDir, instPath, stateDir string, port int) []string {
	t.Helper()
	plan, err := preparation.PrepareServePlan(context.Background(), preparation.ServePrepareOptions{
		ModelPath:        modelDir,
		ContextSize:      int(req.ContextSize),
		Port:             &port,
		OutDir:           t.TempDir(),
		InstallationPath: instPath,
		System:           "Darwin",
		StateDir:         stateDir,
		Formal:           req.Formal,
		ExtraArgs:        req.ExtraArgs,
	})
	if err != nil {
		t.Fatalf("PrepareServePlan(formal=%v, extra=%v): %v", req.Formal, req.ExtraArgs, err)
	}
	return plan["argv"].([]string)
}

func TestSweepMLXServicePresetFormalRoundTripAndLaunchSpec(t *testing.T) {
	const (
		mlxEngine   = "mlx-lm · Metal"
		omlxEngine  = "oMLX · 0.8.5"
		llamaEngine = "llama.cpp · Metal"
		mlxModel    = "Qwen3-4B-MLX"
	)
	modelDir, instPath, stateDir, installation := setupMLXFormalLaunchFixture(t)
	wsDir := t.TempDir()
	svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &wsDir})

	mlxAsset := core.ModelAsset{
		Name: mlxModel, Format: "directory", QuantFormat: "mlx", Available: true,
		SizeBytes: ptr(int64(3 << 30)), ContextLength: ptr(int64(131072)), Path: modelDir,
	}
	s := newRegistryState("services",
		[]core.EngineAsset{
			{Name: mlxEngine, Family: "mlx-lm", Kind: "local_installation", Backend: "metal", Path: instPath},
			{Name: omlxEngine, Family: "omlx", Kind: "local_installation", Backend: "metal", Path: "/engines/omlx/installation.json"},
			{Name: llamaEngine, Family: "llama-cpp", Path: "/engines/llama-server"},
		},
		[]core.ModelAsset{mlxAsset},
	)
	s.ctx, s.service = t.Context(), svc

	// 1. Build MLX sweep item with --max-tokens in base extra args and mlx_kv_bits=8 axis.
	planItems, apiErr := core.BuildSweepItems("mlx-lm", core.StandaloneStartRequest{
		Model: mlxModel, Engine: mlxEngine, ContextSize: 8192,
		ExtraArgs: []string{"--max-tokens", "4096"},
	}, []core.SweepAxis{{Field: core.RunParamMLXKVBits, Values: []string{"8"}}}, mlxAsset.ContextLength)
	if apiErr != nil || len(planItems) != 1 || !planItems[0].Request.Formal {
		t.Fatalf("BuildSweepItems mlx-lm = %+v err=%v", planItems, apiErr)
	}

	it := core.SweepItem{SweepPlanItem: planItems[0]}
	it.Status = core.SweepItemDone
	rec := core.SweepRecord{ID: "sweep-mlx-formal", NodeID: core.LocalNodeID, Family: "mlx-lm", Items: []core.SweepItem{it}}

	// 2. Save as ServicePreset -> persists Formal=true with clean ExtraArgs (--max-tokens stripped, --kv-bits 8 kept).
	preset, valErr := buildSweepServicePreset(rec, it, "best-mlx")
	if valErr != "" {
		t.Fatalf("buildSweepServicePreset failed: %q", valErr)
	}
	if !preset.Formal || !slices.Equal(preset.ExtraArgs, []string{"--kv-bits", "8"}) {
		t.Fatalf("unexpected built preset: %+v", preset)
	}
	if err := svc.SaveNodeServicePresetChecked(core.LocalNodeID, preset, false); err != nil {
		t.Fatalf("SaveNodeServicePresetChecked: %v", err)
	}
	reloadedList := svc.RecentServices()
	if len(reloadedList) != 1 || !reloadedList[0].Formal || !slices.Equal(reloadedList[0].ExtraArgs, []string{"--kv-bits", "8"}) {
		t.Fatalf("reloaded preset lost formal or args: %+v", reloadedList)
	}
	reloaded := reloadedList[0]
	s.recentServices = reloadedList

	// 3. Path A: Params drawer round-trip -> PrepareServePlan & BuildLocalLaunchSpec.
	s.openServiceParamsDrawerForPreset(reloaded)
	if !s.serviceParams.formal || s.serviceParams.mlxMaxTokens != "" {
		t.Fatalf("drawer state lost formal or kept max_tokens: formal=%v maxTokens=%q", s.serviceParams.formal, s.serviceParams.mlxMaxTokens)
	}
	reqA, errMsg := s.parseServiceParamsRequest(mlxAsset, true)
	if errMsg != "" || !reqA.Formal || reqA.ContextSize != 8192 || !slices.Equal(reqA.ExtraArgs, []string{"--kv-bits", "8"}) {
		t.Fatalf("Path A parseServiceParamsRequest = (%+v, %q)", reqA, errMsg)
	}
	previewA := s.buildServiceParamsCommandPreview(mlxAsset, true, reqA)
	if !strings.Contains(previewA, "mlx_server.py") || !strings.Contains(previewA, "--max-model-len 8192") || !strings.Contains(previewA, "--kv-bits 8") ||
		strings.Contains(previewA, "mlx_lm.server") || strings.Contains(previewA, "--max-tokens") {
		t.Fatalf("Path A command preview unexpected: %q", previewA)
	}
	assertFormalMLXLaunchArgv(t, "PathA PrepareServePlan", prepareMLXPlanFromRequest(t, reqA, modelDir, instPath, stateDir, 48950), "8192", "--kv-bits", "8")

	specA, err := preparation.BuildLocalLaunchSpec(preparation.LocalLaunchOptions{
		Installation: installation, ModelPath: modelDir, ServedModel: mlxModel,
		ContextSize: int(reqA.ContextSize), Port: 48951, Standalone: !reqA.Formal, System: "Darwin", StateDir: stateDir,
	})
	if err != nil {
		t.Fatalf("Path A BuildLocalLaunchSpec: %v", err)
	}
	specArgv := preparation.MergeExtraServiceFlags("mlx-lm", specA.Argv, reqA.ExtraArgs)
	assertFormalMLXLaunchArgv(t, "PathA BuildLocalLaunchSpec", specArgv, "8192", "--kv-bits", "8")

	// Saving again from the drawer preserves Formal=true.
	if !s.saveServicePresetWithName(reqA, "best-mlx-drawer") {
		t.Fatalf("saveServicePresetWithName failed: %q", s.serviceParams.saveError)
	}
	if !slices.ContainsFunc(svc.RecentServices(), func(p core.ServicePreset) bool { return p.PresetName == "best-mlx-drawer" && p.Formal }) {
		t.Fatalf("drawer re-saved preset lost Formal=true: %+v", svc.RecentServices())
	}

	// 4. Path B1: Recent services direct start preserves Formal=true and dispatches formal request.
	reqDirect := s.startRequestFromPreset(reloaded)
	if !reqDirect.Formal || reqDirect.ContextSize != 8192 || !slices.Equal(reqDirect.ExtraArgs, []string{"--kv-bits", "8"}) {
		t.Fatalf("Path B1 startRequestFromPreset = %+v", reqDirect)
	}
	assertFormalMLXLaunchArgv(t, "PathB1 PrepareServePlan", prepareMLXPlanFromRequest(t, reqDirect, modelDir, instPath, stateDir, 48952), "8192", "--kv-bits", "8")

	capturedCh := make(chan core.StandaloneStartRequest, 1)
	s.nodes.activeID = "remote-mac"
	s.nodes.snapshots = []core.NodeSnapshot{{
		Record: core.NodeRecord{NodeID: "remote-mac", DisplayName: "Remote Mac"},
		Online: true,
	}}
	drain := withWindowUpdates(s, 4)
	s.nodes.startTargetServiceFn = func(_ context.Context, _ string, req core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
		capturedCh <- req
		return core.EngineState{ServiceID: "svc-1", State: "running"}, nil
	}
	s.startFromPresetWithRestart(reloaded, "")
	var capturedRemote core.StandaloneStartRequest
	select {
	case capturedRemote = <-capturedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for startFromPresetWithRestart dispatch")
	}
	drain(t, 1)
	if !capturedRemote.Formal || capturedRemote.ContextSize != 8192 || !slices.Equal(capturedRemote.ExtraArgs, []string{"--kv-bits", "8"}) {
		t.Fatalf("Path B1 startFromPresetWithRestart dispatched = %+v", capturedRemote)
	}
	s.nodes.activeID, s.nodes.snapshots, s.nodes.startTargetServiceFn = "", nil, nil

	// 5. Path B2: Recommendation card "Run with this config" preserves Formal=true and strips --max-tokens.
	s.openServiceParamsFromSweepItem(rec, it)
	if !s.serviceParams.open || !s.serviceParams.formal || s.serviceParams.mlxMaxTokens != "" {
		t.Fatalf("Path B2 drawer state unexpected: open=%v formal=%v maxTokens=%q", s.serviceParams.open, s.serviceParams.formal, s.serviceParams.mlxMaxTokens)
	}
	reqCard, errMsg := s.parseServiceParamsRequest(mlxAsset, true)
	if errMsg != "" || !reqCard.Formal || reqCard.ContextSize != 8192 || !slices.Equal(reqCard.ExtraArgs, []string{"--kv-bits", "8"}) {
		t.Fatalf("Path B2 parseServiceParamsRequest = (%+v, %q)", reqCard, errMsg)
	}
	assertFormalMLXLaunchArgv(t, "PathB2 PrepareServePlan", prepareMLXPlanFromRequest(t, reqCard, modelDir, instPath, stateDir, 48953), "8192", "--kv-bits", "8")

	// 6. Negative & isolation checks: standalone mlx-lm preset keeps Formal=false and launches mlx_lm.server.
	stdPreset := core.ServicePreset{
		Model: mlxModel, Engine: mlxEngine, ContextSize: 8192,
		ExtraArgs: []string{"--max-tokens", "4096"}, Formal: false,
	}
	s.openServiceParamsDrawerForPreset(stdPreset)
	if s.serviceParams.formal || s.serviceParams.mlxMaxTokens != "4096" {
		t.Fatalf("standalone preset drawer state unexpected: formal=%v maxTokens=%q", s.serviceParams.formal, s.serviceParams.mlxMaxTokens)
	}
	reqStd, errMsg := s.parseServiceParamsRequest(mlxAsset, true)
	if errMsg != "" || reqStd.Formal || !slices.Equal(reqStd.ExtraArgs, []string{"--max-tokens", "4096"}) {
		t.Fatalf("standalone parseServiceParamsRequest = (%+v, %q)", reqStd, errMsg)
	}
	stdArgv := prepareMLXPlanFromRequest(t, reqStd, modelDir, instPath, stateDir, 48954)
	if preparation.IsFormalMLXArgv(stdArgv) || !slices.Contains(stdArgv, "mlx_lm.server") {
		t.Fatalf("standalone mlx-lm preset must launch mlx_lm.server, got %v", stdArgv)
	}

	// Resetting to defaults or switching to a non-mlx-lm engine clears formal.
	s.openServiceParamsDrawerForPreset(reloaded)
	s.resetServiceParamsToDefault()
	if s.serviceParams.formal {
		t.Fatal("resetServiceParamsToDefault must clear formal")
	}

	s.openServiceParamsDrawerForPreset(reloaded)
	s.serviceParams.engine = omlxEngine
	reqOMLX, errMsg := s.parseServiceParamsRequest(mlxAsset, true)
	if errMsg != "" || reqOMLX.Formal {
		t.Fatalf("switching to omlx must clear Formal, got (%+v, %q)", reqOMLX, errMsg)
	}
	s.applyPresetForSelection(mlxModel, omlxEngine)
	if s.serviceParams.formal {
		t.Fatal("applyPresetForSelection for omlx must clear formal")
	}

	// Running formal service drawer keeps Formal=true; standalone service keeps Formal=false.
	formalState := core.EngineState{
		ServiceID: "svc-formal", Family: "mlx-lm", ModelName: mlxModel, EngineName: mlxEngine,
		ContextSize: 8192, ExtraArgs: []string{"--kv-bits", "8"},
		Command: []string{"/venv/bin/python", "/tmp/mlx_server.py", "--model", modelDir},
	}
	stdState := core.EngineState{
		ServiceID: "svc-std", Family: "mlx-lm", ModelName: mlxModel, EngineName: mlxEngine,
		ContextSize: 8192, ExtraArgs: []string{"--kv-bits", "8"},
		Command: []string{"/venv/bin/python", "-m", "mlx_lm.server", "--model", modelDir},
	}
	if !presetMatchesServiceState(reloaded, formalState, 0) || presetMatchesServiceState(reloaded, stdState, 0) {
		t.Fatal("presetMatchesServiceState must distinguish formal vs standalone mlx-lm services")
	}
	s.openServiceParamsDrawerForService(formalState)
	if !s.serviceParams.formal {
		t.Fatal("openServiceParamsDrawerForService must preserve formal for running mlx_server.py")
	}
	s.openServiceParamsDrawerForService(stdState)
	if s.serviceParams.formal {
		t.Fatal("openServiceParamsDrawerForService must keep formal=false for running mlx_lm.server")
	}
}
