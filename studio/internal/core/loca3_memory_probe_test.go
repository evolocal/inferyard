package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"inferyard/internal/platforms"
)

func TestRefreshHostMemoryDoesNotInflateDiscreteGPUBudgetOrStartingService(t *testing.T) {
	gib := float64(1 << 30)

	t.Run("discrete GPU free VRAM stays bound to full device CapturedAt", func(t *testing.T) {
		t0 := time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339Nano)
		t1 := time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339Nano)
		t.Cleanup(SetTestHostAvailableMemoryBytes(func() (int64, bool) { return int64(32) << 30, true }))

		dir := t.TempDir()
		svc := newTestService(t, Options{SettingsPath: filepath.Join(dir, "settings.json")})
		snap, err := json.Marshal(map[string]any{
			"hardware": map[string]any{
				"apple_silicon":          false,
				"memory_total_bytes":     int64(64) << 30,
				"memory_available_bytes": int64(30) << 30,
				"gpu": map[string]any{
					"devices": []map[string]any{{
						"memory_kind":        "dedicated",
						"memory_total_bytes": int64(24) << 30,
						"memory_free_bytes":  int64(12) << 30,
					}},
				},
			},
		})
		must(t, err)
		svc.mu.Lock()
		svc.device = DeviceResponse{Snapshot: snap, CapturedAt: &t0}
		svc.services["svc-1"] = &engineEntry{state: EngineState{
			ServiceID:         "svc-1",
			State:             "running",
			StartedAt:         t1,
			EstimatedMemoryGB: 8,
		}}
		svc.mu.Unlock()

		if !svc.RefreshHostMemorySnapshot() {
			t.Fatal("expected RefreshHostMemorySnapshot to update host memory")
		}
		if gotCap := svc.Device().CapturedAt; gotCap == nil || *gotCap != t0 {
			t.Fatalf("expected full device CapturedAt untouched (%q), got %v", t0, gotCap)
		}

		modelBytes := int64(7 * gib) // ~8.61 GiB at 8K
		reg := registryData{models: []registryEntry{{model: ModelAsset{Name: "m2", SizeBytes: &modelBytes, Available: true}}}}
		svc.mu.Lock()
		budget := svc.checkServiceMemoryBudgetWithArgsLocked("m2", "llama-cpp", 8192, nil, nil, reg)
		delete(svc.services, "svc-1")
		svc.mu.Unlock()
		if !budget.Known || budget.Enough || budget.AvailableGB != 12 || budget.RemainingGB != 4 {
			t.Fatalf("expected discrete VRAM budget unchanged (avail=12 rem=4 enough=false), got %+v", budget)
		}
	})

	t.Run("starting service on unified memory is not treated as reflected", func(t *testing.T) {
		t0 := time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339Nano)
		t1 := time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339Nano)
		t.Cleanup(SetTestHostAvailableMemoryBytes(func() (int64, bool) { return int64(20) << 30, true }))

		dir := t.TempDir()
		svc := newTestService(t, Options{SettingsPath: filepath.Join(dir, "settings.json")})
		snap, err := json.Marshal(map[string]any{
			"hardware": map[string]any{
				"apple_silicon":          true,
				"memory_total_bytes":     int64(64) << 30,
				"memory_available_bytes": int64(20) << 30,
			},
		})
		must(t, err)
		svc.mu.Lock()
		svc.device = DeviceResponse{Snapshot: snap, CapturedAt: &t0}
		svc.services["svc-starting"] = &engineEntry{state: EngineState{
			ServiceID:         "svc-starting",
			State:             "starting",
			StartedAt:         t1,
			EstimatedMemoryGB: 12,
		}}
		svc.mu.Unlock()

		if !svc.RefreshHostMemorySnapshot() {
			t.Fatal("expected RefreshHostMemorySnapshot to update host memory")
		}
		modelBytes := int64(10 * gib) // > 8 GiB remaining
		reg := registryData{models: []registryEntry{{model: ModelAsset{Name: "m2", SizeBytes: &modelBytes, Available: true}}}}
		svc.mu.Lock()
		startingBudget := svc.checkServiceMemoryBudgetWithArgsLocked("m2", "mlx-lm", 8192, nil, nil, reg)
		svc.services["svc-starting"].state.State = "running"
		runningBudget := svc.checkServiceMemoryBudgetWithArgsLocked("m2", "mlx-lm", 8192, nil, nil, reg)
		delete(svc.services, "svc-starting")
		svc.mu.Unlock()

		if !startingBudget.Known || startingBudget.Enough || startingBudget.RemainingGB != 8 {
			t.Fatalf("expected starting service to keep 12 GiB reserved (rem=8 enough=false), got %+v", startingBudget)
		}
		if !runningBudget.Known || !runningBudget.Enough || runningBudget.RemainingGB != 20 {
			t.Fatalf("expected running service reflected in fresher host snapshot (rem=20 enough=true), got %+v", runningBudget)
		}
	})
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
