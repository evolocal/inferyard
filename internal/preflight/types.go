package preflight

import (
	"slices"

	"inferyard/internal/catalog"
	"inferyard/internal/modelguard"
)

type ActionMode string

const (
	ModeDownload ActionMode = "download"
	ModeRun      ActionMode = "run"
	ModeEval     ActionMode = "eval"
)

type VerdictLevel string

const (
	LevelReady     VerdictLevel = "ready"
	LevelWarn      VerdictLevel = "warn"
	LevelSoftBlock VerdictLevel = "soft_block"
	LevelHardBlock VerdictLevel = "hard_block"
)

type ActionKind string

const (
	ActionSwitchVariant ActionKind = "switch_variant"
	ActionLowerContext  ActionKind = "lower_context"
	ActionStopServices  ActionKind = "stop_services"
	ActionSwitchNode    ActionKind = "switch_node"
	ActionDownloadOnly  ActionKind = "download_only"
	ActionForceOverride ActionKind = "force_override"
)

const (
	ReasonSecurityBlocked        = "model_security_blocked"
	ReasonSecurityWarning        = "model_security_warning"
	ReasonSecurityOverridden     = "security_override"
	ReasonInsufficientDisk       = "insufficient_disk_space"
	ReasonPlatformUnsupported    = "platform_unsupported"
	ReasonBackendUnsupported     = "backend_unsupported"
	ReasonInsufficientMemory     = "insufficient_memory"
	ReasonInsufficientLiveMemory = "insufficient_live_memory"
	ReasonContextTooLarge        = "context_too_large"
	ReasonPartialOffloadRAM      = "partial_offload_ram"
	ReasonTightMemory            = "tight_memory"
	ReasonMemoryOverridden       = "memory_override"

	DefaultAssumedContext int64 = 8192
	DefaultMinContext     int64 = 4096
)

type VariantAlternative struct {
	ID                string `json:"id"`
	Label             string `json:"label,omitempty"`
	Quantization      string `json:"quantization,omitempty"`
	Bytes             int64  `json:"bytes"`
	EstimatedMemBytes int64  `json:"estimated_mem_bytes,omitempty"`
	Fit               string `json:"fit,omitempty"`
	DiskOK            bool   `json:"disk_ok"`
}

type RemoteAlternative struct {
	NodeID        string                  `json:"node_id"`
	NodeName      string                  `json:"node_name,omitempty"`
	Hardware      catalog.HardwareProfile `json:"hardware"`
	LiveFreeBytes *int64                  `json:"live_free_bytes,omitempty"`
}

type Action struct {
	Kind        ActionKind `json:"kind"`
	Label       string     `json:"label,omitempty"`
	Detail      string     `json:"detail,omitempty"`
	VariantID   string     `json:"variant_id,omitempty"`
	ContextSize int64      `json:"context_size,omitempty"`
	ServiceIDs  []string   `json:"service_ids,omitempty"`
	NodeID      string     `json:"node_id,omitempty"`
	NodeName    string     `json:"node_name,omitempty"`
}

type Breakdown struct {
	WeightsBytes           int64  `json:"weights_bytes"`
	KVBytes                int64  `json:"kv_bytes"`
	EstimatedMemBytes      int64  `json:"estimated_mem_bytes"`
	AssumedContextSize     int64  `json:"assumed_context_size"`
	RecommendedContextSize int64  `json:"recommended_context_size,omitempty"`
	HardwareCapBytes       int64  `json:"hardware_cap_bytes"`
	AvailableBytes         int64  `json:"available_bytes"`
	LiveFreeBytes          *int64 `json:"live_free_bytes,omitempty"`
	ManagedUsedBytes       int64  `json:"managed_used_bytes,omitempty"`
	ReclaimableBytes       int64  `json:"reclaimable_bytes,omitempty"`
	DiskFreeBytes          *int64 `json:"disk_free_bytes,omitempty"`
	MinDiskBytes           int64  `json:"min_disk_bytes"`
	DiskOK                 bool   `json:"disk_ok"`
}

type TargetSpec struct {
	ModelBytes       int64               `json:"model_bytes"`
	KVArch           catalog.ModelKVArch `json:"kv_arch,omitempty"`
	KVFactor         float64             `json:"kv_factor,omitempty"`
	ExtraArgs        []string            `json:"extra_args,omitempty"`
	Format           string              `json:"format,omitempty"`
	EngineFamily     string              `json:"engine_family,omitempty"`
	Platform         string              `json:"platform,omitempty"`
	AllowedPlatforms map[string][]string `json:"allowed_platforms,omitempty"`
	GPULayers        *int                `json:"gpu_layers,omitempty"`
	Mode             ActionMode          `json:"mode"`
	ContextSize      int64               `json:"context_size,omitempty"`
	MinContextSize   int64               `json:"min_context_size,omitempty"`
	MaxContext       int64               `json:"max_context,omitempty"`
	MinDiskBytes     int64               `json:"min_disk_bytes,omitempty"`
	Installed        bool                `json:"installed,omitempty"`
	Alternatives     []VariantAlternative
	Security         *modelguard.Report
	OverrideMemory   bool `json:"override_memory,omitempty"`
	OverrideUnsafe   bool `json:"override_unsafe,omitempty"`
}

type HardwareSnapshot struct {
	Profile               catalog.HardwareProfile `json:"profile"`
	LiveFreeBytes         *int64                  `json:"live_free_bytes,omitempty"`
	ManagedUsedBytes      int64                   `json:"managed_used_bytes,omitempty"`
	ReclaimableBytes      int64                   `json:"reclaimable_bytes,omitempty"`
	ReclaimableServiceIDs []string                `json:"reclaimable_service_ids,omitempty"`
	RemoteAlternatives    []RemoteAlternative     `json:"remote_alternatives,omitempty"`
}

type Verdict struct {
	Level              VerdictLevel `json:"level"`
	CanOverride        bool         `json:"can_override"`
	MemoryOverridden   bool         `json:"memory_overridden,omitempty"`
	SecurityOverridden bool         `json:"security_overridden,omitempty"`
	PrimaryReason      string       `json:"primary_reason,omitempty"`
	Reasons            []string     `json:"reasons"`
	Breakdown          Breakdown    `json:"breakdown"`
	Actions            []Action     `json:"actions"`
}

func (v Verdict) Blocked() bool {
	return v.Level == LevelSoftBlock || v.Level == LevelHardBlock
}

func (v Verdict) HasAction(kind ActionKind) bool {
	return slices.ContainsFunc(v.Actions, func(a Action) bool { return a.Kind == kind })
}
