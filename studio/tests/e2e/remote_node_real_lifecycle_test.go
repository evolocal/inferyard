package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/remote"
)

const (
	remoteE2EModelURL       = "https://huggingface.co/unsloth/SmolLM2-135M-Instruct-GGUF/blob/9e6855bc4be717fca1ef21360a1db4b29d5c559a/SmolLM2-135M-Instruct-Q4_K_M.gguf"
	defaultRemoteMissingVer = "0.0.99"
	remoteCleanupTimeout    = 30 * time.Second
)

func (r *remoteRealRun) cleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), remoteCleanupTimeout)
}

func (r *remoteRealRun) lifecycle() {
	if !r.fullMode() {
		return
	}
	if r.target() == "" {
		r.fail("%s is required for full mode", r.cfg.upgradeTargetEnv)
		return
	}
	origVer := r.pingVersion("ping_before_lifecycle")
	if origVer == "" {
		return
	}
	model := r.downloadModel()
	snap, _ := r.svc.Node(r.nodeID)
	engine, gpuLayers, isCUDA := selectLifecycleLlamaEngine(core.ProjectNodeRegistry(snap).Engines, r.hasNvidiaGPU)
	if model == "" || engine == "" {
		r.fail("lifecycle needs a model (%q) and a llama.cpp engine (%q)", model, engine)
		return
	}
	serviceID := r.startService(model, engine, gpuLayers, isCUDA)
	if serviceID == "" {
		return
	}
	r.benchmark(model, engine, serviceID)
	if r.cfg.isWindows {
		// Release file handles on Windows before upgrade and deletion (avoids os error 32).
		if !r.stopServiceAndWaitStopped("service_stop_before_upgrade", serviceID) {
			return
		}
	}
	before := r.assetDescriptors("assets_before_upgrade")
	missing := strings.TrimSpace(os.Getenv(r.cfg.upgradeMissEnv))
	if missing == "" {
		missing = defaultRemoteMissingVer
	}
	r.expectUpgradeError("upgrade_missing_version", missing, "cli_upgrade_failed", origVer)
	r.upgrade()
	if !r.cfg.isWindows {
		if apiErr := r.svc.StopTargetServiceAndWait(context.Background(), r.nodeID, serviceID); apiErr != nil {
			r.fail("StopTargetServiceAndWait: %+v", apiErr)
		}
	}
	if after := r.assetDescriptors("assets_after_upgrade"); !slices.Equal(before, after) {
		r.fail("assets changed across upgrade: before=%v after=%v", before, after)
	}
	r.deleteAssets()
}

func (r *remoteRealRun) downloadModel() string {
	task, apiErr := r.svc.StartNodeDownload(context.Background(), r.nodeID, core.NodeDownloadStartRequest{
		Kind: "model", Title: path.Base(remoteE2EModelURL), Format: "gguf", Source: "huggingface", SourceURL: remoteE2EModelURL,
	})
	if apiErr != nil {
		r.fail("model download: %+v", apiErr)
		return ""
	}
	for deadline := time.Now().Add(20 * time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
		snap, _ := r.svc.Node(r.nodeID)
		for _, dl := range snap.Downloads {
			if dl.TaskID == task.TaskID && (dl.State == "done" || dl.State == "failed" || dl.State == "cancelled") {
				r.record("download_"+task.TaskID, dl)
				if dl.State != "done" {
					r.fail("download %s ended %s: %+v", task.TaskID, dl.State, dl.Error)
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
		}
	}
	cctx, cancel := r.cleanupContext()
	cancelled, cancelErr := r.svc.CancelNodeDownload(cctx, r.nodeID, task.TaskID)
	cancel()
	r.record("download_timeout_cleanup_"+task.TaskID, map[string]any{"task_id": task.TaskID, "cancel": cancelled, "error": cancelErr})
	r.fail("download %s timed out (cleanup error=%+v)", task.TaskID, cancelErr)
	return ""
}

func (r *remoteRealRun) stopServiceWithDeadline(stage, serviceID string) *core.ApiError {
	ctx, cancel := r.cleanupContext()
	apiErr := r.svc.StopTargetServiceAndWait(ctx, r.nodeID, serviceID)
	cancel()
	r.record(stage, map[string]any{"service_id": serviceID, "error": apiErr})
	return apiErr
}

func (r *remoteRealRun) stopServiceAndWaitStopped(stage, serviceID string) bool {
	if apiErr := r.stopServiceWithDeadline(stage, serviceID); apiErr != nil {
		r.fail("%s StopTargetServiceAndWait: %+v", stage, apiErr)
		return false
	}
	for deadline := time.Now().Add(remoteCleanupTimeout); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		snap, err := r.svc.Node(r.nodeID)
		if err != nil {
			continue
		}
		active := false
		for _, st := range snap.Services {
			if st.ServiceID == serviceID && (st.State == "starting" || st.State == "running" || st.State == "stopping") {
				active = true
				break
			}
		}
		if !active {
			r.record(stage+"_settled", map[string]any{"service_id": serviceID, "stopped": true})
			return true
		}
	}
	r.fail("%s: service %s remained active after %s", stage, serviceID, remoteCleanupTimeout)
	return false
}

func (r *remoteRealRun) startService(model, engine string, gpuLayers *int, isCUDA bool) string {
	ctx := context.Background()
	started, apiErr := r.svc.StartTargetService(ctx, r.nodeID, core.StandaloneStartRequest{Model: model, Engine: engine, ContextSize: 4096, GPULayers: gpuLayers})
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
				r.record("service_running", map[string]any{"service": st, "engine": engine, "cuda": isCUDA, "gpu_layers": gpuLayers, "logs": logs, "logs_error": logErr})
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

func (r *remoteRealRun) benchmark(model, engine, serviceID string) {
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
	cctx, cancel := r.cleanupContext()
	cancelled, cancelErr := r.svc.CancelNodeBenchmark(cctx, r.nodeID, task.TaskId)
	cancel()
	r.record("benchmark_timeout_cleanup", map[string]any{"task_id": task.TaskId, "cancel": cancelled, "error": cancelErr})
	r.fail("benchmark %s timed out (cleanup error=%+v)", task.TaskId, cancelErr)
}

func (r *remoteRealRun) waitSyncedReport(reportID, runID string) {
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
			if !((reportID != "" && rep.RemoteReportID == reportID) || (runID != "" && slices.Contains(rep.RunIds, runID))) {
				continue
			}
			if r.cfg.isWindows {
				meta, metaErr := r.svc.RemoteReportMetadata(r.nodeID, rep.RemoteReportID)
				r.record("synced_report", map[string]any{"report": rep, "imported_from": "Imported from " + strings.TrimSpace(rep.NodeName), "import_meta": meta, "meta_error": metaErr})
				if strings.TrimSpace(rep.NodeName) == "" || !strings.HasPrefix(rep.ReportRef, "remote://"+r.nodeID+"/") {
					r.fail("synced report %s invalid node_name/ref", rep.ReportId)
				}
				if metaErr != nil || !meta.VerifiedFromRaw || meta.Platform != r.cfg.platform || meta.ImportedAt.IsZero() {
					r.fail("synced report import metadata invalid: meta=%+v err=%+v", meta, metaErr)
				}
			} else {
				r.record("synced_report", rep)
			}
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

func (r *remoteRealRun) withHubVersion(version string, fn func()) {
	prev := core.Version
	core.Version = version
	defer func() { core.Version = prev }()
	fn()
}

func (r *remoteRealRun) pingVersion(stage string) string {
	peer, ok := r.hub.Peer(r.nodeID)
	if !ok {
		r.fail("%s: node peer not connected", stage)
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var ping struct {
		OK                 bool   `json:"ok"`
		CLIVersion         string `json:"cli_version"`
		AutostartInstalled *bool  `json:"autostart_installed"`
	}
	if err := peer.Call(ctx, remote.MethodNodePing, struct{}{}, &ping); err != nil {
		r.fail("%s: node.ping failed: %v", stage, err)
		return ""
	}
	ver := strings.TrimPrefix(strings.TrimSpace(ping.CLIVersion), "v")
	r.record(stage, map[string]any{"ok": ping.OK, "cli_version": ver, "autostart_installed": ping.AutostartInstalled})
	if !ping.OK || ver == "" {
		r.fail("%s: invalid node.ping response ok=%t cli_version=%q", stage, ping.OK, ver)
		return ""
	}
	if r.cfg.isWindows && ping.AutostartInstalled != nil && *ping.AutostartInstalled && r.fullMode() {
		r.fail("%s: Windows node reported autostart_installed=true", stage)
	}
	return ver
}

func (r *remoteRealRun) assertRemotePathAbsent(stage, remotePath, kind string) {
	ctx, cancel := r.cleanupContext()
	apiErr := r.svc.DeleteNodeAsset(ctx, r.nodeID, remotePath, kind)
	cancel()
	r.record(stage, map[string]any{"path": remotePath, "error": apiErr})
	if apiErr == nil {
		r.fail("%s: path %q still existed on remote node", stage, remotePath)
	} else if !strings.Contains(apiErr.Message, "asset_delete_not_found") && apiErr.Code != "asset_delete_not_found" {
		r.fail("%s: path %q probe got %+v, want asset_delete_not_found", stage, remotePath, apiErr)
	}
}

func (r *remoteRealRun) expectUpgradeError(stage, version, code, wantVersion string) {
	if wantVersion == "" {
		r.fail("%s: missing expected pre-upgrade version", stage)
		return
	}
	r.withHubVersion(version, func() {
		_, apiErr := r.svc.UpgradeNode(context.Background(), r.nodeID)
		r.record(stage, apiErr)
		if apiErr == nil || apiErr.Code != code {
			r.fail("%s: want %s, got %+v", stage, code, apiErr)
		}
	})
	if got := r.pingVersion(stage + "_ping"); got != wantVersion {
		r.fail("%s: ping version=%q, want unchanged %q", stage, got, wantVersion)
	}
}

func (r *remoteRealRun) upgrade() {
	target := r.target()
	if target == "" {
		r.fail("%s is required for the upgrade stage", r.cfg.upgradeTargetEnv)
		return
	}
	r.withHubVersion(target, func() {
		started := time.Now()
		rec, apiErr := r.svc.UpgradeNode(context.Background(), r.nodeID)
		r.record("upgrade", map[string]any{"record": rec, "error": apiErr, "seconds": int(time.Since(started).Seconds())})
		if apiErr != nil || strings.TrimPrefix(rec.CLIVersion, "v") != target {
			r.fail("upgrade to %s: record=%+v err=%+v", target, rec, apiErr)
		}
	})
	if got := r.pingVersion("ping_after_upgrade"); got != target {
		r.fail("post-upgrade ping version=%q, want %q", got, target)
	}
}

func (r *remoteRealRun) assetDescriptors(stage string) []string {
	reg := r.recordAssets(stage)
	var items []string
	for _, e := range reg.Engines {
		items = append(items, fmt.Sprintf("engine:%s|path=%s|delete=%s|mode=%s", e.Name, e.Path, e.DeletePath, e.InstallMode))
	}
	for _, m := range reg.Models {
		items = append(items, fmt.Sprintf("model:%s|path=%s|delete=%s|avail=%t", m.Name, m.Path, m.DeletePath, m.Available))
	}
	slices.Sort(items)
	return items
}

func (r *remoteRealRun) deleteAssets() {
	if !r.isIsolatedPath(r.modelsRoot) {
		r.fail("refusing full delete on non-isolated primary model root=%q (want prefix %q)", r.modelsRoot, r.isolatedPrefix())
		return
	}
	reg := r.recordAssets("assets_before_delete")
	ctx := context.Background()
	type deletedItem struct{ path, kind string }
	var deleted []deletedItem
	for _, e := range reg.Engines {
		if !r.isIsolatedPath(e.DeletePath) {
			r.fail("refusing to delete non-isolated engine %s at %q", e.Name, e.DeletePath)
			return
		}
		if apiErr := r.svc.DeleteNodeAsset(ctx, r.nodeID, e.DeletePath, "engine"); apiErr != nil {
			r.fail("delete engine %s: %+v", e.Name, apiErr)
		} else {
			deleted = append(deleted, deletedItem{e.DeletePath, "engine"})
		}
	}
	for _, m := range reg.Models {
		target := m.DeletePath
		if target == "" {
			target = m.Path
		}
		if !r.isIsolatedPath(target) {
			r.fail("refusing to delete non-isolated model %s at %q", m.Name, target)
			return
		}
		if apiErr := r.svc.DeleteNodeAsset(ctx, r.nodeID, target, "model"); apiErr != nil {
			r.fail("delete model %s: %+v", m.Name, apiErr)
		} else {
			deleted = append(deleted, deletedItem{target, "model"})
		}
	}
	if left := r.recordAssets("assets_after_delete"); len(left.Engines) > 0 || len(left.Models) > 0 {
		r.fail("assets left after delete: engines=%d models=%d", len(left.Engines), len(left.Models))
	}
	for i, item := range deleted {
		r.assertRemotePathAbsent(fmt.Sprintf("delete_disk_check_%d", i), item.path, item.kind)
	}
	if afterSnap, err := r.svc.Node(r.nodeID); err == nil && len(afterSnap.Record.CachedAssetsSnapshot) > 0 {
		var assets struct {
			Roots []struct {
				Path           string `json:"path"`
				Kind           string `json:"kind"`
				DiskUsageBytes int64  `json:"disk_usage_bytes"`
			} `json:"roots"`
		}
		if json.Unmarshal(afterSnap.Record.CachedAssetsSnapshot, &assets) == nil {
			for _, root := range assets.Roots {
				if root.DiskUsageBytes != 0 {
					r.fail("root %s (%s) still reports disk_usage_bytes=%d after delete", root.Kind, root.Path, root.DiskUsageBytes)
				}
			}
		}
	}
}
