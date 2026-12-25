package extensions

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/engine"
)

const testSGLangSpecJSON = `{
	"schema_version": 1,
	"id": "sglang",
	"aliases": ["sglang-server", "sgl"],
	"display_name": "SGLang",
	"description": "Structured Generation Language serving runtime",
	"homepage_url": "https://github.com/sgl-project/sglang",
	"releases_url": "https://github.com/sgl-project/sglang/releases",
	"primary_format": "directory",
	"model_formats": ["directory"],
	"platforms": {
		"linux": ["cuda", "hip", "cpu"]
	},
	"capabilities": {
		"directory_model": true,
		"supports_live_queue": true,
		"supports_agent_bench": true,
		"reports_cached_tokens": true,
		"supports_extra_args": true,
		"supports_formal_extra_args": true,
		"supports_formal_benchmark": true,
		"supports_param_tuning": true,
		"supports_context_tuning": true,
		"supports_service_reuse": true,
		"offline_hub_env": true
	},
	"protocol": {
		"default_adapter_id": "local_openai_v1",
		"formal_adapter_id": "local_openai_v1",
		"health": {
			"path": "/health",
			"allow_models_fallback": true,
			"status_endpoint": "/get_server_info",
			"unload_timeout_ms": 2000
		},
		"version_path": "/get_server_info",
		"queue": {
			"prometheus_path": "/metrics",
			"metric_prefixes": ["sglang:"]
		},
		"reasoning": "chat_template_thinking",
		"serve_binary_hint": "sglang"
	},
	"detection": {
		"serve_binary_names": ["sglang"],
		"standard_paths": {
			"linux": ["/usr/local/bin/sglang"]
		},
		"python_site_markers": ["sglang/launch_server.py"],
		"python_entrypoint_modules": ["sglang.launch_server"],
		"allows_positional_model": false,
		"command_preview_prefix": ["python", "-m", "sglang.launch_server"]
	},
	"hardware": {
		"min_vram_mib": 8192,
		"default_backend": "cuda"
	},
	"launch_args": [
		"-m", "sglang.launch_server",
		"--model-path", "{model_path}",
		"--served-model-name", "{served_model}",
		"--context-length", "{context_size}",
		"--host", "{host}",
		"--port", "{port}"
	],
	"standalone_args": [
		"-m", "sglang.launch_server",
		"--model-path", "{model_path}",
		"--context-length", "{context_size}"
	],
	"context_flags": ["--context-length"],
	"model_option_flags": ["--model-path"],
	"default_env": {
		"SGLANG_DISABLE_TELEMETRY": "1",
		"HF_HUB_OFFLINE": "custom"
	},
	"http_observed": {
		"context_size": {
			"endpoint": "/get_server_info",
			"path": "model_info.context_length"
		},
		"tp_size": {
			"endpoint": "/get_server_info",
			"path": "parallel.tp_size",
			"source": "http_sglang_info"
		},
		"first_device": {
			"endpoint": "/get_server_info",
			"path": "devices.0.name"
		},
		"cuda_graph": {
			"endpoint": "/get_server_info",
			"path": "features.cuda_graph"
		}
	},
	"log_observed": {
		"context_size": {
			"pattern": "(?i)context_len\\s*=\\s*(\\d+)"
		},
		"mem_fraction": {
			"pattern": "(?i)mem_fraction_static\\s*=\\s*([0-9]+(?:\\.[0-9]+)?)",
			"source": "sglang_log"
		}
	}
}`

func TestEngineSpecParseAndDeclarativeDriverFullSGLang(t *testing.T) {
	spec, err := ParseEngineSpec([]byte(testSGLangSpecJSON))
	if err != nil {
		t.Fatalf("ParseEngineSpec(sglang) error: %v", err)
	}
	drv, err := NewDeclarativeDriver(spec)
	if err != nil {
		t.Fatalf("NewDeclarativeDriver(sglang) error: %v", err)
	}
	if err := engine.ValidateDriver(drv); err != nil {
		t.Fatalf("engine.ValidateDriver failed: %v", err)
	}
	if _, err := NewDeclarativeDriver(nil); err == nil {
		t.Fatal("NewDeclarativeDriver(nil) expected error, got nil")
	}
	// Mutating caller's spec after driver creation must not affect the driver.
	spec.Aliases[0] = "mutated"
	spec.LaunchArgs[0] = "mutated"
	spec.DefaultEnv["SGLANG_DISABLE_TELEMETRY"] = "0"

	if drv.ID() != "sglang" {
		t.Fatalf("ID() = %q, want sglang", drv.ID())
	}
	if !slices.Equal(drv.Aliases(), []string{"sglang-server", "sgl"}) {
		t.Fatalf("Aliases() = %v", drv.Aliases())
	}
	meta := drv.Meta()
	if meta.DisplayName != "SGLang" || meta.PrimaryFormat != engine.ModelFormatDirectory {
		t.Fatalf("unexpected Meta: %+v", meta)
	}
	if !slices.Equal(meta.Platforms["linux"], []string{"cuda", "hip", "cpu"}) {
		t.Fatalf("unexpected Platforms: %+v", meta.Platforms)
	}
	caps := drv.Capabilities()
	if !caps.DirectoryModel || !caps.SupportsFormalBenchmark || !caps.OfflineHubEnv || !caps.SupportsAgentBench || !caps.ReportsCachedTokens {
		t.Fatalf("unexpected Capabilities: %+v", caps)
	}
	proto := drv.Protocol()
	if proto.DefaultAdapterID != "local_openai_v1" || proto.Health.Path != "/health" || proto.Reasoning != engine.ReasoningStyleChatTemplateThinking {
		t.Fatalf("unexpected Protocol: %+v", proto)
	}
	det := drv.DetectionSpec()
	if !slices.Equal(det.PythonEntrypointModules, []string{"sglang.launch_server"}) || !slices.Equal(det.StandardPaths["linux"], []string{"/usr/local/bin/sglang"}) {
		t.Fatalf("unexpected DetectionSpec: %+v", det)
	}
	hw := drv.HardwareSpec()
	if hw.MinVRAMMiB != 8192 || hw.DefaultBackend != "cuda" {
		t.Fatalf("unexpected HardwareSpec: %+v", hw)
	}
	if !slices.Equal(drv.ContextFlags(), []string{"--context-length"}) || !slices.Equal(drv.ModelOptionFlags(), []string{"--model-path"}) {
		t.Fatalf("unexpected flag declarations: ctx=%v model=%v", drv.ContextFlags(), drv.ModelOptionFlags())
	}

	// DefaultLaunchEnv merges OfflineHubEnv with explicit DefaultEnv overrides.
	env := drv.DefaultLaunchEnv()
	if env["SGLANG_DISABLE_TELEMETRY"] != "1" || env["TRANSFORMERS_OFFLINE"] != "1" || env["HF_HUB_OFFLINE"] != "custom" {
		t.Fatalf("unexpected DefaultLaunchEnv: %+v", env)
	}

	// Formal launch uses LaunchArgs with explicit {host}/{port}, preserving spaces in ModelPath.
	spacedPath := "/Volumes/My Models/Qwen 3 32B Instruct"
	formalArgs, err := drv.BuildLaunchArgs(engine.LaunchArgRequest{
		ModelPath:   spacedPath,
		ServedModel: "qwen3-32b",
		ContextSize: 32768,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "30000"},
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs(formal) error: %v", err)
	}
	wantFormal := []string{
		"-m", "sglang.launch_server",
		"--model-path", spacedPath,
		"--served-model-name", "qwen3-32b",
		"--context-length", "32768",
		"--host", "127.0.0.1",
		"--port", "30000",
	}
	if !slices.Equal(formalArgs, wantFormal) {
		t.Fatalf("BuildLaunchArgs(formal) = %#v, want %#v", formalArgs, wantFormal)
	}

	// Standalone launch uses StandaloneArgs which omit {host}/{port}, so NetworkArgs are appended.
	standaloneArgs, err := drv.BuildLaunchArgs(engine.LaunchArgRequest{
		ModelPath:   spacedPath,
		ContextSize: 16384,
		NetworkArgs: []string{"--host=0.0.0.0", "--port=30001"},
		Standalone:  true,
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs(standalone) error: %v", err)
	}
	wantStandalone := []string{
		"-m", "sglang.launch_server",
		"--model-path", spacedPath,
		"--context-length", "16384",
		"--host=0.0.0.0", "--port=30001",
	}
	if !slices.Equal(standaloneArgs, wantStandalone) {
		t.Fatalf("BuildLaunchArgs(standalone) = %#v, want %#v", standaloneArgs, wantStandalone)
	}
}

func TestEngineSpecDefaults(t *testing.T) {
	minimal := `{
		"schema_version": 1,
		"id": "custom-engine",
		"display_name": "Custom Engine",
		"launch_args": ["--model", "{model_path}"]
	}`
	spec, err := ParseEngineSpec([]byte(minimal))
	if err != nil {
		t.Fatalf("ParseEngineSpec(minimal) error: %v", err)
	}
	if spec.PrimaryFormat != "directory" || !slices.Equal(spec.ModelFormats, []string{"directory"}) {
		t.Fatalf("unexpected format defaults: primary=%q formats=%v", spec.PrimaryFormat, spec.ModelFormats)
	}
	if spec.Protocol.DefaultAdapterID != "local_openai_v1" || spec.Protocol.Health.Path != "/health" || spec.Protocol.Reasoning != "none" {
		t.Fatalf("unexpected protocol defaults: %+v", spec.Protocol)
	}
}

func TestEngineSpecRejectsInvalidInputs(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantSub string
	}{
		{
			name:    "unknown field",
			raw:     `{"schema_version":1,"id":"sglang","display_name":"SGLang","launch_args":["--model","{model_path}"],"extra_bogus":true}`,
			wantSub: "unknown field",
		},
		{
			name:    "trailing JSON data",
			raw:     `{"schema_version":1,"id":"sglang","display_name":"SGLang","launch_args":["--model","{model_path}"]} {"extra":1}`,
			wantSub: "trailing",
		},
		{
			name:    "wrong schema version",
			raw:     `{"schema_version":2,"id":"sglang","display_name":"SGLang","launch_args":["--model","{model_path}"]}`,
			wantSub: "schema_version",
		},
		{
			name:    "invalid canonical id",
			raw:     `{"schema_version":1,"id":"SGLang!","display_name":"SGLang","launch_args":["--model","{model_path}"]}`,
			wantSub: "canonical id",
		},
		{
			name:    "alias duplicates id",
			raw:     `{"schema_version":1,"id":"sglang","aliases":["sglang"],"display_name":"SGLang","launch_args":["--model","{model_path}"]}`,
			wantSub: "alias",
		},
		{
			name:    "unsupported placeholder in launch_args",
			raw:     `{"schema_version":1,"id":"sglang","display_name":"SGLang","launch_args":["--foo","{unknown_var}"]}`,
			wantSub: "{unknown_var}",
		},
		{
			name:    "unclosed placeholder in standalone_args",
			raw:     `{"schema_version":1,"id":"sglang","display_name":"SGLang","launch_args":["{model_path}"],"standalone_args":["{model_path"]}`,
			wantSub: "unclosed placeholder",
		},
		{
			name:    "unmatched closing brace",
			raw:     `{"schema_version":1,"id":"sglang","display_name":"SGLang","launch_args":["{model_path}}"]}`,
			wantSub: "unmatched '}'",
		},
		{
			name:    "invalid default_env key",
			raw:     `{"schema_version":1,"id":"sglang","display_name":"SGLang","launch_args":["{model_path}"],"default_env":{"1BAD-KEY":"1"}}`,
			wantSub: "default_env",
		},
		{
			name:    "unsupported backend",
			raw:     `{"schema_version":1,"id":"sglang","display_name":"SGLang","platforms":{"linux":["tpu"]},"launch_args":["{model_path}"]}`,
			wantSub: "unsupported backend",
		},
		{
			name:    "unsupported adapter",
			raw:     `{"schema_version":1,"id":"sglang","display_name":"SGLang","protocol":{"default_adapter_id":"grpc_v2"},"launch_args":["{model_path}"]}`,
			wantSub: "default_adapter_id",
		},
		{
			name:    "invalid regex syntax",
			raw:     `{"schema_version":1,"id":"sglang","display_name":"SGLang","launch_args":["{model_path}"],"log_observed":{"ctx":{"pattern":"([0-9+"}}}`,
			wantSub: "invalid RE2 pattern",
		},
		{
			name:    "non-RE2 PCRE lookahead rejected",
			raw:     `{"schema_version":1,"id":"sglang","display_name":"SGLang","launch_args":["{model_path}"],"log_observed":{"ctx":{"pattern":"(?<=ctx=)(\\d+)"}}}`,
			wantSub: "invalid RE2 pattern",
		},
		{
			name:    "regex without capture group rejected",
			raw:     `{"schema_version":1,"id":"sglang","display_name":"SGLang","launch_args":["{model_path}"],"log_observed":{"ctx":{"pattern":"ctx=\\d+"}}}`,
			wantSub: "capture group",
		},
		{
			name:    "empty http_observed dot path segment",
			raw:     `{"schema_version":1,"id":"sglang","display_name":"SGLang","launch_args":["{model_path}"],"http_observed":{"ctx":{"endpoint":"/info","path":"a..b"}}}`,
			wantSub: "invalid dot path",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseEngineSpec([]byte(tc.raw))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestDeclarativeDriverBuildLaunchArgsEdgeCases(t *testing.T) {
	spec, err := ParseEngineSpec([]byte(`{
		"schema_version": 1,
		"id": "demo",
		"display_name": "Demo",
		"launch_args": [
			"--model", "{model_path}",
			"--ctx", "{context_size}",
			"--cfg", "{runtime_config}",
			"--work", "{working_dir}",
			"--listen={host}:{port}"
		]
	}`))
	if err != nil {
		t.Fatalf("ParseEngineSpec: %v", err)
	}
	drv, err := NewDeclarativeDriver(spec)
	if err != nil {
		t.Fatalf("NewDeclarativeDriver: %v", err)
	}

	// Empty ContextSize and RuntimeConfig drop their paired preceding flags;
	// literal "{port}" inside ModelPath is NOT double-substituted; spaces preserved.
	args, err := drv.BuildLaunchArgs(engine.LaunchArgRequest{
		ModelPath:        "/data/my model/{port}/weights",
		WorkingDirectory: "/var/tmp/work dir",
		ContextSize:      0,
		RuntimeConfig:    "",
		NetworkArgs:      []string{"--host=127.0.0.1", "--port=9090"},
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs: %v", err)
	}
	want := []string{
		"--model", "/data/my model/{port}/weights",
		"--work", "/var/tmp/work dir",
		"--listen=127.0.0.1:9090",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("BuildLaunchArgs = %#v, want %#v", args, want)
	}
}

func TestDeclarativeDriverEvidenceExtraction(t *testing.T) {
	spec, err := ParseEngineSpec([]byte(testSGLangSpecJSON))
	if err != nil {
		t.Fatalf("ParseEngineSpec: %v", err)
	}
	drv, err := NewDeclarativeDriver(spec)
	if err != nil {
		t.Fatalf("NewDeclarativeDriver: %v", err)
	}

	// 1. RequestedParams: ExpectedCtx fallback and CLI flag overrides (both separate and = forms).
	reqFallback := drv.ExtractRequestedParams(engine.RequestedParamsInput{
		ExpectedCtx: 8192,
		HasCtx:      true,
	})
	if reqFallback["context_size"] != "8192" {
		t.Fatalf("ExpectedCtx fallback = %+v, want context_size=8192", reqFallback)
	}
	reqSpace := drv.ExtractRequestedParams(engine.RequestedParamsInput{
		Args:        []string{"--model-path", "/m", "--context-length", "16384"},
		ExpectedCtx: 8192,
		HasCtx:      true,
	})
	if reqSpace["context_size"] != "16384" {
		t.Fatalf("CLI space override = %+v, want 16384", reqSpace)
	}
	reqEq := drv.ExtractRequestedParams(engine.RequestedParamsInput{
		Args: []string{"--context-length=65536"},
	})
	if reqEq["context_size"] != "65536" {
		t.Fatalf("CLI = form = %+v, want 65536", reqEq)
	}

	// 2. HTTPObserved: supports both InferYard {available, body} envelope (JSON string) and direct map,
	//    nested maps, array index lookup, float/int/bool/string scalars, and unavailable endpoints.
	if emptyHTTP := drv.ExtractHTTPObservedParams(engine.HTTPObservedInput{}); emptyHTTP == nil || len(emptyHTTP) != 0 {
		t.Fatalf("empty HTTPObserved = %#v, want empty non-nil map", emptyHTTP)
	}
	bodyJSON := `{
		"model_info": {"context_length": 32768},
		"parallel": {"tp_size": 4},
		"devices": [{"name": "H100-80GB"}, {"name": "H100-80GB"}],
		"features": {"cuda_graph": true}
	}`
	httpObs := drv.ExtractHTTPObservedParams(engine.HTTPObservedInput{
		Endpoints: map[string]any{
			"/get_server_info": map[string]any{
				"available": true,
				"body":      bodyJSON,
			},
		},
	})
	wantHTTP := map[string]engine.ObservedParam{
		"context_size": {Value: "32768", Source: "http_get_server_info"},
		"tp_size":      {Value: "4", Source: "http_sglang_info"},
		"first_device": {Value: "H100-80GB", Source: "http_get_server_info"},
		"cuda_graph":   {Value: "true", Source: "http_get_server_info"},
	}
	for k, want := range wantHTTP {
		if got := httpObs[k]; got != want {
			t.Errorf("httpObs[%q] = %+v, want %+v", k, got, want)
		}
	}

	// Direct unmarshaled JSON map (float64 numbers + []any) also works.
	var directPayload map[string]any
	if err := json.Unmarshal([]byte(bodyJSON), &directPayload); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	directObs := drv.ExtractHTTPObservedParams(engine.HTTPObservedInput{
		Endpoints: map[string]any{"/get_server_info": directPayload},
	})
	if directObs["context_size"].Value != "32768" || directObs["first_device"].Value != "H100-80GB" {
		t.Fatalf("direct payload extraction failed: %+v", directObs)
	}

	// Unavailable endpoint returns empty map.
	unavailObs := drv.ExtractHTTPObservedParams(engine.HTTPObservedInput{
		Endpoints: map[string]any{
			"/get_server_info": map[string]any{"available": false, "body": bodyJSON},
		},
	})
	if len(unavailObs) != 0 {
		t.Fatalf("unavailable endpoint should yield empty map, got %+v", unavailObs)
	}

	// 3. LogObserved: extracts last RE2 capture group match with default & custom source.
	if emptyLog := drv.ExtractLogObservedParams(engine.LogObservedInput{}); emptyLog == nil || len(emptyLog) != 0 {
		t.Fatalf("empty LogObserved = %#v, want empty non-nil map", emptyLog)
	}
	logObs := drv.ExtractLogObservedParams(engine.LogObservedInput{
		RawLog: "INFO init: context_len = 8192 mem_fraction_static=0.80\nINFO ready: context_len = 32768 mem_fraction_static = 0.88\n",
	})
	if got := logObs["context_size"]; got != (engine.ObservedParam{Value: "32768", Source: "startup_log"}) {
		t.Fatalf("logObs[context_size] = %+v, want {32768 startup_log}", got)
	}
	if got := logObs["mem_fraction"]; got != (engine.ObservedParam{Value: "0.88", Source: "sglang_log"}) {
		t.Fatalf("logObs[mem_fraction] = %+v, want {0.88 sglang_log}", got)
	}
}
