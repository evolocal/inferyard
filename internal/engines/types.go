package engines

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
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

// EngineDetectResult is the strongly typed result of `engine detect`.
type EngineDetectResult struct {
	Definition        string           `json:"definition"`
	Candidates        []DetectedEngine `json:"candidates"`
	ModelRequestsSent int              `json:"model_requests_sent"`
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
	Eligible          bool
	Reason            *string
	ReportedVersion   *string
	ExpectedRelease   string
	Modes             *EngineCheckModes
	Mode              *string
	Limitations       []string
	Status            string
	Family            *string
	DeclarationSHA256 *string
	VerificationScope string
	ErrorDetails      map[string]any `json:"-"`
}

type EngineCheckModes struct {
	CPU   bool `json:"cpu"`
	Metal bool `json:"metal"`
}

var (
	errInvalidDetectResult = errors.New("invalid engine detect result")
	errInvalidInitResult   = errors.New("invalid engine init-installation result")
	errInvalidCheckResult  = errors.New("invalid engine check result")
	engineDigestRe         = regexp.MustCompile(`^[a-f0-9]{64}$`)
	engineWinPathRe        = regexp.MustCompile(`^(?:[A-Za-z]:[\\/]|\\\\[^\\/]+[\\/][^\\/]+[\\/])`)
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

func validEngineText(v string) bool {
	return strings.TrimSpace(v) != "" && !strings.ContainsAny(v, "\x00\r\n")
}

func validEnginePath(v string) bool {
	return validEngineText(v) && (filepath.IsAbs(v) || strings.HasPrefix(v, "/") || engineWinPathRe.MatchString(v))
}

func validDetectedEngine(c DetectedEngine) bool {
	if !isLocalFamily(c.Family) || !validEnginePath(c.Executable) || !validEnginePath(c.WorkingDirectory) ||
		!validEngineText(c.Label) || len(c.RuntimeRoots) == 0 {
		return false
	}
	for _, root := range c.RuntimeRoots {
		if !validEnginePath(root) {
			return false
		}
	}
	if c.DataDir != nil && (!isStrataFamily(c.Family) || !validEnginePath(*c.DataDir)) {
		return false
	}
	if c.Version != nil && (!isStrataFamily(c.Family) || !validEngineText(*c.Version)) {
		return false
	}
	if c.ModelConfigs != nil {
		if !isStrataFamily(c.Family) {
			return false
		}
		for _, cfg := range c.ModelConfigs {
			if !validEnginePath(cfg) {
				return false
			}
		}
	}
	return true
}

func extractEngineStrings(raw any) ([]string, bool) {
	switch items := raw.(type) {
	case []string:
		return append([]string(nil), items...), true
	case []any:
		out := make([]string, 0, len(items))
		for _, item := range items {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func detectedEngineFromMap(m map[string]any) (DetectedEngine, bool) {
	if m == nil {
		return DetectedEngine{}, false
	}
	fam, _ := m["family"].(string)
	exe, _ := m["executable"].(string)
	wd, _ := m["working_directory"].(string)
	label, _ := m["label"].(string)
	roots, okRoots := extractEngineStrings(m["runtime_roots"])
	if !okRoots {
		return DetectedEngine{}, false
	}
	c := DetectedEngine{
		Family: fam, Executable: exe, WorkingDirectory: wd, RuntimeRoots: roots, Label: label,
	}
	if raw, ok := m["data_dir"]; ok && raw != nil {
		s, okS := raw.(string)
		if !okS {
			return DetectedEngine{}, false
		}
		c.DataDir = &s
	}
	if raw, ok := m["version"]; ok && raw != nil {
		s, okS := raw.(string)
		if !okS {
			return DetectedEngine{}, false
		}
		c.Version = &s
	}
	if raw, ok := m["model_configs"]; ok && raw != nil {
		cfgs, okC := extractEngineStrings(raw)
		if !okC {
			return DetectedEngine{}, false
		}
		c.ModelConfigs = cfgs
	}
	return c, validDetectedEngine(c)
}

func detectResultFromMap(details map[string]any) (EngineDetectResult, error) {
	if details == nil {
		return EngineDetectResult{}, errInvalidDetectResult
	}
	def, _ := details["definition"].(string)
	if def != detectDefinition {
		return EngineDetectResult{}, errInvalidDetectResult
	}
	if reqs, ok := details["model_requests_sent"].(int); ok && reqs != 0 {
		return EngineDetectResult{}, errInvalidDetectResult
	}
	var rawCands []map[string]any
	switch items := details["candidates"].(type) {
	case []map[string]any:
		rawCands = items
	case []any:
		rawCands = make([]map[string]any, 0, len(items))
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				return EngineDetectResult{}, errInvalidDetectResult
			}
			rawCands = append(rawCands, m)
		}
	default:
		return EngineDetectResult{}, errInvalidDetectResult
	}
	cands := make([]DetectedEngine, 0, len(rawCands))
	for _, m := range rawCands {
		c, ok := detectedEngineFromMap(m)
		if !ok {
			return EngineDetectResult{}, errInvalidDetectResult
		}
		cands = append(cands, c)
	}
	return EngineDetectResult{
		Definition:        def,
		Candidates:        cands,
		ModelRequestsSent: 0,
	}, nil
}

// TypedResult returns the validated typed result of Detect without JSON envelope round-trips.
func (e *DetectExecution) TypedResult() (EngineDetectResult, error) {
	if e == nil || e.ExitCode != 0 || e.Status != "detected" || e.Completeness != "complete" || len(e.Limitations) != 0 {
		return EngineDetectResult{}, errInvalidDetectResult
	}
	if e.Result != nil {
		return *e.Result, nil
	}
	return detectResultFromMap(e.Details)
}

// TypedResult returns the validated typed result of InitInstallation without JSON envelope round-trips.
func (e *InitInstallationExecution) TypedResult() (InitInstallationResult, error) {
	if e == nil || e.ExitCode != 0 || e.Status != "prepared" || e.Completeness != "complete" || len(e.Limitations) != 0 {
		return InitInstallationResult{}, errInvalidInitResult
	}
	if e.Result != nil {
		return *e.Result, nil
	}
	if e.Details == nil {
		return InitInstallationResult{}, errInvalidInitResult
	}
	def, _ := e.Details["definition"].(string)
	outPath, _ := e.Details["out"].(string)
	fam, _ := e.Details["family"].(string)
	verified, okVer := e.Details["verified"].(bool)
	if def != initDefinition || !validEnginePath(outPath) || !isLocalFamily(fam) || !okVer {
		return InitInstallationResult{}, errInvalidInitResult
	}
	var declRaw []byte
	switch decl := e.Details["installation"].(type) {
	case json.RawMessage:
		declRaw = bytes.TrimSpace(decl)
	case map[string]any:
		if df, _ := decl["definition"].(string); df != installationDef {
			return InitInstallationResult{}, errInvalidInitResult
		}
		if f, _ := decl["family"].(string); f != fam {
			return InitInstallationResult{}, errInvalidInitResult
		}
		b, err := canonicaljson.Marshal(decl, canonicaljson.Options{})
		if err != nil {
			return InitInstallationResult{}, errInvalidInitResult
		}
		declRaw = b
	default:
		return InitInstallationResult{}, errInvalidInitResult
	}
	if len(declRaw) == 0 || declRaw[0] != '{' {
		return InitInstallationResult{}, errInvalidInitResult
	}
	return InitInstallationResult{
		Definition:        def,
		Out:               outPath,
		Family:            fam,
		Installation:      declRaw,
		Verified:          verified,
		ModelRequestsSent: 0,
	}, nil
}

func optStringFromAny(v any) (*string, bool) {
	if v == nil {
		return nil, true
	}
	s, ok := v.(string)
	if !ok || s == "" {
		return nil, false
	}
	return &s, true
}

// TypedResult returns the validated typed EngineCheck result without JSON envelope round-trips.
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
			Limitations:  append([]string(nil), e.Limitations...),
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
	return checkResultFromMap(e.Details)
}

func checkResultFromMap(details map[string]any) (EngineCheck, error) {
	if details == nil {
		return EngineCheck{}, errInvalidCheckResult
	}
	if _, isLocal := details["definition"]; isLocal {
		return localCheckResultFromMap(details)
	}
	eligible, okElig := details["eligible"].(bool)
	reason, okReason := optStringFromAny(details["reason"])
	reportedVer, okVer := optStringFromAny(details["reported_version"])
	expectedRel, okRel := details["expected_release"].(string)
	mode, okMode := optStringFromAny(details["mode"])
	if !okElig || !okReason || !okVer || !okRel || expectedRel == "" || !okMode {
		return EngineCheck{}, errInvalidCheckResult
	}
	var modes *EngineCheckModes
	if rawModes, exists := details["modes"]; exists && rawModes != nil {
		m, okM := rawModes.(map[string]any)
		if !okM {
			return EngineCheck{}, errInvalidCheckResult
		}
		cpu, okCPU := m["cpu"].(bool)
		metal, okMetal := m["metal"].(bool)
		if !okCPU || !okMetal {
			return EngineCheck{}, errInvalidCheckResult
		}
		modes = &EngineCheckModes{CPU: cpu, Metal: metal}
	}
	if eligible {
		if reason != nil || reportedVer == nil {
			return EngineCheck{}, errInvalidCheckResult
		}
		switch {
		case modes != nil && mode == nil:
		case modes == nil && mode != nil && (*mode == "cpu" || *mode == "cuda"):
		default:
			return EngineCheck{}, errInvalidCheckResult
		}
	} else if reason == nil || !ineligibleReasons[*reason] || reportedVer != nil || modes != nil || mode != nil {
		return EngineCheck{}, errInvalidCheckResult
	}
	return EngineCheck{
		Eligible:        eligible,
		Reason:          reason,
		ReportedVersion: reportedVer,
		ExpectedRelease: expectedRel,
		Modes:           modes,
		Mode:            mode,
		Limitations:     []string{},
		Status:          "checked",
	}, nil
}

func localCheckResultFromMap(details map[string]any) (EngineCheck, error) {
	def, _ := details["definition"].(string)
	eligible, okElig := details["eligible"].(bool)
	reason, okReason := optStringFromAny(details["reason"])
	fam, okFam := optStringFromAny(details["family"])
	declSHA, okSHA := optStringFromAny(details["declaration_sha256"])
	scope, _ := details["verification_scope"].(string)
	ready, okReady := details["ready_to_run"].(bool)
	if def != localCheckDefinition || !okElig || !okReason || !okFam || !okSHA ||
		!okReady || ready || scope != "installation_runtime_closure_only" ||
		(fam != nil && !isLocalFamily(*fam)) {
		return EngineCheck{}, errInvalidCheckResult
	}
	if eligible {
		if reason != nil || fam == nil || declSHA == nil || !engineDigestRe.MatchString(*declSHA) {
			return EngineCheck{}, errInvalidCheckResult
		}
	} else if reason == nil || declSHA != nil {
		return EngineCheck{}, errInvalidCheckResult
	}
	return EngineCheck{
		Eligible:          eligible,
		Reason:            reason,
		Family:            fam,
		DeclarationSHA256: declSHA,
		VerificationScope: scope,
		Limitations:       []string{},
		Status:            "checked",
	}, nil
}
