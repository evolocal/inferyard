package adapters

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/evidence"
)

type extCustomLocalDriver struct{}

func (*extCustomLocalDriver) ID() string                 { return "ext-custom-sglang" }
func (*extCustomLocalDriver) Aliases() []string          { return nil }
func (*extCustomLocalDriver) ContextFlags() []string     { return []string{"--context-length"} }
func (*extCustomLocalDriver) ModelOptionFlags() []string { return []string{"--model-path"} }
func (*extCustomLocalDriver) Meta() engine.Metadata {
	return engine.Metadata{
		ID:            "ext-custom-sglang",
		DisplayName:   "External Custom SGLang",
		ModelFormats:  []engine.ModelFormat{engine.ModelFormatDirectory},
		PrimaryFormat: engine.ModelFormatDirectory,
	}
}
func (*extCustomLocalDriver) Capabilities() engine.Capabilities {
	return engine.Capabilities{DirectoryModel: true, SupportsLiveQueue: true}
}
func (*extCustomLocalDriver) Protocol() engine.ProtocolSpec {
	return engine.ProtocolSpec{
		DefaultAdapterID: LocalOpenAIAdapterID,
		FormalAdapterID:  LocalOpenAIAdapterID,
		VersionPath:      "/get_server_info",
		Health:           engine.HealthProbeSpec{Path: "/health"},
		Queue: engine.QueueMetricsSpec{
			PrometheusPath:  "/v1/metrics",
			RequiredMetrics: []string{"ext_rt:num_running", "ext_rt:num_queued"},
		},
		TimingContract: "llama_cpp.server.timings.v1",
	}
}

func TestExternalEngineCustomEndpointsAndRequiredMetrics(t *testing.T) {
	t.Cleanup(func() { _ = engine.SetExternalDrivers(nil) })
	if err := engine.SetExternalDrivers([]engine.Driver{&extCustomLocalDriver{}}); err != nil {
		t.Fatalf("SetExternalDrivers: %v", err)
	}

	var hitVersion, hitMetrics bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"demo-model","object":"model"}]}`))
		case "/get_server_info":
			hitVersion = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"0.4.6"}`))
		case "/v1/metrics":
			hitMetrics = true
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("ext_rt:num_running 0\next_rt:num_queued 0\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := sampleLocalConfig("ext-custom-sglang", "demo-model", "/models/demo")
	binding := sampleLocalBinding(4242, 1001, 4243, 1002)
	adapter, err := NewLocalEngineAdapter(srv.URL, Options{
		BindingVerifier: func(context.Context, map[string]any) (map[string]any, error) {
			return binding, nil
		},
		StartTicks: func(pid int) (int64, error) {
			if pid == 4242 {
				return 1001, nil
			}
			return 1002, nil
		},
	})
	if err != nil {
		t.Fatalf("NewLocalEngineAdapter: %v", err)
	}
	defer func() { _ = adapter.Close() }()

	capEv, err := adapter.Discover(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Discover(ext-custom-sglang): %v", err)
	}
	if !hitVersion || !hitMetrics {
		t.Fatalf("expected custom endpoints probed: hitVersion=%v hitMetrics=%v", hitVersion, hitMetrics)
	}
	if adapter.timingDefinition != "llama_cpp.server.timings.v1" {
		t.Fatalf("timingDefinition = %q, want llama_cpp.server.timings.v1", adapter.timingDefinition)
	}
	eps, _ := capEv["endpoints"].(map[string]any)
	if _, ok := eps["/get_server_info"]; !ok {
		t.Fatalf("missing /get_server_info in capability evidence: %v", eps)
	}
	if _, ok := eps["/v1/metrics"]; !ok {
		t.Fatalf("missing /v1/metrics in capability evidence: %v", eps)
	}

	ready, err := adapter.WaitReady(context.Background(), 2*time.Second, nil)
	if err != nil || !ready {
		t.Fatalf("WaitReady(ext-custom-sglang): ready=%v err=%v", ready, err)
	}

	busyMetrics := "ext_rt:num_running 1\next_rt:num_queued 0\n"
	obs, err := evidence.ParseLocalIdleMetrics("ext-custom-sglang", busyMetrics)
	if err != nil || obs["idle"] != false {
		t.Fatalf("ParseLocalIdleMetrics(busy) = (%v, %v), want idle=false", obs, err)
	}
}
