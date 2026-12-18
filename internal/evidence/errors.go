package evidence

import (
	"errors"
	"fmt"

	"inferyard/internal/bundles"
)

const (
	// SchemaVersion is the active v3 wire schema version.
	SchemaVersion = 3
	// LayoutVersionV2 is the consolidated container trial evidence layout.
	LayoutVersionV2 = 2
	// PrismBuild is the pinned Prism llama-server build identifier.
	PrismBuild = "b10743-adfffbe41"
	// LocalAdapter is the formal local OpenAI-compatible engine adapter ID.
	LocalAdapter = "local_openai_v1"
	// LocalConfigDefinition is the config definition for local engine profiles.
	LocalConfigDefinition = "local-engine-config.v1"
	// LocalObservationDefinition is the observation definition for local engines.
	LocalObservationDefinition = "local-engine-observation.v1"
)

// ContractError is an alias to bundles.ContractError for schema/contract violations.
type ContractError = bundles.ContractError

// EvidenceError reports a structured offline evidence integrity or format failure.
type EvidenceError struct {
	Code    string
	Message string
}

func (e *EvidenceError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" && e.Code != "" && e.Message != e.Code {
		return e.Code + ": " + e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return e.Message
}

// NewEvidenceError constructs an EvidenceError with a stable machine code.
func NewEvidenceError(code string) *EvidenceError {
	return &EvidenceError{Code: code}
}

// IsEvidenceCode reports whether err wraps an EvidenceError matching code.
func IsEvidenceCode(err error, code string) bool {
	var ev *EvidenceError
	return errors.As(err, &ev) && ev.Code == code
}

// UnsupportedFormatError reports an unsupported artifact version, origin, or legacy source.
type UnsupportedFormatError struct {
	Artifact          string
	SavedVersion      any
	SupportedVersions []int
	SupportedLabels   []string
	Message           string
}

func (e *UnsupportedFormatError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("unsupported_format: %s (%v)", e.Artifact, e.SavedVersion)
}

// PreflightError reports a fixed-reason preflight or protocol probe verification failure.
type PreflightError struct {
	Code    string
	Message string
}

func (e *PreflightError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" && e.Code != "" && e.Message != e.Code {
		return e.Code + ": " + e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return e.Message
}
