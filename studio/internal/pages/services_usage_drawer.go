package pages

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

const serviceUsageDefaultAPIKey = "not-needed"

type serviceUsageDrawerState struct {
	open        bool
	baseURL     string
	model       string
	engine      string
	tab         string
	testing     bool
	testResult  *core.ServiceTestResult
	testSeq     uint64
	testProbeFn func(ctx context.Context, baseURL, model string) core.ServiceTestResult
}

func normalizeOpenAIBaseURL(endpoint string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if trimmed == "" || strings.HasSuffix(trimmed, "/v1") {
		return trimmed
	}
	return trimmed + "/v1"
}

func (s *viewState) openServiceUsageDrawer(endpoint, model, engine string) {
	s.serviceUsage.open = true
	s.serviceUsage.baseURL = normalizeOpenAIBaseURL(endpoint)
	s.serviceUsage.model = strings.TrimSpace(model)
	s.serviceUsage.engine = strings.TrimSpace(engine)
	s.serviceUsage.tab = cmp.Or(s.serviceUsage.tab, "curl")
	s.serviceUsage.testing, s.serviceUsage.testResult = false, nil
	s.serviceUsage.testSeq++
}

func (s *viewState) serviceUsageDrawer(c *ui.Context) {
	drawer(c, &s.serviceUsage.open, drawerOptions{Title: tr(c, "common.usage_examples"), Width: c.Theme().Space(140)}, func(_ ui.Element) {
		t, st := tokens(c), &s.serviceUsage
		st.tab = cmp.Or(st.tab, "curl")
		ui.Scroll(c.Key("service-usage-scroll")).Grow(1).FillWidth().Children(func() {
			vStack(c, t.Density.CardGap, func() {
				s.usageCopyRow(c, "base-url", tr(c, "services.usage.base_url"), st.baseURL, "")
				s.usageCopyRow(c, "model", tr(c, "services.usage.model"), st.model, "")
				s.usageCopyRow(c, "api-key", tr(c, "services.usage.api_key"), serviceUsageDefaultAPIKey, tr(c, "services.usage.api_key_hint"))
				vStack(c, t.Density.Row, func() {
					hWrap(c, t.Density.Row, func() {
						segmentedControl(c, tr(c, "services.usage.snippet_label"), &st.tab, []components.NativeSelectOption[string]{
							{Value: "curl", Label: tr(c, "services.usage.tab.curl")},
							{Value: "python", Label: tr(c, "services.usage.tab.python")},
							{Value: "env", Label: tr(c, "services.usage.tab.env")},
						})
						ui.Box(c).Grow(1)
						outlineIconButton(c, remixicon.Copy, tr(c, "services.usage.copy_code")).
							OnClick(func() { s.copyUsageText(c, buildUsageSnippet(st.tab, st.baseURL, st.model)) })
					})
					snippet := buildUsageSnippet(st.tab, st.baseURL, st.model)
					tabIdx := pick(st.tab == "python", 1, pick(st.tab == "env", 2, 0))
					tabPanel(c, "usage-snippet", tabIdx, 0, func() {
						sunkenColumn(c, t.Density.Stack, t.Density.Stack, 0, func() {
							horizontalFadeStrip(c, "usage-snippet-"+st.tab, fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true}, func() {
								ui.Text(c, snippet).Font("monospace").FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).NoWrap().Selectable()
							})
						}).MinHeight(260).Transition(sizeHeightTransition(c))
					})
				})
				s.usageConnectivitySection(c)
			})
		})
	})
}

func (s *viewState) usageCopyRow(c *ui.Context, key, label, value, hint string) {
	t := tokens(c)
	sunkenColumn(c.Key("usage-row-"+key), t.Density.Row, t.Density.Stack, t.Density.Hairline, func() {
		hRow(c, t.Density.Row, func() {
			vGrow(c, 2, func() {
				ui.Text(c, label).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgSecondary).MinWidth(0).SingleLine()
				ui.Text(c, nonEmptyOrMissing(c, value)).FontSize(t.Type.Body).FontFeatures("tnum").TextColor(t.Color.FgPrimary).MinWidth(0).Selectable()
			})
			outlineIconButton(c, remixicon.Copy, tr(c, "common.copy")).
				Label(tr(c, "common.copy") + " " + label).Disabled(strings.TrimSpace(value) == "").
				OnClick(func() { s.copyUsageText(c, value) })
		})
		if hint != "" {
			prettyText(c, hint).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		}
	})
}

func (s *viewState) usageConnectivitySection(c *ui.Context) {
	t, st := tokens(c), &s.serviceUsage
	applyMaterial(c, ui.Column(c.Key("service-usage-test")).FillWidth().Gap(t.Density.Row).Padding(t.Density.Stack), materialInset).Children(func() {
		hRow(c, t.Density.Row, func() {
			balancedText(c, tr(c, "services.usage.test.title")).Bold().FontSize(t.Type.Section).Grow(1).MinWidth(0)
			primaryActionButton(c, tr(c, "services.usage.test.action"), st.testing).
				Disabled(st.testing || strings.TrimSpace(st.baseURL) == "").OnClick(s.runServiceConnectivityTest)
		})
		vStack(c.Key("service-usage-test-result"), t.Density.Tight, func() {
			if !st.testing && st.testResult == nil {
				return
			}
			scale, pat, headline := t.Color.Active, dots.PatternRadar, tr(c, "services.usage.test.running")
			replyText, selectable, bold := "", false, false
			if !st.testing && st.testResult != nil {
				res := *st.testResult
				if res.OK {
					scale, pat, bold = stateScale(c, stateSuccess), dots.PatternCheck, true
					headline = trf(c, "services.usage.test.ok", "code", fmt.Sprintf("%d", res.StatusCode), "ms", fmt.Sprintf("%d", res.LatencyMs))
					replyText = strings.TrimSpace(res.Reply)
				} else {
					scale, pat, selectable = stateScale(c, stateDanger), dots.PatternCross, true
					headline = trf(c, "services.usage.test.failed", "error", res.Error)
					if res.StatusCode > 0 {
						headline = trf(c, "services.usage.test.failed_status", "code", fmt.Sprintf("%d", res.StatusCode), "ms", fmt.Sprintf("%d", res.LatencyMs), "error", res.Error)
					}
				}
			}
			ui.Column(c.Key(fmt.Sprintf("service-usage-probe-box-%d", st.testSeq))).FillWidth().Gap(t.Density.Hairline).
				Padding(t.Density.Row).Radius(t.Radius.Control).Background(scale.SubtleBg).Border(1, scale.Border).Children(func() {
				hRow(c, t.Density.Row, func() {
					dotStatusMorph(c, fmt.Sprintf("service-usage-probe-dots-%d", st.testSeq), pat, 18, scale.Fg, "")
					txt := ui.Text(c.Key("service-usage-probe-status"), headline).Pretty().Role(ui.RoleStatus).FontSize(t.Type.Caption).TextColor(scale.Fg).Grow(1).MinWidth(0)
					if hasDigit(headline) {
						txt.FontFeatures("tnum")
					}
					if bold {
						txt.Bold()
					}
					if selectable {
						txt.Selectable()
					}
				})
				if replyText != "" {
					ui.Text(c, trf(c, "services.usage.test.reply", "reply", replyText)).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).Selectable()
				}
			})
		}).MinHeight(64).Transition(sizeHeightTransition(c))
	})
}

func (s *viewState) runServiceConnectivityTest() {
	st := &s.serviceUsage
	if st.testing || strings.TrimSpace(st.baseURL) == "" {
		return
	}
	st.testing, st.testResult = true, nil
	st.testSeq++
	seq, baseURL, model := st.testSeq, st.baseURL, st.model
	probe := st.testProbeFn
	if probe == nil {
		probe = core.TestServiceEndpoint
		if s.service != nil {
			probe = s.service.TestServiceEndpoint
		}
	}
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		res := probe(ctx, baseURL, model)
		if ctx.Err() != nil {
			return
		}
		s.runOnUI(func() {
			if s.serviceUsage.testSeq == seq {
				s.serviceUsage.testing = false
				cp := res
				s.serviceUsage.testResult = &cp
			}
		})
	}()
}

func (s *viewState) copyUsageText(c *ui.Context, text string) {
	s.copyToClipboardKeys(c, text, "services.usage.toast.copied", "services.usage.toast.copy_failed")
}

func shellSingleQuote(raw string) string { return "'" + strings.ReplaceAll(raw, "'", `'\''`) + "'" }

func marshalJSONNoEscape(v any, indent string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent != "" {
		enc.SetIndent("", indent)
	}
	if enc.Encode(v) != nil {
		return `""`
	}
	return strings.TrimRight(buf.String(), "\n")
}

func buildUsageSnippet(tab, baseURL, model string) string {
	baseURL = cmp.Or(strings.TrimSpace(baseURL), "http://127.0.0.1:8080/v1")
	model = cmp.Or(strings.TrimSpace(model), "local-model")
	switch tab {
	case "python":
		return fmt.Sprintf("from openai import OpenAI\n\nclient = OpenAI(\n    base_url=%s,\n    api_key=%s,\n)\n\nresp = client.chat.completions.create(\n    model=%s,\n    messages=[{\"role\": \"user\", \"content\": \"Hello!\"}],\n)\nprint(resp.choices[0].message.content)",
			marshalJSONNoEscape(baseURL, ""), marshalJSONNoEscape(serviceUsageDefaultAPIKey, ""), marshalJSONNoEscape(model, ""))
	case "env":
		return fmt.Sprintf("export OPENAI_BASE_URL=%s\nexport OPENAI_API_KEY=%s\nexport OPENAI_MODEL=%s",
			shellSingleQuote(baseURL), shellSingleQuote(serviceUsageDefaultAPIKey), shellSingleQuote(model))
	default:
		body := marshalJSONNoEscape(struct {
			Model    string              `json:"model"`
			Messages []map[string]string `json:"messages"`
		}{Model: model, Messages: []map[string]string{{"role": "user", "content": "Hello!"}}}, "  ")
		return fmt.Sprintf("curl %s \\\n  -H \"Content-Type: application/json\" \\\n  -H %s \\\n  -d %s",
			shellSingleQuote(baseURL+"/chat/completions"), shellSingleQuote("Authorization: Bearer "+serviceUsageDefaultAPIKey), shellSingleQuote(body))
	}
}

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

func (s *viewState) extConnCheckDialog(c *ui.Context) {
	d := s.extCheckDialog
	title := tr(c, "services.ext_check.title")
	canDedicated := !d.hasBudget || d.memoryBudget.Enough
	alertDialogScaffold(c, &s.extCheckDialog.open, alertDialogSpec{
		Key:         "ext-conn-check-dialog",
		Title:       title,
		WidthSpaces: 135,
		Body: func() {
			t := tokens(c)
			prettyText(c, trf(c, "services.ext_check.desc", "port", strconv.Itoa(d.probe.Port))).TextColor(t.Color.FgSecondary)
			if len(d.probe.Clients) > 0 {
				applyMaterial(c, ui.Scroll(c).FillWidth().MaxHeight(160), materialSunken).Children(func() {
					vStack(c, t.Density.Hairline, func() {
						balancedText(c, tr(c, "services.ext_check.clients_label")).Bold().FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary)
						for _, client := range d.probe.Clients {
							captionNum(c, client)
						}
					}).Padding(t.Density.Row, t.Density.Stack)
				})
			}
			if d.hasBudget {
				rem, est := fmt.Sprintf("%.1f", d.memoryBudget.RemainingGB), fmt.Sprintf("%.1f", d.memoryBudget.EstimatedGB)
				if canDedicated {
					prettyText(c, trf(c, "services.ext_check.memory_enough", "remaining", rem, "est", est)).TextColor(t.Color.FgSecondary)
				} else {
					compactNotice(c, stateWarning, trf(c, "services.ext_check.memory_insufficient", "remaining", rem, "est", est))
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
			}
			button(c, tr(c, "common.cancel")).OnClick(func() { s.extCheckDialog.open = false })
			outlineButton(c, tr(c, "services.ext_check.action.benchmark_anyway")).OnClick(func() {
				applyTarget("reuse", core.ExclusivityExternal, core.InitialExclusivityEvidenceFromProbe(d.probe))
			})
			if canDedicated {
				primaryButton(c, tr(c, "services.ext_check.action.dedicated_instance")).OnClick(func() { applyTarget("isolated", "", nil) })
			}
		},
	})
}
