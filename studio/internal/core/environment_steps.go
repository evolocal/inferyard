package core

import (
	"cmp"
	"context"
	"inferyard/internal/provisioning"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (s *Service) waitExistingEnvRun(ctx context.Context, waitedRunID uint64, done <-chan struct{}) (EnvironmentState, *ApiError) {
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return s.EnvironmentStatus(), Err("cancelled")
		}
	}
	s.envMu.Lock()
	curRunID, st := s.envRunID, cloneEnvState(s.envState)
	s.envMu.Unlock()
	if curRunID != waitedRunID || st.Phase == EnvPhaseRunning || st.Phase == EnvPhaseCancelled {
		return st, Err("cancelled")
	}
	if st.Phase == EnvPhaseReady {
		return st, nil
	}
	if st.Error != nil {
		return st, st.Error
	}
	return st, Err("internal_error")
}

type envRunReservation struct {
	runID      uint64
	runCtx     context.Context
	cancel     context.CancelFunc
	prevCancel context.CancelFunc
	done       chan struct{}
}

func (s *Service) tryJoinRunningEnv(ctx context.Context, cancelExisting bool) (EnvironmentState, *ApiError, bool) {
	if cancelExisting {
		return EnvironmentState{}, nil, false
	}
	s.envMu.Lock()
	if s.envState.Phase != EnvPhaseRunning {
		s.envMu.Unlock()
		return EnvironmentState{}, nil, false
	}
	waitedRunID, done, hook := s.envRunID, s.envDone, s.envWaitHook
	if hook != nil {
		hook(waitedRunID)
	}
	s.envMu.Unlock()
	st, err := s.waitExistingEnvRun(ctx, waitedRunID, done)
	return st, err, true
}

func (s *Service) reserveEnvRun(ctx context.Context, trigger string, cancelExisting bool, r Readiness) (*envRunReservation, EnvironmentState, *ApiError) {
	s.envMu.Lock()
	if s.ctx != nil && s.ctx.Err() != nil {
		st := cloneEnvState(s.envState)
		s.envMu.Unlock()
		return nil, st, Err("service_closing")
	}
	if !cancelExisting && s.envState.Phase == EnvPhaseRunning {
		waitedRunID, done, hook := s.envRunID, s.envDone, s.envWaitHook
		if hook != nil {
			hook(waitedRunID)
		}
		s.envMu.Unlock()
		st, err := s.waitExistingEnvRun(ctx, waitedRunID, done)
		return nil, st, err
	}
	prevCancel := s.envCancel
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.envRunID++
	runID := s.envRunID
	s.envCancel, s.envDone = cancel, done
	s.envState = EnvironmentState{
		Seq:           s.envState.Seq,
		Phase:         EnvPhaseRunning,
		Trigger:       trigger,
		TargetVersion: envTargetVersion(),
		Steps:         defaultSetupSteps(r, false),
		Cancelable:    true,
	}
	s.publishEnvironmentLocked()
	s.envMu.Unlock()
	return &envRunReservation{runID: runID, runCtx: runCtx, cancel: cancel, prevCancel: prevCancel, done: done}, EnvironmentState{}, nil
}

func (s *Service) releaseEnvDone(done chan struct{}) {
	s.envMu.Lock()
	if s.envDone == done {
		s.envDone = nil
	}
	s.envMu.Unlock()
	close(done)
}

func (s *Service) executeEnvSteps(runID uint64, runCtx context.Context) (EnvironmentState, *ApiError) {
	if !s.isCurrentEnvRun(runID) || runCtx.Err() != nil {
		return s.markEnvCancelledIfCurrent(runID), Err("cancelled")
	}
	if apiErr := s.envStepDirectories(runID, runCtx); apiErr != nil {
		return s.failEnvStep(runID, StepDirectories, EnvPhaseFailed, apiErr)
	}
	if apiErr := s.envStepWorkspace(runID, runCtx); apiErr != nil {
		if runCtx.Err() != nil || apiErr.Code == "cancelled" {
			return s.markEnvCancelledIfCurrent(runID), Err("cancelled")
		}
		return s.failEnvStep(runID, StepWorkspace, EnvPhaseFailed, apiErr)
	}
	s.envStepDeviceScan(runID, runCtx)
	if !s.isCurrentEnvRun(runID) || runCtx.Err() != nil {
		return s.markEnvCancelledIfCurrent(runID), Err("cancelled")
	}
	s.envMu.Lock()
	ok := s.finishEnvironmentLocked(runID, EnvPhaseReady, nil)
	out := cloneEnvState(s.envState)
	s.envMu.Unlock()
	if ok && s.Bus != nil {
		_ = s.Bus.Publish("sync.reset", map[string]string{"reason": "environment_ready"})
	}
	return out, nil
}

func (s *Service) runEnvironmentSetup(ctx context.Context, trigger string, cancelExisting bool) (EnvironmentState, *ApiError) {
	if ctx == nil {
		ctx = cmp.Or[context.Context](s.ctx, context.Background())
	}
	if s.ctx != nil && s.ctx.Err() != nil {
		return s.EnvironmentStatus(), Err("service_closing")
	}
	if st, err, joined := s.tryJoinRunningEnv(ctx, cancelExisting); joined {
		return st, err
	}
	res, st, apiErr := s.reserveEnvRun(ctx, trigger, cancelExisting, s.Readiness())
	if res == nil {
		return st, apiErr
	}
	defer s.releaseEnvDone(res.done)
	if res.prevCancel != nil {
		res.prevCancel()
	}
	s.envExecMu.Lock()
	defer func() {
		s.envExecMu.Unlock()
		res.cancel()
	}()
	return s.executeEnvSteps(res.runID, res.runCtx)
}

func (s *Service) isCurrentEnvRun(runID uint64) bool {
	s.envMu.Lock()
	defer s.envMu.Unlock()
	return s.envRunID == runID
}

func (s *Service) markEnvCancelledIfCurrent(runID uint64) EnvironmentState {
	s.envMu.Lock()
	defer s.envMu.Unlock()
	if s.envRunID == runID && s.envState.Phase == EnvPhaseRunning {
		for i := range s.envState.Steps {
			if s.envState.Steps[i].Status == StepRunning {
				s.envState.Steps[i].Status = StepPending
				s.envState.Steps[i].Detail = ""
				s.envState.Steps[i].Progress = nil
			}
		}
		s.finishEnvironmentLocked(runID, EnvPhaseCancelled, nil)
	}
	return cloneEnvState(s.envState)
}

func (s *Service) failEnvStep(runID uint64, id SetupStepID, phase EnvironmentPhase, apiErr *ApiError) (EnvironmentState, *ApiError) {
	s.envMu.Lock()
	defer s.envMu.Unlock()
	if s.envRunID == runID {
		for i := range s.envState.Steps {
			if s.envState.Steps[i].ID == id {
				s.envState.Steps[i].Status = StepFailed
				s.envState.Steps[i].Progress = nil
				s.envState.Steps[i].Error = clone(apiErr)
				break
			}
		}
		s.finishEnvironmentLocked(runID, phase, apiErr)
	}
	return cloneEnvState(s.envState), apiErr
}

func (s *Service) envStepDirectories(runID uint64, ctx context.Context) *ApiError {
	if ctx.Err() != nil {
		return Err("cancelled")
	}
	r := s.Readiness()
	ws := strings.TrimSpace(str(r.Workspace.Path))
	if r.Results.Exists && r.Models.Exists && r.Workspace.Configured {
		s.updateEnvironmentStep(runID, StepDirectories, func(st *SetupStep) {
			st.Status, st.Summary, st.Detail, st.Error = StepDone, ws, "", nil
		})
		return nil
	}
	s.updateEnvironmentStep(runID, StepDirectories, func(st *SetupStep) {
		st.Status, st.Summary, st.Error = StepRunning, ws, nil
	})
	if ws != "" && !filepath.IsAbs(ws) {
		return Err("invalid_request")
	}
	if !r.Workspace.Initialized && ws != "" && !canInitWorkspaceDir(ws) {
		return Conflict("output_exists")
	}
	resp, apiErr := s.Provision()
	if apiErr != nil {
		return apiErr
	}
	ws = strings.TrimSpace(str(resp.Effective.WorkspaceRoot))
	s.updateEnvironmentStep(runID, StepDirectories, func(st *SetupStep) {
		st.Status, st.Summary, st.Detail, st.Error = StepDone, ws, "", nil
	})
	return nil
}

func (s *Service) envStepWorkspace(runID uint64, ctx context.Context) *ApiError {
	if ctx.Err() != nil {
		return Err("cancelled")
	}
	r := s.Readiness()
	if r.Workspace.Initialized {
		if ws := strings.TrimSpace(str(r.Workspace.Path)); ws != "" {
			syncWorkspaceBundles(ws)
		}
		s.updateEnvironmentStep(runID, StepWorkspace, func(st *SetupStep) {
			st.Status, st.Detail, st.Error = StepDone, "", nil
		})
		return nil
	}
	out := strings.TrimSpace(str(r.Workspace.Path))
	if out == "" || !filepath.IsAbs(out) {
		return Err("invalid_request")
	}
	s.updateEnvironmentStep(runID, StepWorkspace, func(st *SetupStep) {
		st.Status, st.Error = StepRunning, nil
	})
	if !canInitWorkspaceDir(out) {
		return Conflict("output_exists")
	}
	if os.MkdirAll(filepath.Dir(out), 0o700) != nil {
		return Err("internal_error")
	}
	if _, err := s.runProvisioning(ctx, func(callCtx context.Context) (map[string]any, error) {
		return initWorkspace(callCtx, provisioning.InitWorkspaceOptions{OutDir: out})
	}); err != nil {
		apiErr, _ := provisioningErrorToAPI(ctx, err)
		return apiErr
	}
	if !s.Readiness().Workspace.Initialized {
		return Err("settings_incomplete")
	}
	s.updateEnvironmentStep(runID, StepWorkspace, func(st *SetupStep) {
		st.Status, st.Detail, st.Error = StepDone, "", nil
	})
	return nil
}

func (s *Service) envStepDeviceScan(runID uint64, ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	s.updateEnvironmentStep(runID, StepDeviceScan, func(st *SetupStep) {
		st.Status, st.Error = StepRunning, nil
	})
	_ = s.RefreshAssets()
	_ = s.RefreshDevice()
	deadline := time.NewTimer(envDeviceWaitLimit)
	defer deadline.Stop()
	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()
	for {
		s.mu.Lock()
		refreshing := s.device.Refreshing
		captured := s.device.CapturedAt != nil
		lastErr := s.device.LastError
		s.mu.Unlock()
		if !refreshing && (captured || lastErr != nil) {
			status := StepDone
			if lastErr != nil {
				status = StepSkipped
			}
			s.updateEnvironmentStep(runID, StepDeviceScan, func(st *SetupStep) {
				st.Status, st.Detail, st.Error = status, "", nil
			})
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			s.updateEnvironmentStep(runID, StepDeviceScan, func(st *SetupStep) {
				st.Status, st.Detail, st.Error = StepSkipped, "", nil
			})
			return
		case <-ticker.C:
		}
	}
}
