package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
