package core

import (
	"context"
	"errors"
	"strings"
)

func stopContextError(ctx context.Context) *ApiError {
	if ctx == nil || ctx.Err() == nil {
		return nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return Err("engine_stop_failed")
	}
	return Err("cancelled")
}

type stopEntriesSpec struct {
	sweepID             string
	selectLocked        func() ([]*engineEntry, *ApiError)
	pendingLaunchLocked func() <-chan struct{}
	hasOrphanLocked     func([]*engineEntry) bool
	repeat              bool
}

func (s *Service) selectStopStep(ctx context.Context, spec stopEntriesSpec) (targets []*engineEntry, waitLaunch <-chan struct{}, apiErr *ApiError) {
	if apiErr = stopContextError(ctx); apiErr != nil {
		return nil, nil, apiErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if apiErr = stopContextError(ctx); apiErr != nil {
		return nil, nil, apiErr
	}
	if apiErr = s.sweepBlocksLocked(spec.sweepID); apiErr != nil {
		return nil, nil, apiErr
	}
	targets, apiErr = spec.selectLocked()
	if apiErr != nil {
		return nil, nil, apiErr
	}
	if len(targets) == 0 {
		if spec.pendingLaunchLocked != nil {
			waitLaunch = spec.pendingLaunchLocked()
		}
		if waitLaunch != nil && s.runsActiveLocked() {
			return nil, nil, Err("run_active")
		}
		return nil, waitLaunch, nil
	}
	if s.runsActiveLocked() {
		return nil, nil, Err("run_active")
	}
	for _, entry := range targets {
		s.stopEngineLocked(entry)
	}
	return targets, nil, nil
}

func (s *Service) waitEntriesStopped(ctx context.Context, targets []*engineEntry, hasOrphanLocked func([]*engineEntry) bool) *ApiError {
	for _, entry := range targets {
		if entry.done == nil {
			continue
		}
		select {
		case <-entry.done:
		case <-ctx.Done():
			return stopContextError(ctx)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if hasOrphanLocked(targets) {
		return Err("engine_orphaned")
	}
	for _, entry := range targets {
		if entry.state.State != "stopped" && entry.state.State != "failed" {
			return Err("engine_stop_failed")
		}
	}
	return nil
}

func (s *Service) stopEntriesAndWait(ctx context.Context, spec stopEntriesSpec) *ApiError {
	for {
		targets, waitLaunch, apiErr := s.selectStopStep(ctx, spec)
		if apiErr != nil {
			return apiErr
		}
		if len(targets) == 0 {
			if waitLaunch == nil {
				return nil
			}
			select {
			case <-waitLaunch:
				continue
			case <-ctx.Done():
				return stopContextError(ctx)
			}
		}
		if apiErr := s.waitEntriesStopped(ctx, targets, spec.hasOrphanLocked); apiErr != nil {
			return apiErr
		}
		if !spec.repeat {
			return nil
		}
	}
}

func (s *Service) anyPendingLaunchLocked() <-chan struct{} {
	if s.startingEngineDone != nil {
		return s.startingEngineDone
	}
	for _, ch := range s.startingServices {
		if ch != nil {
			return ch
		}
	}
	return nil
}

func (s *Service) StopEngine() (EngineState, *ApiError) {
	for {
		s.mu.Lock()
		if apiErr := s.sweepBlocksLocked(""); apiErr != nil {
			s.mu.Unlock()
			return EngineState{}, apiErr
		}
		if s.runsActiveLocked() {
			s.mu.Unlock()
			return EngineState{}, Err("run_active")
		}
		if primary := s.primaryEngineLocked(); primary != nil && isActiveServiceState(primary.state.State) {
			s.stopEngineLocked(primary)
			st := clone(primary.state)
			s.mu.Unlock()
			return st, nil
		}
		if waitLaunch := s.startingEngineDone; waitLaunch != nil {
			s.mu.Unlock()
			<-waitLaunch
			continue
		}
		if primary := s.primaryEngineLocked(); primary != nil {
			st := clone(primary.state)
			s.mu.Unlock()
			return st, nil
		}
		if st, ok := s.stopPrimaryManagedServiceLocked(); ok {
			s.mu.Unlock()
			return st, nil
		}
		if waitLaunch := s.anyPendingLaunchLocked(); waitLaunch != nil {
			s.mu.Unlock()
			<-waitLaunch
			continue
		}
		s.mu.Unlock()
		return EngineState{State: "stopped"}, nil
	}
}

func (s *Service) StopManagedServiceAndWait(ctx context.Context, serviceID string) *ApiError {
	return s.stopManagedServiceAndWait(ctx, serviceID, "")
}

func (s *Service) stopManagedServiceAndWait(ctx context.Context, serviceID, sweepID string) *ApiError {
	id := strings.TrimSpace(serviceID)
	if id == "" || id == primaryEngineServiceKey {
		return Err("invalid_request")
	}
	return s.stopEntriesAndWait(ctx, stopEntriesSpec{
		sweepID: sweepID,
		selectLocked: func() ([]*engineEntry, *ApiError) {
			if s.orphanedServices[id] != nil {
				return nil, Err("engine_orphaned")
			}
			if entry := s.findManagedEntryLocked(id); entry != nil && isActiveServiceState(entry.state.State) {
				return []*engineEntry{entry}, nil
			}
			return nil, nil
		},
		pendingLaunchLocked: func() <-chan struct{} { return s.startingServices[id] },
		hasOrphanLocked:     func([]*engineEntry) bool { return s.orphanedServices[id] != nil },
	})
}

func (s *Service) selectPrimaryEngineEntryLocked() *engineEntry {
	if primary := s.primaryEngineLocked(); primary != nil {
		if isActiveServiceState(primary.state.State) {
			return primary
		}
		return nil
	}
	if s.startingEngineDone != nil {
		return nil
	}
	for _, st := range s.managedServicesLocked() {
		if st.ServiceID != "" {
			if e := s.services[st.ServiceID]; e != nil && isActiveServiceState(e.state.State) {
				return e
			}
		}
	}
	return nil
}

func (s *Service) StopPrimaryEngineAndWait(ctx context.Context) *ApiError {
	return s.stopEntriesAndWait(ctx, stopEntriesSpec{
		selectLocked: func() ([]*engineEntry, *ApiError) {
			if s.orphan != nil {
				return nil, Err("engine_orphaned")
			}
			if entry := s.selectPrimaryEngineEntryLocked(); entry != nil {
				return []*engineEntry{entry}, nil
			}
			return nil, nil
		},
		pendingLaunchLocked: func() <-chan struct{} {
			if s.startingEngineDone != nil {
				return s.startingEngineDone
			}
			if s.primaryEngineLocked() != nil {
				return nil
			}
			return s.anyPendingLaunchLocked()
		},
		hasOrphanLocked: func(targets []*engineEntry) bool {
			return s.orphan != nil || (len(targets) > 0 && targets[0].state.ServiceID != "" && s.orphanedServices[targets[0].state.ServiceID] != nil)
		},
	})
}

func (s *Service) StopActiveServicesAndWait(ctx context.Context) *ApiError {
	return s.stopActiveServicesAndWait(ctx, "")
}

func (s *Service) stopActiveServicesAndWait(ctx context.Context, sweepID string) *ApiError {
	return s.stopEntriesAndWait(ctx, stopEntriesSpec{
		sweepID: sweepID,
		selectLocked: func() ([]*engineEntry, *ApiError) {
			if s.orphan != nil || len(s.orphanedServices) > 0 {
				return nil, Err("engine_orphaned")
			}
			var targets []*engineEntry
			s.forEachActiveEntryLocked(func(entry *engineEntry) { targets = append(targets, entry) })
			return targets, nil
		},
		pendingLaunchLocked: s.anyPendingLaunchLocked,
		hasOrphanLocked:     func([]*engineEntry) bool { return s.orphan != nil || len(s.orphanedServices) > 0 },
		repeat:              true,
	})
}
