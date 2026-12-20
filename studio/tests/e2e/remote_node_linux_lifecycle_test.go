package e2e

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"inferyard/studio/internal/core"
)

const (
	linuxE2EModelURL           = "https://huggingface.co/unsloth/SmolLM2-135M-Instruct-GGUF/blob/9e6855bc4be717fca1ef21360a1db4b29d5c559a/SmolLM2-135M-Instruct-Q4_K_M.gguf"
	defaultLinuxIsolatedPrefix = "/tmp/inferyard-e2e/"
	defaultLinuxMissingCLIVer  = "0.0.99"
	linuxCleanupTimeout        = 30 * time.Second
)

func (r *linuxRealRun) fullMode() bool {
	return strings.TrimSpace(os.Getenv("INFERYARD_LINUX_E2E_FULL")) == "1"
}

func (r *linuxRealRun) cleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), linuxCleanupTimeout)
}

func (r *linuxRealRun) isolatedPrefix() string {
	prefix := strings.TrimSpace(os.Getenv("INFERYARD_LINUX_ISOLATED_PREFIX"))
	if prefix == "" {
		prefix = defaultLinuxIsolatedPrefix
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return prefix
}

func (r *linuxRealRun) isIsolatedPath(p string) bool {
	cleaned := path.Clean(strings.TrimSpace(p))
	prefix := r.isolatedPrefix()
	return cleaned == strings.TrimSuffix(prefix, "/") || strings.HasPrefix(cleaned+"/", prefix)
}

func (r *linuxRealRun) cancelEngineInstall() {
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
	var chosenFamily core.EngineFamilyCatalog
	var chosenRelease core.EngineRelease
	var chosenBuild core.EnginePlatformBuild
	for _, family := range catalog {
		if family.ID != "llama-cpp" {
			continue
		}
		for _, release := range family.Releases {
			for _, build := range release.Builds {
				if !build.CanDirectDownloadOn(platform) {
					continue
				}
				if chosenBuild.ID == "" || build.TotalBytes() > chosenBuild.TotalBytes() {
					chosenFamily, chosenRelease, chosenBuild = family, release, build
				}
			}
		}
	}
	if chosenBuild.ID == "" {
		r.fail("cancel probe: no direct_download llama-cpp build for %s", platform)
		return
	}
	const outName = "llama-cpp-cancel-probe"
	req := core.NodeDownloadStartRequest{
		Kind: "engine", Title: chosenFamily.Name + " · " + chosenRelease.Version + " (cancel probe)",
		Format: chosenFamily.ModelFormat, Source: "github", SourceURL: chosenBuild.PrimaryURL(),
		TotalBytes: chosenBuild.TotalBytes(), Family: chosenFamily.ID, ReleaseID: chosenRelease.ID,
		BuildID: chosenBuild.ID, TargetPlatform: platform, InstallMode: string(chosenBuild.AcquireMode),
		OutName: outName,
	}
	task, apiErr := r.svc.StartNodeDownload(context.Background(), r.nodeID, req)
	if apiErr != nil {
		r.fail("cancel probe StartNodeDownload: %+v", apiErr)
		return
	}
	var progress, final core.RemoteDownloadTask
	var cancelRes any
	var cancelErr *core.ApiError
	cancelled := false
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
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
				cancelCtx, cancel := r.cleanupContext()
				cancelRes, cancelErr = r.svc.CancelNodeDownload(cancelCtx, r.nodeID, task.TaskID)
				cancel()
				cancelled = true
			}
			if dl.State == "cancelled" || dl.State == "done" || dl.State == "failed" {
				final = dl
				break
			}
		}
		if final.TaskID != "" {
			break
		}
	}
	if !cancelled && final.TaskID == "" {
		cancelCtx, cancel := r.cleanupContext()
		cancelRes, cancelErr = r.svc.CancelNodeDownload(cancelCtx, r.nodeID, task.TaskID)
		cancel()
	}
	r.record("engine_install_cancel", map[string]any{
		"task_id": task.TaskID, "out_name": outName, "progress": progress,
		"cancel": cancelRes, "cancel_error": cancelErr, "final": final,
	})
	if progress.DownloadedBytes == 0 {
		r.fail("cancel probe observed no download progress before completion (%s)", final.State)
	}
	if cancelErr != nil {
		r.fail("cancel probe CancelNodeDownload: %+v", cancelErr)
	}
	if final.State != "cancelled" {
		r.fail("cancel probe ended %s, want cancelled", final.State)
	}
	for _, eng := range r.recordAssets("assets_after_cancel").Engines {
		if strings.Contains(eng.Path, outName) || strings.Contains(eng.DeletePath, outName) {
			r.fail("cancelled engine %s still registered after cancel", outName)
		}
	}
	if r.modelsRoot == "" {
		r.fail("cancel disk check skipped: live primary model root is empty")
		return
	}
	enginesDir := path.Join(path.Dir(strings.TrimRight(r.modelsRoot, "/")), "engines")
	r.assertRemotePathAbsent("cancel_disk_check_dir", path.Join(enginesDir, outName), "engine")
}

func (r *linuxRealRun) lifecycle() {
	if !r.fullMode() {
		return
	}
	if r.target() == "" {
		r.fail("INFERYARD_LINUX_UPGRADE_TARGET is required for full mode")
		return
	}
	origVersion := r.pingVersion("ping_before_lifecycle")
	if origVersion == "" {
		return
	}
	model := r.downloadModel()
	engine, gpuLayers, isCUDA := r.lifecycleEngine()
	if model == "" || engine == "" {
		wantKind := "CPU"
		if r.hasNvidiaGPU {
			wantKind = "CUDA"
		}
		r.fail("lifecycle needs a model (%q) and a %s llama.cpp engine (%q)", model, wantKind, engine)
		return
	}
	serviceID := r.startService(model, engine, gpuLayers, isCUDA)
	if serviceID == "" {
		return
	}
	r.benchmark(model, engine, serviceID)
	before := r.assetDescriptors("assets_before_upgrade")
	missing := strings.TrimSpace(os.Getenv("INFERYARD_LINUX_UPGRADE_MISSING"))
	if missing == "" {
		missing = defaultLinuxMissingCLIVer
	}
	r.expectUpgradeError("upgrade_missing_version", missing, "cli_upgrade_failed", origVersion)
	// Control v2 inferyardd supports zero-downtime hot upgrade while standalone services remain running;
	// verify the upgraded node adopts the running service and can still stop it cleanly afterwards.
	r.upgrade()
	if apiErr := r.svc.StopTargetServiceAndWait(context.Background(), r.nodeID, serviceID); apiErr != nil {
		r.fail("StopTargetServiceAndWait: %+v", apiErr)
	}
	if after := r.assetDescriptors("assets_after_upgrade"); !slices.Equal(before, after) {
		r.fail("assets changed across upgrade: before=%v after=%v", before, after)
	}
	r.deleteAssets()
}

func (r *linuxRealRun) downloadModel() string {
	req := core.NodeDownloadStartRequest{
		Kind: "model", Title: path.Base(linuxE2EModelURL), Format: "gguf", Source: "huggingface", SourceURL: linuxE2EModelURL,
	}
	task, apiErr := r.svc.StartNodeDownload(context.Background(), r.nodeID, req)
	if apiErr != nil {
		r.fail("model download: %+v", apiErr)
		return ""
	}
	if !r.waitDownload(task.TaskID, 20*time.Minute) {
		return ""
	}
	for _, m := range r.recordAssets("assets_after_model").Models {
		if m.Available && strings.Contains(m.Name, "SmolLM2") {
			return m.Name
		}
	}
	r.fail("downloaded model missing from node models")
	return ""
}

func (r *linuxRealRun) waitDownload(taskID string, timeout time.Duration) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(time.Second) {
		snap, _ := r.svc.Node(r.nodeID)
		for _, dl := range snap.Downloads {
			if dl.TaskID == taskID && (dl.State == "done" || dl.State == "failed" || dl.State == "cancelled") {
				r.record("download_"+taskID, dl)
				if dl.State != "done" {
					r.fail("download %s ended %s: %+v", taskID, dl.State, dl.Error)
				}
				return dl.State == "done"
			}
		}
	}
	cancelCtx, cancel := r.cleanupContext()
	cancelled, cancelErr := r.svc.CancelNodeDownload(cancelCtx, r.nodeID, taskID)
	cancel()
	r.record("download_timeout_cleanup_"+taskID, map[string]any{"task_id": taskID, "cancel": cancelled, "error": cancelErr})
	r.fail("download %s timed out (cleanup error=%+v)", taskID, cancelErr)
	return false
}

func (r *linuxRealRun) lifecycleEngine() (string, *int, bool) {
	snap, _ := r.svc.Node(r.nodeID)
	return selectLifecycleLlamaEngine(core.ProjectNodeRegistry(snap).Engines, r.hasNvidiaGPU)
}

func (r *linuxRealRun) stopServiceWithDeadline(stage, serviceID string) *core.ApiError {
	ctx, cancel := r.cleanupContext()
	apiErr := r.svc.StopTargetServiceAndWait(ctx, r.nodeID, serviceID)
	cancel()
	r.record(stage, map[string]any{"service_id": serviceID, "error": apiErr})
	return apiErr
}

func (r *linuxRealRun) startService(model, engine string, gpuLayers *int, isCUDA bool) string {
	ctx := context.Background()
	started, apiErr := r.svc.StartTargetService(ctx, r.nodeID, core.StandaloneStartRequest{
		Model: model, Engine: engine, ContextSize: 4096, GPULayers: gpuLayers,
	})
	if apiErr != nil {
		r.fail("StartTargetService: %+v", apiErr)
		return ""
	}
	for deadline := time.Now().Add(5 * time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
		snap, _ := r.svc.Node(r.nodeID)
		for _, st := range snap.Services {
			if st.ServiceID != started.ServiceID {
				continue
			}
			if st.State == "running" {
				logs, logErr := r.svc.TargetServiceLogs(ctx, r.nodeID, st.ServiceID, 40)
				r.record("service_running", map[string]any{
					"service": st, "engine": engine, "cuda": isCUDA, "gpu_layers": gpuLayers,
					"logs": logs, "logs_error": logErr,
				})
				if logErr != nil || strings.TrimSpace(logs) == "" {
					r.fail("service logs unavailable: %v", logErr)
				}
				return st.ServiceID
			}
			if st.State == "failed" {
				stopErr := r.stopServiceWithDeadline("service_failed_cleanup", started.ServiceID)
				r.fail("service %s failed: %+v (cleanup error=%+v)", started.ServiceID, st.Error, stopErr)
				return ""
			}
		}
	}
	stopErr := r.stopServiceWithDeadline("service_timeout_cleanup", started.ServiceID)
	r.fail("service %s did not reach running (cleanup error=%+v)", started.ServiceID, stopErr)
	return ""
}

func (r *linuxRealRun) benchmark(model, engine, serviceID string) {
	task, apiErr := r.svc.StartNodeCandidateBenchmark(context.Background(), r.nodeID, core.RemoteCandidateBenchmarkRequest{
		ModelName: model, EngineName: engine, Bundles: []string{"zh-svg-pelican"}, ContextSize: 4096, ReuseServiceID: serviceID,
	})
	if apiErr != nil {
		r.fail("StartNodeCandidateBenchmark: %+v", apiErr)
		return
	}
	for deadline := time.Now().Add(30 * time.Minute); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		snap, _ := r.svc.Node(r.nodeID)
		for _, job := range snap.Jobs {
			if job.Task.TaskId != task.TaskId || (job.Task.State != "done" && job.Task.State != "failed" && job.Task.State != "cancelled") {
				continue
			}
			r.record("benchmark_job", job.Task)
			if job.Task.State != "done" {
				r.fail("benchmark ended %s: %+v", job.Task.State, job.Task.Error)
				return
			}
			runID := ""
			if job.Task.RunId != nil {
				runID = strings.TrimSpace(*job.Task.RunId)
			}
			r.waitSyncedReport(strings.TrimSpace(job.RemoteReportID), runID)
			return
		}
	}
	cancelCtx, cancel := r.cleanupContext()
	cancelled, cancelErr := r.svc.CancelNodeBenchmark(cancelCtx, r.nodeID, task.TaskId)
	cancel()
	r.record("benchmark_timeout_cleanup", map[string]any{"task_id": task.TaskId, "cancel": cancelled, "error": cancelErr})
	r.fail("benchmark %s timed out (cleanup error=%+v)", task.TaskId, cancelErr)
}

func (r *linuxRealRun) waitSyncedReport(reportID, runID string) {
	if reportID == "" && runID == "" {
		r.fail("benchmark completed without remote_report_id or run_id")
		return
	}
	wsPrefix := filepath.Clean(r.workspace) + string(filepath.Separator)
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
		reports, _ := r.svc.AllReports()
		for _, rep := range reports {
			if !rep.IsRemote || rep.NodeID != r.nodeID {
				continue
			}
			matched := (reportID != "" && rep.RemoteReportID == reportID) || (runID != "" && slices.Contains(rep.RunIds, runID))
			if !matched {
				continue
			}
			r.record("synced_report", rep)
			if !strings.HasPrefix(filepath.Clean(rep.Path), wsPrefix) {
				r.fail("synced report path %q escaped isolated Hub workspace %q", rep.Path, r.workspace)
			}
			if !rep.VerifiedFromRaw {
				r.fail("synced report %s is not verified from raw evidence", rep.ReportId)
			}
			return
		}
	}
	r.fail("remote report (report_id=%q run_id=%q) was not synced to the Hub", reportID, runID)
}
