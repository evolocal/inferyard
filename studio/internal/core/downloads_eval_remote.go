package core

import (
	"cmp"
	"context"
	"path/filepath"
	"slices"

	"inferyard/internal/catalog"
	"inferyard/studio/internal/inferyard"
)

func (s *Service) remoteInspectHardware(nodeID string) (catalog.HardwareProfile, *ApiError) {
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		return catalog.HardwareProfile{}, apiErr
	}
	hw := catalog.ExtractHardwareProfile(snap.DeviceSnapshot.Snapshot)
	if reg := ProjectNodeRegistry(snap); reg.DiskFreeBytes != nil {
		hw.DiskFreeBytes = ptr(*reg.DiskFreeBytes)
	}
	return hw, nil
}

func (s *Service) startRemoteURLEval(ctx context.Context, nodeID string, req URLEvalRequest, mode string, inspect inferyard.ModelInspectResult, variant inferyard.ModelInspectVariant, suites []string) (URLEvalResult, *ApiError) {
	dreq := NodeDownloadStartRequest{
		Kind: "model", Title: cmp.Or(inspect.Filename, variant.Filename, "model"), Format: variant.Kind,
		SourceURL: variant.PinnedURL, OutName: req.OutName, TotalBytes: variant.Bytes,
	}
	rt, apiErr := s.StartNodeDownload(ctx, nodeID, dreq)
	if apiErr != nil {
		return URLEvalResult{}, apiErr
	}
	res := URLEvalResult{NodeID: nodeID, Mode: mode, Suites: suites, Inspect: inspect, SelectedVariant: variant, DownloadTask: downloadTaskFromRemote(rt), FollowUpPending: mode != "download"}
	if mode != "download" {
		s.publishURLEvalState(nodeID, rt.TaskID, "downloading", rt.OutPath, nil, map[string]any{
			"model": variant.Filename, "mode": mode, "suites": suites,
			"context_size": cmp.Or(req.ContextSize, urlEvalDefaultContextSize), "memory_override": req.ForceMemoryOverride,
		})
		s.goPostSetup(func(c context.Context) { s.followUpRemoteURLEval(c, nodeID, req, mode, variant, suites, rt.TaskID) })
	}
	return res, nil
}

func (s *Service) followUpRemoteURLEval(ctx context.Context, nodeID string, req URLEvalRequest, mode string, variant inferyard.ModelInspectVariant, suites []string, taskID string) {
	task, ok := s.waitRemoteDownload(ctx, nodeID, taskID)
	if !ok {
		s.publishURLEvalState(nodeID, taskID, "cancelled", "", nil, nil)
		return
	}
	if task.State != "done" {
		s.publishURLEvalState(nodeID, taskID, pickStr(task.State == "cancelled", "cancelled", "failed"), task.OutPath, task.Error, nil)
		return
	}
	_, _ = s.RefreshNodeAssets(ctx, nodeID)
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		s.publishURLEvalState(nodeID, taskID, "failed", task.OutPath, apiErr, nil)
		return
	}
	reg := ProjectNodeRegistry(snap)
	modelName, ok := matchModelAssetPath(reg.Models, task.OutPath)
	if !ok {
		s.publishURLEvalState(nodeID, taskID, "failed", task.OutPath, Err("not_found"), map[string]any{"detail": "downloaded model is not available in registry"})
		return
	}
	engineName, ok := selectURLEvalEngine(reg.Engines, reg.DefaultEngine, req.Engine, variant.EngineFamily)
	if !ok {
		s.publishURLEvalState(nodeID, taskID, "failed", task.OutPath, Err("not_found"), map[string]any{"detail": "no compatible engine available", "model": modelName})
		return
	}
	ctxSize := cmp.Or(req.ContextSize, urlEvalDefaultContextSize)
	fields := map[string]any{"model": modelName, "engine": engineName, "mode": mode, "context_size": ctxSize, "memory_override": req.ForceMemoryOverride}
	if mode == "run" {
		s.publishURLEvalState(nodeID, taskID, "starting_service", task.OutPath, nil, fields)
		st, err := s.StartTargetService(ctx, nodeID, StandaloneStartRequest{
			Model: modelName, Engine: engineName, ContextSize: ctxSize,
			AllowUnsafeModel: req.AllowUnsafeModel, ForceMemoryOverride: req.ForceMemoryOverride,
		})
		if err != nil {
			s.publishURLEvalState(nodeID, taskID, "failed", task.OutPath, err, fields)
			return
		}
		s.finishURLEvalRunService(ctx, nodeID, taskID, task.OutPath, st, fields)
		return
	}
	s.publishURLEvalState(nodeID, taskID, "starting_benchmark", task.OutPath, nil, fields)
	job, apiErr := s.StartNodeCandidateBenchmark(ctx, nodeID, RemoteCandidateBenchmarkRequest{
		ModelName: modelName, EngineName: engineName, Bundles: suites, ContextSize: ctxSize, ForceMemoryOverride: req.ForceMemoryOverride,
	})
	if apiErr != nil {
		s.publishURLEvalState(nodeID, taskID, "failed", task.OutPath, apiErr, fields)
		return
	}
	fields["task_ids"] = []string{job.TaskId}
	s.publishURLEvalState(nodeID, taskID, "done", task.OutPath, nil, fields)
}

func (s *Service) waitRemoteDownload(ctx context.Context, nodeID, taskID string) (RemoteDownloadTask, bool) {
	wake, unsub, _ := s.Bus.Subscribe()
	defer unsub()
	for {
		snap, apiErr := s.Node(nodeID)
		if apiErr == nil {
			if i := slices.IndexFunc(snap.Downloads, func(t RemoteDownloadTask) bool { return t.TaskID == taskID }); i >= 0 && terminal(snap.Downloads[i].State) {
				return snap.Downloads[i], true
			}
		} else if apiErr.Code == "not_found" {
			return RemoteDownloadTask{}, false
		}
		select {
		case <-ctx.Done():
			return RemoteDownloadTask{}, false
		case <-wake:
		}
	}
}

func downloadTaskFromRemote(t RemoteDownloadTask) DownloadTask {
	var total *int64
	if t.TotalBytes > 0 {
		total = ptr(t.TotalBytes)
	}
	return DownloadTask{
		Kind: cmp.Or(t.Kind, "model"), DisplayName: t.Title, TaskId: t.TaskID, State: t.State,
		SourceUrl: t.SourceURL, OutName: filepath.Base(t.OutPath), OutDir: t.OutPath,
		DownloadedBytes: t.DownloadedBytes, TotalBytes: total, Percent: cloneValPtr(t.Percent),
		Stage: t.Stage, StartedAt: t.StartedAt, FinishedAt: cloneValPtr(t.FinishedAt), Error: clone(t.Error),
	}
}
