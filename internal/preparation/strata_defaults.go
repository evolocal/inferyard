package preparation

import "path/filepath"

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
