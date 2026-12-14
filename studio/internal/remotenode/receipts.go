package remotenode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/remote"
)

const (
	servicesDirName      = "services"
	receiptFileName      = "receipt.json"
	defaultStopTimeout   = 5 * time.Second
	stopPollInterval     = 10 * time.Millisecond
	forceKillWaitTimeout = 2 * time.Second
)

var (
	// ErrServiceNotFound indicates no service receipt exists for the requested ID.
	ErrServiceNotFound = errors.New("unknown service_id")
	// ErrProcessIdentityMismatch indicates the process PID/start_ticks could not be verified as matching.
	ErrProcessIdentityMismatch = errors.New("service process identity mismatch or unavailable")
)

// ServiceRecord mirrors the JSON fields written by Python ServiceSupervisor's receipt.json.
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

// ReceiptStoreOptions configures standalone service receipt adoption.
type ReceiptStoreOptions struct {
	StateDir     string
	AllowedPorts []int
	Ops          proctree.Ops
	SignalPID    func(pid int64, sig os.Signal) error
	StopTimeout  time.Duration
}

// ReceiptStore discovers and verifies standalone service receipts under
// <state_dir>/services/*/receipt.json without owning or restarting those processes.
type ReceiptStore struct {
	stateDir     string
	allowedPorts map[int]struct{}
	ops          proctree.Ops
	signalPID    func(pid int64, sig os.Signal) error
	stopTimeout  time.Duration
}

// NewReceiptStore constructs a ReceiptStore for stateDir.
func NewReceiptStore(opts ReceiptStoreOptions) *ReceiptStore {
	allowed := make(map[int]struct{}, len(opts.AllowedPorts))
	for _, port := range opts.AllowedPorts {
		if port >= 1 && port <= 65535 {
			allowed[port] = struct{}{}
		}
	}
	sigFn := opts.SignalPID
	if sigFn == nil {
		sigFn = proctree.SignalPID
	}
	stopTimeout := opts.StopTimeout
	if stopTimeout <= 0 {
		stopTimeout = defaultStopTimeout
	}
	return &ReceiptStore{
		stateDir:     opts.StateDir,
		allowedPorts: allowed,
		ops:          opts.Ops,
		signalPID:    sigFn,
		stopTimeout:  stopTimeout,
	}
}

// AdoptedServices scans <state_dir>/services/*/receipt.json and returns only
// standalone services whose PID and start_ticks match a currently live process.
func (s *ReceiptStore) AdoptedServices() []remote.AdoptedServiceInfo {
	records := s.scanReceipts()
	out := make([]remote.AdoptedServiceInfo, 0, len(records))
	for _, rec := range records {
		if !isAdoptableStatus(rec.Status) || !s.isLiveIdentity(rec.PID, rec.StartTicks) {
			continue
		}
		out = append(out, remote.AdoptedServiceInfo{
			ServiceID:  rec.ServiceID,
			PID:        rec.PID,
			StartTicks: rec.StartTicks,
			Port:       rec.Port,
			Endpoint:   resolveServiceEndpoint(rec),
		})
	}
	return out
}

// ListServices returns discovered standalone service records with live status
// reflected from OS process identity verification.
func (s *ReceiptStore) ListServices() []ServiceRecord {
	records := s.scanReceipts()
	out := make([]ServiceRecord, 0, len(records))
	for _, rec := range records {
		out = append(out, s.reconcileLiveStatus(rec))
	}
	return out
}

// Refresh re-scans <state_dir>/services/*/receipt.json from disk and returns
// the latest live-reconciled service records.
func (s *ReceiptStore) Refresh() []ServiceRecord {
	return s.ListServices()
}

// GetService reads a single service receipt by serviceID and reconciles its live status.
func (s *ReceiptStore) GetService(serviceID string) (ServiceRecord, error) {
	id := strings.TrimSpace(serviceID)
	if !validServiceID(id) {
		return ServiceRecord{}, ErrServiceNotFound
	}
	_, rec, err := s.readServiceReceipt(id)
	if err != nil {
		return ServiceRecord{}, err
	}
	return s.reconcileLiveStatus(rec), nil
}

// AllowsTunnelPort reports whether port may be dialed over a reverse tunnel:
// true if port is in allowed_tunnel_ports or belongs to a verified-alive adopted service.
func (s *ReceiptStore) AllowsTunnelPort(port int, serviceID string) bool {
	if port < 1 || port > 65535 {
		return false
	}
	if _, ok := s.allowedPorts[port]; ok {
		return true
	}
	targetID := strings.TrimSpace(serviceID)
	for _, svc := range s.AdoptedServices() {
		if svc.Port != port {
			continue
		}
		if targetID == "" || svc.ServiceID == targetID {
			return true
		}
	}
	return false
}

// StopService terminates a verified-alive adopted service only when its PID and
// start_ticks match the OS process table. It fails closed on any mismatch or error.
func (s *ReceiptStore) StopService(ctx context.Context, serviceID string, timeout time.Duration) (ServiceRecord, error) {
	id := strings.TrimSpace(serviceID)
	if !validServiceID(id) {
		return ServiceRecord{}, ErrServiceNotFound
	}
	receiptPath, rec, err := s.readServiceReceipt(id)
	if err != nil {
		return ServiceRecord{}, err
	}
	if !s.isLiveIdentity(rec.PID, rec.StartTicks) {
		return ServiceRecord{}, ErrProcessIdentityMismatch
	}
	if timeout <= 0 {
		timeout = s.stopTimeout
	}
	if rec.Status == "running" && rec.Port > 0 && isStrataServiceFamily(rec.Family) {
		unloadStrataService(ctx, rec.Port)
	}
	if err := s.terminateVerifiedProcess(ctx, rec.PID, rec.StartTicks, timeout); err != nil {
		return ServiceRecord{}, err
	}
	return s.persistStoppedReceipt(receiptPath, rec)
}

func (s *ReceiptStore) persistStoppedReceipt(path string, rec ServiceRecord) (ServiceRecord, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	rec.Status = "stopped"
	rec.State = "stopped"
	rec.Crashed = false
	rec.FinishedAt = &now
	doc, err := readExistingJSONMap(path)
	if err != nil {
		return rec, nil
	}
	doc["status"] = "stopped"
	doc["state"] = "stopped"
	doc["crashed"] = false
	doc["finished_at"] = now
	if err := writeAtomicPrivateJSON(path, doc); err != nil {
		return ServiceRecord{}, err
	}
	return rec, nil
}

func (s *ReceiptStore) scanReceipts() []ServiceRecord {
	root := filepath.Join(s.stateDir, servicesDirName)
	info, err := os.Lstat(root)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	records := make([]ServiceRecord, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !validServiceID(name) || entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		_, rec, err := s.readServiceReceipt(name)
		if err != nil {
			continue
		}
		records = append(records, rec)
	}
	slices.SortFunc(records, func(a, b ServiceRecord) int {
		return strings.Compare(a.ServiceID, b.ServiceID)
	})
	return records
}

func (s *ReceiptStore) readServiceReceipt(serviceID string) (string, ServiceRecord, error) {
	dir := filepath.Join(s.stateDir, servicesDirName, serviceID)
	dirInfo, err := os.Lstat(dir)
	if err != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return "", ServiceRecord{}, ErrServiceNotFound
	}
	path := filepath.Join(dir, receiptFileName)
	raw, err := readRegularNoSymlink(path)
	if err != nil {
		return "", ServiceRecord{}, ErrServiceNotFound
	}
	var rec ServiceRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return "", ServiceRecord{}, fmt.Errorf("decode service receipt: %w", err)
	}
	if rec.ServiceID != serviceID {
		return "", ServiceRecord{}, ErrServiceNotFound
	}
	if rec.Endpoint == "" {
		rec.Endpoint = resolveServiceEndpoint(rec)
	}
	if rec.State == "" {
		rec.State = rec.Status
	}
	return path, rec, nil
}

func (s *ReceiptStore) isLiveIdentity(pid, startTicks int64) bool {
	if pid <= 0 || startTicks <= 0 {
		return false
	}
	same, err := s.ops.SameProcess(proctree.Identity{PID: pid, StartTicks: startTicks})
	return err == nil && same
}

func (s *ReceiptStore) reconcileLiveStatus(rec ServiceRecord) ServiceRecord {
	if isAdoptableStatus(rec.Status) || rec.Status == "stopping" {
		if !s.isLiveIdentity(rec.PID, rec.StartTicks) {
			next := "exited"
			if rec.Status == "stopping" {
				next = "stopped"
			}
			rec.Status = next
			rec.State = next
			return rec
		}
		if rec.Status == "" {
			rec.Status = "running"
		}
	}
	if rec.State == "" {
		rec.State = rec.Status
	}
	return rec
}

func isAdoptableStatus(status string) bool {
	return status == "" || status == "running" || status == "starting"
}

func resolveServiceEndpoint(rec ServiceRecord) string {
	if trimmed := strings.TrimSpace(rec.Endpoint); trimmed != "" {
		return trimmed
	}
	if trimmed := strings.TrimSpace(rec.EndpointURL); trimmed != "" {
		return trimmed
	}
	if rec.Port >= 1 && rec.Port <= 65535 {
		return fmt.Sprintf("http://127.0.0.1:%d", rec.Port)
	}
	return ""
}

var safeIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func validServiceID(id string) bool {
	return id != "." && id != ".." && safeIDPattern.MatchString(id)
}
