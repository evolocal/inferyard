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
	"inferyard/internal/engine"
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
	modelDownloadSiblingExists
	modelDownloadMemoryIncompatible
)

type modelDownloadIntent struct {
	Remote, IsCustom, IsPolystrataPack                                                                  bool
	Origin                                                                                              downloadOrigin
	OriginEngine                                                                                        string
	Node                                                                                                core.NodeSnapshot
	Title, ModelID, Format, Architecture, QuantFormat, PackFamily, PreferredEngine, SourceURL, TokenEnv string
	EstimatedBytes                                                                                      int64
	PolystrataReq                                                                                       core.PolystrataModelRequest
	RemoteReq                                                                                           core.NodeDownloadStartRequest
	CatalogFit                                                                                          *inferyard.ModelCatalogFit
	OnRemoteStarted                                                                                     func()
}
type modelDownloadPlan struct {
	Kind                        modelDownloadPlanKind
	ModelTitle, EngineLabel     string
	Family                      core.EngineFamilyCatalog
	Release                     core.EngineRelease
	Build                       core.EnginePlatformBuild
	RepairEngine                core.EngineAsset
	NeedsMLXVLM, AllowModelOnly bool
	Sibling                     *modelDownloadSiblingContext
	MemoryWarning               modelDownloadMemoryWarning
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

func inferDirectoryQuantFormat(f, q, p, h string) string {
	return pick(f == "directory" && q == "" && (strings.EqualFold(p, "mlx-lm") || strings.Contains(strings.ToLower(h), "mlx")), "mlx", q)
}
func catalogEntryQuantFormat(e core.CatalogEntry, f string) string {
	return inferDirectoryQuantFormat(f, "", e.Family, e.ID+" "+e.Title+" "+e.URL+" "+e.Family)
}
func localCatalogEntryDownloadIntent(e core.CatalogEntry, src, u string) modelDownloadIntent {
	return catalogDownloadIntent(nil, e, nil, "", src, u, nil)
}
func remoteCatalogEntryDownloadIntent(n core.NodeSnapshot, e core.CatalogEntry, src string) modelDownloadIntent {
	return catalogDownloadIntent(&n, e, nil, "", src, "", nil)
}
func localCustomModelDownloadIntent(src, tok string, r *inferyard.ModelResolve) modelDownloadIntent {
	return customModelDownloadIntent(nil, src, "", "", tok, r, nil, nil)
}
func remoteCustomModelDownloadIntent(n core.NodeSnapshot, req core.NodeDownloadStartRequest, on func()) modelDownloadIntent {
	return customModelDownloadIntent(&n, req.SourceURL, req.Format, req.Title, "", nil, &req, on)
}

func catalogDownloadIntent(node *core.NodeSnapshot, entry core.CatalogEntry, vm *core.ModelAsset, pref, srcPref, activeURL string, reqPtr *core.NodeDownloadStartRequest) modelDownloadIntent {
	remote, isPoly, rn, req, model := node != nil, isPolystrataCatalogEntry(entry), mdlDeref(node), mdlDeref(reqPtr), mdlDeref(vm)
	if vm == nil {
		f, pf := pick(isPoly, "strata_pack", modelCatalogFormat(entry)), pick(isPoly, inferyard.PolystrataFamily, "")
		mdlWhen(remote, func() { req = remoteCatalogModelRequest(entry, srcPref) })
		model, pref = core.ModelAsset{Format: f, Architecture: strings.ToLower(strings.TrimSpace(entry.Architecture)), QuantFormat: catalogEntryQuantFormat(entry, f), PackFamily: pf}, cmp.Or(strings.TrimSpace(entry.Family), pf)
	}
	in := modelDownloadIntent{Remote: remote, IsPolystrataPack: !remote && isPoly, Node: rn, Title: cmp.Or(pick(remote, req.Title, ""), modelCatalogTitle(entry)), ModelID: entry.ID, Format: model.Format, Architecture: model.Architecture, QuantFormat: model.QuantFormat, PackFamily: model.PackFamily, PreferredEngine: pref, SourceURL: pick(remote, req.SourceURL, activeURL), EstimatedBytes: estimateCatalogEntryDownloadBytes(entry), RemoteReq: req}
	if in.IsPolystrataPack {
		in.PolystrataReq = core.PolystrataModelRequest{CatalogID: entry.ID, Title: modelCatalogTitle(entry), Family: entry.PolystrataFamily, Model: entry.PolystrataModel, Context: int(entry.RecommendedContext), ModelSource: srcPref, TotalBytes: entry.Bytes}
	}
	return in
}
func inferCustomModelFormatAndTitle(rawURL, title string, res *inferyard.ModelResolve) (string, string) {
	extFmt := map[string]string{".gguf": "gguf", ".ninfer": "ninfer"}
	if res != nil {
		title = cmp.Or(strings.TrimSpace(res.Filename), strings.TrimSpace(res.Repository), title)
		if rf := extFmt[strings.ToLower(path.Ext(strings.TrimSpace(res.Filename)))]; rf != "" || strings.EqualFold(strings.TrimSpace(res.Kind), "directory") {
			return cmp.Or(rf, "directory"), cmp.Or(title, remoteModelURLTitle(rawURL))
		}
	}
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "directory", cmp.Or(title, strings.TrimSpace(rawURL))
	}
	base, parts := path.Base(strings.TrimRight(parsed.Path, "/")), strings.Split(strings.Trim(parsed.Path, "/"), "/")
	mdlWhen(strings.Contains(strings.ToLower(parsed.Hostname()), "modelscope") && len(parts) > 0 && strings.EqualFold(parts[0], "models"), func() { parts = parts[1:] })
	f := extFmt[strings.ToLower(path.Ext(base))]
	return cmp.Or(f, "directory"), cmp.Or(title, pick(f != "", base, pick(len(parts) >= 2 && parts[1] != "", parts[min(1, len(parts)-1)], base)))
}
func customModelDownloadIntent(node *core.NodeSnapshot, rawURL, fmtH, titleH, tok string, res *inferyard.ModelResolve, reqPtr *core.NodeDownloadStartRequest, on func()) modelDownloadIntent {
	remote, rn, req := node != nil, mdlDeref(node), mdlDeref(reqPtr)
	src := pick(remote, rawURL, strings.TrimSpace(rawURL))
	if e, ok := core.CatalogEntryByURL(src); ok && e.Kind == core.CatalogModel {
		in := catalogDownloadIntent(node, e, nil, "", pick(remote, req.Source, ""), src, nil)
		in.TokenEnv, in.IsCustom, in.RemoteReq, in.OnRemoteStarted = tok, true, req, on
		return in
	}
	iFmt, iTitle := inferCustomModelFormatAndTitle(src, strings.TrimSpace(titleH), res)
	f, t := cmp.Or(strings.TrimSpace(fmtH), iFmt, "directory"), cmp.Or(strings.TrimSpace(titleH), iTitle, pick(remote, remoteModelURLTitle(src), ""))
	estBytes := pick(res != nil && res.Bytes != nil && *res.Bytes > 0, func() int64 { return *res.Bytes }, func() int64 { return req.TotalBytes })()
	return modelDownloadIntent{Remote: remote, Node: rn, Title: t, Format: f, QuantFormat: inferDirectoryQuantFormat(f, "", "", src+" "+t), SourceURL: src, TokenEnv: tok, EstimatedBytes: estBytes, IsCustom: true, RemoteReq: req, OnRemoteStarted: on}
}

func (s *viewState) requestModelDownload(intent modelDownloadIntent) {
	if intent.Origin == downloadOriginUnknown {
		meta := s.currentDownloadOriginMeta()
		intent.Origin, intent.OriginEngine = meta.origin, cmp.Or(strings.TrimSpace(intent.OriginEngine), meta.engine)
	}
	mdlWhen(intent.Remote, func() { intent.Node = s.mdlLatestNode(intent.Node) })
	mdlWhen(!intent.Remote && !intent.IsPolystrataPack, func() { intent.SourceURL = strings.TrimSpace(intent.SourceURL) })
	if s.busy || (intent.Remote && (!intent.Node.Online || strings.TrimSpace(intent.RemoteReq.SourceURL) == "")) || (!intent.Remote && !intent.IsPolystrataPack && (intent.SourceURL == "" || !core.IsSupportedModelURL(intent.SourceURL) || (intent.TokenEnv != "" && !environmentName.MatchString(intent.TokenEnv)))) {
		return
	}
	if s.checkDownloadIntentSecurity(intent) {
		return
	}
	plan := s.resolveModelDownloadPlan(intent)
	mdlIf(plan.Kind == modelDownloadProceedDirect, func() { s.executeModelDownloadPlan(intent, plan, false) }, func() { s.pendingModelDownload = &pendingModelDownloadConfirm{intent, plan}; s.notify() })
}
func (s *viewState) modelDownloadConfirmDialog() {
	c, pending := ui.Current(), s.pendingModelDownload
	openSig, clear := ui.NewSignal(pending != nil), func() { s.pendingModelDownload = nil; s.notify() }
	ui.Watch(openSig.Get, func(o, p bool) { mdlWhen(p && !o && s.pendingModelDownload != nil, clear) })
	title, body, primaryLabel := tr("downloads.confirm.title.install_engine"), "", ""
	if pending != nil {
		p, in, mach, sfx := pending.plan, pending.intent, "", pick(pending.intent.Remote, "_remote", "")
		mdlWhen(in.Remote, func() { mach = s.nodeName(in.Node) })
		var cfg [3]string
		switch p.Kind {
		case modelDownloadMemoryIncompatible:
			cfg = [3]string{"title.memory_incompatible", "action.save_only", "body.memory_incompatible" + sfx}
		case modelDownloadSiblingExists:
			cfg = [3]string{"title.sibling_exists", pick(p.MemoryWarning.Incompatible, "action.save_only", "action.download_alongside"), "body.sibling_exists" + sfx}
		case modelDownloadRepairMLXVLM:
			cfg = [3]string{"title.repair_mlx_vlm", "action.repair_and_download", "body.repair_mlx_vlm" + sfx}
		case modelDownloadManualEngine:
			cfg = [3]string{"title.manual_engine", pick(p.MemoryWarning.Incompatible, "action.save_only", "action.download_anyway"), "body.manual_engine" + sfx}
		default:
			cfg = [3]string{"title.install_engine", "action.install_and_download", pick(!p.AllowModelOnly, "body.install_polystrata_required", "body.install_engine"+sfx)}
		}
		extraSize, familyTitle := "", p.ModelTitle
		if p.Sibling != nil {
			extraSize, familyTitle = catalogHumanSize(p.Sibling.ExtraDiskBytes), cmp.Or(p.Sibling.FamilyTitle, p.ModelTitle)
		}
		title, primaryLabel, body = tr("downloads.confirm."+cfg[0]), tr("downloads.confirm."+cfg[1]), trf("downloads.confirm."+cfg[2], "machine", mach, "engineName", p.RepairEngine.Name, "model", p.ModelTitle, "family", familyTitle, "size", extraSize, "engine", p.EngineLabel, "version", engines.MinMLXVLMVersion)
	}
	studioDialogSig(openSig, design.DialogOptions{Key: "model-download-confirm", Label: title}, ui.Untrack(func() float32 { return c.Theme().Space(140) }), func(panel ui.Element) {
		panel.Key("alert-dlg-model-download-engine-confirm-dialog").Role(ui.RoleAlertDialog)
		dismiss := func() { openSig.Set(false); clear() }
		design.DialogScrollScaffold("dlg-scroll-model-download-engine-confirm-dialog", func() { heading(title, 2) }, func() {
			mdlWhen(pending != nil, func() {
				t, p, isRep := design.TokensOf(), pending.plan, pending.plan.Kind == modelDownloadRepairMLXVLM
				prettyText(body).Style(style.TextColor(t.Color.FgSecondary))
				renderModelDownloadMemoryWarningBanner(p.MemoryWarning)
				ui.Column().Style(fillMin0, style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
					if p.Sibling != nil {
						keyValueRow(tr("downloads.confirm.field.existing_variant"), p.Sibling.ExistingSummary, true)
						keyValueRow(tr("downloads.confirm.field.target_variant"), p.Sibling.TargetSummary, true)
						mdlWhen(p.Sibling.DeltaSummary != "", func() { keyValueRow(tr("downloads.confirm.field.comparison"), p.Sibling.DeltaSummary, true) })
						mdlWhen(p.Sibling.DiskFreeBytes != nil, func() {
							keyValueRow(tr("downloads.confirm.field.disk_free"), catalogHumanSize(*p.Sibling.DiskFreeBytes), true)
						})
					} else {
						keyValueRow(tr("downloads.confirm.field.model"), p.ModelTitle, false)
					}
					k, v := tr(pick(isRep, "downloads.confirm.field.component", "downloads.confirm.field.engine")), pick(isRep, "mlx-vlm "+engines.MinMLXVLMVersion, p.EngineLabel)
					mdlWhen(p.Kind != modelDownloadSiblingExists && p.Kind != modelDownloadMemoryIncompatible && (isRep || p.EngineLabel != ""), func() { keyValueRow(k, v, true) })
				})
			})
		}, func() {
			mdlWhen(pending != nil, func() {
				button(tr("common.cancel")).OnClick(dismiss)
				p, isRep := pending.plan, pending.plan.Kind == modelDownloadRepairMLXVLM
				moLbl := tr(pick(p.MemoryWarning.Incompatible, "downloads.confirm.action.save_only", "downloads.confirm.action.model_only"))
				run := func(inc bool) { cp := *pending; dismiss(); s.executeModelDownloadPlan(cp.intent, cp.plan, inc) }
				act := func(b ui.Element, inc bool) { b.Disabled(s.busy).OnClick(func() { run(inc) }) }
				mdlWhen(p.Kind != modelDownloadManualEngine && p.Kind != modelDownloadSiblingExists && p.Kind != modelDownloadMemoryIncompatible && p.AllowModelOnly, func() { act(outlineButton(moLbl), false) })
				act(primaryButton(primaryLabel), p.Kind == modelDownloadInstallEngine || isRep)
			})
		})
	})
}
func mdlTaskErr(_ core.DownloadTask, err *core.ApiError) *core.ApiError { return err }
func mdlStrataSetup(s *core.Service, r core.StrataSetupRequest) (core.DownloadTask, *core.ApiError) {
	return s.CreateStrataSetup(r, nil)
}
func (s *viewState) downloadHooks() (h modelDownloadExecHooks) {
	mdlWhen(s.downloadsUI != nil && s.downloadsUI.execHooks != nil, func() { h = *s.downloadsUI.execHooks })
	return h
}
func mdlDL1Task[A any](s *core.Service, h func(A) (core.DownloadTask, *core.ApiError), fb func(*core.Service, A) (core.DownloadTask, *core.ApiError), a A) (core.DownloadTask, *core.ApiError) {
	if h != nil {
		return h(a)
	}
	if s == nil {
		return core.DownloadTask{}, core.Err("internal_error")
	}
	return fb(s, a)
}
func mdlDL2Task[A, B any](s *core.Service, h func(A, B) (core.DownloadTask, *core.ApiError), fb func(*core.Service, A, B) (core.DownloadTask, *core.ApiError), a A, b B) (core.DownloadTask, *core.ApiError) {
	if h != nil {
		return h(a, b)
	}
	if s == nil {
		return core.DownloadTask{}, core.Err("internal_error")
	}
	return fb(s, a, b)
}
func (s *viewState) callRepairMLXVLM(n string) *core.ApiError {
	return mdlTaskErr(s.callRepairMLXVLMTask(n))
}
func (s *viewState) callRepairMLXVLMTask(n string) (core.DownloadTask, *core.ApiError) {
	return mdlDL1Task(s.service, s.downloadHooks().repairMLXVLM, (*core.Service).RepairMLXVLM, n)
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
		node, start := s.mdlLatestNode(intent.Node), s.nodes.startDownloadFn
		mdlWhen(start == nil && s.service != nil, func() { start = s.service.StartNodeDownload })
		mdlWhen(node.Online && !includeEngine, func() { s.requestNodeDownload(node, intent.RemoteReq, intent.OnRemoteStarted) })
		if !node.Online || !includeEngine || start == nil {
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
		nid, toastKey := node.Record.NodeID, pick(plan.Kind == modelDownloadRepairMLXVLM, "downloads.confirm.toast.remote_repair_and_model_queued", "downloads.confirm.toast.remote_both_queued")
		s.performRemoteAction("start-remote-download", func() (string, *core.ApiError) {
			engTask, engErr := start(s.nodeContext(), nid, engReq)
			mTask, mErr := core.RemoteDownloadTask{}, (*core.ApiError)(nil)
			mdlWhen(engErr == nil, func() { mTask, mErr = start(s.nodeContext(), nid, intent.RemoteReq) })
			snap := s.captureNodeStateSnapshot(false)
			s.updateView(func() {
				setReq := func(id string, r core.NodeDownloadStartRequest) { setNestedMap(&s.nodes.downloadRequests, nid, id, r) }
				setUpd := func() { setNestedMap(&s.nodes.engineUpdateTargets, nid, engTask.TaskID, updName) }
				mdlWhen(engErr == nil && engTask.TaskID != "", func() { setReq(engTask.TaskID, engReq) })
				mdlWhen(engErr == nil && engTask.TaskID != "" && strings.TrimSpace(updName) != "", setUpd)
				mdlWhen(mErr == nil && mTask.TaskID != "", func() { setReq(mTask.TaskID, intent.RemoteReq) })
				mdlWhen(intent.OnRemoteStarted != nil && mErr == nil && mTask.State != "failed", intent.OnRemoteStarted)
				s.applyNodeStateSnapshot(snap)
			})
			err := cmp.Or(engErr, mErr)
			return pick(err != nil || engTask.State == "failed" || mTask.State == "failed", "", l10n.TRf(toastKey, "machine", nodeDisplayName(node))), err
		})
		return
	}
	h, svc, req := s.downloadHooks(), s.service, core.CreateDownloadRequest{SourceUrl: strings.TrimSpace(intent.SourceURL)}
	meta := downloadOriginMeta{origin: intent.Origin, engine: strings.TrimSpace(intent.OriginEngine)}
	if meta.origin == downloadOriginUnknown {
		meta = s.currentDownloadOriginMeta()
	}
	toastKey := pick(!includeEngine, "downloads.toast.queued", pick(!intent.IsPolystrataPack && plan.Kind == modelDownloadRepairMLXVLM, "downloads.confirm.toast.repair_and_model_queued", "downloads.confirm.toast.both_queued"))
	s.workDownload(func() (string, *core.ApiError) {
		if intent.IsPolystrataPack {
			t, err := mdlDL1Task(svc, h.createPolystrataModel, (*core.Service).CreatePolystrataModelAcquire, intent.PolystrataReq)
			if err == nil && t.TaskId != "" {
				s.recordDownloadOriginMeta(t.TaskId, meta)
			}
			return pick(err != nil, "", l10n.TR(toastKey)), err
		}
		if includeEngine {
			if err := s.checkCombinedLocalDownloadDiskSpace(intent, plan); err != nil {
				return "", err
			}
			var engTask core.DownloadTask
			var err *core.ApiError
			switch {
			case plan.Kind == modelDownloadRepairMLXVLM:
				engTask, err = s.callRepairMLXVLMTask(plan.RepairEngine.Name)
			case plan.Build.AcquireMode == core.EngineAcquireManagedVenv:
				engTask, err = mdlDL2Task(svc, h.createManagedEngine, (*core.Service).CreateManagedEngineInstall, s.ctx, core.ManagedEngineInstallRequest{Family: plan.Family.ID, ReleaseID: plan.Release.ID, BuildID: plan.Build.ID})
			case plan.Build.AcquireMode == core.EngineAcquireDirect:
				engTask, err = mdlDL2Task(svc, h.createEngineDownload, (*core.Service).CreateEngineDownload, plan.Build.PrimaryURL(), "")
			case plan.Build.AcquireMode == core.EngineAcquireManagedSetup && plan.Family.ID == inferyard.StrataFamily:
				engTask, err = mdlDL1Task(svc, h.createStrataSetup, mdlStrataSetup, strataEngineRequestForBuild(plan.Release, plan.Build))
			case plan.Build.AcquireMode == core.EngineAcquireManagedSetup:
				engTask, err = mdlDL1Task(svc, h.createPolystrataSetup, (*core.Service).CreatePolystrataSetup, polystrataEngineRequestForBuild(plan.Release, plan.Build))
			default:
				err = core.Err("invalid_request")
			}
			if err != nil {
				return "", err
			}
			if engTask.TaskId != "" {
				s.recordDownloadOriginMeta(engTask.TaskId, meta)
			}
		}
		var mTask core.DownloadTask
		var err *core.ApiError
		if h.createModelDownload != nil {
			mTask, err = h.createModelDownload(s.ctx, req, intent.TokenEnv)
		} else if svc == nil {
			err = core.Err("internal_error")
		} else {
			mTask, err = svc.CreateOrResolveModelDownload(s.ctx, req, intent.TokenEnv)
		}
		if err == nil && mTask.TaskId != "" {
			s.recordDownloadOriginMeta(mTask.TaskId, meta)
		}
		return pick(err != nil, "", l10n.TR(toastKey)), err
	})
}

func catalogEngineAssetForTask(families []core.EngineFamilyCatalog, reqID, sourceURL string) (core.EngineAsset, bool) {
	parts, src, foundURL := strings.Split(strings.TrimSpace(reqID), ":"), strings.TrimSpace(sourceURL), false
	var byURL core.EngineAsset
	for _, fam := range families {
		for _, rel := range fam.Releases {
			for _, b := range rel.Builds {
				if len(parts) == 3 && fam.ID == parts[0] && rel.ID == parts[1] && b.ID == parts[2] {
					return engineForBuild(fam.ID, rel, b), true
				}
				mdlWhen(!foundURL && src != "" && (strings.EqualFold(b.PrimaryURL(), src) || slices.ContainsFunc(b.Artifacts, func(a core.EngineArtifact) bool { return strings.EqualFold(a.URL, src) })), func() { byURL, foundURL = engineForBuild(fam.ID, rel, b), true })
			}
		}
	}
	return byURL, foundURL
}
func inferEngineAssetFromText(kind, name, sourceURL string) core.EngineAsset {
	hay, eng := strings.ToLower(name+" "+sourceURL), core.EngineAsset{Name: name, Path: sourceURL, Family: map[string]string{"polystrata": inferyard.PolystrataFamily, core.ManagedStrataInstallMode: inferyard.StrataFamily}[kind]}
	if eng.Family != "" {
		return eng
	}
	for _, r := range [][2]string{{"polystrata", inferyard.PolystrataFamily}, {"strata", inferyard.StrataFamily}, {"mlx-lm", "mlx-lm"}, {"mlx-vlm", "mlx-lm"}, {"omlx", "omlx"}, {"splash", "splash"}, {"vllm", "vllm"}, {"ninfer", "ninfer"}, {"llama", "llama-cpp"}} {
		if strings.Contains(hay, r[0]) {
			eng.Family, eng.Distribution = r[1], pick(r[1] == "llama-cpp" && strings.Contains(hay, "prism"), "PrismML", "")
			return eng
		}
	}
	return eng
}
func (s *viewState) hasInFlightCompatibleEngine(intent modelDownloadIntent, model core.ModelAsset, needsMLXVLM bool, families []core.EngineFamilyCatalog) bool {
	engList := pick(intent.Remote, core.ProjectNodeRegistry(intent.Node).Engines, s.registry.Engines)
	match := func(kind, name, reqID, srcURL, mlxText, updName, tFam, tRel string) bool {
		if needsMLXVLM {
			hay := strings.ToLower(mlxText)
			return strings.EqualFold(tFam, "mlx-lm") || strings.Contains(hay, "mlx-lm") || strings.Contains(hay, "mlx-vlm") || (updName != "" && slices.ContainsFunc(engList, func(e core.EngineAsset) bool { return e.Name == updName && strings.EqualFold(e.Family, "mlx-lm") }))
		}
		synth, ok := catalogEngineAssetForTask(families, reqID, srcURL)
		mdlWhen(!ok, func() {
			synth = pick(tFam != "", core.EngineAsset{Family: tFam, Version: tRel, Name: name, Path: srcURL}, inferEngineAssetFromText(kind, name, srcURL))
		})
		return (ok || tFam != "" || synth.Family != "") && core.CompatibleStandaloneEngine(model, synth)
	}
	if intent.Remote {
		nid := intent.Node.Record.NodeID
		return slices.ContainsFunc(intent.Node.Downloads, func(t core.RemoteDownloadTask) bool {
			req, ok := s.nodes.downloadRequests[nid][t.TaskID]
			reqID := pick(ok && req.Family != "" && req.ReleaseID != "" && req.BuildID != "", req.Family+":"+req.ReleaseID+":"+req.BuildID, "")
			return !terminal(t.State) && mdlIsEngineTaskKind(t.Kind) && match(t.Kind, cmp.Or(req.Title, t.Title), reqID, cmp.Or(t.SourceURL, req.SourceURL), t.Title+" "+t.SourceURL, s.nodes.engineUpdateTargets[nid][t.TaskID], pick(ok, req.Family, ""), pick(ok, req.ReleaseID, ""))
		})
	}
	return slices.ContainsFunc(s.downloads, func(t core.DownloadTask) bool {
		return !terminal(t.State) && mdlIsEngineTaskKind(t.Kind) && ((t.Kind != "engine" && t.Kind != "engine_install") || s.downloadTaskInCurrentWorkspace(t)) && match(t.Kind, cmp.Or(t.DisplayName, t.OutName), t.RequestedSourceUrl, t.SourceUrl, t.RequestedSourceUrl+" "+t.DisplayName+" "+t.OutName+" "+t.SourceUrl, pick(t.Kind == "engine_update", t.OutName, ""), "", "")
	})
}

func (s *viewState) resolveModelDownloadPlan(intent modelDownloadIntent) modelDownloadPlan {
	format := strings.TrimSpace(intent.Format)
	mdlWhen(format == "", func() { format, _ = inferCustomModelFormatAndTitle(intent.SourceURL, "", nil) })
	title, packFamily, pref := cmp.Or(strings.TrimSpace(intent.Title), remoteModelURLTitle(intent.SourceURL), intent.ModelID), strings.TrimSpace(intent.PackFamily), strings.TrimSpace(intent.PreferredEngine)
	mdlWhen(intent.IsPolystrataPack || format == "strata_pack", func() { format, packFamily = "strata_pack", cmp.Or(packFamily, inferyard.PolystrataFamily) })
	quantFormat := inferDirectoryQuantFormat(format, strings.TrimSpace(intent.QuantFormat), pref, intent.ModelID+" "+title+" "+intent.SourceURL+" "+pref)
	model := core.ModelAsset{Name: strings.Join(nonEmptyStrings(intent.ModelID, title, intent.SourceURL), " "), Format: format, Architecture: strings.ToLower(strings.TrimSpace(intent.Architecture)), QuantFormat: quantFormat, PackFamily: packFamily, SourceURL: strings.TrimSpace(intent.SourceURL), Available: true}
	qwen4Dir := format == "directory" && engines.ModelNeedsMLXVLMByMeta(intent.ModelID, title+" "+intent.SourceURL, intent.Architecture)
	needsMLXVLM := qwen4Dir && (strings.EqualFold(pref, "mlx-lm") || strings.EqualFold(quantFormat, "mlx"))
	platform, families, preferCUDA := s.mdlTargetCatalog(intent.Remote, intent.Node)
	ready, pending := s.mdlCheckedForTarget(intent.Remote, intent.Node)
	isMLX := func(e core.EngineAsset) bool { return strings.EqualFold(strings.TrimSpace(e.Family), "mlx-lm") }
	all := append(slices.Clone(ready), pending...)
	compatAll := pick(!qwen4Dir, all, slices.DeleteFunc(slices.Clone(all), func(e core.EngineAsset) bool { return isMLX(e) && !core.EngineHasMLXVLM(e) }))
	sibling, memWarn := s.findInstalledFamilySiblings(intent), s.resolveModelDownloadMemoryWarning(intent)
	compatEngine := func(m core.ModelAsset, e core.EngineAsset) bool {
		if intent.Remote {
			return core.CompatibleStandaloneEngineForSnapshot(m, e, intent.Node.DeviceSnapshot.Snapshot)
		}
		if len(s.device.Snapshot) > 0 && !core.CompatibleStandaloneEngineForSnapshot(m, e, s.device.Snapshot) {
			return false
		}
		return core.CompatibleStandaloneEngine(m, e)
	}
	hasExisting := pick(needsMLXVLM, slices.ContainsFunc(all, func(e core.EngineAsset) bool { return isMLX(e) && core.EngineHasMLXVLM(e) }), slices.ContainsFunc(compatAll, func(e core.EngineAsset) bool { return compatEngine(model, e) }))
	if hasExisting || s.hasInFlightCompatibleEngine(intent, model, needsMLXVLM, families) {
		if sibling != nil {
			return modelDownloadPlan{Kind: modelDownloadSiblingExists, ModelTitle: title, NeedsMLXVLM: needsMLXVLM, Sibling: sibling, MemoryWarning: memWarn}
		}
		if memWarn.Incompatible {
			return modelDownloadPlan{Kind: modelDownloadMemoryIncompatible, ModelTitle: title, NeedsMLXVLM: needsMLXVLM, MemoryWarning: memWarn}
		}
		return modelDownloadPlan{Kind: modelDownloadProceedDirect, ModelTitle: title, NeedsMLXVLM: needsMLXVLM}
	}
	if needsMLXVLM || (qwen4Dir && pref == "") {
		if idx := slices.IndexFunc(all, func(e core.EngineAsset) bool {
			return core.EngineNeedsMLXVLMRepair(e) && s.isMLXLMRepairable(intent.Remote, e)
		}); idx >= 0 {
			return modelDownloadPlan{Kind: modelDownloadRepairMLXVLM, ModelTitle: title, EngineLabel: "mlx-vlm " + engines.MinMLXVLMVersion, RepairEngine: all[idx], NeedsMLXVLM: true, AllowModelOnly: true, Sibling: sibling, MemoryWarning: memWarn}
		}
	}
	type candItem struct {
		p modelDownloadPlan
		a core.EngineAsset
	}
	var autoList, manualList []candItem
	wantNinferID := ""
	mdlWhen(model.Format == "ninfer" && platform == "windows/amd64", func() { wantNinferID = s.modelNinferBuildIDForTarget(intent.Remote, intent.Node) })
	allowCUDA := preferCUDA || wantNinferID != ""
	for _, fam := range pick(platform != "", families, nil) {
		if fam.ExternalApp || (needsMLXVLM && fam.ID != "mlx-lm") || (model.Format == "gguf" && fam.ID == inferyard.StrataFamily && pref != inferyard.StrataFamily) {
			continue
		}
		for _, rel := range fam.ReleasesForPlatform(platform, false) {
			var autoB, manualB []core.EnginePlatformBuild
			for _, b := range rel.BuildsForPlatform(platform) {
				hasCPU, okN := mdlHasCPU(b.Variant), fam.ID != "ninfer" || b.ID == wantNinferID
				autoOK := okN && (!isCUDAEngineBuild(b) || allowCUDA || hasCPU) && mdlBuildAutoInstallable(intent.Remote, platform, b)
				mdlAddIf(pick(autoOK, &autoB, &manualB), okN && (autoOK || !isCUDAEngineBuild(b) || preferCUDA || hasCPU), b)
			}
			if builds := pick(len(autoB) > 0, autoB, manualB); len(builds) > 0 {
				b := pickEngineBuildForIDPref(wantNinferID, builds, preferCUDA)
				asset := engineForBuild(fam.ID, rel, b)
				asset.Name = fam.ID + ":" + rel.ID + ":" + b.ID
				mdlAddIf(pick(len(autoB) > 0, &autoList, &manualList), compatEngine(model, asset), candItem{modelDownloadPlan{Family: fam, Release: rel, Build: b}, asset})
			}
		}
	}
	cands, kind := pick(len(autoList) > 0, autoList, manualList), pick(len(autoList) > 0, modelDownloadInstallEngine, modelDownloadManualEngine)
	plan := modelDownloadPlan{Kind: kind, ModelTitle: title, AllowModelOnly: !intent.IsPolystrataPack, NeedsMLXVLM: needsMLXVLM, Sibling: sibling, MemoryWarning: memWarn}
	if len(cands) > 0 {
		assets := make([]core.EngineAsset, len(cands))
		for i, c := range cands {
			assets[i] = c.a
		}
		ranked := core.RankedModelEngines(model, assets, core.ModelEvidenceSummary{})
		want := ranked[max(0, slices.IndexFunc(ranked, func(r core.EngineAsset) bool { return pref != "" && r.Family == pref }))].Name
		c := cands[slices.IndexFunc(cands, func(c candItem) bool { return c.a.Name == want })].p
		name := pick(c.Family.ID == "llama-cpp" && strings.EqualFold(c.Release.Distribution, "PrismML"), l10n.TR("downloads.engine.label.llama_prismml"), cmp.Or(strings.TrimSpace(c.Family.Name), engineFamilyTitle(c.Family.ID, c.Family.ID)))
		plan.EngineLabel, plan.NeedsMLXVLM = pick(strings.TrimSpace(c.Release.Version) != "", name+" · "+strings.TrimSpace(c.Release.Version), name), needsMLXVLM || (qwen4Dir && c.Family.ID == "mlx-lm")
		mdlWhen(kind == modelDownloadInstallEngine, func() { plan.Family, plan.Release, plan.Build = c.Family, c.Release, c.Build })
		return plan
	}
	plan.EngineLabel = cmp.Or(pick(needsMLXVLM, engine.DisplayName("mlx-lm"), ""), pick(pref != "", engineFamilyTitle(pref, pref), ""), map[string]string{"gguf": pick(core.IsPrismOnlyGGUF(model), l10n.TR("downloads.engine.label.llama_prismml"), engine.DisplayName("llama-cpp")), "strata_pack": engineFamilyTitle(cmp.Or(model.PackFamily, inferyard.PolystrataFamily), engine.DisplayName(inferyard.PolystrataFamily)), "ninfer": engine.DisplayName("ninfer"), "directory": pick(model.QuantFormat == "mlx", engine.DisplayName("mlx-lm"), engine.DisplayName("vllm"))}[model.Format], l10n.TR("common.engine"))
	return plan
}
