package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"

	"inferyard/studio/internal/core"
)

const (
	// 7680 MiB (7.5 GiB) avoids false low-VRAM trips on nominal 8 GiB NVIDIA cards
	// whose driver reports slightly under 8192 MiB (e.g. RTX 4060 Laptop at 8188 MiB).
	defaultMinHeavyVRAMMiB       = int64(7680)
	defaultWindowsIsolatedPrefix = `%TEMP%\inferyard-e2e\`
	bytesPerMiB                  = int64(1024 * 1024)
)

type remoteGPUProfile struct {
	HasNvidiaGPU      bool   `json:"has_nvidia_gpu"`
	NvidiaDeviceCount int    `json:"nvidia_device_count"`
	NvidiaGPUName     string `json:"nvidia_gpu_name,omitempty"`
	ComputeCapability string `json:"compute_capability,omitempty"`
	TotalVRAMBytes    int64  `json:"total_vram_bytes"`
	TotalVRAMMiB      int64  `json:"gpu_vram_mib"`
	MaxDeviceVRAMMiB  int64  `json:"max_device_vram_mib,omitempty"`
}

type engineInstallDecision struct {
	Install                bool
	SkippedLowVRAM         bool
	SkippedNoNvidiaGPU     bool
	SkippedUnsupportedArch bool
	Reason                 string
	OutName                string
}

func parseMinHeavyVRAMMiB(envName string, fallback int64) int64 {
	raw := strings.TrimSpace(os.Getenv(envName))
	if raw == "" {
		return fallback
	}
	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || parsed < 0 {
		return fallback
	}
	return parsed
}

func parseDeviceGPUProfile(raw json.RawMessage) remoteGPUProfile {
	if len(raw) == 0 {
		return remoteGPUProfile{}
	}
	var parsed struct {
		Hardware struct {
			GPU struct {
				Devices []struct {
					Vendor            string `json:"vendor"`
					Name              string `json:"name"`
					ComputeCapability string `json:"compute_capability"`
					MemoryTotalBytes  *int64 `json:"memory_total_bytes"`
					VRAMBytes         *int64 `json:"vram_bytes"`
				} `json:"devices"`
			} `json:"gpu"`
		} `json:"hardware"`
		StarterRecommendation struct {
			GPU *struct {
				Vendor            string `json:"vendor"`
				Name              string `json:"name"`
				ComputeCapability string `json:"compute_capability"`
				VRAMBytes         *int64 `json:"vram_bytes"`
			} `json:"gpu"`
		} `json:"starter_recommendation"`
	}
	if json.Unmarshal(raw, &parsed) != nil {
		return remoteGPUProfile{}
	}
	var profile remoteGPUProfile
	var maxDevBytes int64
	for _, dev := range parsed.Hardware.GPU.Devices {
		if !strings.EqualFold(strings.TrimSpace(dev.Vendor), "nvidia") {
			continue
		}
		profile.HasNvidiaGPU = true
		profile.NvidiaDeviceCount++
		var devBytes int64
		if dev.MemoryTotalBytes != nil && *dev.MemoryTotalBytes > 0 {
			devBytes = *dev.MemoryTotalBytes
		} else if dev.VRAMBytes != nil && *dev.VRAMBytes > 0 {
			devBytes = *dev.VRAMBytes
		}
		profile.TotalVRAMBytes += devBytes
		if devBytes > maxDevBytes || profile.NvidiaGPUName == "" {
			if devBytes > maxDevBytes {
				maxDevBytes = devBytes
			}
			if name := strings.TrimSpace(dev.Name); name != "" {
				profile.NvidiaGPUName = name
			}
			if cc := strings.TrimSpace(dev.ComputeCapability); cc != "" {
				profile.ComputeCapability = cc
			}
		}
	}
	if sg := parsed.StarterRecommendation.GPU; sg != nil && strings.EqualFold(strings.TrimSpace(sg.Vendor), "nvidia") {
		profile.HasNvidiaGPU = true
		if profile.NvidiaDeviceCount == 0 {
			profile.NvidiaDeviceCount = 1
		}
		if profile.NvidiaGPUName == "" {
			profile.NvidiaGPUName = strings.TrimSpace(sg.Name)
		}
		if profile.ComputeCapability == "" {
			profile.ComputeCapability = strings.TrimSpace(sg.ComputeCapability)
		}
		if profile.TotalVRAMBytes == 0 && sg.VRAMBytes != nil && *sg.VRAMBytes > 0 {
			profile.TotalVRAMBytes = *sg.VRAMBytes
			maxDevBytes = *sg.VRAMBytes
		}
	}
	if profile.TotalVRAMBytes > 0 {
		profile.TotalVRAMMiB = profile.TotalVRAMBytes / bytesPerMiB
	}
	if maxDevBytes > 0 {
		profile.MaxDeviceVRAMMiB = maxDevBytes / bytesPerMiB
	}
	return profile
}

func isLowVRAMGPU(gpu remoteGPUProfile, minHeavyVRAMMiB int64) bool {
	return gpu.HasNvidiaGPU && minHeavyVRAMMiB > 0 && gpu.TotalVRAMMiB > 0 && gpu.TotalVRAMMiB < minHeavyVRAMMiB
}

func isHeavyVRAMEngineBuild(familyID string, build core.EnginePlatformBuild, platform string) bool {
	fam := strings.ToLower(strings.TrimSpace(familyID))
	variant := strings.ToLower(build.Variant + " " + build.Profile)
	if fam == "vllm" && (build.CanManagedVenvInstallOn(platform) || strings.Contains(variant, "cuda")) {
		return true
	}
	return fam == "ninfer"
}

func matchNinferBuildID(gpu remoteGPUProfile) string {
	if !gpu.HasNvidiaGPU {
		return ""
	}
	cc := strings.TrimSpace(gpu.ComputeCapability)
	name := strings.ToLower(strings.TrimSpace(gpu.NvidiaGPUName))
	switch {
	case strings.HasPrefix(cc, "12.") || strings.Contains(name, "rtx 50"):
		return "engine-ninfer-win-cuda-rtx50-x64"
	case cc == "8.9" || strings.Contains(name, "rtx 40") || strings.Contains(name, "l40") || strings.Contains(name, " l4"):
		return "engine-ninfer-win-cuda-rtx40-x64"
	case cc == "8.6" || cc == "8.0" || strings.Contains(name, "rtx 30") || strings.Contains(name, "a10"):
		return "engine-ninfer-win-cuda-rtx30-x64"
	case cc == "7.5" || strings.Contains(name, "rtx 20") || strings.Contains(name, "gtx 16") || strings.Contains(name, "t4"):
		return "engine-ninfer-win-cuda-rtx20-x64"
	default:
		return ""
	}
}

func engineInstallOutName(familyID, releaseID string, build core.EnginePlatformBuild, platform string) string {
	if familyID != "llama-cpp" {
		return ""
	}
	variant := strings.ToLower(build.Variant + " " + build.Profile)
	if strings.Contains(variant, "cuda") {
		return familyID + "-" + releaseID + "-cuda"
	}
	if platform == "linux/amd64" || platform == "windows/amd64" {
		return familyID + "-" + releaseID + "-cpu"
	}
	return ""
}

func decideRemoteEngineInstall(familyID, releaseID string, build core.EnginePlatformBuild, platform string, gpu remoteGPUProfile, minHeavyVRAMMiB int64) engineInstallDecision {
	outName := engineInstallOutName(familyID, releaseID, build, platform)
	isCUDA := strings.Contains(strings.ToLower(build.Variant+" "+build.Profile), "cuda")
	if platform == "windows/amd64" {
		if (familyID == "llama-cpp" && isCUDA) || familyID == "ninfer" {
			if !gpu.HasNvidiaGPU {
				return engineInstallDecision{SkippedNoNvidiaGPU: true, Reason: "no_nvidia_gpu", OutName: outName}
			}
		}
		if familyID == "ninfer" {
			if isLowVRAMGPU(gpu, minHeavyVRAMMiB) {
				return engineInstallDecision{
					SkippedLowVRAM: true,
					Reason:         fmt.Sprintf("gpu_vram_mib=%d < min_heavy_vram_mib=%d", gpu.TotalVRAMMiB, minHeavyVRAMMiB),
					OutName:        outName,
				}
			}
			wantID := matchNinferBuildID(gpu)
			if wantID == "" {
				return engineInstallDecision{SkippedUnsupportedArch: true, Reason: "gpu_arch_not_supported_by_ninfer", OutName: outName}
			}
			if build.ID != wantID {
				return engineInstallDecision{
					SkippedUnsupportedArch: true,
					Reason:                 fmt.Sprintf("build %s does not match GPU target %s", build.ID, wantID),
					OutName:                outName,
				}
			}
		}
	}
	if isHeavyVRAMEngineBuild(familyID, build, platform) && isLowVRAMGPU(gpu, minHeavyVRAMMiB) {
		return engineInstallDecision{
			SkippedLowVRAM: true,
			Reason:         fmt.Sprintf("gpu_vram_mib=%d < min_heavy_vram_mib=%d", gpu.TotalVRAMMiB, minHeavyVRAMMiB),
			OutName:        outName,
		}
	}
	return engineInstallDecision{Install: true, OutName: outName}
}

func isLlamaCPUEngine(eng core.EngineAsset) bool {
	if eng.Family != "llama-cpp" {
		return false
	}
	dist := strings.ToLower(strings.TrimSpace(eng.Distribution))
	return strings.HasSuffix(dist, "-cpu") || (dist == "" && strings.EqualFold(strings.TrimSpace(eng.Backend), "cpu"))
}

func isLlamaCUDAEngine(eng core.EngineAsset) bool {
	if eng.Family != "llama-cpp" {
		return false
	}
	dist := strings.ToLower(strings.TrimSpace(eng.Distribution))
	return strings.HasSuffix(dist, "-cuda") || strings.EqualFold(strings.TrimSpace(eng.Backend), "cuda")
}

func selectLifecycleLlamaEngine(engines []core.EngineAsset, hasNvidiaGPU bool) (string, *int, bool) {
	if hasNvidiaGPU {
		for _, eng := range engines {
			if isLlamaCUDAEngine(eng) {
				ngl := 999
				return eng.Name, &ngl, true
			}
		}
		return "", nil, false
	}
	for _, eng := range engines {
		if isLlamaCPUEngine(eng) {
			return eng.Name, nil, false
		}
	}
	return "", nil, false
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func normalizeWindowsDrivePath(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsRune(s, 0) {
		return "", false
	}
	s = strings.ReplaceAll(s, `\`, "/")
	if len(s) < 3 || !isASCIIAlpha(s[0]) || s[1] != ':' || s[2] != '/' {
		return "", false
	}
	for _, seg := range strings.Split(s[2:], "/") {
		if seg == ".." {
			return "", false
		}
	}
	cleaned := path.Clean(s[2:])
	return strings.ToLower(s[:2]) + strings.ToLower(cleaned), true
}

func isForbiddenWindowsHostPath(normLower string) bool {
	if len(normLower) < 3 || normLower[1] != ':' {
		return true
	}
	segs := strings.Split(strings.Trim(normLower[2:], "/"), "/")
	for i, seg := range segs {
		if seg == ".inferyard" {
			return true
		}
		if seg == "appdata" && i+2 < len(segs) && (segs[i+1] == "local" || segs[i+1] == "roaming") && segs[i+2] == "inferyard" {
			return true
		}
	}
	return false
}

func hasPathSegmentChain(rest, chain string) bool {
	if rest == "" || chain == "" {
		return false
	}
	needle := "/" + strings.Trim(chain, "/")
	return strings.HasSuffix(rest, needle) || strings.Contains(rest, needle+"/")
}

func isWindowsIsolatedPath(rawPath, rawPrefix string) bool {
	normPath, ok := normalizeWindowsDrivePath(rawPath)
	if !ok || isForbiddenWindowsHostPath(normPath) {
		return false
	}
	prefix := strings.TrimSpace(rawPrefix)
	if prefix == "" {
		prefix = defaultWindowsIsolatedPrefix
	}
	slashPrefix := strings.ReplaceAll(prefix, `\`, "/")
	lowerPrefix := strings.ToLower(slashPrefix)
	for _, envPrefix := range []string{"%temp%/", "%tmp%/"} {
		if strings.HasPrefix(lowerPrefix, envPrefix) {
			rel := strings.Trim(path.Clean("/"+lowerPrefix[len(envPrefix):]), "/")
			if rel == "" || rel == "." || strings.Contains(lowerPrefix, "..") {
				return false
			}
			rest := normPath[2:]
			return hasPathSegmentChain(rest, "temp/"+rel) || hasPathSegmentChain(rest, "tmp/"+rel)
		}
	}
	if normPrefix, ok := normalizeWindowsDrivePath(prefix); ok {
		if isForbiddenWindowsHostPath(normPrefix) {
			return false
		}
		return normPath == normPrefix || strings.HasPrefix(normPath, normPrefix+"/")
	}
	if strings.Contains(lowerPrefix, ":") || strings.Contains(lowerPrefix, "..") || strings.Contains(lowerPrefix, "%") {
		return false
	}
	marker := strings.Trim(path.Clean("/"+lowerPrefix), "/")
	if marker == "" || marker == "." || marker == ".inferyard" || marker == "inferyard" {
		return false
	}
	return hasPathSegmentChain(normPath[2:], marker)
}

func windowsPathBase(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), `/\`)
	if idx := strings.LastIndexAny(trimmed, `/\`); idx >= 0 {
		return trimmed[idx+1:]
	}
	return trimmed
}

func windowsPathDir(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), `/\`)
	if idx := strings.LastIndexAny(trimmed, `/\`); idx > 0 {
		parent := trimmed[:idx]
		if len(parent) == 2 && isASCIIAlpha(parent[0]) && parent[1] == ':' {
			return parent + `\`
		}
		return parent
	}
	return ""
}

func windowsPathJoin(base string, elems ...string) string {
	cur := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(base), "/", `\`), `\`)
	for _, elem := range elems {
		part := strings.Trim(strings.ReplaceAll(strings.TrimSpace(elem), "/", `\`), `\`)
		if part == "" {
			continue
		}
		if cur == "" {
			cur = part
		} else {
			cur += `\` + part
		}
	}
	return cur
}

func windowsPathWithin(candidate, root string) bool {
	nc, okC := normalizeWindowsDrivePath(candidate)
	nr, okR := normalizeWindowsDrivePath(root)
	if !okC || !okR {
		return false
	}
	return nc == nr || strings.HasPrefix(nc, nr+"/")
}
