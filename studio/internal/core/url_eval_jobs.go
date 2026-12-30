package core

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"inferyard/internal/preflight"
	"inferyard/internal/supervisor"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const (
	maxRetainedURLEvalJobs = 50
	urlEvalJobMaxAge       = 24 * time.Hour
)

type URLEvalJob struct {
	TaskID              string    `json:"task_id"`
	NodeID              string    `json:"node_id"`
	Mode                string    `json:"mode"`
	Stage               string    `json:"stage"`
	ServiceID           string    `json:"service_id,omitempty"`
	Model               string    `json:"model,omitempty"`
	Engine              string    `json:"engine,omitempty"`
	ContextSize         int64     `json:"context_size,omitempty"`
	AutoAdjustedContext int       `json:"auto_adjusted_context,omitempty"`
	MemoryOverride      bool      `json:"memory_override,omitempty"`
	OutDir              string    `json:"out_dir,omitempty"`
	TaskIDs             []string  `json:"task_ids,omitempty"`
	Error               *ApiError `json:"error,omitempty"`
	UpdatedAt           string    `json:"updated_at"`
}

func isTerminalURLEvalStage(stage string) bool {
	return stage == "done" || stage == "failed" || stage == "cancelled"
}

func (s *Service) URLEvalJobs() []URLEvalJob {
	return withMu(&s.mu, func() []URLEvalJob {
		s.pruneURLEvalJobsLocked(time.Now().UTC())
		if len(s.urlEvalJobs) == 0 {
			return []URLEvalJob{}
		}
		out := make([]URLEvalJob, 0, len(s.urlEvalJobs))
		for _, job := range s.urlEvalJobs {
			out = append(out, clone(job))
		}
		slices.SortFunc(out, func(a, b URLEvalJob) int {
			if c := strings.Compare(b.UpdatedAt, a.UpdatedAt); c != 0 {
				return c
			}
			return strings.Compare(a.TaskID, b.TaskID)
		})
		return out
	})
}

func (s *Service) URLEvalJob(taskID string) (URLEvalJob, bool) {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return URLEvalJob{}, false
	}
	var out URLEvalJob
	ok := withMu(&s.mu, func() bool {
		job, exists := s.urlEvalJobs[id]
		if !exists {
			return false
		}
		out = clone(job)
		return true
	})
	return out, ok
}

func (s *Service) DismissURLEvalJob(taskID string) {
	id := strings.TrimSpace(taskID)
	changed := withMu(&s.mu, func() bool {
		if len(s.urlEvalJobs) == 0 {
			return false
		}
		if id == "" {
			removed := false
			for k, job := range s.urlEvalJobs {
				if isTerminalURLEvalStage(job.Stage) {
					delete(s.urlEvalJobs, k)
					removed = true
				}
			}
			return removed
		}
		if _, exists := s.urlEvalJobs[id]; !exists {
			return false
		}
		delete(s.urlEvalJobs, id)
		return true
	})
	if changed {
		s.pub(urlEvalEventKind, map[string]any{"task_id": id, "dismissed": true, "utc": now()})
	}
}

func (s *Service) recordURLEvalJob(nodeID, taskID, stage, outDir string, err *ApiError, extra map[string]any) URLEvalJob {
	ts := now()
	return withMu(&s.mu, func() URLEvalJob {
		if s.urlEvalJobs == nil {
			s.urlEvalJobs = map[string]URLEvalJob{}
		}
		job := s.urlEvalJobs[taskID]
		job.TaskID = taskID
		job.NodeID = cmp.Or(strings.TrimSpace(nodeID), job.NodeID, LocalNodeID)
		job.Stage = stage
		if od := strings.TrimSpace(outDir); od != "" {
			job.OutDir = od
		}
		if err != nil {
			job.Error = clone(err)
		} else if stage != "failed" {
			job.Error = nil
		}
		applyURLEvalJobExtra(&job, extra)
		job.UpdatedAt = ts
		s.urlEvalJobs[taskID] = job
		s.pruneURLEvalJobsLocked(time.Now().UTC())
		return clone(job)
	})
}

func applyURLEvalJobExtra(job *URLEvalJob, extra map[string]any) {
	if job == nil || len(extra) == 0 {
		return
	}
	if v, ok := extra["mode"].(string); ok && strings.TrimSpace(v) != "" {
		job.Mode = strings.TrimSpace(v)
	}
	if v, ok := extra["service_id"].(string); ok && strings.TrimSpace(v) != "" {
		job.ServiceID = strings.TrimSpace(v)
	}
	if v, ok := extra["model"].(string); ok && strings.TrimSpace(v) != "" {
		job.Model = strings.TrimSpace(v)
	}
	if v, ok := extra["engine"].(string); ok && strings.TrimSpace(v) != "" {
		job.Engine = strings.TrimSpace(v)
	}
	switch v := extra["context_size"].(type) {
	case int64:
		if v > 0 {
			job.ContextSize = v
		}
	case int:
		if v > 0 {
			job.ContextSize = int64(v)
		}
	}
	switch v := extra["auto_adjusted_context"].(type) {
	case int:
		if v > 0 {
			job.AutoAdjustedContext = v
		}
	case int64:
		if v > 0 {
			job.AutoAdjustedContext = int(v)
		}
	}
	if v, ok := extra["memory_override"].(bool); ok {
		job.MemoryOverride = v
	}
	if ids, ok := extra["task_ids"].([]string); ok && len(ids) > 0 {
		job.TaskIDs = slices.Clone(ids)
	}
}

func (s *Service) pruneURLEvalJobsLocked(ref time.Time) {
	if len(s.urlEvalJobs) == 0 {
		return
	}
	type termItem struct {
		id        string
		updatedAt string
	}
	var terms []termItem
	for id, job := range s.urlEvalJobs {
		if !isTerminalURLEvalStage(job.Stage) {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, job.UpdatedAt); err == nil && ref.Sub(t) > urlEvalJobMaxAge {
			delete(s.urlEvalJobs, id)
			continue
		}
		terms = append(terms, termItem{id: id, updatedAt: job.UpdatedAt})
	}
	if len(terms) <= maxRetainedURLEvalJobs {
		return
	}
	slices.SortFunc(terms, func(a, b termItem) int {
		if c := strings.Compare(b.updatedAt, a.updatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.id, b.id)
	})
	for _, drop := range terms[maxRetainedURLEvalJobs:] {
		delete(s.urlEvalJobs, drop.id)
	}
}

func (s *Service) adjustLocalURLEvalRunContext(modelName, engineName string, ctxSize int64, forceMemory bool) (int64, int, *ApiError) {
	if forceMemory {
		return ctxSize, 0, nil
	}
	assess := s.AssessServiceMemory(StandaloneStartRequest{Model: modelName, Engine: engineName, ContextSize: ctxSize})
	if !assess.Budget.Known || assess.Budget.Enough {
		return ctxSize, 0, nil
	}
	reg := s.registry()
	if m, ok := modelAssetFromRegistry(reg, modelName); ok && assess.Live.LiveFreeGB > 0 {
		fam := "llama-cpp"
		if i := slices.IndexFunc(reg.engines, func(e registryEntry) bool { return e.engine.Name == engineName || e.path == engineName }); i >= 0 {
			fam = cmp.Or(reg.engines[i].family, reg.engines[i].engine.Family, "llama-cpp")
		}
		if steppedCtx, stepped := StepDownContextToLiveBudget(int64Val(m.ContextLength), ctxSize, assess.Live.LiveFreeGB, func(c int64) (float64, bool) {
			_, _, tot, estOK := EstimateModelAssetMemory(m, fam, c, 1.0)
			return tot, estOK
		}); stepped && steppedCtx > 0 && steppedCtx < ctxSize {
			return steppedCtx, int(steppedCtx), nil
		}
	}
	memErr := insufficientMemoryAPIError(assess)
	mapPut(&memErr.Details, "model", any(modelName))
	mapPut(&memErr.Details, "engine", any(engineName))
	mapPut(&memErr.Details, "context_size", any(ctxSize))
	return ctxSize, 0, memErr
}

func (s *Service) finishURLEvalRunService(ctx context.Context, nodeID, taskID, outDir string, st EngineState, fields map[string]any) {
	if sid := strings.TrimSpace(st.ServiceID); sid != "" {
		fields["service_id"] = sid
	}
	switch st.State {
	case "running":
		s.publishURLEvalState(nodeID, taskID, "done", outDir, nil, fields)
	case "starting":
		s.publishURLEvalState(nodeID, taskID, "starting_service", outDir, nil, fields)
		stage, err := s.waitURLEvalServiceReady(ctx, nodeID, st.ServiceID)
		s.publishURLEvalState(nodeID, taskID, stage, outDir, err, fields)
	default:
		s.publishURLEvalState(nodeID, taskID, "failed", outDir, buildURLEvalServiceFailureError(&st, nil), fields)
	}
}

func (s *Service) waitURLEvalServiceReady(ctx context.Context, nodeID, serviceID string) (string, *ApiError) {
	sid := strings.TrimSpace(serviceID)
	if sid == "" {
		return "done", nil
	}
	wake, unsub, _ := s.Bus.Subscribe()
	defer unsub()
	for {
		stage, apiErr, done := s.checkURLEvalServiceReady(nodeID, sid)
		if done {
			return stage, apiErr
		}
		select {
		case <-ctx.Done():
			return "cancelled", nil
		case <-wake:
		}
	}
}

func (s *Service) checkURLEvalServiceReady(nodeID, serviceID string) (string, *ApiError, bool) {
	if isLocalNode(nodeID) {
		st, ok := s.ManagedService(serviceID)
		notice := findExitNoticeByServiceID(s.ExitedServiceNotices(), serviceID)
		if ok {
			switch st.State {
			case "running":
				return "done", nil, true
			case "starting", "stopping":
				return "", nil, false
			default:
				return "failed", buildURLEvalServiceFailureError(&st, notice), true
			}
		}
		return "failed", buildURLEvalServiceFailureError(nil, notice), true
	}
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		return "failed", apiErr, true
	}
	notice := findExitNoticeByServiceID(snap.ExitNotices, serviceID)
	if idx := slices.IndexFunc(snap.Services, func(sv EngineState) bool { return sv.ServiceID == serviceID }); idx >= 0 {
		sv := snap.Services[idx]
		switch sv.State {
		case "running":
			return "done", nil, true
		case "starting", "stopping":
			return "", nil, false
		default:
			return "failed", buildURLEvalServiceFailureError(&sv, notice), true
		}
	}
	return "failed", buildURLEvalServiceFailureError(nil, notice), true
}

func findExitNoticeByServiceID(notices []ServiceExitNotice, serviceID string) *ServiceExitNotice {
	for i := range notices {
		if notices[i].ServiceID == serviceID {
			n := notices[i]
			return &n
		}
	}
	return nil
}

func buildURLEvalServiceFailureError(svc *EngineState, notice *ServiceExitNotice) *ApiError {
	if svc != nil && svc.Error != nil {
		apiErr := clone(svc.Error)
		if notice != nil {
			if notice.Hint != "" && (apiErr.Details == nil || apiErr.Details["exit_hint"] == nil) {
				mapPut(&apiErr.Details, "exit_hint", any(notice.Hint))
			}
			if len(notice.LogTail) > 0 && (apiErr.Details == nil || apiErr.Details["log_tail"] == nil) {
				mapPut(&apiErr.Details, "log_tail", any(strings.Join(notice.LogTail, "\n")))
			}
		}
		return apiErr
	}
	if notice != nil {
		code := 0
		if notice.ExitCode != nil {
			code = *notice.ExitCode
		}
		f := supervisor.ClassifyStartFailure(supervisor.StartFailureInput{
			ExitCode: code,
			LogTail:  notice.LogTail,
		})
		if notice.Hint == ExitHintOOM && f.Code != supervisor.FailureOOM {
			f.Code, f.IsOOM = supervisor.FailureOOM, true
		}
		return buildClassifiedEngineAPIError(f, code, "", notice.LogTail, false, false)
	}
	if svc != nil && svc.State == "stopped" {
		return Err("engine_stopped")
	}
	return Err("engine_exited")
}

func urlEvalVerdictBlockError(verdict preflight.Verdict, ins inferyard.ModelInspectResult, mode string, forceMemory bool) *ApiError {
	switch verdict.Level {
	case preflight.LevelHardBlock:
		switch verdict.PrimaryReason {
		case preflight.ReasonSecurityBlocked:
			return urlEvalBlockedError(ins.Security)
		case preflight.ReasonInsufficientDisk:
			free := int64Val(verdict.Breakdown.DiskFreeBytes)
			return &ApiError{
				Code:    "insufficient_disk_space",
				Message: l10n.TR("device.label.insufficient_disk"),
				Details: map[string]any{"required_bytes": verdict.Breakdown.MinDiskBytes, "available_bytes": free, "verdict": verdict},
			}
		default:
			return &ApiError{
				Code:    cmp.Or(verdict.PrimaryReason, "unsupported_platform"),
				Message: l10n.TR("err.unsupported_platform"),
				Details: map[string]any{"reason": verdict.PrimaryReason, "verdict": verdict},
			}
		}
	case preflight.LevelSoftBlock:
		if verdict.PrimaryReason == preflight.ReasonSecurityBlocked {
			return urlEvalBlockedError(ins.Security)
		}
		if verdict.PrimaryReason == preflight.ReasonInsufficientMemory && mode != "download" && !forceMemory {
			estGB := bytesToRoundGB(verdict.Breakdown.EstimatedMemBytes)
			capGB := bytesToRoundGB(verdict.Breakdown.HardwareCapBytes)
			availGB := bytesToRoundGB(verdict.Breakdown.AvailableBytes)
			var altVariants []map[string]any
			var remoteNodes []map[string]any
			for _, act := range verdict.Actions {
				switch act.Kind {
				case preflight.ActionSwitchVariant:
					altVariants = append(altVariants, map[string]any{"id": act.VariantID, "label": act.Label, "detail": act.Detail})
				case preflight.ActionSwitchNode:
					remoteNodes = append(remoteNodes, map[string]any{"node_id": act.NodeID, "node_name": act.NodeName, "label": act.Label})
				}
			}
			return &ApiError{
				Code: "insufficient_memory",
				Message: l10n.TRf("core.url_eval.err.insufficient_memory",
					"estimated", fmt.Sprintf("%.1f", estGB),
					"cap", fmt.Sprintf("%.1f", capGB),
				),
				Details: map[string]any{
					"estimated_gb":         estGB,
					"required_gb":          estGB,
					"cap_gb":               capGB,
					"available_gb":         availGB,
					"remaining_gb":         availGB,
					"weights_gb":           bytesToRoundGB(verdict.Breakdown.WeightsBytes),
					"kv_gb":                bytesToRoundGB(verdict.Breakdown.KVBytes),
					"assumed_context_size": verdict.Breakdown.AssumedContextSize,
					"alternatives":         altVariants,
					"remote_alternatives":  remoteNodes,
					"actions":              verdict.Actions,
					"verdict":              verdict,
				},
			}
		}
	}
	return nil
}
