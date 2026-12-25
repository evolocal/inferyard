// Package engine defines the contract and static built-in table for local
// inference engine drivers.
package engine

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// ReasoningStyle declares how an engine expects thinking/reasoning toggles on
// OpenAI-compatible chat completion requests.
type ReasoningStyle string

const (
	ReasoningStyleNone                 ReasoningStyle = "none"
	ReasoningStyleChatTemplateThinking ReasoningStyle = "chat_template_thinking"
	ReasoningStyleReasoningEffort      ReasoningStyle = "reasoning_effort"
)

// ModelFormat identifies the primary local model artifact layout consumed by a driver.
type ModelFormat string

const (
	ModelFormatGGUF       ModelFormat = "gguf"
	ModelFormatDirectory  ModelFormat = "directory"
	ModelFormatStrataPack ModelFormat = "strata_pack"
	ModelFormatNInfer     ModelFormat = "ninfer"
)

// Metadata holds immutable descriptive facts owned by one engine driver.
type Metadata struct {
	ID                  string
	DisplayName         string
	Description         string
	ModelFormats        []ModelFormat
	PrimaryFormat       ModelFormat
	HomepageURL         string
	ReleasesURL         string
	EnvRootVar          string // e.g. STRATA_ROOT, POLYSTRATA_ROOT
	SupportsWizard      bool
	ExternalApp         bool
	CatalogSortOrder    int
	Platforms           map[string][]string // GOOS -> supported backends (metal/cuda/hip/cpu)
	BackendDisplayNames map[string]string   // optional backend -> display name override (e.g. metal -> vllm-metal)
}

// Capabilities declares opt-in runtime and lifecycle behaviors so callers
// dispatch by capability rather than hardcoding engine names.
type Capabilities struct {
	DirectoryModel           bool
	RequiresRuntimeConfig    bool // e.g. strata-*.json config file
	SupportsDataDir          bool
	SupportsLiveQueue          bool
	SupportsAgentBench         bool // supports 128K-200K Agent Interaction benchmark runs via observing proxy
	SupportsNativeResponsesAPI bool // engine natively serves /v1/responses without needing the Responses<->Chat bridge
	ReportsCachedTokens        bool // engine emits cache_n or prompt_tokens_details.cached_tokens
	SupportsExtraArgs          bool
	SupportsFormalExtraArgs  bool // whether formal benchmark runs accept extra_args
	SupportsFormalMode       bool // e.g. mlx-lm formal wrapper mode
	SupportsFormalBenchmark  bool // whether formal benchmark runs are supported
	SupportsParamTuning      bool
	SupportsNativeAutoTune   bool // engine ships a built-in auto-tuner (e.g. strata tune auto)
	SupportsContextTuning    bool
	SupportsMemoryBarKV      bool // show KV-cache memory bar in Studio param drawer
	SupportsGracefulUnload   bool
	SupportsModelPreparation bool
	SupportsCustomSizing     bool
	SupportsServiceReuse     bool
	SupportsWebUI            bool
	WebUIPathSuffix          string // optional path suffix for WebUI URL (e.g. "/admin")
	RequiresLoopbackHostIP   bool   // inject loopback IPC env (e.g. VLLM_HOST_IP) when non-LAN
	OfflineHubEnv            bool   // inject HF_HUB_OFFLINE / TRANSFORMERS_OFFLINE by default
}

// HealthProbeSpec declares how supervisor probes determine engine readiness.
type HealthProbeSpec struct {
	Path                string         // default "/health"
	RequireJSONFields   map[string]any // exact field assertions when non-empty
	AllowModelsFallback bool           // fall back to /v1/models on 404/405
	PreloadFailureKey   string         // e.g. "preload_failures" for MLX-VLM
	StatusEndpoint      string         // optional secondary status endpoint
	UnloadEndpoint      string         // optional graceful unload path before SIGTERM
	UnloadTimeoutMS     int            // 0 uses supervisor default
}

// QueueMetricsSpec declares how formal benchmark runs observe live queue state.
type QueueMetricsSpec struct {
	PrometheusPath  string   // e.g. "/metrics" or "/metrics/prometheus"
	StatusFallback  string   // e.g. "/status" or "/api/status"
	MetricPrefixes  []string // e.g. ["llamacpp:"], ["vllm:"], ["strata:"]
	LoadedGaugeName string   // e.g. "strata:model_loaded"
	UsesJSONStatus  bool
}

// ProtocolSpec declares wire-level HTTP, telemetry, and timing semantics for one engine.
type ProtocolSpec struct {
	DefaultAdapterID string // e.g. "local_openai_v1", "ninfer"
	FormalAdapterID  string // formal benchmark adapter when different from standalone
	Health           HealthProbeSpec
	VersionPath      string // e.g. "/props", "/version", "/api/status", "/v1/status"
	Queue            QueueMetricsSpec
	Reasoning        ReasoningStyle
	TimingContract   string // e.g. "strata.server.timings.v1", "omlx.server.timings.v1"
	ServeBinaryHint  string // advisory process/command identity hint
}

// ObservedParam captures one runtime-observed startup parameter and its provenance.
type ObservedParam struct {
	Value  string
	Source string
	Full   bool // true when gpu_layers offloaded N/N (all layers on GPU)
}

// RequestedParamsInput carries engine config, CLI args, and expected context
// for driver-owned requested startup parameter extraction.
type RequestedParamsInput struct {
	EngineConfig map[string]any
	Args         []string
	ExpectedCtx  int64
	HasCtx       bool
}

// HTTPObservedInput carries captured HTTP capability endpoints for driver-owned
// observed parameter extraction.
type HTTPObservedInput struct {
	EngineConfig map[string]any
	Endpoints    map[string]any
}

// LogObservedInput carries captured server startup logs for driver-owned
// observed parameter extraction.
type LogObservedInput struct {
	RawLog   string
	HasDraft bool
}

// LaunchArgRequest is a pure data request passed to a driver's LaunchArgBuilder.
type LaunchArgRequest struct {
	Executable         string
	WorkingDirectory   string
	ModelPath          string
	ServedModel        string
	ContextSize        int
	NetworkArgs        []string // e.g. ["--host", "127.0.0.1", "--port", "48857"]
	System             string   // Darwin | Linux | Windows
	Backend            string   // metal | cuda | hip | cpu
	Standalone         bool
	RuntimeConfig      string   // e.g. strata-*.json path
	ServerScriptPath   string   // pre-resolved script path when applicable
	PLEPaths           []string // llama.cpp optional companion --ple files
	OMLXBasePath       string   // oMLX optional --base-path
	ExecutableIsPython bool     // oMLX Python module vs standalone CLI binary
	UseMLXVLM          bool     // mlx-lm vision server mode
	HasMTP             bool     // ninfer MTP container flag
	VLLMEager          bool     // vLLM enforce-eager mode
}

// UpdateStrategy identifies how an engine is upgraded by CLI / Studio.
type UpdateStrategy string

const (
	UpdateStrategyDirectBinary UpdateStrategy = "direct_binary"
	UpdateStrategyManagedVenv  UpdateStrategy = "managed_venv"
	UpdateStrategyManagedSetup UpdateStrategy = "managed_setup"
	UpdateStrategyExternal     UpdateStrategy = "external"
)

// UpdateSpec declares an engine driver's self-contained upgrade contract.
type UpdateSpec struct {
	Strategy             UpdateStrategy
	UpgradePlatforms     []string          // e.g. ["darwin/arm64", "linux/amd64", "windows/amd64"]
	VenvPackage          string            // primary pip package for UpdateStrategyManagedVenv
	CompanionPackages    []string          // e.g. ["mlx-vlm", "tiktoken"]
	MinCompanionVersions map[string]string // e.g. {"mlx-vlm": "0.8.4"}
	ReleaseDistributions []string          // e.g. ["official", "PrismML"] for llama-cpp
	GitHubRepos          []string          // upstream release repos queried for update checks
	PyPIPackage          string            // upstream PyPI package queried for update checks
	VersionTagPrefix     string            // optional git tag prefix to strip (e.g. "v")
	RequiresInUseGuard   bool              // block in-place upgrade when service is running
}

// KVQuantRule declares how one CLI flag / observed parameter classifies lossy KV-cache quantization.
type KVQuantRule struct {
	Flags          []string
	ObservedKey    string
	ReasonPrefix   string
	LosslessValues []string
}

// TuningSpec declares Studio UI tuning, sweep, and trial comparison metadata owned by each driver.
type TuningSpec struct {
	Supported                   bool
	SectionTitleKey             string // l10n key for tuning card title
	HideInFormalMode            bool   // e.g. mlx-lm formal benchmark mode
	MinReusableContext          int64  // 0 uses global default
	DefaultContextIfUnset       int64  // 0 leaves unset
	SweepMaxContextSize         int64  // 0 means no engine-specific cap
	StructuralColdCacheReason   string // non-empty when formal server cannot reuse prompt cache
	KVQuantRules                []KVQuantRule
	ExtraCompareKeys            []string // additional tuning keys to include in trial comparison
	SupportsStartupArgsFallback bool     // fall back to parsed startup_args when pre_idle observation is absent
}

// AutoTuneSpec declares declarative native auto-tuning capabilities owned by a driver.
type AutoTuneSpec struct {
	Supported               bool
	SourceID                string // e.g. "strata_auto", "splash_auto"
	UsesOverlayConfig       bool   // true: JSON runtime overlay (Strata); false: direct CLI flags (Splash)
	SupportsAllowSmallDiffs bool
	SupportsAllowLossy      bool
	DefaultPresetName       string // e.g. "strata-tuned", "splash-tuned"
}

// DetectionSpec declares binary names, install layouts, Python markers, and command previews.
type DetectionSpec struct {
	ServeBinaryNames        []string
	StandardPaths           map[string][]string // GOOS -> candidate paths
	MacAppBundleRelPath     string              // relative path inside .app bundle on macOS
	PythonSiteMarkers       []string            // relative paths under site-packages
	PythonEntrypointModules []string            // python -m <module> entrypoints
	RewrittenProcessTitles  []string            // setproctitle binary aliases (e.g. omlx-server)
	AllowsPositionalModel   bool     // accepts positional <model> argument
	CommandPreviewPrefix    []string // tokens preceding model/flags in copy-paste previews
	PreviewGPULayersFlag    string   // optional standalone CLI flag for GPU layers (e.g. "--n-gpu-layers")
	PreviewThreadsFlag      string   // optional standalone CLI flag for CPU threads (e.g. "--threads")
}

// HardwareSpec declares hardware/platform constraints owned by one engine driver.
type HardwareSpec struct {
	AppleSiliconOnly       bool
	MinMacOSVersion        string
	MinAppleSiliconGen     int
	MinVRAMMiB             int
	SupportedGPUSeries     []string
	SupportsAppleMetalVenv bool
	DefaultBackend         string
}

// DetectionSpecProvider exposes a driver's installation and process detection metadata.
type DetectionSpecProvider interface {
	DetectionSpec() DetectionSpec
}

// HardwareSpecProvider exposes a driver's hardware/platform requirements.
type HardwareSpecProvider interface {
	HardwareSpec() HardwareSpec
}

// Driver is the core lifecycle contract implemented by every built-in engine driver.
type Driver interface {
	ID() string
	Aliases() []string
	Meta() Metadata
	Capabilities() Capabilities
	Protocol() ProtocolSpec
}

// EnvHookProvider is implemented by drivers that inject default process env vars.
type EnvHookProvider interface {
	DefaultLaunchEnv() map[string]string
}

// GracefulUnloader is implemented by drivers supporting HTTP unload before SIGTERM.
type GracefulUnloader interface {
	UnloadBeforeStop(ctx context.Context, endpoint string) error
}

// StartupEvidenceParser owns wire-level CLI flag tables, HTTP endpoint parsers,
// and startup log regexes for one engine driver.
type StartupEvidenceParser interface {
	ExtractRequestedParams(in RequestedParamsInput) map[string]string
	ExtractHTTPObservedParams(in HTTPObservedInput) map[string]ObservedParam
	ExtractLogObservedParams(in LogObservedInput) map[string]ObservedParam
}

// StartupParamMatcher applies engine-specific startup parameter verification tolerances.
type StartupParamMatcher interface {
	MatchStartupParam(key, requested string, observed ObservedParam) (matched bool, handled bool)
}

// LaunchArgBuilder owns startup argv assembly and context/model CLI flag declarations.
type LaunchArgBuilder interface {
	BuildLaunchArgs(req LaunchArgRequest) ([]string, error)
	ContextFlags() []string
	ModelOptionFlags() []string
}

// UpdateStrategyProvider exposes a driver's authoritative upgrade specification.
type UpdateStrategyProvider interface {
	UpdateSpec() UpdateSpec
}

// TuningSpecProvider exposes a driver's Studio UI tuning metadata.
type TuningSpecProvider interface {
	TuningSpec() TuningSpec
}

// AutoTuneSpecProvider exposes a driver's declarative native auto-tuning specification.
type AutoTuneSpecProvider interface {
	AutoTuneSpec() AutoTuneSpec
}

// canonicalIDPattern matches the cross-repo canonical engine identifier contract
// (lowercase ASCII, 1..40 chars).
var canonicalIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)

// NormalizeID trims and lowercases an engine family or alias identifier.
func NormalizeID(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// IsValidCanonicalID reports whether id conforms to the canonical engine ID contract.
func IsValidCanonicalID(id string) bool {
	return canonicalIDPattern.MatchString(id)
}

// ValidateDriver checks structural invariants of a driver definition.
func ValidateDriver(d Driver) error {
	if d == nil {
		return fmt.Errorf("engine: nil driver")
	}
	id := d.ID()
	if !IsValidCanonicalID(id) {
		return fmt.Errorf("engine: invalid canonical driver id %q (must match %s)", id, canonicalIDPattern.String())
	}
	meta := d.Meta()
	if meta.ID != "" && meta.ID != id {
		return fmt.Errorf("engine: driver %q metadata ID mismatch (%q)", id, meta.ID)
	}
	if strings.TrimSpace(meta.DisplayName) == "" {
		return fmt.Errorf("engine: driver %q must declare a non-empty DisplayName", id)
	}
	if strings.TrimSpace(d.Protocol().DefaultAdapterID) == "" {
		return fmt.Errorf("engine: driver %q must declare a non-empty DefaultAdapterID", id)
	}
	for _, alias := range d.Aliases() {
		norm := NormalizeID(alias)
		if norm == "" || norm == id {
			return fmt.Errorf("engine: driver %q invalid alias %q", id, alias)
		}
	}
	return nil
}

// As checks whether driver d implements an optional capability interface T.
func As[T any](d Driver) (T, bool) {
	if d == nil {
		var zero T
		return zero, false
	}
	v, ok := d.(T)
	return v, ok
}

// Static compile-time table of all built-in engine drivers.
var (
	builtinDrivers = []Driver{
		&llamaCppDriver{},
		&mlxLMDriver{},
		&vllmDriver{},
		&omlxDriver{},
		&splashDriver{},
		polystrataDriver,
		strataDriver,
		&ninferDriver{},
	}
	driversByID    map[string]Driver
	driversByAlias map[string]Driver
	sortedIDs      []string
)

func init() {
	driversByID = make(map[string]Driver, len(builtinDrivers))
	driversByAlias = make(map[string]Driver, len(builtinDrivers))
	sortedIDs = make([]string, 0, len(builtinDrivers))
	for _, d := range builtinDrivers {
		id := d.ID()
		driversByID[id] = d
		sortedIDs = append(sortedIDs, id)
		for _, alias := range d.Aliases() {
			driversByAlias[NormalizeID(alias)] = d
		}
	}
	slices.Sort(sortedIDs)
}

// Get returns the driver matching exact canonical ID (after trim/lowercase).
func Get(id string) (Driver, bool) {
	d, ok := driversByID[NormalizeID(id)]
	return d, ok
}

// Lookup resolves either a canonical ID or a compatibility alias.
func Lookup(idOrAlias string) (Driver, bool) {
	norm := NormalizeID(idOrAlias)
	if d, ok := driversByID[norm]; ok {
		return d, true
	}
	d, ok := driversByAlias[norm]
	return d, ok
}

// Has reports whether id is a canonical built-in driver ID.
func Has(id string) bool {
	_, ok := Get(id)
	return ok
}

// IDs returns a sorted snapshot of canonical built-in driver IDs.
func IDs() []string {
	return slices.Clone(sortedIDs)
}

// All returns all built-in drivers in deterministic order.
func All() []Driver {
	return slices.Clone(builtinDrivers)
}

// CapabilitiesOf returns the capabilities of the driver matching idOrAlias.
func CapabilitiesOf(idOrAlias string) (Capabilities, bool) {
	d, ok := Lookup(idOrAlias)
	if !ok {
		return Capabilities{}, false
	}
	return d.Capabilities(), true
}

// ProtocolOf returns the protocol specification of the driver matching idOrAlias.
func ProtocolOf(idOrAlias string) (ProtocolSpec, bool) {
	d, ok := Lookup(idOrAlias)
	if !ok {
		return ProtocolSpec{}, false
	}
	return d.Protocol(), true
}

func offlineHubEnv() map[string]string {
	return map[string]string{
		"HF_HUB_OFFLINE":           "1",
		"TRANSFORMERS_OFFLINE":     "1",
		"HF_HUB_DISABLE_TELEMETRY": "1",
	}
}
