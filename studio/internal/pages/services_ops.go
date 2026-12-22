package pages

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	sy "github.com/egoist/mygo/style"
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

func asApiErr(err error) (e *core.ApiError) { errors.As(err, &e); return }
func svcAct(st string) bool                 { return st == "running" || st == "starting" }
func runAsyncUI[T any](s *viewState, ctx context.Context, work func(context.Context) T, onUI func(T)) {
	c := cmp.Or(ctx, context.Background())
	go func() { r := work(c); callIf(c.Err() == nil, func() { s.runOnUI(func() { onUI(r) }) }) }()
}
func (s *viewState) captureServiceStateSnapshot() serviceStateSnapshot {
	s.snapshotMu.Lock()
	defer s.snapshotMu.Unlock()
	return serviceStateSnapshot{atomic.AddUint64(&s.snapshotSeq, 1), s.service.RecentServices(), s.service.ExitedServiceNotices(), s.service.ManagedServices(), s.service.CurrentServiceMemorySummary(), s.service.Engine(), s.service.GatewayStatus()}
}
func (s *viewState) applyServiceStateSnapshot(sn serviceStateSnapshot) {
	callIf(sn.seq > s.appliedSnapshotSeq, func() {
		prev := s.managedServices
		s.appliedSnapshotSeq, s.recentServices, s.managedServices, s.memorySummary, s.engineState, s.gatewayStatus = sn.seq, sn.presets, sn.managed, sn.summary, sn.engine, sn.gateway
		s.syncExitedNotices(sn.notices)
		s.pruneStoppedManagedDiscovery(prev, sn.managed)
	})
}
func (s *viewState) bumpServiceSnapshotSeq() {
	s.appliedSnapshotSeq = atomic.AddUint64(&s.snapshotSeq, 1)
}
func (s *viewState) effectiveManagedServices() []core.EngineState {
	return s.activeRuntimeSlice().Services
}
func (s *viewState) activeManagedServices() []core.EngineState {
	return keepWhere(s.effectiveManagedServices(), func(st svcES) bool { return engineLocked(st.State) })
}
func (s *viewState) activeStandaloneServices() []core.EngineState {
	return svcSAOnly(s.effectiveManagedServices())
}
func (s *viewState) localStandaloneServices() []svcES {
	return svcSAOnly(core.LocalRuntimeServices(s.managedServices, s.engineState))
}
func svcSAOnly(all []svcES) []svcES {
	return keepWhere(all, func(e svcES) bool { return e.Origin == core.EngineOriginStandalone && svcAct(e.State) })
}
func engineLocked(st string) bool { return svcAct(st) || st == "stopping" }
func loopbackEndpoint(r string) string {
	return pick(isLoopbackURL(r), r, l10n.TR("engine.endpoint.non_local"))
}
func isLoopbackURL(r string) bool { _, l, _ := parseServiceHTTPURL(r, true); return l }
func serviceWebUIInfo(st core.EngineState) (string, bool, string) {
	u, ok := serviceLocalURL(st)
	return webUIInfoForURL(st, u, ok)
}
func (s *viewState) filterActiveExitNotices(ns []svcEN) []svcEN {
	return keepWhere(ns, func(n svcEN) bool {
		return !n.Dismissed && !s.dismissingAllNotices && (n.ID == "" || !s.dismissingNoticeIDs[n.ID])
	})
}
func (s *viewState) effectiveExitedNotices() []core.ServiceExitNotice {
	return s.filterActiveExitNotices(s.activeRuntimeSlice().ExitNotices)
}
func (s *viewState) startMagpieConnect() { s.probeMagpieStatus(true) }
func (s *viewState) copyUsageText(t string) {
	s.copyToClipboardKeys(t, "services.usage.toast.copied", "services.usage.toast.copy_failed")
}
func (s *viewState) svcCp(v, k string) func() {
	return func() { s.copyToClipboardKeys(v, k, "services.usage.toast.copy_failed") }
}
func (s *viewState) startFromPresetWithRestart(p core.ServicePreset, id string) {
	s.launchOrRestartService(s.startRequestFromPreset(p), id)
}
func (s *viewState) upsertRecentServiceLocal(p core.ServicePreset) {
	s.recentServices = upsertServicePresetSlice(s.recentServices, p)
}
func (s *viewState) serviceStopEnabled(st core.EngineState, run bool) bool {
	return s.activeRuntimeSlice().Online && !run && !s.busy && !s.newTaskPending && svcAct(st.State)
}
func (s *viewState) stopEnabled(act, run bool) bool {
	return act && !run && !s.busy && !s.newTaskPending && svcAct(s.engineState.State)
}
func isCurrentGatewayTarget(st core.GatewayStatus, k string) bool {
	return k != "" && st.CurrentTarget != nil && st.CurrentTarget.TargetKey == k
}
func gatewayHasRoute(st core.GatewayStatus, k string) bool {
	return k != "" && slices.ContainsFunc(st.Routes, func(r core.GatewayRoute) bool { return r.TargetKey == k })
}
func normalizeOpenAIBaseURL(ep string) string {
	t := strings.TrimRight(trim(ep), "/")
	return pick(t == "" || strings.HasSuffix(t, "/v1"), t, t+"/v1")
}
func formatTimestampShort(r string) string {
	t := trim(r)
	return pick(len(t) >= 19 && strings.Contains(t, "T"), strings.ReplaceAll(t[:min(19, len(t))], "T", " "), t)
}
func cloneIntPtrUI(v *int) (o *int) { callIf(v != nil, func() { c := *v; o = &c }); return }
func (s *viewState) syncExitedNotices(ns []core.ServiceExitNotice) {
	s.exitedNotices, s.exitedNotice = s.filterActiveExitNotices(ns), nil
	callIf(len(s.exitedNotices) > 0, func() { c := s.exitedNotices[0]; s.exitedNotice = &c })
}
func (s *viewState) appendExitedNotice(n core.ServiceExitNotice) {
	if !n.Dismissed {
		s.syncExitedNotices(append([]svcEN{n}, slices.DeleteFunc(slices.Clone(s.exitedNotices), func(e svcEN) bool { return (e.ID != "" && e.ID == n.ID) || e.Dismissed })...))
	}
}
func (s *viewState) removeExitedNotice(id string) {
	s.syncExitedNotices(pick(id == "", ([]svcEN)(nil), slices.DeleteFunc(slices.Clone(s.exitedNotices), func(n svcEN) bool { return n.ID == id })))
}
func (s *viewState) applyServicesStateEvent(svcs []core.EngineState, eid uint64) {
	prev := s.managedServices
	s.managedServices = svcs
	s.pruneStoppedManagedDiscovery(prev, svcs)
	setIf(&s.engineState, len(svcs) > 0, orDefault(svcs, nil))
	callIf(len(svcs) == 0 && s.service != nil, func() { s.engineState = s.service.Engine() })
	s.runtimeRead.guard.PatchLocalServices(svcs, s.engineState, eid)
	callIf(s.service != nil, func() { s.memorySummary = s.service.CurrentServiceMemorySummary() })
}
func (s *viewState) pruneStoppedManagedDiscovery(prev, next []svcES) {
	if len(s.discovery.Services) == 0 || len(prev) == 0 {
		return
	}
	ps, us := [2]map[int64]bool{{}, {}}, [2]map[string]bool{{}, {}}
	for i, list := range [2][]svcES{prev, next} {
		for _, st := range keepWhere(list, func(st svcES) bool { return st.State == "running" }) {
			u, ok := serviceLocalURL(st)
			ps[i][st.Pid], us[i][trim(st.Endpoint)], us[i][pick(ok, u, "")] = true, true, true
		}
	}
	delete(us[0], "")
	s.discovery.Services = svcFilterMap(s.discovery.Services, func(d inferyard.DiscoveredService) (inferyard.DiscoveredService, bool) {
		d.Endpoints = keepWhere(d.Endpoints, func(ep inferyard.DiscoveredEndpoint) bool { return !(us[0][trim(ep.URL)] && !us[1][trim(ep.URL)]) })
		return d, !(d.PID > 0 && ps[0][d.PID] && !ps[1][d.PID]) && len(d.Endpoints) > 0
	})
}
func serviceKey(st core.EngineState) string {
	m, e := cmp.Or(trim(st.ModelName), displayName(st.Model)), cmp.Or(trim(st.EngineName), st.Family)
	return cmp.Or(trim(st.ServiceID), pick(m != "" || e != "", core.ServiceIDFor(m, e), "default-service"))
}
func (s *viewState) serviceModelTitle(st core.EngineState) string {
	return cmp.Or(trim(st.ModelName), displayName(st.Model), displayName(s.startup.ModelPath), displayName(st.Candidate), tr("engine.card.title"))
}
func serviceEngineTitle(st core.EngineState) string {
	return cmp.Or(trim(st.EngineName), engineFamilyTitle(st.Family, st.Adapter), displayName(st.Executable))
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
	raw := trim(st.Endpoint)
	if raw == "" || isLoopbackURL(raw) {
		return pick(raw != "", raw, pick(st.Port > 0, "http://127.0.0.1:"+strconv.Itoa(st.Port), "")), raw != "" || st.Port > 0
	}
	u, _, wild := parseServiceHTTPURL(raw, false)
	p := pick(wild, func() string { return cmp.Or(u.Port(), pick(st.Port > 0, strconv.Itoa(st.Port), "")) }, func() string { return "" })()
	return pick(p != "", func() string { return u.Scheme + "://" + net.JoinHostPort("127.0.0.1", p) }, func() string { return "" })(), p != ""
}
func serviceEndpointDisplay(st core.EngineState) (string, bool) {
	raw := trim(st.Endpoint)
	_, loop, wild := parseServiceHTTPURL(raw, true)
	return pick(loop || wild, raw, pick(st.Port > 0, "http://"+net.JoinHostPort(pick(st.LANAccess, "0.0.0.0", "127.0.0.1"), strconv.Itoa(st.Port)), "")), loop || wild || st.Port > 0
}
func (s *viewState) copyServiceEndpoint(st core.EngineState) {
	t, ok := serviceEndpointDisplay(st)
	callIf(ok, func() { s.copyToClipboardKeys(t, "engine.toast.endpoint_copied", "engine.toast.endpoint_copy_failed") })
}
func (s *viewState) markServiceExpanded(k string) {
	callIf(k != "", func() { setMap(&s.expandedServices, k, true) })
}
func (s *viewState) findManagedServiceByID(id string) (core.EngineState, bool) {
	return findOne(s.effectiveManagedServices(), func(st svcES) bool { return st.ServiceID == id || serviceKey(st) == id })
}
func (s *viewState) findRunningServiceByModelEngine(m, e string) (core.EngineState, bool) {
	return findOne(s.activeManagedServices(), func(st svcES) bool {
		return ((st.ModelName != "" && st.ModelName == m) || displayName(st.Model) == m) && (e == "" || st.EngineName == "" || st.EngineName == e)
	})
}
func (s *viewState) svcStopCall(id string, byID func(string) (svcES, *core.ApiError), fb func() (svcES, *core.ApiError), msg func(svcES, *core.ApiError) string) {
	if s.service == nil {
		return
	}
	id = trim(id)
	s.workWithRefresh(refreshCore, func() (string, *core.ApiError) {
		st, err := pick(id != "", func() (svcES, *core.ApiError) { return byID(id) }, fb)()
		return msg(st, err), err
	})
}
func (s *viewState) stopManagedServiceByID(id string) {
	if s.remoteView() {
		s.stopRemoteManagedServiceByID(id)
		return
	}
	okM := l10n.TR("models.serve.toast.stopping")
	s.svcStopCall(id, s.service.StopManagedService, s.stopEngineCall, func(_ svcES, e *core.ApiError) string { return pick(e != nil, "", okM) })
}
func (s *viewState) runOrphanAction(id string, disc bool) {
	byID, fb := pick(disc, s.service.DiscardOrphanService, s.service.StopOrphanService), pick(disc, s.service.DiscardOrphanRecord, s.service.StopOrphanEngine)
	k1, k2, k3 := l10n.TR("engine.orphan.discarded"), l10n.TR("engine.orphan.stopped_cleared"), l10n.TR("engine.orphan.stop_requested")
	s.svcStopCall(id, byID, fb, func(st svcES, _ *core.ApiError) string { return pick(disc, k1, pick(st.State == "stopped", k2, k3)) })
}
func (s *viewState) openServiceLog(svc core.EngineState) {
	svcIf(s.remoteView(), func() { s.openRemoteServiceLog(s.activeNodeID(), svc) }, func() {
		lp := trim(svc.LogPath)
		s.serviceLogTargetID = svc.ServiceID
		callIf(lp == "" && s.service != nil && svc.ServiceID != "", func() { st, ok := s.service.ManagedService(svc.ServiceID); setIf(&lp, ok, trim(st.LogPath)) })
		callIf(lp != "", func() { s.openEngineCardLog(lp) })
	})
}
func (s *viewState) markStandalonePreparing(req core.StandaloneStartRequest) {
	s.standalone.drawerOpen, s.serviceParams.open, s.standalone.lastModel = false, false, req.Model
	s.standalone.setPreparing(req.Model, true)
	setMap(&s.standalone.lastParams, req.Model, standaloneAttempt{engine: req.Engine, context: req.ContextSize})
	s.standalone.setLastError(req.Model, nil)
}
func (s *viewState) launchOrRestartService(req core.StandaloneStartRequest, restartID string) {
	orig, nodeID, stopID := s.selected, pick(s.remoteView(), s.activeNodeID(), ""), trim(restartID)
	if nodeID == "" {
		s.refreshDrawerMemorySnapshotSync()
		if b, _, _ := s.estimateLocalMemoryBudgetWithFactor(req.Model, req.Engine, req.ContextSize, req.GPULayers, core.ExtraArgsKVFactor(s.serviceParamsEngineFamily(req.Engine), req.ExtraArgs)); b.Known && !b.Enough {
			s.failure, s.failurePage = &core.ApiError{Code: "insufficient_memory", Message: l10n.TRf("core.engine.err.insufficient_memory", "required", svcFmt("%.1f", b.EstimatedGB), "remaining", svcFmt("%.1f", b.RemainingGB))}, orig
			return
		}
	}
	if ex, ok := s.findRunningServiceByModelEngine(req.Model, req.Engine); stopID == "" && ok {
		stopID = trim(ex.ServiceID)
	}
	if stopID == "" || (nodeID == "" && s.service == nil) {
		s.launchStandaloneOnPage(orig, nodeID, req)
		return
	}
	s.markStandalonePreparing(req)
	if nodeID != "" {
		s.stopRemoteServiceOnPageThen(orig, nodeID, stopID, func() { s.launchStandaloneOnPage(orig, nodeID, req) })
		return
	}
	runAsyncUI(s, s.ctx, func(c context.Context) *core.ApiError {
		sc, cancel := context.WithTimeout(c, 15*time.Second)
		defer cancel()
		return s.service.StopManagedServiceAndWait(sc, stopID)
	}, func(err *core.ApiError) {
		if err != nil {
			s.standalone.clearPreparingForNode(core.LocalNodeID, s.activeNodeID())
			callIf(s.activeNodeID() == core.LocalNodeID, func() { s.failure, s.failurePage = err, orig })
			return
		}
		s.managedServices, s.engineState = s.service.ManagedServices(), s.service.Engine()
		s.launchStandaloneOnPage(orig, "", req)
	})
}
func (s *viewState) launchStandaloneRequest(req core.StandaloneStartRequest) {
	s.launchStandaloneOnPage(s.selected, pick(s.remoteView(), s.activeNodeID(), ""), req)
}
func (s *viewState) launchStandaloneOnPage(orig, nodeID string, req core.StandaloneStartRequest) {
	if nodeID != "" {
		s.launchRemoteStandaloneRequestOnPage(orig, nodeID, req)
		return
	}
	s.markStandalonePreparing(req)
	if s.service == nil {
		s.standalone.setPreparing(req.Model, false)
		return
	}
	c := cmp.Or(s.ctx, context.Background())
	go func() {
		st, err := s.service.StartStandalone(c, req)
		callIf(c.Err() == nil, func() {
			snap := s.captureServiceStateSnapshot()
			s.runOnUI(func() {
				s.standalone.setPreparingForNode(core.LocalNodeID, req.Model, false, s.activeNodeID())
				s.applyServiceStateSnapshot(snap)
				if s.activeNodeID() == core.LocalNodeID && err != nil {
					s.standalone.setLastErrorForTarget(req.Model, core.LocalNodeID, req.Engine, err)
					s.standalone.bannerRepairTarget, s.failure, s.failurePage = standaloneRepairTarget{core.LocalNodeID, req.Model, req.Engine}, err, orig
				} else if s.activeNodeID() == core.LocalNodeID {
					s.standalone.setLastError(req.Model, nil)
					s.standalone.bannerRepairTarget = standaloneRepairTarget{}
					s.markServiceExpanded(serviceKey(st))
					s.enqueueStatusToast(l10n.TR("models.serve.toast.started"))
				}
			})
		})
	}()
}
func (s *viewState) eligibility(n string) core.EngineEligibility {
	e := s.checks.Engines[n]
	e.State = cmp.Or(e.State, core.EngineCheckUnknown)
	return e
}
func (s *viewState) preflightReady() bool {
	p := s.progress
	return p != nil && pick(s.localEngine() != nil || s.selectedEngineAsset() != nil, s.ready.Workspace.Initialized, (p.DevicePreflight.Status == "ok" && p.DevicePreflight.Path != nil && p.NextAction != "device_check") || (s.ready.Workspace.Initialized && s.skipsLegacyDevicePreflight() && p.DevicePreflight.Status == "missing"))
}
func (s *viewState) handleExitNoticeAction(n svcEN, edit bool) {
	name, ps, st := trim(n.PresetName), s.lookupServicePresets(n.Model, n.Engine), svcES{ContextSize: n.ContextSize, LANAccess: n.LANAccess, GPULayers: n.GPULayers, Threads: n.Threads, ExtraArgs: n.ExtraArgs}
	p, ok := findOne(ps, func(p svcSP) bool { return name == "" && presetMatchesServiceState(p, st, n.RequestedPort) })
	setIf(&name, ok, p.PresetName)
	pr := svcSP{PresetName: name, Model: n.Model, Engine: n.Engine, Port: n.RequestedPort, LANAccess: n.LANAccess, ContextSize: n.ContextSize, GPULayers: cloneIntPtrUI(n.GPULayers), Threads: cloneIntPtrUI(n.Threads), ExtraArgs: append([]string(nil), n.ExtraArgs...)}
	if !edit {
		s.launchOrRestartService(s.startRequestFromPreset(pr), "")
		return
	}
	fp, fOK := findOne(ps, func(p svcSP) bool { return trim(p.PresetName) == name })
	setIf(&pr.Formal, fOK && engineSupportsFormalMode(s.serviceParamsEngineFamily(n.Engine)), fp.Formal)
	s.openServiceParamsDrawerForPreset(pr)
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
	setD := func(on bool) {
		setIf(&s.dismissingAllNotices, id == "", on)
		svcIf(id != "" && on, func() { setMap(&s.dismissingNoticeIDs, id, true) }, func() { delete(s.dismissingNoticeIDs, id) })
	}
	setD(true)
	orig := s.selected
	go func() {
		err := pick(id != "", func() error { return s.service.DismissExitedServiceNoticeByID(id) }, s.service.DismissExitedServiceNotice)()
		rest := pick(err != nil, s.service.ExitedServiceNotices, func() []svcEN { return nil })()
		fail := func() {
			s.syncExitedNotices(rest)
			s.failure, s.failurePage = cmp.Or(asApiErr(err), core.Err("internal_error")), orig
		}
		s.runOnUI(func() { setD(false); svcIf(err != nil, fail, s.bumpServiceSnapshotSeq) })
	}()
}
func (s *viewState) startRequestFromPreset(p core.ServicePreset) core.StandaloneStartRequest {
	f, ex := svcFormalMLX(s.serviceParamsEngineFamily(p.Engine), p.Formal, append([]string(nil), p.ExtraArgs...))
	return core.StandaloneStartRequest{PresetName: trim(p.PresetName), Model: p.Model, Engine: p.Engine, ContextSize: defaultServiceContextSize(p.ContextSize), Port: p.Port, LANAccess: p.LANAccess, GPULayers: cloneIntPtrUI(p.GPULayers), Threads: cloneIntPtrUI(p.Threads), ExtraArgs: ex, Formal: f}
}
func (s *viewState) requestDeleteRecentPreset(p svcSP) {
	dk := destructiveRequest{kind: string(destructiveDeletePreset), id: recentPresetUniqueID(p)}
	svcIf(trim(p.PresetName) == "", func() { s.deleteRecentPresets([]svcPK{recentPresetKey(p)}, true, "services.recent.toast.removed") }, func() { s.pendingDeletePreset, s.pendingDestructive = &p, dk })
}
func (s *viewState) deleteRecentPresets(keys []svcPK, single bool, toastKey string) {
	if len(keys) == 0 {
		return
	}
	rem, err, st := 0, error(nil), &s.serviceParams
	if s.service == nil {
		rem = s.removeActiveRecentPresetsLocal(keys)
	} else {
		k, nid := keys[0], s.activeNodeID()
		rem, err = pick(single && len(keys) == 1, func() (int, error) { return 1, s.service.DeleteNodeServicePreset(nid, k.Model, k.Engine, k.PresetName) }, func() (int, error) { return s.service.DeleteNodeServicePresets(nid, keys) })()
		if err != nil {
			callIf(single && asApiErr(err) != nil, func() { s.failure, s.failurePage = asApiErr(err), s.selected })
			s.enqueueErrorToast(l10n.TR("services.recent.toast.remove_failed"))
			return
		}
		s.refreshActiveRecentServicesCache()
		s.bumpServiceSnapshotSeq()
	}
	m, e, p := trim(st.model), trim(st.engine), trim(st.presetChoice)
	setIf(&st.open, st.open && st.mode == serviceParamsModePreset && slices.ContainsFunc(keys, func(k svcPK) bool { return m == k.Model && e == k.Engine && p == k.PresetName }), false)
	callIf(single || rem > 0, func() { s.enqueueStatusToast(pick(single, l10n.TR(toastKey), l10n.TRf(toastKey, "count", rem))) })
}
func (s *viewState) gatewayStatusSnapshot() core.GatewayStatus {
	gw, def := s.gatewayStatus, core.GatewayStatus{Port: core.LocalGatewayDefaultPort, BaseURL: svcFmt("http://127.0.0.1:%d/v1", core.LocalGatewayDefaultPort), CurrentModel: core.LocalGatewayCurrentModel}
	has := gw.BaseURL != "" || gw.Error != "" || len(gw.Routes) > 0 || gw.CurrentTarget != nil
	return pick(s.gatewayStatusFn != nil, s.gatewayStatusFn, pick(has, func() core.GatewayStatus { return gw }, pick(s.service != nil, func() core.GatewayStatus { return s.service.GatewayStatus() }, func() core.GatewayStatus { return def })))()
}
func (s *viewState) serviceGatewayTargetKey(rt core.NodeRuntimeSlice, st core.EngineState) string {
	if st.State != "running" {
		return ""
	}
	if rt.IsRemote {
		return pick(s.tunnelForService(rt.NodeID, st.ServiceID) != nil, core.GatewayTargetKeyTunnel(rt.NodeID, st.ServiceID), "")
	}
	port := st.Port
	if raw, ok := serviceLocalURL(st); port <= 0 && ok {
		u, err := url.Parse(raw)
		callIf(err == nil, func() { port, _ = strconv.Atoi(u.Port()) })
	}
	return core.GatewayTargetKeyLocal(st.ServiceID, port)
}
func (s *viewState) setCurrentGatewayTarget(tk string) {
	k := trim(tk)
	callIf(k != "" && ((s.setCurrentGatewayFn != nil && s.setCurrentGatewayFn(k)) || (s.setCurrentGatewayFn == nil && s.service != nil && s.service.SetCurrentGatewayTarget(k))), func() {
		callIf(s.setCurrentGatewayFn == nil, func() { s.gatewayStatus = s.service.GatewayStatus() })
		s.enqueueStatusToast(l10n.TR("services.magpie.toast.current_updated"))
	})
}
func (s *viewState) effectiveMagpieGatewayURL(st core.MagpieStatus) string {
	gw := s.gatewayStatusSnapshot()
	return pick(trim(st.GatewayError) != "" || trim(gw.Error) != "", "", cmp.Or(trim(st.GatewayBaseURL), trim(gw.BaseURL), svcFmt("http://127.0.0.1:%d/v1", core.LocalGatewayDefaultPort)))
}
func (s *viewState) probeMagpieStatus(open bool) {
	if mp := &s.magpie; !mp.detecting {
		mp.detecting, mp.openFailed, mp.seq = true, false, mp.seq+1
		seq, det := mp.seq, s.detectMagpieFn
		callIf(det == nil && s.service != nil, func() { det = s.service.DetectMagpie })
		callIf(det == nil, func() { det = core.DetectMagpie })
		runAsyncUI(s, s.ctx, det, func(st core.MagpieStatus) {
			callIf(mp.seq == seq, func() { mp.detecting, mp.lastStatus, mp.dialogOpen = false, st, mp.dialogOpen || open })
		})
	}
}
func (s *viewState) svcOpenMagpie(rawURL, okK, errK string, track bool) func() {
	return func() {
		raw := trim(rawURL)
		if u, err := url.Parse(raw); err != nil || (u.Scheme != "magpie" && (u.Scheme != "https" || u.Host == "")) {
			return
		}
		done := func(err error) {
			setIf(&s.magpie.openFailed, track, err != nil)
			pick(err != nil, s.enqueueErrorToast, s.enqueueStatusToast)(l10n.TR(pick(err != nil, errK, okK)))
			s.notify()
		}
		svcIf(s.openExternalFn != nil, func() { done(s.openExternalFn(raw)) }, func() { ui.Current().OpenURLThen(raw, done) })
	}
}
func (s *viewState) renderMagpieConnectTrigger(kp, lbl string) {
	bo, st := design.ButtonOutline, s.act(s.startMagpieConnect)
	svcIf(s.magpie.detecting && !s.magpie.dialogOpen, func() { secondaryActionButton(lbl, true).Key(kp + "-busy").Style(svcNoShr).Disabled(true) }, func() { leadingIconButton(bo, magpieBrandIcon, lbl).Key(kp).Style(svcNoShr).OnClick(st) })
}
func (s *viewState) serviceCopyRow(rk, lbl, val, hint, bk, tip, aria string, sz float32, lc sy.Color, onCopy func()) {
	t := design.TokensOf()
	g, c, ty, m := t.Space.Rel, t.Color, t.Type, sy.Font("monospace")
	txtCol := svcDo(func() { svcTxt(lbl, ty.ShellLabel, lc, svcOneLine) }, func() { svcTxt(nonEmptyOrMissing(val), sz, c.FgPrimary, m, svcTNum, svcMin0).Selectable() })
	btnFn := func() {
		b := svcWrap(cardGhostIconButton(remixicon.Copy, tip).Disabled(trim(val) == "").OnClick(onCopy), bk, nil)
		callIf(aria != "", func() { b.Label(aria) })
	}
	svcV(g.Atomic, func() { svcH(g.Tight, func() { vGrow(g.Atomic, txtCol) }, btnFn) }, svcFn(hint != "", func() { prettyText(hint).Style(sy.TextColor(c.FgSecondary), sy.FontSize(ty.Caption)) })).Key(rk)
}
func (s *viewState) magpieConnectDialog() {
	title := tr("services.magpie.dialog.title")
	studioDialogWidth(&s.magpie.dialogOpen, design.DialogOptions{Label: title}, currentTheme().Space(132), func(panel ui.Element) {
		panel.Key("magpie-connect-dialog")
		t, st := design.TokensOf(), s.magpie.lastStatus
		g, in, c, ty, sc := t.Space.Rel, t.Space.Inset, t.Color, t.Type, design.StateScale(svcSS)
		gwErr, hasM, gwURL := trim(st.GatewayError), st.Installed || st.Running, s.effectiveMagpieGatewayURL(st)
		ready, badU := gwErr == "" && st.ProviderConfigured && st.ProviderEnabled && st.ProviderURLMatches && st.ProviderCurrentExposed, st.ProviderConfigured && (!st.ProviderURLMatches || !st.ProviderCurrentExposed)
		impLink, cliCmd := pick(gwErr == "" && gwURL != "", cmp.Or(trim(st.ImportDeepLink), core.MagpieImportDeepLink(gwURL)), ""), pick(gwErr == "" && gwURL != "", cmp.Or(trim(st.CLICommand), core.MagpieCLICommand(gwURL)), "")
		bk := pick(gwErr != "", "services.magpie.status.gateway_unavailable", pick(!hasM, "services.magpie.status.not_found", pick(ready, "services.magpie.status.ready", pick(st.ProviderConfigured && !st.ProviderEnabled, "services.magpie.status.provider_disabled", pick(badU, "services.magpie.status.needs_update", "services.magpie.status.needs_connect")))))
		sk := pick(gwErr != "", "services.magpie.step2.gateway_unavailable", pick(!hasM, "services.magpie.step2.after_download", pick(ready, "services.magpie.step2.ready", pick(st.ProviderConfigured && !st.ProviderEnabled, "services.magpie.step2.disabled", pick(badU, pick(!st.ProviderURLMatches, "services.magpie.step2.update", "services.magpie.step2.missing_current"), "services.magpie.step2.connect")))))
		skK, icoA, rLbl, rAct, det := pick(gwErr != "" || !hasM || (st.ProviderConfigured && !ready), svcSW, pick(ready, svcSS, svcSI)), sy.Of(sy.Width(20), sy.Height(20), svcNoShr, sy.TextColor(c.FgPrimary)), tr("services.magpie.action.recheck"), s.act(func() { s.probeMagpieStatus(false) }), s.magpie.detecting
		icoFn, titF, recF := func() { ui.Icon(magpieBrandIcon()).Style(icoA) }, svcDo(func() { heading(title, 2) }, func() { smBadge(tr(bk), skK, badgeSoft) }), func() { refreshIconButton(rLbl, det).Key("magpie-recheck").Disabled(det).OnClick(rAct) }
		boxF, wrapF := func() { brandIconBox(32, t.Radius.SM, icoFn) }, func() { hWrap(g.Tight, titF).Style(svcGrow0) }
		body := func() {
			step := func(num string, done bool, txt string) {
				fg, tc, as := pick(done, sc.Fg, c.FgSecondary), pick(done, c.FgPrimary, c.FgSecondary), []sy.Attr{sy.Radius(t.Radius.Full), sy.Background(pick(done, sc.SubtleBg, brandIconTileBg()))}
				dot := pick(done, func() { design.Icon(remixicon.Check).Style(sy.Width(12), sy.Height(12), sy.TextColor(fg)) }, func() { svcTxt(num, ty.Caption, fg, sy.FontWeight(600), svcTNum) })
				svcH(g.Tight, func() { centerBox(20, 20, dot).Style(pick(done, as, svcHCBorder(as, c.BorderDefault))...) }, func() { prettyText(txt).Style(sy.FontSize(ty.Body), sy.TextColor(tc), svcGrow0) })
			}
			s1 := pick(!hasM, tr("services.magpie.step1.missing"), pick(trim(st.Version) != "", trf("services.magpie.step1.found_version", "version", trim(st.Version)), tr("services.magpie.step1.found")))
			svcV(g.Tight, func() { step("1", hasM, s1) }, func() { step("2", ready, tr(sk)) }, func() { step("3", false, tr("services.magpie.step3.use_current")) }).Key("magpie-steps")
			svcIf(gwErr != "", func() { compactNotice(svcSW, trf("services.magpie.dialog.gateway_unavailable_hint", "error", gwErr)) }, func() {
				sunkenColumn(in.NestedY, in.NestedX, g.Tight, func() {
					s.serviceCopyRow("magpie-gw-row", tr("services.magpie.gateway_label"), gwURL+" · "+core.LocalGatewayCurrentModel, "", "magpie-copy-gw", tr("services.magpie.action.copy_gateway"), "", ty.Body, c.FgSecondary, s.svcCp(gwURL, "services.magpie.toast.gateway_copied"))
					cardDivider()
					svcV(g.Atomic, func() { svcTxt(tr("services.magpie.cli_label"), ty.ShellLabel, c.FgSecondary, svcOneLine) }, func() {
						renderStudioCommandStrip(studioCommandStripOptions{
							Key:       "magpie-cli",
							Command:   cliCmd,
							Lang:      "sh",
							CopyLabel: tr("services.magpie.action.copy_cmd"),
							OnCopy:    func(text string) { s.copyToClipboardKeys(text, "services.magpie.toast.cmd_copied", "common.toast.copy_failed") },
						})
					}).Key("magpie-cli-row")
				}).Key("magpie-info-box")
				callIf(s.magpie.openFailed, func() { compactNotice(svcSW, tr("services.magpie.dialog.open_failed_hint")) })
			})
		}
		ftr := func() {
			button(tr("common.close")).Key("magpie-close").OnClick(s.act(func() { s.magpie.dialogOpen = false }))
			callIf(gwErr == "" && impLink != "", func() {
				openImp, dlA, pr, pL := s.svcOpenMagpie(impLink, "services.magpie.toast.opened", "services.magpie.toast.open_failed", true), s.svcOpenMagpie(core.MagpieWebsiteURL, "services.magpie.toast.website_opened", "services.magpie.toast.website_failed", false), design.ButtonPrimary, tr(pick(badU, "services.magpie.action.update", pick(st.ProviderConfigured, "services.magpie.action.reopen", "services.magpie.action.connect")))
				svcIf(!hasM, func() {
					outlineButton(tr("services.magpie.action.try_open")).Key("magpie-try-open").OnClick(openImp)
					trailingIconButton(pr, tr("services.magpie.action.download"), remixicon.ArrowUpRight).Key("magpie-download").OnClick(dlA)
				}, func() { leadingIconButton(pr, magpieBrandIcon, pL).Key("magpie-primary").OnClick(openImp) })
			})
		}
		design.DialogScrollScaffold("dlg-scroll-magpie-connect", func() { svcH(g.Group, boxF, wrapF, recF) }, body, ftr)
	})
}
func (s *viewState) openServiceUsageDrawer(ep, m, e string) {
	su := &s.serviceUsage
	su.open, su.external, su.testing, su.testResult, su.baseURL, su.model, su.engine, su.tab, su.testSeq = true, false, false, nil, normalizeOpenAIBaseURL(ep), trim(m), trim(e), cmp.Or(su.tab, "curl"), su.testSeq+1
}
func (s *viewState) openExternalServiceUsageDrawer(ep, m, e string) {
	s.openServiceUsageDrawer(ep, m, e)
	s.serviceUsage.external = true
}
func (s *viewState) serviceUsageDrawer() {
	drawer(&s.serviceUsage.open, drawerOptions{Title: tr("common.usage_examples"), Subtitle: s.serviceUsage.engine, Width: currentTheme().Space(140)}, func(_ ui.Element) {
		t, st := design.TokensOf(), &s.serviceUsage
		g, in, c, ty, mono, cpT := t.Space.Rel, t.Space.Inset, t.Color, t.Type, sy.Font("monospace"), tr("common.copy")
		st.tab = cmp.Or(st.tab, "curl")
		drawerScrollScaffold("service-usage-scroll", func() {
			vStack(g.Section, func() {
				sunkenColumn(in.NestedY, in.NestedX, g.Tight, func() {
					for i, r := range [][4]string{{"base-url", "services.usage.base_url", st.baseURL, ""}, {"model", "services.usage.model", st.model, ""}, {"api-key", "services.usage.api_key", serviceUsageDefaultAPIKey, tr("services.usage.api_key_hint")}} {
						svcDiv(i > 0)
						lbl, val := tr(r[1]), r[2]
						s.serviceCopyRow("service-usage-row-"+r[0], lbl, val, r[3], "", cpT, cpT+" "+lbl, ty.Body, c.FgTertiary, func() { s.copyUsageText(val) })
					}
				}).Key("service-usage-credentials")
				snip := buildUsageSnippet(st.tab, st.baseURL, st.model)
				segL, cpL, tabs, tabK, tabI := tr("services.usage.snippet_label"), tr("services.usage.copy_code"), []selectOpt{svcOpt("curl", tr("services.usage.tab.curl")), svcOpt("python", tr("services.usage.tab.python")), svcOpt("env", tr("services.usage.tab.env"))}, "usage-snippet-"+st.tab, max(0, slices.Index([]string{"curl", "python", "env"}, st.tab))
				codeLang := pick(st.tab == "python", "python", pick(st.tab == "env", "env", "sh"))
				codeTitle := tr("services.usage.tab." + st.tab)
				segF := func() { segmentedControl(segL, &st.tab, tabs) }
				pan := func() {
					s.studioCodeBlock(studioCodeBlockOptions{
						Key:       tabK,
						Title:     codeTitle,
						Lang:      codeLang,
						Code:      snip,
						CopyLabel: cpL,
						OnCopy:    s.copyUsageText,
						MinHeight: 220,
						MaxHeight: 340,
					}).Style(sizeHeightTransition())
				}
				svcV(g.Tight, func() { svcW(g.Tight, segF) }, func() { design.TabPanel("usage-snippet", tabI, 0, pan) })
				cardDivider()
				tTitle, tAct, tDis, tRun := tr("services.usage.test.title"), tr("services.usage.test.action"), st.testing || trim(st.baseURL) == "", s.act(func() {
					callIf(!st.testing && trim(st.baseURL) != "", func() {
						st.testing, st.testResult, st.testSeq = true, nil, st.testSeq+1
						seq, bu, m := st.testSeq, st.baseURL, st.model
						probe := pick(st.testProbeFn != nil, st.testProbeFn, pick(s.service != nil, func(c context.Context, u, m string) core.ServiceTestResult {
							return s.service.TestServiceEndpoint(c, u, m)
						}, core.TestServiceEndpoint))
						runAsyncUI(s, s.ctx, func(c context.Context) core.ServiceTestResult { return probe(c, bu, m) }, func(r core.ServiceTestResult) {
							callIf(st.testSeq == seq, func() { st.testing, st.testResult = false, &r })
						})
					})
				})
				svcCol("service-usage-test", g.Tight, func() {
					svcH(g.Tight, func() { heading(tTitle, 3).Style(svcGrow0) }, func() { primaryActionButton(tAct, st.testing).Disabled(tDis).OnClick(tRun) })
					vStack(g.Atomic, func() {
						if !st.testing && st.testResult == nil {
							return
						}
						sc, hl, rep, okR := c.Active, tr("services.usage.test.running"), "", false
						if r := st.testResult; !st.testing && r != nil {
							okR, sc, rep = r.OK, design.StateScale(pick(r.OK, svcSS, svcSD)), pick(r.OK, trim(r.Reply), "")
							hl = pick(r.OK, trf("services.usage.test.ok", "code", strconv.Itoa(r.StatusCode), "ms", strconv.FormatInt(r.LatencyMs, 10)), pick(r.StatusCode > 0, trf("services.usage.test.failed_status", "code", strconv.Itoa(r.StatusCode), "ms", strconv.FormatInt(r.LatencyMs, 10), "error", r.Error), trf("services.usage.test.failed", "error", r.Error)))
						}
						dotA, repTxt, tSt := []sy.Attr{sy.Width(8), sy.Height(8), sy.Radius(t.Radius.Full), svcNoShr, sy.Background(sc.Solid)}, pick(rep != "", trf("services.usage.test.reply", "reply", rep), ""), []sy.Attr{sy.Pretty(true), sy.FontWeight(sy.Weight(pick(okR, 700, 400))), svcGrow0, svcAttr(hasDigit(hl), svcTNum)}
						dot := pick(st.testing, func() { design.DotLoader(dots.PatternRadar, 14, sc.Solid, "") }, func() { svcBox("", nil, dotA...).Role(ui.RoleNone) })
						stFn := func() {
							txt := svcTxt(hl, ty.Caption, sc.Fg, tSt...).Key("service-usage-probe-status").Role(ui.RoleStatus)
							callIf(!st.testing && !okR, func() { txt.Selectable() })
						}
						svcCol(svcFmt("service-usage-probe-box-%d", st.testSeq), g.Atomic, svcDo(func() { svcH(g.Tight, dot, stFn) }, svcFn(repTxt != "", func() { svcTxt(repTxt, ty.Caption, c.FgSecondary, svcMin0).Selectable() })), sizeHeightTransition())
					}).Key("service-usage-probe-wrap").Style(sy.MinHeight(32), sizeHeightTransition())
				}, sizeHeightTransition())
				callIf(!st.external, func() {
					cardDivider()
					gwURL := s.effectiveMagpieGatewayURL(s.magpie.lastStatus)
					gwDown, cmd, mT, mA, mcL, uk := gwURL == "", cmp.Or(trim(s.magpie.lastStatus.CLICommand), core.MagpieCLICommand(gwURL)), tr("services.magpie.drawer.title"), tr("services.magpie.drawer.action"), tr("services.magpie.copy_cmd"), "usage-magpie-copy"
					subTxt, cpFn := pick(gwDown, tr("services.magpie.status.gateway_unavailable"), gwURL+" · "+core.LocalGatewayCurrentModel), func() { callIf(!gwDown && cmd != "", s.svcCp(cmd, "services.magpie.toast.cmd_copied")) }
					subF, mcB := func() {
						el := svcTxt(subTxt, ty.Caption, c.FgSecondary, svcMin0, svcAttr(!gwDown, mono))
						callIf(!gwDown, func() { el.Selectable() })
					}, func() { cardGhostIconButton(remixicon.Copy, mcL).Key(uk).Disabled(gwDown).OnClick(cpFn) }
					lCol, rBtn := svcDo(func() { heading(mT, 3).Style(svcMin0) }, subF), svcDo(mcB, func() { s.renderMagpieConnectTrigger("usage-magpie-connect", mA) })
					lF, rF := func() { vGrow(g.Atomic, lCol).Style(svcMin0) }, func() { hShrink(g.Tight, rBtn) }
					svcCol("service-usage-magpie", g.Atomic, func() { svcH(g.Tight, lF, rF) }, sizeHeightTransition())
				})
			})
		}, nil)
	})
}
func buildUsageSnippet(tab, baseURL, model string) string {
	baseURL, model = cmp.Or(trim(baseURL), "http://127.0.0.1:8080/v1"), cmp.Or(trim(model), "local-model")
	sq, js := func(r string) string { return "'" + strings.ReplaceAll(r, "'", `'\''`) + "'" }, func(v string) string {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		return pick(e.Encode(v) == nil, strings.TrimRight(b.String(), "\n"), `""`)
	}
	body := "{\n  \"model\": " + js(model) + ",\n  \"messages\": [\n    {\n      \"content\": \"Hello!\",\n      \"role\": \"user\"\n    }\n  ]\n}"
	return pick(tab == "python", svcFmt("from openai import OpenAI\n\nclient = OpenAI(\n    base_url=%s,\n    api_key=%s,\n)\n\nresp = client.chat.completions.create(\n    model=%s,\n    messages=[{\"role\": \"user\", \"content\": \"Hello!\"}],\n)\nprint(resp.choices[0].message.content)", js(baseURL), js(serviceUsageDefaultAPIKey), js(model)), pick(tab == "env", svcFmt("export OPENAI_BASE_URL=%s\nexport OPENAI_API_KEY=%s\nexport OPENAI_MODEL=%s", sq(baseURL), sq(serviceUsageDefaultAPIKey), sq(model)), svcFmt("curl %s \\\n  -H \"Content-Type: application/json\" \\\n  -H %s \\\n  -d %s", sq(baseURL+"/chat/completions"), sq("Authorization: Bearer "+serviceUsageDefaultAPIKey), sq(body))))
}
func (s *viewState) runExtConnProbe(ov, live func() svcEP, fb svcEP, id, m, e, ep string, pid, ctx int64, gpu *int) {
	if s.probingReuse || s.busy {
		return
	}
	done := func(p svcEP) {
		s.probingReuse = false
		s.handleExtConnProbeResult(id, m, e, ep, ctx, gpu, p)
		d := &s.extCheckDialog
		setIf(&d.servicePID, d.open, pid)
		callIf(!d.open && id != "", func() {
			s.pendingExclusivityServiceID, s.pendingExclusivityEndpoint, s.pendingExclusivityPID = id, ep, pid
		})
	}
	if ov != nil || s.service == nil || s.win == nil {
		done(pick(ov != nil, ov, pick(s.service == nil, func() svcEP { return fb }, live))())
		return
	}
	s.probingReuse, s.probeReuseSeq = true, s.probeReuseSeq+1
	seq, orig := s.probeReuseSeq, s.activeNodeID()
	runAsyncUI(s, nil, func(context.Context) svcEP { return live() }, func(p svcEP) { callIf(seq == s.probeReuseSeq && s.activeNodeID() == orig, func() { done(p) }) })
}
func (s *viewState) startBenchmarkForManagedService(svc core.EngineState) {
	mn, en := cmp.Or(trim(svc.ModelName), displayName(svc.Model)), trim(svc.EngineName)
	callIf(en == "" && svc.Family != "", func() {
		ms := keepWhere(s.activeRegistry().Engines, func(e svcEA) bool { return e.Family == svc.Family })
		setIf(&en, len(ms) == 1, orDefault(ms, nil).Name)
	})
	id, ep, fb := trim(svc.ServiceID), trim(svc.Endpoint), svcEP{Status: core.ExclusivityUnknown, Port: svc.Port}
	ov := pick(s.remoteView(), func() svcEP { return fb }, pick(s.probeServiceConnFunc != nil, func() svcEP { return s.probeServiceConnFunc(s.ctx, id) }, nil))
	s.runExtConnProbe(ov, func() svcEP { return s.service.ProbeServiceConnections(s.ctx, id) }, fb, id, mn, en, ep, svc.Pid, svc.ContextSize, svc.GPULayers)
}
func (s *viewState) startBenchmarkForDiscoveredService(svc inferyard.DiscoveredService, ep inferyard.DiscoveredEndpoint) {
	mn, u, pid, sv := cmp.Or(trim(orDefault(ep.Models, nil)), s.model), trim(ep.URL), int(svc.PID), s.service
	ov := pick(s.probeEndpointConnFunc != nil, func() svcEP { return s.probeEndpointConnFunc(s.ctx, u) }, nil)
	s.runExtConnProbe(ov, func() svcEP { return sv.ProbeEndpointConnections(s.ctx, u, pick(pid > 0, []int{pid}, nil)...) }, svcEP{Status: core.ExclusivityUnknown}, "", mn, "", u, svc.PID, 0, nil)
}
func (s *viewState) clearPendingExclusivity() {
	s.pendingExclusivity, s.pendingExclusivityModel, s.pendingExclusivityEngine, s.pendingExclusivityMode, s.pendingExclusivityServiceID, s.pendingExclusivityEndpoint, s.pendingExclusivityPID, s.pendingExclusivityEvidence = "", "", "", "", "", "", 0, nil
}
func (s *viewState) pendingExclusivityMatchesTarget() bool {
	return s.pendingExclusivityMode != "" && (s.pendingExclusivityModel == "" || trim(s.model) == trim(s.pendingExclusivityModel)) && (s.pendingExclusivityEngine == "" || trim(s.engine) == trim(s.pendingExclusivityEngine))
}
func (s *viewState) pendingExclusivityMatchesService(svc *core.EngineState) bool {
	if !s.pendingExclusivityMatchesTarget() || s.pendingExclusivityMode != "reuse" || svc == nil {
		return false
	}
	wid, wep := trim(s.pendingExclusivityServiceID), strings.TrimRight(trim(s.pendingExclusivityEndpoint), "/")
	return (wid == "" || trim(svc.ServiceID) == wid) && (wep == "" || strings.TrimRight(trim(svc.Endpoint), "/") == wep) && (s.pendingExclusivityPID <= 0 || svc.Pid == s.pendingExclusivityPID) && (s.pendingExclusivityEvidence == nil || s.pendingExclusivityEvidence.Port <= 0 || svc.Port <= 0 || svc.Port == s.pendingExclusivityEvidence.Port)
}
func (s *viewState) applyServiceBenchmarkTarget(mn, en string) {
	m, hm := s.findModelAsset(mn)
	unm := mn != "" && (!hm || !m.Available)
	rm, hasE := pick(mn != "" && !unm, m.Name, ""), en != "" && slices.ContainsFunc(s.activeRegistry().Engines, func(e svcEA) bool { return e.Name == en && s.isBenchmarkEngineUsable(e.Name) })
	re := pick(hasE, en, pick(en == "" && !unm && rm != "", func() string { return s.resolveCompatibleEngineForModel(rm) }, func() string { return "" })())
	callIf(s.speed != nil, func() { s.speed.selected, s.speed.sweep = false, false })
	callIf(!s.roundWorkActive() && s.running() == nil, func() {
		s.clearBenchmark()
		callIf(s.speed != nil, func() { s.speed.current, s.speed.opened = nil, nil })
		s.task.stage, s.resumeSource, s.failure = "prepare_candidate", nil, nil
		s.detailMu.Lock()
		s.requestedDetail = ""
		s.detailMu.Unlock()
	})
	s.engine, s.skipAutoModelAdopt = re, unm
	cand := pick(re == "", "", cmp.Or(rm, pick(mn == "", s.model, "")))
	cm, ok := s.findModelAsset(cand)
	s.model = pick(cand != "" && ok && cm.Available && s.compatibleModel(cm), cand, "")
}
func (s *viewState) handleExtConnProbeResult(id, mn, en, ep string, ctx int64, gpu *int, p core.ExternalConnProbe) {
	if p.Status != core.ExclusivityExternal {
		s.clearPendingExclusivity()
		s.applyServiceBenchmarkTarget(mn, en)
		if id != "" {
			s.pendingExclusivityMode, s.pendingExclusivityModel, s.pendingExclusivityEngine = "reuse", trim(mn), trim(en)
		}
		s.openBenchmarksFlow()
		return
	}
	b := s.checkMemoryBudget(mn, "", ctx, gpu)
	s.extCheckDialog = extConnCheckDialogState{open: true, serviceID: id, modelName: mn, engineName: en, endpoint: ep, contextSize: ctx, gpuLayers: gpu, probe: p, memoryBudget: b, hasBudget: b.Known}
}
func (s *viewState) extConnCheckDialog() {
	d, canDed := s.extCheckDialog, !s.extCheckDialog.hasBudget || s.extCheckDialog.memoryBudget.Enough
	bd := func() {
		t := design.TokensOf()
		g, in, c, ty, lbl, ck, rem, est := t.Space.Rel, t.Space.Inset, t.Color, t.Type, tr("services.ext_check.clients_label"), "ext-check-clients-host", svcFmt("%.1f", d.memoryBudget.RemainingGB), svcFmt("%.1f", d.memoryBudget.EstimatedGB)
		fg := sy.TextColor(c.FgSecondary)
		prettyText(trf("services.ext_check.desc", "port", strconv.Itoa(d.probe.Port))).Style(fg)
		list := func() {
			balancedText(lbl).Style(sy.FontWeight(sy.Bold), sy.FontSize(ty.Caption), sy.TextColor(c.FgPrimary))
			for _, cl := range d.probe.Clients {
				captionNum(cl)
			}
		}
		vf, okM, noM := func() { verticalFadeScroll("ext-check-clients-scroll", 160, lbl, func() { vStack(g.Atomic, list) }) }, trf("services.ext_check.memory_enough", "remaining", rem, "est", est), trf("services.ext_check.memory_insufficient", "remaining", rem, "est", est)
		callIf(len(d.probe.Clients) > 0, func() { sunkenColumn(in.NestedY, in.NestedX, 0, vf).Key(ck) })
		callIf(d.hasBudget, func() { svcIf(canDed, func() { prettyText(okM).Style(fg) }, func() { compactNotice(svcSW, noM) }) })
	}
	apply := func(mode, excl string, ev *core.ExclusivityEvidence) {
		s.extCheckDialog.open = false
		callIf(!d.autoStart, func() { s.applyServiceBenchmarkTarget(d.modelName, d.engineName) })
		s.pendingExclusivityMode, s.pendingExclusivity, s.pendingExclusivityEvidence, s.pendingExclusivityServiceID, s.pendingExclusivityEndpoint, s.pendingExclusivityPID, s.pendingExclusivityModel, s.pendingExclusivityEngine = mode, excl, ev, trim(d.serviceID), trim(d.endpoint), d.servicePID, trim(d.modelName), trim(d.engineName)
		pick(d.autoStart, s.startBenchmark, s.openBenchmarksFlow)()
		s.notify()
	}
	acts := func() {
		svcLblBtn(true, button, "common.cancel", false, s.act(func() { s.extCheckDialog.open = false }))
		svcLblBtn(true, outlineButton, "services.ext_check.action.benchmark_anyway", false, func() { apply("reuse", core.ExclusivityExternal, core.InitialExclusivityEvidenceFromProbe(d.probe)) })
		svcLblBtn(canDed, primaryButton, "services.ext_check.action.dedicated_instance", false, func() { apply("isolated", "", nil) })
	}
	alertDialogScaffold(&s.extCheckDialog.open, alertDialogSpec{Key: "ext-conn-check-dialog", Title: tr("services.ext_check.title"), WidthSpaces: 135, Body: bd, Actions: acts})
}
func (s *viewState) quitAppNow() {
	pick(s.quitDialog.quitAppFn != nil, s.quitDialog.quitAppFn, mygo.App.Quit)()
}
func (s *viewState) handleWindowClose(e *mygo.CloseEvent) {
	if s.quitDialog.bypassClose || (s.ctx != nil && s.ctx.Err() != nil) || (s.service != nil && s.service.Closing()) || (s.minimizeToTray && !s.trayUnavailable && !s.quitDialog.appQuitting) || len(s.localStandaloneServices()) == 0 {
		return
	}
	callIf(e != nil, func() { e.PreventDefault() })
	s.quitDialog.open, s.quitDialog.quitApp = true, s.quitDialog.appQuitting
	s.notify()
	s.restoreAndFocusWindow()
}
func (s *viewState) requestTrayQuit() {
	s.runOnUI(func() {
		callIf(s.service != nil, func() { s.managedServices, s.engineState = s.service.ManagedServices(), s.service.Engine() })
		svcIf(len(s.localStandaloneServices()) == 0, s.quitAppNow, func() { s.quitDialog.open, s.quitDialog.quitApp = true, true; s.restoreAndFocusWindow() })
	})
}
func (s *viewState) confirmQuitWithServicePolicy(keep bool) {
	callIf(s.service != nil, func() { s.service.SetKeepServicesOnShutdown(keep) })
	qa := s.quitDialog.quitApp
	s.quitDialog.open, s.quitDialog.quitApp, s.quitDialog.bypassClose = false, false, true
	svcIf(qa, s.quitAppNow, pick(s.quitDialog.closeWindow != nil, s.quitDialog.closeWindow, svcFn(s.win != nil, func() { s.win.Close() })))
}
func (s *viewState) serviceDrawersAndDialogs() {
	s.serviceUsageDrawer()
	s.serviceParamsDrawer()
	svcIf(destructiveKind(s.pendingDestructive.kind) == destructiveDeletePreset && s.pendingDeletePreset != nil, func() {
		p := *s.pendingDeletePreset
		k, tk, opt := recentPresetKey(p), pick(trim(p.PresetName) != "", "services.recent.toast.preset_deleted", "services.recent.toast.removed"), destructiveOption{kind: destructiveDeletePreset, id: recentPresetUniqueID(p), label: tr("services.recent.delete_preset.title"), confirmLabel: tr("services.recent.delete_preset.confirm"), prompt: trf("services.recent.delete_preset.prompt", "name", trim(p.PresetName), "model", recentPresetDisplayTitle(p.Model))}
		s.destructiveDialogModal(opt, s.act(func() { s.pendingDeletePreset = nil; s.deleteRecentPresets([]svcPK{k}, true, tk) }))
	}, func() { s.pendingDeletePreset = nil })
	setIf(&s.quitDialog.quitApp, !s.quitDialog.open, false)
	qBody := func() {
		act := s.localStandaloneServices()
		prettyText(pick(len(act) == 1, func() string { return trf("services.quit_dialog.message", "model", s.serviceModelTitle(act[0])) }, func() string { return trf("services.quit_dialog.message_multi", "count", max(1, len(act))) })()).Style(sy.TextColor(design.TokensOf().Color.FgSecondary))
	}
	qActs := func() {
		svcLblBtn(true, button, "common.cancel", false, s.act(func() { s.quitDialog.open, s.quitDialog.quitApp, s.quitDialog.appQuitting = false, false, false }))
		svcLblBtn(true, dangerButton, "services.quit_dialog.stop_all_and_quit", false, s.act(func() { s.confirmQuitWithServicePolicy(false) }))
		svcLblBtn(true, primaryButton, "services.quit_dialog.keep_and_quit", false, s.act(func() { s.confirmQuitWithServicePolicy(true) }))
	}
	alertDialogScaffold(&s.quitDialog.open, alertDialogSpec{Key: "quit-service-confirm-dialog", Title: tr("services.quit_dialog.title"), WidthSpaces: 135, Body: qBody, Actions: qActs})
	s.extConnCheckDialog()
	s.processCloseDialog()
	s.magpieConnectDialog()
}
