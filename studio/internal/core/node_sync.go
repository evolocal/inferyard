package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"inferyard/studio/internal/remote"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

func remarshalInto[T any](v any) (T, error) {
	var out T
	encoded, err := json.Marshal(v)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(encoded, &out)
	return out, err
}

func decodeRemoteRecord(raw json.RawMessage, keys []string) (map[string]any, error) {
	var record map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&record); err != nil {
		return nil, err
	}
	for _, key := range keys {
		if payload, ok := record[key]; ok {
			inner, ok := payload.(map[string]any)
			if !ok {
				return nil, errors.New("nested record must be object")
			}
			return inner, nil
		}
	}
	return record, nil
}

func remoteNumberFloat64(raw any) (float64, bool) {
	switch v := raw.(type) {
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case float64:
		return v, true
	case int64:
		return float64(v), true
	case int:
		return float64(v), true
	default:
		return 0, false
	}
}

func normalizeRemoteErrorField(record map[string]any) {
	raw, exists := record["error"]
	if !exists {
		return
	}
	if normalized, keep := normalizeRemoteErrorValue(raw); keep {
		record["error"] = normalized
	} else {
		delete(record, "error")
	}
}

func normalizeRemoteTimestampField(record map[string]any, key string) {
	if ts, ok := remoteNumberFloat64(record[key]); ok && ts > 0 {
		record[key] = time.Unix(int64(ts), 0).UTC().Format(time.RFC3339)
	}
}

func decodeRemoteService(raw json.RawMessage) (EngineState, error) {
	record, err := decodeRemoteRecord(raw, []string{"service"})
	if err != nil {
		return EngineState{}, err
	}
	if record["state"] == nil || record["state"] == "" {
		record["state"] = record["status"]
	}
	if record["endpoint"] == nil || record["endpoint"] == "" {
		record["endpoint"] = record["endpoint_url"]
	}
	if record["executable"] == nil || record["executable"] == "" {
		if ep, ok := record["engine_path"].(string); ok && strings.TrimSpace(ep) != "" {
			record["executable"] = strings.TrimSpace(ep)
		}
	}
	normalizeRemoteTimestampField(record, "started_at")
	normalizeRemoteErrorField(record)
	memBytes, hasMemBytes := remoteNumberFloat64(record["memory_bytes"])
	service, err := remarshalInto[EngineState](record)
	if err != nil {
		return EngineState{}, err
	}
	service.Origin = cmp.Or(service.Origin, EngineOriginStandalone)
	if service.RuntimeMemoryGB == nil && hasMemBytes && memBytes > 0 {
		service.RuntimeMemoryGB = ptr(max(math.Round((memBytes/(1024.0*1024.0*1024.0))*100)/100, 0.01))
	}
	return service, nil
}

func decodeRemoteTask(raw json.RawMessage) (RunTask, error) {
	record, err := decodeRemoteRecord(raw, []string{"job", "task"})
	if err != nil {
		return RunTask{}, err
	}
	if record["task_id"] == nil || record["task_id"] == "" {
		record["task_id"] = record["job_id"]
	}
	if record["state"] == nil || record["state"] == "" {
		record["state"] = record["status"]
	}
	switch record["state"] {
	case "finished":
		record["state"] = "done"
	case "error", "blocked", "interrupted":
		record["state"] = "failed"
	}
	for _, k := range []string{"created_at", "started_at", "finished_at"} {
		normalizeRemoteTimestampField(record, k)
	}
	normalizeRemoteErrorField(record)
	return remarshalInto[RunTask](record)
}

func decodeRemoteExitNotice(raw json.RawMessage) (ServiceExitNotice, error) {
	record, err := decodeRemoteRecord(raw, []string{"notice", "exit"})
	if err != nil {
		return ServiceExitNotice{}, err
	}
	if modelName, ok := record["model_name"].(string); ok && strings.TrimSpace(modelName) != "" {
		record["model"] = strings.TrimSpace(modelName)
	}
	if engineName, ok := record["engine_name"].(string); ok && strings.TrimSpace(engineName) != "" {
		record["engine"] = strings.TrimSpace(engineName)
	}
	if record["exited_at"] == nil || record["exited_at"] == "" {
		normalizeRemoteTimestampField(record, "finished_at")
		if finishedAt, ok := record["finished_at"].(string); ok && strings.TrimSpace(finishedAt) != "" {
			record["exited_at"] = strings.TrimSpace(finishedAt)
		}
	} else {
		normalizeRemoteTimestampField(record, "exited_at")
	}
	if logTail, ok := record["log_tail"].(string); ok {
		record["log_tail"] = strings.Split(logTail, "\n")
	}
	notice, err := remarshalInto[ServiceExitNotice](record)
	if err != nil {
		return ServiceExitNotice{}, err
	}
	if notice.Hint == "" && len(notice.LogTail) > 0 {
		notice.Hint = detectServiceExitHint(notice.LogTail)
	}
	return notice, nil
}

func decodeRemoteServices(raw json.RawMessage) ([]EngineState, error) {
	return decodeRemoteList(raw, []string{"services"}, decodeRemoteService)
}

func (m *NodeManager) syncPeerRuntimeWithHandle(nodeID string, rt *RemoteNodeRuntime) {
	var assetsErr *ApiError
	defer func() {
		rt.mu.Lock()
		rt.librarySyncPending--
		needFollowUp := rt.librarySyncPending == 0 && assetsErr == nil && len(rt.completingDownloads) > 0
		rt.mu.Unlock()
		if needFollowUp {
			m.ensureDownloadAssetRefresh(nodeID, rt)
		}
	}()
	assetsErr = m.syncPeerRuntime(nodeID)
}

func (m *NodeManager) syncPeerServices(ctx context.Context, nodeID string) {
	var raw json.RawMessage
	if m.call(ctx, nodeID, remote.MethodServiceList, map[string]any{}, &raw) != nil {
		return
	}
	services, err := decodeRemoteServices(raw)
	if err != nil {
		return
	}
	rt := m.runtime(nodeID)
	if rt == nil {
		return
	}
	rt.mu.Lock()
	online := rt.Online
	if online {
		rt.Services = services
	}
	rt.mu.Unlock()
	if online {
		m.service.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "services": services})
	}
}

func (m *NodeManager) syncPeerJobs(ctx context.Context, nodeID string) {
	var raw json.RawMessage
	if m.call(ctx, nodeID, remote.MethodJobList, map[string]any{}, &raw) != nil {
		return
	}
	listed, err := decodeRemoteJobs(raw)
	if err != nil {
		return
	}
	rt := m.runtime(nodeID)
	if rt == nil {
		return
	}
	var activeIDs, reportsToSync []string
	rt.mu.Lock()
	online := rt.Online
	if online {
		existingByID := make(map[string]RemoteNodeJob, len(rt.Jobs))
		for _, prev := range rt.Jobs {
			existingByID[prev.Task.TaskId] = prev
		}
		merged := make([]RemoteNodeJob, 0, len(listed))
		for _, job := range listed {
			if prev, ok := existingByID[job.Task.TaskId]; ok {
				if job.Progress == nil {
					job.Progress = prev.Progress
				}
				if len(job.Resources) == 0 {
					job.Resources = prev.Resources
				}
				job.RemoteReportID = cmp.Or(job.RemoteReportID, prev.RemoteReportID)
			}
			normalizeRemoteLiveJobState(&job)
			if !terminal(job.Task.State) {
				activeIDs = append(activeIDs, job.Task.TaskId)
			} else if job.Task.State == "done" && job.RemoteReportID != "" && !m.service.hasCachedRemoteReport(nodeID, job.RemoteReportID) {
				reportsToSync = append(reportsToSync, job.RemoteReportID)
			}
			merged = append(merged, job)
		}
		rt.Jobs = merged
	}
	rt.mu.Unlock()
	if !online {
		return
	}
	var progWG sync.WaitGroup
	for _, activeID := range activeIDs {
		activeID := activeID
		progWG.Go(func() {
			var progRaw json.RawMessage
			if m.call(ctx, nodeID, remote.MethodJobProgress, map[string]any{"job_id": activeID}, &progRaw) == nil {
				if fullJob, err := decodeRemoteJob(progRaw); err == nil && fullJob.Task.TaskId != "" {
					rt.mu.Lock()
					upsertRemoteJob(rt, fullJob)
					rt.mu.Unlock()
				}
			}
		})
	}
	progWG.Wait()
	for _, repID := range reportsToSync {
		repID := repID
		m.goBackground(func() { m.autoSyncJobReport(nodeID, repID) })
	}
	m.service.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "jobs": listed})
}

func (m *NodeManager) syncPeerRuntime(nodeID string) *ApiError {
	ctx := m.service.ctx
	var wg sync.WaitGroup
	wg.Go(func() { m.syncPeerServices(ctx, nodeID) })
	wg.Go(func() { m.syncPeerJobs(ctx, nodeID) })
	assetsErr := m.syncNodeLibrary(ctx, nodeID)
	wg.Wait()
	return assetsErr
}

func (m *NodeManager) refreshNodeLibraryAssets(ctx context.Context, nodeID string) {
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = m.refreshNodeAssets(ctx, nodeID, false) })
	_, _ = m.refreshNodeDevice(ctx, nodeID, false)
	wg.Wait()
}

func (m *NodeManager) syncNodeLibrary(ctx context.Context, nodeID string) *ApiError {
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = m.getNodeModelRoots(ctx, nodeID) })
	wg.Go(func() { _, _ = m.refreshNodeDevice(ctx, nodeID, false) })
	wg.Go(func() { m.syncNodeDownloadsWithRefresh(ctx, nodeID, false) })
	_, assetsErr := m.refreshNodeAssets(ctx, nodeID, false)
	wg.Wait()
	if assetsErr == nil {
		if rt := m.runtime(nodeID); rt != nil {
			m.ensureDownloadAssetRefresh(nodeID, rt)
		}
	}
	return assetsErr
}

func (m *NodeManager) getNodeModelRoots(ctx context.Context, nodeID string) (NodeModelRoots, *ApiError) {
	var roots NodeModelRoots
	if err := m.call(ctx, nodeID, remote.MethodNodeModelRootsGet, struct{}{}, &roots); err != nil {
		return NodeModelRoots{}, err
	}
	return roots, m.cacheNodeModelRoots(nodeID, roots)
}

func (m *NodeManager) cacheNodeModelRoots(nodeID string, roots NodeModelRoots) *ApiError {
	if !validOpaqueRemotePath(roots.PrimaryRoot) || (roots.WorkspaceRoot != "" && !validOpaqueRemotePath(roots.WorkspaceRoot)) {
		return Err("remote_rpc_failed")
	}
	record, apiErr := m.updateRecord(nodeID, func(r *NodeRecord) {
		r.ModelsRoot, r.ExtraModelsRoots, r.WorkspaceRoot = roots.PrimaryRoot, slices.Clone(roots.ExtraRoots), roots.WorkspaceRoot
	})
	if apiErr != nil {
		return apiErr
	}
	m.service.Bus.Publish("node.updated", map[string]any{"node_id": nodeID, "record": record})
	return nil
}

func decodeNodeDownload(raw json.RawMessage) (RemoteDownloadTask, error) {
	var task RemoteDownloadTask
	if err := decodeNodePayload(raw, []string{"download"}, &task); err != nil {
		return RemoteDownloadTask{}, err
	}
	if task.TaskID == "" {
		return RemoteDownloadTask{}, errors.New("missing remote download task ID")
	}
	return task, nil
}

func (m *NodeManager) fetchNodeDownloads(ctx context.Context, nodeID string) ([]RemoteDownloadTask, bool) {
	var raw json.RawMessage
	var tasks []RemoteDownloadTask
	if m.call(ctx, nodeID, remote.MethodNodeDownloadList, struct{}{}, &raw) != nil || decodeNodePayload(raw, []string{"downloads"}, &tasks) != nil {
		return nil, false
	}
	return tasks, true
}

func (m *NodeManager) syncNodeDownloadsWithRefresh(ctx context.Context, nodeID string, triggerRefresh bool) {
	var beforeFetchSeq uint64
	if rt := m.runtime(nodeID); rt != nil {
		rt.mu.RLock()
		beforeFetchSeq = rt.downloadTouchSeq
		rt.mu.RUnlock()
	}
	if tasks, ok := m.fetchNodeDownloads(ctx, nodeID); ok {
		m.applyNodeDownloadList(nodeID, tasks, beforeFetchSeq, triggerRefresh)
	}
}

func (m *NodeManager) applyNodeDownloadList(nodeID string, tasks []RemoteDownloadTask, beforeFetchSeq uint64, triggerRefresh bool) {
	seen := make(map[string]bool, len(tasks))
	for _, task := range tasks {
		if task.TaskID != "" {
			seen[task.TaskID] = true
		}
	}
	rt := m.runtime(nodeID)
	if rt == nil {
		return
	}
	rt.mu.Lock()
	minSeq := rt.assetsScanSeq + 1
	for _, task := range tasks {
		if task.TaskID == "" {
			continue
		}
		if task.State == "done" {
			if hasTerminalRemoteDownloadLocked(rt, task.TaskID) {
				delete(rt.completingDownloads, task.TaskID)
				upsertNodeDownload(rt, task)
			} else {
				enqueueRemoteDownloadDoneAtSeqLocked(rt, task, minSeq)
			}
			continue
		}
		if isTerminalRemoteDownload(task.State) {
			delete(rt.completingDownloads, task.TaskID)
		}
		upsertNodeDownload(rt, task)
	}
	kept := rt.Downloads[:0]
	for _, existing := range rt.Downloads {
		_, completing := rt.completingDownloads[existing.TaskID]
		if seen[existing.TaskID] || completing || isTerminalRemoteDownload(existing.State) || rt.downloadTouched[existing.TaskID] > beforeFetchSeq {
			kept = append(kept, existing)
		} else {
			delete(rt.downloadTouched, existing.TaskID)
		}
	}
	rt.Downloads = kept
	needsRefresh := triggerRefresh && len(rt.completingDownloads) > 0
	rt.mu.Unlock()
	m.service.Bus.Publish("node.updated", map[string]any{"node_id": nodeID})
	if needsRefresh {
		m.ensureDownloadAssetRefresh(nodeID, rt)
	}
}

func isTerminalRemoteDownload(state string) bool {
	return state == "done" || state == "failed" || state == "cancelled"
}

func (m *NodeManager) updateNodeDownload(nodeID string, task RemoteDownloadTask) {
	rt := m.runtime(nodeID)
	if rt == nil {
		return
	}
	rt.mu.Lock()
	if isTerminalRemoteDownload(task.State) {
		delete(rt.completingDownloads, task.TaskID)
	}
	updated, completed := upsertNodeDownload(rt, task)
	if updated {
		m.service.Bus.Publish("node.download.updated", map[string]any{"node_id": nodeID, "download": task})
	}
	rt.mu.Unlock()
	if completed {
		m.goBackground(func() { m.refreshNodeLibraryAssets(m.service.ctx, nodeID) })
	}
}

func upsertNodeDownload(rt *RemoteNodeRuntime, task RemoteDownloadTask) (updated, completed bool) {
	touch := func() {
		if rt.downloadTouched == nil {
			rt.downloadTouched = make(map[string]uint64)
		}
		rt.downloadTouchSeq++
		rt.downloadTouched[task.TaskID] = rt.downloadTouchSeq
	}
	_, completing := rt.completingDownloads[task.TaskID]
	for i, prev := range rt.Downloads {
		if prev.TaskID != task.TaskID {
			continue
		}
		if (completing && !isTerminalRemoteDownload(task.State)) || (prev.State != task.State && (isTerminalRemoteDownload(prev.State) || task.State == "queued")) {
			return false, false
		}
		rt.Downloads[i] = task
		touch()
		return true, task.State == "done" && prev.State != "done"
	}
	rt.Downloads = append(rt.Downloads, task)
	touch()
	return true, task.State == "done"
}
