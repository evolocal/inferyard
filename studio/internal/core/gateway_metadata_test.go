package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"inferyard/internal/supervisor"
)

func TestProbeEngineHealthWithMetadataAcrossEngineFamilies(t *testing.T) {
	t.Run("splash_status_and_models", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/ready":
				_, _ = io.WriteString(w, `{"ready":true}`)
			case "/v1/models":
				_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"local/Qwen4-35B","context_length":262144}]}`)
			case "/status":
				_, _ = io.WriteString(w, `{"ready":true,"capabilities":{"max_context_tokens":65536}}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		got := probeEngineHealthWithMetadata(context.Background(), srv.Client(), supervisor.HealthProbeOptions{
			Endpoint: srv.URL,
			Family:   "splash",
		})
		if !got.health.Ready || got.servedModel != "local/Qwen4-35B" || got.contextWindow != 65536 {
			t.Fatalf("unexpected splash probe outcome: %+v", got)
		}
	})

	t.Run("llamacpp_props_n_ctx_and_models", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/health":
				_, _ = io.WriteString(w, `{"status":"ok"}`)
			case "/v1/models":
				_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"qwen3-coder.gguf","meta":{"n_ctx_train":262144}}]}`)
			case "/props":
				_, _ = io.WriteString(w, `{"total_slots":1,"default_generation_settings":{"n_ctx":32768}}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		got := probeEngineHealthWithMetadata(context.Background(), srv.Client(), supervisor.HealthProbeOptions{
			Endpoint: srv.URL,
			Family:   "llama-cpp",
		})
		if !got.health.Ready || got.servedModel != "qwen3-coder.gguf" || got.contextWindow != 32768 {
			t.Fatalf("unexpected llama-cpp probe outcome: %+v", got)
		}
	})

	t.Run("vllm_models_max_model_len", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/health":
				w.WriteHeader(http.StatusOK)
			case "/v1/models":
				_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"Qwen/Qwen3-32B","max_model_len":131072}]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		got := probeEngineHealthWithMetadata(context.Background(), srv.Client(), supervisor.HealthProbeOptions{
			Endpoint: srv.URL,
			Family:   "vllm",
		})
		if !got.health.Ready || got.servedModel != "Qwen/Qwen3-32B" || got.contextWindow != 131072 {
			t.Fatalf("unexpected vllm probe outcome: %+v", got)
		}
	})

	t.Run("strata_v1_status_and_strict_health", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/health":
				_, _ = io.WriteString(w, `{"service":"strata","loaded":true}`)
			case "/v1/models":
				_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"strata-qwen4"}]}`)
			case "/v1/status":
				_, _ = io.WriteString(w, `{"service":"strata","loaded":true,"max_context":49152}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		got := probeEngineHealthWithMetadata(context.Background(), srv.Client(), supervisor.HealthProbeOptions{
			Endpoint: srv.URL,
			Family:   "strata",
		})
		if !got.health.Ready || got.servedModel != "strata-qwen4" || got.contextWindow != 49152 {
			t.Fatalf("unexpected strata probe outcome: %+v", got)
		}
	})

	t.Run("omlx_models_status_and_limit_context_fallback", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/health":
				_, _ = io.WriteString(w, `{"status":"healthy"}`)
			case "/v1/models":
				_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"qwen3-mlx","limit":{"context":16384}}]}`)
			case "/v1/models/status":
				_, _ = io.WriteString(w, `{"models":[{"id":"qwen3-mlx","max_context_window":98304}]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		got := probeEngineHealthWithMetadata(context.Background(), srv.Client(), supervisor.HealthProbeOptions{
			Endpoint: srv.URL,
			Family:   "omlx",
		})
		if !got.health.Ready || got.servedModel != "qwen3-mlx" || got.contextWindow != 98304 {
			t.Fatalf("unexpected omlx probe outcome: %+v", got)
		}

		parsedLimit := parseObservedModelsPayload([]byte(`{"data":[{"id":"m-limit","limit":{"context":40960}}]}`), "")
		if parsedLimit.ServedModel != "m-limit" || parsedLimit.ContextWindow != 40960 {
			t.Fatalf("unexpected limit.context parse: %+v", parsedLimit)
		}
	})
}

func TestPrepareAdoptedStandaloneServiceCapturesObservedMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/ready":
			_, _ = io.WriteString(w, `{"ready":true}`)
		case "/v1/models":
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"local/actual-served-id"}]}`)
		case "/status":
			_, _ = io.WriteString(w, `{"ready":true,"capabilities":{"max_context_tokens":65536}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	owner := engineOwner{
		ServiceID:   ServiceIDFor("qwen4", "splash"),
		Family:      "splash",
		Engine:      "splash",
		ModelName:   "qwen4",
		ServedModel: "stale-guessed-id",
		ContextSize: 0,
		Endpoint:    srv.URL,
		PID:         12345,
		StartTicks:  67890,
		LogFile:     "engine.log",
		Candidate:   "qwen4-splash",
	}
	entry := s.prepareAdoptedStandaloneService(ws, serviceOwnerRef(ws, owner.ServiceID), owner, false)
	if entry.state.State != "running" || entry.state.ServedModel != "local/actual-served-id" || entry.state.ContextSize != 65536 {
		t.Fatalf("expected adopted service metadata populated from live probe, got %+v", entry.state)
	}
}

func TestLocalGatewayContextWindowSwitchingAndOriginInvalidation(t *testing.T) {
	var nativeEnabled atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			if !nativeEnabled.Load() {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"resp_native_restarted","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"native after restart"}]}]}`)
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"bridged before restart"},"finish_reason":"stop"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	s := newTestService(t, initTestWorkspace(t))
	mkEntry := func(id, model, served, eng, started string, ctxSize int64) *engineEntry {
		e := &engineEntry{
			state: EngineState{ServiceID: id, State: "running", Endpoint: upstream.URL, ContextSize: ctxSize, ModelName: model, ServedModel: served, EngineName: eng, StartedAt: started},
			stop:  make(chan struct{}), done: make(chan struct{}),
		}
		close(e.done)
		return e
	}
	svcA, svcB := ServiceIDFor("qwen-32k.gguf", "llama-cpp"), ServiceIDFor("qwen-64k.gguf", "splash")
	entryA := mkEntry(svcA, "qwen-32k.gguf", "qwen-32k", "llama-cpp", "2026-12-26T10:00:00Z", 32768)
	s.withLock(func() {
		s.services[svcA] = entryA
		s.services[svcB] = mkEntry(svcB, "qwen-64k.gguf", "qwen-64k", "splash", "2026-12-26T09:00:00Z", 65536)
	})
	gw, err := StartLocalGateway(s, LocalGatewayOptions{ListenAddr: "127.0.0.1:0"})
	must(t, err)
	defer func() { _ = gw.Close(t.Context()) }()
	base := fmt.Sprintf("http://127.0.0.1:%d", gw.Port())

	fetchModels := func() map[string][2]int64 {
		t.Helper()
		resp, gErr := http.Get(base + "/v1/models")
		must(t, gErr)
		var modelsResp struct {
			Data []struct {
				ID            string `json:"id"`
				ContextLength int64  `json:"context_length"`
				MaxModelLen   int64  `json:"max_model_len"`
			} `json:"data"`
		}
		must(t, json.NewDecoder(resp.Body).Decode(&modelsResp))
		_ = resp.Body.Close()
		byID := map[string][2]int64{}
		for _, item := range modelsResp.Data {
			byID[item.ID] = [2]int64{item.ContextLength, item.MaxModelLen}
		}
		return byID
	}

	byID := fetchModels()
	if byID[LocalGatewayCurrentModel] != [2]int64{32768, 32768} || byID["qwen-32k"] != [2]int64{32768, 32768} || byID["qwen-64k"] != [2]int64{65536, 65536} {
		t.Fatalf("unexpected initial /v1/models context metadata: %+v", byID)
	}
	if !s.SetCurrentGatewayTarget(GatewayTargetKeyLocal(svcB, 0)) {
		t.Fatal("failed to switch current gateway target to svcB")
	}
	byID = fetchModels()
	if byID[LocalGatewayCurrentModel] != [2]int64{65536, 65536} {
		t.Fatalf("expected current context_length/max_model_len updated to 65536 after target switch, got %+v", byID)
	}

	postResp := func() (int, string) {
		r, pErr := http.Post(base+"/v1/responses", "application/json", strings.NewReader(`{"model":"current","input":"hi"}`))
		must(t, pErr)
		b, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		return r.StatusCode, string(b)
	}
	if code, body := postResp(); code != http.StatusOK || !strings.Contains(body, "bridged before restart") {
		t.Fatalf("expected bridged response before restart, got %d %s", code, body)
	}
	nativeEnabled.Store(true)
	s.withLock(func() { s.publishEngineLocked(entryA) })
	if code, body := postResp(); code != http.StatusOK || !strings.Contains(body, "native after restart") {
		t.Fatalf("expected native /v1/responses after origin invalidation, got %d %s", code, body)
	}
}
