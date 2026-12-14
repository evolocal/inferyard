package core

import (
	"cmp"
	"encoding/json"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/l10n"
	"os"
	"strings"
	"syscall"
	"time"
)

func (s *Service) lookupOrphanLocked(serviceID string, missingErr *ApiError) (*orphanEngine, EngineState, *ApiError) {
	if s.closing {
		return nil, EngineState{}, Err("service_closing")
	}
	if s.runsActiveLocked() {
		return nil, EngineState{}, Err("run_active")
	}
	var e *orphanEngine
	switch {
	case serviceID != "":
		e = s.orphanedServices[serviceID]
	case s.orphan != nil:
		e = s.orphan
	default:
		e = s.firstOrphanServiceLocked()
	}
	if e == nil {
		if missingErr != nil {
			return nil, EngineState{}, missingErr
		}
		return nil, EngineState{State: "stopped"}, nil
	}
	return e, EngineState{}, nil
}

func (s *Service) orphanTrackedLocked(e *orphanEngine) bool {
	return s.orphan == e || (e.state.ServiceID != "" && s.orphanedServices[e.state.ServiceID] == e)
}

func (s *Service) StopOrphanEngine() (EngineState, *ApiError) {
	return s.stopOrphanByID("", nil)
}

func (s *Service) DiscardOrphanRecord() (EngineState, *ApiError) {
	return s.discardOrphanByID("", Conflict("no_orphan_record"))
}

func (s *Service) stopOrphanByID(serviceID string, missingErr *ApiError) (EngineState, *ApiError) {
	id := strings.TrimSpace(serviceID)
	s.mu.Lock()
	e, fallback, apiErr := s.lookupOrphanLocked(id, missingErr)
	if e == nil || apiErr != nil {
		s.mu.Unlock()
		return fallback, apiErr
	}
	if e.state.State == "stopping" || !validOwner(e.owner) {
		st, err := clone(e.state), e.state.Error
		if e.state.State == "stopping" {
			err = nil
		}
		s.mu.Unlock()
		return st, err
	}
	owner, path := e.owner, e.path
	s.mu.Unlock()

	same, checkErr := s.ownedTreeAlive(&owner, path)
	var removeErr error
	if checkErr == nil && !same {
		removeErr = removeEngineOwner(path, owner)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.orphanTrackedLocked(e) {
		return EngineState{State: "stopped"}, nil
	}
	if e.state.State == "stopping" {
		return clone(e.state), nil
	}
	if checkErr != nil {
		e.state.Error = orphanIdentityError()
		s.Bus.Publish("engine.state", map[string]any{"engine": clone(e.state)})
		s.publishServicesStateLocked()
		return clone(e.state), e.state.Error
	}
	if !same {
		if removeErr != nil {
			return clone(e.state), &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.owner_remove_failed")}
		}
		s.detachOrphanEntryLocked(e, false)
		return EngineState{State: "stopped"}, nil
	}
	if s.closing {
		return EngineState{}, Err("service_closing")
	}
	if s.runsActiveLocked() {
		return EngineState{}, Err("run_active")
	}
	e.owner = owner
	e.state.State, e.state.Error, e.done = "stopping", nil, make(chan struct{})
	s.Bus.Publish("engine.state", map[string]any{"engine": clone(e.state)})
	s.publishServicesStateLocked()
	go s.stopOrphan(e)
	return clone(e.state), nil
}

func (s *Service) discardOrphanByID(serviceID string, missingErr *ApiError) (EngineState, *ApiError) {
	id := strings.TrimSpace(serviceID)
	s.mu.Lock()
	e, fallback, apiErr := s.lookupOrphanLocked(id, missingErr)
	if e == nil || apiErr != nil {
		s.mu.Unlock()
		return fallback, apiErr
	}
	if e.state.State == "stopping" {
		st := clone(e.state)
		s.mu.Unlock()
		return st, Err("engine_stopping")
	}
	path := e.path
	s.mu.Unlock()

	discardErr := s.removeDeadOwnerFile(path)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.orphanTrackedLocked(e) {
		return EngineState{State: "stopped"}, nil
	}
	if discardErr != nil {
		return clone(e.state), discardErr
	}
	s.detachOrphanEntryLocked(e, true)
	return EngineState{State: "stopped"}, nil
}

func (s *Service) removeDeadOwnerFile(path string) *ApiError {
	unlock, err := lockEngineOwner(path)
	if err != nil {
		return ownerRemovalError()
	}
	defer unlock()
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return ownerRemovalError()
	}
	var owner engineOwner
	if err == nil && json.Unmarshal(raw, &owner) == nil && validOwner(owner) {
		same, identityErr := s.ownedTreeAlive(&owner, "")
		if owner.Local && identityErr != nil {
			return orphanIdentityError()
		}
		if identityErr == nil && same {
			return &ApiError{Code: "engine_orphaned", Message: l10n.TR("core.engine.err.orphan_still_matches")}
		}
		if removeEngineOwnerLocked(path, owner) != nil {
			return ownerRemovalError()
		}
	} else if err == nil {
		if rmErr := os.Remove(path); rmErr != nil && !os.IsNotExist(rmErr) {
			return ownerRemovalError()
		}
	}
	return nil
}

func orphanIdentityError() *ApiError {
	return &ApiError{Code: "service_identity_unreadable", Message: l10n.TR("core.engine.err.orphan_tree_identity_unreadable")}
}

func ownerRemovalError() *ApiError {
	return &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.owner_read_or_remove_failed")}
}

func (s *Service) terminateOwnerProcess(owner *engineOwner, path string) *ApiError {
	if owner.Local {
		return s.terminateOwnedTree(owner, path)
	}
	for _, sig := range []os.Signal{syscall.SIGTERM, os.Kill} {
		same, err := s.ownedTreeAlive(owner, path)
		if err != nil {
			return orphanIdentityError()
		}
		if !same {
			return nil
		}
		if err := s.signalOwnedPID(owner.PID, sig); err != nil {
			if same, checkErr := s.ownedTreeAlive(owner, path); checkErr == nil && !same {
				return nil
			}
			return &ApiError{Code: "engine_stop_failed", Message: l10n.TR("core.engine.err.orphan_stop_failed")}
		}
		same, err = s.waitOwnerExit(owner, path, sig)
		if err != nil {
			return orphanIdentityError()
		}
		if !same {
			return nil
		}
		if sig == os.Kill {
			return &ApiError{Code: "engine_stop_failed", Message: l10n.TR("core.engine.err.orphan_still_running")}
		}
	}
	return nil
}

func (s *Service) waitOwnerExit(owner *engineOwner, path string, sig os.Signal) (bool, error) {
	timeout := cmp.Or(s.orphanStopTimeout, defaultGracefulStopTimeout)
	if sig == os.Kill {
		timeout = min(timeout, maxKillStopTimeout)
	}
	timer, ticker := time.NewTimer(timeout), time.NewTicker(treeStopPollInterval)
	defer timer.Stop()
	defer ticker.Stop()
	for {
		same, err := s.ownedTreeAlive(owner, path)
		if err != nil || !same {
			return same, err
		}
		select {
		case <-timer.C:
			return true, nil
		case <-ticker.C:
		}
	}
}

func (s *Service) stopOrphan(e *orphanEngine) {
	defer close(e.done)
	failure := s.terminateOwnerProcess(&e.owner, e.path)
	if failure == nil && removeEngineOwner(e.path, e.owner) != nil {
		failure = &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.owner_remove_failed")}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if failure == nil {
		s.detachOrphanEntryLocked(e, false)
		return
	}
	e.state.State, e.state.Error = "orphaned", failure
	s.Bus.Publish("engine.state", map[string]any{"engine": clone(e.state)})
	s.publishServicesStateLocked()
}

func (s *Service) signalOwnedPID(pid int64, sig os.Signal) error {
	if s.processSignal != nil {
		return s.processSignal(pid, sig)
	}
	return proctree.SignalPID(pid, sig)
}

func (s *Service) detachOrphanEntryLocked(e *orphanEngine, clearStoppedEngine bool) {
	if s.orphan == e {
		s.orphan = nil
	}
	if e.state.ServiceID != "" && s.orphanedServices[e.state.ServiceID] == e {
		delete(s.orphanedServices, e.state.ServiceID)
	}
	if clearStoppedEngine && s.engine != nil && (s.engine.state.State == "failed" || s.engine.state.State == "stopped") {
		s.engine = nil
	}
	s.Bus.Publish("engine.state", map[string]any{"engine": s.primaryManagedServiceLocked()})
	s.publishServicesStateLocked()
}
