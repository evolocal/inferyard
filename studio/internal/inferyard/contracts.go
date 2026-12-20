package inferyard

import (
	"encoding/json"
	"slices"

	"inferyard/internal/engine"
)

type ExitStatus string

const (
	Complete   ExitStatus = "complete"
	Blocked    ExitStatus = "blocked"
	Incomplete ExitStatus = "incomplete"
	Error      ExitStatus = "error"
	Cancelled  ExitStatus = "cancelled"
	Unknown    ExitStatus = "unknown"
)

const (
	ExitComplete   = 0
	ExitBlocked    = 2
	ExitIncomplete = 3
	ExitToolError  = 4
	ExitCancelled  = 130
)

func MapExitCode(code int) ExitStatus {
	switch code {
	case ExitComplete:
		return Complete
	case ExitBlocked:
		return Blocked
	case ExitIncomplete:
		return Incomplete
	case ExitToolError:
		return Error
	case ExitCancelled:
		return Cancelled
	default:
		return Unknown
	}
}

const (
	LiveEventRunCreated       = "run_created"
	LiveEventTrialEvent       = "trial_event"
	LiveEventMemorySample     = "memory_sample"
	LiveEventBatchTrialSealed = "batch_trial_sealed"
)

type LiveEvent struct {
	Kind      string          `json:"kind"`
	RunID     string          `json:"run_id,omitempty"`
	RunPath   string          `json:"run_path,omitempty"`
	TrialID   string          `json:"trial_id,omitempty"`
	Completed int             `json:"completed,omitempty"`
	Row       json.RawMessage `json:"row,omitempty"`
}

const (
	ContextSpeed64K  = 65536
	ContextSpeed128K = 131072
	ContextSpeed256K = 262144

	ContextSpeedBundleID      = "zh-context-speed"
	ContextSpeedBundleVersion = "2026.10.1"
	ContextSpeedAdapter       = "prism_llama_server_v1"
	ContextSpeedSamples       = 5
	LocalEngineAdapter        = "local_openai_v1"
	PolystrataFamily          = "polystrata"
	StrataFamily              = "strata"
)

const (
	DefaultBundleCore    = "zh-core"
	DefaultBundlePelican = "zh-svg-pelican"
	DefaultBundleOSOps   = "zh-os-ops"
)

var DefaultBundles = []string{DefaultBundleCore}

// SupportsRuntimeConfig reports whether family requires an external runtime
// config JSON file (such as strata-*.json), queried from the engine registry.
func SupportsRuntimeConfig(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.RequiresRuntimeConfig
	}
	return family == PolystrataFamily || family == StrataFamily
}

// SupportsDataDir reports whether family accepts a managed data directory.
func SupportsDataDir(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.SupportsDataDir
	}
	return family == PolystrataFamily || family == StrataFamily
}

// SupportsParamTuning reports whether family exposes tunable launch parameters in UI.
func SupportsParamTuning(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.SupportsParamTuning
	}
	return family != PolystrataFamily && family != StrataFamily && family != "ninfer"
}

// TuningSpecOf returns the driver-owned UI tuning metadata for family.
func TuningSpecOf(family string) engine.TuningSpec {
	if drv, ok := engine.Lookup(family); ok {
		if provider, ok := drv.(engine.TuningSpecProvider); ok {
			return provider.TuningSpec()
		}
	}
	return engine.TuningSpec{
		Supported:       SupportsParamTuning(family),
		SectionTitleKey: "services.params.tuning.llama_title",
	}
}

// UpdateSpecOf returns the driver-owned upgrade specification for family.
func UpdateSpecOf(family string) (engine.UpdateSpec, bool) {
	if drv, ok := engine.Lookup(family); ok {
		if provider, ok := drv.(engine.UpdateStrategyProvider); ok {
			return provider.UpdateSpec(), true
		}
	}
	return engine.UpdateSpec{}, false
}

// UsesReasoningEffort reports whether family toggles thinking via reasoning_effort.
func UsesReasoningEffort(family string) bool {
	if proto, ok := engine.ProtocolOf(family); ok {
		return proto.Reasoning == engine.ReasoningStyleReasoningEffort
	}
	return family == PolystrataFamily || family == StrataFamily
}

func CanonicalBundleName(id string) string {
	switch id {
	case "zh-core-v3":
		return DefaultBundleCore
	case "zh-svg-pelican-v1":
		return DefaultBundlePelican
	case "zh-os-ops-v1":
		return DefaultBundleOSOps
	default:
		return id
	}
}

var contextSpeedCases = map[int]string{
	ContextSpeed64K:  "context-speed-64k",
	ContextSpeed128K: "context-speed-128k",
	ContextSpeed256K: "context-speed-256k",
}

func ContextSpeedTokens() []int {
	return []int{ContextSpeed64K, ContextSpeed128K, ContextSpeed256K}
}

func ContextSpeedCaseID(context int) (string, bool) {
	id, ok := contextSpeedCases[context]
	return id, ok
}

func ValidContextSpeedContext(context int) bool {
	return slices.Contains(ContextSpeedTokens(), context)
}
