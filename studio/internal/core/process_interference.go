package core

import (
	"context"
	"sort"
	"strings"

	"inferyard/internal/platforms"
)

var closeInterferenceProcesses = platforms.CloseInterferenceProcesses

// SetTestCloseInterferenceProcess overrides CloseInterferenceProcesses in tests.
func SetTestCloseInterferenceProcess(fn func(context.Context, platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, error)) func() {
	prev := closeInterferenceProcesses
	closeInterferenceProcesses = fn
	return func() { closeInterferenceProcesses = prev }
}

type studioCloseTarget struct {
	serviceID  string
	primary    bool
	startTicks int64
}

func (s *Service) snapshotStudioCloseTargets() map[int]studioCloseTarget {
	s.mu.Lock()
	defer s.mu.Unlock()

	targets := make(map[int]studioCloseTarget)
	addService := func(st EngineState) {
		if st.Pid <= 0 {
			return
		}
		if id := strings.TrimSpace(st.ServiceID); id != "" {
			targets[int(st.Pid)] = studioCloseTarget{serviceID: id, startTicks: st.StartTicks}
		}
	}
	for _, entry := range s.services {
		if entry != nil && isActiveServiceState(entry.state.State) {
			addService(entry.state)
		}
	}
	for _, orphan := range s.orphanedServices {
		if orphan != nil {
			addService(orphan.state)
		}
	}
	if s.engine != nil && isActiveServiceState(s.engine.state.State) && s.engine.state.Pid > 0 {
		pid := int(s.engine.state.Pid)
		if id := strings.TrimSpace(s.engine.state.ServiceID); id != "" && s.findManagedEntryLocked(id) != nil {
			targets[pid] = studioCloseTarget{serviceID: id, startTicks: s.engine.state.StartTicks}
		} else {
			targets[pid] = studioCloseTarget{primary: true, startTicks: s.engine.state.StartTicks}
		}
	}
	if s.orphan != nil && s.orphan.state.Pid > 0 {
		targets[int(s.orphan.state.Pid)] = studioCloseTarget{primary: true, startTicks: s.orphan.state.StartTicks}
	}
	return targets
}

// CloseInterferenceProcess gracefully requests exit for one verified local
// interference process group. Any target belonging to Studio's primary engine
// or a managed service is stopped through Studio's lifecycle (preserving active
// run guards); remaining targets go through identity-verified graceful exit.
func (s *Service) CloseInterferenceProcess(ctx context.Context, req platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, *ApiError) {
	if ctx == nil {
		ctx = s.ctx
	}
	if len(req.Targets) == 0 {
		return platforms.ProcessCloseResult{Status: "blocked"}, Err("invalid_request")
	}

	studioByPID := s.snapshotStudioCloseTargets()
	type matchedStudioTarget struct {
		pid   int
		match studioCloseTarget
	}
	var studioTargets []matchedStudioTarget
	var externalTargets []platforms.ProcessCloseTarget
	for _, tgt := range req.Targets {
		if match, ok := studioByPID[tgt.PID]; ok && (match.startTicks <= 0 || match.startTicks == tgt.StartTicks) {
			studioTargets = append(studioTargets, matchedStudioTarget{pid: tgt.PID, match: match})
			continue
		}
		externalTargets = append(externalTargets, tgt)
	}

	var managedStopped []int
	stoppedServiceIDs := map[string]bool{}
	stoppedPrimary := false
	for _, st := range studioTargets {
		if st.match.primary {
			if !stoppedPrimary {
				stoppedPrimary = true
				if apiErr := s.StopPrimaryEngineAndWait(ctx); apiErr != nil {
					return platforms.ProcessCloseResult{Status: "blocked"}, apiErr
				}
			}
		} else if !stoppedServiceIDs[st.match.serviceID] {
			stoppedServiceIDs[st.match.serviceID] = true
			if apiErr := s.StopManagedServiceAndWait(ctx, st.match.serviceID); apiErr != nil {
				return platforms.ProcessCloseResult{Status: "blocked"}, apiErr
			}
		}
		managedStopped = append(managedStopped, st.pid)
	}

	var res platforms.ProcessCloseResult
	if len(externalTargets) == 0 {
		sort.Ints(managedStopped)
		res = platforms.ProcessCloseResult{
			Status:     "closed",
			ClosedPIDs: managedStopped,
		}
	} else {
		extRes, err := closeInterferenceProcesses(ctx, platforms.ProcessCloseRequest{
			Name:    strings.TrimSpace(req.Name),
			Targets: externalTargets,
		})
		if err != nil {
			return platforms.ProcessCloseResult{Status: "blocked"}, Err("invalid_request")
		}
		res = extRes
		if len(managedStopped) > 0 {
			res.ClosedPIDs = append(res.ClosedPIDs, managedStopped...)
			sort.Ints(res.ClosedPIDs)
			if res.Status == "already_exited" && len(res.SkippedReasons) == 0 {
				res.Status = "closed"
			}
		}
	}

	_ = s.RefreshDevice()
	return res, nil
}
