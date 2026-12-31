package core

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/preparation"
	"inferyard/internal/localnode"
)

const primaryObservedRunningState = "running_observed"

func localOwnedRecordOrigin(raw string) string {
	return normalizeEngineOrigin(cmp.Or(strings.TrimSpace(raw), EngineOriginStandalone))
}

func (b *localOwnerBridge) setCachedServices(recs []localnode.ServiceRecord) {
	if b == nil {
		return
	}
	isStudio := b.isStudioClient()
	copied := make([]localnode.ServiceRecord, len(recs))
	active := make(map[string]localnode.ServiceRecord, len(recs))
	exited := make(map[string]localnode.ServiceRecord)
	for i, r := range recs {
		r.Args = slices.Clone(r.Args)
		r.ExtraArgs = slices.Clone(r.ExtraArgs)
		r.Workers = slices.Clone(r.Workers)
		r.LeaseHolders = slices.Clone(r.LeaseHolders)
		copied[i] = r
		if isLocalOwnedVisibleState(r.State) {
			active[r.ServiceID] = r
		} else if r.State == localnode.ServiceStateExited {
			exited[r.ServiceID] = r
		}
	}
	b.cacheMu.Lock()
	b.cachedServices = copied
	b.hasCache = true
	for id, m := range b.metaByID {
		rec, ok := active[id]
		if !ok {
			if ex, exOK := exited[id]; exOK {
				keepPrimary := id == primaryEngineServiceKey && m.State != "stopped"
				keepSweep := strings.TrimSpace(m.SweepID) != ""
				keepExitNotice := isStudio && !ex.ExitAcked && ex.OwnerKind == localnode.ClientKindStudio && ex.Retention != localnode.RetentionStopWithOwner && id != primaryEngineServiceKey && localOwnedRecordOrigin(ex.Origin) == EngineOriginStandalone && b.reportedExits[id] != localOwnerExitKey(ex)
				if keepPrimary || keepSweep || keepExitNotice {
					rec, ok = ex, true
				}
			}
		}
		if !ok || (rec.PID > 0 && m.Pid > 0 && (rec.PID != m.Pid || rec.StartTicks != m.StartTicks)) {
			if id == primaryEngineServiceKey && !ok && m.State != "" && m.State != "stopped" {
				b.metaByID[id] = EngineState{ServiceID: id, State: "stopped"}
			} else {
				delete(b.metaByID, id)
			}
		} else if rec.State == localnode.ServiceStateRunning && m.State != "running" {
			if id == primaryEngineServiceKey {
				m.State = primaryObservedRunningState
			} else {
				m.State = "running"
			}
			b.metaByID[id] = m
		}
	}
	if pRec, ok := active[primaryEngineServiceKey]; ok && (pRec.State == localnode.ServiceStateStarting || pRec.State == localnode.ServiceStateRunning) {
		if cur, exists := b.metaByID[primaryEngineServiceKey]; !exists || cur.State == "stopped" || (pRec.PID > 0 && cur.Pid > 0 && (cur.Pid != pRec.PID || cur.StartTicks != pRec.StartTicks)) {
			if b.metaByID == nil {
				b.metaByID = map[string]EngineState{}
			}
			obs := localOwnedRecordToEngineState(pRec, EngineState{}, false, EngineState{}, false)
			obs.State = pickStr(pRec.State == localnode.ServiceStateRunning, primaryObservedRunningState, "")
			b.metaByID[primaryEngineServiceKey] = obs
		}
	}
	for id, m := range b.memByID {
		rec, ok := active[id]
		if !ok || rec.State != localnode.ServiceStateRunning || rec.PID != m.pid || rec.StartTicks != m.ticks {
			delete(b.memByID, id)
		}
	}
	b.cacheMu.Unlock()
}

func (b *localOwnerBridge) setServiceMeta(st EngineState) {
	if b == nil || strings.TrimSpace(st.ServiceID) == "" {
		return
	}
	b.cacheMu.Lock()
	if b.metaByID == nil {
		b.metaByID = map[string]EngineState{}
	}
	b.metaByID[st.ServiceID] = clone(st)
	b.cacheMu.Unlock()
}

func (b *localOwnerBridge) snapshotCached() ([]localnode.ServiceRecord, map[string]EngineState) {
	if b == nil {
		return nil, nil
	}
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	recs := make([]localnode.ServiceRecord, len(b.cachedServices))
	copy(recs, b.cachedServices)
	var meta map[string]EngineState
	if len(b.metaByID) > 0 || len(b.memByID) > 0 {
		meta = make(map[string]EngineState, len(b.metaByID)+len(b.memByID))
		for k, v := range b.metaByID {
			meta[k] = clone(v)
		}
		for _, r := range b.cachedServices {
			if r.State != localnode.ServiceStateRunning {
				continue
			}
			m, ok := b.memByID[r.ServiceID]
			if !ok || m.gb == nil || r.PID != m.pid || r.StartTicks != m.ticks {
				continue
			}
			st, exists := meta[r.ServiceID]
			if !exists || (r.PID > 0 && st.Pid > 0 && (st.Pid != r.PID || st.StartTicks != r.StartTicks)) {
				st = EngineState{ServiceID: r.ServiceID, Pid: r.PID, StartTicks: r.StartTicks, Local: true}
			}
			st.RuntimeMemoryGB = cloneValPtr(m.gb)
			meta[r.ServiceID] = st
		}
	}
	return recs, meta
}

func (b *localOwnerBridge) refreshServices(ctx context.Context) ([]localnode.ServiceRecord, *ApiError) {
	if b == nil {
		return nil, apiErrorWithDetail("not_found", "local node owner is not configured")
	}
	var svcs []localnode.ServiceRecord
	if err := b.withReadClient(ctx, func(rc *localnode.Client) (e error) {
		svcs, e = rc.ListServices(ctx)
		return e
	}); err != nil {
		return nil, err
	}
	b.setCachedServices(svcs)
	return svcs, nil
}

func (b *localOwnerBridge) refreshIfChanged(ctx context.Context) *ApiError {
	if b == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return Err("cancelled")
	}
	ping, _, apiErr := b.pingRaw(ctx)
	if apiErr != nil {
		return apiErr
	}
	b.cacheMu.Lock()
	hasCache := b.hasCache
	restarted := hasCache && (b.cachePID != ping.PID || b.cacheTicks != ping.StartTicks)
	changed := !hasCache || b.cachePID != ping.PID || b.cacheTicks != ping.StartTicks || ping.Revision != b.cacheRevision
	b.cacheMu.Unlock()
	handshakeErr := localnode.ValidateHandshake(ping, b.effectiveDialConfig(ping))
	if restarted || handshakeErr != nil {
		fresh, rErr := b.reconnect(ctx)
		if rErr != nil {
			return localOwnerRPCError(rErr)
		}
		freshPing, pErr := fresh.Ping(ctx)
		if pErr != nil {
			return localOwnerRPCError(pErr)
		}
		if hErr := localnode.ValidateHandshake(freshPing, b.effectiveDialConfig(freshPing)); hErr != nil {
			return localOwnerRPCError(hErr)
		}
		ping, changed = freshPing, true
	}
	if !changed && hasCache {
		return nil
	}
	svcs, err := b.refreshServices(ctx)
	if err != nil {
		return err
	}
	b.setCachedServicesWithVersion(svcs, ping.PID, ping.StartTicks, ping.Revision)
	return nil
}

func isLocalOwnedVisibleState(state string) bool {
	return state == localnode.ServiceStateRunning || state == localnode.ServiceStateStarting || state == localnode.ServiceStateIdentityUnverified
}

func localOwnedRecordToEngineState(r localnode.ServiceRecord, prev EngineState, hasPrev bool, meta EngineState, hasMeta bool) EngineState {
	origin := localOwnedRecordOrigin(r.Origin)
	state := r.State
	var stateErr *ApiError
	if state == localnode.ServiceStateIdentityUnverified {
		state = "orphaned"
		stateErr = apiErrorWithDetail(localnode.ErrIdentityUnverified.Error(), "local node service identity unverified")
	}
	p := EngineState{
		ServiceID:   r.ServiceID,
		StartTicks:  r.StartTicks,
		Local:          true,
		Adopted:        r.Adopted,
		LeaseProtected: isActivelyCLILeased(r),
		Origin:         origin,
		Family:      r.Engine,
		EngineName:  r.Engine,
		Executable:  r.Cmd,
		Command:     pick(r.Cmd != "", append([]string{r.Cmd}, r.Args...), nil),
		StartedAt:   r.CreatedAt,
		State:       state,
		Pid:         r.PID,
		Endpoint:    r.Endpoint,
		Port:        r.Port,
		Model:       r.Model,
		ServedModel: r.ServedModel,
		ContextSize: r.ContextSize,
		LogPath:     r.LogFile,
		ExtraArgs:   slices.Clone(r.ExtraArgs),
		Error:       stateErr,
	}
	if hasMeta && (r.PID <= 0 || meta.Pid <= 0 || (meta.Pid == r.PID && meta.StartTicks == r.StartTicks)) {
		p.SweepID = meta.SweepID
		p.Local = meta.Local
		p.Origin = cmp.Or(meta.Origin, p.Origin)
		p.Family = cmp.Or(meta.Family, p.Family)
		p.Adapter = meta.Adapter
		p.Executable = cmp.Or(meta.Executable, p.Executable)
		p.EngineName = cmp.Or(meta.EngineName, p.EngineName)
		p.Model = cmp.Or(p.Model, meta.Model)
		p.ModelName = meta.ModelName
		p.PresetName = meta.PresetName
		p.ModelKind = meta.ModelKind
		p.ServedModel = cmp.Or(r.ServedModel, meta.ServedModel)
		p.Port = cmp.Or(p.Port, meta.Port)
		p.RequestedPort = meta.RequestedPort
		p.LANAccess = meta.LANAccess
		p.EstimatedMemoryGB = meta.EstimatedMemoryGB
		p.ContextSize = cmp.Or(r.ContextSize, meta.ContextSize)
		p.GPULayers = cloneValPtr(meta.GPULayers)
		p.Threads = cloneValPtr(meta.Threads)
		if len(p.ExtraArgs) == 0 {
			p.ExtraArgs = slices.Clone(meta.ExtraArgs)
		}
		p.StrataTuning = cloneStrataTuneOverlay(meta.StrataTuning)
		p.WebUIDisabled = meta.WebUIDisabled
		p.Endpoint = cmp.Or(p.Endpoint, meta.Endpoint)
		p.LogPath = cmp.Or(p.LogPath, meta.LogPath)
		p.StartedAt = cmp.Or(p.StartedAt, meta.StartedAt)
		p.Candidate = meta.Candidate
		if len(meta.Command) > 0 {
			p.Command = slices.Clone(meta.Command)
		}
		if r.State == localnode.ServiceStateRunning && meta.RuntimeMemoryGB != nil {
			p.RuntimeMemoryGB = cloneValPtr(meta.RuntimeMemoryGB)
		}
	}
	if hasPrev {
		p.Endpoint = cmp.Or(p.Endpoint, prev.Endpoint)
		p.Port = cmp.Or(p.Port, prev.Port)
		p.Model = cmp.Or(p.Model, prev.Model)
		p.ModelName = cmp.Or(p.ModelName, prev.ModelName)
		p.ServedModel = cmp.Or(p.ServedModel, prev.ServedModel)
		p.ContextSize = cmp.Or(p.ContextSize, prev.ContextSize)
		p.Family = cmp.Or(p.Family, prev.Family)
		p.EngineName = cmp.Or(p.EngineName, prev.EngineName)
		p.LogPath = cmp.Or(p.LogPath, prev.LogPath)
		p.Candidate = cmp.Or(p.Candidate, prev.Candidate)
		if len(p.ExtraArgs) == 0 {
			p.ExtraArgs = slices.Clone(prev.ExtraArgs)
		}
	}
	if p.ModelName == "" && p.Model != "" {
		p.ModelName = filepath.Base(p.Model)
	}
	return p
}

func mergeLocalOwnedServices(existing []EngineState, owned []localnode.ServiceRecord) []EngineState {
	return mergeLocalOwnedServicesWithMeta(existing, owned, nil)
}

func mergeLocalOwnedServicesWithMeta(existing []EngineState, owned []localnode.ServiceRecord, meta map[string]EngineState) []EngineState {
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
		if !isLocalOwnedVisibleState(r.State) || r.ServiceID == primaryEngineServiceKey || localOwnedRecordOrigin(r.Origin) != EngineOriginStandalone {
			continue
		}
		seen[r.ServiceID] = true
		prev, hasPrev := byID[r.ServiceID]
		m, hasMeta := meta[r.ServiceID]
		out = append(out, localOwnedRecordToEngineState(r, prev, hasPrev, m, hasMeta))
	}
	for _, svc := range existing {
		if !seen[svc.ServiceID] {
			out = append(out, svc)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt != "" && (out[j].StartedAt == "" || out[i].StartedAt < out[j].StartedAt)
		}
		return out[i].ServiceID < out[j].ServiceID
	})
	return out
}

func (s *Service) StartLocalOwnedService(ctx context.Context, params localnode.StartServiceParams) (localnode.ServiceRecord, *ApiError) {
	params.ServiceID = strings.TrimSpace(params.ServiceID)
	switch {
	case params.ServiceID == "" || strings.TrimSpace(params.Cmd) == "":
		return localnode.ServiceRecord{}, Err("invalid_request")
	case s == nil || s.localOwner == nil:
		return localnode.ServiceRecord{}, apiErrorWithDetail("not_found", "local node owner is not configured")
	case ctx != nil && ctx.Err() != nil:
		return localnode.ServiceRecord{}, Err("cancelled")
	}
	if params.Retention == "" {
		params.Retention = localnode.RetentionKeepOnExit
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
	rec, err := client.StartService(ctx, params)
	if err != nil && !strings.HasPrefix(err.Error(), "rpc ") {
		if fresh, rErr := s.localOwner.reconnect(ctx); rErr == nil {
			client = fresh
			rec, err = client.StartService(ctx, params)
		}
	}
	if err != nil {
		return rec, localOwnerRPCError(err)
	}
	if owned, lErr := client.ListServices(ctx); lErr == nil {
		s.localOwner.setCachedServices(owned)
	}
	return rec, nil
}

func (s *Service) startManagedViaLocalOwner(st Startup, slug, serviceID string, reservedPort int, wantWS string) (EngineState, *ApiError) {
	baseRef := filepath.Base(slug)
	if slug == "" || baseRef == "." || baseRef == ".." || baseRef == string(filepath.Separator) || slug != baseRef || serviceID == "" || serviceID == primaryEngineServiceKey {
		return EngineState{}, Err("invalid_input")
	}
	host, port, err := validateStartup(st)
	if err != nil {
		return EngineState{}, err
	}
	bindHost := pickStr(st.LANAccess, "0.0.0.0", host)
	portErr := portInUseError(port)
	var releaseOnce sync.Once
	releasePort, needClaim, tempReserved, launchDone := func() {}, reservedPort != port || port <= 0, port != reservedPort, make(chan struct{})
	s.localOwner.refreshIfChanged(s.ctx)
	s.mu.Lock()
	ws, earlySt, earlyErr := s.checkStartPreconditionsLocked(st, EngineOriginStandalone, slug, serviceID, wantWS)
	if ws != "" && earlyErr == nil {
		if owned, ok := s.localOwnerServiceLocked(serviceID); ok {
			earlySt = owned
			earlyErr = pick(owned.State == "orphaned", apiErrTR("engine_orphaned", "core.engine.err.handle_orphan_first"), Err("engine_candidate_mismatch"))
			ws = ""
		}
	}
	if ws == "" || s.startingServices[serviceID] != nil {
		s.mu.Unlock()
		return earlySt, cmp.Or(earlyErr, pick(ws != "", Err("engine_candidate_mismatch"), (*ApiError)(nil)))
	}
	if argPort, has, valid := explicitPortArg(st.Args); has && (!valid || argPort != port) {
		busy := valid && ((argPort != reservedPort && s.reservedPorts[argPort]) || s.activePortInUseLocked(argPort))
		s.mu.Unlock()
		return EngineState{}, pick(valid && (busy || checkBindPortAvailable(bindHost, argPort) != nil), portInUseError(argPort), Err("invalid_input"))
	}
	if (port != reservedPort && s.reservedPorts[port]) || s.activePortInUseLocked(port) || (needClaim && !claimProcessPort(port)) {
		s.mu.Unlock()
		return EngineState{}, portErr
	}
	if needClaim {
		releasePort = func() { releaseOnce.Do(func() { releaseProcessPort(port) }) }
	}
	if tempReserved {
		mapPut(&s.reservedPorts, port, true)
	}
	mapPut(&s.startingServices, serviceID, launchDone)
	s.postSetupWG.Add(1)
	s.mu.Unlock()
	defer func() {
		s.withLock(func() {
			if tempReserved {
				delete(s.reservedPorts, port)
			}
			if s.startingServices[serviceID] == launchDone {
				delete(s.startingServices, serviceID)
			}
		})
		close(launchDone)
		s.postSetupWG.Done()
	}()
	addr := net.JoinHostPort(bindHost, strconv.Itoa(port))
	if checkBindPortAvailable(bindHost, port) != nil {
		releasePort()
		return EngineState{}, portErr
	}
	logName := fmt.Sprintf("engine-%s-%d.log", sanitizeSlugPart(serviceID, 32), time.Now().UnixNano())
	logPath := filepath.Join(ws, "logs", logName)
	endpoint := "http://" + addr
	readyTimeout := s.effectiveEngineReadyTimeout(&engineEntry{
		family: st.Family,
		state:  EngineState{Model: st.ModelPath, ModelName: st.ModelName, Family: st.Family},
	})
	params := localnode.StartServiceParams{
		ServiceID:        serviceID,
		Family:           st.Family,
		Cmd:              st.Path,
		Args:             slices.Clone(st.Args),
		Env:              formatEnvPairs(st.Environment),
		WorkingDirectory: st.WorkingDirectory,
		LANAccess:        st.LANAccess,
		InitialState:     localnode.ServiceStateStarting,
		ReadyTimeoutMs:   readyTimeout.Milliseconds(),
		RequireMLXVLM:    engine.MLXArgsUseVLMServer(st.Args) || ownerUsesMLXVLMServer(engineOwner{Family: st.Family, Executable: st.Path, Model: st.ModelPath, ServedModel: st.ServedModel, ModelKind: st.ModelKind, Adapter: st.Adapter}),
		Retention:        pickStr(strings.TrimSpace(st.SweepID) != "", localnode.RetentionStopWithOwner, localnode.RetentionKeepOnExit),
		Endpoint:         endpoint,
		Model:            cmp.Or(st.ModelPath, st.ModelName),
		ServedModel:      st.ServedModel,
		ContextSize:      st.ContextSize,
		Engine:           cmp.Or(st.EngineName, st.Family),
		Port:             port,
		LogFile:          logPath,
		ExtraArgs:        slices.Clone(st.ExtraArgs),
		Origin:           EngineOriginStandalone,
	}
	rec, apiErr := s.StartLocalOwnedService(s.ctx, params)
	if apiErr != nil {
		releasePort()
		return EngineState{}, apiErr
	}
	state := EngineState{
		ServiceID: serviceID, SweepID: strings.TrimSpace(st.SweepID), State: rec.State, Local: st.Local, Origin: EngineOriginStandalone,
		Family: st.Family, Adapter: st.Adapter, Executable: filepath.Base(st.Path), EngineName: st.EngineName,
		Model: st.ModelPath, ModelName: st.ModelName, PresetName: st.PresetName, ModelKind: st.ModelKind,
		ServedModel: st.ServedModel, Port: port, RequestedPort: st.RequestedPort, LANAccess: st.LANAccess,
		EstimatedMemoryGB: st.EstimatedMemoryGB, ContextSize: st.ContextSize, GPULayers: cloneValPtr(st.GPULayers),
		Threads: cloneValPtr(st.Threads), ExtraArgs: slices.Clone(st.ExtraArgs), StrataTuning: cloneStrataTuneOverlay(st.StrataTuning),
		Command: preparation.DisplayCommand(append([]string{st.Path}, st.Args...)), StartedAt: cmp.Or(rec.CreatedAt, now()),
		WebUIDisabled: st.WebUIDisabled, Pid: rec.PID, StartTicks: rec.StartTicks, Endpoint: endpoint, LogPath: logPath, Candidate: slug,
	}
	s.localOwner.clearStaleExitReport(serviceID, rec.PID, rec.StartTicks)
	s.localOwner.setServiceMeta(state)
	s.invalidateGatewayEndpoints(endpoint)
	releasePort()
	if s.Bus != nil {
		s.pub("services.state", map[string]any{"services": s.ManagedServices()})
	}
	return state, nil
}
