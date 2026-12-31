package core

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"inferyard/studio/internal/localnode"
)

const defaultLocalOwnerWatchInterval = 500 * time.Millisecond

func (s *Service) initLocalEngineRuntime() {
	s.detectEngineOwner()
	s.startLocalOwnerWatcher()
}

func (s *Service) startLocalOwnerWatcher() {
	if s == nil || s.localOwner == nil {
		return
	}
	interval := cmp.Or(s.localOwner.watchInterval, defaultLocalOwnerWatchInterval)
	ctx := withMu(&s.mu, func() context.Context {
		if s.closing || s.ctx == nil || s.ctx.Err() != nil {
			return nil
		}
		return s.ctx
	})
	if ctx == nil {
		return
	}
	s.localOwner.watcherWG.Add(1)
	go func() {
		defer s.localOwner.watcherWG.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = s.syncLocalOwnerState(ctx)
			}
		}
	}()
}

func (s *Service) syncLocalOwnerState(ctx context.Context) error {
	if s == nil || s.localOwner == nil {
		return nil
	}
	before := s.localOwnerEndpointsSnapshot()
	changed, err := s.localOwner.syncBusIfChangedDetailed(ctx, s.Bus)
	if err != nil {
		return err
	}
	if changed {
		after := s.localOwnerEndpointsSnapshot()
		s.invalidateGatewayEndpoints(append(before, after...)...)
	}
	return nil
}

func (s *Service) localOwnerEndpointsSnapshot() []string {
	if s == nil || s.localOwner == nil {
		return nil
	}
	recs, _ := s.localOwner.snapshotCached()
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		if ep := localOwnerRecordEndpoint(r); ep != "" {
			out = append(out, ep)
		}
	}
	return out
}

func localOwnerRecordEndpoint(r localnode.ServiceRecord) string {
	if ep := strings.TrimSpace(r.Endpoint); ep != "" {
		return ep
	}
	if r.Port >= 1 && r.Port <= 65535 {
		return fmt.Sprintf("http://127.0.0.1:%d", r.Port)
	}
	return ""
}

func (s *Service) invalidateGatewayEndpoints(endpoints ...string) {
	if s == nil || len(endpoints) == 0 {
		return
	}
	gw := withMu(&s.mu, func() *LocalGateway { return s.localGateway })
	if gw == nil {
		return
	}
	seen := make(map[string]bool, len(endpoints))
	for _, raw := range endpoints {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		if normalized, ok := normalizeGatewayURL(trimmed, true, true); ok {
			gw.InvalidateUpstream(normalized)
		}
		gw.InvalidateUpstream(trimmed)
	}
}

func (s *Service) shutdownLocalOwner(ctx context.Context, keepStandalone bool) error {
	if s == nil || s.localOwner == nil {
		return nil
	}
	s.localOwner.watcherWG.Wait()
	return s.localOwner.disconnect(ctx, !keepStandalone)
}

func (s *Service) localOwnerServiceProbeLocked(serviceID string) (int, []int) {
	if s == nil || s.localOwner == nil || serviceID == "" {
		return 0, nil
	}
	recs, _ := s.localOwner.snapshotCached()
	for _, r := range recs {
		if r.ServiceID != serviceID || (r.State != localnode.ServiceStateRunning && r.State != localnode.ServiceStateStarting) {
			continue
		}
		port := cmp.Or(r.Port, portFromEndpoint(r.Endpoint))
		if port <= 0 {
			return 0, nil
		}
		var pids []int
		if r.PID > 0 {
			pids = append(pids, int(r.PID))
		}
		for _, w := range r.Workers {
			if w.PID > 0 {
				pids = append(pids, int(w.PID))
			}
		}
		return port, pids
	}
	return 0, nil
}

func (s *Service) firstActiveLocalOwnedLocked() (EngineState, bool) {
	if s == nil || s.localOwner == nil {
		return EngineState{}, false
	}
	recs, meta := s.localOwner.snapshotCached()
	for _, r := range recs {
		if r.State == localnode.ServiceStateRunning || r.State == localnode.ServiceStateStarting {
			m, hasMeta := meta[r.ServiceID]
			return localOwnedRecordToEngineState(r, EngineState{}, false, m, hasMeta), true
		}
	}
	return EngineState{}, false
}

func (s *Service) localOwnerPIDsOnPortLocked(port int) []int {
	if s == nil || s.localOwner == nil || port <= 0 {
		return nil
	}
	recs, _ := s.localOwner.snapshotCached()
	var pids []int
	for _, r := range recs {
		if r.State != localnode.ServiceStateRunning && r.State != localnode.ServiceStateStarting {
			continue
		}
		if cmp.Or(r.Port, portFromEndpoint(r.Endpoint)) != port {
			continue
		}
		if r.PID > 0 {
			pids = append(pids, int(r.PID))
		}
		for _, w := range r.Workers {
			if w.PID > 0 {
				pids = append(pids, int(w.PID))
			}
		}
	}
	return pids
}

func (s *Service) recordLocalOwnerCloseTargetsLocked(add func(pid int, svcID string, ticks int64)) {
	if s == nil || s.localOwner == nil || add == nil {
		return
	}
	recs, _ := s.localOwner.snapshotCached()
	for _, r := range recs {
		if !isLocalOwnedVisibleState(r.State) || strings.TrimSpace(r.ServiceID) == "" {
			continue
		}
		if r.PID > 0 {
			add(int(r.PID), r.ServiceID, r.StartTicks)
		}
		for _, w := range r.Workers {
			if w.PID > 0 {
				add(int(w.PID), r.ServiceID, w.StartTicks)
			}
		}
	}
}
