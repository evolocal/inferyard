package catalog

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// DetectLocalHardware probes local RAM, disk, and GPU for catalog fit evaluation.
func DetectLocalHardware(diskPath string) HardwareProfile {
	path := strings.TrimSpace(diskPath)
	if path == "" {
		if cwd, err := os.Getwd(); err == nil && cwd != "" {
			path = cwd
		} else {
			path = "."
		}
	}
	return detectLocalHardwarePlatform(path)
}

func probeNVIDIAGPU() (int64, string, bool) {
	query := func(fields string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu="+fields, "--format=csv,noheader,nounits").Output()
		return string(out), err
	}
	out, err := query("name,memory.total,compute_cap")
	hasCap := err == nil
	if err != nil {
		if out, err = query("name,memory.total"); err != nil {
			return 0, "", false
		}
	}
	var bestVRAM int64
	var bestName string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		parts := strings.Split(line, ",")
		if len(parts) < 2 {
			continue
		}
		mib, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err != nil || mib <= 0 {
			continue
		}
		if hasCap && len(parts) >= 3 && strings.TrimSpace(parts[2]) != "" &&
			!isEligibleNVIDIA(map[string]any{"compute_capability": strings.TrimSpace(parts[2])}) {
			continue
		}
		if b := int64(mib * 1024 * 1024); b > bestVRAM {
			bestVRAM, bestName = b, strings.TrimSpace(parts[0])
		}
	}
	if bestVRAM <= 0 {
		return 0, "", false
	}
	if bestName == "" {
		bestName = "NVIDIA GPU"
	}
	return bestVRAM, bestName, true
}
