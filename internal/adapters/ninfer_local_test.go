package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestNInferLocalAdapterDiscoveryVersionQueueAndChat(t *testing.T) {
	served, modelPath := "smollm2-gate", "/models/qwen3.ninfer"
	cfg := sampleLocalConfig("ninfer", served, modelPath)
	binding := sampleLocalBinding(4242, 9001, 4243, 9002)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "version": "0.19.ninfer1"})
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": served}}})
		case "/metrics":
			_, _ = w.Write([]byte("llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"))
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"timings\":{\"cache_n\":0,\"prompt_n\":10,\"prompt_ms\":50.0,\"predicted_n\":5,\"predicted_ms\":100.0,\"predicted_per_second\":50.0}}\n\ndata: [DONE]\n\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	ticks := map[int]int64{4242: 9001, 4243: 9002}
	adapter, err := NewLocalEngineAdapter(srv.URL, Options{
		BindingVerifier: func(context.Context, map[string]any) (map[string]any, error) {
			return deepCopyMap(binding), nil
		},
		StartTicks: func(pid int) (int64, error) { return ticks[pid], nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	adapter.SeedVerifiedBinding(cfg, binding)
	props, err := adapter.VerifyProperties(context.Background(), cfg)
	if err != nil {
		t.Fatalf("VerifyProperties: %v", err)
	}
	svc := props["service"].(map[string]any)
	if svc["engine"] != "ninfer" || svc["version"] != "0.19.ninfer1" {
		t.Fatalf("unexpected ninfer service properties: %#v", props)
	}
	ready, err := adapter.WaitReady(context.Background(), 2*time.Second, nil)
	if err != nil || !ready || !adapter.QueueReady() {
		t.Fatalf("WaitReady = (%v, %v), queueReady=%v", ready, err, adapter.QueueReady())
	}
	body := adapter.RequestBody(cfg, "hi", true)
	res, err := adapter.Generate(context.Background(), body, 5*time.Second, nil, nil)
	if err != nil || res["execution_state"] != "completed" {
		t.Fatalf("Generate = (%#v, %v)", res, err)
	}

	if svc, err := ValidateLocalService("ninfer", map[string]any{"status": "ok", "version": "0.19.ninfer1"}, cfg, map[string]any{"status": "ok"}, nil); err != nil || svc["version"] != "0.19.ninfer1" {
		t.Fatalf("ValidateLocalService(ninfer) = (%#v, %v)", svc, err)
	}
	if _, err := ValidateLocalService("ninfer", map[string]any{"status": "ok"}, cfg, map[string]any{"status": "ok"}, nil); err == nil {
		t.Fatal("expected missing ninfer version to fail validation")
	}
}
