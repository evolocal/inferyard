package core

import (
	"context"
	"errors"
	"fmt"
	"inferyard/studio/internal/localnode"
	"strings"
	"sync"
	"time"
)

// localOwnerBridge owns Studio's isolated connection to the single local inferyardd daemon.
// Its mutex is strictly a leaf lock guarding only local bridge state and never nests with Service.mu.
type localOwnerBridge struct {
	mu           sync.Mutex
	socketPath   string
	clientID     string
	client       *localnode.Client
	closed       bool
	hasObserved  bool
	lastPID      int64
	lastTicks    int64
	lastRevision uint64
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
	clientKind := strings.TrimSpace(cfg.ClientKind)
	if clientKind == "" {
		clientKind = localnode.ClientKindStudio
	}
	clientID := strings.TrimSpace(cfg.ClientID)
	if clientID == "" {
		prefix := "studio-"
		if clientKind == localnode.ClientKindCLI {
			prefix = "cli-"
		}
		clientID = prefix + uuid()
	}
	if _, err := client.RegisterClient(ctx, clientID, clientKind); err != nil {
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
	closed := b.closed
	sockPath := b.socketPath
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

func (b *localOwnerBridge) activeClient(ctx context.Context) (*localnode.Client, string, *ApiError) {
	if b == nil {
		return nil, "", apiErrorWithDetail("not_found", "local node owner is not configured")
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, "", Err("cancelled")
	}
	b.mu.Lock()
	closed := b.closed
	client := b.client
	clientID := b.clientID
	b.mu.Unlock()
	if closed || client == nil {
		return nil, "", Err("service_closing")
	}
	return client, clientID, nil
}

func (b *localOwnerBridge) observePing(ping localnode.PingResult) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.hasObserved || b.lastPID != ping.PID || b.lastTicks != ping.StartTicks {
		b.hasObserved = true
		b.lastPID = ping.PID
		b.lastTicks = ping.StartTicks
		b.lastRevision = ping.Revision
		return true
	}
	if ping.Revision > b.lastRevision {
		b.lastRevision = ping.Revision
		return true
	}
	return false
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
	if b.observePing(ping) && bus != nil {
		_ = bus.Publish("services.state", map[string]any{
			"source":     "local_owner",
			"daemon_pid": ping.PID,
			"revision":   ping.Revision,
		})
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
	client := b.client
	clientID := b.clientID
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

func (s *Service) activeLocalOwner(ctx context.Context) (*localnode.Client, string, *ApiError) {
	if s == nil || s.localOwner == nil {
		return nil, "", apiErrorWithDetail("not_found", "local node owner is not configured")
	}
	return s.localOwner.activeClient(ctx)
}

// HasLocalOwner reports whether Studio is wired to a single local inferyardd owner daemon.
func (s *Service) HasLocalOwner() bool {
	return s != nil && s.localOwner != nil
}

// LocalOwnerStatus queries live ownership, SQLite integrity, counts, and host-lock admission from inferyardd.
func (s *Service) LocalOwnerStatus(ctx context.Context) (localnode.StatusResult, *ApiError) {
	rc, apiErr := s.dialLocalOwnerRead(ctx)
	if apiErr != nil {
		return localnode.StatusResult{}, apiErr
	}
	defer func() { _ = rc.Close() }()
	status, err := rc.Status(ctx)
	if err != nil {
		return localnode.StatusResult{}, localOwnerRPCError(err)
	}
	return status, nil
}

func (s *Service) dialLocalOwnerRead(ctx context.Context) (*localnode.Client, *ApiError) {
	if s == nil || s.localOwner == nil {
		return nil, apiErrorWithDetail("not_found", "local node owner is not configured")
	}
	return s.localOwner.dialReadClient(ctx)
}

// StartLocalOwnedService delegates service startup to inferyardd and publishes updated services.state.
func (s *Service) StartLocalOwnedService(ctx context.Context, req localnode.StartServiceParams) (localnode.ServiceRecord, *ApiError) {
	client, _, apiErr := s.activeLocalOwner(ctx)
	if apiErr != nil {
		return localnode.ServiceRecord{}, apiErr
	}
	rec, err := client.StartService(ctx, req)
	if err != nil {
		return localnode.ServiceRecord{}, localOwnerRPCError(err)
	}
	s.publishLocalOwnedServicesState(ctx)
	return rec, nil
}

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

// StopLocalOwnedService delegates verified service stop to inferyardd and publishes updated services.state.
func (s *Service) StopLocalOwnedService(ctx context.Context, serviceID string) (localnode.ServiceRecord, *ApiError) {
	id := strings.TrimSpace(serviceID)
	if id == "" {
		return localnode.ServiceRecord{}, Err("invalid_request")
	}
	if apiErr := s.checkLocalServiceStopAllowed(); apiErr != nil {
		return localnode.ServiceRecord{}, apiErr
	}
	client, _, apiErr := s.activeLocalOwner(ctx)
	if apiErr != nil {
		return localnode.ServiceRecord{}, apiErr
	}
	rec, err := client.StopService(ctx, id)
	if err != nil {
		return rec, localOwnerRPCError(err)
	}
	s.publishLocalOwnedServicesState(ctx)
	return rec, nil
}

// StopAllLocalOwnedServices stops every running or starting service owned by inferyardd.
func (s *Service) StopAllLocalOwnedServices(ctx context.Context) *ApiError {
	if apiErr := s.checkLocalServiceStopAllowed(); apiErr != nil {
		return apiErr
	}
	services, apiErr := s.ListLocalOwnedServices(ctx)
	if apiErr != nil {
		return apiErr
	}
	for _, rec := range services {
		if rec.State != localnode.ServiceStateRunning && rec.State != localnode.ServiceStateStarting {
			continue
		}
		if _, stopErr := s.StopLocalOwnedService(ctx, rec.ServiceID); stopErr != nil {
			return stopErr
		}
	}
	return nil
}

// ListLocalOwnedServices fetches all persisted and live services tracked by inferyardd.
func (s *Service) ListLocalOwnedServices(ctx context.Context) ([]localnode.ServiceRecord, *ApiError) {
	rc, apiErr := s.dialLocalOwnerRead(ctx)
	if apiErr != nil {
		return nil, apiErr
	}
	defer func() { _ = rc.Close() }()
	services, err := rc.ListServices(ctx)
	if err != nil {
		return nil, localOwnerRPCError(err)
	}
	if services == nil {
		return []localnode.ServiceRecord{}, nil
	}
	return services, nil
}

// EnqueueLocalOwnedJob enqueues a durable job owned by Studio's registered client_id and publishes run.state.
func (s *Service) EnqueueLocalOwnedJob(ctx context.Context, jobID string) (localnode.JobRecord, *ApiError) {
	id := strings.TrimSpace(jobID)
	if id == "" {
		return localnode.JobRecord{}, Err("invalid_request")
	}
	client, clientID, apiErr := s.activeLocalOwner(ctx)
	if apiErr != nil {
		return localnode.JobRecord{}, apiErr
	}
	job, err := client.EnqueueJob(ctx, id, clientID)
	if err != nil {
		return localnode.JobRecord{}, localOwnerRPCError(err)
	}
	s.publishLocalOwnedJobState(job)
	return job, nil
}

// CancelLocalOwnedJob cancels a job tracked by inferyardd and publishes run.state.
func (s *Service) CancelLocalOwnedJob(ctx context.Context, jobID string) (localnode.JobRecord, *ApiError) {
	id := strings.TrimSpace(jobID)
	if id == "" {
		return localnode.JobRecord{}, Err("invalid_request")
	}
	client, _, apiErr := s.activeLocalOwner(ctx)
	if apiErr != nil {
		return localnode.JobRecord{}, apiErr
	}
	job, err := client.CancelJob(ctx, id)
	if err != nil {
		return localnode.JobRecord{}, localOwnerRPCError(err)
	}
	s.publishLocalOwnedJobState(job)
	return job, nil
}

// ListLocalOwnedJobs fetches all persisted jobs tracked by inferyardd.
func (s *Service) ListLocalOwnedJobs(ctx context.Context) ([]localnode.JobRecord, *ApiError) {
	rc, apiErr := s.dialLocalOwnerRead(ctx)
	if apiErr != nil {
		return nil, apiErr
	}
	defer func() { _ = rc.Close() }()
	jobs, err := rc.ListJobs(ctx)
	if err != nil {
		return nil, localOwnerRPCError(err)
	}
	if jobs == nil {
		return []localnode.JobRecord{}, nil
	}
	return jobs, nil
}

// CheckLocalHostLock checks benchmark host-lock admission via inferyardd before launching runs.
func (s *Service) CheckLocalHostLock(ctx context.Context) (localnode.HostLockCheckResult, *ApiError) {
	rc, apiErr := s.dialLocalOwnerRead(ctx)
	if apiErr != nil {
		return localnode.HostLockCheckResult{}, apiErr
	}
	defer func() { _ = rc.Close() }()
	res, err := rc.CheckHostLock(ctx)
	if err != nil {
		return localnode.HostLockCheckResult{}, localOwnerRPCError(err)
	}
	return res, nil
}

func (s *Service) publishLocalOwnedServicesState(ctx context.Context) {
	if s.Bus == nil {
		return
	}
	services := s.ManagedServices()
	if owned, apiErr := s.ListLocalOwnedServices(ctx); apiErr == nil {
		services = mergeLocalOwnedServices(services, owned)
	}
	_ = s.Bus.Publish("services.state", map[string]any{"services": services})
}

func (s *Service) publishLocalOwnedJobState(job localnode.JobRecord) {
	if s.Bus == nil {
		return
	}
	_ = s.Bus.Publish("run.state", map[string]any{"task": projectLocalOwnedJob(job)})
}

func (s *Service) mergeLocalOwnerIntoSlice(slice *NodeRuntimeSlice) error {
	services, apiErr := s.ListLocalOwnedServices(s.ctx)
	if apiErr != nil {
		return apiErr
	}
	jobs, apiErr := s.ListLocalOwnedJobs(s.ctx)
	if apiErr != nil {
		return apiErr
	}
	slice.Services = mergeLocalOwnedServices(slice.Services, services)
	slice.Tasks = mergeLocalOwnedTasks(slice.Tasks, jobs)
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
	activeOwnedIDs := make(map[string]struct{}, len(owned))
	out := make([]EngineState, 0, len(owned)+len(existing))
	for _, rec := range owned {
		if rec.State == localnode.ServiceStateRunning || rec.State == localnode.ServiceStateStarting {
			activeOwnedIDs[rec.ServiceID] = struct{}{}
			projected := projectLocalOwnedService(rec)
			if prev, ok := existingByID[rec.ServiceID]; ok {
				if projected.Endpoint == "" {
					projected.Endpoint = prev.Endpoint
				}
				if projected.Port == 0 {
					projected.Port = prev.Port
				}
				if projected.Model == "" {
					projected.Model = prev.Model
				}
				if projected.ServedModel == "" {
					projected.ServedModel = prev.ServedModel
				}
			}
			out = append(out, projected)
		}
	}
	for _, svc := range existing {
		if _, dup := activeOwnedIDs[svc.ServiceID]; !dup {
			out = append(out, svc)
		}
	}
	return out
}

func mergeLocalOwnedTasks(existing []RunTask, owned []localnode.JobRecord) []RunTask {
	if len(owned) == 0 {
		return existing
	}
	ownedIDs := make(map[string]struct{}, len(owned))
	out := make([]RunTask, 0, len(owned)+len(existing))
	for _, job := range owned {
		task := projectLocalOwnedJob(job)
		ownedIDs[task.TaskId] = struct{}{}
		out = append(out, task)
	}
	for _, task := range existing {
		if _, dup := ownedIDs[task.TaskId]; !dup {
			out = append(out, task)
		}
	}
	return out
}

func projectLocalOwnedService(rec localnode.ServiceRecord) EngineState {
	var cmd []string
	if rec.Cmd != "" {
		cmd = make([]string, 0, 1+len(rec.Args))
		cmd = append(cmd, rec.Cmd)
		cmd = append(cmd, rec.Args...)
	}
	return EngineState{
		ServiceID:  rec.ServiceID,
		StartTicks: rec.StartTicks,
		Local:      true,
		Adopted:    rec.Adopted,
		Origin:     EngineOriginStandalone,
		Executable: rec.Cmd,
		Command:    cmd,
		StartedAt:  rec.CreatedAt,
		State:      rec.State,
		Pid:        rec.PID,
	}
}

func projectLocalOwnedJob(job localnode.JobRecord) RunTask {
	task := RunTask{
		TaskId:    job.JobID,
		Kind:      "run",
		State:     job.State,
		Queued:    job.State == localnode.JobStateQueued,
		CreatedAt: job.CreatedAt,
	}
	if job.UpdatedAt != "" && (job.State == localnode.JobStateCompleted || job.State == localnode.JobStateCancelled) {
		task.FinishedAt = ptr(job.UpdatedAt)
	}
	return task
}

func localOwnerRPCError(err error) *ApiError {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return Err("cancelled")
	}
	msg := err.Error()
	for _, code := range []string{
		localnode.ErrIdentityUnverified.Error(),
		localnode.ErrCredentialArgumentForbidden.Error(),
	} {
		if strings.Contains(msg, code) {
			return apiErrorWithDetail(code, msg)
		}
	}
	for _, reason := range []string{
		localnode.ErrServiceAlreadyRunning.Error(),
		localnode.ErrServiceStarting.Error(),
		localnode.ErrServiceNotRunning.Error(),
		localnode.ErrJobAlreadyExists.Error(),
		localnode.ErrClientIDInUse.Error(),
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
