package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// --- mlx-lm ---

type mlxLMDriver struct{}

var reMLXFormalLine = regexp.MustCompile(`\[inferyard-mlx-formal\]\s+max_model_len=(\d+)\s+verified_tuning=(\{[^\r\n]*\})`)

func (*mlxLMDriver) ID() string        { return "mlx-lm" }
func (*mlxLMDriver) Aliases() []string { return []string{"mlx_lm"} }

func (*mlxLMDriver) Meta() Metadata {
	return Metadata{
		ID:            "mlx-lm",
		DisplayName:   "mlx-lm",
		Description:   "Apple Silicon MLX Python inference server (mlx-lm & mlx-vlm)",
		ModelFormats:  []ModelFormat{ModelFormatDirectory},
		PrimaryFormat: ModelFormatDirectory,
		HomepageURL:   "https://github.com/ml-explore/mlx-lm",
		ReleasesURL:   "https://github.com/ml-explore/mlx-lm/releases",
		Platforms:     map[string][]string{"darwin": {"metal"}},
	}
}

func (*mlxLMDriver) Capabilities() Capabilities {
	return Capabilities{
		DirectoryModel:      true,
		SupportsLiveQueue:   true,
		SupportsExtraArgs:   true,
		SupportsParamTuning: true,
		OfflineHubEnv:       true,
	}
}

func (*mlxLMDriver) Protocol() ProtocolSpec {
	return ProtocolSpec{
		DefaultAdapterID: "local_openai_v1",
		FormalAdapterID:  "local_openai_v1",
		Health:           HealthProbeSpec{Path: "/health", AllowModelsFallback: true, PreloadFailureKey: "preload_failures"},
		VersionPath:      "/version",
		Queue:            QueueMetricsSpec{PrometheusPath: "/metrics", MetricPrefixes: []string{"engine_fit:"}},
		Reasoning:        ReasoningStyleChatTemplateThinking,
		ServeBinaryHint:  "mlx_lm.server",
	}
}

func (*mlxLMDriver) DefaultLaunchEnv() map[string]string { return offlineHubEnv() }

func (*mlxLMDriver) BuildLaunchArgs(req LaunchArgRequest) ([]string, error) {
	if req.Standalone {
		mod := "mlx_lm.server"
		if req.UseMLXVLM {
			mod = "mlx_vlm.server"
		}
		args := []string{"-m", mod, "--model", req.ModelPath}
		return append(args, req.NetworkArgs...), nil
	}
	if strings.TrimSpace(req.ServerScriptPath) == "" {
		return nil, fmt.Errorf("mlx-lm formal launch requires materialized ServerScriptPath")
	}
	args := []string{
		req.ServerScriptPath,
		"--model", req.ModelPath,
		"--max-model-len", strconv.Itoa(req.ContextSize),
		"--served-model-name", req.ServedModel,
	}
	return append(args, req.NetworkArgs...), nil
}

func (*mlxLMDriver) ContextFlags() []string     { return []string{"--max-model-len"} }
func (*mlxLMDriver) ModelOptionFlags() []string { return []string{"--model"} }

func (*mlxLMDriver) UpdateSpec() UpdateSpec {
	return UpdateSpec{
		Strategy:           UpdateStrategyManagedVenv,
		UpgradePlatforms:   []string{"darwin/arm64"},
		VenvPackage:        "mlx-lm",
		CompanionPackages:  []string{"mlx-vlm", "tiktoken"},
		PyPIPackage:        "mlx-lm",
		RequiresInUseGuard: true,
	}
}

func (*mlxLMDriver) TuningSpec() TuningSpec {
	return TuningSpec{Supported: true, SectionTitleKey: "services.params.tuning.mlx_title", HideInFormalMode: true}
}

func (*mlxLMDriver) ExtractRequestedParams(in RequestedParamsInput) map[string]string {
	out := map[string]string{}
	if in.HasCtx && in.ExpectedCtx > 0 {
		out["context_size"] = strconv.FormatInt(in.ExpectedCtx, 10)
	}
	extractFlagTable(in.Args, map[string][]string{
		"context_size":       {"--max-model-len"},
		"kv_bits":            {"--kv-bits"},
		"kv_group_size":      {"--kv-group-size"},
		"quantized_kv_start": {"--quantized-kv-start"},
		"prefill_step_size":  {"--prefill-step-size"},
		"max_kv_size":        {"--max-kv-size"},
	}, nil, nil, out)
	return out
}

var mlxTuningKeys = []string{"kv_bits", "kv_group_size", "quantized_kv_start", "prefill_step_size", "max_kv_size"}

func (*mlxLMDriver) ExtractHTTPObservedParams(in HTTPObservedInput) map[string]ObservedParam {
	out := map[string]ObservedParam{}
	body := decodeEndpointJSON(in.Endpoints["/version"])
	if len(body) == 0 {
		return out
	}
	if ml, ok := asInt64(body["max_model_len"]); ok && ml > 0 {
		out["context_size"] = ObservedParam{Value: strconv.FormatInt(ml, 10), Source: "http_version"}
	}
	if vt, ok := asMap(body["verified_tuning"]); ok {
		for _, k := range mlxTuningKeys {
			if n, ok := asInt64(vt[k]); ok {
				out[k] = ObservedParam{Value: strconv.FormatInt(n, 10), Source: "http_version"}
			}
		}
	}
	return out
}

func (*mlxLMDriver) ExtractLogObservedParams(in LogObservedInput) map[string]ObservedParam {
	out := map[string]ObservedParam{}
	if strings.TrimSpace(in.RawLog) == "" {
		return out
	}
	matches := reMLXFormalLine.FindAllStringSubmatch(in.RawLog, -1)
	if len(matches) == 0 {
		return out
	}
	last := matches[len(matches)-1]
	if v := strings.TrimSpace(last[1]); v != "" {
		out["context_size"] = ObservedParam{Value: v, Source: "startup_log"}
	}
	var tuning map[string]any
	dec := json.NewDecoder(strings.NewReader(last[2]))
	dec.UseNumber()
	if err := dec.Decode(&tuning); err == nil {
		for _, k := range mlxTuningKeys {
			if n, ok := asInt64(tuning[k]); ok {
				out[k] = ObservedParam{Value: strconv.FormatInt(n, 10), Source: "startup_log"}
			}
		}
	}
	return out
}

// --- vLLM ---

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
		ID:            "vllm",
		DisplayName:   "vLLM",
		Description:   "High-throughput paged-attention LLM serving engine",
		ModelFormats:  []ModelFormat{ModelFormatDirectory},
		PrimaryFormat: ModelFormatDirectory,
		HomepageURL:   "https://github.com/vllm-project/vllm",
		ReleasesURL:   "https://github.com/vllm-project/vllm/releases",
		Platforms:     map[string][]string{"darwin": {"metal"}, "linux": {"cuda"}},
	}
}

func (*vllmDriver) Capabilities() Capabilities {
	return Capabilities{
		DirectoryModel:      true,
		SupportsLiveQueue:   true,
		SupportsExtraArgs:   true,
		SupportsParamTuning: true,
		OfflineHubEnv:       true,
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

func (*vllmDriver) BuildLaunchArgs(req LaunchArgRequest) ([]string, error) {
	useEager := req.VLLMEager || req.Backend == "cpu" || req.System == "Darwin"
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
	args = append(args, "--gpu-memory-utilization", "0.40", "--served-model-name", req.ServedModel)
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
	return TuningSpec{Supported: true, SectionTitleKey: "services.params.tuning.vllm_title"}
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

// --- NInfer ---

type ninferDriver struct{}

var (
	errNInferFormalUnsupported = errors.New("local_engine_family_unsupported")
	reNInferKVDtype            = regexp.MustCompile(`(?i)\bkv[_-]dtype\s*[=:]\s*([A-Za-z0-9_.-]+)`)
	reNInferMaxCtx             = regexp.MustCompile(`(?i)\bmax[_-]context\s*[=:]\s*(\d+)`)
	reNInferDraft              = regexp.MustCompile(`(?i)\bdraft[_-]tokens\s*[=:]\s*(\d+)`)
)

func (*ninferDriver) ID() string        { return "ninfer" }
func (*ninferDriver) Aliases() []string { return nil }

func (*ninferDriver) Meta() Metadata {
	return Metadata{
		ID:            "ninfer",
		DisplayName:   "NInfer",
		Description:   "Native Windows CUDA .ninfer container inference engine",
		ModelFormats:  []ModelFormat{ModelFormatNInfer},
		PrimaryFormat: ModelFormatNInfer,
		HomepageURL:   "https://github.com/kvmem/kvmem",
		ReleasesURL:   "https://github.com/kvmem/kvmem/releases",
		Platforms:     map[string][]string{"windows": {"cuda"}},
	}
}

func (*ninferDriver) Capabilities() Capabilities {
	return Capabilities{SupportsExtraArgs: true}
}

func (*ninferDriver) Protocol() ProtocolSpec {
	return ProtocolSpec{
		DefaultAdapterID: "local_openai_v1",
		FormalAdapterID:  "ninfer",
		Health:           HealthProbeSpec{Path: "/health", AllowModelsFallback: true},
		VersionPath:      "/lab/v1/info",
		Reasoning:        ReasoningStyleChatTemplateThinking,
		ServeBinaryHint:  "ninfer-serve",
	}
}

func (*ninferDriver) BuildLaunchArgs(req LaunchArgRequest) ([]string, error) {
	if !req.Standalone {
		return nil, errNInferFormalUnsupported
	}
	args := []string{
		req.ModelPath,
		"--max-context", strconv.Itoa(req.ContextSize),
		"--model-id", req.ServedModel,
		"--kv-dtype", "int8",
	}
	if req.HasMTP {
		args = append(args, "--spec", "mtp", "--draft-tokens", "4", "--adaptive-mtp")
	}
	return append(args, req.NetworkArgs...), nil
}

func (*ninferDriver) ContextFlags() []string     { return []string{"--max-context"} }
func (*ninferDriver) ModelOptionFlags() []string { return nil }

func (*ninferDriver) UpdateSpec() UpdateSpec {
	return UpdateSpec{
		Strategy:           UpdateStrategyDirectBinary,
		UpgradePlatforms:   []string{"windows/amd64"},
		GitHubRepos:        []string{"kvmem/kvmem"},
		RequiresInUseGuard: true,
	}
}

func (*ninferDriver) TuningSpec() TuningSpec { return TuningSpec{} }

func (*ninferDriver) ExtractRequestedParams(in RequestedParamsInput) map[string]string {
	out := map[string]string{}
	if in.HasCtx && in.ExpectedCtx > 0 {
		out["context_size"] = strconv.FormatInt(in.ExpectedCtx, 10)
	}
	extractFlagTable(in.Args, map[string][]string{
		"context_size": {"--max-context"},
		"kv_dtype":     {"--kv-dtype"},
		"draft_tokens": {"--draft-tokens"},
	}, nil, nil, out)
	return out
}

func (*ninferDriver) ExtractHTTPObservedParams(_ HTTPObservedInput) map[string]ObservedParam {
	return map[string]ObservedParam{}
}

func (*ninferDriver) ExtractLogObservedParams(in LogObservedInput) map[string]ObservedParam {
	out := map[string]ObservedParam{}
	if strings.TrimSpace(in.RawLog) == "" {
		return out
	}
	setLog := func(key, val string) {
		if v := strings.TrimSpace(val); v != "" {
			out[key] = ObservedParam{Value: v, Source: "startup_log"}
		}
	}
	if m := lastSubmatch(reNInferMaxCtx, in.RawLog); m != "" {
		setLog("context_size", m)
	}
	if m := lastSubmatch(reNInferKVDtype, in.RawLog); m != "" {
		setLog("kv_dtype", strings.ToLower(m))
	}
	if m := lastSubmatch(reNInferDraft, in.RawLog); m != "" {
		setLog("draft_tokens", m)
	}
	return out
}
