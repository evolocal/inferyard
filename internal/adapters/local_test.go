package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
)

func sampleLocalConfig(family, served, modelPath string) map[string]any {
	return map[string]any{
		"definition": evidence.LocalConfigDefinition,
		"engine": map[string]any{
			"adapter":      LocalOpenAIAdapterID,
			"family":       family,
			"served_model": served,
		},
		"model": map[string]any{
			"display_name": served,
			"local_path":   modelPath,
		},
		"conditions": map[string]any{
			"context_size": int64(8192),
		},
		"generation": map[string]any{
			"temperature":    0.0,
			"max_tokens":     int64(256),
			"reasoning_mode": "on",
		},
		"execution": map[string]any{"idle_wait_seconds": 5},
	}
}

func sampleLocalBinding(pid, rootTicks, workerPID, workerTicks int64) map[string]any {
	return map[string]any{
		"pid":         pid,
		"start_ticks": rootTicks,
		"workers": []any{
			map[string]any{"pid": workerPID, "parent_pid": pid, "start_ticks": workerTicks},
		},
	}
}

func TestLocalEngineAdapterAllSixFamiliesDiscoveryQueueAndTimings(t *testing.T) {
	families := []struct {
		family       string
		wantTiming   string
		promFail     bool
		extraTimings map[string]any
	}{
		{family: "omlx", wantTiming: timing.OMLXDefinition},
		{family: "polystrata", wantTiming: timing.StrataDefinition, promFail: true},
		{family: "strata", wantTiming: timing.StrataDefinition, promFail: false},
		{family: "llama-cpp", wantTiming: timing.ServerDefinition},
		{family: "mlx-lm", wantTiming: ""},
		{family: "vllm", wantTiming: ""},
		{family: "splash", wantTiming: timing.SplashDefinition},
	}

	for _, tc := range families {
		t.Run(tc.family, func(t *testing.T) {
			served := "demo-" + tc.family
			modelPath := "/models/" + served
			cfg := sampleLocalConfig(tc.family, served, modelPath)
			binding := sampleLocalBinding(4242, 9001, 4243, 9002)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/models":
					if IsStrataFamily(tc.family) {
						_ = json.NewEncoder(w).Encode(map[string]any{
							"data": []any{
								map[string]any{"id": served},
								map[string]any{"id": "alias-1", "alias_of": served},
							},
						})
					} else {
						_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": served}}})
					}
				case "/health":
					if tc.family == "omlx" {
						_ = json.NewEncoder(w).Encode(map[string]any{"status": "healthy", "pid": 4242})
					} else {
						_ = json.NewEncoder(w).Encode(map[string]any{"service": "strata", "loaded": true, "model": served, "max_context": 8192})
					}
				case "/api/status":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"status": "ok", "active_requests": 0, "waiting_requests": 0, "models_loading": 0,
						"version": "v0.3.2", "ignored_secret": "drop-me",
					})
				case "/v1/models/status":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"models": []any{map[string]any{"id": served, "model_path": modelPath}},
					})
				case "/v1/status":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"service": "strata", "loaded": true, "model": served, "max_context": 8192, "engine": "strata 1.0",
					})
				case "/metrics/prometheus":
					if tc.promFail {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_, _ = w.Write([]byte("strata:model_loaded 1\nllamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"))
				case "/status":
					if tc.family == "splash" {
						_ = json.NewEncoder(w).Encode(map[string]any{
							"ready":          true,
							"schema_version": 1,
							"instance":       map[string]any{"pid": 4242, "model": served, "host": "127.0.0.1", "port": 8080},
							"capabilities":   map[string]any{"max_context_tokens": 8192},
							"frontend":       map[string]any{"active": 0, "waiting": 0},
							"scheduler":      map[string]any{"queued": 0, "prefilling": 0, "decoding": 0},
						})
					} else {
						_ = json.NewEncoder(w).Encode(map[string]any{"busy": false, "queued": 0, "loaded": true, "extra": "drop"})
					}
				case "/props":
					_ = json.NewEncoder(w).Encode(map[string]any{"build_info": "b11200-deadbeef"})
				case "/version":
					if tc.family == "mlx-lm" {
						// Must NOT require source hashes; only protocol, synthetic=false, max_model_len, semver.
						_ = json.NewEncoder(w).Encode(map[string]any{
							"local_engine_protocol": "mlx-lm-formal.v1",
							"synthetic":             false,
							"max_model_len":         8192,
							"version":               "0.24.1",
						})
					} else {
						_ = json.NewEncoder(w).Encode(map[string]any{"version": "0.8.5"})
					}
				case "/metrics":
					switch tc.family {
					case "llama-cpp":
						_, _ = w.Write([]byte("llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"))
					case "mlx-lm":
						_, _ = w.Write([]byte("engine_fit:num_requests_running 0\nengine_fit:num_requests_waiting 0\nengine_fit:poisoned 0\n"))
					case "vllm":
						_, _ = w.Write([]byte("vllm:num_requests_running 0\nvllm:num_requests_waiting 0\nvllm:num_requests_swapped 0\n"))
					case "splash":
						_, _ = w.Write([]byte("splash_ready 1\nsplash_frontend_active 0\nsplash_frontend_waiting 0\nsplash_scheduler_queued 0\nsplash_scheduler_prefilling 0\nsplash_scheduler_decoding 0\n"))
					}
				case "/v1/chat/completions":
					w.Header().Set("Content-Type", "text/event-stream")
					if tc.family == "omlx" {
						_, _ = w.Write([]byte(
							"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"generation_duration\":0.5,\"generation_tokens_per_second\":10.0}}\n\ndata: [DONE]\n\n",
						))
					} else if tc.family == "splash" {
						_, _ = w.Write([]byte(
							"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"timings\":{\"cache_n\":0,\"prompt_n\":10,\"prompt_ms\":50.0,\"predicted_n\":5,\"predicted_ms\":100.0,\"prompt_per_second\":200.0,\"predicted_per_second\":50.0,\"draft_n\":4,\"draft_n_accepted\":3}}\n\ndata: [DONE]\n\n",
						))
					} else {
						_, _ = w.Write([]byte(
							"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"timings\":{\"cache_n\":0,\"prompt_n\":10,\"prompt_ms\":50.0,\"predicted_n\":5,\"predicted_ms\":100.0,\"predicted_per_second\":50.0}}\n\ndata: [DONE]\n\n",
						))
					}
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
				t.Fatalf("new local adapter: %v", err)
			}
			defer adapter.Close()
			adapter.SetCaptureArrivals(true)
			adapter.SeedVerifiedBinding(cfg, binding)

			props, err := adapter.VerifyProperties(context.Background(), cfg)
			if err != nil {
				t.Fatalf("VerifyProperties(%s): %v", tc.family, err)
			}
			svcProps := props["service"].(map[string]any)
			if svcProps["engine"] != tc.family {
				t.Fatalf("service.engine = %v, want %s", svcProps["engine"], tc.family)
			}

			// Generate MUST fail before WaitReady grants queue admission.
			body := adapter.RequestBody(cfg, "hi", true)
			_, err = adapter.Generate(context.Background(), body, 5*time.Second, nil, nil)
			var pf *evidence.PreflightError
			if !errors.As(err, &pf) || pf.Code != "local_engine_queue_admission_required" {
				t.Fatalf("expected local_engine_queue_admission_required, got %v", err)
			}

			ready, err := adapter.WaitReady(context.Background(), 2*time.Second, nil)
			if err != nil || !ready || !adapter.QueueReady() {
				t.Fatalf("WaitReady(%s) = (%v, %v)", tc.family, ready, err)
			}

			var timings []map[string]any
			res, err := adapter.Generate(context.Background(), body, 5*time.Second, func(kind string, data map[string]any, _ int64) error {
				if kind == "engine_timings" {
					timings = append(timings, data)
				}
				return nil
			}, nil)
			if err != nil || res["execution_state"] != "completed" {
				t.Fatalf("Generate(%s) = (%#v, %v)", tc.family, res, err)
			}
			if tc.wantTiming == "" {
				if len(timings) != 0 {
					t.Fatalf("expected no engine_timings for %s, got %#v", tc.family, timings)
				}
			} else if len(timings) != 1 || timings[0]["definition"] != tc.wantTiming {
				t.Fatalf("timings for %s = %#v, want def %s", tc.family, timings, tc.wantTiming)
			}
		})
	}
}

func TestLocalEngineWorkerIncarnationChangeAndRegistryDispatch(t *testing.T) {
	cfg := sampleLocalConfig("llama-cpp", "demo", "/models/m.gguf")
	binding := sampleLocalBinding(100, 1111, 101, 2222)
	var workerTick atomic.Int64
	workerTick.Store(2222)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"demo"}]}`))
		case "/props":
			_, _ = w.Write([]byte(`{"build_info":"b11200-deadbeef"}`))
		case "/metrics":
			_, _ = w.Write([]byte("llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"))
		}
	}))
	defer srv.Close()

	adapter, err := NewLocalEngineAdapter(srv.URL, Options{
		BindingVerifier: func(context.Context, map[string]any) (map[string]any, error) {
			return deepCopyMap(binding), nil
		},
		StartTicks: func(pid int) (int64, error) {
			if pid == 100 {
				return 1111, nil
			}
			return workerTick.Load(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	adapter.SeedVerifiedBinding(cfg, binding)
	if _, err := adapter.Discover(context.Background(), cfg); err != nil {
		t.Fatalf("Discover: %v", err)
	}

	// Simulate worker restart (start_ticks changed) -> WaitReady MUST detect and poison!
	workerTick.Store(9999)
	ready, err := adapter.WaitReady(context.Background(), time.Second, nil)
	if err != nil || ready || !adapter.NativeUncertain() {
		t.Fatalf("expected WaitReady false + nativeUncertain after worker restart, got ready=%v err=%v uncertain=%v", ready, err, adapter.NativeUncertain())
	}

	// Registry dispatch for all 5 supported adapters + unknown error.
	for _, id := range SupportedAdapters() {
		a, err := BuildAdapter(map[string]any{
			"engine":   map[string]any{"adapter": id},
			"endpoint": map[string]any{"url": srv.URL},
		}, Options{})
		if err != nil || a.AdapterID() != id {
			t.Fatalf("BuildAdapter(%s) = (%v, %v)", id, a, err)
		}
		_ = a.Close()
	}
	_, err = BuildAdapterByID("unknown_adapter", srv.URL, Options{})
	var ce *evidence.ContractError
	if !errors.As(err, &ce) || ce.Field != "config.engine.adapter" {
		t.Fatalf("expected ContractError for unknown adapter, got %v", err)
	}
}

func TestSplashProtocolStatusAndMetricsEdgeCases(t *testing.T) {
	cfg := sampleLocalConfig("splash", "demo-splash", "/models/demo.gguf")
	expPID := int64(4242)

	// 1. Version resolution priority: payload["version"] -> config.engine.version -> schema_version ("status-v1").
	baseStatus := map[string]any{
		"ready":          true,
		"schema_version": int64(1),
		"instance":       map[string]any{"pid": int64(4242)},
		"capabilities":   map[string]any{"max_context_tokens": int64(8192)},
	}
	svc, err := ValidateLocalService("splash", baseStatus, cfg, nil, &expPID)
	if err != nil || svc["version"] != "status-v1" || svc["max_context"] != int64(8192) {
		t.Fatalf("ValidateLocalService(splash schema_version) = (%+v, %v)", svc, err)
	}
	cfgWithVer := deepCopyMap(cfg)
	cfgWithVer["engine"].(map[string]any)["version"] = "1.9.1"
	if svc, err := ValidateLocalService("splash", baseStatus, cfgWithVer, nil, &expPID); err != nil || svc["version"] != "1.9.1" {
		t.Fatalf("ValidateLocalService(splash config version) = (%+v, %v)", svc, err)
	}

	// 2. Reject ready:false, PID mismatch, and max_context_tokens mismatch.
	notReady := deepCopyMap(baseStatus)
	notReady["ready"] = false
	if _, err := ValidateLocalService("splash", notReady, cfg, nil, &expPID); err == nil {
		t.Fatal("expected ready=false to fail")
	}
	wrongPID := int64(9999)
	if _, err := ValidateLocalService("splash", baseStatus, cfg, nil, &wrongPID); err == nil {
		t.Fatal("expected instance.pid mismatch to fail")
	}
	wrongCtx := deepCopyMap(baseStatus)
	wrongCtx["capabilities"] = map[string]any{"max_context_tokens": int64(4096)}
	if _, err := ValidateLocalService("splash", wrongCtx, cfg, nil, &expPID); err == nil {
		t.Fatal("expected max_context_tokens mismatch to fail")
	}

	// 3. Queue metrics: splash_ready=0 fails, splash_ready=1 with all 5 gauges idle passes, /status fallback works.
	notLoaded := "splash_ready 0\nsplash_frontend_active 0\nsplash_frontend_waiting 0\nsplash_scheduler_queued 0\nsplash_scheduler_prefilling 0\nsplash_scheduler_decoding 0\n"
	if _, err := ValidateLocalQueue("splash", "demo-splash", &notLoaded, nil); err == nil {
		t.Fatal("expected splash_ready 0 to fail")
	}
	busy := "splash_ready 1\nsplash_frontend_active 1\nsplash_frontend_waiting 0\nsplash_scheduler_queued 0\nsplash_scheduler_prefilling 0\nsplash_scheduler_decoding 0\n"
	if q, err := ValidateLocalQueue("splash", "demo-splash", &busy, nil); err != nil || q["idle"] != false {
		t.Fatalf("expected busy splash queue idle=false, got (%+v, %v)", q, err)
	}
	statusIdle := map[string]any{
		"ready":     true,
		"frontend":  map[string]any{"active": int64(0), "waiting": int64(0)},
		"scheduler": map[string]any{"queued": int64(0), "prefilling": int64(0), "decoding": int64(0)},
	}
	if q, err := ValidateLocalQueue("splash", "demo-splash", nil, statusIdle); err != nil || q["idle"] != true {
		t.Fatalf("expected splash /status queue fallback idle=true, got (%+v, %v)", q, err)
	}
	statusNotReady := deepCopyMap(statusIdle)
	statusNotReady["ready"] = false
	if _, err := ValidateLocalQueue("splash", "demo-splash", nil, statusNotReady); err == nil {
		t.Fatal("expected splash /status fallback with ready=false to fail")
	}
}

func TestValidateLocalModelsRootAlias(t *testing.T) {
	splashRealPayload := `{
		"object": "list",
		"data": [
			{"id": "smollm2-gate", "object": "model", "owned_by": "splash", "max_model_len": 2048},
			{"id": "local/smollm2-gate", "object": "model", "owned_by": "splash", "root": "smollm2-gate", "max_model_len": 2048}
		]
	}`

	// 1. Splash primary + root alias passes (and single primary without root still passes).
	if err := ValidateLocalModels(splashRealPayload, "smollm2-gate", "splash"); err != nil {
		t.Fatalf("ValidateLocalModels(splash primary+root alias) = %v, want nil", err)
	}
	splashSingle := `{"object":"list","data":[{"id":"Qwen/Qwen3-8B:Q4_K_M","object":"model","owned_by":"splash"}]}`
	if err := ValidateLocalModels(splashSingle, "Qwen/Qwen3-8B:Q4_K_M", "splash"); err != nil {
		t.Fatalf("ValidateLocalModels(splash single primary) = %v, want nil", err)
	}

	// 2. Splash failure modes: mismatched root, 2 primary entries, 0 primary entries, wrong primary id, blank alias id.
	splashFailCases := []struct {
		name string
		raw  string
	}{
		{
			name: "mismatched_root",
			raw: `{
				"object": "list",
				"data": [
					{"id": "smollm2-gate", "object": "model"},
					{"id": "local/smollm2-gate", "object": "model", "root": "other-model"}
				]
			}`,
		},
		{
			name: "two_primary_models",
			raw: `{
				"object": "list",
				"data": [
					{"id": "smollm2-gate", "object": "model"},
					{"id": "local/smollm2-gate", "object": "model"}
				]
			}`,
		},
		{
			name: "wrong_primary_id",
			raw: `{
				"object": "list",
				"data": [
					{"id": "other-model", "object": "model"},
					{"id": "local/smollm2-gate", "object": "model", "root": "smollm2-gate"}
				]
			}`,
		},
		{
			name: "only_root_alias_without_primary",
			raw: `{
				"object": "list",
				"data": [
					{"id": "local/smollm2-gate", "object": "model", "root": "smollm2-gate"}
				]
			}`,
		},
		{
			name: "blank_alias_id",
			raw: `{
				"object": "list",
				"data": [
					{"id": "smollm2-gate", "object": "model"},
					{"id": "   ", "object": "model", "root": "smollm2-gate"}
				]
			}`,
		},
	}
	for _, tc := range splashFailCases {
		t.Run("splash/"+tc.name, func(t *testing.T) {
			err := ValidateLocalModels(tc.raw, "smollm2-gate", "splash")
			var ft *FitTransportError
			if !errors.As(err, &ft) || ft.Reason != "served_model_unverified" {
				t.Fatalf("ValidateLocalModels(splash, %s) = %v, want FitTransportError(served_model_unverified)", tc.name, err)
			}
		})
	}

	// 3. Non-alias engines still reject 2-entry /v1/models payloads (even with root).
	for _, fam := range []string{"llama-cpp", "mlx-lm", "vllm", "omlx"} {
		t.Run("non_alias/"+fam, func(t *testing.T) {
			err := ValidateLocalModels(splashRealPayload, "smollm2-gate", fam)
			var ft *FitTransportError
			if !errors.As(err, &ft) || ft.Reason != "served_model_unverified" {
				t.Fatalf("ValidateLocalModels(%s, 2 entries) = %v, want FitTransportError(served_model_unverified)", fam, err)
			}
		})
	}

	// 4. Strata keeps alias_of behavior and rejects root-only 2-entry payloads.
	strataPayload := `{"data":[{"id":"smollm2-gate"},{"id":"alias-1","alias_of":"smollm2-gate"}]}`
	if err := ValidateLocalModels(strataPayload, "smollm2-gate", "strata"); err != nil {
		t.Fatalf("ValidateLocalModels(strata alias_of) = %v, want nil", err)
	}
	var ft *FitTransportError
	if err := ValidateLocalModels(splashRealPayload, "smollm2-gate", "strata"); !errors.As(err, &ft) || ft.Reason != "served_model_unverified" {
		t.Fatalf("ValidateLocalModels(strata root-only) = %v, want FitTransportError(served_model_unverified)", err)
	}
}

func TestLocalRequestBodySplashContextSpeedSampling(t *testing.T) {
	baseCfg := func(cachePolicy string) map[string]any {
		return map[string]any{
			"engine": map[string]any{"family": "splash", "served_model": "muse"},
			"generation": map[string]any{
				"temperature": int64(0), "top_p": int64(1), "top_k": int64(1), "min_p": int64(0),
				"presence_penalty": int64(0), "repeat_penalty": int64(1), "seed": int64(0),
				"reasoning_mode": "off", "max_tokens": int64(256),
			},
			"conditions": map[string]any{"cache_policy": cachePolicy},
		}
	}
	csBody := LocalRequestBody(baseCfg("disabled"), "hi", true)
	for _, k := range []string{"top_p", "top_k", "min_p", "presence_penalty", "repeat_penalty", "seed", "reasoning_effort"} {
		if _, ok := csBody[k]; !ok {
			t.Fatalf("expected %q in splash cold-cache request body: %+v", k, csBody)
		}
	}
	normalBody := LocalRequestBody(baseCfg("unknown"), "hi", true)
	for _, k := range []string{"top_p", "top_k", "min_p", "presence_penalty", "repeat_penalty", "seed"} {
		if _, ok := normalBody[k]; ok {
			t.Fatalf("unexpected %q in normal splash request body: %+v", k, normalBody)
		}
	}
}
