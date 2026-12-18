package pages

import (
	"cmp"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type serviceStateSnapshot struct {
	seq     uint64
	presets []core.ServicePreset
	notices []core.ServiceExitNotice
	managed []core.EngineState
	summary core.ServiceMemoryBudget
	engine  core.EngineState
	gateway core.GatewayStatus
}

func (s *viewState) captureServiceStateSnapshot() serviceStateSnapshot {
	s.snapshotMu.Lock()
	defer s.snapshotMu.Unlock()
	return serviceStateSnapshot{
		seq:     atomic.AddUint64(&s.snapshotSeq, 1),
		presets: s.service.RecentServices(),
		notices: s.service.ExitedServiceNotices(),
		managed: s.service.ManagedServices(),
		summary: s.service.CurrentServiceMemorySummary(),
		engine:  s.service.Engine(),
		gateway: s.service.GatewayStatus(),
	}
}

func (s *viewState) applyServiceStateSnapshot(snap serviceStateSnapshot) {
	if snap.seq <= s.appliedSnapshotSeq {
		return
	}
	s.appliedSnapshotSeq = snap.seq
	prev := s.managedServices
	s.recentServices = snap.presets
	s.syncExitedNotices(snap.notices)
	s.managedServices = snap.managed
	s.pruneStoppedManagedDiscovery(prev, snap.managed)
	s.memorySummary = snap.summary
	s.engineState = snap.engine
	s.gatewayStatus = snap.gateway
}

func (s *viewState) bumpServiceSnapshotSeq() {
	s.appliedSnapshotSeq = atomic.AddUint64(&s.snapshotSeq, 1)
}

func (s *viewState) localManagedServices() []core.EngineState {
	return core.LocalRuntimeServices(s.managedServices, s.engineState)
}

func (s *viewState) effectiveManagedServices() []core.EngineState {
	return s.activeRuntimeSlice().Services
}

func filterServices(all []core.EngineState, match func(core.EngineState) bool) []core.EngineState {
	if len(all) == 0 {
		return nil
	}
	out := make([]core.EngineState, 0, len(all))
	for _, st := range all {
		if match(st) {
			out = append(out, st)
		}
	}
	return out
}

func filterStandaloneServices(all []core.EngineState) []core.EngineState {
	return filterServices(all, func(st core.EngineState) bool {
		return st.Origin == core.EngineOriginStandalone && (st.State == "running" || st.State == "starting")
	})
}

func (s *viewState) activeManagedServices() []core.EngineState {
	return filterServices(s.effectiveManagedServices(), func(st core.EngineState) bool { return engineLocked(st.State) })
}

func (s *viewState) activeStandaloneServices() []core.EngineState {
	return filterStandaloneServices(s.effectiveManagedServices())
}

func (s *viewState) effectiveExitedNotices() []core.ServiceExitNotice {
	notices := s.activeRuntimeSlice().ExitNotices
	if len(notices) == 0 {
		return nil
	}
	out := make([]core.ServiceExitNotice, 0, len(notices))
	for _, n := range notices {
		if !n.Dismissed && !s.dismissingAllNotices && (n.ID == "" || !s.dismissingNoticeIDs[n.ID]) {
			out = append(out, n)
		}
	}
	return out
}

func (s *viewState) syncExitedNotices(notices []core.ServiceExitNotice) {
	cleaned := make([]core.ServiceExitNotice, 0, len(notices))
	for _, n := range notices {
		if !n.Dismissed && !s.dismissingAllNotices && (n.ID == "" || !s.dismissingNoticeIDs[n.ID]) {
			cleaned = append(cleaned, n)
		}
	}
	s.exitedNotices = cleaned
	if len(cleaned) > 0 {
		cp := cleaned[0]
		s.exitedNotice = &cp
	} else {
		s.exitedNotice = nil
	}
}

func (s *viewState) appendExitedNotice(notice core.ServiceExitNotice) {
	if notice.Dismissed {
		return
	}
	updated := make([]core.ServiceExitNotice, 0, len(s.exitedNotices)+1)
	updated = append(updated, notice)
	for _, existing := range s.exitedNotices {
		if (existing.ID == "" || existing.ID != notice.ID) && !existing.Dismissed {
			updated = append(updated, existing)
		}
	}
	s.syncExitedNotices(updated)
}

func (s *viewState) removeExitedNotice(id string) {
	if id == "" {
		s.syncExitedNotices(nil)
		return
	}
	remaining := make([]core.ServiceExitNotice, 0, len(s.exitedNotices))
	for _, n := range s.exitedNotices {
		if n.ID != id {
			remaining = append(remaining, n)
		}
	}
	s.syncExitedNotices(remaining)
}

func (s *viewState) applyServicesStateEvent(services []core.EngineState, eventID uint64) {
	prev := s.managedServices
	s.managedServices = services
	s.pruneStoppedManagedDiscovery(prev, services)
	if len(services) > 0 {
		s.engineState = services[0]
	} else if s.service != nil {
		s.engineState = s.service.Engine()
	}
	s.runtimeRead.guard.PatchLocalServices(services, s.engineState, eventID)
	if s.service != nil {
		s.memorySummary = s.service.CurrentServiceMemorySummary()
	}
}

func collectRunningServiceKeys(list []core.EngineState) (map[int64]bool, map[string]bool) {
	pids, urls := map[int64]bool{}, map[string]bool{}
	for _, st := range list {
		if st.State != "running" {
			continue
		}
		if st.Pid > 0 {
			pids[st.Pid] = true
		}
		if raw := strings.TrimSpace(st.Endpoint); raw != "" {
			urls[raw] = true
		}
		if u, ok := serviceLocalURL(st); ok {
			urls[u] = true
		}
	}
	return pids, urls
}

func (s *viewState) pruneStoppedManagedDiscovery(prev, next []core.EngineState) {
	if len(s.discovery.Services) == 0 || len(prev) == 0 {
		return
	}
	prevPIDs, prevURLs := collectRunningServiceKeys(prev)
	nextPIDs, nextURLs := collectRunningServiceKeys(next)
	stoppedPIDs, stoppedURLs := map[int64]bool{}, map[string]bool{}
	for pid := range prevPIDs {
		if !nextPIDs[pid] {
			stoppedPIDs[pid] = true
		}
	}
	for u := range prevURLs {
		if !nextURLs[u] {
			stoppedURLs[u] = true
		}
	}
	if len(stoppedPIDs) == 0 && len(stoppedURLs) == 0 {
		return
	}
	s.discovery.Services = filterDiscoveredServices(s.discovery.Services, stoppedPIDs, stoppedURLs)
}

func filterDiscoveredServices(services []inferyard.DiscoveredService, stoppedPIDs map[int64]bool, stoppedURLs map[string]bool) []inferyard.DiscoveredService {
	kept := make([]inferyard.DiscoveredService, 0, len(services))
	for _, disc := range services {
		if disc.PID > 0 && stoppedPIDs[disc.PID] {
			continue
		}
		eps := make([]inferyard.DiscoveredEndpoint, 0, len(disc.Endpoints))
		for _, ep := range disc.Endpoints {
			if !stoppedURLs[strings.TrimSpace(ep.URL)] {
				eps = append(eps, ep)
			}
		}
		if len(eps) > 0 {
			disc.Endpoints = eps
			kept = append(kept, disc)
		}
	}
	return kept
}

func serviceKey(st core.EngineState) string {
	if id := strings.TrimSpace(st.ServiceID); id != "" {
		return id
	}
	model := cmp.Or(strings.TrimSpace(st.ModelName), displayName(st.Model))
	engine := cmp.Or(strings.TrimSpace(st.EngineName), st.Family)
	if model != "" || engine != "" {
		return core.ServiceIDFor(model, engine)
	}
	return "default-service"
}

func (s *viewState) serviceModelTitle(st core.EngineState) string {
	return cmp.Or(
		strings.TrimSpace(st.ModelName),
		displayName(st.Model),
		displayName(s.startup.ModelPath),
		displayName(st.Candidate),
		tr("engine.card.title"),
	)
}

func serviceEngineTitle(st core.EngineState) string {
	return cmp.Or(strings.TrimSpace(st.EngineName), engineFamilyTitle(st.Family, st.Adapter), displayName(st.Executable))
}

func isLocalOrWildcardURL(raw string) bool {
	if isLoopbackURL(raw) {
		return true
	}
	if u, err := url.Parse(raw); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && u.RawQuery == "" && u.Fragment == "" {
		if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsUnspecified() {
			return true
		}
	}
	return false
}

func serviceLocalURL(st core.EngineState) (string, bool) {
	raw := strings.TrimSpace(st.Endpoint)
	if raw == "" {
		if st.Port > 0 {
			return "http://127.0.0.1:" + strconv.Itoa(st.Port), true
		}
		return "", false
	}
	if isLoopbackURL(raw) {
		return raw, true
	}
	if u, err := url.Parse(raw); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil {
		if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsUnspecified() {
			port := u.Port()
			if port == "" && st.Port > 0 {
				port = strconv.Itoa(st.Port)
			}
			if port != "" {
				return u.Scheme + "://" + net.JoinHostPort("127.0.0.1", port), true
			}
		}
	}
	return "", false
}

func serviceEndpointDisplay(st core.EngineState) (string, bool) {
	raw := strings.TrimSpace(st.Endpoint)
	if isLocalOrWildcardURL(raw) {
		return raw, true
	}
	if st.Port > 0 {
		return "http://" + net.JoinHostPort(pick(st.LANAccess, "0.0.0.0", "127.0.0.1"), strconv.Itoa(st.Port)), true
	}
	return "", false
}

func serviceWebUIInfo(st core.EngineState) (string, bool, string) {
	u, ok := serviceLocalURL(st)
	return webUIInfoForURL(st, u, ok)
}

func (s *viewState) copyServiceEndpoint(st core.EngineState) {
	if target, ok := serviceEndpointDisplay(st); ok {
		s.copyToClipboardKeys(target, "engine.toast.endpoint_copied", "engine.toast.endpoint_copy_failed")
	}
}

func (s *viewState) isServiceExpanded(key string, idx int) bool {
	if expanded, ok := s.expandedServices[key]; ok {
		return expanded
	}
	return idx == 0
}

func (s *viewState) toggleServiceExpanded(key string, idx int) {
	setMap(&s.expandedServices, key, !s.isServiceExpanded(key, idx))
}

func (s *viewState) markServiceExpanded(key string) {
	if key != "" {
		setMap(&s.expandedServices, key, true)
	}
}

func (s *viewState) findManagedServiceByID(id string) (core.EngineState, bool) {
	for _, st := range s.effectiveManagedServices() {
		if st.ServiceID == id || serviceKey(st) == id {
			return st, true
		}
	}
	return core.EngineState{}, false
}

func (s *viewState) findRunningServiceByModelEngine(model, engine string) (core.EngineState, bool) {
	for _, st := range s.activeManagedServices() {
		if ((st.ModelName != "" && st.ModelName == model) || displayName(st.Model) == model) &&
			(engine == "" || st.EngineName == "" || st.EngineName == engine) {
			return st, true
		}
	}
	return core.EngineState{}, false
}

func (s *viewState) serviceStopEnabled(st core.EngineState, runActive bool) bool {
	if !s.activeRuntimeSlice().Online || runActive || s.busy || s.newTaskPending {
		return false
	}
	return st.State == "starting" || st.State == "running"
}

func (s *viewState) runManagedServiceStop(serviceID string, fn func(id string) (string, *core.ApiError)) {
	if s.service == nil {
		return
	}
	trimmed := strings.TrimSpace(serviceID)
	s.workWithRefresh(refreshCore, func() (string, *core.ApiError) { return fn(trimmed) })
}

func (s *viewState) stopManagedServiceByID(serviceID string) {
	if s.remoteView() {
		s.stopRemoteManagedServiceByID(serviceID)
		return
	}
	s.runManagedServiceStop(serviceID, func(id string) (string, *core.ApiError) {
		var err *core.ApiError
		if id != "" {
			_, err = s.service.StopManagedService(id)
		} else {
			_, err = s.stopEngineCall()
		}
		return pick(err != nil, "", l10n.TR("models.serve.toast.stopping")), err
	})
}

func (s *viewState) stopOrphanServiceByID(serviceID string) {
	s.runManagedServiceStop(serviceID, func(id string) (string, *core.ApiError) {
		var state core.EngineState
		var err *core.ApiError
		if id != "" {
			state, err = s.service.StopOrphanService(id)
		} else {
			state, err = s.service.StopOrphanEngine()
		}
		return l10n.TR(pick(state.State == "stopped", "engine.orphan.stopped_cleared", "engine.orphan.stop_requested")), err
	})
}

func (s *viewState) discardOrphanServiceByID(serviceID string) {
	s.runManagedServiceStop(serviceID, func(id string) (string, *core.ApiError) {
		var err *core.ApiError
		if id != "" {
			_, err = s.service.DiscardOrphanService(id)
		} else {
			_, err = s.service.DiscardOrphanRecord()
		}
		return l10n.TR("engine.orphan.discarded"), err
	})
}

func (s *viewState) openServiceLog(svc core.EngineState) {
	if s.remoteView() {
		s.openRemoteServiceLog(s.activeNodeID(), svc)
		return
	}
	s.serviceLogTargetID = svc.ServiceID
	logPath := strings.TrimSpace(svc.LogPath)
	if logPath == "" && s.service != nil && svc.ServiceID != "" {
		if latest, ok := s.service.ManagedService(svc.ServiceID); ok {
			logPath = strings.TrimSpace(latest.LogPath)
		}
	}
	if logPath != "" {
		s.openEngineCardLog(logPath)
	}
}
