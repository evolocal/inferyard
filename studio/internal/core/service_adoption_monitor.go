package core

import (
	"context"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"net/http"
	"strings"
	"time"
)

func (s *Service) terminateAdoptedOwner(e *engineEntry) *ApiError {
	failure := s.terminateOwnerProcess(&e.owner, e.ownerRef)
	if failure == nil && s.removeEngineOwnerRef(e.ownerRef, e.owner) != nil {
		return &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.owner_remove_failed")}
	}
	return failure
}

func (s *Service) stopAdoptedEngine(e *engineEntry) {
	if inferyard.IsStrataServerFamily(e.family) && e.wasHealthy && e.state.Endpoint != "" {
		_ = unloadPolystrata(e.state.Endpoint)
	}
	failure := s.terminateAdoptedOwner(e)
	s.mu.Lock()
	if failure != nil {
		e.state.State, e.state.Error = "failed", failure
		s.recordOrphanFromEntryLocked(e, failure)
	} else {
		e.state.State, e.state.Error = "stopped", nil
	}
	s.publishEngineLocked(e)
	s.mu.Unlock()
}

func (s *Service) markAdoptedEngineOrphaned(e *engineEntry) {
	s.mu.Lock()
	failure := orphanIdentityError()
	e.state.State, e.state.Error = "orphaned", failure
	s.recordOrphanFromEntryLocked(e, failure)
	if s.engine == e {
		s.engine = nil
	}
	if e.state.ServiceID != "" && s.services[e.state.ServiceID] == e {
		delete(s.services, e.state.ServiceID)
	}
	s.publishEngineLocked(e)
	s.mu.Unlock()
}

func (s *Service) markAdoptedEngineExited(e *engineEntry) {
	_ = s.recordUnexpectedStandaloneExit(e, nil)
	removeErr := s.removeEngineOwnerRef(e.ownerRef, e.owner)
	s.mu.Lock()
	var failure *ApiError
	if removeErr != nil {
		failure = &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.exited_owner_remove_failed")}
		s.recordOrphanFromEntryLocked(e, failure)
	} else {
		failure = &ApiError{Code: "engine_exited", Message: l10n.TR("core.engine.err.exited")}
	}
	e.state.State, e.state.Error = "failed", failure
	s.publishEngineLocked(e)
	s.mu.Unlock()
}

func (s *Service) failAdoptedEnginePreload(e *engineEntry, fatalErr, logPath string) {
	failure := s.terminateAdoptedOwner(e)
	s.mu.Lock()
	if failure != nil {
		e.state.State, e.state.Error = "failed", failure
		s.recordOrphanFromEntryLocked(e, failure)
	} else {
		e.state.State, e.state.Error = "failed", mlxVLMPreloadFailureError(fatalErr, logPath)
	}
	s.publishEngineLocked(e)
	s.mu.Unlock()
}

func (s *Service) markAdoptedEngineRunning(e *engineEntry, loadedModel string) {
	s.mu.Lock()
	if e.state.State == "starting" {
		e.wasHealthy, e.state.State = true, "running"
		if loadedModel != "" && strings.TrimSpace(e.state.ServedModel) != loadedModel {
			e.state.ServedModel = loadedModel
		}
		s.publishEngineLocked(e)
	}
	s.mu.Unlock()
}

func (s *Service) probeAdoptedStartingEngine(e *engineEntry, health *http.Client, lastMemSample *time.Time) (done, sampled bool) {
	s.mu.Lock()
	starting, endpoint, local, family, owner, logPath := e.state.State == "starting", e.state.Endpoint, e.state.Local, e.family, e.owner, e.state.LogPath
	s.mu.Unlock()
	if !starting || endpoint == "" {
		return false, false
	}
	probeRes := probeEngineHealthContext(context.Background(), health, endpoint, local, family, ownerUsesMLXVLMServer(owner))
	if probeRes.fatalErr != "" {
		s.failAdoptedEnginePreload(e, probeRes.fatalErr, logPath)
		return true, false
	}
	if !probeRes.ready {
		return false, false
	}
	s.markAdoptedEngineRunning(e, probeRes.loadedModel)
	s.maybeSampleRuntimeMemory(e, lastMemSample, true)
	return false, true
}

func (s *Service) pollAdoptedEngine(e *engineEntry, health *http.Client, lastMemSample *time.Time) bool {
	alive, err := s.ownedTreeAlive(&e.owner, e.ownerRef)
	s.syncEntryPIDSnapshot(e)
	if err != nil {
		s.markAdoptedEngineOrphaned(e)
		return true
	}
	if !alive {
		s.markAdoptedEngineExited(e)
		return true
	}
	done, sampled := s.probeAdoptedStartingEngine(e, health, lastMemSample)
	if done {
		return true
	}
	if !sampled {
		s.maybeSampleRuntimeMemory(e, lastMemSample, false)
	}
	return false
}

func (s *Service) monitorAdoptedEngine(e *engineEntry) {
	defer close(e.done)
	health, ticker := &http.Client{Timeout: 2 * time.Second}, time.NewTicker(s.adoptPollPeriod())
	defer ticker.Stop()
	var lastMemSample time.Time
	for {
		select {
		case <-e.detach:
			return
		case <-e.stop:
			s.stopAdoptedEngine(e)
			return
		case <-ticker.C:
			if s.pollAdoptedEngine(e, health, &lastMemSample) {
				return
			}
		}
	}
}
