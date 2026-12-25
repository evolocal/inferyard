package agentbench

import (
	"encoding/json"
	"net/http"
	"time"

	"inferyard/internal/proxy"
)

const (
	SchemaVersion     = 3
	SuiteID           = "agent-interaction"
	ProfileID         = "agent-interaction.v1"
	ResultKind        = "agent_interaction_result.v1"
	ManifestKind      = "agent_interaction_manifest.v1"
	BundleVersion     = "1.0.0"
	DefaultScenarioID = "agent-repo-debug-v1"

	Tier128K int64 = 131072
	Tier200K int64 = 204800
	Tier256K int64 = 262144

	ReadStateReadable = "readable"
	ReadStateError    = "error"

	PrefillSourceEngine     = "engine"
	PrefillSourceClientTTFT = "client_ttft"

	CalibrationSourceTokenize  = "tokenize_endpoint"
	CalibrationSourceChatProbe = "chat_completion_probe"
	CalibrationSourceHeuristic = "fallback_heuristic"

	CompletionStatusCompleted         = "completed"
	CompletionStatusTaskFailed        = "task_failed"
	CompletionStatusToolProtocolError = "tool_protocol_error"
	CompletionStatusContextOverflow   = "context_overflow"
	CompletionStatusTimeout           = "timeout"
	CompletionStatusCancelled         = "cancelled"
	CompletionStatusEngineError       = "engine_error"

	maxPrefillTPS = 10_000_000.0
	maxDecodeTPS  = 100_000.0
	maxLatencyMS  = 86_400_000.0
	maxWallTimeS  = 604_800.0
)

// TierSpec defines context-window targets and compaction limits for a benchmark tier.
type TierSpec struct {
	ContextTier      int64  `json:"context_tier"`
	Label            string `json:"label"`
	TargetStart      int64  `json:"target_start_tokens"`
	TargetMax        int64  `json:"target_max_tokens"`
	SweetSpotMinPeak int64  `json:"sweet_spot_min_peak_tokens"`
	CompactLimit     int64  `json:"compact_limit_tokens"`
}

var supportedTiers = []TierSpec{
	{
		ContextTier:      Tier128K,
		Label:            "128K",
		TargetStart:      98304,
		TargetMax:        124928,
		SweetSpotMinPeak: 110592,
		CompactLimit:     126976,
	},
	{
		ContextTier:      Tier200K,
		Label:            "200K",
		TargetStart:      131072,
		TargetMax:        196608,
		SweetSpotMinPeak: 155648,
		CompactLimit:     198656,
	},
	{
		ContextTier:      Tier256K,
		Label:            "256K",
		TargetStart:      196608,
		TargetMax:        249856,
		SweetSpotMinPeak: 212992,
		CompactLimit:     253952,
	},
}

// SupportedTiers returns a copy of all formally supported context tiers.
func SupportedTiers() []TierSpec {
	out := make([]TierSpec, len(supportedTiers))
	copy(out, supportedTiers)
	return out
}

// LookupTierSpec resolves a formal benchmark TierSpec by context window size.
func LookupTierSpec(contextTier int64) (TierSpec, bool) {
	for _, spec := range supportedTiers {
		if spec.ContextTier == contextTier {
			return spec, true
		}
	}
	return TierSpec{}, false
}

// ValidContextTier reports whether contextTier is one of the formal supported tiers.
func ValidContextTier(contextTier int64) bool {
	_, ok := LookupTierSpec(contextTier)
	return ok
}

// DriverInfo describes a detected local agent CLI driver.
type DriverInfo struct {
	ID                string  `json:"id"`
	DisplayName       string  `json:"display_name"`
	Available         bool    `json:"available"`
	BinaryPath        string  `json:"binary_path,omitempty"`
	Version           string  `json:"version,omitempty"`
	BinarySHA256      *string `json:"binary_sha256"`
	BaseOverheadBytes int     `json:"base_overhead_bytes"`
	External          bool    `json:"external,omitempty"`
	DetectError       string  `json:"detect_error,omitempty"`
}

// DriverRunRequest passes isolated execution parameters to an agent CLI driver.
type DriverRunRequest struct {
	WorkspaceDir     string
	RunDir           string
	ProxyBaseURL     string
	ProxyAuthToken   string
	ServedModel      string
	ContextTier      int64
	CompactLimit     int64
	DimaProviderKind string
	DriverOptions    map[string]string
	InitialPrompt    string
	BinaryPath       string
	Timeout          time.Duration
}

// DriverRunOutcome reports process exit details and generated evidence artifact filenames.
type DriverRunOutcome struct {
	ExitCode          int
	TimedOut          bool
	Cancelled         bool
	SessionID         string
	EventsFile        string
	SessionExportFile string
	LastMessageFile   string
	StderrFile        string
	ErrorMessage      string
}

// ProgressEvent conveys live stage transitions and observed proxy turns to callers.
type ProgressEvent struct {
	Kind      string            `json:"kind"`
	Stage     string            `json:"stage"`
	Message   string            `json:"message,omitempty"`
	Turn      *proxy.TurnRecord `json:"turn,omitempty"`
	Timestamp string            `json:"timestamp"`
}

// RunOptions configures a complete end-to-end Agent Interaction benchmark run.
type RunOptions struct {
	RunID                     string
	RunDir                    string
	UpstreamBaseURL           string
	ServedModel               string
	ModelDisplayName          string
	EngineAdapter             string
	EngineRelease             string
	AgentID                   string
	AgentBinary               string
	DimaProviderKind          string
	DriverOptions             map[string]string
	ScenarioID                string
	ContextTier               int64
	UpstreamSupportsResponses *bool
	ServerPID                 int
	Timeout                   time.Duration
	HTTPClient                *http.Client
	OnProgress                func(ProgressEvent)
	// TargetStartOverrideTokens overrides prompt sizing for fast tests only.
	// Formal runs leave this at 0 so the tier's TargetStart is enforced.
	TargetStartOverrideTokens int64
}

// CalibrationResult records how prompt sizing was calibrated against the target model tokenizer.
type CalibrationResult struct {
	Source                  string  `json:"source"`
	SampleBytes             int     `json:"sample_bytes"`
	SampleTokens            *int64  `json:"sample_tokens"`
	BytesPerToken           float64 `json:"bytes_per_token"`
	DriverBaseOverheadBytes int     `json:"driver_base_overhead_bytes"`
	SeedPromptBytes         int     `json:"seed_prompt_bytes"`
}

// AssertionResult holds the outcome of one deterministic workspace assertion.
type AssertionResult struct {
	ID      string `json:"id"`
	Passed  bool   `json:"passed"`
	Message string `json:"message"`
}

// VerificationResult holds all deterministic workspace verification results.
type VerificationResult struct {
	Passed      bool              `json:"passed"`
	PassedCount int               `json:"passed_count"`
	TotalCount  int               `json:"total_count"`
	Score       float64           `json:"score"`
	Assertions  []AssertionResult `json:"assertions"`
	DiffSHA256  *string           `json:"diff_sha256"`
	DiffBytes   int64             `json:"diff_bytes"`
}

// DecodeCurvePoint summarizes decode throughput and warm TTFT for one context-depth bucket.
type DecodeCurvePoint struct {
	Bucket           string   `json:"bucket"`
	MinTokens        int64    `json:"min_tokens"`
	MaxTokens        int64    `json:"max_tokens"`
	Turns            int      `json:"turns"`
	DecodeTPSMedian  *float64 `json:"decode_tps_median"`
	WarmTTFTMedianMS *float64 `json:"warm_ttft_median_ms"`
}

// CommunityAgentMetrics matches website-2's locked AgentMetricsRecord contract field-for-field.
type CommunityAgentMetrics struct {
	AgentID                   string             `json:"agent_id"`
	AgentVersion              string             `json:"agent_version"`
	ProtocolMode              proxy.ProtocolMode `json:"protocol_mode"`
	ScenarioID                string             `json:"scenario_id"`
	ContextTier               int64              `json:"context_tier"`
	ActualContextMinTokens    *int64             `json:"actual_context_min_tokens"`
	ActualContextMedianTokens *int64             `json:"actual_context_median_tokens"`
	ActualContextMaxTokens    *int64             `json:"actual_context_max_tokens"`
	SweetSpotReached          bool               `json:"sweet_spot_reached"`
	ColdPrefillTPS            *float64           `json:"cold_prefill_tps"`
	ColdTTFTS                 *float64           `json:"cold_ttft_s"`
	PrefillSource             *string            `json:"prefill_source"`
	WarmTTFTP50MS             *float64           `json:"warm_ttft_p50_ms"`
	WarmTTFTP95MS             *float64           `json:"warm_ttft_p95_ms"`
	IncrementalPrefillTPS     *float64           `json:"incremental_prefill_tps"`
	CacheHitRate              *float64           `json:"cache_hit_rate"`
	AgentPrefixStability      *float64           `json:"agent_prefix_stability"`
	DecodeTPSMedian           *float64           `json:"decode_tps_median"`
	DecodeCurve               []DecodeCurvePoint `json:"decode_curve"`
	PrimaryTurns              int                `json:"primary_turns"`
	TotalToolCalls            int                `json:"total_tool_calls"`
	ValidToolCallRate         *float64           `json:"valid_tool_call_rate"`
	ProtocolErrors            int                `json:"protocol_errors"`
	CompactionCount           int                `json:"compaction_count"`
	CompletionStatus          string             `json:"completion_status"`
	WallTimeS                 *float64           `json:"wall_time_s"`
	ModelTimeS                *float64           `json:"model_time_s"`
	AgentOverheadS            *float64           `json:"agent_overhead_s"`
}

type ModelInfo struct {
	DisplayName string `json:"display_name"`
	ServedModel string `json:"served_model"`
}

type EngineInfo struct {
	Adapter string `json:"adapter"`
	Release string `json:"release"`
	BaseURL string `json:"base_url"`
}

type AgentInfo struct {
	ID                    string               `json:"id"`
	DisplayName           string               `json:"display_name"`
	Version               string               `json:"version"`
	BinarySHA256          *string              `json:"binary_sha256"`
	ProtocolMode          proxy.ProtocolMode   `json:"protocol_mode"`
	ProtocolModesObserved []proxy.ProtocolMode `json:"protocol_modes_observed"`
}

type ScenarioInfo struct {
	ID                     string `json:"id"`
	Version                string `json:"version"`
	ContextTier            int64  `json:"context_tier"`
	TargetStartTokens      int64  `json:"target_start_tokens"`
	TargetMaxTokens        int64  `json:"target_max_tokens"`
	SweetSpotMinPeakTokens int64  `json:"sweet_spot_min_peak_tokens"`
}

type TurnsSummary struct {
	TotalRequests         int      `json:"total_requests"`
	PrimaryTurns          int      `json:"primary_turns"`
	AuxiliaryTurns        int      `json:"auxiliary_turns"`
	CompactionTurns       int      `json:"compaction_turns"`
	HTTPErrors            int      `json:"http_errors"`
	TotalPromptTokens     *int64   `json:"total_prompt_tokens"`
	TotalCachedTokens     *int64   `json:"total_cached_tokens"`
	TotalCompletionTokens *int64   `json:"total_completion_tokens"`
	TotalReasoningTokens  *int64   `json:"total_reasoning_tokens"`
	DecodeTPSP50          *float64 `json:"decode_tps_p50"`
	DecodeTPSP95          *float64 `json:"decode_tps_p95"`
	DecodeTPSMin          *float64 `json:"decode_tps_min"`
	DecodeTPSMax          *float64 `json:"decode_tps_max"`
	FirstAnswerTTFTP50MS  *float64 `json:"first_answer_ttft_p50_ms"`
}

type ResourceSummary struct {
	SamplesCount         int    `json:"samples_count"`
	PeakRSSBytes         *int64 `json:"peak_rss_bytes"`
	PeakVRAMBytes        *int64 `json:"peak_vram_bytes"`
	MinMemAvailableBytes *int64 `json:"min_mem_available_bytes"`
}

type ExecutionSummary struct {
	DriverExitCode int     `json:"driver_exit_code"`
	TimedOut       bool    `json:"timed_out"`
	Cancelled      bool    `json:"cancelled"`
	StopReason     *string `json:"stop_reason"`
	ErrorMessage   *string `json:"error_message"`
	SessionID      *string `json:"session_id"`
}

type ResultError struct {
	Code       string  `json:"code"`
	SourcePath *string `json:"source_path"`
}

// Result is the canonical offline projection matching schemas/agent_interaction_result.schema.json.
type Result struct {
	SchemaVersion  int                    `json:"schema_version"`
	Kind           string                 `json:"kind"`
	ReadState      string                 `json:"read_state"`
	Profile        string                 `json:"profile,omitempty"`
	Suite          string                 `json:"suite,omitempty"`
	RunID          string                 `json:"run_id,omitempty"`
	StartedAt      string                 `json:"started_at,omitempty"`
	FinishedAt     string                 `json:"finished_at,omitempty"`
	ManifestSHA256 *string                `json:"manifest_sha256,omitempty"`
	Sealed         bool                   `json:"sealed,omitempty"`
	Model          *ModelInfo             `json:"model,omitempty"`
	Engine         *EngineInfo            `json:"engine,omitempty"`
	Agent          *AgentInfo             `json:"agent,omitempty"`
	Scenario       *ScenarioInfo          `json:"scenario,omitempty"`
	Calibration    *CalibrationResult     `json:"calibration,omitempty"`
	Metrics        *CommunityAgentMetrics `json:"metrics,omitempty"`
	TurnsSummary   *TurnsSummary          `json:"turns_summary,omitempty"`
	Verification   *VerificationResult    `json:"verification,omitempty"`
	Resources      *ResourceSummary       `json:"resources,omitempty"`
	Execution      *ExecutionSummary      `json:"execution,omitempty"`
	Error          *ResultError           `json:"error,omitempty"`
}

type errorResultWire struct {
	SchemaVersion int          `json:"schema_version"`
	Kind          string       `json:"kind"`
	ReadState     string       `json:"read_state"`
	Error         *ResultError `json:"error"`
}

type readableResultWire struct {
	SchemaVersion  int                    `json:"schema_version"`
	Kind           string                 `json:"kind"`
	ReadState      string                 `json:"read_state"`
	Profile        string                 `json:"profile"`
	Suite          string                 `json:"suite"`
	RunID          string                 `json:"run_id"`
	StartedAt      string                 `json:"started_at"`
	FinishedAt     string                 `json:"finished_at"`
	ManifestSHA256 *string                `json:"manifest_sha256"`
	Sealed         bool                   `json:"sealed"`
	Model          *ModelInfo             `json:"model"`
	Engine         *EngineInfo            `json:"engine"`
	Agent          *AgentInfo             `json:"agent"`
	Scenario       *ScenarioInfo          `json:"scenario"`
	Calibration    *CalibrationResult     `json:"calibration"`
	Metrics        *CommunityAgentMetrics `json:"metrics"`
	TurnsSummary   *TurnsSummary          `json:"turns_summary"`
	Verification   *VerificationResult    `json:"verification"`
	Resources      *ResourceSummary       `json:"resources"`
	Execution      *ExecutionSummary      `json:"execution"`
}

// MarshalJSON strictly emits only fields permitted by the matching schema oneOf branch.
func (r Result) MarshalJSON() ([]byte, error) {
	if r.ReadState == ReadStateError {
		errObj := r.Error
		if errObj == nil {
			errObj = &ResultError{Code: "unknown_error"}
		}
		return json.Marshal(errorResultWire{
			SchemaVersion: r.SchemaVersion,
			Kind:          r.Kind,
			ReadState:     ReadStateError,
			Error:         errObj,
		})
	}
	return json.Marshal(readableResultWire{
		SchemaVersion:  r.SchemaVersion,
		Kind:           r.Kind,
		ReadState:      r.ReadState,
		Profile:        r.Profile,
		Suite:          r.Suite,
		RunID:          r.RunID,
		StartedAt:      r.StartedAt,
		FinishedAt:     r.FinishedAt,
		ManifestSHA256: r.ManifestSHA256,
		Sealed:         r.Sealed,
		Model:          r.Model,
		Engine:         r.Engine,
		Agent:          r.Agent,
		Scenario:       r.Scenario,
		Calibration:    r.Calibration,
		Metrics:        r.Metrics,
		TurnsSummary:   r.TurnsSummary,
		Verification:   r.Verification,
		Resources:      r.Resources,
		Execution:      r.Execution,
	})
}

// ToCommunityMetrics returns a deep copy of the locked website-2 AgentMetricsRecord payload.
func (r *Result) ToCommunityMetrics() *CommunityAgentMetrics {
	if r == nil || r.ReadState != ReadStateReadable || r.Metrics == nil {
		return nil
	}
	src := r.Metrics
	dst := *src
	dst.ActualContextMinTokens = cloneInt64Ptr(src.ActualContextMinTokens)
	dst.ActualContextMedianTokens = cloneInt64Ptr(src.ActualContextMedianTokens)
	dst.ActualContextMaxTokens = cloneInt64Ptr(src.ActualContextMaxTokens)
	dst.ColdPrefillTPS = cloneFloat64Ptr(src.ColdPrefillTPS)
	dst.ColdTTFTS = cloneFloat64Ptr(src.ColdTTFTS)
	dst.PrefillSource = cloneStringPtr(src.PrefillSource)
	dst.WarmTTFTP50MS = cloneFloat64Ptr(src.WarmTTFTP50MS)
	dst.WarmTTFTP95MS = cloneFloat64Ptr(src.WarmTTFTP95MS)
	dst.IncrementalPrefillTPS = cloneFloat64Ptr(src.IncrementalPrefillTPS)
	dst.CacheHitRate = cloneFloat64Ptr(src.CacheHitRate)
	dst.AgentPrefixStability = cloneFloat64Ptr(src.AgentPrefixStability)
	dst.DecodeTPSMedian = cloneFloat64Ptr(src.DecodeTPSMedian)
	dst.ValidToolCallRate = cloneFloat64Ptr(src.ValidToolCallRate)
	dst.WallTimeS = cloneFloat64Ptr(src.WallTimeS)
	dst.ModelTimeS = cloneFloat64Ptr(src.ModelTimeS)
	dst.AgentOverheadS = cloneFloat64Ptr(src.AgentOverheadS)
	dst.DecodeCurve = make([]DecodeCurvePoint, len(src.DecodeCurve))
	for i, pt := range src.DecodeCurve {
		dst.DecodeCurve[i] = DecodeCurvePoint{
			Bucket:           pt.Bucket,
			MinTokens:        pt.MinTokens,
			MaxTokens:        pt.MaxTokens,
			Turns:            pt.Turns,
			DecodeTPSMedian:  cloneFloat64Ptr(pt.DecodeTPSMedian),
			WarmTTFTMedianMS: cloneFloat64Ptr(pt.WarmTTFTMedianMS),
		}
	}
	return &dst
}

func int64Ptr(v int64) *int64       { return &v }
func float64Ptr(v float64) *float64 { return &v }
func stringPtr(v string) *string    { return &v }

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
