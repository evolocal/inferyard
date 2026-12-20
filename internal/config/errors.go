package config

import (
	"errors"
	"fmt"

	"inferyard/internal/engine"
	"inferyard/internal/evidence"
)

const (
	// MaxDocumentBytes is the 16 MiB upper bound on config, bundle, and plan documents.
	MaxDocumentBytes = 16 * 1024 * 1024

	// SchemaVersion is the active v3 wire schema version.
	SchemaVersion = evidence.SchemaVersion
	// LocalAdapter is the formal local OpenAI-compatible engine adapter ID.
	LocalAdapter = evidence.LocalAdapter
	// LocalConfigDefinition is the config definition for local engine profiles.
	LocalConfigDefinition = evidence.LocalConfigDefinition
	// LocalObservationDefinition is the observation definition for local engines.
	LocalObservationDefinition = evidence.LocalObservationDefinition
	// LocalRuntimeDefinition is the definition ID for local-engine-runtime.v1.
	LocalRuntimeDefinition = "local-engine-runtime.v1"
	// LocalInstallationDefinition is the definition ID for local-engine-installation.v1.
	LocalInstallationDefinition = "local-engine-installation.v1"
	// LocalDescriptionDefinition is the definition ID for local-engine-description.v2.
	LocalDescriptionDefinition = "local-engine-description.v2"
	// LegacyDescriptionDefinition is the definition ID for engine-description.v1.
	LegacyDescriptionDefinition = "engine-description.v1"
	// FixedOutputMode is the strict fixed-length output mode label.
	FixedOutputMode = "strict_fixed_length"
	// UpstreamDefaultContext is the PolyStrata/Strata upstream default context size.
	UpstreamDefaultContext = 4096
)

// PreparationError mirrors Python inferyard.provisioning.preparation_io.PreparationError.
type PreparationError struct {
	Code   int
	Reason string
}

func (e *PreparationError) Error() string {
	if e == nil {
		return ""
	}
	if e.Reason != "" {
		return e.Reason
	}
	return fmt.Sprintf("preparation_error (code %d)", e.Code)
}

func newPreparationError(reason string) *PreparationError {
	return &PreparationError{Code: 2, Reason: reason}
}

// LoadedConfig bundles a normalized, validated config together with its validated bundle
// and optional original raw source bytes.
type LoadedConfig struct {
	Source              string
	Config              map[string]any
	Bundle              map[string]any
	SourceData          []byte
	SourceMediaType     string
	SourceMissingReason string
}

// FrozenPlan holds a fully verified frozen plan together with its loaded workload configs
// and raw hash-verified source artifacts.
type FrozenPlan struct {
	Plan      map[string]any
	Workloads map[string]*LoadedConfig
	Artifacts map[string][]byte
}

// requireInput mirrors evidence.storage.require_input: maps EvidenceError to ContractError
// while letting UnsupportedFormatError propagate unchanged.
func requireInput(value any, artifact string) error {
	err := evidence.RequireCore(value, artifact)
	if err == nil {
		return nil
	}
	var ev *evidence.EvidenceError
	if errors.As(err, &ev) {
		return &evidence.ContractError{Field: artifact, Reason: "invalid schema version"}
	}
	return err
}

func isLocalFamily(family string) bool {
	if engine.Has(family) {
		return true
	}
	switch family {
	case "llama-cpp", "mlx-lm", "vllm", "omlx", "polystrata", "strata", "ninfer":
		return true
	default:
		return false
	}
}

func isStrataFamily(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.RequiresRuntimeConfig
	}
	return family == "polystrata" || family == "strata"
}

func isDirectoryFamily(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.DirectoryModel
	}
	return family == "mlx-lm" || family == "vllm" || family == "omlx"
}

func isLabAdapter(adapter string) bool {
	return adapter == "kvmem" || adapter == "ninfer"
}

// IsLocalConfig reports whether cfg declares local-engine-config.v1.
func IsLocalConfig(cfg map[string]any) bool {
	return evidence.IsLocalConfig(cfg)
}
