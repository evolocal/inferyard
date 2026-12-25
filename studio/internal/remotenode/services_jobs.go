package remotenode

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"inferyard/internal/agentbench"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	embeddeddata "inferyard/internal/embedded/data"
	iyengine "inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/internal/provisioning"
	"inferyard/internal/proxy"
	"inferyard/internal/redaction"
	rt "inferyard/internal/runtime"
	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/remote"
)

const (
	servicesDirName            = "services"
	jobsDirName                = "jobs"
	defaultStopTimeout         = 5 * time.Second
	stopPollInterval           = 10 * time.Millisecond
	forceKillWaitTimeout       = 2 * time.Second
	defaultServicePortStart    = 48857
	defaultReadyTimeout        = 180 * time.Second
	defaultProbeInterval       = 75 * time.Millisecond
	defaultMemoryInterval      = 3 * time.Second
	memoryDeltaThreshold       = 16 * 1024 * 1024
	memoryCmdTimeout           = 1500 * time.Millisecond
	defaultJobDrainTimeout     = 30 * time.Second
	maxDrainTimeoutSeconds     = int64(math.MaxInt64 / time.Second)
	forceCancelCleanupLimit    = 5 * time.Second
	exclusivityExclusive       = "exclusive"
	exclusivityExternal        = "external"
	exclusivityUnknown         = "unknown"
	exclusivityPollInterval    = 3 * time.Second
	dirtyRecoveryNote          = "node_replaced_service_process"
	rerunServiceBindingFile    = "service-binding.json"
	maxLiveCaseResponseBytes   = 512 * 1024
	maxLiveCoalesceQueue       = 4096
	maxLivePendingScoreTargets = 64
	liveResourceWindow         = 600
	liveCoalesceInterval       = 100 * time.Millisecond
	maxLiveSources             = 64
)

var (
	ErrServiceNotFound         = errors.New("unknown service_id")
	ErrProcessIdentityMismatch = errors.New("service process identity mismatch or unavailable")
	safeIDPattern              = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	servicePlanStringKeys      = []string{"installation", "runtime_receipt", "engine_path", "engine", "model_path", "model", "engine_family"}
	liveAllowedMetrics         = map[string]bool{"system_mem_available": true, "service_rss": true, "service_gpu_memory": true, "temperature": true, "service_cpu_ticks": true}
	liveCPUMatchKeys           = []string{"collector", "clock_id", "source", "server_pid", "process_start_ticks", "boot_id", "clock_ticks_per_second"}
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
	return &ReceiptStore{
		stateDir: opts.StateDir, dbRef: opts.DBRef, allowedPorts: allowed, ops: opts.Ops,
		signalPID: pick(opts.SignalPID != nil, opts.SignalPID, proctree.SignalPID), stopTimeout: durationOr(opts.StopTimeout, defaultStopTimeout),
	}
}

func (s *ReceiptStore) queryServices(query string, args ...any) []ServiceRecord {
	if s == nil {
		return nil
	}
	recs, _ := readDB(s.dbRef, s.stateDir, func(ctx context.Context, db *agentDB) ([]ServiceRecord, error) {
		return db.queryServices(ctx, query, args...)
	})
	return recs
}

func (s *ReceiptStore) UpsertService(rec ServiceRecord) error {
	if s == nil {
		return nil
	}
	rec.Endpoint, rec.State = cmp.Or(rec.Endpoint, resolveServiceEndpoint(rec)), cmp.Or(rec.State, rec.Status)
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return execDBWrite(s.dbRef, s.stateDir, true, `INSERT INTO remote_services (service_id, receipt_json, status, port, updated_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(service_id) DO UPDATE SET receipt_json = excluded.receipt_json, status = excluded.status, port = excluded.port, updated_at = excluded.updated_at;`,
		rec.ServiceID, string(raw), rec.Status, rec.Port, agentDBNowUTC())
}

func (s *ReceiptStore) readServiceReceipt(serviceID string) (ServiceRecord, error) {
	if recs := s.queryServices(`SELECT service_id, receipt_json FROM remote_services WHERE service_id = ?;`, serviceID); len(recs) > 0 {
		return recs[0], nil
	}
	return ServiceRecord{}, ErrServiceNotFound
}

func (s *ReceiptStore) ListServices() []ServiceRecord {
	return mapSlice(s.queryServices(`SELECT service_id, receipt_json FROM remote_services ORDER BY service_id ASC;`), s.reconcileLiveStatus)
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
	return s.reconcileLiveStatus(rec), err
}

func (s *ReceiptStore) AllowsTunnelPort(port int, serviceID string) bool {
	if port < 1 || port > 65535 {
		return false
	}
	if _, ok := s.allowedPorts[port]; ok {
		return true
	}
	targetID := strings.TrimSpace(serviceID)
	return slices.ContainsFunc(s.queryServices(`SELECT service_id, receipt_json FROM remote_services WHERE port = ? AND status IN ('', 'starting', 'running') ORDER BY service_id ASC;`, port), func(rec ServiceRecord) bool {
		return (targetID == "" || rec.ServiceID == targetID) && (rec.Status == "" || rec.Status == "running" || rec.Status == "starting") && s.isLiveIdentity(rec.PID, rec.StartTicks)
	})
}

func (s *ReceiptStore) gracefulTerminate(ctx context.Context, prevStatus, family string, port int, pid, ticks int64, timeout time.Duration, exited <-chan struct{}) error {
	if prevStatus == "running" && port > 0 && supervisor.SupportsGracefulUnload(family) && s.isLiveIdentity(pid, ticks) {
		supervisor.UnloadEngine(ctx, family, loopbackPortEndpoint(port), exited)
	}
	return s.terminateVerifiedProcess(ctx, pid, ticks, timeout, exited)
}

func (s *ReceiptStore) StopService(ctx context.Context, serviceID string, timeout time.Duration) (ServiceRecord, error) {
	return catchVal(func() ServiceRecord {
		id := strings.TrimSpace(serviceID)
		if !validServiceID(id) {
			check(ErrServiceNotFound)
		}
		rec := must(s.readServiceReceipt(id))
		if !s.isLiveIdentity(rec.PID, rec.StartTicks) {
			check(ErrProcessIdentityMismatch)
		}
		check(s.gracefulTerminate(ctx, rec.Status, rec.Family, rec.Port, rec.PID, rec.StartTicks, durationOr(timeout, s.stopTimeout), nil))
		rec.Status, rec.State, rec.Crashed, rec.FinishedAt = "stopped", "stopped", false, new(nowRFC3339())
		check(s.UpsertService(rec))
		return rec
	})
}

func (s *ReceiptStore) isLiveIdentity(pid, startTicks int64) bool {
	same, err := s.ops.SameProcess(proctree.Identity{PID: pid, StartTicks: startTicks})
	return pid > 0 && startTicks > 0 && err == nil && same
}

func (s *ReceiptStore) reconcileLiveStatus(rec ServiceRecord) ServiceRecord {
	if rec.Status == "" || isActiveServiceStatus(rec.Status) {
		if !s.isLiveIdentity(rec.PID, rec.StartTicks) {
			next := pick(rec.Status == "stopping", "stopped", "exited")
			rec.Status, rec.State = next, next
			return rec
		}
		rec.Status = cmp.Or(rec.Status, "running")
	}
	rec.State = cmp.Or(rec.State, rec.Status)
	return rec
}

func (s *ReceiptStore) terminateVerifiedProcess(ctx context.Context, pid, ticks int64, timeout time.Duration, exited <-chan struct{}) error {
	ctx = ctxOrBg(ctx)
	stillAlive := func() bool { return !isClosedChan(exited) && s.isLiveIdentity(pid, ticks) }
	if !stillAlive() {
		return nil
	}
	root, pgid := proctree.Identity{PID: pid, StartTicks: ticks}, int64(0)
	if g, err := pick(s.ops.ReadGroup != nil, s.ops.ReadGroup, proctree.ReadGroup)(pid); err == nil && g == pid {
		pgid = g
	}
	beforeWorkers, _ := s.ops.DiscoverWorkers(root, pgid, nil, false)
	forced := false
	if err := s.signalPID(pid, syscall.SIGTERM); err != nil {
		if stillAlive() {
			return fmt.Errorf("signal service pid %d: %w", pid, err)
		}
	} else if !s.waitUntilExited(ctx, pid, ticks, timeout, exited) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if stillAlive() {
			forced = true
			if err := s.signalPID(pid, os.Kill); err != nil && stillAlive() {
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
	for _, pass := range []struct {
		sgn os.Signal
		lim time.Duration
	}{{pick[os.Signal](forced, os.Kill, syscall.SIGTERM), pick(forced, forceKillWaitTimeout, time.Second)}, {os.Kill, time.Second}} {
		if len(workers) == 0 {
			break
		}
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
		workers = next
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
	for _, c := range withLockVal(&m.mu, func() []context.CancelFunc {
		m.closed = true
		var out []context.CancelFunc
		for _, ms := range m.managed {
			out = append(out, ms.probeCancel)
		}
		for id, c := range m.adopted {
			out = append(out, c)
			delete(m.adopted, id)
		}
		return out
	}) {
		callIf(c)
	}
	m.probeWG.Wait()
}

func (m *ServiceManager) List() []ServiceRecord {
	records := m.receipts.ListServices()
	withLock(&m.mu, func() {
		if m.closed {
			return
		}
		for _, rec := range records {
			if (rec.Status != "starting" && rec.Status != "running") || m.managed[rec.ServiceID] != nil || m.adopted[rec.ServiceID] != nil {
				continue
			}
			watchCtx, cancel := context.WithCancel(context.Background())
			m.adopted[rec.ServiceID] = cancel
			r, timeout := rec, pick(rec.ReadyTimeout > 0, time.Duration(rec.ReadyTimeout*float64(time.Second)), defaultReadyTimeout)
			if startedAt, err := time.Parse(time.RFC3339Nano, r.StartedAt); err == nil {
				timeout = max(50*time.Millisecond, timeout-max(time.Duration(0), time.Since(startedAt)))
			}
			m.probeWG.Go(func() {
				defer withLock(&m.mu, func() { delete(m.adopted, r.ServiceID) })
				m.watchServiceLifecycle(watchCtx, nil, r, timeout)
			})
		}
	})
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
	return catchRPC(func() ServiceRecord {
		parsed := mustRPC(parseServiceStartParams(params))
		serviceDir, port, err := m.reserveServiceSlot(parsed)
		checkRPC(err)
		launched := false
		defer func() {
			if !launched {
				m.releaseServiceSlot(port, serviceDir)
			}
		}()
		plan := reqServicePlanDirect(ctx, params, parsed, serviceDir, port)
		rec := mustRPC(m.launchPreparedService(parsed, params, serviceDir, port, plan))
		launched = true
		return rec
	})
}

func parseServiceStartParams(params map[string]any) (parsedServiceStart, *remote.RPCError) {
	return catchRPC(func() parsedServiceStart {
		assertRPC(params != nil, "", "params must be an object")
		_, hasPlan := params["plan"]
		assertRPC(!hasPlan && params["serve_plan"] == nil, "", "pre-built serve plans are not accepted over RPC")
		out := parsedServiceStart{
			readyTimeout: defaultReadyTimeout, serviceID: randomHexID(), extraArgs: []string{},
			lanAccess: reqBoolParam(params, "lan_access", "invalid_lan_access"), formal: reqBoolParam(params, "formal", "invalid_formal"),
			requestedPort: deref(reqIntParam(params, "port", 0, 65535, "invalid service port")),
			gpuLayers:     reqIntParam(params, "gpu_layers", -1, 0, "invalid_gpu_layers"), threads: reqIntParam(params, "threads", 1, 0, "invalid_threads"),
		}
		if rawID := params["service_id"]; rawID != nil {
			id, ok := rawID.(string)
			assertRPC(ok && validServiceID(id), "", "invalid or duplicate service_id")
			out.serviceID = id
		}
		if raw := params["ready_timeout"]; raw != nil {
			f, ok := jsonNumberFloat(raw)
			assertRPC(ok && f > 0, "", "invalid_ready_timeout")
			out.readyTimeout = time.Duration(f * float64(time.Second))
		}
		if raw := params["extra_args"]; raw != nil {
			list, ok := extractStringSlice(raw)
			assertRPC(ok, "", "invalid_extra_args")
			cleaned, err := preparation.SanitizeExtraArgsWithLAN(list, out.lanAccess)
			assertRPC(err == nil, "", sanitizeOrFallback(fmt.Sprint(err), "invalid_extra_args"))
			out.extraArgs = cleaned
		}
		return out
	})
}

func (m *ServiceManager) reserveServiceSlot(parsed parsedServiceStart) (string, int, *remote.RPCError) {
	type slot struct {
		dir  string
		port int
	}
	res, err := catchRPC(func() slot {
		m.mu.Lock()
		defer m.mu.Unlock()
		assertRPC(!m.closed, "operation_failed", "service manager is closed")
		existsInDB, _ := queryDBExists(m.receipts.dbRef, m.receipts.stateDir, `SELECT 1 FROM remote_services WHERE service_id = ? LIMIT 1;`, parsed.serviceID)
		assertRPC(m.managed[parsed.serviceID] == nil && !existsInDB, "", "invalid or duplicate service_id")
		servicesRoot := filepath.Join(m.stateDir, servicesDirName)
		check(os.MkdirAll(servicesRoot, 0o700))
		serviceDir := filepath.Join(servicesRoot, parsed.serviceID)
		_, sErr := os.Lstat(serviceDir)
		assertRPC(sErr != nil, "", "invalid or duplicate service_id")
		active := maps.Clone(m.reservedPorts)
		if active == nil {
			active = map[int]struct{}{}
		}
		for _, rec := range m.receipts.ListServices() {
			if rec.Port > 0 && isActiveServiceStatus(rec.Status) {
				active[rec.Port] = struct{}{}
			}
		}
		port := parsed.requestedPort
		if port == 0 {
			port = must(allocateServicePort(active, parsed.lanAccess))
		} else {
			_, busy := active[port]
			assertRPC(!busy && isServicePortAvailable(port, parsed.lanAccess), "", "service_port_in_use")
		}
		assertRPC(os.Mkdir(serviceDir, 0o700) == nil, "", "invalid or duplicate service_id")
		m.reservedPorts[port] = struct{}{}
		return slot{serviceDir, port}
	})
	return res.dir, res.port, err
}

func (m *ServiceManager) releaseServiceSlot(port int, serviceDir string) {
	withLock(&m.mu, func() { delete(m.reservedPorts, port) })
	_ = os.RemoveAll(serviceDir)
}

func exitCodeOf(cmd *exec.Cmd) int {
	if cmd != nil && cmd.ProcessState != nil {
		return cmd.ProcessState.ExitCode()
	}
	return -1
}

func markRecordExited(rec *ServiceRecord, errMsg string, exitCode *int) {
	rec.Status, rec.State, rec.Crashed, rec.FinishedAt, rec.LogTail = "exited", "exited", true, new(nowRFC3339()), sanitizedLogTail(rec.LogPath, 8)
	if exitCode != nil {
		rec.ExitCode = exitCode
	}
	rec.Error = cmp.Or(errMsg, rec.Error)
}

func (m *ServiceManager) launchPreparedService(parsed parsedServiceStart, params map[string]any, serviceDir string, port int, plan servicePlanResult) (ServiceRecord, *remote.RPCError) {
	return catchRPC(func() ServiceRecord {
		committed := false
		defer func() {
			if !committed {
				m.releaseServiceSlot(port, serviceDir)
			}
		}()
		logPath := filepath.Join(serviceDir, "engine.log")
		logFile := must(os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644))
		cmd := exec.Command(plan.Argv[0], plan.Argv[1:]...)
		cmd.Dir, cmd.Stdout, cmd.Stderr = plan.WorkingDirectory, logFile, logFile
		cmd.Env = supervisor.SanitizeProcessEnv(supervisor.EnvOptions{
			Base: os.Environ(), Overrides: plan.Environment, Family: cmp.Or(plan.Family, plan.Engine), LANAccess: parsed.lanAccess, ApplyFastStart: true,
		})
		configureDetachedServiceCmd(cmd)
		startErr := cmd.Start()
		_ = logFile.Close()
		check(startErr)
		pid := int64(cmd.Process.Pid)
		ticks, tickErr := proctree.StartTicks(pid)
		rec := ServiceRecord{
			ServiceID: parsed.serviceID, Status: "starting", State: "starting", PID: pid, StartTicks: ticks, Port: port, RequestedPort: parsed.requestedPort,
			LogPath: logPath, StartedAt: nowRFC3339(), EndpointURL: plan.Endpoint, Endpoint: plan.Endpoint,
			Model: plan.ModelPath, ModelName: trimField(params, "model_name"), Engine: plan.Engine,
			EngineName: trimField(params, "engine_name"), EnginePath: plan.EnginePath, Family: plan.Family, Adapter: plan.Adapter,
			ContextSize: pick[*int](plan.ContextSize > 0, new(int(plan.ContextSize)), nil), LanAccess: parsed.lanAccess,
			GPULayers: parsed.gpuLayers, Threads: parsed.threads, ExtraArgs: plan.ExtraArgs, Command: plan.Command, ReadyTimeout: parsed.readyTimeout.Seconds(),
		}
		if tickErr != nil {
			_ = cmd.Wait()
			markRecordExited(&rec, "engine_start_failed", new(exitCodeOf(cmd)))
			_ = m.receipts.UpsertService(rec)
			withLock(&m.mu, func() { delete(m.reservedPorts, port) })
			committed = true
			emitControlEvent(m.onEvent, remote.EventServiceExited, rec)
			return rec
		}
		if err := m.receipts.UpsertService(rec); err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			check(err)
		}
		probeCtx, probeCancel := context.WithCancel(context.Background())
		ms := &managedService{record: rec, cmd: cmd, exited: make(chan struct{}), monitorDone: make(chan struct{}), settled: make(chan struct{}), probeCancel: probeCancel}
		withLock(&m.mu, func() { delete(m.reservedPorts, port); m.managed[parsed.serviceID] = ms })
		committed = true
		emitControlEvent(m.onEvent, remote.EventServiceUpdated, rec)
		go m.monitorManagedExit(ms)
		m.probeWG.Go(func() { m.watchServiceLifecycle(probeCtx, ms, rec, parsed.readyTimeout) })
		return rec
	})
}

func (m *ServiceManager) monitorManagedExit(ms *managedService) {
	defer close(ms.monitorDone)
	_ = ms.cmd.Wait()
	code := exitCodeOf(ms.cmd)
	close(ms.exited)
	var cancelProbe context.CancelFunc
	var exitedSnap *ServiceRecord
	withLock(&ms.mu, func() {
		ms.record.ExitCode = &code
		if ms.timingOut || ms.stopping || isTerminalServiceStatus(ms.record.Status) {
			if !ms.removed {
				_ = m.receipts.UpsertService(ms.record)
			}
		} else {
			cancelProbe = ms.probeCancel
			markRecordExited(&ms.record, cmp.Or(ms.record.Error, pick(ms.record.Status == "running", "engine_exited", "engine_start_failed")), &code)
			_ = m.receipts.UpsertService(ms.record)
			exitedSnap = new(ms.record)
		}
		ms.markSettledLocked()
	})
	callIf(cancelProbe)
	if exitedSnap != nil {
		emitControlEvent(m.onEvent, remote.EventServiceExited, *exitedSnap)
	}
}

func (m *ServiceManager) mutateService(ms *managedService, serviceID, eventName string, settle bool, fn func(*ServiceRecord) bool) (ServiceRecord, bool) {
	var snap ServiceRecord
	if ms != nil {
		if !withLockVal(&ms.mu, func() bool {
			if !fn(&ms.record) {
				return false
			}
			snap = ms.record
			_ = m.receipts.UpsertService(snap)
			if settle {
				ms.markSettledLocked()
			}
			return true
		}) {
			return ServiceRecord{}, false
		}
	} else if s, err := m.receipts.readServiceReceipt(serviceID); err != nil || !fn(&s) || m.receipts.UpsertService(s) != nil {
		return ServiceRecord{}, false
	} else {
		snap = s
	}
	if eventName != "" {
		emitControlEvent(m.onEvent, eventName, snap)
	}
	return snap, true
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
		return !isClosedChan(ms.exited) && withLockVal(&ms.mu, func() bool { return ms.record.Status == wantStatus && !ms.stopping })
	}
	lastPushed, hasPushed := deref(rec.MemoryBytes), rec.MemoryBytes != nil
	sampleRunning := func(served string, includeGPU bool, minDelta int64) {
		mem := supervisor.SampleVerifiedTreeMemoryBytes(ctx, m.receipts.ops, pid, ticks, includeGPU)
		m.mutateService(ms, rec.ServiceID, remote.EventServiceUpdated, false, func(r *ServiceRecord) bool {
			if r.Status != "running" || (ms != nil && ms.stopping) {
				return false
			}
			changed := served != "" && r.ServedModel == ""
			if changed {
				r.ServedModel = served
			}
			if mem != nil {
				v, same := *mem, r.MemoryBytes != nil && *r.MemoryBytes == *mem
				r.MemoryBytes = new(v)
				if (!hasPushed && !same) || (minDelta == 0 && !same) || (minDelta > 0 && (!hasPushed || max(v-lastPushed, lastPushed-v) >= minDelta)) {
					lastPushed, hasPushed, changed = v, true, true
				}
			}
			return changed
		})
	}
	if rec.Status == "starting" {
		ready, served, reason := supervisor.WaitForReady(ctx, loopbackProbeClient, supervisor.WaitReadyOptions{
			Endpoint: loopbackPortEndpoint(port), Timeout: timeout, Interval: defaultProbeInterval,
			AllowModelsFallback: true, FetchServedModel: true, ExitedCh: exitedCh, IsAlive: func() bool { return isAlive("starting") },
		})
		if ctx.Err() != nil {
			return
		}
		if !ready {
			timedOut := reason == "timeout"
			detail, preloadFailed := strings.CutPrefix(reason, supervisor.PreloadFailureReasonPrefix)
			if !timedOut && !preloadFailed && ms != nil {
				return
			}
			errMsg := pick(timedOut, "startup_timeout", pick(preloadFailed, sanitizeOrFallback("model_preload_failed: "+detail, "model_preload_failed"), ""))
			if timedOut || preloadFailed {
				if ms != nil {
					if !withLockVal(&ms.mu, func() bool {
						if ms.record.Status != "starting" || ms.stopping {
							return false
						}
						ms.timingOut = true
						return true
					}) {
						return
					}
					defer withLock(&ms.mu, func() { ms.timingOut = false })
				}
				_ = m.receipts.terminateVerifiedProcess(context.Background(), pid, ticks, 2*time.Second, exitedCh)
			}
			m.mutateService(ms, rec.ServiceID, remote.EventServiceExited, true, func(r *ServiceRecord) bool {
				if isTerminalServiceStatus(r.Status) || r.Status == "stopping" || (ms != nil && ms.stopping) {
					return false
				}
				markRecordExited(r, cmp.Or(errMsg, r.Error, pick(r.Status == "running", "engine_exited", "engine_start_failed")), nil)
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
			lastPushed, hasPushed = *snap.MemoryBytes, true
		}
		sampleRunning("", false, 0)
		if supervisor.HasNvidiaGPUQuery() {
			sampleRunning("", true, 0)
		}
	}
	for sleepWithContext(ctx, defaultMemoryInterval) {
		if !isAlive("running") {
			if ms == nil {
				m.mutateService(nil, rec.ServiceID, remote.EventServiceExited, false, func(r *ServiceRecord) bool {
					if isTerminalServiceStatus(r.Status) {
						return false
					}
					markRecordExited(r, cmp.Or(r.Error, "engine_exited"), nil)
					return true
				})
			}
			return
		}
		sampleRunning(supervisor.ProbeServedModel(ctx, loopbackProbeClient, loopbackPortEndpoint(port), memoryCmdTimeout), true, memoryDeltaThreshold)
	}
}

func (m *ServiceManager) Stop(ctx context.Context, serviceID string, timeout time.Duration) (ServiceRecord, error) {
	id := strings.TrimSpace(serviceID)
	var ms *managedService
	var adoptedCancel context.CancelFunc
	withLock(&m.mu, func() { ms, adoptedCancel = m.managed[id], m.adopted[id]; delete(m.adopted, id) })
	callIf(adoptedCancel)
	if ms == nil {
		rec, err := m.receipts.StopService(ctx, id, timeout)
		if err == nil {
			emitControlEvent(m.onEvent, remote.EventServiceUpdated, rec)
		}
		return rec, err
	}
	var rec ServiceRecord
	var cancelProbe context.CancelFunc
	withLock(&ms.mu, func() {
		rec, cancelProbe = ms.record, ms.probeCancel
		ms.stopping, ms.record.Status, ms.record.State = true, "stopping", "stopping"
		_ = m.receipts.UpsertService(ms.record)
		ms.markSettledLocked()
	})
	callIf(cancelProbe)
	if !isClosedChan(ms.exited) {
		if err := m.receipts.gracefulTerminate(ctx, rec.Status, rec.Family, rec.Port, rec.PID, rec.StartTicks, durationOr(timeout, defaultStopTimeout), ms.exited); err != nil {
			return ServiceRecord{}, err
		}
		select {
		case <-ms.exited:
		case <-time.After(3 * time.Second):
			m.mutateService(ms, id, "", false, func(r *ServiceRecord) bool { r.ForcedTerminationReason = new("stop_wait_timeout"); return true })
			return ServiceRecord{}, errors.New("service_stop_timeout")
		}
	}
	snap, _ := m.mutateService(ms, id, remote.EventServiceUpdated, false, func(r *ServiceRecord) bool {
		r.Status, r.State, r.Crashed, r.FinishedAt, r.LogTail = "stopped", "stopped", false, new(nowRFC3339()), sanitizedLogTail(r.LogPath, 8)
		return true
	})
	return snap, nil
}

func (m *ServiceManager) RemoveStopped(serviceID string) error {
	return catchErr(func() {
		if m == nil {
			return
		}
		id := strings.TrimSpace(serviceID)
		mustErr(validServiceID(id), "invalid service_id")
		if ms := withLockVal(&m.mu, func() *managedService { return m.managed[id] }); ms != nil {
			var status string
			var exited, monitorDone chan struct{}
			var cancelProbe context.CancelFunc
			withLock(&ms.mu, func() {
				status, exited, monitorDone, cancelProbe = ms.record.Status, ms.exited, ms.monitorDone, ms.probeCancel
			})
			mustErr(isTerminalServiceStatus(status), "service_still_active")
			mustErr(exited == nil || isClosedChan(exited), "service_still_running")
			callIf(cancelProbe)
			if monitorDone != nil {
				select {
				case <-monitorDone:
				case <-time.After(time.Second):
					mustErr(false, "service_exit_pending")
				}
			}
		} else if rec, err := m.receipts.GetService(id); err == nil {
			mustErr(isTerminalServiceStatus(rec.Status) && !m.receipts.isLiveIdentity(rec.PID, rec.StartTicks), "service_still_active")
		}
		callIf(withLockVal(&m.mu, func() context.CancelFunc {
			if ms := m.managed[id]; ms != nil {
				withLock(&ms.mu, func() {
					mustErr(isTerminalServiceStatus(ms.record.Status), "service_still_active")
					ms.removed = true
				})
				delete(m.managed, id)
			}
			c := m.adopted[id]
			delete(m.adopted, id)
			return c
		}))
		check(execDBWrite(m.receipts.dbRef, m.receipts.stateDir, false, `DELETE FROM remote_services WHERE service_id = ?;`, id))
		check(removeDirectChildDir(filepath.Join(m.stateDir, servicesDirName), filepath.Join(m.stateDir, servicesDirName, id)))
	})
}

func reqServicePlanDirect(ctx context.Context, params map[string]any, parsed parsedServiceStart, serviceDir string, port int) servicePlanResult {
	ctx = ctxOrBg(ctx)
	checkCtxRPC(ctx)
	assertRPC(port >= 1 && port <= 65535, "", "invalid service port")
	reqStringParams(params, servicePlanStringKeys, false)
	assertRPC(stringField(params, "model_path") != "" || params["model"] != nil, "", "model_path is required")
	plan, err := preparation.PrepareServicePlanTyped(ctx, params, serviceDir, port)
	checkPlanErr(ctx, err, "operation_failed")
	assertRPC(len(plan.Argv) > 0, "", "serve plan has invalid argv")
	if plan.Endpoint != "" {
		u, uErr := url.Parse(plan.Endpoint)
		assertRPC(uErr == nil, "", "serve plan port mismatch")
		if rp := u.Port(); rp != "" {
			pp, pErr := strconv.Atoi(rp)
			assertRPC(pErr == nil && pp == port, "", "serve plan port mismatch")
		}
	}
	fam := firstNonEmptyString(plan.Family, params["engine_family"])
	applied, err := preparation.ApplyServiceParamsTyped(plan, serviceDir, preparation.ServiceApplyParams{
		Family: fam, Formal: parsed.formal, LANAccess: parsed.lanAccess, GPULayers: parsed.gpuLayers, Threads: parsed.threads, ExtraArgs: parsed.extraArgs, Port: port,
	})
	checkPlanErr(ctx, err, "invalid_params")
	assertRPC(len(applied.Argv) > 0, "operation_failed", "invalid serve plan response")
	resolved := applied.Clone()
	if resolved.Environment == nil {
		resolved.Environment = map[string]string{}
	}
	engine := firstNonEmptyString(resolved.Family, params["engine"], params["engine_path"])
	resolved.Family, resolved.ModelPath = cmp.Or(resolved.Family, engine), firstNonEmptyString(resolved.ModelPath, params["model_path"], params["model"])
	if resolved.ContextSize <= 0 {
		if ctxSize := deref(extractOptionalInt(params["context_size"])); ctxSize > 0 {
			resolved.ContextSize = int64(ctxSize)
		}
	}
	caps, _ := iyengine.CapabilitiesOf(fam)
	effExtra := pick(parsed.formal && caps.SupportsFormalMode, preparation.StripFormalMLXStandaloneArgs(parsed.extraArgs), parsed.extraArgs)
	return servicePlanResult{
		ServePlan: resolved, ExtraArgs: slices.Clone(effExtra), Command: encodeDisplayCommand(resolved.Argv),
		Engine: engine, EnginePath: firstNonEmptyString(params["installation"], params["runtime_receipt"], params["engine_path"], params["engine"], resolved.Argv[0]),
	}
}

func checkPlanErr(ctx context.Context, err error, defaultCode string) {
	if err != nil {
		checkRPC(mapServicePlanError(ctx, err, defaultCode))
	}
}

func mapServicePlanError(ctx context.Context, err error, defaultCode string) *remote.RPCError {
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
		return cancelledRPCError()
	}
	if prep, ok := errors.AsType[*provisioning.PreparationError](err); ok {
		reason := cmp.Or(prep.Reason, "operation_failed")
		e := rpcErr(reason, reason)
		if len(prep.Details) > 0 {
			e.Details = cloneMapShallow(prep.Details)
		}
		return e
	}
	if ce, ok := errors.AsType[*evidence.ContractError](err); ok {
		return rpcErrInvalid(sanitizeOrFallback(ce.Error(), "invalid RPC parameters"))
	}
	_, isP := errors.AsType[*os.PathError](err)
	_, isL := errors.AsType[*os.LinkError](err)
	_, isS := errors.AsType[*os.SyscallError](err)
	code := pick(isP || isL || isS, "operation_failed", cmp.Or(defaultCode, "operation_failed"))
	return rpcErr(code, sanitizeOrFallback(err.Error(), code))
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
	for _, host := range pick(lanAccess, []string{"127.0.0.1", "0.0.0.0"}, []string{"127.0.0.1"}) {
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
	return pick(port > 0, fmt.Sprintf("http://127.0.0.1:%d", port), "")
}

func sanitizedLogTail(logPath string, maxLines int) []string {
	raw, err := readLogTail(logPath, defaultServiceLogLimitBytes)
	if err != nil || raw == "" || maxLines <= 0 {
		return nil
	}
	lines := strings.Split(raw, "\n")
	lines = lines[max(0, len(lines)-80):]
	cleaned := make([]string, 0, min(len(lines), maxLines))
	for _, line := range lines {
		if s := redaction.SanitizeText(line, 512, true); s != "" {
			cleaned = append(cleaned, s)
		}
	}
	return cleaned[max(0, len(cleaned)-maxLines):]
}

func resolveServiceEndpoint(rec ServiceRecord) string {
	return cmp.Or(strings.TrimSpace(rec.Endpoint), strings.TrimSpace(rec.EndpointURL), loopbackPortEndpoint(rec.Port))
}
func validServiceID(id string) bool { return id != "." && id != ".." && safeIDPattern.MatchString(id) }

// --- JobManager, FIFO queue, candidate/agent-bench runs & live tailer ---

type preparedJobItem struct {
	jobID          string
	record, params map[string]any
	req            *preparedCommandRequest
}

type activeJobEntry struct {
	jobID              string
	params             map[string]any
	req                *preparedCommandRequest
	done               chan struct{}
	mu                 sync.Mutex
	started, cancelled bool
	cancel             context.CancelFunc
}

type jobServiceEndpoint struct {
	URL, ServedModel  string
	ServerPID         *int
	ProcessStartTicks *int64
}

type preparedCommandRequest struct {
	Command, ConfigPath, FromRun, EndpointURL, ServiceBindingPath, OutputRoot string
	Loaded                                                                    *config.LoadedConfig
	ServerPID                                                                 *int
}

type JobManager struct {
	stateDir        string
	dbRef           *agentDBRef
	services        *ServiceManager
	tunnels         *tunnelTracker
	onEvent         func(remote.ControlV2Frame)
	execStandardFn   func(ctx context.Context, req preparedCommandRequest, emitter *evidence.LiveEventEmitter) rt.RunResult
	execAgentBenchFn func(ctx context.Context, opts agentbench.RunOptions) (*agentbench.Result, error)
	assetOpMu       *sync.RWMutex
	prepareMu, mu   sync.Mutex
	closed, running bool
	queue           []*activeJobEntry
	active          map[string]*activeJobEntry
	loopDone        chan struct{}
}

func (a *Agent) hasActiveJobs() bool { return a.jobs.HasActive() }

func (m *JobManager) HasActive() bool {
	return m != nil && (withLockVal(&m.mu, func() bool { return len(m.active) > 0 }) || hasActiveJobsInDB(m.dbRef, m.stateDir))
}

func (m *JobManager) Close() {
	var (
		loopDone        chan struct{}
		queued, running []*activeJobEntry
	)
	withLock(&m.mu, func() {
		m.closed, loopDone, queued, m.queue = true, m.loopDone, slices.Clone(m.queue), nil
		for _, q := range queued {
			m.finishEntryLocked(q)
		}
		running = slices.Collect(maps.Values(m.active))
	})
	for _, q := range queued {
		withLock(&q.mu, func() { q.cancelled = true })
		m.ensureTerminalJobState(q.jobID, true, "")
	}
	for _, e := range running {
		callIf(withLockVal(&e.mu, func() context.CancelFunc { e.cancelled = true; return e.cancel }))
	}
	if loopDone != nil {
		<-loopDone
	}
}

func (m *JobManager) List() []map[string]any {
	rows := queryDBJobs(m.dbRef, m.stateDir, `ORDER BY job_id ASC`)
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		if rec := decodeNormalizedJobJSON([]byte(r.JobJSON)); rec != nil {
			out = append(out, rec)
		}
	}
	return out
}

func (m *JobManager) Progress(jobID string) (map[string]any, *remote.RPCError) {
	row, ok := m.getJobRow(jobID)
	rec := decodeNormalizedJobJSON([]byte(row.JobJSON))
	if !ok || rec == nil {
		return nil, rpcErrInvalid("unknown job_id")
	}
	rec["cancel_requested"] = row.CancelRequested
	return rec, nil
}

func (m *JobManager) AgentBenchResult(jobID string) (map[string]any, *remote.RPCError) {
	return catchRPC(func() map[string]any {
		row, ok := m.getJobRow(jobID)
		assertRPC(ok, "", "unknown job_id")
		assertRPC(strings.TrimSpace(row.AgentBenchResultJSON) != "", "", "agent_bench_result_not_ready")
		doc, err := decodeJSONObject([]byte(row.AgentBenchResultJSON))
		assertRPC(err == nil, "operation_failed", "failed to read agent_bench_result")
		out := map[string]any{"result": doc}
		runDir := filepath.Join(m.stateDir, jobsDirName, jobID, "results", "agent-bench-run")
		if turns := readRemoteAgentTurns(runDir); len(turns) > 0 {
			out["turns"] = turns
		}
		return out
	})
}

func readRemoteAgentTurns(runDir string) []proxy.TurnRecord {
	p, err := evidence.LocalFile(runDir, "turns.jsonl")
	if err != nil {
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []proxy.TurnRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec proxy.TurnRecord
		if json.Unmarshal([]byte(line), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out
}

func (m *JobManager) Start(ctx context.Context, params map[string]any) (any, *remote.RPCError) {
	if m.assetOpMu != nil {
		m.assetOpMu.RLock()
		defer m.assetOpMu.RUnlock()
	}
	m.prepareMu.Lock()
	defer m.prepareMu.Unlock()
	return catchRPC(func() any {
		assertRPC(!withLockVal(&m.mu, func() bool { return m.closed }), "operation_failed", "job manager is closed")
		batch, items := m.reqPrepareJobs(ctx, params)
		records := make([]map[string]any, len(items))
		for i, item := range items {
			entry := &activeJobEntry{jobID: item.jobID, params: cloneMapShallow(item.params), req: item.req, done: make(chan struct{})}
			withLock(&m.mu, func() {
				if m.closed {
					close(entry.done)
					return
				}
				m.active[item.jobID], m.queue = entry, append(m.queue, entry)
				if !m.running {
					m.running, m.loopDone = true, make(chan struct{})
					go m.runQueueLoop(m.loopDone)
				}
			})
			emitControlEvent(m.onEvent, remote.EventJobUpdated, item.record)
			records[i] = item.record
		}
		return pick[any](batch, map[string]any{"jobs": records}, records[0])
	})
}

func (m *JobManager) Cancel(params map[string]any) (map[string]any, *remote.RPCError) {
	return catchRPC(func() map[string]any {
		jobID := trimField(params, "job_id")
		assertRPC(jobID != "", "", "job_id is required")
		assertRPC(m.readNormalizedJob(jobID) != nil, "", "unknown job_id")
		force, drainTimeout := boolField(params, "force"), defaultJobDrainTimeout
		if f, ok := jsonNumberFloat(params["drain_timeout_seconds"]); ok && !math.IsNaN(f) && f >= 0 {
			drainTimeout = time.Duration(min(f, float64(maxDrainTimeoutSeconds)) * float64(time.Second))
		}
		_ = execDBWrite(m.dbRef, m.stateDir, true, `UPDATE remote_jobs SET cancel_requested = 1, updated_at = ? WHERE job_id = ?;`, agentDBNowUTC(), jobID)
		timedOut := false
		if entry := withLockVal(&m.mu, func() *activeJobEntry { return m.active[jobID] }); entry != nil {
			var started bool
			var cancelFn context.CancelFunc
			withLock(&entry.mu, func() { entry.cancelled = true; started, cancelFn = entry.started, entry.cancel })
			if !started {
				withLock(&m.mu, func() {
					if e := m.active[jobID]; e != nil {
						m.finishEntryLocked(e)
					}
					m.queue = slices.DeleteFunc(m.queue, func(it *activeJobEntry) bool { return it.jobID == jobID })
				})
			} else {
				callIf(cancelFn)
				select {
				case <-entry.done:
				case <-time.After(pick(force, min(drainTimeout, forceCancelCleanupLimit), drainTimeout)):
					timedOut = true
					select {
					case <-entry.done:
					case <-time.After(forceCancelCleanupLimit):
					}
				}
			}
		}
		cur, _ := m.Progress(jobID)
		if cur == nil {
			cur = map[string]any{"job_id": jobID, "task_id": jobID}
		}
		if !isActiveJobState(normalizedJobState(cur)) {
			return cur
		}
		setNonEmpty(cur, "forced_termination_reason", pick(force, "forced_cancel", pick(timedOut, "cooperative_drain_timeout", "")))
		cur["state"], cur["status"], cur["code"], cur["cancel_requested"] = "cancelled", "cancelled", 130, true
		cur["finished_at"], cur["cancel_completed_at"] = cmp.Or(stringField(cur, "finished_at"), nowRFC3339()), float64(time.Now().UnixNano())/1e9
		return m.persistJob(jobID, cur, true, false)
	})
}

func (m *JobManager) getJobRow(jobID string) (remoteJobRow, bool) {
	if validServiceID(jobID) {
		if rows := queryDBJobs(m.dbRef, m.stateDir, `WHERE job_id = ?`, jobID); len(rows) > 0 {
			return rows[0], true
		}
	}
	return remoteJobRow{}, false
}

func (m *JobManager) isJobCancelRequested(jobID string) bool {
	if entry := withLockVal(&m.mu, func() *activeJobEntry { return m.active[jobID] }); entry != nil && withLockVal(&entry.mu, func() bool { return entry.cancelled }) {
		return true
	}
	row, ok := m.getJobRow(jobID)
	return ok && row.CancelRequested
}

func decodeNormalizedJobJSON(raw []byte) map[string]any {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	doc, err := decodeJSONObject(raw)
	if err != nil || stringField(doc, "job_id") == "" {
		return nil
	}
	st := normalizedJobState(doc)
	doc["task_id"], doc["state"], doc["status"] = cmp.Or(stringField(doc, "task_id"), stringField(doc, "job_id")), st, st
	if errStr, ok := doc["error"].(string); ok {
		doc["error"] = jobErrMap("job_failed", errStr, nil)
	}
	return doc
}

func (m *JobManager) readNormalizedJob(jobID string) map[string]any {
	if row, ok := m.getJobRow(jobID); ok {
		return decodeNormalizedJobJSON([]byte(row.JobJSON))
	}
	return nil
}

func (m *JobManager) saveJobRecord(jobID string, rec map[string]any) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return withAgentDBCtx(m.dbRef, m.stateDir, true, func(ctx context.Context, db *agentDB) error {
		return db.UpsertRemoteJobsBatch(ctx, []remoteJobRow{{JobID: jobID, State: normalizedJobState(rec), CancelRequested: boolField(rec, "cancel_requested"), JobJSON: string(raw)}})
	})
}

func (m *JobManager) persistJob(jobID string, rec map[string]any, emit, syncInPlace bool) map[string]any {
	_ = m.saveJobRecord(jobID, rec)
	snap, err := m.Progress(jobID)
	if err != nil {
		snap = cloneMapShallow(rec)
	}
	if syncInPlace {
		clear(rec)
		maps.Copy(rec, snap)
	}
	if emit {
		emitControlEvent(m.onEvent, remote.EventJobUpdated, snap)
	}
	return snap
}

func (m *JobManager) persistLocked(jobID string, mu *sync.Mutex, rec map[string]any, mutate func(map[string]any)) {
	snap := withLockVal(mu, func() map[string]any {
		if mutate != nil {
			mutate(rec)
		}
		s := m.persistJob(jobID, rec, false, false)
		if !isActiveJobState(normalizedJobState(s)) {
			clear(rec)
			maps.Copy(rec, s)
		}
		return s
	})
	emitControlEvent(m.onEvent, remote.EventJobUpdated, snap)
}

func normalizedJobState(doc map[string]any) string {
	switch raw := firstNonEmptyString(doc["state"], doc["status"]); raw {
	case "", "error", "blocked", "interrupted":
		return "failed"
	case "finished":
		return "done"
	default:
		return raw
	}
}
func isActiveJobState(state string) bool {
	return state == "running" || state == "starting" || state == "queued"
}

func terminalJobFields(state string, code int, errVal any) map[string]any {
	out := map[string]any{"state": state, "status": state, "code": code, "finished_at": nowRFC3339()}
	if errVal != nil {
		out["error"] = errVal
	}
	return out
}

func (m *JobManager) finishEntryLocked(entry *activeJobEntry) {
	delete(m.active, entry.jobID)
	select {
	case <-entry.done:
	default:
		close(entry.done)
	}
}

func (m *JobManager) runQueueLoop(doneCh chan struct{}) {
	defer close(doneCh)
	for {
		entry := withLockVal(&m.mu, func() *activeJobEntry {
			for len(m.queue) > 0 {
				cand := m.queue[0]
				m.queue = m.queue[1:]
				if m.closed || withLockVal(&cand.mu, func() bool { cand.started = !cand.cancelled; return cand.cancelled }) {
					m.finishEntryLocked(cand)
					continue
				}
				return cand
			}
			m.running = false
			return nil
		})
		if entry == nil {
			return
		}
		m.executeSingleJob(entry)
	}
}

func (m *JobManager) executeSingleJob(entry *activeJobEntry) {
	defer withLock(&m.mu, func() { m.finishEntryLocked(entry) })
	jobCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if withLockVal(&entry.mu, func() bool { entry.cancel = cancel; return entry.cancelled }) || m.isJobCancelRequested(entry.jobID) {
		m.ensureTerminalJobState(entry.jobID, true, "job cancelled before start")
		return
	}
	jobDir, rec := filepath.Join(m.stateDir, jobsDirName, entry.jobID), m.readNormalizedJob(entry.jobID)
	if rec == nil {
		rec = map[string]any{"job_id": entry.jobID, "task_id": entry.jobID}
	}
	switch strings.ToLower(trimField(entry.params, "action")) {
	case "candidate_run":
		m.runCandidateJob(jobCtx, jobDir, entry.params, rec)
	case "agent_bench":
		m.runAgentBenchJob(jobCtx, jobDir, entry.params, rec)
	default:
		m.runStandardJob(jobCtx, entry, rec)
	}
	m.ensureTerminalJobState(entry.jobID, jobCtx.Err() != nil, "")
}

func (m *JobManager) ensureTerminalJobState(jobID string, cancelled bool, errMsg string) {
	rec := m.readNormalizedJob(jobID)
	if rec == nil || !isActiveJobState(normalizedJobState(rec)) {
		return
	}
	if cancelled {
		maps.Copy(rec, terminalJobFields("cancelled", 130, nil))
	} else {
		maps.Copy(rec, terminalJobFields("failed", 4, jobErrMap("job_failed", cmp.Or(strings.TrimSpace(errMsg), "job worker exited unexpectedly"), nil)))
	}
	_ = m.saveJobRecord(jobID, rec)
	emitControlEvent(m.onEvent, remote.EventJobUpdated, rec)
}

// --- Job preparation, standard runs & rerun bindings ---

func (m *JobManager) reqPrepareJobs(ctx context.Context, params map[string]any) (bool, []preparedJobItem) {
	checkCtxRPC(ctx)
	assertRPC(params != nil, "", "params must be an object")
	jobsRoot := filepath.Join(m.stateDir, jobsDirName)
	check(os.MkdirAll(jobsRoot, 0o700))
	action := cmp.Or(strings.ToLower(trimField(params, "action")), "start")
	queued := withLockVal(&m.mu, func() bool { return m.running || len(m.queue) > 0 })
	prepared, dirs, rows, reserved, committed, batch := []preparedJobItem(nil), []string(nil), []remoteJobRow(nil), map[string]struct{}{}, false, false
	defer func() {
		if !committed {
			for _, d := range dirs {
				_ = os.RemoveAll(d)
			}
		}
	}()
	addItem := func(jobID, jobDir, state string, q bool, extra, effParams map[string]any, req *preparedCommandRequest) {
		dirs = append(dirs, jobDir)
		rec := map[string]any{
			"job_id": jobID, "task_id": jobID, "status": state, "state": state, "queued": q,
			"code": nil, "created_at": nowRFC3339(), "finished_at": nil, "evidence_dir": nil, "run_path": nil,
		}
		maps.Copy(rec, extra)
		prepared = append(prepared, preparedJobItem{jobID: jobID, record: rec, params: effParams, req: req})
		rows = append(rows, remoteJobRow{JobID: jobID, State: state, JobJSON: string(must(json.Marshal(rec)))})
	}
	if action == "candidate_run" || action == "agent_bench" {
		extra := map[string]any{"preparation_stage": "preparing", "started_at": nil}
		var jobID, jobDir string
		if action == "candidate_run" {
			spec := mustRPC(validateCandidateRunParams(params))
			jobID, jobDir = m.reqAllocateJobDir(jobsRoot, params, reserved)
			b := slices.Clone(spec.Bundles)
			maps.Copy(extra, map[string]any{
				"kind": "run", "bundle": b[0], "bundles": b, "model_name": spec.ModelName, "engine_name": spec.EngineName,
				"engine_family": spec.EngineFamily, "backend": spec.Backend, "reasoning_mode": spec.ReasoningMode,
				"exclusivity": spec.InitialExclusivity, "run_id": nil, "remote_report_id": nil,
			})
		} else {
			spec := mustRPC(validateAgentBenchParams(params))
			jobID, jobDir = m.reqAllocateJobDir(jobsRoot, params, reserved)
			runDir := filepath.Join(jobDir, "results", "agent-bench-run")
			extra["kind"] = "agent_bench"
			extra["model_name"] = spec.ModelName
			extra["engine_name"] = spec.EngineName
			extra["engine_family"] = spec.EngineFamily
			extra["reasoning_mode"] = spec.ReasoningMode
			extra["agent_bench"] = map[string]any{
				"display_model":  spec.ModelName,
				"display_engine": spec.EngineName,
				"model":          spec.ModelPath,
				"engine":         spec.EnginePath,
				"agent_id":       spec.AgentID,
				"scenario":       spec.ScenarioID,
				"context":        spec.ContextTier,
				"reasoning_mode": spec.ReasoningMode,
				"repeats":        spec.Repeats,
				"stage":          "queued",
				"run_dir":        runDir,
			}
		}
		addItem(jobID, jobDir, "starting", queued, extra, cloneMapShallow(params), nil)
	} else {
		services := map[string]ServiceRecord{}
		for _, rec := range NewReceiptStore(ReceiptStoreOptions{StateDir: m.stateDir, DBRef: m.dbRef}).ListServices() {
			if rec.ServiceID != "" {
				services[rec.ServiceID] = rec
			}
		}
		listKey, itemKey, elemList := "", "", []string(nil)
		if (action == "resume" || action == "rerun") && params["remote_run_paths"] != nil {
			elemList, batch = extractStringSlice(params["remote_run_paths"])
			listKey, itemKey = "remote_run_paths", "from_run"
		} else if params["config_paths"] != nil {
			elemList, batch = extractStringSlice(params["config_paths"])
			listKey, itemKey = "config_paths", "config_path"
		}
		assertRPC(!batch || len(elemList) > 0, "", listKey+" must not be empty")
		paramItems := []map[string]any{params}
		if batch {
			paramItems = mapSlice(elemList, func(elem string) map[string]any {
				ep := cloneMapShallow(params)
				delete(ep, listKey)
				delete(ep, "job_id")
				ep[itemKey] = elem
				return ep
			})
		}
		for i, ep := range paramItems {
			jobID, jobDir := m.reqAllocateJobDir(jobsRoot, ep, reserved)
			req, effParams := reqBuildJobCommandRequest(ctx, jobsRoot, jobID, ep, services)
			q := queued || i > 0
			addItem(jobID, jobDir, pick(q, "queued", "running"), q, map[string]any{"worker_pid": nil, "worker_start_ticks": nil, "forced_termination_reason": nil}, effParams, &req)
		}
	}
	check(withAgentDBCtx(m.dbRef, m.stateDir, true, func(dbCtx context.Context, db *agentDB) error { return db.UpsertRemoteJobsBatch(dbCtx, rows) }))
	committed = true
	return batch, prepared
}

func (m *JobManager) reqAllocateJobDir(jobsRoot string, params map[string]any, reserved map[string]struct{}) (string, string) {
	jobID := randomHexID()
	if rawID := params["job_id"]; rawID != nil {
		s, ok := rawID.(string)
		assertRPC(ok && s != "", "", "invalid or duplicate job_id")
		jobID = s
	}
	_, dup := reserved[jobID]
	assertRPC(!dup, "", "invalid or duplicate job_id")
	assertRPC(validServiceID(jobID), "", "invalid job_id")
	exists := must(queryDBExists(m.dbRef, m.stateDir, `SELECT 1 FROM remote_jobs WHERE job_id = ? LIMIT 1;`, jobID))
	jobDir := filepath.Join(jobsRoot, jobID)
	assertRPC(!exists && os.Mkdir(jobDir, 0o700) == nil, "", "invalid or duplicate job_id")
	reserved[jobID] = struct{}{}
	return jobID, jobDir
}

func checkPrepErr(ctx context.Context, err error) {
	if err != nil {
		checkRPC(mapJobPrepareError(ctx, err))
	}
}

func reqBuildJobCommandRequest(ctx context.Context, jobsRoot, jobID string, params map[string]any, services map[string]ServiceRecord) (preparedCommandRequest, map[string]any) {
	action, outputRoot := cmp.Or(strings.ToLower(trimField(params, "action")), "start"), filepath.Join(jobsRoot, jobID, "results")
	var epOverride *jobServiceEndpoint
	if sid := stringField(params, "service_id"); sid != "" {
		rec, ok := services[sid]
		assertRPC(ok, "", "unknown service_id")
		assertRPC(rec.Status == "running", "", "service_not_running")
		epOverride = new(serviceRecordToEndpoint(rec))
	} else if rawURL := params["endpoint_url"]; rawURL != nil {
		urlStr := fmt.Sprint(rawURL)
		assertRPC(isLoopbackHTTPURL(urlStr), "", "remote jobs require a loopback endpoint")
		epOverride = &jobServiceEndpoint{URL: urlStr, ServerPID: extractOptionalInt(params["server_pid"])}
	}
	if (action == "resume" || action == "rerun") && stringField(params, "from_run") != "" {
		fromRun, bindingPath, effective := stringField(params, "from_run"), stringField(params, "service_binding_path"), cloneMapShallow(params)
		if action == "rerun" {
			if epOverride == nil || epOverride.ServerPID == nil {
				for _, sid := range slices.Sorted(maps.Keys(services)) {
					if services[sid].Status == "running" {
						epOverride = new(serviceRecordToEndpoint(services[sid]))
						break
					}
				}
				assertRPC(epOverride != nil && epOverride.ServerPID != nil, "", "running service is required for remote rerun")
			}
			if bindingPath == "" {
				var err error
				bindingPath, err = prepareRerunBinding(ctx, filepath.Join(jobsRoot, jobID), fromRun, *epOverride)
				checkPrepErr(ctx, err)
			}
			setNonEmpty(effective, "service_binding_path", bindingPath)
		}
		req := preparedCommandRequest{Command: pick(action == "resume", "resume", "run"), FromRun: fromRun, ServiceBindingPath: bindingPath, OutputRoot: outputRoot}
		if epOverride != nil {
			req.EndpointURL, req.ServerPID = epOverride.URL, epOverride.ServerPID
		}
		return req, effective
	}
	configPath := firstNonEmptyString(params["config"], params["config_path"])
	assertRPC(configPath != "", "", "job config path is required")
	loaded, err := config.LoadConfigWithBundle(configPath)
	checkPrepErr(ctx, err)
	if rawEP := subMap(loaded.Config, "endpoint"); rawEP != nil {
		if epOverride != nil {
			rawEP["url"] = epOverride.URL
			if epOverride.ServerPID != nil {
				rawEP["server_pid"] = int64(*epOverride.ServerPID)
			}
			if epOverride.ProcessStartTicks != nil {
				rawEP["process_start_ticks"] = *epOverride.ProcessStartTicks
			}
		} else {
			assertRPC(isLoopbackHTTPURL(stringField(rawEP, "url")), "", "remote jobs require a loopback endpoint")
		}
	}
	outMap := subMap(loaded.Config, "output")
	if outMap == nil {
		outMap = map[string]any{}
		loaded.Config["output"] = outMap
	}
	outMap["root"] = outputRoot
	checkPrepErr(ctx, config.ValidateRuntimeConfig(loaded.Config))
	return preparedCommandRequest{Command: "run", Loaded: loaded, OutputRoot: outputRoot}, cloneMapShallow(params)
}

func serviceRecordToEndpoint(rec ServiceRecord) jobServiceEndpoint {
	return jobServiceEndpoint{URL: loopbackPortEndpoint(rec.Port), ServerPID: new(int(rec.PID)), ProcessStartTicks: new(rec.StartTicks), ServedModel: rec.ServedModel}
}

func mapJobPrepareError(ctx context.Context, err error) *remote.RPCError {
	if _, ok := errors.AsType[*bundles.ContractError](err); ok {
		return rpcErrInvalid(sanitizeOrFallback(err.Error(), "invalid RPC parameters"))
	}
	return mapServicePlanError(ctx, err, "operation_failed")
}

func applyRunResult(record map[string]any, command string, res rt.RunResult) {
	if ev := deref(res.EvidenceDir); ev != "" {
		record["evidence_dir"], record["run_path"] = ev, ev
	}
	setNonEmpty(record, "run_id", deref(res.RunID))
	record["result"] = formatRunResultMap(command, res)
}

func (m *JobManager) runStandardJob(ctx context.Context, entry *activeJobEntry, record map[string]any) {
	jobID, req := stringField(record, "job_id"), entry.req
	if boolField(record, "queued") || normalizedJobState(record) == "queued" {
		record["queued"], record["state"], record["status"] = false, "running", "running"
		snap := m.persistJob(jobID, record, false, true)
		if !isActiveJobState(normalizedJobState(snap)) {
			return
		}
		emitControlEvent(m.onEvent, remote.EventJobUpdated, snap)
	}
	var recordMu sync.Mutex
	var rollingResources []map[string]any
	emitter, stopLive := m.startJobLiveTracker(jobID, record, &recordMu, &rollingResources)
	var res rt.RunResult
	switch {
	case m.execStandardFn != nil:
		res = m.execStandardFn(ctx, *req, emitter)
	case req.Command == "resume":
		res = rt.ExecuteBatchRun(ctx, rt.BatchRunOptions{ResumeFrom: req.FromRun, EndpointURL: req.EndpointURL, ServerPID: req.ServerPID, ServiceBinding: req.ServiceBindingPath, LiveEvents: emitter})
	case req.FromRun != "":
		res = rt.ExecuteSingleRun(ctx, rt.SingleRunOptions{RerunFrom: req.FromRun, OutputRoot: req.OutputRoot, EndpointURL: req.EndpointURL, ServerPID: req.ServerPID, ServiceBinding: req.ServiceBindingPath, LiveEvents: emitter})
	default:
		cfgPath := req.ConfigPath
		if cfgPath == "" && req.Loaded != nil {
			cfgPath = req.Loaded.Source
		}
		res = rt.ExecuteSingleRun(ctx, rt.SingleRunOptions{ConfigPath: cfgPath, Loaded: req.Loaded, OutputRoot: req.OutputRoot, LiveEvents: emitter})
	}
	stopLive()
	cancelled := res.ExitCode == 130 || ctx.Err() != nil || m.isJobCancelRequested(jobID)
	finalState, finalCode := pick(cancelled, "cancelled", pick(res.ExitCode == 0, "done", "failed")), pick(cancelled, 130, res.ExitCode)
	m.persistLocked(jobID, &recordMu, record, func(r map[string]any) {
		maps.Copy(r, terminalJobFields(finalState, finalCode, nil))
		applyRunResult(r, req.Command, res)
	})
}

func formatRunResultMap(command string, res rt.RunResult) map[string]any {
	return map[string]any{
		"command": command, "status": res.Status, "completeness": res.Completeness,
		"run_id": nullableString(deref(res.RunID)), "evidence_dir": nullableString(deref(res.EvidenceDir)),
		"limitations": pick(res.Limitations != nil, res.Limitations, []string{}), "details": res.Details,
	}
}

func prepareRerunBinding(ctx context.Context, jobDir, fromRun string, ep jobServiceEndpoint) (string, error) {
	return catchVal(func() string {
		if !isExistingDir(fromRun) || ep.URL == "" || ep.ServerPID == nil {
			return ""
		}
		ev, err := evidence.LoadTrialEvidence(fromRun, evidence.LoadOptions{Projection: true})
		if err != nil {
			return ""
		}
		rawCfg, err1 := ev.Input("config")
		rawBundle, err2 := ev.Input("bundle")
		if err1 != nil || rawCfg == nil || !config.IsLocalConfig(rawCfg) || err2 != nil || rawBundle == nil {
			return ""
		}
		cfg, epMap, engMap := cloneMapShallow(rawCfg), subMap(rawCfg, "endpoint"), subMap(rawCfg, "engine")
		mustErr(epMap != nil && engMap != nil, "invalid rerun source config")
		epMap, engMap = cloneMapShallow(epMap), cloneMapShallow(engMap)
		cfg["endpoint"], cfg["engine"] = epMap, engMap
		oldURL, newURL := must(url.Parse(stringField(epMap, "url"))), must(url.Parse(ep.URL))
		if args, ok := extractStringSlice(engMap["startup_args"]); ok {
			res := slices.Clone(args)
			for i, arg := range args {
				opt, inline, hasEq := strings.Cut(arg, "=")
				rep := ""
				if opt == "--host" && ((hasEq && inline == oldURL.Hostname()) || (!hasEq && i+1 < len(args) && args[i+1] == oldURL.Hostname())) {
					rep = newURL.Hostname()
				} else if opt == "--port" && (hasEq || i+1 < len(args)) {
					rep = cmp.Or(newURL.Port(), "80")
				}
				if rep != "" {
					if hasEq {
						res[i] = opt + "=" + rep
					} else {
						res[i+1] = rep
					}
				}
			}
			engMap["startup_args"] = res
		}
		ticks := deref(ep.ProcessStartTicks)
		if ep.ProcessStartTicks == nil {
			ticks = must(platforms.ProcessStartTicks(*ep.ServerPID))
		}
		epMap["url"], epMap["server_pid"], epMap["process_start_ticks"] = ep.URL, int64(*ep.ServerPID), ticks
		delete(epMap, "binding_path")
		delete(epMap, "binding_sha256")
		candDir, bindDir := filepath.Join(jobDir, "_rerun_candidate"), filepath.Join(jobDir, "_rerun_binding")
		defer func() { _ = os.RemoveAll(candDir); _ = os.RemoveAll(bindDir) }()
		check(os.MkdirAll(candDir, 0o700))
		bundlePath, candPath := filepath.Join(candDir, "bundle.json"), filepath.Join(candDir, "candidate.json")
		check(evidence.AtomicBytes(bundlePath, must(canonicaljson.MarshalCompact(rawBundle))))
		if bMap := subMap(cfg, "bundle"); bMap != nil {
			bCopy := cloneMapShallow(bMap)
			bCopy["path"] = bundlePath
			cfg["bundle"] = bCopy
		}
		check(evidence.AtomicBytes(candPath, must(canonicaljson.MarshalCompact(cfg))))
		details := must(preparation.BindLocalService(ctx, preparation.BindServiceOptions{CandidatePath: candPath, PID: *ep.ServerPID, Endpoint: ep.URL, OutDir: bindDir}))
		dstBinding := filepath.Join(jobDir, rerunServiceBindingFile)
		check(evidence.AtomicBytes(dstBinding, must(os.ReadFile(firstNonEmptyString(details["binding"], filepath.Join(bindDir, "binding.json"))))))
		return dstBinding
	})
}

// --- Exclusivity monitor & temp service lifecycle ---

func endpointPort(rawURL string) int {
	if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil {
		if p, err := strconv.Atoi(u.Port()); err == nil && p >= 1 && p <= 65535 {
			return p
		}
	}
	return 0
}

func probeExclusivity(tunnels *tunnelTracker, serverPID, port int) string {
	if port <= 0 || serverPID <= 0 {
		return exclusivityUnknown
	}
	if active, _ := tunnels.portStats(port); active > 0 {
		return exclusivityExternal
	}
	treePIDs := func(rootPID int) []int {
		out := []int{rootPID}
		if ticks, err := proctree.StartTicks(int64(rootPID)); err == nil {
			workers, _ := (proctree.Ops{}).DiscoverWorkers(proctree.Identity{PID: int64(rootPID), StartTicks: ticks}, 0, nil, false)
			for _, w := range workers {
				if pid := int(w.PID); pid > 0 {
					out = append(out, pid)
				}
			}
		}
		return dedupe(out)
	}
	conns, err := platforms.ListProcessTreeEstablishedTCP(treePIDs(serverPID))
	if err != nil {
		return exclusivityUnknown
	}
	var est []platforms.TCPSocket
	for _, c := range conns {
		if c.LocalPort == port && c.RemotePort > 0 && c.RemoteIP.IsValid() {
			est = append(est, c)
		}
	}
	if len(est) == 0 {
		return exclusivityExclusive
	}
	ownConns, err := platforms.ListProcessTreeEstablishedTCP(treePIDs(os.Getpid()))
	if err != nil {
		return exclusivityUnknown
	}
	own := map[int]struct{}{}
	for _, c := range ownConns {
		if c.RemotePort == port && platforms.IsLoopbackAddr(c.RemoteIP) {
			own[c.LocalPort] = struct{}{}
		}
	}
	for _, c := range est {
		if _, ok := own[c.RemotePort]; !platforms.IsLoopbackAddr(c.RemoteIP) || !ok {
			return exclusivityExternal
		}
	}
	return exclusivityExclusive
}

func startExclusivityWatch(ctx context.Context, record map[string]any, recordMu *sync.Mutex, tunnels *tunnelTracker, ep jobServiceEndpoint, publish func()) func() {
	port, serverPID := endpointPort(ep.URL), deref(ep.ServerPID)
	return spawnStoppable(func(stop <-chan struct{}) {
		activeBefore, openedTotal := tunnels.portStats(port)
		openedBefore := openedTotal - activeBefore
		note := func(status string) bool {
			if _, curOpened := tunnels.portStats(port); curOpened != openedBefore {
				status = exclusivityExternal
			}
			changed, isExt := false, false
			withLock(recordMu, func() {
				prev := stringField(record, "exclusivity")
				merged := pick(prev == exclusivityExternal || status == exclusivityExternal, exclusivityExternal,
					pick((prev == "" || prev == exclusivityExclusive) && status == exclusivityExclusive, exclusivityExclusive, exclusivityUnknown))
				if changed = merged != prev; changed {
					record["exclusivity"] = merged
				}
				isExt = merged == exclusivityExternal
			})
			if changed {
				callIf(publish)
			}
			return isExt
		}
		for {
			if note(probeExclusivity(tunnels, serverPID, port)) {
				return
			}
			t := time.NewTimer(exclusivityPollInterval)
			select {
			case <-stop:
				t.Stop()
				note(exclusivityExclusive)
				return
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
	})
}

type serviceStartupError struct {
	code, logTail string
	exitCode      *int
}

func (e *serviceStartupError) Error() string { return e.code }

func formatJobError(err error) map[string]any {
	if s, ok := errors.AsType[*serviceStartupError](err); ok {
		out, details := jobErrMap(s.code, s.code, []string{s.code}), map[string]any{}
		if s.exitCode != nil {
			details["exit_code"] = *s.exitCode
		}
		setNonEmpty(details, "log_tail", s.logTail)
		if len(details) > 0 {
			out["details"] = details
		}
		return out
	}
	msg := cmp.Or(strings.TrimSpace(err.Error()), "job_failed")
	return jobErrMap(msg, msg, []string{msg})
}

func verifyJobServiceIdentity(ep jobServiceEndpoint) error {
	if ep.ServerPID == nil || ep.ProcessStartTicks == nil {
		return errors.New("service_identity_changed")
	}
	if ticks, err := platforms.ProcessStartTicks(*ep.ServerPID); err != nil || ticks != *ep.ProcessStartTicks {
		return errors.New("service_identity_changed")
	}
	return nil
}

func (m *JobManager) reqLaunchTempServiceFromCandidate(ctx context.Context, st *tempJobState, candidateTOML, defaultFamily, defaultAdapter string, port int, modelName, engineName string) jobServiceEndpoint {
	desc := must(config.DescribeCandidateTyped(ctx, candidateTOML, config.DescribeOptions{}))
	mustErr(len(desc.Launch.Argv) > 0, "serve plan has invalid argv")
	family := cmp.Or(desc.Family, defaultFamily)
	plan := servicePlanResult{
		ServePlan: preparation.ServePlan{
			SchemaVersion: preparation.SchemaVersion, Argv: slices.Clone(desc.Launch.Argv),
			Endpoint: desc.Endpoint.URL, WorkingDirectory: deref(desc.Launch.WorkingDirectory), Environment: maps.Clone(desc.Launch.Environment),
			Family: family, Adapter: cmp.Or(desc.Adapter, defaultAdapter), ModelPath: desc.Assets.Model.Path, ContextSize: desc.Conditions.ContextSize,
		},
		ExtraArgs: []string{}, Command: encodeDisplayCommand(desc.Launch.Argv), Engine: family, EnginePath: desc.Launch.Argv[0],
	}
	parsed := parsedServiceStart{serviceID: randomHexID(), requestedPort: port, readyTimeout: defaultReadyTimeout}
	serviceDir, actualPort, rpcErr := st.svcMgr.reserveServiceSlot(parsed)
	checkRPCMsg(rpcErr)
	rec, rpcErr := st.svcMgr.launchPreparedService(parsed, map[string]any{"model_name": modelName, "engine_name": engineName}, serviceDir, actualPort, plan)
	checkRPCMsg(rpcErr)
	settledCh := withLockVal(&st.svcMgr.mu, func() <-chan struct{} {
		if ms := st.svcMgr.managed[rec.ServiceID]; ms != nil {
			return ms.settled
		}
		return nil
	})
	abort := func(err error) { _ = cleanupTempService(st.svcMgr, rec.ServiceID, false); check(err) }
	for {
		if ctx.Err() != nil || m.isJobCancelRequested(st.jobID) {
			abort(context.Canceled)
		}
		cur, err := st.svcMgr.receipts.GetService(rec.ServiceID)
		if err != nil {
			abort(&serviceStartupError{code: "engine_start_failed"})
		}
		if cur.Status == "running" {
			st.tempServiceID = rec.ServiceID
			return serviceRecordToEndpoint(cur)
		}
		if cur.Status != "starting" {
			tail := strings.Join(cur.LogTail, "\n")
			abort(&serviceStartupError{code: cmp.Or(strings.TrimSpace(cur.Error), "engine_start_failed"), exitCode: cur.ExitCode, logTail: tail[:min(len(tail), 2048)]})
		}
		t := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			abort(context.Canceled)
		case <-settledCh:
			t.Stop()
			settledCh = nil
		case <-t.C:
		}
	}
}

func cleanupTempService(svcMgr *ServiceManager, serviceID string, removeStopped bool) string {
	if svcMgr == nil || serviceID == "" {
		return ""
	}
	if rec, err := svcMgr.receipts.GetService(serviceID); err != nil || !isTerminalServiceStatus(rec.Status) {
		if _, err := svcMgr.Stop(context.Background(), serviceID, defaultStopTimeout); err != nil {
			return cmp.Or(strings.TrimSpace(err.Error()), "service_stop_failed")
		}
	}
	if removeStopped {
		_ = svcMgr.RemoveStopped(serviceID)
	}
	return ""
}

func removeDirectChildDir(parentDir, targetDir string) error {
	cleanParent, cleanTarget := filepath.Clean(strings.TrimSpace(parentDir)), filepath.Clean(strings.TrimSpace(targetDir))
	if parentDir == "" || targetDir == "" {
		return nil
	}
	if base := filepath.Base(cleanTarget); base == "" || base == "." || base == ".." || filepath.Dir(cleanTarget) != cleanParent {
		return errors.New("path_outside_parent")
	}
	if isSymlinkPath(cleanParent) || isSymlinkPath(cleanTarget) {
		return errors.New("symlink_refused")
	}
	if info, err := os.Lstat(cleanTarget); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil || !info.IsDir() {
		return cmp.Or(err, errors.New("not_a_directory"))
	}
	return os.RemoveAll(cleanTarget)
}

func dirtyRecoveryFields(ep jobServiceEndpoint) (string, string) {
	statePath, err := rt.ResolveHostStatePath("")
	if err != nil {
		return "", ""
	}
	state, err := hostlock.ReadStateFile(statePath)
	if err != nil || state == nil || !state.Dirty || state.DirtyToken == "" ||
		(ep.ServerPID != nil && ep.ProcessStartTicks != nil && state.ServerPID == int64(*ep.ServerPID) && state.ProcessStartTicks == *ep.ProcessStartTicks) {
		return "", ""
	}
	if state.ServerPID > 0 {
		if ticks, err := platforms.ProcessStartTicks(int(state.ServerPID)); err == nil && ticks == state.ProcessStartTicks {
			return "", ""
		} else if pfe, ok := errors.AsType[*evidence.PreflightError](err); err != nil && !(ok && pfe.Code == "service_process_unavailable") && !errors.Is(err, os.ErrNotExist) {
			return "", ""
		}
	}
	if state.LocalService != nil && rt.RequireGone(state.LocalService.Service, platforms.ProcessStartTicks) != nil {
		return "", ""
	}
	return state.DirtyToken, dirtyRecoveryNote
}

type candidateRunSpec struct {
	ModelPath, ModelName, EnginePath, EngineName, EngineFamily string
	Installation, RuntimeReceipt, ReasoningMode, Backend       string
	ReuseServiceID, InitialExclusivity                         string
	Bundles                                                    []string
	ContextSize                                                *int
}

type candidateBundleTarget struct{ bundleID, candidateTOML string }

type tempJobState struct {
	jobID, jobDir, opsDir, tempServiceID string
	svcMgr                               *ServiceManager
	stopWatch                            func()
	record                               map[string]any
	recordMu                             sync.Mutex
}

func (st *tempJobState) cleanupEphemeral(succeeded bool) string {
	callIf(st.stopWatch)
	st.stopWatch = nil
	sid := st.tempServiceID
	st.tempServiceID = ""
	reason := cleanupTempService(st.svcMgr, sid, succeeded)
	if reason != "" {
		withLock(&st.recordMu, func() { st.record["temp_service_stop_error"] = reason })
	}
	_ = removeDirectChildDir(st.jobDir, st.opsDir)
	return reason
}

func (m *JobManager) updateTempJob(st *tempJobState, mutate func(map[string]any)) {
	m.persistLocked(st.jobID, &st.recordMu, st.record, mutate)
}

func (m *JobManager) runTempServiceJob(ctx context.Context, jobDir string, record map[string]any, body func(*tempJobState) error, onErr func(*tempJobState, bool, error)) {
	svcMgr := m.services
	if svcMgr == nil {
		svcMgr = &ServiceManager{stateDir: m.stateDir, receipts: NewReceiptStore(ReceiptStoreOptions{StateDir: m.stateDir, DBRef: m.dbRef}), onEvent: m.onEvent, reservedPorts: map[int]struct{}{}, managed: map[string]*managedService{}, adopted: map[string]context.CancelFunc{}}
		defer svcMgr.Close()
	}
	st := &tempJobState{jobID: stringField(record, "job_id"), jobDir: jobDir, opsDir: filepath.Join(jobDir, "ops"), svcMgr: svcMgr, record: record}
	defer func() {
		if st.cleanupEphemeral(withLockVal(&st.recordMu, func() bool { return stringField(st.record, "state") == "done" })) != "" {
			m.updateTempJob(st, nil)
		}
	}()
	if err := body(st); err != nil {
		st.cleanupEphemeral(false)
		onErr(st, errors.Is(err, context.Canceled) || ctx.Err() != nil, err)
	}
}

func failJobSetup(m *JobManager, record map[string]any, clearStage bool, err error) {
	if clearStage {
		record["preparation_stage"] = ""
	}
	maps.Copy(record, terminalJobFields("failed", 4, formatJobError(err)))
	m.persistJob(stringField(record, "job_id"), record, true, true)
}

func validateCandidateRunParams(params map[string]any) (candidateRunSpec, *remote.RPCError) {
	return catchRPC(func() candidateRunSpec {
		modelRaw, engineRaw := firstTrimmed(params["model_path"], params["model"]), firstTrimmed(params["installation"], params["engine_path"], params["engine"])
		assertRPC(modelRaw != "", "", "model_path is required")
		assertRPC(engineRaw != "", "", "engine_path is required")
		items, ok := extractStringSlice(params["bundles"])
		assertRPC(ok && len(items) > 0, "", "bundles must contain at least 1 bundle ID")
		bundleIDs := mapSlice(items, func(s string) string {
			bid := strings.TrimSpace(s)
			assertRPC(validServiceID(bid), "", "invalid bundle ID")
			return bid
		})
		assertRPC(len(dedupe(bundleIDs)) == len(bundleIDs), "", "duplicate or invalid bundle ID")
		ctxPtr := reqIntParam(params, "context_size", 1, 0, "invalid context_size")
		reasoningMode := ""
		if rawMode := params["reasoning_mode"]; rawMode != nil {
			m, ok := rawMode.(string)
			tm := strings.TrimSpace(m)
			assertRPC(ok && (tm == "" || tm == "off" || tm == "on"), "", "invalid reasoning_mode")
			reasoningMode = tm
		}
		reuseID := ""
		if raw := pick[any](params["reuse_service_id"] != nil, params["reuse_service_id"], params["service_id"]); raw != nil {
			s, ok := raw.(string)
			assertRPC(ok && strings.TrimSpace(s) != "", "", "invalid reuse_service_id")
			reuseID = strings.TrimSpace(s)
		}
		return candidateRunSpec{
			ModelPath: modelRaw, ModelName: cmp.Or(trimField(params, "model_name"), filePathStem(modelRaw)),
			EnginePath: firstTrimmed(params["engine_path"], params["engine"], engineRaw),
			EngineName: stringField(params, "engine_name"), EngineFamily: firstTrimmed(params["engine_family"], params["family"]),
			Installation: trimField(params, "installation"), RuntimeReceipt: trimField(params, "runtime_receipt"),
			Bundles: bundleIDs, ContextSize: ctxPtr, ReasoningMode: reasoningMode,
			Backend: trimField(params, "backend"), ReuseServiceID: reuseID, InitialExclusivity: stringField(params, "initial_exclusivity"),
		}
	})
}

func (m *JobManager) runCandidateJob(ctx context.Context, jobDir string, params, record map[string]any) {
	spec, rpcErr := validateCandidateRunParams(params)
	resultsRoot := filepath.Join(jobDir, "results")
	if rpcErr != nil {
		failJobSetup(m, record, true, errors.New(rpcErr.Message))
		return
	}
	if err := os.MkdirAll(resultsRoot, 0o700); err != nil {
		failJobSetup(m, record, true, err)
		return
	}
	m.runTempServiceJob(ctx, jobDir, record, func(st *tempJobState) error {
		return catchErr(func() {
			m.setCandidateStage(st, "preparing", map[string]any{"queued": false, "started_at": cmp.Or(stringField(st.record, "started_at"), nowRFC3339())})
			var reusedEP *jobServiceEndpoint
			if spec.ReuseServiceID != "" {
				rec, err := st.svcMgr.receipts.GetService(spec.ReuseServiceID)
				mustErr(err == nil, "unknown service_id")
				mustErr(rec.Status == "running", "service_not_running")
				ep := serviceRecordToEndpoint(rec)
				check(verifyJobServiceIdentity(ep))
				reusedEP = &ep
			}
			targets, port, family := reqPrepareCandidatesSync(ctx, spec, st.opsDir, resultsRoot, reusedEP)
			withLock(&st.recordMu, func() { st.record["engine_family"] = family })
			activeEP := deref(reusedEP)
			if reusedEP == nil {
				m.setCandidateStage(st, "starting_engine", nil)
				activeEP = m.reqLaunchTempServiceFromCandidate(ctx, st, targets[0].candidateTOML, "", "local_openai_v1", port, spec.ModelName, spec.EngineName)
			}
			st.stopWatch = startExclusivityWatch(ctx, st.record, &st.recordMu, m.tunnels, activeEP, func() { m.updateTempJob(st, nil) })
			completedRuns, rollingResources := []string{}, []map[string]any(nil)
			for _, target := range targets {
				if ctx.Err() != nil || m.isJobCancelRequested(st.jobID) {
					check(context.Canceled)
				}
				check(verifyJobServiceIdentity(activeEP))
				m.setCandidateStage(st, "binding", map[string]any{"bundle": target.bundleID, "candidate_path": target.candidateTOML})
				boundDir := filepath.Join(st.opsDir, "bound", target.bundleID)
				must(preparation.BindService(ctx, preparation.BindServiceOptions{CandidatePath: target.candidateTOML, PID: *activeEP.ServerPID, Endpoint: activeEP.URL, OutDir: boundDir}))
				boundTOML := filepath.Join(boundDir, "config.toml")
				loaded := must(config.LoadConfigWithBundle(boundTOML))
				extra := map[string]any{"state": "running", "status": "running", "config_path": boundTOML}
				setNonEmpty(extra, "backend", stringField(subMap(loaded.Config, "engine"), "backend"))
				m.setCandidateStage(st, "", extra)
				emitter, stopTail := m.startJobLiveTracker(st.jobID, st.record, &st.recordMu, &rollingResources)
				recToken, recNote := dirtyRecoveryFields(activeEP)
				res := rt.ExecuteSingleRun(ctx, rt.SingleRunOptions{ConfigPath: boundTOML, OutputRoot: resultsRoot, RecoveryToken: recToken, RecoveryNote: recNote, LiveEvents: emitter})
				stopTail()
				withLock(&st.recordMu, func() { applyRunResult(st.record, "run", res); st.record["code"] = res.ExitCode })
				if res.ExitCode != 0 {
					final := pick(res.ExitCode == 130 || m.isJobCancelRequested(st.jobID), "cancelled", "failed")
					fin := map[string]any{"state": final, "status": final, "finished_at": nowRFC3339()}
					if final == "failed" {
						reason := firstOr(res.Limitations, "run_failed")
						fin["error"] = jobErrMap(reason, reason, slices.Clone(res.Limitations))
					}
					st.cleanupEphemeral(false)
					m.setCandidateStage(st, "", fin)
					return
				}
				if ev := deref(res.EvidenceDir); ev != "" {
					completedRuns = append(completedRuns, ev)
				}
			}
			callIf(st.stopWatch)
			st.stopWatch = nil
			reportID := "report-" + st.jobID
			reportDir := filepath.Join(m.stateDir, "reports", reportID)
			check(os.MkdirAll(filepath.Dir(reportDir), 0o700))
			exported, rpcErr := exportReportDirect(ctx, "", completedRuns, "", reportDir, nil, nil)
			checkRPCMsg(rpcErr)
			exclusivity := withLockVal(&st.recordMu, func() string { return stringField(st.record, "exclusivity") })
			check(writeAtomicPrivateJSON(filepath.Join(reportDir, "provenance.json"), map[string]any{
				"verified_from_raw": exported["verified_from_raw"] == true, "verification": firstNonEmptyString(exported["verification"], "raw_evidence"),
				"run_paths": slices.Clone(completedRuns), "exclusivity": exclusivity,
			}))
			cancelled := ctx.Err() != nil || m.isJobCancelRequested(st.jobID)
			st.cleanupEphemeral(!cancelled)
			if cancelled {
				m.setCandidateStage(st, "", terminalJobFields("cancelled", 130, nil))
				return
			}
			fin := terminalJobFields("done", 0, nil)
			fin["run_paths"], fin["remote_report_id"] = slices.Clone(completedRuns), reportID
			m.setCandidateStage(st, "", fin)
		})
	}, func(st *tempJobState, cancelled bool, err error) {
		m.setCandidateStage(st, "", pick(cancelled, terminalJobFields("cancelled", 130, nil), terminalJobFields("failed", 4, formatJobError(err))))
	})
}

func (m *JobManager) setCandidateStage(st *tempJobState, stage string, extra map[string]any) {
	m.updateTempJob(st, func(rec map[string]any) { rec["preparation_stage"] = stage; maps.Copy(rec, extra) })
}

func reqPrepareCandidatesSync(ctx context.Context, spec candidateRunSpec, opsDir, resultsRoot string, reusedEP *jobServiceEndpoint) ([]candidateBundleTarget, int, string) {
	for _, sub := range []string{"candidates", "bound"} {
		check(os.MkdirAll(filepath.Join(opsDir, sub), 0o700))
	}
	instPath, family := "", ""
	for _, cand := range []string{spec.Installation, spec.EnginePath} {
		if cand != "" {
			if f := pick(isExistingDir(cand), filepath.Join(cand, "installation.json"), cand); filepath.Base(f) == "installation.json" && isPlainRegularFile(f) {
				instPath, family = f, cmp.Or(stringField(must(readExistingJSONMap(f)), "family"), spec.EngineFamily)
				break
			}
		}
	}
	if instPath == "" {
		resolveReceiptExe := func(receiptPath string) string {
			doc, err := readExistingJSONMap(receiptPath)
			mustErr(err == nil && len(doc) > 0, "engine_binary_not_found")
			relBin := stringField(doc, "engine_binary")
			if profile := stringField(doc, "profile"); relBin == "" && profile != "" && !strings.ContainsAny(profile, "/\\") {
				if raw, pErr := fs.ReadFile(embeddeddata.FS(), "community/profile/"+profile+".json"); pErr == nil {
					if pDoc, _ := decodeJSONObject(raw); pDoc != nil {
						relBin = stringField(pDoc, "engine_binary")
					}
				}
			}
			mustErr(relBin != "", "engine_binary_not_found")
			return must(evidence.ResolvePathStrict(filepath.Join(filepath.Dir(receiptPath), relBin)))
		}
		var exePath string
		switch {
		case spec.RuntimeReceipt != "":
			exePath = resolveReceiptExe(spec.RuntimeReceipt)
		case isExistingDir(spec.EnginePath):
			exePath = preparation.ResolveEngineDirBinary(spec.EnginePath)
			mustErr(exePath != "", "engine_binary_not_found")
		default:
			info, sErr := os.Stat(spec.EnginePath)
			mustErr(sErr == nil && !info.IsDir(), "engine_binary_not_found")
			if filepath.Base(spec.EnginePath) == "runtime-receipt.json" {
				exePath = resolveReceiptExe(spec.EnginePath)
			} else if rec := preparation.FindBinaryRuntimeReceipt(spec.EnginePath); rec != "" {
				exePath = resolveReceiptExe(rec)
			} else {
				exePath = must(evidence.ResolvePathStrict(spec.EnginePath))
			}
		}
		family, instPath = cmp.Or(spec.EngineFamily, "llama-cpp"), filepath.Join(opsDir, "auto-installation", "installation.json")
		execRes := must(engines.InitInstallation(ctx, engines.InitInstallationOptions{Family: family, Executable: exePath, OutPath: instPath}))
		mustErr(execRes.ExitCode == 0, firstOr(execRes.Limitations, "engine_installation_init_failed"))
	}
	port, serverPID, servedModel := 0, (*int)(nil), ""
	if reusedEP == nil {
		port = must(allocateServicePort(map[int]struct{}{}, false))
	} else {
		port = endpointPort(reusedEP.URL)
		mustErr(port > 0, "invalid_reused_service_endpoint")
		serverPID, servedModel = reusedEP.ServerPID, strings.TrimSpace(reusedEP.ServedModel)
	}
	outPaths := mapSlice(spec.Bundles, func(b string) string { return filepath.Join(opsDir, "candidates", b) })
	targets := mapSlice(spec.Bundles, func(b string) candidateBundleTarget {
		return candidateBundleTarget{b, filepath.Join(opsDir, "candidates", b, "candidate.toml")}
	})
	must(preparation.CreateCandidate(ctx, preparation.CreateCandidateOptions{
		Installation: instPath, Model: spec.ModelPath, Bundle: spec.Bundles[0], Bundles: spec.Bundles,
		Out: outPaths[0], Outs: outPaths, Results: resultsRoot, Port: &port, ContextSize: spec.ContextSize,
		ReasoningMode: spec.ReasoningMode, ServedModel: servedModel, ServicePID: serverPID,
	}))
	return targets, port, family
}

func filePathStem(raw string) string {
	base := filepath.Base(strings.TrimRight(raw, `/\`))
	if dot := strings.LastIndexByte(base, '.'); dot > 0 {
		return base[:dot]
	}
	return base
}

// --- Agent Interaction benchmark execution ---

type agentBenchSpec struct {
	ModelPath, ModelName, EnginePath, EngineName, EngineFamily, Installation, RuntimeReceipt string
	AgentID, ScenarioID, ReasoningMode                                                       string
	ContextTier, Repeats                                                                     int
}

func validateAgentBenchParams(params map[string]any) (agentBenchSpec, *remote.RPCError) {
	return catchRPC(func() agentBenchSpec {
		modelRaw := firstTrimmed(params["model_path"], params["model"])
		assertRPC(modelRaw != "", "", "model_path is required")
		instRaw := trimField(params, "installation")
		engineRaw := firstTrimmed(params["engine_path"], params["engine"], instRaw, params["runtime_receipt"])
		assertRPC(engineRaw != "", "", "engine_path is required")
		agentID := strings.ToLower(trimField(params, "agent_id"))
		assertRPC(agentID != "", "", "agent_id is required")
		_, drvErr := agentbench.LookupDriver(agentID)
		assertRPC(drvErr == nil, "", "agent_driver_unsupported")

		ctxPtr := extractOptionalInt(pick[any](params["context_tier"] != nil, params["context_tier"], pick[any](params["context_size"] != nil, params["context_size"], params["context"])))
		ctxTier := int(agentbench.Tier200K)
		if ctxPtr != nil {
			ctxTier = *ctxPtr
		}
		assertRPC(agentbench.ValidContextTier(int64(ctxTier)), "", "context_unsupported")

		scenarioRaw := cmp.Or(trimField(params, "scenario"), trimField(params, "scenario_id"), agentbench.DefaultScenarioID)
		scenarioID, scErr := agentbench.ValidateScenarioID(scenarioRaw)
		assertRPC(scErr == nil, "", "invalid_scenario")

		reasoningMode := "off"
		if rawMode, exists := params["reasoning_mode"]; exists && rawMode != nil {
			modeStr, ok := rawMode.(string)
			assertRPC(ok, "", "invalid_reasoning_mode")
			modeStr = strings.ToLower(strings.TrimSpace(modeStr))
			if modeStr != "" {
				reasoningMode = modeStr
			}
		}
		assertRPC(reasoningMode == "off", "", "invalid_reasoning_mode")

		repeats := 1
		if rawRep, exists := params["repeats"]; exists && rawRep != nil {
			repVal, ok := jsonNumberInt(rawRep)
			assertRPC(ok && (repVal == 0 || repVal == 1), "", "invalid_repeats")
		}
		fam := iyengine.CanonicalID(cmp.Or(trimField(params, "engine_family"), pick(instRaw == "", "llama-cpp", "")))
		if fam != "" {
			if caps, ok := iyengine.CapabilitiesOf(fam); ok {
				assertRPC(caps.SupportsAgentBench, "", "engine_agent_bench_unsupported")
			}
		}
		return agentBenchSpec{
			ModelPath:      modelRaw,
			ModelName:      cmp.Or(trimField(params, "model_name"), filePathStem(modelRaw)),
			EnginePath:     engineRaw,
			EngineName:     cmp.Or(trimField(params, "engine_name"), filepath.Base(engineRaw)),
			EngineFamily:   fam,
			Installation:   instRaw,
			RuntimeReceipt: trimField(params, "runtime_receipt"),
			AgentID:        agentID,
			ScenarioID:     scenarioID,
			ReasoningMode:  reasoningMode,
			ContextTier:    ctxTier,
			Repeats:        repeats,
		}
	})
}

func (m *JobManager) reqLaunchTempServiceFromPlan(ctx context.Context, st *tempJobState, plan servicePlanResult, port int, modelName, engineName string) jobServiceEndpoint {
	parsed := parsedServiceStart{serviceID: randomHexID(), requestedPort: port, readyTimeout: defaultReadyTimeout}
	serviceDir, actualPort, rpcErr := st.svcMgr.reserveServiceSlot(parsed)
	checkRPCMsg(rpcErr)
	rec, rpcErr := st.svcMgr.launchPreparedService(parsed, map[string]any{"model_name": modelName, "engine_name": engineName}, serviceDir, actualPort, plan)
	checkRPCMsg(rpcErr)
	settledCh := withLockVal(&st.svcMgr.mu, func() <-chan struct{} {
		if ms := st.svcMgr.managed[rec.ServiceID]; ms != nil {
			return ms.settled
		}
		return nil
	})
	abort := func(err error) { _ = cleanupTempService(st.svcMgr, rec.ServiceID, false); check(err) }
	for {
		if ctx.Err() != nil || m.isJobCancelRequested(st.jobID) {
			abort(context.Canceled)
		}
		cur, err := st.svcMgr.receipts.GetService(rec.ServiceID)
		if err != nil {
			abort(&serviceStartupError{code: "engine_start_failed"})
		}
		if cur.Status == "running" {
			st.tempServiceID = rec.ServiceID
			return serviceRecordToEndpoint(cur)
		}
		if cur.Status != "starting" {
			tail := strings.Join(cur.LogTail, "\n")
			abort(&serviceStartupError{code: cmp.Or(strings.TrimSpace(cur.Error), "engine_start_failed"), exitCode: cur.ExitCode, logTail: tail[:min(len(tail), 2048)]})
		}
		t := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			abort(context.Canceled)
		case <-settledCh:
			t.Stop()
		case <-t.C:
		}
	}
}

func mapRemoteAgentStage(evStage string) string {
	switch strings.TrimSpace(evStage) {
	case "starting_proxy", "calibrating", "materializing_workspace":
		return "calibrating"
	case "running_agent":
		return "running"
	case "verifying", "sealing", "analyzing":
		return "verifying"
	default:
		return ""
	}
}

func (m *JobManager) runAgentBenchJob(ctx context.Context, jobDir string, params, record map[string]any) {
	spec, rpcErr := validateAgentBenchParams(params)
	if rpcErr != nil {
		failJobSetup(m, record, false, errors.New(rpcErr.Message))
		return
	}
	runDir := filepath.Join(jobDir, "results", "agent-bench-run")
	m.runTempServiceJob(ctx, jobDir, record, func(st *tempJobState) error {
		return catchErr(func() {
			m.setAgentBenchStage(st, "preparing", "starting", nil, map[string]any{"queued": false, "started_at": cmp.Or(stringField(st.record, "started_at"), nowRFC3339())})
			serveDir := filepath.Join(st.opsDir, "serve")
			check(os.MkdirAll(serveDir, 0o700))
			check(os.MkdirAll(filepath.Dir(runDir), 0o700))

			m.setAgentBenchStage(st, "starting_service", "starting", nil, nil)
			port := must(allocateServicePort(map[int]struct{}{}, false))
			planParams := map[string]any{
				"model_path":   spec.ModelPath,
				"engine_path":  spec.EnginePath,
				"context_size": spec.ContextTier,
			}
			if spec.Installation != "" {
				planParams["installation"] = spec.Installation
			}
			if spec.RuntimeReceipt != "" {
				planParams["runtime_receipt"] = spec.RuntimeReceipt
			}
			if spec.EngineFamily != "" {
				planParams["engine_family"] = spec.EngineFamily
			}
			plan := reqServicePlanDirect(ctx, planParams, parsedServiceStart{readyTimeout: defaultReadyTimeout, extraArgs: []string{}}, serveDir, port)
			ep := m.reqLaunchTempServiceFromPlan(ctx, st, plan, port, spec.ModelName, spec.EngineName)
			check(verifyJobServiceIdentity(ep))

			st.stopWatch = startExclusivityWatch(ctx, st.record, &st.recordMu, m.tunnels, ep, func() { m.updateTempJob(st, nil) })
			family := iyengine.CanonicalID(cmp.Or(plan.Family, spec.EngineFamily))
			caps, _ := iyengine.CapabilitiesOf(family)
			supportsResp := caps.SupportsNativeResponsesAPI
			m.setAgentBenchStage(st, "calibrating", "running", nil, nil)

			runFn := m.execAgentBenchFn
			if runFn == nil {
				runFn = agentbench.Run
			}
			var serverPID int
			if ep.ServerPID != nil {
				serverPID = *ep.ServerPID
			}
			res, runErr := runFn(ctx, agentbench.RunOptions{
				RunID:                     st.jobID,
				RunDir:                    runDir,
				UpstreamBaseURL:           ep.URL,
				ServedModel:               cmp.Or(ep.ServedModel, spec.ModelName),
				ModelDisplayName:          spec.ModelName,
				EngineAdapter:             cmp.Or(family, plan.Adapter),
				EngineRelease:             spec.EngineName,
				AgentID:                   spec.AgentID,
				ScenarioID:                spec.ScenarioID,
				ContextTier:               int64(spec.ContextTier),
				UpstreamSupportsResponses: &supportsResp,
				ServerPID:                 serverPID,
				OnProgress: func(ev agentbench.ProgressEvent) {
					mapped := mapRemoteAgentStage(ev.Stage)
					m.setAgentBenchStage(st, mapped, "", func(ab map[string]any) {
						if ev.Turn == nil {
							return
						}
						turn := ev.Turn
						if prev, _ := jsonNumberInt(ab["current_turn"]); turn.TurnIndex > prev {
							ab["current_turn"] = turn.TurnIndex
						}
						if turn.Role == proxy.TurnRolePrimary {
							prev, _ := jsonNumberInt(ab["primary_turns"])
							if turn.PrimaryIndex > prev {
								ab["primary_turns"] = turn.PrimaryIndex
							} else {
								ab["primary_turns"] = prev + 1
							}
						}
						if turn.PromptTokens != nil && *turn.PromptTokens > 0 {
							ab["current_prompt_tokens"] = *turn.PromptTokens
							if turn.CachedTokens != nil && *turn.CachedTokens >= 0 {
								ab["last_cache_hit_rate"] = min(1.0, max(0.0, float64(*turn.CachedTokens)/float64(*turn.PromptTokens)))
							}
						}
						if turn.TTFTMS != nil {
							ab["last_ttft_ms"] = *turn.TTFTMS
						}
						if turn.EngineTimings != nil && turn.EngineTimings.PredictedPerSecond != nil {
							ab["last_decode_tps"] = *turn.EngineTimings.PredictedPerSecond
						} else if turn.ClientDecodeTPS != nil {
							ab["last_decode_tps"] = *turn.ClientDecodeTPS
						}
						if turn.ToolCallsCount > 0 {
							prev, _ := jsonNumberInt(ab["tool_calls_count"])
							ab["tool_calls_count"] = prev + turn.ToolCallsCount
						}
					}, nil)
				},
			})

			nowTS := nowRFC3339()
			cancelled := ctx.Err() != nil || m.isJobCancelRequested(st.jobID) || (res != nil && res.Execution != nil && res.Execution.Cancelled)
			if res != nil && res.ReadState == agentbench.ReadStateReadable {
				if raw, mErr := json.Marshal(res); mErr == nil {
					_ = execDBWrite(m.dbRef, m.stateDir, true, `UPDATE remote_jobs SET agent_bench_result_json = ?, updated_at = ? WHERE job_id = ?;`, string(raw), agentDBNowUTC(), st.jobID)
				}
			}
			succeeded := runErr == nil && res != nil && res.ReadState == agentbench.ReadStateReadable && !cancelled
			st.cleanupEphemeral(succeeded)
			extra := map[string]any{"evidence_dir": runDir, "run_path": runDir, "finished_at": nowTS}
			if res != nil && res.RunID != "" {
				extra["run_id"] = res.RunID
			}
			if cancelled || succeeded {
				s := pick(cancelled, "cancelled", "done")
				extra["code"] = pick(cancelled, 130, 0)
				m.setAgentBenchStage(st, s, s, func(ab map[string]any) {
					if res != nil && res.Agent != nil && res.Agent.Version != "" {
						ab["agent_version"] = res.Agent.Version
					}
					if res != nil && res.Metrics != nil {
						ab["primary_turns"] = res.Metrics.PrimaryTurns
						ab["tool_calls_count"] = res.Metrics.TotalToolCalls
						if res.Metrics.ActualContextMaxTokens != nil {
							ab["current_prompt_tokens"] = *res.Metrics.ActualContextMaxTokens
						}
						if res.Metrics.CacheHitRate != nil {
							ab["last_cache_hit_rate"] = *res.Metrics.CacheHitRate
						}
						if res.Metrics.WarmTTFTP50MS != nil {
							ab["last_ttft_ms"] = *res.Metrics.WarmTTFTP50MS
						}
						if res.Metrics.DecodeTPSMedian != nil {
							ab["last_decode_tps"] = *res.Metrics.DecodeTPSMedian
						}
					}
				}, extra)
				return
			}
			errMsg := "agent_bench_failed"
			if runErr != nil {
				errMsg = sanitizeOrFallback(runErr.Error(), "agent_bench_failed")
			}
			extra["code"] = 4
			extra["error"] = jobErrMap("agent_bench_failed", errMsg, nil)
			m.setAgentBenchStage(st, "failed", "failed", nil, extra)
		})
	}, func(st *tempJobState, cancelled bool, err error) {
		s, extra := pick(cancelled, "cancelled", "failed"), map[string]any{"code": pick(cancelled, 130, 4), "finished_at": nowRFC3339()}
		if !cancelled {
			extra["error"] = formatJobError(err)
		}
		m.setAgentBenchStage(st, s, s, nil, extra)
	})
}

func (m *JobManager) setAgentBenchStage(st *tempJobState, stage, state string, mutate func(map[string]any), extra map[string]any) {
	m.updateTempJob(st, func(rec map[string]any) {
		if existingAB, hasAB := rec["agent_bench"].(map[string]any); hasAB || (stage != "cancelled" && stage != "failed") {
			abInfo := cloneMapShallow(existingAB)
			if stage != "" {
				abInfo["stage"] = stage
			}
			if mutate != nil {
				mutate(abInfo)
			}
			rec["agent_bench"] = abInfo
		}
		if stage != "" {
			rec["preparation_stage"] = pick(stage == "running" || stage == "done", "", stage)
		}
		if state != "" {
			rec["state"], rec["status"] = state, state
		}
		maps.Copy(rec, extra)
	})
}

// --- Live run tailer, coalescing event tracker & resource parser ---

type liveSourceKey [6]string

func sourceKeyFromMap(m map[string]any, metricKey, nameKey string) liveSourceKey {
	return liveSourceKey{stringField(m, metricKey), stringField(m, "collector"), stringField(m, nameKey), stringField(m, "clock_id"), stringField(m, "unit"), stringField(m, "semantics")}
}

type liveRunTailer struct {
	runDir, runID, stopReason string
	maxGapNS                  int64
	casePrompts, caseRefs     map[string]string
	caseByID                  map[string]map[string]any
	requests, scoreTargets    map[string]string
	partials                  map[string]*strings.Builder
	cpuPrevious               map[liveSourceKey]map[string]any
	progress                  map[string]any
	inputsLoaded              bool
}

func (t *liveRunTailer) ensureCaseRow(cid, state, startedAt string) (map[string]any, bool) {
	row, created := t.caseByID[cid], false
	if row == nil {
		row, created = map[string]any{"case_id": cid, "plan_index": nil, "state": state, "category": nil, "quality_state": nil, "started_at": nullableString(startedAt), "finished_at": nil, "duration_ms": nil, "error_category": nil}, true
		t.caseByID[cid] = row
	}
	if _, has := row["prompt"]; !has {
		setNonEmpty(row, "prompt", t.casePrompts[cid])
	}
	if _, has := row["reference_answer"]; !has {
		setNonEmpty(row, "reference_answer", t.caseRefs[cid])
	}
	return row, created
}

func (t *liveRunTailer) tryLoadInputs() {
	if t.inputsLoaded {
		return
	}
	doc, err := readExistingJSONMap(filepath.Join(t.runDir, "inputs.json"))
	if err != nil || len(doc) == 0 {
		return
	}
	t.inputsLoaded = true
	payload := func(name string) map[string]any { return subMap(subMap(subMap(doc, "documents"), name), "payload") }
	if iv, ok := jsonNumberFloat(subMap(payload("config"), "telemetry")["interval_ms"]); ok && iv > 0 {
		t.maxGapNS = int64(iv * 2 * 1_000_000)
	}
	for _, c := range extractAnyMapSlice(payload("bundle")["cases"]) {
		if cid := stringField(c, "case_id"); cid != "" {
			if p := stringField(c, "prompt"); p != "" {
				t.casePrompts[cid] = p
			}
			if cat, ref := stringField(c, "category"), stringField(c, "reference_answer"); cat != "performance" && cat != "svg" && ref != "" {
				t.caseRefs[cid] = ref
			}
		}
	}
	if ids, ok := extractStringSlice(payload("selection")["case_ids"]); ok {
		cases, _ := t.progress["cases"].([]map[string]any)
		rows, inSel, total := make([]map[string]any, 0, max(len(ids), len(cases))), map[string]struct{}{}, 0
		for _, cid := range dedupe(ids) {
			if cid != "" {
				inSel[cid], total = struct{}{}, total+1
				row, _ := t.ensureCaseRow(cid, "pending", "")
				rows = append(rows, row)
			}
		}
		for _, c := range cases {
			if _, seen := inSel[stringField(c, "case_id")]; !seen {
				rows = append(rows, c)
			}
		}
		t.progress["total"], t.progress["cases"] = total, rows
	}
}

func (t *liveRunTailer) applyEvents(rows []map[string]any) {
	cases, _ := t.progress["cases"].([]map[string]any)
	for _, row := range rows {
		if seq, ok := jsonNumberInt(row["seq"]); ok && seq > 0 {
			if cur, _ := t.progress["last_seq"].(int); seq > cur {
				t.progress["last_seq"] = seq
			}
		}
		setNonEmpty(t.progress, "phase", stringField(row, "phase"))
		utc, reqID, data := stringField(row, "utc"), stringField(row, "request_id"), subMap(row, "data")
		switch stringField(row, "event_type") {
		case "request_started":
			if cid := stringField(data, "case_id"); cid != "" {
				item, created := t.ensureCaseRow(cid, "running", utc)
				if created {
					cases = append(cases, item)
				}
				if reqID != "" {
					t.requests[reqID] = cid
					delete(t.scoreTargets, reqID)
				}
				delete(t.partials, reqID)
				item["state"], item["started_at"], item["plan_index"], t.progress["current_case_id"] = "running", nullableString(utc), nil, cid
				if pidx, ok := jsonNumberFloat(data["plan_index"]); ok {
					item["plan_index"] = int(pidx)
				}
			}
		case "content":
			if item, chunk := t.caseByID[t.requests[reqID]], stringField(data, "text"); item != nil && chunk != "" {
				b := t.partials[reqID]
				if b == nil {
					b = &strings.Builder{}
					t.partials[reqID] = b
				}
				if rem := maxLiveCaseResponseBytes - b.Len(); rem > 0 {
					raw := []byte(chunk)
					if len(raw) > rem {
						for raw = raw[:rem]; len(raw) > 0 && !utf8.Valid(raw); raw = raw[:len(raw)-1] {
						}
					}
					b.Write(raw)
				}
				setNonEmpty(item, "response", b.String())
			}
		case "request_finished":
			if cid, ok := t.requests[reqID]; ok {
				delete(t.requests, reqID)
				if reqID != "" {
					if len(t.scoreTargets) >= maxLivePendingScoreTargets {
						clear(t.scoreTargets)
					}
					t.scoreTargets[reqID] = cid
				}
				if item := t.caseByID[cid]; item != nil {
					item["state"], item["finished_at"], item["error_category"] = stringField(data, "execution_state"), nullableString(utc), nullableString(stringField(data, "error_category"))
					partial := ""
					if b := t.partials[reqID]; b != nil {
						partial = b.String()
					}
					delete(t.partials, reqID)
					if resp := cmp.Or(stringField(data, "content"), partial); resp != "" {
						item["response"] = resp
					} else {
						delete(item, "response")
					}
					if s, ok1 := jsonNumberFloat(data["t_send_ns"]); ok1 {
						if e, ok2 := jsonNumberFloat(data["t_terminal_ns"]); ok2 && e >= s {
							item["duration_ms"] = (e - s) / 1e6
						}
					}
				}
				t.progress["current_case_id"] = nil
			}
		case "score":
			cid, ok := t.requests[reqID]
			if !ok {
				cid, ok = t.scoreTargets[reqID]
				delete(t.scoreTargets, reqID)
			}
			if item := t.caseByID[cid]; ok && item != nil {
				item["category"], item["quality_state"] = nullableString(stringField(data, "category")), nullableString(stringField(data, "quality_state"))
			}
		case "run_stopped":
			t.stopReason = stringField(data, "reason")
		}
	}
	done := 0
	for _, c := range cases {
		if st := stringField(c, "state"); st == "completed" || st == "failed" || st == "cancelled" || st == "invalid" {
			done++
		}
	}
	t.progress["cases"], t.progress["done"] = cases, done
}

func (t *liveRunTailer) parseResources(rows []map[string]any) []map[string]any {
	points := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		metric := stringField(row, "metric_name")
		sNS, ok1 := jsonNumberFloat(row["read_started_ns"])
		eNS, ok2 := jsonNumberFloat(row["read_finished_ns"])
		if !liveAllowedMetrics[metric] || (metric == "service_cpu_ticks" && stringField(row, "capture") != "periodic") || !ok1 || !ok2 || sNS < 0 || eNS < sNS {
			continue
		}
		source := map[string]any{"metric": metric, "collector": stringField(row, "collector"), "name": stringField(row, "source"), "clock_id": stringField(row, "clock_id"), "unit": stringField(row, "unit"), "semantics": stringField(row, "semantics")}
		var val any
		if f, ok := jsonNumberFloat(row["value"]); ok {
			val = f
		}
		missing := stringField(row, "missing_reason")
		if metric == "service_cpu_ticks" {
			key := sourceKeyFromMap(row, "metric_name", "source")
			prev := t.cpuPrevious[key]
			if prev == nil && len(t.cpuPrevious) >= maxLiveSources {
				clear(t.cpuPrevious)
			}
			t.cpuPrevious[key] = row
			val, missing = computeLiveCPUPercent(row, prev, t.maxGapNS)
			source["metric"], source["unit"] = "service_cpu_percent", "%"
		}
		phase := stringField(row, "phase")
		if done, _ := t.progress["done"].(int); phase == "baseline" && t.stopReason == "" && t.progress["current_case_id"] == nil && done == 0 {
			if cp, _ := t.progress["phase"].(string); cp != "formal" && cp != "finalizing" {
				t.progress["phase"] = "baseline"
			}
		}
		seq, _ := jsonNumberInt(row["seq"])
		points = append(points, map[string]any{
			"source": source, "seq": seq, "utc": stringField(row, "utc"), "read_started_ns": int64(sNS), "read_finished_ns": int64(eNS),
			"phase": phase, "request_id": nullableString(stringField(row, "request_id")), "value": pick[any](missing != "", nil, val), "missing_reason": nullableString(missing),
		})
	}
	return points
}

func computeLiveCPUPercent(cur, prev map[string]any, maxGapNS int64) (any, string) {
	if reason := stringField(cur, "missing_reason"); reason != "" {
		return nil, reason
	}
	if prev == nil || stringField(prev, "missing_reason") != "" || prev["value"] == nil {
		return nil, "baseline_required"
	}
	for _, k := range liveCPUMatchKeys {
		if cur[k] == nil || prev[k] == nil || fmt.Sprint(cur[k]) != fmt.Sprint(prev[k]) {
			return nil, "source_changed"
		}
	}
	rawCur, rawPrev := subMap(cur, "raw_cpu"), subMap(prev, "raw_cpu")
	var n [11]float64
	for i, v := range [11]any{
		cur["value"], prev["value"], cur["clock_ticks_per_second"], cur["read_started_ns"], cur["read_finished_ns"],
		prev["read_started_ns"], prev["read_finished_ns"], rawCur["user_ticks"], rawPrev["user_ticks"], rawCur["system_ticks"], rawPrev["system_ticks"],
	} {
		f, ok := jsonNumberFloat(v)
		if !ok {
			return nil, "invalid_counter"
		}
		n[i] = f
	}
	switch {
	case n[2] <= 0:
		return nil, "invalid_counter"
	case n[4] < n[3] || n[6] < n[5] || n[3] < n[6]:
		return nil, "overlapping_counter_reads"
	case n[0] < n[1] || n[7] < n[8] || n[9] < n[10]:
		return nil, "counter_reset"
	}
	if deltaNS := (n[3] + n[4] - n[5] - n[6]) / 2.0; deltaNS <= 0 || deltaNS > float64(maxGapNS) {
		return nil, "sampling_gap"
	} else {
		return (n[0] - n[1]) / n[2] / (deltaNS / 1e9) * 100.0, ""
	}
}

func appendRollingResources(existing, newPoints []map[string]any) []map[string]any {
	combined := append(slices.Clone(existing), newPoints...)
	counts, keep, kept := map[liveSourceKey]int{}, make([]bool, len(combined)), 0
	for i := len(combined) - 1; i >= 0; i-- {
		key := sourceKeyFromMap(subMap(combined[i], "source"), "metric", "name")
		if c, seen := counts[key]; (seen || len(counts) < maxLiveSources) && c < liveResourceWindow {
			counts[key], keep[i], kept = c+1, true, kept+1
		}
	}
	out := make([]map[string]any, 0, kept)
	for i, pt := range combined {
		if keep[i] {
			out = append(out, pt)
		}
	}
	return out
}

func (m *JobManager) startJobLiveTracker(jobID string, record map[string]any, recordMu *sync.Mutex, rollingResources *[]map[string]any) (*evidence.LiveEventEmitter, func()) {
	type queuedEvt struct {
		typ     string
		payload map[string]any
	}
	var queueMu sync.Mutex
	var queue []queuedEvt
	var tailer *liveRunTailer
	lastEventSeq, lastMemSeq := 0, 0
	emitter := evidence.NewLiveEventEmitter(func(eventType string, payload map[string]any) {
		if eventType != "run_created" && eventType != "trial_event" && eventType != "memory_sample" {
			return
		}
		withLock(&queueMu, func() {
			if len(queue) < maxLiveCoalesceQueue {
				queue = append(queue, queuedEvt{eventType, payload})
			} else if eventType != "memory_sample" {
				queue = append(queue[1:], queuedEvt{eventType, payload})
			}
		})
	})
	emitter.SetWorkerMode(true)
	flush := func() {
		items := withLockVal(&queueMu, func() []queuedEvt { q := queue; queue = nil; return q })
		var evBatch, memBatch []map[string]any
		applyPending := func() {
			if tailer == nil || (len(evBatch) == 0 && len(memBatch) == 0) {
				return
			}
			tailer.tryLoadInputs()
			if len(evBatch) > 0 {
				tailer.applyEvents(evBatch)
			}
			var pts []map[string]any
			if len(memBatch) > 0 {
				pts = tailer.parseResources(memBatch)
			}
			cases, _ := tailer.progress["cases"].([]map[string]any)
			prog := cloneMapShallow(tailer.progress)
			prog["cases"] = mapSlice(cases, cloneMapShallow)
			withLock(recordMu, func() {
				if len(pts) > 0 && rollingResources != nil {
					*rollingResources = appendRollingResources(*rollingResources, pts)
					record["resources"] = *rollingResources
				}
				record["progress"] = prog
				_ = m.saveJobRecord(jobID, record)
			})
			emitControlEvent(m.onEvent, remote.EventJobProgress, map[string]any{"job_id": jobID, "task_id": jobID, "run_id": tailer.runID, "progress": prog, "resources": pts})
			evBatch, memBatch = nil, nil
		}
		for _, item := range items {
			if item.typ == "run_created" {
				if rp := stringField(item.payload, "run_path"); rp != "" && (tailer == nil || tailer.runDir != rp) {
					applyPending()
					tailer = &liveRunTailer{
						runDir: rp, runID: filepath.Base(rp), maxGapNS: 2_000_000_000,
						casePrompts: map[string]string{}, caseRefs: map[string]string{}, caseByID: map[string]map[string]any{},
						requests: map[string]string{}, scoreTargets: map[string]string{},
						partials: map[string]*strings.Builder{}, cpuPrevious: map[liveSourceKey]map[string]any{},
						progress: map[string]any{"phase": nil, "done": 0, "total": nil, "current_case_id": nil, "last_seq": 0, "cases": []map[string]any{}},
					}
					tailer.tryLoadInputs()
					lastEventSeq, lastMemSeq = 0, 0
					withLock(recordMu, func() { record["run_id"], record["run_path"] = filepath.Base(rp), rp })
				}
				continue
			}
			row := subMap(item.payload, "row")
			if row == nil || tailer == nil {
				continue
			}
			lastSeq, batch := pick(item.typ == "trial_event", &lastEventSeq, &lastMemSeq), pick(item.typ == "trial_event", &evBatch, &memBatch)
			if seq, okSeq := jsonNumberInt(row["seq"]); okSeq && seq > 0 {
				if seq <= *lastSeq {
					continue
				}
				*lastSeq = seq
			}
			*batch = append(*batch, row)
		}
		applyPending()
	}
	stopTicker := spawnStoppable(func(stop <-chan struct{}) {
		for ticker := time.NewTicker(liveCoalesceInterval); ; {
			select {
			case <-stop:
				ticker.Stop()
				return
			case <-ticker.C:
				flush()
			}
		}
	})
	return emitter, func() { stopTicker(); flush() }
}
