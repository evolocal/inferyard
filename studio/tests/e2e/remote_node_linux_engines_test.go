package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
)

func isActionableManagedVenvFailure(apiErr *core.ApiError) bool {
	if apiErr == nil {
		return false
	}
	code := strings.TrimSpace(apiErr.Code)
	switch code {
	case "", "remote_rpc_failed", "internal_error":
		return false
	}
	msg := strings.TrimSpace(apiErr.Message)
	if msg == "" {
		return false
	}
	lower := strings.ToLower(msg)
	switch lower {
	case "engine_install_failed", "download_failed", "remote_rpc_failed", "internal_error",
		"calledprocesserror", "worker exited", "io_error", "invalid_input", "preflight_blocked":
		return false
	}
	if strings.HasPrefix(lower, "exit ") {
		return false
	}
	if idx := strings.Index(msg, ":"); idx > 0 && strings.TrimSpace(msg[idx+1:]) == "" {
		return false
	}
	return true
}

func (r *linuxRealRun) installEngines() {
	catalog, apiErr := r.svc.EngineCatalogForNode(r.nodeID)
	if apiErr != nil {
		r.fail("EngineCatalogForNode: %+v", apiErr)
		return
	}
	snap, _ := r.svc.Node(r.nodeID)
	platform := snap.Record.Platform
	results := map[string]any{}
	installable, cudaAttempted, venvAttempted, venvActionableFailure, venvSkippedLowVRAM := 0, false, false, false, false
	for _, family := range catalog {
		var builds []string
		for _, release := range family.Releases {
			for _, build := range release.Builds {
				builds = append(builds, fmt.Sprintf("%s/%s:%s", release.ID, build.ID, build.AcquireMode))
				if !build.CanDirectDownloadOn(platform) && !build.CanManagedVenvInstallOn(platform) {
					continue
				}
				installable++
				decision := decideRemoteEngineInstall(family.ID, release.ID, build, platform, r.gpu, r.minHeavyVRAMMiB)
				if decision.SkippedLowVRAM {
					if build.CanManagedVenvInstallOn(platform) {
						venvSkippedLowVRAM = true
					}
					results[family.ID+"/"+release.ID+"/"+build.ID] = map[string]any{
						"skipped_low_vram":   true,
						"gpu_vram_mib":       r.gpu.TotalVRAMMiB,
						"min_heavy_vram_mib": r.minHeavyVRAMMiB,
						"reason":             decision.Reason,
					}
					continue
				}
				if family.ID == "llama-cpp" && strings.Contains(strings.ToLower(build.Variant+" "+build.Profile), "cuda") {
					cudaAttempted = true
				}
				if build.CanManagedVenvInstallOn(platform) {
					venvAttempted = true
				}
				res := r.installEngine(family, release, build, platform, decision.OutName)
				if build.CanManagedVenvInstallOn(platform) && res["actionable_failure"] == true {
					venvActionableFailure = true
				}
				results[family.ID+"/"+release.ID+"/"+build.ID] = res
			}
		}
		results[family.ID+"/catalog"] = builds
	}
	r.record("engine_installs", results)
	if installable == 0 {
		r.fail("no installable engine build in catalog for %s", platform)
	}
	reg := r.recordAssets("assets_after_engines")
	if r.fullMode() {
		var hasCPU, hasCUDA, hasVenv bool
		for _, eng := range reg.Engines {
			if isLlamaCPUEngine(eng) {
				hasCPU = true
			}
			if isLlamaCUDAEngine(eng) {
				hasCUDA = true
			}
			if eng.InstallMode == "managed_venv" {
				hasVenv = true
			}
		}
		if !hasCPU {
			r.fail("full mode requires a registered CPU llama-cpp engine")
		}
		if r.hasNvidiaGPU && (!cudaAttempted || !hasCUDA) {
			r.fail("NVIDIA node requires a registered CUDA llama-cpp build (attempted=%t registered=%t)", cudaAttempted, hasCUDA)
		}
		if !venvSkippedLowVRAM && (!venvAttempted || (!hasVenv && !venvActionableFailure)) {
			r.fail("full mode requires a managed_venv engine install or actionable failure (attempted=%t registered=%t actionable_failure=%t)", venvAttempted, hasVenv, venvActionableFailure)
		}
	}
}

func (r *linuxRealRun) installEngine(family core.EngineFamilyCatalog, release core.EngineRelease, build core.EnginePlatformBuild, platform, outName string) map[string]any {
	req := core.NodeDownloadStartRequest{
		Kind: "engine", Title: family.Name + " · " + release.Version, Format: family.ModelFormat,
		Source: "github", SourceURL: build.PrimaryURL(), TotalBytes: build.TotalBytes(),
		Family: family.ID, ReleaseID: release.ID, BuildID: build.ID, TargetPlatform: platform,
		InstallMode: string(build.AcquireMode), OutName: outName,
	}
	dirName := req.OutName
	if dirName == "" {
		dirName = family.ID + "-" + release.ID
	}
	snap, _ := r.svc.Node(r.nodeID)
	for _, engine := range core.ProjectNodeRegistry(snap).Engines {
		if path.Base(strings.TrimRight(engine.DeletePath, "/")) == dirName {
			return map[string]any{"reused": engine.Name, "path": engine.DeletePath}
		}
	}
	started := time.Now()
	task, apiErr := r.svc.StartNodeDownload(context.Background(), r.nodeID, req)
	if apiErr != nil {
		r.fail("StartNodeDownload %s/%s: %+v", family.ID, build.ID, apiErr)
		return map[string]any{"start_error": apiErr}
	}
	timeout := parseEnvDuration("INFERYARD_LINUX_ENGINE_TIMEOUT", 30*time.Minute)
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(time.Second) {
		snap, err := r.svc.Node(r.nodeID)
		if err != nil {
			continue
		}
		for _, dl := range snap.Downloads {
			if dl.TaskID != task.TaskID || (dl.State != "done" && dl.State != "failed" && dl.State != "cancelled") {
				continue
			}
			result := map[string]any{"task": dl, "seconds": int(time.Since(started).Seconds())}
			if dl.State != "done" {
				if build.CanManagedVenvInstallOn(platform) && dl.State == "failed" && isActionableManagedVenvFailure(dl.Error) {
					result["actionable_failure"] = true
					return result
				}
				r.fail("engine %s/%s ended %s: %+v", family.ID, build.ID, dl.State, dl.Error)
				return result
			}
			result["registered"] = r.engineRegistered(dl.OutPath)
			if result["registered"] == "" {
				r.fail("engine %s/%s done but %q missing from node engines", family.ID, build.ID, dl.OutPath)
			}
			return result
		}
	}
	r.fail("engine %s/%s install timed out after %s", family.ID, build.ID, timeout)
	cancelCtx, cancel := r.cleanupContext()
	cancelled, apiErr := r.svc.CancelNodeDownload(cancelCtx, r.nodeID, task.TaskID)
	cancel()
	return map[string]any{"task_id": task.TaskID, "timeout": timeout.String(), "cancel": cancelled, "cancel_error": apiErr}
}

func (r *linuxRealRun) engineRegistered(outPath string) string {
	clean := strings.TrimRight(strings.TrimSpace(outPath), "/")
	if clean == "" {
		return ""
	}
	within := func(p string) bool { return p == clean || strings.HasPrefix(p, clean+"/") }
	for _, engine := range r.recordAssets("assets_after_" + path.Base(clean)).Engines {
		if within(engine.Path) || within(engine.DeletePath) {
			return engine.Name
		}
	}
	return ""
}

func TestRemoteNodeVRAMGatingDecision(t *testing.T) {
	omarchySnap := json.RawMessage(`{"hardware":{"gpu":{"status":"observed","devices":[{"index":0,"vendor":"nvidia","name":"NVIDIA GeForce MX150","compute_capability":"6.1","memory_total_bytes":2147483648}]}}}`)
	gpu2G := parseDeviceGPUProfile(omarchySnap)
	if !gpu2G.HasNvidiaGPU || gpu2G.TotalVRAMMiB != 2048 || gpu2G.ComputeCapability != "6.1" {
		t.Fatalf("unexpected 2 GiB GPU profile: %+v", gpu2G)
	}
	if !isLowVRAMGPU(gpu2G, defaultMinHeavyVRAMMiB) {
		t.Fatalf("expected 2048 MiB GPU to trigger low-VRAM gating at %d MiB", defaultMinHeavyVRAMMiB)
	}
	if isLowVRAMGPU(gpu2G, 0) {
		t.Fatalf("expected threshold=0 to disable VRAM gating")
	}

	vllmBuild := core.EnginePlatformBuild{
		ID: "engine-vllm-linux-x64", Platform: "linux/amd64", Variant: "CUDA",
		AcquireMode: core.EngineAcquireManagedVenv, ManagedSpec: &core.EngineManagedVenvSpec{Python: "3.12", Packages: []string{"vllm==0.31.0"}},
	}
	llamaLinuxCUDA := core.EnginePlatformBuild{ID: "engine-linux-cuda-x64", Platform: "linux/amd64", Variant: "CUDA 12.8", AcquireMode: core.EngineAcquireDirect}
	llamaLinuxCPU := core.EnginePlatformBuild{ID: "engine-linux-x64", Platform: "linux/amd64", Variant: "CPU", AcquireMode: core.EngineAcquireDirect}

	if d := decideRemoteEngineInstall("vllm", "vllm-0.31.0", vllmBuild, "linux/amd64", gpu2G, 8192); d.Install || !d.SkippedLowVRAM {
		t.Fatalf("2 GiB Linux node must VRAM-gate vLLM, got %+v", d)
	}
	if d := decideRemoteEngineInstall("llama-cpp", "llama-cpp-prism-b12232", llamaLinuxCUDA, "linux/amd64", gpu2G, 8192); !d.Install || d.SkippedLowVRAM || !strings.HasSuffix(d.OutName, "-cuda") {
		t.Fatalf("2 GiB Linux node must keep llama-cpp CUDA required, got %+v", d)
	}
	if d := decideRemoteEngineInstall("llama-cpp", "llama-cpp-prism-b12232", llamaLinuxCPU, "linux/amd64", gpu2G, 8192); !d.Install || !strings.HasSuffix(d.OutName, "-cpu") {
		t.Fatalf("2 GiB Linux node must install llama-cpp CPU, got %+v", d)
	}
	if d := decideRemoteEngineInstall("vllm", "vllm-0.31.0", vllmBuild, "linux/amd64", gpu2G, 0); !d.Install || d.SkippedLowVRAM {
		t.Fatalf("threshold=0 must disable VRAM gating for vLLM, got %+v", d)
	}

	rtx16G := parseDeviceGPUProfile(json.RawMessage(`{"hardware":{"gpu":{"devices":[{"vendor":"nvidia","name":"NVIDIA GeForce RTX 4080","compute_capability":"8.9","memory_total_bytes":17179869184}]}}}`))
	if rtx16G.TotalVRAMMiB != 16384 || isLowVRAMGPU(rtx16G, 8192) {
		t.Fatalf("16 GiB GPU should not trigger 8 GiB VRAM gate: %+v", rtx16G)
	}
	if d := decideRemoteEngineInstall("vllm", "vllm-0.31.0", vllmBuild, "linux/amd64", rtx16G, 8192); !d.Install || d.SkippedLowVRAM {
		t.Fatalf("16 GiB Linux node must run vLLM, got %+v", d)
	}

	t.Setenv("INFERYARD_LINUX_MIN_HEAVY_VRAM_MIB", "0")
	if got := parseMinHeavyVRAMMiB("INFERYARD_LINUX_MIN_HEAVY_VRAM_MIB", defaultMinHeavyVRAMMiB); got != 0 {
		t.Fatalf("parseMinHeavyVRAMMiB(0) = %d, want 0", got)
	}
	t.Setenv("INFERYARD_LINUX_MIN_HEAVY_VRAM_MIB", "4096")
	if got := parseMinHeavyVRAMMiB("INFERYARD_LINUX_MIN_HEAVY_VRAM_MIB", defaultMinHeavyVRAMMiB); got != 4096 {
		t.Fatalf("parseMinHeavyVRAMMiB(4096) = %d, want 4096", got)
	}
	t.Setenv("INFERYARD_LINUX_MIN_HEAVY_VRAM_MIB", "not-a-number")
	if got := parseMinHeavyVRAMMiB("INFERYARD_LINUX_MIN_HEAVY_VRAM_MIB", defaultMinHeavyVRAMMiB); got != defaultMinHeavyVRAMMiB {
		t.Fatalf("parseMinHeavyVRAMMiB(invalid) = %d, want %d", got, defaultMinHeavyVRAMMiB)
	}

	engs := []core.EngineAsset{
		{Name: "llama-cpp · prism-b12232-cpu", Family: "llama-cpp", Distribution: "prism-b12232-cpu"},
		{Name: "llama-cpp · prism-b12232-cuda", Family: "llama-cpp", Distribution: "prism-b12232-cuda"},
	}
	if name, ngl, isCUDA := selectLifecycleLlamaEngine(engs, true); !isCUDA || name != engs[1].Name || ngl == nil || *ngl != 999 {
		t.Fatalf("NVIDIA node must select CUDA engine with -ngl 999, got name=%q ngl=%v cuda=%t", name, ngl, isCUDA)
	}
	if name, ngl, isCUDA := selectLifecycleLlamaEngine(engs, false); isCUDA || name != engs[0].Name || ngl != nil {
		t.Fatalf("CPU-only node must select CPU engine without GPU layers, got name=%q ngl=%v cuda=%t", name, ngl, isCUDA)
	}
}
