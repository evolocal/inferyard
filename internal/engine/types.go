package engine

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
)

type ReasoningStyle string

const (
	ReasoningStyleNone                 ReasoningStyle = "none"
	ReasoningStyleChatTemplateThinking ReasoningStyle = "chat_template_thinking"
	ReasoningStyleReasoningEffort      ReasoningStyle = "reasoning_effort"
)

type ModelFormat string

const (
	ModelFormatGGUF       ModelFormat = "gguf"
	ModelFormatDirectory  ModelFormat = "directory"
	ModelFormatStrataPack ModelFormat = "strata_pack"
	ModelFormatNInfer     ModelFormat = "ninfer"
)

type Metadata struct {
	ID                  string
	DisplayName         string
	Description         string
	ModelFormats        []ModelFormat
	PrimaryFormat       ModelFormat
	HomepageURL         string
	ReleasesURL         string
	EnvRootVar          string
	SupportsWizard      bool
	ExternalApp         bool
	CatalogSortOrder    int
	Platforms           map[string][]string
	BackendDisplayNames map[string]string
}

type Capabilities struct {
	DirectoryModel             bool
	RequiresRuntimeConfig      bool
	SupportsDataDir            bool
	SupportsLiveQueue          bool
	SupportsAgentBench         bool
	SupportsNativeResponsesAPI bool
	ReportsCachedTokens        bool
	SupportsExtraArgs          bool
	SupportsFormalExtraArgs    bool
	SupportsFormalMode         bool
	SupportsFormalBenchmark    bool
	SupportsParamTuning        bool
	SupportsNativeAutoTune     bool
	SupportsContextTuning      bool
	SupportsMemoryBarKV        bool
	SupportsGracefulUnload     bool
	SupportsModelPreparation   bool
	SupportsCustomSizing       bool
	SupportsServiceReuse       bool
	SupportsWebUI              bool
	WebUIPathSuffix            string
	RequiresLoopbackHostIP     bool
	OfflineHubEnv              bool
}

type HealthProbeSpec struct {
	Path                string
	RequireJSONFields   map[string]any
	AllowModelsFallback bool
	PreloadFailureKey   string
	StatusEndpoint      string
	UnloadEndpoint      string
	UnloadTimeoutMS     int
}

type QueueMetricsSpec struct {
	PrometheusPath  string
	StatusFallback  string
	MetricPrefixes  []string
	RequiredMetrics []string
	OptionalMetrics []string
	LoadedGaugeName string
	UsesJSONStatus  bool
}

type ProtocolSpec struct {
	DefaultAdapterID string
	FormalAdapterID  string
	Health           HealthProbeSpec
	VersionPath      string
	Queue            QueueMetricsSpec
	Reasoning        ReasoningStyle
	TimingContract   string
	ServeBinaryHint  string
}

type ObservedParam struct {
	Value, Source string
	Full          bool
}

type RequestedParamsInput struct {
	EngineConfig map[string]any
	Args         []string
	ExpectedCtx  int64
	HasCtx       bool
}

type HTTPObservedInput struct {
	EngineConfig, Endpoints map[string]any
}

type LogObservedInput struct {
	RawLog   string
	HasDraft bool
}

type LaunchArgRequest struct {
	Executable         string
	WorkingDirectory   string
	ModelPath          string
	ServedModel        string
	ContextSize        int
	NetworkArgs        []string
	System             string
	Backend            string
	Standalone         bool
	RuntimeConfig      string
	ServerScriptPath   string
	PLEPaths, MMProjPaths []string
	OMLXBasePath       string
	ExecutableIsPython bool
	UseMLXVLM          bool
	HasMTP             bool
	VLLMEager          bool
}

type CommonLaunchSpec struct {
	Executable, WorkingDirectory, ModelPath, ServedModel string
	ContextSize                                          int
	NetworkArgs                                          []string
	System, Backend                                      string
	Standalone                                           bool
	RuntimeConfig                                        string
}

func (r LaunchArgRequest) CommonSpec() CommonLaunchSpec {
	return CommonLaunchSpec{
		Executable: r.Executable, WorkingDirectory: r.WorkingDirectory,
		ModelPath: r.ModelPath, ServedModel: r.ServedModel,
		ContextSize: r.ContextSize, NetworkArgs: slices.Clone(r.NetworkArgs),
		System: r.System, Backend: r.Backend,
		Standalone: r.Standalone, RuntimeConfig: r.RuntimeConfig,
	}
}

type UpdateStrategy string

const (
	UpdateStrategyDirectBinary UpdateStrategy = "direct_binary"
	UpdateStrategyManagedVenv  UpdateStrategy = "managed_venv"
	UpdateStrategyManagedSetup UpdateStrategy = "managed_setup"
	UpdateStrategyExternal     UpdateStrategy = "external"
)

type UpdateSpec struct {
	Strategy             UpdateStrategy
	UpgradePlatforms     []string
	VenvPackage          string
	CompanionPackages    []string
	MinCompanionVersions map[string]string
	ReleaseDistributions []string
	GitHubRepos          []string
	PyPIPackage          string
	VersionTagPrefix     string
	RequiresInUseGuard   bool
}

type KVQuantRule struct {
	Flags          []string
	ObservedKey    string
	ReasonPrefix   string
	LosslessValues []string
}

type TuningSpec struct {
	Supported                   bool
	SectionTitleKey             string
	HideInFormalMode            bool
	MinReusableContext          int64
	DefaultContextIfUnset       int64
	SweepMaxContextSize         int64
	StructuralColdCacheReason   string
	KVQuantRules                []KVQuantRule
	ExtraCompareKeys            []string
	SupportsStartupArgsFallback bool
}

type AutoTuneSpec struct {
	Supported               bool
	SourceID                string
	UsesOverlayConfig       bool
	SupportsAllowSmallDiffs bool
	SupportsAllowLossy      bool
	DefaultPresetName       string
}

type DetectionSpec struct {
	ServeBinaryNames        []string
	StandardPaths           map[string][]string
	MacAppBundleRelPath     string
	PythonSiteMarkers       []string
	PythonEntrypointModules []string
	RewrittenProcessTitles  []string
	AllowsPositionalModel   bool
	CommandPreviewPrefix    []string
	PreviewGPULayersFlag    string
	PreviewThreadsFlag      string
}

type HardwareSpec struct {
	AppleSiliconOnly       bool
	MinMacOSVersion        string
	MinAppleSiliconGen     int
	MinVRAMMiB             int
	SupportedGPUSeries     []string
	SupportsAppleMetalVenv bool
	DefaultBackend         string
}

type DetectionSpecProvider interface{ DetectionSpec() DetectionSpec }
type HardwareSpecProvider interface{ HardwareSpec() HardwareSpec }
type EnvHookProvider interface{ DefaultLaunchEnv() map[string]string }
type GracefulUnloader interface {
	UnloadBeforeStop(ctx context.Context, endpoint string) error
}
type StartupParamMatcher interface {
	MatchStartupParam(key, requested string, observed ObservedParam) (matched bool, handled bool)
}
type UpdateStrategyProvider interface{ UpdateSpec() UpdateSpec }
type TuningSpecProvider interface{ TuningSpec() TuningSpec }
type AutoTuneSpecProvider interface{ AutoTuneSpec() AutoTuneSpec }

type Driver interface {
	ID() string
	Aliases() []string
	Meta() Metadata
	Capabilities() Capabilities
	Protocol() ProtocolSpec
}

type StartupEvidenceParser interface {
	ExtractRequestedParams(in RequestedParamsInput) map[string]string
	ExtractHTTPObservedParams(in HTTPObservedInput) map[string]ObservedParam
	ExtractLogObservedParams(in LogObservedInput) map[string]ObservedParam
}

type LaunchArgBuilder interface {
	BuildLaunchArgs(req LaunchArgRequest) ([]string, error)
	ContextFlags() []string
	ModelOptionFlags() []string
}

var canonicalIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)

func NormalizeID(raw string) string { return strings.ToLower(strings.TrimSpace(raw)) }

func IsValidCanonicalID(id string) bool { return canonicalIDPattern.MatchString(id) }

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

func As[T any](d Driver) (T, bool) {
	if d == nil {
		var zero T
		return zero, false
	}
	v, ok := d.(T)
	return v, ok
}

type driverTable struct {
	byID, byAlias          map[string]Driver
	sortedIDs, externalIDs []string
	all                    []Driver
}

var (
	builtinDrivers = []Driver{
		&llamaCppDriver{}, &mlxLMDriver{}, &vllmDriver{}, &omlxDriver{},
		&splashDriver{}, polystrataDriver, strataDriver, &ninferDriver{},
	}
	builtinByID, builtinByAlias map[string]Driver
	builtinTable                *driverTable
	activeDrivers               atomic.Pointer[driverTable]
)

func init() {
	builtinByID = make(map[string]Driver, len(builtinDrivers))
	builtinByAlias = make(map[string]Driver, len(builtinDrivers))
	sorted := make([]string, 0, len(builtinDrivers))
	for _, d := range builtinDrivers {
		builtinByID[d.ID()] = d
		sorted = append(sorted, d.ID())
		for _, alias := range d.Aliases() {
			builtinByAlias[NormalizeID(alias)] = d
		}
	}
	slices.Sort(sorted)
	builtinTable = &driverTable{byID: builtinByID, byAlias: builtinByAlias, sortedIDs: sorted, all: slices.Clone(builtinDrivers)}
	activeDrivers.Store(builtinTable)
}

func SetExternalDrivers(drivers []Driver) []error {
	if len(drivers) == 0 {
		activeDrivers.Store(builtinTable)
		return nil
	}
	byID, byAlias := maps.Clone(builtinByID), maps.Clone(builtinByAlias)
	var accepted []Driver
	var errs []error
	for _, d := range drivers {
		if err := ValidateDriver(d); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := checkDriverConflict(d, byID, byAlias); err != nil {
			errs = append(errs, err)
			continue
		}
		byID[d.ID()] = d
		for _, alias := range d.Aliases() {
			byAlias[NormalizeID(alias)] = d
		}
		accepted = append(accepted, d)
	}
	if len(accepted) == 0 {
		activeDrivers.Store(builtinTable)
		return errs
	}
	slices.SortFunc(accepted, func(a, b Driver) int { return strings.Compare(a.ID(), b.ID()) })
	extIDs := make([]string, len(accepted))
	for i, d := range accepted {
		extIDs[i] = d.ID()
	}
	sorted := append(slices.Clone(builtinTable.sortedIDs), extIDs...)
	slices.Sort(sorted)
	activeDrivers.Store(&driverTable{
		byID: byID, byAlias: byAlias, sortedIDs: sorted, externalIDs: extIDs,
		all: append(slices.Clone(builtinDrivers), accepted...),
	})
	return errs
}

func checkDriverConflict(d Driver, byID, byAlias map[string]Driver) error {
	id := d.ID()
	if _, ok := byID[id]; ok {
		return fmt.Errorf("engine: external driver id %q conflicts with existing driver", id)
	}
	if prev, ok := byAlias[id]; ok {
		return fmt.Errorf("engine: external driver id %q conflicts with alias of %q", id, prev.ID())
	}
	for _, alias := range d.Aliases() {
		norm := NormalizeID(alias)
		if prev, ok := byID[norm]; ok {
			return fmt.Errorf("engine: external driver %q alias %q conflicts with driver id %q", id, alias, prev.ID())
		}
		if prev, ok := byAlias[norm]; ok {
			return fmt.Errorf("engine: external driver %q alias %q conflicts with alias of %q", id, alias, prev.ID())
		}
	}
	return nil
}

func IsBuiltin(idOrAlias string) bool {
	norm := NormalizeID(idOrAlias)
	_, okID := builtinByID[norm]
	_, okAlias := builtinByAlias[norm]
	return okID || okAlias
}

func ExternalIDs() []string { return slices.Clone(activeDrivers.Load().externalIDs) }

func Get(id string) (Driver, bool) {
	d, ok := activeDrivers.Load().byID[NormalizeID(id)]
	return d, ok
}

func Lookup(idOrAlias string) (Driver, bool) {
	t, norm := activeDrivers.Load(), NormalizeID(idOrAlias)
	if d, ok := t.byID[norm]; ok {
		return d, true
	}
	d, ok := t.byAlias[norm]
	return d, ok
}

func Has(id string) bool { _, ok := Get(id); return ok }

func IDs() []string { return slices.Clone(activeDrivers.Load().sortedIDs) }

func All() []Driver { return slices.Clone(activeDrivers.Load().all) }

func CapabilitiesOf(idOrAlias string) (Capabilities, bool) {
	if d, ok := Lookup(idOrAlias); ok {
		return d.Capabilities(), true
	}
	return Capabilities{}, false
}

func ProtocolOf(idOrAlias string) (ProtocolSpec, bool) {
	if d, ok := Lookup(idOrAlias); ok {
		return d.Protocol(), true
	}
	return ProtocolSpec{}, false
}

func offlineHubEnv() map[string]string {
	return map[string]string{
		"HF_HUB_OFFLINE":           "1",
		"TRANSFORMERS_OFFLINE":     "1",
		"HF_HUB_DISABLE_TELEMETRY": "1",
	}
}
