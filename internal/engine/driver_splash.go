package engine

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

type splashDriver struct{}

var (
	reSplashRepoID = regexp.MustCompile(
		`^[A-Za-z0-9_](?:[A-Za-z0-9._-]*[A-Za-z0-9_])?/[A-Za-z0-9_](?:[A-Za-z0-9._-]{0,94}[A-Za-z0-9_])?(?::[A-Za-z0-9][A-Za-z0-9._-]{0,63})?$`,
	)
	reSplashRuntimePrecisionLine  = regexp.MustCompile(`(?i)Runtime precision on GPU family[^\r\n]*`)
	reSplashRuntimePrecisionKV    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_-])(activations|kv(?:_format|\s+cache)?|state(?:_format|\s+format)?|cached(?:_|\s+)states|weights|verify(?:_|\s+)rows)\s*[=:]\s*([A-Za-z0-9][A-Za-z0-9_.-]*)`)
	reSplashRuntimePrecisionSpace = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_-])(weights|kv\s+cache|cached\s+states|state\s+format|activations|verify\s+rows)\s+([A-Za-z0-9][A-Za-z0-9_.-]*)`)
	splashCompareKeys             = []string{
		"kv_format", "state_format", "activations", "weights",
		"verify_rows", "max_concurrent_requests", "disable_ane",
	}
)

func (*splashDriver) ID() string        { return "splash" }
func (*splashDriver) Aliases() []string { return []string{"splash-cli", "incoai-splash"} }

func (*splashDriver) Meta() Metadata {
	return Metadata{
		ID:               "splash",
		DisplayName:      "Splash",
		Description:      "Apple Silicon Metal native LLM inference engine (GGUF & MLX)",
		ModelFormats:     []ModelFormat{ModelFormatGGUF, ModelFormatDirectory},
		PrimaryFormat:    ModelFormatGGUF,
		HomepageURL:      "https://github.com/incoai/splash",
		ReleasesURL:      "https://github.com/incoai/splash/releases",
		SupportsWizard:   true,
		CatalogSortOrder: 45,
		Platforms:        map[string][]string{"darwin": {"metal"}},
	}
}

func (*splashDriver) Capabilities() Capabilities {
	return Capabilities{
		DirectoryModel:             false,
		RequiresRuntimeConfig:      false,
		SupportsLiveQueue:          true,
		SupportsAgentBench:         true,
		SupportsNativeResponsesAPI: true,
		ReportsCachedTokens:        true,
		SupportsExtraArgs:          true,
		SupportsFormalExtraArgs: true,
		SupportsFormalBenchmark: true,
		SupportsParamTuning:     true,
		SupportsNativeAutoTune:  true,
		SupportsContextTuning:   true,
		SupportsMemoryBarKV:     true,
		SupportsServiceReuse:    true,
		SupportsWebUI:           true,
		OfflineHubEnv:           true,
	}
}

func (*splashDriver) Protocol() ProtocolSpec {
	return ProtocolSpec{
		DefaultAdapterID: "local_openai_v1",
		FormalAdapterID:  "local_openai_v1",
		Health: HealthProbeSpec{
			Path:                "/ready",
			AllowModelsFallback: true,
			StatusEndpoint:      "/status",
		},
		VersionPath: "/status",
		Queue: QueueMetricsSpec{
			PrometheusPath:  "/metrics",
			StatusFallback:  "/status",
			MetricPrefixes:  []string{"splash_"},
			LoadedGaugeName: "splash_ready",
		},
		Reasoning:       ReasoningStyleReasoningEffort,
		TimingContract:  "splash.server.timings.v1",
		ServeBinaryHint: "splash",
	}
}

func (*splashDriver) DefaultLaunchEnv() map[string]string { return offlineHubEnv() }

func isValidSplashModelID(id string) bool {
	if !reSplashRepoID.MatchString(id) || strings.Contains(id, "--") || strings.Contains(id, "..") {
		return false
	}
	base, _, _ := strings.Cut(id, ":")
	return !strings.HasSuffix(strings.ToLower(base), ".git") && !strings.HasSuffix(strings.ToLower(id), ".git")
}

func sanitizeSplashRepoSegment(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	s := b.String()
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	for strings.Contains(s, "..") {
		s = strings.ReplaceAll(s, "..", ".")
	}
	for strings.HasSuffix(strings.ToLower(s), ".git") {
		s = s[:len(s)-4]
	}
	s = strings.Trim(s, ".-")
	if len(s) > 96 {
		s = strings.TrimRight(s[:96], ".-")
	}
	for strings.HasSuffix(strings.ToLower(s), ".git") {
		s = strings.TrimRight(s[:len(s)-4], ".-")
	}
	if s == "" {
		return "model"
	}
	return s
}

// ResolveSplashModelArgs normalizes servedRaw into a Splash-valid owner/repo[:variant]
// REPO_ID and reports whether --served-model-name / --announce-served-name alias
// flags are needed to preserve the requested served model name.
func ResolveSplashModelArgs(servedRaw string) (modelID string, needAlias bool) {
	served := strings.TrimSpace(servedRaw)
	if served == "" {
		return "local/model", false
	}
	if isValidSplashModelID(served) {
		return served, false
	}
	candidate := "local/" + sanitizeSplashRepoSegment(served)
	if !isValidSplashModelID(candidate) {
		candidate = "local/model"
	}
	return candidate, true
}

func resolveSplashModelArgs(servedRaw string) (modelID string, needAlias bool) {
	return ResolveSplashModelArgs(servedRaw)
}

func isValidSplashServedModelName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if !unicode.IsPrint(r) || unicode.IsSpace(r) || r == '\\' || r == '%' || r == '?' || r == '#' {
			return false
		}
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// SanitizeSplashServedModelName normalizes raw into an alias accepted by
// Splash's --served-model-name parser: non-empty, printable, no whitespace,
// no URL delimiters (\, %, ?, #), and no empty or dot path segments.
func SanitizeSplashServedModelName(raw string) string {
	served := strings.TrimSpace(raw)
	if isValidSplashServedModelName(served) {
		return served
	}
	var b strings.Builder
	b.Grow(len(served))
	for _, r := range served {
		if r == '/' {
			b.WriteRune(r)
		} else if unicode.IsPrint(r) && !unicode.IsSpace(r) && r != '\\' && r != '%' && r != '?' && r != '#' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	parts := strings.Split(b.String(), "/")
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		for strings.Contains(part, "--") {
			part = strings.ReplaceAll(part, "--", "-")
		}
		if part == "" || part == "." || part == ".." {
			continue
		}
		kept = append(kept, part)
	}
	s := strings.Join(kept, "/")
	if isValidSplashServedModelName(s) {
		return s
	}
	return sanitizeSplashRepoSegment(served)
}

// SplashServedModelNameArgs builds the --served-model-name flag tokens for alias.
// A leading '-' would be parsed as an option by Splash's argparse, so those
// aliases use the attached --served-model-name=<alias> form instead.
func SplashServedModelNameArgs(alias string) []string {
	if strings.HasPrefix(alias, "-") {
		return []string{"--served-model-name=" + alias}
	}
	return []string{"--served-model-name", alias}
}

func (*splashDriver) BuildLaunchArgs(req LaunchArgRequest) ([]string, error) {
	served := strings.TrimSpace(req.ServedModel)
	modelID, needAlias := ResolveSplashModelArgs(served)
	args := []string{"serve", "--model", modelID, "--model-dir", req.ModelPath}
	if needAlias {
		args = append(args, SplashServedModelNameArgs(SanitizeSplashServedModelName(served))...)
		args = append(args, "--announce-served-name")
	}
	if req.ContextSize > 0 {
		args = append(args, "--max-context", strconv.Itoa(req.ContextSize))
	}
	if !req.Standalone {
		args = append(args, "--no-webui", "--max-concurrent-requests", "1")
	}
	return append(args, req.NetworkArgs...), nil
}

func (*splashDriver) ContextFlags() []string     { return []string{"--max-context"} }
func (*splashDriver) ModelOptionFlags() []string { return []string{"--model-dir"} }

func (*splashDriver) UpdateSpec() UpdateSpec {
	return UpdateSpec{
		Strategy:           UpdateStrategyDirectBinary,
		UpgradePlatforms:   []string{"darwin/arm64"},
		GitHubRepos:        []string{"incoai/splash"},
		VersionTagPrefix:   "",
		RequiresInUseGuard: true,
	}
}

func (*splashDriver) TuningSpec() TuningSpec {
	return TuningSpec{
		Supported:       true,
		SectionTitleKey: "services.params.tuning.splash_title",
		KVQuantRules: []KVQuantRule{
			{
				Flags:          []string{"--kv-format"},
				ObservedKey:    "kv_format",
				ReasonPrefix:   "kv_cache_quantized:",
				LosslessValues: []string{"bf16", "f16", "fp16", "f32"},
			},
		},
		ExtraCompareKeys: splashCompareKeys,
	}
}

func (*splashDriver) AutoTuneSpec() AutoTuneSpec {
	return AutoTuneSpec{
		Supported:               true,
		SourceID:                "splash_auto",
		UsesOverlayConfig:       false,
		SupportsAllowSmallDiffs: true,
		SupportsAllowLossy:      true,
		DefaultPresetName:       "splash-tuned",
	}
}

func (*splashDriver) DetectionSpec() DetectionSpec {
	return DetectionSpec{
		ServeBinaryNames: []string{"splash"},
		StandardPaths: map[string][]string{
			"darwin": {"/opt/homebrew/bin/splash", "/usr/local/bin/splash"},
		},
		MacAppBundleRelPath:  "Contents/Resources/splash",
		CommandPreviewPrefix: []string{"splash", "serve", "--model", "<model>"},
	}
}

func (*splashDriver) HardwareSpec() HardwareSpec {
	return HardwareSpec{
		AppleSiliconOnly:   true,
		MinMacOSVersion:    "26.4",
		MinAppleSiliconGen: 3,
		DefaultBackend:     "metal",
	}
}

func (*splashDriver) ExtractRequestedParams(in RequestedParamsInput) map[string]string {
	out := map[string]string{}
	if in.HasCtx && in.ExpectedCtx > 0 {
		out["context_size"] = strconv.FormatInt(in.ExpectedCtx, 10)
	}
	extractFlagTable(in.Args, map[string][]string{
		"context_size":             {"--max-context"},
		"max_memory":               {"--max-memory"},
		"kv_format":                {"--kv-format"},
		"state_format":             {"--state-format"},
		"cached_states":            {"--cached-states"},
		"activations":              {"--activations"},
		"weights":                  {"--weights"},
		"verify_rows":              {"--verify-rows"},
		"max_concurrent_requests":  {"--max-concurrent-requests"},
		"disable_ane":              {"--disable-ane"},
		"language_only":            {"--language-only"},
		"draft_model":              {"--draft-model"},
		"mmproj":                   {"--mmproj"},
		"reasoning_effort":         {"--reasoning-effort"},
		"default_reasoning_effort": {"--default-reasoning-effort"},
		"gpu_share":                {"--gpu-share"},
		"idle_release":             {"--idle-release"},
		"max_cache_disk":           {"--max-cache-disk"},
		"persistent_cache":         {"--persistent-cache"},
		"ple_memory":               {"--ple-memory"},
		"expert_memory":            {"--expert-memory"},
	}, map[string]bool{
		"--persistent-cache": true,
	}, map[string]bool{
		"--disable-ane":   true,
		"--language-only": true,
	}, out)

	for _, lowKey := range []string{"kv_format", "state_format", "activations", "weights", "reasoning_effort", "default_reasoning_effort"} {
		if v, ok := out[lowKey]; ok {
			out[lowKey] = strings.ToLower(strings.TrimSpace(v))
		}
	}
	if dm, ok := out["draft_model"]; ok && (strings.HasPrefix(dm, "/") || strings.HasPrefix(dm, "~/") || strings.Contains(dm, `\`) || strings.HasSuffix(strings.ToLower(dm), ".gguf")) {
		out["draft_model"] = pathBasename(dm)
	}
	if mp, ok := out["mmproj"]; ok {
		out["mmproj"] = pathBasename(mp)
	}
	return out
}

func (*splashDriver) ExtractHTTPObservedParams(in HTTPObservedInput) map[string]ObservedParam {
	out := map[string]ObservedParam{}
	status := decodeEndpointJSON(in.Endpoints["/status"])
	if len(status) == 0 {
		return out
	}
	if caps, ok := asMap(status["capabilities"]); ok {
		if n, ok := asPosInt(caps["max_context_tokens"]); ok {
			out["context_size"] = ObservedParam{Value: strconv.FormatInt(n, 10), Source: "http_status"}
		}
	}
	if ident, ok := asMap(status["identity"]); ok {
		if kv, ok := asMap(ident["kv"]); ok {
			if fmtStr, ok := kv["format"].(string); ok && strings.TrimSpace(fmtStr) != "" {
				out["kv_format"] = ObservedParam{Value: strings.ToLower(strings.TrimSpace(fmtStr)), Source: "http_status"}
			}
		}
		if cache, ok := asMap(ident["cache"]); ok {
			if n, ok := asInt64(cache["cached_states"]); ok && n >= 0 {
				out["cached_states"] = ObservedParam{Value: strconv.FormatInt(n, 10), Source: "http_status"}
			} else if s, ok := cache["cached_states"].(string); ok && strings.TrimSpace(s) != "" {
				out["cached_states"] = ObservedParam{Value: strings.TrimSpace(s), Source: "http_status"}
			}
			if act, ok := cache["activations"].(string); ok && strings.TrimSpace(act) != "" {
				out["activations"] = ObservedParam{Value: strings.ToLower(strings.TrimSpace(act)), Source: "http_status"}
			}
		}
	}
	if mp, ok := asMap(status["memory_plan"]); ok {
		if budget, ok := asMap(mp["budget"]); ok {
			if n, ok := asPosInt(budget["concurrent_requests"]); ok {
				out["max_concurrent_requests"] = ObservedParam{Value: strconv.FormatInt(n, 10), Source: "http_status"}
			}
		}
	}
	return out
}

func (*splashDriver) ExtractLogObservedParams(in LogObservedInput) map[string]ObservedParam {
	out := map[string]ObservedParam{}
	if strings.TrimSpace(in.RawLog) == "" {
		return out
	}
	lines := reSplashRuntimePrecisionLine.FindAllString(in.RawLog, -1)
	if len(lines) == 0 {
		return out
	}
	lastLine := lines[len(lines)-1]
	apply := func(rawKey, rawVal string) {
		k := strings.Join(strings.Fields(strings.ToLower(rawKey)), " ")
		v := strings.TrimRight(strings.ToLower(strings.TrimSpace(rawVal)), ".")
		if v == "" {
			return
		}
		switch k {
		case "kv", "kv_format", "kv cache":
			out["kv_format"] = ObservedParam{Value: v, Source: "startup_log"}
		case "state", "state_format", "state format":
			out["state_format"] = ObservedParam{Value: v, Source: "startup_log"}
		case "cached_states", "cached states":
			out["cached_states"] = ObservedParam{Value: v, Source: "startup_log"}
		case "activations":
			out["activations"] = ObservedParam{Value: v, Source: "startup_log"}
		case "weights":
			out["weights"] = ObservedParam{Value: v, Source: "startup_log"}
		case "verify_rows", "verify rows":
			out["verify_rows"] = ObservedParam{Value: v, Source: "startup_log"}
		}
	}
	for _, m := range reSplashRuntimePrecisionSpace.FindAllStringSubmatch(lastLine, -1) {
		apply(m[1], m[2])
	}
	for _, m := range reSplashRuntimePrecisionKV.FindAllStringSubmatch(lastLine, -1) {
		apply(m[1], m[2])
	}
	return out
}
