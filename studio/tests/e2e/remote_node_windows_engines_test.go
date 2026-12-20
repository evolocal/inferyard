package e2e

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
)

func (r *windowsRealRun) installEngines() {
	catalog, apiErr := r.svc.EngineCatalogForNode(r.nodeID)
	if apiErr != nil {
		r.fail("EngineCatalogForNode: %+v", apiErr)
		return
	}
	snap, _ := r.svc.Node(r.nodeID)
	platform := snap.Record.Platform
	results := map[string]any{}
	installable, cudaAttempted, ninferAttempted := 0, false, false
	seenFamilies := map[string]bool{}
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
				decision := decideRemoteEngineInstall(family.ID, release.ID, build, platform, r.gpu, r.minHeavyVRAMMiB)
				if !decision.Install {
					entry := map[string]any{"reason": decision.Reason}
					if decision.SkippedLowVRAM {
						entry["skipped_low_vram"] = true
						entry["gpu_vram_mib"] = r.gpu.TotalVRAMMiB
						entry["min_heavy_vram_mib"] = r.minHeavyVRAMMiB
					}
					if decision.SkippedNoNvidiaGPU {
						entry["skipped_no_nvidia_gpu"] = true
					}
					if decision.SkippedUnsupportedArch {
						entry["skipped_unsupported_gpu_arch"] = true
					}
					results[family.ID+"/"+release.ID+"/"+build.ID] = entry
					continue
				}
				if family.ID == "llama-cpp" && strings.Contains(strings.ToLower(build.Variant+" "+build.Profile), "cuda") {
					cudaAttempted = true
				}
				if family.ID == "ninfer" {
					ninferAttempted = true
				}
				results[family.ID+"/"+release.ID+"/"+build.ID] = r.installEngine(family, release, build, platform, decision.OutName)
			}
		}
		results[family.ID+"/catalog"] = builds
	}
	r.record("engine_installs", results)
	if installable == 0 {
		r.fail("no installable engine build in catalog for %s", platform)
	}
	if !seenFamilies["llama-cpp"] || !seenFamilies["ninfer"] {
		r.fail("windows/amd64 catalog missing expected families (llama-cpp=%t ninfer=%t)", seenFamilies["llama-cpp"], seenFamilies["ninfer"])
	}
	reg := r.recordAssets("assets_after_engines")
	if r.fullMode() {
		var hasCPU, hasCUDA, hasNinfer bool
		for _, eng := range reg.Engines {
			if isLlamaCPUEngine(eng) {
				hasCPU = true
			}
			if isLlamaCUDAEngine(eng) {
				hasCUDA = true
			}
			if eng.Family == "ninfer" {
				hasNinfer = true
			}
		}
		if !hasCPU {
			r.fail("full mode requires a registered CPU llama-cpp engine on Windows")
		}
		if r.hasNvidiaGPU && (!cudaAttempted || !hasCUDA) {
			r.fail("NVIDIA Windows node requires a registered CUDA 12.4 llama-cpp build (attempted=%t registered=%t)", cudaAttempted, hasCUDA)
		}
		if ninferAttempted && !hasNinfer {
			r.fail("Windows node attempted ninfer install but no ninfer engine registered")
		}
	}
}

func (r *windowsRealRun) installEngine(family core.EngineFamilyCatalog, release core.EngineRelease, build core.EnginePlatformBuild, platform, outName string) map[string]any {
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
		if strings.EqualFold(windowsPathBase(engine.DeletePath), dirName) {
			return map[string]any{"reused": engine.Name, "path": engine.DeletePath}
		}
	}
	started := time.Now()
	task, apiErr := r.svc.StartNodeDownload(context.Background(), r.nodeID, req)
	if apiErr != nil {
		r.fail("StartNodeDownload %s/%s: %+v", family.ID, build.ID, apiErr)
		return map[string]any{"start_error": apiErr}
	}
	timeout := parseEnvDuration("INFERYARD_WINDOWS_ENGINE_TIMEOUT", 30*time.Minute)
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

func (r *windowsRealRun) engineRegistered(outPath string) string {
	clean := strings.TrimRight(strings.TrimSpace(outPath), `/\`)
	if clean == "" {
		return ""
	}
	for _, engine := range r.recordAssets("assets_after_" + windowsPathBase(clean)).Engines {
		if windowsPathWithin(engine.Path, clean) || windowsPathWithin(engine.DeletePath, clean) {
			return engine.Name
		}
	}
	return ""
}

func TestRemoteNodeWindowsEngineSelection(t *testing.T) {
	llamaCPU := core.EnginePlatformBuild{ID: "engine-windows-x64", Platform: "windows/amd64", Variant: "CPU", AcquireMode: core.EngineAcquireDirect}
	llamaCUDA := core.EnginePlatformBuild{ID: "engine-windows-cuda-x64", Platform: "windows/amd64", Variant: "CUDA 12.4", AcquireMode: core.EngineAcquireDirect}
	ninfer40 := core.EnginePlatformBuild{ID: "engine-ninfer-win-cuda-rtx40-x64", Platform: "windows/amd64", Variant: "CUDA 13.2 · RTX 40 (sm_89)", AcquireMode: core.EngineAcquireDirect}
	ninfer50 := core.EnginePlatformBuild{ID: "engine-ninfer-win-cuda-rtx50-x64", Platform: "windows/amd64", Variant: "CUDA 13.2 · RTX 50 (sm_120)", AcquireMode: core.EngineAcquireDirect}
	ninfer20 := core.EnginePlatformBuild{ID: "engine-ninfer-win-cuda-rtx20-x64", Platform: "windows/amd64", Variant: "CUDA 13.2 · RTX 20 (sm_75)", AcquireMode: core.EngineAcquireDirect}

	cpuOnly := remoteGPUProfile{}
	if d := decideRemoteEngineInstall("llama-cpp", "llama-cpp-prism-b10743", llamaCPU, "windows/amd64", cpuOnly, 8192); !d.Install || !strings.HasSuffix(d.OutName, "-cpu") {
		t.Fatalf("CPU-only Windows must install llama-cpp CPU, got %+v", d)
	}
	if d := decideRemoteEngineInstall("llama-cpp", "llama-cpp-prism-b10743", llamaCUDA, "windows/amd64", cpuOnly, 8192); d.Install || !d.SkippedNoNvidiaGPU {
		t.Fatalf("CPU-only Windows must skip llama-cpp CUDA, got %+v", d)
	}
	if d := decideRemoteEngineInstall("ninfer", "ninfer-0.19.ninfer1", ninfer40, "windows/amd64", cpuOnly, 8192); d.Install || !d.SkippedNoNvidiaGPU {
		t.Fatalf("CPU-only Windows must skip ninfer, got %+v", d)
	}

	lowVRAM := remoteGPUProfile{HasNvidiaGPU: true, NvidiaGPUName: "NVIDIA GeForce RTX 2050", ComputeCapability: "8.6", TotalVRAMMiB: 4096}
	if d := decideRemoteEngineInstall("llama-cpp", "llama-cpp-prism-b10743", llamaCUDA, "windows/amd64", lowVRAM, 8192); !d.Install || !strings.HasSuffix(d.OutName, "-cuda") {
		t.Fatalf("low-VRAM Windows NVIDIA must still install llama-cpp CUDA 12.4, got %+v", d)
	}
	if d := decideRemoteEngineInstall("ninfer", "ninfer-0.19.ninfer1", ninfer20, "windows/amd64", lowVRAM, 8192); d.Install || !d.SkippedLowVRAM {
		t.Fatalf("low-VRAM Windows NVIDIA must VRAM-gate ninfer, got %+v", d)
	}

	rtx4090 := remoteGPUProfile{HasNvidiaGPU: true, NvidiaGPUName: "NVIDIA GeForce RTX 4090", ComputeCapability: "8.9", TotalVRAMMiB: 24576}
	if d := decideRemoteEngineInstall("ninfer", "ninfer-0.19.ninfer1", ninfer40, "windows/amd64", rtx4090, 8192); !d.Install {
		t.Fatalf("RTX 4090 must install matching rtx40 ninfer build, got %+v", d)
	}
	if d := decideRemoteEngineInstall("ninfer", "ninfer-0.19.ninfer1", ninfer50, "windows/amd64", rtx4090, 8192); d.Install || !d.SkippedUnsupportedArch {
		t.Fatalf("RTX 4090 must skip non-matching rtx50 ninfer build, got %+v", d)
	}

	rtx4060Laptop := remoteGPUProfile{HasNvidiaGPU: true, NvidiaGPUName: "NVIDIA GeForce RTX 4060 Laptop GPU", ComputeCapability: "8.9", TotalVRAMMiB: 8188}
	if isLowVRAMGPU(rtx4060Laptop, defaultMinHeavyVRAMMiB) {
		t.Fatalf("nominal 8 GiB RTX 4060 Laptop (8188 MiB) must not trigger default %d MiB VRAM gate", defaultMinHeavyVRAMMiB)
	}
	if d := decideRemoteEngineInstall("ninfer", "ninfer-0.19.ninfer1", ninfer40, "windows/amd64", rtx4060Laptop, defaultMinHeavyVRAMMiB); !d.Install {
		t.Fatalf("RTX 4060 Laptop (8188 MiB) must install matching rtx40 ninfer build at default threshold, got %+v", d)
	}

	rtx2060 := remoteGPUProfile{HasNvidiaGPU: true, NvidiaGPUName: "NVIDIA GeForce RTX 2060", ComputeCapability: "7.5", TotalVRAMMiB: 6144}
	if d := decideRemoteEngineInstall("ninfer", "ninfer-0.19.ninfer1", ninfer20, "windows/amd64", rtx2060, 0); !d.Install {
		t.Fatalf("threshold=0 must allow matching rtx20 ninfer build on 6 GiB RTX 2060, got %+v", d)
	}
}
