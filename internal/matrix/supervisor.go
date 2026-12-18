package matrix

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
)

const (
	defaultReadyTimeout     = 180 * time.Second
	defaultProbeInterval    = 250 * time.Millisecond
	defaultGracefulStopWait = 5 * time.Second
	defaultStartPort        = 48857
	strataUnloadTimeout     = 2 * time.Second
)

// ServiceEndpoint describes a running managed service owned by ServiceSupervisor.
type ServiceEndpoint struct {
	ServiceID   string
	URL         string
	ServerPID   int
	StartTicks  int64
	ServedModel string
	LogPath     string
}

type managedService struct {
	id         string
	dir        string
	logPath    string
	port       int
	pid        int
	startTicks int64
	status     string
	served     string
	cmd        *exec.Cmd
	exitedCh   chan struct{}
	exitCode   *int
	record     map[string]any
}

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
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: &http.Transport{
				Proxy:                 nil,
				DisableKeepAlives:     false,
				MaxIdleConnsPerHost:   2,
				ResponseHeaderTimeout: 1500 * time.Millisecond,
			},
		},
		services: make(map[string]*managedService),
		reserved: make(map[int]bool),
	}
	sup.loadReceipts()
	return sup, nil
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
	ready, served, reason := s.waitForReady(ctx, svc)
	if !ready {
		if reason == "cancelled" {
			_ = s.Stop(svc.id)
			return ServiceEndpoint{}, context.Canceled
		}
		_ = s.Stop(svc.id)
		if reason == "timeout" {
			return ServiceEndpoint{}, errors.New("startup_timeout")
		}
		return ServiceEndpoint{}, errors.New("engine_start_failed")
	}
	s.mu.Lock()
	svc.status = "running"
	svc.served = served
	svc.record["status"] = "running"
	svc.record["state"] = "running"
	if served != "" {
		svc.record["served_model"] = served
	}
	s.registerLiveServiceLocked(svc)
	ep := ServiceEndpoint{
		ServiceID:   svc.id,
		URL:         fmt.Sprintf("http://127.0.0.1:%d", svc.port),
		ServerPID:   svc.pid,
		StartTicks:  svc.startTicks,
		ServedModel: svc.served,
		LogPath:     svc.logPath,
	}
	s.mu.Unlock()
	return ep, nil
}

// IsHealthy reports whether ep refers to an active, unexited managed service whose process
// identity matches and whose loopback HTTP readiness probe responds OK.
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

	if exitedCh != nil {
		select {
		case <-exitedCh:
			return false
		default:
		}
	}
	if !processIdentityMatches(pid, ticks) {
		return false
	}
	var healthUnsupported bool
	ready, _ := s.probeOnce(ctx, port, 1500*time.Millisecond, &healthUnsupported)
	if !ready {
		return false
	}
	if exitedCh != nil {
		select {
		case <-exitedCh:
			return false
		default:
		}
	}
	return processIdentityMatches(pid, ticks)
}

func (s *ServiceSupervisor) startProcess(ctx context.Context, params map[string]any) (*managedService, error) {
	sid := randomHex16()
	serviceDir := filepath.Join(s.root, sid)
	if err := os.Mkdir(serviceDir, 0o755); err != nil {
		return nil, err
	}

	var plan map[string]any
	if p, ok := params["plan"].(map[string]any); ok && p != nil {
		plan = p
	}
	preferredPort := 0
	if p, ok := strictInt64(params["port"]); ok && p > 0 {
		preferredPort = int(p)
	} else if plan != nil {
		if u, err := url.Parse(asString(plan["endpoint"])); err == nil && u.Port() != "" {
			if p, pErr := strconv.Atoi(u.Port()); pErr == nil {
				preferredPort = p
			}
		}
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
		plan, err = preparation.PrepareServicePlan(ctx, params, serviceDir, port)
		if err != nil {
			return nil, err
		}
	}
	extraArgs, _ := asStringSlice(params["extra_args"])
	family := asString(plan["family"])
	if family == "" {
		family = asString(params["engine_family"])
	}
	applied, err := preparation.ApplyServiceParams(plan, serviceDir, preparation.ServiceApplyParams{
		Family:    family,
		LANAccess: false,
		GPULayers: optionalInt(params["gpu_layers"]),
		ExtraArgs: extraArgs,
		Port:      port,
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
	if wd := asString(applied["working_directory"]); wd != "" {
		cmd.Dir = wd
	}
	cmd.Env = mergeProcessEnv(family, applied["environment"])
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	configureServiceCmd(cmd)

	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, err
	}
	_ = logFile.Close()

	pid := cmd.Process.Pid
	ticks, tErr := platforms.ProcessStartTicks(pid)
	exitedCh := make(chan struct{})
	svc := &managedService{
		id:         sid,
		dir:        serviceDir,
		logPath:    logPath,
		port:       port,
		pid:        pid,
		startTicks: ticks,
		status:     "starting",
		cmd:        cmd,
		exitedCh:   exitedCh,
		record: map[string]any{
			"service_id":  sid,
			"status":      "starting",
			"state":       "starting",
			"pid":         pid,
			"start_ticks": ticks,
			"port":        port,
			"endpoint":    asString(applied["endpoint"]),
			"log_path":    logPath,
			"family":      family,
			"started_at":  nowISO(time.Now),
		},
	}

	cleanupPort = false
	s.mu.Lock()
	delete(s.reserved, port)
	s.services[sid] = svc
	s.registerLiveServiceLocked(svc)
	s.mu.Unlock()

	go s.watchExit(svc, cmd, exitedCh)
	if tErr != nil {
		<-exitedCh
		return nil, errors.New("engine_start_failed")
	}
	return svc, nil
}

func (s *ServiceSupervisor) watchExit(svc *managedService, cmd *exec.Cmd, exitedCh chan struct{}) {
	waitErr := cmd.Wait()
	code := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = -1
		}
	}
	s.mu.Lock()
	svc.exitCode = &code
	svc.record["exit_code"] = code
	if svc.status == "starting" || svc.status == "running" {
		svc.status = "exited"
		svc.record["status"] = "exited"
		svc.record["state"] = "exited"
		svc.record["finished_at"] = nowISO(time.Now)
	}
	s.unregisterLiveServiceLocked(svc.id)
	s.mu.Unlock()
	close(exitedCh)
}

// Stop gracefully terminates the verified service process tree and updates in-memory state.
func (s *ServiceSupervisor) Stop(serviceID string) error {
	s.mu.Lock()
	svc := s.services[serviceID]
	if svc == nil || svc.status == "stopped" {
		s.mu.Unlock()
		return nil
	}
	prevStatus := svc.status
	family := asString(svc.record["family"])
	port := svc.port
	svc.status = "stopping"
	svc.record["status"] = "stopping"
	svc.record["state"] = "stopping"
	pid, ticks, exitedCh := svc.pid, svc.startTicks, svc.exitedCh
	s.mu.Unlock()

	if prevStatus == "running" && port > 0 && isStrataFamily(family) && processIdentityMatches(pid, ticks) {
		s.bestEffortStrataUnload(port, exitedCh)
	}

	reason := terminateServiceTree(pid, ticks, exitedCh, defaultGracefulStopWait)
	if exitedCh != nil {
		select {
		case <-exitedCh:
		case <-time.After(3 * time.Second):
		}
	}
	s.httpClient.CloseIdleConnections()

	s.mu.Lock()
	svc.status = "stopped"
	svc.record["status"] = "stopped"
	svc.record["state"] = "stopped"
	if reason != "" {
		svc.record["forced_termination_reason"] = reason
	}
	svc.record["finished_at"] = nowISO(time.Now)
	s.unregisterLiveServiceLocked(svc.id)
	s.mu.Unlock()
	return nil
}

// StopOwned stops every tracked starting or running service owned by this supervisor.
func (s *ServiceSupervisor) StopOwned() {
	s.mu.Lock()
	ids := make([]string, 0, len(s.services))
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

// RemoveStopped removes a stopped or exited service from tracking and deletes its state directory.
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
	if svc.status != "stopped" && svc.status != "exited" {
		s.mu.Unlock()
		return fmt.Errorf("service %s is still %s", serviceID, svc.status)
	}
	if svc.exitedCh != nil {
		select {
		case <-svc.exitedCh:
		default:
			s.mu.Unlock()
			return fmt.Errorf("service %s process has not exited", serviceID)
		}
	}
	if processIdentityMatches(svc.pid, svc.startTicks) {
		s.mu.Unlock()
		return fmt.Errorf("service %s process is still live", serviceID)
	}
	dir := svc.dir
	delete(s.services, serviceID)
	s.unregisterLiveServiceLocked(serviceID)
	s.mu.Unlock()
	if dir == "" {
		return nil
	}
	return removeMatrixDirectChild(s.root, dir)
}

func isStrataFamily(family string) bool {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "strata", "polystrata", "polystrata-server":
		return true
	default:
		return false
	}
}

func (s *ServiceSupervisor) bestEffortStrataUnload(port int, exitedCh <-chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), strataUnloadTimeout)
	defer cancel()
	if exitedCh != nil {
		done := make(chan struct{})
		defer close(done)
		go func() {
			select {
			case <-exitedCh:
				cancel()
			case <-done:
			}
		}()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/unload", port), nil)
	if err != nil {
		return
	}
	client := &http.Client{
		Timeout: strataUnloadTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			Proxy:                 nil,
			DisableKeepAlives:     true,
			ResponseHeaderTimeout: strataUnloadTimeout,
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}
