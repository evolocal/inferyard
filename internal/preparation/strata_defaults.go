package preparation

import (
	"path/filepath"
	"strings"

	"inferyard/internal/fileio"
)

func installationRuntimeRoots(installation map[string]any) []string {
	rawRoots, _ := stringSliceFromAny(installation["runtime_roots"])
	var runtimeRoots []string
	for _, raw := range rawRoots {
		if res := resolveStrictOrEmpty(raw); strings.TrimSpace(raw) != "" && !fileio.IsLinkedPath(raw) && res != "" {
			runtimeRoots = append(runtimeRoots, res)
		}
	}
	return runtimeRoots
}

func findStrataVisionBinary(targetExe, system string, runtimeRoots []string) string {
	vexeName := "strata-vision" + map[bool]string{true: ".exe"}[system == "Windows"]
	exeDir, _ := splitRawParentBase(targetExe)
	cands := []string{filepath.Join(exeDir, vexeName)}
	for _, r := range runtimeRoots {
		cands = append(cands, filepath.Join(r, vexeName), filepath.Join(r, "bin", vexeName))
	}
	for _, cand := range cands {
		parent, _ := splitRawParentBase(cand)
		if res := resolveStrictOrEmpty(cand); !fileio.IsLinkedPath(parent) && isUsableBinary(cand, system) && res != "" && inRoots(res, runtimeRoots) {
			return res
		}
	}
	return ""
}

func buildDirectStrataQwen4Config(termDir, packDir, trunkPath, plePath, prepDir string, port int, standalone bool) map[string]any {
	cfg := map[string]any{
		"exe":  "component:strata-q4-lite",
		"arch": "qwen4exp_q4_lite",
		"args": []string{
			"--pack", packDir, "--native", trunkPath, "--native-dense-gguf", trunkPath,
			"--ple-gguf", plePath, "--expert-profile", filepath.Join(prepDir, "expert-profile-40x256.bin"), "--expert-cache", "auto",
			"--prefill", "4096", "--vram-reserve-mib", "512", "--spec", "2",
		},
		"cwd":      termDir,
		"port":     port,
		"drafting": "off",
	}
	if !standalone {
		cfg["effort"] = "off"
		cfg["thinking"] = "off"
	}
	return cfg
}
