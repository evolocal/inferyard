package core

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/engine"
	"inferyard/internal/localnode"
	"inferyard/internal/preparation"
	"inferyard/internal/supervisor"
)

func cleanNonEmptyPath(raw string) string {
	if c := filepath.Clean(strings.TrimSpace(raw)); strings.TrimSpace(raw) != "" && c != "." {
		return c
	}
	return ""
}

func (b *localOwnerBridge) clearServiceMeta(serviceID string) {
	if b != nil && strings.TrimSpace(serviceID) != "" {
		b.cacheMu.Lock()
		delete(b.metaByID, serviceID)
		b.cacheMu.Unlock()
	}
}

func (s *Service) startPrimaryViaLocalOwnerLocked(st Startup, origin, ref string) (EngineState, func(), *ApiError) {
	origin, baseRef := normalizeEngineOrigin(origin), filepath.Base(ref)
	if ref == "" || baseRef == "." || baseRef == ".." || baseRef == string(filepath.Separator) || (origin == EngineOriginStandalone && ref != baseRef) {
		return EngineState{}, nil, Err("invalid_input")
	}
	if err := withMu(&s.mu, func() *ApiError { return s.checkStartGuardsLocked("", "", true) }); err != nil {
		return EngineState{}, nil, err
	}
	host, port, err := validateStartup(st)
	if err != nil {
		return EngineState{}, nil, err
	}
	if workspaceRoot(s.userSettings()) == nil {
		return EngineState{}, nil, Conflict("settings_incomplete")
	}
	s.detectEngineOwner()
	_ = s.localOwner.refreshIfChanged(s.ctx)
	portErr := apiErrTR("engine_port_in_use", "core.engine.err.port_in_use")
	var releaseOnce sync.Once
	releasePort, launchDone := func() {}, make(chan struct{})
	s.mu.Lock()
	ws, earlySt, earlyErr := s.checkStartPreconditionsLocked(st, origin, ref, "", "")
	if ws != "" && earlyErr == nil {
		if owned, ok := s.localOwnerServiceLocked(primaryEngineServiceKey); ok {
			earlySt = owned
			if owned.State == "orphaned" {
				earlyErr = apiErrTR("engine_orphaned", "core.engine.err.handle_orphan_first")
			} else if owned.Candidate != ref || normalizeEngineOrigin(owned.Origin) != origin {
				earlyErr = Err("engine_candidate_mismatch")
			}
			ws = ""
		}
	}
	if ws == "" || s.startingServices[primaryEngineServiceKey] != nil {
		s.mu.Unlock()
		return earlySt, nil, cmp.Or(earlyErr, pick(ws != "", Err("engine_candidate_mismatch"), (*ApiError)(nil)))
	}
	if s.reservedPorts[port] || s.activePortInUseLocked(port) || !claimProcessPort(port) {
		s.mu.Unlock()
		return EngineState{}, nil, portErr
	}
	releasePort = func() { releaseOnce.Do(func() { releaseProcessPort(port) }) }
	mapPut(&s.reservedPorts, port, true)
	mapPut(&s.startingServices, primaryEngineServiceKey, launchDone)
	s.postSetupWG.Add(1)
	s.mu.Unlock()
	defer func() {
		s.withLock(func() {
			delete(s.reservedPorts, port)
			if s.startingServices[primaryEngineServiceKey] == launchDone {
				delete(s.startingServices, primaryEngineServiceKey)
			}
		})
		close(launchDone)
		s.postSetupWG.Done()
	}()
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	if ln, lErr := net.Listen("tcp", addr); lErr != nil {
		releasePort()
		return EngineState{}, nil, portErr
	} else {
		_ = ln.Close()
	}
	logName := fmt.Sprintf("engine-%d.log", time.Now().UnixNano())
	logPath := filepath.Join(ws, "logs", logName)
	endpoint := "http://" + addr
	readyTimeout := s.effectiveEngineReadyTimeout(&engineEntry{
		family: st.Family,
		state:  EngineState{Model: st.ModelPath, ModelName: st.ModelName, Family: st.Family},
	})
	params := localnode.StartServiceParams{
		ServiceID:        primaryEngineServiceKey,
		Family:           st.Family,
		Cmd:              st.Path,
		Args:             slices.Clone(st.Args),
		Env:              formatEnvPairs(st.Environment),
		WorkingDirectory: st.WorkingDirectory,
		LANAccess:        st.LANAccess,
		InitialState:     localnode.ServiceStateStarting,
		ReadyTimeoutMs:   readyTimeout.Milliseconds(),
		RequireMLXVLM:    engine.MLXArgsUseVLMServer(st.Args) || ownerUsesMLXVLMServer(engineOwner{Family: st.Family, Executable: st.Path, Model: st.ModelPath, ServedModel: st.ServedModel, ModelKind: st.ModelKind, Adapter: st.Adapter}),
		Retention:        localnode.RetentionStopWithOwner,
		Endpoint:         endpoint,
		Model:            cmp.Or(st.ModelPath, st.ModelName),
		ServedModel:      st.ServedModel,
		ContextSize:      st.ContextSize,
		Engine:           cmp.Or(st.EngineName, st.Family),
		Port:             port,
		LogFile:          logPath,
		ExtraArgs:        slices.Clone(st.ExtraArgs),
		Origin:           origin,
	}
	rec, apiErr := s.StartLocalOwnedService(s.ctx, params)
	if apiErr != nil {
		releasePort()
		return EngineState{}, nil, apiErr
	}
	state := EngineState{
		ServiceID: primaryEngineServiceKey, State: rec.State, Local: st.Local, Origin: origin,
		Family: st.Family, Adapter: st.Adapter, Executable: filepath.Base(st.Path), EngineName: st.EngineName,
		Model: st.ModelPath, ModelName: st.ModelName, PresetName: st.PresetName, ModelKind: st.ModelKind,
		ServedModel: st.ServedModel, Port: port, RequestedPort: st.RequestedPort, LANAccess: st.LANAccess,
		EstimatedMemoryGB: st.EstimatedMemoryGB, ContextSize: st.ContextSize, GPULayers: cloneValPtr(st.GPULayers),
		Threads: cloneValPtr(st.Threads), ExtraArgs: slices.Clone(st.ExtraArgs), StrataTuning: cloneStrataTuneOverlay(st.StrataTuning),
		Command: preparation.DisplayCommand(append([]string{st.Path}, st.Args...)), StartedAt: cmp.Or(rec.CreatedAt, now()),
		WebUIDisabled: st.WebUIDisabled, Pid: rec.PID, StartTicks: rec.StartTicks, Endpoint: endpoint, LogPath: logPath, Candidate: ref,
	}
	s.localOwner.clearStaleExitReport(primaryEngineServiceKey, rec.PID, rec.StartTicks)
	s.localOwner.setServiceMeta(state)
	pubState := state
	if cur, ok := s.localOwnerPrimaryStateLocked(); ok && cur.Pid == state.Pid && cur.StartTicks == state.StartTicks && cur.State != state.State {
		pubState = cur
		stored := clone(pubState)
		stored.ServiceID = primaryEngineServiceKey
		stored.RuntimeMemoryGB = nil
		s.localOwner.setServiceMeta(stored)
	}
	s.withLock(func() {
		if p := s.primaryEngineLocked(); p != nil && !isActiveServiceState(p.state.State) {
			s.setPrimaryEngineLocked(nil)
		}
	})
	s.invalidateGatewayEndpoints(endpoint)
	releasePort()
	s.pub("engine.state", map[string]any{"engine": clone(pubState)})
	return pubState, nil, nil
}

func (s *Service) localOwnerPrimaryStateLocked() (EngineState, bool) {
	if s == nil || s.localOwner == nil {
		return EngineState{}, false
	}
	recs, meta := s.localOwner.snapshotCached()
	for _, r := range recs {
		if r.ServiceID != primaryEngineServiceKey {
			continue
		}
		m, hasMeta := meta[primaryEngineServiceKey]
		if isLocalOwnedVisibleState(r.State) {
			return localOwnedRecordToEngineState(r, EngineState{}, false, m, hasMeta && m.State != "stopped"), true
		}
		if r.State == localnode.ServiceStateExited && hasMeta && m.State != "stopped" && (r.PID <= 0 || m.Pid <= 0 || (m.Pid == r.PID && m.StartTicks == r.StartTicks)) {
			st := localOwnedRecordToEngineState(r, EngineState{}, false, m, true)
			st.State = "failed"
			st.Error = s.classifyLocalOwnerFailure(r, m)
			return st, true
		}
		return EngineState{}, false
	}
	return EngineState{}, false
}

func (s *Service) localOwnerPrimaryActiveLocked() bool {
	if s == nil || s.localOwner == nil {
		return false
	}
	recs, _ := s.localOwner.snapshotCached()
	for _, r := range recs {
		if r.ServiceID == primaryEngineServiceKey {
			return r.State == localnode.ServiceStateRunning || r.State == localnode.ServiceStateStarting
		}
	}
	return false
}

func (s *Service) stopPrimaryViaLocalOwner(ctx context.Context, forHandoff bool) *ApiError {
	if s == nil || s.localOwner == nil {
		return nil
	}
	ctx = cmp.Or[context.Context](ctx, s.ctx, context.Background())
	for {
		waitCh := withMu(&s.mu, func() <-chan struct{} { return s.startingServices[primaryEngineServiceKey] })
		if waitCh == nil {
			break
		}
		select {
		case <-waitCh:
		case <-ctx.Done():
			return stopContextError(ctx)
		}
	}
	if err := s.localOwner.refreshIfChanged(ctx); err != nil {
		return err
	}
	recs, _ := s.localOwner.snapshotCached()
	var rec localnode.ServiceRecord
	found := false
	for _, r := range recs {
		if r.ServiceID == primaryEngineServiceKey {
			rec, found = r, true
			break
		}
	}
	if !found {
		s.localOwner.clearServiceMeta(primaryEngineServiceKey)
		return nil
	}
	if rec.State == localnode.ServiceStateIdentityUnverified {
		return Err("engine_orphaned")
	}
	if rec.State != localnode.ServiceStateRunning && rec.State != localnode.ServiceStateStarting {
		s.localOwner.clearServiceMeta(primaryEngineServiceKey)
		return nil
	}
	if forHandoff {
		if err := withMu(&s.mu, func() *ApiError {
			if err := s.sweepBlocksLocked(""); err != nil {
				return err
			}
			return pick(slices.ContainsFunc(s.runs, func(r *runEntry) bool { return r.commandActive }), Err("run_active"), (*ApiError)(nil))
		}); err != nil {
			return err
		}
	}
	_, apiErr := s.stopLocalOwnedServiceInternal(ctx, primaryEngineServiceKey, !forHandoff, "")
	if apiErr != nil && apiErr.Code != "not_found" {
		return apiErr
	}
	s.localOwner.clearServiceMeta(primaryEngineServiceKey)
	s.pub("engine.state", map[string]any{"engine": EngineState{State: "stopped"}})
	return nil
}

func (s *Service) stopManagedViaLocalOwnerForSweep(ctx context.Context, serviceID, sweepID string) *ApiError {
	if s == nil || s.localOwner == nil {
		return nil
	}
	id := strings.TrimSpace(serviceID)
	if id == "" {
		return nil
	}
	ctx = cmp.Or[context.Context](ctx, s.ctx, context.Background())
	_, exists, checkErr := s.localOwnerCheckService(ctx, id)
	if checkErr != nil {
		return checkErr
	}
	if !exists {
		return nil
	}
	_, apiErr := s.stopLocalOwnedServiceInternal(ctx, id, true, sweepID)
	if apiErr != nil && apiErr.Code == "not_found" {
		return nil
	}
	return apiErr
}

func (s *Service) localOwnerOrphanPrimaryOp(stop bool) (EngineState, *ApiError) {
	if s == nil || s.localOwner == nil {
		return EngineState{}, Err("not_found")
	}
	owned, exists, checkErr := s.localOwnerCheckService(s.ctx, primaryEngineServiceKey)
	if checkErr != nil {
		return EngineState{}, checkErr
	}
	if !exists || owned.State != "orphaned" {
		return EngineState{}, Err("not_found")
	}
	var st EngineState
	var apiErr *ApiError
	if stop {
		st, apiErr = s.stopManagedViaLocalOwner(s.ctx, primaryEngineServiceKey)
	} else {
		st, apiErr = s.discardManagedViaLocalOwner(s.ctx, primaryEngineServiceKey)
	}
	if apiErr != nil {
		return EngineState{}, apiErr
	}
	s.localOwner.clearServiceMeta(primaryEngineServiceKey)
	if st.State == "" {
		st.State = "stopped"
	}
	s.pub("engine.state", map[string]any{"engine": clone(st)})
	return st, nil
}

func (s *Service) localOwnerRecordByID(ctx context.Context, serviceID string) (localnode.ServiceRecord, EngineState, bool, *ApiError) {
	if s == nil || s.localOwner == nil {
		return localnode.ServiceRecord{}, EngineState{}, false, nil
	}
	id := strings.TrimSpace(serviceID)
	if id == "" {
		return localnode.ServiceRecord{}, EngineState{}, false, nil
	}
	if err := s.localOwner.refreshIfChanged(cmp.Or[context.Context](ctx, s.ctx, context.Background())); err != nil {
		return localnode.ServiceRecord{}, EngineState{}, false, err
	}
	recs, meta := s.localOwner.snapshotCached()
	for _, r := range recs {
		if r.ServiceID == id {
			m := meta[id]
			if m.State == primaryObservedRunningState {
				m.State = "running"
			}
			return r, m, true, nil
		}
	}
	return localnode.ServiceRecord{}, EngineState{}, false, nil
}

func (s *Service) classifyLocalOwnerFailure(rec localnode.ServiceRecord, meta EngineState) *ApiError {
	logPath := strings.TrimSpace(cmp.Or(rec.LogFile, meta.LogPath))
	if logPath != "" && !filepath.IsAbs(logPath) && s != nil {
		if resolved, err := s.ResolveEngineLogPath(logPath); err == nil {
			logPath = resolved
		}
	}
	exitCode := 0
	if rec.ExitCode != nil {
		exitCode = *rec.ExitCode
	}
	reason := strings.TrimSpace(rec.ExitReason)
	lowReason := strings.ToLower(reason)
	var signal, preloadDetail string
	var timedOut bool
	switch {
	case strings.HasPrefix(lowReason, "signal:"):
		signal = strings.TrimSpace(reason[len("signal:"):])
	case strings.HasPrefix(lowReason, "readiness_timeout"):
		timedOut = true
	case reason != "" && rec.ExitCode == nil:
		preloadDetail = strings.TrimSpace(strings.TrimPrefix(reason, supervisor.PreloadFailureReasonPrefix))
		if preloadDetail == "" {
			preloadDetail = reason
		}
	}
	wasHealthy := meta.State == "running" || meta.State == primaryObservedRunningState || (meta.State == "failed" && meta.Error != nil && meta.Error.Code == "engine_exited")
	apiErr := classifyEngineMonitorFailure(exitCode, signal, logPath, preloadDetail, timedOut, wasHealthy)
	if apiErr != nil && reason != "" && apiErr.Code == "engine_exited" && detectServiceExitHintFromInput(rec.ExitCode, signal, []string{reason}, false, isHostLowAvailableMemory()) == ExitHintOOM {
		return classifyEngineMonitorFailure(137, signal, logPath, "", false, wasHealthy)
	}
	if !wasHealthy && apiErr != nil && apiErr.Code == "engine_exited" {
		apiErr.Code = "engine_start_failed"
	}
	return apiErr
}

func (s *Service) localOwnerBusyServicesLocked(sweepID string) []string {
	if s == nil || s.localOwner == nil {
		return nil
	}
	recs, meta := s.localOwner.snapshotCached()
	var busy []string
	for _, r := range recs {
		if r.State != localnode.ServiceStateRunning && r.State != localnode.ServiceStateStarting {
			continue
		}
		m := meta[r.ServiceID]
		if sweepID != "" && m.SweepID == sweepID {
			continue
		}
		busy = append(busy, r.ServiceID)
	}
	return busy
}

func (s *Service) localOwnerReclaimableIDsLocked(hw catalog.MemoryPool, excludeID string) []string {
	if s == nil || s.localOwner == nil {
		return nil
	}
	recs, meta := s.localOwner.snapshotCached()
	var ids []string
	for _, r := range recs {
		if (r.State != localnode.ServiceStateRunning && r.State != localnode.ServiceStateStarting) ||
			r.ServiceID == "" || r.ServiceID == primaryEngineServiceKey ||
			localOwnedRecordOrigin(r.Origin) != EngineOriginStandalone ||
			isActivelyCLILeased(r) ||
			(excludeID != "" && r.ServiceID == excludeID) {
			continue
		}
		if hw.Known && !serviceUsesMemoryPool(hw, meta[r.ServiceID].GPULayers) {
			continue
		}
		ids = append(ids, r.ServiceID)
	}
	return ids
}

func (s *Service) localOwnerEngineActiveLocked(engineName, enginePath string) bool {
	if s == nil || s.localOwner == nil {
		return false
	}
	name, wantPath := strings.TrimSpace(engineName), cleanNonEmptyPath(enginePath)
	if name == "" && wantPath == "" {
		return false
	}
	wantCanon := pickStr(filepath.IsAbs(wantPath), cleanOrCanonical(wantPath), "")
	pathMatch := func(raw string) bool {
		c := cleanNonEmptyPath(raw)
		if c == "" || wantPath == "" {
			return false
		}
		if c == wantPath {
			return true
		}
		return wantCanon != "" && filepath.IsAbs(c) && cleanOrCanonical(c) == wantCanon
	}
	recs, meta := s.localOwner.snapshotCached()
	for _, r := range recs {
		if !isLocalOwnedVisibleState(r.State) {
			continue
		}
		m := meta[r.ServiceID]
		if (name != "" && (strings.TrimSpace(r.Engine) == name || strings.TrimSpace(m.EngineName) == name)) ||
			pathMatch(r.Cmd) || pathMatch(m.Executable) {
			return true
		}
	}
	return false
}

func (s *Service) localOwnerEngineDirInUseLocked(dir string) bool {
	if s == nil || s.localOwner == nil {
		return false
	}
	base := cleanNonEmptyPath(dir)
	if base == "" {
		return false
	}
	canonBase := cleanOrCanonical(base)
	inDir := func(raw string) bool {
		t := cleanNonEmptyPath(raw)
		if t == "" || !filepath.IsAbs(t) {
			return false
		}
		ct := cleanOrCanonical(t)
		return pathWithinRel(base, t) || pathWithinRel(canonBase, ct) || touchesSameOrWithin(canonBase, t) || touchesSameOrWithin(canonBase, ct)
	}
	recs, meta := s.localOwner.snapshotCached()
	for _, r := range recs {
		if !isLocalOwnedVisibleState(r.State) {
			continue
		}
		if inDir(r.Cmd) || inDir(meta[r.ServiceID].Executable) {
			return true
		}
	}
	return false
}
