// Package engine defines the pure, dependency-free contract and registry for
// local inference engine drivers.
//
// Architectural boundary:
//   - This package MUST NOT import any concrete driver package under
//     internal/engine/drivers/... or any high-level orchestration package.
//   - Concrete drivers register themselves via internal/engine/drivers/all (or
//     individually in isolated unit tests).
package engine

import "context"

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

// AcquireMode describes how a platform build of an engine is installed.
type AcquireMode string

const (
	AcquireModeDirectDownload AcquireMode = "direct_download"
	AcquireModeManagedVenv    AcquireMode = "managed_venv"
	AcquireModeManagedSetup   AcquireMode = "managed_setup"
	AcquireModeManualArchive  AcquireMode = "manual_archive"
	AcquireModeExternalPage   AcquireMode = "external_page"
)

// Metadata holds immutable descriptive facts owned by one engine driver.
type Metadata struct {
	ID             string
	DisplayName    string
	Description    string
	ModelFormats   []ModelFormat
	PrimaryFormat  ModelFormat
	HomepageURL    string
	ReleasesURL    string
	EnvRootVar     string // e.g. STRATA_ROOT, POLYSTRATA_ROOT
	SupportsWizard bool
	ExternalApp    bool
	Platforms      map[string][]string // GOOS -> supported backends (metal/cuda/hip/cpu)
}

// Capabilities declares opt-in runtime and lifecycle behaviors so callers
// dispatch by capability rather than hardcoding engine names.
type Capabilities struct {
	DirectoryModel           bool
	RequiresRuntimeConfig    bool // e.g. strata-*.json config file
	SupportsDataDir          bool
	SupportsLiveQueue        bool
	SupportsContextSpeed     bool
	SupportsExtraArgs        bool
	SupportsParamTuning      bool
	SupportsGracefulUnload   bool
	SupportsModelPreparation bool
	SupportsCustomSizing     bool
	OfflineHubEnv            bool // inject HF_HUB_OFFLINE / TRANSFORMERS_OFFLINE by default
}

// HealthProbeSpec declares how supervisor probes determine engine readiness.
type HealthProbeSpec struct {
	Path                string            // default "/health"
	RequireJSONFields   map[string]any    // exact field assertions when non-empty (e.g. service=="strata", loaded==true)
	AllowModelsFallback bool              // fall back to /v1/models on 404/405
	PreloadFailureKey   string            // e.g. "preload_failures" for MLX-VLM
	StatusEndpoint      string            // optional secondary status endpoint (e.g. "/v1/status", "/api/status")
	UnloadEndpoint      string            // optional graceful unload path before SIGTERM (e.g. "/unload")
	UnloadTimeoutMS     int               // 0 uses supervisor default
}

// QueueMetricsSpec declares how formal benchmark runs observe live queue state.
type QueueMetricsSpec struct {
	PrometheusPath   string   // e.g. "/metrics" or "/metrics/prometheus"
	StatusFallback   string   // e.g. "/status" or "/api/status"
	MetricPrefixes   []string // e.g. ["llamacpp:"], ["vllm:"], ["strata:"]
	LoadedGaugeName  string   // e.g. "strata:model_loaded"
	UsesJSONStatus   bool
}

// ProtocolSpec declares wire-level HTTP, telemetry, and timing semantics for
// one engine without sharing predicates across drivers.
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

// InstallationSpec is a neutral snapshot of a local engine installation
// declaration passed to driver validation and closure helpers.
type InstallationSpec struct {
	Family            string
	Executable        string
	WorkingDirectory  string
	DataDir           string
	Version           string
	RuntimeRoots      []string
	Environment       map[string]string
	WorkerEnvironment map[string]string
}

// DetectedInstall describes a single local engine installation discovered on disk.
type DetectedInstall struct {
	Family           string
	Executable       string
	WorkingDirectory string
	DataDir          string
	Version          string
	Source           string // e.g. "env", "managed", "path", "app_bundle"
	RuntimeRoots     []string
	Environment      map[string]string
	Warnings         []string
}

// DetectOptions configures driver discovery.
type DetectOptions struct {
	Env        map[string]string
	ExtraRoots []string
	SearchPATH bool
	System     string // Darwin / Linux / Windows
	Arch       string // arm64 / x64
}

// LaunchPlan is a pure data description of how the host supervisor spawns the
// real inference process directly (preserving OS PID/inode/port evidence binding).
type LaunchPlan struct {
	Executable       string
	Args             []string
	WorkingDirectory string
	Environment      map[string]string
	RuntimeConfig    string // optional generated/rebound config file path
	RuntimeConfigSHA string
	Protocol         ProtocolSpec
}

// TunableParamSpec describes one user-tunable launch parameter exposed to CLI/Studio.
type TunableParamSpec struct {
	Key         string
	Label       string
	Kind        string // "int", "float", "bool", "string"
	Default     any
	Description string
}

// Driver is the core lifecycle contract implemented by every engine driver.
// Keep implementations self-contained under internal/engine/drivers/<id>/.
type Driver interface {
	ID() string
	Aliases() []string
	Meta() Metadata
	Capabilities() Capabilities
	Protocol() ProtocolSpec
}

// LayoutValidator is optionally implemented by drivers with structured runtime
// directory layouts (such as Strata Terminal or PolyStrata source/venv trees).
type LayoutValidator interface {
	ValidateLayout(root, executable, system string) (binaries map[string]string, err error)
	FindEngineBinaries(root, system, backend string) map[string]string
	ResolveServerScript(root string) string
}

// EnvHookProvider is optionally implemented by drivers that inject default
// process environment variables (e.g. offline hub flags, component dirs, IPC).
type EnvHookProvider interface {
	DefaultLaunchEnv(inst InstallationSpec) map[string]string
}

// GracefulUnloader is optionally implemented by drivers that support HTTP
// model unloading before process termination.
type GracefulUnloader interface {
	UnloadBeforeStop(ctx context.Context, endpoint string) error
}

// ParamTuner is optionally implemented by drivers that expose tunable startup
// parameters to CLI and Studio UI.
type ParamTuner interface {
	TunableParams() []TunableParamSpec
}
