package pages

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func findTestPython(t *testing.T) string {
	t.Helper()
	candidates := []string{"python3", "python"}
	if runtime.GOOS == "windows" {
		candidates = []string{"python", "python3"}
	}
	for _, name := range candidates {
		p, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		out, err := exec.Command(p, "-c", "import sys; print(sys.executable)").Output()
		if err != nil {
			continue
		}
		exe := strings.TrimSpace(string(out))
		if exe == "" {
			continue
		}
		if st, err := os.Stat(exe); err == nil && st.Mode().IsRegular() && filepath.IsAbs(exe) {
			if _, err := exec.LookPath(exe); err == nil {
				return exe
			}
		}
	}
	t.Skip("real python interpreter not available")
	return ""
}

func TestRunningLocalFormalMLXDrawerSavePreservesFormal(t *testing.T) {
	const mlxModel = "Qwen3-4B-MLX-4bit"
	engBin := findTestPython(t)
	wsDir := t.TempDir()
	modelDir := filepath.Join(wsDir, "models", mlxModel)
	writeTestFile(t, filepath.Join(modelDir, "config.json"), []byte(`{"model_type":"qwen3","max_position_embeddings":32768,"quantization":{"bits":4,"group_size":64}}`))
	writeTestFile(t, filepath.Join(modelDir, "model.safetensors"), []byte("weights"))

	// Cross-platform formal mlx_server.py fixture answering /health so StartStandalone reaches "running".
	instDir := filepath.Join(wsDir, "engines", "mlx-lm")
	instPath := filepath.Join(instDir, "installation.json")
	instBytes, err := json.Marshal(map[string]any{
		"schema_version":    3,
		"definition":        "local-engine-installation.v1",
		"family":            "mlx-lm",
		"executable":        engBin,
		"working_directory": instDir,
		"runtime_roots":     []string{instDir, filepath.Dir(engBin)},
		"environment":       map[string]string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, instPath, instBytes)
	formalScript := filepath.Join(wsDir, "mlx_server.py")
	fakeServer := "import http.server, sys\nport = int(sys.argv[sys.argv.index('--port') + 1])\nclass H(http.server.BaseHTTPRequestHandler):\n    def do_GET(self):\n        self.send_response(200); self.end_headers(); self.wfile.write(b'{\"status\":\"ok\"}')\n    def log_message(self, *a): pass\nhttp.server.HTTPServer(('127.0.0.1', port), H).serve_forever()\n"
	writeTestFile(t, formalScript, []byte(fakeServer))

	sizeBytes := int64(2 << 30)
	ctxLen := int64(32768)
	scanDoc := inferyard.AssetScan{
		Definition: inferyard.AssetScanDefinition,
		Models: []inferyard.ScannedModel{{
			Path: modelDir, Name: mlxModel, Format: "directory", QuantFormat: "mlx",
			SizeBytes: &sizeBytes, ContextLength: &ctxLen, Available: true,
		}},
		Engines: []inferyard.ScannedEngine{{
			Path: instPath, Family: "mlx-lm", Backend: "metal",
			ModifiedNs: time.Now().UnixNano(),
		}},
	}
	rawScan, err := json.Marshal(scanDoc)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(rawScan))
	dec.UseNumber()
	var scanDetails map[string]any
	if err := dec.Decode(&scanDetails); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(core.SetTestScanAssets(func(_ context.Context, _ platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		return &platforms.AssetScanExecution{
			ExitCode: 0, Status: "scanned", Completeness: "complete",
			Details: scanDetails,
		}, nil
	}))
	t.Cleanup(core.SetTestPrepareServePlan(func(_ context.Context, opts preparation.ServePrepareOptions) (preparation.ServePlan, error) {
		port := preparation.DefaultServePort
		if opts.Port != nil {
			port = *opts.Port
		}
		portArg := strconv.Itoa(port)
		plan := preparation.ServePlan{
			SchemaVersion: 3,
			Argv:          []string{engBin, formalScript, "--max-model-len", strconv.Itoa(opts.ContextSize), "--host", "127.0.0.1", "--port", portArg},
			Environment:   map[string]string{}, WorkingDirectory: instDir,
			Endpoint: "http://127.0.0.1:" + portArg, ModelPath: opts.ModelPath, ModelKind: "directory",
			ContextSize: int64(opts.ContextSize), Family: "mlx-lm", Adapter: "local_openai_v1", Local: true,
		}
		rawPlan, _ := json.Marshal(plan)
		planPath := filepath.Join(opts.OutDir, "serve-plan-formal.json")
		writeTestFile(t, planPath, rawPlan)
		plan.PlanPath = planPath
		return plan, nil
	}))
	t.Cleanup(core.SetTestHostAvailableMemoryBytes(func() (int64, bool) {
		return int64(32) << 30, true
	}))
	t.Cleanup(core.SetTestInspectDevice(func(_ context.Context, _ platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error) {
		return &platforms.DeviceCheckExecution{
			ExitCode: 0, Status: "inspected", Completeness: "complete", Limitations: []string{},
			Details: map[string]any{
				"kind": platforms.PreflightKind, "models": []any{}, "recommendation": map[string]any{}, "platform_capabilities": map[string]any{},
				"hardware": map[string]any{
					"os": "darwin", "arch": "arm64", "cpu_model": "Apple M4", "logical_cpus": 10, "apple_silicon": true,
					"memory_total_bytes": int64(32 << 30), "memory_available_bytes": int64(28 << 30),
				},
			},
		}, nil
	}))

	svc, _ := newTestService(t, core.UserSettings{
		WorkspaceRoot:       &wsDir,
		EngineInstallations: []string{instPath},
	})
	var reg core.Registry
	var modelAsset *core.ModelAsset
	var engAsset *core.EngineAsset
	scanDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(scanDeadline) {
		reg = svc.Registry()
		modelAsset, engAsset = nil, nil
		for i := range reg.Models {
			if reg.Models[i].Name == mlxModel {
				modelAsset = &reg.Models[i]
				break
			}
		}
		for i := range reg.Engines {
			if reg.Engines[i].Family == "mlx-lm" {
				engAsset = &reg.Engines[i]
				break
			}
		}
		if modelAsset != nil && engAsset != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if modelAsset == nil || engAsset == nil {
		t.Fatalf("expected scanned mlx model & engine, got models=%+v engines=%+v", reg.Models, reg.Engines)
	}
	modelName, engineName := modelAsset.Name, engAsset.Name

	initial := core.ServicePreset{
		PresetName: "best-mlx", Model: modelName, Engine: engineName,
		ContextSize: 8192, ExtraArgs: []string{"--kv-bits", "8"}, Formal: true,
	}
	if err := svc.SaveNodeServicePresetChecked(core.LocalNodeID, initial, false); err != nil {
		t.Fatalf("SaveNodeServicePresetChecked: %v", err)
	}
	started, apiErr := svc.StartStandalone(t.Context(), core.StandaloneStartRequest{
		PresetName: "best-mlx", Model: modelName, Engine: engineName,
		ContextSize: 8192, ExtraArgs: []string{"--kv-bits", "8"}, Formal: true,
	})
	if apiErr != nil {
		t.Fatalf("StartStandalone failed: %+v", apiErr)
	}
	t.Cleanup(func() {
		_ = svc.StopManagedServiceAndWait(context.Background(), started.ServiceID)
	})
	deadline := time.Now().Add(5 * time.Second)
	var liveSvc core.EngineState
	var found bool
	for time.Now().Before(deadline) {
		rt, _, rtErr := svc.ReadNodeRuntime(core.LocalNodeID)
		if rtErr == nil {
			for _, st := range rt.Services {
				if st.ServiceID == started.ServiceID && st.State == "running" {
					liveSvc, found = st, true
					break
				}
			}
		}
		if found {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !found {
		t.Fatalf("local service %q did not reach running state", started.ServiceID)
	}
	if !preparation.IsFormalMLXArgv(liveSvc.Command) {
		t.Fatalf("real local running snapshot missing formal Command: %+v", liveSvc.Command)
	}

	// Open running drawer from the REAL local runtime snapshot and click "Save only" preserving preset name.
	s := newRegistryState("services", reg.Engines, reg.Models)
	s.ctx, s.service, s.recentServices = t.Context(), svc, svc.RecentServices()
	s.openServiceParamsDrawerForService(liveSvc)
	if !s.serviceParams.formal {
		t.Fatalf("running drawer lost formal from real local snapshot (cmd=%v)", liveSvc.Command)
	}
	req, errMsg := s.parseServiceParamsRequest(*modelAsset, true)
	if errMsg != "" || !req.Formal {
		t.Fatalf("parseServiceParamsRequest from running drawer = (%+v, %q), want Formal=true", req, errMsg)
	}
	if !s.saveServicePresetWithName(req, "best-mlx") {
		t.Fatalf("saveServicePresetWithName failed: %q", s.serviceParams.saveError)
	}
	var saved *core.ServicePreset
	for _, p := range svc.NodeServicePresetsFor(core.LocalNodeID, modelName, engineName) {
		if p.PresetName == "best-mlx" {
			cp := p
			saved = &cp
		}
	}
	if saved == nil || !saved.Formal || !slices.Equal(saved.ExtraArgs, []string{"--kv-bits", "8"}) {
		t.Fatalf("preset Formal lost after running drawer save: %+v", saved)
	}
}
