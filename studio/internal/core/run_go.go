package core

import (
	"cmp"
	"context"
	"encoding/json"
	iyconfig "inferyard/internal/config"
	"inferyard/internal/evidence"
	iyruntime "inferyard/internal/runtime"
	"inferyard/studio/internal/inferyard"
	"slices"
	"strings"
	"sync"
)

type (
	singleRunExecFunc   func(context.Context, iyruntime.SingleRunOptions) iyruntime.RunResult
	batchRunExecFunc    func(context.Context, iyruntime.BatchRunOptions) iyruntime.RunResult
	contextSpeedPlanFn  func(iyconfig.ContextSpeedPlanOptions) (map[string]any, error)
)

var (
	runtimeHooksMu        sync.RWMutex
	executeSingleRunFn    singleRunExecFunc  = iyruntime.ExecuteSingleRun
	executeBatchRunFn     batchRunExecFunc   = iyruntime.ExecuteBatchRun
	writeContextSpeedPlan contextSpeedPlanFn = iyconfig.WriteContextSpeedPlan
)

func getExecuteSingleRun() singleRunExecFunc {
	runtimeHooksMu.RLock()
	defer runtimeHooksMu.RUnlock()
	return executeSingleRunFn
}

func getExecuteBatchRun() batchRunExecFunc {
	runtimeHooksMu.RLock()
	defer runtimeHooksMu.RUnlock()
	return executeBatchRunFn
}

func getWriteContextSpeedPlan() contextSpeedPlanFn {
	runtimeHooksMu.RLock()
	defer runtimeHooksMu.RUnlock()
	return writeContextSpeedPlan
}

func SetTestExecuteSingleRun(fn singleRunExecFunc) func() {
	runtimeHooksMu.Lock()
	prev := executeSingleRunFn
	if fn == nil {
		executeSingleRunFn = iyruntime.ExecuteSingleRun
	} else {
		executeSingleRunFn = fn
	}
	runtimeHooksMu.Unlock()
	return func() {
		runtimeHooksMu.Lock()
		executeSingleRunFn = prev
		runtimeHooksMu.Unlock()
	}
}

func SetTestExecuteBatchRun(fn batchRunExecFunc) func() {
	runtimeHooksMu.Lock()
	prev := executeBatchRunFn
	if fn == nil {
		executeBatchRunFn = iyruntime.ExecuteBatchRun
	} else {
		executeBatchRunFn = fn
	}
	runtimeHooksMu.Unlock()
	return func() {
		runtimeHooksMu.Lock()
		executeBatchRunFn = prev
		runtimeHooksMu.Unlock()
	}
}

func SetTestWriteContextSpeedPlan(fn contextSpeedPlanFn) func() {
	runtimeHooksMu.Lock()
	prev := writeContextSpeedPlan
	if fn == nil {
		writeContextSpeedPlan = iyconfig.WriteContextSpeedPlan
	} else {
		writeContextSpeedPlan = fn
	}
	runtimeHooksMu.Unlock()
	return func() {
		runtimeHooksMu.Lock()
		writeContextSpeedPlan = prev
		runtimeHooksMu.Unlock()
	}
}

type runExecResult struct {
	res iyruntime.RunResult
	err error
}

type dirtyRecovery struct {
	Confirm bool
	Token   string
	Note    string
}

func (s *Service) runtimeProcessStartTicksFn() func(int) (int64, error) {
	if s.identityReader == nil {
		return nil
	}
	reader := s.identityReader
	return func(pid int) (int64, error) { return reader(int64(pid)) }
}

func (s *Service) runRuntimeExec(ctx context.Context, fn func(context.Context) iyruntime.RunResult) (iyruntime.RunResult, error) {
	if !s.beginExec() {
		return cancelledRunResult(), context.Canceled
	}
	defer s.execWG.Done()
	if ctx == nil {
		ctx = cmp.Or[context.Context](s.ctx, context.Background())
	}
	if ctx.Err() != nil {
		return cancelledRunResult(), ctx.Err()
	}
	return fn(ctx), nil
}

func cancelledRunResult() iyruntime.RunResult {
	return iyruntime.RunResult{
		ExitCode:     inferyard.ExitCancelled,
		Status:       "interrupted",
		Completeness: "incomplete",
		Limitations:  []string{"cancelled"},
	}
}

func payloadInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
	}
	return 0
}

func liveInboxEventFromPayload(eventType string, payload map[string]any) (liveInboxEvent, bool) {
	kind := cmp.Or(eventType, mapString(payload, "kind"))
	if kind == "" {
		return liveInboxEvent{}, false
	}
	ev := liveInboxEvent{
		LiveEvent: inferyard.LiveEvent{
			Kind:      kind,
			RunID:     mapString(payload, "run_id"),
			RunPath:   mapString(payload, "run_path"),
			TrialID:   mapString(payload, "trial_id"),
			Completed: payloadInt(payload["completed"]),
		},
	}
	if row, ok := payload["row"]; ok && row != nil {
		switch r := row.(type) {
		case map[string]any:
			ev.rowMap = r
		case json.RawMessage:
			ev.Row = append(json.RawMessage(nil), r...)
		case []byte:
			ev.Row = append(json.RawMessage(nil), r...)
		default:
			if encoded, err := json.Marshal(r); err == nil {
				ev.Row = encoded
			}
		}
	}
	return ev, true
}

func newInboxLiveEmitter(inbox *liveEventInbox) *evidence.LiveEventEmitter {
	return evidence.NewLiveEventEmitter(func(eventType string, payload map[string]any) {
		if ev, ok := liveInboxEventFromPayload(eventType, payload); ok {
			inbox.push(ev)
		}
	})
}

func buildRunExit(res iyruntime.RunResult, a *aggregate) *RunExit {
	limits := slices.Clone(res.Limitations)
	if limits == nil {
		limits = []string{}
	}
	exit := &RunExit{
		ExitCode:     int64(res.ExitCode),
		CliStatus:    text(res.Status),
		Completeness: text(res.Completeness),
		Limitations:  limits,
	}
	if a != nil {
		exit.StopReason = a.stop
	}
	if exit.StopReason == nil && len(res.Details) > 0 {
		exit.StopReason = cmp.Or(text(res.Details["stop_reason"]), text(res.Details["last_stop_reason"]))
	}
	if res.ExitCode == inferyard.ExitIncomplete {
		exit.Completeness = ptr("incomplete")
	}
	return exit
}

func runtimeResultError(res iyruntime.RunResult) *ApiError {
	if res.ExitCode == 0 || res.ExitCode == inferyard.ExitIncomplete || res.ExitCode == inferyard.ExitCancelled {
		return nil
	}
	code := "cli_error"
	if res.ExitCode == inferyard.ExitBlocked {
		code = "cli_blocked"
	}
	e := Err(code)
	var rawDetails json.RawMessage
	if len(res.Details) > 0 {
		if encoded, err := json.Marshal(res.Details); err == nil {
			rawDetails = encoded
		}
	}
	populateCLIExecutionError(e, &inferyard.CommandResult{
		Limitations: slices.Clone(res.Limitations),
		Details:     rawDetails,
	}, []byte(res.Stderr))
	return e
}

// IncompleteRunError preserves structured exit metadata (stop_reason, limitations,
// exit_code, cli_status, completeness) when a terminal run task stops incomplete
// without an explicit task.Error.
func IncompleteRunError(task RunTask) *ApiError {
	e := Err("run_incomplete")
	details := map[string]any{}
	if state := strings.TrimSpace(task.State); state != "" && state != "done" {
		details["task_state"] = state
	}
	if task.Exit != nil {
		if len(task.Exit.Limitations) > 0 {
			e.Limitations = slices.Clone(task.Exit.Limitations)
		}
		if stop := strings.TrimSpace(str(task.Exit.StopReason)); stop != "" {
			details["stop_reason"] = stop
		}
		if task.Exit.ExitCode != 0 {
			details["exit_code"] = task.Exit.ExitCode
		}
		if status := strings.TrimSpace(str(task.Exit.CliStatus)); status != "" {
			details["cli_status"] = status
		}
		if comp := strings.TrimSpace(str(task.Exit.Completeness)); comp != "" {
			details["completeness"] = comp
		}
	}
	if len(details) > 0 {
		e.Details = details
	}
	return e
}

func (s *Service) executeRunInProcess(ctx context.Context, t *runEntry, emitter *evidence.LiveEventEmitter) runExecResult {
	s.releaseDBMemoryForModel(ctx)
	wdb := s.workspaceDBForWrite()
	rec := s.resolveRunRecovery(t)
	if t.Task.Kind == "resume" {
		opts := iyruntime.BatchRunOptions{
			ResumeFrom:          str(t.Task.ResumeFrom),
			EndpointURL:         t.resumeEndpoint,
			ServerPID:           cloneValPtr(t.resumeServerPID),
			RecoveryConfirm:     rec.Confirm,
			RecoveryToken:       rec.Token,
			RecoveryNote:        rec.Note,
			LiveEvents:          emitter,
			StatePath:           s.hostStatePath,
			ProcessStartTicksFn: s.runtimeProcessStartTicksFn(),
			WorkspaceDB:         wdb,
		}
		res, err := s.runRuntimeExec(ctx, func(callCtx context.Context) iyruntime.RunResult {
			return getExecuteBatchRun()(callCtx, opts)
		})
		return runExecResult{res: res, err: err}
	}
	opts := iyruntime.SingleRunOptions{
		ConfigPath:          str(t.Task.ConfigPath),
		Kind:                "run",
		RecoveryConfirm:     rec.Confirm,
		RecoveryToken:       rec.Token,
		RecoveryNote:        rec.Note,
		LiveEvents:          emitter,
		StatePath:           s.hostStatePath,
		ProcessStartTicksFn: s.runtimeProcessStartTicksFn(),
		WorkspaceDB:         wdb,
	}
	res, err := s.runRuntimeExec(ctx, func(callCtx context.Context) iyruntime.RunResult {
		return getExecuteSingleRun()(callCtx, opts)
	})
	return runExecResult{res: res, err: err}
}

func (s *Service) isStaleDirtyProcess(pid, ticks, newPID, newStartTicks int64) bool {
	if newPID == pid && newStartTicks == ticks {
		return false
	}
	alive, err := s.sameEngineProcess(engineProcessIdentity{PID: pid, StartTicks: ticks})
	return err == nil && !alive
}

func (s *Service) allDirtyProcessesStale(dirty *evidence.DirtyState, newPID, newStartTicks int64) bool {
	if !s.isStaleDirtyProcess(dirty.ServerPID, dirty.ProcessStartTicks, newPID, newStartTicks) {
		return false
	}
	for _, proc := range dirty.LocalProcesses {
		if !s.isStaleDirtyProcess(proc.PID, proc.StartTicks, newPID, newStartTicks) {
			return false
		}
	}
	return true
}

func (s *Service) readRecoverableDirtyState() *evidence.DirtyState {
	host, err := s.resolveHostStatePath()
	if err != nil || host == "" {
		return nil
	}
	dirty, err := evidence.ReadDirtyState(host)
	if err != nil || dirty == nil || dirty.DirtyToken == "" || dirty.ServerPID <= 0 || dirty.ProcessStartTicks <= 0 {
		return nil
	}
	return dirty
}

func (s *Service) dirtyRecoveryForProcess(newPID, newStartTicks int64) dirtyRecovery {
	if newPID <= 0 || newStartTicks <= 0 {
		return dirtyRecovery{}
	}
	dirty := s.readRecoverableDirtyState()
	if dirty == nil || !s.allDirtyProcessesStale(dirty, newPID, newStartTicks) {
		return dirtyRecovery{}
	}
	return dirtyRecovery{Confirm: true, Token: dirty.DirtyToken, Note: studioDirtyRecoveryNote}
}

func (s *Service) resolveConfigRunRecovery(cfgPath string) dirtyRecovery {
	_, _, _, pid, ticks, err := readConfigWithEndpoint(cfgPath)
	if err != nil {
		return dirtyRecovery{}
	}
	alive, checkErr := s.sameEngineProcess(engineProcessIdentity{PID: pid, StartTicks: ticks})
	if checkErr != nil || !alive {
		return dirtyRecovery{}
	}
	return s.dirtyRecoveryForProcess(pid, ticks)
}

func (s *Service) resolveResumeRunRecovery(serverPID *int) dirtyRecovery {
	if serverPID == nil || *serverPID <= 0 {
		return dirtyRecovery{}
	}
	pid := int64(*serverPID)
	ticks, err := s.processTicks(pid)
	if err != nil || ticks <= 0 {
		return dirtyRecovery{}
	}
	return s.dirtyRecoveryForProcess(pid, ticks)
}

func (s *Service) resolveRunRecovery(t *runEntry) dirtyRecovery {
	if t == nil {
		return dirtyRecovery{}
	}
	if t.local != nil && t.local.bound != nil {
		return s.dirtyRecoveryForProcess(t.local.bound.Pid, t.local.bound.StartTicks)
	}
	if cfg := str(t.Task.ConfigPath); cfg != "" {
		return s.resolveConfigRunRecovery(cfg)
	}
	if t.Task.Kind == "resume" {
		return s.resolveResumeRunRecovery(t.resumeServerPID)
	}
	return dirtyRecovery{}
}

type liveInboxEvent struct {
	inferyard.LiveEvent
	rowMap map[string]any
}

type liveEventInbox struct {
	mu     sync.Mutex
	events []liveInboxEvent
	wake   chan struct{}
}

func newLiveEventInbox() *liveEventInbox { return &liveEventInbox{wake: make(chan struct{}, 1)} }

func (q *liveEventInbox) push(ev liveInboxEvent) {
	q.mu.Lock()
	q.events = append(q.events, ev)
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *liveEventInbox) drain() []liveInboxEvent {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.events) == 0 {
		return nil
	}
	out := q.events
	q.events = nil
	return out
}

func classifyStandardRunState(ctx context.Context, tailErr error, outcome runExecResult) (string, *ApiError) {
	switch {
	case tailErr != nil:
		return "failed", Err("internal_error")
	case outcome.res.ExitCode == inferyard.ExitCancelled || ctx.Err() != nil:
		return "cancelled", nil
	case outcome.err != nil:
		return "failed", Err("internal_error")
	case outcome.res.ExitCode == inferyard.ExitComplete || outcome.res.ExitCode == inferyard.ExitIncomplete:
		return "done", nil
	default:
		return "failed", runtimeResultError(outcome.res)
	}
}

func (s *Service) finalizeStandardRun(ctx context.Context, t *runEntry, a *aggregate, tailErr error, outcome runExecResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t.commandActive, t.Task.FinishedAt = false, ptr(now())
	t.Task.Exit = buildRunExit(outcome.res, a)
	t.Task.State, t.Task.Error = classifyStandardRunState(ctx, tailErr, outcome)
	if ctx.Err() != nil && t.Task.State == "cancelled" {
		t.Task.Exit.ExitCode = inferyard.ExitCancelled
	}
	s.pruneTerminalRunsLocked()
	s.state(t)
}
