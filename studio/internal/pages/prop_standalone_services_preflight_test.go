package pages

import (
	"context"
	"maps"
	"slices"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"pgregory.net/rapid"
)

// INF-696-studio-pages-06: standaloneServeState preparing map and transient selections strictly isolated per node.
type standaloneNodeIsolationMachine struct {
	s       *viewState
	active  string
	modelBy map[string]map[string]bool
}

func (m *standaloneNodeIsolationMachine) init(_ *rapid.T) {
	m.s, _ = newRemoteTargetTestState()
	m.active = core.LocalNodeID
	m.s.nodes.activeID = core.LocalNodeID
	m.s.standalone.syncPreparingView(core.LocalNodeID)
	m.modelBy = map[string]map[string]bool{
		core.LocalNodeID: {},
		"node-a":         {},
		"node-b":         {},
	}
}

func (m *standaloneNodeIsolationMachine) SetPreparing(rt *rapid.T) {
	node := rapid.SampledFrom([]string{core.LocalNodeID, "node-a", "node-b"}).Draw(rt, "node")
	model := rapid.SampledFrom([]string{"qwen3-8b", "gemma-3", "deepseek"}).Draw(rt, "model")
	val := rapid.Bool().Draw(rt, "active")

	m.s.standalone.setPreparingForNode(node, model, val, m.active)
	if val {
		m.modelBy[node][model] = true
	} else {
		delete(m.modelBy[node], model)
	}
}

func (m *standaloneNodeIsolationMachine) ClearNode(rt *rapid.T) {
	node := rapid.SampledFrom([]string{core.LocalNodeID, "node-a", "node-b"}).Draw(rt, "clearNode")
	m.s.standalone.clearPreparingForNode(node, m.active)
	clear(m.modelBy[node])
}

func (m *standaloneNodeIsolationMachine) SwitchNode(rt *rapid.T) {
	next := rapid.SampledFrom([]string{core.LocalNodeID, "node-a", "node-b"}).Draw(rt, "nextNode")
	m.active = next
	m.s.nodes.activeID = next
	m.s.pendingTaskSelection = &pendingTaskBenchmarkSelection{task: core.DownloadTask{TaskId: "dl-1"}}
	m.s.skipAutoModelAdopt = true
	m.s.resetTargetTransientSelections()
	if m.s.pendingTaskSelection != nil || m.s.skipAutoModelAdopt {
		rt.Fatalf("resetTargetTransientSelections failed to clear pendingTaskSelection/skipAutoModelAdopt")
	}
}

func (m *standaloneNodeIsolationMachine) RefreshRegistryInRemote(rt *rapid.T) {
	if !m.s.remoteView() {
		return
	}
	m.s.engine, m.s.model = "remote-eng-keep", "remote-mod-keep"
	m.s.applyRefreshRegistry(refreshBatch{
		registry: core.Registry{Engines: []core.EngineAsset{{Name: "local-only-eng"}}},
	})
	if m.s.engine != "remote-eng-keep" || m.s.model != "remote-mod-keep" {
		rt.Fatalf("applyRefreshRegistry in remoteView clobbered selections: (%q,%q)", m.s.engine, m.s.model)
	}
}

func (m *standaloneNodeIsolationMachine) Check(rt *rapid.T) {
	for _, node := range []string{core.LocalNodeID, "node-a", "node-b"} {
		for _, mod := range []string{"qwen3-8b", "gemma-3", "deepseek"} {
			got := m.s.standalone.isPreparingForNode(node, mod)
			want := m.modelBy[node][mod]
			if got != want {
				rt.Fatalf("isPreparingForNode(%q,%q)=%v want=%v (active=%q)", node, mod, got, want, m.active)
			}
		}
	}
	wantView := m.modelBy[m.active]
	if len(wantView) == 0 {
		if len(m.s.standalone.preparing) != 0 {
			rt.Fatalf("active view preparing=%v want empty for node %q", m.s.standalone.preparing, m.active)
		}
	} else if !maps.Equal(m.s.standalone.preparing, wantView) {
		rt.Fatalf("active view preparing=%v != model %v for node %q", m.s.standalone.preparing, wantView, m.active)
	}
}

func TestPropStandalonePreparingAndSelectionsIsolatedPerNode(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := &standaloneNodeIsolationMachine{}
		m.init(rt)
		rt.Repeat(rapid.StateMachineActions(m))
	})
}

// INF-SUI1-f2444753-28: MLX component repair target resolution and strict origin-node isolation.
func TestPropMLXRepairOriginNodeIsolationAndTargetResolution(t *testing.T) {
	nodes := []string{core.LocalNodeID, "node-a", "node-b"}
	errCodes := []string{"mlx_vlm_required", "tiktoken_required", "network_error", "disk_full"}

	rapid.Check(t, func(rt *rapid.T) {
		activeNode := rapid.SampledFrom(nodes).Draw(rt, "activeNode")
		originNode := rapid.SampledFrom(nodes).Draw(rt, "originNode")
		code := rapid.SampledFrom(errCodes).Draw(rt, "errCode")
		isMLX := rapid.Bool().Draw(rt, "isMLX")
		repairable := rapid.Bool().Draw(rt, "repairable")
		isBanner := rapid.Bool().Draw(rt, "isBanner")

		s, _ := newRemoteTargetTestState()
		s.nodes.activeID = activeNode
		eng := core.EngineAsset{
			Name:        "mlx-eng",
			Family:      pick(isMLX, "mlx-lm", "llama-cpp"),
			InstallMode: pick(repairable, "managed_venv", "external"),
			Managed:     repairable,
			Deletable:   repairable,
			Path:        pick(repairable, "/tmp/nonexistent-venv/bin/mlx", "/opt/homebrew/bin/mlx"),
		}
		if activeNode == core.LocalNodeID {
			s.registry.Engines = []core.EngineAsset{eng}
		} else {
			for i := range s.nodes.snapshots {
				if s.nodes.snapshots[i].Record.NodeID == activeNode {
					s.nodes.snapshots[i].AssetsSnapshot.Parsed = &inferyard.AssetScan{
						Engines: []inferyard.ScannedEngine{{
							Path:        eng.Path,
							Family:      eng.Family,
							InstallMode: eng.InstallMode,
							Managed:     ptr(eng.Managed),
							Deletable:   ptr(eng.Deletable),
						}},
					}
				}
			}
			// Match target.engine to remote registry's generated engine name if active.
			if reg := s.activeRegistry(); len(reg.Engines) > 0 {
				eng = reg.Engines[0]
			}
		}
		target := standaloneRepairTarget{nodeID: originNode, model: pick(isBanner, "", "qwen-vl"), engine: eng.Name}
		if isBanner {
			s.standalone.bannerRepairTarget = target
		} else {
			s.standalone.setLastErrorForTarget("qwen-vl", originNode, eng.Name, core.Err(code))
		}

		apiErr := core.Err(code)
		_, _, ok := s.resolveMLXRepairTarget(pick(isBanner, "", "qwen-vl"), apiErr)
		if originNode != activeNode && ok {
			rt.Fatalf("resolveMLXRepairTarget allowed cross-node target origin=%q active=%q", originNode, activeNode)
		}
		if (code != "mlx_vlm_required" && code != "tiktoken_required") && ok {
			rt.Fatalf("resolveMLXRepairTarget accepted non-MLX error %q", code)
		}
		if (!isMLX || !repairable) && ok {
			rt.Fatalf("resolveMLXRepairTarget accepted unrepairable/non-mlx engine (isMLX=%v repairable=%v)", isMLX, repairable)
		}

		// startMLXComponentRepair MUST be a strict no-op when originNode != activeNode.
		if originNode != activeNode {
			repairCalls := 0
			s.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
				repairMLXVLM: func(string) (core.DownloadTask, *core.ApiError) {
					repairCalls++
					return core.DownloadTask{}, nil
				},
			}
			s.nodes.startDownloadFn = func(_ context.Context, _ string, _ core.NodeDownloadStartRequest) (core.RemoteDownloadTask, *core.ApiError) {
				repairCalls++
				return core.RemoteDownloadTask{}, nil
			}
			origFail := core.Err("keep_failure")
			s.failure, s.failurePage = origFail, "models"
			s.startMLXComponentRepair(target, eng, code)
			if repairCalls != 0 || s.failure != origFail || s.failurePage != "models" {
				rt.Fatalf("cross-node startMLXComponentRepair was not a no-op: calls=%d failure=%+v", repairCalls, s.failure)
			}
		}
	})
}

// INF-SUI1-1e482fc9-60: zh-svg-pelican context budget, strata_pack non-capping, standalone reuse gate, and localSummaryContextSize.
func TestPropPelicanContextBudgetAndStandaloneReuseGate(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		family := rapid.SampledFrom([]string{"polystrata", "llama-cpp", "vllm", "strata"}).Draw(rt, "family")
		format := rapid.SampledFrom([]string{"gguf", "directory", "strata_pack"}).Draw(rt, "format")
		hasCtx := rapid.Bool().Draw(rt, "hasCtx")
		ctxLen := int64(rapid.IntRange(1024, 65536).Draw(rt, "ctxLen"))
		hasPelican := rapid.Bool().Draw(rt, "hasPelican")
		reasoningOn := rapid.Bool().Draw(rt, "reasoningOn")
		svcCtx := int64(rapid.SampledFrom([]int{0, 2048, 4096, 8192, 16384, 32768, 65536}).Draw(rt, "svcCtx"))

		s := readyState("benchmarks")
		s.reasoningMode = pick(reasoningOn, core.ReasoningModeOn, core.ReasoningModeOff)
		s.progress = &inferyard.WorkspaceProgress{
			Bundles: []inferyard.BundleProgress{
				{Bundle: inferyard.DefaultBundleCore},
				{Bundle: inferyard.DefaultBundlePelican},
			},
		}
		s.selectedBundles = map[string]bool{
			inferyard.DefaultBundleCore:    true,
			inferyard.DefaultBundlePelican: hasPelican,
		}
		var ctxPtr *int64
		if hasCtx {
			ctxPtr = &ctxLen
		}
		mod := core.ModelAsset{Name: "m-1", Format: format, Available: true, ContextLength: ctxPtr}
		eng := core.EngineAsset{Name: "eng-1", Family: family}
		s.registry = core.Registry{Engines: []core.EngineAsset{eng}, Models: []core.ModelAsset{mod}}
		s.engine, s.model = "eng-1", "m-1"

		floor := int64(4096)
		gotDefault := s.benchmarkDefaultContext(mod, true, floor)
		if gotDefault < floor {
			rt.Fatalf("benchmarkDefaultContext=%d < floor=%d", gotDefault, floor)
		}
		if hasPelican && reasoningOn {
			if format == "strata_pack" {
				if gotDefault < 32768 {
					rt.Fatalf("strata_pack capped below 32768 by ContextLength=%v: got %d", ctxPtr, gotDefault)
				}
			} else if hasCtx && ctxLen < 32768 {
				want := max(floor, ctxLen)
				if gotDefault != want {
					rt.Fatalf("non-strata_pack pelican+thinking ctx=%d want=%d", gotDefault, want)
				}
			} else if gotDefault != 32768 {
				rt.Fatalf("pelican+thinking expected 32768, got %d", gotDefault)
			}
		}

		// Standalone reuse gate vs minReusableStandaloneContext.
		svc := runningStandaloneSvc("svc-1", "m-1", "eng-1", family, svcCtx, 18080)
		svc.Pid = 4242
		svc.Endpoint = "http://127.0.0.1:18080"
		s.managedServices = []core.EngineState{svc}

		minReq := s.minReusableStandaloneContext(family, mod, true)
		effSvcCtx := svcCtx
		if inferyard.SupportsRuntimeConfig(family) && effSvcCtx <= 0 {
			effSvcCtx = polystrataMinReusableContextSize
		}
		reused, ok := s.reusableStandaloneService("m-1", "eng-1")
		if effSvcCtx < minReq && ok {
			rt.Fatalf("reusableStandaloneService allowed svcCtx=%d (eff=%d) < minReq=%d", svcCtx, effSvcCtx, minReq)
		}
		if effSvcCtx >= minReq && !ok {
			rt.Fatalf("reusableStandaloneService rejected eligible svcCtx=%d (eff=%d) >= minReq=%d", svcCtx, effSvcCtx, minReq)
		}

		// localSummaryContextSize equals reused.ContextSize when reused && >0, else benchmarkDefaultContext.
		summaryCtx := localSummaryContextSize(s)
		if ok && reused.ContextSize > 0 {
			if summaryCtx != reused.ContextSize {
				rt.Fatalf("localSummaryContextSize=%d want reused=%d", summaryCtx, reused.ContextSize)
			}
		} else {
			wantCtx := s.benchmarkDefaultContext(mod, true, defaultBenchmarkContextSize)
			if summaryCtx != wantCtx {
				rt.Fatalf("localSummaryContextSize=%d want default=%d", summaryCtx, wantCtx)
			}
		}
	})
}

// INF-SUI1-95edc4c3-85: skipsLegacyDevicePreflight prevents stageAction=="device_check" and unblocks preflightReady.
func TestPropPreflightReadyAndStageActionSkipDeviceCheckConsistency(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		wsInit := rapid.Bool().Draw(rt, "wsInit")
		hasEngines := rapid.Bool().Draw(rt, "hasEngines")
		engKind := rapid.SampledFrom([]string{"binary", "local_installation"}).Draw(rt, "engKind")
		selectEng := rapid.Bool().Draw(rt, "selectEng")
		hasProg := rapid.Bool().Draw(rt, "hasProg")
		pfStatus := rapid.SampledFrom([]string{"ok", "missing", "blocked"}).Draw(rt, "pfStatus")
		nextAct := rapid.SampledFrom([]string{"device_check", "prepare_candidate", "run", "done"}).Draw(rt, "nextAct")

		s := readyState("benchmarks")
		s.ready.Workspace.Initialized = wsInit
		if hasEngines {
			s.registry.Engines = []core.EngineAsset{{Name: "eng-1", Kind: engKind, Family: "llama-cpp"}}
			if selectEng {
				s.engine = "eng-1"
			}
		}
		if hasProg {
			var pfPath *string
			if pfStatus == "ok" {
				pfPath = ptr("/w/preflight.json")
			}
			s.progress = &inferyard.WorkspaceProgress{NextAction: nextAct}
			s.progress.DevicePreflight.Status = pfStatus
			s.progress.DevicePreflight.Path = pfPath
		}

		skips := s.skipsLegacyDevicePreflight()
		if skips && s.stageAction() == "device_check" {
			rt.Fatalf("stageAction() returned device_check despite skipsLegacyDevicePreflight()==true")
		}
		if wsInit && hasProg && skips && pfStatus == "missing" && !s.preflightReady() {
			rt.Fatalf("preflightReady()=false deadlocked when skipsLegacyDevicePreflight()==true and DevicePreflight.Status==missing")
		}
		if !hasProg && s.preflightReady() {
			rt.Fatalf("preflightReady()=true when progress==nil")
		}
	})
}

// INF-SUI2-332a3e7c-04: applyServiceBenchmarkTarget validates engine/model registry membership, skipAutoModelAdopt, and speed reset.
func TestPropServiceBenchmarkHandoffSelectionAndValidation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		emptyReg := rapid.Bool().Draw(rt, "emptyReg")
		modAvail := rapid.Bool().Draw(rt, "modAvail")
		engEligible := rapid.Bool().Draw(rt, "engEligible")
		reqModel := rapid.SampledFrom([]string{"", "m-known", "m-unmatched"}).Draw(rt, "reqModel")
		reqEngine := rapid.SampledFrom([]string{"", "eng-known", "eng-unregistered"}).Draw(rt, "reqEngine")

		s := readyState("services")
		s.ensureSpeedWorkspace().selected = true
		s.speed.sweep = true
		if !emptyReg {
			s.registry = core.Registry{
				Engines: []core.EngineAsset{{Name: "eng-known", Family: "llama-cpp"}},
				Models:  []core.ModelAsset{{Name: "m-known", Format: "gguf", Available: modAvail}},
			}
			state := pick(engEligible, core.EngineCheckEligible, core.EngineCheckIneligible)
			s.checks = core.EngineCheckOverview{
				Supported: true,
				Engines:   map[string]core.EngineEligibility{"eng-known": {State: state, Family: "llama-cpp"}},
			}
		} else {
			s.checks = core.EngineCheckOverview{Supported: true, Engines: map[string]core.EngineEligibility{}}
		}

		s.applyServiceBenchmarkTarget(reqModel, reqEngine)

		// (1) s.model is empty or matches an available registry model.
		if s.model != "" {
			m, ok := s.findModelAsset(s.model)
			if !ok || !m.Available {
				rt.Fatalf("s.model=%q not an available registry model", s.model)
			}
		}
		// (2) s.engine is empty or a usable registered engine (never raw alias on empty registry).
		if s.engine != "" {
			if emptyReg || !s.isBenchmarkEngineUsable(s.engine) {
				rt.Fatalf("s.engine=%q invalid/unusable (emptyReg=%v)", s.engine, emptyReg)
			}
		}
		// (3) skipAutoModelAdopt true iff reqModel was non-empty and unmatched/unavailable.
		wantUnmatched := reqModel != "" && (emptyReg || reqModel != "m-known" || !modAvail)
		if s.skipAutoModelAdopt != wantUnmatched {
			rt.Fatalf("skipAutoModelAdopt=%v want=%v", s.skipAutoModelAdopt, wantUnmatched)
		}
		// (4) speed.selected & speed.sweep cleared when idle.
		if s.speed.selected || s.speed.sweep {
			rt.Fatalf("speed mode not cleared: selected=%v sweep=%v", s.speed.selected, s.speed.sweep)
		}
		// (5) localSelectionError always "" when s.engine == "".
		if s.engine == "" && s.localSelectionError() != "" {
			rt.Fatalf("localSelectionError()=%q want empty when engine==\"\"", s.localSelectionError())
		}
		// hasUncheckedRegistryEngine check.
		s.checks.Engines = map[string]core.EngineEligibility{}
		if !emptyReg && !s.hasUncheckedRegistryEngine() {
			rt.Fatalf("expected hasUncheckedRegistryEngine()=true when checks map is empty")
		}
		_ = s.step()
	})
}

// INF-SUI2-f52808cb-87: ambiguous port listeners are never suppressed as managed endpoints.
func TestPropAmbiguousPortListenerNeverSuppressedAsManaged(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		managedPID := rapid.Int64Range(0, 5000).Draw(rt, "managedPID")
		managedRunning := rapid.Bool().Draw(rt, "managedRunning")
		ambiguous := rapid.Bool().Draw(rt, "ambiguous")
		samePID := rapid.Bool().Draw(rt, "samePID")
		sameURL := rapid.Bool().Draw(rt, "sameURL")
		hasModels := rapid.Bool().Draw(rt, "hasModels")

		s := readyState("services")
		if managedRunning {
			s.managedServices = []core.EngineState{{
				ServiceID: "svc-m",
				State:     "running",
				Pid:       managedPID,
				Endpoint:  "http://127.0.0.1:18080",
				Port:      18080,
			}}
		}
		epURL := pick(sameURL, "http://127.0.0.1:18080", "http://127.0.0.1:19999")
		svcPID := pick(samePID, managedPID, managedPID+1)
		var models []string
		if hasModels {
			models = []string{"qwen3-8b"}
		}
		ep := inferyard.DiscoveredEndpoint{URL: epURL, AmbiguousListener: ambiguous, Models: models}
		discSvc := inferyard.DiscoveredService{PID: svcPID, Endpoints: []inferyard.DiscoveredEndpoint{ep}}
		s.discovery.Services = []inferyard.DiscoveredService{discSvc}

		isManaged := s.managedEndpoint(discSvc, ep)
		if ambiguous && isManaged {
			rt.Fatalf("managedEndpoint returned true for AmbiguousListener=true")
		}
		wantManaged := !ambiguous && managedRunning && managedPID > 0 && samePID && sameURL
		if isManaged != wantManaged {
			rt.Fatalf("managedEndpoint=%v want=%v (ambig=%v run=%v pid=%d samePID=%v sameURL=%v)",
				isManaged, wantManaged, ambiguous, managedRunning, managedPID, samePID, sameURL)
		}

		ext := s.externalDiscoveredEntries()
		wantExt := hasModels && !wantManaged
		found := slices.ContainsFunc(ext, func(e discoveredEntry) bool { return e.endpoint.URL == epURL && e.service.PID == svcPID })
		if found != wantExt {
			rt.Fatalf("externalDiscoveredEntries found=%v want=%v", found, wantExt)
		}
	})
}
