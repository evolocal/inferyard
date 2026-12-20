package pages

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
)

type extConnCheckDialogState struct {
	open         bool
	autoStart    bool
	serviceID    string
	servicePID   int64
	modelName    string
	engineName   string
	endpoint     string
	contextSize  int64
	gpuLayers    *int
	probe        core.ExternalConnProbe
	memoryBudget core.ServiceMemoryBudget
	hasBudget    bool
}

func (s *viewState) runExtConnProbe(override func() core.ExternalConnProbe, liveFn func() core.ExternalConnProbe, fallback core.ExternalConnProbe, finish func(core.ExternalConnProbe)) {
	switch {
	case override != nil:
		finish(override())
	case s.service == nil:
		finish(fallback)
	case s.win == nil:
		finish(liveFn())
	default:
		s.probingReuse = true
		s.probeReuseSeq++
		seq, originNode := s.probeReuseSeq, s.activeNodeID()
		go func() {
			probe := liveFn()
			s.runOnUI(func() {
				if seq == s.probeReuseSeq && s.activeNodeID() == originNode {
					s.probingReuse = false
					finish(probe)
				}
			})
		}()
	}
}

func (s *viewState) startBenchmarkForManagedService(svc core.EngineState) {
	if s.probingReuse || s.busy {
		return
	}
	modelName, engineName := cmp.Or(strings.TrimSpace(svc.ModelName), displayName(svc.Model)), strings.TrimSpace(svc.EngineName)
	if engineName == "" && svc.Family != "" {
		match, count := "", 0
		for _, eng := range s.activeRegistry().Engines {
			if eng.Family == svc.Family {
				match, count = eng.Name, count+1
			}
		}
		if count == 1 {
			engineName = match
		}
	}
	serviceID := strings.TrimSpace(svc.ServiceID)
	finish := func(probe core.ExternalConnProbe) {
		ep := strings.TrimSpace(svc.Endpoint)
		s.handleExtConnProbeResult(serviceID, modelName, engineName, ep, svc.ContextSize, svc.GPULayers, probe)
		s.bindExtCheckServiceIdentity(serviceID, ep, svc.Pid)
	}
	fallback := core.ExternalConnProbe{Status: core.ExclusivityUnknown, Port: svc.Port}
	if s.remoteView() {
		finish(fallback)
		return
	}
	var override func() core.ExternalConnProbe
	if s.probeServiceConnFunc != nil {
		override = func() core.ExternalConnProbe { return s.probeServiceConnFunc(s.ctx, serviceID) }
	}
	s.runExtConnProbe(override,
		func() core.ExternalConnProbe { return s.service.ProbeServiceConnections(s.ctx, serviceID) },
		fallback, finish)
}

func (s *viewState) startBenchmarkForDiscoveredService(service inferyard.DiscoveredService, endpoint inferyard.DiscoveredEndpoint) {
	if s.probingReuse || s.busy {
		return
	}
	modelName := s.model
	if len(endpoint.Models) > 0 {
		modelName = cmp.Or(strings.TrimSpace(endpoint.Models[0]), modelName)
	}
	epURL := strings.TrimSpace(endpoint.URL)
	var override func() core.ExternalConnProbe
	if s.probeEndpointConnFunc != nil {
		override = func() core.ExternalConnProbe { return s.probeEndpointConnFunc(s.ctx, epURL) }
	}
	serverPID := int(service.PID)
	s.runExtConnProbe(override,
		func() core.ExternalConnProbe {
			if serverPID > 0 {
				return s.service.ProbeEndpointConnections(s.ctx, epURL, serverPID)
			}
			return s.service.ProbeEndpointConnections(s.ctx, epURL)
		},
		core.ExternalConnProbe{Status: core.ExclusivityUnknown},
		func(probe core.ExternalConnProbe) {
			s.handleExtConnProbeResult("", modelName, "", epURL, 0, nil, probe)
			s.bindExtCheckServiceIdentity("", epURL, service.PID)
		})
}

func (s *viewState) bindExtCheckServiceIdentity(serviceID, endpoint string, pid int64) {
	if s.extCheckDialog.open {
		s.extCheckDialog.servicePID = pid
	} else if serviceID != "" {
		s.pendingExclusivityServiceID, s.pendingExclusivityEndpoint, s.pendingExclusivityPID = serviceID, endpoint, pid
	}
}

func (s *viewState) clearPendingExclusivity() {
	s.pendingExclusivity, s.pendingExclusivityModel, s.pendingExclusivityEngine, s.pendingExclusivityMode = "", "", "", ""
	s.pendingExclusivityServiceID, s.pendingExclusivityEndpoint, s.pendingExclusivityPID = "", "", 0
	s.pendingExclusivityEvidence = nil
}

func (s *viewState) pendingExclusivityMatchesService(svc *core.EngineState) bool {
	if !s.pendingExclusivityMatchesTarget() || s.pendingExclusivityMode != "reuse" || svc == nil {
		return false
	}
	if wantID := strings.TrimSpace(s.pendingExclusivityServiceID); wantID != "" && strings.TrimSpace(svc.ServiceID) != wantID {
		return false
	}
	if wantEP := strings.TrimRight(strings.TrimSpace(s.pendingExclusivityEndpoint), "/"); wantEP != "" && strings.TrimRight(strings.TrimSpace(svc.Endpoint), "/") != wantEP {
		return false
	}
	return s.pendingExclusivityMatchesInstance(svc)
}

func (s *viewState) pendingExclusivityMatchesInstance(svc *core.EngineState) bool {
	if s.pendingExclusivityPID > 0 && svc.Pid != s.pendingExclusivityPID {
		return false
	}
	if ev := s.pendingExclusivityEvidence; ev != nil && ev.Port > 0 && svc.Port > 0 && svc.Port != ev.Port {
		return false
	}
	return true
}

func (s *viewState) pendingExclusivityMatchesTarget() bool {
	return s.pendingExclusivityMode != "" &&
		(s.pendingExclusivityModel == "" || strings.TrimSpace(s.model) == strings.TrimSpace(s.pendingExclusivityModel)) &&
		(s.pendingExclusivityEngine == "" || strings.TrimSpace(s.engine) == strings.TrimSpace(s.pendingExclusivityEngine))
}

func (s *viewState) applyServiceBenchmarkTarget(modelName, engineName string) {
	unmatchedModel, resolvedModel := false, ""
	if modelName != "" {
		if m, ok := s.findModelAsset(modelName); ok && m.Available {
			resolvedModel = m.Name
		} else {
			unmatchedModel = true
		}
	}
	resolvedEngine := ""
	if engineName != "" {
		for _, eng := range s.activeRegistry().Engines {
			if eng.Name == engineName && s.isBenchmarkEngineUsable(eng.Name) {
				resolvedEngine = eng.Name
				break
			}
		}
	} else if !unmatchedModel && resolvedModel != "" {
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
	s.engine = resolvedEngine
	switch {
	case resolvedEngine == "":
		s.model = ""
	case resolvedModel != "":
		m, ok := s.findModelAsset(resolvedModel)
		s.model = pick(ok && m.Available && s.compatibleModel(m), resolvedModel, "")
	case modelName != "":
		s.model = ""
	case s.model != "":
		if m, ok := s.findModelAsset(s.model); !ok || !m.Available || !s.compatibleModel(m) {
			s.model = ""
		}
	}
	s.skipAutoModelAdopt = unmatchedModel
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
	budget := s.checkMemoryBudget(modelName, "", ctxSize, gpuLayers)
	s.extCheckDialog = extConnCheckDialogState{
		open: true, serviceID: serviceID, modelName: modelName, engineName: engineName, endpoint: endpoint,
		contextSize: ctxSize, gpuLayers: gpuLayers, probe: probe, memoryBudget: budget, hasBudget: budget.Known,
	}
}

func (s *viewState) extConnCheckDialog() {
	d := s.extCheckDialog
	title := tr("services.ext_check.title")
	canDedicated := !d.hasBudget || d.memoryBudget.Enough
	alertDialogScaffold(&s.extCheckDialog.open, alertDialogSpec{
		Key:         "ext-conn-check-dialog",
		Title:       title,
		WidthSpaces: 135,
		Body: func() {
			t := design.TokensOf()
			prettyText(trf("services.ext_check.desc", "port", strconv.Itoa(d.probe.Port))).Style(style.TextColor(t.Color.FgSecondary))
			if len(d.probe.Clients) > 0 {
				clientsHost := design.ApplyMaterial(ui.Column().Key("ext-check-clients-host").Style(style.Width(style.Fill), style.MaxHeight(160), style.Overflow(style.Clip)), design.MaterialSunken)
				var clientsScroll *ui.ScrollState
				if slot := pageWindowState("ext-check-clients-scroll", ui.NewScrollState); slot != nil {
					clientsScroll = *slot
				}
				if clientsScroll == nil {
					clientsScroll = ui.NewScrollState()
				}
				clientsHost.Children(func() {
					sc := ui.ScrollView().Key("ext-check-clients-scroll").Style(style.Width(style.Fill), style.MaxHeight(160)).
						TrackScroll(clientsScroll).Scrollbars(false)
					sc.Children(func() {
						vStack(t.Space.Rel.Atomic, func() {
							balancedText(tr("services.ext_check.clients_label")).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary))
							for _, client := range d.probe.Clients {
								captionNum(client)
							}
						}).Style(style.Padding(t.Space.Inset.NestedY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.NestedY, t.Space.Inset.NestedX))
					})
					design.RenderOverlayScrollbars(clientsHost, sc, design.OverlayScrollbarOptions{
						Key:          "ext-check-clients",
						Scroll:       clientsScroll,
						Vertical:     true,
						HitZoneWidth: scrollbarGutter,
						SurfaceColor: t.Color.Sunken,
					})
				})
			}
			if d.hasBudget {
				rem, est := fmt.Sprintf("%.1f", d.memoryBudget.RemainingGB), fmt.Sprintf("%.1f", d.memoryBudget.EstimatedGB)
				if canDedicated {
					prettyText(trf("services.ext_check.memory_enough", "remaining", rem, "est", est)).Style(style.TextColor(t.Color.FgSecondary))
				} else {
					compactNotice(design.StateWarning, trf("services.ext_check.memory_insufficient", "remaining", rem, "est", est))
				}
			}
		},
		Actions: func() {
			applyTarget := func(mode, exclusivity string, ev *core.ExclusivityEvidence) {
				s.extCheckDialog.open = false
				if !d.autoStart {
					s.applyServiceBenchmarkTarget(d.modelName, d.engineName)
				}
				s.pendingExclusivityMode, s.pendingExclusivity, s.pendingExclusivityEvidence = mode, exclusivity, ev
				s.pendingExclusivityServiceID, s.pendingExclusivityEndpoint, s.pendingExclusivityPID = strings.TrimSpace(d.serviceID), strings.TrimSpace(d.endpoint), d.servicePID
				s.pendingExclusivityModel, s.pendingExclusivityEngine = strings.TrimSpace(d.modelName), strings.TrimSpace(d.engineName)
				if d.autoStart {
					s.startBenchmark()
				} else {
					s.openBenchmarksFlow()
				}
				s.notify()
			}
			button(tr("common.cancel")).OnClick(func() {
				s.extCheckDialog.open = false
				s.notify()
			})
			outlineButton(tr("services.ext_check.action.benchmark_anyway")).OnClick(func() {
				applyTarget("reuse", core.ExclusivityExternal, core.InitialExclusivityEvidenceFromProbe(d.probe))
			})
			if canDedicated {
				primaryButton(tr("services.ext_check.action.dedicated_instance")).OnClick(func() { applyTarget("isolated", "", nil) })
			}
		},
	})
}
