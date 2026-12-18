package evidence

import (
	"os"
	"regexp"
	"sort"
	"strings"
)

var (
	validRequestSnapshotRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*__[0-9]{6,}__(probe|warmup|formal)\.request\.json$`)

	// Sidecars are auxiliary JSONL observation files whose read errors do not block core input reads.
	Sidecars = map[string]bool{
		"environment.jsonl":  true,
		"schedule.jsonl":     true,
		"external-cpu.jsonl": true,
	}

	// InputKinds is the closed set of frozen input document names.
	InputKinds = []string{"run", "plan", "selection", "config", "bundle"}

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

	legacyLayout1Files = map[string]bool{
		"config.input.json":      true,
		"config.input.toml":      true,
		"run.json":               true,
		"plan.json":              true,
		"selection.json":         true,
		"config.frozen.json":     true,
		"bundle.json":            true,
		"parent.json":            true,
		"service-binding.json":   true,
		"service-reuse.json":     true,
		"safety-policy.json":     true,
		"environment.start.json": true,
		"environment.end.json":   true,
		"service.props.json":     true,
		"engine-capabilities.json": true,
		"recovery.json":          true,
		"token-budgets.v2.json":  true,
		"input-target-check.json": true,
		"collector.json":         true,
		"observer.json":          true,
		"boundary-observer.json": true,
		"effective-ordinary.json": true,
		"effective-stream.json":  true,
		"identity.json":          true,
		"safety-check.json":      true,
		"execution-budget.json":  true,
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

// IdentifyLayout validates that reads represents layout v2 and rejects
// legacy v1 layouts, mixed layouts, unsupported formats, layout version conflicts,
// or incomplete layout-2 manifests.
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
		for name := range nameSet {
			if legacyLayout1Files[name] || strings.HasSuffix(name, ".request.json") || strings.HasPrefix(name, "client-http-clean-") {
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
	if nameSet["run.json"] {
		return 0, &UnsupportedFormatError{
			Artifact:          "run.evidence_layout_version",
			SavedVersion:      1,
			SupportedVersions: []int{LayoutVersionV2},
			Message:           "unsupported_format",
		}
	}
	return 0, NewEvidenceError("run_evidence_missing")
}
