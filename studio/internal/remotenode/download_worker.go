package remotenode

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
)

func (m *DownloadManager) runTask(ctx context.Context, task *downloadTask, params map[string]any) {
	var (
		completedBytes int64
		succeeded      bool
		started        bool
		workerErr      map[string]any
	)
	if !task.isStopped() {
		if task.plan.cleanupOnly {
			succeeded = true
		} else if mkErr := os.MkdirAll(filepath.Dir(task.plan.destination), 0o755); mkErr != nil {
			workerErr = map[string]any{"code": "download_failed", "message": mkErr.Error()}
		} else {
			started = true
			completedBytes, succeeded, workerErr = m.executeWorker(ctx, task, params)
		}
	}
	m.finalizeTask(task, completedBytes, succeeded, started, workerErr)
}

func (m *DownloadManager) finalizeTask(
	task *downloadTask, completedBytes int64, succeeded, started bool, workerErr map[string]any,
) {
	if succeeded {
		cleanupErr := m.cleanupReplacedEngine(task.plan.replaceUnit, task.plan.destination)
		task.mu.Lock()
		received := max(task.record.DownloadedBytes, completedBytes)
		task.record.DownloadedBytes = received
		if received > 0 {
			task.record.TotalBytes = received
		}
		task.record.OutPath = task.plan.destination
		if cleanupErr != nil {
			task.record.State = "failed"
			task.record.Error = cleanupErr
		} else {
			task.record.State = "done"
			pct := 100.0
			task.record.Percent = &pct
		}
		task.finishLocked()
		snap := task.record
		task.mu.Unlock()
		m.emitDownloadEvent(snap)
		return
	}
	workerErr = cleanupFailedDownloadDir(task, started, workerErr)
	task.mu.Lock()
	errCode, _ := workerErr["code"].(string)
	if task.stopped && errCode != "cleanup_failed" {
		task.record.State = "cancelled"
	} else {
		task.record.State = "failed"
		if workerErr == nil {
			workerErr = map[string]any{"code": "download_failed", "message": "worker exited"}
		}
		task.record.Error = workerErr
	}
	task.finishLocked()
	snap := task.record
	task.mu.Unlock()
	m.emitDownloadEvent(snap)
}

func shouldCleanupFailedDownloadDir(task *downloadTask, started bool, errCode, errMsg string) bool {
	if !started || task.plan.preserveDestination || errMsg == "output_exists" {
		return false
	}
	if !isExistingDir(task.plan.destination) {
		return false
	}
	checksumFailed := errCode == "checksum_mismatch" || errCode == "engine_checksum_mismatch"
	engineStopped := task.isStopped() && task.record.Kind == "engine"
	return !task.plan.keepPartial || checksumFailed || engineStopped
}

func cleanupFailedDownloadDir(task *downloadTask, started bool, workerErr map[string]any) map[string]any {
	errCode, _ := workerErr["code"].(string)
	errMsg, _ := workerErr["message"].(string)
	if !shouldCleanupFailedDownloadDir(task, started, errCode, errMsg) {
		return workerErr
	}
	if err := os.RemoveAll(task.plan.destination); err != nil {
		if workerErr == nil {
			return map[string]any{"code": "cleanup_failed", "message": err.Error()}
		}
		workerErr["cleanup_warning"] = err.Error()
	}
	return workerErr
}

func (m *DownloadManager) cleanupReplacedEngine(replaceUnit, destination string) map[string]any {
	if replaceUnit == "" || replaceUnit == resolvePathLikePython(destination) {
		return nil
	}
	if m.assetOpMu != nil {
		m.assetOpMu.Lock()
		defer m.assetOpMu.Unlock()
	}
	var dbRef *agentDBRef
	if m.receipts != nil {
		dbRef = m.receipts.dbRef
	}
	if (m.hasActiveJobs != nil && m.hasActiveJobs()) || hasActiveJobsOnDiskWithRef(dbRef, m.stateDir) {
		return map[string]any{"code": "run_active", "message": "benchmark run is active"}
	}
	if isEngineDirInUse(replaceUnit, m.receipts) {
		return map[string]any{"code": "service_active", "message": "old engine is in use"}
	}
	ws := replaceTargetWorkspace(replaceUnit, allWorkspacesWithRef(dbRef, m.stateDir))
	_, handled, rpcErr := deleteManagedEngineDir(replaceUnit, ws)
	if rpcErr != nil {
		return map[string]any{"code": "cleanup_failed", "message": rpcErr.Message}
	}
	if !handled {
		return map[string]any{"code": "cleanup_failed", "message": "replace_path is not a managed engine directory"}
	}
	return nil
}

func (m *DownloadManager) executeWorker(
	ctx context.Context, task *downloadTask, params map[string]any,
) (int64, bool, map[string]any) {
	if task.isStopped() || ctx.Err() != nil {
		return 0, false, nil
	}
	task.mu.Lock()
	task.record.State = "downloading"
	task.record.Stage = "starting"
	stopped := task.stopped
	snap := task.record
	task.mu.Unlock()
	if !stopped {
		m.emitDownloadEvent(snap)
	}
	progressCB := func(prog provisioning.TransferProgress) {
		m.applyProgressFrame(task, prog)
	}
	var (
		completedBytes int64
		workerErr      map[string]any
	)
	switch {
	case task.record.Kind == "model":
		completedBytes, workerErr = m.runModelDownload(ctx, task.plan.destination, params, progressCB)
	case task.plan.managed || usesManagedVenv(params):
		completedBytes, workerErr = m.runManagedVenvDownload(ctx, task.plan.destination, params, progressCB)
	default:
		completedBytes, workerErr = m.runBinaryEngineDownload(ctx, task.plan.destination, params, progressCB)
	}
	if workerErr != nil || task.isStopped() || ctx.Err() != nil {
		return 0, false, workerErr
	}
	return completedBytes, true, nil
}

func (m *DownloadManager) applyProgressFrame(task *downloadTask, prog provisioning.TransferProgress) {
	if prog.Stage == "" {
		return
	}
	task.mu.Lock()
	if task.stopped {
		task.mu.Unlock()
		return
	}
	total := task.record.TotalBytes
	if prog.TotalBytes != nil && *prog.TotalBytes > 0 {
		total = *prog.TotalBytes
	}
	var pct *float64
	if prog.Percent != nil {
		p := *prog.Percent
		pct = &p
	} else if total > 0 {
		computed := math.Round(math.Min(100.0, 100.0*float64(prog.DownloadedBytes)/float64(total))*100) / 100
		pct = &computed
	}
	var bps float64
	if prog.BytesPerSecond != nil {
		bps = *prog.BytesPerSecond
	}
	if strings.HasPrefix(prog.Stage, "downloading") {
		task.record.State = "downloading"
	} else {
		task.record.State = "preparing"
	}
	task.record.Stage = prog.Stage
	task.record.DownloadedBytes = prog.DownloadedBytes
	task.record.TotalBytes = total
	task.record.BytesPerSecond = bps
	task.record.Percent = pct
	snap := task.record
	task.mu.Unlock()
	m.emitDownloadEvent(snap)
}

func (m *DownloadManager) emitDownloadEvent(rec DownloadRecord) {
	if m.onEvent == nil {
		return
	}
	raw, err := json.Marshal(map[string]any{"download": rec})
	if err != nil {
		return
	}
	m.onEvent(remote.ControlV2Frame{
		Type:  remote.ControlV2FrameEvent,
		Event: remote.EventDownloadUpdated,
		Data:  raw,
	})
}

func (a *Agent) handleDownloadStart(rawParams json.RawMessage) (any, *remote.RPCError) {
	if rpcErr := a.beginDownloadStart(); rpcErr != nil {
		return nil, rpcErr
	}
	defer a.endDownloadStart()
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return a.downloads.Start(params)
}

func (a *Agent) handleDownloadList(rawParams json.RawMessage) (any, *remote.RPCError) {
	if _, rpcErr := decodeRPCParamsObject(rawParams); rpcErr != nil {
		return nil, rpcErr
	}
	return map[string]any{"downloads": a.downloads.List()}, nil
}

func (a *Agent) handleDownloadCancel(rawParams json.RawMessage) (any, *remote.RPCError) {
	params, rpcErr := decodeRPCParamsObject(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	taskID, ok := params["task_id"].(string)
	if !ok || taskID == "" {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "task_id must be a non-empty string"}
	}
	return a.downloads.Cancel(taskID)
}

func (t *downloadTask) requestStop() {
	t.mu.Lock()
	t.stopped = true
	cancel := t.cancel
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (t *downloadTask) isStopped() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stopped
}

func (t *downloadTask) snapshot() DownloadRecord {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.record
}

func (t *downloadTask) finishLocked() {
	t.record.Stage = t.record.State
	t.record.BytesPerSecond = 0
	now := time.Now().UTC().Format(time.RFC3339)
	t.record.FinishedAt = &now
}

func cloneMapShallow(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func randomHexID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("dl-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
