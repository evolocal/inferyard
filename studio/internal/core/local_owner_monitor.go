package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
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
	if err == nil || err.Code != "not_found" || s.localOwner == nil {
		return st, err
	}
	owned, exists, checkErr := s.localOwnerCheckService(s.ctx, cleanID)
	if checkErr != nil {
		return EngineState{}, checkErr
	}
	if !exists || owned.State != "orphaned" {
		return st, err
	}
	if !stop {
		return s.discardManagedViaLocalOwner(s.ctx, cleanID)
	}
	return s.stopManagedViaLocalOwner(s.ctx, cleanID)
}

func (s *Service) stopManagedViaLocalOwner(ctx context.Context, serviceID string) (EngineState, *ApiError) {
	rec, err := s.StopLocalOwnedService(ctx, serviceID)
	if err != nil {
		return EngineState{}, err
	}
	st := localOwnedRecordToEngineState(rec, EngineState{}, false, EngineState{}, false)
	if st.State == "" {
		st.State = "stopped"
	}
	return st, nil
}

func (s *Service) discardManagedViaLocalOwner(ctx context.Context, serviceID string) (EngineState, *ApiError) {
	id := strings.TrimSpace(serviceID)
	switch {
	case id == "":
		return EngineState{}, Err("invalid_request")
	case s == nil || s.localOwner == nil:
		return EngineState{}, apiErrorWithDetail("not_found", "local node owner is not configured")
	case ctx != nil && ctx.Err() != nil:
		return EngineState{}, Err("cancelled")
	case s.Closing():
		return EngineState{}, Err("service_closing")
	}
	if err := s.guardLocalOwnerStopFor(""); err != nil {
		return EngineState{}, err
	}
	if !s.localOwner.hasCapability("discard_service") {
		return EngineState{}, apiErrorWithDetail("unsupported_daemon_capability", "local node daemon does not support DiscardService")
	}
	client := withMu(&s.localOwner.mu, func() *localnode.Client {
		return pick(s.localOwner.closed, (*localnode.Client)(nil), s.localOwner.client)
	})
	if client == nil {
		var rErr error
		client, rErr = s.localOwner.reconnect(ctx)
		if rErr != nil {
			return EngineState{}, Err("service_closing")
		}
		if !s.localOwner.hasCapability("discard_service") {
			return EngineState{}, apiErrorWithDetail("unsupported_daemon_capability", "local node daemon does not support DiscardService")
		}
	}
	rec, err := client.DiscardService(ctx, id)
	if err != nil && !strings.HasPrefix(err.Error(), "rpc ") {
		if fresh, rErr := s.localOwner.reconnect(ctx); rErr == nil {
			if !s.localOwner.hasCapability("discard_service") {
				return EngineState{}, apiErrorWithDetail("unsupported_daemon_capability", "local node daemon does not support DiscardService")
			}
			client = fresh
			rec, err = client.DiscardService(ctx, id)
		}
	}
	if err != nil {
		return EngineState{}, localOwnerRPCError(err)
	}
	if owned, e := client.ListServices(ctx); e == nil {
		s.localOwner.setCachedServices(owned)
	}
	s.invalidateGatewayEndpoints(localOwnerRecordEndpoint(rec))
	if s.Bus != nil {
		s.pub("services.state", map[string]any{"services": s.ManagedServices()})
	}
	st := localOwnedRecordToEngineState(rec, EngineState{}, false, EngineState{}, false)
	if st.State == "" {
		st.State = "stopped"
	}
	return st, nil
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

func (b *localOwnerBridge) hasCapability(cap string) bool {
	if b == nil || cap == "" {
		return false
	}
	return withMu(&b.mu, func() bool { return slices.Contains(b.capabilities, cap) })
}

func (b *localOwnerBridge) isStudioClient() bool {
	if b == nil {
		return false
	}
	return withMu(&b.mu, func() bool { return b.clientKind == localnode.ClientKindStudio })
}

func (b *localOwnerBridge) ackServiceExit(ctx context.Context, serviceID string, pid, startTicks int64) (bool, *ApiError) {
	if b == nil || !b.hasCapability("ack_service_exit") || strings.TrimSpace(serviceID) == "" || pid <= 0 || startTicks <= 0 {
		return false, nil
	}
	base := ctx
	if base == nil {
		base = context.Background()
	}
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(base), 2*time.Second)
	defer cancel()
	var acked bool
	err := b.withReadClient(ackCtx, func(rc *localnode.Client) (e error) {
		acked, e = rc.AckServiceExit(ackCtx, serviceID, pid, startTicks)
		return e
	})
	return acked, err
}

func localOwnerExitKey(r localnode.ServiceRecord) string {
	return fmt.Sprintf("%d:%d:%s", r.PID, r.StartTicks, r.UpdatedAt)
}

func (b *localOwnerBridge) claimExitReport(serviceID, exitKey string) bool {
	if b == nil || serviceID == "" {
		return false
	}
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	if b.reportedExits[serviceID] == exitKey {
		return false
	}
	if b.reportedExits == nil {
		b.reportedExits = map[string]string{}
	}
	b.reportedExits[serviceID] = exitKey
	return true
}

func (b *localOwnerBridge) clearStaleExitReport(serviceID string, newPID, newTicks int64) {
	if b == nil || serviceID == "" {
		return
	}
	prefix := fmt.Sprintf("%d:%d:", newPID, newTicks)
	b.cacheMu.Lock()
	if prev, ok := b.reportedExits[serviceID]; ok && (newPID <= 0 || !strings.HasPrefix(prev, prefix)) {
		delete(b.reportedExits, serviceID)
	}
	b.cacheMu.Unlock()
}

func (b *localOwnerBridge) runningRecordsForMemSample(fullSweep bool) []localnode.ServiceRecord {
	if b == nil {
		return nil
	}
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	var out []localnode.ServiceRecord
	for _, r := range b.cachedServices {
		if r.State != localnode.ServiceStateRunning || r.PID <= 0 {
			continue
		}
		if !fullSweep {
			if m, ok := b.memByID[r.ServiceID]; ok && m.pid == r.PID && m.ticks == r.StartTicks {
				continue
			}
		}
		cp := r
		cp.Workers = slices.Clone(r.Workers)
		out = append(out, cp)
	}
	return out
}

func (b *localOwnerBridge) applyMemSample(serviceID string, pid, ticks int64, sampled *float64) (EngineState, bool) {
	if b == nil {
		return EngineState{}, false
	}
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	idx := slices.IndexFunc(b.cachedServices, func(r localnode.ServiceRecord) bool {
		return r.ServiceID == serviceID
	})
	if idx < 0 {
		return EngineState{}, false
	}
	rec := b.cachedServices[idx]
	if rec.State != localnode.ServiceStateRunning || rec.PID != pid || rec.StartTicks != ticks {
		return EngineState{}, false
	}
	prevSample, hadSample := b.memByID[serviceID]
	var prev *float64
	if hadSample && prevSample.pid == pid && prevSample.ticks == ticks {
		prev = prevSample.gb
	}
	unchanged := (prev == nil) == (sampled == nil) && (prev == nil || math.Abs(*sampled-*prev) < localServiceMemPublishDeltaGB)
	if b.memByID == nil {
		b.memByID = map[string]localOwnerMemSample{}
	}
	if unchanged {
		if !hadSample || prevSample.pid != pid || prevSample.ticks != ticks {
			b.memByID[serviceID] = localOwnerMemSample{pid: pid, ticks: ticks, gb: cloneValPtr(sampled)}
		}
		return EngineState{}, false
	}
	b.memByID[serviceID] = localOwnerMemSample{pid: pid, ticks: ticks, gb: cloneValPtr(sampled)}
	meta, hasMeta := b.metaByID[serviceID]
	if hasMeta {
		meta = clone(meta)
	}
	st := localOwnedRecordToEngineState(rec, EngineState{}, false, meta, hasMeta)
	st.RuntimeMemoryGB = cloneValPtr(sampled)
	return st, true
}

func (s *Service) localOwnerServiceLocked(serviceID string) (EngineState, bool) {
	if s == nil || s.localOwner == nil {
		return EngineState{}, false
	}
	recs, meta := s.localOwner.snapshotCached()
	for _, r := range recs {
		if r.ServiceID == serviceID && isLocalOwnedVisibleState(r.State) {
			m, hasMeta := meta[r.ServiceID]
			return localOwnedRecordToEngineState(r, EngineState{}, false, m, hasMeta), true
		}
	}
	return EngineState{}, false
}

func (s *Service) mergeLocalOwnerPortsLocked(ports map[int]bool) {
	for p := range s.localOwnerActivePortsLocked() {
		ports[p] = true
	}
}

func (s *Service) localOwnerActivePortsLocked() map[int]bool {
	if s == nil || s.localOwner == nil {
		return nil
	}
	recs, _ := s.localOwner.snapshotCached()
	var ports map[int]bool
	for _, r := range recs {
		if r.State != localnode.ServiceStateRunning && r.State != localnode.ServiceStateStarting {
			continue
		}
		p := cmp.Or(r.Port, portFromEndpoint(r.Endpoint))
		if p > 0 {
			if ports == nil {
				ports = map[int]bool{}
			}
			ports[p] = true
		}
	}
	return ports
}

func formatEnvPairs(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := slices.Sorted(maps.Keys(env))
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

func localOwnerRPCError(err error) *ApiError {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return Err("cancelled")
	}
	msg := err.Error()
	for _, code := range []string{
		localnode.ErrIdentityUnverified.Error(),
		localnode.ErrCredentialArgumentForbidden.Error(),
		localnode.ErrProtocolMismatch.Error(),
		localnode.ErrVersionMismatch.Error(),
	} {
		if strings.Contains(msg, code) {
			return apiErrorWithDetail(code, msg)
		}
	}
	for _, reason := range []string{
		localnode.ErrServiceAlreadyRunning.Error(),
		localnode.ErrServiceStarting.Error(),
		localnode.ErrServiceNotRunning.Error(),
		localnode.ErrJobAlreadyExists.Error(),
		localnode.ErrClientIDInUse.Error(),
		localnode.ErrDaemonBusy.Error(),
		localnode.ErrDaemonDraining.Error(),
	} {
		if strings.Contains(msg, reason) {
			return Conflict(reason)
		}
	}
	if strings.Contains(msg, localnode.ErrServiceNotFound.Error()) || strings.Contains(msg, localnode.ErrJobNotFound.Error()) {
		return apiErrorWithDetail("not_found", msg)
	}
	return apiErrorWithDetail("internal_error", msg)
}
