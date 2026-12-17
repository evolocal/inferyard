package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func setupMCPSweepService(t *testing.T) (*core.Service, string, string) {
	t.Helper()
	dir := t.TempDir()
	wsDir := filepath.Join(dir, "workspace")
	engPath := filepath.Join(wsDir, "engines", "llama-cpp", "llama-server")
	modelPath := filepath.Join(wsDir, "models", "demo.gguf")
	if err := os.MkdirAll(filepath.Dir(engPath), 0o755); err != nil {
		t.Fatalf("mkdir engine dir: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(modelPath), 0o755); err != nil {
		t.Fatalf("mkdir model dir: %v", err)
	}
	if err := os.WriteFile(engPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write engine bin: %v", err)
	}
	if err := os.WriteFile(modelPath, []byte("gguf"), 0o644); err != nil {
		t.Fatalf("write model file: %v", err)
	}

	restoreDev := core.SetTestInspectDevice(func(_ context.Context, _ platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error) {
		return &platforms.DeviceCheckExecution{
			ExitCode: 0, Status: "ready", Completeness: "complete", Limitations: []string{},
			Details: map[string]any{
				"kind":                  "device_preflight.v1",
				"models":                []any{},
				"recommendation":        map[string]any{},
				"platform_capabilities": map[string]any{},
				"hardware": map[string]any{
					"apple_silicon":          true,
					"memory_total_bytes":     int64(32) << 30,
					"memory_available_bytes": int64(24) << 30,
				},
			},
		}, nil
	})
	t.Cleanup(restoreDev)

	sz := int64(4)
	scanRaw, _ := json.Marshal(inferyard.AssetScan{
		Definition: inferyard.AssetScanDefinition,
		Models:     []inferyard.ScannedModel{{Path: modelPath, Name: "demo.gguf", Format: "gguf", SizeBytes: &sz, Available: true}},
		Engines:    []inferyard.ScannedEngine{{Path: engPath, Family: "llama-cpp", Version: "b9999", ModifiedNs: 1}},
	})
	var scanDetails map[string]any
	dec := json.NewDecoder(bytes.NewReader(scanRaw))
	dec.UseNumber()
	_ = dec.Decode(&scanDetails)
	restoreScan := core.SetTestScanAssets(func(_ context.Context, _ platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		return &platforms.AssetScanExecution{
			ExitCode: 0, Status: "scanned", Completeness: "complete", Limitations: []string{}, Details: scanDetails,
		}, nil
	})
	t.Cleanup(restoreScan)

	ctx, cancel := context.WithCancel(context.Background())
	svc, err := core.New(ctx, core.Options{
		SettingsPath:  filepath.Join(dir, "settings.json"),
		HostStatePath: filepath.Join(dir, "host.json"),
	})
	if err != nil {
		cancel()
		t.Fatalf("core.New failed: %v", err)
	}
	wsRaw, _ := json.Marshal(wsDir)
	if _, apiErr := svc.UpdateSettings(map[string]json.RawMessage{"workspace_root": wsRaw}); apiErr != nil {
		cancel()
		t.Fatalf("configure workspace_root: %+v", apiErr)
	}
	t.Cleanup(func() {
		if id := svc.ActiveSweepID(); id != "" {
			_ = svc.CancelSweep(id)
		}
		cancel()
		shutCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = svc.Shutdown(shutCtx)
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !svc.Device().Refreshing && !svc.Registry().Refreshing && len(svc.Registry().Engines) > 0 && len(svc.Registry().Models) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	reg := svc.Registry()
	if len(reg.Engines) == 0 || len(reg.Models) == 0 {
		t.Fatalf("registry did not load mock assets: %+v", reg)
	}
	return svc, reg.Engines[0].Name, reg.Models[0].Name
}

func waitNoActiveSweep(t *testing.T, svc *core.Service) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if svc.ActiveSweepID() == "" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("sweep %q remained active after timeout", svc.ActiveSweepID())
}

func TestMCPSweepStartSmokeParamsAndValidation(t *testing.T) {
	svc, engName, modelName := setupMCPSweepService(t)
	h := NewHandler(svc)

	// 1. Schema exposes smoke_enabled and smoke_min_pass_rate.
	listReq, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{}})
	rawList, _, _ := h.HandlePayload(context.Background(), listReq)
	var listEnv struct {
		Result struct {
			Tools []ToolMeta `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rawList, &listEnv); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	var found bool
	for _, tool := range listEnv.Result.Tools {
		if tool.Name != "sweep_start" {
			continue
		}
		found = true
		props, _ := tool.InputSchema["properties"].(map[string]any)
		if props["smoke_enabled"] == nil || props["smoke_min_pass_rate"] == nil {
			t.Fatalf("sweep_start schema missing smoke params: %+v", props)
		}
		rateProp, _ := props["smoke_min_pass_rate"].(map[string]any)
		rateDesc, _ := rateProp["description"].(string)
		if !strings.Contains(rateDesc, "(0, 1]") || !strings.Contains(rateDesc, "0.75") || !strings.Contains(rateDesc, "0") || strings.Contains(rateDesc, "[0, 1]") {
			t.Fatalf("unexpected smoke_min_pass_rate description: %q", rateDesc)
		}
		if !strings.Contains(tool.Description, "(0, 1]") || !strings.Contains(tool.Description, "0.75") {
			t.Fatalf("unexpected sweep_start tool description: %q", tool.Description)
		}
	}
	if !found {
		t.Fatal("sweep_start tool not listed")
	}

	base := map[string]any{"model": modelName, "engine": engName, "context_size": 4096}
	axes := []any{map[string]any{"field": "threads", "values": []string{"4"}}}

	// 2. Invalid smoke_min_pass_rate values must return invalid_input.
	for _, bad := range []float64{-0.1, 1.5} {
		res, isErr := callTool(t, h, "sweep_start", map[string]any{
			"base":                base,
			"axes":                axes,
			"smoke_enabled":       true,
			"smoke_min_pass_rate": bad,
		})
		if !isErr || res["code"] != "invalid_input" {
			t.Fatalf("smoke_min_pass_rate=%v: expected invalid_input, got isErr=%v res=%+v", bad, isErr, res)
		}
	}

	// 3. Explicit smoke_enabled + smoke_min_pass_rate passes through to SweepRecord.
	res, isErr := callTool(t, h, "sweep_start", map[string]any{
		"base":                base,
		"axes":                axes,
		"smoke_enabled":       true,
		"smoke_min_pass_rate": 0.8,
	})
	if isErr {
		t.Fatalf("sweep_start with smoke_enabled=true failed: %+v", res)
	}
	if res["smoke_enabled"] != true || res["smoke_min_pass_rate"] != 0.8 {
		t.Fatalf("unexpected smoke fields on started sweep: enabled=%v min=%v", res["smoke_enabled"], res["smoke_min_pass_rate"])
	}
	if id, _ := res["id"].(string); id != "" {
		_ = svc.CancelSweep(id)
	}
	waitNoActiveSweep(t, svc)

	// 4. Omitting smoke_min_pass_rate with smoke_enabled=true applies default 0.75.
	res2, isErr := callTool(t, h, "sweep_start", map[string]any{
		"base":          base,
		"axes":          axes,
		"smoke_enabled": true,
	})
	if isErr {
		t.Fatalf("sweep_start default smoke threshold failed: %+v", res2)
	}
	if res2["smoke_enabled"] != true || res2["smoke_min_pass_rate"] != core.SweepDefaultSmokeMinPassRate {
		t.Fatalf("expected default smoke_min_pass_rate=%v, got enabled=%v min=%v", core.SweepDefaultSmokeMinPassRate, res2["smoke_enabled"], res2["smoke_min_pass_rate"])
	}
	if id, _ := res2["id"].(string); id != "" {
		_ = svc.CancelSweep(id)
	}
	waitNoActiveSweep(t, svc)

	// 5. Passing smoke_min_pass_rate=0 with smoke_enabled=true normalizes to default 0.75.
	res3, isErr := callTool(t, h, "sweep_start", map[string]any{
		"base":                base,
		"axes":                axes,
		"smoke_enabled":       true,
		"smoke_min_pass_rate": 0,
	})
	if isErr {
		t.Fatalf("sweep_start smoke_min_pass_rate=0 failed: %+v", res3)
	}
	if res3["smoke_enabled"] != true || res3["smoke_min_pass_rate"] != core.SweepDefaultSmokeMinPassRate {
		t.Fatalf("expected smoke_min_pass_rate=0 normalized to %v, got enabled=%v min=%v", core.SweepDefaultSmokeMinPassRate, res3["smoke_enabled"], res3["smoke_min_pass_rate"])
	}
	if id, _ := res3["id"].(string); id != "" {
		_ = svc.CancelSweep(id)
	}
	waitNoActiveSweep(t, svc)
}
