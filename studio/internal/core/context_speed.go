package core

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"inferyard/internal/evidence"
	iyruntime "inferyard/internal/runtime"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func (s *Service) resolveContextSpeedBackend(engine string) (string, *ApiError) {
	for _, entry := range s.registry().engines {
		if entry.engine.Name == engine {
			if entry.installation != "" {
				return "", Err("local_engine_context_speed_unsupported")
			}
			return NormalizeComputeBackend(entry.engine.Backend), nil
		}
	}
	return "", nil
}

func (s *Service) buildContextSpeedEntry(req StartContextSpeedRequest, speedBackend string) (*runEntry, *ApiError) {
	u := s.userSettings()
	w, results := workspaceRoot(u), s.resultsRoot(u)
	if w == nil || results == nil {
		return nil, Conflict("settings_incomplete")
	}
	id := uuid()
	ops, e := Resolve(*w, filepath.Join(*w, "context-speed-operations", id))
	if e != nil {
		return nil, Err("invalid_request")
	}
	batch, e := Resolve(*results, filepath.Join(*results, "context-speed-"+id))
	if e != nil {
		return nil, Conflict("output_root_outside_results")
	}
	recordRoot, e := Resolve(*w, filepath.Join(*w, "logs", "context-speed-tasks"))
	if e != nil {
		return nil, Err("invalid_request")
	}
	return &runEntry{
		Task: RunTask{
			TaskId: id, Kind: "context_speed", State: "starting", Backend: speedBackend, CreatedAt: now(),
			ContextSpeed: &ContextSpeedTask{Model: req.Model, Engine: req.Engine, Context: req.Context, Stage: "preparing", Operations: ops},
		},
		root: batch, recordRoot: recordRoot,
	}, nil
}

func (s *Service) StartContextSpeed(req StartContextSpeedRequest) (RunTask, *ApiError) {
	if req.Model == "" || req.Engine == "" || !inferyard.ValidContextSpeedContext(req.Context) {
		return RunTask{}, Err("invalid_request")
	}
	speedBackend, apiErr := s.resolveContextSpeedBackend(req.Engine)
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	t, apiErr := s.buildContextSpeedEntry(req, speedBackend)
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	ctx, cancel := context.WithCancel(s.ctx)
	t.cancel = cancel
	s.mu.Lock()
	defer s.mu.Unlock()
	if failure := s.admitContextSpeedLocked(t); failure != nil {
		cancel()
		return RunTask{}, failure
	}
	s.runs = append(s.runs, t)
	s.speedPreparing.Add(1)
	_ = s.Bus.Publish("run.state", map[string]any{"task": t.Task})
	go s.runContextSpeedPrepareAsync(ctx, cancel, t, req)
	return clone(t.Task), nil
}

func (s *Service) admitContextSpeedLocked(t *runEntry) *ApiError {
	if e := s.admitRunLocked(); e != nil {
		return e
	}
	if s.runsActiveLocked() {
		return Conflict("run_active")
	}
	if primary := s.primaryEngineLocked(); primary != nil && !terminalEngine(primary.state.State) {
		return Conflict("engine_active")
	}
	if err := s.saveSpeedTaskDB(s.currentWorkspaceRootLocked(), t.Task); err != nil {
		return Err("task_record_write_failed")
	}
	return nil
}

func (s *Service) runContextSpeedPrepareAsync(ctx context.Context, cancel context.CancelFunc, t *runEntry, req StartContextSpeedRequest) {
	defer s.speedPreparing.Done()
	defer cancel()
	failure := s.prepareContextSpeed(ctx, t, req)
	s.mu.Lock()
	failed := failure != nil || ctx.Err() != nil || s.closing
	if failed && failure == nil {
		s.mu.Unlock()
		s.cleanupContextSpeedOps(t)
		s.mu.Lock()
	}
	defer s.mu.Unlock()
	if failed {
		t.Task.State = "failed"
		if ctx.Err() != nil {
			t.Task.State = "cancelled"
		}
		t.Task.Error, t.Task.FinishedAt = failure, ptr(now())
	} else {
		t.Task.Queued, t.Task.ContextSpeed.Stage, t.cancel = true, "queued", nil
		s.signal()
	}
	s.state(t)
}

func terminalEngine(state string) bool { return state == "stopped" || state == "failed" }

func (s *Service) speedStage(t *runEntry, stage string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Task.ContextSpeed.Stage = stage
	s.state(t)
}

func speedFailureMessage(reason string) string {
	switch reason {
	case "human_corpus_review_required":
		return l10n.TR("core.context_speed.err.corpus_review_required")
	case "context_unsupported", "model_context_unsupported":
		return l10n.TR("core.context_speed.err.context_unsupported")
	case "device_preflight_blocked", "insufficient_host_memory", "insufficient_device_memory":
		return l10n.TR("core.context_speed.err.resource_budget_blocked")
	}
	return ""
}

type speedExecOutcome struct {
	res            iyruntime.RunResult
	err            error
	ownershipError bool
}

func (s *Service) applySpeedLiveEvents(t *runEntry, inbox *liveEventInbox, streamed *bool) {
	for _, ev := range inbox.drain() {
		if ev.Kind != inferyard.LiveEventBatchTrialSealed || ev.Completed <= 0 {
			continue
		}
		*streamed = true
		s.mu.Lock()
		if ev.Completed > t.Task.ContextSpeed.Completed {
			t.Task.ContextSpeed.Completed = ev.Completed
			s.state(t)
		}
		s.mu.Unlock()
	}
}

func (s *Service) checkSpeedDiskRuns(t *runEntry, cancel context.CancelFunc) bool {
	if t.Task.ContextSpeed.Plan == nil {
		return false
	}
	runs, e := evidence.ContextSpeedRuns(t.root, t.Task.ContextSpeed.Plan.SHA256, t.Task.ContextSpeed.Plan.TrialIDs)
	if e != nil {
		cancel()
		return true
	}
	count := 0
	for _, r := range runs {
		if r.State == evidence.Sealed {
			count++
		}
	}
	s.mu.Lock()
	if t.Task.ContextSpeed.Completed != count {
		t.Task.ContextSpeed.Completed = count
		s.state(t)
	}
	s.mu.Unlock()
	return false
}

func (s *Service) executeSpeedBatch(ctx context.Context, t *runEntry, emitter *evidence.LiveEventEmitter) speedExecOutcome {
	if e := s.speedExecutionBoundary(t); e != nil {
		return speedExecOutcome{res: iyruntime.RunResult{ExitCode: inferyard.ExitToolError}, err: e}
	}
	s.releaseDBMemoryForModel(ctx)
	eng := s.Engine()
	rec := s.dirtyRecoveryForProcess(eng.Pid, eng.StartTicks)
	opts := iyruntime.BatchRunOptions{
		PlanDir:             t.Task.ContextSpeed.Plan.Path,
		OutputRoot:          t.root,
		RecoveryConfirm:     rec.Confirm,
		RecoveryToken:       rec.Token,
		RecoveryNote:        rec.Note,
		LiveEvents:          emitter,
		StatePath:           s.hostStatePath,
		ProcessStartTicksFn: s.runtimeProcessStartTicksFn(),
		WorkspaceDB:         s.workspaceDBForWrite(),
	}
	res, err := s.runRuntimeExec(ctx, func(callCtx context.Context) iyruntime.RunResult {
		return getExecuteBatchRun()(callCtx, opts)
	})
	return speedExecOutcome{res: res, err: err}
}

func (s *Service) runSpeedProcess(ctx context.Context, cancel context.CancelFunc, t *runEntry, exclusivity *runExclusivityTracker) speedExecOutcome {
	inbox := newLiveEventInbox()
	emitter := newInboxLiveEmitter(inbox)
	done := make(chan speedExecOutcome, 1)
	go func() {
		done <- s.executeSpeedBatch(ctx, t, emitter)
	}()
	ticker := time.NewTicker(fallbackTailInterval)
	defer ticker.Stop()
	var completed speedExecOutcome
	var ownershipError, streamed bool
	for {
		select {
		case <-inbox.wake:
			s.applySpeedLiveEvents(t, inbox, &streamed)
		case completed = <-done:
			s.applySpeedLiveEvents(t, inbox, &streamed)
			if s.checkSpeedDiskRuns(t, cancel) {
				ownershipError = true
			}
			completed.ownershipError = ownershipError
			return completed
		case <-ticker.C:
			s.applySpeedLiveEvents(t, inbox, &streamed)
			exclusivity.poll(ctx, t)
			if !streamed && s.checkSpeedDiskRuns(t, cancel) {
				ownershipError = true
			}
		}
	}
}

func classifySpeedExecOutcome(ctx context.Context, outcome speedExecOutcome) (string, *ApiError) {
	switch {
	case outcome.ownershipError:
		return "failed", Err("run_identity_mismatch")
	case outcome.res.ExitCode == inferyard.ExitCancelled:
		return "cancelled", nil
	case outcome.res.ExitCode < 0:
		return "failed", Err("cli_forced_or_unfinished_exit")
	case outcome.err != nil && ctx.Err() == nil:
		return "failed", Err("cli_error")
	case outcome.res.ExitCode != 0 && outcome.res.ExitCode != inferyard.ExitIncomplete:
		return "failed", runtimeResultError(outcome.res)
	case ctx.Err() != nil:
		return "cancelled", nil
	default:
		return "done", nil
	}
}

func (s *Service) readAndApplySpeedResult(t *runEntry, state *string, failure **ApiError) {
	if _, e := os.Stat(filepath.Join(t.root, "batch.json")); e != nil {
		return
	}
	readCtx, stop := context.WithTimeout(context.WithoutCancel(s.ctx), 5*time.Second)
	s.mu.Lock()
	t.cancel, t.Task.ContextSpeed.Stage = stop, "reading"
	s.state(t)
	readingTask, recordRoot, taskID := clone(t.Task.ContextSpeed), t.recordRoot, t.Task.TaskId
	s.mu.Unlock()
	result, e := s.readContextSpeed(readCtx, taskID, readingTask)
	stop()
	if e == nil && result.ReadState == "readable" {
		if ws := s.currentWorkspaceRoot(); ws != "" {
			_ = s.saveSpeedResultDB(ws, taskID, result)
		} else if recordRoot != "" {
			_ = saveSpeedResult(recordRoot, taskID, result)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e != nil {
		if *state == "done" {
			*state = "failed"
		}
		if *failure == nil {
			*failure = e
		}
		return
	}
	t.Task.ContextSpeed.DisplayModel = result.Metadata.Model.DisplayName
	t.Task.ContextSpeed.DisplayEngine = result.Metadata.Engine.Release
	t.Task.ContextSpeed.Completed = result.Execution.Counts.Completed
	t.Task.ContextSpeed.Batch.Runs = []inferyard.SpeedRunRef{}
	for _, sample := range result.Samples {
		if sample.Run != nil {
			t.Task.ContextSpeed.Batch.Runs = append(t.Task.ContextSpeed.Batch.Runs, *sample.Run)
		}
	}
}

func isSpeedExecutionPhase(stage string) bool {
	switch stage {
	case "preparing", "binding", "planning", "measuring", "reading":
		return true
	default:
		return false
	}
}

func (s *Service) executeContextSpeed(t *runEntry) {
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	s.mu.Lock()
	t.cancel = cancel
	if t.Task.State == "cancelling" {
		cancel()
	} else {
		t.Task.State = "running"
	}
	t.Task.ContextSpeed.Stage, t.commandActive = "measuring", true
	s.state(t)
	s.mu.Unlock()
	exclusivity := s.startRunExclusivity(ctx, t)
	outcome := s.runSpeedProcess(ctx, cancel, t, exclusivity)
	s.mu.Lock()
	t.commandActive = false
	t.Task.Exit = buildRunExit(outcome.res, nil)
	s.mu.Unlock()
	state, failure := classifySpeedExecOutcome(ctx, outcome)
	s.readAndApplySpeedResult(t, &state, &failure)
	exclusivity.finish(t)
	s.cleanupContextSpeedOps(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Task.State, t.Task.Error, t.Task.FinishedAt = state, failure, ptr(now())
	if (state != "failed" && state != "cancelled") || !isSpeedExecutionPhase(t.Task.ContextSpeed.Stage) {
		t.Task.ContextSpeed.Stage = state
	}
	s.pruneTerminalRunsLocked()
	s.state(t)
}
