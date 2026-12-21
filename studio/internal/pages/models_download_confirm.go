package pages

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type modelDownloadPlanKind int

const (
	modelDownloadProceedDirect modelDownloadPlanKind = iota
	modelDownloadInstallEngine
	modelDownloadRepairMLXVLM
	modelDownloadManualEngine
)

type modelDownloadIntent struct {
	Remote, IsCustom, IsPolystrataPack                                                        bool
	Node                                                                                      core.NodeSnapshot
	Title, ModelID, Format, Architecture, QuantFormat, PackFamily, PreferredEngine, SourceURL string
	TokenEnv                                                                                  string
	PolystrataReq                                                                             core.PolystrataModelRequest
	RemoteReq                                                                                 core.NodeDownloadStartRequest
	OnRemoteStarted                                                                           func()
}
type modelDownloadPlan struct {
	Kind                        modelDownloadPlanKind
	ModelTitle, EngineLabel     string
	Family                      core.EngineFamilyCatalog
	Release                     core.EngineRelease
	Build                       core.EnginePlatformBuild
	RepairEngine                core.EngineAsset
	NeedsMLXVLM, AllowModelOnly bool
}
type pendingModelDownloadConfirm struct {
	intent modelDownloadIntent
	plan   modelDownloadPlan
}
type modelDownloadExecHooks struct {
	createModelDownload     func(context.Context, core.CreateDownloadRequest, string) (core.DownloadTask, *core.ApiError)
	createEngineDownload    func(source, outName string) (core.DownloadTask, *core.ApiError)
	createManagedEngine     func(context.Context, core.ManagedEngineInstallRequest) (core.DownloadTask, *core.ApiError)
	repairMLXVLM            func(engineName string) (core.DownloadTask, *core.ApiError)
	createPolystrataSetup   func(core.PolystrataSetupRequest) (core.DownloadTask, *core.ApiError)
	createStrataSetup       func(core.StrataSetupRequest) (core.DownloadTask, *core.ApiError)
	createPolystrataModel   func(core.PolystrataModelRequest) (core.DownloadTask, *core.ApiError)
	buildRemoteMLXVLMRepair func(nodeID, engineName string) (core.NodeDownloadStartRequest, *core.ApiError)
}

func inferDirectoryQuantFormat(format, quantFormat, pref, hay string) string {
	return pick(format == "directory" && quantFormat == "" && (strings.EqualFold(pref, "mlx-lm") || strings.Contains(strings.ToLower(hay), "mlx")), "mlx", quantFormat)
}
func catalogEntryQuantFormat(entry core.CatalogEntry, format string) string {
	return inferDirectoryQuantFormat(format, "", entry.Family, entry.ID+" "+entry.Title+" "+entry.URL+" "+entry.Family)
}
func catalogDownloadIntent(remote bool, node core.NodeSnapshot, entry core.CatalogEntry, variantModel *core.ModelAsset, pref, sourcePref, activeURL string, req core.NodeDownloadStartRequest) modelDownloadIntent {
	isPoly := isPolystrataCatalogEntry(entry)
	var model core.ModelAsset
	if variantModel != nil {
		model = *variantModel
	} else {
		format, packFamily := pick(isPoly, "strata_pack", modelCatalogFormat(entry)), pick(isPoly, inferyard.PolystrataFamily, "")
		if remote {
			req = remoteCatalogModelRequest(entry, sourcePref)
		}
		model = core.ModelAsset{Format: format, Architecture: strings.ToLower(strings.TrimSpace(entry.Architecture)), QuantFormat: catalogEntryQuantFormat(entry, format), PackFamily: packFamily}
		pref = cmp.Or(strings.TrimSpace(entry.Family), packFamily)
	}
	intent := modelDownloadIntent{
		Remote: remote, IsPolystrataPack: !remote && isPoly, Node: node, Title: cmp.Or(pick(remote, req.Title, ""), modelCatalogTitle(entry)), ModelID: entry.ID,
		Format: model.Format, Architecture: model.Architecture, QuantFormat: model.QuantFormat, PackFamily: model.PackFamily,
		PreferredEngine: pref, SourceURL: pick(remote, req.SourceURL, activeURL), RemoteReq: req,
	}
	mdlWhen(intent.IsPolystrataPack, func() {
		intent.PolystrataReq = core.PolystrataModelRequest{CatalogID: entry.ID, Title: modelCatalogTitle(entry), Family: entry.PolystrataFamily, Model: entry.PolystrataModel, Context: int(entry.RecommendedContext), ModelSource: sourcePref, TotalBytes: entry.Bytes}
	})
	return intent
}
func localCatalogEntryDownloadIntent(entry core.CatalogEntry, sourcePref, activeURL string) modelDownloadIntent {
	return catalogDownloadIntent(false, core.NodeSnapshot{}, entry, nil, "", sourcePref, activeURL, core.NodeDownloadStartRequest{})
}
func remoteCatalogEntryDownloadIntent(node core.NodeSnapshot, entry core.CatalogEntry, sourcePref string) modelDownloadIntent {
	return catalogDownloadIntent(true, node, entry, nil, "", sourcePref, "", core.NodeDownloadStartRequest{})
}
func inferCustomModelFormatAndTitle(rawURL, title string, resolved *inferyard.ModelResolve) (string, string) {
	fileFmt := func(name string) string {
		l := strings.ToLower(name)
		return pick(strings.HasSuffix(l, ".gguf"), "gguf", pick(strings.HasSuffix(l, ".ninfer"), "ninfer", ""))
	}
	if resolved != nil {
		title = cmp.Or(strings.TrimSpace(resolved.Filename), strings.TrimSpace(resolved.Repository), title)
		if rf := fileFmt(strings.TrimSpace(resolved.Filename)); rf != "" {
			return rf, title
		}
		if strings.EqualFold(strings.TrimSpace(resolved.Kind), "directory") {
			return "directory", cmp.Or(title, remoteModelURLTitle(rawURL))
		}
	}
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "directory", cmp.Or(title, strings.TrimSpace(rawURL))
	}
	base := path.Base(strings.TrimRight(parsed.Path, "/"))
	if f := fileFmt(base); f != "" {
		return f, cmp.Or(title, base)
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if strings.Contains(strings.ToLower(parsed.Hostname()), "modelscope") && len(parts) > 0 && strings.EqualFold(parts[0], "models") {
		parts = parts[1:]
	}
	return "directory", cmp.Or(title, pick(len(parts) >= 2 && parts[1] != "", parts[min(1, len(parts)-1)], base))
}
func customModelDownloadIntent(remote bool, node core.NodeSnapshot, rawURL, formatHint, titleHint, tokenEnv string, resolved *inferyard.ModelResolve, req core.NodeDownloadStartRequest, onStarted func()) modelDownloadIntent {
	src := pick(remote, rawURL, strings.TrimSpace(rawURL))
	if entry, ok := core.CatalogEntryByURL(src); ok && entry.Kind == core.CatalogModel {
		intent := catalogDownloadIntent(remote, node, entry, nil, "", pick(remote, req.Source, ""), src, core.NodeDownloadStartRequest{})
		intent.TokenEnv, intent.IsCustom, intent.RemoteReq, intent.OnRemoteStarted = tokenEnv, true, req, onStarted
		return intent
	}
	inferredFmt, inferredTitle := inferCustomModelFormatAndTitle(src, strings.TrimSpace(titleHint), resolved)
	format, title := cmp.Or(strings.TrimSpace(formatHint), inferredFmt, "directory"), cmp.Or(strings.TrimSpace(titleHint), inferredTitle, pick(remote, remoteModelURLTitle(src), ""))
	return modelDownloadIntent{Remote: remote, Node: node, Title: title, Format: format, QuantFormat: inferDirectoryQuantFormat(format, "", "", src+" "+title), SourceURL: src, TokenEnv: tokenEnv, IsCustom: true, RemoteReq: req, OnRemoteStarted: onStarted}
}
func localCustomModelDownloadIntent(src, tokenEnv string, resolved *inferyard.ModelResolve) modelDownloadIntent {
	return customModelDownloadIntent(false, core.NodeSnapshot{}, src, "", "", tokenEnv, resolved, core.NodeDownloadStartRequest{}, nil)
}
func remoteCustomModelDownloadIntent(node core.NodeSnapshot, req core.NodeDownloadStartRequest, onStarted func()) modelDownloadIntent {
	return customModelDownloadIntent(true, node, req.SourceURL, req.Format, req.Title, "", nil, req, onStarted)
}

func (s *viewState) requestModelDownload(intent modelDownloadIntent) {
	if s.busy {
		return
	}
	if intent.Remote {
		if node, ok := s.findNode(intent.Node.Record.NodeID); ok {
			intent.Node = node
		}
		if !intent.Node.Online || strings.TrimSpace(intent.RemoteReq.SourceURL) == "" {
			return
		}
	} else if !intent.IsPolystrataPack {
		if intent.SourceURL = strings.TrimSpace(intent.SourceURL); intent.SourceURL == "" || !core.IsSupportedModelURL(intent.SourceURL) || (intent.TokenEnv != "" && !environmentName.MatchString(intent.TokenEnv)) {
			return
		}
	}
	if plan := s.resolveModelDownloadPlan(intent); plan.Kind == modelDownloadProceedDirect {
		s.executeModelDownloadPlan(intent, plan, false)
	} else {
		s.pendingModelDownload = &pendingModelDownloadConfirm{intent: intent, plan: plan}
		s.notify()
	}
}
func (s *viewState) modelDownloadConfirmDialog() {
	c, pending := ui.Current(), s.pendingModelDownload
	openSig := ui.NewSignal(pending != nil)
	ui.Watch(openSig.Get, func(open, prev bool) {
		if prev && !open && s.pendingModelDownload != nil {
			s.pendingModelDownload = nil
			s.notify()
		}
	})
	title, body, primaryLabel := tr("downloads.confirm.title.install_engine"), "", ""
	if pending != nil {
		plan, intent := pending.plan, pending.intent
		bodyTrf := func(base string, args ...any) string {
			return trf(base+pick(intent.Remote, "_remote", ""), append(pick(intent.Remote, []any{"machine", s.nodeName(intent.Node)}, nil), args...)...)
		}
		switch plan.Kind {
		case modelDownloadRepairMLXVLM:
			title, primaryLabel = tr("downloads.confirm.title.repair_mlx_vlm"), tr("downloads.confirm.action.repair_and_download")
			body = bodyTrf("downloads.confirm.body.repair_mlx_vlm", "engineName", plan.RepairEngine.Name, "model", plan.ModelTitle, "version", engines.MinMLXVLMVersion)
		case modelDownloadManualEngine:
			title, primaryLabel = tr("downloads.confirm.title.manual_engine"), tr("downloads.confirm.action.download_anyway")
			body = bodyTrf("downloads.confirm.body.manual_engine", "model", plan.ModelTitle, "engine", plan.EngineLabel)
		default:
			primaryLabel = tr("downloads.confirm.action.install_and_download")
			body = pick(!plan.AllowModelOnly, trf("downloads.confirm.body.install_polystrata_required", "model", plan.ModelTitle, "engine", plan.EngineLabel), bodyTrf("downloads.confirm.body.install_engine", "model", plan.ModelTitle, "engine", plan.EngineLabel))
		}
	}
	studioDialogSig(openSig, design.DialogOptions{Key: "model-download-confirm", Label: title}, ui.Untrack(func() float32 { return c.Theme().Space(140) }), func(panel ui.Element) {
		panel.Key("alert-dlg-model-download-engine-confirm-dialog").Role(ui.RoleAlertDialog)
		dismiss := func() { s.pendingModelDownload = nil; openSig.Set(false); s.notify() }
		design.DialogScrollScaffold("dlg-scroll-model-download-engine-confirm-dialog", func() { heading(title, 2) }, func() {
			if pending == nil {
				return
			}
			t := design.TokensOf()
			prettyText(body).Style(style.TextColor(t.Color.FgSecondary))
			design.ApplyMaterial(ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY)), design.MaterialInset).Children(func() {
				keyValueRow(tr("downloads.confirm.field.model"), pending.plan.ModelTitle, false)
				if pending.plan.Kind == modelDownloadRepairMLXVLM {
					keyValueRow(tr("downloads.confirm.field.component"), "mlx-vlm "+engines.MinMLXVLMVersion, true)
				} else if pending.plan.EngineLabel != "" {
					keyValueRow(tr("downloads.confirm.field.engine"), pending.plan.EngineLabel, false)
				}
			})
		}, func() {
			if pending == nil {
				return
			}
			button(tr("common.cancel")).OnClick(dismiss)
			run := func(inc bool) {
				chosen := *pending
				dismiss()
				s.executeModelDownloadPlan(chosen.intent, chosen.plan, inc)
			}
			mdlWhen(pending.plan.Kind != modelDownloadManualEngine && pending.plan.AllowModelOnly, func() {
				outlineButton(tr("downloads.confirm.action.model_only")).Disabled(s.busy).OnClick(func() { run(false) })
			})
			inc := pending.plan.Kind == modelDownloadInstallEngine || pending.plan.Kind == modelDownloadRepairMLXVLM
			primaryButton(primaryLabel).Disabled(s.busy).OnClick(func() { run(inc) })
		})
	})
}

func (s *viewState) downloadHooks() modelDownloadExecHooks {
	if s.downloadsUI != nil && s.downloadsUI.execHooks != nil {
		return *s.downloadsUI.execHooks
	}
	return modelDownloadExecHooks{}
}
func (s *viewState) callRepairMLXVLM(engineName string) (core.DownloadTask, *core.ApiError) {
	if h := s.downloadHooks(); h.repairMLXVLM != nil {
		return h.repairMLXVLM(engineName)
	}
	if s.service == nil {
		return core.DownloadTask{}, core.Err("internal_error")
	}
	return s.service.RepairMLXVLM(engineName)
}
func (s *viewState) buildRemoteMLXVLMRepairRequest(node core.NodeSnapshot, eng core.EngineAsset) (core.NodeDownloadStartRequest, *core.ApiError) {
	if h := s.downloadHooks(); h.buildRemoteMLXVLMRepair != nil {
		return h.buildRemoteMLXVLMRepair(node.Record.NodeID, eng.Name)
	}
	if s.service != nil {
		return s.service.BuildNodeEngineMLXVLMRepairRequest(node.Record.NodeID, eng.Name)
	}
	return core.NodeDownloadStartRequest{Kind: "engine", Title: fmt.Sprintf("mlx-lm · mlx-vlm %s", provisioning.MLXVLMVersion), Family: "mlx-lm", ReleaseID: sanitizeRemoteOutName(cmp.Or(strings.TrimSpace(eng.Version), provisioning.MLXLMVersion)), TargetPlatform: nodeTargetPlatform(node), InstallMode: "managed_venv", Upgrade: true, ReplacePath: eng.Path, WheelURLs: provisioning.MLXVLMRepairWheelURLs(), Packages: provisioning.MLXVLMRepairPackages()}, nil
}
func (s *viewState) executeModelDownloadPlan(intent modelDownloadIntent, plan modelDownloadPlan, includeEngine bool) {
	if s.busy {
		return
	}
	if intent.Remote {
		node := intent.Node
		if latest, ok := s.findNode(node.Record.NodeID); ok {
			node = latest
		}
		if !node.Online {
			return
		}
		if !includeEngine {
			s.requestNodeDownload(node, intent.RemoteReq, intent.OnRemoteStarted)
			return
		}
		start := s.nodes.startDownloadFn
		mdlWhen(start == nil && s.service != nil, func() { start = s.service.StartNodeDownload })
		if start == nil {
			return
		}
		engReq, updName := remoteEngineRequest(node, plan.Family, plan.Release, plan.Build), ""
		if plan.Kind == modelDownloadRepairMLXVLM {
			var err *core.ApiError
			if engReq, err = s.buildRemoteMLXVLMRepairRequest(node, plan.RepairEngine); err != nil {
				s.submissionFailed(err)
				return
			}
			updName = plan.RepairEngine.Name
		}
		nodeID, toastKey := node.Record.NodeID, pick(plan.Kind == modelDownloadRepairMLXVLM, "downloads.confirm.toast.remote_repair_and_model_queued", "downloads.confirm.toast.remote_both_queued")
		s.performRemoteAction("start-remote-download", func() (string, *core.ApiError) {
			engTask, engErr := start(s.nodeContext(), nodeID, engReq)
			var modelTask core.RemoteDownloadTask
			var modelErr *core.ApiError
			mdlWhen(engErr == nil, func() { modelTask, modelErr = start(s.nodeContext(), nodeID, intent.RemoteReq) })
			nodeSnap := s.captureNodeStateSnapshot(false)
			s.updateView(func() {
				mdlWhen(engErr == nil && engTask.TaskID != "", func() {
					setNestedMap(&s.nodes.downloadRequests, nodeID, engTask.TaskID, engReq)
					mdlWhen(strings.TrimSpace(updName) != "", func() { setNestedMap(&s.nodes.engineUpdateTargets, nodeID, engTask.TaskID, updName) })
				})
				mdlWhen(modelErr == nil && modelTask.TaskID != "", func() { setNestedMap(&s.nodes.downloadRequests, nodeID, modelTask.TaskID, intent.RemoteReq) })
				mdlWhen(intent.OnRemoteStarted != nil && modelErr == nil && modelTask.State != "failed", intent.OnRemoteStarted)
				s.applyNodeStateSnapshot(nodeSnap)
			})
			if err := cmp.Or(engErr, modelErr); err != nil {
				return "", err
			}
			return pick(engTask.State == "failed" || modelTask.State == "failed", "", l10n.TRf(toastKey, "machine", nodeDisplayName(node))), nil
		})
		return
	}
	h, svc := s.downloadHooks(), s.service
	type dlTaskFn = func() (core.DownloadTask, *core.ApiError)
	runDL := func(hasHook bool, hFn, sFn dlTaskFn) *core.ApiError {
		if hasHook {
			_, err := hFn()
			return err
		}
		if svc == nil {
			return core.Err("internal_error")
		}
		_, err := sFn()
		return err
	}
	if intent.IsPolystrataPack {
		s.workDownload(func() (string, *core.ApiError) {
			err := runDL(h.createPolystrataModel != nil, func() (core.DownloadTask, *core.ApiError) { return h.createPolystrataModel(intent.PolystrataReq) }, func() (core.DownloadTask, *core.ApiError) {
				return svc.CreatePolystrataModelAcquire(intent.PolystrataReq)
			})
			return pick(err != nil, "", l10n.TR(pick(includeEngine, "downloads.confirm.toast.both_queued", "downloads.toast.queued"))), err
		})
		return
	}
	req := core.CreateDownloadRequest{SourceUrl: strings.TrimSpace(intent.SourceURL)}
	toastKey := pick(!includeEngine, "downloads.toast.queued", pick(plan.Kind == modelDownloadRepairMLXVLM, "downloads.confirm.toast.repair_and_model_queued", "downloads.confirm.toast.both_queued"))
	s.workDownload(func() (string, *core.ApiError) {
		if includeEngine {
			var err *core.ApiError
			switch {
			case plan.Kind == modelDownloadRepairMLXVLM:
				_, err = s.callRepairMLXVLM(plan.RepairEngine.Name)
			case plan.Build.AcquireMode == core.EngineAcquireManagedVenv:
				mReq := core.ManagedEngineInstallRequest{Family: plan.Family.ID, ReleaseID: plan.Release.ID, BuildID: plan.Build.ID}
				err = runDL(h.createManagedEngine != nil, func() (core.DownloadTask, *core.ApiError) { return h.createManagedEngine(s.ctx, mReq) }, func() (core.DownloadTask, *core.ApiError) { return svc.CreateManagedEngineInstall(s.ctx, mReq) })
			case plan.Build.AcquireMode == core.EngineAcquireDirect:
				src := plan.Build.PrimaryURL()
				err = runDL(h.createEngineDownload != nil, func() (core.DownloadTask, *core.ApiError) { return h.createEngineDownload(src, "") }, func() (core.DownloadTask, *core.ApiError) { return svc.CreateEngineDownload(src, "") })
			case plan.Build.AcquireMode == core.EngineAcquireManagedSetup && plan.Family.ID == inferyard.StrataFamily:
				sReq := strataEngineRequestForBuild(plan.Release, plan.Build)
				err = runDL(h.createStrataSetup != nil, func() (core.DownloadTask, *core.ApiError) { return h.createStrataSetup(sReq) }, func() (core.DownloadTask, *core.ApiError) { return svc.CreateStrataSetup(sReq, nil) })
			case plan.Build.AcquireMode == core.EngineAcquireManagedSetup:
				pReq := polystrataEngineRequestForBuild(plan.Release, plan.Build)
				err = runDL(h.createPolystrataSetup != nil, func() (core.DownloadTask, *core.ApiError) { return h.createPolystrataSetup(pReq) }, func() (core.DownloadTask, *core.ApiError) { return svc.CreatePolystrataSetup(pReq) })
			default:
				err = core.Err("invalid_request")
			}
			if err != nil {
				return "", err
			}
		}
		err := runDL(h.createModelDownload != nil, func() (core.DownloadTask, *core.ApiError) { return h.createModelDownload(s.ctx, req, intent.TokenEnv) }, func() (core.DownloadTask, *core.ApiError) {
			return svc.CreateOrResolveModelDownload(s.ctx, req, intent.TokenEnv)
		})
		return pick(err != nil, "", l10n.TR(toastKey)), err
	})
}

func catalogEngineAssetForTask(families []core.EngineFamilyCatalog, reqIdentity, sourceURL string) (core.EngineAsset, bool) {
	parts, src := strings.Split(strings.TrimSpace(reqIdentity), ":"), strings.TrimSpace(sourceURL)
	var byURL *core.EngineAsset
	for _, fam := range families {
		for _, rel := range fam.Releases {
			for _, b := range rel.Builds {
				if len(parts) == 3 && fam.ID == parts[0] && rel.ID == parts[1] && b.ID == parts[2] {
					return engineForBuild(fam.ID, rel, b), true
				}
				if byURL == nil && src != "" && (strings.EqualFold(b.PrimaryURL(), src) || slices.ContainsFunc(b.Artifacts, func(a core.EngineArtifact) bool { return strings.EqualFold(a.URL, src) })) {
					asset := engineForBuild(fam.ID, rel, b)
					byURL = &asset
				}
			}
		}
	}
	if byURL != nil {
		return *byURL, true
	}
	return core.EngineAsset{}, false
}
func inferEngineAssetFromText(kind, name, sourceURL string) core.EngineAsset {
	hay, eng := strings.ToLower(name+" "+sourceURL), core.EngineAsset{Name: name, Path: sourceURL}
	if kind == "polystrata" || kind == core.ManagedStrataInstallMode {
		eng.Family = pick(kind == "polystrata", inferyard.PolystrataFamily, inferyard.StrataFamily)
		return eng
	}
	for _, rule := range [][2]string{{"polystrata", inferyard.PolystrataFamily}, {"strata", inferyard.StrataFamily}, {"mlx-lm", "mlx-lm"}, {"mlx-vlm", "mlx-lm"}, {"omlx", "omlx"}, {"vllm", "vllm"}, {"ninfer", "ninfer"}, {"llama", "llama-cpp"}} {
		if strings.Contains(hay, rule[0]) {
			eng.Family, eng.Distribution = rule[1], pick(rule[1] == "llama-cpp" && strings.Contains(hay, "prism"), "PrismML", "")
			break
		}
	}
	return eng
}
func (s *viewState) hasInFlightCompatibleEngine(intent modelDownloadIntent, model core.ModelAsset, needsMLXVLM bool, families []core.EngineFamilyCatalog) bool {
	match := func(kind, name, reqID, srcURL, mlxText, updName string, engList []core.EngineAsset, trackedFam, trackedRel string) bool {
		if needsMLXVLM {
			hay := strings.ToLower(mlxText)
			return strings.EqualFold(trackedFam, "mlx-lm") || strings.Contains(hay, "mlx-lm") || strings.Contains(hay, "mlx-vlm") ||
				(updName != "" && slices.ContainsFunc(engList, func(e core.EngineAsset) bool { return e.Name == updName && strings.EqualFold(e.Family, "mlx-lm") }))
		}
		if synth, ok := catalogEngineAssetForTask(families, reqID, srcURL); ok {
			return core.CompatibleStandaloneEngine(model, synth)
		}
		if trackedFam != "" {
			return core.CompatibleStandaloneEngine(model, core.EngineAsset{Family: trackedFam, Version: trackedRel, Name: name, Path: srcURL})
		}
		synth := inferEngineAssetFromText(kind, name, srcURL)
		return synth.Family != "" && core.CompatibleStandaloneEngine(model, synth)
	}
	if intent.Remote {
		regEngines := core.ProjectNodeRegistry(intent.Node).Engines
		return slices.ContainsFunc(intent.Node.Downloads, func(task core.RemoteDownloadTask) bool {
			if terminal(task.State) || (!isEngineDownloadKind(task.Kind) && task.Kind != "engine_install") {
				return false
			}
			req, tracked := s.nodes.downloadRequests[intent.Node.Record.NodeID][task.TaskID]
			reqID := pick(tracked && req.Family != "" && req.ReleaseID != "" && req.BuildID != "", req.Family+":"+req.ReleaseID+":"+req.BuildID, "")
			return match(task.Kind, cmp.Or(req.Title, task.Title), reqID, cmp.Or(task.SourceURL, req.SourceURL), task.Title+" "+task.SourceURL, s.nodes.engineUpdateTargets[intent.Node.Record.NodeID][task.TaskID], regEngines, pick(tracked, req.Family, ""), pick(tracked, req.ReleaseID, ""))
		})
	}
	return slices.ContainsFunc(s.downloads, func(task core.DownloadTask) bool {
		if terminal(task.State) || (!isEngineDownloadKind(task.Kind) && task.Kind != "engine_install") || ((task.Kind == "engine" || task.Kind == "engine_install") && !s.downloadTaskInCurrentWorkspace(task)) {
			return false
		}
		return match(task.Kind, cmp.Or(task.DisplayName, task.OutName), task.RequestedSourceUrl, task.SourceUrl, task.RequestedSourceUrl+" "+task.DisplayName+" "+task.OutName+" "+task.SourceUrl, pick(task.Kind == "engine_update", task.OutName, ""), s.registry.Engines, "", "")
	})
}

func (s *viewState) resolveModelDownloadPlan(intent modelDownloadIntent) modelDownloadPlan {
	format := strings.TrimSpace(intent.Format)
	mdlWhen(format == "", func() { format, _ = inferCustomModelFormatAndTitle(intent.SourceURL, "", nil) })
	title, packFamily := cmp.Or(strings.TrimSpace(intent.Title), remoteModelURLTitle(intent.SourceURL), intent.ModelID), strings.TrimSpace(intent.PackFamily)
	mdlWhen(intent.IsPolystrataPack || format == "strata_pack", func() { format, packFamily = "strata_pack", cmp.Or(packFamily, inferyard.PolystrataFamily) })
	pref := strings.TrimSpace(intent.PreferredEngine)
	quantFormat := inferDirectoryQuantFormat(format, strings.TrimSpace(intent.QuantFormat), pref, intent.ModelID+" "+title+" "+intent.SourceURL+" "+pref)
	model := core.ModelAsset{Name: strings.Join(nonEmptyStrings(intent.ModelID, title, intent.SourceURL), " "), Format: format, Architecture: strings.ToLower(strings.TrimSpace(intent.Architecture)), QuantFormat: quantFormat, PackFamily: packFamily, SourceURL: strings.TrimSpace(intent.SourceURL), Available: true}
	qwen4Dir := format == "directory" && engines.ModelNeedsMLXVLMByMeta(intent.ModelID, title+" "+intent.SourceURL, intent.Architecture)
	needsMLXVLM := qwen4Dir && (strings.EqualFold(pref, "mlx-lm") || strings.EqualFold(quantFormat, "mlx"))

	platform, families, preferCUDA := s.downloadsHostPlatform(), s.engineCatalogRegistry().Families(), s.localPrefersCUDA()
	var ready, pending []core.EngineAsset
	if intent.Remote {
		platform, ready, families, preferCUDA = nodeTargetPlatform(intent.Node), core.ProjectNodeRegistry(intent.Node).Engines, s.remoteEngineFamilies(intent.Node), nodePrefersCUDA(intent.Node)
	} else {
		for _, raw := range s.registry.Engines {
			eng := s.localEngineAssetForCompat(raw)
			if st := s.eligibility(eng.Name).State; eng.Name != "" && st == core.EngineCheckEligible {
				ready = append(ready, eng)
			} else {
				mdlAddIf(&pending, st != core.EngineCheckIneligible, eng)
			}
		}
	}
	isMLX := func(e core.EngineAsset) bool { return strings.EqualFold(strings.TrimSpace(e.Family), "mlx-lm") }
	hasVLM := func(list []core.EngineAsset) bool {
		return slices.ContainsFunc(list, func(e core.EngineAsset) bool { return isMLX(e) && core.EngineHasMLXVLM(e) })
	}
	avail := func(list []core.EngineAsset) []core.EngineAsset {
		return pick(!qwen4Dir, list, slices.DeleteFunc(slices.Clone(list), func(e core.EngineAsset) bool { return isMLX(e) && !core.EngineHasMLXVLM(e) }))
	}
	if (needsMLXVLM && (hasVLM(ready) || hasVLM(pending) || s.hasInFlightCompatibleEngine(intent, model, true, families))) ||
		(!needsMLXVLM && (len(core.RankedModelEngines(model, avail(ready), core.ModelEvidenceSummary{})) > 0 || slices.ContainsFunc(avail(pending), func(e core.EngineAsset) bool { return core.CompatibleStandaloneEngine(model, e) }) || s.hasInFlightCompatibleEngine(intent, model, false, families))) {
		return modelDownloadPlan{Kind: modelDownloadProceedDirect, ModelTitle: title, NeedsMLXVLM: needsMLXVLM}
	}
	if needsMLXVLM || (qwen4Dir && pref == "") {
		for _, eng := range append(slices.Clone(ready), pending...) {
			if core.EngineNeedsMLXVLMRepair(eng) && s.isMLXLMRepairable(intent.Remote, eng) {
				return modelDownloadPlan{Kind: modelDownloadRepairMLXVLM, ModelTitle: title, EngineLabel: "mlx-vlm " + engines.MinMLXVLMVersion, RepairEngine: eng, NeedsMLXVLM: true, AllowModelOnly: true}
			}
		}
	}
	type candidate struct {
		fam   core.EngineFamilyCatalog
		rel   core.EngineRelease
		build core.EnginePlatformBuild
		asset core.EngineAsset
	}
	var autoList, manualList []candidate
	if platform != "" {
		wantNinferID := ""
		mdlWhen(model.Format == "ninfer" && platform == "windows/amd64", func() { wantNinferID = s.modelNinferBuildIDForTarget(intent.Remote, intent.Node) })
		allowCUDA := preferCUDA || wantNinferID != ""
		for _, fam := range families {
			if fam.ExternalApp || (needsMLXVLM && fam.ID != "mlx-lm") || (model.Format == "gguf" && fam.ID == inferyard.StrataFamily && pref != inferyard.StrataFamily) {
				continue
			}
			for _, rel := range fam.ReleasesForPlatform(platform, false) {
				var autoB, manualB []core.EnginePlatformBuild
				for _, b := range rel.BuildsForPlatform(platform) {
					if fam.ID == "ninfer" && b.ID != wantNinferID {
						continue
					}
					hasCPU := slices.Contains(core.ComputeBackendList(b.Variant), "cpu")
					if (!isCUDAEngineBuild(b) || allowCUDA || hasCPU) && pick(intent.Remote, remoteEngineBuildInstallable(b, platform), b.CanDirectDownloadOn(platform) || b.CanManagedVenvInstallOn(platform) || (b.AcquireMode == core.EngineAcquireManagedSetup && (b.Platform == platform || b.Platform == "any"))) {
						autoB = append(autoB, b)
					} else {
						mdlAddIf(&manualB, !isCUDAEngineBuild(b) || preferCUDA || hasCPU, b)
					}
				}
				if builds := pick(len(autoB) > 0, autoB, manualB); len(builds) > 0 {
					b := pickEngineBuildForIDPref(wantNinferID, builds, preferCUDA)
					if asset := engineForBuild(fam.ID, rel, b); core.CompatibleStandaloneEngine(model, asset) {
						dst := pick(len(autoB) > 0, &autoList, &manualList)
						*dst = append(*dst, candidate{fam, rel, b, asset})
					}
				}
			}
		}
	}
	rank := func(cands []candidate) *candidate {
		byKey, assets := make(map[string]candidate, len(cands)), make([]core.EngineAsset, 0, len(cands))
		for _, c := range cands {
			a := c.asset
			a.Name = c.fam.ID + ":" + c.rel.ID + ":" + c.build.ID
			byKey[a.Name], assets = c, append(assets, a)
		}
		ranked := core.RankedModelEngines(model, assets, core.ModelEvidenceSummary{})
		if len(ranked) == 0 {
			return nil
		}
		chosen := byKey[ranked[max(0, slices.IndexFunc(ranked, func(r core.EngineAsset) bool { return pref != "" && r.Family == pref }))].Name]
		return &chosen
	}
	labelFor := func(fam core.EngineFamilyCatalog, rel core.EngineRelease) string {
		name := pick(fam.ID == "llama-cpp" && strings.EqualFold(rel.Distribution, "PrismML"), l10n.TR("downloads.engine.label.llama_prismml"), cmp.Or(strings.TrimSpace(fam.Name), engineFamilyTitle(fam.ID, fam.ID)))
		return pick(strings.TrimSpace(rel.Version) != "", name+" · "+strings.TrimSpace(rel.Version), name)
	}
	if autoCand := rank(autoList); autoCand != nil {
		return modelDownloadPlan{Kind: modelDownloadInstallEngine, ModelTitle: title, EngineLabel: labelFor(autoCand.fam, autoCand.rel), Family: autoCand.fam, Release: autoCand.rel, Build: autoCand.build, NeedsMLXVLM: needsMLXVLM || (qwen4Dir && autoCand.fam.ID == "mlx-lm"), AllowModelOnly: !intent.IsPolystrataPack}
	}
	manualCand := rank(manualList)
	engLabel := cmp.Or(pick(needsMLXVLM, "mlx-lm", ""), pick(pref != "", engineFamilyTitle(pref, pref), ""), map[string]string{
		"gguf":        pick(core.IsPrismOnlyGGUF(model), l10n.TR("downloads.engine.label.llama_prismml"), "llama.cpp"),
		"strata_pack": engineFamilyTitle(cmp.Or(model.PackFamily, inferyard.PolystrataFamily), "PolyStrata"),
		"ninfer":      "NInfer",
		"directory":   pick(model.QuantFormat == "mlx", "mlx-lm", "vLLM"),
	}[model.Format], l10n.TR("common.engine"))
	mdlWhen(manualCand != nil, func() { engLabel = labelFor(manualCand.fam, manualCand.rel) })
	return modelDownloadPlan{Kind: modelDownloadManualEngine, ModelTitle: title, EngineLabel: engLabel, NeedsMLXVLM: needsMLXVLM || (qwen4Dir && manualCand != nil && manualCand.fam.ID == "mlx-lm"), AllowModelOnly: !intent.IsPolystrataPack}
}
