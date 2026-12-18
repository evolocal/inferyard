package core

import (
	"cmp"
	"context"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"time"
)

const sweepRecentDeviceMaxAge = 10 * time.Second

type (
	sweepCallerKey struct{}
	sweepClaim     struct {
		id     string
		ctx    context.Context
		cancel context.CancelFunc
		done   chan struct{}
	}
	sweepPlanSource struct {
		platform string
		engines  []EngineAsset
		models   []ModelAsset
		budget   func(StandaloneStartRequest) ServiceMemoryBudget
	}
)

func withSweepCaller(ctx context.Context, sweepID string) context.Context {
	return context.WithValue(ctx, sweepCallerKey{}, sweepID)
}

func (s *Service) nodeSweepGuard(ctx context.Context, nodeID string) *ApiError {
	caller, _ := ctx.Value(sweepCallerKey{}).(string)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeSweep != "" && s.activeSweepNode == nodeID && caller != s.activeSweep {
		return Conflict("sweep_active")
	}
	return nil
}

func isLocalNode(nodeID string) bool { return nodeID == "" || nodeID == LocalNodeID }

func serviceLabel(st EngineState) string {
	if st.ServiceID != "" {
		return st.ServiceID
	}
	return ServiceIDFor(cmp.Or(st.ModelName, filepath.Base(st.Model)), cmp.Or(st.EngineName, st.Executable, st.Family, st.Candidate))
}

func (s *Service) sweepBusyServicesLocked() []string {
	var busy []string
	for id, e := range s.services {
		if e != nil && isActiveServiceState(e.state.State) {
			busy = append(busy, id)
		}
	}
	if s.engine != nil && isActiveServiceState(s.engine.state.State) {
		busy = append(busy, serviceLabel(s.engine.state))
	}
	for id := range s.preparingServices {
		busy = append(busy, id)
	}
	slices.Sort(busy)
	return slices.Compact(busy)
}

func hasUnconfirmedBusyServices(busy, confirmed []string) bool {
	return slices.ContainsFunc(busy, func(id string) bool { return !slices.Contains(confirmed, id) })
}

func sweepServicesRunningErr(busy []string) *ApiError {
	e := Conflict("sweep_services_running")
	e.Details["services"] = busy
	return e
}

func (s *Service) claimSweepOn(id, nodeID string, stopRunning bool, confirmedStop ...string) (*sweepClaim, *ApiError) {
	local := isLocalNode(nodeID)
	var remoteBusy []string
	var remoteRuns bool
	if !local {
		snap, apiErr := s.onlineNode(nodeID)
		if apiErr != nil {
			return nil, apiErr
		}
		remoteBusy, remoteRuns = remoteSweepBusy(snap)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closing:
		return nil, Err("service_closing")
	case s.activeSweep != "":
		return nil, Conflict("sweep_active")
	case local && s.runsActiveLocked(), remoteRuns:
		return nil, Err("run_active")
	case local && (s.orphan != nil || len(s.orphanedServices) > 0):
		return nil, Err("engine_orphaned")
	}
	busy := remoteBusy
	if local {
		busy = s.sweepBusyServicesLocked()
	}
	if len(busy) > 0 && (!stopRunning || hasUnconfirmedBusyServices(busy, confirmedStop)) {
		return nil, sweepServicesRunningErr(busy)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	c := &sweepClaim{id: id, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	s.activeSweep, s.activeSweepNode, s.sweepCancel, s.sweepDone, s.sweepUserCancelled = id, cmp.Or(nodeID, LocalNodeID), cancel, c.done, false
	return c, nil
}

func (s *Service) releaseSweep(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeSweep == id {
		s.activeSweep, s.activeSweepNode, s.sweepCancel, s.sweepUserCancelled = "", "", nil, false
	}
}

func (s *Service) abortClaim(c *sweepClaim) {
	s.releaseSweep(c.id)
	c.cancel()
	close(c.done)
}

func (c *sweepClaim) prepareContext(caller context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(c.ctx)
	unregister := context.AfterFunc(caller, cancel)
	return ctx, func() { unregister(); cancel() }
}

func (s *Service) clearNodeForSweepOn(ctx context.Context, nodeID, sweepID string, stopRunning bool, confirmedStop []string) *ApiError {
	_, err := s.clearNodeForSweepChangedOn(ctx, nodeID, sweepID, stopRunning, confirmedStop)
	return err
}

func (s *Service) clearNodeForSweepChangedOn(ctx context.Context, nodeID, sweepID string, stopRunning bool, confirmedStop []string) (bool, *ApiError) {
	stoppedAny := false
	if stopRunning {
		busy, apiErr := s.sweepNodeBusy(nodeID)
		if apiErr != nil {
			return false, apiErr
		}
		if hasUnconfirmedBusyServices(busy, confirmedStop) {
			return false, sweepServicesRunningErr(busy)
		}
		if len(busy) > 0 {
			if isLocalNode(nodeID) {
				apiErr = s.stopActiveServicesAndWait(ctx, sweepID)
			} else {
				apiErr = s.stopRemoteServicesForSweep(ctx, nodeID, sweepID)
			}
			if apiErr != nil {
				return false, apiErr
			}
			stoppedAny = true
		}
	}
	busy, apiErr := s.sweepNodeBusy(nodeID)
	if apiErr != nil {
		return false, apiErr
	}
	if len(busy) > 0 {
		return false, sweepServicesRunningErr(busy)
	}
	return stoppedAny, nil
}

func sweepEngineRunnable(family, platform string) bool {
	switch cmp.Or(family, "llama-cpp") {
	case "llama-cpp", "polystrata":
		return platform == "" || slices.Contains([]string{"darwin/arm64", "linux/amd64", "windows/amd64"}, platform)
	case "vllm":
		return platform == "" || slices.Contains([]string{"darwin/arm64", "linux/amd64"}, platform)
	}
	return platform == "" || platform == "darwin/arm64"
}

func excludeUnrunnable(items []SweepPlanItem, platform string, familyOf func(SweepPlanItem) string) {
	for i := range items {
		if items[i].Status == SweepItemPending && !sweepEngineRunnable(familyOf(items[i]), platform) {
			items[i].Status, items[i].Reason = SweepItemExcluded, SweepExcludePlatform
		}
	}
}

func remoteSweepBusy(snap NodeSnapshot) ([]string, bool) {
	var busy []string
	for _, svc := range snap.Services {
		if isActiveServiceState(svc.State) {
			busy = append(busy, serviceLabel(svc))
		}
	}
	runs := slices.ContainsFunc(snap.Jobs, func(j RemoteNodeJob) bool { return !terminal(j.Task.State) })
	slices.Sort(busy)
	return slices.Compact(busy), runs
}

func (s *Service) sweepNodeBusy(nodeID string) ([]string, *ApiError) {
	if isLocalNode(nodeID) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.sweepBusyServicesLocked(), nil
	}
	snap, apiErr := s.onlineNode(nodeID)
	if apiErr != nil {
		return nil, apiErr
	}
	busy, _ := remoteSweepBusy(snap)
	return busy, nil
}

func (s *Service) onlineNode(nodeID string) (NodeSnapshot, *ApiError) {
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		return NodeSnapshot{}, apiErr
	}
	if !snap.Online {
		return snap, Err("node_offline")
	}
	return snap, nil
}

func (src sweepPlanSource) engine(name string) (EngineAsset, bool) {
	i := slices.IndexFunc(src.engines, func(e EngineAsset) bool { return e.Name == name })
	if i < 0 || name == "" {
		return EngineAsset{}, false
	}
	return src.engines[i], true
}

func (src sweepPlanSource) model(name string) (ModelAsset, bool) {
	i := slices.IndexFunc(src.models, func(m ModelAsset) bool { return m.Name == name })
	if i < 0 || name == "" {
		return ModelAsset{}, false
	}
	return src.models[i], true
}

func (s *Service) sweepPlanSourceFor(nodeID string) (sweepPlanSource, *ApiError) {
	if isLocalNode(nodeID) {
		reg := s.registry()
		src := sweepPlanSource{platform: goruntime.GOOS + "/" + goruntime.GOARCH, budget: func(r StandaloneStartRequest) ServiceMemoryBudget {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.checkServiceMemoryBudgetWithArgsLocked(r.Model, r.Engine, r.ContextSize, r.GPULayers, r.ExtraArgs, reg)
		}}
		for _, e := range reg.engines {
			asset := e.publicEngine()
			asset.Family = s.resolveEngineFamilyFast(&e)
			src.engines = append(src.engines, asset)
		}
		for _, m := range reg.models {
			src.models = append(src.models, m.publicModel())
		}
		return src, nil
	}
	snap, apiErr := s.onlineNode(nodeID)
	if apiErr != nil {
		return sweepPlanSource{}, apiErr
	}
	reg, _, _ := projectNodeRegistry(snap)
	src := sweepPlanSource{platform: snap.Record.Platform, engines: reg.Engines, models: reg.Models}
	src.budget = func(r StandaloneStartRequest) ServiceMemoryBudget {
		return nodeSweepBudget(snap.DeviceSnapshot.Snapshot, snap.Services, src, r)
	}
	return src, nil
}

func nodeSweepBudget(device []byte, services []EngineState, src sweepPlanSource, r StandaloneStartRequest) ServiceMemoryBudget {
	m, okModel := src.model(r.Model)
	e, _ := src.engine(r.Engine)
	cpuOnly := isCPUOnlyGPULayers(r.GPULayers) || ComputeBackendClass(e.Backend) == "cpu"
	hw := parseHardwareMemoryBudget(device, cpuOnly)
	poolAvail := func(hw hardwareMemoryInfo) float64 {
		var freed float64
		for _, svc := range services {
			if (hw.Unified || hw.UsingHostPool) && isActiveServiceState(svc.State) && serviceUsesMemoryPool(hw, svc.GPULayers) {
				gb, _, _ := ServiceMemoryUsage(svc)
				freed += gb
			}
		}
		return effectiveAvailableMemoryGB(hw, freed, 0)
	}
	avail := poolAvail(hw)
	if hw.Known && !hw.Unified && !hw.UsingHostPool && r.GPULayers == nil && isLlamaFamily(e.Family) && !pinsGPULayers(r.ExtraArgs) {
		if host := parseHardwareMemoryBudget(device, true); host.Known {
			avail = roundMemoryGB(avail + poolAvail(host))
		}
	}
	out := ServiceMemoryBudget{TotalGB: hw.TotalGB, AvailableGB: avail, RemainingGB: roundMemoryGB(avail), Enough: true}
	if !okModel || !hw.Known {
		return out
	}
	size := m.EffectiveMemoryBytes()
	if size == nil || *size <= 0 {
		return out
	}
	_, _, est, ok := EstimateModelWeightsAndKVGBWithArch(*size, r.ContextSize, ExtraArgsKVFactor(cmp.Or(e.Family, "llama-cpp"), r.ExtraArgs), m.KVArch())
	out.EstimatedGB, out.Known, out.Enough = est, ok, !ok || est <= avail+1e-6
	return out
}

func buildSweepHardware(hw []byte, capturedAt, osName, arch string, engineNames []string, versions map[string]string) SweepHardware {
	out := SweepHardware{Hardware: hw, CapturedAt: capturedAt, OS: osName, Arch: arch}
	if len(engineNames) == 1 {
		out.EngineVersion = versions[engineNames[0]]
	} else {
		out.EngineVersions = versions
	}
	return out
}

func collectSweepEngineVersions(engineNames []string, lookup func(string) (string, bool)) (map[string]string, bool) {
	if len(engineNames) == 0 {
		return nil, false
	}
	versions := make(map[string]string, len(engineNames))
	for _, name := range engineNames {
		v, ok := lookup(name)
		if !ok {
			return nil, false
		}
		versions[name] = v
	}
	return versions, true
}

func sweepLocalEngineVersions(reg registryData, engineNames []string) (map[string]string, bool) {
	return collectSweepEngineVersions(engineNames, func(name string) (string, bool) {
		e, ok := findRegistryEntry(reg.engines, name)
		return e.engine.Version, ok
	})
}

func sweepRemoteEngineVersions(snap NodeSnapshot, engineNames []string) (map[string]string, bool) {
	reg, _, _ := projectNodeRegistry(snap)
	return collectSweepEngineVersions(engineNames, func(name string) (string, bool) {
		i := slices.IndexFunc(reg.Engines, func(e EngineAsset) bool { return e.Name == name })
		if i < 0 {
			return "", false
		}
		return reg.Engines[i].Version, true
	})
}

func recentDeviceSweepHardware(dev DeviceResponse, osName, arch string, engineNames []string, versions map[string]string) (SweepHardware, bool) {
	if dev.Refreshing || dev.LastError != nil || dev.CapturedAt == nil {
		return SweepHardware{}, false
	}
	if at, err := time.Parse(time.RFC3339Nano, *dev.CapturedAt); err != nil || time.Since(at) > sweepRecentDeviceMaxAge {
		return SweepHardware{}, false
	}
	hw := extractHardware(dev.Snapshot)
	if hw == nil {
		return SweepHardware{}, false
	}
	return buildSweepHardware(hw, *dev.CapturedAt, osName, arch, engineNames, versions), true
}

func (s *Service) captureSweepHardwareRecentOn(ctx context.Context, nodeID string, engineNames []string) (SweepHardware, bool, *ApiError) {
	if ctx.Err() != nil {
		return SweepHardware{}, false, sweepContextError(ctx)
	}
	if isLocalNode(nodeID) {
		versions, ok := sweepLocalEngineVersions(s.registry(), engineNames)
		if !ok {
			return SweepHardware{}, false, Err("not_found")
		}
		s.mu.Lock()
		noBusy := len(s.sweepBusyServicesLocked()) == 0
		s.mu.Unlock()
		if noBusy {
			if out, ok := recentDeviceSweepHardware(s.Device(), goruntime.GOOS, goruntime.GOARCH, engineNames, versions); ok {
				return out, false, nil
			}
		}
	} else if snap, apiErr := s.onlineNode(nodeID); apiErr == nil {
		if busy, _ := remoteSweepBusy(snap); len(busy) == 0 {
			if versions, ok := sweepRemoteEngineVersions(snap, engineNames); ok {
				osName, arch, _ := strings.Cut(snap.Record.Platform, "/")
				if out, ok := recentDeviceSweepHardware(snap.DeviceSnapshot, osName, arch, engineNames, versions); ok {
					return out, false, nil
				}
			}
		}
	}
	hw, apiErr := s.captureSweepHardwareOn(ctx, nodeID, engineNames, time.Now())
	return hw, true, apiErr
}

func (s *Service) captureSweepHardwareOn(ctx context.Context, nodeID string, engineNames []string, after time.Time) (SweepHardware, *ApiError) {
	if isLocalNode(nodeID) {
		return s.captureSweepHardware(ctx, engineNames, after)
	}
	if ctx.Err() != nil {
		return SweepHardware{}, sweepContextError(ctx)
	}
	wake, unsub := s.subscribeBusWake()
	defer unsub()
	device, apiErr := s.RefreshNodeDevice(ctx, nodeID)
	if isRefreshInProgress(apiErr) {
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for isRefreshInProgress(apiErr) {
			select {
			case <-ctx.Done():
				return SweepHardware{}, sweepContextError(ctx)
			case <-wake:
			case <-ticker.C:
			}
			device, apiErr = s.RefreshNodeDevice(ctx, nodeID)
		}
	}
	if apiErr != nil {
		return SweepHardware{}, apiErr
	}
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		return SweepHardware{}, apiErr
	}
	hw := extractHardware(device.Snapshot)
	if hw == nil || device.CapturedAt == nil {
		return SweepHardware{}, Err("device_check_unavailable")
	}
	if at, err := time.Parse(time.RFC3339Nano, *device.CapturedAt); err != nil || at.Before(after.Add(-time.Second)) {
		return SweepHardware{}, Err("device_check_unavailable")
	}
	versions, ok := sweepRemoteEngineVersions(snap, engineNames)
	if !ok {
		return SweepHardware{}, Err("not_found")
	}
	osName, arch, _ := strings.Cut(snap.Record.Platform, "/")
	return buildSweepHardware(hw, *device.CapturedAt, osName, arch, engineNames, versions), nil
}

func pinsGPULayers(args []string) bool {
	spans := collectRunParamSpans(args, []runParamSpec{gpuLayerSpec})[gpuLayerSpec.key]
	for i := len(spans) - 1; i >= 0; i-- {
		if spans[i].valid {
			return !strings.EqualFold(spans[i].val, "auto")
		}
	}
	return false
}
