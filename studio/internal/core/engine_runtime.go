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
	"inferyard/internal/engines"
	"inferyard/internal/preparation"
	"inferyard/internal/store"
	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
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

// --- Engine Origins, State & Core Lifecycle ---

const (
	EngineOriginBenchmark      = "benchmark"
	EngineOriginContextSpeed   = "context_speed"
	EngineOriginStandalone     = "standalone"
	defaultGracefulStopTimeout = 4 * time.Second
	maxKillStopTimeout         = 2 * time.Second
	treeStopPollInterval       = 10 * time.Millisecond
	maxEngineLogTailBytes      = 64 * 1024
	defaultEngineLogTailLines  = 20
	engineInitialProbeInterval = 50 * time.Millisecond
	engineMinStartProbeTick    = 25 * time.Millisecond
	engineStartupTreeWarmup    = 3 * time.Second
	engineActiveTreeInterval   = 500 * time.Millisecond
	engineIdleTreeInterval     = 4 * time.Second
)

func validEngineOrigin(o string) bool {
	return o == EngineOriginBenchmark || o == EngineOriginContextSpeed || o == EngineOriginStandalone
}
func normalizeEngineOrigin(o string) string {
	return pickStr(validEngineOrigin(o), o, EngineOriginBenchmark)
}

type EngineState struct {
	ServiceID         string    `json:"service_id,omitempty"`
	SweepID           string    `json:"sweep_id,omitempty"`
	StartTicks        int64     `json:"start_ticks"`
	Local             bool      `json:"local"`
	Adopted           bool      `json:"adopted,omitempty"`
	Origin            string    `json:"origin,omitempty"`
	Family            string    `json:"family,omitempty"`
	Adapter           string    `json:"adapter,omitempty"`
	Executable        string    `json:"executable,omitempty"`
	EngineName        string    `json:"engine_name,omitempty"`
	Model             string    `json:"model,omitempty"`
	ModelName         string    `json:"model_name,omitempty"`
	PresetName        string    `json:"preset_name,omitempty"`
	ModelKind         string    `json:"model_kind,omitempty"`
	ServedModel       string    `json:"served_model,omitempty"`
	Port              int       `json:"port,omitempty"`
	RequestedPort     int       `json:"requested_port,omitempty"`
	LANAccess         bool      `json:"lan_access,omitempty"`
	EstimatedMemoryGB float64   `json:"estimated_memory_gb,omitempty"`
	RuntimeMemoryGB   *float64  `json:"runtime_memory_gb,omitempty"`
	ContextSize       int64     `json:"context_size,omitempty"`
	GPULayers         *int      `json:"gpu_layers,omitempty"`
	Threads           *int      `json:"threads,omitempty"`
	ExtraArgs         []string  `json:"extra_args,omitempty"`
	Command           []string  `json:"command,omitempty"`
	StartedAt         string    `json:"started_at,omitempty"`
	WebUIDisabled     bool      `json:"webui_disabled,omitempty"`
	State             string    `json:"state"`
	Pid               int64     `json:"pid"`
	Endpoint          string    `json:"endpoint"`
	LogPath           string    `json:"log_path"`
	Candidate         string    `json:"candidate"`
	Error             *ApiError `json:"error,omitempty"`
}

type engineEntry struct {
	ownerRef    engineOwnerRef
	owner       engineOwner
	pidSnapshot []int
	family      string
	processPort int
	wasHealthy  bool
	adopted     bool
	cmd         *exec.Cmd
	logFile     *os.File
	state       EngineState
	stop        chan struct{}
	detach      chan struct{}
	done        chan struct{}
}

func (s *Service) Engine() EngineState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.orphan != nil {
		return clone(s.orphan.state)
	}
	if primary := s.primaryEngineLocked(); primary != nil {
		return clone(primary.state)
	}
	return s.primaryManagedServiceLocked()
}

func (s *Service) StartEngine(candidate string) (EngineState, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	s.mu.Lock()
	closing, deleting := s.closing, s.deletingAssets > 0
	s.mu.Unlock()
	if closing {
		return EngineState{}, Err("service_closing")
	}
	if deleting {
		return EngineState{}, workspaceBusyError()
	}
	startup, e := s.Startup(candidate)
	if e != nil {
		return EngineState{}, e
	}
	return s.startFromStartupUnderSettingsLock(startup, EngineOriginBenchmark, candidate)
}

func (s *Service) startFromStartup(startup Startup, origin, ref string) (EngineState, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	return s.startFromStartupUnderSettingsLock(startup, origin, ref)
}

func (s *Service) startFromStartupUnderSettingsLock(startup Startup, origin, ref string) (EngineState, *ApiError) {
	s.releaseDBMemoryForModel(s.ctx)
	state, cleanup, failure := s.startFromStartupLocked(startup, origin, ref)
	if cleanup != nil {
		s.settingsMu.Unlock()
		cleanup()
		s.settingsMu.Lock()
	}
	return state, failure
}

func (s *Service) checkStartGuardsLocked(engineName, enginePath string, checkSweep bool) *ApiError {
	if s.closing {
		return Err("service_closing")
	}
	if checkSweep {
		if apiErr := s.sweepBlocksLocked(""); apiErr != nil {
			return apiErr
		}
	}
	if s.deletingAssets > 0 {
		return workspaceBusyError()
	}
	if cleanExe := filepath.Clean(strings.TrimSpace(enginePath)); (engineName != "" || enginePath != "") && slices.ContainsFunc(s.downloads, func(d *downloadEntry) bool {
		return d != nil && d.Task.Kind == "engine_update" && d.Task.State == "downloading" &&
			((engineName != "" && d.Task.OutName == engineName) || (cleanExe != "" && d.Task.OutDir != "" && pathWithinRel(filepath.Clean(d.Task.OutDir), cleanExe)))
	}) {
		return engineUpdatingError()
	}
	return nil
}

func (s *Service) cleanupEngineLaunch(entry *engineEntry, removeOwner bool) {
	if entry == nil {
		return
	}
	var orphanErr *ApiError
	if entry.state.Local {
		if cleanupErr := s.terminateOwnedTree(&entry.owner, engineOwnerRef{}); cleanupErr != nil {
			_ = s.writeEngineOwnerRef(entry.ownerRef, entry.owner)
			orphanErr = cleanupErr
		}
	}
	if entry.cmd != nil && entry.cmd.Process != nil {
		_ = entry.cmd.Process.Kill()
		_ = entry.cmd.Wait()
	}
	if entry.logFile != nil {
		_ = entry.logFile.Close()
	}
	if removeOwner && orphanErr == nil && !entry.ownerRef.empty() {
		_ = s.removeEngineOwnerRef(entry.ownerRef, entry.owner)
	}
	if orphanErr != nil {
		s.mu.Lock()
		s.recordOrphanFromEntryLocked(entry, orphanErr)
		s.mu.Unlock()
	}
}

func (s *Service) launchEngineProcess(workspace string, startup Startup, origin, ref, serviceID, bindHost string, port, ownedProcessPort int, ownerRef engineOwnerRef, logName string, portErr *ApiError) (*engineEntry, func(), *ApiError) {
	addr := net.JoinHostPort(bindHost, strconv.Itoa(port))
	listen, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, portErr
	}
	_ = listen.Close()
	logDir := filepath.Join(workspace, "logs")
	if os.MkdirAll(logDir, 0o700) != nil {
		return nil, nil, Err("internal_error")
	}
	logPath := filepath.Join(logDir, logName)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, Err("internal_error")
	}
	cmd := exec.Command(startup.Path, startup.Args...)
	if configureEngineProcess(cmd, startup) != nil {
		_ = logFile.Close()
		return nil, nil, Err("engine_process_isolation_failed")
	}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		apiErr := &ApiError{Code: "engine_start_failed", Message: l10n.TR("core.engine.err.start_failed")}
		if detail := sanitizeErrorDetail(err.Error()); detail != "" {
			apiErr.Details = map[string]any{"detail": detail}
		}
		return nil, nil, apiErr
	}
	var executable string
	var command []string
	if startup.Path != "" {
		executable = filepath.Base(startup.Path)
		command = preparation.DisplayCommand(append([]string{startup.Path}, startup.Args...))
	}
	entry := &engineEntry{
		family: startup.Family, processPort: ownedProcessPort, cmd: cmd, logFile: logFile,
		stop: make(chan struct{}), detach: make(chan struct{}), done: make(chan struct{}),
		state: EngineState{
			ServiceID: serviceID, SweepID: startup.SweepID, State: "starting", Local: startup.Local, Origin: origin,
			Family: startup.Family, Adapter: startup.Adapter, Executable: executable,
			EngineName: startup.EngineName, Model: startup.ModelPath, ModelName: startup.ModelName,
			PresetName: startup.PresetName, ModelKind: startup.ModelKind, ServedModel: startup.ServedModel,
			Port: port, RequestedPort: startup.RequestedPort, LANAccess: startup.LANAccess,
			EstimatedMemoryGB: startup.EstimatedMemoryGB, ContextSize: startup.ContextSize,
			GPULayers: cloneValPtr(startup.GPULayers), Threads: cloneValPtr(startup.Threads),
			ExtraArgs: append([]string(nil), startup.ExtraArgs...), Command: command, StartedAt: now(),
			WebUIDisabled: startup.WebUIDisabled, Pid: int64(cmd.Process.Pid),
			Endpoint: "http://" + addr, LogPath: logPath, Candidate: ref,
		},
	}
	if failure := s.persistEngineOwner(entry, ownerRef); failure != nil {
		return nil, func() { s.cleanupEngineLaunch(entry, false) }, failure
	}
	return entry, nil, nil
}

func (s *Service) startFromStartupLocked(startup Startup, origin, ref string) (EngineState, func(), *ApiError) {
	origin = normalizeEngineOrigin(origin)
	baseRef := filepath.Base(ref)
	if ref == "" || baseRef == "." || baseRef == ".." || baseRef == string(filepath.Separator) || (origin == EngineOriginStandalone && ref != baseRef) {
		return EngineState{}, nil, Err("invalid_input")
	}
	s.mu.Lock()
	preErr := s.checkStartGuardsLocked("", "", true)
	s.mu.Unlock()
	if preErr != nil {
		return EngineState{}, nil, preErr
	}
	host, port, e := validateStartup(startup)
	if e != nil {
		return EngineState{}, nil, e
	}
	w := workspaceRoot(s.userSettings())
	if w == nil {
		return EngineState{}, nil, Conflict("settings_incomplete")
	}
	s.detectEngineOwner()
	orphanErr := &ApiError{Code: "engine_orphaned", Message: l10n.TR("core.engine.err.handle_orphan_first")}
	checkExisting := func() (EngineState, *ApiError, bool) {
		if s.orphan != nil {
			return clone(s.orphan.state), orphanErr, true
		}
		if primary := s.primaryEngineLocked(); primary != nil && isActiveServiceState(primary.state.State) {
			if primary.state.Candidate != ref || normalizeEngineOrigin(primary.state.Origin) != origin {
				return clone(primary.state), Err("engine_candidate_mismatch"), true
			}
			return clone(primary.state), nil, true
		}
		return EngineState{}, nil, false
	}

	s.mu.Lock()
	if apiErr := s.checkStartGuardsLocked(startup.EngineName, startup.Path, true); apiErr != nil {
		s.mu.Unlock()
		return EngineState{}, nil, apiErr
	}
	if st, err, hit := checkExisting(); hit {
		s.mu.Unlock()
		return st, nil, err
	}
	portErr := &ApiError{Code: "engine_port_in_use", Message: l10n.TR("core.engine.err.port_in_use")}
	if s.startingEngineDone != nil {
		s.mu.Unlock()
		return EngineState{}, nil, Err("engine_candidate_mismatch")
	}
	if s.reservedPorts[port] || !claimProcessPort(port) {
		s.mu.Unlock()
		return EngineState{}, nil, portErr
	}
	launchDone := make(chan struct{})
	s.startingEngineDone = launchDone
	s.reservedPorts[port] = true
	s.postSetupWG.Add(1)
	s.mu.Unlock()

	clearLaunchDone := func() {
		s.mu.Lock()
		if s.startingEngineDone == launchDone {
			s.startingEngineDone = nil
		}
		s.mu.Unlock()
		close(launchDone)
	}
	abortCleanup := func(fn func()) func() {
		return func() {
			defer s.postSetupWG.Done()
			defer clearLaunchDone()
			fn()
			releaseProcessPort(port)
		}
	}

	logName := fmt.Sprintf("engine-%d.log", time.Now().UnixNano())
	entry, launchCleanup, failure := s.launchEngineProcess(*w, startup, origin, ref, "", host, port, port, primaryOwnerRef(*w), logName, portErr)

	s.mu.Lock()
	delete(s.reservedPorts, port)
	if failure != nil {
		s.mu.Unlock()
		if launchCleanup == nil {
			releaseProcessPort(port)
			clearLaunchDone()
			s.postSetupWG.Done()
			return EngineState{}, nil, failure
		}
		return EngineState{}, abortCleanup(launchCleanup), failure
	}
	if guardErr := s.checkStartGuardsLocked(startup.EngineName, startup.Path, true); guardErr != nil {
		s.mu.Unlock()
		return EngineState{}, abortCleanup(func() { s.cleanupEngineLaunch(entry, true) }), guardErr
	}
	if st, err, hit := checkExisting(); hit {
		s.mu.Unlock()
		return st, abortCleanup(func() { s.cleanupEngineLaunch(entry, true) }), err
	}
	s.setPrimaryEngineLocked(entry)
	s.publishEngineLocked(entry)
	state := clone(entry.state)
	if s.startingEngineDone == launchDone {
		s.startingEngineDone = nil
	}
	s.mu.Unlock()
	close(launchDone)
	s.postSetupWG.Done()
	go s.monitorEngine(entry, entry.state.Endpoint)
	return state, nil, nil
}

func (s *Service) stopEngineLocked(e *engineEntry) {
	if e.state.State != "starting" && e.state.State != "running" {
		return
	}
	e.state.State = "stopping"
	close(e.stop)
	s.publishEngineLocked(e)
}

func (s *Service) publishEngineLocked(e *engineEntry) {
	s.Bus.Publish("engine.state", map[string]any{"engine": clone(e.state)})
	if e.state.ServiceID != "" || normalizeEngineOrigin(e.state.Origin) == EngineOriginStandalone {
		s.publishServicesStateLocked()
	}
}

func (s *Service) terminateEngine(e *engineEntry, waitCh <-chan error) *ApiError {
	s.mu.Lock()
	family, canUnload, endpoint := e.family, supervisor.SupportsGracefulUnload(e.family) && e.wasHealthy && e.state.Endpoint != "", e.state.Endpoint
	s.mu.Unlock()
	if canUnload {
		_ = unloadEngineService(family, endpoint)
	}
	if e.state.Local {
		reaped, apiErr := s.terminateOwnedTreeWithWait(&e.owner, e.ownerRef, true, waitCh)
		if apiErr == nil && !reaped && waitCh != nil {
			<-waitCh
		}
		return apiErr
	}
	if runtime.GOOS == "windows" {
		_ = e.cmd.Process.Kill()
	} else {
		_ = e.cmd.Process.Signal(syscall.SIGTERM)
	}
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

func (s *Service) stopEngineForHandoff(ctx context.Context) *ApiError {
	s.mu.Lock()
	if apiErr := s.sweepBlocksLocked(""); apiErr != nil {
		s.mu.Unlock()
		return apiErr
	}
	if s.orphan != nil {
		s.mu.Unlock()
		return Err("engine_orphaned")
	}
	for _, run := range s.runs {
		if run.commandActive {
			s.mu.Unlock()
			return Err("run_active")
		}
	}
	entry := s.primaryEngineLocked()
	if entry == nil {
		s.mu.Unlock()
		return nil
	}
	s.stopEngineLocked(entry)
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return Err("cancelled")
	case <-entry.done:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.orphan != nil {
		return Err("engine_orphaned")
	}
	if entry.state.State != "stopped" && entry.state.State != "failed" {
		return Err("engine_stop_failed")
	}
	return nil
}

// --- Coordinated Engine Stopping ---

func stopContextError(ctx context.Context) *ApiError {
	if ctx == nil || ctx.Err() == nil {
		return nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return Err("engine_stop_failed")
	}
	return Err("cancelled")
}

type stopEntriesSpec struct {
	sweepID             string
	selectLocked        func() ([]*engineEntry, *ApiError)
	pendingLaunchLocked func() <-chan struct{}
	hasOrphanLocked     func([]*engineEntry) bool
	repeat              bool
}

func (s *Service) stopEntriesAndWait(ctx context.Context, spec stopEntriesSpec) *ApiError {
	for {
		if apiErr := stopContextError(ctx); apiErr != nil {
			return apiErr
		}
		s.mu.Lock()
		if apiErr := stopContextError(ctx); apiErr != nil {
			s.mu.Unlock()
			return apiErr
		}
		if apiErr := s.sweepBlocksLocked(spec.sweepID); apiErr != nil {
			s.mu.Unlock()
			return apiErr
		}
		targets, apiErr := spec.selectLocked()
		if apiErr != nil {
			s.mu.Unlock()
			return apiErr
		}
		if len(targets) == 0 {
			var waitLaunch <-chan struct{}
			if spec.pendingLaunchLocked != nil {
				waitLaunch = spec.pendingLaunchLocked()
			}
			if waitLaunch != nil && s.runsActiveLocked() {
				s.mu.Unlock()
				return Err("run_active")
			}
			s.mu.Unlock()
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
		if s.runsActiveLocked() {
			s.mu.Unlock()
			return Err("run_active")
		}
		for _, entry := range targets {
			s.stopEngineLocked(entry)
		}
		s.mu.Unlock()

		for _, entry := range targets {
			if entry.done == nil {
				continue
			}
			select {
			case <-entry.done:
			case <-ctx.Done():
				return stopContextError(ctx)
			}
		}
		s.mu.Lock()
		if spec.hasOrphanLocked(targets) {
			s.mu.Unlock()
			return Err("engine_orphaned")
		}
		for _, entry := range targets {
			if entry.state.State != "stopped" && entry.state.State != "failed" {
				s.mu.Unlock()
				return Err("engine_stop_failed")
			}
		}
		s.mu.Unlock()
		if !spec.repeat {
			return nil
		}
	}
}

func (s *Service) anyPendingLaunchLocked() <-chan struct{} {
	if s.startingEngineDone != nil {
		return s.startingEngineDone
	}
	for _, ch := range s.startingServices {
		if ch != nil {
			return ch
		}
	}
	return nil
}

func (s *Service) StopEngine() (EngineState, *ApiError) {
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
		if primary := s.primaryEngineLocked(); primary != nil && isActiveServiceState(primary.state.State) {
			s.stopEngineLocked(primary)
			st := clone(primary.state)
			s.mu.Unlock()
			return st, nil
		}
		if waitLaunch := s.startingEngineDone; waitLaunch != nil {
			s.mu.Unlock()
			<-waitLaunch
			continue
		}
		if primary := s.primaryEngineLocked(); primary != nil {
			st := clone(primary.state)
			s.mu.Unlock()
			return st, nil
		}
		for _, st := range s.managedServicesLocked() {
			if e := s.services[st.ServiceID]; st.ServiceID != "" && e != nil && (e.state.State == "starting" || e.state.State == "running") {
				s.stopEngineLocked(e)
				res := clone(e.state)
				s.mu.Unlock()
				return res, nil
			}
		}
		if waitLaunch := s.anyPendingLaunchLocked(); waitLaunch != nil {
			s.mu.Unlock()
			<-waitLaunch
			continue
		}
		s.mu.Unlock()
		return EngineState{State: "stopped"}, nil
	}
}

func (s *Service) StopManagedServiceAndWait(ctx context.Context, serviceID string) *ApiError {
	return s.stopManagedServiceAndWait(ctx, serviceID, "")
}

func (s *Service) stopManagedServiceAndWait(ctx context.Context, serviceID, sweepID string) *ApiError {
	id := strings.TrimSpace(serviceID)
	if id == "" || id == primaryEngineServiceKey {
		return Err("invalid_request")
	}
	return s.stopEntriesAndWait(ctx, stopEntriesSpec{
		sweepID: sweepID,
		selectLocked: func() ([]*engineEntry, *ApiError) {
			if s.orphanedServices[id] != nil {
				return nil, Err("engine_orphaned")
			}
			if entry := s.findManagedEntryLocked(id); entry != nil && isActiveServiceState(entry.state.State) {
				return []*engineEntry{entry}, nil
			}
			return nil, nil
		},
		pendingLaunchLocked: func() <-chan struct{} { return s.startingServices[id] },
		hasOrphanLocked:     func([]*engineEntry) bool { return s.orphanedServices[id] != nil },
	})
}

func (s *Service) StopPrimaryEngineAndWait(ctx context.Context) *ApiError {
	return s.stopEntriesAndWait(ctx, stopEntriesSpec{
		selectLocked: func() ([]*engineEntry, *ApiError) {
			if s.orphan != nil {
				return nil, Err("engine_orphaned")
			}
			if primary := s.primaryEngineLocked(); primary != nil {
				if isActiveServiceState(primary.state.State) {
					return []*engineEntry{primary}, nil
				}
				return nil, nil
			}
			if s.startingEngineDone != nil {
				return nil, nil
			}
			for _, st := range s.managedServicesLocked() {
				if st.ServiceID != "" {
					if e := s.services[st.ServiceID]; e != nil && isActiveServiceState(e.state.State) {
						return []*engineEntry{e}, nil
					}
				}
			}
			return nil, nil
		},
		pendingLaunchLocked: func() <-chan struct{} {
			if s.startingEngineDone != nil {
				return s.startingEngineDone
			}
			if s.primaryEngineLocked() != nil {
				return nil
			}
			return s.anyPendingLaunchLocked()
		},
		hasOrphanLocked: func(targets []*engineEntry) bool {
			return s.orphan != nil || (len(targets) > 0 && targets[0].state.ServiceID != "" && s.orphanedServices[targets[0].state.ServiceID] != nil)
		},
	})
}

func (s *Service) StopActiveServicesAndWait(ctx context.Context) *ApiError {
	return s.stopActiveServicesAndWait(ctx, "")
}

func (s *Service) stopActiveServicesAndWait(ctx context.Context, sweepID string) *ApiError {
	return s.stopEntriesAndWait(ctx, stopEntriesSpec{
		sweepID: sweepID,
		selectLocked: func() ([]*engineEntry, *ApiError) {
			if s.orphan != nil || len(s.orphanedServices) > 0 {
				return nil, Err("engine_orphaned")
			}
			var targets []*engineEntry
			s.forEachActiveEntryLocked(func(entry *engineEntry) { targets = append(targets, entry) })
			return targets, nil
		},
		pendingLaunchLocked: s.anyPendingLaunchLocked,
		hasOrphanLocked:     func([]*engineEntry) bool { return s.orphan != nil || len(s.orphanedServices) > 0 },
		repeat:              true,
	})
}

// --- Engine Owner Persistence (SQLite workspace.db) & Orphan Handling ---

type engineOwner struct {
	ServiceID         string                  `json:"service_id,omitempty"`
	Local             bool                    `json:"local,omitempty"`
	Origin            string                  `json:"origin,omitempty"`
	Family            string                  `json:"family,omitempty"`
	Adapter           string                  `json:"adapter,omitempty"`
	Executable        string                  `json:"executable,omitempty"`
	Engine            string                  `json:"engine,omitempty"`
	Model             string                  `json:"model,omitempty"`
	ModelName         string                  `json:"model_name,omitempty"`
	ModelKind         string                  `json:"model_kind,omitempty"`
	ServedModel       string                  `json:"served_model,omitempty"`
	Port              int                     `json:"port,omitempty"`
	RequestedPort     int                     `json:"requested_port,omitempty"`
	LANAccess         bool                    `json:"lan_access,omitempty"`
	EstimatedMemoryGB float64                 `json:"estimated_memory_gb,omitempty"`
	ContextSize       int64                   `json:"context_size,omitempty"`
	GPULayers         *int                    `json:"gpu_layers,omitempty"`
	Threads           *int                    `json:"threads,omitempty"`
	ExtraArgs         []string                `json:"extra_args,omitempty"`
	WebURL            string                  `json:"web_url,omitempty"`
	StartedAt         string                  `json:"started_at,omitempty"`
	ProcessGroup      int64                   `json:"process_group,omitempty"`
	Workers           []engineProcessIdentity `json:"workers,omitempty"`
	PID               int64                   `json:"pid"`
	StartTicks        int64                   `json:"start_ticks"`
	Endpoint          string                  `json:"endpoint"`
	LogFile           string                  `json:"log_file"`
	Candidate         string                  `json:"candidate"`
}

type engineOwnerRef struct {
	workspace string
	serviceID string
	isPrimary bool
}

func primaryOwnerRef(workspace string) engineOwnerRef {
	return engineOwnerRef{workspace: workspace, serviceID: store.PrimaryServiceOwnerID, isPrimary: true}
}
func serviceOwnerRef(workspace, serviceID string) engineOwnerRef {
	return engineOwnerRef{workspace: workspace, serviceID: serviceID}
}
func (r engineOwnerRef) empty() bool { return r.workspace == "" }

type orphanEngine struct {
	owner engineOwner
	ref   engineOwnerRef
	state EngineState
	done  chan struct{}
}

func ownerToEngineState(owner engineOwner, state, origin, serviceID, logPath string, port int, adopted bool, failure *ApiError) EngineState {
	return EngineState{
		ServiceID: serviceID, State: state, Adopted: adopted, Local: owner.Local, Origin: origin,
		Family: owner.Family, Adapter: owner.Adapter, Executable: owner.Executable, EngineName: owner.Engine,
		Model: owner.Model, ModelName: owner.ModelName, ModelKind: owner.ModelKind, ServedModel: owner.ServedModel,
		Port: port, RequestedPort: owner.RequestedPort, LANAccess: owner.LANAccess,
		EstimatedMemoryGB: owner.EstimatedMemoryGB, ContextSize: owner.ContextSize,
		GPULayers: cloneValPtr(owner.GPULayers), Threads: cloneValPtr(owner.Threads),
		ExtraArgs: append([]string(nil), owner.ExtraArgs...), StartedAt: owner.StartedAt,
		Pid: owner.PID, StartTicks: owner.StartTicks, Endpoint: owner.Endpoint,
		LogPath: logPath, Candidate: owner.Candidate, Error: failure,
	}
}

func (s *Service) persistEngineOwner(e *engineEntry, ref engineOwnerRef) *ApiError {
	webURL := ""
	if !e.state.WebUIDisabled && e.state.Endpoint != "" {
		webURL = e.state.Endpoint
	}
	owner := engineOwner{
		ServiceID: e.state.ServiceID, PID: e.state.Pid, Local: e.state.Local,
		Origin: normalizeEngineOrigin(e.state.Origin), Family: e.state.Family, Adapter: e.state.Adapter,
		Executable: e.state.Executable, Engine: e.state.EngineName, Model: e.state.Model,
		ModelName: e.state.ModelName, ModelKind: e.state.ModelKind, ServedModel: e.state.ServedModel,
		Port: e.state.Port, RequestedPort: e.state.RequestedPort, LANAccess: e.state.LANAccess,
		EstimatedMemoryGB: e.state.EstimatedMemoryGB, ContextSize: e.state.ContextSize,
		GPULayers: cloneValPtr(e.state.GPULayers), Threads: cloneValPtr(e.state.Threads),
		ExtraArgs: append([]string(nil), e.state.ExtraArgs...), WebURL: webURL,
		StartedAt: e.state.StartedAt, Endpoint: e.state.Endpoint,
		LogFile: filepath.Base(e.state.LogPath), Candidate: filepath.Base(e.state.Candidate),
	}
	if owner.Local {
		owner.ProcessGroup = owner.PID
	}
	e.owner, e.ownerRef = owner, ref
	ticks, err := s.processTicks(e.state.Pid)
	if err != nil || ticks <= 0 {
		return &ApiError{Code: "service_identity_unreadable", Message: l10n.TR("core.engine.err.start_identity_unreadable")}
	}
	owner.StartTicks = ticks
	e.owner, e.state.StartTicks = owner, ticks
	if s.writeEngineOwnerRef(ref, owner) != nil {
		return &ApiError{Code: "engine_owner_write_failed", Message: l10n.TR("core.engine.err.owner_write_failed")}
	}
	e.pidSnapshot = buildOwnerPIDSnapshot(e.state.Pid, owner)
	return nil
}

func matchEngineOwnerJSON(expected engineOwner) func(string) bool {
	return func(curJSON string) bool {
		var current engineOwner
		return json.Unmarshal([]byte(curJSON), &current) == nil && reflect.DeepEqual(current, expected)
	}
}

func (s *Service) writeEngineOwnerRef(ref engineOwnerRef, owner engineOwner) error {
	raw, err := json.Marshal(owner)
	if err != nil || ref.workspace == "" || ref.serviceID == "" {
		return cmp.Or(err, os.ErrInvalid)
	}
	ran, err := s.withWorkspaceDB(ref.workspace, true, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		return wdb.UpsertServiceOwner(ctx, store.ServiceOwnerRow{ServiceID: ref.serviceID, IsPrimary: ref.isPrimary, OwnerJSON: string(raw)})
	})
	if err != nil {
		return err
	}
	if !ran {
		return store.ErrClosed
	}
	return nil
}

func (s *Service) replaceEngineOwnerRef(ref engineOwnerRef, expected, next engineOwner) error {
	if ref.empty() {
		return nil
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	var replaced bool
	ran, err := s.withWorkspaceDB(ref.workspace, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		var rErr error
		replaced, rErr = wdb.CompareAndReplaceServiceOwner(ctx, ref.serviceID, matchEngineOwnerJSON(expected), store.ServiceOwnerRow{
			ServiceID: ref.serviceID, IsPrimary: ref.isPrimary, OwnerJSON: string(raw),
		})
		return rErr
	})
	if err != nil {
		return err
	}
	if !ran || !replaced {
		return os.ErrInvalid
	}
	return nil
}

func (s *Service) removeEngineOwnerRef(ref engineOwnerRef, expected engineOwner) error {
	if ref.empty() || ref.serviceID == "" {
		return nil
	}
	_, err := s.withWorkspaceDB(ref.workspace, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		_, dErr := wdb.CompareAndDeleteServiceOwner(ctx, ref.serviceID, matchEngineOwnerJSON(expected))
		return dErr
	})
	return err
}

func validOwner(owner engineOwner) bool {
	if (owner.Origin != "" && !validEngineOrigin(owner.Origin)) ||
		(owner.Local && owner.ProcessGroup != owner.PID) ||
		(!owner.Local && (owner.ProcessGroup != 0 || len(owner.Workers) != 0)) ||
		owner.PID <= 0 || owner.StartTicks <= 0 || owner.LogFile == "" || owner.Candidate == "" {
		return false
	}
	seen := map[int64]bool{owner.PID: true}
	for _, w := range owner.Workers {
		if w.PID <= 0 || w.StartTicks < owner.StartTicks || seen[w.PID] {
			return false
		}
		seen[w.PID] = true
	}
	for _, name := range []string{owner.LogFile, owner.Candidate} {
		if name == "." || name == ".." || filepath.Base(name) != name {
			return false
		}
	}
	u, err := url.Parse(owner.Endpoint)
	return err == nil && u.Scheme == "http" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && u.Path == "" && u.Port() != "" && isAllowedBindHost(u.Hostname(), owner.LANAccess)
}

func (s *Service) detectEngineOwner() {
	s.mu.Lock()
	workspace := str(workspaceRoot(s.settings))
	if workspace == "" {
		s.mu.Unlock()
		return
	}
	skipIDs := make(map[string]bool, len(s.services)+len(s.orphanedServices))
	for id := range s.services {
		if id != primaryEngineServiceKey {
			skipIDs[id] = true
		}
	}
	for id := range s.orphanedServices {
		skipIDs[id] = true
	}
	seenPrimary := s.orphan != nil || s.primaryEngineLocked() != nil
	s.mu.Unlock()

	type serviceInspect struct {
		orphan  *orphanEngine
		adopted *engineEntry
	}
	var primaryOrphan *orphanEngine
	var primaryAdopted *engineEntry
	var results []serviceInspect

	_, _ = s.withWorkspaceDB(workspace, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		rows, err := wdb.ListServiceOwners(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.IsPrimary {
				if !seenPrimary {
					seenPrimary = true
					primaryOrphan, primaryAdopted = s.inspectOwnerPayload(workspace, primaryOwnerRef(workspace), []byte(row.OwnerJSON), "", true)
				}
				continue
			}
			if row.ServiceID == "" || skipIDs[row.ServiceID] {
				continue
			}
			skipIDs[row.ServiceID] = true
			if o, a := s.inspectOwnerPayload(workspace, serviceOwnerRef(workspace, row.ServiceID), []byte(row.OwnerJSON), row.ServiceID, false); o != nil || a != nil {
				results = append(results, serviceInspect{orphan: o, adopted: a})
			}
		}
		return nil
	})

	if entries, rerr := os.ReadDir(filepath.Join(workspace, "engine-owners")); rerr == nil {
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
				continue
			}
			id := strings.TrimSuffix(ent.Name(), ".json")
			if id == "" || skipIDs[id] {
				continue
			}
			skipIDs[id] = true
			raw, _ := os.ReadFile(filepath.Join(workspace, "engine-owners", ent.Name()))
			if o, a := s.inspectOwnerPayload(workspace, serviceOwnerRef(workspace, id), raw, id, false); o != nil || a != nil {
				results = append(results, serviceInspect{orphan: o, adopted: a})
			}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if str(workspaceRoot(s.settings)) != workspace {
		return
	}
	changed := false
	if primaryAdopted != nil {
		changed = s.installAdoptedStandaloneServiceLocked(primaryAdopted) || changed
	} else if primaryOrphan != nil && s.orphan == nil {
		s.orphan = primaryOrphan
		s.Bus.Publish("engine.state", map[string]any{"engine": clone(primaryOrphan.state)})
	}
	for _, res := range results {
		if res.adopted != nil {
			changed = s.installAdoptedStandaloneServiceLocked(res.adopted) || changed
		} else if res.orphan != nil && s.services[res.orphan.state.ServiceID] == nil && s.orphanedServices[res.orphan.state.ServiceID] == nil {
			s.orphanedServices[res.orphan.state.ServiceID] = res.orphan
			changed = true
		}
	}
	if changed {
		s.publishServicesStateLocked()
	}
}

func (s *Service) inspectOwnerPayload(workspace string, ref engineOwnerRef, raw []byte, fallbackServiceID string, primary bool) (*orphanEngine, *engineEntry) {
	var owner engineOwner
	var failure *ApiError
	if len(raw) == 0 || json.Unmarshal(raw, &owner) != nil || !validOwner(owner) {
		failure = &ApiError{Code: "engine_owner_invalid", Message: l10n.TR("core.engine.err.owner_invalid")}
		if !primary {
			owner.ServiceID = fallbackServiceID
		}
	} else {
		if !primary {
			owner.ServiceID = cmp.Or(owner.ServiceID, fallbackServiceID)
		}
		isStandalone := !primary || normalizeEngineOrigin(owner.Origin) == EngineOriginStandalone
		same, idErr := s.ownedTreeAlive(&owner, ref)
		if idErr == nil && !same {
			if isStandalone && s.recordExitedWhileAway(workspace, owner) != nil {
				failure = &ApiError{Code: "service_exit_notice_write_failed", Message: l10n.TR("core.engine.err.exit_notice_write_failed")}
			}
			if failure == nil {
				if s.removeEngineOwnerRef(ref, owner) == nil {
					return nil, nil
				}
				failure = &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.owner_remove_failed")}
			}
		} else if idErr == nil && same && isStandalone {
			return nil, s.prepareAdoptedStandaloneService(workspace, ref, owner, primary)
		} else if idErr != nil {
			failure = &ApiError{Code: "service_identity_unreadable", Message: l10n.TR("core.engine.err.orphan_identity_unreadable")}
		}
	}
	serviceID, origin := owner.ServiceID, normalizeEngineOrigin(owner.Origin)
	if !primary {
		origin, serviceID = EngineOriginStandalone, cmp.Or(serviceID, fallbackServiceID)
	}
	state := ownerToEngineState(owner, "orphaned", origin, serviceID, owner.LogFile, owner.Port, false, failure)
	state.Adapter, state.Executable, state.ModelKind, state.ServedModel = "", "", "", ""
	state.ContextSize, state.GPULayers, state.Threads, state.ExtraArgs, state.StartedAt = 0, nil, nil, nil, ""
	return &orphanEngine{owner: owner, ref: ref, state: state}, nil
}

func (s *Service) processTicks(pid int64) (int64, error) {
	if s.identityReader != nil {
		return s.identityReader(pid)
	}
	return proctree.StartTicks(pid)
}

func (s *Service) lookupOrphanLocked(serviceID string, missingErr *ApiError) (*orphanEngine, EngineState, *ApiError) {
	if s.closing {
		return nil, EngineState{}, Err("service_closing")
	}
	if s.runsActiveLocked() {
		return nil, EngineState{}, Err("run_active")
	}
	var e *orphanEngine
	switch {
	case serviceID != "":
		e = s.orphanedServices[serviceID]
	case s.orphan != nil:
		e = s.orphan
	default:
		e = s.firstOrphanServiceLocked()
	}
	if e == nil {
		if missingErr != nil {
			return nil, EngineState{}, missingErr
		}
		return nil, EngineState{State: "stopped"}, nil
	}
	return e, EngineState{}, nil
}

func (s *Service) orphanTrackedLocked(e *orphanEngine) bool {
	return s.orphan == e || (e.state.ServiceID != "" && s.orphanedServices[e.state.ServiceID] == e)
}

func (s *Service) StopOrphanEngine() (EngineState, *ApiError) { return s.stopOrphanByID("", nil) }
func (s *Service) DiscardOrphanRecord() (EngineState, *ApiError) {
	return s.discardOrphanByID("", Conflict("no_orphan_record"))
}

func (s *Service) stopOrphanByID(serviceID string, missingErr *ApiError) (EngineState, *ApiError) {
	s.mu.Lock()
	e, fallback, apiErr := s.lookupOrphanLocked(strings.TrimSpace(serviceID), missingErr)
	if e == nil || apiErr != nil {
		s.mu.Unlock()
		return fallback, apiErr
	}
	if e.state.State == "stopping" || !validOwner(e.owner) {
		st, err := clone(e.state), e.state.Error
		if e.state.State == "stopping" {
			err = nil
		}
		s.mu.Unlock()
		return st, err
	}
	owner, ref := e.owner, e.ref
	s.mu.Unlock()

	same, checkErr := s.ownedTreeAlive(&owner, ref)
	var removeErr error
	if checkErr == nil && !same {
		removeErr = s.removeEngineOwnerRef(ref, owner)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.orphanTrackedLocked(e) {
		return EngineState{State: "stopped"}, nil
	}
	if e.state.State == "stopping" {
		return clone(e.state), nil
	}
	if checkErr != nil {
		e.state.Error = orphanIdentityError()
		s.Bus.Publish("engine.state", map[string]any{"engine": clone(e.state)})
		s.publishServicesStateLocked()
		return clone(e.state), e.state.Error
	}
	if !same {
		if removeErr != nil {
			return clone(e.state), &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.owner_remove_failed")}
		}
		s.detachOrphanEntryLocked(e, false)
		return EngineState{State: "stopped"}, nil
	}
	if s.closing {
		return EngineState{}, Err("service_closing")
	}
	if s.runsActiveLocked() {
		return EngineState{}, Err("run_active")
	}
	e.owner, e.state.State, e.state.Error, e.done = owner, "stopping", nil, make(chan struct{})
	s.Bus.Publish("engine.state", map[string]any{"engine": clone(e.state)})
	s.publishServicesStateLocked()
	go func() {
		defer close(e.done)
		failure := s.terminateOwnerProcess(&e.owner, e.ref)
		if failure == nil && s.removeEngineOwnerRef(e.ref, e.owner) != nil {
			failure = &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.owner_remove_failed")}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if failure == nil {
			s.detachOrphanEntryLocked(e, false)
			return
		}
		e.state.State, e.state.Error = "orphaned", failure
		s.Bus.Publish("engine.state", map[string]any{"engine": clone(e.state)})
		s.publishServicesStateLocked()
	}()
	return clone(e.state), nil
}

func (s *Service) discardOrphanByID(serviceID string, missingErr *ApiError) (EngineState, *ApiError) {
	s.mu.Lock()
	e, fallback, apiErr := s.lookupOrphanLocked(strings.TrimSpace(serviceID), missingErr)
	if e == nil || apiErr != nil {
		s.mu.Unlock()
		return fallback, apiErr
	}
	if e.state.State == "stopping" {
		st := clone(e.state)
		s.mu.Unlock()
		return st, Err("engine_stopping")
	}
	ref := e.ref
	s.mu.Unlock()

	discardErr := s.removeDeadOwnerRef(ref)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.orphanTrackedLocked(e) {
		return EngineState{State: "stopped"}, nil
	}
	if discardErr != nil {
		return clone(e.state), discardErr
	}
	s.detachOrphanEntryLocked(e, true)
	return EngineState{State: "stopped"}, nil
}

func (s *Service) removeDeadOwnerRef(ref engineOwnerRef) *ApiError {
	if ref.workspace == "" || ref.serviceID == "" {
		return nil
	}
	var apiErr *ApiError
	_, err := s.withWorkspaceDB(ref.workspace, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		row, found, err := wdb.GetServiceOwner(ctx, ref.serviceID)
		if err != nil {
			apiErr = ownerRemovalError()
			return nil
		}
		if !found {
			return nil
		}
		var owner engineOwner
		if json.Unmarshal([]byte(row.OwnerJSON), &owner) == nil && validOwner(owner) {
			same, identityErr := s.ownedTreeAlive(&owner, engineOwnerRef{})
			if owner.Local && identityErr != nil {
				apiErr = orphanIdentityError()
				return nil
			}
			if identityErr == nil && same {
				apiErr = &ApiError{Code: "engine_orphaned", Message: l10n.TR("core.engine.err.orphan_still_matches")}
				return nil
			}
			if _, delErr := wdb.CompareAndDeleteServiceOwner(ctx, ref.serviceID, matchEngineOwnerJSON(owner)); delErr != nil {
				apiErr = ownerRemovalError()
			}
			return nil
		}
		if wdb.DeleteServiceOwner(ctx, ref.serviceID) != nil {
			apiErr = ownerRemovalError()
		}
		return nil
	})
	if err != nil {
		return ownerRemovalError()
	}
	return apiErr
}

func orphanIdentityError() *ApiError {
	return &ApiError{Code: "service_identity_unreadable", Message: l10n.TR("core.engine.err.orphan_tree_identity_unreadable")}
}
func ownerRemovalError() *ApiError {
	return &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.owner_read_or_remove_failed")}
}

func (s *Service) terminateOwnerProcess(owner *engineOwner, ref engineOwnerRef) *ApiError {
	if owner.Local {
		return s.terminateOwnedTree(owner, ref)
	}
	for _, sig := range []os.Signal{syscall.SIGTERM, os.Kill} {
		same, err := s.ownedTreeAlive(owner, ref)
		if err != nil {
			return orphanIdentityError()
		}
		if !same {
			return nil
		}
		if err := s.signalOwnedPID(owner.PID, sig); err != nil {
			if same, checkErr := s.ownedTreeAlive(owner, ref); checkErr == nil && !same {
				return nil
			}
			return &ApiError{Code: "engine_stop_failed", Message: l10n.TR("core.engine.err.orphan_stop_failed")}
		}
		same, err = s.waitOwnerExit(owner, ref, sig)
		if err != nil {
			return orphanIdentityError()
		}
		if !same {
			return nil
		}
		if sig == os.Kill {
			return &ApiError{Code: "engine_stop_failed", Message: l10n.TR("core.engine.err.orphan_still_running")}
		}
	}
	return nil
}

func (s *Service) waitOwnerExit(owner *engineOwner, ref engineOwnerRef, sig os.Signal) (bool, error) {
	timeout := cmp.Or(s.orphanStopTimeout, defaultGracefulStopTimeout)
	if sig == os.Kill {
		timeout = min(timeout, maxKillStopTimeout)
	}
	timer, ticker := time.NewTimer(timeout), time.NewTicker(treeStopPollInterval)
	defer timer.Stop()
	defer ticker.Stop()
	for {
		same, err := s.ownedTreeAlive(owner, ref)
		if err != nil || !same {
			return same, err
		}
		select {
		case <-timer.C:
			return true, nil
		case <-ticker.C:
		}
	}
}

func (s *Service) signalOwnedPID(pid int64, sig os.Signal) error {
	if s.processSignal != nil {
		return s.processSignal(pid, sig)
	}
	return proctree.SignalPID(pid, sig)
}

func (s *Service) detachOrphanEntryLocked(e *orphanEngine, clearStoppedEngine bool) {
	if s.orphan == e {
		s.orphan = nil
	}
	if e.state.ServiceID != "" && s.orphanedServices[e.state.ServiceID] == e {
		delete(s.orphanedServices, e.state.ServiceID)
	}
	if clearStoppedEngine {
		if primary := s.primaryEngineLocked(); primary != nil && (primary.state.State == "failed" || primary.state.State == "stopped") {
			s.setPrimaryEngineLocked(nil)
		}
	}
	s.Bus.Publish("engine.state", map[string]any{"engine": s.primaryManagedServiceLocked()})
	s.publishServicesStateLocked()
}

// --- Process Tree Tracking & Safe Termination ---

type (
	engineProcessIdentity = proctree.Identity
	engineProcessRow      = proctree.Row
	boundedProcessOutput  = proctree.BoundedOutput
)

var (
	engineProcessTableFunc    = proctree.Table
	engineProcessParentReader = proctree.ReadParent
	engineProcessGroupReader  = proctree.ReadGroup
)

func (s *Service) procOps() proctree.Ops {
	return proctree.Ops{Table: engineProcessTableFunc, ReadParent: engineProcessParentReader, ReadGroup: engineProcessGroupReader, ReadTicks: s.processTicks}
}

func configureEngineProcess(cmd *exec.Cmd, startup Startup) error {
	if !startup.Local {
		if startup.WorkingDirectory != "" {
			cmd.Dir = startup.WorkingDirectory
		}
		if out, changed := preparation.ApplyFastStartEnvSlice(startup.Family, os.Environ()); changed {
			cmd.Env = out
		}
		return nil
	}
	cmd.Dir = startup.WorkingDirectory
	cmd.Env = supervisor.SanitizeProcessEnv(supervisor.EnvOptions{
		Overrides: startup.Environment, Family: startup.Family, LANAccess: startup.LANAccess, ApplyFastStart: true,
	})
	return proctree.IsolateProcess(cmd)
}

func (s *Service) sameEngineProcess(p engineProcessIdentity) (bool, error) {
	return s.procOps().SameProcess(p)
}

func ownerProcesses(owner engineOwner) []engineProcessIdentity {
	return append([]engineProcessIdentity{{PID: owner.PID, StartTicks: owner.StartTicks}}, owner.Workers...)
}

func (s *Service) refreshEngineTreeMode(owner *engineOwner, ref engineOwnerRef, allowExitedRootGroup bool) error {
	if !owner.Local {
		return nil
	}
	workers, err := s.procOps().DiscoverWorkers(proctree.Identity{PID: owner.PID, StartTicks: owner.StartTicks}, owner.ProcessGroup, owner.Workers, allowExitedRootGroup)
	if err != nil {
		return err
	}
	next := *owner
	next.Workers = workers
	if reflect.DeepEqual(next, *owner) {
		return nil
	}
	if !ref.empty() {
		if err := s.replaceEngineOwnerRef(ref, *owner, next); err != nil {
			return err
		}
	}
	*owner = next
	return nil
}

func (s *Service) ownedTreeAlive(owner *engineOwner, ref engineOwnerRef) (bool, error) {
	return s.ownedTreeAliveMode(owner, ref, false)
}

func (s *Service) ownedTreeAliveMode(owner *engineOwner, ref engineOwnerRef, allowExitedRootGroup bool) (bool, error) {
	if err := s.refreshEngineTreeMode(owner, ref, allowExitedRootGroup); err != nil {
		return false, err
	}
	alive := false
	for _, p := range ownerProcesses(*owner) {
		same, err := s.sameEngineProcess(p)
		if err != nil {
			return false, err
		}
		alive = alive || same
	}
	return alive, nil
}

func (s *Service) signalEngineTreeMode(owner *engineOwner, ref engineOwnerRef, sig os.Signal, allowExitedRootGroup bool) error {
	proctree.InvalidateTableCache()
	if err := s.refreshEngineTreeMode(owner, ref, allowExitedRootGroup); err != nil {
		return err
	}
	for _, p := range ownerProcesses(*owner) {
		if _, err := s.sameEngineProcess(p); err != nil {
			return err
		}
	}
	for _, p := range ownerProcesses(*owner) {
		same, err := s.sameEngineProcess(p)
		if err != nil {
			return err
		}
		if !same {
			continue
		}
		if err = s.signalOwnedPID(p.PID, sig); err != nil {
			if same, checkErr := s.sameEngineProcess(p); checkErr != nil || same {
				return err
			}
		}
	}
	return nil
}

func (s *Service) terminateOwnedTree(owner *engineOwner, ref engineOwnerRef) *ApiError {
	_, apiErr := s.terminateOwnedTreeWithWait(owner, ref, false, nil)
	return apiErr
}

func (s *Service) waitOwnedTreeExit(owner *engineOwner, ref engineOwnerRef, groupVerified bool, timeout time.Duration, waitCh <-chan error, reaped bool) (alive, nextReaped bool, err error) {
	if alive, err = s.ownedTreeAliveMode(owner, ref, groupVerified); err != nil || !alive {
		return alive, reaped, err
	}
	timer, ticker := time.NewTimer(timeout), time.NewTicker(treeStopPollInterval)
	defer timer.Stop()
	defer ticker.Stop()
	for {
		var ch <-chan error
		if !reaped {
			ch = waitCh
		}
		select {
		case <-ch:
			reaped = true
		case <-ticker.C:
		case <-timer.C:
			alive, err = s.ownedTreeAliveMode(owner, ref, groupVerified)
			return alive, reaped, err
		}
		if alive, err = s.ownedTreeAliveMode(owner, ref, groupVerified); err != nil || !alive {
			return alive, reaped, err
		}
	}
}

func (s *Service) terminateOwnedTreeWithWait(owner *engineOwner, ref engineOwnerRef, liveSession bool, waitCh <-chan error) (bool, *ApiError) {
	termTimeout := cmp.Or(s.orphanStopTimeout, defaultGracefulStopTimeout)
	groupVerified, reaped := liveSession, false
	for _, step := range []struct {
		sig     os.Signal
		timeout time.Duration
	}{
		{syscall.SIGTERM, termTimeout},
		{os.Kill, min(termTimeout, maxKillStopTimeout)},
	} {
		if s.signalEngineTreeMode(owner, ref, step.sig, groupVerified) != nil {
			return reaped, orphanIdentityError()
		}
		groupVerified = true
		alive, nextReaped, err := s.waitOwnedTreeExit(owner, ref, groupVerified, step.timeout, waitCh, reaped)
		reaped = nextReaped
		if err != nil {
			return reaped, orphanIdentityError()
		}
		if !alive {
			return reaped, nil
		}
	}
	return reaped, &ApiError{Code: "engine_stop_failed", Message: l10n.TR("core.engine.err.tree_stop_failed")}
}

func buildOwnerPIDSnapshot(statePID int64, owner engineOwner) []int {
	raw := make([]int, 0, 2+len(owner.Workers))
	for _, pid := range []int64{statePID, owner.PID} {
		if pid > 0 {
			raw = append(raw, int(pid))
		}
	}
	for _, w := range owner.Workers {
		if w.PID > 0 {
			raw = append(raw, int(w.PID))
		}
	}
	return proctree.UniquePositivePIDs(raw)
}

func (s *Service) syncEntryPIDSnapshot(e *engineEntry) {
	if e == nil {
		return
	}
	snap := buildOwnerPIDSnapshot(e.owner.PID, e.owner)
	s.mu.Lock()
	if e.state.Pid > 0 {
		snap = buildOwnerPIDSnapshot(e.state.Pid, e.owner)
	}
	e.pidSnapshot = snap
	s.mu.Unlock()
}

func (s *Service) refreshEntryTree(e *engineEntry) error {
	if e == nil {
		return nil
	}
	err := s.refreshEngineTreeMode(&e.owner, e.ownerRef, false)
	s.syncEntryPIDSnapshot(e)
	return err
}

// --- Engine Logs, OS Open & Monitor Loop ---

var openPathFunc = func(cmd string, args ...string) error { return exec.Command(cmd, args...).Start() }

func (s *Service) ResolveEngineLogPath(logPath string) (string, error) {
	if s == nil {
		return "", errors.New("service unavailable")
	}
	if strings.TrimSpace(logPath) == "" || strings.ContainsRune(logPath, 0) {
		return "", errors.New("invalid log path")
	}
	u := s.userSettings()
	ws := cmp.Or(str(u.WorkspaceRoot), func() string {
		if s.paths != nil {
			return s.paths.Workspace
		}
		return ""
	}())
	if ws != "" {
		return Resolve(filepath.Join(ws, "logs"), logPath)
	}
	if !filepath.IsAbs(logPath) {
		if w := workspaceRoot(u); w != nil && *w != "" {
			return Resolve(filepath.Join(*w, "logs"), logPath)
		}
		return "", errors.New("invalid log path")
	}
	return filepath.Clean(logPath), nil
}

func (s *Service) EngineLogTail(logPath string, maxLines int) (string, error) {
	resolved, err := s.ResolveEngineLogPath(logPath)
	if err != nil {
		return "", err
	}
	return ReadLogTail(resolved, maxLines)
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
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("log path is not a regular file")
	}
	size := info.Size()
	if size == 0 {
		return "", nil
	}
	truncated := size > maxEngineLogTailBytes
	if truncated {
		if _, err := f.Seek(size-maxEngineLogTailBytes, io.SeekStart); err != nil {
			return "", err
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxEngineLogTailBytes))
	if err != nil {
		return "", err
	}
	if truncated {
		if idx := bytes.IndexByte(raw, '\n'); idx >= 0 && len(bytes.TrimSpace(raw[idx+1:])) > 0 {
			raw = raw[idx+1:]
		} else {
			for len(raw) > 0 && raw[0]&0xC0 == 0x80 {
				raw = raw[1:]
			}
		}
	}
	return string(raw), nil
}

func ReadLogTail(logPath string, maxLines int) (string, error) {
	if maxLines <= 0 {
		maxLines = defaultEngineLogTailLines
	}
	window, err := readLogTailWindow(logPath)
	if err != nil || window == "" {
		return "", err
	}
	rawLines := strings.Split(strings.ReplaceAll(window, "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		if line = strings.TrimRight(line, "\r"); strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n"), nil
}

func OpenPathInOS(p string) error {
	if strings.TrimSpace(p) == "" || strings.ContainsRune(p, 0) {
		return errors.New("invalid path")
	}
	if _, err := os.Stat(p); err != nil {
		return err
	}
	cmd, ok := map[string]string{"darwin": "open", "windows": "explorer", "linux": "xdg-open"}[runtime.GOOS]
	if !ok {
		return fmt.Errorf("unsupported platform: %s", runtime.GOOS)
	}
	return openPathFunc(cmd, p)
}

func entryUsesMLXVLMServer(e *engineEntry) bool {
	if e == nil || strings.TrimSpace(e.family) != "mlx-lm" {
		return false
	}
	if e.cmd != nil {
		return engines.MLXArgsUseVLMServer(e.cmd.Args)
	}
	if len(e.state.Command) > 0 {
		return engines.MLXArgsUseVLMServer(e.state.Command)
	}
	return ownerUsesMLXVLMServer(e.owner)
}

func mlxVLMPreloadFailureError(fatalErr, logPath string) *ApiError {
	detail := cmp.Or(sanitizeErrorDetail(fatalErr), "model preload failed")
	apiErr := &ApiError{
		Code: "engine_model_preload_failed", Message: "mlx_vlm.server model preload failed: " + detail,
		Details: map[string]any{"preload_failures": detail},
	}
	if logPath != "" {
		if rawTail, err := readLogTailWindow(logPath); err == nil {
			if tail := summarizeLogTail(rawTail, 8); tail != "" {
				apiErr.Details["log_tail"] = tail
			}
		}
	}
	return apiErr
}

type engineMonitorLoop struct {
	service           *Service
	entry             *engineEntry
	endpoint          string
	releaseOnce       sync.Once
	waitCh            chan error
	health            *http.Client
	probeCtx          context.Context
	cancelProbe       context.CancelFunc
	probeCh           chan engineHealthProbeResult
	probeInFlight     bool
	useModelsFallback bool
	startedAt         time.Time
	runningSince      time.Time
	deadline          time.Time
	probeInterval     time.Duration
	ticker            *time.Ticker
	treeInterval      time.Duration
	treeTicker        *time.Ticker
	lastMemSample     time.Time
}

func (s *Service) monitorEngine(e *engineEntry, endpoint string) {
	defer close(e.done)
	waitCh := make(chan error, 1)
	go func() { waitCh <- e.cmd.Wait() }()
	probeCtx, cancelProbe := context.WithCancel(context.Background())
	startedAt := time.Now()
	m := &engineMonitorLoop{
		service: s, entry: e, endpoint: endpoint, waitCh: waitCh,
		health:   &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 2}},
		probeCtx: probeCtx, cancelProbe: cancelProbe, probeCh: make(chan engineHealthProbeResult, 1),
		startedAt: startedAt, deadline: startedAt.Add(cmp.Or(s.engineTimeout, 10*time.Minute)),
		probeInterval: engineInitialProbeInterval, ticker: time.NewTicker(engineInitialProbeInterval),
		treeInterval: 2 * time.Second, treeTicker: time.NewTicker(2 * time.Second),
	}
	defer func() {
		m.treeTicker.Stop()
		m.ticker.Stop()
		m.cancelProbe()
		m.health.CloseIdleConnections()
		_ = e.logFile.Close()
		m.releasePort()
	}()
	m.run()
}

func (m *engineMonitorLoop) releasePort() {
	if m.entry.processPort > 0 {
		m.releaseOnce.Do(func() { releaseProcessPort(m.entry.processPort) })
	}
}

func (m *engineMonitorLoop) resetTick(cur *time.Duration, t *time.Ticker, next time.Duration) {
	if *cur != next {
		*cur = next
		t.Reset(next)
	}
}

func (m *engineMonitorLoop) launchProbe(local bool, family string, useMLXVLM bool) {
	m.probeInFlight = true
	useFallback := m.useModelsFallback
	go func() {
		m.probeCh <- probeEngineHealthContextWithFallback(m.probeCtx, m.health, m.endpoint, local, family, useMLXVLM, useFallback)
	}()
}

func (m *engineMonitorLoop) finishWithTreeErr(state string, err, treeErr *ApiError, skipTreeCheck bool) {
	if !skipTreeCheck && m.entry.state.Local {
		_, treeErr = m.service.terminateOwnedTreeWithWait(&m.entry.owner, m.entry.ownerRef, true, nil)
	}
	var removeErr error
	if treeErr == nil {
		removeErr = m.service.removeEngineOwnerRef(m.entry.ownerRef, m.entry.owner)
	}
	m.service.mu.Lock()
	defer m.service.mu.Unlock()
	if treeErr != nil {
		state, err = "failed", treeErr
		m.service.recordOrphanFromEntryLocked(m.entry, err)
	} else if removeErr != nil {
		state, err = "failed", &ApiError{Code: "engine_owner_remove_failed", Message: l10n.TR("core.engine.err.exited_owner_remove_failed")}
		m.service.recordOrphanFromEntryLocked(m.entry, err)
	}
	m.entry.state.State, m.entry.state.Error = state, err
	m.releasePort()
	m.service.publishEngineLocked(m.entry)
}

func (m *engineMonitorLoop) applyRunningIntervals(activeRuns bool) {
	m.resetTick(&m.probeInterval, m.ticker, cmp.Or(m.service.runtimeMemInterval, defaultRuntimeMemSampleInterval))
	tree := engineIdleTreeInterval
	if activeRuns || m.runningSince.IsZero() || time.Since(m.runningSince) < engineStartupTreeWarmup {
		tree = engineActiveTreeInterval
	}
	m.resetTick(&m.treeInterval, m.treeTicker, tree)
}

func (m *engineMonitorLoop) run() {
	m.service.mu.Lock()
	if m.entry.state.State == "starting" {
		m.launchProbe(m.entry.state.Local, m.entry.family, entryUsesMLXVLMServer(m.entry))
	}
	m.service.mu.Unlock()
	for {
		select {
		case <-m.entry.detach:
			m.cancelProbe()
			return
		case <-m.entry.stop:
			m.cancelProbe()
			m.finishWithTreeErr("stopped", nil, m.service.terminateEngine(m.entry, m.waitCh), true)
			return
		case waitErr := <-m.waitCh:
			m.cancelProbe()
			m.service.mu.Lock()
			stopping, logPath := m.entry.state.State == "stopping", m.entry.state.LogPath
			m.service.mu.Unlock()
			if stopping {
				m.finishWithTreeErr("stopped", nil, nil, false)
				return
			}
			var exitCode *int
			if m.entry.cmd != nil && m.entry.cmd.ProcessState != nil {
				exitCode = ptr(m.entry.cmd.ProcessState.ExitCode())
			} else if ee := (*exec.ExitError)(nil); errors.As(waitErr, &ee) {
				exitCode = ptr(ee.ExitCode())
			}
			_ = m.service.recordUnexpectedStandaloneExit(m.entry, exitCode)
			exitErr := &ApiError{Code: "engine_exited", Message: l10n.TR("core.engine.err.exited")}
			if logPath != "" {
				if rawTail, err := readLogTailWindow(logPath); err == nil {
					details := map[string]any{}
					if tail := summarizeLogTail(rawTail, 8); tail != "" {
						details["log_tail"] = tail
					}
					if hint := detectServiceExitHint(extractCleanTailLines(rawTail, exitNoticeLogTailLines)); hint != "" {
						details["exit_hint"] = hint
					}
					if len(details) > 0 {
						exitErr.Details = details
					}
				}
			}
			m.finishWithTreeErr("failed", exitErr, nil, false)
			return
		case <-m.treeTicker.C:
			if m.entry.state.Local {
				_ = m.service.refreshEntryTree(m.entry)
			}
		case probeRes := <-m.probeCh:
			m.probeInFlight = false
			m.useModelsFallback = m.useModelsFallback || probeRes.useModelsFallback
			m.service.mu.Lock()
			if m.entry.state.State != "starting" {
				m.service.mu.Unlock()
				continue
			}
			logPath := m.entry.state.LogPath
			if probeRes.fatalErr != "" {
				m.service.stopEngineLocked(m.entry)
				m.service.mu.Unlock()
				m.cancelProbe()
				m.finishWithTreeErr("failed", mlxVLMPreloadFailureError(probeRes.fatalErr, logPath), m.service.terminateEngine(m.entry, m.waitCh), true)
				return
			}
			if probeRes.ready {
				m.entry.wasHealthy, m.entry.state.State = true, "running"
				if probeRes.loadedModel != "" && strings.TrimSpace(m.entry.state.ServedModel) != probeRes.loadedModel {
					m.entry.state.ServedModel = probeRes.loadedModel
				}
				m.service.publishEngineLocked(m.entry)
				activeRuns := m.service.runsActiveLocked()
				m.service.mu.Unlock()
				m.runningSince = time.Now()
				m.applyRunningIntervals(activeRuns)
				if m.entry.state.Local {
					_ = m.service.refreshEntryTree(m.entry)
				}
				m.service.maybeSampleRuntimeMemory(m.entry, &m.lastMemSample, true)
				continue
			}
			timedOut := time.Now().After(m.deadline) && !m.service.closing
			if timedOut {
				m.service.stopEngineLocked(m.entry)
			}
			m.service.mu.Unlock()
			if timedOut {
				m.cancelProbe()
				timeoutErr := &ApiError{Code: "engine_start_timeout", Message: l10n.TR("core.engine.err.start_timeout")}
				if logPath != "" {
					if rawTail, err := readLogTailWindow(logPath); err == nil {
						if tail := summarizeLogTail(rawTail, 8); tail != "" {
							timeoutErr.Details = map[string]any{"log_tail": tail}
						}
					}
				}
				m.finishWithTreeErr("failed", timeoutErr, m.service.terminateEngine(m.entry, m.waitCh), true)
				return
			}
			m.resetTick(&m.probeInterval, m.ticker, max(startingProbeInterval(time.Since(m.startedAt)), engineMinStartProbeTick))
		case <-m.ticker.C:
			if m.probeInFlight {
				continue
			}
			m.service.mu.Lock()
			starting, local, family, useMLXVLM := m.entry.state.State == "starting", m.entry.state.Local, m.entry.family, entryUsesMLXVLMServer(m.entry)
			activeRuns := !starting && m.service.runsActiveLocked()
			m.service.mu.Unlock()
			if !starting {
				if m.runningSince.IsZero() {
					m.runningSince = time.Now()
				}
				m.applyRunningIntervals(activeRuns)
				m.service.maybeSampleRuntimeMemory(m.entry, &m.lastMemSample, false)
				continue
			}
			m.launchProbe(local, family, useMLXVLM)
		}
	}
}

// --- Standalone Serve & Formal MLX ---

type StandaloneStartRequest struct {
	PresetName  string   `json:"preset_name,omitempty"`
	Model       string   `json:"model"`
	Engine      string   `json:"engine"`
	ContextSize int64    `json:"context_size"`
	Port        int      `json:"port,omitempty"`
	LANAccess   bool     `json:"lan_access,omitempty"`
	GPULayers   *int     `json:"gpu_layers,omitempty"`
	Threads     *int     `json:"threads,omitempty"`
	ExtraArgs   []string `json:"extra_args,omitempty"`
	Formal      bool     `json:"formal,omitempty"`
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

func omlxServedModelFromPath(raw string) string {
	base := filepath.Base(strings.TrimRight(strings.TrimSpace(raw), "/\\"))
	if base == "" || base == "." || base == ".." || base == "/" || base == `\` || base == string(filepath.Separator) {
		return ""
	}
	return base
}

func defaultServedModelForFamily(family, modelPath string, args []string) string {
	if served := extractServedModelFromArgs(args); served != "" {
		return served
	}
	switch strings.TrimSpace(family) {
	case "mlx-lm":
		return pickStr(engines.MLXArgsUseVLMServer(args), strings.TrimSpace(modelPath), "default_model")
	case "omlx":
		var dir string
		for i := 0; i < len(args); i++ {
			if key, val, inline := strings.Cut(args[i], "="); key == "--model-dir" {
				if !inline && i+1 < len(args) {
					i++
					val = args[i]
				}
				dir = cmp.Or(strings.TrimSpace(val), dir)
			}
		}
		return cmp.Or(omlxServedModelFromPath(dir), omlxServedModelFromPath(modelPath))
	}
	return ""
}

func (s *Service) StartStandalone(ctx context.Context, req StandaloneStartRequest) (EngineState, *ApiError) {
	state, _, apiErr := s.startStandalone(ctx, req, "")
	return state, apiErr
}

func (s *Service) startStandalone(ctx context.Context, req StandaloneStartRequest, sweepID string) (EngineState, Startup, *ApiError) {
	req.Model, req.Engine = strings.TrimSpace(req.Model), strings.TrimSpace(req.Engine)
	state, startup, apiErr := s.launchStandalone(ctx, req, sweepID)
	if apiErr != nil || sweepID != "" || startup.Path == "" {
		return state, startup, apiErr
	}
	_ = s.SaveServicePreset(ServicePreset{
		PresetName: strings.TrimSpace(req.PresetName), Model: req.Model, Engine: req.Engine,
		Port: req.Port, LANAccess: req.LANAccess, ContextSize: req.ContextSize,
		GPULayers: cloneValPtr(req.GPULayers), Threads: cloneValPtr(req.Threads),
		ExtraArgs: append([]string(nil), startup.ExtraArgs...), Formal: req.Formal && strings.TrimSpace(startup.Family) == "mlx-lm", LastStartedAt: now(),
	})
	return state, startup, nil
}

type standaloneLaunchTarget struct {
	workspace  string
	modelEntry registryEntry
	engEntry   registryEntry
	budget     ServiceMemoryBudget
	occupied   map[int]bool
}

func (s *Service) admitStandaloneLaunch(ctx context.Context, req StandaloneStartRequest, slug, serviceID, sweepID string) (standaloneLaunchTarget, EngineState, *ApiError, bool) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if ctx.Err() != nil {
		return standaloneLaunchTarget{}, EngineState{}, Err("cancelled"), true
	}
	w := workspaceRoot(s.userSettings())
	if w == nil {
		return standaloneLaunchTarget{}, EngineState{}, Conflict("settings_incomplete"), true
	}
	reg := s.registry()
	mIdx := slices.IndexFunc(reg.models, func(e registryEntry) bool { return e.model.Name == req.Model })
	if mIdx < 0 {
		return standaloneLaunchTarget{}, EngineState{}, Err("not_found"), true
	}
	if !reg.models[mIdx].model.Available {
		return standaloneLaunchTarget{}, EngineState{}, Err("model_unavailable"), true
	}
	eIdx := slices.IndexFunc(reg.engines, func(e registryEntry) bool { return e.engine.Name == req.Engine })
	if eIdx < 0 {
		return standaloneLaunchTarget{}, EngineState{}, Err("not_found"), true
	}
	s.RefreshHostMemorySnapshot()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closing:
		return standaloneLaunchTarget{}, EngineState{}, Err("service_closing"), true
	case s.deletingAssets > 0:
		return standaloneLaunchTarget{}, EngineState{}, workspaceBusyError(), true
	case s.localSweepBlocksLocked(sweepID):
		return standaloneLaunchTarget{}, EngineState{}, Conflict("sweep_active"), true
	case s.runsActiveLocked():
		return standaloneLaunchTarget{}, EngineState{}, Err("run_active"), true
	case s.orphan != nil:
		return standaloneLaunchTarget{}, clone(s.orphan.state), Err("engine_orphaned"), true
	case s.orphanedServices[serviceID] != nil:
		return standaloneLaunchTarget{}, clone(s.orphanedServices[serviceID].state), Err("engine_orphaned"), true
	}
	if existing := s.services[serviceID]; existing != nil && isActiveServiceState(existing.state.State) {
		state := clone(existing.state)
		runningPort := cmp.Or(state.Port, portFromEndpoint(state.Endpoint))
		formalOK := state.Family != "mlx-lm" || len(state.Command) <= 1 || preparation.IsFormalMLXStartupArgs(state.Command[1:]) == req.Formal
		if formalOK && state.Candidate == slug && state.LANAccess == req.LANAccess && (req.Port == 0 || req.Port == runningPort) {
			return standaloneLaunchTarget{}, state, nil, true
		}
		return standaloneLaunchTarget{}, state, Err("engine_candidate_mismatch"), true
	}
	if _, busy := s.preparingServices[serviceID]; busy {
		return standaloneLaunchTarget{}, EngineState{}, Err("engine_candidate_mismatch"), true
	}
	if s.preparingServices == nil {
		s.preparingServices = map[string]preparingService{}
	}
	budget := s.checkServiceMemoryBudgetWithArgsLocked(req.Model, req.Engine, req.ContextSize, req.GPULayers, req.ExtraArgs, reg)
	if budget.Known && !budget.Enough {
		return standaloneLaunchTarget{}, EngineState{}, &ApiError{
			Code: "insufficient_memory",
			Message: l10n.TRf("core.engine.err.insufficient_memory",
				"required", fmt.Sprintf("%.1f", budget.EstimatedGB), "remaining", fmt.Sprintf("%.1f", budget.RemainingGB)),
			Details: map[string]any{"required_gb": budget.EstimatedGB, "remaining_gb": budget.RemainingGB, "available_gb": budget.AvailableGB, "used_gb": budget.UsedGB},
		}, true
	}
	s.preparingServices[serviceID] = preparingService{estimatedMemoryGB: budget.EstimatedGB, gpuLayers: cloneValPtr(req.GPULayers)}
	return standaloneLaunchTarget{
		workspace: *w, modelEntry: reg.models[mIdx], engEntry: reg.engines[eIdx], budget: budget, occupied: s.occupiedPortsLocked(),
	}, EngineState{}, nil, false
}

func (s *Service) resolveStandaloneStartup(ctx context.Context, target standaloneLaunchTarget, req StandaloneStartRequest, serveDir, bindHost string) (Startup, int, *ApiError) {
	if ctx.Err() != nil {
		return Startup{}, 0, Err("cancelled")
	}
	port, portErr := s.reserveStandalonePort(bindHost, req.Port)
	if portErr != nil {
		return Startup{}, 0, portErr
	}
	fail := func(e *ApiError) (Startup, int, *ApiError) { s.releaseReservedPort(port); return Startup{}, 0, e }
	opts := preparation.ServePrepareOptions{
		ModelPath: target.modelEntry.path, ContextSize: int(req.ContextSize), Port: &port, OutDir: serveDir, Formal: req.Formal, SkipWritePlan: true,
	}
	switch {
	case target.engEntry.installation != "":
		opts.InstallationPath = target.engEntry.installation
	case runtime.GOOS == "windows":
		if target.engEntry.receipt == "" {
			return fail(Err("runtime_receipt_missing"))
		}
		opts.RuntimeReceiptPath = target.engEntry.receipt
	default:
		opts.EnginePath = target.engEntry.path
	}
	plan, prepErr := runTrackedExec(s, ctx, func(callCtx context.Context) (preparation.ServePlan, error) { return prepareServePlan(callCtx, opts) })
	if isPreparationCancelled(ctx, prepErr) {
		return fail(Err("cancelled"))
	}
	if prepErr != nil {
		return fail(servePrepareErrorToAPI(ctx, prepErr))
	}
	if len(plan.Argv) == 0 || plan.Validate() != nil {
		return fail(Err("cli_error"))
	}
	args := slices.Clone(plan.Argv[1:])
	return Startup{
		Kind: "direct_process", Path: plan.Argv[0], Args: args, Family: plan.Family, Adapter: plan.Adapter,
		Local: plan.Local, WorkingDirectory: plan.WorkingDirectory, Environment: plan.Environment,
		Endpoint: plan.Endpoint, ModelPath: plan.ModelPath, ModelKind: plan.ModelKind,
		ServedModel: defaultServedModelForFamily(plan.Family, plan.ModelPath, args), ContextSize: plan.ContextSize,
		WebUIDisabled: slices.ContainsFunc(args, func(a string) bool { return a == "--no-webui" || strings.HasPrefix(a, "--no-webui=") }),
	}, port, nil
}

func (s *Service) launchStandalone(ctx context.Context, req StandaloneStartRequest, sweepID string) (EngineState, Startup, *ApiError) {
	req.Model, req.Engine = strings.TrimSpace(req.Model), strings.TrimSpace(req.Engine)
	if apiErr := validateStandaloneStartRequest(req); apiErr != nil {
		return EngineState{}, Startup{}, apiErr
	}
	if ctx.Err() != nil {
		return EngineState{}, Startup{}, Err("cancelled")
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d", req.Model, req.Engine, req.ContextSize)))
	slug := fmt.Sprintf("%s-%s-%d-%s", sanitizeSlugPart(req.Model, 32), sanitizeSlugPart(req.Engine, 24), req.ContextSize, hex.EncodeToString(sum[:4]))
	serviceID := ServiceIDFor(req.Model, req.Engine)
	target, earlyState, earlyErr, shouldReturn := s.admitStandaloneLaunch(ctx, req, slug, serviceID, sweepID)
	if shouldReturn {
		return earlyState, Startup{}, earlyErr
	}
	defer func() {
		s.mu.Lock()
		delete(s.preparingServices, serviceID)
		s.mu.Unlock()
	}()
	bindHost := pickStr(req.LANAccess, "0.0.0.0", "127.0.0.1")
	if req.Port > 0 && (target.occupied[req.Port] || checkBindPortAvailable(bindHost, req.Port) != nil) {
		return EngineState{}, Startup{}, portInUseError(req.Port)
	}
	for _, p := range []string{filepath.Join(target.workspace, "serve"), filepath.Join(target.workspace, "serve", slug)} {
		if info, err := os.Lstat(p); (err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.IsDir())) || (err != nil && !os.IsNotExist(err)) {
			return EngineState{}, Startup{}, Err("invalid_input")
		}
	}
	serveDir, err := Resolve(target.workspace, filepath.Join("serve", slug))
	if err != nil {
		return EngineState{}, Startup{}, Err("invalid_input")
	}
	startup, reservedPort, apiErr := s.resolveStandaloneStartup(ctx, target, req, serveDir, bindHost)
	if apiErr != nil {
		return EngineState{}, Startup{}, apiErr
	}
	defer func() {
		if reservedPort > 0 {
			s.releaseReservedPort(reservedPort)
		}
	}()
	if ctx.Err() != nil {
		return EngineState{}, Startup{}, Err("cancelled")
	}
	reqForApply := req
	if req.Formal && strings.TrimSpace(startup.Family) == "mlx-lm" {
		cleanedExtra, _ := SanitizeExtraArgs(req.ExtraArgs)
		formalExtra, formalErr := preparation.PrepareFormalMLXExtraArgs(cleanedExtra)
		if formalErr != nil {
			return EngineState{}, Startup{}, servePrepareErrorToAPI(context.Background(), formalErr)
		}
		reqForApply.ExtraArgs = formalExtra
	}
	startup, lanErr := applyLANAccess(applyStandaloneArgs(startup, reqForApply), serveDir, req.LANAccess)
	if lanErr != nil {
		return EngineState{}, Startup{}, lanErr
	}
	startup.ServiceID, startup.SweepID, startup.EstimatedMemoryGB = serviceID, strings.TrimSpace(sweepID), target.budget.EstimatedGB
	s.releaseDBMemoryForModel(ctx)
	state, startErr := s.startManagedServiceLocked(startup, slug, serviceID, reservedPort, target.workspace)
	if startErr != nil {
		return state, Startup{}, startErr
	}
	if reservedPort > 0 {
		s.mu.Lock()
		delete(s.reservedPorts, reservedPort)
		s.mu.Unlock()
		if state.Port != reservedPort {
			releaseProcessPort(reservedPort)
		}
		reservedPort = 0
	}
	s.mu.Lock()
	s.clearExitNoticesForServiceLocked(serviceID, req.Model, req.Engine)
	s.mu.Unlock()
	return state, startup, nil
}

// --- Local Node Owner Bridge ---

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
	sockPath := localnode.ResolveSocketPath(cfg.StateDir, cfg.SocketPath)
	client, err := localnode.EnsureDaemon(ctx, *cfg)
	if err != nil {
		return nil, err
	}
	kind := cmp.Or(strings.TrimSpace(cfg.ClientKind), localnode.ClientKindStudio)
	clientID := strings.TrimSpace(cfg.ClientID)
	if clientID == "" {
		clientID = pickStr(kind == localnode.ClientKindCLI, "cli-", "studio-") + uuid()
	}
	if _, err := client.RegisterClient(ctx, clientID, kind); err != nil {
		_ = client.Close()
		return nil, err
	}
	return &localOwnerBridge{socketPath: sockPath, clientID: clientID, client: client}, nil
}

func (b *localOwnerBridge) dialReadClient(ctx context.Context) (*localnode.Client, *ApiError) {
	if b == nil {
		return nil, apiErrorWithDetail("not_found", "local node owner is not configured")
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, Err("cancelled")
	}
	b.mu.Lock()
	closed, sockPath := b.closed, b.socketPath
	b.mu.Unlock()
	if closed {
		return nil, Err("service_closing")
	}
	if sockPath == "" {
		return nil, apiErrorWithDetail("not_found", "local node owner socket is not configured")
	}
	rc, err := localnode.Dial(ctx, sockPath)
	if err != nil {
		return nil, localOwnerRPCError(err)
	}
	return rc, nil
}

func (b *localOwnerBridge) syncBusIfChanged(ctx context.Context, bus *EventBus) error {
	if b == nil {
		return nil
	}
	rc, apiErr := b.dialReadClient(ctx)
	if apiErr != nil {
		return apiErr
	}
	defer func() { _ = rc.Close() }()
	ping, err := rc.Ping(ctx)
	if err != nil {
		return localOwnerRPCError(err)
	}
	b.mu.Lock()
	changed := false
	if !b.hasObserved || b.lastPID != ping.PID || b.lastTicks != ping.StartTicks {
		b.hasObserved, b.lastPID, b.lastTicks, b.lastRevision, changed = true, ping.PID, ping.StartTicks, ping.Revision, true
	} else if ping.Revision > b.lastRevision {
		b.lastRevision, changed = ping.Revision, true
	}
	b.mu.Unlock()
	if changed && bus != nil {
		_ = bus.Publish("services.state", map[string]any{"source": "local_owner", "daemon_pid": ping.PID, "revision": ping.Revision})
	}
	return nil
}

func (b *localOwnerBridge) disconnect(ctx context.Context, stopOwned bool) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	client, clientID := b.client, b.clientID
	b.client = nil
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
	res, err := client.ClientDisconnect(ctx, clientID, stopOwned)
	if err != nil {
		return fmt.Errorf("local owner disconnect: %w", err)
	}
	if len(res.FailedServices) > 0 {
		return fmt.Errorf("local owner disconnect failed to stop %d service(s): %v", len(res.FailedServices), res.FailedServices)
	}
	return nil
}

func (s *Service) HasLocalOwner() bool { return s != nil && s.localOwner != nil }

func (s *Service) checkLocalServiceStopAllowed() *ApiError {
	s.mu.Lock()
	defer s.mu.Unlock()
	if apiErr := s.sweepBlocksLocked(""); apiErr != nil {
		return apiErr
	}
	if s.runsActiveLocked() {
		return Err("run_active")
	}
	return nil
}

func (s *Service) StopLocalOwnedService(ctx context.Context, serviceID string) (localnode.ServiceRecord, *ApiError) {
	id := strings.TrimSpace(serviceID)
	if id == "" {
		return localnode.ServiceRecord{}, Err("invalid_request")
	}
	if apiErr := s.checkLocalServiceStopAllowed(); apiErr != nil {
		return localnode.ServiceRecord{}, apiErr
	}
	if s == nil || s.localOwner == nil {
		return localnode.ServiceRecord{}, apiErrorWithDetail("not_found", "local node owner is not configured")
	}
	if ctx != nil && ctx.Err() != nil {
		return localnode.ServiceRecord{}, Err("cancelled")
	}
	s.localOwner.mu.Lock()
	closed, client := s.localOwner.closed, s.localOwner.client
	s.localOwner.mu.Unlock()
	if closed || client == nil {
		return localnode.ServiceRecord{}, Err("service_closing")
	}
	rec, err := client.StopService(ctx, id)
	if err != nil {
		return rec, localOwnerRPCError(err)
	}
	if s.Bus != nil {
		services := s.ManagedServices()
		if owned, err := s.listLocalOwnedServices(ctx); err == nil {
			services = mergeLocalOwnedServices(services, owned)
		}
		_ = s.Bus.Publish("services.state", map[string]any{"services": services})
	}
	return rec, nil
}

func (s *Service) StopAllLocalOwnedServices(ctx context.Context) *ApiError {
	if apiErr := s.checkLocalServiceStopAllowed(); apiErr != nil {
		return apiErr
	}
	services, apiErr := s.listLocalOwnedServices(ctx)
	if apiErr != nil {
		return apiErr
	}
	for _, rec := range services {
		if rec.State == localnode.ServiceStateRunning || rec.State == localnode.ServiceStateStarting {
			if _, stopErr := s.StopLocalOwnedService(ctx, rec.ServiceID); stopErr != nil {
				return stopErr
			}
		}
	}
	return nil
}

func withLocalOwnerRead[T any](s *Service, ctx context.Context, fn func(*localnode.Client) ([]T, error)) ([]T, *ApiError) {
	if s == nil || s.localOwner == nil {
		return nil, apiErrorWithDetail("not_found", "local node owner is not configured")
	}
	rc, apiErr := s.localOwner.dialReadClient(ctx)
	if apiErr != nil {
		return nil, apiErr
	}
	defer func() { _ = rc.Close() }()
	items, err := fn(rc)
	if err != nil {
		return nil, localOwnerRPCError(err)
	}
	if items == nil {
		return []T{}, nil
	}
	return items, nil
}

func (s *Service) listLocalOwnedServices(ctx context.Context) ([]localnode.ServiceRecord, *ApiError) {
	return withLocalOwnerRead(s, ctx, func(rc *localnode.Client) ([]localnode.ServiceRecord, error) { return rc.ListServices(ctx) })
}

func (s *Service) mergeLocalOwnerIntoSlice(slice *NodeRuntimeSlice) error {
	services, apiErr := s.listLocalOwnedServices(s.ctx)
	if apiErr != nil {
		return apiErr
	}
	jobs, apiErr := withLocalOwnerRead(s, s.ctx, func(rc *localnode.Client) ([]localnode.JobRecord, error) { return rc.ListJobs(s.ctx) })
	if apiErr != nil {
		return apiErr
	}
	slice.Services = mergeLocalOwnedServices(slice.Services, services)
	if len(jobs) > 0 {
		ownedIDs, out := make(map[string]struct{}, len(jobs)), make([]RunTask, 0, len(jobs)+len(slice.Tasks))
		for _, job := range jobs {
			task := RunTask{TaskId: job.JobID, Kind: "run", State: job.State, Queued: job.State == localnode.JobStateQueued, CreatedAt: job.CreatedAt}
			if job.UpdatedAt != "" && (job.State == localnode.JobStateCompleted || job.State == localnode.JobStateCancelled) {
				task.FinishedAt = ptr(job.UpdatedAt)
			}
			ownedIDs[task.TaskId], out = struct{}{}, append(out, task)
		}
		for _, task := range slice.Tasks {
			if _, dup := ownedIDs[task.TaskId]; !dup {
				out = append(out, task)
			}
		}
		slice.Tasks = out
	}
	return nil
}

func mergeLocalOwnedServices(existing []EngineState, owned []localnode.ServiceRecord) []EngineState {
	if len(owned) == 0 {
		return existing
	}
	existingByID := make(map[string]EngineState, len(existing))
	for _, svc := range existing {
		if svc.ServiceID != "" {
			existingByID[svc.ServiceID] = svc
		}
	}
	activeOwnedIDs, out := make(map[string]struct{}, len(owned)), make([]EngineState, 0, len(owned)+len(existing))
	for _, rec := range owned {
		if rec.State != localnode.ServiceStateRunning && rec.State != localnode.ServiceStateStarting {
			continue
		}
		activeOwnedIDs[rec.ServiceID] = struct{}{}
		var cmd []string
		if rec.Cmd != "" {
			cmd = append([]string{rec.Cmd}, rec.Args...)
		}
		projected := EngineState{
			ServiceID: rec.ServiceID, StartTicks: rec.StartTicks, Local: true, Adopted: rec.Adopted,
			Origin: EngineOriginStandalone, Executable: rec.Cmd, Command: cmd, StartedAt: rec.CreatedAt, State: rec.State, Pid: rec.PID,
		}
		if prev, ok := existingByID[rec.ServiceID]; ok {
			projected.Endpoint, projected.Port = cmp.Or(projected.Endpoint, prev.Endpoint), cmp.Or(projected.Port, prev.Port)
			projected.Model, projected.ServedModel = cmp.Or(projected.Model, prev.Model), cmp.Or(projected.ServedModel, prev.ServedModel)
		}
		out = append(out, projected)
	}
	for _, svc := range existing {
		if _, dup := activeOwnedIDs[svc.ServiceID]; !dup {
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
	for _, reason := range []string{
		localnode.ErrServiceAlreadyRunning.Error(), localnode.ErrServiceStarting.Error(),
		localnode.ErrServiceNotRunning.Error(), localnode.ErrJobAlreadyExists.Error(), localnode.ErrClientIDInUse.Error(),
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
