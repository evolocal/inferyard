package pages

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const serviceUsageDefaultAPIKey = "not-needed"

type (
	serviceStateSnapshot struct {
		seq     uint64
		presets []core.ServicePreset
		notices []core.ServiceExitNotice
		managed []core.EngineState
		summary core.ServiceMemoryBudget
		engine  core.EngineState
		gateway core.GatewayStatus
	}
	magpieConnectState struct {
		detecting, dialogOpen, openFailed bool
		seq                               uint64
		lastStatus                        core.MagpieStatus
	}
	serviceUsageDrawerState struct {
		open, external, testing     bool
		baseURL, model, engine, tab string
		testResult                  *core.ServiceTestResult
		testSeq                     uint64
		testProbeFn                 func(ctx context.Context, baseURL, model string) core.ServiceTestResult
	}
	extConnCheckDialogState struct {
		open, autoStart, hasBudget                 bool
		serviceID, modelName, engineName, endpoint string
		servicePID, contextSize                    int64
		gpuLayers                                  *int
		probe                                      core.ExternalConnProbe
		memoryBudget                               core.ServiceMemoryBudget
	}
	quitServiceDialogState struct {
		open, quitApp, appQuitting, bypassClose bool
		closeWindow, quitAppFn                  func()
	}
)

func asApiErr(err error) *core.ApiError {
	var e *core.ApiError
	errors.As(err, &e)
	return e
}
func runAsyncUI[T any](s *viewState, ctx context.Context, work func(context.Context) T, onUI func(T)) {
	c := cmp.Or(ctx, context.Background())
	go func() {
		if res := work(c); c.Err() == nil {
			s.runOnUI(func() { onUI(res) })
		}
	}()
}

// --- State Snapshot, Filtering, Identity & Actions ---

func (s *viewState) captureServiceStateSnapshot() serviceStateSnapshot {
	s.snapshotMu.Lock()
	defer s.snapshotMu.Unlock()
	return serviceStateSnapshot{atomic.AddUint64(&s.snapshotSeq, 1), s.service.RecentServices(), s.service.ExitedServiceNotices(), s.service.ManagedServices(), s.service.CurrentServiceMemorySummary(), s.service.Engine(), s.service.GatewayStatus()}
}
func (s *viewState) applyServiceStateSnapshot(snap serviceStateSnapshot) {
	if snap.seq <= s.appliedSnapshotSeq {
		return
	}
	prev := s.managedServices
	s.appliedSnapshotSeq, s.recentServices, s.managedServices, s.memorySummary, s.engineState, s.gatewayStatus = snap.seq, snap.presets, snap.managed, snap.summary, snap.engine, snap.gateway
	s.syncExitedNotices(snap.notices)
	s.pruneStoppedManagedDiscovery(prev, snap.managed)
}
func (s *viewState) bumpServiceSnapshotSeq() {
	s.appliedSnapshotSeq = atomic.AddUint64(&s.snapshotSeq, 1)
}
func (s *viewState) effectiveManagedServices() []core.EngineState {
	return s.activeRuntimeSlice().Services
}
func (s *viewState) activeManagedServices() []core.EngineState {
	return filterSlice(s.effectiveManagedServices(), func(st core.EngineState) bool { return engineLocked(st.State) })
}
func (s *viewState) activeStandaloneServices() []core.EngineState {
	return filterStandaloneServices(s.effectiveManagedServices())
}
func (s *viewState) localStandaloneServices() []core.EngineState {
	return filterStandaloneServices(core.LocalRuntimeServices(s.managedServices, s.engineState))
}
func filterStandaloneServices(all []core.EngineState) []core.EngineState {
	return filterSlice(all, func(st core.EngineState) bool {
		return st.Origin == core.EngineOriginStandalone && (st.State == "running" || st.State == "starting")
	})
}
func engineLocked(state string) bool {
	return state == "starting" || state == "running" || state == "stopping"
}
func loopbackEndpoint(raw string) string {
	return pick(isLoopbackURL(raw), raw, l10n.TR("engine.endpoint.non_local"))
}
func isLoopbackURL(raw string) bool { _, loop, _ := parseServiceHTTPURL(raw, true); return loop }
func serviceWebUIInfo(st core.EngineState) (string, bool, string) {
	u, ok := serviceLocalURL(st)
	return webUIInfoForURL(st, u, ok)
}
func (s *viewState) filterActiveExitNotices(notices []core.ServiceExitNotice) []core.ServiceExitNotice {
	return filterSlice(notices, func(n core.ServiceExitNotice) bool {
		return !n.Dismissed && !s.dismissingAllNotices && (n.ID == "" || !s.dismissingNoticeIDs[n.ID])
	})
}
func (s *viewState) effectiveExitedNotices() []core.ServiceExitNotice {
	return s.filterActiveExitNotices(s.activeRuntimeSlice().ExitNotices)
}
func (s *viewState) startMagpieConnect() { s.probeMagpieStatus(true) }
func (s *viewState) copyUsageText(text string) {
	s.copyToClipboardKeys(text, "services.usage.toast.copied", "services.usage.toast.copy_failed")
}
func (s *viewState) startFromPresetWithRestart(p core.ServicePreset, id string) {
	s.launchOrRestartService(s.startRequestFromPreset(p), id)
}
func (s *viewState) upsertRecentServiceLocal(p core.ServicePreset) {
	s.recentServices = upsertServicePresetSlice(s.recentServices, p)
}
func (s *viewState) serviceStopEnabled(st core.EngineState, runActive bool) bool {
	return s.activeRuntimeSlice().Online && !runActive && !s.busy && !s.newTaskPending && (st.State == "starting" || st.State == "running")
}
func (s *viewState) stopEnabled(active, runActive bool) bool {
	return active && !runActive && !s.busy && !s.newTaskPending && (s.engineState.State == "starting" || s.engineState.State == "running")
}
func isCurrentGatewayTarget(st core.GatewayStatus, k string) bool {
	return k != "" && st.CurrentTarget != nil && st.CurrentTarget.TargetKey == k
}
func gatewayHasRoute(st core.GatewayStatus, k string) bool {
	return k != "" && slices.ContainsFunc(st.Routes, func(r core.GatewayRoute) bool { return r.TargetKey == k })
}
func normalizeOpenAIBaseURL(ep string) string {
	t := strings.TrimRight(strings.TrimSpace(ep), "/")
	return pick(t == "" || strings.HasSuffix(t, "/v1"), t, t+"/v1")
}
func formatTimestampShort(raw string) string {
	t := strings.TrimSpace(raw)
	return pick(len(t) >= 19 && strings.Contains(t, "T"), strings.ReplaceAll(t[:min(19, len(t))], "T", " "), t)
}
func cloneIntPtrUI(v *int) *int {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}
func (s *viewState) syncExitedNotices(notices []core.ServiceExitNotice) {
	s.exitedNotices, s.exitedNotice = s.filterActiveExitNotices(notices), nil
	if len(s.exitedNotices) > 0 {
		cp := s.exitedNotices[0]
		s.exitedNotice = &cp
	}
}
func (s *viewState) appendExitedNotice(n core.ServiceExitNotice) {
	if !n.Dismissed {
		s.syncExitedNotices(append([]core.ServiceExitNotice{n}, slices.DeleteFunc(slices.Clone(s.exitedNotices), func(e core.ServiceExitNotice) bool { return (e.ID != "" && e.ID == n.ID) || e.Dismissed })...))
	}
}
func (s *viewState) removeExitedNotice(id string) {
	s.syncExitedNotices(pick(id == "", ([]core.ServiceExitNotice)(nil), slices.DeleteFunc(slices.Clone(s.exitedNotices), func(n core.ServiceExitNotice) bool { return n.ID == id })))
}
func (s *viewState) applyServicesStateEvent(services []core.EngineState, eventID uint64) {
	prev := s.managedServices
	s.managedServices = services
	s.pruneStoppedManagedDiscovery(prev, services)
	if len(services) > 0 {
		s.engineState = services[0]
	} else if s.service != nil {
		s.engineState = s.service.Engine()
	}
	s.runtimeRead.guard.PatchLocalServices(services, s.engineState, eventID)
	if s.service != nil {
		s.memorySummary = s.service.CurrentServiceMemorySummary()
	}
}
func (s *viewState) pruneStoppedManagedDiscovery(prev, next []core.EngineState) {
	if len(s.discovery.Services) == 0 || len(prev) == 0 {
		return
	}
	collect := func(list []core.EngineState) (map[int64]bool, map[string]bool) {
		pids, urls := map[int64]bool{}, map[string]bool{}
		for _, st := range list {
			if st.State == "running" {
				pids[st.Pid] = st.Pid > 0
				urls[strings.TrimSpace(st.Endpoint)] = true
				if u, ok := serviceLocalURL(st); ok {
					urls[u] = true
				}
			}
		}
		delete(urls, "")
		return pids, urls
	}
	prevP, prevU := collect(prev)
	nextP, nextU := collect(next)
	s.discovery.Services = filterMap(s.discovery.Services, func(d inferyard.DiscoveredService) (inferyard.DiscoveredService, bool) {
		if d.PID > 0 && prevP[d.PID] && !nextP[d.PID] {
			return d, false
		}
		d.Endpoints = filterSlice(d.Endpoints, func(ep inferyard.DiscoveredEndpoint) bool {
			return !(prevU[strings.TrimSpace(ep.URL)] && !nextU[strings.TrimSpace(ep.URL)])
		})
		return d, len(d.Endpoints) > 0
	})
}
func serviceKey(st core.EngineState) string {
	if id := strings.TrimSpace(st.ServiceID); id != "" {
		return id
	}
	if m, e := cmp.Or(strings.TrimSpace(st.ModelName), displayName(st.Model)), cmp.Or(strings.TrimSpace(st.EngineName), st.Family); m != "" || e != "" {
		return core.ServiceIDFor(m, e)
	}
	return "default-service"
}
func (s *viewState) serviceModelTitle(st core.EngineState) string {
	return cmp.Or(strings.TrimSpace(st.ModelName), displayName(st.Model), displayName(s.startup.ModelPath), displayName(st.Candidate), tr("engine.card.title"))
}
func serviceEngineTitle(st core.EngineState) string {
	return cmp.Or(strings.TrimSpace(st.EngineName), engineFamilyTitle(st.Family, st.Adapter), displayName(st.Executable))
}
func parseServiceHTTPURL(raw string, strict bool) (*url.URL, bool, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || (strict && (u.RawQuery != "" || u.Fragment != "")) {
		return nil, false, false
	}
	ip := net.ParseIP(u.Hostname())
	return u, u.Hostname() == "localhost" || ip.IsLoopback(), ip != nil && ip.IsUnspecified()
}
func serviceLocalURL(st core.EngineState) (string, bool) {
	raw := strings.TrimSpace(st.Endpoint)
	if raw == "" {
		return pick(st.Port > 0, "http://127.0.0.1:"+strconv.Itoa(st.Port), ""), st.Port > 0
	}
	if isLoopbackURL(raw) {
		return raw, true
	}
	if u, _, wild := parseServiceHTTPURL(raw, false); wild {
		if port := cmp.Or(u.Port(), pick(st.Port > 0, strconv.Itoa(st.Port), "")); port != "" {
			return u.Scheme + "://" + net.JoinHostPort("127.0.0.1", port), true
		}
	}
	return "", false
}
func serviceEndpointDisplay(st core.EngineState) (string, bool) {
	raw := strings.TrimSpace(st.Endpoint)
	if _, loop, wild := parseServiceHTTPURL(raw, true); loop || wild {
		return raw, true
	}
	return pick(st.Port > 0, "http://"+net.JoinHostPort(pick(st.LANAccess, "0.0.0.0", "127.0.0.1"), strconv.Itoa(st.Port)), ""), st.Port > 0
}
func (s *viewState) copyServiceEndpoint(st core.EngineState) {
	if target, ok := serviceEndpointDisplay(st); ok {
		s.copyToClipboardKeys(target, "engine.toast.endpoint_copied", "engine.toast.endpoint_copy_failed")
	}
}
func (s *viewState) markServiceExpanded(key string) {
	if key != "" {
		setMap(&s.expandedServices, key, true)
	}
}
func (s *viewState) findManagedServiceByID(id string) (core.EngineState, bool) {
	return findFirst(s.effectiveManagedServices(), func(st core.EngineState) bool { return st.ServiceID == id || serviceKey(st) == id })
}
func (s *viewState) findRunningServiceByModelEngine(model, engine string) (core.EngineState, bool) {
	return findFirst(s.activeManagedServices(), func(st core.EngineState) bool {
		return ((st.ModelName != "" && st.ModelName == model) || displayName(st.Model) == model) && (engine == "" || st.EngineName == "" || st.EngineName == engine)
	})
}
func (s *viewState) runServiceStop(id string, fn func(string) (string, *core.ApiError)) {
	if s.service != nil {
		trimmed := strings.TrimSpace(id)
		s.workWithRefresh(refreshCore, func() (string, *core.ApiError) { return fn(trimmed) })
	}
}
func (s *viewState) stopManagedServiceByID(serviceID string) {
	if s.remoteView() {
		s.stopRemoteManagedServiceByID(serviceID)
		return
	}
	s.runServiceStop(serviceID, func(id string) (string, *core.ApiError) {
		_, err := pick(id != "", s.service.StopManagedService, func(string) (core.EngineState, *core.ApiError) { return s.stopEngineCall() })(id)
		return pick(err != nil, "", l10n.TR("models.serve.toast.stopping")), err
	})
}
func (s *viewState) runOrphanAction(serviceID string, discard bool) {
	s.runServiceStop(serviceID, func(id string) (string, *core.ApiError) {
		if discard {
			_, err := pick(id != "", s.service.DiscardOrphanService, func(string) (core.EngineState, *core.ApiError) { return s.service.DiscardOrphanRecord() })(id)
			return l10n.TR("engine.orphan.discarded"), err
		}
		st, err := pick(id != "", s.service.StopOrphanService, func(string) (core.EngineState, *core.ApiError) { return s.service.StopOrphanEngine() })(id)
		return l10n.TR(pick(st.State == "stopped", "engine.orphan.stopped_cleared", "engine.orphan.stop_requested")), err
	})
}
func (s *viewState) openServiceLog(svc core.EngineState) {
	if s.remoteView() {
		s.openRemoteServiceLog(s.activeNodeID(), svc)
		return
	}
	s.serviceLogTargetID = svc.ServiceID
	logPath := strings.TrimSpace(svc.LogPath)
	if logPath == "" && s.service != nil && svc.ServiceID != "" {
		if latest, ok := s.service.ManagedService(svc.ServiceID); ok {
			logPath = strings.TrimSpace(latest.LogPath)
		}
	}
	if logPath != "" {
		s.openEngineCardLog(logPath)
	}
}

// --- Lifecycle Launch / Stop / Restart, Eligibility & Exit Notices ---

func (s *viewState) markStandalonePreparing(req core.StandaloneStartRequest) {
	s.standalone.drawerOpen, s.serviceParams.open, s.standalone.lastModel = false, false, req.Model
	s.standalone.setPreparing(req.Model, true)
	setMap(&s.standalone.lastParams, req.Model, standaloneAttempt{engine: req.Engine, context: req.ContextSize})
	s.standalone.setLastError(req.Model, nil)
}
func (s *viewState) launchOrRestartService(req core.StandaloneStartRequest, restartServiceID string) {
	originPage, targetNodeID := s.selected, pick(s.remoteView(), s.activeNodeID(), "")
	if targetNodeID == "" {
		s.refreshDrawerMemorySnapshotSync()
		if b, _, _ := s.estimateLocalMemoryBudgetWithFactor(req.Model, req.Engine, req.ContextSize, req.GPULayers, core.ExtraArgsKVFactor(s.serviceParamsEngineFamily(req.Engine), req.ExtraArgs)); b.Known && !b.Enough {
			s.failure, s.failurePage = &core.ApiError{Code: "insufficient_memory", Message: l10n.TRf("core.engine.err.insufficient_memory", "required", fmt.Sprintf("%.1f", b.EstimatedGB), "remaining", fmt.Sprintf("%.1f", b.RemainingGB))}, originPage
			return
		}
	}
	stopID := strings.TrimSpace(restartServiceID)
	if ex, ok := s.findRunningServiceByModelEngine(req.Model, req.Engine); stopID == "" && ok {
		stopID = strings.TrimSpace(ex.ServiceID)
	}
	if stopID == "" {
		s.launchStandaloneOnPage(originPage, targetNodeID, req)
		return
	}
	s.markStandalonePreparing(req)
	if targetNodeID != "" {
		s.stopRemoteServiceOnPageThen(originPage, targetNodeID, stopID, func() { s.launchStandaloneOnPage(originPage, targetNodeID, req) })
		return
	}
	if s.service == nil {
		s.launchStandaloneOnPage(originPage, "", req)
		return
	}
	runAsyncUI(s, s.ctx, func(c context.Context) *core.ApiError {
		sc, cancel := context.WithTimeout(c, 15*time.Second)
		defer cancel()
		return s.service.StopManagedServiceAndWait(sc, stopID)
	}, func(apiErr *core.ApiError) {
		if apiErr != nil {
			s.standalone.clearPreparingForNode(core.LocalNodeID, s.activeNodeID())
			if s.activeNodeID() == core.LocalNodeID {
				s.failure, s.failurePage = apiErr, originPage
			}
			return
		}
		s.managedServices, s.engineState = s.service.ManagedServices(), s.service.Engine()
		s.launchStandaloneOnPage(originPage, "", req)
	})
}
func (s *viewState) launchStandaloneRequest(req core.StandaloneStartRequest) {
	s.launchStandaloneOnPage(s.selected, pick(s.remoteView(), s.activeNodeID(), ""), req)
}
func (s *viewState) launchStandaloneOnPage(originPage, targetNodeID string, req core.StandaloneStartRequest) {
	if targetNodeID != "" {
		s.launchRemoteStandaloneRequestOnPage(originPage, targetNodeID, req)
		return
	}
	s.markStandalonePreparing(req)
	if s.service == nil {
		s.standalone.setPreparing(req.Model, false)
		return
	}
	type res struct {
		st   core.EngineState
		err  *core.ApiError
		snap serviceStateSnapshot
	}
	runAsyncUI(s, s.ctx, func(c context.Context) res {
		st, err := s.service.StartStandalone(c, req)
		if c.Err() != nil {
			return res{}
		}
		return res{st, err, s.captureServiceStateSnapshot()}
	}, func(r res) {
		s.standalone.setPreparingForNode(core.LocalNodeID, req.Model, false, s.activeNodeID())
		s.applyServiceStateSnapshot(r.snap)
		if s.activeNodeID() != core.LocalNodeID {
			return
		}
		if r.err != nil {
			s.standalone.setLastErrorForTarget(req.Model, core.LocalNodeID, req.Engine, r.err)
			s.standalone.bannerRepairTarget, s.failure, s.failurePage = standaloneRepairTarget{core.LocalNodeID, req.Model, req.Engine}, r.err, originPage
			return
		}
		s.standalone.setLastError(req.Model, nil)
		s.standalone.bannerRepairTarget = standaloneRepairTarget{}
		s.markServiceExpanded(serviceKey(r.st))
		s.enqueueStatusToast(l10n.TR("models.serve.toast.started"))
	})
}
func (s *viewState) eligibility(name string) core.EngineEligibility {
	e := s.checks.Engines[name]
	e.State = cmp.Or(e.State, core.EngineCheckUnknown)
	return e
}
func (s *viewState) preflightReady() bool {
	p := s.progress
	if s.localEngine() != nil || s.selectedEngineAsset() != nil {
		return p != nil && s.ready.Workspace.Initialized
	}
	return p != nil && ((p.DevicePreflight.Status == "ok" && p.DevicePreflight.Path != nil && p.NextAction != "device_check") || (s.ready.Workspace.Initialized && s.skipsLegacyDevicePreflight() && p.DevicePreflight.Status == "missing"))
}
func (s *viewState) handleExitNoticeAction(n core.ServiceExitNotice, editParams bool) {
	name, ps := strings.TrimSpace(n.PresetName), s.lookupServicePresets(n.Model, n.Engine)
	if st := (core.EngineState{ContextSize: n.ContextSize, LANAccess: n.LANAccess, GPULayers: n.GPULayers, Threads: n.Threads, ExtraArgs: n.ExtraArgs}); name == "" {
		if p, ok := findFirst(ps, func(p core.ServicePreset) bool { return presetMatchesServiceState(p, st, n.RequestedPort) }); ok {
			name = p.PresetName
		}
	}
	preset := core.ServicePreset{PresetName: name, Model: n.Model, Engine: n.Engine, Port: n.RequestedPort, LANAccess: n.LANAccess, ContextSize: n.ContextSize, GPULayers: cloneIntPtrUI(n.GPULayers), Threads: cloneIntPtrUI(n.Threads), ExtraArgs: append([]string(nil), n.ExtraArgs...)}
	if !editParams {
		s.launchOrRestartService(s.startRequestFromPreset(preset), "")
		return
	}
	if p, ok := findFirst(ps, func(p core.ServicePreset) bool { return strings.TrimSpace(p.PresetName) == name }); s.serviceParamsEngineFamily(n.Engine) == "mlx-lm" && ok {
		preset.Formal = p.Formal
	}
	s.openServiceParamsDrawerForPreset(preset)
}
func (s *viewState) dismissExitedServiceNoticeByID(id string) {
	if s.remoteView() {
		s.dismissRemoteExitNotice(s.activeNodeID(), id)
		return
	}
	s.removeExitedNotice(id)
	s.bumpServiceSnapshotSeq()
	if s.service == nil {
		return
	}
	if id == "" {
		s.dismissingAllNotices = true
	} else {
		setMap(&s.dismissingNoticeIDs, id, true)
	}
	originPage := s.selected
	type res struct {
		err      error
		restored []core.ServiceExitNotice
	}
	runAsyncUI(s, nil, func(context.Context) res {
		err := pick(id != "", func() error { return s.service.DismissExitedServiceNoticeByID(id) }, s.service.DismissExitedServiceNotice)()
		return res{err, pick(err != nil, s.service.ExitedServiceNotices, func() []core.ServiceExitNotice { return nil })()}
	}, func(r res) {
		if id == "" {
			s.dismissingAllNotices = false
		} else {
			delete(s.dismissingNoticeIDs, id)
		}
		if r.err != nil {
			s.syncExitedNotices(r.restored)
			s.failure, s.failurePage = cmp.Or(asApiErr(r.err), core.Err("internal_error")), originPage
			return
		}
		s.bumpServiceSnapshotSeq()
	})
}

// --- Recent Preset Actions & Delete Dialog ---

func (s *viewState) startRequestFromPreset(p core.ServicePreset) core.StandaloneStartRequest {
	formal, extra := normalizeFormalMLX(s.serviceParamsEngineFamily(p.Engine), p.Formal, append([]string(nil), p.ExtraArgs...))
	return core.StandaloneStartRequest{PresetName: strings.TrimSpace(p.PresetName), Model: p.Model, Engine: p.Engine, ContextSize: defaultServiceContextSize(p.ContextSize), Port: p.Port, LANAccess: p.LANAccess, GPULayers: cloneIntPtrUI(p.GPULayers), Threads: cloneIntPtrUI(p.Threads), ExtraArgs: extra, Formal: formal}
}
func (s *viewState) requestDeleteRecentPreset(preset core.ServicePreset) {
	if strings.TrimSpace(preset.PresetName) == "" {
		s.deleteRecentPresets([]core.ServicePresetKey{recentPresetKey(preset)}, true, "services.recent.toast.removed")
		return
	}
	cp := preset
	s.pendingDeletePreset, s.pendingDestructive = &cp, destructiveRequest{kind: string(destructiveDeletePreset), id: recentPresetUniqueID(preset)}
}
func (s *viewState) deletePresetDialog() {
	if destructiveKind(s.pendingDestructive.kind) != destructiveDeletePreset || s.pendingDeletePreset == nil {
		s.pendingDeletePreset = nil
		return
	}
	p := *s.pendingDeletePreset
	s.destructiveDialogModal(destructiveOption{kind: destructiveDeletePreset, id: recentPresetUniqueID(p), label: tr("services.recent.delete_preset.title"), confirmLabel: tr("services.recent.delete_preset.confirm"), prompt: trf("services.recent.delete_preset.prompt", "name", strings.TrimSpace(p.PresetName), "model", recentPresetDisplayTitle(p.Model))}, func() {
		s.pendingDeletePreset = nil
		k := recentPresetKey(p)
		s.deleteRecentPresets([]core.ServicePresetKey{k}, true, pick(k.PresetName != "", "services.recent.toast.preset_deleted", "services.recent.toast.removed"))
		s.notify()
	})
}
func (s *viewState) deleteRecentPresets(keys []core.ServicePresetKey, single bool, toastKey string) {
	if len(keys) == 0 {
		return
	}
	removed := 0
	if s.service == nil {
		removed = s.removeActiveRecentPresetsLocal(keys)
	} else {
		var err error
		if single && len(keys) == 1 {
			err, removed = s.service.DeleteNodeServicePreset(s.activeNodeID(), keys[0].Model, keys[0].Engine, keys[0].PresetName), 1
		} else {
			removed, err = s.service.DeleteNodeServicePresets(s.activeNodeID(), keys)
		}
		if err != nil {
			if apiErr := asApiErr(err); single && apiErr != nil {
				s.failure, s.failurePage = apiErr, s.selected
			}
			s.enqueueErrorToast(l10n.TR("services.recent.toast.remove_failed"))
			return
		}
		s.refreshActiveRecentServicesCache()
		s.bumpServiceSnapshotSeq()
	}
	if s.serviceParams.open && s.serviceParams.mode == serviceParamsModePreset && slices.ContainsFunc(keys, func(k core.ServicePresetKey) bool {
		return strings.TrimSpace(s.serviceParams.model) == k.Model && strings.TrimSpace(s.serviceParams.engine) == k.Engine && strings.TrimSpace(s.serviceParams.presetChoice) == k.PresetName
	}) {
		s.serviceParams.open = false
	}
	if single {
		s.enqueueStatusToast(l10n.TR(toastKey))
	} else if removed > 0 {
		s.enqueueStatusToast(l10n.TRf(toastKey, "count", removed))
	}
}

// --- Gateway, Magpie Connect & Usage Drawer ---

func (s *viewState) gatewayStatusSnapshot() core.GatewayStatus {
	if s.gatewayStatusFn != nil {
		return s.gatewayStatusFn()
	}
	if s.gatewayStatus.BaseURL != "" || s.gatewayStatus.Error != "" || len(s.gatewayStatus.Routes) > 0 || s.gatewayStatus.CurrentTarget != nil {
		return s.gatewayStatus
	}
	if s.service != nil {
		return s.service.GatewayStatus()
	}
	return core.GatewayStatus{Port: core.LocalGatewayDefaultPort, BaseURL: fmt.Sprintf("http://127.0.0.1:%d/v1", core.LocalGatewayDefaultPort), CurrentModel: core.LocalGatewayCurrentModel}
}
func (s *viewState) serviceGatewayTargetKey(rt core.NodeRuntimeSlice, state core.EngineState) string {
	if state.State != "running" {
		return ""
	}
	if rt.IsRemote {
		return pick(s.tunnelForService(rt.NodeID, state.ServiceID) != nil, core.GatewayTargetKeyTunnel(rt.NodeID, state.ServiceID), "")
	}
	port := state.Port
	if raw, ok := serviceLocalURL(state); port <= 0 && ok {
		if u, err := url.Parse(raw); err == nil {
			port, _ = strconv.Atoi(u.Port())
		}
	}
	return core.GatewayTargetKeyLocal(state.ServiceID, port)
}
func (s *viewState) setCurrentGatewayTarget(targetKey string) {
	if k := strings.TrimSpace(targetKey); k != "" && ((s.setCurrentGatewayFn != nil && s.setCurrentGatewayFn(k)) || (s.setCurrentGatewayFn == nil && s.service != nil && s.service.SetCurrentGatewayTarget(k))) {
		if s.setCurrentGatewayFn == nil {
			s.gatewayStatus = s.service.GatewayStatus()
		}
		s.enqueueStatusToast(l10n.TR("services.magpie.toast.current_updated"))
	}
}
func (s *viewState) effectiveMagpieGatewayURL(st core.MagpieStatus) string {
	gw := s.gatewayStatusSnapshot()
	if strings.TrimSpace(st.GatewayError) != "" || strings.TrimSpace(gw.Error) != "" {
		return ""
	}
	return cmp.Or(strings.TrimSpace(st.GatewayBaseURL), strings.TrimSpace(gw.BaseURL), fmt.Sprintf("http://127.0.0.1:%d/v1", core.LocalGatewayDefaultPort))
}
func (s *viewState) probeMagpieStatus(openDialog bool) {
	if s.magpie.detecting {
		return
	}
	s.magpie.detecting, s.magpie.openFailed = true, false
	s.magpie.seq++
	seq, detect := s.magpie.seq, s.detectMagpieFn
	if detect == nil {
		detect = core.DetectMagpie
		if s.service != nil {
			detect = s.service.DetectMagpie
		}
	}
	runAsyncUI(s, s.ctx, detect, func(status core.MagpieStatus) {
		if s.magpie.seq == seq {
			s.magpie.detecting, s.magpie.lastStatus, s.magpie.dialogOpen = false, status, s.magpie.dialogOpen || openDialog
		}
	})
}
func (s *viewState) openMagpieExternalURL(rawURL, okKey, errKey string, trackOpenFail bool) {
	rawURL = strings.TrimSpace(rawURL)
	if u, err := url.Parse(rawURL); err != nil || (u.Scheme != "magpie" && (u.Scheme != "https" || u.Host == "")) {
		return
	}
	onDone := func(err error) {
		if trackOpenFail {
			s.magpie.openFailed = err != nil
		}
		pick(err != nil, s.enqueueErrorToast, s.enqueueStatusToast)(l10n.TR(pick(err != nil, errKey, okKey)))
		s.notify()
	}
	pick(s.openExternalFn != nil, func() { onDone(s.openExternalFn(rawURL)) }, func() { ui.Current().OpenURLThen(rawURL, onDone) })()
}
func (s *viewState) renderMagpieConnectTrigger(keyPrefix, label string) {
	if s.magpie.detecting && !s.magpie.dialogOpen {
		secondaryActionButton(label, true).Key(keyPrefix + "-busy").Style(style.NoShrink(true)).Disabled(true)
		return
	}
	leadingIconButton(design.ButtonOutline, magpieBrandIcon, label).Key(keyPrefix).Style(style.NoShrink(true)).OnClick(func() { s.startMagpieConnect(); s.notify() })
}
func (s *viewState) serviceCopyRow(rowKey, label, value, hint, btnKey, tip, ariaLabel string, valSize float32, labelColor style.Color, onCopy func()) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Atomic, func() {
		hRow(t.Space.Rel.Tight, func() {
			vGrow(t.Space.Rel.Atomic, func() {
				svcShellLabel(label, style.TextColor(labelColor))
				ui.Text(nonEmptyOrMissing(value)).Style(style.Font("monospace"), style.FontSize(valSize), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.MinWidth(0)).Selectable()
			})
			btn := cardGhostIconButton(remixicon.Copy, tip).Disabled(strings.TrimSpace(value) == "").OnClick(onCopy)
			if btnKey != "" {
				btn.Key(btnKey)
			}
			if ariaLabel != "" {
				btn.Label(ariaLabel)
			}
		})
		if hint != "" {
			prettyText(hint).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		}
	}).Key(rowKey)
}

func (s *viewState) magpieConnectDialog() {
	title := tr("services.magpie.dialog.title")
	studioDialogWidth(&s.magpie.dialogOpen, design.DialogOptions{Label: title}, currentTheme().Space(132), func(panel ui.Element) {
		panel.Key("magpie-connect-dialog")
		t, st := design.TokensOf(), s.magpie.lastStatus
		gwErr, hasMagpie := strings.TrimSpace(st.GatewayError), st.Installed || st.Running
		ready, gwURL := gwErr == "" && st.ProviderConfigured && st.ProviderEnabled && st.ProviderURLMatches && st.ProviderCurrentExposed, s.effectiveMagpieGatewayURL(st)
		importLink := pick(gwErr == "" && gwURL != "", cmp.Or(strings.TrimSpace(st.ImportDeepLink), core.MagpieImportDeepLink(gwURL)), "")
		cliCmd := pick(gwErr == "" && gwURL != "", cmp.Or(strings.TrimSpace(st.CLICommand), core.MagpieCLICommand(gwURL)), "")
		badgeKey, badgeKind, step2Key := "services.magpie.status.needs_connect", design.StateInfo, "services.magpie.step2.connect"
		switch {
		case gwErr != "":
			badgeKey, badgeKind, step2Key = "services.magpie.status.gateway_unavailable", design.StateWarning, "services.magpie.step2.gateway_unavailable"
		case !hasMagpie:
			badgeKey, badgeKind, step2Key = "services.magpie.status.not_found", design.StateWarning, "services.magpie.step2.after_download"
		case ready:
			badgeKey, badgeKind, step2Key = "services.magpie.status.ready", design.StateSuccess, "services.magpie.step2.ready"
		case st.ProviderConfigured && !st.ProviderEnabled:
			badgeKey, badgeKind, step2Key = "services.magpie.status.provider_disabled", design.StateWarning, "services.magpie.step2.disabled"
		case st.ProviderConfigured && (!st.ProviderURLMatches || !st.ProviderCurrentExposed):
			badgeKey, badgeKind, step2Key = "services.magpie.status.needs_update", design.StateWarning, pick(!st.ProviderURLMatches, "services.magpie.step2.update", "services.magpie.step2.missing_current")
		}
		design.DialogScrollScaffold("dlg-scroll-magpie-connect",
			func() {
				hRow(t.Space.Rel.Group, func() {
					brandIconBox(32, t.Radius.SM, func() {
						ui.Icon(magpieBrandIcon()).Style(style.Width(20), style.Height(20), style.NoShrink(true), style.TextColor(t.Color.FgPrimary))
					})
					hWrap(t.Space.Rel.Tight, func() {
						heading(title, 2)
						inlineBadge(tr(badgeKey), badgeKind, badgeOptions{Size: design.SizeSM, Style: badgeSoft})
					}).Style(style.Grow(1), style.MinWidth(0))
					refreshIconButton(tr("services.magpie.action.recheck"), s.magpie.detecting).Key("magpie-recheck").Disabled(s.magpie.detecting).OnClick(func() { s.probeMagpieStatus(false); s.notify() })
				})
			},
			func() {
				sc := design.StateScale(design.StateSuccess)
				step := func(num string, done bool, txt string) {
					hRow(t.Space.Rel.Tight, func() {
						fg := pick(done, sc.Fg, t.Color.FgSecondary)
						a := []style.Attr{style.Width(20), style.Height(20), style.Radius(t.Radius.Full), style.NoShrink(true), style.Background(pick(done, sc.SubtleBg, brandIconTileBg())), style.Align(style.Center), style.Justify(style.Center)}
						ui.Box().Style(pick(done, a, svcHCBorder(a, t.Color.BorderDefault))...).Children(func() {
							pick(done, func() { design.Icon(remixicon.Check).Style(style.Width(12), style.Height(12), style.TextColor(fg)) }, func() {
								ui.Text(num).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(fg))
							})()
						})
						prettyText(txt).Style(style.FontSize(t.Type.Body), style.TextColor(pick(done, t.Color.FgPrimary, t.Color.FgSecondary)), style.Grow(1), style.MinWidth(0))
					})
				}
				vStack(t.Space.Rel.Tight, func() {
					step("1", hasMagpie, pick(!hasMagpie, tr("services.magpie.step1.missing"), pick(strings.TrimSpace(st.Version) != "", trf("services.magpie.step1.found_version", "version", strings.TrimSpace(st.Version)), tr("services.magpie.step1.found"))))
					step("2", ready, tr(step2Key))
					step("3", false, tr("services.magpie.step3.use_current"))
				}).Key("magpie-steps")
				if gwErr != "" {
					compactNotice(design.StateWarning, trf("services.magpie.dialog.gateway_unavailable_hint", "error", gwErr))
					return
				}
				sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Tight, func() {
					s.serviceCopyRow("magpie-gw-row", tr("services.magpie.gateway_label"), gwURL+" · "+core.LocalGatewayCurrentModel, "", "magpie-copy-gw", tr("services.magpie.action.copy_gateway"), "", t.Type.Body, t.Color.FgSecondary, func() {
						s.copyToClipboardKeys(gwURL, "services.magpie.toast.gateway_copied", "services.usage.toast.copy_failed")
					})
					cardDivider()
					s.serviceCopyRow("magpie-cli-row", tr("services.magpie.cli_label"), cliCmd, "", "magpie-copy-cli", tr("services.magpie.action.copy_cmd"), "", t.Type.Caption, t.Color.FgSecondary, func() {
						s.copyToClipboardKeys(cliCmd, "services.magpie.toast.cmd_copied", "services.usage.toast.copy_failed")
					})
				}).Key("magpie-info-box")
				if s.magpie.openFailed {
					compactNotice(design.StateWarning, tr("services.magpie.dialog.open_failed_hint"))
				}
			},
			func() {
				button(tr("common.close")).Key("magpie-close").OnClick(func() { s.magpie.dialogOpen = false; s.notify() })
				if gwErr != "" || importLink == "" {
					return
				}
				openImport := func() {
					s.openMagpieExternalURL(importLink, "services.magpie.toast.opened", "services.magpie.toast.open_failed", true)
				}
				if !hasMagpie {
					outlineButton(tr("services.magpie.action.try_open")).Key("magpie-try-open").OnClick(openImport)
					trailingIconButton(design.ButtonPrimary, tr("services.magpie.action.download"), remixicon.ArrowUpRight).Key("magpie-download").OnClick(func() {
						s.openMagpieExternalURL(core.MagpieWebsiteURL, "services.magpie.toast.website_opened", "services.magpie.toast.website_failed", false)
					})
					return
				}
				lblKey := pick(st.ProviderConfigured && (!st.ProviderURLMatches || !st.ProviderCurrentExposed), "services.magpie.action.update", pick(st.ProviderConfigured, "services.magpie.action.reopen", "services.magpie.action.connect"))
				leadingIconButton(design.ButtonPrimary, magpieBrandIcon, tr(lblKey)).Key("magpie-primary").OnClick(openImport)
			},
		)
	})
}

func (s *viewState) openServiceUsageDrawer(endpoint, model, engine string) {
	s.serviceUsage.open, s.serviceUsage.external, s.serviceUsage.testing, s.serviceUsage.testResult = true, false, false, nil
	s.serviceUsage.baseURL, s.serviceUsage.model, s.serviceUsage.engine, s.serviceUsage.tab = normalizeOpenAIBaseURL(endpoint), strings.TrimSpace(model), strings.TrimSpace(engine), cmp.Or(s.serviceUsage.tab, "curl")
	s.serviceUsage.testSeq++
}
func (s *viewState) openExternalServiceUsageDrawer(endpoint, model, engine string) {
	s.openServiceUsageDrawer(endpoint, model, engine)
	s.serviceUsage.external = true
}

func (s *viewState) serviceUsageDrawer() {
	drawer(&s.serviceUsage.open, drawerOptions{Title: tr("common.usage_examples"), Subtitle: s.serviceUsage.engine, Width: currentTheme().Space(140)}, func(_ ui.Element) {
		t, st := design.TokensOf(), &s.serviceUsage
		st.tab = cmp.Or(st.tab, "curl")
		drawerScrollScaffold("service-usage-scroll", func() {
			vStack(t.Space.Rel.Section, func() {
				sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Tight, func() {
					for i, r := range [][4]string{{"base-url", "services.usage.base_url", st.baseURL, ""}, {"model", "services.usage.model", st.model, ""}, {"api-key", "services.usage.api_key", serviceUsageDefaultAPIKey, tr("services.usage.api_key_hint")}} {
						if i > 0 {
							cardDivider()
						}
						lbl, val := tr(r[1]), r[2]
						s.serviceCopyRow("service-usage-row-"+r[0], lbl, val, r[3], "", tr("common.copy"), tr("common.copy")+" "+lbl, t.Type.Body, t.Color.FgTertiary, func() { s.copyUsageText(val) })
					}
				}).Key("service-usage-credentials")
				vStack(t.Space.Rel.Tight, func() {
					snippet := buildUsageSnippet(st.tab, st.baseURL, st.model)
					hWrap(t.Space.Rel.Tight, func() {
						segmentedControl(tr("services.usage.snippet_label"), &st.tab, []selectOpt{{Value: "curl", Label: tr("services.usage.tab.curl")}, {Value: "python", Label: tr("services.usage.tab.python")}, {Value: "env", Label: tr("services.usage.tab.env")}})
						ui.Box().Style(style.Grow(1))
						cardGhostIconButton(remixicon.Copy, tr("services.usage.copy_code")).OnClick(func() { s.copyUsageText(snippet) })
					})
					design.TabPanel("usage-snippet", pick(st.tab == "python", 1, pick(st.tab == "env", 2, 0)), 0, func() {
						sunkenColumn(t.Space.Inset.NestedX, t.Space.Inset.NestedX, 0, func() {
							studioHorizontalOverlayScroll("usage-snippet-"+st.tab, horizontalOverlayOptions{SurfaceColor: t.Color.Sunken, StickyHorizontal: true, ReserveBottomPad: true}, func() {
								ui.Text(snippet).Style(style.Font("monospace"), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.NoWrap(true)).Selectable()
							})
						}).Style(style.MinHeight(260), sizeHeightTransition())
					})
				})
				cardDivider()
				svcFillCol("service-usage-test", t.Space.Rel.Tight, func() {
					hRow(t.Space.Rel.Tight, func() {
						heading(tr("services.usage.test.title"), 3).Style(style.Grow(1), style.MinWidth(0))
						primaryActionButton(tr("services.usage.test.action"), st.testing).Disabled(st.testing || strings.TrimSpace(st.baseURL) == "").OnClick(func() { s.runServiceConnectivityTest(); s.notify() })
					})
					vStack(t.Space.Rel.Atomic, func() {
						if !st.testing && st.testResult == nil {
							return
						}
						scale, headline, replyText, okRes := t.Color.Active, tr("services.usage.test.running"), "", false
						if r := st.testResult; !st.testing && r != nil {
							okRes, scale, replyText = r.OK, design.StateScale(pick(r.OK, design.StateSuccess, design.StateDanger)), pick(r.OK, strings.TrimSpace(r.Reply), "")
							headline = pick(r.OK, trf("services.usage.test.ok", "code", strconv.Itoa(r.StatusCode), "ms", strconv.FormatInt(r.LatencyMs, 10)), pick(r.StatusCode > 0, trf("services.usage.test.failed_status", "code", strconv.Itoa(r.StatusCode), "ms", strconv.FormatInt(r.LatencyMs, 10), "error", r.Error), trf("services.usage.test.failed", "error", r.Error)))
						}
						svcFillCol(fmt.Sprintf("service-usage-probe-box-%d", st.testSeq), t.Space.Rel.Atomic, func() {
							hRow(t.Space.Rel.Tight, func() {
								pick(st.testing, func() { design.DotLoader(dots.PatternRadar, 14, scale.Solid, "") }, func() {
									ui.Box().Style(style.Width(8), style.Height(8), style.Radius(t.Radius.Full), style.NoShrink(true), style.Background(scale.Solid)).Role(ui.RoleNone)
								})()
								txt := ui.Text(headline).Key("service-usage-probe-status").Style(style.Pretty(true), style.FontSize(t.Type.Caption), style.FontWeight(style.Weight(pick(okRes, 700, 400))), style.TextColor(scale.Fg), style.Grow(1), style.MinWidth(0)).Role(ui.RoleStatus)
								if hasDigit(headline) {
									txt.Style(style.FontFeatures("tnum"))
								}
								if !st.testing && !okRes {
									txt.Selectable()
								}
							})
							if replyText != "" {
								ui.Text(trf("services.usage.test.reply", "reply", replyText)).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0)).Selectable()
							}
						})
					}).Key("service-usage-probe-wrap").Style(style.MinHeight(32), sizeHeightTransition())
				})
				if !st.external {
					cardDivider()
					gwURL := s.effectiveMagpieGatewayURL(s.magpie.lastStatus)
					gwDown := gwURL == ""
					svcFillCol("service-usage-magpie", t.Space.Rel.Atomic, func() {
						hRow(t.Space.Rel.Tight, func() {
							vGrow(t.Space.Rel.Atomic, func() {
								heading(tr("services.magpie.drawer.title"), 3).Style(style.MinWidth(0))
								sub := ui.Text(pick(gwDown, tr("services.magpie.status.gateway_unavailable"), gwURL+" · "+core.LocalGatewayCurrentModel)).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0))
								if !gwDown {
									sub.Style(style.Font("monospace")).Selectable()
								}
							}).Style(style.MinWidth(0))
							hShrink(t.Space.Rel.Tight, func() {
								cardGhostIconButton(remixicon.Copy, tr("services.magpie.copy_cmd")).Key("usage-magpie-copy").Disabled(gwDown).OnClick(func() {
									if cmd := cmp.Or(strings.TrimSpace(s.magpie.lastStatus.CLICommand), core.MagpieCLICommand(gwURL)); !gwDown && cmd != "" {
										s.copyToClipboardKeys(cmd, "services.magpie.toast.cmd_copied", "services.usage.toast.copy_failed")
									}
								})
								s.renderMagpieConnectTrigger("usage-magpie-connect", tr("services.magpie.drawer.action"))
							})
						})
					})
				}
			})
		}, nil)
	})
}

func (s *viewState) runServiceConnectivityTest() {
	st := &s.serviceUsage
	if st.testing || strings.TrimSpace(st.baseURL) == "" {
		return
	}
	st.testing, st.testResult = true, nil
	st.testSeq++
	seq, baseURL, model, probe := st.testSeq, st.baseURL, st.model, st.testProbeFn
	if probe == nil {
		probe = core.TestServiceEndpoint
		if s.service != nil {
			probe = s.service.TestServiceEndpoint
		}
	}
	runAsyncUI(s, s.ctx, func(c context.Context) core.ServiceTestResult { return probe(c, baseURL, model) }, func(res core.ServiceTestResult) {
		if s.serviceUsage.testSeq == seq {
			cp := res
			s.serviceUsage.testing, s.serviceUsage.testResult = false, &cp
		}
	})
}
func buildUsageSnippet(tab, baseURL, model string) string {
	baseURL, model = cmp.Or(strings.TrimSpace(baseURL), "http://127.0.0.1:8080/v1"), cmp.Or(strings.TrimSpace(model), "local-model")
	sq := func(r string) string { return "'" + strings.ReplaceAll(r, "'", `'\''`) + "'" }
	j := func(v any, ind string) string {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", ind)
		return pick(enc.Encode(v) == nil, strings.TrimRight(buf.String(), "\n"), `""`)
	}
	switch tab {
	case "python":
		return fmt.Sprintf("from openai import OpenAI\n\nclient = OpenAI(\n    base_url=%s,\n    api_key=%s,\n)\n\nresp = client.chat.completions.create(\n    model=%s,\n    messages=[{\"role\": \"user\", \"content\": \"Hello!\"}],\n)\nprint(resp.choices[0].message.content)", j(baseURL, ""), j(serviceUsageDefaultAPIKey, ""), j(model, ""))
	case "env":
		return fmt.Sprintf("export OPENAI_BASE_URL=%s\nexport OPENAI_API_KEY=%s\nexport OPENAI_MODEL=%s", sq(baseURL), sq(serviceUsageDefaultAPIKey), sq(model))
	default:
		body := j(struct {
			Model    string              `json:"model"`
			Messages []map[string]string `json:"messages"`
		}{model, []map[string]string{{"role": "user", "content": "Hello!"}}}, "  ")
		return fmt.Sprintf("curl %s \\\n  -H \"Content-Type: application/json\" \\\n  -H %s \\\n  -d %s", sq(baseURL+"/chat/completions"), sq("Authorization: Bearer "+serviceUsageDefaultAPIKey), sq(body))
	}
}

// --- External Connection Check Dialog & Exclusivity ---

func (s *viewState) runExtConnProbe(override, liveFn func() core.ExternalConnProbe, fallback core.ExternalConnProbe, svcID, model, eng, ep string, pid, ctxSize int64, gpu *int) {
	if s.probingReuse || s.busy {
		return
	}
	finish := func(probe core.ExternalConnProbe) {
		s.handleExtConnProbeResult(svcID, model, eng, ep, ctxSize, gpu, probe)
		if s.extCheckDialog.open {
			s.extCheckDialog.servicePID = pid
		} else if svcID != "" {
			s.pendingExclusivityServiceID, s.pendingExclusivityEndpoint, s.pendingExclusivityPID = svcID, ep, pid
		}
	}
	if override != nil {
		finish(override())
	} else if s.service == nil {
		finish(fallback)
	} else if s.win == nil {
		finish(liveFn())
	} else {
		s.probingReuse = true
		s.probeReuseSeq++
		seq, originNode := s.probeReuseSeq, s.activeNodeID()
		runAsyncUI(s, nil, func(context.Context) core.ExternalConnProbe { return liveFn() }, func(probe core.ExternalConnProbe) {
			if seq == s.probeReuseSeq && s.activeNodeID() == originNode {
				s.probingReuse = false
				finish(probe)
			}
		})
	}
}
func (s *viewState) startBenchmarkForManagedService(svc core.EngineState) {
	modelName, engName := cmp.Or(strings.TrimSpace(svc.ModelName), displayName(svc.Model)), strings.TrimSpace(svc.EngineName)
	if ms := filterSlice(s.activeRegistry().Engines, func(e core.EngineAsset) bool { return e.Family == svc.Family }); engName == "" && svc.Family != "" && len(ms) == 1 {
		engName = ms[0].Name
	}
	svcID, ep, fb := strings.TrimSpace(svc.ServiceID), strings.TrimSpace(svc.Endpoint), core.ExternalConnProbe{Status: core.ExclusivityUnknown, Port: svc.Port}
	var ov func() core.ExternalConnProbe
	if s.remoteView() {
		ov = func() core.ExternalConnProbe { return fb }
	} else if s.probeServiceConnFunc != nil {
		ov = func() core.ExternalConnProbe { return s.probeServiceConnFunc(s.ctx, svcID) }
	}
	s.runExtConnProbe(ov, func() core.ExternalConnProbe { return s.service.ProbeServiceConnections(s.ctx, svcID) }, fb, svcID, modelName, engName, ep, svc.Pid, svc.ContextSize, svc.GPULayers)
}
func (s *viewState) startBenchmarkForDiscoveredService(svc inferyard.DiscoveredService, ep inferyard.DiscoveredEndpoint) {
	modelName, epURL := cmp.Or(firstTrimmed(ep.Models), s.model), strings.TrimSpace(ep.URL)
	var ov func() core.ExternalConnProbe
	if s.probeEndpointConnFunc != nil {
		ov = func() core.ExternalConnProbe { return s.probeEndpointConnFunc(s.ctx, epURL) }
	}
	s.runExtConnProbe(ov, func() core.ExternalConnProbe {
		return pick(svc.PID > 0, func() core.ExternalConnProbe { return s.service.ProbeEndpointConnections(s.ctx, epURL, int(svc.PID)) }, func() core.ExternalConnProbe { return s.service.ProbeEndpointConnections(s.ctx, epURL) })()
	}, core.ExternalConnProbe{Status: core.ExclusivityUnknown}, "", modelName, "", epURL, svc.PID, 0, nil)
}
func (s *viewState) clearPendingExclusivity() {
	s.pendingExclusivity, s.pendingExclusivityModel, s.pendingExclusivityEngine, s.pendingExclusivityMode, s.pendingExclusivityServiceID, s.pendingExclusivityEndpoint, s.pendingExclusivityPID, s.pendingExclusivityEvidence = "", "", "", "", "", "", 0, nil
}
func (s *viewState) pendingExclusivityMatchesTarget() bool {
	return s.pendingExclusivityMode != "" && (s.pendingExclusivityModel == "" || strings.TrimSpace(s.model) == strings.TrimSpace(s.pendingExclusivityModel)) && (s.pendingExclusivityEngine == "" || strings.TrimSpace(s.engine) == strings.TrimSpace(s.pendingExclusivityEngine))
}
func (s *viewState) pendingExclusivityMatchesService(svc *core.EngineState) bool {
	if !s.pendingExclusivityMatchesTarget() || s.pendingExclusivityMode != "reuse" || svc == nil {
		return false
	}
	wantID, wantEP := strings.TrimSpace(s.pendingExclusivityServiceID), strings.TrimRight(strings.TrimSpace(s.pendingExclusivityEndpoint), "/")
	return (wantID == "" || strings.TrimSpace(svc.ServiceID) == wantID) && (wantEP == "" || strings.TrimRight(strings.TrimSpace(svc.Endpoint), "/") == wantEP) && (s.pendingExclusivityPID <= 0 || svc.Pid == s.pendingExclusivityPID) && (s.pendingExclusivityEvidence == nil || s.pendingExclusivityEvidence.Port <= 0 || svc.Port <= 0 || svc.Port == s.pendingExclusivityEvidence.Port)
}
func (s *viewState) applyServiceBenchmarkTarget(modelName, engineName string) {
	m, hasM := s.findModelAsset(modelName)
	unmatched := modelName != "" && (!hasM || !m.Available)
	resolvedModel, resolvedEngine := pick(modelName != "" && !unmatched, m.Name, ""), ""
	if engineName != "" && slices.ContainsFunc(s.activeRegistry().Engines, func(e core.EngineAsset) bool { return e.Name == engineName && s.isBenchmarkEngineUsable(e.Name) }) {
		resolvedEngine = engineName
	} else if engineName == "" && !unmatched && resolvedModel != "" {
		resolvedEngine = s.resolveCompatibleEngineForModel(resolvedModel)
	}
	if s.speed != nil {
		s.speed.selected, s.speed.sweep = false, false
	}
	if !s.roundWorkActive() && s.running() == nil {
		s.clearBenchmark()
		if s.speed != nil {
			s.speed.current, s.speed.opened = nil, nil
		}
		s.task.stage, s.resumeSource, s.failure = "prepare_candidate", nil, nil
		s.detailMu.Lock()
		s.requestedDetail = ""
		s.detailMu.Unlock()
	}
	s.engine, s.skipAutoModelAdopt = resolvedEngine, unmatched
	cand := pick(resolvedEngine == "", "", cmp.Or(resolvedModel, pick(modelName == "", s.model, "")))
	cm, ok := s.findModelAsset(cand)
	s.model = pick(cand != "" && ok && cm.Available && s.compatibleModel(cm), cand, "")
}
func (s *viewState) handleExtConnProbeResult(serviceID, modelName, engineName, endpoint string, ctxSize int64, gpuLayers *int, probe core.ExternalConnProbe) {
	if probe.Status != core.ExclusivityExternal {
		s.clearPendingExclusivity()
		s.applyServiceBenchmarkTarget(modelName, engineName)
		if serviceID != "" {
			s.pendingExclusivityMode, s.pendingExclusivityModel, s.pendingExclusivityEngine = "reuse", strings.TrimSpace(modelName), strings.TrimSpace(engineName)
		}
		s.openBenchmarksFlow()
		return
	}
	b := s.checkMemoryBudget(modelName, "", ctxSize, gpuLayers)
	s.extCheckDialog = extConnCheckDialogState{open: true, serviceID: serviceID, modelName: modelName, engineName: engineName, endpoint: endpoint, contextSize: ctxSize, gpuLayers: gpuLayers, probe: probe, memoryBudget: b, hasBudget: b.Known}
}
func (s *viewState) extConnCheckDialog() {
	d := s.extCheckDialog
	canDedicated := !d.hasBudget || d.memoryBudget.Enough
	alertDialogScaffold(&s.extCheckDialog.open, alertDialogSpec{
		Key: "ext-conn-check-dialog", Title: tr("services.ext_check.title"), WidthSpaces: 135,
		Body: func() {
			t := design.TokensOf()
			prettyText(trf("services.ext_check.desc", "port", strconv.Itoa(d.probe.Port))).Style(style.TextColor(t.Color.FgSecondary))
			if len(d.probe.Clients) > 0 {
				sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, 0, func() {
					verticalFadeScroll("ext-check-clients-scroll", 160, tr("services.ext_check.clients_label"), func() {
						vStack(t.Space.Rel.Atomic, func() {
							balancedText(tr("services.ext_check.clients_label")).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary))
							for _, cl := range d.probe.Clients {
								captionNum(cl)
							}
						})
					})
				}).Key("ext-check-clients-host")
			}
			if d.hasBudget {
				rem, est := fmt.Sprintf("%.1f", d.memoryBudget.RemainingGB), fmt.Sprintf("%.1f", d.memoryBudget.EstimatedGB)
				pick(canDedicated, func() {
					prettyText(trf("services.ext_check.memory_enough", "remaining", rem, "est", est)).Style(style.TextColor(t.Color.FgSecondary))
				}, func() {
					compactNotice(design.StateWarning, trf("services.ext_check.memory_insufficient", "remaining", rem, "est", est))
				})()
			}
		},
		Actions: func() {
			applyTarget := func(mode, excl string, ev *core.ExclusivityEvidence) {
				s.extCheckDialog.open = false
				if !d.autoStart {
					s.applyServiceBenchmarkTarget(d.modelName, d.engineName)
				}
				s.pendingExclusivityMode, s.pendingExclusivity, s.pendingExclusivityEvidence, s.pendingExclusivityServiceID, s.pendingExclusivityEndpoint, s.pendingExclusivityPID, s.pendingExclusivityModel, s.pendingExclusivityEngine = mode, excl, ev, strings.TrimSpace(d.serviceID), strings.TrimSpace(d.endpoint), d.servicePID, strings.TrimSpace(d.modelName), strings.TrimSpace(d.engineName)
				pick(d.autoStart, s.startBenchmark, s.openBenchmarksFlow)()
				s.notify()
			}
			button(tr("common.cancel")).OnClick(func() { s.extCheckDialog.open = false; s.notify() })
			outlineButton(tr("services.ext_check.action.benchmark_anyway")).OnClick(func() {
				applyTarget("reuse", core.ExclusivityExternal, core.InitialExclusivityEvidenceFromProbe(d.probe))
			})
			if canDedicated {
				primaryButton(tr("services.ext_check.action.dedicated_instance")).OnClick(func() { applyTarget("isolated", "", nil) })
			}
		},
	})
}

// --- Quit Dialog & Drawers Entry ---

func (s *viewState) quitAppNow() {
	pick(s.quitDialog.quitAppFn != nil, s.quitDialog.quitAppFn, mygo.App.Quit)()
}
func (s *viewState) handleWindowClose(e *mygo.CloseEvent) {
	if s.quitDialog.bypassClose || (s.ctx != nil && s.ctx.Err() != nil) || (s.service != nil && s.service.Closing()) || (s.minimizeToTray && !s.trayUnavailable && !s.quitDialog.appQuitting) || len(s.localStandaloneServices()) == 0 {
		return
	}
	if e != nil {
		e.PreventDefault()
	}
	s.quitDialog.open, s.quitDialog.quitApp = true, s.quitDialog.appQuitting
	s.notify()
	s.restoreAndFocusWindow()
}
func (s *viewState) requestTrayQuit() {
	s.runOnUI(func() {
		if s.service != nil {
			s.managedServices, s.engineState = s.service.ManagedServices(), s.service.Engine()
		}
		if len(s.localStandaloneServices()) == 0 {
			s.quitAppNow()
			return
		}
		s.quitDialog.open, s.quitDialog.quitApp = true, true
		s.restoreAndFocusWindow()
	})
}
func (s *viewState) confirmQuitWithServicePolicy(keepRunning bool) {
	if s.service != nil {
		s.service.SetKeepServicesOnShutdown(keepRunning)
	}
	quitApp := s.quitDialog.quitApp
	s.quitDialog.open, s.quitDialog.quitApp, s.quitDialog.bypassClose = false, false, true
	switch {
	case quitApp:
		s.quitAppNow()
	case s.quitDialog.closeWindow != nil:
		s.quitDialog.closeWindow()
	case s.win != nil:
		s.win.Close()
	}
}
func (s *viewState) quitServiceDialog() {
	if !s.quitDialog.open {
		s.quitDialog.quitApp = false
	}
	alertDialogScaffold(&s.quitDialog.open, alertDialogSpec{
		Key: "quit-service-confirm-dialog", Title: tr("services.quit_dialog.title"), WidthSpaces: 135,
		Body: func() {
			active := s.localStandaloneServices()
			msg := pick(len(active) == 1, trf("services.quit_dialog.message", "model", pick(len(active) > 0, func() string { return s.serviceModelTitle(active[0]) }, func() string { return "" })()), trf("services.quit_dialog.message_multi", "count", max(1, len(active))))
			prettyText(msg).Style(style.TextColor(design.TokensOf().Color.FgSecondary))
		},
		Actions: func() {
			button(tr("common.cancel")).OnClick(func() {
				s.quitDialog.open, s.quitDialog.quitApp, s.quitDialog.appQuitting = false, false, false
				s.notify()
			})
			dangerButton(tr("services.quit_dialog.stop_all_and_quit")).OnClick(func() { s.confirmQuitWithServicePolicy(false); s.notify() })
			primaryButton(tr("services.quit_dialog.keep_and_quit")).OnClick(func() { s.confirmQuitWithServicePolicy(true); s.notify() })
		},
	})
}
func (s *viewState) serviceDrawersAndDialogs() {
	s.serviceUsageDrawer()
	s.serviceParamsDrawer()
	s.deletePresetDialog()
	s.quitServiceDialog()
	s.extConnCheckDialog()
	s.processCloseDialog()
	s.magpieConnectDialog()
}
