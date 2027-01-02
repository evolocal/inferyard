package inferyard

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"unicode"

	"inferyard/internal/agentbench"
	"inferyard/internal/catalog"
	"inferyard/internal/config"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/modelguard"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/internal/progress"
	"inferyard/internal/provisioning"
	"inferyard/internal/reporting"
)

type ExitStatus string

const (
	AssetScanDefinition                                                                = platforms.AssetScanDefinition
	StudioReportKind, StudioReportSchemaVersion, StudioMaxSVGBytes                     = reporting.StudioReportKind, reporting.StudioReportSchemaVersion, reporting.StudioMaxSVGBytes
	Complete, Blocked, Incomplete, Error, Cancelled, Unknown                ExitStatus = "complete", "blocked", "incomplete", "error", "cancelled", "unknown"
	ExitComplete, ExitBlocked, ExitIncomplete, ExitToolError, ExitCancelled            = 0, 2, 3, 4, 130
	LiveEventRunCreated, LiveEventTrialEvent                                           = "run_created", "trial_event"
	LiveEventMemorySample, LiveEventBatchTrialSealed                                   = "memory_sample", "batch_trial_sealed"
	AgentInteractionSuiteID                                                            = agentbench.SuiteID
	AgentInteractionProfileID                                                          = agentbench.ProfileID
	AgentInteractionResultKind                                                         = agentbench.ResultKind
	AgentInteractionBundleVersion                                                      = agentbench.BundleVersion
	AgentInteractionDefaultScenario                                                    = agentbench.DefaultScenarioID
	AgentInteractionTier128K                                                           = int(agentbench.Tier128K)
	AgentInteractionTier200K                                                           = int(agentbench.Tier200K)
	AgentInteractionTier256K                                                           = int(agentbench.Tier256K)
	DefaultAgentInteractionTier                                                        = AgentInteractionTier200K
	PolystrataFamily, StrataFamily                                                     = "polystrata", "strata"
	DefaultBundleCore, DefaultBundlePelican, DefaultBundleOSOps, DefaultBundleVision   = "zh-core", "zh-svg-pelican", "zh-os-ops", "zh-vision"
)

type (
	ScannedModel               = platforms.ScannedModel
	ModelSecurityReport        = modelguard.Report
	ModelSecurityFinding       = modelguard.Finding
	ScannedEngine              = platforms.ScannedEngine
	ScannedRoot                = platforms.ScannedRoot
	AssetScan                  = platforms.AssetScan
	DiscoveredEndpoint         = platforms.DiscoveredEndpoint
	DiscoveredService          = platforms.DiscoveredService
	ServiceDiscovery           = platforms.ServiceDiscovery
	CandidateDescription       = config.CandidateDescription
	CandidateInstallationAsset = config.CandidateInstallationAsset
	CandidateModelAsset        = config.CandidateModelAsset
	CandidateAssets            = config.CandidateAssets
	ModelCatalogFit            = catalog.FitResult
	ModelCatalogEvidence       = catalog.RawEvidence
	ModelCatalogVariant        = catalog.RecommendedVariant
	ModelCatalogFamily         = catalog.RecommendedModel
	ModelCatalogFrontierPoint  = catalog.FrontierPoint
	ModelCatalogFrontier       = catalog.RecommendationFrontier
	ModelCatalogPendingItem    = catalog.PendingItem
	ModelCatalogSnapshot       = catalog.RecommendationSnapshot
	AgentInteractionResult     = agentbench.Result
	AgentDriverInfo            = agentbench.DriverInfo
	AgentCommunityMetrics      = agentbench.CommunityAgentMetrics
	AgentDecodeCurvePoint      = agentbench.DecodeCurvePoint
	AgentAssertionResult       = agentbench.AssertionResult
	AgentVerificationResult    = agentbench.VerificationResult
	AgentTurnsSummary          = agentbench.TurnsSummary
	AgentResourceSummary       = agentbench.ResourceSummary
	AgentExecutionSummary      = agentbench.ExecutionSummary
	EngineCheck                = engines.EngineCheck
	DetectedEngine             = engines.DetectedEngine
	EngineDetectResult         = engines.EngineDetectResult
	InitInstallationResult     = engines.InitInstallationResult
	ModelResolve               = provisioning.ModelResolve
	ModelInspectResult         = provisioning.ModelInspectResult
	ModelInspectVariant        = provisioning.ModelInspectVariant
	ModelInspectEngine         = provisioning.ModelInspectEngine
	ModelInspectSuites         = provisioning.ModelInspectSuites
	ServePlan                  = preparation.ServePlan
	WorkspaceProgress          = progress.WorkspaceProgress
	ProgressPreflight          = progress.ProgressPreflight
	ProgressRun                = progress.ProgressRun
	BundleProgress             = progress.BundleProgress
	ProgressReport             = progress.ProgressReport
	StudioReport               = reporting.StudioReport
	StudioRun                  = reporting.StudioRun
	StudioSource               = reporting.StudioSource
	StudioFacets               = reporting.StudioFacets
	StudioProfile              = reporting.StudioProfile
	StudioEngine               = reporting.StudioEngine
	StudioMachine              = reporting.StudioMachine
	StudioCounts               = reporting.StudioCounts
	StudioSummary              = reporting.StudioSummary
	StudioQuality              = reporting.StudioQuality
	StudioCategory             = reporting.StudioCategory
	StudioLatency              = reporting.StudioLatency
	StudioThroughput           = reporting.StudioThroughput
	StudioOutputBlockIntervals = reporting.StudioOutputBlockIntervals
	StudioDashboard            = reporting.StudioDashboard
	StudioRequest              = reporting.StudioRequest
	StudioSVGOutput            = reporting.StudioSVGOutput

	LiveEvent struct {
		Kind      string          `json:"kind"`
		RunID     string          `json:"run_id,omitempty"`
		RunPath   string          `json:"run_path,omitempty"`
		TrialID   string          `json:"trial_id,omitempty"`
		Completed int             `json:"completed,omitempty"`
		Row       json.RawMessage `json:"row,omitempty"`
	}
)

var (
	DefaultBundles        = []string{DefaultBundleCore}
	AgentInteractionTiers = []int{AgentInteractionTier128K, AgentInteractionTier200K, AgentInteractionTier256K}
	exitStatusMap         = map[int]ExitStatus{ExitComplete: Complete, ExitBlocked: Blocked, ExitIncomplete: Incomplete, ExitToolError: Error, ExitCancelled: Cancelled}
	bundleAliases         = map[string]string{"zh-core-v3": DefaultBundleCore, "zh-smoke-v3": "zh-smoke", "zh-svg-pelican-v1": DefaultBundlePelican, "zh-os-ops-v1": DefaultBundleOSOps, "zh-vision-v1": DefaultBundleVision, "agent-interaction-v1": AgentInteractionSuiteID, "agent-interaction-v2": AgentInteractionSuiteID}
)

func ValidAgentContextTier(c int) bool {
	return agentbench.ValidContextTier(int64(c))
}
func MapExitCode(code int) ExitStatus {
	if s, ok := exitStatusMap[code]; ok {
		return s
	}
	return Unknown
}
func CanonicalBundleName(id string) string {
	if a, ok := bundleAliases[id]; ok {
		return a
	}
	return id
}
func SupportsRuntimeConfig(f string) bool {
	c, ok := engine.CapabilitiesOf(f)
	return ok && c.RequiresRuntimeConfig
}
func SupportsDataDir(f string) bool {
	c, ok := engine.CapabilitiesOf(f)
	return ok && c.SupportsDataDir
}
func UsesReasoningEffort(f string) bool {
	p, ok := engine.ProtocolOf(f)
	return ok && p.Reasoning == engine.ReasoningStyleReasoningEffort
}
func TuningSpecOf(f string) engine.TuningSpec {
	if spec, ok := engine.TuningSpecOf(f); ok {
		return spec
	}
	sup := strings.TrimSpace(f) == ""
	if c, ok := engine.CapabilitiesOf(f); ok {
		sup = c.SupportsParamTuning
	}
	return engine.TuningSpec{Supported: sup, SectionTitleKey: "services.params.tuning.llama_title"}
}
func UpdateSpecOf(f string) (engine.UpdateSpec, bool) {
	return engine.UpdateSpecOf(f)
}

func SplitCommand(command string) ([]string, error) {
	var args []string
	var w strings.Builder
	var q rune
	esc, started := false, false
	for _, r := range command {
		switch {
		case r == 0 || r == '\n' || r == '\r':
			return nil, errors.New("invalid command")
		case esc:
			w.WriteRune(r)
			esc, started = false, true
		case r == '\\' && q != '\'':
			esc, started = true, true
		case q != 0 && r == q:
			q = 0
		case q != 0:
			w.WriteRune(r)
		case r == '\'' || r == '"':
			q, started = r, true
		case unicode.IsSpace(r):
			if started {
				args, started = append(args, w.String()), false
				w.Reset()
			}
		case strings.ContainsRune(";&|`$<>", r):
			return nil, errors.New("shell syntax is not supported")
		default:
			w.WriteRune(r)
			started = true
		}
	}
	if q != 0 || esc {
		return nil, errors.New("unclosed quote")
	}
	if started {
		args = append(args, w.String())
	}
	if len(args) < 2 || args[0] != "inferyard" {
		return nil, errors.New("expected inferyard command")
	}
	return args[1:], nil
}

func ResolveLocalizedText(raw json.RawMessage, lang string) string {
	if b := bytes.TrimSpace(raw); len(b) > 0 && !bytes.Equal(b, []byte("null")) {
		var plain string
		if json.Unmarshal(b, &plain) == nil {
			return plain
		}
		var loc map[string]string
		if json.Unmarshal(b, &loc) == nil {
			for _, k := range []string{lang, "en"} {
				if loc[k] != "" {
					return loc[k]
				}
			}
			for _, k := range slices.Sorted(maps.Keys(loc)) {
				if loc[k] != "" {
					return loc[k]
				}
			}
		}
	}
	return ""
}
