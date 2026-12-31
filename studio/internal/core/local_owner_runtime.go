package core

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"inferyard/studio/internal/localnode"
)

const defaultLocalOwnerWatchInterval = 500 * time.Millisecond

func (s *Service) initLocalEngineRuntime() {
	s.detectEngineOwner()
	if s.localOwner != nil {
		recs, meta := s.localOwner.snapshotCached()
		s.reconcileLocalOwnerExits(s.ctx, meta, recs, true)
	}
	s.startLocalOwnerWatcher()
}

func (s *Service) localOwnerWatcherIntervals() (time.Duration, time.Duration, time.Duration) {
	base := cmp.Or(s.localOwner.watchInterval, defaultLocalOwnerWatchInterval)
	customMem := withMu(&s.mu, func() time.Duration { return s.runtimeMemInterval })
	mem := cmp.Or(customMem, defaultRuntimeMemSampleInterval)
	tick := base
	if customMem > 0 && customMem < tick {
		tick = customMem
	}
	return base, mem, tick
}

func (s *Service) startLocalOwnerWatcher() {
	if s == nil || s.localOwner == nil {
		return
	}
	_, _, tickInterval := s.localOwnerWatcherIntervals()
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
		ticker := time.NewTicker(tickInterval)
		defer ticker.Stop()
		var lastMem time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = s.syncLocalOwnerState(ctx)
				_, memInterval, wantTick := s.localOwnerWatcherIntervals()
				if wantTick != tickInterval {
					ticker.Reset(wantTick)
					tickInterval = wantTick
				}
				s.maybeSampleLocalOwnerMemory(ctx, &lastMem, memInterval)
			}
		}
	}()
}

func (s *Service) syncLocalOwnerState(ctx context.Context) error {
	if s == nil || s.localOwner == nil {
		return nil
	}
	before := s.localOwnerEndpointsSnapshot()
	_, prevMeta := s.localOwner.snapshotCached()
	changed, err := s.localOwner.syncBusIfChangedDetailed(ctx, s.Bus)
	if err != nil {
		return err
	}
	if changed {
		afterRecs, _ := s.localOwner.snapshotCached()
		after := localOwnerRecordEndpoints(afterRecs)
		s.invalidateGatewayEndpoints(append(before, after...)...)
		s.reconcileLocalOwnerExits(ctx, prevMeta, afterRecs, false)
	}
	s.publishLocalOwnerPrimaryIfChanged()
	return nil
}

func samePrimaryPublishedState(a, b EngineState) bool {
	aErr, bErr := "", ""
	if a.Error != nil {
		aErr = a.Error.Code
	}
	if b.Error != nil {
		bErr = b.Error.Code
	}
	return a.State != "" && a.State == b.State && a.Pid == b.Pid && a.StartTicks == b.StartTicks &&
		a.ServedModel == b.ServedModel && a.ContextSize == b.ContextSize && aErr == bErr
}

func (b *localOwnerBridge) syncPrimaryPublished(st EngineState, has bool) (EngineState, bool) {
	if b == nil {
		return EngineState{}, false
	}
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	prev, hadPrev := b.metaByID[primaryEngineServiceKey]
	if !has {
		if hadPrev && prev.State == "stopped" {
			delete(b.metaByID, primaryEngineServiceKey)
			return EngineState{State: "stopped"}, true
		}
		return EngineState{}, false
	}
	if hadPrev && samePrimaryPublishedState(prev, st) {
		return EngineState{}, false
	}
	if b.metaByID == nil {
		b.metaByID = map[string]EngineState{}
	}
	stored := clone(st)
	stored.ServiceID, stored.RuntimeMemoryGB = primaryEngineServiceKey, nil
	b.metaByID[primaryEngineServiceKey] = stored
	return clone(st), true
}

func (s *Service) publishLocalOwnerPrimaryIfChanged() {
	if s == nil || s.localOwner == nil || s.Closing() {
		return
	}
	st, ok := s.localOwnerPrimaryStateLocked()
	if pubSt, changed := s.localOwner.syncPrimaryPublished(st, ok); changed {
		s.pub("engine.state", map[string]any{"engine": pubSt})
	}
}

func (s *Service) reconcileLocalOwnerExits(ctx context.Context, prevMeta map[string]EngineState, recs []localnode.ServiceRecord, whileAway bool) {
	if s == nil || s.localOwner == nil || !s.localOwner.isStudioClient() || len(recs) == 0 || s.Closing() {
		return
	}
	ws := str(workspaceRoot(s.userSettings()))
	for _, r := range recs {
		if r.State != localnode.ServiceStateExited || r.ExitAcked || r.OwnerKind != localnode.ClientKindStudio || r.Retention == localnode.RetentionStopWithOwner || r.ServiceID == primaryEngineServiceKey || localOwnedRecordOrigin(r.Origin) != EngineOriginStandalone {
			continue
		}
		exitKey := localOwnerExitKey(r)
		if !s.localOwner.claimExitReport(r.ServiceID, exitKey) {
			continue
		}
		meta := prevMeta[r.ServiceID]
		if meta.Pid > 0 && r.PID > 0 && (meta.Pid != r.PID || meta.StartTicks != r.StartTicks) {
			meta = EngineState{}
		}
		extraArgs := slices.Clone(r.ExtraArgs)
		if len(extraArgs) == 0 {
			extraArgs = slices.Clone(meta.ExtraArgs)
		}
		notice := ServiceExitNotice{
			ServiceID:     r.ServiceID,
			PresetName:    meta.PresetName,
			Model:         cmp.Or(meta.ModelName, r.Model),
			Engine:        cmp.Or(meta.EngineName, r.Engine),
			Port:          cmp.Or(r.Port, meta.Port, portFromEndpoint(r.Endpoint)),
			RequestedPort: meta.RequestedPort,
			LANAccess:     meta.LANAccess,
			ContextSize:   cmp.Or(r.ContextSize, meta.ContextSize),
			GPULayers:     cloneValPtr(meta.GPULayers),
			Threads:       cloneValPtr(meta.Threads),
			ExtraArgs:     extraArgs,
			LogPath:       cmp.Or(r.LogFile, meta.LogPath),
			ExitCode:      cloneValPtr(r.ExitCode),
			WhileAway:     whileAway,
		}
		if whileAway {
			notice.DetectedAt = now()
			notice.ExitedAt = r.UpdatedAt
		} else {
			notice.ExitedAt = cmp.Or(r.UpdatedAt, now())
		}
		if reason := strings.TrimSpace(r.ExitReason); reason != "" {
			if notice.Hint == "" {
				notice.Hint = detectServiceExitHintFromInput(r.ExitCode, "", []string{reason}, strings.Contains(strings.ToLower(reason), "timeout"), false)
			}
			if len(notice.LogTail) == 0 {
				notice.LogTail = []string{reason}
			}
		}
		if err := s.recordExitNotice(ws, notice, r.Model, cmp.Or(r.Engine, meta.Family), r.Endpoint, !whileAway); err == nil && s.localOwner.hasCapability("ack_service_exit") {
			_, _ = s.localOwner.ackServiceExit(ctx, r.ServiceID, r.PID, r.StartTicks)
		}
	}
}

func collectLocalOwnerServicePIDs(r localnode.ServiceRecord) []int {
	var pids []int
	seen := map[int]bool{}
	add := func(p int64) {
		if p <= 0 {
			return
		}
		ip := int(p)
		if !seen[ip] {
			seen[ip] = true
			pids = append(pids, ip)
		}
	}
	add(r.PID)
	for _, w := range r.Workers {
		add(w.PID)
	}
	return pids
}

func (s *Service) maybeSampleLocalOwnerMemory(ctx context.Context, last *time.Time, interval time.Duration) {
	if s == nil || s.localOwner == nil || s.Closing() || (ctx != nil && ctx.Err() != nil) {
		return
	}
	fullSweep := last == nil || last.IsZero() || time.Since(*last) >= interval
	targets := s.localOwner.runningRecordsForMemSample(fullSweep)
	if len(targets) == 0 {
		if fullSweep && last != nil {
			*last = time.Now()
		}
		return
	}
	for _, r := range targets {
		if s.Closing() || (ctx != nil && ctx.Err() != nil) {
			return
		}
		pids := collectLocalOwnerServicePIDs(r)
		if len(pids) == 0 {
			continue
		}
		sampled := sampleProcessTreeRSSFunc(pids)
		if s.Closing() || (ctx != nil && ctx.Err() != nil) {
			return
		}
		if s.localOwner.refreshIfChanged(ctx) != nil {
			continue
		}
		if s.localOwner.applyMemSample(r.ServiceID, r.PID, r.StartTicks, sampled) && s.Bus != nil && !s.Closing() {
			services := withMu(&s.mu, s.managedServicesLocked)
			idx := slices.IndexFunc(services, func(st EngineState) bool {
				return st.ServiceID == r.ServiceID && st.State == "running" && st.Pid == r.PID && st.StartTicks == r.StartTicks
			})
			if idx >= 0 {
				s.pub("services.memory", map[string]any{"services": services, "engine": clone(services[idx])})
			} else if r.ServiceID == primaryEngineServiceKey {
				if st, ok := s.localOwnerPrimaryStateLocked(); ok && st.State == "running" && st.Pid == r.PID && st.StartTicks == r.StartTicks {
					s.pub("services.memory", map[string]any{"services": services, "engine": clone(st)})
				}
			}
		}
	}
	if fullSweep && last != nil {
		*last = time.Now()
	}
}

func (s *Service) localOwnerEndpointsSnapshot() []string {
	if s == nil || s.localOwner == nil {
		return nil
	}
	recs, _ := s.localOwner.snapshotCached()
	return localOwnerRecordEndpoints(recs)
}

func localOwnerRecordEndpoints(recs []localnode.ServiceRecord) []string {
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
		if r.ServiceID == primaryEngineServiceKey && (r.State == localnode.ServiceStateRunning || r.State == localnode.ServiceStateStarting) {
			m, hasMeta := meta[r.ServiceID]
			return localOwnedRecordToEngineState(r, EngineState{}, false, m, hasMeta && m.State != "stopped"), true
		}
	}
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
