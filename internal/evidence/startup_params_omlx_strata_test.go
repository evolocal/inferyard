package evidence

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyStartupParametersOMLXLogHTTPAndUnverifiedBoundaries(t *testing.T) {
	// 1. Formal InferYard oMLX launch (--no-cache --max-concurrent-requests 1) with real log + HTTP status.
	formalCfg := map[string]any{
		"engine": map[string]any{
			"family":       "omlx",
			"served_model": "qwen4-mlx",
			"startup_args": []any{
				"serve", "--model-dir", "/models/qwen4-mlx", "--no-hf-cache",
				"--host", "127.0.0.1", "--port", "8000",
				"--headless", "--max-concurrent-requests", "1", "--no-cache",
			},
		},
		"conditions": map[string]any{"context_size": int64(32768)},
	}
	formalLog := strings.Join([]string{
		"Base path: /tmp/omlx-base",
		"Model directories: /models/qwen4-mlx",
		"Memory guard: on (tier: balanced)",
		"Mode: Multi-model serving (no oMLX cache, mlx-lm BatchGenerator only)",
		"INFO Memory guard tier: balanced (guard on)",
		"INFO Process memory enforcer started (tier=balanced, ceiling=48.0GB, interval=0.5s)",
		"INFO oMLX cache disabled (mlx-lm BatchGenerator manages KV internally)",
	}, "\n")
	formalCaps := map[string]any{
		"endpoints": map[string]any{
			"/health": map[string]any{
				"available": true,
				"body":      `{"status":"healthy","pid":4242,"engine_pool":{"model_count":1,"loaded_count":1,"final_ceiling":51539607552}}`,
			},
			"/api/status": map[string]any{
				"available": true,
				"body":      `{"status":"ok","active_requests":0,"waiting_requests":0,"models_loading":0,"version":"0.8.5"}`,
			},
			"/v1/models/status": map[string]any{
				"available": true,
				"body":      `{"final_ceiling":51539607552,"models":[{"id":"qwen4-mlx","model_path":"/models/qwen4-mlx","max_context_window":32768}]}`,
			},
		},
	}

	res := VerifyStartupParameters(formalCfg, formalCaps, formalLog)
	sum, _ := asMap(res["summary"])
	if got, _ := asInt64(sum["mismatch_count"]); got != 0 {
		t.Fatalf("omlx formal mismatch_count = %d, want 0 (%#v)", got, res["parameters"])
	}
	params, _ := asMap(res["parameters"])
	if e, _ := asMap(params["no_cache"]); e["status"] != "verified" || e["observed"] != "on" || e["source"] != "startup_log" {
		t.Fatalf("no_cache = %#v, want verified on from startup_log", e)
	}
	if e, _ := asMap(params["max_concurrent_requests"]); e["status"] != "unverified" || e["observed"] != nil {
		t.Fatalf("max_concurrent_requests = %#v, want unverified nil", e)
	}
	if e, _ := asMap(params["memory_guard"]); e["status"] != "observed" || e["observed"] != "balanced" {
		t.Fatalf("memory_guard = %#v, want observed balanced", e)
	}
	if e, _ := asMap(params["memory_guard_gb"]); e["status"] != "observed" || e["observed"] != "48" || e["source"] != "http_models_status" {
		t.Fatalf("memory_guard_gb = %#v, want observed 48 from http_models_status", e)
	}
	if e, _ := asMap(params["context_size"]); e["status"] != "observed" || e["observed"] != "32768" || e["source"] != "http_models_status" {
		t.Fatalf("context_size = %#v, want observed 32768 from http_models_status", e)
	}

	// 2. Tuned oMLX with cache sizes + custom memory-guard-gb (verified + clamped mismatch).
	tunedCfg := map[string]any{
		"engine": map[string]any{
			"family": "omlx",
			"startup_args": []any{
				"serve", "--model-dir", "/models/qwen4-mlx",
				"--memory-guard-gb", "32", "--hot-cache-max-size", "8GB", "--paged-ssd-cache-max-size", "20GB",
			},
		},
	}
	tunedLog := strings.Join([]string{
		"Memory guard: on (tier: custom)",
		"Mode: Multi-model serving (continuous batching + paged SSD cache)",
		"paged SSD cache: /tmp/omlx-base/cache (max: 20.0GB)",
		"Hot cache: 8.0GB (in-memory)",
		"INFO Process memory enforcer started (tier=custom, ceiling=32.0GB, interval=0.5s)",
	}, "\n")
	tunedCaps := map[string]any{
		"endpoints": map[string]any{
			"/api/status": map[string]any{
				"available": true,
				"body":      `{"status":"ok","version":"0.8.5","model_memory_max":34359738368,"model_memory_max_formatted":"32.0GB"}`,
			},
		},
	}
	tunedRes := VerifyStartupParameters(tunedCfg, tunedCaps, tunedLog)
	tunedSum, _ := asMap(tunedRes["summary"])
	if got, _ := asInt64(tunedSum["mismatch_count"]); got != 0 {
		t.Fatalf("omlx tuned mismatch_count = %d, want 0 (%#v)", got, tunedRes["parameters"])
	}
	tunedParams, _ := asMap(tunedRes["parameters"])
	for _, key := range []string{"memory_guard_gb", "hot_cache_max_size", "paged_ssd_cache_max_size"} {
		if e, _ := asMap(tunedParams[key]); e["status"] != "verified" {
			t.Fatalf("omlx tuned %s = %#v, want verified", key, e)
		}
	}
	if e, _ := asMap(tunedParams["no_cache"]); e["status"] != "observed" || e["observed"] != "off" {
		t.Fatalf("omlx tuned no_cache = %#v, want observed off", e)
	}

	// Clamped ceiling (e.g., Metal cap 24GB < requested 32GB) + cache mismatch must report mismatch.
	clampedCaps := map[string]any{
		"endpoints": map[string]any{
			"/v1/models/status": map[string]any{
				"available": true,
				"body":      `{"final_ceiling":25769803776,"models":[{"id":"qwen4-mlx","model_path":"/models/qwen4-mlx"}]}`,
			},
		},
	}
	badCacheLog := strings.Replace(tunedLog, "Hot cache: 8.0GB (in-memory)", "Hot cache: 4.0GB (in-memory)", 1)
	badRes := VerifyStartupParameters(tunedCfg, clampedCaps, badCacheLog)
	badParams, _ := asMap(badRes["parameters"])
	if e, _ := asMap(badParams["memory_guard_gb"]); e["status"] != "mismatch" || e["observed"] != "24" {
		t.Fatalf("clamped memory_guard_gb = %#v, want mismatch 24", e)
	}
	if e, _ := asMap(badParams["hot_cache_max_size"]); e["status"] != "mismatch" || e["observed"] != "4.0GB" {
		t.Fatalf("hot_cache_max_size = %#v, want mismatch 4.0GB", e)
	}

	// 3. --memory-guard off verified via HTTP final_ceiling=0 and log "guard off"; null model_memory_max does not spoof off.
	offCfg := map[string]any{
		"engine": map[string]any{
			"family":       "omlx",
			"startup_args": []any{"serve", "--model-dir", "/models/qwen4-mlx", "--memory-guard", "off"},
		},
	}
	offCaps := map[string]any{
		"endpoints": map[string]any{
			"/v1/models/status": map[string]any{
				"available": true,
				"body":      `{"final_ceiling":0,"models":[{"id":"qwen4-mlx","model_path":"/models/qwen4-mlx"}]}`,
			},
		},
	}
	offRes := VerifyStartupParameters(offCfg, offCaps, "Memory guard: off\nINFO Memory guard tier: balanced (guard off)\n")
	offParams, _ := asMap(offRes["parameters"])
	if e, _ := asMap(offParams["memory_guard"]); e["status"] != "verified" || e["observed"] != "off" {
		t.Fatalf("memory_guard off = %#v, want verified off", e)
	}

	nullMaxCaps := map[string]any{
		"endpoints": map[string]any{
			"/api/status": map[string]any{
				"available": true,
				"body":      `{"status":"ok","model_memory_max":null,"model_memory_max_formatted":"unlimited"}`,
			},
		},
	}
	nullRes := VerifyStartupParameters(offCfg, nullMaxCaps, "")
	nullParams, _ := asMap(nullRes["parameters"])
	if e, _ := asMap(nullParams["memory_guard"]); e["status"] != "unverified" {
		t.Fatalf("null model_memory_max must stay unverified, got %#v", e)
	}

	// 4. oMLX cache init failure after startup banner reports no_cache=on (last state wins).
	cacheFailCfg := map[string]any{
		"engine": map[string]any{
			"family":       "omlx",
			"startup_args": []any{"serve", "--no-cache", "--model-dir", "/models/qwen4"},
		},
	}
	cacheFailLog := strings.Join([]string{
		"Mode: Multi-model serving (continuous batching + paged SSD cache)",
		"INFO oMLX cache disabled after paged SSD cache initialization failed",
	}, "\n")
	cfRes := VerifyStartupParameters(cacheFailCfg, nil, cacheFailLog)
	cfParams, _ := asMap(cfRes["parameters"])
	if e, _ := asMap(cfParams["no_cache"]); e["status"] != "verified" || e["observed"] != "on" {
		t.Fatalf("cache-init-failed fallback no_cache = %#v, want verified on", e)
	}

	// 5. Single-line CLI banner "Memory guard: on (tier: balanced)" and "Memory guard: off" without server/HTTP lines.
	balancedOnlyCfg := map[string]any{
		"engine": map[string]any{
			"family":       "omlx",
			"startup_args": []any{"serve", "--model-dir", "/models/qwen4-mlx", "--memory-guard", "balanced"},
		},
	}
	balRes := VerifyStartupParameters(balancedOnlyCfg, nil, "Memory guard: on (tier: balanced)\n")
	balParams, _ := asMap(balRes["parameters"])
	if e, _ := asMap(balParams["memory_guard"]); e["status"] != "verified" || e["observed"] != "balanced" || e["source"] != "startup_log" {
		t.Fatalf("single-line balanced memory_guard = %#v, want verified balanced from startup_log", e)
	}

	offOnlyRes := VerifyStartupParameters(offCfg, nil, "Memory guard: off\n")
	offOnlyParams, _ := asMap(offOnlyRes["parameters"])
	if e, _ := asMap(offOnlyParams["memory_guard"]); e["status"] != "verified" || e["observed"] != "off" || e["source"] != "startup_log" {
		t.Fatalf("single-line off memory_guard = %#v, want verified off from startup_log", e)
	}
}

func TestVerifyStartupParametersPolystrataConfigReadOnlyAndFallback(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "strata-candidate.json")
	cfgBody := `{
  "engine": "strata-poly",
  "exe": "/opt/polystrata/terminal/engine-poly/strata-poly",
  "backend": "metal",
  "parallel": 1,
  "api_key": "sk-must-not-leak",
  "env": {"SECRET_TOKEN": "hidden"},
  "args": ["--model", "/models/gemma4.gguf", "--max-context", "8192", "--draft-model", "/models/draft-q8.gguf", "--mtp", "4"]
}`
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o644); err != nil {
		t.Fatalf("write strata config: %v", err)
	}

	cfg := map[string]any{
		"engine": map[string]any{
			"family":                 "polystrata",
			"polystrata_config_path": cfgPath,
			"startup_args":           []any{"/opt/polystrata/serve/server.py", "--engine", "strata", "--config", cfgPath, "--host", "127.0.0.1", "--port", "48857"},
		},
		"conditions": map[string]any{"context_size": int64(8192)},
	}
	caps := map[string]any{
		"endpoints": map[string]any{
			"/v1/status": map[string]any{
				"available": true,
				"body":      `{"service":"strata","loaded":true,"model":"Gemma4-Test","max_context":8192,"engine":"strata 1.0"}`,
			},
		},
	}

	res := VerifyStartupParameters(cfg, caps, "")
	sum, _ := asMap(res["summary"])
	if got, _ := asInt64(sum["mismatch_count"]); got != 0 {
		t.Fatalf("polystrata mismatch_count = %d, want 0 (%#v)", got, res["parameters"])
	}
	params, _ := asMap(res["parameters"])
	if e, _ := asMap(params["context_size"]); e["status"] != "verified" || e["observed"] != "8192" || e["source"] != "http_status" {
		t.Fatalf("context_size = %#v, want verified 8192 from http_status", e)
	}
	for key, wantReq := range map[string]string{
		"backend":     "metal",
		"parallel":    "1",
		"draft_model": "draft-q8.gguf",
		"draft_max":   "4",
	} {
		e, _ := asMap(params[key])
		if e["requested"] != wantReq || e["status"] != "unverified" {
			t.Fatalf("polystrata %s = %#v, want requested=%q status=unverified", key, e, wantReq)
		}
	}
	for _, secretKey := range []string{"api_key", "env", "exe", "config"} {
		if _, exists := params[secretKey]; exists {
			t.Fatalf("unexpected sensitive/internal key %q in polystrata parameters: %#v", secretKey, params)
		}
	}

	// Config declaring 16384 while /v1/status reports 8192 must trigger mismatch.
	mismatchPath := filepath.Join(tmp, "strata-mismatch.json")
	if err := os.WriteFile(mismatchPath, []byte(`{"context":16384,"backend":"cuda"}`), 0o644); err != nil {
		t.Fatalf("write mismatch config: %v", err)
	}
	mismatchCfg := map[string]any{
		"engine": map[string]any{
			"family":       "strata",
			"startup_args": []any{"/opt/strata/serve/server.py", "--engine", "strata", "--config", mismatchPath},
		},
		"conditions": map[string]any{"context_size": int64(8192)},
	}
	mmRes := VerifyStartupParameters(mismatchCfg, caps, "")
	mmParams, _ := asMap(mmRes["parameters"])
	if e, _ := asMap(mmParams["context_size"]); e["status"] != "mismatch" || e["requested"] != "16384" || e["observed"] != "8192" {
		t.Fatalf("polystrata mismatch context_size = %#v, want mismatch 16384 vs 8192", e)
	}

	// Missing/deleted config file gracefully skips reading and still verifies conditions.context_size.
	missingCfg := map[string]any{
		"engine": map[string]any{
			"family":       "polystrata",
			"startup_args": []any{"/opt/polystrata/serve/server.py", "--engine", "strata", "--config", filepath.Join(tmp, "deleted.json")},
		},
		"conditions": map[string]any{"context_size": int64(8192)},
	}
	missRes := VerifyStartupParameters(missingCfg, caps, "")
	missParams, _ := asMap(missRes["parameters"])
	if e, _ := asMap(missParams["context_size"]); e["status"] != "verified" || e["observed"] != "8192" {
		t.Fatalf("missing config fallback context_size = %#v, want verified 8192", e)
	}

	// Symlink config is ignored safely (no symlink traversal); /health fallback verifies context_size.
	symPath := filepath.Join(tmp, "strata-link.json")
	if err := os.Symlink(cfgPath, symPath); err == nil {
		symCfg := map[string]any{
			"engine": map[string]any{
				"family":       "polystrata",
				"startup_args": []any{"/opt/polystrata/serve/server.py", "--engine", "strata", "--config", symPath},
			},
			"conditions": map[string]any{"context_size": int64(8192)},
		}
		healthOnlyCaps := map[string]any{
			"endpoints": map[string]any{
				"/health": map[string]any{"available": true, "body": `{"service":"strata","loaded":true,"max_context":8192}`},
			},
		}
		symRes := VerifyStartupParameters(symCfg, healthOnlyCaps, "")
		symParams, _ := asMap(symRes["parameters"])
		if _, leaked := symParams["backend"]; leaked {
			t.Fatalf("symlink config should not be read, got %#v", symParams)
		}
		if e, _ := asMap(symParams["context_size"]); e["status"] != "verified" || e["source"] != "http_health" {
			t.Fatalf("health fallback context_size = %#v, want verified from http_health", e)
		}
	}
}
