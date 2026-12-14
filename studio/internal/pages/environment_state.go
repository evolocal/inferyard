package pages

import (
	"strings"

	"inferyard/studio/internal/core"
)

func (s *viewState) applyEnvironmentState(next core.EnvironmentState) {
	if next.Phase == "" {
		return
	}
	if s.envState.Phase != "" && next.Seq != 0 && next.Seq < s.envState.Seq {
		return
	}
	s.envState = next
	if next.Phase == core.EnvPhaseReady {
		s.envConfigOpen = false
	}
}

func (s *viewState) localEnvReady() bool {
	return s.ready.CLI.Status == "ok" && s.ready.Workspace.Initialized && s.ready.Results.Exists && s.ready.Models.Exists
}

func (s *viewState) environmentMissing() bool {
	return !s.localEnvReady()
}

func (s *viewState) effectiveEnvState() core.EnvironmentState {
	if s.envState.Phase != "" {
		return s.envState
	}
	r := s.ready
	dirsDone := r.Results.Exists && r.Models.Exists
	wsPath := strings.TrimSpace(emptyText(r.Workspace.Path))
	stepStatus := func(done bool) core.SetupStepStatus {
		return pick(done, core.StepDone, core.StepPending)
	}
	steps := []core.SetupStep{
		{ID: core.StepDirectories, Status: stepStatus(dirsDone), Summary: wsPath},
		{ID: core.StepWorkspace, Status: stepStatus(r.Workspace.Initialized)},
		{ID: core.StepDeviceScan, Status: stepStatus(s.device.CapturedAt != nil && s.device.LastError == nil)},
	}
	if s.localEnvReady() {
		return core.EnvironmentState{Phase: core.EnvPhaseReady, Steps: steps}
	}
	return core.EnvironmentState{Phase: core.EnvPhaseIdle, Steps: steps}
}

func (s *viewState) envStripVisible() bool {
	if !s.loaded || s.remoteView() {
		return false
	}
	st := s.effectiveEnvState()
	if st.Phase == core.EnvPhaseReady && s.localEnvReady() {
		return false
	}
	return st.Phase != core.EnvPhaseReady || !s.localEnvReady()
}

func (s *viewState) suppressOutdatedCLIError(e *core.ApiError) bool {
	if e == nil || (e.Code != "cli_outdated" && e.Code != "cli_unavailable") {
		return false
	}
	return s.envStripVisible()
}

func (s *viewState) startEnvironmentSetup() {
	if s.service == nil {
		return
	}
	s.service.StartEnvironmentSetup()
}

func (s *viewState) cancelEnvironmentSetup() {
	if s.service == nil {
		return
	}
	st := s.service.CancelEnvironmentSetup()
	s.applyEnvironmentState(st)
}

func (s *viewState) envErrorForAnnouncement() *core.ApiError {
	st := s.effectiveEnvState()
	if st.Phase == core.EnvPhaseFailed {
		return st.Error
	}
	return nil
}
