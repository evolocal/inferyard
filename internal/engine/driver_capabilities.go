package engine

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

// StartupEvidenceParser is implemented by engine drivers to own all wire-level
// CLI flag tables, HTTP endpoint parsers, and startup log regexes without
// central switch statements in internal/evidence.
type StartupEvidenceParser interface {
	ExtractRequestedParams(in RequestedParamsInput) map[string]string
	ExtractHTTPObservedParams(in HTTPObservedInput) map[string]ObservedParam
	ExtractLogObservedParams(in LogObservedInput) map[string]ObservedParam
}

// StartupParamMatcher is optionally implemented by engine drivers that have
// engine-specific verification tolerances (e.g. llama.cpp gpu_layers N/N,
// oMLX startup log byte-size rounding).
type StartupParamMatcher interface {
	MatchStartupParam(key, requested string, observed ObservedParam) (matched bool, handled bool)
}

// LaunchArgRequest is a pure data request passed to a driver's LaunchArgBuilder.
type LaunchArgRequest struct {
	Executable       string
	WorkingDirectory string
	ModelPath        string
	ServedModel      string
	ContextSize      int
	NetworkArgs      []string // e.g. ["--host", "127.0.0.1", "--port", "48857"]
	System           string   // Darwin | Linux | Windows
	Backend          string   // metal | cuda | hip | cpu
	Standalone       bool
	RuntimeConfig    string   // e.g. strata-*.json path
	ServerScriptPath string   // pre-resolved script path when applicable (e.g. server.py or mlx_server.py)
	PLEPaths           []string // llama.cpp optional companion --ple files
	OMLXBasePath       string   // oMLX optional --base-path
	ExecutableIsPython bool     // oMLX Python module vs standalone CLI binary
	UseMLXVLM          bool     // mlx-lm vision server mode
	HasMTP             bool     // ninfer MTP container flag
	VLLMEager          bool     // vLLM enforce-eager mode
}

// LaunchArgBuilder is implemented by engine drivers to own startup argv
// assembly and CLI flag declarations (context/model flags).
type LaunchArgBuilder interface {
	BuildLaunchArgs(req LaunchArgRequest) ([]string, error)
	ContextFlags() []string
	ModelOptionFlags() []string
}

// UpdateStrategy identifies how an engine is upgraded by CLI / Studio.
type UpdateStrategy string

const (
	UpdateStrategyDirectBinary UpdateStrategy = "direct_binary"
	UpdateStrategyManagedVenv  UpdateStrategy = "managed_venv"
	UpdateStrategyManagedSetup UpdateStrategy = "managed_setup"
	UpdateStrategyExternal     UpdateStrategy = "external"
)

// UpdateSpec declares an engine driver's self-contained upgrade contract so
// update evaluation, execution, and regression tests do not hardcode engine names.
type UpdateSpec struct {
	Strategy             UpdateStrategy
	UpgradePlatforms     []string // e.g. ["darwin/arm64", "linux/amd64", "windows/amd64"]
	VenvPackage          string   // primary pip package for UpdateStrategyManagedVenv
	CompanionPackages    []string // e.g. ["mlx-vlm", "tiktoken"]
	ReleaseDistributions []string // e.g. ["official", "PrismML"] for llama-cpp
	GitHubRepos          []string // upstream release repos queried for update checks
	PyPIPackage          string   // upstream PyPI package queried for update checks
	RequiresInUseGuard   bool     // block in-place upgrade when service is running
}

// UpdateStrategyProvider is implemented by engine drivers to expose their
// authoritative upgrade specification.
type UpdateStrategyProvider interface {
	UpdateSpec() UpdateSpec
}

// TuningSpec declares Studio UI tuning metadata owned by each driver.
type TuningSpec struct {
	Supported             bool
	SectionTitleKey       string // l10n key for tuning card title
	HideInFormalMode      bool   // e.g. mlx-lm formal benchmark mode
	MinReusableContext    int64  // 0 uses global default
	DefaultContextIfUnset int64  // 0 leaves unset
}

// TuningSpecProvider is implemented by engine drivers to own Studio UI tuning
// visibility and context defaults without family switches in studio/internal/pages.
type TuningSpecProvider interface {
	TuningSpec() TuningSpec
}
