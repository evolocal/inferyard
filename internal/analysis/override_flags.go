package analysis

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

func valueHasSecurityOverrideFlag(raw any, depth int) bool {
	if depth > 5 || raw == nil {
		return false
	}
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			if valueHasSecurityOverrideFlag(item, depth+1) {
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
				if valueHasSecurityOverrideFlag(child, depth+1) {
					return true
				}
			}
		}
	}
	return false
}

func valueHasMemoryOverrideFlag(raw any, depth int) bool {
	if depth > 5 || raw == nil {
		return false
	}
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			if valueHasMemoryOverrideFlag(item, depth+1) {
				return true
			}
		}
	case map[string]any:
		if b, ok := v["memory_override"].(bool); ok && b {
			return true
		}
		for _, child := range v {
			switch child.(type) {
			case map[string]any, []any:
				if valueHasMemoryOverrideFlag(child, depth+1) {
					return true
				}
			}
		}
	}
	return false
}

func jsonBytesHasOverrideFlag(raw []byte, check func(any, int) bool) bool {
	if len(raw) == 0 {
		return false
	}
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	return check(doc, 0)
}

func extractInputsConfigBytes(raw []byte) json.RawMessage {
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
	entry := top["config"]
	var wrapper struct{ Payload json.RawMessage }
	if len(entry) > 0 && json.Unmarshal(entry, &wrapper) == nil && len(wrapper.Payload) > 0 && string(wrapper.Payload) != "null" {
		return wrapper.Payload
	}
	return entry
}

func extractModelPathsFromConfigBytes(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	var cfg struct {
		Model struct {
			LocalPath string `json:"local_path"`
			Path      string `json:"path"`
		} `json:"model"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return nil
	}
	var out []string
	for _, p := range []string{cfg.Model.LocalPath, cfg.Model.Path} {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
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
	raw, err := os.ReadFile(filepath.Join(dir, "source.json"))
	if err != nil {
		return false
	}
	return jsonBytesHasOverrideFlag(raw, valueHasSecurityOverrideFlag)
}

func detectRunDirOverrides(canonDir string, extraModelPaths ...string) (secOverride, memOverride bool) {
	for _, mp := range extraModelPaths {
		if sourceJSONHasSecurityOverride(mp) {
			secOverride = true
			break
		}
	}
	dir := strings.TrimSpace(canonDir)
	if dir == "" {
		return secOverride, memOverride
	}
	checkBytes := func(raw []byte) {
		if !secOverride && jsonBytesHasOverrideFlag(raw, valueHasSecurityOverrideFlag) {
			secOverride = true
		}
		if !memOverride && jsonBytesHasOverrideFlag(raw, valueHasMemoryOverrideFlag) {
			memOverride = true
		}
	}
	checkModelPaths := func(raw []byte) {
		if secOverride {
			return
		}
		for _, mp := range extractModelPathsFromConfigBytes(raw) {
			if sourceJSONHasSecurityOverride(mp) {
				secOverride = true
				return
			}
		}
	}
	for _, name := range []string{"manifest.json", "preparation.json", "candidate.json", "config.json"} {
		if raw, err := os.ReadFile(filepath.Join(dir, name)); err == nil && len(raw) > 0 {
			checkBytes(raw)
			if name == "config.json" {
				checkModelPaths(raw)
			}
		}
	}
	if rawInputs, err := os.ReadFile(filepath.Join(dir, "inputs.json")); err == nil && len(rawInputs) > 0 {
		checkBytes(rawInputs)
		if rawCfg := extractInputsConfigBytes(rawInputs); len(rawCfg) > 0 {
			checkBytes(rawCfg)
			checkModelPaths(rawCfg)
		}
	}
	return secOverride, memOverride
}

func detectTrialOverrides(td *TrialData, canonDir string) (secOverride, memOverride bool) {
	if td != nil {
		secOverride = valueHasSecurityOverrideFlag(td.Manifest, 0) || valueHasSecurityOverrideFlag(td.Config, 0)
		memOverride = valueHasMemoryOverrideFlag(td.Manifest, 0) || valueHasMemoryOverrideFlag(td.Config, 0)
		model := asMap(td.Config["model"])
		dirSec, dirMem := detectRunDirOverrides(canonDir, asString(model["local_path"]), asString(model["path"]))
		return secOverride || dirSec, memOverride || dirMem
	}
	return detectRunDirOverrides(canonDir)
}
