package core

import (
	"context"
	"encoding/json"
	"errors"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestServicePresetRejectsPlaintextCredentials(t *testing.T) {
	var calls atomic.Int32
	s, _, model, engine := setupStandaloneTestService(t, true, &calls, nil)
	for _, extra := range [][]string{
		{"--api-key", "secret123"}, {"--api-key=secret123"}, {"--hf-token", "hf_123"}, {"--alias", "sk-live-secret"},
	} {
		err := s.SaveServicePreset(ServicePreset{Model: model, Engine: engine, ContextSize: 8192, ExtraArgs: extra})
		var apiErr *ApiError
		if !errors.As(err, &apiErr) || apiErr.Code != "engine_credentials_forbidden" {
			t.Fatalf("expected engine_credentials_forbidden for %v, got %v", extra, err)
		}
	}
	if got := s.RecentServices(); len(got) != 0 {
		t.Fatalf("expected no presets written when credentials rejected, got %+v", got)
	}
	if _, err := s.StartStandalone(context.Background(), StandaloneStartRequest{
		Model: model, Engine: engine, ContextSize: 8192, ExtraArgs: []string{"--api-key", "secret123"},
	}); err == nil || err.Code != "engine_credentials_forbidden" {
		t.Fatalf("expected StartStandalone engine_credentials_forbidden, got %+v", err)
	}
}

func TestLANAccessDefaultLoopbackAndExplicitWildcard(t *testing.T) {
	s, workspace, engine := setupMultiServiceTestEnv(t, map[string]int64{"model-local.gguf": 4, "model-lan.gguf": 4}, nil)
	if _, err := s.StartStandalone(context.Background(), StandaloneStartRequest{
		Model: "model-local.gguf", Engine: engine, ContextSize: 4096, ExtraArgs: []string{"--host", "0.0.0.0"},
	}); err == nil || err.Code != "engine_host_not_loopback" {
		t.Fatalf("expected engine_host_not_loopback when LANAccess=false, got %+v", err)
	}

	stLocal, apiErr := s.StartStandalone(context.Background(), StandaloneStartRequest{Model: "model-local.gguf", Engine: engine, ContextSize: 4096})
	mustAPI(t, apiErr)
	stLocal = waitManagedServiceState(t, s, stLocal.ServiceID, "running")
	if stLocal.LANAccess || !strings.HasPrefix(stLocal.Endpoint, "http://127.0.0.1:") {
		t.Fatalf("expected loopback endpoint for LANAccess=false, got %+v", stLocal)
	}

	stLAN, apiErr := s.StartStandalone(context.Background(), StandaloneStartRequest{Model: "model-lan.gguf", Engine: engine, ContextSize: 4096, LANAccess: true})
	mustAPI(t, apiErr)
	stLAN = waitManagedServiceState(t, s, stLAN.ServiceID, "running")
	if !stLAN.LANAccess || !strings.HasPrefix(stLAN.Endpoint, "http://0.0.0.0:") {
		t.Fatalf("expected 0.0.0.0 endpoint for LANAccess=true, got %+v", stLAN)
	}
	if presets := s.NodeServicePresetsFor(LocalNodeID, "model-lan.gguf", engine); len(presets) == 0 || !presets[0].LANAccess {
		t.Fatalf("expected LANAccess=true persisted in ServicePreset, got %+v", presets)
	}
	rawOwner, err := os.ReadFile(serviceOwnerPath(workspace, stLAN.ServiceID))
	must(t, err)
	var owner engineOwner
	if err := json.Unmarshal(rawOwner, &owner); err != nil || !owner.LANAccess {
		t.Fatalf("expected LANAccess=true in owner file, got %+v err=%v", owner, err)
	}

	tmpDir := t.TempDir()
	origCfg := filepath.Join(tmpDir, "template.json")
	mustWriteFile(t, origCfg, []byte(`{"host":"127.0.0.1","port":8080,"model_name":"demo"}`), 0o600)
	updated, lanErr := applyLANAccess(Startup{Family: "polystrata", Endpoint: "http://127.0.0.1:8080", Args: []string{"--config", origCfg}}, tmpDir, true)
	mustAPI(t, lanErr)
	if origBytes, _ := os.ReadFile(origCfg); !strings.Contains(string(origBytes), `"127.0.0.1"`) {
		t.Fatalf("original polystrata config was mutated: %s", string(origBytes))
	}
	lanCfgPath, _, _ := findConfigArg(updated.Args)
	if lanCfgPath == origCfg || lanCfgPath == "" {
		t.Fatalf("expected copied LAN config path, got %q", lanCfgPath)
	}
	if lanBytes, _ := os.ReadFile(lanCfgPath); !strings.Contains(string(lanBytes), `"0.0.0.0"`) {
		t.Fatalf("expected copied polystrata config host 0.0.0.0, got %s", string(lanBytes))
	}
}

func TestServicePresetFormalPersistenceAndStandaloneWriteback(t *testing.T) {
	var calls atomic.Int32
	s, ws, model, engine := setupStandaloneTestService(t, true, &calls, nil)

	// 1. Formal=true preset persists cleanly in studio.db, survives reload, and strips --max-tokens.
	must(t, s.SaveServicePreset(ServicePreset{
		PresetName: "best-mlx", Model: model, Engine: engine, ContextSize: 8192,
		ExtraArgs: []string{"--max-tokens", "4096", "--kv-bits", "8"}, Formal: true,
	}))
	mustExist(t, filepath.Join(filepath.Dir(s.settingsPath), StudioDBFileName))
	reloaded := s.NodeServicePresetsFor(LocalNodeID, model, engine)
	if len(reloaded) != 1 || !reloaded[0].Formal || !slices.Equal(reloaded[0].ExtraArgs, []string{"--kv-bits", "8"}) {
		t.Fatalf("unexpected reloaded formal preset: %+v", reloaded)
	}
	rawBytes, err := json.Marshal(reloaded[0])
	must(t, err)
	if !strings.Contains(string(rawBytes), `"formal":true`) {
		t.Fatalf("expected formal:true in marshaled preset JSON, got %s", string(rawBytes))
	}

	// 2. Non-formal preset persists with Formal=false and omits "formal" in JSON via omitempty.
	must(t, s.SaveServicePreset(ServicePreset{
		PresetName: "std-mlx", Model: model, Engine: engine, ContextSize: 8192,
		ExtraArgs: []string{"--max-tokens", "4096"}, Formal: false,
	}))
	var stdPreset *ServicePreset
	for _, p := range s.NodeServicePresetsFor(LocalNodeID, model, engine) {
		if p.PresetName == "std-mlx" {
			cp := p
			stdPreset = &cp
		}
	}
	if stdPreset == nil || stdPreset.Formal {
		t.Fatalf("expected std-mlx preset with Formal=false, got %+v", stdPreset)
	}
	rawBytes2, err := json.Marshal(stdPreset)
	must(t, err)
	if strings.Contains(string(rawBytes2), `"formal"`) {
		t.Fatalf("expected formal=false omitted via omitempty, got %s", string(rawBytes2))
	}
	_ = ws

	// 3. StartStandalone write-back preserves Formal=true for mlx-lm instead of overwriting it to false.
	reg := s.Registry()
	engBin := reg.Engines[0].Path
	formalScript := filepath.Join(t.TempDir(), "mlx_server.py")
	mustWriteFile(t, formalScript, []byte("# formal mlx\n"), 0o600)
	t.Cleanup(SetTestPrepareServePlan(func(_ context.Context, opts preparation.ServePrepareOptions) (map[string]any, error) {
		port := preparation.DefaultServePort
		if opts.Port != nil {
			port = *opts.Port
		}
		portArg := strconv.Itoa(port)
		plan := inferyard.ServePlan{
			SchemaVersion: 3, Argv: []string{engBin, "--host", "127.0.0.1", "--port", portArg},
			Environment: map[string]string{}, WorkingDirectory: filepath.Dir(engBin),
			Endpoint: "http://127.0.0.1:" + portArg, ModelPath: opts.ModelPath, ModelKind: "directory",
			ContextSize: int64(opts.ContextSize), Family: "mlx-lm", Adapter: "local_openai_v1", Local: true,
		}
		if opts.Formal {
			plan.Argv = []string{engBin, formalScript, "--max-model-len", strconv.Itoa(opts.ContextSize), "--host", "127.0.0.1", "--port", portArg}
		}
		rawPlan, _ := json.Marshal(plan)
		planPath := filepath.Join(opts.OutDir, standalonePlanFilename(opts.Formal))
		mustWriteFile(t, planPath, rawPlan, 0o600)
		return map[string]any{"plan_path": planPath}, nil
	}))

	st, apiErr := s.StartStandalone(context.Background(), StandaloneStartRequest{
		PresetName: "best-mlx", Model: model, Engine: engine, ContextSize: 8192,
		ExtraArgs: []string{"--kv-bits", "8"}, Formal: true,
	})
	mustAPI(t, apiErr)
	waitManagedServiceState(t, s, st.ServiceID, "running")
	liveRT, _, rtErr := s.ReadNodeRuntime(LocalNodeID)
	must(t, rtErr)
	var liveSvc *EngineState
	for i := range liveRT.Services {
		if liveRT.Services[i].ServiceID == st.ServiceID {
			liveSvc = &liveRT.Services[i]
			break
		}
	}
	if liveSvc == nil || !preparation.IsFormalMLXArgv(liveSvc.Command) {
		t.Fatalf("expected ReadNodeRuntime local service Command to preserve formal mlx_server.py argv, got %+v", liveSvc)
	}
	var afterBest *ServicePreset
	for _, p := range s.NodeServicePresetsFor(LocalNodeID, model, engine) {
		if p.PresetName == "best-mlx" {
			cp := p
			afterBest = &cp
		}
	}
	if afterBest == nil || !afterBest.Formal || !slices.Equal(afterBest.ExtraArgs, []string{"--kv-bits", "8"}) {
		t.Fatalf("expected StartStandalone write-back to keep Formal=true and --kv-bits 8, got %+v", afterBest)
	}
}
