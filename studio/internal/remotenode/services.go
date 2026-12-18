package remotenode

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/remote"
)

type servicePlanResult struct {
	Argv             []string          `json:"argv"`
	EndpointURL      string            `json:"endpoint_url"`
	WorkingDirectory string            `json:"working_directory"`
	Environment      map[string]string `json:"environment"`
	Family           string            `json:"family"`
	Adapter          string            `json:"adapter"`
	ModelPath        string            `json:"model_path"`
	ContextSize      *int              `json:"context_size"`
	ExtraArgs        []string          `json:"extra_args"`
	Command          json.RawMessage   `json:"command"`
	Engine           string            `json:"engine"`
	EnginePath       string            `json:"engine_path"`
}

type managedService struct {
	mu            sync.Mutex
	record        ServiceRecord
	receiptPath   string
	cmd           *exec.Cmd
	exited        chan struct{}
	monitorDone   chan struct{}
	settled       chan struct{}
	settledClosed bool
	exitCode      *int
	probeCancel   context.CancelFunc
	stopping      bool
	timingOut     bool
	removed       bool
}

func (ms *managedService) markSettledLocked() {
	if ms.settled != nil && !ms.settledClosed {
		ms.settledClosed = true
		close(ms.settled)
	}
}

// ServiceManager supervises node-local model services directly in Go without any
// persistent Python supervisor daemon. Standalone services survive agent exit.
type ServiceManager struct {
	stateDir string
	receipts *ReceiptStore
	onEvent  func(remote.ControlV2Frame)

	mu            sync.Mutex
	closed        bool
	reservedPorts map[int]struct{}
	managed       map[string]*managedService
	adopted       map[string]context.CancelFunc
	probeWG       sync.WaitGroup
}

func newServiceManager(
	stateDir string,
	receipts *ReceiptStore,
	onEvent func(remote.ControlV2Frame),
) *ServiceManager {
	return &ServiceManager{
		stateDir:      stateDir,
		receipts:      receipts,
		onEvent:       onEvent,
		reservedPorts: make(map[int]struct{}),
		managed:       make(map[string]*managedService),
		adopted:       make(map[string]context.CancelFunc),
	}
}

// Close stops readiness and adopted-service watchers without killing running engine processes.
func (m *ServiceManager) Close() {
	m.mu.Lock()
	m.closed = true
	cancels := make([]context.CancelFunc, 0, len(m.managed)+len(m.adopted))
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
	for _, cancel := range cancels {
		cancel()
	}
	m.probeWG.Wait()
}

// List returns live-reconciled service records and ensures watchers exist for adopted services.
func (m *ServiceManager) List() []ServiceRecord {
	records := m.receipts.Refresh()
	m.ensureAdoptedWatchers(records)
	return records
}

type parsedServiceStart struct {
	serviceID     string
	lanAccess     bool
	requestedPort int
	readyTimeout  time.Duration
	gpuLayers     *int
	threads       *int
}

func parseServiceStartParams(params map[string]any) (parsedServiceStart, *remote.RPCError) {
	if _, hasPlan := params["plan"]; hasPlan {
		return parsedServiceStart{}, &remote.RPCError{Code: "invalid_params", Message: "pre-built serve plans are not accepted over RPC"}
	}
	if _, hasServePlan := params["serve_plan"]; hasServePlan {
		return parsedServiceStart{}, &remote.RPCError{Code: "invalid_params", Message: "pre-built serve plans are not accepted over RPC"}
	}
	out := parsedServiceStart{readyTimeout: defaultReadyTimeout}
	if rawID, exists := params["service_id"]; exists && rawID != nil {
		id, ok := rawID.(string)
		if !ok || !validServiceID(id) {
			return out, &remote.RPCError{Code: "invalid_params", Message: "invalid or duplicate service_id"}
		}
		out.serviceID = id
	} else {
		out.serviceID = randomHexID()
	}
	if rawLan, exists := params["lan_access"]; exists {
		b, ok := rawLan.(bool)
		if !ok {
			return out, &remote.RPCError{Code: "invalid_params", Message: "invalid_lan_access"}
		}
		out.lanAccess = b
	}
	if rpcErr := parseServiceNumericParams(params, &out); rpcErr != nil {
		return out, rpcErr
	}
	return out, nil
}

func parseBoundedIntParam(params map[string]any, key string, minVal, maxVal int, errMsg string) (*int, *remote.RPCError) {
	raw, exists := params[key]
	if !exists || raw == nil {
		return nil, nil
	}
	v, ok := jsonNumberInt(raw)
	if !ok || v < minVal || (maxVal > 0 && v > maxVal) {
		return nil, &remote.RPCError{Code: "invalid_params", Message: errMsg}
	}
	return &v, nil
}

func parseServiceNumericParams(params map[string]any, out *parsedServiceStart) *remote.RPCError {
	if rawTimeout, exists := params["ready_timeout"]; exists && rawTimeout != nil {
		f, ok := jsonNumberFloat(rawTimeout)
		if !ok || f <= 0 {
			return &remote.RPCError{Code: "invalid_params", Message: "invalid_ready_timeout"}
		}
		out.readyTimeout = time.Duration(f * float64(time.Second))
	}
	portPtr, rpcErr := parseBoundedIntParam(params, "port", 0, 65535, "invalid service port")
	if rpcErr != nil {
		return rpcErr
	}
	if portPtr != nil {
		out.requestedPort = *portPtr
	}
	if out.gpuLayers, rpcErr = parseBoundedIntParam(params, "gpu_layers", -1, 0, "invalid_gpu_layers"); rpcErr != nil {
		return rpcErr
	}
	if out.threads, rpcErr = parseBoundedIntParam(params, "threads", 1, 0, "invalid_threads"); rpcErr != nil {
		return rpcErr
	}
	return nil
}

func jsonNumberFloat(raw any) (float64, bool) {
	switch v := raw.(type) {
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case int32:
		return float64(v), true
	case uint:
		return float64(v), true
	case uint64:
		return float64(v), true
	case uint32:
		return float64(v), true
	default:
		return 0, false
	}
}

func jsonNumberInt(raw any) (int, bool) {
	switch v := raw.(type) {
	case json.Number:
		if strings.ContainsAny(v.String(), ".eE") {
			return 0, false
		}
		n, err := v.Int64()
		return int(n), err == nil
	case int:
		return v, true
	case int64:
		return int(v), true
	case int32:
		return int(v), true
	case uint64:
		if v > math.MaxInt {
			return 0, false
		}
		return int(v), true
	case uint32:
		return int(v), true
	default:
		return 0, false
	}
}

// Start validates params, prepares the serve plan in-process via internal/preparation, launches a
// detached model engine subprocess directly in Go, persists its receipt, and probes readiness.
func (m *ServiceManager) Start(ctx context.Context, params map[string]any) (ServiceRecord, *remote.RPCError) {
	parsed, rpcErr := parseServiceStartParams(params)
	if rpcErr != nil {
		return ServiceRecord{}, rpcErr
	}
	serviceDir, port, rpcErr := m.reserveServiceSlot(parsed)
	if rpcErr != nil {
		return ServiceRecord{}, rpcErr
	}
	plan, rpcErr := m.prepareServicePlan(ctx, params, serviceDir, port)
	if rpcErr != nil {
		m.releaseServiceSlot(port, serviceDir)
		return ServiceRecord{}, rpcErr
	}
	return m.launchPreparedService(parsed, params, serviceDir, port, plan)
}

func (m *ServiceManager) reserveServiceSlot(parsed parsedServiceStart) (string, int, *remote.RPCError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return "", 0, &remote.RPCError{Code: "operation_failed", Message: "service manager is closed"}
	}
	if _, dup := m.managed[parsed.serviceID]; dup {
		return "", 0, &remote.RPCError{Code: "invalid_params", Message: "invalid or duplicate service_id"}
	}
	if m.receipts != nil && m.receipts.HasService(parsed.serviceID) {
		return "", 0, &remote.RPCError{Code: "invalid_params", Message: "invalid or duplicate service_id"}
	}
	servicesRoot := filepath.Join(m.stateDir, servicesDirName)
	if err := os.MkdirAll(servicesRoot, 0o700); err != nil {
		return "", 0, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	serviceDir := filepath.Join(servicesRoot, parsed.serviceID)
	if _, err := os.Lstat(serviceDir); err == nil {
		return "", 0, &remote.RPCError{Code: "invalid_params", Message: "invalid or duplicate service_id"}
	}
	port, rpcErr := m.reservePortLocked(parsed.requestedPort, parsed.lanAccess)
	if rpcErr != nil {
		return "", 0, rpcErr
	}
	if err := os.Mkdir(serviceDir, 0o700); err != nil {
		delete(m.reservedPorts, port)
		return "", 0, &remote.RPCError{Code: "invalid_params", Message: "invalid or duplicate service_id"}
	}
	return serviceDir, port, nil
}

func (m *ServiceManager) reservePortLocked(requested int, lanAccess bool) (int, *remote.RPCError) {
	active := make(map[int]struct{}, len(m.reservedPorts)+8)
	for p := range m.reservedPorts {
		active[p] = struct{}{}
	}
	for _, rec := range m.receipts.Refresh() {
		if rec.Port > 0 && (rec.Status == "starting" || rec.Status == "running" || rec.Status == "stopping") {
			active[rec.Port] = struct{}{}
		}
	}
	port := requested
	if port == 0 {
		allocated, err := allocateServicePort(active, lanAccess)
		if err != nil {
			return 0, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
		}
		port = allocated
	} else if _, busy := active[port]; busy || !isServicePortAvailable(port, lanAccess) {
		return 0, &remote.RPCError{Code: "invalid_params", Message: "service_port_in_use"}
	}
	m.reservedPorts[port] = struct{}{}
	return port, nil
}

func (m *ServiceManager) releaseServiceSlot(port int, serviceDir string) {
	m.mu.Lock()
	delete(m.reservedPorts, port)
	m.mu.Unlock()
	_ = os.RemoveAll(serviceDir)
}

func (m *ServiceManager) prepareServicePlan(
	ctx context.Context, params map[string]any, serviceDir string, port int,
) (servicePlanResult, *remote.RPCError) {
	return prepareServicePlanDirect(ctx, params, serviceDir, port)
}

func (m *ServiceManager) launchPreparedService(
	parsed parsedServiceStart, params map[string]any, serviceDir string, port int, plan servicePlanResult,
) (ServiceRecord, *remote.RPCError) {
	logPath := filepath.Join(serviceDir, "engine.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		m.releaseServiceSlot(port, serviceDir)
		return ServiceRecord{}, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	cmd := exec.Command(plan.Argv[0], plan.Argv[1:]...)
	if plan.WorkingDirectory != "" {
		cmd.Dir = plan.WorkingDirectory
	}
	family := plan.Family
	if family == "" {
		family = plan.Engine
	}
	cmd.Env = buildServiceProcessEnvWithAccess(os.Environ(), plan.Environment, family, parsed.lanAccess)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	configureDetachedServiceCmd(cmd)
	startErr := cmd.Start()
	_ = logFile.Close()
	if startErr != nil {
		m.releaseServiceSlot(port, serviceDir)
		return ServiceRecord{}, &remote.RPCError{Code: "operation_failed", Message: startErr.Error()}
	}
	return m.registerStartedService(serviceLaunchSpec{
		parsed:     parsed,
		params:     params,
		serviceDir: serviceDir,
		logPath:    logPath,
		port:       port,
		plan:       plan,
		cmd:        cmd,
	})
}

type serviceLaunchSpec struct {
	parsed     parsedServiceStart
	params     map[string]any
	serviceDir string
	logPath    string
	port       int
	plan       servicePlanResult
	cmd        *exec.Cmd
}

func (m *ServiceManager) registerStartedService(spec serviceLaunchSpec) (ServiceRecord, *remote.RPCError) {
	pid := int64(spec.cmd.Process.Pid)
	ticks, tickErr := proctree.StartTicks(pid)
	rec := buildInitialServiceRecord(spec, pid, ticks)
	receiptPath := filepath.Join(spec.serviceDir, receiptFileName)
	if tickErr != nil {
		return m.finalizeImmediateExit(spec.cmd, rec, spec.port), nil
	}
	if err := m.persistServiceRecord(rec); err != nil {
		_ = spec.cmd.Process.Kill()
		_ = spec.cmd.Wait()
		m.releaseServiceSlot(spec.port, spec.serviceDir)
		return ServiceRecord{}, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	probeCtx, probeCancel := context.WithCancel(context.Background())
	ms := &managedService{
		record:      rec,
		receiptPath: receiptPath,
		cmd:         spec.cmd,
		exited:      make(chan struct{}),
		monitorDone: make(chan struct{}),
		settled:     make(chan struct{}),
		probeCancel: probeCancel,
	}
	m.mu.Lock()
	delete(m.reservedPorts, spec.port)
	m.managed[spec.parsed.serviceID] = ms
	m.mu.Unlock()

	m.emitServiceEvent(remote.EventServiceUpdated, rec)
	go m.monitorManagedExit(ms)
	m.probeWG.Add(1)
	go func() {
		defer m.probeWG.Done()
		m.probeManagedLifecycle(probeCtx, ms, spec.parsed.readyTimeout)
	}()
	return rec, nil
}

func (m *ServiceManager) persistServiceRecord(rec ServiceRecord) error {
	if m.receipts != nil {
		return m.receipts.UpsertService(rec)
	}
	return nil
}

func (m *ServiceManager) finalizeImmediateExit(
	cmd *exec.Cmd, rec ServiceRecord, port int,
) ServiceRecord {
	_ = cmd.Wait()
	code := processExitCode(cmd)
	now := time.Now().UTC().Format(time.RFC3339)
	rec.Status, rec.State, rec.Crashed = "exited", "exited", true
	rec.Error = "engine_start_failed"
	rec.ExitCode = &code
	rec.FinishedAt = &now
	rec.LogTail = sanitizedLogTail(rec.LogPath, 8)
	_ = m.persistServiceRecord(rec)
	m.mu.Lock()
	delete(m.reservedPorts, port)
	m.mu.Unlock()
	m.emitServiceEvent(remote.EventServiceExited, rec)
	return rec
}

func buildServiceProcessEnv(base []string, extra map[string]string, family string) []string {
	return buildServiceProcessEnvWithAccess(base, extra, family, false)
}

func buildServiceProcessEnvWithAccess(base []string, extra map[string]string, family string, lanAccess bool) []string {
	return supervisor.SanitizeProcessEnv(supervisor.EnvOptions{
		Base:           base,
		Overrides:      extra,
		Family:         family,
		LANAccess:      lanAccess,
		ApplyFastStart: true,
	})
}
