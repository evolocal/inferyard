package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"inferyard/studio/internal/localnode"
)

type localOwnerBridge struct {
	mu                     sync.Mutex
	dialCfg                localnode.DialConfig
	socketPath             string
	clientID, clientKind     string
	client                   *localnode.Client
	capabilities             []string
	watchInterval            time.Duration
	watcherWG              sync.WaitGroup
	closed, hasObserved      bool
	lastPID, lastTicks       int64
	fallbackPID, fallbackTicks int64
	lastRevision             uint64
	cacheMu                sync.Mutex
	hasCache               bool
	cachePID, cacheTicks   int64
	cacheRevision          uint64
	cachedServices         []localnode.ServiceRecord
	metaByID               map[string]EngineState
}

func connectLocalOwner(ctx context.Context, cfg *localnode.DialConfig) (*localOwnerBridge, error) {
	if cfg == nil {
		return nil, nil
	}
	copied := *cfg
	if strings.TrimSpace(copied.StateDir) == "" && strings.TrimSpace(copied.SocketPath) == "" {
		dir, err := localnode.DefaultStateDir()
		if err != nil {
			return nil, err
		}
		copied.StateDir = dir
	}
	client, err := localnode.EnsureDaemon(ctx, copied)
	usedFallback := false
	if err != nil && copied.ExpectedVersion != "" && errors.Is(err, localnode.ErrVersionMismatch) && errors.Is(err, localnode.ErrDaemonBusy) {
		coreLog().Warn("local_owner_connected_mismatched_busy_daemon",
			"expected_version", copied.ExpectedVersion,
			"socket_path", localnode.ResolveSocketPath(copied.StateDir, copied.SocketPath),
		)
		fallbackCfg := copied
		fallbackCfg.ExpectedVersion = ""
		client, err = localnode.EnsureDaemon(ctx, fallbackCfg)
		usedFallback = err == nil
	}
	if err != nil {
		return nil, err
	}
	kind := cmp.Or(strings.TrimSpace(copied.ClientKind), localnode.ClientKindStudio)
	cid := cmp.Or(strings.TrimSpace(copied.ClientID), pickStr(kind == localnode.ClientKindCLI, "cli-", "studio-")+uuid())
	copied.ClientID, copied.ClientKind = cid, kind
	reg, err := client.RegisterClientWithHandshake(ctx, localnode.RegisterClientParams{
		ClientID:           cid,
		ClientKind:         kind,
		ClientVersion:      Version,
		MinProtocolVersion: cmp.Or(copied.MinProtocolVersion, localnode.CurrentProtocolVersion),
		MaxProtocolVersion: localnode.CurrentProtocolVersion,
	})
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	ping, pErr := client.Ping(ctx)
	var fbPID, fbTicks int64
	if usedFallback {
		if pErr != nil || ping.PID <= 0 {
			_ = client.Close()
			return nil, cmp.Or(pErr, errors.New("busy daemon ping missing identity"))
		}
		fbPID, fbTicks = ping.PID, ping.StartTicks
	}
	caps := slices.Clone(reg.Capabilities)
	if len(caps) == 0 {
		caps = slices.Clone(ping.Capabilities)
	}
	bridge := &localOwnerBridge{
		dialCfg:       copied,
		socketPath:    localnode.ResolveSocketPath(copied.StateDir, copied.SocketPath),
		clientID:      cid,
		clientKind:    kind,
		client:        client,
		capabilities:  caps,
		hasObserved:   ping.PID > 0,
		lastPID:       ping.PID,
		lastTicks:     ping.StartTicks,
		fallbackPID:   fbPID,
		fallbackTicks: fbTicks,
		lastRevision:  ping.Revision,
	}
	if svcs, lErr := client.ListServices(ctx); lErr == nil {
		bridge.setCachedServicesWithVersion(svcs, ping.PID, ping.StartTicks, ping.Revision)
	}
	return bridge, nil
}

func (b *localOwnerBridge) effectiveDialConfig(ping localnode.PingResult) localnode.DialConfig {
	b.mu.Lock()
	cfg := b.dialCfg
	matched := b.fallbackPID > 0 && ping.PID == b.fallbackPID && ping.StartTicks == b.fallbackTicks
	b.mu.Unlock()
	if matched {
		cfg.ExpectedVersion = ""
	}
	return cfg
}

func (b *localOwnerBridge) reconnect(ctx context.Context) (*localnode.Client, error) {
	if b == nil {
		return nil, errors.New("local owner is nil")
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, errors.New("local owner closed")
	}
	cfg, cid, kind, fbPID, fbTicks := b.dialCfg, b.clientID, b.clientKind, b.fallbackPID, b.fallbackTicks
	old := b.client
	b.client = nil
	b.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	fresh, err := localnode.EnsureDaemon(ctx, cfg)
	keptFallback := false
	if err != nil && fbPID > 0 && cfg.ExpectedVersion != "" && errors.Is(err, localnode.ErrVersionMismatch) && errors.Is(err, localnode.ErrDaemonBusy) {
		fbCfg := cfg
		fbCfg.ExpectedVersion = ""
		if cand, cErr := localnode.EnsureDaemon(ctx, fbCfg); cErr == nil {
			if p, pErr := cand.Ping(ctx); pErr == nil && p.PID == fbPID && p.StartTicks == fbTicks {
				fresh, err, keptFallback = cand, nil, true
			} else {
				_ = cand.Close()
			}
		}
	}
	if err != nil {
		return nil, err
	}
	reg, err := fresh.RegisterClientWithHandshake(ctx, localnode.RegisterClientParams{
		ClientID:           cid,
		ClientKind:         kind,
		ClientVersion:      Version,
		MinProtocolVersion: cmp.Or(cfg.MinProtocolVersion, localnode.CurrentProtocolVersion),
		MaxProtocolVersion: localnode.CurrentProtocolVersion,
	})
	if err != nil {
		_ = fresh.Close()
		return nil, err
	}
	freshPing, pErr := fresh.Ping(ctx)
	caps := slices.Clone(reg.Capabilities)
	if len(caps) == 0 && pErr == nil {
		caps = slices.Clone(freshPing.Capabilities)
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		_ = fresh.Close()
		return nil, errors.New("local owner closed")
	}
	b.client = fresh
	b.capabilities = caps
	if !keptFallback {
		b.fallbackPID, b.fallbackTicks = 0, 0
	}
	b.mu.Unlock()
	if pErr == nil {
		if svcs, lErr := fresh.ListServices(ctx); lErr == nil {
			b.setCachedServicesWithVersion(svcs, freshPing.PID, freshPing.StartTicks, freshPing.Revision)
		}
	} else if svcs, lErr := fresh.ListServices(ctx); lErr == nil {
		b.setCachedServices(svcs)
	}
	return fresh, nil
}

func (b *localOwnerBridge) withReadClient(ctx context.Context, fn func(*localnode.Client) error) *ApiError {
	if b == nil {
		return apiErrorWithDetail("not_found", "local node owner is not configured")
	}
	if ctx != nil && ctx.Err() != nil {
		return Err("cancelled")
	}
	b.mu.Lock()
	closed, sock, cfg := b.closed, b.socketPath, b.dialCfg
	b.mu.Unlock()
	if closed || sock == "" {
		return pick(closed, Err("service_closing"), apiErrorWithDetail("not_found", "local node owner socket is not configured"))
	}
	rc, err := localnode.Dial(ctx, sock)
	if err != nil {
		return localOwnerRPCError(err)
	}
	defer func() { _ = rc.Close() }()
	if cfg.ExpectedVersion != "" || cfg.MinProtocolVersion > 0 {
		ping, pErr := rc.Ping(ctx)
		if pErr != nil {
			return localOwnerRPCError(pErr)
		}
		if hErr := localnode.ValidateHandshake(ping, b.effectiveDialConfig(ping)); hErr != nil {
			return localOwnerRPCError(hErr)
		}
	}
	return localOwnerRPCError(fn(rc))
}

func (b *localOwnerBridge) pingRaw(ctx context.Context) (localnode.PingResult, localnode.DialConfig, *ApiError) {
	if b == nil {
		return localnode.PingResult{}, localnode.DialConfig{}, apiErrorWithDetail("not_found", "local node owner is not configured")
	}
	if ctx != nil && ctx.Err() != nil {
		return localnode.PingResult{}, localnode.DialConfig{}, Err("cancelled")
	}
	b.mu.Lock()
	closed, sock, cfg := b.closed, b.socketPath, b.dialCfg
	b.mu.Unlock()
	if closed || sock == "" {
		return localnode.PingResult{}, cfg, pick(closed, Err("service_closing"), apiErrorWithDetail("not_found", "local node owner socket is not configured"))
	}
	rc, err := localnode.Dial(ctx, sock)
	if err != nil {
		return localnode.PingResult{}, cfg, localOwnerRPCError(err)
	}
	defer func() { _ = rc.Close() }()
	ping, err := rc.Ping(ctx)
	if err != nil {
		return localnode.PingResult{}, cfg, localOwnerRPCError(err)
	}
	return ping, cfg, nil
}

func (b *localOwnerBridge) syncBusIfChanged(ctx context.Context, bus *EventBus) error {
	_, err := b.syncBusIfChangedDetailed(ctx, bus)
	return err
}

func (b *localOwnerBridge) syncBusIfChangedDetailed(ctx context.Context, bus *EventBus) (bool, error) {
	if b == nil {
		return false, nil
	}
	ping, _, apiErr := b.pingRaw(ctx)
	if apiErr != nil {
		return false, apiErr
	}
	restarted := withMu(&b.mu, func() bool {
		return b.hasObserved && (b.lastPID != ping.PID || b.lastTicks != ping.StartTicks)
	})
	handshakeErr := localnode.ValidateHandshake(ping, b.effectiveDialConfig(ping))
	if restarted || handshakeErr != nil {
		fresh, rErr := b.reconnect(ctx)
		if rErr != nil {
			return false, localOwnerRPCError(rErr)
		}
		freshPing, pErr := fresh.Ping(ctx)
		if pErr != nil {
			return false, localOwnerRPCError(pErr)
		}
		if hErr := localnode.ValidateHandshake(freshPing, b.effectiveDialConfig(freshPing)); hErr != nil {
			return false, localOwnerRPCError(hErr)
		}
		ping = freshPing
	}
	changed := withMu(&b.mu, func() bool {
		diff := !b.hasObserved || b.lastPID != ping.PID || b.lastTicks != ping.StartTicks || ping.Revision > b.lastRevision
		if diff {
			b.hasObserved, b.lastPID, b.lastTicks, b.lastRevision = true, ping.PID, ping.StartTicks, ping.Revision
		}
		return diff
	})
	if changed {
		if svcs, err := b.refreshServices(ctx); err == nil {
			b.setCachedServicesWithVersion(svcs, ping.PID, ping.StartTicks, ping.Revision)
		}
		if bus != nil {
			_ = bus.Publish("services.state", map[string]any{"source": "local_owner", "daemon_pid": ping.PID, "revision": ping.Revision})
		}
	}
	return changed, nil
}

func (b *localOwnerBridge) disconnect(ctx context.Context, stopOwned bool) error {
	if b == nil {
		return nil
	}
	var client *localnode.Client
	var cid, kind string
	var supportsCrossStop bool
	b.mu.Lock()
	if !b.closed {
		supportsCrossStop = slices.Contains(b.capabilities, "stop_unleased_same_kind")
		b.closed, client, cid, kind, b.client = true, b.client, b.clientID, b.clientKind, nil
	}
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
	wantCrossStop := stopOwned && kind == localnode.ClientKindStudio
	if res, err := client.ClientDisconnectWithOptions(ctx, localnode.ClientDisconnectParams{
		ClientID:             cid,
		StopOwnedServices:    stopOwned,
		StopUnleasedSameKind: wantCrossStop && supportsCrossStop,
	}); err != nil {
		return fmt.Errorf("local owner disconnect: %w", err)
	} else if len(res.FailedServices) > 0 {
		return fmt.Errorf("local owner disconnect failed to stop %d service(s): %v", len(res.FailedServices), res.FailedServices)
	}
	if wantCrossStop && !supportsCrossStop {
		svcs, err := client.ListServices(ctx)
		if err != nil {
			return fmt.Errorf("local owner disconnect verify cross-session stop: %w", err)
		}
		var leftover []string
		for _, r := range svcs {
			if (r.State == localnode.ServiceStateRunning || r.State == localnode.ServiceStateStarting) && r.OwnerKind == localnode.ClientKindStudio && len(r.LeaseHolders) == 0 {
				leftover = append(leftover, r.ServiceID)
			}
		}
		if len(leftover) > 0 {
			return fmt.Errorf("local owner daemon lacks stop_unleased_same_kind capability; studio service(s) still running: %v", leftover)
		}
	}
	return nil
}

func (s *Service) HasLocalOwner() bool { return s != nil && s.localOwner != nil }

func (s *Service) guardLocalOwnerStopFor(sweepID string) *ApiError {
	return withMu(&s.mu, func() *ApiError {
		return cmp.Or(s.sweepBlocksLocked(sweepID), pick(s.runsActiveLocked(), Err("run_active"), (*ApiError)(nil)))
	})
}

func (s *Service) StopLocalOwnedService(ctx context.Context, serviceID string) (localnode.ServiceRecord, *ApiError) {
	return s.stopLocalOwnedServiceInternal(ctx, serviceID, true, "")
}

func (s *Service) stopLocalOwnedServiceInternal(ctx context.Context, serviceID string, checkGuard bool, sweepID string) (localnode.ServiceRecord, *ApiError) {
	id := strings.TrimSpace(serviceID)
	switch {
	case id == "":
		return localnode.ServiceRecord{}, Err("invalid_request")
	case s == nil || s.localOwner == nil:
		return localnode.ServiceRecord{}, apiErrorWithDetail("not_found", "local node owner is not configured")
	case ctx != nil && ctx.Err() != nil:
		return localnode.ServiceRecord{}, Err("cancelled")
	}
	if checkGuard {
		if err := s.guardLocalOwnerStopFor(sweepID); err != nil {
			return localnode.ServiceRecord{}, err
		}
	}
	client := withMu(&s.localOwner.mu, func() *localnode.Client {
		return pick(s.localOwner.closed, (*localnode.Client)(nil), s.localOwner.client)
	})
	if client == nil {
		var rErr error
		client, rErr = s.localOwner.reconnect(ctx)
		if rErr != nil {
			return localnode.ServiceRecord{}, Err("service_closing")
		}
	}
	rec, err := client.StopService(ctx, id)
	if err != nil && !strings.HasPrefix(err.Error(), "rpc ") {
		if fresh, rErr := s.localOwner.reconnect(ctx); rErr == nil {
			client = fresh
			rec, err = client.StopService(ctx, id)
		}
	}
	if err != nil {
		return rec, localOwnerRPCError(err)
	}
	if owned, e := client.ListServices(ctx); e == nil {
		s.localOwner.setCachedServices(owned)
	}
	s.invalidateGatewayEndpoints(localOwnerRecordEndpoint(rec))
	if s.Bus != nil {
		s.pub("services.state", map[string]any{"services": s.ManagedServices()})
	}
	return rec, nil
}

func (s *Service) StopAllLocalOwnedServices(ctx context.Context) *ApiError {
	return s.stopAllLocalOwnedServicesForSweep(ctx, "")
}

func (s *Service) stopAllLocalOwnedServicesForSweep(ctx context.Context, sweepID string) *ApiError {
	if err := s.guardLocalOwnerStopFor(sweepID); err != nil {
		return err
	}
	svcs, err := s.localOwner.refreshServices(ctx)
	if err != nil {
		return err
	}
	for _, r := range svcs {
		if r.State == localnode.ServiceStateRunning || r.State == localnode.ServiceStateStarting {
			if _, err := s.stopLocalOwnedServiceInternal(ctx, r.ServiceID, true, sweepID); err != nil {
				return err
			}
		}
	}
	_, _ = s.localOwner.refreshServices(ctx)
	return nil
}

func (s *Service) mergeLocalOwnerIntoSlice(slice *NodeRuntimeSlice) error {
	var svcs []localnode.ServiceRecord
	var jobs []localnode.JobRecord
	if err := s.localOwner.withReadClient(s.ctx, func(rc *localnode.Client) (e error) {
		if svcs, e = rc.ListServices(s.ctx); e == nil {
			jobs, e = rc.ListJobs(s.ctx)
		}
		return e
	}); err != nil {
		return err
	}
	s.localOwner.setCachedServices(svcs)
	_, meta := s.localOwner.snapshotCached()
	slice.Services = mergeLocalOwnedServicesWithMeta(slice.Services, svcs, meta)
	if len(jobs) == 0 {
		return nil
	}
	owned, out := make(map[string]bool, len(jobs)), make([]RunTask, 0, len(jobs)+len(slice.Tasks))
	for _, j := range jobs {
		t := RunTask{TaskId: j.JobID, Kind: "run", State: j.State, Queued: j.State == localnode.JobStateQueued, CreatedAt: j.CreatedAt}
		if j.UpdatedAt != "" && (j.State == localnode.JobStateCompleted || j.State == localnode.JobStateCancelled) {
			t.FinishedAt = ptr(j.UpdatedAt)
		}
		owned[t.TaskId], out = true, append(out, t)
	}
	for _, t := range slice.Tasks {
		if !owned[t.TaskId] {
			out = append(out, t)
		}
	}
	slice.Tasks = out
	return nil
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
		localnode.ErrProtocolMismatch.Error(),
		localnode.ErrVersionMismatch.Error(),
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
		localnode.ErrDaemonBusy.Error(),
		localnode.ErrDaemonDraining.Error(),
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
