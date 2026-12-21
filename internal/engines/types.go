package engines

import (
	"encoding/json"
	"errors"
	"slices"
)

const (
	LocalEngineDetectDefinition = detectDefinition
	LocalEngineInitDefinition   = initDefinition
)

// DetectedEngine describes a locally discovered engine binary, venv, or runtime directory.
type DetectedEngine struct {
	Family           string   `json:"family"`
	Executable       string   `json:"executable"`
	WorkingDirectory string   `json:"working_directory"`
	RuntimeRoots     []string `json:"runtime_roots" strict:"nonempty"`
	DataDir          *string  `json:"data_dir,omitempty"`
	Version          *string  `json:"version,omitempty"`
	ModelConfigs     []string `json:"model_configs,omitempty"`
	Label            string   `json:"label"`
}

func (c DetectedEngine) toMap() map[string]any {
	m := map[string]any{
		"family":            c.Family,
		"executable":        c.Executable,
		"working_directory": c.WorkingDirectory,
		"runtime_roots":     c.RuntimeRoots,
		"label":             c.Label,
	}
	if isStrataFamily(c.Family) {
		var dataDir, version any
		if c.DataDir != nil {
			dataDir = *c.DataDir
		}
		if c.Version != nil {
			version = *c.Version
		}
		cfgs := c.ModelConfigs
		if cfgs == nil {
			cfgs = []string{}
		}
		m["data_dir"] = dataDir
		m["version"] = version
		m["model_configs"] = cfgs
	}
	return m
}

// EngineDetectResult is the strongly typed result of `engine detect`.
type EngineDetectResult struct {
	Definition        string           `json:"definition"`
	Candidates        []DetectedEngine `json:"candidates"`
	ModelRequestsSent int              `json:"model_requests_sent"`
}

func (r EngineDetectResult) toDetails() map[string]any {
	cands := make([]map[string]any, len(r.Candidates))
	for i, c := range r.Candidates {
		cands[i] = c.toMap()
	}
	return map[string]any{
		"definition":          r.Definition,
		"candidates":          cands,
		"model_requests_sent": r.ModelRequestsSent,
	}
}

// InitInstallationResult is the strongly typed result of `engine init-installation`.
type InitInstallationResult struct {
	Definition        string          `json:"definition"`
	Out               string          `json:"out"`
	Family            string          `json:"family"`
	Installation      json.RawMessage `json:"installation" strict:"nonnull"`
	Verified          bool            `json:"verified"`
	ModelRequestsSent int             `json:"model_requests_sent"`
}

// EngineCheck is the strongly typed result of `engine check` (both local-v2 and legacy).
type EngineCheck struct {
	Eligible          bool              `json:"eligible"`
	Reason            *string           `json:"reason,omitempty"`
	ReportedVersion   *string           `json:"reported_version,omitempty"`
	ExpectedRelease   string            `json:"expected_release,omitempty"`
	Modes             *EngineCheckModes `json:"modes,omitempty"`
	Mode              *string           `json:"mode,omitempty"`
	Limitations       []string          `json:"limitations,omitempty"`
	Status            string            `json:"status,omitempty"`
	Family            *string           `json:"family,omitempty"`
	DeclarationSHA256 *string           `json:"declaration_sha256,omitempty"`
	VerificationScope string            `json:"verification_scope,omitempty"`
	ErrorDetails      map[string]any    `json:"-"`
}

type EngineCheckModes struct {
	CPU   bool `json:"cpu"`
	Metal bool `json:"metal"`
}

func (c EngineCheck) toDetails() map[string]any {
	var reason any
	if c.Reason != nil {
		reason = *c.Reason
	}
	if c.VerificationScope != "" {
		var fam, digest any
		if c.Family != nil {
			fam = *c.Family
		}
		if c.DeclarationSHA256 != nil {
			digest = *c.DeclarationSHA256
		}
		return map[string]any{
			"definition":          localCheckDefinition,
			"eligible":            c.Eligible,
			"reason":              reason,
			"family":              fam,
			"declaration_sha256":  digest,
			"verification_scope":  c.VerificationScope,
			"model_requests_sent": 0,
			"ready_to_run":        false,
		}
	}
	var ver, mode, modes any
	if c.ReportedVersion != nil {
		ver = *c.ReportedVersion
	}
	if c.Mode != nil {
		mode = *c.Mode
	}
	if c.Modes != nil {
		modes = map[string]any{"cpu": c.Modes.CPU, "metal": c.Modes.Metal}
	}
	return map[string]any{
		"eligible":         c.Eligible,
		"reason":           reason,
		"reported_version": ver,
		"expected_release": c.ExpectedRelease,
		"modes":            modes,
		"mode":             mode,
	}
}

var (
	errInvalidDetectResult = errors.New("invalid engine detect result")
	errInvalidInitResult   = errors.New("invalid engine init-installation result")
	errInvalidCheckResult  = errors.New("invalid engine check result")
	engineCheckLimitations = []string{
		"invalid_input",
		"unsupported_platform",
		"engine_version_query_failed",
		"package_resource_invalid",
		"io_error",
		"internal_error",
		"cancelled",
	}
)

func decodeDetails[T any](details map[string]any, invalidErr error) (T, error) {
	var out T
	if details == nil {
		return out, invalidErr
	}
	raw, err := json.Marshal(details)
	if err != nil {
		return out, invalidErr
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, invalidErr
	}
	return out, nil
}

// TypedResult returns the strongly typed result of Detect.
func (e *DetectExecution) TypedResult() (EngineDetectResult, error) {
	if e == nil || e.ExitCode != 0 || e.Status != "detected" || e.Completeness != "complete" || len(e.Limitations) != 0 {
		return EngineDetectResult{}, errInvalidDetectResult
	}
	if e.Result != nil {
		return *e.Result, nil
	}
	res, err := decodeDetails[EngineDetectResult](e.Details, errInvalidDetectResult)
	if err != nil || res.Definition != detectDefinition {
		return EngineDetectResult{}, errInvalidDetectResult
	}
	return res, nil
}

// TypedResult returns the strongly typed result of InitInstallation.
func (e *InitInstallationExecution) TypedResult() (InitInstallationResult, error) {
	if e == nil || e.ExitCode != 0 || e.Status != "prepared" || e.Completeness != "complete" || len(e.Limitations) != 0 {
		return InitInstallationResult{}, errInvalidInitResult
	}
	if e.Result != nil {
		return *e.Result, nil
	}
	res, err := decodeDetails[InitInstallationResult](e.Details, errInvalidInitResult)
	if err != nil || res.Definition != initDefinition || !isLocalFamily(res.Family) || len(res.Installation) == 0 {
		return InitInstallationResult{}, errInvalidInitResult
	}
	return res, nil
}

// TypedResult returns the strongly typed EngineCheck result.
func (e *CheckExecution) TypedResult() (EngineCheck, error) {
	if e == nil {
		return EngineCheck{}, errInvalidCheckResult
	}
	for _, code := range e.Limitations {
		if !slices.Contains(engineCheckLimitations, code) {
			return EngineCheck{}, errInvalidCheckResult
		}
	}
	if e.ExitCode == 2 || e.ExitCode == 130 || e.ExitCode == 4 {
		status := map[int]string{2: "blocked", 130: "interrupted", 4: "error"}[e.ExitCode]
		if e.Status != status || e.Completeness != "incomplete" || len(e.Limitations) == 0 {
			return EngineCheck{}, errInvalidCheckResult
		}
		if e.ExitCode == 130 && (len(e.Limitations) != 1 || e.Limitations[0] != "cancelled" || e.Details != nil) {
			return EngineCheck{}, errInvalidCheckResult
		}
		return EngineCheck{
			Limitations:  slices.Clone(e.Limitations),
			Status:       status,
			ErrorDetails: e.Details,
		}, nil
	}
	if e.ExitCode != 0 || e.Status != "checked" || e.Completeness != "complete" || len(e.Limitations) != 0 {
		return EngineCheck{}, errInvalidCheckResult
	}
	if e.Result != nil {
		return *e.Result, nil
	}
	res, err := decodeDetails[EngineCheck](e.Details, errInvalidCheckResult)
	if err != nil {
		return EngineCheck{}, errInvalidCheckResult
	}
	if def, hasDef := e.Details["definition"]; hasDef && def != localCheckDefinition {
		return EngineCheck{}, errInvalidCheckResult
	}
	res.Status = "checked"
	res.Limitations = []string{}
	return res, nil
}
