package e2e

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/remote"
)

const (
	defaultMinHeavyVRAMMiB       = int64(7680) // 7.5 GiB avoids false low-VRAM trips on nominal 8 GiB cards
	defaultWindowsIsolatedPrefix = `%TEMP%\inferyard-e2e\`
	bytesPerMiB                  = int64(1024 * 1024)
	remoteE2EModelURL            = "https://modelscope.cn/EvoLocal/inferyard-tiny-qwen3-GGUF/blob/41f8005b404b6f630cf8b905bd9eee800aff0dbf/inferyard-tiny-qwen3-q4km.gguf"
	remoteE2EModelFallbackURL    = "https://huggingface.co/evolocal/inferyard-tiny-qwen3-GGUF/blob/00771731a8aecf5918cc079ce861d78cb0856396/inferyard-tiny-qwen3-q4km.gguf"
	remoteE2EModelSHA256         = "4eaee3fc06768749a72d83339f66361c0f903973f4bd4b1afc20b809c522171e"
	remoteE2EModelMatchToken     = "inferyard-tiny-qwen3"
	defaultRemoteMissingVer      = "0.0.99"
	remoteCleanupTimeout         = 30 * time.Second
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
	Install, SkippedLowVRAM, SkippedNoNvidiaGPU, SkippedUnsupportedArch bool
	Reason, OutName                                                     string
}

func parseMinHeavyVRAMMiB(envName string, fallback int64) int64 {
	if parsed, err := strconv.ParseInt(strings.TrimSpace(os.Getenv(envName)), 10, 64); err == nil && parsed >= 0 {
		return parsed
	}
	return fallback
}

func parseDeviceGPUProfile(raw json.RawMessage) remoteGPUProfile {
	type gpuDev struct {
		Vendor, Name      string
		ComputeCapability string `json:"compute_capability"`
		MemoryTotalBytes  *int64 `json:"memory_total_bytes"`
		VRAMBytes         *int64 `json:"vram_bytes"`
	}
	var parsed struct {
		Hardware              struct{ GPU struct{ Devices []gpuDev } }
		StarterRecommendation struct{ GPU *gpuDev } `json:"starter_recommendation"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &parsed) != nil {
		return remoteGPUProfile{}
	}
	var p remoteGPUProfile
	var maxDev int64
	for _, dev := range parsed.Hardware.GPU.Devices {
		if !strings.EqualFold(strings.TrimSpace(dev.Vendor), "nvidia") {
			continue
		}
		p.HasNvidiaGPU, p.NvidiaDeviceCount = true, p.NvidiaDeviceCount+1
		var b int64
		if dev.MemoryTotalBytes != nil && *dev.MemoryTotalBytes > 0 {
			b = *dev.MemoryTotalBytes
		} else if dev.VRAMBytes != nil && *dev.VRAMBytes > 0 {
			b = *dev.VRAMBytes
		}
		p.TotalVRAMBytes += b
		if b > maxDev || p.NvidiaGPUName == "" {
			maxDev = max(maxDev, b)
			if name := strings.TrimSpace(dev.Name); name != "" {
				p.NvidiaGPUName = name
			}
			if cc := strings.TrimSpace(dev.ComputeCapability); cc != "" {
				p.ComputeCapability = cc
			}
		}
	}
	if sg := parsed.StarterRecommendation.GPU; sg != nil && strings.EqualFold(strings.TrimSpace(sg.Vendor), "nvidia") {
		p.HasNvidiaGPU, p.NvidiaDeviceCount = true, max(p.NvidiaDeviceCount, 1)
		if p.NvidiaGPUName == "" {
			p.NvidiaGPUName = strings.TrimSpace(sg.Name)
		}
		if p.ComputeCapability == "" {
			p.ComputeCapability = strings.TrimSpace(sg.ComputeCapability)
		}
		if p.TotalVRAMBytes == 0 && sg.VRAMBytes != nil && *sg.VRAMBytes > 0 {
			p.TotalVRAMBytes, maxDev = *sg.VRAMBytes, *sg.VRAMBytes
		}
	}
	p.TotalVRAMMiB, p.MaxDeviceVRAMMiB = p.TotalVRAMBytes/bytesPerMiB, maxDev/bytesPerMiB
	return p
}

func isLowVRAMGPU(gpu remoteGPUProfile, minHeavyVRAMMiB int64) bool {
	return gpu.HasNvidiaGPU && minHeavyVRAMMiB > 0 && gpu.TotalVRAMMiB > 0 && gpu.TotalVRAMMiB < minHeavyVRAMMiB
}
func isHeavyVRAMEngineBuild(familyID string, build core.EnginePlatformBuild, platform string) bool {
	fam, variant := strings.ToLower(strings.TrimSpace(familyID)), strings.ToLower(build.Variant+" "+build.Profile)
	return fam == "ninfer" || (fam == "vllm" && (build.CanManagedVenvInstallOn(platform) || strings.Contains(variant, "cuda")))
}

func matchNinferBuildID(gpu remoteGPUProfile) string {
	if !gpu.HasNvidiaGPU {
		return ""
	}
	cc, name := strings.TrimSpace(gpu.ComputeCapability), strings.ToLower(strings.TrimSpace(gpu.NvidiaGPUName))
	switch {
	case strings.HasPrefix(cc, "12.") || strings.Contains(name, "rtx 50"):
		return "engine-ninfer-win-cuda-rtx50-x64"
	case cc == "8.9" || strings.Contains(name, "rtx 40") || strings.Contains(name, "l40") || strings.Contains(name, " l4"):
		return "engine-ninfer-win-cuda-rtx40-x64"
	case cc == "8.6" || cc == "8.0" || strings.Contains(name, "rtx 30") || strings.Contains(name, "a10"):
		return "engine-ninfer-win-cuda-rtx30-x64"
	case cc == "7.5" || strings.Contains(name, "rtx 20") || strings.Contains(name, "gtx 16") || strings.Contains(name, "t4"):
		return "engine-ninfer-win-cuda-rtx20-x64"
	}
	return ""
}

func decideRemoteEngineInstall(familyID, releaseID string, build core.EnginePlatformBuild, platform string, gpu remoteGPUProfile, minHeavyVRAMMiB int64) engineInstallDecision {
	isCUDA, outName := strings.Contains(strings.ToLower(build.Variant+" "+build.Profile), "cuda"), ""
	if familyID == "llama-cpp" && isCUDA {
		outName = familyID + "-" + releaseID + "-cuda"
	} else if familyID == "llama-cpp" && (platform == "linux/amd64" || platform == "windows/amd64") {
		outName = familyID + "-" + releaseID + "-cpu"
	}
	if platform == "windows/amd64" && ((familyID == "llama-cpp" && isCUDA) || familyID == "ninfer") && !gpu.HasNvidiaGPU {
		return engineInstallDecision{SkippedNoNvidiaGPU: true, Reason: "no_nvidia_gpu", OutName: outName}
	}
	if isHeavyVRAMEngineBuild(familyID, build, platform) && isLowVRAMGPU(gpu, minHeavyVRAMMiB) {
		return engineInstallDecision{SkippedLowVRAM: true, OutName: outName, Reason: fmt.Sprintf("gpu_vram_mib=%d < min_heavy_vram_mib=%d", gpu.TotalVRAMMiB, minHeavyVRAMMiB)}
	}
	if platform == "windows/amd64" && familyID == "ninfer" {
		if wantID := matchNinferBuildID(gpu); wantID == "" || build.ID != wantID {
			return engineInstallDecision{SkippedUnsupportedArch: true, Reason: fmt.Sprintf("build %s != target %s", build.ID, wantID), OutName: outName}
		}
	}
	return engineInstallDecision{Install: true, OutName: outName}
}

func isLlamaCPUEngine(eng core.EngineAsset) bool {
	dist := strings.ToLower(strings.TrimSpace(eng.Distribution))
	return eng.Family == "llama-cpp" && (strings.HasSuffix(dist, "-cpu") || (dist == "" && strings.EqualFold(strings.TrimSpace(eng.Backend), "cpu")))
}
func isLlamaCUDAEngine(eng core.EngineAsset) bool {
	dist := strings.ToLower(strings.TrimSpace(eng.Distribution))
	return eng.Family == "llama-cpp" && (strings.HasSuffix(dist, "-cuda") || strings.EqualFold(strings.TrimSpace(eng.Backend), "cuda"))
}
func selectLifecycleLlamaEngine(engines []core.EngineAsset, hasNvidiaGPU bool) (string, *int, bool) {
	for _, eng := range engines {
		if hasNvidiaGPU && isLlamaCUDAEngine(eng) {
			ngl := 999
			return eng.Name, &ngl, true
		}
		if !hasNvidiaGPU && isLlamaCPUEngine(eng) {
			return eng.Name, nil, false
		}
	}
	return "", nil, false
}

func isASCIIAlpha(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }

func normalizeWindowsDrivePath(raw string) (string, bool) {
	s := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	if len(s) < 3 || strings.ContainsRune(s, 0) || !isASCIIAlpha(s[0]) || s[1] != ':' || s[2] != '/' || slices.Contains(strings.Split(s[2:], "/"), "..") {
		return "", false
	}
	return strings.ToLower(s[:2]) + strings.ToLower(path.Clean(s[2:])), true
}

func isForbiddenWindowsHostPath(normLower string) bool {
	if len(normLower) < 3 || normLower[1] != ':' {
		return true
	}
	segs := strings.Split(strings.Trim(normLower[2:], "/"), "/")
	for i, seg := range segs {
		if seg == ".inferyard" || (seg == "appdata" && i+2 < len(segs) && (segs[i+1] == "local" || segs[i+1] == "roaming") && segs[i+2] == "inferyard") {
			return true
		}
	}
	return false
}

func hasPathSegmentChain(rest, chain string) bool {
	needle := "/" + strings.Trim(chain, "/")
	return rest != "" && chain != "" && (strings.HasSuffix(rest, needle) || strings.Contains(rest, needle+"/"))
}

func isWindowsIsolatedPath(rawPath, rawPrefix string) bool {
	normPath, ok := normalizeWindowsDrivePath(rawPath)
	if !ok || isForbiddenWindowsHostPath(normPath) {
		return false
	}
	prefix := cmp.Or(strings.TrimSpace(rawPrefix), defaultWindowsIsolatedPrefix)
	lowerPrefix := strings.ToLower(strings.ReplaceAll(prefix, `\`, "/"))
	for _, envPrefix := range []string{"%temp%/", "%tmp%/"} {
		if strings.HasPrefix(lowerPrefix, envPrefix) {
			rel := strings.Trim(path.Clean("/"+lowerPrefix[len(envPrefix):]), "/")
			return rel != "" && rel != "." && !strings.Contains(lowerPrefix, "..") && (hasPathSegmentChain(normPath[2:], "temp/"+rel) || hasPathSegmentChain(normPath[2:], "tmp/"+rel))
		}
	}
	if normPrefix, ok := normalizeWindowsDrivePath(prefix); ok {
		return !isForbiddenWindowsHostPath(normPrefix) && (normPath == normPrefix || strings.HasPrefix(normPath, normPrefix+"/"))
	}
	if strings.ContainsAny(lowerPrefix, ":%") || strings.Contains(lowerPrefix, "..") {
		return false
	}
	marker := strings.Trim(path.Clean("/"+lowerPrefix), "/")
	return marker != "" && marker != "." && marker != ".inferyard" && marker != "inferyard" && hasPathSegmentChain(normPath[2:], marker)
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
		if parent := trimmed[:idx]; len(parent) == 2 && isASCIIAlpha(parent[0]) && parent[1] == ':' {
			return parent + `\`
		} else {
			return parent
		}
	}
	return ""
}
func windowsPathJoin(base string, elems ...string) string {
	parts := []string{}
	for _, s := range append([]string{base}, elems...) {
		if p := strings.Trim(strings.ReplaceAll(strings.TrimSpace(s), "/", `\`), `\`); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, `\`)
}
func windowsPathWithin(candidate, root string) bool {
	nc, okC := normalizeWindowsDrivePath(candidate)
	nr, okR := normalizeWindowsDrivePath(root)
	return okC && okR && (nc == nr || strings.HasPrefix(nc, nr+"/"))
}

type windowsJoinCommands struct {
	StateDirExpr, JoinCommand, ConnectCommand, Instructions string
}

func formatWindowsJoinCommands(code, formattedCode, caSHA256, port string, hubs []string, isolatedPrefix string) windowsJoinCommands {
	displayCode, prefix := cmp.Or(strings.TrimSpace(formattedCode), strings.TrimSpace(code)), cmp.Or(strings.TrimSpace(isolatedPrefix), defaultWindowsIsolatedPrefix)
	stateDirExpr := `$StateDir = Join-Path $env:TEMP "inferyard-e2e\node-state"`
	if _, ok := normalizeWindowsDrivePath(prefix); ok {
		stateDirExpr = fmt.Sprintf(`$StateDir = "%s"`, windowsPathJoin(prefix, "node-state"))
	} else if lower := strings.ToLower(strings.ReplaceAll(prefix, `\`, "/")); strings.HasPrefix(lower, "%temp%/") || strings.HasPrefix(lower, "%tmp%/") {
		if rel := strings.Trim(strings.ReplaceAll(prefix[strings.Index(lower, "/")+1:], "/", `\`), `\`); rel != "" {
			stateDirExpr = fmt.Sprintf(`$StateDir = Join-Path $env:TEMP "%s"`, windowsPathJoin(rel, "node-state"))
		}
	}
	joinParts := []string{"inferyardd.exe", "node", "join", displayCode}
	for _, h := range hubs {
		if h = strings.TrimSpace(h); h != "" {
			joinParts = append(joinParts, "--hub", h)
		}
	}
	if len(hubs) == 0 && strings.TrimSpace(port) != "" {
		joinParts = append(joinParts, "--discover-port", strings.TrimSpace(port))
	}
	if sha := strings.TrimSpace(caSHA256); sha != "" {
		joinParts = append(joinParts, "--ca-sha256", sha)
	}
	joinParts = append(joinParts, "--state-dir", `"$StateDir"`, "--no-autostart")
	joinCmd, connectCmd := strings.Join(joinParts, " "), `inferyardd.exe node connect --state-dir "$StateDir"`
	instructions := "=== WINDOWS REAL E2E HUB READY ===\n" +
		"WARNING: Keep --no-autostart so HKCU\\Software\\Microsoft\\CurrentVersion\\Run\\InferYardAgent login autostart is NOT written.\n" +
		"WARNING: Keep --state-dir isolated under %TEMP%\\inferyard-e2e\\; NEVER use %USERPROFILE%\\.inferyard or %LOCALAPPDATA%\\InferYard.\n" +
		"Run in Windows PowerShell on the target windows/amd64 machine:\n  0) " + stateDirExpr + "\n  1) " + joinCmd + "\n  2) " + connectCmd + "\n=================================="
	return windowsJoinCommands{StateDirExpr: stateDirExpr, JoinCommand: joinCmd, ConnectCommand: connectCmd, Instructions: instructions}
}

func TestRemoteNodeVRAMGatingDecision(t *testing.T) {
	gpu2G := parseDeviceGPUProfile(json.RawMessage(`{"hardware":{"gpu":{"status":"observed","devices":[{"index":0,"vendor":"nvidia","name":"NVIDIA GeForce MX150","compute_capability":"6.1","memory_total_bytes":2147483648}]}}}`))
	require(t, gpu2G.HasNvidiaGPU && gpu2G.TotalVRAMMiB == 2048 && isLowVRAMGPU(gpu2G, defaultMinHeavyVRAMMiB) && !isLowVRAMGPU(gpu2G, 0), "unexpected 2 GiB GPU gating: %+v", gpu2G)
	vllmBuild := core.EnginePlatformBuild{ID: "engine-vllm-linux-x64", Platform: "linux/amd64", Variant: "CUDA", AcquireMode: core.EngineAcquireManagedVenv, ManagedSpec: &core.EngineManagedVenvSpec{Python: "3.12", Packages: []string{"vllm==0.31.0"}}}
	llamaCUDA := core.EnginePlatformBuild{ID: "engine-linux-cuda-x64", Platform: "linux/amd64", Variant: "CUDA 12.8", AcquireMode: core.EngineAcquireDirect}
	llamaCPU := core.EnginePlatformBuild{ID: "engine-linux-x64", Platform: "linux/amd64", Variant: "CPU", AcquireMode: core.EngineAcquireDirect}
	d := decideRemoteEngineInstall("vllm", "vllm-0.31.0", vllmBuild, "linux/amd64", gpu2G, 8192)
	require(t, !d.Install && d.SkippedLowVRAM, "2 GiB Linux must VRAM-gate vLLM: %+v", d)
	d = decideRemoteEngineInstall("llama-cpp", "llama-cpp-prism-b12232", llamaCUDA, "linux/amd64", gpu2G, 8192)
	require(t, d.Install && strings.HasSuffix(d.OutName, "-cuda"), "2 GiB Linux must install CUDA: %+v", d)
	d = decideRemoteEngineInstall("llama-cpp", "llama-cpp-prism-b12232", llamaCPU, "linux/amd64", gpu2G, 8192)
	require(t, d.Install && strings.HasSuffix(d.OutName, "-cpu"), "2 GiB Linux must install CPU: %+v", d)
	require(t, decideRemoteEngineInstall("vllm", "vllm-0.31.0", vllmBuild, "linux/amd64", gpu2G, 0).Install, "threshold=0 must disable VRAM gating")
	rtx16G := parseDeviceGPUProfile(json.RawMessage(`{"hardware":{"gpu":{"devices":[{"vendor":"nvidia","name":"NVIDIA GeForce RTX 4080","compute_capability":"8.9","memory_total_bytes":17179869184}]}}}`))
	require(t, rtx16G.TotalVRAMMiB == 16384 && !isLowVRAMGPU(rtx16G, 8192) && decideRemoteEngineInstall("vllm", "vllm-0.31.0", vllmBuild, "linux/amd64", rtx16G, 8192).Install, "16 GiB GPU must allow vLLM")
	for envVal, want := range map[string]int64{"0": 0, "4096": 4096, "bad": defaultMinHeavyVRAMMiB} {
		t.Setenv("INFERYARD_LINUX_MIN_HEAVY_VRAM_MIB", envVal)
		require(t, parseMinHeavyVRAMMiB("INFERYARD_LINUX_MIN_HEAVY_VRAM_MIB", defaultMinHeavyVRAMMiB) == want, "parseMinHeavyVRAMMiB(%q) != %d", envVal, want)
	}
	engs := []core.EngineAsset{{Name: "llama-cpp · cpu", Family: "llama-cpp", Distribution: "b1-cpu"}, {Name: "llama-cpp · cuda", Family: "llama-cpp", Distribution: "b1-cuda"}}
	name, ngl, cuda := selectLifecycleLlamaEngine(engs, true)
	require(t, cuda && name == engs[1].Name && ngl != nil && *ngl == 999, "NVIDIA must select CUDA -ngl 999")
	name, ngl, cuda = selectLifecycleLlamaEngine(engs, false)
	require(t, !cuda && name == engs[0].Name && ngl == nil, "CPU-only must select CPU engine")
}

func TestRemoteNodeWindowsIsolatedPaths(t *testing.T) {
	for _, tc := range []struct {
		p, pfx string
		want   bool
	}{
		{`C:\Users\Alice\AppData\Local\Temp\inferyard-e2e\node-state\workspace\models`, "", true},
		{`c:/Users/ALICE~1/AppData/Local/Temp/INFERYARD-E2E/engines/llama-cpp`, `%TEMP%\inferyard-e2e\`, true},
		{`D:\work\inferyard-e2e\models\inferyard-tiny-qwen3-q4km.gguf`, `d:\WORK\inferyard-e2e\`, true},
		{`E:\scratch\inferyard-e2e\engines`, `inferyard-e2e`, true},
		{`C:\Users\Alice\.inferyard\models`, "", false},
		{`C:\Users\Alice\AppData\Local\InferYard\models`, `C:\Users\Alice\AppData\Local\InferYard`, false},
		{`C:\Users\Alice\AppData\Local\Temp\inferyard-e2e-evil\models`, "", false},
		{`C:\Users\Alice\AppData\Local\Temp\inferyard-e2e\..\..\.inferyard\models`, "", false},
		{`/tmp/inferyard-e2e/models`, "", false},
	} {
		require(t, isWindowsIsolatedPath(tc.p, tc.pfx) == tc.want, "isWindowsIsolatedPath(%q, %q) != %t", tc.p, tc.pfx, tc.want)
	}
	require(t, windowsPathBase(`C:\Temp\a\`) == "a" && windowsPathDir(`C:\Temp\a`) == `C:\Temp` &&
		windowsPathJoin(`C:\Temp`, "e", "x") == `C:\Temp\e\x` && windowsPathWithin(`c:/temp/a/b.exe`, `C:\Temp\a`), "windows path helpers mismatch")
}

func TestRemoteNodeWindowsJoinCommands(t *testing.T) {
	cmds := formatWindowsJoinCommands("123456", "123-456", "abcdef0123", "48871", []string{"192.168.1.10:48871"}, "")
	for _, want := range []string{`$StateDir = Join-Path $env:TEMP "inferyard-e2e\node-state"`, `inferyardd.exe node join 123-456 --hub 192.168.1.10:48871 --ca-sha256 abcdef0123 --state-dir "$StateDir" --no-autostart`, `inferyardd.exe node connect --state-dir "$StateDir"`, "InferYardAgent"} {
		require(t, strings.Contains(cmds.Instructions, want), "missing %q in:\n%s", want, cmds.Instructions)
	}
	fb := formatWindowsJoinCommands("654321", "654-321", "", "48871", nil, `D:\e2e\inferyard-e2e\`)
	require(t, strings.Contains(fb.StateDirExpr, `D:\e2e\inferyard-e2e\node-state`) && strings.Contains(fb.JoinCommand, "--discover-port 48871"), "unexpected fallback cmds: %+v", fb)
}

func TestRemoteNodeWindowsEngineSelection(t *testing.T) {
	wb := func(id, variant string) core.EnginePlatformBuild {
		return core.EnginePlatformBuild{ID: id, Platform: "windows/amd64", Variant: variant, AcquireMode: core.EngineAcquireDirect}
	}
	llamaCPU, llamaCUDA := wb("engine-windows-x64", "CPU"), wb("engine-windows-cuda-x64", "CUDA 12.4")
	ninfer40, ninfer50, ninfer20 := wb("engine-ninfer-win-cuda-rtx40-x64", "CUDA 13.2 · RTX 40"), wb("engine-ninfer-win-cuda-rtx50-x64", "CUDA 13.2 · RTX 50"), wb("engine-ninfer-win-cuda-rtx20-x64", "CUDA 13.2 · RTX 20")
	require(t, decideRemoteEngineInstall("llama-cpp", "b1", llamaCPU, "windows/amd64", remoteGPUProfile{}, 8192).Install &&
		decideRemoteEngineInstall("llama-cpp", "b1", llamaCUDA, "windows/amd64", remoteGPUProfile{}, 8192).SkippedNoNvidiaGPU &&
		decideRemoteEngineInstall("ninfer", "n1", ninfer40, "windows/amd64", remoteGPUProfile{}, 8192).SkippedNoNvidiaGPU, "CPU-only Windows selection failed")
	lowV := remoteGPUProfile{HasNvidiaGPU: true, ComputeCapability: "8.6", TotalVRAMMiB: 4096}
	require(t, decideRemoteEngineInstall("llama-cpp", "b1", llamaCUDA, "windows/amd64", lowV, 8192).Install && decideRemoteEngineInstall("ninfer", "n1", ninfer20, "windows/amd64", lowV, 8192).SkippedLowVRAM, "low-VRAM selection failed")
	rtx4090, rtx4060 := remoteGPUProfile{HasNvidiaGPU: true, ComputeCapability: "8.9", TotalVRAMMiB: 24576}, remoteGPUProfile{HasNvidiaGPU: true, ComputeCapability: "8.9", TotalVRAMMiB: 8188}
	require(t, decideRemoteEngineInstall("ninfer", "n1", ninfer40, "windows/amd64", rtx4090, 8192).Install && decideRemoteEngineInstall("ninfer", "n1", ninfer50, "windows/amd64", rtx4090, 8192).SkippedUnsupportedArch, "RTX 4090 selection failed")
	require(t, !isLowVRAMGPU(rtx4060, defaultMinHeavyVRAMMiB) && decideRemoteEngineInstall("ninfer", "n1", ninfer40, "windows/amd64", rtx4060, defaultMinHeavyVRAMMiB).Install, "RTX 4060 8188 MiB must pass default VRAM gate")
}

func requireLANE2E(t *testing.T) {
	t.Helper()
	if strings.TrimSpace(os.Getenv("INFERYARD_LAN_E2E")) != "1" {
		t.Skip("set INFERYARD_LAN_E2E=1 (or run `mise run test:studio:e2e:lan`) to execute real-machine LAN broadcast E2E")
	}
}
func isFakeIPv4(ip net.IP) bool {
	ip4 := ip.To4()
	return ip4 != nil && ip4[0] == 198 && (ip4[1]&0xfe) == 18
}
func isIgnoredWindowsVEthernet(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if !strings.HasPrefix(lower, "vethernet") {
		return false
	}
	for _, token := range []string{"wsl", "default switch", "dockernat", "nat"} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func TestRemoteNodeHostInterfacesAndHyperVFilter(t *testing.T) {
	requireLANE2E(t)
	hub, err := remote.NewHub(remote.HubConfig{DataDir: filepath.Join(t.TempDir(), "hub-ifaces"), ListenAddr: ":0", CLIVersion: "0.0.25"})
	mustOK(t, err, "NewHub")
	mustOK(t, hub.Start(context.Background()), "hub.Start")
	defer func() { _ = hub.Close() }()
	session, err := hub.StartPairingSession(context.Background(), remote.PairingSessionOptions{})
	mustOK(t, err, "StartPairingSession")
	candidateSet := make(map[string]bool, len(session.Candidates))
	for _, cand := range session.Candidates {
		candidateSet[cand.Host] = true
		if ip := net.ParseIP(cand.Host); ip != nil {
			require(t, !isFakeIPv4(ip) && !ip.IsLinkLocalUnicast(), "disallowed IP leaked: %s", cand.Host)
		}
	}
	ifaces, err := net.Interfaces()
	mustOK(t, err, "net.Interfaces")
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || runtime.GOOS != "windows" || !strings.HasPrefix(strings.ToLower(iface.Name), "vethernet") {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			ip, _, parseErr := net.ParseCIDR(addr.String())
			if parseErr != nil || ip.To4() == nil {
				continue
			}
			ip4 := ip.To4()
			if isIgnoredWindowsVEthernet(iface.Name) && candidateSet[ip4.String()] {
				t.Errorf("ignored Hyper-V internal vEthernet %q (%s) should be excluded", iface.Name, ip4.String())
			} else if !isIgnoredWindowsVEthernet(iface.Name) && !ip4.IsLinkLocalUnicast() && !isFakeIPv4(ip4) && !candidateSet[ip4.String()] {
				t.Errorf("Hyper-V external vEthernet %q (%s) must be preserved", iface.Name, ip4.String())
			}
		}
	}
}

func TestRemoteNodeLANRealBroadcast(t *testing.T) {
	requireLANE2E(t)
	env, listenAddr, udpAddr := NewEnv(t, ""), "", ""
	if rawPort := strings.TrimSpace(os.Getenv("INFERYARD_LAN_HUB_PORT")); rawPort != "" {
		listenAddr, udpAddr = ":"+rawPort, ":"+rawPort
	}
	hub, err := remote.NewHub(remote.HubConfig{DataDir: filepath.Join(t.TempDir(), "hub-lan"), ListenAddr: listenAddr, UDPJoinAddr: udpAddr, CLIVersion: "0.0.25"})
	mustOK(t, err, "NewHub")
	mustOK(t, hub.Start(context.Background()), "hub.Start")
	env.Options.RemoteHub = hub
	svc := newTestService(t, env, 10*time.Second, false)

	session, apiErr := svc.StartNodePairing(context.Background(), remote.PairingSessionOptions{})
	mustAPI(t, apiErr, "StartNodePairing")
	var lanHosts []string
	for _, cand := range session.Candidates {
		if ip := net.ParseIP(cand.Host); ip != nil && !ip.IsLoopback() {
			lanHosts = append(lanHosts, cand.Host)
		}
	}
	require(t, len(lanHosts) > 0, "no non-loopback LAN candidate hosts: %+v", session.Candidates)
	udpProvider, ok := hub.(interface{ UDPAddr() string })
	require(t, ok && udpProvider.UDPAddr() != "", "UDP discovery listener did not bind")
	_, hubPort, err := net.SplitHostPort(hub.Addr())
	mustOK(t, err, "parse hub addr")
	_, udpPort, err := net.SplitHostPort(udpProvider.UDPAddr())
	mustOK(t, err, "parse udp addr")
	if listenAddr == "" && udpPort == fmt.Sprint(remote.DefaultHubPort) {
		require(t, session.CLICommand == "inferyardd node join "+session.FormattedCode, "expected zero-IP CLI command, got %q", session.CLICommand)
	}
	verifyJoinScripts(t, net.JoinHostPort(lanHosts[0], hubPort), session.Code)

	if readyPath := strings.TrimSpace(os.Getenv("INFERYARD_LAN_READY_FILE")); readyPath != "" {
		_, err := writeJSONIndentFile(readyPath, map[string]any{
			"code": session.Code, "formatted_code": session.FormattedCode, "hub_addr": hub.Addr(), "http_join_addr": hub.HTTPJoinAddr(),
			"udp_addr": udpProvider.UDPAddr(), "lan_hosts": lanHosts, "cli_command": session.CLICommand,
			"unix_command": session.UnixCommand, "windows_command": session.WindowsCommand, "expires_at": session.ExpiresAt.Format(time.RFC3339),
		})
		mustOK(t, err, "write INFERYARD_LAN_READY_FILE")
	}
	joinStep := fmt.Sprintf("inferyardd node join %s --state-dir <tmp-dir> --no-autostart", session.FormattedCode)
	if udpPort != fmt.Sprint(remote.DefaultHubPort) {
		joinStep = fmt.Sprintf("inferyardd node join %s --discover-port %s --state-dir <tmp-dir> --no-autostart", session.FormattedCode, udpPort)
	}
	t.Logf("=== LAN REAL E2E HUB READY === code=%s hub=%s udp=%s hosts=%v cmd=%s", session.FormattedCode, hub.Addr(), udpProvider.UDPAddr(), lanHosts, joinStep)

	var pairReq remote.PairingRequest
	waitUntil(t, parseEnvDuration("INFERYARD_LAN_WAIT_TIMEOUT", 3*time.Minute), 100*time.Millisecond, "remote LAN peer to join", func() bool {
		if pending := svc.PendingPairingRequests(); len(pending) > 0 {
			pairReq = pending[0]
			return true
		}
		return false
	})
	if strings.TrimSpace(os.Getenv("INFERYARD_LAN_ALLOW_LOOPBACK")) != "1" {
		srcIP := net.ParseIP(strings.TrimSpace(pairReq.SourceIP))
		require(t, srcIP != nil && !srcIP.IsLoopback(), "expected non-loopback LAN SourceIP, got %q", pairReq.SourceIP)
	}
	creds, apiErr := svc.DecideNodePairing(remote.PairingDecision{RequestID: pairReq.RequestID, Option: remote.PairingApprove, DisplayName: "LAN-Real-E2E-Peer"})
	mustAPI(t, apiErr, "DecideNodePairing")
	if strings.TrimSpace(os.Getenv("INFERYARD_LAN_SKIP_AGENT")) != "1" {
		waitNode(t, svc, creds.NodeID, parseEnvDuration("INFERYARD_LAN_AGENT_TIMEOUT", 60*time.Second), 150*time.Millisecond, "LAN peer online", func(s core.NodeSnapshot) bool { return s.Online })
		snap, _ := svc.Node(creds.NodeID)
		require(t, strings.Contains(snap.Record.Platform, "/"), "expected os/arch platform, got %q", snap.Record.Platform)
		devResp, apiErr := svc.RefreshNodeDevice(context.Background(), creds.NodeID)
		require(t, apiErr == nil && len(devResp.Snapshot) > 0, "cross-host RefreshNodeDevice failed: %+v %#v", devResp, apiErr)
	}
}

type remotePlatformConfig struct {
	name, platform, displayName, defaultHubPort, defaultIsoPfx string
	isWindows                                                  bool
}

func (c remotePlatformConfig) env(suffix string) string {
	return "INFERYARD_" + strings.ToUpper(c.name) + "_" + suffix
}

var (
	linuxPlatformConfig   = remotePlatformConfig{name: "linux", platform: "linux/amd64", displayName: "Linux-Real-E2E", defaultHubPort: "48870", defaultIsoPfx: "/tmp/inferyard-e2e/"}
	windowsPlatformConfig = remotePlatformConfig{name: "windows", platform: "windows/amd64", displayName: "Windows-Real-E2E", defaultHubPort: "48871", defaultIsoPfx: defaultWindowsIsolatedPrefix, isWindows: true}
)

type remoteRealRun struct {
	t                                  *testing.T
	cfg                                remotePlatformConfig
	svc                                *core.Service
	hub                                remote.Hub
	workspace, nodeID, dir, modelsRoot string
	hasNvidiaGPU, lowVRAMGPU           bool
	gpu                                remoteGPUProfile
	minHeavyVRAMMiB                    int64
	evidence                           map[string]any
	failures                           []string
}

func TestRemoteNodeLinuxReal(t *testing.T)   { runRemoteNodeReal(t, linuxPlatformConfig) }
func TestRemoteNodeWindowsReal(t *testing.T) { runRemoteNodeReal(t, windowsPlatformConfig) }

func runRemoteNodeReal(t *testing.T, cfg remotePlatformConfig) {
	if strings.TrimSpace(os.Getenv(cfg.env("E2E"))) != "1" {
		t.Skipf("set %s=1 to drive a real %s node through the remote lifecycle", cfg.env("E2E"), cfg.name)
	}
	require(t, strings.TrimSpace(os.Getenv(cfg.env("E2E_FULL"))) != "1" || strings.TrimSpace(os.Getenv(cfg.env("UPGRADE_TARGET"))) != "", "%s required when %s=1", cfg.env("UPGRADE_TARGET"), cfg.env("E2E_FULL"))
	port, dir := envOr(cfg.env("HUB_PORT"), cfg.defaultHubPort), envOr(cfg.env("EVIDENCE_DIR"), t.TempDir())
	mustOK(t, os.MkdirAll(dir, 0o700), "mkdir evidence dir")

	env := NewEnv(t, "")
	isolatedHome := filepath.Join(filepath.Dir(env.Settings), "home")
	mustOK(t, os.MkdirAll(isolatedHome, 0o700), "mkdir home")
	t.Setenv("HOME", isolatedHome)
	mustOK(t, os.MkdirAll(env.Workspace, 0o700), "mkdir workspace")
	writeJSONFile(t, env.Settings, map[string]string{"workspace_root": env.Workspace})

	hubDir := filepath.Join(envOr("INFERYARD_E2E_ROOT", t.TempDir()), "hub")
	hub, err := remote.NewHub(remote.HubConfig{DataDir: hubDir, ListenAddr: ":" + port, UDPJoinAddr: ":" + port, CLIVersion: core.Version})
	mustOK(t, err, "NewHub")
	env.Options.RemoteHub = hub
	svc := newTestService(t, env, 10*time.Second, false)
	eff := svc.Settings().Effective
	require(t, eff.WorkspaceRoot != nil && filepath.Clean(*eff.WorkspaceRoot) == filepath.Clean(env.Workspace), "isolated workspace_root mismatch: %v", eff.WorkspaceRoot)

	minVRAM := parseMinHeavyVRAMMiB(cfg.env("MIN_HEAVY_VRAM_MIB"), defaultMinHeavyVRAMMiB)
	ev := map[string]any{"hub_version": core.Version, "hub_workspace": env.Workspace, "min_heavy_vram_mib": minVRAM}
	if cfg.isWindows {
		ev["target_platform"] = cfg.platform
	}
	run := &remoteRealRun{t: t, cfg: cfg, svc: svc, hub: hub, workspace: env.Workspace, dir: dir, minHeavyVRAMMiB: minVRAM, evidence: ev, failures: []string{}}
	defer func() {
		run.evidence["failures"] = run.failures
		if _, err := writeJSONIndentFile(filepath.Join(run.dir, "evidence.json"), run.evidence); err != nil {
			run.t.Errorf("write evidence: %v", err)
		}
	}()
	run.pair(port)
	run.device()
	run.cancelEngineInstall()
	run.installEngines()
	run.lifecycle()
	require(t, len(run.failures) == 0, "%s real lifecycle failures:\n%s", cfg.name, strings.Join(run.failures, "\n"))
}

func (r *remoteRealRun) cleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), remoteCleanupTimeout)
}
func (r *remoteRealRun) fullMode() bool {
	return strings.TrimSpace(os.Getenv(r.cfg.env("E2E_FULL"))) == "1"
}
func (r *remoteRealRun) target() string {
	return strings.TrimSpace(os.Getenv(r.cfg.env("UPGRADE_TARGET")))
}
func (r *remoteRealRun) record(stage string, value any) {
	r.evidence[stage] = value
	r.t.Logf("E2E_STAGE:%s:%s", stage, mustJSON(value))
}
func (r *remoteRealRun) fail(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	r.failures = append(r.failures, msg)
	r.t.Log("E2E_FAIL: " + msg)
}
func (r *remoteRealRun) fatal(format string, args ...any) { r.fail(format, args...); r.t.FailNow() }
func (r *remoteRealRun) check(ok bool, format string, args ...any) bool {
	if !ok {
		r.fail(format, args...)
	}
	return ok
}
func (r *remoteRealRun) isolatedPrefix() string {
	p := envOr(r.cfg.env("ISOLATED_PREFIX"), r.cfg.defaultIsoPfx)
	if !r.cfg.isWindows && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}
func (r *remoteRealRun) isIsolatedPath(p string) bool {
	if r.cfg.isWindows {
		return isWindowsIsolatedPath(p, r.isolatedPrefix())
	}
	cleaned, prefix := path.Clean(strings.TrimSpace(p)), r.isolatedPrefix()
	return cleaned == strings.TrimSuffix(prefix, "/") || strings.HasPrefix(cleaned+"/", prefix)
}

func (r *remoteRealRun) pair(port string) {
	timeout := parseEnvDuration(r.cfg.env("JOIN_TIMEOUT"), 20*time.Minute)
	for _, node := range r.svc.Nodes() {
		if node.Record.NodeID != core.LocalNodeID && !node.Record.Revoked && node.Record.Platform == r.cfg.platform {
			if cached := strings.TrimSpace(node.Record.ModelsRoot); !r.fullMode() || cached == "" || r.isIsolatedPath(cached) {
				r.nodeID = node.Record.NodeID
				r.waitOnline(time.Now().Add(timeout), timeout)
				return
			}
		}
	}
	session, apiErr := r.svc.StartNodePairing(context.Background(), remote.PairingSessionOptions{TTL: 30 * time.Minute})
	if apiErr != nil {
		r.fatal("StartNodePairing: %+v", apiErr)
	}
	var hubs []string
	for _, cand := range session.Candidates {
		if ip := net.ParseIP(cand.Host); ip != nil && ip.To4() != nil && !ip.IsLoopback() && !isFakeIPv4(ip) {
			hubs = append(hubs, net.JoinHostPort(cand.Host, port))
		}
	}
	ready, extraLog := map[string]any{"code": session.Code, "ca_sha256": session.CASha256, "hubs": hubs, "expires_at": session.ExpiresAt}, ""
	if r.cfg.isWindows {
		cmds := formatWindowsJoinCommands(session.Code, session.FormattedCode, session.CASha256, port, hubs, r.isolatedPrefix())
		ready["formatted_code"], ready["isolated_prefix"], ready["state_dir_expr"] = session.FormattedCode, r.isolatedPrefix(), cmds.StateDirExpr
		ready["powershell_join_command"], ready["powershell_connect_command"], ready["powershell_instructions"] = cmds.JoinCommand, cmds.ConnectCommand, cmds.Instructions
		extraLog = "\n" + cmds.Instructions
	}
	raw, err := writeJSONIndentFile(filepath.Join(r.dir, "ready.json"), ready)
	if err != nil {
		r.fatal("write ready.json: %v", err)
	}
	r.t.Logf("E2E_READY:%s%s", raw, extraLog)
	deadline := time.Now().Add(timeout)
	var req remote.PairingRequest
	poll(timeout, 200*time.Millisecond, func() bool {
		if pending := r.svc.PendingPairingRequests(); len(pending) > 0 {
			req = pending[0]
			return true
		}
		return false
	})
	if req.RequestID == "" || req.Platform != r.cfg.platform {
		r.fatal("pairing request missing/mismatch: req=%+v want=%s within %s", req, r.cfg.platform, timeout)
	}
	r.record("pairing_request", req)
	creds, apiErr := r.svc.DecideNodePairing(remote.PairingDecision{RequestID: req.RequestID, Option: remote.PairingApprove, DisplayName: r.cfg.displayName})
	if apiErr != nil {
		r.fatal("DecideNodePairing: %+v", apiErr)
	}
	r.nodeID = creds.NodeID
	r.waitOnline(deadline, timeout)
}

func (r *remoteRealRun) pollNode(timeout, interval time.Duration, pred func(core.NodeSnapshot) bool) bool {
	return poll(timeout, interval, func() bool { snap, err := r.svc.Node(r.nodeID); return err == nil && pred(snap) })
}
func (r *remoteRealRun) nodePlatform() string {
	snap, _ := r.svc.Node(r.nodeID)
	return snap.Record.Platform
}
func (r *remoteRealRun) nodeEngines() []core.EngineAsset {
	snap, _ := r.svc.Node(r.nodeID)
	return core.ProjectNodeRegistry(snap).Engines
}

func (r *remoteRealRun) waitOnline(deadline time.Time, timeout time.Duration) {
	if !r.pollNode(time.Until(deadline), 200*time.Millisecond, func(snap core.NodeSnapshot) bool {
		if !snap.Online {
			return false
		}
		r.record("node_record", snap.Record)
		if snap.Record.Platform != r.cfg.platform {
			r.fatal("node platform %q, want %s", snap.Record.Platform, r.cfg.platform)
		}
		if r.cfg.isWindows && snap.Record.AutostartInstalled != nil && *snap.Record.AutostartInstalled && r.fullMode() {
			r.fatal("node %s reports autostart_installed=true; requires --no-autostart", r.nodeID)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		roots, apiErr := r.svc.GetNodeModelRoots(ctx, r.nodeID)
		cancel()
		r.record("model_roots", map[string]any{"roots": roots, "error": apiErr})
		r.modelsRoot = strings.TrimSpace(roots.PrimaryRoot)
		ws := strings.TrimSpace(roots.WorkspaceRoot)
		if r.cfg.isWindows {
			for lbl, p := range map[string]string{"primary model root": r.modelsRoot, "workspace root": ws} {
				if norm, ok := normalizeWindowsDrivePath(p); p != "" && ok && isForbiddenWindowsHostPath(norm) {
					r.fatal("node %s %s %q inside forbidden Windows host directory", r.nodeID, lbl, p)
				}
			}
		}
		if r.fullMode() {
			if apiErr != nil {
				r.fatal("GetNodeModelRoots failed: %+v", apiErr)
			}
			if !r.isIsolatedPath(r.modelsRoot) || (r.cfg.isWindows && ws != "" && !r.isIsolatedPath(ws)) {
				r.fatal("node %s roots (models=%q ws=%q) outside isolated prefix %q", r.nodeID, r.modelsRoot, ws, r.isolatedPrefix())
			}
		}
		return true
	}) {
		r.fatal("node %s did not come online within %s", r.nodeID, timeout)
	}
}

func (r *remoteRealRun) device() {
	device, apiErr := r.svc.RefreshNodeDevice(context.Background(), r.nodeID)
	var snapshotRaw json.RawMessage
	if !r.check(apiErr == nil, "RefreshNodeDevice: %+v", apiErr) {
		if snap, err := r.svc.Node(r.nodeID); err == nil {
			snapshotRaw = snap.Record.CachedDeviceSnapshot
		}
	} else {
		snapshotRaw = device.Snapshot
		r.record("device_snapshot", json.RawMessage(device.Snapshot))
	}
	r.gpu = parseDeviceGPUProfile(snapshotRaw)
	r.hasNvidiaGPU, r.lowVRAMGPU = r.gpu.HasNvidiaGPU, isLowVRAMGPU(r.gpu, r.minHeavyVRAMMiB)
	r.evidence["low_vram_gpu"], r.evidence["gpu_vram_mib"], r.evidence["min_heavy_vram_mib"] = r.lowVRAMGPU, r.gpu.TotalVRAMMiB, r.minHeavyVRAMMiB
	r.record("gpu_vram_gate", map[string]any{
		"has_nvidia_gpu": r.gpu.HasNvidiaGPU, "nvidia_gpu_name": r.gpu.NvidiaGPUName, "compute_capability": r.gpu.ComputeCapability,
		"total_vram_bytes": r.gpu.TotalVRAMBytes, "gpu_vram_mib": r.gpu.TotalVRAMMiB, "min_heavy_vram_mib": r.minHeavyVRAMMiB, "low_vram_gpu": r.lowVRAMGPU,
	})
	r.recordAssets("assets_initial")
}

func (r *remoteRealRun) recordAssets(stage string) core.Registry {
	_, apiErr := r.svc.RefreshNodeAssets(context.Background(), r.nodeID)
	r.check(apiErr == nil, "RefreshNodeAssets(%s): %+v", stage, apiErr)
	snap, err := r.svc.Node(r.nodeID)
	if !r.check(err == nil, "Node(%s): %v", stage, err) {
		return core.Registry{}
	}
	reg := core.ProjectNodeRegistry(snap)
	r.record(stage, map[string]any{"engines": reg.Engines, "models": reg.Models})
	return reg
}

func isActionableManagedVenvFailure(apiErr *core.ApiError) bool {
	if apiErr == nil || slices.Contains([]string{"", "remote_rpc_failed", "internal_error"}, strings.TrimSpace(apiErr.Code)) {
		return false
	}
	msg, lower := strings.TrimSpace(apiErr.Message), strings.ToLower(strings.TrimSpace(apiErr.Message))
	if msg == "" || strings.HasPrefix(lower, "exit ") || slices.Contains([]string{"engine_install_failed", "download_failed", "remote_rpc_failed", "internal_error", "calledprocesserror", "worker exited", "io_error", "invalid_input", "preflight_blocked"}, lower) {
		return false
	}
	idx := strings.Index(msg, ":")
	return idx <= 0 || strings.TrimSpace(msg[idx+1:]) != ""
}

func engineDownloadReq(fam core.EngineFamilyCatalog, rel core.EngineRelease, build core.EnginePlatformBuild, platform, outName, titleSuffix string) core.NodeDownloadStartRequest {
	return core.NodeDownloadStartRequest{
		Kind: "engine", Title: fam.Name + " · " + rel.Version + titleSuffix, Format: fam.ModelFormat, Source: "github",
		SourceURL: build.PrimaryURL(), TotalBytes: build.TotalBytes(), Family: fam.ID, ReleaseID: rel.ID, BuildID: build.ID,
		TargetPlatform: platform, InstallMode: string(build.AcquireMode), OutName: outName,
	}
}

func (r *remoteRealRun) waitDownload(taskID string, timeout time.Duration) (found core.RemoteDownloadTask, ok bool) {
	ok = r.pollNode(timeout, time.Second, func(snap core.NodeSnapshot) bool {
		for _, dl := range snap.Downloads {
			if dl.TaskID == taskID && (dl.State == "done" || dl.State == "failed" || dl.State == "cancelled") {
				found = dl
				return true
			}
		}
		return false
	})
	return
}

func (r *remoteRealRun) cancelDownload(taskID string) (any, *core.ApiError) {
	cctx, cancel := r.cleanupContext()
	defer cancel()
	return r.svc.CancelNodeDownload(cctx, r.nodeID, taskID)
}

func (r *remoteRealRun) installEngines() {
	catalog, apiErr := r.svc.EngineCatalogForNode(r.nodeID)
	if !r.check(apiErr == nil, "EngineCatalogForNode: %+v", apiErr) {
		return
	}
	platform, results, seenFamilies := r.nodePlatform(), map[string]any{}, map[string]bool{}
	var installable int
	var cudaAttempted, venvAttempted, venvActionable, venvSkippedLowVRAM, ninferAttempted bool
	for _, family := range catalog {
		seenFamilies[family.ID] = true
		var builds []string
		for _, release := range family.Releases {
			for _, build := range release.Builds {
				builds = append(builds, fmt.Sprintf("%s/%s:%s", release.ID, build.ID, build.AcquireMode))
				if !build.CanDirectDownloadOn(platform) && !build.CanManagedVenvInstallOn(platform) {
					continue
				}
				installable++
				d, key := decideRemoteEngineInstall(family.ID, release.ID, build, platform, r.gpu, r.minHeavyVRAMMiB), family.ID+"/"+release.ID+"/"+build.ID
				if !d.Install {
					entry := map[string]any{"reason": d.Reason}
					if d.SkippedLowVRAM {
						venvSkippedLowVRAM = venvSkippedLowVRAM || build.CanManagedVenvInstallOn(platform)
						entry["skipped_low_vram"], entry["gpu_vram_mib"], entry["min_heavy_vram_mib"] = true, r.gpu.TotalVRAMMiB, r.minHeavyVRAMMiB
					}
					if d.SkippedNoNvidiaGPU {
						entry["skipped_no_nvidia_gpu"] = true
					}
					if d.SkippedUnsupportedArch {
						entry["skipped_unsupported_gpu_arch"] = true
					}
					results[key] = entry
					continue
				}
				cudaAttempted = cudaAttempted || (family.ID == "llama-cpp" && strings.Contains(strings.ToLower(build.Variant+" "+build.Profile), "cuda"))
				venvAttempted, ninferAttempted = venvAttempted || build.CanManagedVenvInstallOn(platform), ninferAttempted || family.ID == "ninfer"
				res := r.installEngine(family, release, build, platform, d.OutName)
				venvActionable = venvActionable || (build.CanManagedVenvInstallOn(platform) && res["actionable_failure"] == true)
				results[key] = res
			}
		}
		results[family.ID+"/catalog"] = builds
	}
	r.record("engine_installs", results)
	r.check(installable > 0, "no installable engine build for %s", platform)
	r.check(!r.cfg.isWindows || (seenFamilies["llama-cpp"] && seenFamilies["ninfer"]), "windows/amd64 catalog missing expected families")
	reg := r.recordAssets("assets_after_engines")
	var hasCPU, hasCUDA, hasVenv, hasNinfer bool
	if r.fullMode() {
		for _, eng := range reg.Engines {
			hasCPU, hasCUDA, hasVenv, hasNinfer = hasCPU || isLlamaCPUEngine(eng), hasCUDA || isLlamaCUDAEngine(eng), hasVenv || eng.InstallMode == "managed_venv", hasNinfer || eng.Family == "ninfer"
		}
		r.check(hasCPU, "full mode requires CPU llama-cpp engine")
		r.check(!r.hasNvidiaGPU || (cudaAttempted && hasCUDA), "NVIDIA node requires CUDA llama-cpp (attempted=%t registered=%t)", cudaAttempted, hasCUDA)
		r.check(r.cfg.isWindows || venvSkippedLowVRAM || (venvAttempted && (hasVenv || venvActionable)), "full mode requires managed_venv install or actionable failure")
		r.check(!r.cfg.isWindows || !ninferAttempted || hasNinfer, "Windows node attempted ninfer but none registered")
	}
}

func (r *remoteRealRun) installEngine(family core.EngineFamilyCatalog, release core.EngineRelease, build core.EnginePlatformBuild, platform, outName string) map[string]any {
	req := engineDownloadReq(family, release, build, platform, outName, "")
	dirName := cmp.Or(req.OutName, family.ID+"-"+release.ID)
	for _, eng := range r.nodeEngines() {
		if (r.cfg.isWindows && strings.EqualFold(windowsPathBase(eng.DeletePath), dirName)) || (!r.cfg.isWindows && path.Base(strings.TrimRight(eng.DeletePath, "/")) == dirName) {
			return map[string]any{"reused": eng.Name, "path": eng.DeletePath}
		}
	}
	started := time.Now()
	task, apiErr := r.svc.StartNodeDownload(context.Background(), r.nodeID, req)
	if !r.check(apiErr == nil, "StartNodeDownload %s/%s: %+v", family.ID, build.ID, apiErr) {
		return map[string]any{"start_error": apiErr}
	}
	timeout := parseEnvDuration(r.cfg.env("ENGINE_TIMEOUT"), 30*time.Minute)
	dl, ok := r.waitDownload(task.TaskID, timeout)
	if !ok {
		r.fail("engine %s/%s install timed out after %s", family.ID, build.ID, timeout)
		cancelled, cancelErr := r.cancelDownload(task.TaskID)
		return map[string]any{"task_id": task.TaskID, "timeout": timeout.String(), "cancel": cancelled, "cancel_error": cancelErr}
	}
	result := map[string]any{"task": dl, "seconds": int(time.Since(started).Seconds())}
	if dl.State != "done" {
		if !r.cfg.isWindows && build.CanManagedVenvInstallOn(platform) && dl.State == "failed" && isActionableManagedVenvFailure(dl.Error) {
			result["actionable_failure"] = true
			return result
		}
		r.fail("engine %s/%s ended %s: %+v", family.ID, build.ID, dl.State, dl.Error)
		return result
	}
	regName := r.engineRegistered(dl.OutPath)
	result["registered"] = regName
	r.check(regName != "", "engine %s/%s done but %q missing", family.ID, build.ID, dl.OutPath)
	return result
}

func engineRegisteredPathMatch(eng core.EngineAsset, clean string, isWin bool) bool {
	if isWin {
		return windowsPathWithin(eng.Path, clean) || windowsPathWithin(eng.DeletePath, clean)
	}
	return eng.Path == clean || strings.HasPrefix(eng.Path, clean+"/") || eng.DeletePath == clean || strings.HasPrefix(eng.DeletePath, clean+"/")
}

func (r *remoteRealRun) engineRegistered(outPath string) string {
	clean := strings.TrimRight(strings.TrimSpace(outPath), `/\`)
	if clean == "" {
		return ""
	}
	base := path.Base(clean)
	if r.cfg.isWindows {
		base = windowsPathBase(clean)
	}
	for _, eng := range r.recordAssets("assets_after_" + base).Engines {
		if engineRegisteredPathMatch(eng, clean, r.cfg.isWindows) {
			return eng.Name
		}
	}
	return ""
}

func (r *remoteRealRun) cancelEngineInstall() {
	if !r.fullMode() {
		return
	}
	catalog, apiErr := r.svc.EngineCatalogForNode(r.nodeID)
	if !r.check(apiErr == nil, "cancel probe catalog: %+v", apiErr) {
		return
	}
	platform := r.nodePlatform()
	var chosenFam core.EngineFamilyCatalog
	var chosenRel core.EngineRelease
	var chosenBuild core.EnginePlatformBuild
	for _, fam := range catalog {
		if fam.ID == "llama-cpp" {
			for _, rel := range fam.Releases {
				for _, build := range rel.Builds {
					if build.CanDirectDownloadOn(platform) && (chosenBuild.ID == "" || build.TotalBytes() > chosenBuild.TotalBytes()) {
						chosenFam, chosenRel, chosenBuild = fam, rel, build
					}
				}
			}
		}
	}
	const outName = "llama-cpp-cancel-probe"
	if !r.check(chosenBuild.ID != "", "cancel probe: no direct_download llama-cpp for %s", platform) {
		return
	}
	task, apiErr := r.svc.StartNodeDownload(context.Background(), r.nodeID, engineDownloadReq(chosenFam, chosenRel, chosenBuild, platform, outName, " (cancel probe)"))
	if !r.check(apiErr == nil, "cancel probe StartNodeDownload: %+v", apiErr) {
		return
	}
	var progress, final core.RemoteDownloadTask
	var cancelRes any
	var cancelErr *core.ApiError
	cancelled := false
	r.pollNode(3*time.Minute, 200*time.Millisecond, func(snap core.NodeSnapshot) bool {
		for _, dl := range snap.Downloads {
			if dl.TaskID != task.TaskID {
				continue
			}
			if !cancelled && dl.DownloadedBytes > 0 && (dl.State == "downloading" || dl.State == "preparing") {
				progress, cancelled = dl, true
				cancelRes, cancelErr = r.cancelDownload(task.TaskID)
			}
			if dl.State == "cancelled" || dl.State == "done" || dl.State == "failed" {
				final = dl
				return true
			}
		}
		return false
	})
	if !cancelled && final.TaskID == "" {
		cancelRes, cancelErr = r.cancelDownload(task.TaskID)
	}
	r.record("engine_install_cancel", map[string]any{"task_id": task.TaskID, "out_name": outName, "progress": progress, "cancel": cancelRes, "cancel_error": cancelErr, "final": final})
	r.check(progress.DownloadedBytes > 0 && cancelErr == nil && final.State == "cancelled", "cancel probe failed: bytes=%d cancelErr=%+v final=%s", progress.DownloadedBytes, cancelErr, final.State)
	for _, eng := range r.recordAssets("assets_after_cancel").Engines {
		r.check(!strings.Contains(strings.ToLower(eng.Path+eng.DeletePath), strings.ToLower(outName)), "cancelled engine %s still registered", outName)
	}
	if r.check(r.modelsRoot != "", "cancel disk check skipped: modelsRoot empty") {
		p := path.Join(path.Dir(strings.TrimRight(r.modelsRoot, "/")), "engines", outName)
		if r.cfg.isWindows {
			p = windowsPathJoin(windowsPathDir(r.modelsRoot), "engines", outName)
		}
		r.assertRemotePathAbsent("cancel_disk_check_dir", p, "engine")
	}
}

func (r *remoteRealRun) lifecycle() {
	if !r.fullMode() || !r.check(r.target() != "", "%s required for full mode", r.cfg.env("UPGRADE_TARGET")) {
		return
	}
	origVer := r.pingVersion("ping_before_lifecycle")
	if origVer == "" {
		return
	}
	model := r.downloadModel()
	engine, gpuLayers, isCUDA := selectLifecycleLlamaEngine(r.nodeEngines(), r.hasNvidiaGPU)
	if !r.check(model != "" && engine != "", "lifecycle needs model (%q) and engine (%q)", model, engine) {
		return
	}
	serviceID := r.startService(model, engine, gpuLayers, isCUDA)
	if serviceID == "" {
		return
	}
	r.benchmark(model, engine, serviceID)
	if r.cfg.isWindows && !r.stopServiceAndWaitStopped("service_stop_before_upgrade", serviceID) {
		return
	}
	before := r.assetDescriptors("assets_before_upgrade")
	r.runUpgradeCheck("upgrade_missing_version", envOr(r.cfg.env("UPGRADE_MISSING"), defaultRemoteMissingVer), "cli_upgrade_failed", origVer)
	r.runUpgradeCheck("upgrade", r.target(), "", r.target())
	if !r.cfg.isWindows {
		r.check(r.svc.StopTargetServiceAndWait(context.Background(), r.nodeID, serviceID) == nil, "StopTargetServiceAndWait failed")
	}
	r.check(slices.Equal(before, r.assetDescriptors("assets_after_upgrade")), "assets changed across upgrade")
	r.deleteAssets()
}

func (r *remoteRealRun) downloadModel() string {
	candidates := []struct{ source, url string }{
		{core.DownloadSourceModelScope, remoteE2EModelURL},
		{core.DownloadSourceHuggingFace, remoteE2EModelFallbackURL},
	}
	var lastErr string
	for idx, cand := range candidates {
		task, apiErr := r.svc.StartNodeDownload(context.Background(), r.nodeID, core.NodeDownloadStartRequest{
			Kind: "model", Title: path.Base(cand.url), Format: "gguf", Source: cand.source, SourceURL: cand.url, ExpectedSHA256: remoteE2EModelSHA256,
		})
		if apiErr != nil {
			lastErr = fmt.Sprintf("%s start failed: %+v", cand.source, apiErr)
			if idx+1 < len(candidates) {
				r.record("download_fallback_"+cand.source, map[string]any{"source": cand.source, "error": lastErr})
				continue
			}
			r.fail("model download: %s", lastErr)
			return ""
		}
		dl, ok := r.waitDownload(task.TaskID, 20*time.Minute)
		if !ok {
			cancelled, cancelErr := r.cancelDownload(task.TaskID)
			r.record("download_timeout_cleanup_"+task.TaskID, map[string]any{"task_id": task.TaskID, "cancel": cancelled, "error": cancelErr})
			lastErr = fmt.Sprintf("download %s (%s) timed out (cleanup=%+v)", task.TaskID, cand.source, cancelErr)
			if idx+1 < len(candidates) {
				continue
			}
			r.fail("%s", lastErr)
			return ""
		}
		r.record("download_"+task.TaskID, dl)
		if dl.State == "done" {
			for _, m := range r.recordAssets("assets_after_model").Models {
				if m.Available && strings.Contains(strings.ToLower(m.Name), remoteE2EModelMatchToken) {
					return m.Name
				}
			}
			r.fail("downloaded model missing from node models")
			return ""
		}
		lastErr = fmt.Sprintf("download %s (%s) ended %s: %+v", task.TaskID, cand.source, dl.State, dl.Error)
		if idx+1 < len(candidates) {
			r.record("download_fallback_"+cand.source, map[string]any{"source": cand.source, "error": lastErr})
			continue
		}
		r.fail("%s", lastErr)
		return ""
	}
	return ""
}

func (r *remoteRealRun) stopServiceWithDeadline(stage, serviceID string) *core.ApiError {
	ctx, cancel := r.cleanupContext()
	defer cancel()
	apiErr := r.svc.StopTargetServiceAndWait(ctx, r.nodeID, serviceID)
	r.record(stage, map[string]any{"service_id": serviceID, "error": apiErr})
	return apiErr
}

func (r *remoteRealRun) stopServiceAndWaitStopped(stage, serviceID string) bool {
	if !r.check(r.stopServiceWithDeadline(stage, serviceID) == nil, "%s StopTargetServiceAndWait failed", stage) {
		return false
	}
	return r.check(r.pollNode(remoteCleanupTimeout, 250*time.Millisecond, func(snap core.NodeSnapshot) bool {
		for _, st := range snap.Services {
			if st.ServiceID == serviceID && (st.State == "starting" || st.State == "running" || st.State == "stopping") {
				return false
			}
		}
		r.record(stage+"_settled", map[string]any{"service_id": serviceID, "stopped": true})
		return true
	}), "%s: service %s remained active", stage, serviceID)
}

func (r *remoteRealRun) startService(model, engine string, gpuLayers *int, isCUDA bool) string {
	ctx := context.Background()
	started, apiErr := r.svc.StartTargetService(ctx, r.nodeID, core.StandaloneStartRequest{Model: model, Engine: engine, ContextSize: 4096, GPULayers: gpuLayers})
	if !r.check(apiErr == nil, "StartTargetService: %+v", apiErr) {
		return ""
	}
	var outID string
	if !r.pollNode(5*time.Minute, time.Second, func(snap core.NodeSnapshot) bool {
		for _, st := range snap.Services {
			if st.ServiceID != started.ServiceID {
				continue
			}
			if st.State == "running" {
				logs, logErr := r.svc.TargetServiceLogs(ctx, r.nodeID, st.ServiceID, 40)
				r.record("service_running", map[string]any{"service": st, "engine": engine, "cuda": isCUDA, "gpu_layers": gpuLayers, "logs": logs, "logs_error": logErr})
				r.check(logErr == nil && strings.TrimSpace(logs) != "", "service logs unavailable: %v", logErr)
				outID = st.ServiceID
				return true
			}
			if st.State == "failed" {
				r.fail("service %s failed: %+v (cleanup=%+v)", started.ServiceID, st.Error, r.stopServiceWithDeadline("service_failed_cleanup", started.ServiceID))
				return true
			}
		}
		return false
	}) {
		r.fail("service %s timeout (cleanup=%+v)", started.ServiceID, r.stopServiceWithDeadline("service_timeout_cleanup", started.ServiceID))
	}
	return outID
}

func (r *remoteRealRun) benchmark(model, engine, serviceID string) {
	task, apiErr := r.svc.StartNodeCandidateBenchmark(context.Background(), r.nodeID, core.RemoteCandidateBenchmarkRequest{ModelName: model, EngineName: engine, Bundles: []string{"zh-svg-pelican"}, ContextSize: 4096, ReuseServiceID: serviceID})
	if !r.check(apiErr == nil, "StartNodeCandidateBenchmark: %+v", apiErr) {
		return
	}
	if r.pollNode(30*time.Minute, 2*time.Second, func(snap core.NodeSnapshot) bool {
		for _, job := range snap.Jobs {
			if job.Task.TaskId != task.TaskId || (job.Task.State != "done" && job.Task.State != "failed" && job.Task.State != "cancelled") {
				continue
			}
			r.record("benchmark_job", job.Task)
			if r.check(job.Task.State == "done", "benchmark ended %s: %+v", job.Task.State, job.Task.Error) {
				runID := ""
				if job.Task.RunId != nil {
					runID = strings.TrimSpace(*job.Task.RunId)
				}
				r.waitSyncedReport(strings.TrimSpace(job.RemoteReportID), runID)
			}
			return true
		}
		return false
	}) {
		return
	}
	cctx, cancel := r.cleanupContext()
	cancelled, cancelErr := r.svc.CancelNodeBenchmark(cctx, r.nodeID, task.TaskId)
	cancel()
	r.record("benchmark_timeout_cleanup", map[string]any{"task_id": task.TaskId, "cancel": cancelled, "error": cancelErr})
	r.fail("benchmark %s timed out (cleanup=%+v)", task.TaskId, cancelErr)
}

func (r *remoteRealRun) waitSyncedReport(reportID, runID string) {
	if !r.check(reportID != "" || runID != "", "benchmark completed without remote_report_id or run_id") {
		return
	}
	wsPrefix := filepath.Clean(r.workspace) + string(filepath.Separator)
	r.check(poll(2*time.Minute, time.Second, func() bool {
		reports, _ := r.svc.AllReports()
		for _, rep := range reports {
			if !rep.IsRemote || rep.NodeID != r.nodeID || !((reportID != "" && rep.RemoteReportID == reportID) || (runID != "" && slices.Contains(rep.RunIds, runID))) {
				continue
			}
			if r.cfg.isWindows {
				meta, metaErr := r.svc.RemoteReportMetadata(r.nodeID, rep.RemoteReportID)
				r.record("synced_report", map[string]any{"report": rep, "imported_from": "Imported from " + strings.TrimSpace(rep.NodeName), "import_meta": meta, "meta_error": metaErr})
				r.check(strings.TrimSpace(rep.NodeName) != "" && strings.HasPrefix(rep.ReportRef, "remote://"+r.nodeID+"/"), "synced report invalid node_name/ref")
				r.check(metaErr == nil && meta.VerifiedFromRaw && meta.Platform == r.cfg.platform && !meta.ImportedAt.IsZero(), "synced report metadata invalid: %+v %+v", meta, metaErr)
			} else {
				r.record("synced_report", rep)
			}
			r.check(strings.HasPrefix(filepath.Clean(rep.Path), wsPrefix) && rep.VerifiedFromRaw, "synced report path/verification invalid: %+v", rep)
			return true
		}
		return false
	}), "remote report (report_id=%q run_id=%q) not synced", reportID, runID)
}

func (r *remoteRealRun) pingVersion(stage string) string {
	peer, ok := r.hub.Peer(r.nodeID)
	if !r.check(ok, "%s: node peer not connected", stage) {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var ping struct {
		OK                 bool   `json:"ok"`
		CLIVersion         string `json:"cli_version"`
		AutostartInstalled *bool  `json:"autostart_installed"`
	}
	if !r.check(peer.Call(ctx, remote.MethodNodePing, struct{}{}, &ping) == nil, "%s: node.ping failed", stage) {
		return ""
	}
	ver := strings.TrimPrefix(strings.TrimSpace(ping.CLIVersion), "v")
	r.record(stage, map[string]any{"ok": ping.OK, "cli_version": ver, "autostart_installed": ping.AutostartInstalled})
	if !r.check(ping.OK && ver != "", "%s: invalid node.ping ok=%t ver=%q", stage, ping.OK, ver) {
		return ""
	}
	r.check(!(r.cfg.isWindows && ping.AutostartInstalled != nil && *ping.AutostartInstalled && r.fullMode()), "%s: Windows autostart_installed=true", stage)
	return ver
}

func (r *remoteRealRun) assertRemotePathAbsent(stage, remotePath, kind string) {
	ctx, cancel := r.cleanupContext()
	defer cancel()
	apiErr := r.svc.DeleteNodeAsset(ctx, r.nodeID, remotePath, kind)
	r.record(stage, map[string]any{"path": remotePath, "error": apiErr})
	r.check(apiErr != nil && (apiErr.Code == "asset_delete_not_found" || strings.Contains(apiErr.Message, "asset_delete_not_found")), "%s: path %q probe got %+v", stage, remotePath, apiErr)
}

func (r *remoteRealRun) runUpgradeCheck(stage, version, wantErrCode, wantPingVer string) {
	prev := core.Version
	core.Version = version
	defer func() { core.Version = prev }()
	started := time.Now()
	rec, apiErr := r.svc.UpgradeNode(context.Background(), r.nodeID)
	if wantErrCode != "" {
		r.record(stage, apiErr)
		r.check(apiErr != nil && apiErr.Code == wantErrCode, "%s: want %s, got %+v", stage, wantErrCode, apiErr)
		r.check(r.pingVersion(stage+"_ping") == wantPingVer, "%s: ping version mismatch", stage)
		return
	}
	r.record(stage, map[string]any{"record": rec, "error": apiErr, "seconds": int(time.Since(started).Seconds())})
	r.check(apiErr == nil && strings.TrimPrefix(rec.CLIVersion, "v") == version, "upgrade to %s: rec=%+v err=%+v", version, rec, apiErr)
	r.check(r.pingVersion("ping_after_upgrade") == wantPingVer, "post-upgrade ping version mismatch")
}

func (r *remoteRealRun) assetDescriptors(stage string) (items []string) {
	reg := r.recordAssets(stage)
	for _, e := range reg.Engines {
		items = append(items, fmt.Sprintf("engine:%s|path=%s|delete=%s|mode=%s", e.Name, e.Path, e.DeletePath, e.InstallMode))
	}
	for _, m := range reg.Models {
		items = append(items, fmt.Sprintf("model:%s|path=%s|delete=%s|avail=%t", m.Name, m.Path, m.DeletePath, m.Available))
	}
	slices.Sort(items)
	return
}

func (r *remoteRealRun) deleteAssets() {
	if !r.check(r.isIsolatedPath(r.modelsRoot), "refusing delete on non-isolated root=%q", r.modelsRoot) {
		return
	}
	reg, ctx := r.recordAssets("assets_before_delete"), context.Background()
	type item struct{ kind, name, target string }
	var targets, deleted []item
	for _, e := range reg.Engines {
		targets = append(targets, item{"engine", e.Name, e.DeletePath})
	}
	for _, m := range reg.Models {
		targets = append(targets, item{"model", m.Name, cmp.Or(m.DeletePath, m.Path)})
	}
	for _, it := range targets {
		if !r.check(r.isIsolatedPath(it.target), "refusing non-isolated %s %s at %q", it.kind, it.name, it.target) {
			return
		}
		if r.check(r.svc.DeleteNodeAsset(ctx, r.nodeID, it.target, it.kind) == nil, "delete %s %s failed", it.kind, it.name) {
			deleted = append(deleted, it)
		}
	}
	left := r.recordAssets("assets_after_delete")
	r.check(len(left.Engines) == 0 && len(left.Models) == 0, "assets left: engines=%d models=%d", len(left.Engines), len(left.Models))
	for i, it := range deleted {
		r.assertRemotePathAbsent(fmt.Sprintf("delete_disk_check_%d", i), it.target, it.kind)
	}
	if afterSnap, err := r.svc.Node(r.nodeID); err == nil && len(afterSnap.Record.CachedAssetsSnapshot) > 0 {
		var assets struct {
			Roots []struct {
				Path, Kind     string
				DiskUsageBytes int64 `json:"disk_usage_bytes"`
			}
		}
		if json.Unmarshal(afterSnap.Record.CachedAssetsSnapshot, &assets) == nil {
			for _, root := range assets.Roots {
				r.check(root.DiskUsageBytes == 0, "root %s (%s) disk_usage_bytes=%d", root.Kind, root.Path, root.DiskUsageBytes)
			}
		}
	}
}
