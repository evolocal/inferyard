package core

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"inferyard/studio/internal/l10n"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const primaryEngineServiceKey = "__primary__"

func ServiceIDFor(model, engine string) string {
	m, e := strings.TrimSpace(model), strings.TrimSpace(engine)
	sum := sha256.Sum256([]byte(m + "\x00" + e))
	return fmt.Sprintf("%s-%s-%s", sanitizeSlugPart(m, 32), sanitizeSlugPart(e, 24), hex.EncodeToString(sum[:4]))
}

func isActiveServiceState(state string) bool {
	return state == "starting" || state == "running" || state == "stopping"
}

func entryEffectivePort(e *engineEntry) int {
	if e == nil || !isActiveServiceState(e.state.State) {
		return 0
	}
	if e.state.Port > 0 {
		return e.state.Port
	}
	return portFromEndpoint(e.state.Endpoint)
}

func (s *Service) ensureServicesLocked() map[string]*engineEntry {
	if s.services == nil {
		s.services = map[string]*engineEntry{}
	}
	return s.services
}

func (s *Service) primaryEngineLocked() *engineEntry {
	return s.services[primaryEngineServiceKey]
}

func (s *Service) setPrimaryEngineLocked(e *engineEntry) {
	if e == nil {
		delete(s.services, primaryEngineServiceKey)
		return
	}
	s.ensureServicesLocked()[primaryEngineServiceKey] = e
}

func (s *Service) removeEntryLocked(e *engineEntry) {
	if e == nil {
		return
	}
	if id := e.state.ServiceID; id != "" && s.services[id] == e {
		delete(s.services, id)
	}
	if s.services[primaryEngineServiceKey] == e {
		delete(s.services, primaryEngineServiceKey)
	}
}

func (s *Service) findManagedEntryLocked(serviceID string) *engineEntry {
	if serviceID == "" || serviceID == primaryEngineServiceKey {
		return nil
	}
	if entry := s.services[serviceID]; entry != nil {
		return entry
	}
	if primary := s.primaryEngineLocked(); primary != nil && primary.state.ServiceID == serviceID {
		return primary
	}
	return nil
}

func (s *Service) forEachActiveEntryLocked(fn func(*engineEntry)) {
	for _, entry := range s.services {
		if entry != nil && isActiveServiceState(entry.state.State) {
			fn(entry)
		}
	}
}

func (s *Service) ManagedServices() []EngineState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.managedServicesLocked()
}

func (s *Service) managedServicesLocked() []EngineState {
	out := make([]EngineState, 0, len(s.services)+len(s.orphanedServices))
	seen := map[string]bool{}
	for id, entry := range s.services {
		if entry == nil || !isActiveServiceState(entry.state.State) {
			continue
		}
		if id == primaryEngineServiceKey && normalizeEngineOrigin(entry.state.Origin) != EngineOriginStandalone {
			continue
		}
		if id != primaryEngineServiceKey || entry.state.ServiceID != "" {
			key := cmp.Or(entry.state.ServiceID, id)
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		out = append(out, clone(entry.state))
	}
	for id, orphan := range s.orphanedServices {
		if orphan != nil && !seen[id] {
			out, seen[id] = append(out, clone(orphan.state)), true
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			if out[i].StartedAt == "" {
				return false
			}
			return out[j].StartedAt == "" || out[i].StartedAt < out[j].StartedAt
		}
		return out[i].ServiceID < out[j].ServiceID
	})
	return out
}

func (s *Service) ManagedService(serviceID string) (EngineState, bool) {
	id := strings.TrimSpace(serviceID)
	if id == "" || id == primaryEngineServiceKey {
		return EngineState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if orphan := s.orphanedServices[id]; orphan != nil {
		return clone(orphan.state), true
	}
	if entry := s.findManagedEntryLocked(id); entry != nil {
		return clone(entry.state), true
	}
	return EngineState{}, false
}

func (s *Service) StopManagedService(serviceID string) (EngineState, *ApiError) {
	id := strings.TrimSpace(serviceID)
	if id == "" || id == primaryEngineServiceKey {
		return EngineState{}, Err("invalid_request")
	}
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
		entry := s.findManagedEntryLocked(id)
		if entry != nil && isActiveServiceState(entry.state.State) {
			s.stopEngineLocked(entry)
			st := clone(entry.state)
			s.mu.Unlock()
			return st, nil
		}
		if waitLaunch := s.startingServices[id]; waitLaunch != nil {
			s.mu.Unlock()
			<-waitLaunch
			continue
		}
		if entry != nil {
			st := clone(entry.state)
			s.mu.Unlock()
			return st, nil
		}
		s.mu.Unlock()
		return EngineState{}, Err("not_found")
	}
}

func (s *Service) StopOrphanService(serviceID string) (EngineState, *ApiError) {
	if strings.TrimSpace(serviceID) == "" {
		return EngineState{}, Err("invalid_request")
	}
	return s.stopOrphanByID(serviceID, Err("not_found"))
}

func (s *Service) DiscardOrphanService(serviceID string) (EngineState, *ApiError) {
	if strings.TrimSpace(serviceID) == "" {
		return EngineState{}, Err("invalid_request")
	}
	return s.discardOrphanByID(serviceID, Err("not_found"))
}

func (s *Service) ServiceLogTail(serviceID string, lines int) ([]string, *ApiError) {
	st, ok := s.ManagedService(serviceID)
	if !ok {
		return nil, Err("not_found")
	}
	if strings.TrimSpace(st.LogPath) == "" {
		return []string{}, nil
	}
	tail, err := s.EngineLogTail(st.LogPath, lines)
	if err != nil {
		return nil, Err("not_found")
	}
	if strings.TrimSpace(tail) == "" {
		return []string{}, nil
	}
	return strings.Split(tail, "\n"), nil
}

func (s *Service) publishServicesStateLocked() {
	s.Bus.Publish("services.state", map[string]any{"services": s.managedServicesLocked()})
}

func (s *Service) hasActiveServicesLocked() bool {
	for _, e := range s.services {
		if e != nil && isActiveServiceState(e.state.State) {
			return true
		}
	}
	return false
}

func (s *Service) firstOrphanServiceLocked() *orphanEngine {
	if len(s.orphanedServices) == 0 {
		return nil
	}
	ids := make([]string, 0, len(s.orphanedServices))
	for id := range s.orphanedServices {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return s.orphanedServices[ids[0]]
}

func (s *Service) primaryManagedServiceLocked() EngineState {
	if orphan := s.firstOrphanServiceLocked(); orphan != nil {
		return clone(orphan.state)
	}
	if active := s.managedServicesLocked(); len(active) > 0 {
		return active[0]
	}
	var latest *engineEntry
	for id, e := range s.services {
		if id == primaryEngineServiceKey || e == nil {
			continue
		}
		if latest == nil || e.state.StartedAt > latest.state.StartedAt {
			latest = e
		}
	}
	if latest != nil {
		return clone(latest.state)
	}
	return EngineState{State: "stopped"}
}

func (s *Service) stopPrimaryManagedServiceLocked() (EngineState, bool) {
	for _, st := range s.managedServicesLocked() {
		if st.ServiceID != "" {
			if e := s.services[st.ServiceID]; e != nil && (e.state.State == "starting" || e.state.State == "running") {
				s.stopEngineLocked(e)
				return clone(e.state), true
			}
		}
	}
	return EngineState{State: "stopped"}, false
}

func (s *Service) recordOrphanFromEntryLocked(e *engineEntry, err *ApiError) {
	orphanState := clone(e.state)
	orphanState.State, orphanState.Error = "orphaned", err
	orphan := &orphanEngine{owner: e.owner, ref: e.ownerRef, state: orphanState}
	if e.state.ServiceID != "" {
		s.orphanedServices[e.state.ServiceID] = orphan
		s.Bus.Publish("engine.state", map[string]any{"engine": clone(orphanState)})
		s.publishServicesStateLocked()
		return
	}
	s.orphan = orphan
	s.Bus.Publish("engine.state", map[string]any{"engine": clone(orphanState)})
}

func (s *Service) occupiedPortsLocked() map[int]bool {
	ports := map[int]bool{}
	s.forEachActiveEntryLocked(func(e *engineEntry) {
		if p := entryEffectivePort(e); p > 0 {
			ports[p] = true
		}
	})
	for p := range s.reservedPorts {
		if p > 0 {
			ports[p] = true
		}
	}
	return ports
}

func (s *Service) activePortInUseLocked(port int) bool {
	found := false
	s.forEachActiveEntryLocked(func(e *engineEntry) {
		if entryEffectivePort(e) == port {
			found = true
		}
	})
	return found
}

func (s *Service) startManagedServiceLocked(startup Startup, slug, serviceID string, reservedPort int, expectedWorkspace string) (EngineState, *ApiError) {
	baseRef := filepath.Base(slug)
	if slug == "" || baseRef != slug || baseRef == "." || baseRef == ".." || serviceID == "" || serviceID == primaryEngineServiceKey {
		return EngineState{}, Err("invalid_input")
	}
	host, port, e := validateStartup(startup)
	if e != nil {
		return EngineState{}, e
	}

	s.mu.Lock()
	if apiErr := s.checkStartGuardsLocked(startup.EngineName, startup.Path, false); apiErr != nil {
		s.mu.Unlock()
		return EngineState{}, apiErr
	}
	if s.runsActiveLocked() {
		s.mu.Unlock()
		return EngineState{}, Err("run_active")
	}
	w := workspaceRoot(s.settings)
	if w == nil {
		s.mu.Unlock()
		return EngineState{}, Conflict("settings_incomplete")
	}
	if expectedWorkspace != "" && *w != expectedWorkspace {
		s.mu.Unlock()
		return EngineState{}, workspaceBusyError()
	}
	orphanErr := &ApiError{Code: "engine_orphaned", Message: l10n.TR("core.engine.err.handle_orphan_first")}
	if s.orphan != nil {
		st := clone(s.orphan.state)
		s.mu.Unlock()
		return st, orphanErr
	}
	if orphan := s.orphanedServices[serviceID]; orphan != nil {
		st := clone(orphan.state)
		s.mu.Unlock()
		return st, orphanErr
	}
	if existing := s.services[serviceID]; existing != nil && isActiveServiceState(existing.state.State) {
		st := clone(existing.state)
		s.mu.Unlock()
		return st, Err("engine_candidate_mismatch")
	}
	if s.startingServices[serviceID] != nil {
		s.mu.Unlock()
		return EngineState{}, Err("engine_candidate_mismatch")
	}
	bindHost := host
	if startup.LANAccess {
		bindHost = "0.0.0.0"
	}
	if argPort, hasArgPort, argPortValid := explicitPortArg(startup.Args); hasArgPort {
		if !argPortValid {
			s.mu.Unlock()
			return EngineState{}, Err("invalid_input")
		}
		if argPort != port {
			portBusy := (argPort != reservedPort && s.reservedPorts[argPort]) || s.activePortInUseLocked(argPort)
			s.mu.Unlock()
			if portBusy || checkBindPortAvailable(bindHost, argPort) != nil {
				return EngineState{}, portInUseError(argPort)
			}
			return EngineState{}, Err("invalid_input")
		}
	}
	if (port != reservedPort && s.reservedPorts[port]) || s.activePortInUseLocked(port) {
		s.mu.Unlock()
		return EngineState{}, portInUseError(port)
	}
	ownedProcessPort, releasePort, portErr := acquireProcessPortForStart(port, reservedPort)
	if portErr != nil {
		s.mu.Unlock()
		return EngineState{}, portErr
	}
	tempReservedPort := port != reservedPort
	if tempReservedPort {
		s.reservedPorts[port] = true
	}
	if s.startingServices == nil {
		s.startingServices = map[string]chan struct{}{}
	}
	launchDone := make(chan struct{})
	s.startingServices[serviceID] = launchDone
	s.postSetupWG.Add(1)
	ws := *w
	s.mu.Unlock()
	defer s.postSetupWG.Done()

	clearLaunchDone := func() {
		s.mu.Lock()
		if s.startingServices[serviceID] == launchDone {
			delete(s.startingServices, serviceID)
		}
		s.mu.Unlock()
		close(launchDone)
	}

	logName := fmt.Sprintf("engine-%s-%d.log", sanitizeSlugPart(serviceID, 32), time.Now().UnixNano())
	entry, launchCleanup, failure := s.launchEngineProcess(ws, startup, EngineOriginStandalone, slug, serviceID, bindHost, port, ownedProcessPort, serviceOwnerRef(ws, serviceID), logName, portInUseError(port))

	s.mu.Lock()
	if tempReservedPort {
		delete(s.reservedPorts, port)
	}
	if failure != nil {
		if launchCleanup == nil {
			s.mu.Unlock()
			releasePort()
			clearLaunchDone()
			return EngineState{}, failure
		}
		s.mu.Unlock()
		launchCleanup()
		releasePort()
		clearLaunchDone()
		return EngineState{}, failure
	}
	var commitErr *ApiError
	var commitState EngineState
	switch {
	case s.checkStartGuardsLocked(startup.EngineName, startup.Path, false) != nil:
		commitErr = s.checkStartGuardsLocked(startup.EngineName, startup.Path, false)
	case s.runsActiveLocked():
		commitErr = Err("run_active")
	case workspaceRoot(s.settings) == nil || *workspaceRoot(s.settings) != ws:
		commitErr = workspaceBusyError()
	case s.orphan != nil:
		commitState, commitErr = clone(s.orphan.state), orphanErr
	case s.orphanedServices[serviceID] != nil:
		commitState, commitErr = clone(s.orphanedServices[serviceID].state), orphanErr
	case s.services[serviceID] != nil && isActiveServiceState(s.services[serviceID].state.State):
		commitState, commitErr = clone(s.services[serviceID].state), Err("engine_candidate_mismatch")
	}
	if commitErr != nil {
		s.mu.Unlock()
		s.cleanupEngineLaunch(entry, true)
		releasePort()
		clearLaunchDone()
		return commitState, commitErr
	}
	s.ensureServicesLocked()[serviceID] = entry
	s.publishEngineLocked(entry)
	state := clone(entry.state)
	if s.startingServices[serviceID] == launchDone {
		delete(s.startingServices, serviceID)
	}
	s.mu.Unlock()
	close(launchDone)
	go s.monitorEngine(entry, entry.state.Endpoint)
	return state, nil
}
