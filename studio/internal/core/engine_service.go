package core

import (
	"cmp"
	"context"
	"fmt"
	"inferyard/internal/preparation"
	"inferyard/internal/supervisor"
	"inferyard/studio/internal/l10n"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

const (
	EngineOriginBenchmark    = "benchmark"
	EngineOriginContextSpeed = "context_speed"
	EngineOriginStandalone   = "standalone"
)

func validEngineOrigin(origin string) bool {
	return origin == EngineOriginBenchmark || origin == EngineOriginContextSpeed || origin == EngineOriginStandalone
}

func normalizeEngineOrigin(origin string) string {
	if validEngineOrigin(origin) {
		return origin
	}
	return EngineOriginBenchmark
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
	return s.startCandidateEngine(candidate, EngineOriginBenchmark)
}

func (s *Service) startCandidateEngine(candidate, origin string) (EngineState, *ApiError) {
	s.settingsMu.Lock()
	s.mu.Lock()
	closing, deleting := s.closing, s.deletingAssets > 0
	s.mu.Unlock()
	if closing {
		s.settingsMu.Unlock()
		return EngineState{}, Err("service_closing")
	}
	if deleting {
		s.settingsMu.Unlock()
		return EngineState{}, workspaceBusyError()
	}
	startup, e := s.Startup(candidate)
	if e != nil {
		s.settingsMu.Unlock()
		return EngineState{}, e
	}
	s.releaseDBMemoryForModel(s.ctx)
	state, cleanup, failure := s.startFromStartupLocked(startup, origin, candidate)
	s.settingsMu.Unlock()
	if cleanup != nil {
		cleanup()
	}
	return state, failure
}

func (s *Service) startFromStartup(startup Startup, origin, ref string) (EngineState, *ApiError) {
	s.settingsMu.Lock()
	s.releaseDBMemoryForModel(s.ctx)
	state, cleanup, failure := s.startFromStartupLocked(startup, origin, ref)
	s.settingsMu.Unlock()
	if cleanup != nil {
		cleanup()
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
	if (engineName != "" || enginePath != "") && s.isEngineUpgradingLocked(engineName, enginePath) {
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
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, nil, Err("internal_error")
	}
	logPath := filepath.Join(logDir, logName)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, Err("internal_error")
	}
	cmd := exec.Command(startup.Path, startup.Args...)
	if err := configureEngineProcess(cmd, startup); err != nil {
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
	executable := ""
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

	logName := fmt.Sprintf("engine-%d.log", time.Now().UnixNano())
	entry, launchCleanup, failure := s.launchEngineProcess(*w, startup, origin, ref, "", host, port, port, primaryOwnerRef(*w), logName, portErr)

	s.mu.Lock()
	delete(s.reservedPorts, port)
	if failure != nil {
		if launchCleanup == nil {
			s.mu.Unlock()
			releaseProcessPort(port)
			clearLaunchDone()
			s.postSetupWG.Done()
			return EngineState{}, nil, failure
		}
		s.mu.Unlock()
		return EngineState{}, func() {
			defer s.postSetupWG.Done()
			defer clearLaunchDone()
			launchCleanup()
			releaseProcessPort(port)
		}, failure
	}
	if guardErr := s.checkStartGuardsLocked(startup.EngineName, startup.Path, true); guardErr != nil {
		s.mu.Unlock()
		return EngineState{}, func() {
			defer s.postSetupWG.Done()
			defer clearLaunchDone()
			s.cleanupEngineLaunch(entry, true)
			releaseProcessPort(port)
		}, guardErr
	}
	if st, err, hit := checkExisting(); hit {
		s.mu.Unlock()
		return st, func() {
			defer s.postSetupWG.Done()
			defer clearLaunchDone()
			s.cleanupEngineLaunch(entry, true)
			releaseProcessPort(port)
		}, err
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

func (s *Service) detachEngineLocked(e *engineEntry) {
	if e.detach == nil {
		return
	}
	select {
	case <-e.detach:
	default:
		close(e.detach)
	}
}

func (s *Service) publishEngineLocked(e *engineEntry) {
	s.Bus.Publish("engine.state", map[string]any{"engine": clone(e.state)})
	if e.state.ServiceID != "" || normalizeEngineOrigin(e.state.Origin) == EngineOriginStandalone {
		s.publishServicesStateLocked()
	}
}

func (s *Service) terminateEngine(e *engineEntry, waitCh <-chan error) *ApiError {
	s.mu.Lock()
	family := e.family
	canUnload, endpoint := supervisor.SupportsGracefulUnload(family) && e.wasHealthy && e.state.Endpoint != "", e.state.Endpoint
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
	signalEngine(e, syscall.SIGTERM)
	timer := time.NewTimer(cmp.Or(s.orphanStopTimeout, defaultGracefulStopTimeout))
	defer timer.Stop()
	select {
	case <-waitCh:
	case <-timer.C:
		signalEngine(e, os.Kill)
		<-waitCh
	}
	return nil
}

func signalEngine(e *engineEntry, sig os.Signal) {
	if runtime.GOOS == "windows" || sig == os.Kill {
		_ = e.cmd.Process.Kill()
	} else {
		_ = e.cmd.Process.Signal(sig)
	}
}

func (s *Service) engineStartTimeout() time.Duration { return cmp.Or(s.engineTimeout, 10*time.Minute) }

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
