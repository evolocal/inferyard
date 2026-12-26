package engine

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const MinMLXVLMVersion = "0.8.4"

type mlxLMDriver struct{}

var (
	reMLXFormalLine = regexp.MustCompile(`\[inferyard-mlx-formal\]\s+max_model_len=(\d+)\s+verified_tuning=(\{[^\r\n]*\})`)
	mlxTuningKeys   = []string{"kv_bits", "kv_group_size", "quantized_kv_start", "prefill_step_size", "max_kv_size"}
)

func (*mlxLMDriver) ID() string        { return "mlx-lm" }
func (*mlxLMDriver) Aliases() []string { return []string{"mlx_lm", "mlx"} }

func (*mlxLMDriver) Meta() Metadata {
	return Metadata{
		ID:               "mlx-lm",
		DisplayName:      "mlx-lm",
		Description:      "Apple Silicon MLX Python inference server (mlx-lm & mlx-vlm)",
		ModelFormats:     []ModelFormat{ModelFormatDirectory},
		PrimaryFormat:    ModelFormatDirectory,
		HomepageURL:      "https://github.com/ml-explore/mlx-lm",
		ReleasesURL:      "https://github.com/ml-explore/mlx-lm/releases",
		CatalogSortOrder: 20,
		Platforms:        map[string][]string{"darwin": {"metal"}},
	}
}

func (*mlxLMDriver) Capabilities() Capabilities {
	return Capabilities{
		DirectoryModel:          true,
		SupportsLiveQueue:       true,
		SupportsAgentBench:      true,
		SupportsExtraArgs:       true,
		SupportsFormalExtraArgs: false,
		SupportsFormalMode:      true,
		SupportsFormalBenchmark: true,
		SupportsParamTuning:     true,
		SupportsNativeAutoTune:  true,
		SupportsContextTuning:   false,
		SupportsServiceReuse:    false,
		SupportsWebUI:           false,
		OfflineHubEnv:           true,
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

func StandaloneMLXMaxTokens(ctxSize int) int {
	if ctxSize <= 0 {
		return 8192
	}
	target := max(4096, min(16384, ctxSize/4))
	if ctxSize < target {
		return ctxSize
	}
	return target
}

func (*mlxLMDriver) BuildLaunchArgs(req LaunchArgRequest) ([]string, error) {
	if req.Standalone {
		mod := "mlx_lm.server"
		if req.UseMLXVLM {
			mod = "mlx_vlm.server"
		}
		args := []string{"-m", mod, "--model", req.ModelPath, "--max-tokens", strconv.Itoa(StandaloneMLXMaxTokens(req.ContextSize))}
		if !req.UseMLXVLM {
			args = append(args, "--temp", "0.6")
		}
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
		Strategy:             UpdateStrategyManagedVenv,
		UpgradePlatforms:     []string{"darwin/arm64"},
		VenvPackage:          "mlx-lm",
		CompanionPackages:    []string{"mlx-vlm", "tiktoken"},
		MinCompanionVersions: map[string]string{"mlx-vlm": MinMLXVLMVersion},
		PyPIPackage:          "mlx-lm",
		RequiresInUseGuard:   true,
	}
}

func (*mlxLMDriver) TuningSpec() TuningSpec {
	return TuningSpec{
		Supported:                 true,
		SectionTitleKey:           "services.params.tuning.mlx_title",
		HideInFormalMode:          true,
		SweepMaxContextSize:       32768,
		StructuralColdCacheReason: "formal_server_no_prompt_cache_reuse",
		ExtraCompareKeys:          mlxTuningKeys,
		KVQuantRules: []KVQuantRule{
			{Flags: []string{"--kv-bits"}, ObservedKey: "kv_bits", ReasonPrefix: "mlx_kv_bits:"},
		},
	}
}

func (*mlxLMDriver) AutoTuneSpec() AutoTuneSpec {
	return AutoTuneSpec{
		Supported:               true,
		SourceID:                "mlx_lm_auto",
		UsesOverlayConfig:       false,
		SupportsAllowSmallDiffs: false,
		SupportsAllowLossy:      true,
		DefaultPresetName:       "mlx-lm-tuned",
	}
}

func (*mlxLMDriver) DetectionSpec() DetectionSpec {
	return DetectionSpec{
		PythonSiteMarkers:       []string{"mlx_lm"},
		PythonEntrypointModules: []string{"mlx_lm.server", "mlx_vlm.server"},
		CommandPreviewPrefix:    []string{"python", "-m", "mlx_lm.server", "--model", "<model>"},
	}
}

func (*mlxLMDriver) HardwareSpec() HardwareSpec {
	return HardwareSpec{
		AppleSiliconOnly: true,
		DefaultBackend:   "metal",
	}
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
