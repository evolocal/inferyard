package extensions

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"inferyard/internal/engine"
)

// EngineSpecSchemaVersion is the only supported declarative engine spec schema version.
const EngineSpecSchemaVersion = 1

var (
	engineSpecAllowedFormats      = map[string]bool{"gguf": true, "directory": true, "strata_pack": true, "ninfer": true}
	engineSpecAllowedBackends     = map[string]bool{"metal": true, "cuda": true, "hip": true, "cpu": true}
	engineSpecAllowedAdapters     = map[string]bool{"local_openai_v1": true, "prism_llama_server_v1": true, "kvmem": true, "ninfer": true}
	engineSpecAllowedReasoning    = map[string]bool{"none": true, "chat_template_thinking": true, "reasoning_effort": true}
	engineSpecAllowedPlaceholders = map[string]bool{"{model_path}": true, "{served_model}": true, "{context_size}": true, "{host}": true, "{port}": true, "{runtime_config}": true, "{working_dir}": true}
	engineSpecEnvKeyPattern       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	engineSpecPromMetricPattern   = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
)

// EngineSpec defines a declarative local inference engine driver specification.
type EngineSpec struct {
	SchemaVersion       int                        `json:"schema_version"`
	ID                  string                     `json:"id"`
	Aliases             []string                   `json:"aliases,omitempty"`
	DisplayName         string                     `json:"display_name"`
	Description         string                     `json:"description,omitempty"`
	HomepageURL         string                     `json:"homepage_url,omitempty"`
	ReleasesURL         string                     `json:"releases_url,omitempty"`
	PrimaryFormat       string                     `json:"primary_format,omitempty"`
	ModelFormats        []string                   `json:"model_formats,omitempty"`
	Platforms           map[string][]string        `json:"platforms,omitempty"`
	Capabilities        EngineSpecCapabilities     `json:"capabilities"`
	Protocol            EngineSpecProtocol         `json:"protocol"`
	Detection           EngineSpecDetection        `json:"detection"`
	Hardware            EngineSpecHardware         `json:"hardware"`
	LaunchArgs          []string                   `json:"launch_args"`
	StandaloneArgs      []string                   `json:"standalone_args,omitempty"`
	ContextFlags        []string                   `json:"context_flags,omitempty"`
	ModelOptionFlags    []string                   `json:"model_option_flags,omitempty"`
	DefaultEnv          map[string]string          `json:"default_env,omitempty"`
	HTTPObserved        map[string]HTTPExtractRule `json:"http_observed,omitempty"`
	LogObserved         map[string]LogExtractRule  `json:"log_observed,omitempty"`
	compiledLogObserved map[string]*regexp.Regexp
}

type EngineSpecCapabilities struct {
	DirectoryModel             bool `json:"directory_model,omitempty"`
	RequiresRuntimeConfig      bool `json:"requires_runtime_config,omitempty"`
	SupportsDataDir            bool `json:"supports_data_dir,omitempty"`
	SupportsLiveQueue          bool `json:"supports_live_queue,omitempty"`
	SupportsAgentBench         bool `json:"supports_agent_bench,omitempty"`
	SupportsNativeResponsesAPI bool `json:"supports_native_responses_api,omitempty"`
	ReportsCachedTokens        bool `json:"reports_cached_tokens,omitempty"`
	SupportsExtraArgs          bool `json:"supports_extra_args,omitempty"`
	SupportsFormalExtraArgs    bool `json:"supports_formal_extra_args,omitempty"`
	SupportsFormalBenchmark    bool `json:"supports_formal_benchmark,omitempty"`
	SupportsParamTuning        bool `json:"supports_param_tuning,omitempty"`
	SupportsContextTuning      bool `json:"supports_context_tuning,omitempty"`
	SupportsServiceReuse       bool `json:"supports_service_reuse,omitempty"`
	OfflineHubEnv              bool `json:"offline_hub_env,omitempty"`
}

type EngineSpecProtocol struct {
	DefaultAdapterID string           `json:"default_adapter_id,omitempty"`
	FormalAdapterID  string           `json:"formal_adapter_id,omitempty"`
	Health           EngineSpecHealth `json:"health"`
	VersionPath      string           `json:"version_path,omitempty"`
	Queue            EngineSpecQueue  `json:"queue"`
	Reasoning        string           `json:"reasoning,omitempty"`
	TimingContract   string           `json:"timing_contract,omitempty"`
	ServeBinaryHint  string           `json:"serve_binary_hint,omitempty"`
}

type EngineSpecHealth struct {
	Path                string `json:"path,omitempty"`
	AllowModelsFallback bool   `json:"allow_models_fallback,omitempty"`
	StatusEndpoint      string `json:"status_endpoint,omitempty"`
	UnloadEndpoint      string `json:"unload_endpoint,omitempty"`
	UnloadTimeoutMS     int    `json:"unload_timeout_ms,omitempty"`
}

type EngineSpecQueue struct {
	PrometheusPath  string   `json:"prometheus_path,omitempty"`
	StatusFallback  string   `json:"status_fallback,omitempty"`
	MetricPrefixes  []string `json:"metric_prefixes,omitempty"`
	RequiredMetrics []string `json:"required_metrics,omitempty"`
	OptionalMetrics []string `json:"optional_metrics,omitempty"`
	LoadedGaugeName string   `json:"loaded_gauge_name,omitempty"`
	UsesJSONStatus  bool     `json:"uses_json_status,omitempty"`
}

type EngineSpecDetection struct {
	ServeBinaryNames        []string            `json:"serve_binary_names,omitempty"`
	StandardPaths           map[string][]string `json:"standard_paths,omitempty"`
	PythonSiteMarkers       []string            `json:"python_site_markers,omitempty"`
	PythonEntrypointModules []string            `json:"python_entrypoint_modules,omitempty"`
	AllowsPositionalModel   bool                `json:"allows_positional_model,omitempty"`
	CommandPreviewPrefix    []string            `json:"command_preview_prefix,omitempty"`
}

type EngineSpecHardware struct {
	AppleSiliconOnly bool   `json:"apple_silicon_only,omitempty"`
	MinMacOSVersion  string `json:"min_macos_version,omitempty"`
	MinVRAMMiB       int    `json:"min_vram_mib,omitempty"`
	DefaultBackend   string `json:"default_backend,omitempty"`
}

type HTTPExtractRule struct {
	Endpoint string `json:"endpoint"`
	Path     string `json:"path"`
	Source   string `json:"source,omitempty"`
}

type LogExtractRule struct {
	Pattern string `json:"pattern"`
	Source  string `json:"source,omitempty"`
}

// ParseEngineSpec strictly decodes JSON into an EngineSpec, rejecting unknown fields
// and trailing data, applies defaults, validates all constraints, and precompiles RE2 patterns.
func ParseEngineSpec(raw []byte) (*EngineSpec, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("engine spec: empty JSON input")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var spec EngineSpec
	if err := dec.Decode(&spec); err != nil {
		return nil, fmt.Errorf("engine spec: decode JSON: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("engine spec: unexpected trailing JSON data")
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	return &spec, nil
}

// Validate applies schema defaults, checks all invariants, and precompiles LogObserved RE2 patterns.
func (s *EngineSpec) Validate() error {
	if s == nil || s.SchemaVersion != EngineSpecSchemaVersion {
		return fmt.Errorf("engine spec: nil spec or unsupported schema_version (want %d)", EngineSpecSchemaVersion)
	}
	if !engine.IsValidCanonicalID(s.ID) || strings.TrimSpace(s.DisplayName) == "" {
		return fmt.Errorf("engine spec: invalid canonical id %q or empty display_name", s.ID)
	}
	seenAlias := make(map[string]bool, len(s.Aliases))
	for _, a := range s.Aliases {
		if !engine.IsValidCanonicalID(a) || a == s.ID || seenAlias[a] {
			return fmt.Errorf("engine spec: %q invalid or duplicate alias %q", s.ID, a)
		}
		seenAlias[a] = true
	}
	s.PrimaryFormat = cmp.Or(s.PrimaryFormat, string(engine.ModelFormatDirectory))
	s.Protocol.DefaultAdapterID = cmp.Or(s.Protocol.DefaultAdapterID, "local_openai_v1")
	s.Protocol.Health.Path = cmp.Or(s.Protocol.Health.Path, "/health")
	s.Protocol.Reasoning = cmp.Or(s.Protocol.Reasoning, string(engine.ReasoningStyleNone))
	if len(s.ModelFormats) == 0 {
		s.ModelFormats = []string{s.PrimaryFormat}
	}
	if !engineSpecAllowedFormats[s.PrimaryFormat] || !engineSpecAllowedAdapters[s.Protocol.DefaultAdapterID] || !engineSpecAllowedReasoning[s.Protocol.Reasoning] ||
		(s.Protocol.FormalAdapterID != "" && !engineSpecAllowedAdapters[s.Protocol.FormalAdapterID]) ||
		(s.Hardware.DefaultBackend != "" && !engineSpecAllowedBackends[s.Hardware.DefaultBackend]) {
		return fmt.Errorf("engine spec: unsupported primary_format=%q default_adapter_id=%q formal_adapter_id=%q reasoning=%q default_backend=%q",
			s.PrimaryFormat, s.Protocol.DefaultAdapterID, s.Protocol.FormalAdapterID, s.Protocol.Reasoning, s.Hardware.DefaultBackend)
	}
	for _, f := range s.ModelFormats {
		if !engineSpecAllowedFormats[f] {
			return fmt.Errorf("engine spec: unsupported model_formats entry %q", f)
		}
	}
	for _, goos := range slices.Sorted(maps.Keys(s.Platforms)) {
		if strings.TrimSpace(goos) == "" || len(s.Platforms[goos]) == 0 {
			return fmt.Errorf("engine spec: platform %q must be non-empty with at least one backend", goos)
		}
		for _, b := range s.Platforms[goos] {
			if !engineSpecAllowedBackends[b] {
				return fmt.Errorf("engine spec: platform %q has unsupported backend %q", goos, b)
			}
		}
	}
	if s.Hardware.MinVRAMMiB < 0 || s.Protocol.Health.UnloadTimeoutMS < 0 {
		return fmt.Errorf("engine spec: min_vram_mib and unload_timeout_ms must be >= 0")
	}
	for _, m := range append(slices.Clone(s.Protocol.Queue.RequiredMetrics), s.Protocol.Queue.OptionalMetrics...) {
		if !engineSpecPromMetricPattern.MatchString(m) {
			return fmt.Errorf("engine spec: invalid Prometheus metric name %q", m)
		}
	}
	if len(s.LaunchArgs) == 0 {
		return fmt.Errorf("engine spec: launch_args must be non-empty")
	}
	if err := engineSpecValidateArgTokens("launch_args", s.LaunchArgs); err != nil {
		return err
	}
	if err := engineSpecValidateArgTokens("standalone_args", s.StandaloneArgs); err != nil {
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(s.DefaultEnv)) {
		if !engineSpecEnvKeyPattern.MatchString(k) {
			return fmt.Errorf("engine spec: invalid default_env key %q", k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(s.HTTPObserved)) {
		rule := s.HTTPObserved[k]
		if strings.TrimSpace(k) == "" || strings.TrimSpace(rule.Endpoint) == "" ||
			slices.ContainsFunc(strings.Split(rule.Path, "."), func(seg string) bool { return strings.TrimSpace(seg) == "" }) {
			return fmt.Errorf("engine spec: http_observed[%q] invalid dot path %q or endpoint %q", k, rule.Path, rule.Endpoint)
		}
	}
	compiled := make(map[string]*regexp.Regexp, len(s.LogObserved))
	for _, k := range slices.Sorted(maps.Keys(s.LogObserved)) {
		rule := s.LogObserved[k]
		if strings.TrimSpace(k) == "" || rule.Pattern == "" {
			return fmt.Errorf("engine spec: log_observed[%q] requires non-empty key and pattern", k)
		}
		re, err := regexp.Compile(rule.Pattern)
		if err != nil {
			return fmt.Errorf("engine spec: log_observed[%q] invalid RE2 pattern: %w", k, err)
		}
		if re.NumSubexp() < 1 {
			return fmt.Errorf("engine spec: log_observed[%q] pattern %q must define at least 1 capture group", k, rule.Pattern)
		}
		compiled[k] = re
	}
	s.compiledLogObserved = compiled
	return nil
}

func engineSpecValidateArgTokens(field string, tokens []string) error {
	for i, tok := range tokens {
		for pos := 0; pos < len(tok); {
			open, closeIdx := strings.IndexByte(tok[pos:], '{'), strings.IndexByte(tok[pos:], '}')
			if closeIdx >= 0 && (open < 0 || closeIdx < open) {
				return fmt.Errorf("engine spec: %s[%d] has unmatched '}' in %q", field, i, tok)
			}
			if open < 0 {
				break
			}
			start := pos + open
			closeRel := strings.IndexByte(tok[start+1:], '}')
			if closeRel < 0 {
				return fmt.Errorf("engine spec: %s[%d] has unclosed placeholder in %q", field, i, tok)
			}
			if ph := tok[start : start+closeRel+2]; !engineSpecAllowedPlaceholders[ph] {
				return fmt.Errorf("engine spec: %s[%d] uses unsupported placeholder %q", field, i, ph)
			}
			pos = start + closeRel + 2
		}
	}
	return nil
}
