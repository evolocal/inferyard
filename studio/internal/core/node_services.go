package core

import (
	"cmp"
	"context"
	"encoding/json"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
	"os"
	"path/filepath"
	"strings"
)

type RemoteCandidateBenchmarkRequest struct {
	ModelName          string   `json:"model_name"`
	EngineName         string   `json:"engine_name"`
	Bundles            []string `json:"bundles"`
	ContextSize        int64    `json:"context_size,omitempty"`
	ReasoningMode      string   `json:"reasoning_mode,omitempty"`
	ReuseServiceID     string   `json:"reuse_service_id,omitempty"`
	InitialExclusivity string   `json:"initial_exclusivity,omitempty"`
}

func (s *Service) RecentNodeServices(nodeID string) []ServicePreset {
	want := normalizePresetNodeID(nodeID)
	s.presetsMu.Lock()
	all := readServicePresetsFile(s.presetsPath())
	s.presetsMu.Unlock()
	out := make([]ServicePreset, 0, len(all))
	for _, p := range all {
		if normalizePresetNodeID(p.NodeID) == want {
			p.NodeID = want
			out = append(out, p)
		}
	}
	return out
}

func (s *Service) NodeServicePresetsFor(nodeID, model, engine string) []ServicePreset {
	model, engine = strings.TrimSpace(model), strings.TrimSpace(engine)
	if model == "" || engine == "" {
		return nil
	}
	var out []ServicePreset
	for _, p := range s.RecentNodeServices(nodeID) {
		if p.Model == model && p.Engine == engine {
			out = append(out, p)
		}
	}
	return out
}

func (s *Service) SaveNodeServicePreset(nodeID string, preset ServicePreset) error {
	preset.NodeID = normalizePresetNodeID(nodeID)
	return s.SaveServicePreset(preset)
}

func (s *Service) SaveNodeServicePresetChecked(nodeID string, preset ServicePreset, allowOverwrite bool) error {
	preset.NodeID = normalizePresetNodeID(nodeID)
	return s.SaveServicePresetChecked(preset, allowOverwrite)
}

func (s *Service) DeleteNodeServicePreset(nodeID, model, engine, presetName string) error {
	_, err := s.deleteNodeServicePresets(nodeID, []ServicePresetKey{{Model: model, Engine: engine, PresetName: presetName}})
	return err
}

func (s *Service) DeleteNodeServicePresets(nodeID string, keys []ServicePresetKey) (int, error) {
	return s.deleteNodeServicePresets(nodeID, keys)
}

func resolveRemoteServiceAssets(snap NodeSnapshot, req StandaloneStartRequest) (modelPath, modelName, enginePath, engineName, family, installation, receipt string, apiErr *ApiError) {
	reg, entries, _ := projectNodeRegistry(snap)
	wantModel, wantEngine := strings.TrimSpace(req.Model), strings.TrimSpace(req.Engine)
	for _, m := range reg.Models {
		if m.Available && m.Name == wantModel {
			modelPath, modelName = m.Path, m.Name
			break
		}
	}
	if modelPath == "" {
		for _, m := range reg.Models {
			if m.Path == wantModel {
				if !m.Available {
					return "", "", "", "", "", "", "", Err("model_unavailable")
				}
				modelPath, modelName = m.Path, m.Name
				break
			}
		}
	}
	if modelPath == "" {
		if !validOpaqueRemotePath(wantModel) {
			return "", "", "", "", "", "", "", Err("invalid_input")
		}
		modelPath, modelName = wantModel, remotePathBase(wantModel)
	}
	for _, e := range entries {
		if e.engine.Name == wantEngine || e.path == wantEngine {
			enginePath, engineName, family, installation = e.path, e.engine.Name, e.family, e.installation
			if r := strings.TrimSpace(e.receipt); strings.HasSuffix(strings.ToLower(r), "runtime-receipt.json") {
				receipt = r
			}
			break
		}
	}
	if enginePath == "" {
		if !validOpaqueRemotePath(wantEngine) {
			return "", "", "", "", "", "", "", Err("invalid_input")
		}
		enginePath, engineName = wantEngine, remotePathBase(wantEngine)
	}
	return modelPath, modelName, enginePath, engineName, family, installation, receipt, nil
}

func (s *Service) StartTargetService(ctx context.Context, nodeID string, req StandaloneStartRequest) (EngineState, *ApiError) {
	if isLocalNode(nodeID) {
		return s.StartStandalone(ctx, req)
	}
	return s.startRemoteService(ctx, nodeID, req, true)
}

func (s *Service) startRemoteService(ctx context.Context, nodeID string, req StandaloneStartRequest, savePreset bool) (EngineState, *ApiError) {
	if s.nodes == nil || !validNodeID(nodeID) {
		return EngineState{}, Err("invalid_request")
	}
	if apiErr := s.nodeSweepGuard(ctx, nodeID); apiErr != nil {
		return EngineState{}, apiErr
	}
	if apiErr := validateStandaloneStartRequest(req); apiErr != nil {
		return EngineState{}, apiErr
	}
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		return EngineState{}, apiErr
	}
	modelPath, modelName, enginePath, engineName, family, installation, receipt, apiErr := resolveRemoteServiceAssets(snap, req)
	if apiErr != nil {
		return EngineState{}, apiErr
	}
	cleanedArgs, _ := sanitizeExtraArgs(req.ExtraArgs)
	params := map[string]any{
		"model": modelPath, "model_name": modelName, "engine": enginePath, "engine_name": engineName,
		"context_size": req.ContextSize, "lan_access": req.LANAccess,
	}
	if family != "" {
		params["engine_family"] = family
	}
	if installation != "" {
		params["installation"] = installation
	}
	if receipt != "" {
		params["runtime_receipt"] = receipt
	}
	if req.Port > 0 {
		params["port"] = req.Port
	}
	if req.GPULayers != nil {
		params["gpu_layers"] = *req.GPULayers
	}
	if req.Threads != nil {
		params["threads"] = *req.Threads
	}
	if len(cleanedArgs) > 0 {
		params["extra_args"] = cleanedArgs
	}
	if req.Formal {
		params["formal"] = true
	}
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, remote.MethodServiceStart, params, &raw); err != nil {
		return EngineState{}, err
	}
	var service EngineState
	if len(raw) > 0 {
		var err error
		if service, err = decodeRemoteService(raw); err != nil {
			return EngineState{}, Err("remote_rpc_failed")
		}
	}
	service.ServiceID = cmp.Or(service.ServiceID, ServiceIDFor(modelName, engineName))
	service.ModelName, service.EngineName = cmp.Or(service.ModelName, modelName), cmp.Or(service.EngineName, engineName)
	service.PresetName = strings.TrimSpace(req.PresetName)
	if service.RequestedPort == 0 && req.Port > 0 {
		service.RequestedPort = req.Port
	}
	service.State = cmp.Or(service.State, "starting")
	s.nodes.publishServiceUpdate(nodeID, service, modelName, engineName)
	if savePreset {
		_ = s.SaveNodeServicePreset(nodeID, ServicePreset{
			PresetName: service.PresetName, Model: modelName, Engine: engineName, Port: req.Port, LANAccess: req.LANAccess,
			ContextSize: req.ContextSize, GPULayers: cloneValPtr(req.GPULayers), Threads: cloneValPtr(req.Threads),
			ExtraArgs: cleanedArgs, Formal: req.Formal && strings.TrimSpace(cmp.Or(family, service.Family, "mlx-lm")) == "mlx-lm", LastStartedAt: now(),
		})
	}
	return service, nil
}

func (s *Service) StopTargetService(ctx context.Context, nodeID, serviceID string) (EngineState, *ApiError) {
	if isLocalNode(nodeID) {
		if strings.TrimSpace(serviceID) == "" {
			return s.StopEngine()
		}
		return s.StopManagedService(serviceID)
	}
	return s.StopNodeService(ctx, nodeID, serviceID)
}

func (s *Service) StopTargetServiceAndWait(ctx context.Context, nodeID, serviceID string) *ApiError {
	if isLocalNode(nodeID) {
		if strings.TrimSpace(serviceID) == "" {
			return s.StopPrimaryEngineAndWait(ctx)
		}
		return s.StopManagedServiceAndWait(ctx, serviceID)
	}
	_, err := s.StopNodeService(ctx, nodeID, serviceID)
	return err
}

func (s *Service) TargetServiceLogs(ctx context.Context, nodeID, serviceID string, maxLines int) (string, *ApiError) {
	if isLocalNode(nodeID) {
		lines, err := s.ServiceLogTail(serviceID, maxLines)
		if err != nil {
			return "", err
		}
		return strings.Join(lines, "\n"), nil
	}
	return s.GetNodeServiceLogs(ctx, nodeID, serviceID, maxLines)
}

func (s *Service) DismissTargetExitedServiceNotice(nodeID, noticeID string) error {
	if isLocalNode(nodeID) {
		if strings.TrimSpace(noticeID) != "" {
			return s.DismissExitedServiceNoticeByID(noticeID)
		}
		return s.DismissExitedServiceNotice()
	}
	if s.nodes == nil || !validNodeID(nodeID) {
		return Err("not_found")
	}
	rt := s.nodes.runtime(nodeID)
	if rt == nil {
		return Err("not_found")
	}
	rt.mu.Lock()
	if strings.TrimSpace(noticeID) == "" {
		rt.ExitNotices = nil
	} else {
		kept := rt.ExitNotices[:0]
		for _, n := range rt.ExitNotices {
			if n.ID != noticeID {
				kept = append(kept, n)
			}
		}
		rt.ExitNotices = kept
	}
	rt.mu.Unlock()
	s.Bus.Publish("node.updated", map[string]any{"node_id": nodeID})
	return nil
}

func decodeRemoteJob(raw json.RawMessage) (RemoteNodeJob, error) {
	task, err := decodeRemoteTask(raw)
	if err != nil {
		return RemoteNodeJob{}, err
	}
	record, err := decodeRemoteRecord(raw, []string{"job", "task"})
	if err != nil {
		return RemoteNodeJob{Task: task}, nil
	}
	job := RemoteNodeJob{Task: task}
	if repID, ok := record["remote_report_id"].(string); ok {
		job.RemoteReportID = strings.TrimSpace(repID)
	}
	if result, ok := record["result"].(map[string]any); ok {
		job.Completeness, _ = result["completeness"].(string)
	}
	if rawProg := record["progress"]; rawProg != nil {
		if prog, err := remarshalInto[RunProgress](rawProg); err == nil {
			job.Progress = &prog
		}
	}
	if rawRes := record["resources"]; rawRes != nil {
		if pts, err := remarshalInto[[]ResourceSample](rawRes); err == nil && len(pts) > 0 {
			job.Resources = appendResources(nil, pts)
		}
	}
	normalizeRemoteLiveJobState(&job)
	return job, nil
}

func normalizeRemoteLiveJobState(job *RemoteNodeJob) {
	if job != nil && !job.Task.Queued && job.Task.State == "starting" && job.Task.PreparationStage == "" &&
		job.Progress != nil && (job.Progress.Done > 0 || job.Progress.CurrentCaseId != nil) {
		job.Task.State = "running"
	}
}

func decodeRemoteJobs(raw json.RawMessage) ([]RemoteNodeJob, error) {
	return decodeRemoteList(raw, []string{"jobs", "tasks"}, decodeRemoteJob)
}

func (s *Service) hasCachedRemoteReport(nodeID, remoteReportID string) bool {
	dir, err := s.remoteReportDir(nodeID, remoteReportID, false)
	if err != nil || dir == "" {
		return false
	}
	info, statErr := os.Stat(filepath.Join(dir, "studio.json"))
	return statErr == nil && !info.IsDir()
}

func (s *Service) remoteSpeedCachePath(nodeID, taskID string, createDir bool) (string, *ApiError) {
	if !validNodeID(nodeID) || !validRemoteCacheID(taskID) || s.settingsPath == "" {
		return "", Err("invalid_request")
	}
	dir, err := Resolve(filepath.Join(filepath.Dir(s.settingsPath), "remote_speed"), nodeID)
	if err != nil {
		return "", Err("invalid_request")
	}
	if createDir {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", Err("internal_error")
		}
	}
	filePath, err := Resolve(dir, taskID+".json")
	if err != nil {
		return "", Err("invalid_request")
	}
	return filePath, nil
}

func (s *Service) NodeRunDetail(nodeID, taskID string) (RunTaskDetail, *ApiError) {
	if isLocalNode(nodeID) {
		return s.RunDetail(taskID)
	}
	if s.nodes == nil || !validNodeID(nodeID) || strings.TrimSpace(taskID) == "" {
		return RunTaskDetail{}, Err("invalid_request")
	}
	rt := s.nodes.runtime(nodeID)
	if rt == nil {
		return RunTaskDetail{}, Err("not_found")
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	for _, job := range rt.Jobs {
		if job.Task.TaskId == taskID {
			return clone(RunTaskDetail{Task: job.Task, Progress: job.Progress, Resources: job.Resources}), nil
		}
	}
	return RunTaskDetail{}, Err("not_found")
}

func normalizeRemoteBenchmarkBundles(raw []string) ([]string, *ApiError) {
	seen := map[string]bool{}
	bundles := make([]string, 0, len(raw))
	for _, b := range raw {
		trimmed := strings.TrimSpace(b)
		if !ValidDownloadName(trimmed) || seen[trimmed] {
			return nil, Err("invalid_request")
		}
		seen[trimmed] = true
		bundles = append(bundles, trimmed)
	}
	return bundles, nil
}

func setOptionalParams(params map[string]any, optional map[string]string) {
	for k, v := range optional {
		if v != "" {
			params[k] = v
		}
	}
}

func (s *Service) StartNodeCandidateBenchmark(ctx context.Context, nodeID string, req RemoteCandidateBenchmarkRequest) (RunTask, *ApiError) {
	if s.nodes == nil || !validNodeID(nodeID) || len(req.Bundles) < 1 {
		return RunTask{}, Err("invalid_request")
	}
	if apiErr := s.nodeSweepGuard(ctx, nodeID); apiErr != nil {
		return RunTask{}, apiErr
	}
	bundles, apiErr := normalizeRemoteBenchmarkBundles(req.Bundles)
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	modelPath, modelName, enginePath, engineName, family, installation, receipt, apiErr := resolveRemoteServiceAssets(snap, StandaloneStartRequest{
		Model: req.ModelName, Engine: req.EngineName, ContextSize: cmp.Or(req.ContextSize, int64(8192)),
	})
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	params := map[string]any{
		"action": "candidate_run", "model_path": modelPath, "model_name": modelName,
		"engine_path": enginePath, "engine_name": engineName, "bundles": bundles,
	}
	if req.ContextSize > 0 {
		params["context_size"] = req.ContextSize
	}
	backend := ""
	if strings.TrimSpace(req.ReuseServiceID) == "" {
		backend = DetectEngineBackend(EngineBackendQuery{Family: family, EnginePath: enginePath, Name: engineName, Platform: strings.TrimSpace(snap.Record.Platform)})
	}
	mode := cmp.Or(strings.TrimSpace(req.ReasoningMode), s.ReasoningMode())
	setOptionalParams(params, map[string]string{
		"engine_family": family, "backend": backend, "installation": installation, "runtime_receipt": receipt,
		"reasoning_mode": mode, "reuse_service_id": strings.TrimSpace(req.ReuseServiceID),
		"initial_exclusivity": strings.TrimSpace(req.InitialExclusivity),
	})
	return s.startRemoteJob(ctx, nodeID, params)
}

func (s *Service) startRemoteJob(ctx context.Context, nodeID string, params map[string]any) (RunTask, *ApiError) {
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, remote.MethodJobStart, params, &raw); err != nil {
		return RunTask{}, err
	}
	job, err := decodeRemoteJob(raw)
	if err != nil || job.Task.TaskId == "" {
		return RunTask{}, Err("remote_rpc_failed")
	}
	s.nodes.publishJobUpdates(nodeID, job)
	return job.Task, nil
}

func (s *Service) StartNodeContextSpeed(ctx context.Context, nodeID string, req StartContextSpeedRequest) (RunTask, *ApiError) {
	if isLocalNode(nodeID) {
		return s.StartContextSpeed(req)
	}
	if s.nodes == nil || !validNodeID(nodeID) || strings.TrimSpace(req.Model) == "" || strings.TrimSpace(req.Engine) == "" || !inferyard.ValidContextSpeedContext(req.Context) {
		return RunTask{}, Err("invalid_request")
	}
	if apiErr := s.nodeSweepGuard(ctx, nodeID); apiErr != nil {
		return RunTask{}, apiErr
	}
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	modelPath, modelName, enginePath, engineName, _, installation, receipt, apiErr := resolveRemoteServiceAssets(snap, StandaloneStartRequest{
		Model: req.Model, Engine: req.Engine, ContextSize: int64(req.Context),
	})
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	if installation != "" || strings.HasSuffix(strings.ToLower(enginePath), "installation.json") {
		return RunTask{}, Err("local_engine_context_speed_unsupported")
	}
	params := map[string]any{
		"action": "context_speed", "model_path": modelPath, "model_name": modelName,
		"engine_path": enginePath, "engine_name": engineName, "context_size": req.Context,
	}
	if receipt != "" {
		params["runtime_receipt"] = receipt
	}
	return s.startRemoteJob(ctx, nodeID, params)
}

func (s *Service) ReadNodeContextSpeed(ctx context.Context, nodeID, taskID string) (inferyard.ContextSpeedResult, *ApiError) {
	if isLocalNode(nodeID) {
		return s.ReadContextSpeed(ctx, taskID)
	}
	cacheFile, apiErr := s.remoteSpeedCachePath(nodeID, taskID, false)
	if apiErr != nil {
		return inferyard.ContextSpeedResult{}, apiErr
	}
	if cachedRaw, err := os.ReadFile(cacheFile); err == nil {
		if parsed, parseErr := inferyard.ParseContextSpeedDocument(cachedRaw); parseErr == nil {
			return parsed, nil
		}
	}
	if s.nodes == nil {
		return inferyard.ContextSpeedResult{}, Err("not_found")
	}
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, remote.MethodJobSpeedResult, map[string]any{"job_id": taskID}, &raw); err != nil {
		return inferyard.ContextSpeedResult{}, err
	}
	parsed, parseErr := inferyard.ParseContextSpeedDocument(raw)
	if parseErr != nil {
		return inferyard.ContextSpeedResult{}, Err("context_speed_unreadable")
	}
	if writePath, dirErr := s.remoteSpeedCachePath(nodeID, taskID, true); dirErr == nil {
		_ = writeRemoteCacheFile(filepath.Dir(writePath), filepath.Base(writePath), append(raw, '\n'))
	}
	return parsed, nil
}
