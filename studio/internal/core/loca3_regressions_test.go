package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/engines"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

func TestServePrepareErrorPreservesMLXVLMDetails(t *testing.T) {
	msg := `model architecture "qwen4_moe" requires mlx-vlm>=0.8.4 in the mlx-lm virtual environment`
	prepErr := &provisioning.PreparationError{
		Reason: "mlx_vlm_required",
		Code:   2,
		Details: map[string]any{
			"model_type":        "qwen4_moe",
			"required_package":  "mlx-vlm",
			"min_version":       engines.MinMLXVLMVersion,
			"installed_version": "0.3.0",
			"message":           msg,
		},
		Err: errors.New(msg),
	}

	apiErr := servePrepareErrorToAPI(context.Background(), prepErr)
	if apiErr == nil || apiErr.Code != "mlx_vlm_required" {
		t.Fatalf("expected mlx_vlm_required api error, got %+v", apiErr)
	}
	if apiErr.Details == nil {
		t.Fatalf("expected non-nil details for mlx_vlm_required")
	}
	if got, _ := apiErr.Details["detail"].(string); !strings.Contains(got, "qwen4_moe") || !strings.Contains(got, "mlx-vlm>="+engines.MinMLXVLMVersion) {
		t.Fatalf("expected synthesized detail from message, got %+v", apiErr.Details)
	}
	if _, duplicated := apiErr.Details["message"]; duplicated {
		t.Fatalf("expected message key removed once promoted to detail, got %+v", apiErr.Details)
	}
	if apiErr.Details["model_type"] != "qwen4_moe" || apiErr.Details["required_package"] != "mlx-vlm" ||
		apiErr.Details["min_version"] != engines.MinMLXVLMVersion || apiErr.Details["installed_version"] != "0.3.0" {
		t.Fatalf("unexpected preserved metadata: %+v", apiErr.Details)
	}
}

func TestMLXLMUpdateRepairsMissingMLXVLMWhenMainPackageAtLatest(t *testing.T) {
	for _, tc := range []struct {
		name         string
		hasTiktoken  bool
		wantMissing  []string
	}{
		{name: "missing only mlx-vlm", hasTiktoken: true, wantMissing: []string{"mlx-vlm"}},
		{name: "missing both mlx-vlm and tiktoken", hasTiktoken: false, wantMissing: []string{"mlx-vlm", "tiktoken"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mlxInst, _, siteDir := setupVenvEngineFixture(t, filepath.Join(dir, "mlx-venv"), "mlx-lm", "mlx-lm", "mlx_lm-0.32.2.dist-info", provisioning.MLXLMVersion)
			if tc.hasTiktoken {
				mustWriteFile(t, filepath.Join(filepath.Dir(siteDir), "tiktoken-0.14.0.dist-info", "METADATA"), []byte("Name: tiktoken\nVersion: 0.14.0\n"), 0o644)
			}
			var gotArgs []string
			doneCh := make(chan struct{})
			svc := newTestService(t, Options{
				SettingsPath: filepath.Join(dir, "settings.json"),
				EngineUpdate: EngineUpdateOptions{
					Platform: "darwin/arm64",
					ExecUpgrade: func(_ context.Context, _ string, args ...string) (CommandOutput, error) {
						gotArgs = append([]string(nil), args...)
						mustWriteFile(t, filepath.Join(filepath.Dir(siteDir), "mlx_vlm-0.8.4.dist-info", "METADATA"), []byte("Name: mlx-vlm\nVersion: 0.8.4\n"), 0o644)
						mustWriteFile(t, filepath.Join(filepath.Dir(siteDir), "tiktoken-0.14.0.dist-info", "METADATA"), []byte("Name: tiktoken\nVersion: 0.14.0\n"), 0o644)
						close(doneCh)
						return CommandOutput{ExitCode: 0}, nil
					},
				},
			})
			configureTestService(svc, "", mlxInst)
			reg := svc.Registry()
			if len(reg.Engines) != 1 {
				t.Fatalf("expected 1 registered engine, got %d", len(reg.Engines))
			}
			engName := reg.Engines[0].Name

			upd := svc.EngineUpdates()[engName]
			if !upd.HasUpdate || !upd.CanOneClickUpdate() || !upd.IsComponentRepairOnly() || upd.Action != EngineUpdateActionVenv {
				t.Fatalf("expected one-click component repair for latest mlx-lm missing components, got %+v", upd)
			}
			for _, want := range tc.wantMissing {
				if !slices.Contains(upd.MissingComponents, want) {
					t.Fatalf("expected missing component %q in %+v", want, upd.MissingComponents)
				}
			}

			task, apiErr := svc.UpdateEngine(engName)
			if apiErr != nil || task.Kind != "engine_update" {
				t.Fatalf("UpdateEngine failed: task=%+v err=%+v", task, apiErr)
			}
			waitChan(t, doneCh, "timed out waiting for RepairMLXVLM execution")
			if !slices.Contains(gotArgs, provisioning.MLXVLMWheelURL) || !slices.Contains(gotArgs, "tiktoken") {
				t.Fatalf("expected pinned mlx-vlm wheel and tiktoken in repair args, got %v", gotArgs)
			}
			waitDownloadState(t, svc, func(d DownloadTask) bool { return d.State == "done" })
			after := svc.EngineUpdates()[engName]
			if after.HasUpdate || len(after.MissingComponents) != 0 {
				t.Fatalf("expected clean mlx-lm after repair, got %+v", after)
			}
		})
	}
}

func TestRemoteMLXLMUpdateEvaluatesAndBuildsMLXVLMRepairAtLatest(t *testing.T) {
	updates := evaluateEngineUpdates(engineUpdateEvalInput{
		engines: []registryEntry{{
			family: "mlx-lm",
			engine: EngineAsset{
				Name:        "mlx-lm-remote",
				Family:      "mlx-lm",
				Version:     provisioning.MLXLMVersion,
				InstallMode: "managed_venv",
				Deletable:   true,
			},
		}},
		platform:   "darwin/arm64",
		remoteNode: true,
	})
	info, ok := updates["mlx-lm-remote"]
	if !ok || !info.HasUpdate || !info.CanOneClickUpdate() || !info.IsComponentRepairOnly() || !slices.Contains(info.MissingComponents, "mlx-vlm") {
		t.Fatalf("expected remote mlx-lm missing mlx-vlm to expose repair update, got %+v", info)
	}
}

func TestRefreshHostMemorySnapshotUpdatesStaleBudget(t *testing.T) {
	gib := float64(1 << 30)
	staleAvail := int64(20.1 * gib)
	freshAvail := int64(24.51 * gib)
	modelBytes := int64(18.98 * gib)

	t.Cleanup(SetTestInspectDevice(func(_ context.Context, _ platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error) {
		return &platforms.DeviceCheckExecution{
			ExitCode: 0, Status: "inspected", Completeness: "complete", Limitations: []string{},
			Details: map[string]any{
				"kind": platforms.PreflightKind, "models": []any{}, "recommendation": map[string]any{}, "platform_capabilities": map[string]any{},
				"hardware": map[string]any{
					"os":                     "darwin",
					"arch":                   "arm64",
					"cpu_model":              "Apple M5 Pro",
					"logical_cpus":           14,
					"apple_silicon":          true,
					"memory_total_bytes":     int64(64) << 30,
					"memory_available_bytes": staleAvail,
				},
			},
		}, nil
	}))
	t.Cleanup(SetTestHostAvailableMemoryBytes(func() (int64, bool) { return freshAvail, true }))

	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	rawSettings, err := json.Marshal(UserSettings{WorkspaceRoot: &ws})
	must(t, err)
	settingsPath := filepath.Join(dir, "settings.json")
	mustWriteFile(t, settingsPath, rawSettings, 0o600)
	svc := newTestService(t, Options{SettingsPath: settingsPath})
	wait(t, func() bool { return len(svc.Device().Snapshot) > 0 && !svc.Device().Refreshing })

	reg := registryData{models: []registryEntry{{model: ModelAsset{Name: "qwen4-mlx", SizeBytes: &modelBytes, Available: true}}}}

	svc.mu.Lock()
	before := svc.checkServiceMemoryBudgetWithArgsLocked("qwen4-mlx", "mlx-lm", 8192, nil, nil, reg)
	svc.mu.Unlock()
	if !before.Known || before.Enough {
		t.Fatalf("expected stale 20.1 GiB snapshot to be over budget for 18.98 GiB model, got %+v", before)
	}

	wakeCh, unsub, seq := svc.Bus.Subscribe()
	defer unsub()

	if !svc.RefreshHostMemorySnapshot() {
		t.Fatal("expected RefreshHostMemorySnapshot to patch stale snapshot")
	}

	svc.mu.Lock()
	after := svc.checkServiceMemoryBudgetWithArgsLocked("qwen4-mlx", "mlx-lm", 8192, nil, nil, reg)
	svc.mu.Unlock()
	if !after.Known || !after.Enough || after.AvailableGB < 24.5 {
		t.Fatalf("expected refreshed 24.51 GiB snapshot to satisfy budget, got %+v", after)
	}

	select {
	case <-wakeCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for device.memory event")
	}
	events, _, _ := svc.Bus.Since(seq)
	foundMemEvent := false
	for _, ev := range events {
		if ev.Type == "device.memory" {
			var payload struct {
				Snapshot json.RawMessage `json:"snapshot"`
			}
			if err := json.Unmarshal(ev.Data, &payload); err != nil || len(payload.Snapshot) == 0 {
				t.Fatalf("expected non-empty snapshot payload in device.memory event, err=%v", err)
			}
			foundMemEvent = true
		}
	}
	if !foundMemEvent {
		t.Fatalf("expected device.memory event in %+v", events)
	}
}

func TestProbeEngineHealthDoesNotFalseReadyOnMLXLM503(t *testing.T) {
	t.Run("health 503 with models 200 is not ready for local mlx-lm and others", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/models":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"data":[{"id":"qwen4"}]}`))
			case "/health":
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"status":"unhealthy"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		client := srv.Client()
		for _, tc := range []struct {
			name      string
			local     bool
			family    string
			useMLXVLM bool
		}{
			{name: "mlx-lm local", local: true, family: "mlx-lm"},
			{name: "vllm local", local: true, family: "vllm"},
			{name: "mlx-vlm local", local: true, family: "mlx-lm", useMLXVLM: true},
			{name: "llama-cpp community", local: false, family: "llama-cpp"},
		} {
			if res := probeEngineHealthContext(context.Background(), client, srv.URL, tc.local, tc.family, tc.useMLXVLM); res.ready {
				t.Fatalf("%s: expected ready=false when /health returns 503 despite /v1/models 200", tc.name)
			}
		}
	})

	t.Run("health 200 marks local mlx-lm ready", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"status":"ok"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		if res := probeEngineHealthContext(context.Background(), srv.Client(), srv.URL, true, "mlx-lm", false); !res.ready {
			t.Fatal("expected ready=true when /health returns 200")
		}
	})

	t.Run("health 404 falls back to models only for local servers", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		if res := probeEngineHealthContext(context.Background(), srv.Client(), srv.URL, true, "mlx-lm", false); !res.ready {
			t.Fatal("expected local server without /health to fall back to /v1/models 200")
		}
		if res := probeEngineHealthContext(context.Background(), srv.Client(), srv.URL, false, "llama-cpp", false); res.ready {
			t.Fatal("expected community server with /health 404 to stay not ready")
		}
	})

	t.Run("strata health requires loaded true", func(t *testing.T) {
		loaded := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				w.WriteHeader(http.StatusOK)
				if loaded {
					_, _ = w.Write([]byte(`{"service":"strata","loaded":true}`))
				} else {
					_, _ = w.Write([]byte(`{"service":"strata","loaded":false}`))
				}
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		if res := probeEngineHealthContext(context.Background(), srv.Client(), srv.URL, true, "strata", false); res.ready {
			t.Fatal("expected strata with loaded=false to be not ready")
		}
		loaded = true
		if res := probeEngineHealthContext(context.Background(), srv.Client(), srv.URL, true, "strata", false); !res.ready {
			t.Fatal("expected strata with loaded=true to be ready")
		}
	})
}
