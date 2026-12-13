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
	installable, cudaAttempted, venvAttempted, venvActionableFailure := 0, false, false, false
	for _, family := range catalog {
		var builds []string
		for _, release := range family.Releases {
			for _, build := range release.Builds {
				builds = append(builds, fmt.Sprintf("%s/%s:%s", release.ID, build.ID, build.AcquireMode))
				if !build.CanDirectDownloadOn(platform) && !build.CanManagedVenvInstallOn(platform) {
					continue
				}
				installable++
				if family.ID == "llama-cpp" && strings.Contains(strings.ToLower(build.Variant+" "+build.Profile), "cuda") {
					cudaAttempted = true
				}
				if build.CanManagedVenvInstallOn(platform) {
					venvAttempted = true
				}
				res := r.installEngine(family, release, build, platform)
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
			if eng.Family == "llama-cpp" && strings.HasSuffix(eng.Distribution, "-cpu") {
				hasCPU = true
			}
			if eng.Family == "llama-cpp" && strings.HasSuffix(eng.Distribution, "-cuda") {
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
		if !venvAttempted || (!hasVenv && !venvActionableFailure) {
			r.fail("full mode requires a managed_venv engine install or actionable failure (attempted=%t registered=%t actionable_failure=%t)", venvAttempted, hasVenv, venvActionableFailure)
		}
	}
}

func (r *linuxRealRun) installEngine(family core.EngineFamilyCatalog, release core.EngineRelease, build core.EnginePlatformBuild, platform string) map[string]any {
	req := core.NodeDownloadStartRequest{
		Kind: "engine", Title: family.Name + " · " + release.Version, Format: family.ModelFormat,
		Source: "github", SourceURL: build.PrimaryURL(), TotalBytes: build.TotalBytes(),
		Family: family.ID, ReleaseID: release.ID, BuildID: build.ID, TargetPlatform: platform,
		InstallMode: string(build.AcquireMode),
	}
	if family.ID == "llama-cpp" {
		variant := strings.ToLower(build.Variant + " " + build.Profile)
		if strings.Contains(variant, "cuda") {
			req.OutName = family.ID + "-" + release.ID + "-cuda"
		} else if platform == "linux/amd64" {
			req.OutName = family.ID + "-" + release.ID + "-cpu"
		}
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
