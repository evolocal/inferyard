package engine

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	strataUnloadTimeout  = 2 * time.Second
	strataMaxConfigBytes = 256 * 1024
)

var (
	errStrataConfigRequired = errors.New("polystrata_config_required")
	reStrataEnvKey          = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)
	reStrataReqParamKey     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	strataSecretSubstrings  = []string{"KEY", "TOKEN", "SECRET", "PASSWORD", "PASSWD", "AUTH", "CREDENTIAL", "COOKIE", "PRIVATE", "BEARER"}
)

// strataFamilyDriver shares the common runtime config, HTTP unload, launch,
// and evidence protocol between official Strata and PolyStrata while keeping
// their metadata, aliases, binary hints, and upstream repos distinct.
type strataFamilyDriver struct {
	id                     string
	aliases                []string
	meta                   Metadata
	serveBinaryHint        string
	githubRepo             string
	minVRAMMiB             int
	supportsNativeAutoTune bool
}

var (
	strataDriver = &strataFamilyDriver{
		id: "strata",
		meta: Metadata{
			ID:               "strata",
			DisplayName:      "Strata",
			Description:      "Official Strata Terminal inference runtime",
			ModelFormats:     []ModelFormat{ModelFormatStrataPack, ModelFormatGGUF},
			PrimaryFormat:    ModelFormatStrataPack,
			HomepageURL:      "https://github.com/Niko1221/Strata",
			ReleasesURL:      "https://github.com/Niko1221/Strata/releases",
			EnvRootVar:       "STRATA_ROOT",
			SupportsWizard:   true,
			CatalogSortOrder: 50,
			Platforms: map[string][]string{
				"darwin":  {"metal"},
				"linux":   {"cuda", "hip"},
				"windows": {"cuda"},
			},
		},
		serveBinaryHint:        "strata",
		githubRepo:             "Niko1221/Strata",
		minVRAMMiB:             12288,
		supportsNativeAutoTune: true,
	}

	polystrataDriver = &strataFamilyDriver{
		id:      "polystrata",
		aliases: []string{"polystrata-server", "strata-poly"},
		meta: Metadata{
			ID:               "polystrata",
			DisplayName:      "PolyStrata",
			Description:      "Community PolyStrata multi-architecture inference runtime",
			ModelFormats:     []ModelFormat{ModelFormatGGUF, ModelFormatStrataPack},
			PrimaryFormat:    ModelFormatStrataPack,
			HomepageURL:      "https://github.com/simplexai-labs/PolyStrata",
			ReleasesURL:      "https://github.com/simplexai-labs/PolyStrata/releases",
			EnvRootVar:       "POLYSTRATA_ROOT",
			SupportsWizard:   true,
			CatalogSortOrder: 60,
			Platforms: map[string][]string{
				"darwin":  {"metal"},
				"linux":   {"cuda", "hip"},
				"windows": {"cuda"},
			},
		},
		serveBinaryHint: "strata-poly",
		githubRepo:      "simplexai-labs/PolyStrata",
	}
)

func (d *strataFamilyDriver) ID() string        { return d.id }
func (d *strataFamilyDriver) Aliases() []string { return d.aliases }
func (d *strataFamilyDriver) Meta() Metadata    { return d.meta }

func (d *strataFamilyDriver) Capabilities() Capabilities {
	return Capabilities{
		RequiresRuntimeConfig:    true,
		SupportsDataDir:          true,
		SupportsLiveQueue:        true,
		SupportsAgentBench:       true,
		ReportsCachedTokens:      true,
		SupportsExtraArgs:        true,
		SupportsFormalExtraArgs:  true,
		SupportsFormalBenchmark:  true,
		SupportsParamTuning:      false,
		SupportsNativeAutoTune:   d.supportsNativeAutoTune,
		SupportsContextTuning:    true,
		SupportsGracefulUnload:   true,
		SupportsModelPreparation: true,
		SupportsCustomSizing:     true,
		SupportsServiceReuse:     true,
		SupportsWebUI:            true,
		OfflineHubEnv:            true,
	}
}

func (d *strataFamilyDriver) Protocol() ProtocolSpec {
	return ProtocolSpec{
		DefaultAdapterID: "local_openai_v1",
		FormalAdapterID:  "local_openai_v1",
		Health: HealthProbeSpec{
			Path:              "/health",
			RequireJSONFields: map[string]any{"service": "strata", "loaded": true},
			StatusEndpoint:    "/v1/status",
			UnloadEndpoint:    "/unload",
			UnloadTimeoutMS:   int(strataUnloadTimeout / time.Millisecond),
		},
		VersionPath: "/v1/status",
		Queue: QueueMetricsSpec{
			PrometheusPath:  "/metrics/prometheus",
			StatusFallback:  "/status",
			MetricPrefixes:  []string{"strata:", "llamacpp:"},
			LoadedGaugeName: "strata:model_loaded",
		},
		Reasoning:       ReasoningStyleReasoningEffort,
		TimingContract:  "strata.server.timings.v1",
		ServeBinaryHint: d.serveBinaryHint,
	}
}

func (*strataFamilyDriver) DefaultLaunchEnv() map[string]string {
	env := offlineHubEnv()
	env["STRATA_NO_PRESET"] = "1"
	return env
}

func (*strataFamilyDriver) UnloadBeforeStop(ctx context.Context, endpoint string) error {
	return postJSONBestEffort(ctx, endpoint, "/unload", "{}", strataUnloadTimeout)
}

func (*strataFamilyDriver) BuildLaunchArgs(req LaunchArgRequest) ([]string, error) {
	if strings.TrimSpace(req.RuntimeConfig) == "" {
		return nil, errStrataConfigRequired
	}
	serverPy := strings.TrimSpace(req.ServerScriptPath)
	if serverPy == "" {
		serverPy = filepath.Join(req.WorkingDirectory, "serve", "server.py")
	}
	args := []string{serverPy, "--engine", "strata", "--config", req.RuntimeConfig}
	return append(args, req.NetworkArgs...), nil
}

func (*strataFamilyDriver) ContextFlags() []string     { return []string{"--max-context", "--max-ctx"} }
func (*strataFamilyDriver) ModelOptionFlags() []string { return []string{"--config"} }

func (d *strataFamilyDriver) UpdateSpec() UpdateSpec {
	return UpdateSpec{
		Strategy:           UpdateStrategyManagedSetup,
		UpgradePlatforms:   []string{"darwin/arm64", "linux/amd64", "windows/amd64"},
		GitHubRepos:        []string{d.githubRepo},
		RequiresInUseGuard: true,
	}
}

func (*strataFamilyDriver) TuningSpec() TuningSpec {
	return TuningSpec{
		Supported:          false,
		MinReusableContext: 4096,
		KVQuantRules: []KVQuantRule{
			{
				Flags:          []string{"--kv"},
				ObservedKey:    "kv_cache",
				ReasonPrefix:   "kv_cache_quantized:",
				LosslessValues: []string{"f16", "fp16", "bf16", "f32", "fp32"},
			},
		},
	}
}

func (d *strataFamilyDriver) AutoTuneSpec() AutoTuneSpec {
	if !d.supportsNativeAutoTune {
		return AutoTuneSpec{}
	}
	return AutoTuneSpec{
		Supported:               true,
		SourceID:                "strata_auto",
		UsesOverlayConfig:       true,
		SupportsAllowSmallDiffs: true,
		SupportsAllowLossy:      false,
		DefaultPresetName:       "strata-tuned",
	}
}

func (d *strataFamilyDriver) DetectionSpec() DetectionSpec {
	bins := []string{d.serveBinaryHint, d.serveBinaryHint + ".exe"}
	return DetectionSpec{
		ServeBinaryNames:     bins,
		CommandPreviewPrefix: []string{"python", "serve/server.py", "--engine", "strata", "--config", "<config>"},
	}
}

func (d *strataFamilyDriver) HardwareSpec() HardwareSpec {
	return HardwareSpec{MinVRAMMiB: d.minVRAMMiB}
}

func (*strataFamilyDriver) ExtractRequestedParams(in RequestedParamsInput) map[string]string {
	out := map[string]string{}
	if in.HasCtx && in.ExpectedCtx > 0 {
		out["context_size"] = strconv.FormatInt(in.ExpectedCtx, 10)
	}
	cliMeta := map[string]string{}
	extractFlagTable(in.Args, map[string][]string{"config": {"--config"}}, nil, nil, cliMeta)
	cfgPath := strings.TrimSpace(cliMeta["config"])
	if cfgPath == "" {
		cfgPath, _ = in.EngineConfig["polystrata_config_path"].(string)
		cfgPath = strings.TrimSpace(cfgPath)
	}
	if payload := readBoundedJSONObject(cfgPath, strataMaxConfigBytes); payload != nil {
		extractStrataPayloadParams(payload, out)
	}
	cliOverrides := map[string]string{}
	extractFlagTable(in.Args, map[string][]string{
		"context_size": {"--max-context", "--max-ctx"},
		"parallel":     {"--parallel"},
		"backend":      {"--backend"},
	}, nil, nil, cliOverrides)
	if v, ok := parsePositiveIntString(cliOverrides["context_size"]); ok {
		out["context_size"] = v
	}
	if v, ok := parsePositiveIntString(cliOverrides["parallel"]); ok {
		out["parallel"] = v
	}
	if b := strings.ToLower(strings.TrimSpace(cliOverrides["backend"])); b != "" {
		out["backend"] = b
	}
	return out
}

func extractStrataPayloadParams(payload map[string]any, out map[string]string) {
	innerArgs := make([]string, 0)
	if rawArgs, ok := asSlice(payload["args"]); ok {
		for _, item := range rawArgs {
			if s, sOK := item.(string); sOK {
				innerArgs = append(innerArgs, s)
			}
		}
	}
	extracted := map[string]string{}
	if len(innerArgs) > 0 {
		extractFlagTable(innerArgs, map[string][]string{
			"context_size":       {"--max-context", "--max-ctx"},
			"parallel":           {"--parallel"},
			"draft_model":        {"--draft-model"},
			"mtp":                {"--mtp"},
			"vision":             {"--vision"},
			"kv_cache":           {"--kv"},
			"kv_resident":        {"--kv-resident"},
			"prefill":            {"--prefill"},
			"spec":               {"--spec"},
			"adapt_every":        {"--adapt-every"},
			"adapt_swaps":        {"--adapt-swaps"},
			"adapt_decay":        {"--adapt-decay"},
			"adapt_async":        {"--adapt-async"},
			"pcie_frac":          {"--pcie-frac"},
			"pool_workers":       {"--pool-workers"},
			"hybrid_rows":        {"--hybrid-rows"},
			"host_core":          {"--host-core"},
			"kv_grow":            {"--kv-grow"},
			"trim_stage_weights": {"--trim-stage-weights"},
			"vram_reserve_mib":   {"--vram-reserve-mib"},
			"expert_cache":       {"--expert-cache"},
		}, map[string]bool{
			"--adapt-async": true,
		}, map[string]bool{
			"--vision":             true,
			"--kv-grow":            true,
			"--trim-stage-weights": true,
		}, extracted)
	}

	if v, ok := parsePositiveIntString(extracted["context_size"]); ok {
		out["context_size"] = v
	} else if n, ok := asInt64(payload["context"]); ok && n > 0 {
		out["context_size"] = strconv.FormatInt(n, 10)
	}
	if v, ok := parsePositiveIntString(extracted["parallel"]); ok {
		out["parallel"] = v
	} else if n, ok := asInt64(payload["parallel"]); ok && n > 0 {
		out["parallel"] = strconv.FormatInt(n, 10)
	}
	if b, ok := payload["backend"].(string); ok {
		if norm := strings.ToLower(strings.TrimSpace(b)); norm != "" {
			out["backend"] = norm
		}
	}
	if dm := strings.TrimSpace(extracted["draft_model"]); dm != "" {
		out["draft_model"] = pathBasename(dm)
	}
	if mtp := strings.TrimSpace(extracted["mtp"]); mtp != "" {
		if v, ok := parsePositiveIntString(mtp); ok {
			out["draft_max"] = v
		} else if out["draft_model"] == "" {
			out["draft_model"] = pathBasename(mtp)
		}
	}
	if out["draft_model"] == "" {
		if qMTP, ok := payload["qwen4_mtp"].(string); ok && strings.TrimSpace(qMTP) != "" {
			out["draft_model"] = pathBasename(qMTP)
		}
	}
	if mode, ok := payload["qwen4_mtp_mode"].(string); ok && strings.TrimSpace(mode) != "" {
		out["mtp_mode"] = strings.ToLower(strings.TrimSpace(mode))
	}
	if vis := strings.TrimSpace(extracted["vision"]); vis != "" {
		out["vision"] = NormalizeBoolToggle(vis)
	} else if vMap, ok := asMap(payload["vision"]); ok && len(vMap) > 0 {
		out["vision"] = "on"
	} else if vBool, ok := payload["vision"].(bool); ok && vBool {
		out["vision"] = "on"
	}
	if kv := strings.ToLower(strings.TrimSpace(extracted["kv_cache"])); kv != "" {
		out["kv_cache"] = kv
	}
	for _, boolKey := range []string{"kv_grow", "trim_stage_weights"} {
		if v := strings.TrimSpace(extracted[boolKey]); v != "" {
			out[boolKey] = NormalizeBoolToggle(v)
		}
	}
	for _, knob := range []string{
		"kv_resident", "prefill", "spec", "adapt_every", "adapt_swaps", "adapt_decay",
		"adapt_async", "pcie_frac", "pool_workers", "hybrid_rows", "host_core",
		"vram_reserve_mib", "expert_cache",
	} {
		if v := strings.TrimSpace(extracted[knob]); v != "" {
			out[knob] = v
		}
	}
	if envMap, ok := asMap(payload["env"]); ok {
		for k, rawVal := range envMap {
			if val, ok := formatSafeStrataScalar(rawVal, 128); ok && isSafeStrataEnvKV(k, val) {
				out["env."+k] = val
			}
		}
	}
	if sampling, ok := asMap(payload["sampling"]); ok {
		if st, ok := asMap(sampling["strata_tune"]); ok {
			for k, rawVal := range st {
				if !reStrataReqParamKey.MatchString(k) || isSecretStrataKey(k) {
					continue
				}
				if val, ok := formatSafeStrataScalar(rawVal, 64); ok && !hasStrataSecretValue(val) {
					out["per_request."+k] = val
				}
			}
		}
	}
	if tuneMap, ok := asMap(payload["inferyard_tuning"]); ok {
		if src, ok := tuneMap["source"].(string); ok && strings.TrimSpace(src) != "" {
			out["tuning_source"] = strings.TrimSpace(src)
		}
		if cls, ok := tuneMap["answer_class"].(string); ok && strings.TrimSpace(cls) != "" {
			out["tuning_answer_class"] = strings.ToLower(strings.TrimSpace(cls))
		}
	}
}

func isSecretStrataKey(key string) bool {
	up := strings.ToUpper(strings.TrimSpace(key))
	if up == "" {
		return true
	}
	if strings.HasPrefix(up, "DYLD_") || up == "LD_PRELOAD" || up == "PYTHONINSPECT" || up == "PYTHONSTARTUP" {
		return true
	}
	for _, sub := range strataSecretSubstrings {
		if strings.Contains(up, sub) {
			return true
		}
	}
	return false
}

func hasStrataSecretValue(val string) bool {
	low := strings.ToLower(strings.TrimSpace(val))
	if strings.HasPrefix(low, "sk-") {
		return true
	}
	if idx := strings.Index(low, "://"); idx >= 0 {
		rest := low[idx+3:]
		if slash := strings.IndexAny(rest, "/?#"); slash >= 0 {
			rest = rest[:slash]
		}
		if strings.Contains(rest, "@") {
			return true
		}
	}
	return false
}

func isSafeStrataEnvKV(key, val string) bool {
	return reStrataEnvKey.MatchString(key) && !isSecretStrataKey(key) && !hasStrataSecretValue(val)
}

func formatSafeStrataScalar(raw any, maxLen int) (string, bool) {
	if raw == nil {
		return "", false
	}
	var s string
	switch v := raw.(type) {
	case string:
		s = strings.TrimSpace(v)
	case bool:
		s = strconv.FormatBool(v)
	case int:
		s = strconv.Itoa(v)
	case int64:
		s = strconv.FormatInt(v, 10)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "", false
		}
		s = strconv.FormatFloat(v, 'f', -1, 64)
	case json.Number:
		f, err := v.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return "", false
		}
		s = strings.TrimSpace(v.String())
	default:
		return "", false
	}
	if s == "" || len(s) > maxLen {
		return "", false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return s, true
}

func (*strataFamilyDriver) ExtractHTTPObservedParams(in HTTPObservedInput) map[string]ObservedParam {
	out := map[string]ObservedParam{}
	if body := decodeEndpointJSON(in.Endpoints["/v1/status"]); len(body) > 0 {
		ctxMap, _ := asMap(body["context"])
		for _, c := range []any{body["max_context"], body["cache_max_tokens"], ctxMap["max_positions"], ctxMap["native"]} {
			if n, ok := asPosInt(c); ok {
				out["context_size"] = ObservedParam{Value: strconv.FormatInt(n, 10), Source: "http_status"}
				return out
			}
		}
	}
	if health := decodeEndpointJSON(in.Endpoints["/health"]); len(health) > 0 {
		if mc, ok := asInt64(health["max_context"]); ok && mc > 0 {
			out["context_size"] = ObservedParam{Value: strconv.FormatInt(mc, 10), Source: "http_health"}
		}
	}
	return out
}

func (*strataFamilyDriver) ExtractLogObservedParams(_ LogObservedInput) map[string]ObservedParam {
	return map[string]ObservedParam{}
}
