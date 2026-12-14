package desktop

import (
	"sync"
	"testing"
	"time"

	"inferyard/studio/internal/core"
)

func TestProjectTrayServicesActionsAndBenchmarkLock(t *testing.T) {
	var (
		mu       sync.Mutex
		copied   string
		openedUI string
		navPage  string
	)
	openedCh := make(chan string, 1)
	opts := TrayBridgeOptions{
		OnNavigate:     func(page string) { mu.Lock(); navPage = page; mu.Unlock() },
		WriteClipboard: func(text string) { mu.Lock(); copied = text; mu.Unlock() },
		OpenExternal: func(rawURL string) error {
			openedCh <- rawURL
			return nil
		},
	}

	services := []core.EngineState{
		{
			ServiceID:  "svc-llama",
			ModelName:  "Qwen3-8B",
			EngineName: "llama.cpp",
			Family:     "llama-cpp",
			State:      "running",
			Port:       8081,
			Endpoint:   "http://0.0.0.0:8081",
			LANAccess:  true,
		},
		{
			ServiceID:  "svc-mlx",
			ModelName:  "SmolLM2",
			EngineName: "mlx-lm",
			Family:     "mlx-lm",
			State:      "running",
			Port:       8082,
			Endpoint:   "http://127.0.0.1:8082",
		},
		{
			ServiceID:  "svc-omlx",
			ModelName:  "Qwen3-4B-4bit",
			EngineName: "oMLX",
			Family:     "omlx",
			State:      "running",
			Port:       8000,
			Endpoint:   "http://0.0.0.0:8000",
			LANAccess:  true,
		},
	}

	status := projectTrayServices(core.EngineState{}, services, 0, nil, opts)
	if len(status.Services) != 3 || status.ActiveCount != 3 || status.State != TrayEngineRunning {
		t.Fatalf("unexpected projected services: %+v", status)
	}
	llama := status.Services[0]
	if llama.CopyEndpoint != "http://0.0.0.0:8081" || llama.WebUIURL != "http://127.0.0.1:8081" || !llama.CanStop {
		t.Fatalf("unexpected llama service projection: %+v", llama)
	}
	mlx := status.Services[1]
	if mlx.WebUIURL != "" || mlx.OnOpenWebUI != nil {
		t.Fatalf("mlx-lm should not expose WebUIURL, got %+v", mlx)
	}
	omlx := status.Services[2]
	if omlx.WebUIURL != "http://127.0.0.1:8000/admin" || omlx.OnOpenWebUI == nil {
		t.Fatalf("omlx should expose /admin WebUIURL, got %+v", omlx)
	}

	llama.OnCopyEndpoint()
	llama.OnViewService()
	llama.OnOpenWebUI()
	select {
	case openedUI = <-openedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OpenExternal")
	}
	mu.Lock()
	gotCopied, gotNav := copied, navPage
	mu.Unlock()
	if gotCopied != "http://0.0.0.0:8081" || gotNav != "services" || openedUI != "http://127.0.0.1:8081" {
		t.Fatalf("unexpected callbacks: copied=%q nav=%q openedUI=%q", gotCopied, gotNav, openedUI)
	}

	locked := projectTrayServices(core.EngineState{}, services, 1, nil, opts)
	for _, svc := range locked.Services {
		if svc.CanStop {
			t.Fatalf("service %s should have CanStop=false while benchmark task is active", svc.ServiceID)
		}
	}
}
