package community

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"inferyard/internal/fileio"
	"inferyard/internal/toml"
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
	case []map[string]any:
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
			case map[string]any, []any, []map[string]any:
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
	for _, name := range []string{"candidate.toml", "config.toml"} {
		p := filepath.Join(dir, name)
		if !fileio.IsRegularFile(p) {
			continue
		}
		var doc map[string]any
		if _, err := toml.DecodeFile(p, &doc); err == nil && valueHasMemoryOverride(doc, 0) {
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
