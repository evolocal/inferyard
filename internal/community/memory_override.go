package community

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

func derefStr(p *string) string {
	if p != nil {
		return *p
	}
	return ""
}

func nonNegInt64Ptr(p *int64) *int64 {
	if p == nil || *p < 0 {
		return nil
	}
	v := *p
	return &v
}

func detectMemoryOverrideFromJSON(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false
	}
	return mapHasMemoryOverride(doc)
}

func mapHasMemoryOverride(doc map[string]any) bool {
	if len(doc) == 0 {
		return false
	}
	if b, ok := doc["memory_override"].(bool); ok && b {
		return true
	}
	for _, key := range []string{"model", "config", "candidate", "launch_config"} {
		if sub, ok := doc[key].(map[string]any); ok && mapHasMemoryOverride(sub) {
			return true
		}
	}
	if docs, ok := doc["documents"].(map[string]any); ok {
		if cfgDoc, ok := docs["config"].(map[string]any); ok {
			if payload, ok := cfgDoc["payload"].(map[string]any); ok && mapHasMemoryOverride(payload) {
				return true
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
	for _, name := range []string{"manifest.json", "config.json"} {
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
