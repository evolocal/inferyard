package community

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/logging"
	"inferyard/internal/modelguard"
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
			case map[string]any, []any:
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

func detectRunSecurityOverride(runDir, configSnapshotJSON string) bool {
	if strings.TrimSpace(configSnapshotJSON) != "" && detectSecurityOverrideFromJSON([]byte(configSnapshotJSON)) {
		return true
	}
	dir := strings.TrimSpace(runDir)
	if dir == "" {
		return false
	}
	for _, name := range []string{"manifest.json", "preparation.json", "candidate.json", "config.json"} {
		if raw := readOptionalRunJSON(filepath.Join(dir, name)); detectSecurityOverrideFromJSON(raw) {
			return true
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
			var cfg frozenConfigPayload
			if json.Unmarshal(rawCfg, &cfg) == nil {
				for _, mp := range []string{cfg.Model.LocalPath, cfg.Model.Path} {
					if sourceJSONHasSecurityOverride(mp) {
						return true
					}
				}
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
	return validateSubmissionSecurityCore(payload, runDir, runDir != "")
}

func validateProjectedSubmissionSecurity(payload SubmissionPayload, runDir string) error {
	return validateSubmissionSecurityCore(payload, runDir, false)
}

func validateSubmissionSecurityCore(payload SubmissionPayload, runDir string, scanRunDirOverride bool) error {
	if payload.SecurityOverride || (scanRunDirOverride && detectRunSecurityOverride(runDir, "")) {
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
	if strings.TrimSpace(runDir) != "" {
		if rawCfg := readInputsDoc(runDir, "config"); len(rawCfg) > 0 {
			var cfg frozenConfigPayload
			if json.Unmarshal(rawCfg, &cfg) == nil {
				if cfg.Model.Repo != "" || cfg.Model.DisplayName != "" {
					identities = append(identities, modelguard.SourceIdentity{
						Repo:      strings.TrimSpace(cfg.Model.Repo),
						ModelName: cmp.Or(strings.TrimSpace(cfg.Model.Repo), strings.TrimSpace(cfg.Model.DisplayName)),
					})
				}
				for _, mp := range []string{cfg.Model.LocalPath, cfg.Model.Path} {
					if strings.TrimSpace(mp) != "" {
						identities = append(identities, modelguard.ReadSourceIdentityFromDir(mp))
					}
				}
			}
		}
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

func unmarshalNonEmptyJSON(s string, dst any) {
	if t := strings.TrimSpace(s); t != "" && t != "{}" {
		_ = json.Unmarshal([]byte(t), dst)
	}
}
