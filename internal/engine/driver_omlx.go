package engine

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

type omlxDriver struct{}

var (
	reOMLXMemoryGuardCLI    = regexp.MustCompile(`(?i)\bmemory guard:\s*(?:on\s*\(\s*tier:\s*([A-Za-z0-9_-]+)\s*\)|(off)\b)`)
	reOMLXMemoryGuardServer = regexp.MustCompile(`(?i)\bmemory guard tier:\s*([A-Za-z0-9_-]+)\s*\(\s*guard\s+(on|off)\s*\)`)
	reOMLXEnforcerStarted   = regexp.MustCompile(`(?i)process memory enforcer started\s*\([^)\r\n]*\btier\s*=\s*([A-Za-z0-9_-]+)[^)\r\n]*\bceiling\s*=\s*([0-9]+(?:\.[0-9]+)?)\s*(?:Gi?B)\b`)
	reOMLXCacheMode         = regexp.MustCompile(`(?i)(?:(no omlx cache|continuous batching,\s*no cache|omlx cache disabled)|(continuous batching\s*\+\s*paged ssd cache|paged ssd cache enabled:|hot-cache-only mode enabled:))`)
	reOMLXPagedSSDState     = regexp.MustCompile(`(?i)\bpaged\s+ssd\s+cache:\s*(?:(off)\b|[^\r\n]*?\(max:\s*(?:auto,\s*current\s+limit\s+)?([0-9]+(?:\.[0-9]+)?\s*(?:[KMGT]i?B|B))\))`)
	reOMLXHotCache          = regexp.MustCompile(`(?i)\bhot\s+cache:\s*([0-9]+(?:\.[0-9]+)?\s*(?:[KMGT]i?B|B))\s*\(in-memory\)`)
	reOMLXMaxConcurrent     = regexp.MustCompile(`(?i)\bmax[_ ]concurrent[_ ]requests\s*[=:]\s*(\d+)`)
)

func (*omlxDriver) ID() string        { return "omlx" }
func (*omlxDriver) Aliases() []string { return nil }

func (*omlxDriver) Meta() Metadata {
	return Metadata{
		ID:               "omlx",
		DisplayName:      "oMLX",
		Description:      "Apple Silicon oMLX inference server",
		ModelFormats:     []ModelFormat{ModelFormatDirectory},
		PrimaryFormat:    ModelFormatDirectory,
		HomepageURL:      "https://github.com/jundot/omlx",
		ReleasesURL:      "https://github.com/jundot/omlx/releases",
		CatalogSortOrder: 30,
		Platforms:        map[string][]string{"darwin": {"metal"}},
	}
}

func (*omlxDriver) Capabilities() Capabilities {
	return Capabilities{
		DirectoryModel:          true,
		SupportsLiveQueue:       true,
		SupportsAgentBench:      true,
		ReportsCachedTokens:     true,
		SupportsExtraArgs:       false,
		SupportsFormalExtraArgs: false,
		SupportsFormalBenchmark: true,
		SupportsParamTuning:     true,
		SupportsContextTuning:   false,
		SupportsWebUI:           true,
		WebUIPathSuffix:         "/admin",
		OfflineHubEnv:           true,
	}
}

func (*omlxDriver) Protocol() ProtocolSpec {
	return ProtocolSpec{
		DefaultAdapterID: "local_openai_v1",
		FormalAdapterID:  "local_openai_v1",
		Health:           HealthProbeSpec{Path: "/health", AllowModelsFallback: true, StatusEndpoint: "/api/status"},
		VersionPath:      "/api/status",
		Queue:            QueueMetricsSpec{StatusFallback: "/api/status", UsesJSONStatus: true},
		Reasoning:        ReasoningStyleChatTemplateThinking,
		TimingContract:   "omlx.server.timings.v1",
		ServeBinaryHint:  "omlx",
	}
}

func (*omlxDriver) DefaultLaunchEnv() map[string]string { return offlineHubEnv() }

func (*omlxDriver) BuildLaunchArgs(req LaunchArgRequest) ([]string, error) {
	var args []string
	if req.ExecutableIsPython {
		args = []string{"-m", "omlx.cli", "serve"}
	} else {
		args = []string{"serve"}
	}
	args = append(args, "--model-dir", req.ModelPath)
	if strings.TrimSpace(req.ModelPath) != "" {
		args = append(args, "--no-hf-cache")
	}
	args = append(args, req.NetworkArgs...)
	if req.OMLXBasePath != "" {
		args = append(args, "--base-path", req.OMLXBasePath)
	}
	if !req.Standalone {
		args = append(args, "--headless", "--max-concurrent-requests", "1", "--no-cache")
	}
	return args, nil
}

func (*omlxDriver) ContextFlags() []string     { return nil }
func (*omlxDriver) ModelOptionFlags() []string { return []string{"--model-dir"} }

func (*omlxDriver) UpdateSpec() UpdateSpec {
	return UpdateSpec{
		Strategy:           UpdateStrategyManagedVenv,
		UpgradePlatforms:   []string{"darwin/arm64"},
		VenvPackage:        "omlx",
		GitHubRepos:        []string{"jundot/omlx"},
		RequiresInUseGuard: true,
	}
}

func (*omlxDriver) TuningSpec() TuningSpec {
	return TuningSpec{
		Supported:                 true,
		SectionTitleKey:           "services.params.tuning.omlx_title",
		StructuralColdCacheReason: "formal_server_no_prompt_cache_reuse",
	}
}

func (*omlxDriver) DetectionSpec() DetectionSpec {
	return DetectionSpec{
		ServeBinaryNames: []string{"omlx", "omlx-cli"},
		StandardPaths: map[string][]string{
			"darwin": {
				"/Applications/oMLX.app/Contents/MacOS/omlx-cli",
				"/Applications/oMLX.app/Contents/MacOS/omlx",
				"/opt/homebrew/bin/omlx",
				"/usr/local/bin/omlx",
			},
		},
		MacAppBundleRelPath:     "Contents/MacOS/omlx-cli",
		PythonSiteMarkers:       []string{"omlx/cli.py"},
		PythonEntrypointModules: []string{"omlx.cli", "omlx"},
		RewrittenProcessTitles:  []string{"omlx-server"},
		CommandPreviewPrefix:    []string{"omlx", "serve", "--model-dir", "<model>"},
	}
}

func (*omlxDriver) HardwareSpec() HardwareSpec {
	return HardwareSpec{
		AppleSiliconOnly: true,
		DefaultBackend:   "metal",
	}
}

func (*omlxDriver) ExtractRequestedParams(in RequestedParamsInput) map[string]string {
	out := map[string]string{}
	extractFlagTable(in.Args, map[string][]string{
		"max_concurrent_requests":  {"--max-concurrent-requests"},
		"memory_guard":             {"--memory-guard"},
		"memory_guard_gb":          {"--memory-guard-gb"},
		"hot_cache_max_size":       {"--hot-cache-max-size"},
		"paged_ssd_cache_max_size": {"--paged-ssd-cache-max-size"},
		"no_cache":                 {"--no-cache"},
	}, nil, map[string]bool{"--no-cache": true}, out)
	return out
}

func (*omlxDriver) ExtractHTTPObservedParams(in HTTPObservedInput) map[string]ObservedParam {
	out := map[string]ObservedParam{}
	applyCeilingBytes := func(raw any, source string) {
		n, ok := asInt64(raw)
		if !ok || n < 0 {
			return
		}
		if n == 0 {
			out["memory_guard"] = ObservedParam{Value: "off", Source: source}
			return
		}
		out["memory_guard_gb"] = ObservedParam{Value: formatGiBFromBytes(n), Source: source}
		if prev, exists := out["memory_guard"]; exists && prev.Value == "off" {
			out["memory_guard"] = ObservedParam{Value: "on", Source: source}
		}
	}

	if health := decodeEndpointJSON(in.Endpoints["/health"]); len(health) > 0 {
		if pool, ok := asMap(health["engine_pool"]); ok {
			if rawCeiling, hasCeiling := pool["final_ceiling"]; hasCeiling && rawCeiling != nil {
				applyCeilingBytes(rawCeiling, "http_health")
			}
		}
	}
	if ms := decodeEndpointJSON(in.Endpoints["/v1/models/status"]); len(ms) > 0 {
		if rawCeiling, hasCeiling := ms["final_ceiling"]; hasCeiling && rawCeiling != nil {
			applyCeilingBytes(rawCeiling, "http_models_status")
		}
		if entry := selectOMLXModelStatusEntry(ms["models"], in.EngineConfig); len(entry) > 0 {
			if mc, ok := asInt64(entry["max_context_window"]); ok && mc > 0 {
				out["context_size"] = ObservedParam{Value: strconv.FormatInt(mc, 10), Source: "http_models_status"}
			} else if mc, ok := asInt64(entry["model_context_length"]); ok && mc > 0 {
				out["context_size"] = ObservedParam{Value: strconv.FormatInt(mc, 10), Source: "http_models_status"}
			}
		}
	}
	if status := decodeEndpointJSON(in.Endpoints["/api/status"]); len(status) > 0 {
		rawMax, hasMax := status["model_memory_max"]
		if hasMax && rawMax != nil {
			applyCeilingBytes(rawMax, "http_status")
		} else if !hasMax {
			if fmtMax, ok := status["model_memory_max_formatted"].(string); ok {
				trimmed := strings.TrimSpace(fmtMax)
				if strings.EqualFold(trimmed, "unlimited") {
					out["memory_guard"] = ObservedParam{Value: "off", Source: "http_status"}
				} else if b, ok := parseByteSize(trimmed); ok && b > 0 {
					applyCeilingBytes(int64(math.Round(b)), "http_status")
				}
			}
		}
	}
	return out
}

func selectOMLXModelStatusEntry(rawModels any, eng map[string]any) map[string]any {
	entries, ok := asSlice(rawModels)
	if !ok || len(entries) == 0 {
		return nil
	}
	served, _ := eng["served_model"].(string)
	served = strings.TrimSpace(served)
	if served != "" {
		for _, raw := range entries {
			if m, mOK := asMap(raw); mOK && m["id"] == served {
				return m
			}
		}
	}
	if len(entries) == 1 {
		m, _ := asMap(entries[0])
		return m
	}
	return nil
}

func (*omlxDriver) ExtractLogObservedParams(in LogObservedInput) map[string]ObservedParam {
	out := map[string]ObservedParam{}
	rawLog := in.RawLog
	if strings.TrimSpace(rawLog) == "" {
		return out
	}
	setLog := func(key, val string) {
		if v := strings.TrimSpace(val); v != "" {
			out[key] = ObservedParam{Value: v, Source: "startup_log"}
		}
	}
	if matches := reOMLXMemoryGuardCLI.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		if last[1] != "" {
			setLog("memory_guard", strings.ToLower(last[1]))
		} else if last[2] != "" {
			setLog("memory_guard", "off")
		}
	}
	if matches := reOMLXMemoryGuardServer.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		if strings.EqualFold(strings.TrimSpace(last[2]), "off") {
			setLog("memory_guard", "off")
		} else if last[1] != "" {
			setLog("memory_guard", strings.ToLower(last[1]))
		}
	}
	if matches := reOMLXEnforcerStarted.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		tier := strings.ToLower(strings.TrimSpace(last[1]))
		ceilingStr := strings.TrimSpace(last[2])
		if ceilVal, err := strconv.ParseFloat(ceilingStr, 64); err == nil {
			if ceilVal <= 0 {
				setLog("memory_guard", "off")
			} else {
				if tier != "" {
					setLog("memory_guard", tier)
				}
				setLog("memory_guard_gb", ceilingStr)
			}
		}
	}
	if matches := reOMLXCacheMode.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		if last[1] != "" {
			setLog("no_cache", "on")
		} else if last[2] != "" {
			setLog("no_cache", "off")
		}
	}
	if matches := reOMLXPagedSSDState.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		if last[1] != "" {
			setLog("paged_ssd_cache_max_size", "0")
		} else if last[2] != "" {
			setLog("paged_ssd_cache_max_size", strings.ReplaceAll(strings.TrimSpace(last[2]), " ", ""))
		}
	}
	if m := lastSubmatch(reOMLXHotCache, rawLog); m != "" {
		setLog("hot_cache_max_size", strings.ReplaceAll(strings.TrimSpace(m), " ", ""))
	}
	if m := lastSubmatch(reOMLXMaxConcurrent, rawLog); m != "" {
		setLog("max_concurrent_requests", m)
	}
	return out
}

func (*omlxDriver) MatchStartupParam(key, req string, obs ObservedParam) (bool, bool) {
	switch key {
	case "memory_guard_gb":
		rf, ok1 := parseGigabytes(req)
		of, ok2 := parseGigabytes(obs.Value)
		if ok1 && ok2 {
			tol := 0.01
			if obs.Source == "startup_log" {
				tol = 0.06 // oMLX formats startup ceiling logs with Python ":.1f" GB precision.
			}
			return math.Abs(rf-of) <= tol, true
		}
		return false, false
	case "hot_cache_max_size", "paged_ssd_cache_max_size":
		rb, ok1 := parseByteSize(req)
		ob, ok2 := parseByteSize(obs.Value)
		if ok1 && ok2 {
			if rb == 0 || ob == 0 {
				return rb == ob, true
			}
			if obs.Source == "startup_log" {
				return math.Abs(rb-ob) <= 0.06*1024*1024*1024, true
			}
			return math.Abs(rb-ob) <= 1e-6*math.Max(rb, ob), true
		}
		return false, false
	default:
		return false, false
	}
}
