package community

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"inferyard/internal/fileio"
	"inferyard/internal/logging"
	"inferyard/internal/modelguard"
	"inferyard/internal/store"
	"inferyard/internal/toml"
)

const ErrorCodeSecurityOverrideNotAllowed = "security_override_not_allowed"

func detectSecurityOverrideFromJSON(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false
	}
	return valueHasSecurityOverride(doc, 0)
}

func valueHasSecurityOverride(raw any, depth int) bool {
	if depth > 5 || raw == nil {
		return false
	}
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			if valueHasSecurityOverride(item, depth+1) {
				return true
			}
		}
	case []map[string]any:
		for _, item := range v {
			if valueHasSecurityOverride(item, depth+1) {
				return true
			}
		}
	case map[string]any:
		if b, ok := v["security_override"].(bool); ok && b {
			return true
		}
		if sec, ok := v["security"].(map[string]any); ok {
			if b, ok := sec["override"].(bool); ok && b {
				return true
			}
			if b, ok := sec["security_override"].(bool); ok && b {
				return true
			}
		}
		for _, child := range v {
			switch child.(type) {
			case map[string]any, []any, []map[string]any:
				if valueHasSecurityOverride(child, depth+1) {
					return true
				}
			}
		}
	}
	return false
}

func readOptionalRunJSON(path string) []byte {
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logging.Component("community").Warn("read_run_security_file_failed", slog.String("path", path), slog.String("error", err.Error()))
		}
		return nil
	}
	return raw
}

func extractInputsDocFromBytes(raw []byte, key string) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return nil
	}
	if docsRaw, ok := top["documents"]; ok {
		var nested map[string]json.RawMessage
		if json.Unmarshal(docsRaw, &nested) == nil && len(nested) > 0 {
			top = nested
		}
	}
	entry := top[key]
	var wrapper struct{ Payload json.RawMessage }
	if len(entry) > 0 && json.Unmarshal(entry, &wrapper) == nil && len(wrapper.Payload) > 0 && string(wrapper.Payload) != "null" {
		return wrapper.Payload
	}
	return entry
}

func readInputsDoc(runDir, key string) json.RawMessage {
	raw, err := os.ReadFile(filepath.Join(runDir, "inputs.json"))
	if err != nil {
		return nil
	}
	return extractInputsDocFromBytes(raw, key)
}

type submissionSecurityProvenance struct {
	runDir           string
	modelPaths       []string
	modelRepos       []string
	modelDisplayName string
}

func (p SubmissionPayload) provenanceRunDir() string {
	if p.securityProvenance == nil {
		return ""
	}
	return p.securityProvenance.runDir
}

func (p SubmissionPayload) provenanceModelPaths() []string {
	if p.securityProvenance == nil {
		return nil
	}
	return p.securityProvenance.modelPaths
}

func (p SubmissionPayload) provenanceModelRepos() []string {
	if p.securityProvenance == nil {
		return nil
	}
	return p.securityProvenance.modelRepos
}

func (p SubmissionPayload) provenanceModelDisplayName() string {
	if p.securityProvenance == nil {
		return ""
	}
	return p.securityProvenance.modelDisplayName
}

func resolveEffectiveStoreRunDir(diskRunDir, storeRunPath string) string {
	if d := strings.TrimSpace(diskRunDir); d != "" && !strings.HasPrefix(d, "db://") {
		return d
	}
	if p := strings.TrimSpace(storeRunPath); p != "" && !strings.HasPrefix(p, "db://") {
		return p
	}
	return ""
}

func appendUniqueNonEmpty(dst []string, items ...string) []string {
	for _, s := range items {
		t := strings.TrimSpace(s)
		if t == "" || slices.Contains(dst, t) {
			continue
		}
		dst = append(dst, t)
	}
	return dst
}

func extractModelConfigFromJSON(raw []byte) ([]string, string, string) {
	if len(raw) == 0 {
		return nil, "", ""
	}
	var cfg frozenConfigPayload
	if json.Unmarshal(raw, &cfg) != nil {
		return nil, "", ""
	}
	return collectNonEmpty(cfg.Model.LocalPath, cfg.Model.Path), strings.TrimSpace(cfg.Model.Repo), strings.TrimSpace(cfg.Model.DisplayName)
}

func mapStringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func extractModelConfigAndOverrideFromTOML(path string) ([]string, string, string, bool) {
	if !fileio.IsRegularFile(path) {
		return nil, "", "", false
	}
	var doc map[string]any
	if _, err := toml.DecodeFile(path, &doc); err != nil {
		return nil, "", "", false
	}
	var paths []string
	var repo, displayName string
	if m, ok := doc["model"].(map[string]any); ok {
		paths = collectNonEmpty(mapStringField(m, "local_path"), mapStringField(m, "path"))
		repo = mapStringField(m, "repo")
		displayName = mapStringField(m, "display_name")
	}
	return paths, repo, displayName, valueHasSecurityOverride(doc, 0)
}

func extractModelConfigFromRunDir(runDir string) ([]string, []string, string) {
	dir := strings.TrimSpace(runDir)
	if dir == "" {
		return nil, nil, ""
	}
	var paths, repos []string
	var displayName string
	for _, raw := range [][]byte{readInputsDoc(dir, "config"), readOptionalRunJSON(filepath.Join(dir, "config.json"))} {
		p, r, d := extractModelConfigFromJSON(raw)
		paths = appendUniqueNonEmpty(paths, p...)
		repos = appendUniqueNonEmpty(repos, r)
		displayName = cmp.Or(displayName, d)
	}
	for _, name := range []string{"candidate.toml", "config.toml"} {
		p, r, d, _ := extractModelConfigAndOverrideFromTOML(filepath.Join(dir, name))
		paths = appendUniqueNonEmpty(paths, p...)
		repos = appendUniqueNonEmpty(repos, r)
		displayName = cmp.Or(displayName, d)
	}
	return paths, repos, displayName
}

func buildSubmissionSecurityProvenance(runDir, configSnapshotJSON string, extraModelPaths []string, modelRepo, modelDisplayName string) *submissionSecurityProvenance {
	dir := strings.TrimSpace(runDir)
	paths := appendUniqueNonEmpty(nil, extraModelPaths...)
	repos := appendUniqueNonEmpty(nil, modelRepo)
	display := strings.TrimSpace(modelDisplayName)
	if strings.TrimSpace(configSnapshotJSON) != "" {
		p, r, d := extractModelConfigFromJSON([]byte(configSnapshotJSON))
		paths = appendUniqueNonEmpty(paths, p...)
		repos = appendUniqueNonEmpty(repos, r)
		display = cmp.Or(display, d)
	}
	if dir != "" {
		p, r, d := extractModelConfigFromRunDir(dir)
		paths = appendUniqueNonEmpty(paths, p...)
		repos = appendUniqueNonEmpty(repos, r...)
		display = cmp.Or(display, d)
	}
	if dir == "" && len(paths) == 0 && len(repos) == 0 && display == "" {
		return nil
	}
	return &submissionSecurityProvenance{
		runDir:           dir,
		modelPaths:       paths,
		modelRepos:       repos,
		modelDisplayName: display,
	}
}

func applySealedStoreOverrides(sub *SubmissionPayload, rec *store.RunRecord, preloaded *StudioRunInput) {
	if preloaded != nil {
		sub.SecurityOverride = sub.SecurityOverride || preloaded.SecurityOverride
		sub.LaunchConfig = applyMemoryOverrideToLaunchConfig(sub.LaunchConfig, preloaded.MemoryOverride)
	}
	if rec == nil {
		return
	}
	cfgPaths, cfgRepo, cfgDisplay := extractModelConfigFromJSON([]byte(rec.ConfigSnapshotJSON))
	extraPaths := appendUniqueNonEmpty(cfgPaths, rec.ModelPath)
	if detectRunSecurityOverrideWithPaths("", rec.ConfigSnapshotJSON, extraPaths...) {
		sub.SecurityOverride = true
	}
	if rec.MemoryOverride || detectRunMemoryOverride("", rec.ConfigSnapshotJSON) {
		sub.LaunchConfig = applyMemoryOverrideToLaunchConfig(sub.LaunchConfig, true)
	}
	if sub.securityProvenance == nil {
		sub.securityProvenance = buildSubmissionSecurityProvenance("", rec.ConfigSnapshotJSON, extraPaths, cfgRepo, cmp.Or(cfgDisplay, rec.ModelName))
		return
	}
	sub.securityProvenance.modelPaths = appendUniqueNonEmpty(sub.securityProvenance.modelPaths, extraPaths...)
	sub.securityProvenance.modelRepos = appendUniqueNonEmpty(sub.securityProvenance.modelRepos, cfgRepo)
	sub.securityProvenance.modelDisplayName = cmp.Or(sub.securityProvenance.modelDisplayName, cfgDisplay, strings.TrimSpace(rec.ModelName))
}

func detectRunSecurityOverride(runDir, configSnapshotJSON string) bool {
	return detectRunSecurityOverrideWithPaths(runDir, configSnapshotJSON)
}

func detectRunSecurityOverrideWithPaths(runDir, configSnapshotJSON string, extraModelPaths ...string) bool {
	if strings.TrimSpace(configSnapshotJSON) != "" {
		rawSnap := []byte(configSnapshotJSON)
		if detectSecurityOverrideFromJSON(rawSnap) {
			return true
		}
		paths, _, _ := extractModelConfigFromJSON(rawSnap)
		for _, mp := range paths {
			if sourceJSONHasSecurityOverride(mp) {
				return true
			}
		}
	}
	for _, mp := range extraModelPaths {
		if sourceJSONHasSecurityOverride(mp) {
			return true
		}
	}
	dir := strings.TrimSpace(runDir)
	if dir == "" {
		return false
	}
	for _, name := range []string{"manifest.json", "preparation.json", "candidate.json", "config.json"} {
		raw := readOptionalRunJSON(filepath.Join(dir, name))
		if detectSecurityOverrideFromJSON(raw) {
			return true
		}
		if name == "config.json" && len(raw) > 0 {
			paths, _, _ := extractModelConfigFromJSON(raw)
			for _, mp := range paths {
				if sourceJSONHasSecurityOverride(mp) {
					return true
				}
			}
		}
	}
	if rawInputs := readOptionalRunJSON(filepath.Join(dir, "inputs.json")); len(rawInputs) > 0 {
		if detectSecurityOverrideFromJSON(rawInputs) {
			return true
		}
		if rawCfg := extractInputsDocFromBytes(rawInputs, "config"); len(rawCfg) > 0 {
			if detectSecurityOverrideFromJSON(rawCfg) {
				return true
			}
			paths, _, _ := extractModelConfigFromJSON(rawCfg)
			for _, mp := range paths {
				if sourceJSONHasSecurityOverride(mp) {
					return true
				}
			}
		}
	}
	for _, name := range []string{"candidate.toml", "config.toml"} {
		paths, _, _, tomlSec := extractModelConfigAndOverrideFromTOML(filepath.Join(dir, name))
		if tomlSec {
			return true
		}
		for _, mp := range paths {
			if sourceJSONHasSecurityOverride(mp) {
				return true
			}
		}
	}
	return false
}

func sourceJSONHasSecurityOverride(modelPath string) bool {
	trimmed := strings.TrimSpace(modelPath)
	if trimmed == "" {
		return false
	}
	dir := trimmed
	if info, err := os.Stat(trimmed); err == nil && !info.IsDir() {
		dir = filepath.Dir(trimmed)
	}
	return detectSecurityOverrideFromJSON(readOptionalRunJSON(filepath.Join(dir, "source.json")))
}

func validateSubmissionSecurity(payload SubmissionPayload, runDir string) error {
	effectiveDir := cmp.Or(strings.TrimSpace(runDir), payload.provenanceRunDir())
	scanOverride := effectiveDir != "" || len(payload.provenanceModelPaths()) > 0
	return validateSubmissionSecurityCore(payload, effectiveDir, scanOverride)
}

func validateProjectedSubmissionSecurity(payload SubmissionPayload, runDir string) error {
	effectiveDir := cmp.Or(strings.TrimSpace(runDir), payload.provenanceRunDir())
	return validateSubmissionSecurityCore(payload, effectiveDir, false)
}

func repoSourceIdentity(repo, displayName string) modelguard.SourceIdentity {
	r := strings.TrimSpace(repo)
	d := strings.TrimSpace(displayName)
	id := modelguard.SourceIdentity{
		Repo:      r,
		ModelName: cmp.Or(r, d),
	}
	if strings.Contains(r, "://") {
		id.SourceURL = r
		id.Repo = extractRepoCandidate(r)
	}
	return id
}

func validateSubmissionSecurityCore(payload SubmissionPayload, runDir string, scanRunDirOverride bool) error {
	modelPaths := appendUniqueNonEmpty(nil, payload.provenanceModelPaths()...)
	var dirRepos []string
	var dirDisplay string
	if strings.TrimSpace(runDir) != "" {
		dirPaths, r, d := extractModelConfigFromRunDir(runDir)
		modelPaths = appendUniqueNonEmpty(modelPaths, dirPaths...)
		dirRepos, dirDisplay = r, d
	}
	if payload.SecurityOverride || (scanRunDirOverride && detectRunSecurityOverrideWithPaths(runDir, "", modelPaths...)) {
		return errors.New(ErrorCodeSecurityOverrideNotAllowed)
	}
	pol := modelguard.ActivePolicy()
	identities := []modelguard.SourceIdentity{
		{
			Repo:      extractRepoCandidate(payload.ModelSourceRef),
			Publisher: strings.TrimSpace(payload.ModelPublisher),
			SourceURL: strings.TrimSpace(payload.ModelSourceRef),
			ModelName: cmp.Or(strings.TrimSpace(payload.ModelSourceRef), strings.TrimSpace(payload.ArtifactID), strings.TrimSpace(payload.ModelTitle)),
		},
	}
	if strings.TrimSpace(payload.ArtifactID) != "" {
		identities = append(identities, modelguard.SourceIdentity{
			Publisher: strings.TrimSpace(payload.ModelPublisher),
			ModelName: strings.TrimSpace(payload.ArtifactID),
		})
	}
	if strings.TrimSpace(payload.ModelTitle) != "" {
		identities = append(identities, modelguard.SourceIdentity{
			Publisher: strings.TrimSpace(payload.ModelPublisher),
			ModelName: strings.TrimSpace(payload.ModelTitle),
		})
	}
	provDisplay := payload.provenanceModelDisplayName()
	provRepos := payload.provenanceModelRepos()
	for _, r := range provRepos {
		identities = append(identities, repoSourceIdentity(r, provDisplay))
	}
	if len(provRepos) == 0 && provDisplay != "" {
		identities = append(identities, repoSourceIdentity("", provDisplay))
	}
	for _, r := range dirRepos {
		identities = append(identities, repoSourceIdentity(r, dirDisplay))
	}
	if len(dirRepos) == 0 && dirDisplay != "" {
		identities = append(identities, repoSourceIdentity("", dirDisplay))
	}
	for _, mp := range modelPaths {
		identities = append(identities, modelguard.ReadSourceIdentityFromDir(mp))
	}
	for _, id := range identities {
		for _, f := range modelguard.MatchAdvisory(id, pol) {
			if f.Severity == modelguard.VerdictBlock {
				return fmt.Errorf("%s: blocked by security advisory %s (%s)", modelguard.ErrorCodeBlocked, f.AdvisoryID, f.Message)
			}
		}
	}
	return nil
}

func extractRepoCandidate(raw string) string {
	_, repo, _ := modelguard.ExtractRepoAndPublisher(raw)
	return repo
}
