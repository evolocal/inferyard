package e2e

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"inferyard/studio/internal/core"
)

func isActionableManagedVenvFailure(apiErr *core.ApiError) bool {
	if apiErr == nil {
		return false
	}
	switch strings.TrimSpace(apiErr.Code) {
	case "", "remote_rpc_failed", "internal_error":
		return false
	}
	msg := strings.TrimSpace(apiErr.Message)
	lower := strings.ToLower(msg)
	if msg == "" || strings.HasPrefix(lower, "exit ") {
		return false
	}
	switch lower {
	case "engine_install_failed", "download_failed", "remote_rpc_failed", "internal_error",
		"calledprocesserror", "worker exited", "io_error", "invalid_input", "preflight_blocked":
		return false
	}
	if idx := strings.Index(msg, ":"); idx > 0 && strings.TrimSpace(msg[idx+1:]) == "" {
		return false
	}
	return true
}

func (r *remoteRealRun) installEngines() {
	catalog, apiErr := r.svc.EngineCatalogForNode(r.nodeID)
	if apiErr != nil {
		r.fail("EngineCatalogForNode: %+v", apiErr)
		return
	}
	snap, _ := r.svc.Node(r.nodeID)
	platform := snap.Record.Platform
	results, seenFamilies := map[string]any{}, map[string]bool{}
	installable, cudaAttempted, venvAttempted, venvActionableFailure, venvSkippedLowVRAM, ninferAttempted := 0, false, false, false, false, false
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
				d := decideRemoteEngineInstall(family.ID, release.ID, build, platform, r.gpu, r.minHeavyVRAMMiB)
				if !d.Install {
					entry := map[string]any{"reason": d.Reason}
					if d.SkippedLowVRAM {
						if build.CanManagedVenvInstallOn(platform) {
							venvSkippedLowVRAM = true
						}
						entry["skipped_low_vram"], entry["gpu_vram_mib"], entry["min_heavy_vram_mib"] = true, r.gpu.TotalVRAMMiB, r.minHeavyVRAMMiB
					}
					if d.SkippedNoNvidiaGPU {
						entry["skipped_no_nvidia_gpu"] = true
					}
					if d.SkippedUnsupportedArch {
						entry["skipped_unsupported_gpu_arch"] = true
					}
					results[family.ID+"/"+release.ID+"/"+build.ID] = entry
					continue
				}
				if family.ID == "llama-cpp" && strings.Contains(strings.ToLower(build.Variant+" "+build.Profile), "cuda") {
					cudaAttempted = true
				}
				if build.CanManagedVenvInstallOn(platform) {
					venvAttempted = true
				}
				if family.ID == "ninfer" {
					ninferAttempted = true
				}
				res := r.installEngine(family, release, build, platform, d.OutName)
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
	if r.cfg.isWindows && (!seenFamilies["llama-cpp"] || !seenFamilies["ninfer"]) {
		r.fail("windows/amd64 catalog missing expected families (llama-cpp=%t ninfer=%t)", seenFamilies["llama-cpp"], seenFamilies["ninfer"])
	}
	reg := r.recordAssets("assets_after_engines")
	if r.fullMode() {
		var hasCPU, hasCUDA, hasVenv, hasNinfer bool
		for _, eng := range reg.Engines {
			hasCPU = hasCPU || isLlamaCPUEngine(eng)
			hasCUDA = hasCUDA || isLlamaCUDAEngine(eng)
			hasVenv = hasVenv || eng.InstallMode == "managed_venv"
			hasNinfer = hasNinfer || eng.Family == "ninfer"
		}
		if !hasCPU {
			r.fail("full mode requires a registered CPU llama-cpp engine")
		}
		if r.hasNvidiaGPU && (!cudaAttempted || !hasCUDA) {
			r.fail("NVIDIA node requires a registered CUDA llama-cpp build (attempted=%t registered=%t)", cudaAttempted, hasCUDA)
		}
		if !r.cfg.isWindows && !venvSkippedLowVRAM && (!venvAttempted || (!hasVenv && !venvActionableFailure)) {
			r.fail("full mode requires a managed_venv engine install or actionable failure (attempted=%t registered=%t actionable_failure=%t)", venvAttempted, hasVenv, venvActionableFailure)
		}
		if r.cfg.isWindows && ninferAttempted && !hasNinfer {
			r.fail("Windows node attempted ninfer install but no ninfer engine registered")
		}
	}
}

func (r *remoteRealRun) installEngine(family core.EngineFamilyCatalog, release core.EngineRelease, build core.EnginePlatformBuild, platform, outName string) map[string]any {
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
	for _, eng := range core.ProjectNodeRegistry(snap).Engines {
		var matched bool
		if r.cfg.isWindows {
			matched = strings.EqualFold(windowsPathBase(eng.DeletePath), dirName)
		} else {
			matched = path.Base(strings.TrimRight(eng.DeletePath, "/")) == dirName
		}
		if matched {
			return map[string]any{"reused": eng.Name, "path": eng.DeletePath}
		}
	}
	started := time.Now()
	task, apiErr := r.svc.StartNodeDownload(context.Background(), r.nodeID, req)
	if apiErr != nil {
		r.fail("StartNodeDownload %s/%s: %+v", family.ID, build.ID, apiErr)
		return map[string]any{"start_error": apiErr}
	}
	timeout := parseEnvDuration(r.cfg.engineTimeoutEnv, 30*time.Minute)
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
				if !r.cfg.isWindows && build.CanManagedVenvInstallOn(platform) && dl.State == "failed" && isActionableManagedVenvFailure(dl.Error) {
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
		var ok bool
		if r.cfg.isWindows {
			ok = windowsPathWithin(eng.Path, clean) || windowsPathWithin(eng.DeletePath, clean)
		} else {
			within := func(p string) bool { return p == clean || strings.HasPrefix(p, clean+"/") }
			ok = within(eng.Path) || within(eng.DeletePath)
		}
		if ok {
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
	if apiErr != nil {
		r.fail("cancel probe catalog: %+v", apiErr)
		return
	}
	snap, _ := r.svc.Node(r.nodeID)
	platform := snap.Record.Platform
	var chosenFam core.EngineFamilyCatalog
	var chosenRel core.EngineRelease
	var chosenBuild core.EnginePlatformBuild
	for _, fam := range catalog {
		if fam.ID != "llama-cpp" {
			continue
		}
		for _, rel := range fam.Releases {
			for _, build := range rel.Builds {
				if build.CanDirectDownloadOn(platform) && (chosenBuild.ID == "" || build.TotalBytes() > chosenBuild.TotalBytes()) {
					chosenFam, chosenRel, chosenBuild = fam, rel, build
				}
			}
		}
	}
	if chosenBuild.ID == "" {
		r.fail("cancel probe: no direct_download llama-cpp build for %s", platform)
		return
	}
	const outName = "llama-cpp-cancel-probe"
	task, apiErr := r.svc.StartNodeDownload(context.Background(), r.nodeID, core.NodeDownloadStartRequest{
		Kind: "engine", Title: chosenFam.Name + " · " + chosenRel.Version + " (cancel probe)",
		Format: chosenFam.ModelFormat, Source: "github", SourceURL: chosenBuild.PrimaryURL(),
		TotalBytes: chosenBuild.TotalBytes(), Family: chosenFam.ID, ReleaseID: chosenRel.ID,
		BuildID: chosenBuild.ID, TargetPlatform: platform, InstallMode: string(chosenBuild.AcquireMode), OutName: outName,
	})
	if apiErr != nil {
		r.fail("cancel probe StartNodeDownload: %+v", apiErr)
		return
	}
	var progress, final core.RemoteDownloadTask
	var cancelRes any
	var cancelErr *core.ApiError
	cancelled := false
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline) && final.TaskID == ""; time.Sleep(200 * time.Millisecond) {
		snap, err := r.svc.Node(r.nodeID)
		if err != nil {
			continue
		}
		for _, dl := range snap.Downloads {
			if dl.TaskID != task.TaskID {
				continue
			}
			if !cancelled && dl.DownloadedBytes > 0 && (dl.State == "downloading" || dl.State == "preparing") {
				progress = dl
				cctx, cancel := r.cleanupContext()
				cancelRes, cancelErr = r.svc.CancelNodeDownload(cctx, r.nodeID, task.TaskID)
				cancel()
				cancelled = true
			}
			if dl.State == "cancelled" || dl.State == "done" || dl.State == "failed" {
				final = dl
				break
			}
		}
	}
	if !cancelled && final.TaskID == "" {
		cctx, cancel := r.cleanupContext()
		cancelRes, cancelErr = r.svc.CancelNodeDownload(cctx, r.nodeID, task.TaskID)
		cancel()
	}
	r.record("engine_install_cancel", map[string]any{"task_id": task.TaskID, "out_name": outName, "progress": progress, "cancel": cancelRes, "cancel_error": cancelErr, "final": final})
	if progress.DownloadedBytes == 0 {
		r.fail("cancel probe observed no download progress before completion (%s)", final.State)
	}
	if cancelErr != nil {
		r.fail("cancel probe CancelNodeDownload: %+v", cancelErr)
	}
	if final.State != "cancelled" {
		r.fail("cancel probe ended %s, want cancelled", final.State)
	}
	needle := strings.ToLower(outName)
	for _, eng := range r.recordAssets("assets_after_cancel").Engines {
		if strings.Contains(strings.ToLower(eng.Path), needle) || strings.Contains(strings.ToLower(eng.DeletePath), needle) {
			r.fail("cancelled engine %s still registered after cancel", outName)
		}
	}
	if r.modelsRoot == "" {
		r.fail("cancel disk check skipped: live primary model root is empty")
		return
	}
	if r.cfg.isWindows {
		r.assertRemotePathAbsent("cancel_disk_check_dir", windowsPathJoin(windowsPathDir(r.modelsRoot), "engines", outName), "engine")
	} else {
		r.assertRemotePathAbsent("cancel_disk_check_dir", path.Join(path.Dir(strings.TrimRight(r.modelsRoot, "/")), "engines", outName), "engine")
	}
}
