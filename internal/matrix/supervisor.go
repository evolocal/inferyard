package matrix

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/localnode"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/internal/supervisor"
)

const (
	defaultReadyTimeout  = 180 * time.Second
	defaultProbeInterval = 250 * time.Millisecond
	defaultStartPort     = 48857
)

type ServiceEndpoint struct {
	ServiceID, URL, ServedModel, LogPath string
	ServerPID                            int
	StartTicks                           int64
}

type managedService struct {
	id, remoteID, dir, logPath, status, served, family string
	port, pid                                          int
	startTicks, modelBytes                             int64
	immediateExit                                      *localnode.ServiceRecord
}

type ServiceSupervisor struct {
	stateDir        string
	root            string
	version         string
	hostLockDir     string
	readyTimeout    time.Duration
	explicitTimeout bool
	probeInterval   time.Duration
	httpClient      *http.Client
	availRAMFn      func(context.Context) int64

	sessionMu sync.Mutex
	mu        sync.Mutex
	session   *localnode.CLISession
	services  map[string]*managedService
	reserved  map[int]bool
}

func NewServiceSupervisor(stateDir string, readyTimeout time.Duration) (*ServiceSupervisor, error) {
	root := filepath.Join(stateDir, "services")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	explicitTimeout := readyTimeout > 0
	if readyTimeout <= 0 {
		readyTimeout = defaultReadyTimeout
	}
	return &ServiceSupervisor{
		stateDir:        stateDir,
		root:            root,
		readyTimeout:    readyTimeout,
		explicitTimeout: explicitTimeout,
		probeInterval:   defaultProbeInterval,
		httpClient: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport:     &http.Transport{MaxIdleConnsPerHost: 2, ResponseHeaderTimeout: 1500 * time.Millisecond},
		},
		services: make(map[string]*managedService),
		reserved: make(map[int]bool),
	}, nil
}

func (s *ServiceSupervisor) ConfigureLocalNode(version, hostLockDir string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.version = strings.TrimSpace(version)
	s.hostLockDir = strings.TrimSpace(hostLockDir)
	s.mu.Unlock()
}

func (s *ServiceSupervisor) ensureSession(ctx context.Context) (*localnode.CLISession, error) {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	s.mu.Lock()
	sess := s.session
	stateDir, version, hostLockDir := s.stateDir, s.version, s.hostLockDir
	s.mu.Unlock()
	if sess != nil {
		return sess, nil
	}
	opened, err := localnode.OpenCLISession(ctx, localnode.CLISessionOptions{
		Version:     version,
		StateDir:    stateDir,
		HostLockDir: hostLockDir,
	})
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.session = opened
	s.mu.Unlock()
	return opened, nil
}

func (s *ServiceSupervisor) closeSession(onlyEphemeral bool) error {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	s.mu.Lock()
	sess := s.session
	if sess == nil || (onlyEphemeral && sess.IsSharedDaemon()) {
		s.mu.Unlock()
		return nil
	}
	if onlyEphemeral {
		for _, svc := range s.services {
			if svc.status == "starting" || svc.status == "running" || svc.status == "stopping" {
				s.mu.Unlock()
				return nil
			}
		}
	}
	s.session = nil
	s.mu.Unlock()
	return sess.Close()
}

func (s *ServiceSupervisor) Close() error {
	if s == nil {
		return nil
	}
	s.StopOwned()
	s.httpClient.CloseIdleConnections()
	return s.closeSession(false)
}

func (s *ServiceSupervisor) StartAndWait(ctx context.Context, params map[string]any) (ServiceEndpoint, error) {
	svc, err := s.startProcess(ctx, params)
	if err != nil {
		return ServiceEndpoint{}, err
	}
	return s.waitReady(ctx, svc)
}

func (s *ServiceSupervisor) waitReady(ctx context.Context, svc *managedService) (ServiceEndpoint, error) {
	defer s.httpClient.CloseIdleConnections()
	if svc == nil {
		return ServiceEndpoint{}, errors.New("service is nil")
	}
	if svc.immediateExit != nil {
		return ServiceEndpoint{}, s.classifyLocalNodeFailure(svc, *svc.immediateExit, true)
	}
	s.mu.Lock()
	sess := s.session
	s.mu.Unlock()
	if sess == nil {
		return ServiceEndpoint{}, errors.New("localnode session not open")
	}
	backoff := [...]time.Duration{20 * time.Millisecond, 40 * time.Millisecond, 75 * time.Millisecond, 100 * time.Millisecond}
	safetyDeadline := time.Now().Add(s.effectiveReadyTimeout(svc) + 15*time.Second)

	for attempt := 0; ; attempt++ {
		if ctx != nil && ctx.Err() != nil {
			_ = s.Stop(svc.id)
			return ServiceEndpoint{}, context.Canceled
		}
		rec, found, err := sess.GetService(ctx, svc.remoteID)
		if err != nil {
			if ctx != nil && ctx.Err() != nil {
				_ = s.Stop(svc.id)
				return ServiceEndpoint{}, context.Canceled
			}
			_ = s.Stop(svc.id)
			return ServiceEndpoint{}, err
		}
		if !found {
			_ = s.Stop(svc.id)
			return ServiceEndpoint{}, s.classifyLocalNodeFailure(svc, localnode.ServiceRecord{}, false)
		}
		switch rec.State {
		case localnode.ServiceStateRunning:
			s.mu.Lock()
			svc.status, svc.served, svc.pid, svc.startTicks = "running", rec.ServedModel, int(rec.PID), rec.StartTicks
			ep := ServiceEndpoint{
				ServiceID: svc.id, URL: fmt.Sprintf("http://127.0.0.1:%d", svc.port),
				ServerPID: svc.pid, StartTicks: svc.startTicks, ServedModel: svc.served, LogPath: svc.logPath,
			}
			s.mu.Unlock()
			return ep, nil
		case localnode.ServiceStateExited, localnode.ServiceStateStopped:
			s.mu.Lock()
			svc.status = rec.State
			s.mu.Unlock()
			return ServiceEndpoint{}, s.classifyLocalNodeFailure(svc, rec, true)
		}
		if time.Now().After(safetyDeadline) {
			_ = s.Stop(svc.id)
			return ServiceEndpoint{}, s.classifyWaitFailure(svc, "timeout", 0, "")
		}
		step := backoff[min(attempt, len(backoff)-1)]
		timer := time.NewTimer(step)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = s.Stop(svc.id)
			return ServiceEndpoint{}, context.Canceled
		case <-timer.C:
		}
	}
}

func (s *ServiceSupervisor) IsHealthy(ctx context.Context, ep ServiceEndpoint) bool {
	if s == nil || ep.ServiceID == "" {
		return false
	}
	s.mu.Lock()
	svc := s.services[ep.ServiceID]
	if svc == nil || svc.status != "running" || svc.pid != ep.ServerPID || svc.startTicks != ep.StartTicks || svc.port <= 0 {
		s.mu.Unlock()
		return false
	}
	port, pid, ticks := svc.port, svc.pid, svc.startTicks
	s.mu.Unlock()
	if !processIdentityMatches(pid, ticks) {
		return false
	}
	res := supervisor.ProbeHealth(ctx, s.httpClient, supervisor.HealthProbeOptions{
		Endpoint: fmt.Sprintf("http://127.0.0.1:%d", port), AllowModelsFallback: true, Timeout: 1500 * time.Millisecond,
	})
	return res.Ready && processIdentityMatches(pid, ticks)
}

func (s *ServiceSupervisor) startProcess(ctx context.Context, params map[string]any) (*managedService, error) {
	sess, err := s.ensureSession(ctx)
	if err != nil {
		return nil, err
	}
	remotePorts := sess.ActivePorts(ctx)

	sid := randomHex16()
	serviceDir := filepath.Join(s.root, sid)
	if err := os.Mkdir(serviceDir, 0o755); err != nil {
		return nil, err
	}
	plan := asMap(params["plan"])
	preferredPort := 0
	if p, ok := strictInt64(params["port"]); ok && p > 0 {
		preferredPort = int(p)
	} else if u, err := url.Parse(asString(plan["endpoint"])); err == nil && u.Port() != "" {
		preferredPort, _ = strconv.Atoi(u.Port())
	}

	s.mu.Lock()
	port, err := s.allocatePortLocked(preferredPort, remotePorts)
	s.mu.Unlock()
	if err != nil {
		_ = os.RemoveAll(serviceDir)
		return nil, err
	}
	cleanupPort := true
	defer func() {
		if cleanupPort {
			s.mu.Lock()
			delete(s.reserved, port)
			s.mu.Unlock()
			_ = os.RemoveAll(serviceDir)
		}
	}()

	if plan == nil {
		if plan, err = preparation.PrepareServicePlan(ctx, params, serviceDir, port); err != nil {
			return nil, err
		}
	}
	extraArgs, _ := asStringSlice(params["extra_args"])
	family := asString(plan["family"])
	if family == "" {
		family = asString(params["engine_family"])
	}
	applied, err := preparation.ApplyServiceParams(plan, serviceDir, preparation.ServiceApplyParams{
		Family: family, LANAccess: false, GPULayers: optionalInt(params["gpu_layers"]), ExtraArgs: extraArgs, Port: port,
	})
	if err != nil {
		return nil, err
	}
	argv, ok := asStringSlice(applied["argv"])
	if !ok || len(argv) == 0 {
		return nil, errors.New("serve plan has invalid argv")
	}

	logPath := filepath.Join(serviceDir, "engine.log")
	remoteID := "cli-matrix-" + sid
	modelBytes := measureModelPathBytes(params)
	readyTimeout := s.effectiveReadyTimeout(&managedService{modelBytes: modelBytes})
	ctxVal, _ := strictInt64(params["context_size"])
	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	rec, err := sess.Client().StartService(ctx, localnode.StartServiceParams{
		ServiceID:        remoteID,
		Family:           family,
		Engine:           cmp.Or(asString(params["engine_name"]), family),
		Cmd:              argv[0],
		Args:             argv[1:],
		WorkingDirectory: asString(applied["working_directory"]),
		Env:              mergeProcessEnv(family, applied["environment"]),
		ReplaceEnv:       true,
		InitialState:     localnode.ServiceStateStarting,
		ReadyTimeoutMs:   max(readyTimeout.Milliseconds(), 1),
		RequireMLXVLM:    engine.MLXArgsUseVLMServer(argv[1:]),
		Retention:        localnode.RetentionStopWithOwner,
		AcquireLease:     true,
		Endpoint:         endpoint,
		Model:            cmp.Or(asString(params["model_path"]), asString(params["model_name"])),
		ContextSize:      ctxVal,
		Port:             port,
		LogFile:          logPath,
		ExtraArgs:        extraArgs,
		Origin:           "benchmark",
	})
	if err != nil {
		return nil, err
	}

	svc := &managedService{
		id: sid, remoteID: remoteID, dir: serviceDir, logPath: logPath, port: port,
		pid: int(rec.PID), startTicks: rec.StartTicks, modelBytes: modelBytes,
		status: "starting", family: family,
	}
	if rec.State == localnode.ServiceStateExited || rec.State == localnode.ServiceStateStopped {
		cp := rec
		svc.immediateExit = &cp
		svc.status = rec.State
	}
	cleanupPort = false
	s.mu.Lock()
	delete(s.reserved, port)
	s.services[sid] = svc
	s.mu.Unlock()
	return svc, nil
}

func (s *ServiceSupervisor) Stop(serviceID string) error {
	s.mu.Lock()
	svc := s.services[serviceID]
	if svc == nil || svc.status == "stopped" {
		s.mu.Unlock()
		return nil
	}
	remoteID, sess := svc.remoteID, s.session
	svc.status = "stopping"
	s.mu.Unlock()

	if sess != nil && remoteID != "" {
		stopCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_, _ = sess.StopService(stopCtx, remoteID)
		cancel()
	}
	s.httpClient.CloseIdleConnections()

	s.mu.Lock()
	svc.status = "stopped"
	s.mu.Unlock()
	return nil
}

func (s *ServiceSupervisor) StopOwned() {
	s.mu.Lock()
	var ids []string
	for id, svc := range s.services {
		if svc.status == "starting" || svc.status == "running" {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(serviceID string) {
			defer wg.Done()
			_ = s.Stop(serviceID)
		}(id)
	}
	wg.Wait()
	s.httpClient.CloseIdleConnections()
	_ = s.closeSession(true)
}

func (s *ServiceSupervisor) RemoveStopped(serviceID string) error {
	if s == nil || serviceID == "" {
		return nil
	}
	s.mu.Lock()
	svc := s.services[serviceID]
	if svc == nil {
		s.mu.Unlock()
		return nil
	}
	if (svc.status != "stopped" && svc.status != "exited") || processIdentityMatches(svc.pid, svc.startTicks) {
		s.mu.Unlock()
		return fmt.Errorf("service %s is still live", serviceID)
	}
	dir := svc.dir
	delete(s.services, serviceID)
	s.mu.Unlock()
	return removeMatrixDirectChild(s.root, dir)
}

func processIdentityMatches(pid int, ticks int64) bool {
	if pid <= 0 || ticks <= 0 {
		return false
	}
	cur, err := platforms.ProcessStartTicks(pid)
	return err == nil && cur == ticks
}

func (s *ServiceSupervisor) allocatePortLocked(preferred int, remotePorts map[int]bool) (int, error) {
	active := make(map[int]bool, len(s.services)+len(s.reserved)+len(remotePorts))
	for p := range s.reserved {
		active[p] = true
	}
	for p := range remotePorts {
		active[p] = true
	}
	for _, svc := range s.services {
		if svc.port > 0 && (svc.status == "starting" || svc.status == "running" || svc.status == "stopping") {
			active[svc.port] = true
		}
	}
	if preferred > 0 {
		if preferred > 65535 {
			return 0, errors.New("invalid service port")
		}
		if active[preferred] || !isLoopbackPortAvailable(preferred) {
			return 0, errors.New("service_port_in_use")
		}
		s.reserved[preferred] = true
		return preferred, nil
	}
	for port := defaultStartPort; port <= 65535; port++ {
		if !active[port] && isLoopbackPortAvailable(port) {
			s.reserved[port] = true
			return port, nil
		}
	}
	return 0, errors.New("no free loopback port")
}

func isLoopbackPortAvailable(port int) bool {
	return supervisor.IsLoopbackPortAvailable(port, false)
}
