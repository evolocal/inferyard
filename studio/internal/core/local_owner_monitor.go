package core

import (
	"cmp"
	"context"
	"net/http"
	"strings"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/supervisor"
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

func (b *localOwnerBridge) updateServiceMetaIfMatch(serviceID string, pid, ticks int64, mutate func(*EngineState)) bool {
	if b == nil || serviceID == "" {
		return false
	}
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	st, ok := b.metaByID[serviceID]
	if !ok || (pid > 0 && st.Pid != pid) || (ticks > 0 && st.StartTicks != ticks) {
		return false
	}
	mutate(&st)
	b.metaByID[serviceID] = clone(st)
	return true
}

func (b *localOwnerBridge) deleteServiceMetaIfMatch(serviceID string, pid, ticks int64) {
	if b == nil || serviceID == "" {
		return
	}
	b.cacheMu.Lock()
	if st, ok := b.metaByID[serviceID]; ok && (pid <= 0 || st.Pid == pid) && (ticks <= 0 || st.StartTicks == ticks) {
		delete(b.metaByID, serviceID)
	}
	b.cacheMu.Unlock()
}

func (b *localOwnerBridge) registerMonitor(serviceID string, cancel context.CancelFunc) {
	if b == nil {
		return
	}
	b.cacheMu.Lock()
	if prev := b.monitors[serviceID]; prev != nil {
		prev()
	}
	if b.monitors == nil {
		b.monitors = map[string]context.CancelFunc{}
	}
	b.monitors[serviceID] = cancel
	b.cacheMu.Unlock()
}

func (b *localOwnerBridge) unregisterMonitor(serviceID string, cancel context.CancelFunc) {
	if b == nil {
		return
	}
	b.cacheMu.Lock()
	if cur, ok := b.monitors[serviceID]; ok && cur != nil {
		delete(b.monitors, serviceID)
	}
	b.cacheMu.Unlock()
	cancel()
}

func (b *localOwnerBridge) cancelServiceMonitor(serviceID string) {
	if b == nil || serviceID == "" {
		return
	}
	b.cacheMu.Lock()
	cancel := b.monitors[serviceID]
	delete(b.monitors, serviceID)
	b.cacheMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (b *localOwnerBridge) cancelAllMonitors() {
	if b == nil {
		return
	}
	b.cacheMu.Lock()
	var cancels []context.CancelFunc
	for id, fn := range b.monitors {
		if fn != nil {
			cancels = append(cancels, fn)
		}
		delete(b.monitors, id)
	}
	b.cacheMu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

func (s *Service) startLocalOwnedReadinessMonitor(state EngineState) {
	if s == nil || s.localOwner == nil || strings.TrimSpace(state.Endpoint) == "" {
		return
	}
	b := s.localOwner
	b.mu.Lock()
	closed := b.closed
	if !closed {
		b.monitorWG.Add(1)
	}
	b.mu.Unlock()
	if closed {
		return
	}
	parentCtx := s.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	monCtx, cancel := context.WithCancel(parentCtx)
	b.registerMonitor(state.ServiceID, cancel)
	go func() {
		defer b.monitorWG.Done()
		defer b.unregisterMonitor(state.ServiceID, cancel)
		health := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 2}}
		defer health.CloseIdleConnections()
		deadline := time.Now().Add(s.effectiveEngineReadyTimeout(&engineEntry{family: state.Family, state: state}))
		ticker := time.NewTicker(engineInitialProbeInterval)
		defer ticker.Stop()
		useModelsFallback := false
		reqMLXVLM := state.Family == "mlx-lm" && strings.EqualFold(strings.TrimSpace(state.ModelKind), "vlm")
		for {
			outcome := probeEngineHealthWithMetadata(monCtx, health, supervisor.HealthProbeOptions{
				Endpoint:            state.Endpoint,
				Family:              state.Family,
				AllowModelsFallback: state.Local,
				UseModelsFallback:   useModelsFallback,
				RequireMLXVLM:       reqMLXVLM,
			})
			if monCtx.Err() != nil {
				return
			}
			useModelsFallback = useModelsFallback || outcome.health.UseModelsFallback
			if outcome.health.Ready {
				if _, mErr := s.markLocalOwnedServiceReady(monCtx, state.ServiceID, state.Pid, state.StartTicks); mErr != nil {
					return
				}
				if b.updateServiceMetaIfMatch(state.ServiceID, state.Pid, state.StartTicks, func(st *EngineState) {
					st.State = "running"
					applyObservedEngineState(st, outcome.servedModel, outcome.contextWindow)
				}) && s.Bus != nil {
					s.pub("services.state", map[string]any{"services": s.ManagedServices()})
				}
				return
			}
			if outcome.health.FatalErr != "" || time.Now().After(deadline) {
				b.deleteServiceMetaIfMatch(state.ServiceID, state.Pid, state.StartTicks)
				_, _ = s.StopLocalOwnedService(context.Background(), state.ServiceID)
				if s.Bus != nil {
					s.pub("services.state", map[string]any{"services": s.ManagedServices()})
				}
				return
			}
			if err := b.refreshIfChanged(monCtx); err == nil {
				if cur, ok := s.localOwnerServiceLocked(state.ServiceID); !ok || cur.Pid != state.Pid || cur.StartTicks != state.StartTicks {
					b.deleteServiceMetaIfMatch(state.ServiceID, state.Pid, state.StartTicks)
					return
				}
			}
			select {
			case <-monCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *Service) markLocalOwnedServiceReady(ctx context.Context, serviceID string, pid, startTicks int64) (localnode.ServiceRecord, *ApiError) {
	if s == nil || s.localOwner == nil {
		return localnode.ServiceRecord{}, apiErrorWithDetail("not_found", "local node owner is not configured")
	}
	client := withMu(&s.localOwner.mu, func() *localnode.Client {
		return pick(s.localOwner.closed, (*localnode.Client)(nil), s.localOwner.client)
	})
	if client == nil {
		var rErr error
		client, rErr = s.localOwner.reconnect(ctx)
		if rErr != nil {
			return localnode.ServiceRecord{}, Err("service_closing")
		}
	}
	rec, err := client.MarkServiceReady(ctx, serviceID, pid, startTicks)
	if err != nil && !strings.HasPrefix(err.Error(), "rpc ") {
		if fresh, rErr := s.localOwner.reconnect(ctx); rErr == nil {
			client = fresh
			rec, err = client.MarkServiceReady(ctx, serviceID, pid, startTicks)
		}
	}
	if err != nil {
		return rec, localOwnerRPCError(err)
	}
	if owned, lErr := client.ListServices(ctx); lErr == nil {
		s.localOwner.setCachedServices(owned)
	}
	return rec, nil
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
