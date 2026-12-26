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
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/preparation"
	"inferyard/internal/store"
	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/localnode"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	EngineOriginBenchmark, EngineOriginAgentBench, EngineOriginStandalone     = "benchmark", "agent_bench", "standalone"
	defaultGracefulStopTimeout, maxKillStopTimeout, treeStopPollInterval      = 4 * time.Second, 2 * time.Second, 10 * time.Millisecond
	maxEngineLogTailBytes, defaultEngineLogTailLines                          = 64 * 1024, 20
	engineInitialProbeInterval, engineMinStartProbeTick                       = 50 * time.Millisecond, 25 * time.Millisecond
	engineStartupTreeWarmup, engineActiveTreeInterval, engineIdleTreeInterval = 3 * time.Second, 500 * time.Millisecond, 4 * time.Second
)

func apiErrTR(code, key string) *ApiError { return &ApiError{Code: code, Message: l10n.TR(key)} }
func mapPut[K comparable, V any](m *map[K]V, k K, v V) {
	if *m == nil {
		*m = map[K]V{}
	}
	(*m)[k] = v
}
func validEngineOrigin(o string) bool {
	return o == EngineOriginBenchmark || o == EngineOriginAgentBench || o == EngineOriginStandalone
}
func normalizeEngineOrigin(o string) string {
	return pickStr(validEngineOrigin(o), o, EngineOriginBenchmark)
}

type EngineState struct {
	ServiceID         string                    `json:"service_id,omitempty"`
	SweepID           string                    `json:"sweep_id,omitempty"`
	StartTicks        int64                     `json:"start_ticks"`
	Local             bool                      `json:"local"`
	Adopted           bool                      `json:"adopted,omitempty"`
	Origin            string                    `json:"origin,omitempty"`
	Family            string                    `json:"family,omitempty"`
	Adapter           string                    `json:"adapter,omitempty"`
	Executable        string                    `json:"executable,omitempty"`
	EngineName        string                    `json:"engine_name,omitempty"`
	Model             string                    `json:"model,omitempty"`
	ModelName         string                    `json:"model_name,omitempty"`
	PresetName        string                    `json:"preset_name,omitempty"`
	ModelKind         string                    `json:"model_kind,omitempty"`
	ServedModel       string                    `json:"served_model,omitempty"`
	Port              int                       `json:"port,omitempty"`
	RequestedPort     int                       `json:"requested_port,omitempty"`
	LANAccess         bool                      `json:"lan_access,omitempty"`
	EstimatedMemoryGB float64                   `json:"estimated_memory_gb,omitempty"`
	RuntimeMemoryGB   *float64                  `json:"runtime_memory_gb,omitempty"`
	ContextSize       int64                     `json:"context_size,omitempty"`
	GPULayers         *int                      `json:"gpu_layers,omitempty"`
	Threads           *int                      `json:"threads,omitempty"`
	ExtraArgs         []string                  `json:"extra_args,omitempty"`
	StrataTuning      *tuning.StrataTuneOverlay `json:"strata_tuning,omitempty"`
	Command           []string                  `json:"command,omitempty"`
	StartedAt         string                    `json:"started_at,omitempty"`
	WebUIDisabled     bool                      `json:"webui_disabled,omitempty"`
	State             string                    `json:"state"`
	Pid               int64                     `json:"pid"`
	Endpoint          string                    `json:"endpoint"`
	LogPath           string                    `json:"log_path"`
	Candidate         string                    `json:"candidate"`
	Error             *ApiError                 `json:"error,omitempty"`
}

type engineEntry struct {
	ownerRef            engineOwnerRef
	owner               engineOwner
	pidSnapshot         []int
	family              string
	processPort         int
	wasHealthy, adopted bool
	cmd                 *exec.Cmd
	logFile             *os.File
	state               EngineState
	stop, detach, done  chan struct{}
}

func (s *Service) Engine() EngineState {
	return withMu(&s.mu, func() EngineState {
		if o := s.primaryOrphanLocked(); o != nil {
			return clone(o.state)
		}
		if p := s.primaryEngineLocked(); p != nil {
			return clone(p.state)
		}
		return s.primaryManagedServiceLocked()
	})
}

func (s *Service) StartEngine(candidate string) (EngineState, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if err := withMu(&s.mu, func() *ApiError { return s.checkStartGuardsLocked("", "", false) }); err != nil {
		return EngineState{}, err
	}
	st, err := s.Startup(candidate)
	if err != nil {
		return EngineState{}, err
	}
	return s.startFromStartupLocked(st, EngineOriginBenchmark, candidate)
}
func (s *Service) startFromStartup(st Startup, origin, ref string) (EngineState, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	return s.startFromStartupLocked(st, origin, ref)
}
func (s *Service) startFromStartupLocked(st Startup, origin, ref string) (EngineState, *ApiError) {
	s.releaseDBMemoryForModel(s.ctx)
	state, cleanup, err := s.startEngineEntry(st, origin, ref, "", 0, "")
	if cleanup != nil {
		s.settingsMu.Unlock()
		cleanup()
		s.settingsMu.Lock()
	}
	return state, err
}
func (s *Service) startManagedServiceLocked(st Startup, slug, serviceID string, reservedPort int, wantWS string) (EngineState, *ApiError) {
	state, cleanup, err := s.startEngineEntry(st, EngineOriginStandalone, slug, serviceID, reservedPort, wantWS)
	if cleanup != nil {
		cleanup()
	}
	return state, err
}

func (s *Service) checkStartGuardsLocked(engineName, enginePath string, checkSweep bool) *ApiError {
	exe := filepath.Clean(strings.TrimSpace(enginePath))
	switch {
	case s.closing:
		return Err("service_closing")
	case checkSweep && s.localSweepBlocksLocked(""):
		return Conflict("sweep_active")
	case s.deletingAssets > 0:
		return workspaceBusyError()
	case (engineName != "" || enginePath != "") && slices.ContainsFunc(s.downloads, func(d *downloadEntry) bool {
		return d != nil && d.Task.Kind == "engine_update" && d.Task.State == "downloading" &&
			((engineName != "" && d.Task.OutName == engineName) || (exe != "" && d.Task.OutDir != "" && pathWithinRel(filepath.Clean(d.Task.OutDir), exe)))
	}):
		return engineUpdatingError()
	}
	return nil
}

func (s *Service) checkStartPreconditionsLocked(st Startup, origin, ref, serviceID, wantWS string) (string, EngineState, *ApiError) {
	managed, w, orphanErr := serviceID != "", workspaceRoot(s.settings), apiErrTR("engine_orphaned", "core.engine.err.handle_orphan_first")
	if err := s.checkStartGuardsLocked(st.EngineName, st.Path, !managed); err != nil {
		return "", EngineState{}, err
	}
	switch {
	case managed && s.runsActiveLocked():
		return "", EngineState{}, Err("run_active")
	case w == nil || (wantWS != "" && *w != wantWS):
		return "", EngineState{}, pick(w == nil, Conflict("settings_incomplete"), workspaceBusyError())
	case s.primaryOrphanLocked() != nil:
		return "", clone(s.primaryOrphanLocked().state), orphanErr
	case managed && s.orphanedServices[serviceID] != nil:
		return "", clone(s.orphanedServices[serviceID].state), orphanErr
	case managed && s.services[serviceID] != nil && isActiveServiceState(s.services[serviceID].state.State):
		return "", clone(s.services[serviceID].state), Err("engine_candidate_mismatch")
	case !managed && s.primaryEngineLocked() != nil && isActiveServiceState(s.primaryEngineLocked().state.State):
		p := s.primaryEngineLocked()
		return "", clone(p.state), pick(p.state.Candidate != ref || normalizeEngineOrigin(p.state.Origin) != origin, Err("engine_candidate_mismatch"), (*ApiError)(nil))
	}
	return *w, EngineState{}, nil
}

func (s *Service) startEngineEntry(st Startup, origin, ref, serviceID string, reservedPort int, wantWS string) (EngineState, func(), *ApiError) {
	managed, origin, baseRef := serviceID != "", normalizeEngineOrigin(origin), filepath.Base(ref)
	if ref == "" || baseRef == "." || baseRef == ".." || baseRef == string(filepath.Separator) || ((managed || origin == EngineOriginStandalone) && ref != baseRef) || serviceID == primaryEngineServiceKey {
		return EngineState{}, nil, Err("invalid_input")
	}
	if !managed {
		if err := withMu(&s.mu, func() *ApiError { return s.checkStartGuardsLocked("", "", true) }); err != nil {
			return EngineState{}, nil, err
		}
	}
	host, port, err := validateStartup(st)
	if err != nil {
		return EngineState{}, nil, err
	}
	if !managed {
		if workspaceRoot(s.userSettings()) == nil {
			return EngineState{}, nil, Conflict("settings_incomplete")
		}
		s.detectEngineOwner()
	}
	key, bindHost := cmp.Or(serviceID, primaryEngineServiceKey), pickStr(managed && st.LANAccess, "0.0.0.0", host)
	portErr := pick(managed, portInUseError(port), apiErrTR("engine_port_in_use", "core.engine.err.port_in_use"))
	var releaseOnce sync.Once
	releasePort, needClaim, tempReserved, launchDone := func() {}, !managed || reservedPort != port || port <= 0, !managed || port != reservedPort, make(chan struct{})
	s.mu.Lock()
	ws, earlySt, earlyErr := s.checkStartPreconditionsLocked(st, origin, ref, serviceID, wantWS)
	if ws == "" || s.startingServices[key] != nil {
		s.mu.Unlock()
		return earlySt, nil, cmp.Or(earlyErr, pick(ws != "", Err("engine_candidate_mismatch"), (*ApiError)(nil)))
	}
	if argPort, has, valid := explicitPortArg(st.Args); managed && has && (!valid || argPort != port) {
		busy := valid && ((argPort != reservedPort && s.reservedPorts[argPort]) || s.activePortInUseLocked(argPort))
		s.mu.Unlock()
		return EngineState{}, nil, pick(valid && (busy || checkBindPortAvailable(bindHost, argPort) != nil), portInUseError(argPort), Err("invalid_input"))
	}
	if (port != reservedPort && s.reservedPorts[port]) || (managed && s.activePortInUseLocked(port)) || (needClaim && !claimProcessPort(port)) {
		s.mu.Unlock()
		return EngineState{}, nil, portErr
	}
	if needClaim {
		releasePort = func() { releaseOnce.Do(func() { releaseProcessPort(port) }) }
	}
	if tempReserved {
		mapPut(&s.reservedPorts, port, true)
	}
	mapPut(&s.startingServices, key, launchDone)
	s.postSetupWG.Add(1)
	s.mu.Unlock()
	finishLaunch := func() {
		s.withLock(func() {
			if s.startingServices[key] == launchDone {
				delete(s.startingServices, key)
			}
		})
		close(launchDone)
		s.postSetupWG.Done()
	}
	cleanupLaunch := func(e *engineEntry, removeOwner bool) func() {
		return func() {
			defer finishLaunch()
			defer releasePort()
			var orphanErr *ApiError
			if e.state.Local {
				if _, orphanErr = s.terminateProcessTree(&e.owner, engineOwnerRef{}, false, nil); orphanErr != nil {
					_ = s.writeEngineOwnerRef(e.ownerRef, e.owner)
				}
			}
			if e.cmd != nil && e.cmd.Process != nil {
				_ = e.cmd.Process.Kill()
				_ = e.cmd.Wait()
			}
			if e.logFile != nil {
				_ = e.logFile.Close()
			}
			if orphanErr != nil {
				s.withLock(func() { s.recordOrphanFromEntryLocked(e, orphanErr) })
			} else if removeOwner && !e.ownerRef.empty() {
				_ = s.removeEngineOwnerRef(e.ownerRef, e.owner)
			}
		}
	}
	ownerRef := pick(managed, serviceOwnerRef(ws, serviceID), engineOwnerRef{ws, store.PrimaryServiceOwnerID, true})
	logName := pickStr(managed, fmt.Sprintf("engine-%s-%d.log", sanitizeSlugPart(serviceID, 32), time.Now().UnixNano()), fmt.Sprintf("engine-%d.log", time.Now().UnixNano()))
	addr, logPath := net.JoinHostPort(bindHost, strconv.Itoa(port)), filepath.Join(ws, "logs", logName)
	var entry *engineEntry
	var failure *ApiError
	if ln, lErr := net.Listen("tcp", addr); lErr != nil {
		coreLog().Warn("engine_start_failed",
			"stage", "bind_port",
			"service_id", serviceID,
			"engine", st.EngineName,
			"addr", addr,
			"error", lErr,
		)
		failure = portErr
	} else {
		_ = ln.Close()
		var logFile *os.File
		var logStage string
		var logOpenErr error
		if mkErr := os.MkdirAll(filepath.Dir(logPath), 0o700); mkErr != nil {
			logStage, logOpenErr = "mkdir_logs", mkErr
		} else if f, openErr := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); openErr != nil {
			logStage, logOpenErr = "open_log", openErr
		} else {
			logFile = f
		}
		if logFile == nil {
			coreLog().Error("engine_start_failed",
				"stage", logStage,
				"service_id", serviceID,
				"engine", st.EngineName,
				"log_path", logPath,
				"error", logOpenErr,
			)
			failure = Err("internal_error")
			if logOpenErr != nil {
				attachErrorDetail(failure, logOpenErr.Error())
			}
		} else {
			cmd := exec.Command(st.Path, st.Args...)
			cmd.Stdout, cmd.Stderr = logFile, logFile
			if isoErr := configureEngineProcess(cmd, st); isoErr != nil {
				_ = logFile.Close()
				coreLog().Error("engine_start_failed",
					"stage", "process_isolation",
					"service_id", serviceID,
					"engine", st.EngineName,
					"log_path", logPath,
					"error", isoErr,
				)
				failure = Err("engine_process_isolation_failed")
				attachErrorDetail(failure, isoErr.Error())
			} else if sErr := cmd.Start(); sErr != nil {
				_ = logFile.Close()
				coreLog().Error("engine_start_failed",
					"stage", "exec_start",
					"service_id", serviceID,
					"engine", st.EngineName,
					"log_path", logPath,
					"error", sErr,
				)
				failure = apiErrTR("engine_start_failed", "core.engine.err.start_failed")
				attachErrorDetail(failure, sErr.Error())
			} else {
				entry = &engineEntry{
					family: st.Family, processPort: port, cmd: cmd, logFile: logFile,
					stop: make(chan struct{}), detach: make(chan struct{}), done: make(chan struct{}),
					state: EngineState{
						ServiceID: serviceID, SweepID: st.SweepID, State: "starting", Local: st.Local, Origin: origin,
						Family: st.Family, Adapter: st.Adapter, Executable: filepath.Base(st.Path), EngineName: st.EngineName,
						Model: st.ModelPath, ModelName: st.ModelName, PresetName: st.PresetName, ModelKind: st.ModelKind,
						ServedModel: st.ServedModel, Port: port, RequestedPort: st.RequestedPort, LANAccess: st.LANAccess,
						EstimatedMemoryGB: st.EstimatedMemoryGB, ContextSize: st.ContextSize, GPULayers: cloneValPtr(st.GPULayers),
						Threads: cloneValPtr(st.Threads), ExtraArgs: slices.Clone(st.ExtraArgs), StrataTuning: cloneStrataTuneOverlay(st.StrataTuning),
						Command: preparation.DisplayCommand(append([]string{st.Path}, st.Args...)), StartedAt: now(),
						WebUIDisabled: st.WebUIDisabled, Pid: int64(cmd.Process.Pid), Endpoint: "http://" + addr, LogPath: logPath, Candidate: ref,
					},
				}
				failure = s.persistEngineOwner(entry, ownerRef)
			}
		}
	}
	s.mu.Lock()
	if tempReserved {
		delete(s.reservedPorts, port)
	}
	if failure != nil {
		s.mu.Unlock()
		if entry == nil {
			releasePort()
			finishLaunch()
			return EngineState{}, nil, failure
		}
		return EngineState{}, cleanupLaunch(entry, false), failure
	}
	if commitWS, commitSt, commitErr := s.checkStartPreconditionsLocked(st, origin, ref, serviceID, pickStr(managed, ws, "")); commitWS == "" {
		s.mu.Unlock()
		return commitSt, cleanupLaunch(entry, true), commitErr
	}
	mapPut(&s.services, key, entry)
	s.publishEngineLocked(entry)
	state := clone(entry.state)
	s.mu.Unlock()
	finishLaunch()
	go s.monitorEngine(entry, entry.state.Endpoint)
	return state, nil, nil
}

func (s *Service) stopEngineLocked(e *engineEntry) {
	if e.state.State == "starting" || e.state.State == "running" {
		e.state.State = "stopping"
		close(e.stop)
		s.publishEngineLocked(e)
	}
}
func (s *Service) publishEngineLocked(e *engineEntry) {
	s.pub("engine.state", map[string]any{"engine": clone(e.state)})
	if e.state.ServiceID != "" || normalizeEngineOrigin(e.state.Origin) == EngineOriginStandalone {
		s.publishServicesStateLocked()
	}
}
func (s *Service) terminateEngine(e *engineEntry, waitCh <-chan error) *ApiError {
	var fam, ep string
	s.withLock(func() {
		if supervisor.SupportsGracefulUnload(e.family) && e.wasHealthy {
			fam, ep = e.family, e.state.Endpoint
		}
	})
	if ep != "" {
		_ = supervisor.UnloadEngine(context.Background(), fam, ep, nil)
	}
	if !e.state.Local && waitCh != nil {
		_ = pick(runtime.GOOS == "windows", func() error { return e.cmd.Process.Kill() }, func() error { return e.cmd.Process.Signal(syscall.SIGTERM) })()
		timer := time.NewTimer(cmp.Or(s.orphanStopTimeout, defaultGracefulStopTimeout))
		defer timer.Stop()
		select {
		case <-waitCh:
		case <-timer.C:
			_ = e.cmd.Process.Kill()
			<-waitCh
		}
		return nil
	}
	reaped, err := s.terminateProcessTree(&e.owner, e.ownerRef, waitCh != nil, waitCh)
	if err == nil && !reaped && waitCh != nil {
		<-waitCh
	}
	return err
}

func stopContextError(ctx context.Context) *ApiError {
	if ctx == nil || ctx.Err() == nil {
		return nil
	}
	return Err(pickStr(errors.Is(ctx.Err(), context.DeadlineExceeded), "engine_stop_failed", "cancelled"))
}
func (s *Service) anyPendingLaunchLocked() <-chan struct{} {
	if ch := s.startingServices[primaryEngineServiceKey]; ch != nil {
		return ch
	}
	for _, ch := range s.startingServices {
		if ch != nil {
			return ch
		}
	}
	return nil
}
func (s *Service) firstActiveManagedLocked(activeOnly bool) *engineEntry {
	for _, st := range s.managedServicesLocked() {
		if e := s.services[st.ServiceID]; st.ServiceID != "" && e != nil &&
			((activeOnly && isActiveServiceState(e.state.State)) || (!activeOnly && (e.state.State == "starting" || e.state.State == "running"))) {
			return e
		}
	}
	return nil
}

type stopMode int

const (
	stopModeHandoff stopMode = iota
	stopModeManaged
	stopModePrimary
	stopModeAll
)

func (s *Service) stopEntriesAndWait(ctx context.Context, mode stopMode, id, sweepID string) *ApiError {
	orphaned := func(extraID string) bool {
		switch mode {
		case stopModeAll:
			return len(s.orphanedServices) > 0
		case stopModeManaged:
			return s.orphanedServices[id] != nil
		default:
			return s.primaryOrphanLocked() != nil || (extraID != "" && s.orphanedServices[extraID] != nil)
		}
	}
	for {
		var targets []*engineEntry
		var waitLaunch <-chan struct{}
		if err := withMu(&s.mu, func() *ApiError {
			if err := cmp.Or(stopContextError(ctx), s.sweepBlocksLocked(sweepID)); err != nil {
				return err
			}
			if orphaned("") {
				return Err("engine_orphaned")
			}
			switch mode {
			case stopModeHandoff:
				if p := s.primaryEngineLocked(); p != nil {
					targets = []*engineEntry{p}
				}
			case stopModeManaged:
				if e := s.findManagedEntryLocked(id); e != nil && isActiveServiceState(e.state.State) {
					targets = []*engineEntry{e}
				} else {
					waitLaunch = s.startingServices[id]
				}
			case stopModePrimary:
				if p := s.primaryEngineLocked(); p != nil {
					targets, waitLaunch = pick(isActiveServiceState(p.state.State), []*engineEntry{p}, nil), s.startingServices[primaryEngineServiceKey]
				} else if waitLaunch = s.startingServices[primaryEngineServiceKey]; waitLaunch == nil {
					if e := s.firstActiveManagedLocked(true); e != nil {
						targets = []*engineEntry{e}
					} else {
						waitLaunch = s.anyPendingLaunchLocked()
					}
				}
			default:
				for _, e := range s.services {
					if e != nil && isActiveServiceState(e.state.State) {
						targets = append(targets, e)
					}
				}
				waitLaunch = s.anyPendingLaunchLocked()
			}
			if (len(targets) > 0 || waitLaunch != nil) && pick(mode == stopModeHandoff, slices.ContainsFunc(s.runs, func(r *runEntry) bool { return r.commandActive }), s.runsActiveLocked()) {
				return Err("run_active")
			}
			for _, e := range targets {
				s.stopEngineLocked(e)
			}
			return nil
		}); err != nil {
			return err
		}
		if len(targets) == 0 {
			if waitLaunch == nil {
				return nil
			}
			select {
			case <-waitLaunch:
				continue
			case <-ctx.Done():
				return stopContextError(ctx)
			}
		}
		for _, e := range targets {
			if e.done != nil {
				select {
				case <-e.done:
				case <-ctx.Done():
					return stopContextError(ctx)
				}
			}
		}
		if err := withMu(&s.mu, func() *ApiError {
			if orphaned(pickStr(mode == stopModePrimary, targets[0].state.ServiceID, "")) {
				return Err("engine_orphaned")
			}
			return pick(slices.ContainsFunc(targets, func(e *engineEntry) bool { return e.state.State != "stopped" && e.state.State != "failed" }), Err("engine_stop_failed"), (*ApiError)(nil))
		}); err != nil {
			return err
		}
		if mode != stopModeAll {
			return nil
		}
	}
}

func (s *Service) stopEntryAsync(key string) (EngineState, *ApiError) {
	primary := key == primaryEngineServiceKey
	for {
		var waitCh <-chan struct{}
		var res EngineState
		var apiErr *ApiError
		s.withLock(func() {
			if apiErr = cmp.Or(s.sweepBlocksLocked(""), pick(s.runsActiveLocked(), Err("run_active"), (*ApiError)(nil))); apiErr != nil {
				return
			}
			entry := pick(primary, s.primaryEngineLocked(), s.findManagedEntryLocked(key))
			switch {
			case entry != nil && isActiveServiceState(entry.state.State):
				s.stopEngineLocked(entry)
				res = clone(entry.state)
			case s.startingServices[key] != nil:
				waitCh = s.startingServices[key]
			case entry != nil:
				res = clone(entry.state)
			case !primary:
				apiErr = Err("not_found")
			default:
				if e := s.firstActiveManagedLocked(false); e != nil {
					s.stopEngineLocked(e)
					res = clone(e.state)
				} else if waitCh = s.anyPendingLaunchLocked(); waitCh == nil {
					res = EngineState{State: "stopped"}
				}
			}
		})
		if waitCh == nil {
			return res, apiErr
		}
		<-waitCh
	}
}

func (s *Service) StopEngine() (EngineState, *ApiError) {
	return s.stopEntryAsync(primaryEngineServiceKey)
}
func (s *Service) stopEngineForHandoff(ctx context.Context) *ApiError {
	return s.stopEntriesAndWait(ctx, stopModeHandoff, "", "")
}
func (s *Service) StopManagedServiceAndWait(ctx context.Context, id string) *ApiError {
	return s.stopManagedServiceAndWait(ctx, id, "")
}
func (s *Service) StopPrimaryEngineAndWait(ctx context.Context) *ApiError {
	return s.stopEntriesAndWait(ctx, stopModePrimary, "", "")
}
func (s *Service) StopActiveServicesAndWait(ctx context.Context) *ApiError {
	return s.stopEntriesAndWait(ctx, stopModeAll, "", "")
}
func (s *Service) stopActiveServicesAndWait(ctx context.Context, sw string) *ApiError {
	return s.stopEntriesAndWait(ctx, stopModeAll, "", sw)
}
func (s *Service) stopManagedServiceAndWait(ctx context.Context, serviceID, sweepID string) *ApiError {
	if id := strings.TrimSpace(serviceID); id == "" || id == primaryEngineServiceKey {
		return Err("invalid_request")
	} else {
		return s.stopEntriesAndWait(ctx, stopModeManaged, id, sweepID)
	}
}

type engineOwner struct {
	ServiceID         string                    `json:"service_id,omitempty"`
	Local             bool                      `json:"local,omitempty"`
	Origin            string                    `json:"origin,omitempty"`
	Family            string                    `json:"family,omitempty"`
	Adapter           string                    `json:"adapter,omitempty"`
	Executable        string                    `json:"executable,omitempty"`
	Engine            string                    `json:"engine,omitempty"`
	Model             string                    `json:"model,omitempty"`
	ModelName         string                    `json:"model_name,omitempty"`
	ModelKind         string                    `json:"model_kind,omitempty"`
	ServedModel       string                    `json:"served_model,omitempty"`
	Port              int                       `json:"port,omitempty"`
	RequestedPort     int                       `json:"requested_port,omitempty"`
	LANAccess         bool                      `json:"lan_access,omitempty"`
	EstimatedMemoryGB float64                   `json:"estimated_memory_gb,omitempty"`
	ContextSize       int64                     `json:"context_size,omitempty"`
	GPULayers         *int                      `json:"gpu_layers,omitempty"`
	Threads           *int                      `json:"threads,omitempty"`
	ExtraArgs         []string                  `json:"extra_args,omitempty"`
	StrataTuning      *tuning.StrataTuneOverlay `json:"strata_tuning,omitempty"`
	WebURL            string                    `json:"web_url,omitempty"`
	StartedAt         string                    `json:"started_at,omitempty"`
	ProcessGroup      int64                     `json:"process_group,omitempty"`
	Workers           []engineProcessIdentity   `json:"workers,omitempty"`
	PID               int64                     `json:"pid"`
	StartTicks        int64                     `json:"start_ticks"`
	Endpoint          string                    `json:"endpoint"`
	LogFile           string                    `json:"log_file"`
	Candidate         string                    `json:"candidate"`
}
type engineOwnerRef struct {
	workspace, serviceID string
	isPrimary            bool
}
type orphanEngine struct {
	owner engineOwner
	ref   engineOwnerRef
	state EngineState
	done  chan struct{}
}

func serviceOwnerRef(ws, id string) engineOwnerRef { return engineOwnerRef{ws, id, false} }
func (r engineOwnerRef) empty() bool               { return r.workspace == "" }
func matchOwner(exp engineOwner) func(string) bool {
	want, wErr := json.Marshal(exp)
	return func(cur string) bool {
		if wErr != nil {
			return false
		}
		o, ok := unjson[engineOwner]([]byte(cur))
		if !ok {
			return false
		}
		got, gErr := json.Marshal(o)
		return gErr == nil && bytes.Equal(got, want)
	}
}
func ownerToEngineState(o engineOwner, state, origin, serviceID, logPath string, port int, adopted bool, failure *ApiError) EngineState {
	return EngineState{
		ServiceID: serviceID, State: state, Adopted: adopted, Local: o.Local, Origin: origin,
		Family: o.Family, Adapter: o.Adapter, Executable: o.Executable, EngineName: o.Engine,
		Model: o.Model, ModelName: o.ModelName, ModelKind: o.ModelKind, ServedModel: o.ServedModel,
		Port: port, RequestedPort: o.RequestedPort, LANAccess: o.LANAccess, EstimatedMemoryGB: o.EstimatedMemoryGB,
		ContextSize: o.ContextSize, GPULayers: cloneValPtr(o.GPULayers), Threads: cloneValPtr(o.Threads),
		ExtraArgs: slices.Clone(o.ExtraArgs), StrataTuning: cloneStrataTuneOverlay(o.StrataTuning), StartedAt: o.StartedAt, Pid: o.PID, StartTicks: o.StartTicks,
		Endpoint: o.Endpoint, LogPath: logPath, Candidate: o.Candidate, Error: failure,
	}
}
func (s *Service) persistEngineOwner(e *engineEntry, ref engineOwnerRef) *ApiError {
	st := e.state
	owner := engineOwner{
		ServiceID: st.ServiceID, PID: st.Pid, Local: st.Local, Origin: normalizeEngineOrigin(st.Origin),
		Family: st.Family, Adapter: st.Adapter, Executable: st.Executable, Engine: st.EngineName,
		Model: st.Model, ModelName: st.ModelName, ModelKind: st.ModelKind, ServedModel: st.ServedModel,
		Port: st.Port, RequestedPort: st.RequestedPort, LANAccess: st.LANAccess, EstimatedMemoryGB: st.EstimatedMemoryGB,
		ContextSize: st.ContextSize, GPULayers: cloneValPtr(st.GPULayers), Threads: cloneValPtr(st.Threads),
		ExtraArgs: slices.Clone(st.ExtraArgs), StrataTuning: cloneStrataTuneOverlay(st.StrataTuning), WebURL: pickStr(!st.WebUIDisabled, st.Endpoint, ""),
		StartedAt: st.StartedAt, Endpoint: st.Endpoint, LogFile: filepath.Base(st.LogPath), Candidate: filepath.Base(st.Candidate),
		ProcessGroup: pick(st.Local, st.Pid, int64(0)),
	}
	e.owner, e.ownerRef = owner, ref
	ticks, err := s.processTicks(st.Pid)
	if err != nil || ticks <= 0 {
		return apiErrTR("service_identity_unreadable", "core.engine.err.start_identity_unreadable")
	}
	owner.StartTicks, e.state.StartTicks = ticks, ticks
	e.owner = owner
	if s.writeEngineOwnerRef(ref, owner) != nil {
		return apiErrTR("engine_owner_write_failed", "core.engine.err.owner_write_failed")
	}
	e.pidSnapshot = buildOwnerPIDSnapshot(st.Pid, owner)
	return nil
}
func (s *Service) writeEngineOwnerRef(ref engineOwnerRef, owner engineOwner) error {
	raw, err := json.Marshal(owner)
	if err != nil || ref.workspace == "" || ref.serviceID == "" {
		return cmp.Or(err, os.ErrInvalid)
	}
	ran, err := s.withWorkspaceDB(ref.workspace, true, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		return wdb.UpsertServiceOwner(ctx, store.ServiceOwnerRow{ServiceID: ref.serviceID, IsPrimary: ref.isPrimary, OwnerJSON: string(raw)})
	})
	return cmp.Or(err, pick(!ran, store.ErrClosed, error(nil)))
}
func (s *Service) removeEngineOwnerRef(ref engineOwnerRef, expected engineOwner) error {
	if ref.empty() || ref.serviceID == "" {
		return nil
	}
	_, err := s.withWorkspaceDB(ref.workspace, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		_, e := wdb.CompareAndDeleteServiceOwner(ctx, ref.serviceID, matchOwner(expected))
		return e
	})
	return err
}
func validOwner(o engineOwner) bool {
	if (o.Origin != "" && !validEngineOrigin(o.Origin)) || (o.Local && o.ProcessGroup != o.PID) ||
		(!o.Local && (o.ProcessGroup != 0 || len(o.Workers) != 0)) || o.PID <= 0 || o.StartTicks <= 0 ||
		o.LogFile == "" || o.LogFile == "." || o.LogFile == ".." || filepath.Base(o.LogFile) != o.LogFile ||
		o.Candidate == "" || o.Candidate == "." || o.Candidate == ".." || filepath.Base(o.Candidate) != o.Candidate {
		return false
	}
	seen := map[int64]bool{o.PID: true}
	for _, w := range o.Workers {
		if w.PID <= 0 || w.StartTicks < o.StartTicks || seen[w.PID] {
			return false
		}
		seen[w.PID] = true
	}
	u, err := url.Parse(o.Endpoint)
	return err == nil && u.Scheme == "http" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && u.Path == "" && u.Port() != "" && isAllowedBindHost(u.Hostname(), o.LANAccess)
}

func (s *Service) detectEngineOwner() {
	var ws string
	var seenPrimary bool
	skip := map[string]bool{}
	s.withLock(func() {
		if ws = str(workspaceRoot(s.settings)); ws == "" {
			return
		}
		for id := range s.services {
			skip[id] = id != primaryEngineServiceKey
		}
		for id := range s.orphanedServices {
			skip[id] = id != primaryEngineServiceKey
		}
		seenPrimary = s.primaryOrphanLocked() != nil || s.primaryEngineLocked() != nil
	})
	if ws == "" {
		return
	}
	var adopted []*engineEntry
	var orphans []struct {
		key     string
		primary bool
		entry   *orphanEngine
	}
	inspect := func(ref engineOwnerRef, raw []byte, fallbackID string, primary bool) {
		owner, ok := unjson[engineOwner](raw)
		var failure *ApiError
		if len(raw) == 0 || !ok || !validOwner(owner) {
			failure = apiErrTR("engine_owner_invalid", "core.engine.err.owner_invalid")
			if !primary {
				owner.ServiceID = fallbackID
			}
		} else {
			if !primary {
				owner.ServiceID = cmp.Or(owner.ServiceID, fallbackID)
			}
			isStandalone := !primary || normalizeEngineOrigin(owner.Origin) == EngineOriginStandalone
			same, idErr := s.ownedTreeAliveMode(&owner, ref, false)
			switch {
			case idErr != nil:
				failure = apiErrTR("service_identity_unreadable", "core.engine.err.orphan_identity_unreadable")
			case same && isStandalone:
				adopted = append(adopted, s.prepareAdoptedStandaloneService(ws, ref, owner, primary))
				return
			case !same && isStandalone && s.recordExitedWhileAway(ws, owner) != nil:
				failure = apiErrTR("service_exit_notice_write_failed", "core.engine.err.exit_notice_write_failed")
			case !same && s.removeEngineOwnerRef(ref, owner) == nil:
				return
			case !same:
				failure = apiErrTR("engine_owner_remove_failed", "core.engine.err.owner_remove_failed")
			}
		}
		sid := pickStr(primary, owner.ServiceID, cmp.Or(owner.ServiceID, fallbackID))
		st := ownerToEngineState(owner, "orphaned", pickStr(primary, normalizeEngineOrigin(owner.Origin), EngineOriginStandalone), sid, owner.LogFile, owner.Port, false, failure)
		orphans = append(orphans, struct {
			key     string
			primary bool
			entry   *orphanEngine
		}{pickStr(primary, primaryEngineServiceKey, sid), primary, &orphanEngine{owner: owner, ref: ref, state: st}})
	}
	_, _ = s.withWorkspaceDB(ws, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		rows, err := wdb.ListServiceOwners(ctx)
		for _, r := range rows {
			if r.IsPrimary && !seenPrimary {
				seenPrimary = true
				inspect(engineOwnerRef{ws, store.PrimaryServiceOwnerID, true}, []byte(r.OwnerJSON), "", true)
			} else if !r.IsPrimary && r.ServiceID != "" && !skip[r.ServiceID] {
				skip[r.ServiceID] = true
				inspect(serviceOwnerRef(ws, r.ServiceID), []byte(r.OwnerJSON), r.ServiceID, false)
			}
		}
		return err
	})
	if entries, err := os.ReadDir(filepath.Join(ws, "engine-owners")); err == nil {
		for _, ent := range entries {
			if id, ok := strings.CutSuffix(ent.Name(), ".json"); !ent.IsDir() && ok && id != "" && !skip[id] {
				raw, _ := os.ReadFile(filepath.Join(ws, "engine-owners", ent.Name()))
				skip[id] = true
				inspect(serviceOwnerRef(ws, id), raw, id, false)
			}
		}
	}
	s.withLock(func() {
		if str(workspaceRoot(s.settings)) != ws {
			return
		}
		changed := false
		for _, e := range adopted {
			changed = s.installAdoptedStandaloneServiceLocked(e) || changed
		}
		for _, o := range orphans {
			if s.orphanedServices[o.key] == nil && (o.primary || s.services[o.key] == nil) {
				mapPut(&s.orphanedServices, o.key, o.entry)
				if o.primary {
					s.pub("engine.state", map[string]any{"engine": clone(o.entry.state)})
				} else {
					changed = true
				}
			}
		}
		if changed {
			s.publishServicesStateLocked()
		}
	})
}

func (s *Service) processTicks(pid int64) (int64, error) {
	return pick(s.identityReader != nil, s.identityReader, proctree.StartTicks)(pid)
}
func (s *Service) StopOrphanEngine() (EngineState, *ApiError) {
	return s.mutateOrphanByID("", nil, true)
}
func (s *Service) DiscardOrphanRecord() (EngineState, *ApiError) {
	return s.mutateOrphanByID("", Conflict("no_orphan_record"), false)
}
func (s *Service) stopOrphanByID(id string, miss *ApiError) (EngineState, *ApiError) {
	return s.mutateOrphanByID(id, miss, true)
}
func (s *Service) discardOrphanByID(id string, miss *ApiError) (EngineState, *ApiError) {
	return s.mutateOrphanByID(id, miss, false)
}

func (s *Service) mutateOrphanByID(serviceID string, missingErr *ApiError, stop bool) (EngineState, *ApiError) {
	id, idErrMsg := strings.TrimSpace(serviceID), apiErrTR("service_identity_unreadable", "core.engine.err.orphan_tree_identity_unreadable")
	pubOrphan := func(e *orphanEngine) {
		s.pub("engine.state", map[string]any{"engine": clone(e.state)})
		s.publishServicesStateLocked()
	}
	detach := func(e *orphanEngine, clearStopped bool) {
		for _, k := range []string{primaryEngineServiceKey, e.state.ServiceID} {
			if k != "" && s.orphanedServices[k] == e {
				delete(s.orphanedServices, k)
			}
		}
		if clearStopped {
			if p := s.primaryEngineLocked(); p != nil && (p.state.State == "failed" || p.state.State == "stopped") {
				s.setPrimaryEngineLocked(nil)
			}
		}
		s.pub("engine.state", map[string]any{"engine": s.primaryManagedServiceLocked()})
		s.publishServicesStateLocked()
	}
	s.mu.Lock()
	if s.closing || s.runsActiveLocked() {
		s.mu.Unlock()
		return EngineState{}, Err(pickStr(s.closing, "service_closing", "run_active"))
	}
	e := pick(id == "", cmp.Or(s.primaryOrphanLocked(), s.firstOrphanServiceLocked()), s.orphanedServices[id])
	if e == nil {
		s.mu.Unlock()
		return pick(missingErr != nil, EngineState{}, EngineState{State: "stopped"}), missingErr
	}
	if e.state.State == "stopping" || (stop && !validOwner(e.owner)) {
		st, err := clone(e.state), pick(e.state.State == "stopping", pick(stop, (*ApiError)(nil), Err("engine_stopping")), e.state.Error)
		s.mu.Unlock()
		return st, err
	}
	owner, ref := e.owner, e.ref
	s.mu.Unlock()
	var discardErr *ApiError
	var same bool
	var checkErr, removeErr error
	if !stop {
		if ref.workspace != "" && ref.serviceID != "" {
			rmErr := apiErrTR("engine_owner_remove_failed", "core.engine.err.owner_read_or_remove_failed")
			if _, err := s.withWorkspaceDB(ref.workspace, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
				row, found, err := wdb.GetServiceOwner(ctx, ref.serviceID)
				if err != nil || !found {
					discardErr = pick(err != nil, rmErr, (*ApiError)(nil))
					return nil
				}
				if o, ok := unjson[engineOwner]([]byte(row.OwnerJSON)); ok && validOwner(o) {
					switch alive, idErr := s.ownedTreeAliveMode(&o, engineOwnerRef{}, false); {
					case o.Local && idErr != nil:
						discardErr = idErrMsg
					case idErr == nil && alive:
						discardErr = apiErrTR("engine_orphaned", "core.engine.err.orphan_still_matches")
					default:
						if _, delErr := wdb.CompareAndDeleteServiceOwner(ctx, ref.serviceID, matchOwner(o)); delErr != nil {
							discardErr = rmErr
						}
					}
				} else if wdb.DeleteServiceOwner(ctx, ref.serviceID) != nil {
					discardErr = rmErr
				}
				return nil
			}); err != nil {
				discardErr = rmErr
			}
		}
	} else if same, checkErr = s.ownedTreeAliveMode(&owner, ref, false); checkErr == nil && !same {
		removeErr = s.removeEngineOwnerRef(ref, owner)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.primaryOrphanLocked() != e && (e.state.ServiceID == "" || s.orphanedServices[e.state.ServiceID] != e) {
		return EngineState{State: "stopped"}, nil
	}
	if !stop {
		if discardErr != nil {
			return clone(e.state), discardErr
		}
		detach(e, true)
		return EngineState{State: "stopped"}, nil
	}
	switch {
	case e.state.State == "stopping":
		return clone(e.state), nil
	case checkErr != nil:
		e.state.Error = idErrMsg
		pubOrphan(e)
		return clone(e.state), e.state.Error
	case !same:
		if removeErr != nil {
			return clone(e.state), apiErrTR("engine_owner_remove_failed", "core.engine.err.owner_remove_failed")
		}
		detach(e, false)
		return EngineState{State: "stopped"}, nil
	case s.closing || s.runsActiveLocked():
		return EngineState{}, Err(pickStr(s.closing, "service_closing", "run_active"))
	}
	e.owner, e.state.State, e.state.Error, e.done = owner, "stopping", nil, make(chan struct{})
	pubOrphan(e)
	go func() {
		defer close(e.done)
		_, failure := s.terminateProcessTree(&e.owner, e.ref, false, nil)
		if failure == nil && s.removeEngineOwnerRef(e.ref, e.owner) != nil {
			failure = apiErrTR("engine_owner_remove_failed", "core.engine.err.owner_remove_failed")
		}
		s.withLock(func() {
			if failure == nil {
				detach(e, false)
				return
			}
			e.state.State, e.state.Error = "orphaned", failure
			pubOrphan(e)
		})
	}()
	return clone(e.state), nil
}

type engineProcessIdentity = proctree.Identity

func (s *Service) procOps() proctree.Ops {
	return proctree.Ops{Table: proctree.Table, ReadParent: proctree.ReadParent, ReadGroup: proctree.ReadGroup, ReadTicks: s.processTicks}
}
func (s *Service) sameEngineProcess(p engineProcessIdentity) (bool, error) {
	return s.procOps().SameProcess(p)
}
func configureEngineProcess(cmd *exec.Cmd, st Startup) error {
	if !st.Local {
		cmd.Dir = cmp.Or(st.WorkingDirectory, cmd.Dir)
		if out, changed := preparation.ApplyFastStartEnvSlice(st.Family, os.Environ()); changed {
			cmd.Env = out
		}
		return nil
	}
	cmd.Dir = st.WorkingDirectory
	cmd.Env = supervisor.SanitizeProcessEnv(supervisor.EnvOptions{Overrides: st.Environment, Family: st.Family, LANAccess: st.LANAccess, ApplyFastStart: true})
	return proctree.IsolateProcess(cmd)
}
func (s *Service) refreshEngineTreeMode(owner *engineOwner, ref engineOwnerRef, allowExited bool) error {
	if !owner.Local {
		return nil
	}
	workers, err := s.procOps().DiscoverWorkers(proctree.Identity{PID: owner.PID, StartTicks: owner.StartTicks}, owner.ProcessGroup, owner.Workers, allowExited)
	if err != nil {
		return err
	}
	next := *owner
	next.Workers = workers
	if reflect.DeepEqual(next, *owner) {
		return nil
	}
	if !ref.empty() {
		raw, mErr := json.Marshal(next)
		if mErr != nil {
			return mErr
		}
		var replaced bool
		ran, dErr := s.withWorkspaceDB(ref.workspace, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
			var rErr error
			replaced, rErr = wdb.CompareAndReplaceServiceOwner(ctx, ref.serviceID, matchOwner(*owner), store.ServiceOwnerRow{ServiceID: ref.serviceID, IsPrimary: ref.isPrimary, OwnerJSON: string(raw)})
			return rErr
		})
		if err := cmp.Or(dErr, pick(!ran || !replaced, os.ErrInvalid, error(nil))); err != nil {
			return err
		}
	}
	*owner = next
	return nil
}
func (s *Service) liveOwnedProcs(owner *engineOwner, ref engineOwnerRef, allowExited bool) ([]engineProcessIdentity, error) {
	if err := s.refreshEngineTreeMode(owner, ref, allowExited); err != nil {
		return nil, err
	}
	ops := s.procOps()
	var live []engineProcessIdentity
	for _, p := range append([]engineProcessIdentity{{PID: owner.PID, StartTicks: owner.StartTicks}}, owner.Workers...) {
		same, err := ops.SameProcess(p)
		if err != nil {
			return nil, err
		}
		if same {
			live = append(live, p)
		}
	}
	return live, nil
}
func (s *Service) ownedTreeAliveMode(owner *engineOwner, ref engineOwnerRef, allowExited bool) (bool, error) {
	live, err := s.liveOwnedProcs(owner, ref, allowExited)
	return len(live) > 0, err
}
func (s *Service) signalEngineTreeMode(owner *engineOwner, ref engineOwnerRef, sig os.Signal, allowExited bool) error {
	proctree.InvalidateTableCache()
	live, err := s.liveOwnedProcs(owner, ref, allowExited)
	if err != nil {
		return err
	}
	ops, sigFn := s.procOps(), pick(s.processSignal != nil, s.processSignal, proctree.SignalPID)
	for _, p := range live {
		if sigFn(p.PID, sig) != nil {
			if same2, err2 := ops.SameProcess(p); err2 != nil || same2 {
				return errors.New("signal failed")
			}
		}
	}
	return nil
}
func (s *Service) terminateProcessTree(owner *engineOwner, ref engineOwnerRef, liveSession bool, waitCh <-chan error) (bool, *ApiError) {
	idErr, sigFn := apiErrTR("service_identity_unreadable", "core.engine.err.orphan_tree_identity_unreadable"), pick(s.processSignal != nil, s.processSignal, proctree.SignalPID)
	termTimeout, groupVerified, reaped := cmp.Or(s.orphanStopTimeout, defaultGracefulStopTimeout), liveSession, false
	waitExit := func(timeout time.Duration) (bool, error) {
		alive, err := s.ownedTreeAliveMode(owner, ref, groupVerified)
		if err != nil || !alive {
			return alive, err
		}
		timer, ticker := time.NewTimer(timeout), time.NewTicker(treeStopPollInterval)
		defer timer.Stop()
		defer ticker.Stop()
		for {
			select {
			case <-pick(!reaped, waitCh, (<-chan error)(nil)):
				reaped = true
			case <-ticker.C:
			case <-timer.C:
				return s.ownedTreeAliveMode(owner, ref, groupVerified)
			}
			if alive, err = s.ownedTreeAliveMode(owner, ref, groupVerified); err != nil || !alive {
				return alive, err
			}
		}
	}
	for _, step := range [...]struct {
		sig     os.Signal
		timeout time.Duration
	}{{syscall.SIGTERM, termTimeout}, {os.Kill, min(termTimeout, maxKillStopTimeout)}} {
		if owner.Local {
			if s.signalEngineTreeMode(owner, ref, step.sig, groupVerified) != nil {
				return reaped, idErr
			}
			groupVerified = true
		} else if same, err := s.ownedTreeAliveMode(owner, ref, false); err != nil || !same {
			return reaped, pick(err != nil, idErr, (*ApiError)(nil))
		} else if sigFn(owner.PID, step.sig) != nil {
			if same2, err2 := s.ownedTreeAliveMode(owner, ref, false); err2 == nil && !same2 {
				return reaped, nil
			}
			return reaped, apiErrTR("engine_stop_failed", "core.engine.err.orphan_stop_failed")
		}
		if alive, err := waitExit(step.timeout); err != nil || !alive {
			return reaped, pick(err != nil, idErr, (*ApiError)(nil))
		}
	}
	return reaped, apiErrTR("engine_stop_failed", pickStr(owner.Local, "core.engine.err.tree_stop_failed", "core.engine.err.orphan_still_running"))
}
func buildOwnerPIDSnapshot(statePID int64, o engineOwner) []int {
	raw := []int{int(statePID), int(o.PID)}
	for _, w := range o.Workers {
		raw = append(raw, int(w.PID))
	}
	return proctree.UniquePositivePIDs(raw)
}

func (s *Service) ResolveEngineLogPath(logPath string) (string, error) {
	if s == nil || strings.TrimSpace(logPath) == "" || strings.ContainsRune(logPath, 0) {
		return "", errors.New("invalid log path")
	}
	u := s.userSettings()
	ws := cmp.Or(str(u.WorkspaceRoot), pickStr(s.paths != nil, func() string {
		if s.paths != nil {
			return s.paths.Workspace
		}
		return ""
	}(), ""))
	if ws == "" && !filepath.IsAbs(logPath) {
		ws = str(workspaceRoot(u))
	}
	if ws != "" {
		return Resolve(filepath.Join(ws, "logs"), logPath)
	}
	return pickStr(filepath.IsAbs(logPath), filepath.Clean(logPath), ""), pick(!filepath.IsAbs(logPath), errors.New("invalid log path"), error(nil))
}
func (s *Service) EngineLogTail(logPath string, maxLines int) (string, error) {
	p, err := s.ResolveEngineLogPath(logPath)
	if err != nil {
		return "", err
	}
	return ReadLogTail(p, maxLines)
}
func readLogTailWindow(logPath string) (string, error) {
	if strings.TrimSpace(logPath) == "" || strings.ContainsRune(logPath, 0) {
		return "", errors.New("invalid log path")
	}
	f, err := os.Open(logPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", cmp.Or(err, pick(info != nil && !info.Mode().IsRegular(), errors.New("log path is not a regular file"), error(nil)))
	}
	trunc := info.Size() > maxEngineLogTailBytes
	if trunc {
		if _, err = f.Seek(info.Size()-maxEngineLogTailBytes, io.SeekStart); err != nil {
			return "", err
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxEngineLogTailBytes))
	if err != nil {
		return "", err
	}
	if trunc {
		if i := bytes.IndexByte(raw, '\n'); i >= 0 && len(bytes.TrimSpace(raw[i+1:])) > 0 {
			raw = raw[i+1:]
		} else {
			for len(raw) > 0 && raw[0]&0xC0 == 0x80 {
				raw = raw[1:]
			}
		}
	}
	return string(raw), nil
}
func ReadLogTail(logPath string, maxLines int) (string, error) {
	w, err := readLogTailWindow(logPath)
	if err != nil || w == "" {
		return "", err
	}
	var lines []string
	for line := range strings.SplitSeq(strings.ReplaceAll(w, "\r\n", "\n"), "\n") {
		if line = strings.TrimRight(line, "\r"); strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines[max(0, len(lines)-cmp.Or(maxLines, defaultEngineLogTailLines)):], "\n"), nil
}
func OpenPathInOS(p string) error {
	if strings.TrimSpace(p) == "" || strings.ContainsRune(p, 0) {
		return errors.New("invalid path")
	}
	if _, err := os.Stat(p); err != nil {
		return err
	}
	if cmd := map[string]string{"darwin": "open", "windows": "explorer", "linux": "xdg-open"}[runtime.GOOS]; cmd != "" {
		return exec.Command(cmd, p).Start()
	}
	return fmt.Errorf("unsupported platform: %s", runtime.GOOS)
}
func engineErrorWithLogTail(code, msg, logPath string, details map[string]any, withHint bool) *ApiError {
	apiErr := &ApiError{Code: code, Message: msg, Details: details}
	if rawTail, err := readLogTailWindow(logPath); logPath != "" && err == nil {
		if t := summarizeLogTail(rawTail, 8); t != "" {
			mapPut(&apiErr.Details, "log_tail", any(t))
		}
		if withHint {
			if h := detectServiceExitHint(extractCleanTailLines(rawTail, exitNoticeLogTailLines)); h != "" {
				mapPut(&apiErr.Details, "exit_hint", any(h))
			}
		}
	}
	return apiErr
}

func (e *engineEntry) usesMLXVLM() bool {
	if strings.TrimSpace(e.family) != "mlx-lm" {
		return false
	}
	if e.cmd != nil {
		return engines.MLXArgsUseVLMServer(e.cmd.Args)
	}
	return pick(len(e.state.Command) > 0, engines.MLXArgsUseVLMServer(e.state.Command), ownerUsesMLXVLMServer(e.owner))
}
func resetTicker(cur *time.Duration, t *time.Ticker, next time.Duration) {
	if t != nil && *cur != next {
		*cur = next
		t.Reset(next)
	}
}

func (s *Service) monitorEngine(e *engineEntry, endpoint string) {
	defer close(e.done)
	health := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 2}}
	defer health.CloseIdleConnections()
	var lastMemSample, runningSince time.Time
	var releaseOnce sync.Once
	releasePort := func() {
		if e.processPort > 0 {
			releaseOnce.Do(func() { releaseProcessPort(e.processPort) })
		}
	}
	syncPIDs := func() {
		s.withLock(func() { e.pidSnapshot = buildOwnerPIDSnapshot(cmp.Or(e.state.Pid, e.owner.PID), e.owner) })
	}
	refreshTree := func() {
		if e.state.Local {
			_ = s.refreshEngineTreeMode(&e.owner, e.ownerRef, false)
			syncPIDs()
		}
	}
	finish := func(state string, err, treeErr *ApiError, skipTree, removeMap bool) {
		if !skipTree && !e.adopted && e.state.Local {
			_, treeErr = s.terminateProcessTree(&e.owner, e.ownerRef, true, nil)
		}
		var removeErr error
		if treeErr == nil && (!e.adopted || !removeMap) {
			removeErr = s.removeEngineOwnerRef(e.ownerRef, e.owner)
		}
		s.withLock(func() {
			if treeErr != nil {
				state, err = pickStr(removeMap, state, "failed"), treeErr
				s.recordOrphanFromEntryLocked(e, err)
			} else if removeErr != nil {
				state, err = "failed", apiErrTR("engine_owner_remove_failed", pickStr(e.adopted && err == nil, "core.engine.err.owner_remove_failed", "core.engine.err.exited_owner_remove_failed"))
				s.recordOrphanFromEntryLocked(e, err)
			}
			e.state.State, e.state.Error = state, err
			if removeMap {
				for _, k := range []string{e.state.ServiceID, primaryEngineServiceKey} {
					if k != "" && s.services[k] == e {
						delete(s.services, k)
					}
				}
			}
			releasePort()
			s.publishEngineLocked(e)
		})
	}
	probeCtx, cancelProbe := context.WithCancel(context.Background())
	var waitCh chan error
	var probeCh chan supervisor.HealthProbeResult
	var treeTicker *time.Ticker
	var treeCh <-chan time.Time
	startedAt := time.Now()
	deadline := startedAt.Add(cmp.Or(s.engineTimeout, 10*time.Minute))
	probeInterval, treeInterval := pick(e.adopted, cmp.Or(s.adoptPollInterval, defaultAdoptPollInterval), engineInitialProbeInterval), 2*time.Second
	ticker := time.NewTicker(probeInterval)
	if !e.adopted {
		waitCh, probeCh, treeTicker = make(chan error, 1), make(chan supervisor.HealthProbeResult, 1), time.NewTicker(treeInterval)
		treeCh = treeTicker.C
		go func() { waitCh <- e.cmd.Wait() }()
	}
	defer func() {
		ticker.Stop()
		if treeTicker != nil {
			treeTicker.Stop()
		}
		cancelProbe()
		if e.logFile != nil {
			_ = e.logFile.Close()
		}
		releasePort()
	}()
	applyRunning := func(activeRuns bool) {
		if !e.adopted {
			resetTicker(&probeInterval, ticker, cmp.Or(s.runtimeMemInterval, defaultRuntimeMemSampleInterval))
			resetTicker(&treeInterval, treeTicker, pick(activeRuns || runningSince.IsZero() || time.Since(runningSince) < engineStartupTreeWarmup, engineActiveTreeInterval, engineIdleTreeInterval))
		}
	}
	probeInFlight, useModelsFallback := false, false
	lastProbeDiag := ""
	launchProbe := func(local bool, fam string, vlm bool) {
		probeInFlight = true
		fb := useModelsFallback
		go func() {
			probeCh <- supervisor.ProbeHealth(probeCtx, health, supervisor.HealthProbeOptions{Endpoint: endpoint, Family: fam, AllowModelsFallback: local, UseModelsFallback: fb, RequireMLXVLM: vlm})
		}()
	}
	handleProbe := func(res supervisor.HealthProbeResult) bool {
		useModelsFallback = useModelsFallback || res.UseModelsFallback
		var state, logPath, serviceID, engineName string
		var timedOut, activeRuns bool
		s.withLock(func() {
			if state, logPath, serviceID, engineName = e.state.State, e.state.LogPath, e.state.ServiceID, e.state.EngineName; state != "starting" {
				return
			}
			switch {
			case res.FatalErr != "":
				if !e.adopted {
					s.stopEngineLocked(e)
				}
			case !e.adopted && !res.Ready && time.Now().After(deadline) && !s.closing:
				timedOut = true
				s.stopEngineLocked(e)
			case res.Ready:
				e.wasHealthy, e.state.State, e.state.ServedModel, activeRuns = true, "running", cmp.Or(res.ServedModel, e.state.ServedModel), s.runsActiveLocked()
				s.publishEngineLocked(e)
			}
		})
		switch {
		case state != "starting":
			return false
		case res.FatalErr != "" || timedOut:
			cancelProbe()
			coreLog().Warn("engine_readiness_failed",
				"service_id", serviceID,
				"engine", engineName,
				"endpoint", endpoint,
				"timed_out", timedOut,
				"fatal_err", res.FatalErr,
				"probe_url", res.ProbeURL,
				"http_status", res.HTTPStatus,
				"failure_reason", res.FailureReason,
				"detail", res.Detail,
				"elapsed_ms", time.Since(startedAt).Milliseconds(),
			)
			failErr := engineErrorWithLogTail("engine_start_timeout", l10n.TR("core.engine.err.start_timeout"), logPath, nil, false)
			if res.FatalErr != "" {
				d := cmp.Or(sanitizeErrorDetail(res.FatalErr), "model preload failed")
				failErr = engineErrorWithLogTail("engine_model_preload_failed", "mlx_vlm.server model preload failed: "+d, logPath, map[string]any{"preload_failures": d}, false)
			}
			finish("failed", failErr, s.terminateEngine(e, waitCh), true, false)
			return true
		case res.Ready:
			runningSince = time.Now()
			applyRunning(activeRuns)
			if !e.adopted {
				refreshTree()
			}
			s.maybeSampleRuntimeMemory(e, &lastMemSample, true)
			return false
		case e.adopted:
			s.maybeSampleRuntimeMemory(e, &lastMemSample, false)
			return false
		}
		if diagKey := fmt.Sprintf("%s|%d|%s", res.ProbeURL, res.HTTPStatus, res.FailureReason); diagKey != lastProbeDiag {
			lastProbeDiag = diagKey
			coreLog().Debug("engine_health_probe_not_ready",
				"service_id", serviceID,
				"engine", engineName,
				"probe_url", res.ProbeURL,
				"http_status", res.HTTPStatus,
				"failure_reason", res.FailureReason,
				"detail", res.Detail,
			)
		}
		elapsed := time.Since(startedAt)
		nextTick := pick(elapsed < 300*time.Millisecond, engineMinStartProbeTick, pick(elapsed < time.Second, 35*time.Millisecond, pick(elapsed < 5*time.Second, 65*time.Millisecond, 100*time.Millisecond)))
		resetTicker(&probeInterval, ticker, nextTick)
		return false
	}
	if !e.adopted {
		s.withLock(func() {
			if e.state.State == "starting" {
				launchProbe(e.state.Local, e.family, e.usesMLXVLM())
			}
		})
	}
	for {
		select {
		case <-e.detach:
			return
		case <-e.stop:
			cancelProbe()
			finish("stopped", nil, s.terminateEngine(e, waitCh), true, false)
			return
		case waitErr := <-waitCh:
			cancelProbe()
			var stopping bool
			var logPath string
			s.withLock(func() { stopping, logPath = e.state.State == "stopping", e.state.LogPath })
			if stopping {
				finish("stopped", nil, nil, false, false)
				return
			}
			var exitCode *int
			if e.cmd != nil && e.cmd.ProcessState != nil {
				exitCode = ptr(e.cmd.ProcessState.ExitCode())
			} else if ee := (*exec.ExitError)(nil); errors.As(waitErr, &ee) {
				exitCode = ptr(ee.ExitCode())
			}
			_ = s.recordUnexpectedStandaloneExit(e, exitCode)
			finish("failed", engineErrorWithLogTail("engine_exited", l10n.TR("core.engine.err.exited"), logPath, nil, true), nil, false, false)
			return
		case <-treeCh:
			refreshTree()
		case res := <-probeCh:
			probeInFlight = false
			if handleProbe(res) {
				return
			}
		case <-ticker.C:
			if e.adopted {
				alive, err := s.ownedTreeAliveMode(&e.owner, e.ownerRef, false)
				syncPIDs()
				if err != nil {
					idErr := apiErrTR("service_identity_unreadable", "core.engine.err.orphan_tree_identity_unreadable")
					finish("orphaned", idErr, idErr, true, true)
					return
				}
				if !alive {
					_ = s.recordUnexpectedStandaloneExit(e, nil)
					finish("failed", apiErrTR("engine_exited", "core.engine.err.exited"), nil, true, false)
					return
				}
			}
			if probeInFlight {
				continue
			}
			var starting, local, vlm, activeRuns bool
			var fam, ep string
			s.withLock(func() {
				starting, local, fam, ep, vlm = e.state.State == "starting", e.state.Local, e.family, e.state.Endpoint, e.usesMLXVLM()
				activeRuns = !starting && s.runsActiveLocked()
			})
			switch {
			case !starting:
				if runningSince.IsZero() {
					runningSince = time.Now()
				}
				applyRunning(activeRuns)
				s.maybeSampleRuntimeMemory(e, &lastMemSample, false)
			case !e.adopted:
				launchProbe(local, fam, vlm)
			case ep == "":
				s.maybeSampleRuntimeMemory(e, &lastMemSample, false)
			case handleProbe(supervisor.ProbeHealth(context.Background(), health, supervisor.HealthProbeOptions{Endpoint: ep, Family: fam, AllowModelsFallback: local, RequireMLXVLM: vlm})):
				return
			}
		}
	}
}

type StandaloneStartRequest struct {
	PresetName   string                    `json:"preset_name,omitempty"`
	Model        string                    `json:"model"`
	Engine       string                    `json:"engine"`
	ContextSize  int64                     `json:"context_size"`
	Port         int                       `json:"port,omitempty"`
	LANAccess    bool                      `json:"lan_access,omitempty"`
	GPULayers    *int                      `json:"gpu_layers,omitempty"`
	Threads      *int                      `json:"threads,omitempty"`
	ExtraArgs    []string                  `json:"extra_args,omitempty"`
	Formal       bool                      `json:"formal,omitempty"`
	StrataTuning *tuning.StrataTuneOverlay `json:"strata_tuning,omitempty"`
	AutoTune     *tuning.AutoTuneOverlay   `json:"-"`
}

func buildServicePreset(req StandaloneStartRequest, model, engName, family string, extraArgs []string) ServicePreset {
	caps, _ := engine.CapabilitiesOf(family)
	return ServicePreset{
		PresetName: strings.TrimSpace(req.PresetName), Model: model, Engine: engName, Port: req.Port,
		LANAccess: req.LANAccess, ContextSize: req.ContextSize, GPULayers: cloneValPtr(req.GPULayers),
		Threads: cloneValPtr(req.Threads), ExtraArgs: slices.Clone(extraArgs),
		Formal: req.Formal && caps.SupportsFormalMode, StrataTuning: cloneStrataTuneOverlay(req.StrataTuning),
		LastStartedAt: now(),
	}
}
func sanitizeSlugPart(raw string, limit int) string {
	var b strings.Builder
	prevDash := false
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= limit {
			break
		}
	}
	return cmp.Or(strings.Trim(b.String(), "-"), "item")
}
func defaultServedModelForFamily(family, modelPath string, args []string) string {
	if served := extractServedModelFromArgs(args); served != "" {
		return served
	}
	switch strings.TrimSpace(family) {
	case "mlx-lm":
		return pickStr(engines.MLXArgsUseVLMServer(args), strings.TrimSpace(modelPath), "default_model")
	case "omlx":
		dir := ""
		scanArgFlags(args, func(k, v string, ok bool) {
			if ok && k == "--model-dir" {
				dir = cmp.Or(strings.TrimSpace(v), dir)
			}
		})
		baseOf := func(raw string) string {
			b := filepath.Base(strings.TrimRight(strings.TrimSpace(raw), "/\\"))
			return pickStr(slices.Contains([]string{"", ".", "..", "/", `\`, string(filepath.Separator)}, b), "", b)
		}
		return cmp.Or(baseOf(dir), baseOf(modelPath))
	case "splash":
		modelID := ""
		scanArgFlags(args, func(k, v string, ok bool) {
			if ok && k == "--model" {
				modelID = cmp.Or(strings.TrimSpace(v), modelID)
			}
		})
		return modelID
	}
	return ""
}
func (s *Service) StartStandalone(ctx context.Context, req StandaloneStartRequest) (EngineState, *ApiError) {
	st, _, err := s.startStandalone(ctx, req, "")
	return st, err
}

func (s *Service) startStandalone(ctx context.Context, req StandaloneStartRequest, sweepID string) (EngineState, Startup, *ApiError) {
	req.Model, req.Engine = strings.TrimSpace(req.Model), strings.TrimSpace(req.Engine)
	if err := cmp.Or(validateStandaloneStartRequest(req), pick(ctx.Err() != nil, Err("cancelled"), (*ApiError)(nil))); err != nil {
		return EngineState{}, Startup{}, err
	}
	slugSeed := fmt.Sprintf("%s\x00%s\x00%d", req.Model, req.Engine, req.ContextSize)
	if req.StrataTuning != nil && !req.StrataTuning.IsEmpty() {
		if rawTune, err := json.Marshal(req.StrataTuning); err == nil {
			slugSeed += "\x00" + string(rawTune)
		}
	}
	sum := sha256.Sum256([]byte(slugSeed))
	slug, serviceID := fmt.Sprintf("%s-%s-%d-%s", sanitizeSlugPart(req.Model, 32), sanitizeSlugPart(req.Engine, 24), req.ContextSize, hex.EncodeToString(sum[:4])), ServiceIDFor(req.Model, req.Engine)
	s.settingsMu.Lock()
	w, reg := workspaceRoot(s.userSettings()), s.registry()
	mod, okM := findRegistryEntry(reg.models, req.Model)
	eng, okE := findRegistryEntry(reg.engines, req.Engine)
	var preErr *ApiError
	switch {
	case ctx.Err() != nil:
		preErr = Err("cancelled")
	case w == nil:
		preErr = Conflict("settings_incomplete")
	case !okM || !okE:
		preErr = Err("not_found")
	case !mod.model.Available:
		preErr = Err("model_unavailable")
	}
	if preErr != nil {
		s.settingsMu.Unlock()
		return EngineState{}, Startup{}, preErr
	}
	s.RefreshHostMemorySnapshot()
	s.mu.Lock()
	var earlySt EngineState
	var earlyErr *ApiError
	var budget ServiceMemoryBudget
	var occupied map[int]bool
	var ws string
	_, preparing := s.preparingServices[serviceID]
	switch {
	case s.closing:
		earlyErr = Err("service_closing")
	case s.deletingAssets > 0:
		earlyErr = workspaceBusyError()
	case s.localSweepBlocksLocked(sweepID):
		earlyErr = Conflict("sweep_active")
	case s.runsActiveLocked():
		earlyErr = Err("run_active")
	case s.primaryOrphanLocked() != nil:
		earlySt, earlyErr = clone(s.primaryOrphanLocked().state), Err("engine_orphaned")
	case s.orphanedServices[serviceID] != nil:
		earlySt, earlyErr = clone(s.orphanedServices[serviceID].state), Err("engine_orphaned")
	case s.services[serviceID] != nil && isActiveServiceState(s.services[serviceID].state.State):
		earlySt = clone(s.services[serviceID].state)
		earlyCaps, _ := engine.CapabilitiesOf(earlySt.Family)
		formalOK := !earlyCaps.SupportsFormalMode || len(earlySt.Command) <= 1 || preparation.IsFormalMLXStartupArgs(earlySt.Command[1:]) == req.Formal
		if !(formalOK && earlySt.Candidate == slug && earlySt.LANAccess == req.LANAccess && (req.Port == 0 || req.Port == cmp.Or(earlySt.Port, portFromEndpoint(earlySt.Endpoint)))) {
			earlyErr = Err("engine_candidate_mismatch")
		}
	case preparing:
		earlyErr = Err("engine_candidate_mismatch")
	default:
		if budget = s.checkServiceMemoryBudgetWithArgsLocked(req.Model, req.Engine, req.ContextSize, req.GPULayers, req.ExtraArgs, reg); budget.Known && !budget.Enough {
			earlyErr = &ApiError{
				Code: "insufficient_memory", Message: l10n.TRf("core.engine.err.insufficient_memory", "required", fmt.Sprintf("%.1f", budget.EstimatedGB), "remaining", fmt.Sprintf("%.1f", budget.RemainingGB)),
				Details: map[string]any{"required_gb": budget.EstimatedGB, "remaining_gb": budget.RemainingGB, "available_gb": budget.AvailableGB, "used_gb": budget.UsedGB},
			}
		} else {
			mapPut(&s.preparingServices, serviceID, preparingService{budget.EstimatedGB, cloneValPtr(req.GPULayers)})
			ws, occupied = *w, s.occupiedPortsLocked()
		}
	}
	s.mu.Unlock()
	s.settingsMu.Unlock()
	if ws == "" {
		return earlySt, Startup{}, earlyErr
	}
	defer s.withLock(func() { delete(s.preparingServices, serviceID) })
	bindHost := pickStr(req.LANAccess, "0.0.0.0", "127.0.0.1")
	if req.Port > 0 && (occupied[req.Port] || checkBindPortAvailable(bindHost, req.Port) != nil) {
		return EngineState{}, Startup{}, portInUseError(req.Port)
	}
	for _, p := range []string{filepath.Join(ws, "serve"), filepath.Join(ws, "serve", slug)} {
		if _, err := statCleanDir(p); err != nil {
			return EngineState{}, Startup{}, Err("invalid_input")
		}
	}
	serveDir, err := Resolve(ws, filepath.Join("serve", slug))
	if err != nil || ctx.Err() != nil {
		return EngineState{}, Startup{}, Err(pickStr(err != nil, "invalid_input", "cancelled"))
	}
	reservedPort, portErr := s.reserveStandalonePort(bindHost, req.Port)
	if portErr != nil {
		return EngineState{}, Startup{}, portErr
	}
	defer func() {
		if reservedPort > 0 {
			s.releaseReservedPort(reservedPort)
		}
	}()
	opts := preparation.ServePrepareOptions{ModelPath: mod.path, ContextSize: int(req.ContextSize), Port: &reservedPort, OutDir: serveDir, Formal: req.Formal, SkipWritePlan: true, InstallationPath: eng.installation, StrataTune: cloneStrataTuneOverlay(req.StrataTuning)}
	if strings.EqualFold(eng.family, "splash") || strings.EqualFold(eng.engine.Family, "splash") {
		opts.PreflightExtraArgs = slices.Clone(req.ExtraArgs)
	}
	if eng.installation == "" {
		if runtime.GOOS == "windows" {
			if eng.receipt == "" {
				return EngineState{}, Startup{}, Err("runtime_receipt_missing")
			}
			opts.RuntimeReceiptPath = eng.receipt
		} else {
			opts.EnginePath = eng.path
		}
	}
	plan, prepErr := runTrackedExec(s, ctx, func(c context.Context) (preparation.ServePlan, error) { return prepareServePlan(c, opts) })
	switch {
	case prepErr != nil:
		return EngineState{}, Startup{}, pick(isPreparationCancelled(ctx, prepErr), Err("cancelled"), servePrepareErrorToAPI(ctx, prepErr))
	case len(plan.Argv) == 0 || plan.Validate() != nil:
		return EngineState{}, Startup{}, Err("cli_error")
	case ctx.Err() != nil:
		return EngineState{}, Startup{}, Err("cancelled")
	}
	args := slices.Clone(plan.Argv[1:])
	st := Startup{
		Kind: "direct_process", Path: plan.Argv[0], Args: args, Family: plan.Family, Adapter: plan.Adapter,
		Local: plan.Local, WorkingDirectory: plan.WorkingDirectory, Environment: plan.Environment,
		Endpoint: plan.Endpoint, ModelPath: plan.ModelPath, ModelKind: plan.ModelKind,
		ServedModel: defaultServedModelForFamily(plan.Family, plan.ModelPath, args), ContextSize: plan.ContextSize,
		WebUIDisabled: slices.ContainsFunc(args, func(a string) bool { return a == "--no-webui" || strings.HasPrefix(a, "--no-webui=") }),
	}
	reqApply := req
	if stCaps, _ := engine.CapabilitiesOf(st.Family); req.Formal && stCaps.SupportsFormalMode {
		cleaned, _ := SanitizeExtraArgs(req.ExtraArgs)
		formalExtra, fErr := preparation.PrepareFormalMLXExtraArgs(cleaned)
		if fErr != nil {
			return EngineState{}, Startup{}, servePrepareErrorToAPI(context.Background(), fErr)
		}
		reqApply.ExtraArgs = formalExtra
	}
	st, lanErr := applyLANAccess(applyStandaloneArgs(st, reqApply), serveDir, req.LANAccess)
	if lanErr != nil {
		return EngineState{}, Startup{}, lanErr
	}
	st.ServiceID, st.SweepID, st.EstimatedMemoryGB = serviceID, strings.TrimSpace(sweepID), budget.EstimatedGB
	s.releaseDBMemoryForModel(ctx)
	state, startErr := s.startManagedServiceLocked(st, slug, serviceID, reservedPort, ws)
	if startErr != nil {
		return state, Startup{}, startErr
	}
	s.withLock(func() {
		delete(s.reservedPorts, reservedPort)
		s.clearExitNoticesForServiceLocked(serviceID, req.Model, req.Engine)
	})
	if state.Port != reservedPort {
		releaseProcessPort(reservedPort)
	}
	reservedPort = 0
	if sweepID == "" && st.Path != "" {
		_ = s.SaveServicePreset(buildServicePreset(req, req.Model, req.Engine, st.Family, st.ExtraArgs))
	}
	return state, st, nil
}

type localOwnerBridge struct {
	mu                   sync.Mutex
	socketPath, clientID string
	client               *localnode.Client
	closed, hasObserved  bool
	lastPID, lastTicks   int64
	lastRevision         uint64
}

func connectLocalOwner(ctx context.Context, cfg *localnode.DialConfig) (*localOwnerBridge, error) {
	if cfg == nil {
		return nil, nil
	}
	client, err := localnode.EnsureDaemon(ctx, *cfg)
	if err != nil {
		return nil, err
	}
	kind := cmp.Or(strings.TrimSpace(cfg.ClientKind), localnode.ClientKindStudio)
	cid := cmp.Or(strings.TrimSpace(cfg.ClientID), pickStr(kind == localnode.ClientKindCLI, "cli-", "studio-")+uuid())
	if _, err := client.RegisterClient(ctx, cid, kind); err != nil {
		_ = client.Close()
		return nil, err
	}
	return &localOwnerBridge{socketPath: localnode.ResolveSocketPath(cfg.StateDir, cfg.SocketPath), clientID: cid, client: client}, nil
}
func (b *localOwnerBridge) withReadClient(ctx context.Context, fn func(*localnode.Client) error) *ApiError {
	if b == nil {
		return apiErrorWithDetail("not_found", "local node owner is not configured")
	}
	if ctx != nil && ctx.Err() != nil {
		return Err("cancelled")
	}
	closed, sock := withMu(&b.mu, func() bool { return b.closed }), withMu(&b.mu, func() string { return b.socketPath })
	if closed || sock == "" {
		return pick(closed, Err("service_closing"), apiErrorWithDetail("not_found", "local node owner socket is not configured"))
	}
	rc, err := localnode.Dial(ctx, sock)
	if err != nil {
		return localOwnerRPCError(err)
	}
	defer func() { _ = rc.Close() }()
	return localOwnerRPCError(fn(rc))
}
func (b *localOwnerBridge) syncBusIfChanged(ctx context.Context, bus *EventBus) error {
	if b == nil {
		return nil
	}
	var ping localnode.PingResult
	if err := b.withReadClient(ctx, func(rc *localnode.Client) (e error) { ping, e = rc.Ping(ctx); return e }); err != nil {
		return err
	}
	if withMu(&b.mu, func() bool {
		changed := !b.hasObserved || b.lastPID != ping.PID || b.lastTicks != ping.StartTicks || ping.Revision > b.lastRevision
		if changed {
			b.hasObserved, b.lastPID, b.lastTicks, b.lastRevision = true, ping.PID, ping.StartTicks, ping.Revision
		}
		return changed
	}) && bus != nil {
		_ = bus.Publish("services.state", map[string]any{"source": "local_owner", "daemon_pid": ping.PID, "revision": ping.Revision})
	}
	return nil
}
func (b *localOwnerBridge) disconnect(ctx context.Context, stopOwned bool) error {
	if b == nil {
		return nil
	}
	var client *localnode.Client
	var cid string
	b.mu.Lock()
	if !b.closed {
		b.closed, client, cid, b.client = true, b.client, b.clientID, nil
	}
	b.mu.Unlock()
	if client == nil {
		return nil
	}
	defer func() { _ = client.Close() }()
	if ctx == nil || ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	if res, err := client.ClientDisconnect(ctx, cid, stopOwned); err != nil {
		return fmt.Errorf("local owner disconnect: %w", err)
	} else if len(res.FailedServices) > 0 {
		return fmt.Errorf("local owner disconnect failed to stop %d service(s): %v", len(res.FailedServices), res.FailedServices)
	}
	return nil
}
func (s *Service) HasLocalOwner() bool { return s != nil && s.localOwner != nil }
func (s *Service) guardLocalOwnerStop() *ApiError {
	return withMu(&s.mu, func() *ApiError {
		return cmp.Or(s.sweepBlocksLocked(""), pick(s.runsActiveLocked(), Err("run_active"), (*ApiError)(nil)))
	})
}
func (s *Service) StopLocalOwnedService(ctx context.Context, serviceID string) (localnode.ServiceRecord, *ApiError) {
	id := strings.TrimSpace(serviceID)
	switch {
	case id == "":
		return localnode.ServiceRecord{}, Err("invalid_request")
	case s == nil || s.localOwner == nil:
		return localnode.ServiceRecord{}, apiErrorWithDetail("not_found", "local node owner is not configured")
	case ctx != nil && ctx.Err() != nil:
		return localnode.ServiceRecord{}, Err("cancelled")
	}
	if err := s.guardLocalOwnerStop(); err != nil {
		return localnode.ServiceRecord{}, err
	}
	client := withMu(&s.localOwner.mu, func() *localnode.Client {
		return pick(s.localOwner.closed, (*localnode.Client)(nil), s.localOwner.client)
	})
	if client == nil {
		return localnode.ServiceRecord{}, Err("service_closing")
	}
	rec, err := client.StopService(ctx, id)
	if err != nil {
		return rec, localOwnerRPCError(err)
	}
	if s.Bus != nil {
		svcs := s.ManagedServices()
		if owned, e := client.ListServices(ctx); e == nil {
			svcs = mergeLocalOwnedServices(svcs, owned)
		}
		s.pub("services.state", map[string]any{"services": svcs})
	}
	return rec, nil
}
func (s *Service) StopAllLocalOwnedServices(ctx context.Context) *ApiError {
	if err := s.guardLocalOwnerStop(); err != nil {
		return err
	}
	var svcs []localnode.ServiceRecord
	if err := s.localOwner.withReadClient(ctx, func(rc *localnode.Client) (e error) { svcs, e = rc.ListServices(ctx); return e }); err != nil {
		return err
	}
	for _, r := range svcs {
		if r.State == localnode.ServiceStateRunning || r.State == localnode.ServiceStateStarting {
			if _, err := s.StopLocalOwnedService(ctx, r.ServiceID); err != nil {
				return err
			}
		}
	}
	return nil
}
func (s *Service) mergeLocalOwnerIntoSlice(slice *NodeRuntimeSlice) error {
	var svcs []localnode.ServiceRecord
	var jobs []localnode.JobRecord
	if err := s.localOwner.withReadClient(s.ctx, func(rc *localnode.Client) (e error) {
		if svcs, e = rc.ListServices(s.ctx); e == nil {
			jobs, e = rc.ListJobs(s.ctx)
		}
		return e
	}); err != nil {
		return err
	}
	slice.Services = mergeLocalOwnedServices(slice.Services, svcs)
	if len(jobs) == 0 {
		return nil
	}
	owned, out := make(map[string]bool, len(jobs)), make([]RunTask, 0, len(jobs)+len(slice.Tasks))
	for _, j := range jobs {
		t := RunTask{TaskId: j.JobID, Kind: "run", State: j.State, Queued: j.State == localnode.JobStateQueued, CreatedAt: j.CreatedAt}
		if j.UpdatedAt != "" && (j.State == localnode.JobStateCompleted || j.State == localnode.JobStateCancelled) {
			t.FinishedAt = ptr(j.UpdatedAt)
		}
		owned[t.TaskId], out = true, append(out, t)
	}
	for _, t := range slice.Tasks {
		if !owned[t.TaskId] {
			out = append(out, t)
		}
	}
	slice.Tasks = out
	return nil
}
func mergeLocalOwnedServices(existing []EngineState, owned []localnode.ServiceRecord) []EngineState {
	if len(owned) == 0 {
		return existing
	}
	byID, seen, out := make(map[string]EngineState, len(existing)), make(map[string]bool, len(owned)), make([]EngineState, 0, len(owned)+len(existing))
	for _, svc := range existing {
		if svc.ServiceID != "" {
			byID[svc.ServiceID] = svc
		}
	}
	for _, r := range owned {
		if r.State != localnode.ServiceStateRunning && r.State != localnode.ServiceStateStarting {
			continue
		}
		seen[r.ServiceID] = true
		p := EngineState{ServiceID: r.ServiceID, StartTicks: r.StartTicks, Local: true, Adopted: r.Adopted, Origin: EngineOriginStandalone, Executable: r.Cmd, Command: pick(r.Cmd != "", append([]string{r.Cmd}, r.Args...), nil), StartedAt: r.CreatedAt, State: r.State, Pid: r.PID}
		if prev, ok := byID[r.ServiceID]; ok {
			p.Endpoint, p.Port, p.Model, p.ServedModel = cmp.Or(p.Endpoint, prev.Endpoint), cmp.Or(p.Port, prev.Port), cmp.Or(p.Model, prev.Model), cmp.Or(p.ServedModel, prev.ServedModel)
		}
		out = append(out, p)
	}
	for _, svc := range existing {
		if !seen[svc.ServiceID] {
			out = append(out, svc)
		}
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
	for _, code := range []string{localnode.ErrIdentityUnverified.Error(), localnode.ErrCredentialArgumentForbidden.Error()} {
		if strings.Contains(msg, code) {
			return apiErrorWithDetail(code, msg)
		}
	}
	for _, reason := range []string{localnode.ErrServiceAlreadyRunning.Error(), localnode.ErrServiceStarting.Error(), localnode.ErrServiceNotRunning.Error(), localnode.ErrJobAlreadyExists.Error(), localnode.ErrClientIDInUse.Error()} {
		if strings.Contains(msg, reason) {
			return Conflict(reason)
		}
	}
	if strings.Contains(msg, localnode.ErrServiceNotFound.Error()) || strings.Contains(msg, localnode.ErrJobNotFound.Error()) {
		return apiErrorWithDetail("not_found", msg)
	}
	return apiErrorWithDetail("internal_error", msg)
}
