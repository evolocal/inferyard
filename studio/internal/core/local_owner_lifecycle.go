package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"inferyard/studio/internal/localnode"
)

type localOwnerBridge struct {
	mu                       sync.Mutex
	dialCfg                  localnode.DialConfig
	socketPath               string
	clientID, clientKind     string
	client                   *localnode.Client
	closed, hasObserved      bool
	lastPID, lastTicks       int64
	lastRevision             uint64
}

func connectLocalOwner(ctx context.Context, cfg *localnode.DialConfig) (*localOwnerBridge, error) {
	if cfg == nil {
		return nil, nil
	}
	copied := *cfg
	client, err := localnode.EnsureDaemon(ctx, copied)
	if err != nil {
		return nil, err
	}
	kind := cmp.Or(strings.TrimSpace(copied.ClientKind), localnode.ClientKindStudio)
	cid := cmp.Or(strings.TrimSpace(copied.ClientID), pickStr(kind == localnode.ClientKindCLI, "cli-", "studio-")+uuid())
	copied.ClientID, copied.ClientKind = cid, kind
	if _, err := client.RegisterClientWithHandshake(ctx, localnode.RegisterClientParams{
		ClientID:           cid,
		ClientKind:         kind,
		ClientVersion:      Version,
		MinProtocolVersion: cmp.Or(copied.MinProtocolVersion, localnode.CurrentProtocolVersion),
		MaxProtocolVersion: localnode.CurrentProtocolVersion,
	}); err != nil {
		_ = client.Close()
		return nil, err
	}
	ping, _ := client.Ping(ctx)
	return &localOwnerBridge{
		dialCfg:      copied,
		socketPath:   localnode.ResolveSocketPath(copied.StateDir, copied.SocketPath),
		clientID:     cid,
		clientKind:   kind,
		client:       client,
		hasObserved:  ping.PID > 0,
		lastPID:      ping.PID,
		lastTicks:    ping.StartTicks,
		lastRevision: ping.Revision,
	}, nil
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
	cfg, cid, kind := b.dialCfg, b.clientID, b.clientKind
	old := b.client
	b.client = nil
	b.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	fresh, err := localnode.EnsureDaemon(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if _, err := fresh.RegisterClientWithHandshake(ctx, localnode.RegisterClientParams{
		ClientID:           cid,
		ClientKind:         kind,
		ClientVersion:      Version,
		MinProtocolVersion: cmp.Or(cfg.MinProtocolVersion, localnode.CurrentProtocolVersion),
		MaxProtocolVersion: localnode.CurrentProtocolVersion,
	}); err != nil {
		_ = fresh.Close()
		return nil, err
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		_ = fresh.Close()
		return nil, errors.New("local owner closed")
	}
	b.client = fresh
	b.mu.Unlock()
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
		if hErr := localnode.ValidateHandshake(ping, cfg); hErr != nil {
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
	if b == nil {
		return nil
	}
	ping, cfg, apiErr := b.pingRaw(ctx)
	if apiErr != nil {
		return apiErr
	}
	restarted := withMu(&b.mu, func() bool {
		return b.hasObserved && (b.lastPID != ping.PID || b.lastTicks != ping.StartTicks)
	})
	handshakeErr := localnode.ValidateHandshake(ping, cfg)
	if restarted || handshakeErr != nil {
		fresh, rErr := b.reconnect(ctx)
		if rErr != nil {
			return localOwnerRPCError(rErr)
		}
		freshPing, pErr := fresh.Ping(ctx)
		if pErr != nil {
			return localOwnerRPCError(pErr)
		}
		if hErr := localnode.ValidateHandshake(freshPing, cfg); hErr != nil {
			return localOwnerRPCError(hErr)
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
	if changed && bus != nil {
		_ = bus.Publish("services.state", map[string]any{"source": "local_owner", "daemon_pid": ping.PID, "revision": ping.Revision})
	}
	return nil
}

func (b *localOwnerBridge) disconnect(ctx context.Context, stopOwned bool) error {
	if b == nil {
		return nil
	}
	var client *localnode.Client
	var cid string
	b.mu.Lock()
	if !b.closed {
		b.closed, client, cid, b.client = true, b.client, b.clientID, nil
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
	if res, err := client.ClientDisconnect(ctx, cid, stopOwned); err != nil {
		return fmt.Errorf("local owner disconnect: %w", err)
	} else if len(res.FailedServices) > 0 {
		return fmt.Errorf("local owner disconnect failed to stop %d service(s): %v", len(res.FailedServices), res.FailedServices)
	}
	return nil
}

func (s *Service) HasLocalOwner() bool { return s != nil && s.localOwner != nil }

func (s *Service) guardLocalOwnerStop() *ApiError {
	return withMu(&s.mu, func() *ApiError {
		return cmp.Or(s.sweepBlocksLocked(""), pick(s.runsActiveLocked(), Err("run_active"), (*ApiError)(nil)))
	})
}

func (s *Service) StopLocalOwnedService(ctx context.Context, serviceID string) (localnode.ServiceRecord, *ApiError) {
	id := strings.TrimSpace(serviceID)
	switch {
	case id == "":
		return localnode.ServiceRecord{}, Err("invalid_request")
	case s == nil || s.localOwner == nil:
		return localnode.ServiceRecord{}, apiErrorWithDetail("not_found", "local node owner is not configured")
	case ctx != nil && ctx.Err() != nil:
		return localnode.ServiceRecord{}, Err("cancelled")
	}
	if err := s.guardLocalOwnerStop(); err != nil {
		return localnode.ServiceRecord{}, err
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
	if s.Bus != nil {
		svcs := s.ManagedServices()
		if owned, e := client.ListServices(ctx); e == nil {
			svcs = mergeLocalOwnedServices(svcs, owned)
		}
		s.pub("services.state", map[string]any{"services": svcs})
	}
	return rec, nil
}

func (s *Service) StopAllLocalOwnedServices(ctx context.Context) *ApiError {
	if err := s.guardLocalOwnerStop(); err != nil {
		return err
	}
	var svcs []localnode.ServiceRecord
	if err := s.localOwner.withReadClient(ctx, func(rc *localnode.Client) (e error) { svcs, e = rc.ListServices(ctx); return e }); err != nil {
		return err
	}
	for _, r := range svcs {
		if r.State == localnode.ServiceStateRunning || r.State == localnode.ServiceStateStarting {
			if _, err := s.StopLocalOwnedService(ctx, r.ServiceID); err != nil {
				return err
			}
		}
	}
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
	slice.Services = mergeLocalOwnedServices(slice.Services, svcs)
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

func mergeLocalOwnedServices(existing []EngineState, owned []localnode.ServiceRecord) []EngineState {
	if len(owned) == 0 {
		return existing
	}
	byID, seen, out := make(map[string]EngineState, len(existing)), make(map[string]bool, len(owned)), make([]EngineState, 0, len(owned)+len(existing))
	for _, svc := range existing {
		if svc.ServiceID != "" {
			byID[svc.ServiceID] = svc
		}
	}
	for _, r := range owned {
		if r.State != localnode.ServiceStateRunning && r.State != localnode.ServiceStateStarting {
			continue
		}
		seen[r.ServiceID] = true
		origin := strings.TrimSpace(r.Origin)
		if origin == "" {
			origin = EngineOriginStandalone
		}
		p := EngineState{
			ServiceID:  r.ServiceID,
			StartTicks: r.StartTicks,
			Local:      true,
			Adopted:    r.Adopted,
			Origin:     origin,
			Family:     r.Engine,
			EngineName: r.Engine,
			Executable: r.Cmd,
			Command:    pick(r.Cmd != "", append([]string{r.Cmd}, r.Args...), nil),
			StartedAt:  r.CreatedAt,
			State:      r.State,
			Pid:        r.PID,
			Endpoint:   r.Endpoint,
			Port:       r.Port,
			Model:      r.Model,
			LogPath:    r.LogFile,
			ExtraArgs:  r.ExtraArgs,
		}
		if prev, ok := byID[r.ServiceID]; ok {
			p.Endpoint = cmp.Or(p.Endpoint, prev.Endpoint)
			p.Port = cmp.Or(p.Port, prev.Port)
			p.Model = cmp.Or(p.Model, prev.Model)
			p.ServedModel = cmp.Or(p.ServedModel, prev.ServedModel)
			p.Family = cmp.Or(p.Family, prev.Family)
			p.EngineName = cmp.Or(p.EngineName, prev.EngineName)
			p.LogPath = cmp.Or(p.LogPath, prev.LogPath)
			if len(p.ExtraArgs) == 0 {
				p.ExtraArgs = prev.ExtraArgs
			}
		}
		out = append(out, p)
	}
	for _, svc := range existing {
		if !seen[svc.ServiceID] {
			out = append(out, svc)
		}
	}
	return out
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
