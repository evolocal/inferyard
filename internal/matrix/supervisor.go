package matrix

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
)

const (
	defaultReadyTimeout     = 180 * time.Second
	defaultProbeInterval    = 250 * time.Millisecond
	defaultGracefulStopWait = 5 * time.Second
	defaultStartPort        = 48857
)

// ServiceEndpoint describes a running managed service owned by ServiceSupervisor.
type ServiceEndpoint struct {
	ServiceID, URL, ServedModel, LogPath string
	ServerPID                            int
	StartTicks                           int64
}

type managedService struct {
	id, dir, logPath, status, served, family string
	port, pid                                int
	startTicks                               int64
	exitedCh                                 chan struct{}
}

var (
	liveServicesMu     sync.Mutex
	liveServicesByRoot = map[string]map[string]managedService{}
)

// ServiceSupervisor owns private loopback engine child processes for one matrix run.
type ServiceSupervisor struct {
	root          string
	readyTimeout  time.Duration
	probeInterval time.Duration
	httpClient    *http.Client

	mu       sync.Mutex
	services map[string]*managedService
	reserved map[int]bool
}

// NewServiceSupervisor initializes a supervisor rooted at <stateDir>/services.
func NewServiceSupervisor(stateDir string, readyTimeout time.Duration) (*ServiceSupervisor, error) {
	root := filepath.Join(stateDir, "services")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	if readyTimeout <= 0 {
		readyTimeout = defaultReadyTimeout
	}
	sup := &ServiceSupervisor{
		root:          root,
		readyTimeout:  readyTimeout,
		probeInterval: defaultProbeInterval,
		httpClient: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport:     &http.Transport{MaxIdleConnsPerHost: 2, ResponseHeaderTimeout: 1500 * time.Millisecond},
		},
		services: make(map[string]*managedService),
		reserved: make(map[int]bool),
	}
	sup.adoptLiveServices()
	return sup, nil
}

func canonicalSupervisorRoot(root string) string {
	cleaned := filepath.Clean(root)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func (s *ServiceSupervisor) registerLiveLocked(svc *managedService) {
	key := canonicalSupervisorRoot(s.root)
	liveServicesMu.Lock()
	if liveServicesByRoot[key] == nil {
		liveServicesByRoot[key] = map[string]managedService{}
	}
	liveServicesByRoot[key][svc.id] = *svc
	liveServicesMu.Unlock()
}

func (s *ServiceSupervisor) unregisterLiveLocked(serviceID string) {
	key := canonicalSupervisorRoot(s.root)
	liveServicesMu.Lock()
	if byID := liveServicesByRoot[key]; byID != nil {
		delete(byID, serviceID)
		if len(byID) == 0 {
			delete(liveServicesByRoot, key)
		}
	}
	liveServicesMu.Unlock()
}

func (s *ServiceSupervisor) adoptLiveServices() {
	key := canonicalSupervisorRoot(s.root)
	liveServicesMu.Lock()
	var snaps []managedService
	for _, snap := range liveServicesByRoot[key] {
		snaps = append(snaps, snap)
	}
	liveServicesMu.Unlock()
	for _, snap := range snaps {
		svc := snap
		if (svc.status == "starting" || svc.status == "running" || svc.status == "stopping") && !processIdentityMatches(svc.pid, svc.startTicks) {
			if svc.status == "stopping" {
				svc.status = "stopped"
			} else {
				svc.status = "exited"
			}
		}
		s.services[svc.id] = &svc
	}
}

// StartAndWait launches an engine service and blocks until HTTP readiness, exit, timeout, or ctx cancel.
func (s *ServiceSupervisor) StartAndWait(ctx context.Context, params map[string]any) (ServiceEndpoint, error) {
	svc, err := s.startProcess(ctx, params)
	if err != nil {
		return ServiceEndpoint{}, err
	}
	return s.waitReady(ctx, svc)
}

func (s *ServiceSupervisor) waitReady(ctx context.Context, svc *managedService) (ServiceEndpoint, error) {
	defer s.httpClient.CloseIdleConnections()
	ready, served, reason := supervisor.WaitForReady(ctx, s.httpClient, supervisor.WaitReadyOptions{
		Endpoint:            fmt.Sprintf("http://127.0.0.1:%d", svc.port),
		Timeout:             s.readyTimeout,
		Interval:            s.probeInterval,
		AllowModelsFallback: true,
		FetchServedModel:    true,
		ExitedCh:            svc.exitedCh,
	})
	if !ready {
		_ = s.Stop(svc.id)
		switch {
		case reason == "cancelled":
			return ServiceEndpoint{}, context.Canceled
		case reason == "timeout":
			return ServiceEndpoint{}, errors.New("startup_timeout")
		case strings.HasPrefix(reason, supervisor.PreloadFailureReasonPrefix):
			detail := strings.TrimPrefix(reason, supervisor.PreloadFailureReasonPrefix)
			if detail != "" {
				return ServiceEndpoint{}, errors.New("model_preload_failed: " + detail)
			}
			return ServiceEndpoint{}, errors.New("model_preload_failed")
		default:
			return ServiceEndpoint{}, errors.New("engine_start_failed")
		}
	}
	s.mu.Lock()
	svc.status, svc.served = "running", served
	s.registerLiveLocked(svc)
	ep := ServiceEndpoint{
		ServiceID: svc.id, URL: fmt.Sprintf("http://127.0.0.1:%d", svc.port),
		ServerPID: svc.pid, StartTicks: svc.startTicks, ServedModel: svc.served, LogPath: svc.logPath,
	}
	s.mu.Unlock()
	return ep, nil
}

// IsHealthy reports whether ep refers to an active, unexited managed service passing HTTP health.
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
	port, pid, ticks, exitedCh := svc.port, svc.pid, svc.startTicks, svc.exitedCh
	s.mu.Unlock()
	if channelClosed(exitedCh) || !processIdentityMatches(pid, ticks) {
		return false
	}
	res := supervisor.ProbeHealth(ctx, s.httpClient, supervisor.HealthProbeOptions{
		Endpoint: fmt.Sprintf("http://127.0.0.1:%d", port), AllowModelsFallback: true, Timeout: 1500 * time.Millisecond,
	})
	return res.Ready && !channelClosed(exitedCh) && processIdentityMatches(pid, ticks)
}

func (s *ServiceSupervisor) startProcess(ctx context.Context, params map[string]any) (*managedService, error) {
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
	port, err := s.allocatePortLocked(preferredPort)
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
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = asString(applied["working_directory"])
	cmd.Env = mergeProcessEnv(family, applied["environment"])
	cmd.Stdout, cmd.Stderr = logFile, logFile
	_ = proctree.IsolateProcess(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, err
	}
	_ = logFile.Close()

	pid := cmd.Process.Pid
	ticks, tErr := platforms.ProcessStartTicks(pid)
	exitedCh := make(chan struct{})
	svc := &managedService{
		id: sid, dir: serviceDir, logPath: logPath, port: port, pid: pid,
		startTicks: ticks, status: "starting", family: family, exitedCh: exitedCh,
	}
	cleanupPort = false
	s.mu.Lock()
	delete(s.reserved, port)
	s.services[sid] = svc
	s.registerLiveLocked(svc)
	s.mu.Unlock()

	go func() {
		_ = cmd.Wait()
		s.mu.Lock()
		if svc.status == "starting" || svc.status == "running" {
			svc.status = "exited"
		}
		s.unregisterLiveLocked(svc.id)
		s.mu.Unlock()
		close(exitedCh)
	}()
	if tErr != nil {
		_ = cmd.Process.Kill()
		<-exitedCh
		return nil, errors.New("engine_start_failed")
	}
	return svc, nil
}

// Stop gracefully terminates the verified service process tree.
func (s *ServiceSupervisor) Stop(serviceID string) error {
	s.mu.Lock()
	svc := s.services[serviceID]
	if svc == nil || svc.status == "stopped" {
		s.mu.Unlock()
		return nil
	}
	prevStatus, family, port, pid, ticks, exitedCh := svc.status, svc.family, svc.port, svc.pid, svc.startTicks, svc.exitedCh
	svc.status = "stopping"
	s.mu.Unlock()

	if prevStatus == "running" && port > 0 && supervisor.SupportsGracefulUnload(family) && processIdentityMatches(pid, ticks) {
		supervisor.UnloadEngine(context.Background(), family, fmt.Sprintf("http://127.0.0.1:%d", port), exitedCh)
	}
	terminateServiceTree(pid, ticks, exitedCh, defaultGracefulStopWait)
	if exitedCh != nil {
		select {
		case <-exitedCh:
		case <-time.After(3 * time.Second):
		}
	}
	s.httpClient.CloseIdleConnections()

	s.mu.Lock()
	svc.status = "stopped"
	s.unregisterLiveLocked(svc.id)
	s.mu.Unlock()
	return nil
}

// StopOwned stops every tracked starting or running service owned by this supervisor.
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
}

// RemoveStopped removes a stopped or exited service from tracking and deletes its directory.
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
	if (svc.status != "stopped" && svc.status != "exited") || (svc.exitedCh != nil && !channelClosed(svc.exitedCh)) || processIdentityMatches(svc.pid, svc.startTicks) {
		s.mu.Unlock()
		return fmt.Errorf("service %s is still live", serviceID)
	}
	dir := svc.dir
	delete(s.services, serviceID)
	s.unregisterLiveLocked(serviceID)
	s.mu.Unlock()
	return removeMatrixDirectChild(s.root, dir)
}

func terminateServiceTree(pid int, startTicks int64, exitedCh <-chan struct{}, gracefulTimeout time.Duration) {
	if pid <= 0 || startTicks <= 0 {
		return
	}
	root := proctree.Identity{PID: int64(pid), StartTicks: startTicks}
	ops := proctree.FreshOps()

	rootTicks, rootErr := proctree.StartTicks(root.PID)
	rootAlive := rootErr == nil && rootTicks == startTicks
	if !rootAlive && !errors.Is(rootErr, os.ErrNotExist) {
		return
	}

	var ownedGroup int64
	selfGroup, selfGroupErr := proctree.ReadGroup(int64(os.Getpid()))
	if rootAlive {
		if g, err := proctree.ReadGroup(root.PID); err == nil && g == root.PID && (selfGroupErr != nil || g != selfGroup) {
			ownedGroup = g
		}
	} else if selfGroupErr == nil && root.PID != selfGroup {
		ownedGroup = root.PID
	}

	workers := refreshLiveWorkers(ops, root, ownedGroup, nil)
	if !rootAlive && len(workers) == 0 {
		return
	}

	signalWorkers := func(live []proctree.Identity, sig os.Signal, signaled map[proctree.Identity]bool) {
		for i := len(live) - 1; i >= 0; i-- {
			w := live[i]
			if signaled != nil && signaled[w] {
				continue
			}
			if same, err := ops.SameProcess(w); err == nil && same {
				_ = proctree.SignalPID(w.PID, sig)
			}
			if signaled != nil {
				signaled[w] = true
			}
		}
	}
	signalGroupKill := func() {
		if ownedGroup <= 0 {
			return
		}
		curTicks, err := proctree.StartTicks(root.PID)
		if (err == nil && curTicks == startTicks) || errors.Is(err, os.ErrNotExist) {
			_ = proctree.SignalGroup(ownedGroup, os.Kill)
		}
	}
	rootGone := func() bool {
		if exitedCh != nil {
			return channelClosed(exitedCh)
		}
		return !processIdentityMatches(pid, startTicks)
	}
	waitTreeGone := func(timeout time.Duration, tracked []proctree.Identity, onLive func([]proctree.Identity, int)) ([]proctree.Identity, bool) {
		deadline := time.Now().Add(timeout)
		const pollInterval = 25 * time.Millisecond
		watchExit := exitedCh
		if channelClosed(watchExit) {
			watchExit = nil
		}
		for attempt := 0; ; attempt++ {
			tracked = refreshLiveWorkers(ops, root, ownedGroup, tracked)
			if rootGone() && len(tracked) == 0 {
				return nil, true
			}
			if onLive != nil {
				onLive(tracked, attempt)
			}
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return tracked, false
			}
			timer := time.NewTimer(min(remaining, pollInterval))
			select {
			case <-watchExit:
				timer.Stop()
				watchExit = nil
			case <-timer.C:
			}
		}
	}

	signaledTerm := make(map[proctree.Identity]bool, len(workers))
	signalWorkers(workers, syscall.SIGTERM, signaledTerm)
	if processIdentityMatches(pid, startTicks) {
		_ = proctree.SignalPID(root.PID, syscall.SIGTERM)
	}
	var gone bool
	workers, gone = waitTreeGone(gracefulTimeout, workers, func(live []proctree.Identity, _ int) {
		signalWorkers(live, syscall.SIGTERM, signaledTerm)
	})
	if gone {
		return
	}

	killTree := func(live []proctree.Identity) {
		signalWorkers(live, os.Kill, nil)
		if processIdentityMatches(pid, startTicks) {
			_ = proctree.SignalPID(root.PID, os.Kill)
		}
		signalGroupKill()
	}
	workers = refreshLiveWorkers(ops, root, ownedGroup, workers)
	killTree(workers)
	_, _ = waitTreeGone(2*time.Second, workers, func(live []proctree.Identity, attempt int) {
		if attempt > 0 {
			killTree(live)
		}
	})
}

func refreshLiveWorkers(ops proctree.Ops, root proctree.Identity, ownedGroup int64, tracked []proctree.Identity) []proctree.Identity {
	if workers, err := ops.DiscoverWorkers(root, ownedGroup, tracked, ownedGroup > 0); err == nil {
		return workers
	}
	var alive []proctree.Identity
	for _, w := range tracked {
		if same, err := ops.SameProcess(w); err == nil && same {
			alive = append(alive, w)
		}
	}
	return alive
}

func waitProcessGone(pid int, startTicks int64, exitedCh <-chan struct{}, timeout time.Duration) bool {
	if exitedCh != nil {
		if timeout <= 0 {
			return channelClosed(exitedCh)
		}
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-exitedCh:
			return true
		case <-timer.C:
			return false
		}
	}
	deadline := time.Now().Add(timeout)
	for {
		if !processIdentityMatches(pid, startTicks) {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func channelClosed(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func processIdentityMatches(pid int, ticks int64) bool {
	if pid <= 0 || ticks <= 0 {
		return false
	}
	cur, err := platforms.ProcessStartTicks(pid)
	return err == nil && cur == ticks
}

func (s *ServiceSupervisor) allocatePortLocked(preferred int) (int, error) {
	active := make(map[int]bool, len(s.services)+len(s.reserved))
	for p := range s.reserved {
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
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

func allocateFreeLoopbackPort() (int, error) {
	for port := defaultStartPort; port <= 65535; port++ {
		if isLoopbackPortAvailable(port) {
			return port, nil
		}
	}
	return 0, errors.New("no free loopback port")
}

func mergeProcessEnv(family string, raw any) []string {
	var overrides map[string]string
	if rawMap := asMap(raw); len(rawMap) > 0 {
		overrides = make(map[string]string, len(rawMap))
		for k, v := range rawMap {
			if str, ok := v.(string); ok {
				overrides[k] = str
			}
		}
	}
	return supervisor.SanitizeProcessEnv(supervisor.EnvOptions{
		Overrides: overrides, Family: family, LANAccess: false, ApplyFastStart: true,
	})
}

func randomHex16() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
