package core

import (
	"cmp"
	"context"
	"strings"
	"time"

	"inferyard/internal/catalog"
	"inferyard/studio/internal/localnode"
)

func (b *localOwnerBridge) setCachedServicesWithVersion(recs []localnode.ServiceRecord, pid, ticks int64, rev uint64) {
	b.setCachedServices(recs)
	if b == nil {
		return
	}
	b.cacheMu.Lock()
	b.cachePID, b.cacheTicks, b.cacheRevision = pid, ticks, rev
	b.cacheMu.Unlock()
}

func (s *Service) ManagedServicesErr(ctx context.Context) ([]EngineState, *ApiError) {
	if err := s.localOwner.refreshIfChanged(ctx); err != nil {
		return nil, err
	}
	return withMu(&s.mu, s.managedServicesLocked), nil
}

func (s *Service) ManagedServiceErr(ctx context.Context, serviceID string) (EngineState, bool, *ApiError) {
	id := strings.TrimSpace(serviceID)
	if id == "" || id == primaryEngineServiceKey {
		return EngineState{}, false, nil
	}
	if err := s.localOwner.refreshIfChanged(ctx); err != nil {
		return EngineState{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if o := s.orphanedServices[id]; o != nil {
		return clone(o.state), true, nil
	}
	if e := s.findManagedEntryLocked(id); e != nil {
		return clone(e.state), true, nil
	}
	st, ok := s.localOwnerServiceLocked(id)
	return st, ok, nil
}

func (s *Service) localOwnerCheckService(ctx context.Context, serviceID string) (EngineState, bool, *ApiError) {
	if s == nil || s.localOwner == nil {
		return EngineState{}, false, nil
	}
	if err := s.localOwner.refreshIfChanged(ctx); err != nil {
		return EngineState{}, false, err
	}
	st, ok := s.localOwnerServiceLocked(strings.TrimSpace(serviceID))
	return st, ok, nil
}

func (s *Service) stopManagedOrLocalOwner(serviceID string) (EngineState, *ApiError) {
	id := strings.TrimSpace(serviceID)
	if id == "" || id == primaryEngineServiceKey {
		return EngineState{}, Err("invalid_request")
	}
	res, err := s.stopEntryAsync(id)
	if err == nil || err.Code != "not_found" || s.localOwner == nil {
		return res, err
	}
	_, exists, checkErr := s.localOwnerCheckService(s.ctx, id)
	if checkErr != nil {
		return EngineState{}, checkErr
	}
	if !exists {
		return res, err
	}
	return s.stopManagedViaLocalOwner(s.ctx, id)
}

func (s *Service) orphanOrLocalOwnerOp(id string, stop bool) (EngineState, *ApiError) {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return EngineState{}, Err("invalid_request")
	}
	st, err := s.mutateOrphanByID(cleanID, Err("not_found"), stop)
	if err == nil || err.Code != "not_found" || !stop || s.localOwner == nil {
		return st, err
	}
	owned, exists, checkErr := s.localOwnerCheckService(s.ctx, cleanID)
	if checkErr != nil {
		return EngineState{}, checkErr
	}
	if !exists || owned.State != "orphaned" {
		return st, err
	}
	return s.stopManagedViaLocalOwner(s.ctx, cleanID)
}

func (s *Service) refreshLocalOwnerAndLock() {
	_ = s.localOwner.refreshIfChanged(s.ctx)
	s.mu.Lock()
}

func (s *Service) localOwnerHasActiveLocked() bool {
	if s == nil || s.localOwner == nil {
		return false
	}
	recs, _ := s.localOwner.snapshotCached()
	for _, r := range recs {
		if r.State == localnode.ServiceStateRunning || r.State == localnode.ServiceStateStarting {
			return true
		}
	}
	return false
}

func (s *Service) localOwnerHasOrphanLocked() bool {
	if s == nil || s.localOwner == nil {
		return false
	}
	recs, _ := s.localOwner.snapshotCached()
	for _, r := range recs {
		if r.State == localnode.ServiceStateIdentityUnverified {
			return true
		}
	}
	return false
}

func (s *Service) addLocalOwnerMemoryLocked(reg registryData, hw catalog.MemoryPool, excludeID string, capTime time.Time, capErr error, seenIDs map[string]bool, used, reflected, exclReflected float64) (float64, float64, float64) {
	if s == nil || s.localOwner == nil {
		return roundMemoryGB(used), roundMemoryGB(reflected), roundMemoryGB(exclReflected)
	}
	recs, meta := s.localOwner.snapshotCached()
	for _, st := range mergeLocalOwnedServicesWithMeta(nil, recs, meta) {
		if seenIDs[st.ServiceID] || (st.State != "starting" && st.State != "running") || (hw.Known && !serviceUsesMemoryPool(hw, st.GPULayers)) {
			continue
		}
		seenIDs[st.ServiceID] = true
		usage, _, _ := ServiceMemoryUsage(st)
		if usage <= 0 {
			if ma, ok := modelAssetFromRegistry(reg, cmp.Or(st.ModelName, st.Model)); ok {
				_, _, usage, _ = EstimateModelAssetMemory(ma, st.Family, st.ContextSize, 1.0)
			}
		}
		if usage <= 0 {
			continue
		}
		startTime, startErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(st.StartedAt))
		ref := st.State == "running" && capErr == nil && startErr == nil && !startTime.After(capTime)
		if excludeID != "" && st.ServiceID == excludeID {
			if ref {
				exclReflected += usage
			}
			continue
		}
		used += usage
		if ref {
			reflected += usage
		}
	}
	return roundMemoryGB(used), roundMemoryGB(reflected), roundMemoryGB(exclReflected)
}
