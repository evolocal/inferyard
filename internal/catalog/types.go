package catalog

import "strings"

const (
	RecommendationDefinition  = "model-catalog-recommendation.v2"
	GiB                       = int64(1 << 30)
	VRAMTolerance             = int64(512 * 1024 * 1024)
	HybridPCExtraRAMTolerance = int64(3 << 29)
	MinNVIDIAComputeMajor     = 7
	MinNVIDIAComputeMinor     = 5
	MinMacOSMetalMajor        = 15
	MinMacOSMetalMinor        = 0
	defaultRecommendedContext = int64(8192)
)

type FitTier string

const (
	FitOptimal      FitTier = "optimal"
	FitFits         FitTier = "fits"
	FitTight        FitTier = "tight"
	FitHybrid       FitTier = "hybrid"
	FitIncompatible FitTier = "incompatible"
)

type LocalizedText struct {
	En     string `json:"en"`
	ZhHans string `json:"zh-Hans"`
}

func (lt LocalizedText) ForLocale(locale string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "zh") && strings.TrimSpace(lt.ZhHans) != "" {
		return lt.ZhHans
	}
	if strings.TrimSpace(lt.En) != "" {
		return lt.En
	}
	return lt.ZhHans
}

type HardwareProfile struct {
	cpuLabel           string
	Platform           string `json:"platform"`
	Backend            string `json:"backend"`
	OSVersion          string `json:"os_version,omitempty"`
	CPUModel           string `json:"cpu_model,omitempty"`
	LogicalCPUs        int    `json:"logical_cpus,omitempty"`
	GPUCores           int    `json:"gpu_cores,omitempty"`
	ComputeCapability  string `json:"compute_capability,omitempty"`
	AVX2               *bool  `json:"avx2,omitempty"`
	AVX512             *bool  `json:"avx512,omitempty"`
	AppleSilicon       bool   `json:"apple_silicon,omitempty"`
	MultiGPUCount      int    `json:"multi_gpu_count,omitempty"`
	TotalVRAMBytes     int64  `json:"total_vram_bytes,omitempty"`
	RAMTotalBytes      int64  `json:"ram_total_bytes"`
	RAMAvailableBytes  *int64 `json:"ram_available_bytes"`
	VRAMBytes          int64  `json:"vram_bytes"`
	VRAMAvailableBytes *int64 `json:"vram_available_bytes,omitempty"`
	DiskFreeBytes      *int64 `json:"disk_free_bytes"`
	GPULabel           string `json:"gpu_label"`
}
type RawCatalog struct {
	SchemaVersion int        `json:"schema_version"`
	Definition    string     `json:"definition"`
	SourceKind    string     `json:"-"`
	Models        []RawModel `json:"models"`
}
type RawModel struct {
	ID           string        `json:"id"`
	Title        string        `json:"title"`
	Publisher    string        `json:"publisher"`
	BaseModel    string        `json:"base_model,omitempty"`
	Architecture string        `json:"architecture"`
	Params       string        `json:"params"`
	License      string        `json:"license,omitempty"`
	HomepageURL  string        `json:"homepage_url,omitempty"`
	MaxContext   int64         `json:"max_context"`
	Intents      []string      `json:"intents"`
	Capabilities []string      `json:"capabilities"`
	FeaturedRank int           `json:"featured_rank"`
	Status       string        `json:"status"`
	Summary      LocalizedText `json:"summary"`
	Artifacts    []RawArtifact `json:"artifacts"`
}
type RawSource struct {
	Repo     string `json:"repo"`
	Revision string `json:"revision"`
	Path     string `json:"path,omitempty"`
}
type RawPolystrataGGUF struct {
	HuggingFaceRepo      string `json:"huggingface_repo"`
	ModelScopeRepo       string `json:"modelscope_repo,omitempty"`
	Filename             string `json:"filename"`
	SHA256               string `json:"sha256,omitempty"`
	DraftHuggingFaceRepo string `json:"draft_huggingface_repo,omitempty"`
	DraftModelScopeRepo  string `json:"draft_modelscope_repo,omitempty"`
	DraftFilename        string `json:"draft_filename,omitempty"`
	DraftBytes           *int64 `json:"draft_bytes,omitempty"`
	DraftSHA256          string `json:"draft_sha256,omitempty"`
}
type RawPolystrata struct {
	Family      string             `json:"family"`
	Size        string             `json:"size"`
	EngineCore  string             `json:"engine_core"`
	GGUFSources *RawPolystrataGGUF `json:"gguf_sources,omitempty"`
}
type RawSources struct {
	HF         *RawSource     `json:"hf,omitempty"`
	ModelScope *RawSource     `json:"modelscope,omitempty"`
	Polystrata *RawPolystrata `json:"polystrata,omitempty"`
}
type RawCompanionSources struct {
	HF         *RawSource `json:"hf,omitempty"`
	ModelScope *RawSource `json:"modelscope,omitempty"`
}
type RawCompanionFile struct {
	Role     string              `json:"role"`
	Filename string              `json:"filename,omitempty"`
	Bytes    *int64              `json:"bytes,omitempty"`
	SHA256   string              `json:"sha256,omitempty"`
	Sources  RawCompanionSources `json:"sources"`
}
type PolystrataSizing struct {
	ArenaBytes            int64    `json:"arena_bytes,omitempty"`
	RAMNeededBytes        int64    `json:"ram_needed_bytes,omitempty"`
	MacResidentBytes      int64    `json:"mac_resident_bytes,omitempty"`
	MacPackBytes          int64    `json:"mac_pack_bytes,omitempty"`
	AVX512ConversionBytes int64    `json:"avx512_conversion_bytes,omitempty"`
	VRAMBesideGiB         *float64 `json:"vram_beside_gib,omitempty"`
}
type RawProfile struct {
	Engine                  string              `json:"engine"`
	Platforms               map[string][]string `json:"platforms,omitempty"`
	MinRAMBytes             int64               `json:"min_ram_bytes"`
	MinDiskBytes            int64               `json:"min_disk_bytes"`
	MinVRAMBytes            *int64              `json:"min_vram_bytes,omitempty"`
	MaxVRAMBytes            *int64              `json:"max_vram_bytes,omitempty"`
	EstimatedMemBytes       int64               `json:"estimated_mem_bytes"`
	RecommendedContext      *int64              `json:"recommended_context"`
	RecommendedArgs         []string            `json:"recommended_args,omitempty"`
	CPURecommendedArgs      []string            `json:"cpu_recommended_args,omitempty"`
	RecommendedArgsBackends []string            `json:"recommended_args_backends,omitempty"`
	QualityRank             int                 `json:"quality_rank"`
	PolystrataSizing        *PolystrataSizing   `json:"polystrata_sizing,omitempty"`
}

func (p RawProfile) EffectiveRecommendedContext() int64 {
	if p.RecommendedContext != nil {
		return *p.RecommendedContext
	}
	return defaultRecommendedContext
}

type RawArtifact struct {
	ID             string             `json:"id"`
	LegacyPool     string             `json:"legacy_pool,omitempty"`
	Title          LocalizedText      `json:"title"`
	Summary        LocalizedText      `json:"summary"`
	Note           *LocalizedText     `json:"note,omitempty"`
	Format         string             `json:"format"`
	Quantization   string             `json:"quantization"`
	Publisher      string             `json:"publisher"`
	Platform       string             `json:"platform"`
	DownloadBytes  int64              `json:"download_bytes"`
	SHA256         string             `json:"sha256,omitempty"`
	Sources        RawSources         `json:"sources"`
	CompanionFiles []RawCompanionFile `json:"companion_files,omitempty"`
	Profiles       []RawProfile       `json:"profiles"`
}
type RawEvidenceDoc struct {
	SchemaVersion int           `json:"schema_version"`
	Definition    string        `json:"definition"`
	ArtifactID    string        `json:"artifact_id"`
	Entries       []RawEvidence `json:"entries"`
}
type CategoryScore struct {
	Passed   int     `json:"passed"`
	Total    int     `json:"total"`
	PassRate float64 `json:"pass_rate"`
}
type EvidenceLaunchTuning struct {
	Source               string   `json:"source"`
	AnswerClass          string   `json:"answer_class,omitempty"`
	Mode                 string   `json:"mode,omitempty"`
	GainPct              *float64 `json:"gain_pct,omitempty"`
	BaseTPS              *float64 `json:"base_tps,omitempty"`
	TunedTPS             *float64 `json:"tuned_tps,omitempty"`
	ChangedArgs          []string `json:"changed_args,omitempty"`
	ChangedEnv           []string `json:"changed_env,omitempty"`
	ChangedRequestParams []string `json:"changed_request_params,omitempty"`
}
type EvidenceLaunchConfig struct {
	Command       []string              `json:"command,omitempty"`
	StartupArgs   []string              `json:"startup_args,omitempty"`
	ContextSize   *int64                `json:"context_size,omitempty"`
	GPULayers     *int                  `json:"gpu_layers,omitempty"`
	Threads       *int                  `json:"threads,omitempty"`
	Formal         bool                  `json:"formal,omitempty"`
	MemoryOverride bool                  `json:"memory_override,omitempty"`
	Env            map[string]string     `json:"env,omitempty"`
	RequestParams map[string]any        `json:"request_params,omitempty"`
	Tuning        *EvidenceLaunchTuning `json:"tuning,omitempty"`
}
type EvidenceHardwareSpec struct {
	Vendor      string   `json:"vendor"`
	Accelerator string   `json:"accelerator"`
	ChipFamily  string   `json:"chip_family,omitempty"`
	RAMGB       *float64 `json:"ram_gb,omitempty"`
	VRAMGB      *float64 `json:"vram_gb,omitempty"`
}
type RawEvidence struct {
	Engine          string                   `json:"engine"`
	Backends        []string                 `json:"backends"`
	Suite           string                   `json:"suite"`
	ReasoningMode   string                   `json:"reasoning_mode,omitempty"`
	BundleVersion   string                   `json:"bundle_version,omitempty"`
	ScorerVersion   string                   `json:"scorer_version,omitempty"`
	Passed          *int                     `json:"passed"`
	CodingPassed    *int                     `json:"coding_passed,omitempty"`
	CodingTotal     *int                     `json:"coding_total,omitempty"`
	CategoryScores  map[string]CategoryScore `json:"category_scores,omitempty"`
	Total           *int                     `json:"total"`
	PassRate        *float64                 `json:"pass_rate"`
	SpeedTPS        *float64                 `json:"speed_tps"`
	SpeedMetric     *string                  `json:"speed_metric"`
	PeakMemBytes    *int64                   `json:"peak_mem_bytes"`
	PeakGPUMemBytes *int64                   `json:"peak_gpu_mem_bytes,omitempty"`
	DecodeTPS       *float64                 `json:"decode_tps,omitempty"`
	OutputTPS       *float64                 `json:"output_tps,omitempty"`
	LatencyP50Ms    *float64                 `json:"latency_p50_ms,omitempty"`
	LatencyP95Ms    *float64                 `json:"latency_p95_ms,omitempty"`
	ContextSize     *int64                   `json:"context_size,omitempty"`
	HardwareLabel   string                   `json:"hardware_label"`
	SourceRunID     string                   `json:"source_run_id,omitempty"`
	MeasuredAt      string                   `json:"measured_at,omitempty"`
	LaunchConfig    *EvidenceLaunchConfig    `json:"launch_config,omitempty"`
	AgentID         string                   `json:"agent_id,omitempty"`
	AgentMetrics    map[string]any           `json:"agent_metrics,omitempty"`
	HardwareSpec    *EvidenceHardwareSpec    `json:"hardware_spec,omitempty"`
}
type FitResult struct {
	Level        FitTier `json:"level"`
	Backend      string  `json:"backend"`
	ReasonCode   string  `json:"reason_code"`
	ReasonBytes  *int64  `json:"reason_bytes,omitempty"`
	ReasonText   string  `json:"reason_text,omitempty"`
	MemUsedBytes int64   `json:"mem_used_bytes"`
	MemCapBytes  int64   `json:"mem_cap_bytes"`
	MemRatio     float64 `json:"mem_ratio"`
}
type RecommendedVariant struct {
	Ready               bool `json:"-"`
	profileFit          *FitResult
	installedProfileFit *FitResult
	profileContext      int64
	profileEstimatedMem int64
	measurements        []RawEvidence
	device              string
	hw                  HardwareProfile
	traits              ModelTraits
	qualityPrior        *RawEvidence
	ReferenceOnly       bool           `json:"reference_only,omitempty"`
	ID                  string         `json:"id"`
	Title               LocalizedText  `json:"title"`
	Summary             LocalizedText  `json:"summary"`
	Note                *LocalizedText `json:"note"`
	Format              string         `json:"format"`
	Quantization        string         `json:"quantization"`
	Publisher           string         `json:"publisher"`
	Platform            string         `json:"platform"`
	DownloadBytes       int64          `json:"download_bytes"`
	SHA256              string         `json:"sha256"`
	Engine              string         `json:"engine"`
	RecommendedContext  int64          `json:"recommended_context"`
	RecommendedArgs     []string       `json:"recommended_args"`
	QualityRank         int            `json:"quality_rank"`
	CurationTier        string         `json:"curation_tier"`
	URL                 string         `json:"url"`
	MirrorLabel         string         `json:"mirror_label"`
	MirrorURL           string         `json:"mirror_url"`
	HomepageURL         string         `json:"homepage_url"`
	PolystrataFamily    string         `json:"polystrata_family"`
	PolystrataModel     string         `json:"polystrata_model"`
	Fit                 FitResult      `json:"fit"`
	Evidence            *RawEvidence   `json:"evidence"`
}
type RecommendedModel struct {
	baseGroup    string
	ID           string               `json:"id"`
	Title        string               `json:"title"`
	Publisher    string               `json:"publisher"`
	BaseModel    string               `json:"base_model,omitempty"`
	Architecture string               `json:"architecture"`
	Params       string               `json:"params"`
	License      string               `json:"license"`
	MaxContext   int64                `json:"max_context"`
	Intents      []string             `json:"intents"`
	Capabilities []string             `json:"capabilities"`
	FeaturedRank int                  `json:"featured_rank"`
	CurationTier string               `json:"curation_tier"`
	Summary      LocalizedText        `json:"summary"`
	BestVariant  RecommendedVariant   `json:"best_variant"`
	Variants     []RecommendedVariant `json:"variants"`
}
type FrontierPoint struct {
	FamilyID      string   `json:"family_id"`
	ArtifactID    string   `json:"artifact_id"`
	Engine        string   `json:"engine"`
	Backend       string   `json:"backend"`
	Context       int64    `json:"context"`
	PassRate      float64  `json:"pass_rate"`
	Passed        int      `json:"passed"`
	Total         int      `json:"total"`
	SpeedTPS      float64  `json:"speed_tps"`
	SpeedMetric   string   `json:"speed_metric"`
	ReasoningMode string   `json:"reasoning_mode,omitempty"`
	MemUsedBytes  int64    `json:"mem_used_bytes"`
	ReferenceOnly bool     `json:"reference_only,omitempty"`
	Roles         []string `json:"roles,omitempty"`
}
type RecommendationFrontier struct {
	QualityFloor    float64         `json:"quality_floor"`
	BelowFloorCount int             `json:"below_floor_count"`
	Points          []FrontierPoint `json:"points"`
}
type PendingItem struct {
	FamilyID      string    `json:"family_id"`
	FamilyTitle   string    `json:"family_title"`
	ArtifactID    string    `json:"artifact_id"`
	Quantization  string    `json:"quantization"`
	Engine        string    `json:"engine"`
	DownloadBytes int64     `json:"download_bytes"`
	Fit           FitResult `json:"fit"`
}
type CatalogStats struct {
	FamilyCount     int `json:"family_count"`
	ArtifactCount   int `json:"artifact_count"`
	VerifiedCount   int `json:"verified_count"`
	PendingCount    int `json:"pending_count"`
	CompatibleCount int `json:"compatible_count"`
}
type RecommendationSnapshot struct {
	SchemaVersion      int                    `json:"schema_version"`
	Definition         string                 `json:"definition"`
	SourceKind         string                 `json:"source_kind"`
	Hardware           HardwareProfile        `json:"hardware"`
	Frontier           RecommendationFrontier `json:"frontier"`
	Families           []RecommendedModel     `json:"families"`
	PendingForHardware []PendingItem          `json:"pending_for_hardware"`
	Stats              CatalogStats           `json:"stats"`
}
type RecommendOptions struct {
	Intent, Curation, Engine string
	OnlyCompatible           bool
	SourceKind               string
	QualityFloor             *float64
}
