package core

import (
	"context"
	"time"
)

func (s *Service) beginExec() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.execClosed {
		return false
	}
	s.execWG.Add(1)
	return true
}

func (s *Service) Closing() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closing
}

func (s *Service) SetKeepServicesOnShutdown(keep bool) {
	s.mu.Lock()
	s.keepServicesOnShutdown = ptr(keep)
	s.mu.Unlock()
}

func (s *Service) ShutdownWithOptions(ctx context.Context, stopServices bool) error {
	s.SetKeepServicesOnShutdown(!stopServices)
	return s.Shutdown(ctx)
}

// Close gracefully shuts down the service and closes all SQLite database handles.
func (s *Service) Close() error {
	return s.Shutdown(context.Background())
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.beginShutdown()
	select {
	case <-s.shutdownDone:
		return s.shutdownError()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) recordShutdownError(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	if s.shutdownErr == nil {
		s.shutdownErr = err
	}
	s.mu.Unlock()
}

func (s *Service) shutdownError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shutdownErr
}

func (s *Service) beginShutdown() {
	s.shutdownOnce.Do(func() {
		var cancelledQueued []*runEntry
		s.mu.Lock()
		s.closing = true
		for _, t := range s.runs {
			if terminal(t.Task.State) {
				continue
			}
			if t.Task.Queued {
				t.Task.State, t.Task.Queued, t.Task.FinishedAt = "cancelled", false, ptr(now())
				cancelledQueued = append(cancelledQueued, t)
			} else {
				t.Task.State = "cancelling"
			}
			s.state(t)
		}
		s.cancel()
		s.mu.Unlock()
		for _, t := range cancelledQueued {
			s.cleanupQueuedRun(t)
		}
		s.CancelEnvironmentSetup()
		if s.chat != nil {
			s.chat.close()
		}
		s.closeNodesOnShutdown()
		go s.drainAndStopEnginesOnShutdown()
	})
}

func (s *Service) drainAndStopEnginesOnShutdown() {
	s.speedPreparing.Wait()
	<-s.queueDone
	s.waitSweepDone()
	s.waitEnvironmentDone()
	s.postSetupWG.Wait()
	s.mu.Lock()
	s.execClosed = true
	s.mu.Unlock()
	s.execWG.Wait()
	waitEntries, orphanDones, keepStandalone := s.stopManagedEnginesForShutdown()
	var discDone chan error
	if s.localOwner != nil {
		discDone = make(chan error, 1)
		go func() {
			discCtx, discCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer discCancel()
			discDone <- s.localOwner.disconnect(discCtx, !keepStandalone)
		}()
	}
	for _, e := range waitEntries {
		<-e.done
	}
	for _, done := range orphanDones {
		<-done
	}
	if discDone != nil {
		s.recordShutdownError(<-discDone)
	}
	s.cleanupUpdateStagingOnShutdown()
	s.closeDatabasesOnShutdown()
	close(s.shutdownDone)
}

func (s *Service) stopManagedEnginesForShutdown() ([]*engineEntry, []<-chan struct{}, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keepStandalone := EffectiveKeepServicesOnQuitValue(s.settings)
	if s.keepServicesOnShutdown != nil {
		keepStandalone = *s.keepServicesOnShutdown
	}
	var waitEntries []*engineEntry
	seenEntries := map[*engineEntry]bool{}
	handleEntry := func(e *engineEntry) {
		if e == nil || seenEntries[e] {
			return
		}
		seenEntries[e] = true
		if normalizeEngineOrigin(e.state.Origin) == EngineOriginStandalone && keepStandalone && (e.state.State == "starting" || e.state.State == "running") {
			s.detachEngineLocked(e)
		} else {
			s.stopEngineLocked(e)
		}
		waitEntries = append(waitEntries, e)
	}
	for _, svc := range s.services {
		handleEntry(svc)
	}
	var orphanDones []<-chan struct{}
	collectOrphan := func(o *orphanEngine) {
		if o != nil && o.state.State == "stopping" && o.done != nil {
			orphanDones = append(orphanDones, o.done)
		}
	}
	collectOrphan(s.orphan)
	for _, orphan := range s.orphanedServices {
		collectOrphan(orphan)
	}
	return waitEntries, orphanDones, keepStandalone
}

func (s *Service) admitRunLocked() *ApiError { return s.admitRunForLocked("") }

func (s *Service) sweepBlocksLocked(sweepID string) *ApiError {
	if s.localSweepBlocksLocked(sweepID) {
		return Conflict("sweep_active")
	}
	return nil
}

func (s *Service) localSweepBlocksLocked(sweepID string) bool {
	return s.activeSweep != "" && s.activeSweepNode == LocalNodeID && sweepID != s.activeSweep
}

func (s *Service) admitRunForLocked(sweepID string) *ApiError {
	if s.localSweepBlocksLocked(sweepID) {
		return Conflict("sweep_active")
	}
	if apiErr := s.admitDownloadLocked(); apiErr != nil {
		return apiErr
	}
	if s.hasActiveVenvUpgradeLocked() {
		return engineUpdatingError()
	}
	for _, t := range s.runs {
		if t.Task.ContextSpeed != nil && !terminal(t.Task.State) {
			return Conflict("context_speed_preparing")
		}
	}
	if primary := s.primaryEngineLocked(); (primary != nil && primary.state.State == "stopping") || (s.orphan != nil && s.orphan.state.State == "stopping") {
		return Err("engine_stopping")
	}
	return nil
}

func (s *Service) admitDownloadLocked() *ApiError {
	if s.closing {
		return Err("service_closing")
	}
	if s.updateApplying {
		return Conflict("update_applying")
	}
	if s.deletingAssets > 0 {
		return workspaceBusyError()
	}
	return nil
}

func (s *Service) runsActiveLocked() bool {
	for _, t := range s.runs {
		if !terminal(t.Task.State) {
			return true
		}
	}
	return false
}
