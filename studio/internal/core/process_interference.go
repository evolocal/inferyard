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

// CloseInterferenceProcess gracefully requests exit for one verified local
// interference process group. Any target belonging to a Studio-managed service
// is stopped through Studio's managed lifecycle; all remaining targets go
// through identity-verified graceful termination. Refreshes device snapshot after.
func (s *Service) CloseInterferenceProcess(ctx context.Context, req platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, *ApiError) {
	if ctx == nil {
		ctx = s.ctx
	}
	if len(req.Targets) == 0 {
		return platforms.ProcessCloseResult{Status: "blocked"}, Err("invalid_request")
	}

	managedByPID := map[int]EngineState{}
	for _, svc := range s.ManagedServices() {
		if svc.ServiceID != "" && svc.Pid > 0 {
			managedByPID[int(svc.Pid)] = svc
		}
	}

	var managedStopped []int
	var externalTargets []platforms.ProcessCloseTarget
	stoppedServiceIDs := map[string]bool{}
	for _, tgt := range req.Targets {
		if svc, ok := managedByPID[tgt.PID]; ok && (svc.StartTicks <= 0 || svc.StartTicks == tgt.StartTicks) {
			if !stoppedServiceIDs[svc.ServiceID] {
				stoppedServiceIDs[svc.ServiceID] = true
				if apiErr := s.StopManagedServiceAndWait(ctx, svc.ServiceID); apiErr != nil {
					return platforms.ProcessCloseResult{Status: "blocked"}, apiErr
				}
			}
			managedStopped = append(managedStopped, tgt.PID)
			continue
		}
		externalTargets = append(externalTargets, tgt)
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
			if res.Status == "blocked" {
				res.Status = "requested"
			}
		}
	}

	_ = s.RefreshDevice()
	return res, nil
}
