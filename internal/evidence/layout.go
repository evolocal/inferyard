package evidence

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	validRequestSnapshotRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*__[0-9]{6,}__(probe|warmup|formal)\.request\.json$`)

	// Sidecars are auxiliary JSONL/JSON observation files whose read errors do not block core input reads.
	Sidecars = map[string]bool{
		"environment.end.json": true,
		"environment.jsonl":    true,
		"schedule.jsonl":       true,
		"external-cpu.jsonl":   true,
	}

	// InputFiles maps v1 input document kinds to their legacy physical filenames.
	InputFiles = map[string]string{
		"run":       "run.json",
		"plan":      "plan.json",
		"selection": "selection.json",
		"config":    "config.frozen.json",
		"bundle":    "bundle.json",
	}

	// InputKinds is the closed set of frozen input document names.
	InputKinds = []string{"run", "plan", "selection", "config", "bundle"}

	// ObservationFiles maps v1 (kind, stage) pairs to their legacy physical filenames.
	ObservationFiles = map[[2]string]string{
		{"parent", "prepare"}:                "parent.json",
		{"service_binding", "prepare"}:       "service-binding.json",
		{"service_reuse", "prepare"}:         "service-reuse.json",
		{"safety_policy", "prepare"}:         "safety-policy.json",
		{"environment", "start"}:             "environment.start.json",
		{"environment", "end"}:               "environment.end.json",
		{"service_properties", ""}:           "service.props.json",
		{"engine_capabilities", "pre_idle"}:  "engine-capabilities.json",
		{"recovery", "post_idle"}:            "recovery.json",
		{"token_budgets", "prepare"}:         "token-budgets.v2.json",
		{"input_target_check", "prepare"}:    "input-target-check.json",
		{"collector", "prepare"}:             "collector.json",
		{"observer", "prepare"}:              "observer.json",
		{"boundary_observer", "prepare"}:     "boundary-observer.json",
		{"effective_parameters", "ordinary"}: "effective-ordinary.json",
		{"effective_parameters", "stream"}:   "effective-stream.json",
		{"identity", ""}:                     "identity.json",
		{"safety_check", "finalizing"}:       "safety-check.json",
		{"execution_budget", "finalizing"}:   "execution-budget.json",
	}

	// BaseFiles is the required core file set for a sealed layout-2 manifest.
	BaseFiles = map[string]bool{
		"inputs.json":          true,
		"observations.jsonl":   true,
		"request-bodies.jsonl": true,
		"events.jsonl":         true,
		"memory.jsonl":         true,
		"environment.jsonl":    true,
		"schedule.jsonl":       true,
	}

	runInventoryFiles = map[string]bool{
		"manifest.json": true, "run.json": true, "inputs.json": true,
		"observations.jsonl": true, "request-bodies.jsonl": true,
		"events.jsonl": true, "memory.jsonl": true, "plan.json": true,
		"selection.json": true, "config.frozen.json": true,
		"config.input.json": true, "config.input.toml": true,
		"bundle.json": true, "migration.json": true, "requests.jsonl": true,
	}

	baselineObservations = map[[2]string]string{
		{"environment", "start"}:         "environment.start.json",
		{"environment", "end"}:           "environment.end.json",
		{"collector", "prepare"}:         "collector.json",
		{"boundary_observer", "prepare"}: "boundary-observer.json",
	}

	baselineLogs = map[string]bool{
		"environment.jsonl":         true,
		"schedule.jsonl":            true,
		"external-cpu.jsonl":        true,
		"request-environment.jsonl": true,
	}
)

func isLegacyUnsupportedSource(name string) bool {
	canonical := CanonicalLogName(name)
	leaf := canonical
	if idx := strings.LastIndex(canonical, "/"); idx >= 0 {
		leaf = canonical[idx+1:]
	}
	if canonical == "migration.json" || canonical == "requests.jsonl" || canonical == "token-budgets.json" || canonical == "request-files" {
		return true
	}
	return strings.HasSuffix(leaf, ".request.json") && !validRequestSnapshotRe.MatchString(leaf)
}

// RequireCurrentSources rejects deprecated or malformed source artifact names with UnsupportedFormatError.
func RequireCurrentSources(names []string) error {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	for _, name := range sorted {
		if isLegacyUnsupportedSource(name) {
			return &UnsupportedFormatError{
				Artifact:        "run.source",
				SavedVersion:    name,
				SupportedLabels: []string{"current original evidence"},
				Message:         "unsupported_format",
			}
		}
	}
	return nil
}

func requireCurrentSourcesInRoot(root string, names []string) error {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	for _, name := range sorted {
		if !isLegacyUnsupportedSource(name) {
			continue
		}
		if strings.HasSuffix(name, ".json") {
			if p, err := LocalFile(root, name); err == nil {
				if _, statErr := os.Lstat(p); statErr == nil {
					if _, rErr := ReadJSON(p); rErr != nil {
						return rErr
					}
				}
			}
		}
		return &UnsupportedFormatError{
			Artifact:        "run.source",
			SavedVersion:    name,
			SupportedLabels: []string{"current original evidence"},
			Message:         "unsupported_format",
		}
	}
	return nil
}

func legacyLayout1FileSet() map[string]bool {
	set := map[string]bool{"config.input.json": true, "config.input.toml": true}
	for _, name := range InputFiles {
		set[name] = true
	}
	for _, name := range ObservationFiles {
		set[name] = true
	}
	return set
}

// IdentifyLayout determines whether reads represents layout v1 or layout v2 and rejects
// mixed layouts, unsupported formats, layout version conflicts, or incomplete layout-2 manifests.
func IdentifyLayout(reads *TrialReads) (int, error) {
	entries, err := os.ReadDir(reads.root)
	if err != nil {
		return 0, NewEvidenceError("run_evidence_missing")
	}
	nameSet := make(map[string]bool, len(entries))
	for _, entry := range entries {
		nameSet[entry.Name()] = true
	}
	var manifestFiles map[string]any
	if reads.manifest != nil {
		manifestFiles, _ = asMap(reads.manifest["files"])
		for name := range manifestFiles {
			nameSet[name] = true
		}
	}
	names := make([]string, 0, len(nameSet))
	for name := range nameSet {
		names = append(names, name)
	}
	if err := requireCurrentSourcesInRoot(reads.root, names); err != nil {
		return 0, err
	}
	for name := range nameSet {
		if strings.HasSuffix(name, ".jsonl.gz") && nameSet[strings.TrimSuffix(name, ".gz")] {
			return 0, NewEvidenceError("mixed_evidence_layout")
		}
	}
	var declared any
	hasDeclared := false
	if reads.manifest != nil {
		declared, hasDeclared = reads.manifest["evidence_layout_version"]
		if declared == nil {
			hasDeclared = false
		}
	}
	if nameSet["inputs.json"] {
		env, err := reads.CheckedJSON("inputs.json")
		if err != nil {
			return 0, err
		}
		envMap, ok := asMap(env)
		ver, verOk := asInt64(envMap["evidence_layout_version"])
		if !ok || !verOk {
			return 0, NewEvidenceError("invalid_evidence_layout")
		}
		if reads.manifest != nil {
			decInt, decOk := asInt64(declared)
			if !hasDeclared || !decOk || decInt != ver {
				return 0, NewEvidenceError("evidence_layout_conflict")
			}
		}
		if ver != LayoutVersionV2 {
			return 0, &UnsupportedFormatError{
				Artifact:          "run.evidence_layout_version",
				SavedVersion:      int(ver),
				SupportedVersions: []int{LayoutVersionV2},
				Message:           "unsupported_format",
			}
		}
		legacy := legacyLayout1FileSet()
		for name := range nameSet {
			if legacy[name] || strings.HasSuffix(name, ".request.json") || strings.HasPrefix(name, "client-http-clean-") {
				return 0, NewEvidenceError("mixed_evidence_layout")
			}
		}
		if reads.manifest != nil {
			for reqFile := range BaseFiles {
				if _, ok := HasManifestFile(manifestFiles, reqFile); !ok {
					return 0, NewEvidenceError("incomplete_layout_manifest")
				}
			}
		}
		return LayoutVersionV2, nil
	}
	if hasDeclared {
		decInt, decOk := asInt64(declared)
		if !decOk {
			return 0, NewEvidenceError("invalid_evidence_layout")
		}
		if decInt != LayoutVersionV2 {
			return 0, &UnsupportedFormatError{
				Artifact:          "run.evidence_layout_version",
				SavedVersion:      int(decInt),
				SupportedVersions: []int{LayoutVersionV2},
				Message:           "unsupported_format",
			}
		}
		return 0, NewEvidenceError("evidence_layout_conflict")
	}
	if nameSet["observations.jsonl"] || nameSet["observations.jsonl.gz"] ||
		nameSet["request-bodies.jsonl"] || nameSet["request-bodies.jsonl.gz"] {
		return 0, NewEvidenceError("mixed_evidence_layout")
	}
	if !nameSet["run.json"] {
		return 0, NewEvidenceError("run_evidence_missing")
	}
	runDoc, err := reads.CheckedJSON("run.json")
	if err != nil {
		return 0, err
	}
	if err := RequireCore(runDoc, "run"); err != nil {
		return 0, err
	}
	return LayoutVersionV1, nil
}

// HasRunInventory reports whether root contains any trial run files.
func HasRunInventory(root string) (bool, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		name := e.Name()
		if runInventoryFiles[CanonicalLogName(name)] || strings.HasSuffix(name, ".request.json") {
			return true, nil
		}
	}
	return false, nil
}

// BaselineEvidence reads standalone sensor directories without run identity.
type BaselineEvidence struct {
	root  string
	reads *TrialReads
}

// NewBaselineEvidence opens a read-only standalone baseline sensor directory.
func NewBaselineEvidence(root string) (*BaselineEvidence, error) {
	resolved, err := resolveExistingBase(root)
	if err != nil {
		return nil, err
	}
	hasRun, err := HasRunInventory(resolved)
	if err != nil {
		return nil, err
	}
	if hasRun {
		return nil, NewEvidenceError("baseline_evidence_contains_run")
	}
	reads, err := NewTrialReads(resolved)
	if err != nil {
		return nil, err
	}
	return &BaselineEvidence{root: resolved, reads: reads}, nil
}

func (b *BaselineEvidence) observationFile(kind, stage, key string) (string, error) {
	if stage == "" && (kind == "collector" || kind == "boundary_observer") {
		stage = "prepare"
	}
	name, ok := baselineObservations[[2]string{kind, stage}]
	if !ok || key != "" {
		return "", NewEvidenceError("invalid_baseline_observation_query")
	}
	return name, nil
}

func (b *BaselineEvidence) Observation(kind, stage, key string) (map[string]any, error) {
	name, err := b.observationFile(kind, stage, key)
	if err != nil {
		return nil, err
	}
	exists, err := b.reads.Exists(name)
	if err != nil || !exists {
		return nil, err
	}
	return b.reads.CheckedJSONObject(name)
}

func (b *BaselineEvidence) CheckedJSONL(name string) ([]map[string]any, []string, error) {
	logical := CanonicalLogName(name)
	if !baselineLogs[logical] {
		return nil, nil, NewEvidenceError("invalid_baseline_log_query")
	}
	return b.reads.CheckedJSONL(logical)
}

func (b *BaselineEvidence) Root() string { return filepath.Clean(b.root) }
