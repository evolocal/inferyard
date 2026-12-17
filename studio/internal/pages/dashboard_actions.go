package pages

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func (w *viewState) active() *inferyard.BundleProgress {
	if w.progress != nil {
		for i := range w.progress.Bundles {
			b := &w.progress.Bundles[i]
			if (len(w.task.bundles) == 0 || slices.Contains(w.task.bundles, b.Bundle)) && b.Phase != "run_complete" {
				return b
			}
		}
	}
	return nil
}

func (w *viewState) bindTarget() *inferyard.BundleProgress {
	if w.progress == nil {
		return nil
	}
	for i := range w.progress.Bundles {
		b := &w.progress.Bundles[i]
		if (len(w.task.bundles) > 0 && !slices.Contains(w.task.bundles, b.Bundle)) || b.Phase == "run_complete" {
			continue
		}
		if b.NextAction == "bind" || b.BoundPath == nil {
			return b
		}
	}
	return w.active()
}

func activeRunTask(tasks []core.RunTask) *core.RunTask {
	var fallback *core.RunTask
	for i := range tasks {
		if terminal(tasks[i].State) {
			continue
		}
		if !tasks[i].Queued {
			return &tasks[i]
		}
		fallback = &tasks[i]
	}
	return fallback
}

func (w *viewState) running() *core.RunTask { return activeRunTask(w.tasks) }

func (w *viewState) baseCommand() []string {
	if w.progress == nil {
		return nil
	}
	command := emptyText(w.progress.NextCommand)
	if b := w.active(); b != nil && b.NextAction == "resume" {
		command = emptyText(b.NextCommand)
	}
	args, e := inferyard.SplitCommand(command)
	if e != nil {
		return nil
	}
	if w.progress.NextAction == "prepare_candidate" {
		args = setArg(args, "--engine", w.engine)
	}
	if w.progress.NextAction == "device_check" && emptyText(w.ready.Models.Path) != "" {
		args = setArg(args, "--models-root", *w.ready.Models.Path)
	}
	return args
}

func (w *viewState) nextCommand() string {
	args := w.baseCommand()
	if args == nil {
		return ""
	}
	if w.progress.NextAction == "bind" {
		pid, _, _ := strings.Cut(w.process, " · ")
		args = setArg(setArg(args, "--pid", pid), "--endpoint", w.bindEndpoint)
	}
	return commandOf(args)
}

func (w *viewState) managedBindCommand() (string, *core.ApiError) {
	if w.engineState.State != "running" {
		return "", core.Err("invalid_request")
	}
	return w.bindCommand(strconv.FormatInt(w.engineState.Pid, 10), w.engineState.Endpoint)
}

func (w *viewState) bindCommand(pid, endpoint string) (string, *core.ApiError) {
	b := w.bindTarget()
	if b == nil || w.progress == nil {
		return "", core.Err("invalid_request")
	}
	if b.Phase == "bound_missing" {
		args, err := inferyard.SplitCommand(emptyText(b.NextCommand))
		if err != nil {
			args = w.baseCommand()
		}
		if len(args) < 2 || args[0] != "config" || args[1] != "bind" {
			return "", core.Err("invalid_request")
		}
		return commandOf(setArg(setArg(args, "--pid", pid), "--endpoint", endpoint)), nil
	}
	value, err := strconv.ParseInt(pid, 10, 64)
	if err != nil {
		return "", core.Err("invalid_request")
	}
	out, e := core.NextOutput(w.progress.Workspace, "bound", b.Bundle)
	if e != nil {
		return "", e
	}
	args, e := core.BindArgs(w.candidate, out, value, endpoint)
	if e != nil {
		return "", e
	}
	return commandOf(args), nil
}

func runWizardCommand(ctx context.Context, execute func(context.Context, core.WizardRequest) (core.WizardResult, *core.ApiError), command string) *core.ApiError {
	r, e := execute(ctx, core.WizardRequest{Command: command})
	if e != nil {
		return e
	}
	if r.ExitCode != 0 {
		return wizardFailure(r)
	}
	return nil
}

func waitForEngineStart(ctx context.Context, svc *core.Service, state core.EngineState) (core.EngineState, *core.ApiError) {
	var bus *core.EventBus
	if svc != nil {
		bus = svc.Bus
	}
	return waitForEngineState(ctx, bus, state, svc.Engine)
}

func waitForEngineState(ctx context.Context, bus *core.EventBus, state core.EngineState, readState func() core.EngineState) (core.EngineState, *core.ApiError) {
	var wake <-chan struct{}
	if bus != nil {
		var unsub func()
		wake, unsub, _ = bus.Subscribe()
		defer unsub()
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for state.State == "starting" || state.State == "stopping" {
		state = readState()
		if state.State != "starting" && state.State != "stopping" {
			break
		}
		select {
		case <-ctx.Done():
			return state, core.Err("cancelled")
		case <-wake:
		case <-ticker.C:
		}
	}
	return state, nil
}

func (w *viewState) startEngine() {
	if w.task.stage == "bind" && w.task.start.candidate != "" {
		w.retryBenchmark()
		return
	}
	if !w.beginStart() {
		return
	}
	candidate, bundle, workspace := w.candidate, *w.active(), w.progress.Workspace
	ctx, cancel := context.WithCancel(w.ctx)
	w.taskCancel = cancel
	w.guideWork(func() (string, *core.ApiError) {
		defer cancel()
		state, e := w.service.StartEngine(candidate)
		if e != nil {
			return "", e
		}
		if state.State == "starting" || state.State == "stopping" {
			state, e = waitForEngineStart(ctx, w.service, state)
			if e != nil {
				return "", e
			}
		}
		if state.State != "running" {
			if state.Error != nil {
				return "", state.Error
			}
			return "", core.Err("engine_start_failed")
		}
		if ctx.Err() != nil {
			return "", core.Err("cancelled")
		}
		if bundle.NextAction == "resume" || blockedPlan(bundle) {
			return l10n.TR("dashboard.toast.service_ready"), nil
		}
		command, _, e := benchmarkBindCommand(workspace, bundle, state)
		if e != nil {
			return "", e
		}
		if e := runWizardCommand(ctx, w.service.WizardExecute, command); e != nil {
			return "", e
		}
		return l10n.TR("dashboard.toast.service_started_bound"), nil
	})
}

func (w *viewState) stopEngine() {
	w.guideWorkWithRefresh(refreshCore, func() (string, *core.ApiError) {
		_, e := w.stopEngineCall()
		return "", e
	})
}

func setArg(args []string, flag, value string) []string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			args[i+1] = value
			return args
		}
	}
	return append(args, flag, value)
}

func commandOf(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = quote(a)
	}
	return "inferyard " + strings.Join(out, " ")
}

func (w *viewState) bindTargetBundle() string {
	if b := w.bindTarget(); b != nil {
		return b.Bundle
	}
	return ""
}

func (w *viewState) executeBindingFor(target, command string, e *core.ApiError) {
	if e != nil {
		w.failBindingFor(target, e)
		return
	}
	if w.busy {
		return
	}
	w.stepConnection()
	ctx, cancel := context.WithCancel(w.ctx)
	w.taskCancel = cancel
	w.guideWork(func() (string, *core.ApiError) {
		defer cancel()
		if e := runWizardCommand(ctx, w.service.WizardExecute, command); e != nil {
			w.updateView(func() { w.failBindingFor(target, e) })
			return "", e
		}
		w.updateView(w.clearRecoveredBinding)
		return l10n.TR("dashboard.toast.bind_done"), nil
	})
}

func (w *viewState) updateView(fn func()) {
	run := func() {
		if fn != nil {
			fn()
		}
		w.notifyAsync()
	}
	if w.updateWindow != nil {
		w.updateWindow(run)
		return
	}
	if w.win == nil {
		run()
		return
	}
	w.win.Update(run)
}

func (w *viewState) updateViewIfActive(fn func()) {
	if w.ctx != nil && w.ctx.Err() != nil {
		return
	}
	if w.updateWindow == nil && w.win == nil {
		return
	}
	w.updateView(func() {
		if w.ctx != nil && w.ctx.Err() != nil {
			return
		}
		fn()
	})
}

func (w *viewState) stepConnection() { w.bindFailure, w.failedBundle = nil, "" }

func (w *viewState) beginStart() bool {
	if w.busy || w.running() != nil || w.candidate == "" || w.candidateInvalid || w.active() == nil {
		return false
	}
	w.beginAttempt()
	return true
}

func (w *viewState) beginAttempt() {
	if w.bindFailure != nil && w.failure != nil && w.failure.Code == w.bindFailure.Code {
		w.failure = nil
	}
	w.bindFailure, w.failedBundle = nil, ""
}

func (w *viewState) failBinding(e *core.ApiError) {
	if e != nil {
		w.bindFailure, w.failure = e, e
	}
}

func (w *viewState) failBindingFor(bundle string, e *core.ApiError) {
	if e == nil {
		return
	}
	if bundle != "" {
		w.failedBundle = bundle
	}
	w.failBinding(e)
}

func (w *viewState) clearRecoveredBinding() {
	w.engineFailureCleared = w.engineFailureKey()
	w.bindFailure, w.task.failure, w.failure = nil, nil, nil
	if w.task.stage == "bind" {
		w.task.stage = ""
	}
}

func managedOwnsBundle(b inferyard.BundleProgress, state core.EngineState) bool {
	return state.State == "running" && state.Candidate != "" && b.CandidatePath != nil && state.Candidate == *b.CandidatePath
}

func executeExistingBundle(ctx context.Context, b inferyard.BundleProgress, workspace string, state core.EngineState, execute func(context.Context, core.WizardRequest) (core.WizardResult, *core.ApiError)) *core.ApiError {
	if blockedPlan(b) || b.NextAction == "none" {
		return core.Err("invalid_request")
	}
	args, err := inferyard.SplitCommand(emptyText(b.NextCommand))
	if err != nil {
		return core.Err("invalid_request")
	}
	switch {
	case b.NextAction == "resume":
		if state.State != "running" {
			return core.Err("invalid_request")
		}
		args = setArg(setArg(args, "--endpoint-url", state.Endpoint), "--server-pid", strconv.FormatInt(state.Pid, 10))
	case managedOwnsBundle(b, state):
		command, out, e := benchmarkBindCommand(workspace, b, state)
		if e != nil {
			return e
		}
		if e := runWizardCommand(ctx, execute, command); e != nil {
			return e
		}
		args = []string{"run", "--config", filepath.Join(out, "config.toml")}
	case b.NextAction == "run" && b.BoundPath != nil:
	default:
		return core.Err("invalid_request")
	}
	if ctx.Err() != nil {
		return core.Err("cancelled")
	}
	return runWizardCommand(ctx, execute, commandOf(args))
}
