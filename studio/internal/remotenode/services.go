package remotenode

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/preparation"
	"inferyard/internal/provisioning"
	"inferyard/internal/redaction"
	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/remote"
)

const (
	servicesDirName         = "services"
	defaultStopTimeout      = 5 * time.Second
	stopPollInterval        = 10 * time.Millisecond
	forceKillWaitTimeout    = 2 * time.Second
	defaultServicePortStart = 48857
	defaultReadyTimeout     = 180 * time.Second
	defaultProbeInterval    = 75 * time.Millisecond
	defaultMemoryInterval   = 3 * time.Second
	memoryDeltaThreshold    = 16 * 1024 * 1024
	memoryCmdTimeout        = 1500 * time.Millisecond
)

var (
	ErrServiceNotFound         = errors.New("unknown service_id")
	ErrProcessIdentityMismatch = errors.New("service process identity mismatch or unavailable")
	safeIDPattern              = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	servicePlanStringKeys      = []string{"installation", "runtime_receipt", "engine_path", "engine", "model_path", "model", "engine_family"}
	loopbackProbeClient        = &http.Client{
		Transport: &http.Transport{Proxy: nil, MaxIdleConns: 4, MaxIdleConnsPerHost: 2, IdleConnTimeout: 5 * time.Second, TLSHandshakeTimeout: 2 * time.Second},
	}
)

type ServiceRecord struct {
	ServiceID               string          `json:"service_id"`
	Status                  string          `json:"status"`
	State                   string          `json:"state"`
	PID                     int64           `json:"pid"`
	StartTicks              int64           `json:"start_ticks"`
	Port                    int             `json:"port"`
	RequestedPort           int             `json:"requested_port,omitempty"`
	LogPath                 string          `json:"log_path,omitempty"`
	StartedAt               string          `json:"started_at,omitempty"`
	FinishedAt              *string         `json:"finished_at,omitempty"`
	EndpointURL             string          `json:"endpoint_url,omitempty"`
	Endpoint                string          `json:"endpoint,omitempty"`
	Model                   string          `json:"model,omitempty"`
	ModelName               string          `json:"model_name,omitempty"`
	Engine                  string          `json:"engine,omitempty"`
	EngineName              string          `json:"engine_name,omitempty"`
	EnginePath              string          `json:"engine_path,omitempty"`
	Family                  string          `json:"family,omitempty"`
	Adapter                 string          `json:"adapter,omitempty"`
	ContextSize             *int            `json:"context_size,omitempty"`
	LanAccess               bool            `json:"lan_access,omitempty"`
	GPULayers               *int            `json:"gpu_layers,omitempty"`
	Threads                 *int            `json:"threads,omitempty"`
	ExtraArgs               []string        `json:"extra_args,omitempty"`
	Command                 json.RawMessage `json:"command,omitempty"`
	ReadyTimeout            float64         `json:"ready_timeout,omitempty"`
	ServedModel             string          `json:"served_model,omitempty"`
	MemoryBytes             *int64          `json:"memory_bytes,omitempty"`
	ExitCode                *int            `json:"exit_code,omitempty"`
	Crashed                 bool            `json:"crashed"`
	Error                   string          `json:"error,omitempty"`
	LogTail                 []string        `json:"log_tail,omitempty"`
	ForcedTerminationReason *string         `json:"forced_termination_reason,omitempty"`
}

type ReceiptStoreOptions struct {
	StateDir     string
	AllowedPorts []int
	Ops          proctree.Ops
	SignalPID    func(pid int64, sig os.Signal) error
	StopTimeout  time.Duration
	DBRef        *agentDBRef
}

type ReceiptStore struct {
	stateDir     string
	dbRef        *agentDBRef
	allowedPorts map[int]struct{}
	ops          proctree.Ops
	signalPID    func(pid int64, sig os.Signal) error
	stopTimeout  time.Duration
}

func NewReceiptStore(opts ReceiptStoreOptions) *ReceiptStore {
	allowed := make(map[int]struct{}, len(opts.AllowedPorts))
	for _, p := range opts.AllowedPorts {
		if p >= 1 && p <= 65535 {
			allowed[p] = struct{}{}
		}
	}
	sigFn := opts.SignalPID
	if sigFn == nil {
		sigFn = proctree.SignalPID
	}
	return &ReceiptStore{stateDir: opts.StateDir, dbRef: opts.DBRef, allowedPorts: allowed, ops: opts.Ops, signalPID: sigFn, stopTimeout: durationOr(opts.StopTimeout, defaultStopTimeout)}
}

func (s *ReceiptStore) withDB(create bool, fn func(context.Context, *agentDB) error) error {
	if s == nil {
		return nil
	}
	return withAgentDBCtx(s.dbRef, s.stateDir, create, func(ctx context.Context, db *agentDB) error {
		if db == nil {
			return nil
		}
		return fn(ctx, db)
	})
}

func (s *ReceiptStore) UpsertService(rec ServiceRecord) error {
	rec.Endpoint, rec.State = cmp.Or(rec.Endpoint, resolveServiceEndpoint(rec)), cmp.Or(rec.State, rec.Status)
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return s.withDB(true, func(ctx context.Context, db *agentDB) error {
		return db.execWrite(ctx, `INSERT INTO remote_services (service_id, receipt_json, status, port, updated_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(service_id) DO UPDATE SET receipt_json = excluded.receipt_json, status = excluded.status, port = excluded.port, updated_at = excluded.updated_at;`,
			rec.ServiceID, string(raw), rec.Status, rec.Port, agentDBNowUTC())
	})
}
func (s *ReceiptStore) readServiceReceipt(serviceID string) (ServiceRecord, error) {
	var rec ServiceRecord
	var ok bool
	_ = s.withDB(false, func(ctx context.Context, db *agentDB) error {
		rec, ok, _ = db.GetRemoteService(ctx, serviceID)
		return nil
	})
	if !ok {
		return ServiceRecord{}, ErrServiceNotFound
	}
	return rec, nil
}
func (s *ReceiptStore) ListServices() []ServiceRecord {
	var records []ServiceRecord
	_ = s.withDB(false, func(ctx context.Context, db *agentDB) error {
		records, _ = db.queryServices(ctx, `SELECT service_id, receipt_json FROM remote_services ORDER BY service_id ASC;`)
		return nil
	})
	for i, rec := range records {
		records[i] = s.reconcileLiveStatus(rec)
	}
	return records
}
func (s *ReceiptStore) AdoptedServices() []remote.AdoptedServiceInfo {
	var out []remote.AdoptedServiceInfo
	for _, rec := range s.ListServices() {
		if (rec.Status == "running" || rec.Status == "starting") && s.isLiveIdentity(rec.PID, rec.StartTicks) {
			out = append(out, remote.AdoptedServiceInfo{ServiceID: rec.ServiceID, PID: rec.PID, StartTicks: rec.StartTicks, Port: rec.Port, Endpoint: resolveServiceEndpoint(rec)})
		}
	}
	return out
}

func (s *ReceiptStore) GetService(serviceID string) (ServiceRecord, error) {
	id := strings.TrimSpace(serviceID)
	if !validServiceID(id) {
		return ServiceRecord{}, ErrServiceNotFound
	}
	rec, err := s.readServiceReceipt(id)
	if err != nil {
		return ServiceRecord{}, err
	}
	return s.reconcileLiveStatus(rec), nil
}

func (s *ReceiptStore) AllowsTunnelPort(port int, serviceID string) bool {
	if port < 1 || port > 65535 {
		return false
	}
	if _, ok := s.allowedPorts[port]; ok {
		return true
	}
	targetID := strings.TrimSpace(serviceID)
	var cands []ServiceRecord
	_ = s.withDB(false, func(ctx context.Context, db *agentDB) error {
		cands, _ = db.queryServices(ctx, `SELECT service_id, receipt_json FROM remote_services WHERE port = ? AND status IN ('', 'starting', 'running') ORDER BY service_id ASC;`, port)
		return nil
	})
	for _, rec := range cands {
		if (targetID == "" || rec.ServiceID == targetID) && (rec.Status == "" || rec.Status == "running" || rec.Status == "starting") && s.isLiveIdentity(rec.PID, rec.StartTicks) {
			return true
		}
	}
	return false
}

func (s *ReceiptStore) StopService(ctx context.Context, serviceID string, timeout time.Duration) (ServiceRecord, error) {
	id := strings.TrimSpace(serviceID)
	if !validServiceID(id) {
		return ServiceRecord{}, ErrServiceNotFound
	}
	rec, err := s.readServiceReceipt(id)
	if err != nil {
		return ServiceRecord{}, err
	}
	if !s.isLiveIdentity(rec.PID, rec.StartTicks) {
		return ServiceRecord{}, ErrProcessIdentityMismatch
	}
	if rec.Status == "running" && rec.Port > 0 && supervisor.SupportsGracefulUnload(rec.Family) {
		supervisor.UnloadEngine(ctx, rec.Family, loopbackPortEndpoint(rec.Port), nil)
	}
	if err := s.terminateVerifiedProcess(ctx, rec.PID, rec.StartTicks, durationOr(timeout, s.stopTimeout), nil); err != nil {
		return ServiceRecord{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	rec.Status, rec.State, rec.Crashed, rec.FinishedAt = "stopped", "stopped", false, &now
	return rec, s.UpsertService(rec)
}

func (s *ReceiptStore) isLiveIdentity(pid, startTicks int64) bool {
	same, err := s.ops.SameProcess(proctree.Identity{PID: pid, StartTicks: startTicks})
	return pid > 0 && startTicks > 0 && err == nil && same
}

func (s *ReceiptStore) reconcileLiveStatus(rec ServiceRecord) ServiceRecord {
	if rec.Status == "" || rec.Status == "running" || rec.Status == "starting" || rec.Status == "stopping" {
		if !s.isLiveIdentity(rec.PID, rec.StartTicks) {
			next := "exited"
			if rec.Status == "stopping" {
				next = "stopped"
			}
			rec.Status, rec.State = next, next
			return rec
		}
		rec.Status = cmp.Or(rec.Status, "running")
	}
	rec.State = cmp.Or(rec.State, rec.Status)
	return rec
}

func (s *ReceiptStore) terminateVerifiedProcess(ctx context.Context, pid, ticks int64, timeout time.Duration, exited <-chan struct{}) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if isClosedChan(exited) || !s.isLiveIdentity(pid, ticks) {
		return nil
	}
	root, readGroup := proctree.Identity{PID: pid, StartTicks: ticks}, s.ops.ReadGroup
	if readGroup == nil {
		readGroup = proctree.ReadGroup
	}
	var pgid int64
	if g, err := readGroup(pid); err == nil && g == pid {
		pgid = g
	}
	beforeWorkers, _ := s.ops.DiscoverWorkers(root, pgid, nil, false)
	forced := false
	if err := s.signalPID(pid, syscall.SIGTERM); err != nil {
		if !isClosedChan(exited) && s.isLiveIdentity(pid, ticks) {
			return fmt.Errorf("signal service pid %d: %w", pid, err)
		}
	} else if !s.waitUntilExited(ctx, pid, ticks, timeout, exited) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !isClosedChan(exited) && s.isLiveIdentity(pid, ticks) {
			forced = true
			if err := s.signalPID(pid, os.Kill); err != nil && !isClosedChan(exited) && s.isLiveIdentity(pid, ticks) {
				return fmt.Errorf("kill service pid %d: %w", pid, err)
			}
			if !s.waitUntilExited(ctx, pid, ticks, forceKillWaitTimeout, exited) {
				return errors.New("service_stop_timeout")
			}
		}
	}
	afterWorkers, _ := s.ops.DiscoverWorkers(root, pgid, beforeWorkers, true)
	seen, workers := map[int64]struct{}{}, []proctree.Identity(nil)
	for _, w := range append(beforeWorkers, afterWorkers...) {
		if _, dup := seen[w.PID]; !dup && w.PID != root.PID && s.isLiveIdentity(w.PID, w.StartTicks) {
			seen[w.PID], workers = struct{}{}, append(workers, w)
		}
	}
	if len(workers) == 0 {
		return nil
	}
	sig, waitLimit := os.Signal(syscall.SIGTERM), time.Second
	if forced {
		sig, waitLimit = os.Kill, forceKillWaitTimeout
	}
	for _, pass := range []struct {
		sgn os.Signal
		lim time.Duration
	}{{sig, waitLimit}, {os.Kill, time.Second}} {
		for _, w := range workers {
			_ = s.signalPID(w.PID, pass.sgn)
		}
		deadline, alive := time.Now().Add(pass.lim), make([]bool, len(workers))
		var wg sync.WaitGroup
		for i, w := range workers {
			wg.Go(func() {
				alive[i] = !s.waitUntilExited(ctx, w.PID, w.StartTicks, time.Until(deadline), nil) && s.isLiveIdentity(w.PID, w.StartTicks)
			})
		}
		wg.Wait()
		next := workers[:0]
		for i, ok := range alive {
			if ok {
				next = append(next, workers[i])
			}
		}
		if workers = next; len(workers) == 0 {
			break
		}
	}
	return nil
}

func (s *ReceiptStore) waitUntilExited(ctx context.Context, pid, ticks int64, limit time.Duration, exited <-chan struct{}) bool {
	if isClosedChan(exited) || !s.isLiveIdentity(pid, ticks) {
		return true
	}
	if limit <= 0 {
		return false
	}
	deadline, ticker := time.NewTimer(limit), time.NewTicker(stopPollInterval)
	defer deadline.Stop()
	defer ticker.Stop()
	for {
		select {
		case <-exited:
			return true
		case <-ctx.Done():
			return isClosedChan(exited)
		case <-deadline.C:
			return isClosedChan(exited) || !s.isLiveIdentity(pid, ticks)
		case <-ticker.C:
			if !s.isLiveIdentity(pid, ticks) {
				return true
			}
		}
	}
}

func isClosedChan(ch <-chan struct{}) bool {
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

// --- ServiceManager & single-truth lifecycle watcher ---

type servicePlanResult struct {
	preparation.ServePlan
	ExtraArgs          []string
	Command            json.RawMessage
	Engine, EnginePath string
}

type managedService struct {
	mu                           sync.Mutex
	record                       ServiceRecord
	cmd                          *exec.Cmd
	exited, monitorDone, settled chan struct{}
	settledClosed                bool
	probeCancel                  context.CancelFunc
	stopping, timingOut, removed bool
}

func (ms *managedService) markSettledLocked() {
	if ms.settled != nil && !ms.settledClosed {
		ms.settledClosed = true
		close(ms.settled)
	}
}

type ServiceManager struct {
	stateDir      string
	receipts      *ReceiptStore
	onEvent       func(remote.ControlV2Frame)
	assetOpMu     *sync.RWMutex
	mu            sync.Mutex
	closed        bool
	reservedPorts map[int]struct{}
	managed       map[string]*managedService
	adopted       map[string]context.CancelFunc
	probeWG       sync.WaitGroup
}

func (m *ServiceManager) Close() {
	m.mu.Lock()
	m.closed = true
	var cancels []context.CancelFunc
	for _, ms := range m.managed {
		if ms.probeCancel != nil {
			cancels = append(cancels, ms.probeCancel)
		}
	}
	for id, cancel := range m.adopted {
		cancels = append(cancels, cancel)
		delete(m.adopted, id)
	}
	m.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	m.probeWG.Wait()
}

func (m *ServiceManager) List() []ServiceRecord {
	records := m.receipts.ListServices()
	m.mu.Lock()
	if !m.closed {
		for _, rec := range records {
			if (rec.Status != "starting" && rec.Status != "running") || m.managed[rec.ServiceID] != nil || m.adopted[rec.ServiceID] != nil {
				continue
			}
			watchCtx, cancel := context.WithCancel(context.Background())
			m.adopted[rec.ServiceID] = cancel
			r := rec
			timeout := defaultReadyTimeout
			if r.ReadyTimeout > 0 {
				timeout = time.Duration(r.ReadyTimeout * float64(time.Second))
			}
			if startedAt, err := time.Parse(time.RFC3339Nano, r.StartedAt); err == nil {
				timeout = max(50*time.Millisecond, timeout-max(time.Duration(0), time.Since(startedAt)))
			}
			m.probeWG.Go(func() {
				defer func() { m.mu.Lock(); delete(m.adopted, r.ServiceID); m.mu.Unlock() }()
				m.watchServiceLifecycle(watchCtx, nil, r, timeout)
			})
		}
	}
	m.mu.Unlock()
	return records
}

type parsedServiceStart struct {
	serviceID          string
	lanAccess, formal  bool
	requestedPort      int
	readyTimeout       time.Duration
	gpuLayers, threads *int
	extraArgs          []string
}

func (m *ServiceManager) Start(ctx context.Context, params map[string]any) (ServiceRecord, *remote.RPCError) {
	if m.assetOpMu != nil {
		m.assetOpMu.RLock()
		defer m.assetOpMu.RUnlock()
	}
	parsed, rpcErr := parseServiceStartParams(params)
	if rpcErr != nil {
		return ServiceRecord{}, rpcErr
	}
	serviceDir, port, rpcErr := m.reserveServiceSlot(parsed)
	if rpcErr != nil {
		return ServiceRecord{}, rpcErr
	}
	plan, rpcErr := prepareServicePlanDirect(ctx, params, parsed, serviceDir, port)
	if rpcErr != nil {
		m.releaseServiceSlot(port, serviceDir)
		return ServiceRecord{}, rpcErr
	}
	return m.launchPreparedService(parsed, params, serviceDir, port, plan)
}

func parseServiceStartParams(params map[string]any) (parsedServiceStart, *remote.RPCError) {
	if params == nil {
		return parsedServiceStart{}, rpcErrInvalid("params must be an object")
	}
	if _, ok1 := params["plan"]; ok1 || params["serve_plan"] != nil {
		return parsedServiceStart{}, rpcErrInvalid("pre-built serve plans are not accepted over RPC")
	}
	out := parsedServiceStart{readyTimeout: defaultReadyTimeout, serviceID: randomHexID(), extraArgs: []string{}}
	if rawID := params["service_id"]; rawID != nil {
		if id, ok := rawID.(string); !ok || !validServiceID(id) {
			return out, rpcErrInvalid("invalid or duplicate service_id")
		} else {
			out.serviceID = id
		}
	}
	parseBool := func(key, msg string, dst *bool) *remote.RPCError {
		if raw := params[key]; raw != nil {
			b, ok := raw.(bool)
			if !ok {
				return rpcErrInvalid(msg)
			}
			*dst = b
		}
		return nil
	}
	parseInt := func(key string, minVal, maxVal int, msg string) (*int, *remote.RPCError) {
		if raw := params[key]; raw != nil {
			v, ok := jsonNumberInt(raw)
			if !ok || v < minVal || (maxVal > 0 && v > maxVal) {
				return nil, rpcErrInvalid(msg)
			}
			return &v, nil
		}
		return nil, nil
	}
	if err := cmp.Or(parseBool("lan_access", "invalid_lan_access", &out.lanAccess), parseBool("formal", "invalid_formal", &out.formal)); err != nil {
		return out, err
	}
	if raw := params["ready_timeout"]; raw != nil {
		if f, ok := jsonNumberFloat(raw); !ok || f <= 0 {
			return out, rpcErrInvalid("invalid_ready_timeout")
		} else {
			out.readyTimeout = time.Duration(f * float64(time.Second))
		}
	}
	var rpcErr *remote.RPCError
	if p, err := parseInt("port", 0, 65535, "invalid service port"); err != nil {
		return out, err
	} else if p != nil {
		out.requestedPort = *p
	}
	if out.gpuLayers, rpcErr = parseInt("gpu_layers", -1, 0, "invalid_gpu_layers"); rpcErr != nil {
		return out, rpcErr
	}
	if out.threads, rpcErr = parseInt("threads", 1, 0, "invalid_threads"); rpcErr != nil {
		return out, rpcErr
	}
	if raw := params["extra_args"]; raw != nil {
		list, ok := extractStringSlice(raw)
		if !ok {
			return out, rpcErrInvalid("invalid_extra_args")
		}
		cleaned, err := preparation.SanitizeExtraArgsWithLAN(list, out.lanAccess)
		if err != nil {
			return out, rpcErrInvalid(sanitizeOrFallback(err.Error(), "invalid_extra_args"))
		}
		out.extraArgs = cleaned
	}
	return out, nil
}

func (m *ServiceManager) reserveServiceSlot(parsed parsedServiceStart) (string, int, *remote.RPCError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return "", 0, rpcErrFailed("service manager is closed")
	}
	var existsInDB bool
	_ = m.receipts.withDB(false, func(ctx context.Context, db *agentDB) error {
		existsInDB, _ = db.queryExists(ctx, `SELECT 1 FROM remote_services WHERE service_id = ? LIMIT 1;`, parsed.serviceID)
		return nil
	})
	if m.managed[parsed.serviceID] != nil || existsInDB {
		return "", 0, rpcErrInvalid("invalid or duplicate service_id")
	}
	servicesRoot := filepath.Join(m.stateDir, servicesDirName)
	if err := os.MkdirAll(servicesRoot, 0o700); err != nil {
		return "", 0, rpcErrFailed(err.Error())
	}
	serviceDir := filepath.Join(servicesRoot, parsed.serviceID)
	if _, err := os.Lstat(serviceDir); err == nil {
		return "", 0, rpcErrInvalid("invalid or duplicate service_id")
	}
	active := make(map[int]struct{}, len(m.reservedPorts)+8)
	for p := range m.reservedPorts {
		active[p] = struct{}{}
	}
	for _, rec := range m.receipts.ListServices() {
		if rec.Port > 0 && (rec.Status == "starting" || rec.Status == "running" || rec.Status == "stopping") {
			active[rec.Port] = struct{}{}
		}
	}
	port := parsed.requestedPort
	if port == 0 {
		var err error
		if port, err = allocateServicePort(active, parsed.lanAccess); err != nil {
			return "", 0, rpcErrFailed(err.Error())
		}
	} else if _, busy := active[port]; busy || !isServicePortAvailable(port, parsed.lanAccess) {
		return "", 0, rpcErrInvalid("service_port_in_use")
	}
	if err := os.Mkdir(serviceDir, 0o700); err != nil {
		return "", 0, rpcErrInvalid("invalid or duplicate service_id")
	}
	m.reservedPorts[port] = struct{}{}
	return serviceDir, port, nil
}

func (m *ServiceManager) releaseServiceSlot(port int, serviceDir string) {
	m.mu.Lock()
	delete(m.reservedPorts, port)
	m.mu.Unlock()
	_ = os.RemoveAll(serviceDir)
}

func markRecordExited(rec *ServiceRecord, errMsg string, exitCode *int) {
	now := time.Now().UTC().Format(time.RFC3339)
	rec.Status, rec.State, rec.Crashed, rec.FinishedAt = "exited", "exited", true, &now
	if exitCode != nil {
		rec.ExitCode = exitCode
	}
	if errMsg != "" {
		rec.Error = errMsg
	}
	rec.LogTail = sanitizedLogTail(rec.LogPath, 8)
}

func (m *ServiceManager) launchPreparedService(parsed parsedServiceStart, params map[string]any, serviceDir string, port int, plan servicePlanResult) (ServiceRecord, *remote.RPCError) {
	logPath := filepath.Join(serviceDir, "engine.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		m.releaseServiceSlot(port, serviceDir)
		return ServiceRecord{}, rpcErrFailed(err.Error())
	}
	cmd := exec.Command(plan.Argv[0], plan.Argv[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = plan.WorkingDirectory, logFile, logFile
	cmd.Env = supervisor.SanitizeProcessEnv(supervisor.EnvOptions{
		Base: os.Environ(), Overrides: plan.Environment, Family: cmp.Or(plan.Family, plan.Engine), LANAccess: parsed.lanAccess, ApplyFastStart: true,
	})
	configureDetachedServiceCmd(cmd)
	startErr := cmd.Start()
	_ = logFile.Close()
	if startErr != nil {
		m.releaseServiceSlot(port, serviceDir)
		return ServiceRecord{}, rpcErrFailed(startErr.Error())
	}
	pid := int64(cmd.Process.Pid)
	ticks, tickErr := proctree.StartTicks(pid)
	var ctxPtr *int
	if plan.ContextSize > 0 {
		v := int(plan.ContextSize)
		ctxPtr = &v
	}
	rec := ServiceRecord{
		ServiceID: parsed.serviceID, Status: "starting", State: "starting", PID: pid, StartTicks: ticks, Port: port, RequestedPort: parsed.requestedPort,
		LogPath: logPath, StartedAt: time.Now().UTC().Format(time.RFC3339), EndpointURL: plan.Endpoint, Endpoint: plan.Endpoint,
		Model: plan.ModelPath, ModelName: strings.TrimSpace(stringField(params, "model_name")), Engine: plan.Engine,
		EngineName: strings.TrimSpace(stringField(params, "engine_name")), EnginePath: plan.EnginePath, Family: plan.Family,
		Adapter: plan.Adapter, ContextSize: ctxPtr, LanAccess: parsed.lanAccess, GPULayers: parsed.gpuLayers, Threads: parsed.threads,
		ExtraArgs: plan.ExtraArgs, Command: plan.Command, ReadyTimeout: parsed.readyTimeout.Seconds(),
	}
	if tickErr != nil {
		_ = cmd.Wait()
		code := -1
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		markRecordExited(&rec, "engine_start_failed", &code)
		_ = m.receipts.UpsertService(rec)
		m.mu.Lock()
		delete(m.reservedPorts, port)
		m.mu.Unlock()
		m.emitServiceEvent(remote.EventServiceExited, rec)
		return rec, nil
	}
	if err := m.receipts.UpsertService(rec); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		m.releaseServiceSlot(port, serviceDir)
		return ServiceRecord{}, rpcErrFailed(err.Error())
	}
	probeCtx, probeCancel := context.WithCancel(context.Background())
	ms := &managedService{record: rec, cmd: cmd, exited: make(chan struct{}), monitorDone: make(chan struct{}), settled: make(chan struct{}), probeCancel: probeCancel}
	m.mu.Lock()
	delete(m.reservedPorts, port)
	m.managed[parsed.serviceID] = ms
	m.mu.Unlock()
	m.emitServiceEvent(remote.EventServiceUpdated, rec)
	go m.monitorManagedExit(ms)
	m.probeWG.Go(func() { m.watchServiceLifecycle(probeCtx, ms, rec, parsed.readyTimeout) })
	return rec, nil
}

func (m *ServiceManager) monitorManagedExit(ms *managedService) {
	defer close(ms.monitorDone)
	_ = ms.cmd.Wait()
	code := -1
	if ms.cmd != nil && ms.cmd.ProcessState != nil {
		code = ms.cmd.ProcessState.ExitCode()
	}
	close(ms.exited)
	ms.mu.Lock()
	ms.record.ExitCode = &code
	if ms.timingOut || ms.stopping || ms.record.Status == "exited" || ms.record.Status == "stopped" {
		if !ms.removed {
			_ = m.receipts.UpsertService(ms.record)
		}
		ms.markSettledLocked()
		ms.mu.Unlock()
		return
	}
	cancelProbe, errMsg := ms.probeCancel, ms.record.Error
	if errMsg == "" {
		errMsg = "engine_start_failed"
		if ms.record.Status == "running" {
			errMsg = "engine_exited"
		}
	}
	markRecordExited(&ms.record, errMsg, &code)
	snap := ms.record
	_ = m.receipts.UpsertService(snap)
	ms.markSettledLocked()
	ms.mu.Unlock()
	if cancelProbe != nil {
		cancelProbe()
	}
	m.emitServiceEvent(remote.EventServiceExited, snap)
}

func (m *ServiceManager) mutateService(ms *managedService, serviceID, eventName string, settle bool, fn func(*ServiceRecord) bool) (ServiceRecord, bool) {
	if ms != nil {
		ms.mu.Lock()
		if !fn(&ms.record) {
			ms.mu.Unlock()
			return ServiceRecord{}, false
		}
		snap := ms.record
		_ = m.receipts.UpsertService(snap)
		if settle {
			ms.markSettledLocked()
		}
		ms.mu.Unlock()
		if eventName != "" {
			m.emitServiceEvent(eventName, snap)
		}
		return snap, true
	}
	rec, err := m.receipts.readServiceReceipt(serviceID)
	if err != nil || !fn(&rec) || m.receipts.UpsertService(rec) != nil {
		return ServiceRecord{}, false
	}
	if eventName != "" {
		m.emitServiceEvent(eventName, rec)
	}
	return rec, true
}

func (m *ServiceManager) watchServiceLifecycle(ctx context.Context, ms *managedService, rec ServiceRecord, timeout time.Duration) {
	pid, ticks, port := rec.PID, rec.StartTicks, rec.Port
	var exitedCh <-chan struct{}
	if ms != nil {
		exitedCh = ms.exited
	}
	isAlive := func(wantStatus string) bool {
		if ms == nil {
			return m.receipts.isLiveIdentity(pid, ticks)
		}
		if isClosedChan(ms.exited) {
			return false
		}
		ms.mu.Lock()
		defer ms.mu.Unlock()
		return ms.record.Status == wantStatus && !ms.stopping
	}
	updateRunning := func(fn func(*ServiceRecord) bool) (ServiceRecord, bool) {
		return m.mutateService(ms, rec.ServiceID, remote.EventServiceUpdated, false, func(r *ServiceRecord) bool {
			return r.Status == "running" && (ms == nil || !ms.stopping) && fn(r)
		})
	}
	var lastPushed *int64
	if rec.MemoryBytes != nil {
		v := *rec.MemoryBytes
		lastPushed = &v
	}
	if rec.Status == "starting" {
		ready, served, reason := supervisor.WaitForReady(ctx, loopbackProbeClient, supervisor.WaitReadyOptions{
			Endpoint: loopbackPortEndpoint(port), Timeout: timeout, Interval: defaultProbeInterval,
			AllowModelsFallback: true, FetchServedModel: true, ExitedCh: exitedCh,
			IsAlive: func() bool { return isAlive("starting") },
		})
		if ctx.Err() != nil {
			return
		}
		if !ready {
			timedOut := reason == "timeout"
			detail, preloadFailed := strings.CutPrefix(reason, supervisor.PreloadFailureReasonPrefix)
			errMsg := ""
			switch {
			case timedOut:
				errMsg = "startup_timeout"
			case preloadFailed:
				errMsg = sanitizeOrFallback("model_preload_failed: "+detail, "model_preload_failed")
			case ms != nil:
				return
			}
			if timedOut || preloadFailed {
				if ms != nil {
					ms.mu.Lock()
					if ms.record.Status != "starting" || ms.stopping {
						ms.mu.Unlock()
						return
					}
					ms.timingOut = true
					ms.mu.Unlock()
				}
				_ = m.receipts.terminateVerifiedProcess(context.Background(), pid, ticks, 2*time.Second, exitedCh)
				if ms != nil {
					ms.mu.Lock()
					ms.timingOut = false
					ms.mu.Unlock()
				}
			}
			m.mutateService(ms, rec.ServiceID, remote.EventServiceExited, true, func(r *ServiceRecord) bool {
				if r.Status == "stopped" || r.Status == "exited" || r.Status == "stopping" || (ms != nil && ms.stopping) {
					return false
				}
				if errMsg == "" && r.Error == "" {
					errMsg = "engine_start_failed"
					if r.Status == "running" {
						errMsg = "engine_exited"
					}
				}
				markRecordExited(r, errMsg, nil)
				return true
			})
			return
		}
		snap, ok := m.mutateService(ms, rec.ServiceID, remote.EventServiceUpdated, true, func(r *ServiceRecord) bool {
			if r.Status != "starting" || (ms != nil && ms.stopping) {
				return false
			}
			r.Status, r.State, r.ServedModel = "running", "running", cmp.Or(served, r.ServedModel)
			return true
		})
		if !ok && ms != nil {
			return
		}
		if snap.MemoryBytes != nil {
			v := *snap.MemoryBytes
			lastPushed = &v
		}
		for _, includeGPU := range []bool{false, true} {
			if includeGPU && !supervisor.HasNvidiaGPUQuery() {
				continue
			}
			if mem := supervisor.SampleVerifiedTreeMemoryBytes(ctx, m.receipts.ops, pid, ticks, includeGPU); mem != nil {
				v := *mem
				if _, changed := updateRunning(func(r *ServiceRecord) bool {
					if r.MemoryBytes != nil && *r.MemoryBytes == v {
						return false
					}
					r.MemoryBytes = &v
					return true
				}); changed {
					p := v
					lastPushed = &p
				}
			}
		}
	}
	for sleepWithContext(ctx, defaultMemoryInterval) {
		if !isAlive("running") {
			if ms == nil {
				m.mutateService(nil, rec.ServiceID, remote.EventServiceExited, false, func(r *ServiceRecord) bool {
					if r.Status == "stopped" || r.Status == "exited" {
						return false
					}
					markRecordExited(r, cmp.Or(r.Error, "engine_exited"), nil)
					return true
				})
			}
			return
		}
		served := supervisor.ProbeServedModel(ctx, loopbackProbeClient, loopbackPortEndpoint(port), memoryCmdTimeout)
		mem := supervisor.SampleVerifiedTreeMemoryBytes(ctx, m.receipts.ops, pid, ticks, true)
		updateRunning(func(r *ServiceRecord) bool {
			changed := false
			if served != "" && r.ServedModel == "" {
				r.ServedModel, changed = served, true
			}
			if mem != nil {
				v := *mem
				r.MemoryBytes = &v
				if lastPushed == nil || max(v-*lastPushed, *lastPushed-v) >= memoryDeltaThreshold {
					p := v
					lastPushed, changed = &p, true
				}
			}
			return changed
		})
	}
}

func (m *ServiceManager) Stop(ctx context.Context, serviceID string, timeout time.Duration) (ServiceRecord, error) {
	id := strings.TrimSpace(serviceID)
	m.mu.Lock()
	ms, adoptedCancel := m.managed[id], m.adopted[id]
	delete(m.adopted, id)
	m.mu.Unlock()
	if adoptedCancel != nil {
		adoptedCancel()
	}
	if ms == nil {
		rec, err := m.receipts.StopService(ctx, id, timeout)
		if err == nil {
			m.emitServiceEvent(remote.EventServiceUpdated, rec)
		}
		return rec, err
	}
	ms.mu.Lock()
	prevStatus, family, port, pid, ticks, cancelProbe := ms.record.Status, ms.record.Family, ms.record.Port, ms.record.PID, ms.record.StartTicks, ms.probeCancel
	ms.stopping, ms.record.Status, ms.record.State = true, "stopping", "stopping"
	_ = m.receipts.UpsertService(ms.record)
	ms.markSettledLocked()
	ms.mu.Unlock()
	if cancelProbe != nil {
		cancelProbe()
	}
	if !isClosedChan(ms.exited) {
		if prevStatus == "running" && port > 0 && supervisor.SupportsGracefulUnload(family) && m.receipts.isLiveIdentity(pid, ticks) {
			supervisor.UnloadEngine(ctx, family, loopbackPortEndpoint(port), ms.exited)
		}
		if err := m.receipts.terminateVerifiedProcess(ctx, pid, ticks, durationOr(timeout, defaultStopTimeout), ms.exited); err != nil {
			return ServiceRecord{}, err
		}
		select {
		case <-ms.exited:
		case <-time.After(3 * time.Second):
			reason := "stop_wait_timeout"
			m.mutateService(ms, id, "", false, func(r *ServiceRecord) bool { r.ForcedTerminationReason = &reason; return true })
			return ServiceRecord{}, errors.New("service_stop_timeout")
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	snap, _ := m.mutateService(ms, id, remote.EventServiceUpdated, false, func(r *ServiceRecord) bool {
		r.Status, r.State, r.Crashed, r.FinishedAt, r.LogTail = "stopped", "stopped", false, &now, sanitizedLogTail(r.LogPath, 8)
		return true
	})
	return snap, nil
}

func (m *ServiceManager) RemoveStopped(serviceID string) error {
	id := strings.TrimSpace(serviceID)
	if m == nil {
		return nil
	}
	if !validServiceID(id) {
		return errors.New("invalid service_id")
	}
	m.mu.Lock()
	ms := m.managed[id]
	m.mu.Unlock()
	if ms != nil {
		ms.mu.Lock()
		status, exited, monitorDone, cancelProbe := ms.record.Status, ms.exited, ms.monitorDone, ms.probeCancel
		ms.mu.Unlock()
		if status != "stopped" && status != "exited" {
			return errors.New("service_still_active")
		}
		if exited != nil && !isClosedChan(exited) {
			return errors.New("service_still_running")
		}
		if cancelProbe != nil {
			cancelProbe()
		}
		if monitorDone != nil {
			select {
			case <-monitorDone:
			case <-time.After(time.Second):
				return errors.New("service_exit_pending")
			}
		}
	} else if rec, err := m.receipts.GetService(id); err == nil && ((rec.Status != "stopped" && rec.Status != "exited") || m.receipts.isLiveIdentity(rec.PID, rec.StartTicks)) {
		return errors.New("service_still_active")
	}
	m.mu.Lock()
	if ms != nil && m.managed[id] == ms {
		ms.mu.Lock()
		if ms.record.Status != "stopped" && ms.record.Status != "exited" {
			ms.mu.Unlock()
			m.mu.Unlock()
			return errors.New("service_still_active")
		}
		ms.removed = true
		ms.mu.Unlock()
		delete(m.managed, id)
	}
	adoptedCancel := m.adopted[id]
	delete(m.adopted, id)
	m.mu.Unlock()
	if adoptedCancel != nil {
		adoptedCancel()
	}
	if err := m.receipts.withDB(false, func(ctx context.Context, db *agentDB) error {
		return db.execWrite(ctx, `DELETE FROM remote_services WHERE service_id = ?;`, id)
	}); err != nil {
		return err
	}
	return removeDirectChildDir(filepath.Join(m.stateDir, servicesDirName), filepath.Join(m.stateDir, servicesDirName, id))
}

func (m *ServiceManager) emitServiceEvent(eventName string, rec ServiceRecord) {
	if m.onEvent != nil {
		if raw, err := json.Marshal(rec); err == nil {
			m.onEvent(remote.ControlV2Frame{Type: remote.ControlV2FrameEvent, Event: eventName, Data: raw})
		}
	}
}

// --- Service plan preparation, ports & error helpers ---

func prepareServicePlanDirect(ctx context.Context, params map[string]any, parsed parsedServiceStart, serviceDir string, port int) (servicePlanResult, *remote.RPCError) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return servicePlanResult{}, cancelledRPCError()
	}
	if port < 1 || port > 65535 {
		return servicePlanResult{}, rpcErrInvalid("invalid service port")
	}
	for _, key := range servicePlanStringKeys {
		if raw := params[key]; raw != nil {
			if _, ok := raw.(string); !ok {
				return servicePlanResult{}, rpcErrInvalid(key + " must be a string")
			}
		}
	}
	if stringField(params, "model_path") == "" && params["model"] == nil {
		return servicePlanResult{}, rpcErrInvalid("model_path is required")
	}
	plan, err := preparation.PrepareServicePlanTyped(ctx, params, serviceDir, port)
	if err != nil {
		return servicePlanResult{}, mapServicePlanError(ctx, err, "operation_failed")
	}
	if len(plan.Argv) == 0 {
		return servicePlanResult{}, rpcErrInvalid("serve plan has invalid argv")
	}
	if plan.Endpoint != "" {
		if u, uErr := url.Parse(plan.Endpoint); uErr != nil {
			return servicePlanResult{}, rpcErrInvalid("serve plan port mismatch")
		} else if rp := u.Port(); rp != "" {
			if pp, pErr := strconv.Atoi(rp); pErr != nil || pp != port {
				return servicePlanResult{}, rpcErrInvalid("serve plan port mismatch")
			}
		}
	}
	fam := firstNonEmptyString(plan.Family, params["engine_family"])
	applied, err := preparation.ApplyServiceParamsTyped(plan, serviceDir, preparation.ServiceApplyParams{
		Family: fam, Formal: parsed.formal, LANAccess: parsed.lanAccess, GPULayers: parsed.gpuLayers, Threads: parsed.threads, ExtraArgs: parsed.extraArgs, Port: port,
	})
	if err != nil {
		return servicePlanResult{}, mapServicePlanError(ctx, err, "invalid_params")
	}
	if len(applied.Argv) == 0 {
		return servicePlanResult{}, rpcErrFailed("invalid serve plan response")
	}
	resolved := applied.Clone()
	if resolved.Environment == nil {
		resolved.Environment = map[string]string{}
	}
	engine := firstNonEmptyString(resolved.Family, params["engine"], params["engine_path"])
	resolved.Family = cmp.Or(resolved.Family, engine)
	resolved.ModelPath = firstNonEmptyString(resolved.ModelPath, params["model_path"], params["model"])
	if resolved.ContextSize <= 0 {
		if ctxSize := extractOptionalInt(params["context_size"]); ctxSize != nil && *ctxSize > 0 {
			resolved.ContextSize = int64(*ctxSize)
		}
	}
	effExtra := parsed.extraArgs
	if parsed.formal && strings.EqualFold(fam, "mlx-lm") {
		effExtra = preparation.StripFormalMLXStandaloneArgs(parsed.extraArgs)
	}
	return servicePlanResult{
		ServePlan: resolved, ExtraArgs: append([]string{}, effExtra...), Command: encodeDisplayCommand(resolved.Argv),
		Engine: engine, EnginePath: firstNonEmptyString(params["installation"], params["runtime_receipt"], params["engine_path"], params["engine"], resolved.Argv[0]),
	}, nil
}

func mapServicePlanError(ctx context.Context, err error, defaultCode string) *remote.RPCError {
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
		return cancelledRPCError()
	}
	if prep, ok := errors.AsType[*provisioning.PreparationError](err); ok {
		reason := cmp.Or(prep.Reason, "operation_failed")
		rpcErr := &remote.RPCError{Code: reason, Message: reason}
		if len(prep.Details) > 0 {
			rpcErr.Details = cloneMapShallow(prep.Details)
		}
		return rpcErr
	}
	if ce, ok := errors.AsType[*evidence.ContractError](err); ok {
		return rpcErrInvalid(sanitizeOrFallback(ce.Error(), "invalid RPC parameters"))
	}
	_, isP := errors.AsType[*os.PathError](err)
	_, isL := errors.AsType[*os.LinkError](err)
	_, isS := errors.AsType[*os.SyscallError](err)
	code := cmp.Or(defaultCode, "operation_failed")
	if isP || isL || isS {
		code = "operation_failed"
	}
	return &remote.RPCError{Code: code, Message: sanitizeOrFallback(err.Error(), code)}
}

func cancelledRPCError() *remote.RPCError {
	return &remote.RPCError{Code: "cancelled", Message: "request cancelled"}
}
func sanitizeOrFallback(raw, fallback string) string {
	return cmp.Or(redaction.SanitizeText(raw, 512, true), fallback)
}

func encodeDisplayCommand(argv []string) json.RawMessage {
	if raw, err := json.Marshal(preparation.DisplayCommand(argv)); err == nil {
		return json.RawMessage(raw)
	}
	return json.RawMessage("null")
}

func isServicePortAvailable(port int, lanAccess bool) bool {
	hosts := []string{"127.0.0.1"}
	if lanAccess {
		hosts = []string{"127.0.0.1", "0.0.0.0"}
	}
	for _, host := range hosts {
		ln, err := net.Listen("tcp4", fmt.Sprintf("%s:%d", host, port))
		if err != nil {
			return false
		}
		_ = ln.Close()
	}
	return true
}

func allocateServicePort(reserved map[int]struct{}, lanAccess bool) (int, error) {
	start := defaultServicePortStart
	if p, err := strconv.Atoi(strings.TrimSpace(os.Getenv("INFERYARD_SERVICE_PORT_START"))); err == nil && p >= 1024 && p <= 65535 {
		start = p
	}
	for port := start; port <= 65535; port++ {
		if _, used := reserved[port]; !used && isServicePortAvailable(port, lanAccess) {
			return port, nil
		}
	}
	return 0, errors.New("no free loopback port")
}

func loopbackPortEndpoint(port int) string {
	if port <= 0 {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d", port)
}

func sanitizedLogTail(logPath string, maxLines int) []string {
	raw, err := readLogTail(logPath, defaultServiceLogLimitBytes)
	if err != nil || raw == "" || maxLines <= 0 {
		return nil
	}
	lines := strings.Split(raw, "\n")
	if len(lines) > 80 {
		lines = lines[len(lines)-80:]
	}
	cleaned := make([]string, 0, min(len(lines), maxLines))
	for _, line := range lines {
		if s := redaction.SanitizeText(line, 512, true); s != "" {
			cleaned = append(cleaned, s)
		}
	}
	if len(cleaned) > maxLines {
		cleaned = cleaned[len(cleaned)-maxLines:]
	}
	return cleaned
}

func resolveServiceEndpoint(rec ServiceRecord) string {
	return cmp.Or(strings.TrimSpace(rec.Endpoint), strings.TrimSpace(rec.EndpointURL), loopbackPortEndpoint(rec.Port))
}
func validServiceID(id string) bool { return id != "." && id != ".." && safeIDPattern.MatchString(id) }
