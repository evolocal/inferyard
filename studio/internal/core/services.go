package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/internal/catalog"
	"inferyard/internal/engines"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// --- Multi-Service Registry & Lifecycle ---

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
	return cmp.Or(e.state.Port, portFromEndpoint(e.state.Endpoint))
}

func (s *Service) ensureServicesLocked() map[string]*engineEntry {
	if s.services == nil {
		s.services = map[string]*engineEntry{}
	}
	return s.services
}

func (s *Service) primaryEngineLocked() *engineEntry { return s.services[primaryEngineServiceKey] }
func (s *Service) setPrimaryEngineLocked(e *engineEntry) {
	if e == nil {
		delete(s.services, primaryEngineServiceKey)
		return
	}
	s.ensureServicesLocked()[primaryEngineServiceKey] = e
}
func (s *Service) publishServicesStateLocked() {
	s.Bus.Publish("services.state", map[string]any{"services": s.managedServicesLocked()})
}
func (s *Service) hasActiveServicesLocked() bool {
	found := false
	s.forEachActiveEntryLocked(func(*engineEntry) { found = true })
	return found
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
	out, seen := make([]EngineState, 0, len(s.services)+len(s.orphanedServices)), map[string]bool{}
	for id, entry := range s.services {
		if entry == nil || !isActiveServiceState(entry.state.State) || (id == primaryEngineServiceKey && normalizeEngineOrigin(entry.state.Origin) != EngineOriginStandalone) {
			continue
		}
		if key := cmp.Or(entry.state.ServiceID, id); id != primaryEngineServiceKey || entry.state.ServiceID != "" {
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
			return out[i].StartedAt != "" && (out[j].StartedAt == "" || out[i].StartedAt < out[j].StartedAt)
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
		s.mu.Unlock()
		if entry != nil {
			return clone(entry.state), nil
		}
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

func (s *Service) firstOrphanServiceLocked() *orphanEngine {
	if len(s.orphanedServices) == 0 {
		return nil
	}
	var minID string
	for id := range s.orphanedServices {
		if minID == "" || id < minID {
			minID = id
		}
	}
	return s.orphanedServices[minID]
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
		if id != primaryEngineServiceKey && e != nil && (latest == nil || e.state.StartedAt > latest.state.StartedAt) {
			latest = e
		}
	}
	if latest != nil {
		return clone(latest.state)
	}
	return EngineState{State: "stopped"}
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

func (s *Service) checkManagedServiceStartPreconditionsLocked(startup Startup, serviceID, expectedWorkspace string) (string, EngineState, *ApiError) {
	if apiErr := s.checkStartGuardsLocked(startup.EngineName, startup.Path, false); apiErr != nil {
		return "", EngineState{}, apiErr
	}
	if s.runsActiveLocked() {
		return "", EngineState{}, Err("run_active")
	}
	w := workspaceRoot(s.settings)
	if w == nil {
		return "", EngineState{}, Conflict("settings_incomplete")
	}
	if expectedWorkspace != "" && *w != expectedWorkspace {
		return "", EngineState{}, workspaceBusyError()
	}
	orphanErr := &ApiError{Code: "engine_orphaned", Message: l10n.TR("core.engine.err.handle_orphan_first")}
	if s.orphan != nil {
		return "", clone(s.orphan.state), orphanErr
	}
	if orphan := s.orphanedServices[serviceID]; orphan != nil {
		return "", clone(orphan.state), orphanErr
	}
	if existing := s.services[serviceID]; existing != nil && isActiveServiceState(existing.state.State) {
		return "", clone(existing.state), Err("engine_candidate_mismatch")
	}
	return *w, EngineState{}, nil
}

func (s *Service) startManagedServiceLocked(startup Startup, slug, serviceID string, reservedPort int, expectedWorkspace string) (EngineState, *ApiError) {
	if baseRef := filepath.Base(slug); slug == "" || baseRef != slug || baseRef == "." || baseRef == ".." || serviceID == "" || serviceID == primaryEngineServiceKey {
		return EngineState{}, Err("invalid_input")
	}
	host, port, e := validateStartup(startup)
	if e != nil {
		return EngineState{}, e
	}
	s.mu.Lock()
	ws, preState, preErr := s.checkManagedServiceStartPreconditionsLocked(startup, serviceID, expectedWorkspace)
	if preErr != nil {
		s.mu.Unlock()
		return preState, preErr
	}
	if s.startingServices[serviceID] != nil {
		s.mu.Unlock()
		return EngineState{}, Err("engine_candidate_mismatch")
	}
	bindHost := pickStr(startup.LANAccess, "0.0.0.0", host)
	if argPort, hasArgPort, argPortValid := explicitPortArg(startup.Args); hasArgPort {
		if !argPortValid {
			s.mu.Unlock()
			return EngineState{}, Err("invalid_input")
		}
		if argPort != port {
			busy := (argPort != reservedPort && s.reservedPorts[argPort]) || s.activePortInUseLocked(argPort)
			s.mu.Unlock()
			if busy || checkBindPortAvailable(bindHost, argPort) != nil {
				return EngineState{}, portInUseError(argPort)
			}
			return EngineState{}, Err("invalid_input")
		}
	}
	if (port != reservedPort && s.reservedPorts[port]) || s.activePortInUseLocked(port) {
		s.mu.Unlock()
		return EngineState{}, portInUseError(port)
	}
	ownedProcessPort, releasePort := port, func() {}
	if reservedPort != port || port <= 0 {
		if !claimProcessPort(port) {
			s.mu.Unlock()
			return EngineState{}, portInUseError(port)
		}
		released := false
		releasePort = func() {
			if !released {
				released = true
				releaseProcessPort(port)
			}
		}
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
	s.mu.Unlock()
	defer s.postSetupWG.Done()

	finishLaunch := func() {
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
		s.mu.Unlock()
		if launchCleanup != nil {
			launchCleanup()
		}
		releasePort()
		finishLaunch()
		return EngineState{}, failure
	}
	if _, commitState, commitErr := s.checkManagedServiceStartPreconditionsLocked(startup, serviceID, ws); commitErr != nil {
		s.mu.Unlock()
		s.cleanupEngineLaunch(entry, true)
		releasePort()
		finishLaunch()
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

// --- Service Adoption, Exit Notices & Adopted Monitor ---

const (
	defaultAdoptPollInterval = time.Second
	exitNoticeLogTailLines   = 12
	ExitHintOOM              = "oom"
	ExitHintPortInUse        = "port_in_use"
)

type ServiceExitNotice struct {
	ID            string   `json:"id"`
	ServiceID     string   `json:"service_id,omitempty"`
	PresetName    string   `json:"preset_name,omitempty"`
	Model         string   `json:"model"`
	Engine        string   `json:"engine"`
	Port          int      `json:"port,omitempty"`
	RequestedPort int      `json:"requested_port,omitempty"`
	LANAccess     bool     `json:"lan_access,omitempty"`
	ContextSize   int64    `json:"context_size,omitempty"`
	GPULayers     *int     `json:"gpu_layers,omitempty"`
	Threads       *int     `json:"threads,omitempty"`
	ExtraArgs     []string `json:"extra_args,omitempty"`
	LogPath       string   `json:"log_path,omitempty"`
	ExitedAt      string   `json:"exited_at,omitempty"`
	DetectedAt    string   `json:"detected_at,omitempty"`
	ExitCode      *int     `json:"exit_code,omitempty"`
	WhileAway     bool     `json:"while_away"`
	LogTail       []string `json:"log_tail,omitempty"`
	Hint          string   `json:"hint,omitempty"`
	Dismissed     bool     `json:"dismissed,omitempty"`
}

func (s *Service) prepareAdoptedStandaloneService(workspace string, ref engineOwnerRef, owner engineOwner, migrateToServiceRow bool) *engineEntry {
	serviceID := owner.ServiceID
	if serviceID == "" {
		if m, e := cmp.Or(owner.ModelName, owner.Model), cmp.Or(owner.Engine, owner.Family); m != "" && e != "" {
			serviceID = ServiceIDFor(m, e)
		} else {
			serviceID = sanitizeSlugPart(owner.Candidate, 48)
		}
	}
	owner.ServiceID = serviceID
	activeRef := ref
	if migrateToServiceRow && workspace != "" && serviceID != "" {
		nextRef := serviceOwnerRef(workspace, serviceID)
		if s.writeEngineOwnerRef(nextRef, owner) == nil {
			if ref.isPrimary {
				_ = s.removeEngineOwnerRef(ref, owner)
			}
			activeRef = nextRef
		}
	}
	port, logPath := cmp.Or(owner.Port, portFromEndpoint(owner.Endpoint)), owner.LogFile
	if logPath != "" && !filepath.IsAbs(logPath) {
		logPath = filepath.Join(workspace, "logs", logPath)
	}
	var probeRes engineHealthProbeResult
	if owner.Endpoint != "" {
		probeRes = probeEngineHealthContext(context.Background(), &http.Client{Timeout: 500 * time.Millisecond}, owner.Endpoint, owner.Local, owner.Family, ownerUsesMLXVLMServer(owner))
	}
	state := ownerToEngineState(owner, pickStr(probeRes.ready, "running", "starting"), EngineOriginStandalone, serviceID, logPath, port, true, nil)
	if probeRes.ready && probeRes.loadedModel != "" && strings.TrimSpace(state.ServedModel) != probeRes.loadedModel {
		state.ServedModel = probeRes.loadedModel
	}
	return &engineEntry{
		ownerRef: activeRef, owner: owner, pidSnapshot: buildOwnerPIDSnapshot(owner.PID, owner),
		family: owner.Family, wasHealthy: probeRes.ready, adopted: true,
		stop: make(chan struct{}), detach: make(chan struct{}), done: make(chan struct{}), state: state,
	}
}

func (s *Service) installAdoptedStandaloneServiceLocked(entry *engineEntry) bool {
	if entry == nil || entry.state.ServiceID == "" || entry.state.ServiceID == primaryEngineServiceKey || s.services[entry.state.ServiceID] != nil || s.orphanedServices[entry.state.ServiceID] != nil {
		return false
	}
	s.ensureServicesLocked()[entry.state.ServiceID] = entry
	s.publishEngineLocked(entry)
	go s.monitorAdoptedEngine(entry)
	return true
}

func (s *Service) terminateAdoptedOwner(e *engineEntry) *ApiError {
	failure := s.terminateOwnerProcess(&e.owner, e.ownerRef)
	if failure == nil && s.removeEngineOwnerRef(e.ownerRef, e.owner) != nil {
		return &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.owner_remove_failed")}
	}
	return failure
}

func ownerUsesMLXVLMServer(owner engineOwner) bool {
	if strings.TrimSpace(owner.Family) != "mlx-lm" {
		return false
	}
	if served := strings.TrimSpace(owner.ServedModel); served != "" && served != "default_model" && owner.Model != "" && normalizedPath(served) == normalizedPath(owner.Model) {
		return true
	}
	return owner.Model != "" && engines.ResolveMLXStandaloneServer(owner.Model, owner.Executable).Module == "mlx_vlm.server"
}

func (s *Service) monitorAdoptedEngine(e *engineEntry) {
	defer close(e.done)
	health, ticker := &http.Client{Timeout: 2 * time.Second}, time.NewTicker(cmp.Or(s.adoptPollInterval, defaultAdoptPollInterval))
	defer ticker.Stop()
	finish := func(state string, failure *ApiError, orphan, remove bool) {
		s.mu.Lock()
		e.state.State, e.state.Error = state, failure
		if orphan {
			s.recordOrphanFromEntryLocked(e, failure)
		}
		if remove {
			if id := e.state.ServiceID; id != "" && s.services[id] == e {
				delete(s.services, id)
			}
			if s.services[primaryEngineServiceKey] == e {
				delete(s.services, primaryEngineServiceKey)
			}
		}
		s.publishEngineLocked(e)
		s.mu.Unlock()
	}
	var lastMemSample time.Time
	for {
		select {
		case <-e.detach:
			return
		case <-e.stop:
			if supervisor.SupportsGracefulUnload(e.family) && e.wasHealthy && e.state.Endpoint != "" {
				_ = unloadEngineService(e.family, e.state.Endpoint)
			}
			failure := s.terminateAdoptedOwner(e)
			finish(pickStr(failure != nil, "failed", "stopped"), failure, failure != nil, false)
			return
		case <-ticker.C:
			alive, err := s.ownedTreeAlive(&e.owner, e.ownerRef)
			s.syncEntryPIDSnapshot(e)
			if err != nil {
				finish("orphaned", orphanIdentityError(), true, true)
				return
			}
			if !alive {
				_ = s.recordUnexpectedStandaloneExit(e, nil)
				if s.removeEngineOwnerRef(e.ownerRef, e.owner) != nil {
					finish("failed", &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.exited_owner_remove_failed")}, true, false)
				} else {
					finish("failed", &ApiError{Code: "engine_exited", Message: l10n.TR("core.engine.err.exited")}, false, false)
				}
				return
			}
			s.mu.Lock()
			starting, endpoint, local, family, owner, logPath := e.state.State == "starting", e.state.Endpoint, e.state.Local, e.family, e.owner, e.state.LogPath
			s.mu.Unlock()
			sampled := false
			if starting && endpoint != "" {
				probeRes := probeEngineHealthContext(context.Background(), health, endpoint, local, family, ownerUsesMLXVLMServer(owner))
				if probeRes.fatalErr != "" {
					failure := s.terminateAdoptedOwner(e)
					finish("failed", cmp.Or(failure, mlxVLMPreloadFailureError(probeRes.fatalErr, logPath)), failure != nil, false)
					return
				}
				if probeRes.ready {
					s.mu.Lock()
					if e.state.State == "starting" {
						e.wasHealthy, e.state.State = true, "running"
						if probeRes.loadedModel != "" && strings.TrimSpace(e.state.ServedModel) != probeRes.loadedModel {
							e.state.ServedModel = probeRes.loadedModel
						}
						s.publishEngineLocked(e)
					}
					s.mu.Unlock()
					s.maybeSampleRuntimeMemory(e, &lastMemSample, true)
					sampled = true
				}
			}
			if !sampled {
				s.maybeSampleRuntimeMemory(e, &lastMemSample, false)
			}
		}
	}
}

func containsASCIIWord(lower, word string) bool {
	for start := 0; ; {
		idx := strings.Index(lower[start:], word)
		if idx < 0 {
			return false
		}
		pos, end := start+idx, start+idx+len(word)
		if (pos == 0 || lower[pos-1] < 'a' || lower[pos-1] > 'z') && (end == len(lower) || lower[end] < 'a' || lower[end] > 'z') {
			return true
		}
		start = pos + 1
	}
}

func detectServiceExitHint(lines []string) string {
	for _, line := range lines {
		l := strings.ToLower(line)
		if containsAnySub(l, "out of memory", "outofmemory", "sigkill", "cudamalloc", "cudaerrormemoryallocation",
			"failed to allocate", "can't allocate", "cannot allocate", "insufficient memory", "vk_error_out_of_device_memory") ||
			containsASCIIWord(l, "oom") ||
			(strings.Contains(l, "metal") && ((strings.Contains(l, "failed") && containsAnySub(l, "buffer", "alloc", "memory")) ||
				(strings.Contains(l, "attempting to allocate") && strings.Contains(l, "maximum allowed")))) {
			return ExitHintOOM
		}
	}
	for _, line := range lines {
		l := strings.ToLower(line)
		if containsAnySub(l, "address already in use", "only one usage of each socket address") ||
			containsASCIIWord(l, "eaddrinuse") || containsASCIIWord(l, "wsaeaddrinuse") {
			return ExitHintPortInUse
		}
	}
	return ""
}

func (s *Service) exitNoticeScopeKeyLocked(workspace string) string {
	return normalizeStudioScopeKey(cmp.Or(strings.TrimSpace(workspace), str(workspaceRoot(s.settings))))
}

func (s *Service) ensureExitNoticesLoadedLocked() {
	if s.exitNoticesLoaded {
		return
	}
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		if notices, err := sdb.listServiceExits(ctx, s.exitNoticeScopeKeyLocked("")); err == nil {
			s.exitNotices = notices
		}
		return nil
	})
	s.exitNoticesLoaded = true
}

func (s *Service) appendExitNoticeLocked(workspace string, notice ServiceExitNotice) error {
	s.ensureExitNoticesLoadedLocked()
	s.exitNotices = append([]ServiceExitNotice{clone(notice)}, slices.DeleteFunc(slices.Clone(s.exitNotices), func(n ServiceExitNotice) bool { return n.ID == notice.ID })...)
	s.exitNoticesLoaded = true
	raw, err := json.Marshal(notice)
	if err != nil {
		return err
	}
	return s.withStudioDB(true, func(ctx context.Context, sdb *studioDB) error {
		return sdb.execWrite(ctx, `INSERT INTO service_exits (scope_key, notice_id, service_id, model, engine, created_ord, payload_json, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(scope_key, notice_id) DO UPDATE SET service_id=excluded.service_id, model=excluded.model, engine=excluded.engine, created_ord=excluded.created_ord, payload_json=excluded.payload_json, updated_at=excluded.updated_at;`,
			s.exitNoticeScopeKeyLocked(workspace), notice.ID, notice.ServiceID, notice.Model, notice.Engine, time.Now().UTC().UnixNano(), string(raw), now())
	})
}

func newServiceExitNotice(n ServiceExitNotice, fallbackModel, fallbackEngine, endpoint string) ServiceExitNotice {
	n.ID, n.Model, n.Engine = uuid(), cmp.Or(n.Model, fallbackModel), cmp.Or(n.Engine, fallbackEngine)
	n.Port = cmp.Or(n.Port, portFromEndpoint(endpoint))
	n.GPULayers, n.Threads, n.ExtraArgs = cloneValPtr(n.GPULayers), cloneValPtr(n.Threads), append([]string(nil), n.ExtraArgs...)
	if strings.TrimSpace(n.LogPath) != "" {
		if rawTail, err := readLogTailWindow(n.LogPath); err == nil && strings.TrimSpace(rawTail) != "" {
			if cleanLines := extractCleanTailLines(rawTail, exitNoticeLogTailLines); len(cleanLines) > 0 {
				n.LogTail, n.Hint = summarizeLogTailLines(rawTail, exitNoticeLogTailLines), detectServiceExitHint(cleanLines)
			}
		}
	}
	return n
}

func (s *Service) recordExitedWhileAway(workspace string, owner engineOwner) error {
	logPath := ""
	if owner.LogFile != "" {
		logPath = filepath.Join(workspace, "logs", owner.LogFile)
	}
	notice := newServiceExitNotice(ServiceExitNotice{
		ServiceID: owner.ServiceID, Model: owner.ModelName, Engine: owner.Engine,
		Port: owner.Port, RequestedPort: owner.RequestedPort, LANAccess: owner.LANAccess,
		ContextSize: owner.ContextSize, GPULayers: owner.GPULayers, Threads: owner.Threads,
		ExtraArgs: owner.ExtraArgs, LogPath: logPath, DetectedAt: now(), WhileAway: true,
	}, owner.Model, owner.Family, owner.Endpoint)
	s.mu.Lock()
	err := s.appendExitNoticeLocked(workspace, notice)
	if err == nil {
		s.Bus.Publish("service.exited", map[string]any{"notice": clone(notice)})
	}
	s.mu.Unlock()
	return err
}

func (s *Service) recordUnexpectedStandaloneExit(e *engineEntry, exitCode *int) error {
	if normalizeEngineOrigin(e.state.Origin) != EngineOriginStandalone {
		return nil
	}
	notice := newServiceExitNotice(ServiceExitNotice{
		ServiceID: e.state.ServiceID, PresetName: e.state.PresetName, Model: e.state.ModelName, Engine: e.state.EngineName,
		Port: e.state.Port, RequestedPort: e.state.RequestedPort, LANAccess: e.state.LANAccess,
		ContextSize: e.state.ContextSize, GPULayers: e.state.GPULayers, Threads: e.state.Threads,
		ExtraArgs: e.state.ExtraArgs, LogPath: e.state.LogPath, ExitedAt: now(), ExitCode: cloneValPtr(exitCode),
	}, e.state.Model, e.state.Family, e.state.Endpoint)
	s.mu.Lock()
	err := s.appendExitNoticeLocked(str(workspaceRoot(s.settings)), notice)
	s.Bus.Publish("service.exited", map[string]any{"notice": clone(notice)})
	s.mu.Unlock()
	return err
}

func (s *Service) clearExitNoticesForServiceLocked(serviceID, model, engine string) {
	s.ensureExitNoticesLoadedLocked()
	remaining := slices.DeleteFunc(slices.Clone(s.exitNotices), func(n ServiceExitNotice) bool {
		return (serviceID != "" && n.ServiceID == serviceID) || (model != "" && engine != "" && n.Model == model && n.Engine == engine)
	})
	if len(remaining) == len(s.exitNotices) {
		return
	}
	s.exitNotices = remaining
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		return sdb.deleteServiceExitsByService(ctx, s.exitNoticeScopeKeyLocked(""), serviceID, model, engine)
	})
}

func (s *Service) ExitedServiceNotices() []ServiceExitNotice {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureExitNoticesLoadedLocked()
	if len(s.exitNotices) == 0 {
		return []ServiceExitNotice{}
	}
	return clone(s.exitNotices)
}

func (s *Service) DismissExitedServiceNoticeByID(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureExitNoticesLoadedLocked()
	if err := s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		return sdb.execWrite(ctx, `DELETE FROM service_exits WHERE scope_key = ? AND notice_id = ?;`, s.exitNoticeScopeKeyLocked(""), id)
	}); err != nil {
		return err
	}
	s.exitNotices = slices.DeleteFunc(slices.Clone(s.exitNotices), func(n ServiceExitNotice) bool { return n.ID == id })
	s.Bus.Publish("service.exit_notice_cleared", map[string]any{"id": id})
	return nil
}

func (s *Service) DismissExitedServiceNotice() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exitNotices, s.exitNoticesLoaded = nil, true
	if err := s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		return sdb.execWrite(ctx, `DELETE FROM service_exits WHERE scope_key = ?;`, s.exitNoticeScopeKeyLocked(""))
	}); err != nil {
		return err
	}
	s.Bus.Publish("service.exit_notice_cleared", map[string]any{})
	return nil
}

// --- Service Memory Budget & Runtime Memory Sampling ---

const (
	defaultRuntimeMemSampleInterval = 4 * time.Second
	localServiceMemPublishDeltaGB   = 16.0 / 1024.0
)

var (
	sampleProcessTreeRSSFunc = func(pids []int) *float64 {
		return supervisor.SampleProcessTreeMemoryGB(context.Background(), pids, true)
	}
	sampleHostAvailableMemoryBytesFunc = platforms.HostAvailableMemoryBytes
	hostMemorySamplerStubbed           bool
)

func SetTestHostAvailableMemoryBytes(fn func() (int64, bool)) func() {
	prev, prevStubbed := sampleHostAvailableMemoryBytesFunc, hostMemorySamplerStubbed
	if fn == nil {
		sampleHostAvailableMemoryBytesFunc, hostMemorySamplerStubbed = platforms.HostAvailableMemoryBytes, false
	} else {
		sampleHostAvailableMemoryBytesFunc, hostMemorySamplerStubbed = fn, true
	}
	return func() { sampleHostAvailableMemoryBytesFunc, hostMemorySamplerStubbed = prev, prevStubbed }
}

func (s *Service) RefreshHostMemorySnapshot() bool {
	if s == nil || (!hostMemorySamplerStubbed && inspectDeviceStubbed) {
		return false
	}
	avail, ok := sampleHostAvailableMemoryBytesFunc()
	if !ok || avail < 0 {
		return false
	}
	s.mu.Lock()
	if len(s.device.Snapshot) == 0 {
		s.mu.Unlock()
		_ = s.RefreshDevice()
		return false
	}
	var doc map[string]any
	if json.Unmarshal(s.device.Snapshot, &doc) != nil || doc == nil {
		s.mu.Unlock()
		return false
	}
	target := doc
	if hw, ok := doc["hardware"].(map[string]any); ok && hw != nil {
		target = hw
	}
	if total := integer(target["memory_total_bytes"]); total != nil && *total > 0 && avail > *total {
		s.mu.Unlock()
		return false
	}
	target["memory_available_bytes"] = avail
	patched, err := json.Marshal(doc)
	if err != nil {
		s.mu.Unlock()
		return false
	}
	hostCapturedAt := ptr(now())
	s.device.Snapshot, s.device.HostMemoryCapturedAt = json.RawMessage(patched), hostCapturedAt
	snapCopy := append(json.RawMessage(nil), patched...)
	s.mu.Unlock()
	if s.Bus != nil {
		s.Bus.Publish("device.memory", map[string]any{"snapshot": snapCopy, "host_memory_captured_at": hostCapturedAt})
	}
	return true
}

func devicePoolCapturedAt(dev DeviceResponse, hw catalog.MemoryPool) *string {
	if hw.UsingHostPool && dev.HostMemoryCapturedAt != nil {
		return dev.HostMemoryCapturedAt
	}
	return dev.CapturedAt
}

type ServiceMemoryBudget struct {
	TotalGB     float64 `json:"total_gb"`
	AvailableGB float64 `json:"available_gb"`
	UsedGB      float64 `json:"used_gb"`
	EstimatedGB float64 `json:"estimated_gb"`
	RemainingGB float64 `json:"remaining_gb"`
	Enough      bool    `json:"enough"`
	Known       bool    `json:"known"`
}

func roundMemoryGB(v float64) float64 {
	if v <= 0 {
		return 0
	}
	return math.Round(v*100) / 100
}

func isCPUOnlyGPULayers(gpuLayers *int) bool { return gpuLayers != nil && *gpuLayers == 0 }

func serviceUsesMemoryPool(hw catalog.MemoryPool, svcGPULayers *int) bool {
	return hw.Unified || isCPUOnlyGPULayers(svcGPULayers) == hw.UsingHostPool
}

func parseMemoryTimestamp(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	if ts, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		return ts, true
	}
	ts, err := time.Parse(time.RFC3339, trimmed)
	return ts, err == nil
}

func parseHardwareMemoryBudget(snapshot json.RawMessage, forceHostMemory bool) catalog.MemoryPool {
	host, primary := catalog.LaunchMemoryPools(snapshot)
	return pick(forceHostMemory, host, primary)
}

func EstimateModelWeightsAndKVGB(sizeBytes, contextSize int64, kvFactor float64) (float64, float64, float64, bool) {
	return catalog.EstimateModelWeightsAndKVGB(sizeBytes, contextSize, kvFactor)
}

func EstimateModelWeightsAndKVGBWithArch(sizeBytes, contextSize int64, kvFactor float64, arch catalog.ModelKVArch) (float64, float64, float64, bool) {
	return catalog.EstimateModelMemoryWithArch(sizeBytes, contextSize, kvFactor, arch)
}

func ExtraArgsKVFactor(family string, extraArgs []string) float64 {
	return catalog.ExtraArgsKVFactor(family, extraArgs)
}

func (m ModelAsset) EffectiveMemoryBytes() *int64 {
	if m.ResidentBytes != nil && *m.ResidentBytes > 0 {
		return m.ResidentBytes
	}
	return m.SizeBytes
}

func (m ModelAsset) KVArch() catalog.ModelKVArch {
	pos := func(p *int64) int64 {
		if p != nil && *p > 0 {
			return *p
		}
		return 0
	}
	return catalog.ModelKVArch{
		BlockCount: pos(m.BlockCount), KVHeadCount: pos(m.HeadCountKV),
		HeadDim: pos(m.HeadDim), KVElementsPerToken: pos(m.KVElementsPerToken),
	}
}

func modelMemInfoFromRegistry(reg registryData, model string) (int64, catalog.ModelKVArch, bool) {
	target := strings.TrimSpace(model)
	if target == "" {
		return 0, catalog.ModelKVArch{}, false
	}
	normTarget := normalizedPath(target)
	for _, entry := range reg.models {
		if entry.model.Name == target || entry.path == target || (normTarget != "" && normalizedPath(entry.path) == normTarget) {
			if memBytes := entry.model.EffectiveMemoryBytes(); memBytes != nil && *memBytes > 0 {
				return *memBytes, entry.model.KVArch(), true
			}
			return 0, catalog.ModelKVArch{}, false
		}
	}
	return 0, catalog.ModelKVArch{}, false
}

func effectiveAvailableMemoryGB(hw catalog.MemoryPool, reflectedUsedGB, excludedReflectedGB float64) float64 {
	if !hw.Known {
		return 0
	}
	avail := hw.CapGB
	if hw.HasSnapshotFree {
		avail = min(avail, hw.SnapshotFreeGB+reflectedUsedGB+excludedReflectedGB)
	}
	return roundMemoryGB(avail)
}

func (s *Service) activeServicesMemoryForPoolLocked(reg registryData, hw catalog.MemoryPool, excludeServiceID string, capturedAt *string) (usedGB, reflectedUsedGB, excludedReflectedGB float64) {
	capTime, hasCap := parseMemoryTimestamp(str(capturedAt))
	seen := map[*engineEntry]bool{}
	for _, e := range s.services {
		if e == nil || seen[e] {
			continue
		}
		seen[e] = true
		if (e.state.State != "starting" && e.state.State != "running") || (hw.Known && !serviceUsesMemoryPool(hw, e.state.GPULayers)) {
			continue
		}
		usage := e.state.EstimatedMemoryGB
		if usage <= 0 {
			if sizeBytes, arch, ok := modelMemInfoFromRegistry(reg, cmp.Or(e.state.ModelName, e.state.Model)); ok {
				_, _, usage, _ = EstimateModelWeightsAndKVGBWithArch(sizeBytes, e.state.ContextSize, 1.0, arch)
			}
		}
		if usage <= 0 {
			continue
		}
		startTime, okStart := parseMemoryTimestamp(e.state.StartedAt)
		reflected := e.state.State == "running" && hasCap && okStart && !startTime.After(capTime)
		if excludeServiceID != "" && e.state.ServiceID == excludeServiceID {
			if reflected {
				excludedReflectedGB += usage
			}
			continue
		}
		usedGB += usage
		if reflected {
			reflectedUsedGB += usage
		}
	}
	for id, prep := range s.preparingServices {
		if (excludeServiceID != "" && id == excludeServiceID) || (hw.Known && !serviceUsesMemoryPool(hw, prep.gpuLayers)) {
			continue
		}
		if e := s.services[id]; e != nil && (e.state.State == "starting" || e.state.State == "running") {
			continue
		}
		if prep.estimatedMemoryGB > 0 {
			usedGB += prep.estimatedMemoryGB
		}
	}
	return roundMemoryGB(usedGB), roundMemoryGB(reflectedUsedGB), roundMemoryGB(excludedReflectedGB)
}

func (s *Service) CheckServiceMemoryBudget(model, engine string, contextSize int64) ServiceMemoryBudget {
	reg := s.registry()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkServiceMemoryBudgetWithArgsLocked(model, engine, contextSize, nil, nil, reg)
}

func (s *Service) CheckServiceMemoryBudgetForRequest(req StandaloneStartRequest) ServiceMemoryBudget {
	reg := s.registry()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkServiceMemoryBudgetWithArgsLocked(req.Model, req.Engine, req.ContextSize, req.GPULayers, req.ExtraArgs, reg)
}

func (s *Service) checkServiceMemoryBudgetWithArgsLocked(model, engine string, contextSize int64, gpuLayers *int, extraArgs []string, reg registryData) ServiceMemoryBudget {
	model, engine = strings.TrimSpace(model), strings.TrimSpace(engine)
	excludeID := ""
	if model != "" && engine != "" {
		excludeID = ServiceIDFor(model, engine)
	}
	hw := parseHardwareMemoryBudget(s.device.Snapshot, isCPUOnlyGPULayers(gpuLayers))
	used, reflectedUsed, excludedReflected := s.activeServicesMemoryForPoolLocked(reg, hw, excludeID, devicePoolCapturedAt(s.device, hw))
	availGB := effectiveAvailableMemoryGB(hw, reflectedUsed, excludedReflected)
	var est float64
	var estKnown bool
	if sizeBytes, arch, ok := modelMemInfoFromRegistry(reg, model); ok {
		family := "llama-cpp"
		for _, e := range reg.engines {
			if e.engine.Name == engine || e.path == engine {
				family = e.family
				break
			}
		}
		_, _, est, estKnown = EstimateModelWeightsAndKVGBWithArch(sizeBytes, contextSize, ExtraArgsKVFactor(family, extraArgs), arch)
	}
	remaining := roundMemoryGB(max(0, availGB-used))
	known := hw.Known && estKnown
	return ServiceMemoryBudget{
		TotalGB: hw.TotalGB, AvailableGB: availGB, UsedGB: used, EstimatedGB: est,
		RemainingGB: remaining, Enough: !known || est <= remaining+1e-6, Known: known,
	}
}

func ServiceMemoryUsage(state EngineState) (gb float64, measured bool, known bool) {
	if state.RuntimeMemoryGB != nil && *state.RuntimeMemoryGB > 0 {
		return roundMemoryGB(*state.RuntimeMemoryGB), true, true
	}
	if state.EstimatedMemoryGB > 0 {
		return roundMemoryGB(state.EstimatedMemoryGB), false, true
	}
	return 0, false, false
}

func (s *Service) CurrentServiceMemorySummary() ServiceMemoryBudget {
	s.mu.Lock()
	hasActive := len(s.preparingServices) > 0 || slices.ContainsFunc(s.managedServicesLocked(), func(st EngineState) bool {
		return st.State == "starting" || st.State == "running"
	})
	var hw catalog.MemoryPool
	var used, reflectedUsed float64
	if !hasActive {
		hw = parseHardwareMemoryBudget(s.device.Snapshot, false)
		s.mu.Unlock()
	} else {
		s.mu.Unlock()
		reg := s.registry()
		s.mu.Lock()
		hw = parseHardwareMemoryBudget(s.device.Snapshot, false)
		used, reflectedUsed, _ = s.activeServicesMemoryForPoolLocked(reg, hw, "", devicePoolCapturedAt(s.device, hw))
		s.mu.Unlock()
	}
	if !hw.Known {
		return ServiceMemoryBudget{UsedGB: used, Enough: true}
	}
	availGB := effectiveAvailableMemoryGB(hw, reflectedUsed, 0)
	remaining := roundMemoryGB(max(0, availGB-used))
	return ServiceMemoryBudget{TotalGB: hw.TotalGB, AvailableGB: availGB, UsedGB: used, RemainingGB: remaining, Enough: remaining > 0, Known: true}
}

func entryProcessPIDsLocked(e *engineEntry) []int {
	if e == nil {
		return nil
	}
	if len(e.pidSnapshot) > 0 {
		return e.pidSnapshot
	}
	if e.state.Pid > 0 {
		return []int{int(e.state.Pid)}
	}
	return nil
}

func (s *Service) maybeSampleRuntimeMemory(e *engineEntry, lastSample *time.Time, force bool) {
	if e == nil || (!force && lastSample != nil && !lastSample.IsZero() && time.Since(*lastSample) < cmp.Or(s.runtimeMemInterval, defaultRuntimeMemSampleInterval)) {
		return
	}
	s.mu.Lock()
	running, pids := e.state.State == "running", entryProcessPIDsLocked(e)
	s.mu.Unlock()
	if !running || len(pids) == 0 {
		return
	}
	sampled := sampleProcessTreeRSSFunc(pids)
	if lastSample != nil {
		*lastSample = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.state.State != "running" {
		return
	}
	prev := e.state.RuntimeMemoryGB
	if (prev == nil) == (sampled == nil) && (prev == nil || math.Abs(*sampled-*prev) < localServiceMemPublishDeltaGB) {
		return
	}
	e.state.RuntimeMemoryGB = sampled
	s.Bus.Publish("services.memory", map[string]any{"services": s.managedServicesLocked(), "engine": clone(e.state)})
}

// --- Networking, Ports & LAN Access ---

func claimProcessPort(port int) bool {
	if port <= 0 || port > 65535 {
		return false
	}
	processReservedPortsMu.Lock()
	defer processReservedPortsMu.Unlock()
	if processReservedPorts[port] {
		return false
	}
	processReservedPorts[port] = true
	return true
}

func releaseProcessPort(port int) {
	if port > 0 {
		processReservedPortsMu.Lock()
		delete(processReservedPorts, port)
		processReservedPortsMu.Unlock()
	}
}

func addProcessReservedPorts(exclude map[int]bool) {
	processReservedPortsMu.Lock()
	for p := range processReservedPorts {
		exclude[p] = true
	}
	processReservedPortsMu.Unlock()
}

func listenTCPPort(host string, port int) (int, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(cmp.Or(host, "127.0.0.1"), strconv.Itoa(port)))
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	if addr, ok := ln.Addr().(*net.TCPAddr); ok && addr.Port > 0 {
		return addr.Port, nil
	}
	return 0, errors.New("unexpected listener address")
}

func listenPortOnHost(host string, port int) (int, error) {
	if host == "" || host == "127.0.0.1" || host == "localhost" {
		return reservePortFunc(port)
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		if port > 0 {
			if _, err := reservePortFunc(port); err != nil {
				return 0, err
			}
			return listenTCPPort(host, port)
		}
		allocated, err := listenTCPPort(host, 0)
		if err != nil {
			return 0, err
		}
		if _, err := reservePortFunc(allocated); err != nil {
			return 0, err
		}
		return allocated, nil
	}
	return listenTCPPort(host, port)
}

func ChooseFreeLoopbackPort(preferred int) (int, error) {
	return ChooseFreePortExcluding("127.0.0.1", preferred, nil)
}

func portAvailableForChoice(port int, exclude map[int]bool) bool {
	if port <= 0 || exclude[port] {
		return false
	}
	processReservedPortsMu.Lock()
	reserved := processReservedPorts[port]
	processReservedPortsMu.Unlock()
	return !reserved
}

func ChooseFreePortExcluding(host string, preferred int, exclude map[int]bool) (int, error) {
	host = cmp.Or(host, "127.0.0.1")
	if preferred <= 65535 && portAvailableForChoice(preferred, exclude) {
		if port, err := reservePortOnHostFunc(host, preferred); err == nil && portAvailableForChoice(port, exclude) {
			return port, nil
		}
	}
	for range 32 {
		port, err := reservePortOnHostFunc(host, 0)
		if err != nil {
			return 0, err
		}
		if portAvailableForChoice(port, exclude) {
			return port, nil
		}
	}
	return 0, errors.New("no free port available")
}

func checkBindPortAvailable(host string, port int) error {
	_, err := reservePortOnHostFunc(cmp.Or(host, "127.0.0.1"), port)
	return err
}

func localHealthEndpoint(endpoint string) string {
	trimmed := strings.TrimSpace(endpoint)
	u, err := url.Parse(trimmed)
	if trimmed == "" || err != nil || (u.Hostname() != "0.0.0.0" && u.Hostname() != "::") {
		return trimmed
	}
	if port := u.Port(); port != "" {
		u.Host = net.JoinHostPort("127.0.0.1", port)
	} else {
		u.Host = "127.0.0.1"
	}
	return u.String()
}

func applyLANAccess(startup Startup, serveDir string, lanAccess bool) (Startup, *ApiError) {
	startup.LANAccess = lanAccess
	targetHost := pickStr(lanAccess, "0.0.0.0", "127.0.0.1")
	port := portFromEndpoint(startup.Endpoint)
	if port <= 0 {
		_, port = startupAddress(startup.Args)
	}
	if port > 0 {
		startup.Endpoint = "http://" + net.JoinHostPort(targetHost, strconv.Itoa(port))
	}
	if !lanAccess {
		return startup, nil
	}
	if inferyard.SupportsRuntimeConfig(startup.Family) {
		var cfgPath string
		cfgIdx, cfgInline := -1, false
		for i := 0; i < len(startup.Args); i++ {
			if key, val, inline := strings.Cut(startup.Args[i], "="); key == "--config" {
				if inline {
					cfgPath, cfgIdx, cfgInline = strings.TrimSpace(val), i, true
					break
				}
				if i+1 < len(startup.Args) {
					cfgPath, cfgIdx = strings.TrimSpace(startup.Args[i+1]), i
					break
				}
			}
		}
		if cfgPath != "" {
			raw, err := os.ReadFile(cfgPath)
			var doc map[string]any
			if err != nil || json.Unmarshal(raw, &doc) != nil {
				return Startup{}, Err("internal_error")
			}
			doc["host"] = targetHost
			if server, ok := doc["server"].(map[string]any); ok {
				server["host"] = targetHost
			}
			dstPath := filepath.Join(cmp.Or(serveDir, filepath.Dir(cfgPath)), "polystrata-lan.json")
			encoded, err := json.MarshalIndent(doc, "", "  ")
			if err != nil || writeFileAtomicPath(dstPath, encoded, 0o700, 0) != nil {
				return Startup{}, Err("internal_error")
			}
			args := append([]string(nil), startup.Args...)
			if cfgInline {
				args[cfgIdx] = "--config=" + dstPath
			} else if cfgIdx+1 < len(args) {
				args[cfgIdx+1] = dstPath
			}
			startup.Args = args
		}
		if slices.ContainsFunc(startup.Args, func(a string) bool { k, _, _ := strings.Cut(a, "="); return k == "--host" }) {
			startup.Args = replaceOrAppendFlag(startup.Args, []string{"--host"}, "--host", targetHost)
		}
		return startup, nil
	}
	startup.Args = replaceOrAppendFlag(startup.Args, []string{"--host"}, "--host", targetHost)
	return startup, nil
}

// --- Service Presets & Launch Argument Validation/Merging ---

type ServicePreset struct {
	NodeID        string   `json:"node_id,omitempty"`
	PresetName    string   `json:"preset_name,omitempty"`
	Model         string   `json:"model"`
	Engine        string   `json:"engine"`
	Port          int      `json:"port,omitempty"`
	LANAccess     bool     `json:"lan_access,omitempty"`
	ContextSize   int64    `json:"context_size"`
	GPULayers     *int     `json:"gpu_layers,omitempty"`
	Threads       *int     `json:"threads,omitempty"`
	ExtraArgs     []string `json:"extra_args,omitempty"`
	Formal        bool     `json:"formal,omitempty"`
	LastStartedAt string   `json:"last_started_at,omitempty"`
}

type ServicePresetKey struct{ Model, Engine, PresetName string }

func normalizePresetNodeID(nodeID string) string {
	trimmed := strings.TrimSpace(nodeID)
	if trimmed == "" || trimmed == LocalNodeID {
		return ""
	}
	return trimmed
}

func (s *Service) RecentServices() []ServicePreset { return s.RecentNodeServices(LocalNodeID) }

func (s *Service) SaveServicePreset(preset ServicePreset) error {
	return s.saveServicePreset(preset, true)
}
func (s *Service) SaveServicePresetChecked(preset ServicePreset, allowOverwrite bool) error {
	return s.saveServicePreset(preset, allowOverwrite)
}
func (s *Service) presetScopeKey() string { return normalizeStudioScopeKey(s.currentWorkspaceRoot()) }

func (s *Service) saveServicePreset(preset ServicePreset, allowOverwrite bool) error {
	preset.NodeID, preset.PresetName = normalizePresetNodeID(preset.NodeID), strings.TrimSpace(preset.PresetName)
	preset.Model, preset.Engine = strings.TrimSpace(preset.Model), strings.TrimSpace(preset.Engine)
	if len([]rune(preset.PresetName)) > 64 || strings.ContainsRune(preset.PresetName, 0) || preset.Model == "" || preset.Engine == "" {
		return Err("invalid_input")
	}
	cleaned, apiErr := validateServiceLaunchParams(preset.Port, preset.GPULayers, preset.Threads, preset.ExtraArgs)
	if apiErr != nil {
		return apiErr
	}
	if preset.Formal {
		cleaned = preparation.StripFormalMLXStandaloneArgs(cleaned)
	}
	preset.LastStartedAt, preset.GPULayers, preset.Threads, preset.ExtraArgs = cmp.Or(preset.LastStartedAt, now()), cloneValPtr(preset.GPULayers), cloneValPtr(preset.Threads), cleaned
	s.presetsMu.Lock()
	defer s.presetsMu.Unlock()
	var existed, ran bool
	if err := s.withStudioDB(true, func(ctx context.Context, sdb *studioDB) error {
		ran = true
		var serr error
		existed, serr = sdb.saveServicePreset(ctx, s.presetScopeKey(), preset, allowOverwrite)
		return serr
	}); err != nil || !ran {
		return Err("io_error")
	}
	if existed && !allowOverwrite {
		return Conflict("preset_exists")
	}
	return nil
}

func (s *Service) deleteNodeServicePresets(nodeID string, keys []ServicePresetKey) (int, error) {
	wantNode := normalizePresetNodeID(nodeID)
	cleanKeys, seen := make([]ServicePresetKey, 0, len(keys)), make(map[ServicePresetKey]bool, len(keys))
	for _, k := range keys {
		norm := ServicePresetKey{strings.TrimSpace(k.Model), strings.TrimSpace(k.Engine), strings.TrimSpace(k.PresetName)}
		if norm.Model != "" && norm.Engine != "" && !seen[norm] {
			seen[norm], cleanKeys = true, append(cleanKeys, norm)
		}
	}
	if len(cleanKeys) == 0 {
		return 0, nil
	}
	s.presetsMu.Lock()
	defer s.presetsMu.Unlock()
	var removed int
	if err := s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		var derr error
		removed, derr = sdb.deleteServicePresets(ctx, s.presetScopeKey(), wantNode, cleanKeys)
		return derr
	}); err != nil {
		return 0, Err("io_error")
	}
	return removed, nil
}

func SanitizeExtraArgs(raw []string) ([]string, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	out := make([]string, 0, len(raw))
	for _, arg := range raw {
		if strings.ContainsRune(arg, 0) {
			return nil, false
		}
		if trimmed := strings.TrimSpace(arg); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil, true
	}
	return out, true
}

func HasForbiddenStandaloneExtraArgs(args []string) bool {
	return hasForbiddenExtraArgs(args, true, true, false)
}
func HasForbiddenRemoteExtraArgs(args []string) bool {
	return hasForbiddenExtraArgs(args, true, true, true)
}

func hasForbiddenExtraArgs(args []string, blockHost, blockModel, remoteCLI bool) bool {
	for _, tok := range args {
		rawFlag, _, _ := strings.Cut(strings.TrimSpace(tok), "=")
		if remoteCLI && rawFlag == "-C" {
			return true
		}
		norm := rawFlag
		if strings.HasPrefix(norm, "--") {
			norm = strings.ReplaceAll(strings.ToLower(norm), "_", "-")
		}
		switch norm {
		case "--port", "-p", "-c", "--ctx-size", "--context-length", "--max-model-len", "--max-context":
			return true
		case "--model", "-m", "--model-dir":
			if blockModel {
				return true
			}
		case "--host", "-H":
			if blockHost {
				return true
			}
		}
	}
	return false
}

func validateServiceLaunchParams(port int, gpuLayers, threads *int, extraArgs []string) ([]string, *ApiError) {
	if port < 0 || port > 65535 || (gpuLayers != nil && *gpuLayers < -1) || (threads != nil && *threads <= 0) {
		return nil, Err("invalid_input")
	}
	cleaned, ok := SanitizeExtraArgs(extraArgs)
	if !ok {
		return nil, Err("invalid_input")
	}
	if apiErr := validateEngineArgsCredentials(cleaned); apiErr != nil {
		return nil, apiErr
	}
	return cleaned, nil
}

func validateStoredSweepRequest(req StandaloneStartRequest) *ApiError {
	if strings.TrimSpace(req.Model) == "" || strings.TrimSpace(req.Engine) == "" || req.ContextSize <= 0 {
		return Err("invalid_input")
	}
	_, apiErr := validateServiceLaunchParams(req.Port, req.GPULayers, req.Threads, req.ExtraArgs)
	return apiErr
}

func validateStandaloneStartRequest(req StandaloneStartRequest) *ApiError {
	if apiErr := validateStoredSweepRequest(req); apiErr != nil {
		return apiErr
	}
	cleaned, _ := SanitizeExtraArgs(req.ExtraArgs)
	if hasForbiddenExtraArgs(cleaned, false, true, false) {
		return Err("invalid_input")
	}
	return nil
}

func isExtraValueToken(tok string) bool {
	return !strings.HasPrefix(tok, "-") || (len(tok) >= 2 && tok[1] >= '0' && tok[1] <= '9')
}

func replaceOrAppendFlag(args, names []string, flag, value string) []string {
	return setFlagArg(args, names, flag, value, true)
}

func setFlagArg(args, names []string, flag, value string, hasValue bool) []string {
	out, emitted := make([]string, 0, len(args)+2), false
	emit := func() {
		if !emitted {
			if hasValue {
				out = append(out, flag, value)
			} else {
				out = append(out, flag)
			}
			emitted = true
		}
	}
	for i := 0; i < len(args); i++ {
		rawFlag, _, hasEq := strings.Cut(args[i], "=")
		if slices.Contains(names, canonicalParamFlag(rawFlag)) {
			emit()
			if hasValue && !hasEq && i+1 < len(args) {
				i++
			}
			continue
		}
		out = append(out, args[i])
	}
	emit()
	return out
}

var (
	llamaPLEExtraSpec = runParamSpec{key: "--ple", names: []string{"--ple", "--shard"}}
	ninferExtraSpecs  = []runParamSpec{
		{key: "--kv-dtype", names: []string{"--kv-dtype"}},
		{key: "--spec", names: []string{"--spec"}},
		{key: "--draft-tokens", names: []string{"--draft-tokens"}},
		{key: "--host-cache-mib", names: []string{"--host-cache-mib"}},
		{key: "--max-concurrency", names: []string{"--max-concurrency"}},
	}
)

func MergeExtraFlags(family string, args, extra []string) []string {
	fam := strings.TrimSpace(family)
	specs := ninferExtraSpecs
	if fam != "ninfer" {
		specs = runParamSpecsForFamily(fam)
		if isLlamaFamily(fam) {
			specs = append(slices.Clone(specs), llamaPLEExtraSpec)
		}
	}
	var passthrough []string
	for i := 0; i < len(extra); i++ {
		rawFlag, eqVal, hasEq := strings.Cut(extra[i], "=")
		normFlag, replaced := canonicalParamFlag(rawFlag), false
		for _, sp := range specs {
			if !slices.Contains(sp.names, normFlag) {
				continue
			}
			canon := sp.names[0]
			switch {
			case sp.flagOnly && !hasEq:
				args, replaced = setFlagArg(args, sp.names, canon, "", false), true
			case !sp.flagOnly && !hasEq && i+1 < len(extra) && isExtraValueToken(extra[i+1]):
				args, i, replaced = replaceOrAppendFlag(args, sp.names, canon, extra[i+1]), i+1, true
			case !sp.flagOnly && hasEq:
				args, replaced = replaceOrAppendFlag(args, sp.names, canon, eqVal), true
			}
			if replaced {
				break
			}
		}
		if !replaced {
			passthrough = append(passthrough, extra[i])
		}
	}
	return append(args, passthrough...)
}

func applyStandaloneArgs(startup Startup, req StandaloneStartRequest) Startup {
	args := append([]string(nil), startup.Args...)
	if isLlamaFamily(strings.TrimSpace(startup.Family)) {
		if req.GPULayers != nil {
			args = replaceOrAppendFlag(args, gpuLayerSpec.names, "--n-gpu-layers", strconv.Itoa(*req.GPULayers))
		}
		if req.Threads != nil {
			args = replaceOrAppendFlag(args, threadSpec.names, "--threads", strconv.Itoa(*req.Threads))
		}
	}
	cleaned, ok := SanitizeExtraArgs(req.ExtraArgs)
	if ok && len(cleaned) > 0 {
		args = MergeExtraFlags(startup.Family, args, cleaned)
	}
	startup.Args, startup.EngineName, startup.ModelName = args, req.Engine, req.Model
	startup.PresetName, startup.RequestedPort = strings.TrimSpace(req.PresetName), req.Port
	startup.GPULayers, startup.Threads = cloneValPtr(req.GPULayers), cloneValPtr(req.Threads)
	if ok {
		startup.ExtraArgs = cleaned
	}
	startup.ServedModel = cmp.Or(defaultServedModelForFamily(startup.Family, startup.ModelPath, startup.Args), startup.ServedModel)
	return startup
}

func portFromEndpoint(endpoint string) int {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
}

// --- Service Endpoint Probe, Health Check & Cached Serve Plans ---

const serviceProbeTimeout = 15 * time.Second

type ServiceTestResult struct {
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code"`
	LatencyMs  int64  `json:"latency_ms"`
	Reply      string `json:"reply,omitempty"`
	Error      string `json:"error,omitempty"`
}

func (s *Service) TestServiceEndpoint(ctx context.Context, baseURL, model string) ServiceTestResult {
	return TestServiceEndpoint(ctx, baseURL, model)
}

func TestServiceEndpoint(ctx context.Context, baseURL, model string) ServiceTestResult {
	trimmed := localHealthEndpoint(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if trimmed == "" {
		return ServiceTestResult{Error: "base URL is required"}
	}
	if parsed, err := url.Parse(trimmed); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return ServiceTestResult{Error: "invalid base URL"}
	}
	body, err := json.Marshal(map[string]any{
		"model": strings.TrimSpace(model), "messages": []map[string]string{{"role": "user", "content": "Reply OK"}},
		"max_tokens": 16, "temperature": 0,
	})
	if err != nil {
		return ServiceTestResult{Error: err.Error()}
	}
	reqCtx, cancel := context.WithTimeout(ctx, serviceProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, trimmed+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return ServiceTestResult{Error: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	start := time.Now()
	resp, err := (&http.Client{Timeout: serviceProbeTimeout}).Do(req)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return ServiceTestResult{LatencyMs: latency, Error: err.Error()}
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if readErr != nil {
		return ServiceTestResult{StatusCode: resp.StatusCode, LatencyMs: latency, Error: readErr.Error()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 240 {
			msg = msg[:240]
		}
		return ServiceTestResult{StatusCode: resp.StatusCode, LatencyMs: latency, Error: cmp.Or(msg, fmt.Sprintf("HTTP %d", resp.StatusCode))}
	}
	return ServiceTestResult{OK: true, StatusCode: resp.StatusCode, LatencyMs: latency, Reply: extractEndpointReply(raw)}
}

func extractEndpointReply(raw []byte) string {
	var parsedResp struct {
		Choices []struct {
			Text    string `json:"text"`
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &parsedResp) != nil || len(parsedResp.Choices) == 0 {
		return ""
	}
	msg := parsedResp.Choices[0].Message
	for _, cand := range []string{msg.Content, parsedResp.Choices[0].Text, msg.ReasoningContent, msg.Reasoning} {
		if trimmed := strings.TrimSpace(cand); trimmed != "" {
			if runes := []rune(trimmed); len(runes) > 160 {
				return string(runes[:160]) + "…"
			}
			return trimmed
		}
	}
	return ""
}

type engineHealthProbeResult struct {
	ready, useModelsFallback bool
	loadedModel, fatalErr    string
}

func probeEngineHealthContext(ctx context.Context, client *http.Client, endpoint string, local bool, family string, useMLXVLM bool) engineHealthProbeResult {
	return probeEngineHealthContextWithFallback(ctx, client, endpoint, local, family, useMLXVLM, false)
}

func probeEngineHealthContextWithFallback(ctx context.Context, client *http.Client, endpoint string, local bool, family string, useMLXVLM, useModelsFallback bool) engineHealthProbeResult {
	res := supervisor.ProbeHealth(ctx, client, supervisor.HealthProbeOptions{
		Endpoint: endpoint, Family: family, AllowModelsFallback: local, UseModelsFallback: useModelsFallback, RequireMLXVLM: useMLXVLM,
	})
	return engineHealthProbeResult{ready: res.Ready, loadedModel: res.ServedModel, fatalErr: res.FatalErr, useModelsFallback: res.UseModelsFallback}
}

func startingProbeInterval(elapsed time.Duration) time.Duration {
	for _, step := range [...]struct{ limit, tick time.Duration }{
		{25 * time.Millisecond, time.Millisecond}, {100 * time.Millisecond, 5 * time.Millisecond},
		{300 * time.Millisecond, 15 * time.Millisecond}, {time.Second, 35 * time.Millisecond},
		{5 * time.Second, 65 * time.Millisecond},
	} {
		if elapsed < step.limit {
			return step.tick
		}
	}
	return 100 * time.Millisecond
}

func unloadEngineService(family, endpoint string) bool {
	return supervisor.UnloadEngine(context.Background(), family, endpoint, nil)
}

func (s *Service) ServeSupported(_ context.Context) bool { return true }

func normalizedPath(p string) string {
	if p == "" {
		return ""
	}
	if eval, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(eval)
	}
	return filepath.Clean(p)
}

func expectedEngineExecutable(eng registryEntry) (string, bool) {
	if eng.installation != "" {
		if decl, ok := readInstallationDecl(eng.installation); ok && decl.Executable != "" {
			return decl.Executable, true
		}
		return "", false
	}
	if runtime.GOOS == "windows" {
		raw, err := os.ReadFile(eng.receipt)
		var rec struct {
			EngineBinary string `json:"engine_binary"`
		}
		if eng.receipt == "" || err != nil || json.Unmarshal(raw, &rec) != nil || rec.EngineBinary == "" {
			return "", false
		}
		return filepath.Join(filepath.Dir(eng.receipt), rec.EngineBinary), true
	}
	return eng.path, eng.path != ""
}

func portInUseError(port int) *ApiError {
	if port > 0 {
		return &ApiError{
			Code: "engine_port_in_use", Message: l10n.TRf("core.engine.err.port_in_use_numbered", "port", strconv.Itoa(port)),
			Details: map[string]any{"port": port},
		}
	}
	return &ApiError{Code: "engine_port_in_use", Message: l10n.TR("core.engine.err.port_in_use")}
}

func rewriteStartupPort(startup Startup, newPort int) (Startup, bool) {
	if newPort <= 0 || newPort > 65535 {
		return Startup{}, false
	}
	host, _, apiErr := validateStartup(startup)
	if apiErr != nil {
		return Startup{}, false
	}
	rewritten := startup
	rewritten.Args = replaceOrAppendFlag(startup.Args, []string{"--port"}, "--port", strconv.Itoa(newPort))
	rewritten.Endpoint = "http://" + net.JoinHostPort(host, strconv.Itoa(newPort))
	_, port, err := validateStartup(rewritten)
	return rewritten, err == nil && port == newPort
}

func (s *Service) releaseReservedPort(port int) {
	if port <= 0 {
		return
	}
	s.mu.Lock()
	owned := s.reservedPorts[port]
	delete(s.reservedPorts, port)
	s.mu.Unlock()
	if owned {
		releaseProcessPort(port)
	}
}

func (s *Service) reserveStandalonePort(bindHost string, requestedPort int) (int, *ApiError) {
	if requestedPort > 0 {
		if requestedPort > 65535 || !claimProcessPort(requestedPort) {
			return 0, portInUseError(requestedPort)
		}
		s.mu.Lock()
		busy := s.occupiedPortsLocked()[requestedPort] || checkBindPortAvailable(bindHost, requestedPort) != nil
		if !busy {
			s.reservedPorts[requestedPort] = true
		}
		s.mu.Unlock()
		if busy {
			releaseProcessPort(requestedPort)
			return 0, portInUseError(requestedPort)
		}
		return requestedPort, nil
	}
	exclude := map[int]bool{}
	for range 16 {
		s.mu.Lock()
		for p := range s.occupiedPortsLocked() {
			exclude[p] = true
		}
		s.mu.Unlock()
		addProcessReservedPorts(exclude)
		port, err := ChooseFreePortExcluding(bindHost, DefaultBenchmarkPort, exclude)
		if err != nil {
			return 0, portInUseError(0)
		}
		if !claimProcessPort(port) {
			exclude[port] = true
			continue
		}
		s.mu.Lock()
		if !s.occupiedPortsLocked()[port] {
			s.reservedPorts[port] = true
			s.mu.Unlock()
			return port, nil
		}
		s.mu.Unlock()
		releaseProcessPort(port)
		exclude[port] = true
	}
	return 0, portInUseError(0)
}

// --- Native External Connection Probe & Process Interference ---

const (
	ExclusivityExclusive      = "exclusive"
	ExclusivityExternal       = "external"
	ExclusivityUnknown        = "unknown"
	maxExclusivityDetailConns = 32
)

type ExternalConnDetail struct {
	PID      int    `json:"pid,omitempty"`
	Command  string `json:"command,omitempty"`
	Address  string `json:"address,omitempty"`
	Excluded bool   `json:"excluded,omitempty"`
}

type ExternalConnProbe struct {
	Status      string               `json:"status"`
	DetectedAt  string               `json:"detected_at,omitempty"`
	Clients     []string             `json:"clients,omitempty"`
	Count       int                  `json:"count,omitempty"`
	Port        int                  `json:"port,omitempty"`
	SelfPID     int                  `json:"self_pid,omitempty"`
	ExcludePIDs []int                `json:"exclude_pids,omitempty"`
	Connections []ExternalConnDetail `json:"connections,omitempty"`
}

func InitialExclusivityEvidenceFromProbe(res ExternalConnProbe) *ExclusivityEvidence {
	if res.Status != ExclusivityExternal {
		return nil
	}
	return &ExclusivityEvidence{
		DetectedAt: cmp.Or(res.DetectedAt, time.Now().UTC().Format(time.RFC3339Nano)), Source: "initial",
		Port: res.Port, SelfPID: res.SelfPID, ExcludePIDs: slices.Clone(res.ExcludePIDs),
		Clients: slices.Clone(res.Clients), Connections: slices.Clone(res.Connections),
	}
}

var (
	probePortFunc = func(ctx context.Context, port int, excludePIDs []int) ExternalConnProbe {
		if ctx == nil || ctx.Err() == nil {
			if probe, resolved, hasExternal := probeServerPortNative(port, excludePIDs); resolved || hasExternal {
				return probe
			}
		}
		return ExternalConnProbe{Status: ExclusivityUnknown, Port: port}
	}
	descendantPIDsFunc              = descendantPIDsOf
	listProcessTreeTCPSocketsFunc   = platforms.ListProcessTreeTCPSockets
	findLoopbackTCPClientOwnersFunc = platforms.FindLoopbackTCPClientOwners
	closeInterferenceProcesses      = platforms.CloseInterferenceProcesses
)

func ProbePortExternalConnections(ctx context.Context, port int, excludePIDs []int) ExternalConnProbe {
	if port <= 0 || port > 65535 {
		return ExternalConnProbe{Status: ExclusivityUnknown, Port: port}
	}
	return probePortFunc(ctx, port, excludePIDs)
}

type nativeConnKey struct {
	is6  bool
	port int
}

func formatNativeTCPPair(localIP netip.Addr, localPort int, remoteIP netip.Addr, remotePort int) string {
	host := func(ip netip.Addr) string { return pickStr(ip.IsValid(), ip.Unmap().String(), "") }
	return net.JoinHostPort(host(localIP), strconv.Itoa(localPort)) + "->" + net.JoinHostPort(host(remoteIP), strconv.Itoa(remotePort))
}

func collectOwnClientPortsNative(pids []int, port int, dst map[nativeConnKey]bool) error {
	if len(pids) == 0 {
		return nil
	}
	socks, err := listProcessTreeTCPSocketsFunc(pids)
	if err != nil {
		return err
	}
	for _, s := range socks {
		if s.State == platforms.TCPSocketEstablished && s.RemotePort == port && platforms.IsLoopbackAddr(s.RemoteIP) {
			dst[nativeConnKey{s.RemoteIP.Unmap().Is6(), s.LocalPort}] = true
		}
	}
	return nil
}

func classifyServerSocketsNative(established []platforms.TCPSocket, own map[nativeConnKey]bool) (lanConns, unmatchedLoopback []platforms.TCPSocket) {
	for _, c := range established {
		if !platforms.IsLoopbackAddr(c.RemoteIP) {
			if !c.RemoteIP.Unmap().IsUnspecified() {
				lanConns = append(lanConns, c)
			}
		} else if !own[nativeConnKey{c.RemoteIP.Unmap().Is6(), c.RemotePort}] {
			unmatchedLoopback = append(unmatchedLoopback, c)
		}
	}
	return lanConns, unmatchedLoopback
}

func probeServerPortNative(port int, excludePIDs []int) (ExternalConnProbe, bool, bool) {
	serverPIDs := proctree.UniquePositivePIDs(excludePIDs)
	if port <= 0 || port > 65535 || len(serverPIDs) == 0 {
		return ExternalConnProbe{}, false, false
	}
	socks, err := listProcessTreeTCPSocketsFunc(serverPIDs)
	if err != nil {
		return ExternalConnProbe{}, false, false
	}
	sawListen, established := false, []platforms.TCPSocket(nil)
	for _, s := range socks {
		if s.LocalPort != port {
			continue
		}
		if s.State == platforms.TCPSocketListen {
			sawListen = true
		} else if s.State == platforms.TCPSocketEstablished && s.RemotePort > 0 && s.RemoteIP.IsValid() {
			established = append(established, s)
		}
	}
	if len(established) == 0 {
		return ExternalConnProbe{Status: ExclusivityExclusive, Port: port}, sawListen, false
	}
	selfPID := os.Getpid()
	exclude, ownPorts := map[int]bool{selfPID: true}, map[nativeConnKey]bool{}
	for _, pid := range serverPIDs {
		exclude[pid] = true
	}
	if collectOwnClientPortsNative(proctree.UniquePositivePIDs(append([]int{selfPID}, serverPIDs...)), port, ownPorts) != nil {
		return ExternalConnProbe{}, false, false
	}
	lanConns, unmatchedLoopback := classifyServerSocketsNative(established, ownPorts)
	if len(unmatchedLoopback) > 0 && descendantPIDsFunc != nil {
		var added []int
		for _, pid := range descendantPIDsFunc(selfPID) {
			if pid > 0 && !exclude[pid] {
				exclude[pid], added = true, append(added, pid)
			}
		}
		if len(added) > 0 && collectOwnClientPortsNative(added, port, ownPorts) == nil {
			lanConns, unmatchedLoopback = classifyServerSocketsNative(established, ownPorts)
		}
	}
	if len(lanConns) == 0 && len(unmatchedLoopback) == 0 {
		return ExternalConnProbe{Status: ExclusivityExclusive, Port: port}, true, false
	}
	var owners []platforms.LoopbackClientOwner
	allAttributed := len(unmatchedLoopback) == 0
	if len(unmatchedLoopback) > 0 {
		wantPorts := make(map[int]bool, len(unmatchedLoopback))
		for _, c := range unmatchedLoopback {
			wantPorts[c.RemotePort] = true
		}
		owners, allAttributed = findLoopbackTCPClientOwnersFunc(port, wantPorts, exclude)
	}
	byPID, remoteHosts, details := map[int]string{}, map[string]bool{}, []ExternalConnDetail(nil)
	addDetail := func(d ExternalConnDetail) {
		if len(details) < maxExclusivityDetailConns {
			details = append(details, d)
		}
	}
	for _, o := range owners {
		if o.PID > 0 && byPID[o.PID] == "" {
			byPID[o.PID] = o.Command
		}
		addDetail(ExternalConnDetail{PID: o.PID, Command: o.Command, Address: formatNativeTCPPair(o.LocalIP, o.LocalPort, o.RemoteIP, o.RemotePort)})
	}
	for _, c := range lanConns {
		remoteHosts[c.RemoteIP.Unmap().String()] = true
		addDetail(ExternalConnDetail{PID: c.PID, Address: formatNativeTCPPair(c.LocalIP, c.LocalPort, c.RemoteIP, c.RemotePort), Excluded: true})
	}
	var clients []string
	for _, pid := range slices.Sorted(maps.Keys(byPID)) {
		name := strings.TrimSpace(byPID[pid])
		clients = append(clients, pickStr(name == "", fmt.Sprintf("PID %d", pid), fmt.Sprintf("%s (PID %d)", name, pid)))
	}
	for _, host := range slices.Sorted(maps.Keys(remoteHosts)) {
		clients = append(clients, fmt.Sprintf("LAN (%s)", host))
	}
	if len(clients) == 0 && len(unmatchedLoopback) > 0 {
		for _, c := range unmatchedLoopback {
			addDetail(ExternalConnDetail{PID: c.PID, Address: formatNativeTCPPair(c.LocalIP, c.LocalPort, c.RemoteIP, c.RemotePort)})
			clients = append(clients, net.JoinHostPort(c.RemoteIP.Unmap().String(), strconv.Itoa(c.RemotePort)))
		}
	}
	excPIDs := slices.DeleteFunc(slices.Sorted(maps.Keys(exclude)), func(pid int) bool { return pid <= 0 || !exclude[pid] })
	return ExternalConnProbe{
		Status: ExclusivityExternal, DetectedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Clients: clients, Count: len(clients), Port: port, SelfPID: selfPID, ExcludePIDs: excPIDs, Connections: details,
	}, allAttributed, !allAttributed
}

func (s *Service) ProbeServiceConnections(ctx context.Context, serviceID string) ExternalConnProbe {
	id := strings.TrimSpace(serviceID)
	if id == "" {
		return ExternalConnProbe{Status: ExclusivityUnknown}
	}
	s.mu.Lock()
	entry := s.findManagedEntryLocked(id)
	var port int
	var exclude []int
	if entry != nil {
		port, exclude = cmp.Or(entry.state.Port, portFromEndpoint(entry.state.Endpoint)), entryProcessPIDsLocked(entry)
	}
	s.mu.Unlock()
	if port <= 0 {
		return ExternalConnProbe{Status: ExclusivityUnknown}
	}
	return ProbePortExternalConnections(ctx, port, exclude)
}

func (s *Service) managedPIDsOnPort(port int) []int {
	if port <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var pids []int
	s.forEachActiveEntryLocked(func(e *engineEntry) {
		if entryEffectivePort(e) == port {
			pids = append(pids, entryProcessPIDsLocked(e)...)
		}
	})
	return pids
}

func (s *Service) ProbeEndpointConnections(ctx context.Context, endpoint string, extraExcludePIDs ...int) ExternalConnProbe {
	port := portFromEndpoint(endpoint)
	if port <= 0 {
		return ExternalConnProbe{Status: ExclusivityUnknown}
	}
	exclude := s.managedPIDsOnPort(port)
	for _, pid := range extraExcludePIDs {
		if pid > 0 {
			exclude = append(exclude, pid)
		}
	}
	return ProbePortExternalConnections(ctx, port, exclude)
}

func (s *Service) CloseInterferenceProcess(ctx context.Context, req platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, *ApiError) {
	ctx = cmp.Or[context.Context](ctx, s.ctx)
	if len(req.Targets) == 0 {
		return platforms.ProcessCloseResult{Status: "blocked"}, Err("invalid_request")
	}
	type studioCloseTarget struct {
		serviceID  string
		primary    bool
		startTicks int64
	}
	s.mu.Lock()
	studioByPID := map[int]studioCloseTarget{}
	for id, entry := range s.services {
		if entry == nil || !isActiveServiceState(entry.state.State) || entry.state.Pid <= 0 {
			continue
		}
		if svcID := strings.TrimSpace(entry.state.ServiceID); svcID != "" && (id != primaryEngineServiceKey || s.findManagedEntryLocked(svcID) != nil) {
			studioByPID[int(entry.state.Pid)] = studioCloseTarget{serviceID: svcID, startTicks: entry.state.StartTicks}
		} else if id == primaryEngineServiceKey {
			studioByPID[int(entry.state.Pid)] = studioCloseTarget{primary: true, startTicks: entry.state.StartTicks}
		}
	}
	for _, orphan := range s.orphanedServices {
		if orphan != nil && orphan.state.Pid > 0 && strings.TrimSpace(orphan.state.ServiceID) != "" {
			studioByPID[int(orphan.state.Pid)] = studioCloseTarget{serviceID: strings.TrimSpace(orphan.state.ServiceID), startTicks: orphan.state.StartTicks}
		}
	}
	if s.orphan != nil && s.orphan.state.Pid > 0 {
		studioByPID[int(s.orphan.state.Pid)] = studioCloseTarget{primary: true, startTicks: s.orphan.state.StartTicks}
	}
	s.mu.Unlock()

	var managedStopped []int
	var externalTargets []platforms.ProcessCloseTarget
	stoppedIDs, stoppedPrimary := map[string]bool{}, false
	for _, tgt := range req.Targets {
		match, ok := studioByPID[tgt.PID]
		if !ok || (match.startTicks > 0 && match.startTicks != tgt.StartTicks) {
			externalTargets = append(externalTargets, tgt)
			continue
		}
		if match.primary {
			if !stoppedPrimary {
				stoppedPrimary = true
				if apiErr := s.StopPrimaryEngineAndWait(ctx); apiErr != nil {
					return platforms.ProcessCloseResult{Status: "blocked"}, apiErr
				}
			}
		} else if !stoppedIDs[match.serviceID] {
			stoppedIDs[match.serviceID] = true
			if apiErr := s.StopManagedServiceAndWait(ctx, match.serviceID); apiErr != nil {
				return platforms.ProcessCloseResult{Status: "blocked"}, apiErr
			}
		}
		managedStopped = append(managedStopped, tgt.PID)
	}

	var res platforms.ProcessCloseResult
	if len(externalTargets) == 0 {
		sort.Ints(managedStopped)
		res = platforms.ProcessCloseResult{Status: "closed", ClosedPIDs: managedStopped}
	} else {
		extRes, err := closeInterferenceProcesses(ctx, platforms.ProcessCloseRequest{Name: strings.TrimSpace(req.Name), Targets: externalTargets})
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

// --- Local OpenAI-Compatible Gateway (127.0.0.1:11435) ---

const (
	LocalGatewayDefaultPort       = 11435
	localGatewayMaxPort           = 11445
	LocalGatewayCurrentModel      = "current"
	localGatewayMaxBodyBytes      = 32 << 20
	localGatewayReadHeaderTimeout = 10 * time.Second
	localGatewayIdleTimeout       = 60 * time.Second
	localGatewayDialTimeout       = 2 * time.Second
)

type LocalGatewayOptions struct{ ListenAddr string }

type GatewayRoute struct {
	ModelID       string `json:"model_id"`
	TargetKey     string `json:"target_key"`
	Scope         string `json:"scope"`
	ServiceID     string `json:"service_id"`
	NodeID        string `json:"node_id,omitempty"`
	NodeName      string `json:"node_name,omitempty"`
	DisplayName   string `json:"display_name"`
	EngineName    string `json:"engine_name,omitempty"`
	BaseURL       string `json:"base_url"`
	UpstreamModel string `json:"upstream_model"`
	StartedAt     string `json:"started_at,omitempty"`
	IsCurrent     bool   `json:"is_current"`
}

type GatewayStatus struct {
	Running       bool           `json:"running"`
	Port          int            `json:"port"`
	BaseURL       string         `json:"base_url"`
	CurrentModel  string         `json:"current_model"`
	CurrentTarget *GatewayRoute  `json:"current_target,omitempty"`
	Routes        []GatewayRoute `json:"routes"`
	Error         string         `json:"error,omitempty"`
}

type LocalGateway struct {
	service        *Service
	httpServer     *http.Server
	upstreamClient *http.Client
	listener       net.Listener
	port           int
	baseURL        string
	running        atomic.Bool
	closeOnce      sync.Once
}

func GatewayTargetKeyLocal(serviceID string, port int) string {
	if id := strings.TrimSpace(serviceID); id != "" {
		return "local:" + id
	}
	return fmt.Sprintf("local:port-%d", port)
}
func GatewayTargetKeyTunnel(nodeID, serviceID string) string {
	return fmt.Sprintf("tunnel:%s:%s", strings.TrimSpace(nodeID), strings.TrimSpace(serviceID))
}
func isStrictLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func normalizeLoopbackHTTPBaseURL(raw string, allowWildcard bool) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if allowWildcard && (host == "0.0.0.0" || host == "::") {
		host = "127.0.0.1"
	}
	port, err := strconv.Atoi(u.Port())
	if !isStrictLoopbackHost(host) || err != nil || port < 1 || port > 65535 {
		return "", false
	}
	p := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(p, "/v1") {
		p += "/v1"
	}
	u.Scheme, u.Host, u.Path, u.RawPath = "http", net.JoinHostPort(host, strconv.Itoa(port)), p, ""
	return u.String(), true
}

func normalizeGatewayBaseURL(raw string) string {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	u.Scheme = strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	u.Host = pickStr(u.Port() != "", net.JoinHostPort(host, u.Port()), host)
	p := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(p, "/v1") {
		p += "/v1"
	}
	u.Path, u.RawPath = p, ""
	return u.String()
}

func defaultGatewayBaseURL(raw string) string {
	return cmp.Or(normalizeGatewayBaseURL(raw), fmt.Sprintf("http://127.0.0.1:%d/v1", LocalGatewayDefaultPort))
}

func assignGatewayModelIDs(routes []GatewayRoute) {
	baseIDs, counts := make([]string, len(routes)), make(map[string]int, len(routes))
	for i, r := range routes {
		base := strings.TrimSpace(r.UpstreamModel)
		if strings.EqualFold(base, LocalGatewayCurrentModel) {
			base = "model-current"
		}
		baseIDs[i] = base
		counts[strings.ToLower(base)]++
	}
	used := map[string]bool{strings.ToLower(LocalGatewayCurrentModel): true}
	for i, base := range baseIDs {
		if key := strings.ToLower(base); counts[key] == 1 && !used[key] {
			routes[i].ModelID, used[key] = base, true
		}
	}
	for i, base := range baseIDs {
		if routes[i].ModelID != "" {
			continue
		}
		cand := base
		if routes[i].Scope == "remote" && routes[i].NodeName != "" {
			cand = fmt.Sprintf("%s (%s)", base, routes[i].NodeName)
		} else if routes[i].EngineName != "" {
			cand = fmt.Sprintf("%s (%s)", base, routes[i].EngineName)
		}
		finalID := cand
		for n := 2; used[strings.ToLower(finalID)]; n++ {
			finalID = fmt.Sprintf("%s #%d", cand, n)
		}
		routes[i].ModelID, used[strings.ToLower(finalID)] = finalID, true
	}
}

func (s *Service) remoteGatewayRoutes() []GatewayRoute {
	tunnels := s.Tunnels()
	if len(tunnels) == 0 || s.nodes == nil {
		return nil
	}
	type nodeView struct {
		online   bool
		name     string
		services map[string]EngineState
	}
	views := make(map[string]nodeView, len(tunnels))
	s.nodes.mu.RLock()
	for _, t := range tunnels {
		if _, seen := views[t.NodeID]; seen || t.NodeID == "" || t.NodeID == LocalNodeID {
			continue
		}
		rec, rt := s.nodes.records[t.NodeID], s.nodes.runtimes[t.NodeID]
		if rec.Revoked || rt == nil {
			continue
		}
		rt.mu.RLock()
		svcs := make(map[string]EngineState, len(rt.Services))
		for _, svc := range rt.Services {
			if svc.ServiceID != "" {
				svcs[svc.ServiceID] = svc
			}
		}
		views[t.NodeID] = nodeView{rt.Online, cmp.Or(strings.TrimSpace(rec.DisplayName), strings.TrimSpace(t.NodeName), strings.TrimSpace(rec.Hostname), t.NodeID), svcs}
		rt.mu.RUnlock()
	}
	s.nodes.mu.RUnlock()

	seen, out := make(map[string]bool, len(tunnels)), make([]GatewayRoute, 0, len(tunnels))
	for _, t := range tunnels {
		baseURL, ok := normalizeLoopbackHTTPBaseURL(t.LocalURL, false)
		v, hasV := views[t.NodeID]
		if !ok || !hasV || !v.online {
			continue
		}
		svc, ok := v.services[t.ServiceID]
		upstream := cmp.Or(strings.TrimSpace(svc.ServedModel), strings.TrimSpace(svc.ModelName), strings.TrimSpace(svc.Model))
		key := GatewayTargetKeyTunnel(t.NodeID, t.ServiceID)
		if !ok || svc.State != "running" || upstream == "" || seen[key] {
			continue
		}
		seen[key] = true
		startedAt := strings.TrimSpace(svc.StartedAt)
		if startedAt == "" && !t.CreatedAt.IsZero() {
			startedAt = t.CreatedAt.UTC().Format(time.RFC3339)
		}
		out = append(out, GatewayRoute{
			TargetKey: key, Scope: "remote", ServiceID: t.ServiceID, NodeID: t.NodeID, NodeName: v.name,
			DisplayName: cmp.Or(strings.TrimSpace(svc.ModelName), strings.TrimSpace(t.ModelName), upstream),
			EngineName:  cmp.Or(strings.TrimSpace(svc.EngineName), strings.TrimSpace(t.EngineName)),
			BaseURL:     baseURL, UpstreamModel: upstream, StartedAt: startedAt,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return cmp.Or(cmp.Compare(out[i].NodeID, out[j].NodeID), cmp.Compare(out[i].ServiceID, out[j].ServiceID), cmp.Compare(out[i].TargetKey, out[j].TargetKey)) < 0
	})
	return out
}

func (s *Service) GatewayRoutes() []GatewayRoute {
	if s == nil {
		return []GatewayRoute{}
	}
	localSvcs := s.ManagedServices()
	routes, seen := make([]GatewayRoute, 0, len(localSvcs)), make(map[string]bool, len(localSvcs))
	for _, st := range localSvcs {
		if st.State != "running" {
			continue
		}
		var baseURL string
		var port int
		var ok bool
		if strings.TrimSpace(st.Endpoint) != "" {
			if baseURL, ok = normalizeLoopbackHTTPBaseURL(st.Endpoint, true); ok {
				port = cmp.Or(st.Port, portFromEndpoint(baseURL))
			}
		} else if st.Port >= 1 && st.Port <= 65535 {
			baseURL, port, ok = fmt.Sprintf("http://127.0.0.1:%d/v1", st.Port), st.Port, true
		}
		upstream := cmp.Or(strings.TrimSpace(st.ServedModel), strings.TrimSpace(st.ModelName), strings.TrimSpace(st.Model))
		key := GatewayTargetKeyLocal(st.ServiceID, port)
		if !ok || upstream == "" || seen[key] {
			continue
		}
		seen[key] = true
		routes = append(routes, GatewayRoute{
			TargetKey: key, Scope: "local", ServiceID: strings.TrimSpace(st.ServiceID),
			DisplayName: cmp.Or(strings.TrimSpace(st.ModelName), upstream), EngineName: strings.TrimSpace(st.EngineName),
			BaseURL: baseURL, UpstreamModel: upstream, StartedAt: strings.TrimSpace(st.StartedAt),
		})
	}
	routes = append(routes, s.remoteGatewayRoutes()...)
	if len(routes) == 0 {
		return []GatewayRoute{}
	}
	assignGatewayModelIDs(routes)
	s.mu.Lock()
	preferred := s.preferredCurrentTarget
	s.mu.Unlock()
	cur := slices.IndexFunc(routes, func(r GatewayRoute) bool { return preferred != "" && r.TargetKey == preferred })
	if cur < 0 {
		for i := range routes {
			if routes[i].Scope != "local" {
				continue
			}
			if cur < 0 {
				cur = i
				continue
			}
			a, b := routes[i], routes[cur]
			ta, errA := time.Parse(time.RFC3339Nano, a.StartedAt)
			tb, errB := time.Parse(time.RFC3339Nano, b.StartedAt)
			if (errA == nil && errB == nil && ta.After(tb)) ||
				((errA != nil || errB != nil) && a.StartedAt != b.StartedAt && a.StartedAt != "" && (b.StartedAt == "" || a.StartedAt > b.StartedAt)) ||
				((errA == nil && errB == nil && ta.Equal(tb) || a.StartedAt == b.StartedAt) && cmp.Or(cmp.Compare(a.ServiceID, b.ServiceID), cmp.Compare(a.TargetKey, b.TargetKey)) < 0) {
				cur = i
			}
		}
	}
	routes[max(cur, 0)].IsCurrent = true
	return routes
}

func (s *Service) SetCurrentGatewayTarget(targetKey string) bool {
	if s == nil {
		return false
	}
	trimmed := strings.TrimSpace(targetKey)
	if trimmed != "" && !slices.ContainsFunc(s.GatewayRoutes(), func(r GatewayRoute) bool { return r.TargetKey == trimmed }) {
		return false
	}
	s.mu.Lock()
	s.preferredCurrentTarget = trimmed
	s.mu.Unlock()
	s.publishGatewayState()
	return true
}

func (s *Service) ResolveGatewayRoute(requestedModel string) (GatewayRoute, bool) {
	model := strings.TrimSpace(requestedModel)
	if s == nil || model == "" {
		return GatewayRoute{}, false
	}
	for _, r := range s.GatewayRoutes() {
		if (model == LocalGatewayCurrentModel && r.IsCurrent) || (model != LocalGatewayCurrentModel && r.ModelID == model) {
			return r, true
		}
	}
	return GatewayRoute{}, false
}

func (s *Service) GatewayStatus() GatewayStatus {
	status := GatewayStatus{Port: LocalGatewayDefaultPort, BaseURL: fmt.Sprintf("http://127.0.0.1:%d/v1", LocalGatewayDefaultPort), CurrentModel: LocalGatewayCurrentModel, Routes: []GatewayRoute{}}
	if s == nil {
		return status
	}
	status.Routes = s.GatewayRoutes()
	if i := slices.IndexFunc(status.Routes, func(r GatewayRoute) bool { return r.IsCurrent }); i >= 0 {
		status.CurrentTarget = ptr(status.Routes[i])
	}
	s.mu.Lock()
	gw, gwErr := s.localGateway, s.localGatewayErr
	s.mu.Unlock()
	if gw != nil && gw.Running() {
		status.Running, status.Port, status.BaseURL, status.Error = true, gw.Port(), gw.BaseURL(), ""
	} else if gwErr != "" {
		status.Running, status.Port, status.BaseURL, status.Error = false, 0, "", gwErr
	}
	return status
}

func (s *Service) RecordLocalGatewayError(err error) {
	if s == nil {
		return
	}
	msg := ""
	if err != nil {
		msg = strings.TrimSpace(err.Error())
	}
	s.mu.Lock()
	s.localGatewayErr = msg
	s.mu.Unlock()
	s.publishGatewayState()
}

func (s *Service) setLocalGateway(next, match *LocalGateway) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if next != nil {
		s.localGateway, s.localGatewayErr = next, ""
	} else if s.localGateway == match {
		s.localGateway = nil
	}
	s.mu.Unlock()
	s.publishGatewayState()
}
func (s *Service) publishGatewayState() {
	if s != nil && s.Bus != nil {
		_ = s.Bus.Publish("gateway.state", s.GatewayStatus())
	}
}

func listenLocalGateway(listenAddr string) (net.Listener, error) {
	if trimmed := strings.TrimSpace(listenAddr); trimmed != "" {
		host, _, err := net.SplitHostPort(trimmed)
		if err != nil || !isStrictLoopbackHost(host) {
			return nil, fmt.Errorf("local gateway listen address must be loopback: %q", listenAddr)
		}
		return net.Listen("tcp", trimmed)
	}
	var lastErr error
	for port := LocalGatewayDefaultPort; port <= localGatewayMaxPort; port++ {
		if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			return ln, nil
		} else if lastErr = err; !errors.Is(err, syscall.EADDRINUSE) && !containsAnySub(strings.ToLower(err.Error()), "address already in use", "only one usage of each socket address") {
			return nil, fmt.Errorf("listen local gateway 127.0.0.1:%d: %w", port, err)
		}
	}
	return nil, fmt.Errorf("listen local gateway: ports %d-%d unavailable: %w", LocalGatewayDefaultPort, localGatewayMaxPort, lastErr)
}

func StartLocalGateway(svc *Service, opts LocalGatewayOptions) (*LocalGateway, error) {
	if svc == nil {
		return nil, errors.New("core service is required")
	}
	ln, err := listenLocalGateway(opts.ListenAddr)
	if err != nil {
		return nil, err
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.IP == nil || !tcpAddr.IP.IsLoopback() {
		_ = ln.Close()
		return nil, errors.New("local gateway listener did not bind a loopback TCP address")
	}
	gw := &LocalGateway{
		service: svc, listener: ln, port: tcpAddr.Port,
		baseURL: fmt.Sprintf("http://%s/v1", net.JoinHostPort(pickStr(tcpAddr.IP.To4() == nil, "::1", "127.0.0.1"), strconv.Itoa(tcpAddr.Port))),
		upstreamClient: &http.Client{
			Transport:     &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: localGatewayDialTimeout, KeepAlive: 30 * time.Second}).DialContext, MaxIdleConns: 16, IdleConnTimeout: localGatewayIdleTimeout},
			CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("upstream redirects are not allowed") },
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if !requireGatewayMethod(w, r, http.MethodGet) {
			return
		}
		st := gw.service.GatewayStatus()
		writeGatewayJSON(w, http.StatusOK, map[string]any{
			"status": "ok", "running": true, "port": gw.port, "base_url": gw.baseURL,
			"current_model": LocalGatewayCurrentModel, "current_ready": st.CurrentTarget != nil,
			"current_target": st.CurrentTarget, "route_count": len(st.Routes),
		})
	})
	mux.HandleFunc("/v1/models", gw.handleModels)
	mux.HandleFunc("/models", gw.handleModels)
	mux.HandleFunc("/v1/chat/completions", gw.handleProxy("/chat/completions"))
	mux.HandleFunc("/v1/completions", gw.handleProxy("/completions"))
	mux.HandleFunc("/v1/embeddings", gw.handleProxy("/embeddings"))
	gw.httpServer = &http.Server{Handler: gw.guardLoopback(mux), ReadHeaderTimeout: localGatewayReadHeaderTimeout, IdleTimeout: localGatewayIdleTimeout}
	gw.running.Store(true)
	svc.setLocalGateway(gw, nil)
	go func() { _ = gw.httpServer.Serve(ln) }()
	return gw, nil
}

func (g *LocalGateway) Port() int {
	if g == nil {
		return 0
	}
	return g.port
}
func (g *LocalGateway) BaseURL() string {
	if g == nil {
		return ""
	}
	return g.baseURL
}
func (g *LocalGateway) Running() bool { return g != nil && g.running.Load() }

func (g *LocalGateway) Close(ctx context.Context) error {
	if g == nil {
		return nil
	}
	var closeErr error
	g.closeOnce.Do(func() {
		g.running.Store(false)
		g.service.setLocalGateway(nil, g)
		if ctx == nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
		}
		if err := g.httpServer.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			_ = g.httpServer.Close()
			closeErr = err
		}
		if g.upstreamClient != nil {
			g.upstreamClient.CloseIdleConnections()
		}
	})
	return closeErr
}

func (g *LocalGateway) guardLoopback(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, portStr, err := net.SplitHostPort(strings.TrimSpace(r.Host))
		if port, pErr := strconv.Atoi(portStr); err != nil || pErr != nil || port != g.port || !isStrictLoopbackHost(host) {
			writeGatewayError(w, http.StatusForbidden, "invalid_request_error", "forbidden_host", "forbidden host")
			return
		}
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			u, uErr := url.Parse(origin)
			badPort := false
			if uErr == nil && u.Port() != "" {
				p, err := strconv.Atoi(u.Port())
				badPort = err != nil || p < 1 || p > 65535
			}
			if uErr != nil || !strings.EqualFold(u.Scheme, "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || !isStrictLoopbackHost(u.Hostname()) || badPort {
				writeGatewayError(w, http.StatusForbidden, "invalid_request_error", "origin_not_allowed", "origin not allowed")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeGatewayJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
func writeGatewayError(w http.ResponseWriter, status int, errType, code, message string) {
	writeGatewayJSON(w, status, map[string]any{"error": map[string]any{"message": message, "type": errType, "code": code}})
}
func requireGatewayMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	writeGatewayError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "method not allowed")
	return false
}

func (g *LocalGateway) handleModels(w http.ResponseWriter, r *http.Request) {
	if !requireGatewayMethod(w, r, http.MethodGet) {
		return
	}
	routes := g.service.GatewayRoutes()
	data := make([]map[string]string, 0, len(routes)+1)
	data = append(data, map[string]string{"id": LocalGatewayCurrentModel, "object": "model", "owned_by": "inferyard"})
	for _, route := range routes {
		data = append(data, map[string]string{"id": route.ModelID, "object": "model", "owned_by": "inferyard"})
	}
	writeGatewayJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (g *LocalGateway) handleProxy(upstreamSuffix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireGatewayMethod(w, r, http.MethodPost) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, localGatewayMaxBodyBytes)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeGatewayError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request_too_large", "request body exceeds 32 MiB limit")
				return
			}
			writeGatewayError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request_body", "failed to read request body")
			return
		}
		var payload map[string]json.RawMessage
		if json.Unmarshal(body, &payload) != nil || payload == nil {
			writeGatewayError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "request body must be a JSON object")
			return
		}
		var requestedModel string
		if rawModel, has := payload["model"]; !has || json.Unmarshal(rawModel, &requestedModel) != nil || strings.TrimSpace(requestedModel) == "" {
			writeGatewayError(w, http.StatusBadRequest, "invalid_request_error", "missing_model", "request must include a non-empty model string")
			return
		}
		route, ok := g.service.ResolveGatewayRoute(requestedModel)
		if !ok {
			msg := fmt.Sprintf("Model %q is not running in InferYard Studio. Start it in InferYard Studio or request %q.", strings.TrimSpace(requestedModel), LocalGatewayCurrentModel)
			if strings.TrimSpace(requestedModel) == LocalGatewayCurrentModel {
				msg = "No model service is currently running in InferYard Studio. Start a model in InferYard Studio and retry."
			}
			writeGatewayError(w, http.StatusServiceUnavailable, "server_error", "model_not_running", msg)
			return
		}
		upstreamBase, ok := normalizeLoopbackHTTPBaseURL(route.BaseURL, false)
		if !ok {
			writeGatewayError(w, http.StatusServiceUnavailable, "server_error", "invalid_upstream", "upstream service endpoint must be loopback HTTP")
			return
		}
		encodedModel, err := json.Marshal(route.UpstreamModel)
		if err != nil {
			writeGatewayError(w, http.StatusInternalServerError, "server_error", "internal_error", "failed to encode upstream model")
			return
		}
		payload["model"] = encodedModel
		forwardBody, err := json.Marshal(payload)
		if err != nil {
			writeGatewayError(w, http.StatusInternalServerError, "server_error", "internal_error", "failed to encode forwarded request")
			return
		}
		upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upstreamBase+upstreamSuffix, bytes.NewReader(forwardBody))
		if err != nil {
			writeGatewayError(w, http.StatusServiceUnavailable, "server_error", "service_unreachable", "failed to construct upstream request")
			return
		}
		copyGatewayHeaders(upReq.Header, r.Header, true)
		upReq.Header.Set("Content-Type", "application/json")
		resp, err := g.upstreamClient.Do(upReq)
		if err != nil {
			if r.Context().Err() == nil {
				writeGatewayError(w, http.StatusServiceUnavailable, "server_error", "service_unreachable", "upstream model service is unreachable")
			}
			return
		}
		defer resp.Body.Close()
		copyGatewayHeaders(w.Header(), resp.Header, false)
		w.WriteHeader(resp.StatusCode)
		flusher, canFlush := w.(http.Flusher)
		if canFlush {
			flusher.Flush()
		}
		buf := make([]byte, 32*1024)
		for {
			n, readErr := resp.Body.Read(buf)
			if n > 0 {
				if _, writeErr := w.Write(buf[:n]); writeErr != nil {
					return
				}
				if canFlush {
					flusher.Flush()
				}
			}
			if readErr != nil {
				if !errors.Is(readErr, io.EOF) && r.Context().Err() == nil {
					panic(http.ErrAbortHandler)
				}
				return
			}
		}
	}
}

var hopByHopHeaders = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true,
	"Proxy-Authorization": true, "Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
}

func copyGatewayHeaders(dst, src http.Header, sanitizeRequest bool) {
	connTokens := map[string]bool{}
	for _, raw := range src.Values("Connection") {
		for tok := range strings.SplitSeq(raw, ",") {
			if c := http.CanonicalHeaderKey(strings.TrimSpace(tok)); c != "" {
				connTokens[c] = true
			}
		}
	}
	for k, vals := range src {
		c := http.CanonicalHeaderKey(k)
		if hopByHopHeaders[c] || connTokens[c] {
			continue
		}
		if sanitizeRequest && (c == "Authorization" || c == "X-Api-Key" || c == "Host" || c == "Content-Length" || c == "Origin" || strings.HasPrefix(strings.ToLower(c), "x-magpie-")) {
			continue
		}
		for _, v := range vals {
			dst.Add(c, v)
		}
	}
}
