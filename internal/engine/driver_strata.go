package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	strataUnloadTimeout  = 2 * time.Second
	strataMaxConfigBytes = 256 * 1024
)

var errStrataConfigRequired = errors.New("polystrata_config_required")

// strataFamilyDriver shares the common runtime config, HTTP unload, launch,
// and evidence protocol between official Strata and PolyStrata while keeping
// their metadata, aliases, binary hints, and upstream repos distinct.
type strataFamilyDriver struct {
	id              string
	aliases         []string
	meta            Metadata
	serveBinaryHint string
	githubRepo      string
	minVRAMMiB      int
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
		serveBinaryHint: "strata",
		githubRepo:      "Niko1221/Strata",
		minVRAMMiB:      12288,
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

func (*strataFamilyDriver) Capabilities() Capabilities {
	return Capabilities{
		RequiresRuntimeConfig:    true,
		SupportsDataDir:          true,
		SupportsLiveQueue:        true,
		SupportsExtraArgs:        true,
		SupportsFormalExtraArgs:  true,
		SupportsFormalBenchmark:  true,
		SupportsParamTuning:      false,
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

func (*strataFamilyDriver) DefaultLaunchEnv() map[string]string { return offlineHubEnv() }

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
	return TuningSpec{Supported: false, MinReusableContext: 4096}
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
			"context_size": {"--max-context", "--max-ctx"},
			"parallel":     {"--parallel"},
			"draft_model":  {"--draft-model"},
			"mtp":          {"--mtp"},
			"vision":       {"--vision"},
		}, nil, map[string]bool{"--vision": true}, extracted)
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
