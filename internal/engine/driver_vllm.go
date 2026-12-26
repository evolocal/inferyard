package engine

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type vllmDriver struct{}

var (
	reVLLMMaxLen  = regexp.MustCompile(`(?i)\bmax_model_len\s*[=:]\s*(\d+)`)
	reVLLMGPUUtil = regexp.MustCompile(`(?i)\bgpu_memory_utilization\s*[=:]\s*([0-9]+(?:\.[0-9]+)?)`)
	reVLLMKVDtype = regexp.MustCompile(`(?i)\bkv_cache_dtype\s*[=:]\s*['"]?([A-Za-z0-9_.-]+)['"]?`)
	reVLLMTP      = regexp.MustCompile(`(?i)\btensor_parallel_size\s*[=:]\s*(\d+)`)
	reVLLMMaxSeqs = regexp.MustCompile(`(?i)\bmax_num_seqs\s*[=:]\s*(\d+)`)
)

func (*vllmDriver) ID() string        { return "vllm" }
func (*vllmDriver) Aliases() []string { return []string{"vllm-metal"} }

func (*vllmDriver) Meta() Metadata {
	return Metadata{
		ID:                  "vllm",
		DisplayName:         "vLLM",
		Description:         "High-throughput paged-attention LLM serving engine",
		ModelFormats:        []ModelFormat{ModelFormatDirectory},
		PrimaryFormat:       ModelFormatDirectory,
		HomepageURL:         "https://github.com/vllm-project/vllm",
		ReleasesURL:         "https://github.com/vllm-project/vllm/releases",
		CatalogSortOrder:    40,
		Platforms:           map[string][]string{"darwin": {"metal"}, "linux": {"cuda"}},
		BackendDisplayNames: map[string]string{"metal": "vllm-metal"},
	}
}

func (*vllmDriver) Capabilities() Capabilities {
	return Capabilities{
		DirectoryModel:          true,
		SupportsLiveQueue:       true,
		SupportsAgentBench:      true,
		ReportsCachedTokens:     true,
		SupportsExtraArgs:       true,
		SupportsFormalExtraArgs: true,
		SupportsFormalBenchmark: true,
		SupportsParamTuning:     true,
		SupportsNativeAutoTune:  true,
		SupportsContextTuning:   true,
		SupportsMemoryBarKV:     true,
		SupportsServiceReuse:    true,
		SupportsWebUI:           true,
		RequiresLoopbackHostIP:  true,
		OfflineHubEnv:           true,
	}
}

func (*vllmDriver) Protocol() ProtocolSpec {
	return ProtocolSpec{
		DefaultAdapterID: "local_openai_v1",
		FormalAdapterID:  "local_openai_v1",
		Health:           HealthProbeSpec{Path: "/health", AllowModelsFallback: true},
		VersionPath:      "/version",
		Queue:            QueueMetricsSpec{PrometheusPath: "/metrics", MetricPrefixes: []string{"vllm:"}},
		Reasoning:        ReasoningStyleChatTemplateThinking,
		ServeBinaryHint:  "vllm",
	}
}

func (*vllmDriver) DefaultLaunchEnv() map[string]string {
	env := offlineHubEnv()
	env["VLLM_NO_USAGE_STATS"] = "1"
	return env
}

const vllmMaxConfigBytes = 256 * 1024

func InferVLLMToolCallParser(modelPath string) string {
	trimmed := strings.TrimSpace(modelPath)
	if trimmed == "" {
		return ""
	}
	cfg := readBoundedJSONObject(filepath.Join(trimmed, "config.json"), vllmMaxConfigBytes)
	if len(cfg) == 0 {
		return ""
	}
	modelType, _ := cfg["model_type"].(string)
	vocabSize, _ := asInt64(cfg["vocab_size"])
	if tc, ok := asMap(cfg["text_config"]); ok {
		if modelType == "" {
			modelType, _ = tc["model_type"].(string)
		}
		if vocabSize == 0 {
			vocabSize, _ = asInt64(tc["vocab_size"])
		}
	}
	switch strings.ToLower(strings.TrimSpace(modelType)) {
	case "qwen2", "qwen2_moe", "qwen2_5_vl", "qwen3", "qwen3_moe", "qwen3_vl", "qwen3_vl_moe":
		return "hermes"
	case "llama", "mllama":
		if vocabSize >= 128000 {
			return "llama3_json"
		}
		return ""
	case "llama4":
		return "llama4_json"
	case "mistral", "mixtral":
		return "mistral"
	case "deepseek_v3":
		return "deepseek_v3"
	default:
		return ""
	}
}

func (*vllmDriver) BuildLaunchArgs(req LaunchArgRequest) ([]string, error) {
	useEager := req.VLLMEager || req.Backend == "cpu" || req.System == "Darwin"
	gpuMemUtil := "0.40"
	if req.Standalone && req.Backend != "cpu" {
		gpuMemUtil = "0.85"
	}
	args := []string{
		"-m", "vllm.entrypoints.openai.api_server",
		"--model", req.ModelPath,
		"--max-model-len", strconv.Itoa(req.ContextSize),
	}
	if !req.Standalone {
		args = append(args, "--max-num-seqs", "1")
	}
	if useEager {
		args = append(args, "--enforce-eager")
	}
	args = append(args, "--gpu-memory-utilization", gpuMemUtil)
	if req.Standalone {
		if parser := InferVLLMToolCallParser(req.ModelPath); parser != "" {
			args = append(args, "--enable-auto-tool-choice", "--tool-call-parser", parser)
		}
	}
	args = append(args, "--served-model-name", req.ServedModel)
	return append(args, req.NetworkArgs...), nil
}

func (*vllmDriver) ContextFlags() []string     { return []string{"--max-model-len"} }
func (*vllmDriver) ModelOptionFlags() []string { return []string{"--model"} }

func (*vllmDriver) UpdateSpec() UpdateSpec {
	return UpdateSpec{
		Strategy:           UpdateStrategyManagedVenv,
		UpgradePlatforms:   []string{"linux/amd64"},
		VenvPackage:        "vllm",
		PyPIPackage:        "vllm",
		GitHubRepos:        []string{"vllm-project/vllm-metal"},
		RequiresInUseGuard: true,
	}
}

func (*vllmDriver) TuningSpec() TuningSpec {
	return TuningSpec{
		Supported:       true,
		SectionTitleKey: "services.params.tuning.vllm_title",
		KVQuantRules: []KVQuantRule{
			{
				Flags:          []string{"--kv-cache-dtype"},
				ObservedKey:    "kv_cache_dtype",
				ReasonPrefix:   "kv_cache_quantized:",
				LosslessValues: []string{"auto", "fp16", "bfloat16", "bf16", "float16", "f16", "f32", "float32"},
			},
		},
	}
}

func (*vllmDriver) AutoTuneSpec() AutoTuneSpec {
	return AutoTuneSpec{
		Supported:               true,
		SourceID:                "vllm_auto",
		UsesOverlayConfig:       false,
		SupportsAllowSmallDiffs: false,
		SupportsAllowLossy:      true,
		DefaultPresetName:       "vllm-tuned",
	}
}

func (*vllmDriver) DetectionSpec() DetectionSpec {
	return DetectionSpec{
		ServeBinaryNames:        []string{"vllm"},
		PythonSiteMarkers:       []string{"vllm/entrypoints/openai/api_server.py"},
		PythonEntrypointModules: []string{"vllm.entrypoints.openai.api_server"},
		AllowsPositionalModel:   true,
		CommandPreviewPrefix:    []string{"vllm", "serve", "<model>"},
	}
}

func (*vllmDriver) HardwareSpec() HardwareSpec {
	return HardwareSpec{
		SupportsAppleMetalVenv: true,
	}
}

func (*vllmDriver) ExtractRequestedParams(in RequestedParamsInput) map[string]string {
	out := map[string]string{}
	if in.HasCtx && in.ExpectedCtx > 0 {
		out["context_size"] = strconv.FormatInt(in.ExpectedCtx, 10)
	}
	extractFlagTable(in.Args, map[string][]string{
		"context_size":           {"--max-model-len"},
		"gpu_memory_utilization": {"--gpu-memory-utilization"},
		"kv_cache_dtype":         {"--kv-cache-dtype"},
		"tensor_parallel_size":   {"-tp", "--tensor-parallel-size"},
		"max_num_seqs":           {"--max-num-seqs"},
	}, nil, nil, out)
	return out
}

func (*vllmDriver) ExtractHTTPObservedParams(_ HTTPObservedInput) map[string]ObservedParam {
	return map[string]ObservedParam{}
}

func (*vllmDriver) ExtractLogObservedParams(in LogObservedInput) map[string]ObservedParam {
	out := map[string]ObservedParam{}
	if strings.TrimSpace(in.RawLog) == "" {
		return out
	}
	setLog := func(key, val string) {
		if v := strings.TrimSpace(val); v != "" {
			out[key] = ObservedParam{Value: v, Source: "startup_log"}
		}
	}
	if m := lastSubmatch(reVLLMMaxLen, in.RawLog); m != "" {
		setLog("context_size", m)
	}
	if m := lastSubmatch(reVLLMGPUUtil, in.RawLog); m != "" {
		setLog("gpu_memory_utilization", m)
	}
	if m := lastSubmatch(reVLLMKVDtype, in.RawLog); m != "" {
		setLog("kv_cache_dtype", strings.ToLower(m))
	}
	if m := lastSubmatch(reVLLMTP, in.RawLog); m != "" {
		setLog("tensor_parallel_size", m)
	}
	if m := lastSubmatch(reVLLMMaxSeqs, in.RawLog); m != "" {
		setLog("max_num_seqs", m)
	}
	return out
}
