package catalog

import "path/filepath"

func extractEvidenceLaunchConfigWithOverride(
	engineName string, explicitRaw any, engineDoc map[string]any, ctxSize *int64, memoryOverride bool, runDir string, baseDirs ...string,
) *EvidenceLaunchConfig {
	dirs := make([]string, 0, len(baseDirs)+1)
	if runDir != "" {
		dirs = append(dirs, runDir)
	}
	dirs = append(dirs, baseDirs...)
	lc := extractEvidenceLaunchConfig(engineName, explicitRaw, engineDoc, ctxSize, dirs...)
	if !memoryOverride && runDir != "" {
		if manifest := readJSONObjectFile(filepath.Join(runDir, "manifest.json")); asBool(manifest["memory_override"]) {
			memoryOverride = true
		}
	}
	if !memoryOverride {
		return lc
	}
	if lc == nil {
		return &EvidenceLaunchConfig{MemoryOverride: true}
	}
	lc.MemoryOverride = true
	return lc
}
