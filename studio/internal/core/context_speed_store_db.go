package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/store"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
	"os"
	"strings"
	"time"
)

func encodeContextSpeedTaskRow(task RunTask) (store.ContextSpeedTaskRow, error) {
	raw, err := json.Marshal(speedTaskWire{Version: 1, Task: task})
	if err != nil {
		return store.ContextSpeedTaskRow{}, err
	}
	row := store.ContextSpeedTaskRow{
		TaskID:    task.TaskId,
		State:     task.State,
		CreatedAt: task.CreatedAt,
		UpdatedAt: now(),
		TaskJSON:  string(raw),
	}
	if task.ContextSpeed != nil {
		row.Stage = task.ContextSpeed.Stage
		if task.ContextSpeed.Batch != nil {
			row.BatchPath = task.ContextSpeed.Batch.Path
		}
		if task.ContextSpeed.Plan != nil {
			row.PlanPath = task.ContextSpeed.Plan.Path
			row.PlanSHA256 = task.ContextSpeed.Plan.SHA256
		}
	}
	return row, nil
}

// saveSpeedTaskDB writes a single context-speed task row to workspace.db.
// Caller may hold Service.mu (wsRoot is passed explicitly so workspaceDBFor does not acquire Service.mu).
func (s *Service) saveSpeedTaskDB(wsRoot string, task RunTask) error {
	if task.TaskId == "" || strings.ContainsAny(task.TaskId, `/\:.`) {
		return os.ErrInvalid
	}
	wdb, _, err := s.workspaceDBFor(wsRoot, true)
	if err != nil || wdb == nil {
		if err != nil {
			return err
		}
		return os.ErrInvalid
	}
	row, err := encodeContextSpeedTaskRow(task)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return wdb.UpsertContextSpeedTask(ctx, row)
}

func (s *Service) saveSpeedResultDB(wsRoot, taskID string, result inferyard.ContextSpeedResult) error {
	if taskID == "" || strings.ContainsAny(taskID, `/\:.`) || result.ReadState != "readable" || result.ReadError != nil {
		return os.ErrInvalid
	}
	wdb, _, err := s.workspaceDBFor(wsRoot, true)
	if err != nil || wdb == nil {
		if err != nil {
			return err
		}
		return os.ErrInvalid
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return wdb.SaveContextSpeedResult(ctx, taskID, string(raw))
}

func (s *Service) loadPersistedSpeedResultFromDB(wsRoot, taskID string, task *ContextSpeedTask) (inferyard.ContextSpeedResult, bool) {
	if wsRoot == "" || taskID == "" || strings.ContainsAny(taskID, `/\:.`) || task == nil {
		return inferyard.ContextSpeedResult{}, false
	}
	wdb, _, err := s.workspaceDBFor(wsRoot, false)
	if err != nil || wdb == nil {
		return inferyard.ContextSpeedResult{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, ok, err := wdb.GetContextSpeedResult(ctx, taskID)
	if err != nil || !ok || raw == "" {
		return inferyard.ContextSpeedResult{}, false
	}
	var res inferyard.ContextSpeedResult
	if json.Unmarshal([]byte(raw), &res) != nil || res.ReadState != "readable" {
		return inferyard.ContextSpeedResult{}, false
	}
	if validateContextSpeedPlanBindings(task, res) != nil {
		return inferyard.ContextSpeedResult{}, false
	}
	return res, true
}

func (s *Service) loadSpeedTasksFromDB(canonW, canonResults string) ([]RunTask, map[string]bool, map[string]bool) {
	knownTasks := map[string]bool{}
	knownBatches := map[string]bool{}
	wdb, _, err := s.workspaceDBFor(canonW, false)
	if err != nil || wdb == nil {
		return nil, knownTasks, knownBatches
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dbRows, err := wdb.ListContextSpeedTasks(ctx, store.Budget{MaxRows: 10000})
	if err != nil || len(dbRows) == 0 {
		return nil, knownTasks, knownBatches
	}
	out := make([]RunTask, 0, len(dbRows))
	for _, dbRow := range dbRows {
		id := dbRow.TaskID
		knownTasks[id] = true
		row := RunTask{TaskId: id, Kind: "context_speed", State: "failed", Error: Err("task_record_invalid"), ContextSpeed: &ContextSpeedTask{Stage: "failed"}}
		var wire speedTaskWire
		if json.Unmarshal([]byte(dbRow.TaskJSON), &wire) == nil && wire.Version == 1 && wire.Task.TaskId == id && wire.Task.Kind == "context_speed" && wire.Task.ContextSpeed != nil {
			v := wire.Task
			valid := true
			if v.ContextSpeed.Batch != nil {
				_, e := resolveUnderCanonical(canonResults, v.ContextSpeed.Batch.Path)
				valid = e == nil
			}
			if valid && v.ContextSpeed.Plan != nil {
				_, e := resolveUnderCanonical(canonW, v.ContextSpeed.Plan.Path)
				valid = e == nil
			}
			if valid {
				row = v
				if !terminal(row.State) {
					row.State, row.Error = "failed", Err("task_interrupted")
				}
			}
		}
		if row.ContextSpeed != nil && row.ContextSpeed.Batch != nil {
			knownBatches[row.ContextSpeed.Batch.Path] = true
		}
		out = append(out, row)
	}
	return out, knownTasks, knownBatches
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
	if !validNodeID(nodeID) || !validRemoteCacheID(taskID) {
		return inferyard.ContextSpeedResult{}, Err("invalid_request")
	}
	kvKey := "remote_speed:" + nodeID + "/" + taskID
	if cachedStr, ok := s.getStudioKV(kvKey); ok && cachedStr != "" {
		if parsed, parseErr := inferyard.ParseContextSpeedDocument([]byte(cachedStr)); parseErr == nil {
			return parsed, nil
		}
	}
	if cacheFile, apiErr := s.remoteSpeedCachePath(nodeID, taskID, false); apiErr == nil {
		if cachedRaw, err := os.ReadFile(cacheFile); err == nil {
			if parsed, parseErr := inferyard.ParseContextSpeedDocument(cachedRaw); parseErr == nil {
				return parsed, nil
			}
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
	s.setStudioKV(kvKey, string(raw), "")
	return parsed, nil
}
