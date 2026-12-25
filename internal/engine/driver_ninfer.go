package engine

import (
	"regexp"
	"strconv"
	"strings"
)

type ninferDriver struct{}

var (
	reNInferKVDtype = regexp.MustCompile(`(?i)\bkv[_-]dtype\s*[=:]\s*([A-Za-z0-9_.-]+)`)
	reNInferMaxCtx  = regexp.MustCompile(`(?i)\bmax[_-]context\s*[=:]\s*(\d+)`)
	reNInferDraft   = regexp.MustCompile(`(?i)\bdraft[_-]tokens\s*[=:]\s*(\d+)`)
)

func (*ninferDriver) ID() string        { return "ninfer" }
func (*ninferDriver) Aliases() []string { return nil }

func (*ninferDriver) Meta() Metadata {
	return Metadata{
		ID:               "ninfer",
		DisplayName:      "NInfer",
		Description:      "Native Windows CUDA .ninfer container inference engine",
		ModelFormats:     []ModelFormat{ModelFormatNInfer},
		PrimaryFormat:    ModelFormatNInfer,
		HomepageURL:      "https://github.com/iamwavecut/ninfer-all",
		ReleasesURL:      "https://github.com/iamwavecut/ninfer-all/releases",
		CatalogSortOrder: 70,
		Platforms:        map[string][]string{"windows": {"cuda"}},
	}
}

func (*ninferDriver) Capabilities() Capabilities {
	return Capabilities{
		SupportsLiveQueue:       true,
		SupportsAgentBench:      true,
		SupportsExtraArgs:       true,
		SupportsFormalExtraArgs: true,
		SupportsFormalBenchmark: true,
		SupportsContextTuning:   true,
		SupportsServiceReuse:    false,
		SupportsWebUI:           true,
	}
}

func (*ninferDriver) Protocol() ProtocolSpec {
	return ProtocolSpec{
		DefaultAdapterID: "local_openai_v1",
		FormalAdapterID:  "local_openai_v1",
		Health:           HealthProbeSpec{Path: "/health", AllowModelsFallback: true},
		VersionPath:      "/health",
		Queue:            QueueMetricsSpec{PrometheusPath: "/metrics", MetricPrefixes: []string{"llamacpp:"}},
		Reasoning:        ReasoningStyleChatTemplateThinking,
		ServeBinaryHint:  "ninfer-serve",
	}
}

func (*ninferDriver) BuildLaunchArgs(req LaunchArgRequest) ([]string, error) {
	args := []string{
		req.ModelPath,
		"--max-context", strconv.Itoa(req.ContextSize),
		"--model-id", req.ServedModel,
		"--kv-dtype", "int8",
	}
	if !req.Standalone && req.ContextSize <= 4096 {
		args = append(args, "--host-cache-mib", "1024")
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
		GitHubRepos:        []string{"iamwavecut/ninfer-all"},
		RequiresInUseGuard: true,
	}
}

func (*ninferDriver) TuningSpec() TuningSpec {
	return TuningSpec{
		KVQuantRules: []KVQuantRule{
			{
				Flags:          []string{"--kv-dtype"},
				ObservedKey:    "kv_dtype",
				ReasonPrefix:   "kv_cache_quantized:",
				LosslessValues: []string{"f16", "fp16", "bf16", "f32"},
			},
		},
	}
}

func (*ninferDriver) DetectionSpec() DetectionSpec {
	return DetectionSpec{
		ServeBinaryNames:      []string{"ninfer-serve", "ninfer-serve.exe", "ninfer-kvmem-server", "ninfer-kvmem-server.exe"},
		AllowsPositionalModel: true,
		CommandPreviewPrefix:  []string{"ninfer-serve", "<model>"},
	}
}

func (*ninferDriver) HardwareSpec() HardwareSpec {
	return HardwareSpec{
		MinVRAMMiB:         7680,
		SupportedGPUSeries: []string{"gtx16", "rtx20", "rtx30", "rtx40", "rtx50"},
		DefaultBackend:     "cuda",
	}
}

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
