package engine

import (
	"regexp"
	"strconv"
	"strings"
)

type llamaCppDriver struct{}

var (
	reLlamaNCtx            = regexp.MustCompile(`(?i)\bn_ctx(?:_per_seq|_slot)?\s*=\s*(\d+)`)
	reLlamaNCtxSlot        = regexp.MustCompile(`(?i)\bn_ctx_slot\s*=\s*(\d+)`)
	reLlamaNSlots          = regexp.MustCompile(`(?i)\bn_slots\s*=\s*(\d+)`)
	reLlamaNBatch          = regexp.MustCompile(`(?i)\bn_batch\s*=\s*(\d+)`)
	reLlamaNUbatch         = regexp.MustCompile(`(?i)\bn_ubatch\s*=\s*(\d+)`)
	reLlamaFlashAttn       = regexp.MustCompile(`(?i)\bflash_attn\s*=\s*([A-Za-z0-9_]+)`)
	reLlamaTypeK           = regexp.MustCompile(`(?i)\b(?:type_k|cache_type_k|k_type)\s*=\s*([A-Za-z0-9_]+)`)
	reLlamaTypeV           = regexp.MustCompile(`(?i)\b(?:type_v|cache_type_v|v_type)\s*=\s*([A-Za-z0-9_]+)`)
	reLlamaKVBracketK      = regexp.MustCompile(`(?i)(?:KV self size|llama_kv_cache[^:\r\n]*:\s*size)\s*=[^\r\n]*?\bK\s*\(([A-Za-z0-9_]+)\)`)
	reLlamaKVBracketV      = regexp.MustCompile(`(?i)(?:KV self size|llama_kv_cache[^:\r\n]*:\s*size)\s*=[^\r\n]*?\bV\s*\(([A-Za-z0-9_]+)\)`)
	reLlamaOffload         = regexp.MustCompile(`(?i)offloaded\s+(\d+)\s*/\s*(\d+)\s+layers\s+to\s+GPU`)
	reLlamaDraftModel      = regexp.MustCompile(`(?i)loading draft model\s+'([^']+)'`)
	reLlamaDraftLoadFailed = regexp.MustCompile(`(?i)failed to load draft model`)
	reLlamaDraftBoundary   = regexp.MustCompile(`(?i)(?:loading draft model\s+'[^']+'|creating mtp draft context)`)
	reLlamaSpecInitFailed  = regexp.MustCompile(`(?i)(?:failed to initialize speculative decoding context|speculative decoding not supported by this context|failed to create mtp context)`)
	reLlamaSpecImpl        = regexp.MustCompile(`(?i)adding speculative implementation\s+'([A-Za-z0-9_-]+)'`)
	reLlamaSpecAutoType    = regexp.MustCompile(`(?i)auto-detected speculative type\s+'([A-Za-z0-9_-]+)'`)
	reLlamaSpecTypeKV      = regexp.MustCompile(`(?i)\bspec_type\s*=\s*['"]?([A-Za-z0-9_,-]+)['"]?`)
	reLlamaBuiltinMTP      = regexp.MustCompile(`(?i)creating mtp draft context`)
	reLlamaDraftClamped    = regexp.MustCompile(`(?i)requested draft size\s*\([^)]*\)\s*exceeds the trained block size\s+\d+\s*--\s*clamping to\s+(\d+)`)
	reLlamaSpecDraftNMax   = regexp.MustCompile(`(?i)(?:spec\s+\S+|common_speculative[^\r\n:]*):\s*-\s*n_max\s*=\s*(\d+)\s*,\s*n_min\s*=\s*\d+\s*,\s*p_min\s*=`)
	reLlamaDraftMaxKV      = regexp.MustCompile(`(?i)\b(?:spec_draft_n_max|draft_n_max|draft_max)\s*=\s*(\d+)`)
)

func (*llamaCppDriver) ID() string { return "llama-cpp" }
func (*llamaCppDriver) Aliases() []string {
	return []string{"llama.cpp", "llama_cpp", "llama", "llamacpp", "llama_server_v1"}
}

func (*llamaCppDriver) Meta() Metadata {
	return Metadata{
		ID:               "llama-cpp",
		DisplayName:      "llama.cpp",
		Description:      "Native GGUF inference server (official ggml-org & PrismML builds)",
		ModelFormats:     []ModelFormat{ModelFormatGGUF},
		PrimaryFormat:    ModelFormatGGUF,
		HomepageURL:      "https://github.com/ggml-org/llama.cpp",
		ReleasesURL:      "https://github.com/ggml-org/llama.cpp/releases",
		CatalogSortOrder: 10,
		Platforms: map[string][]string{
			"darwin":  {"metal"},
			"linux":   {"cpu", "cuda", "hip", "vulkan", "sycl"},
			"windows": {"cpu", "cuda", "vulkan", "sycl"},
		},
	}
}

func (*llamaCppDriver) Capabilities() Capabilities {
	return Capabilities{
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
	}
}

func (*llamaCppDriver) Protocol() ProtocolSpec {
	return ProtocolSpec{
		DefaultAdapterID: "local_openai_v1",
		FormalAdapterID:  "local_openai_v1",
		Health:           HealthProbeSpec{Path: "/health", AllowModelsFallback: true},
		VersionPath:      "/props",
		Queue:            QueueMetricsSpec{PrometheusPath: "/metrics", MetricPrefixes: []string{"llamacpp:"}},
		Reasoning:        ReasoningStyleChatTemplateThinking,
		TimingContract:   "llama_cpp.server.timings.v1",
		ServeBinaryHint:  "llama-server",
	}
}

func (*llamaCppDriver) DefaultLaunchEnv() map[string]string {
	return map[string]string{"LLAMA_ARG_FIT": "off"}
}

func (*llamaCppDriver) BuildLaunchArgs(req LaunchArgRequest) ([]string, error) {
	ngl := "99"
	if req.Backend == "cpu" {
		ngl = "0"
	} else if req.Standalone && req.System != "Darwin" {
		ngl = "auto"
	}
	args := []string{"-m", req.ModelPath}
	for _, p := range req.PLEPaths {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			args = append(args, "--ple", trimmed)
		}
	}
	for _, p := range req.MMProjPaths {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			args = append(args, "--mmproj", trimmed)
		}
	}
	args = append(args, "-ngl", ngl, "-c", strconv.Itoa(req.ContextSize))
	if req.Standalone {
		args = append(args, "-np", "1", "-fa", "on", "--cache-reuse", "256", "--jinja", "--metrics")
	} else {
		args = append(args, "-np", "1", "--metrics", "--no-context-shift")
	}
	args = append(args, "--alias", req.ServedModel)
	return append(args, req.NetworkArgs...), nil
}

func (*llamaCppDriver) ContextFlags() []string     { return []string{"-c", "--ctx-size"} }
func (*llamaCppDriver) ModelOptionFlags() []string { return []string{"-m", "--model"} }

func (*llamaCppDriver) UpdateSpec() UpdateSpec {
	return UpdateSpec{
		Strategy:             UpdateStrategyDirectBinary,
		UpgradePlatforms:     []string{"darwin/arm64", "linux/amd64", "windows/amd64"},
		ReleaseDistributions: []string{"official", "PrismML"},
		GitHubRepos:          []string{"ggml-org/llama.cpp", "PrismML-Eng/llama.cpp"},
		RequiresInUseGuard:   false,
	}
}

func (*llamaCppDriver) TuningSpec() TuningSpec {
	return TuningSpec{
		Supported:                   true,
		SectionTitleKey:             "services.params.tuning.llama_title",
		SupportsStartupArgsFallback: true,
		KVQuantRules: []KVQuantRule{
			{Flags: []string{"-ctk", "--cache-type-k"}, ObservedKey: "kv_cache_type_k", ReasonPrefix: "kv_cache_quantized:k=", LosslessValues: []string{"f16", "bf16", "f32"}},
			{Flags: []string{"-ctv", "--cache-type-v"}, ObservedKey: "kv_cache_type_v", ReasonPrefix: "kv_cache_quantized:v=", LosslessValues: []string{"f16", "bf16", "f32"}},
		},
	}
}

func (*llamaCppDriver) AutoTuneSpec() AutoTuneSpec {
	return AutoTuneSpec{
		Supported:               true,
		SourceID:                "llama_cpp_auto",
		UsesOverlayConfig:       false,
		SupportsAllowSmallDiffs: false,
		SupportsAllowLossy:      true,
		DefaultPresetName:       "llama-cpp-tuned",
	}
}

func (*llamaCppDriver) DetectionSpec() DetectionSpec {
	return DetectionSpec{
		ServeBinaryNames:     []string{"llama-server", "llama-server.exe"},
		CommandPreviewPrefix: []string{"llama-server", "-m", "<model>"},
		PreviewGPULayersFlag: "--n-gpu-layers",
		PreviewThreadsFlag:   "--threads",
	}
}

func (*llamaCppDriver) HardwareSpec() HardwareSpec {
	return HardwareSpec{}
}

func (*llamaCppDriver) ExtractRequestedParams(in RequestedParamsInput) map[string]string {
	out := map[string]string{}
	if in.HasCtx && in.ExpectedCtx > 0 {
		out["context_size"] = strconv.FormatInt(in.ExpectedCtx, 10)
	}
	extractFlagTable(in.Args, map[string][]string{
		"context_size":    {"-c", "--ctx-size"},
		"flash_attention": {"-fa", "--flash-attn"},
		"kv_cache_type_k": {"-ctk", "--cache-type-k"},
		"kv_cache_type_v": {"-ctv", "--cache-type-v"},
		"batch_size":      {"-b", "--batch-size"},
		"ubatch_size":     {"-ub", "--ubatch-size"},
		"gpu_layers":      {"-ngl", "--gpu-layers", "--n-gpu-layers"},
		"parallel":        {"-np", "--parallel"},
		"draft_model":     {"-md", "--model-draft", "--spec-draft-model"},
		"draft_max":       {"--spec-draft-n-max", "--draft-max", "--draft-n", "--draft"},
		"spec_type":       {"--spec-type"},
	}, map[string]bool{"-fa": true, "--flash-attn": true}, nil, out)
	if dm, ok := out["draft_model"]; ok {
		out["draft_model"] = pathBasename(dm)
	}
	return out
}

func (*llamaCppDriver) ExtractHTTPObservedParams(in HTTPObservedInput) map[string]ObservedParam {
	out := map[string]ObservedParam{}
	body := decodeEndpointJSON(in.Endpoints["/props"])
	if len(body) == 0 {
		return out
	}
	if dgs, ok := asMap(body["default_generation_settings"]); ok {
		if nCtx, ok := asInt64(dgs["n_ctx"]); ok && nCtx > 0 {
			out["context_size"] = ObservedParam{Value: strconv.FormatInt(nCtx, 10), Source: "http_props"}
		}
	}
	if slots, ok := asInt64(body["total_slots"]); ok && slots > 0 {
		out["parallel"] = ObservedParam{Value: strconv.FormatInt(slots, 10), Source: "http_props"}
	}
	return out
}

func (*llamaCppDriver) ExtractLogObservedParams(in LogObservedInput) map[string]ObservedParam {
	out := map[string]ObservedParam{}
	if strings.TrimSpace(in.RawLog) == "" {
		return out
	}
	setLog := func(key, val string) {
		if v := strings.TrimSpace(val); v != "" {
			out[key] = ObservedParam{Value: v, Source: "startup_log"}
		}
	}
	targetLog := llamaTargetStartupLog(in.RawLog, in.HasDraft)
	if m := lastSubmatch(reLlamaNCtx, targetLog); m != "" {
		setLog("context_size", m)
	} else if m := lastSubmatch(reLlamaNCtxSlot, in.RawLog); m != "" {
		setLog("context_size", m)
	}
	if m := lastSubmatch(reLlamaNSlots, in.RawLog); m != "" {
		setLog("parallel", m)
	}
	if m := lastSubmatch(reLlamaNBatch, targetLog); m != "" {
		setLog("batch_size", m)
	}
	if m := lastSubmatch(reLlamaNUbatch, targetLog); m != "" {
		setLog("ubatch_size", m)
	}
	if m := lastSubmatch(reLlamaFlashAttn, targetLog); m != "" {
		setLog("flash_attention", NormalizeBoolToggle(m))
	}
	if m := lastSubmatch(reLlamaTypeK, targetLog); m != "" {
		setLog("kv_cache_type_k", strings.ToLower(m))
	} else if m := lastSubmatch(reLlamaKVBracketK, targetLog); m != "" {
		setLog("kv_cache_type_k", strings.ToLower(m))
	}
	if m := lastSubmatch(reLlamaTypeV, targetLog); m != "" {
		setLog("kv_cache_type_v", strings.ToLower(m))
	} else if m := lastSubmatch(reLlamaKVBracketV, targetLog); m != "" {
		setLog("kv_cache_type_v", strings.ToLower(m))
	}
	if matches := reLlamaOffload.FindAllStringSubmatch(targetLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		offloaded, err1 := strconv.Atoi(last[1])
		total, err2 := strconv.Atoi(last[2])
		if err1 == nil && err2 == nil && total > 0 {
			out["gpu_layers"] = ObservedParam{
				Value:  last[1] + "/" + last[2],
				Source: "startup_log",
				Full:   offloaded == total,
			}
		}
	}
	extractLlamaSpeculativeLogParams(in.RawLog, setLog)
	return out
}

func extractLlamaSpeculativeLogParams(rawLog string, setLog func(key, val string)) {
	if !reLlamaDraftLoadFailed.MatchString(rawLog) {
		if m := lastSubmatch(reLlamaDraftModel, rawLog); m != "" {
			setLog("draft_model", pathBasename(m))
		}
	}
	if reLlamaSpecInitFailed.MatchString(rawLog) {
		return
	}
	if implMatches := reLlamaSpecImpl.FindAllStringSubmatch(rawLog, -1); len(implMatches) > 0 {
		seen := make(map[string]bool, len(implMatches))
		types := make([]string, 0, len(implMatches))
		for _, m := range implMatches {
			t := strings.ToLower(strings.TrimSpace(m[1]))
			if t != "" && !seen[t] {
				seen[t] = true
				types = append(types, t)
			}
		}
		if len(types) > 0 {
			setLog("spec_type", strings.Join(types, ","))
		}
	} else if m := lastSubmatch(reLlamaSpecAutoType, rawLog); m != "" {
		setLog("spec_type", strings.ToLower(m))
	} else if m := lastSubmatch(reLlamaSpecTypeKV, rawLog); m != "" {
		setLog("spec_type", normalizeSpecTypeList(m))
	} else if reLlamaBuiltinMTP.MatchString(rawLog) {
		setLog("spec_type", "draft-mtp")
	}

	if m := lastSubmatch(reLlamaDraftClamped, rawLog); m != "" {
		setLog("draft_max", m)
	} else if m := lastSubmatch(reLlamaSpecDraftNMax, rawLog); m != "" {
		setLog("draft_max", m)
	} else if m := lastSubmatch(reLlamaDraftMaxKV, rawLog); m != "" {
		setLog("draft_max", m)
	}
}

func llamaTargetStartupLog(rawLog string, hasDraft bool) string {
	if loc := reLlamaDraftBoundary.FindStringIndex(rawLog); loc != nil {
		return rawLog[:loc[0]]
	}
	if hasDraft {
		if idx := strings.Index(rawLog, StartupLogTruncatedSep); idx >= 0 {
			return rawLog[:idx]
		}
	}
	return rawLog
}

func (*llamaCppDriver) MatchStartupParam(key, req string, obs ObservedParam) (bool, bool) {
	switch key {
	case "spec_type":
		return normalizeSpecTypeList(req) == normalizeSpecTypeList(obs.Value), true
	case "gpu_layers":
		reqLow := strings.ToLower(strings.TrimSpace(req))
		if reqLow == "auto" || reqLow == "all" || reqLow == "-1" {
			return obs.Value != "", true
		}
		if reqInt, err := strconv.Atoi(reqLow); err == nil {
			if reqInt == 0 {
				return strings.HasPrefix(obs.Value, "0/"), true
			}
			if offStr, totalStr, ok := strings.Cut(obs.Value, "/"); ok {
				offInt, err2 := strconv.Atoi(offStr)
				totalInt, err3 := strconv.Atoi(totalStr)
				if err2 == nil && err3 == nil {
					return offInt == reqInt || (obs.Full && reqInt >= totalInt), true
				}
			}
		}
		return strings.EqualFold(strings.TrimSpace(req), strings.TrimSpace(obs.Value)), true
	default:
		return false, false
	}
}
