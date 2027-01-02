package community

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

func detectMemoryOverrideFromJSON(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false
	}
	return valueHasMemoryOverride(doc, 0)
}

func valueHasMemoryOverride(raw any, depth int) bool {
	if depth > 5 || raw == nil {
		return false
	}
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			if valueHasMemoryOverride(item, depth+1) {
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
				if valueHasMemoryOverride(child, depth+1) {
					return true
				}
			}
		}
	}
	return false
}

func detectRunMemoryOverride(runDir, configSnapshotJSON string) bool {
	if strings.TrimSpace(configSnapshotJSON) != "" && detectMemoryOverrideFromJSON([]byte(configSnapshotJSON)) {
		return true
	}
	dir := strings.TrimSpace(runDir)
	if dir == "" {
		return false
	}
	for _, name := range []string{"manifest.json", "preparation.json", "candidate.json", "config.json"} {
		if raw := readOptionalRunJSON(filepath.Join(dir, name)); detectMemoryOverrideFromJSON(raw) {
			return true
		}
	}
	if rawInputs := readOptionalRunJSON(filepath.Join(dir, "inputs.json")); len(rawInputs) > 0 {
		if detectMemoryOverrideFromJSON(rawInputs) {
			return true
		}
		if rawCfg := extractInputsDocFromBytes(rawInputs, "config"); len(rawCfg) > 0 && detectMemoryOverrideFromJSON(rawCfg) {
			return true
		}
	}
	return false
}

func applyMemoryOverrideToLaunchConfig(cfg *LaunchConfig, override bool) *LaunchConfig {
	if !override {
		return cfg
	}
	if cfg == nil {
		return &LaunchConfig{MemoryOverride: true}
	}
	cp := *cfg
	cp.MemoryOverride = true
	return &cp
}
