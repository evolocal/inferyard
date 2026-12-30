package pages

import (
	"cmp"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	"inferyard/internal/modelguard"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type modelSecurityModalState struct {
	open             bool
	report           modelguard.Report
	modelName        string
	modelPath        string
	sourceKind       string
	nodeLabel        string
	familyQuery      string
	deletable        bool
	isRemote         bool
	overrideChecked  bool
	onDelete         func()
	onOpenDir        func()
	onOverrideLaunch func()
}

func extractSecurityReportFromError(e *core.ApiError) (modelguard.Report, bool) {
	if e == nil {
		return modelguard.Report{}, false
	}
	rep, ok := core.ExtractSecurityReportFromError(e)
	if !ok || rep == nil {
		return modelguard.Report{}, false
	}
	return *rep, true
}

func isSecurityBlockedApiError(e *core.ApiError) bool {
	return e != nil && core.IsModelSecurityBlockedError(e)
}

func securityFindingSummaryText(f modelguard.Finding) string {
	switch f.Code {
	case "advisory_blocked_repo", "advisory_blocked_revision", "advisory_blocked_publisher", "advisory_blocked_sha256", "advisory_blocked_template":
		return trf("models.security.reason.advisory", "id", cmp.Or(f.AdvisoryID, "advisory"))
	case "chat_template_injection":
		return tr("models.security.reason.chat_template_injection")
	case "chat_template_hidden_unicode":
		return tr("models.security.reason.chat_template_hidden_unicode")
	case "chat_template_ssti":
		return tr("models.security.reason.chat_template_ssti")
	case "malicious_python_code":
		return tr("models.security.reason.malicious_python_code")
	case "unsafe_pickle_weights":
		return tr("models.security.reason.unsafe_pickle_weights")
	case "chat_template_drift":
		return tr("models.security.reason.chat_template_drift")
	case "custom_python_code":
		return tr("models.security.reason.custom_python_code")
	default:
		return cmp.Or(strings.TrimSpace(f.Message), tr("models.security.reason.generic_block"))
	}
}

func securityFindingDetailText(f modelguard.Finding) string {
	switch f.Code {
	case "advisory_blocked_repo", "advisory_blocked_revision", "advisory_blocked_publisher", "advisory_blocked_sha256", "advisory_blocked_template":
		return tr("models.security.modal.detail.advisory")
	case "chat_template_injection":
		return tr("models.security.modal.detail.chat_template_injection")
	case "chat_template_hidden_unicode":
		return tr("models.security.modal.detail.chat_template_hidden_unicode")
	case "chat_template_ssti":
		return tr("models.security.modal.detail.chat_template_ssti")
	case "malicious_python_code":
		return tr("models.security.modal.detail.malicious_python_code")
	case "unsafe_pickle_weights":
		return tr("models.security.modal.detail.unsafe_pickle_weights")
	case "chat_template_drift":
		return tr("models.security.modal.detail.chat_template_drift")
	case "custom_python_code":
		return tr("models.security.modal.detail.custom_python_code")
	default:
		return cmp.Or(strings.TrimSpace(f.Message), tr("models.security.reason.generic_block"))
	}
}

func modelSecurityBadgeSpec(rep *inferyard.ModelSecurityReport) (label string, st design.StateKind, tooltip string, ok bool) {
	if rep == nil || rep.Verdict == "" || rep.Verdict == modelguard.VerdictPass {
		return "", design.StateNeutral, "", false
	}
	f, hasF := rep.PrimaryFinding()
	tip := tr("models.security.reason.generic_block")
	if hasF {
		tip = securityFindingSummaryText(f)
	}
	if rep.Blocked() {
		return tr("models.security.badge.blocked"), design.StateDanger, tip, true
	}
	switch f.Code {
	case "chat_template_drift":
		return tr("models.security.badge.template_drift"), design.StateWarning, tip, true
	case "custom_python_code":
		return tr("models.security.badge.custom_py"), design.StateWarning, tip, true
	default:
		return tr("models.security.badge.warn"), design.StateWarning, tip, true
	}
}

func securitySnippetLang(f modelguard.Finding) (lang, label string) {
	switch f.Code {
	case "malicious_python_code", "custom_python_code":
		return "python", "Python"
	default:
		return "jinja", "chat_template"
	}
}

func inferSafeFamilyQuery(name string, rep modelguard.Report) string {
	if q := strings.TrimSpace(rep.FamilyHint); q != "" {
		return q
	}
	low := strings.ToLower(name + " " + rep.ModelName + " " + rep.Target)
	switch {
	case strings.Contains(low, "qwen4"):
		return "Qwen4-35B-A3B"
	case strings.Contains(low, "qwen3"):
		return "Qwen3"
	case strings.Contains(low, "gemma"):
		return "Gemma"
	case strings.Contains(low, "llama"):
		return "Llama"
	default:
		return ""
	}
}

func (s *viewState) openModelSecurityModal(st modelSecurityModalState) {
	st.open = true
	st.overrideChecked = false
	if st.familyQuery == "" {
		st.familyQuery = inferSafeFamilyQuery(st.modelName, st.report)
	}
	s.securityModal = st
}

func (s *viewState) openSecurityModalForReport(rep *inferyard.ModelSecurityReport, modelName, targetPath, nodeLabel string) {
	if rep == nil {
		return
	}
	s.openModelSecurityModal(modelSecurityModalState{
		report:    *rep,
		modelName: cmp.Or(strings.TrimSpace(modelName), rep.ModelName, rep.Target),
		modelPath: cmp.Or(strings.TrimSpace(targetPath), rep.Target),
		nodeLabel: strings.TrimSpace(nodeLabel),
	})
}

func (s *viewState) openSecurityModalForModel(isRem bool, node core.NodeSnapshot, m mdlModel, title string, pending *pendingAssetDelete) {
	if m.Security == nil {
		return
	}
	nodeLbl := ""
	if isRem {
		nodeLbl = cmp.Or(strings.TrimSpace(node.Record.DisplayName), strings.TrimSpace(node.Record.NodeID))
	}
	dt := assetDeleteTarget{kind: "model", name: m.Name, path: m.Path, format: m.Format, sizeBytes: m.SizeBytes}
	nid := node.Record.NodeID
	var onDel, onOpen, onOverride func()
	if m.Deletable && pending != nil {
		if isRem {
			onDel = func() {
				s.securityModal.open = false
				s.openRemoteDeleteConfirm(pending, nid, "model", title, m.Path, m.DeletePath, m.SizeBytes)
			}
		} else {
			onDel = func() {
				s.securityModal.open = false
				s.openDeleteConfirm(pending, dt)
			}
		}
	}
	if !isRem && m.Path != "" {
		onOpen = func() { s.revealAsset("model", m.Name) }
	}
	if !isRem && m.Available && m.Security.Blocked() && m.Security.CanOverride && !m.Security.HasAdvisoryBlock() {
		if eng := s.resolveCompatibleEngineForModel(m.Name); eng != "" {
			req := core.StandaloneStartRequest{
				Model:            m.Name,
				Engine:           eng,
				ContextSize:      defaultServiceContextSize(s.recommendedStandaloneContext(m)),
				AllowUnsafeModel: true,
			}
			onOverride = func() { s.launchOrRestartService(req, "") }
		}
	}
	s.openModelSecurityModal(modelSecurityModalState{
		report:           *m.Security,
		modelName:        cmp.Or(title, m.Name),
		modelPath:        m.Path,
		sourceKind:       modelSourceKind(m),
		nodeLabel:        nodeLbl,
		deletable:        m.Deletable,
		isRemote:         isRem,
		onDelete:         onDel,
		onOpenDir:        onOpen,
		onOverrideLaunch: onOverride,
	})
}

func (s *viewState) openSecurityModalFromError(modelName, nodeLabel string, e *core.ApiError) bool {
	rep, ok := extractSecurityReportFromError(e)
	if !ok {
		return false
	}
	s.openModelSecurityModal(modelSecurityModalState{
		report:    rep,
		modelName: cmp.Or(strings.TrimSpace(modelName), rep.ModelName, rep.Target),
		modelPath: rep.Target,
		nodeLabel: strings.TrimSpace(nodeLabel),
	})
	return true
}

func (s *viewState) securityNodeLabelForID(nodeID string) string {
	if nodeID == "" || nodeID == core.LocalNodeID {
		return ""
	}
	for _, snap := range s.nodes.snapshots {
		if snap.Record.NodeID == nodeID {
			return cmp.Or(strings.TrimSpace(snap.Record.DisplayName), strings.TrimSpace(snap.Record.NodeID))
		}
	}
	return strings.TrimSpace(nodeID)
}

func (s *viewState) handleStandaloneSecurityError(req core.StandaloneStartRequest, nodeID string, err *core.ApiError) bool {
	if !isSecurityBlockedApiError(err) {
		return false
	}
	rep, ok := extractSecurityReportFromError(err)
	if !ok {
		rep = modelguard.Report{
			Verdict:     modelguard.VerdictBlock,
			ModelName:   req.Model,
			CanOverride: false,
		}
	}
	isRem := nodeID != "" && nodeID != core.LocalNodeID
	st := modelSecurityModalState{
		report:    rep,
		modelName: cmp.Or(strings.TrimSpace(req.Model), rep.ModelName, rep.Target),
		modelPath: rep.Target,
		nodeLabel: s.securityNodeLabelForID(nodeID),
		isRemote:  isRem,
	}
	if m, found := s.findModelAsset(req.Model); found {
		st.modelPath = cmp.Or(m.Path, st.modelPath)
		st.sourceKind = modelSourceKind(m)
		st.deletable = m.Deletable
		if !isRem && m.Path != "" {
			st.onOpenDir = func() { s.revealAsset("model", m.Name) }
		}
	}
	if rep.Blocked() && rep.CanOverride && !rep.HasAdvisoryBlock() && !req.AllowUnsafeModel {
		retryReq := req
		retryReq.AllowUnsafeModel = true
		if isRem {
			st.onOverrideLaunch = func() { s.launchStandaloneOnPage(s.selected, nodeID, retryReq) }
		} else {
			st.onOverrideLaunch = func() { s.launchOrRestartService(retryReq, "") }
		}
	}
	s.openModelSecurityModal(st)
	return true
}

func (s *viewState) recordStandaloneStartError(orig, nodeID string, req core.StandaloneStartRequest, err *core.ApiError) {
	err = s.annotateStandaloneStartError(req, err)
	s.standalone.setLastErrorForTarget(req.Model, nodeID, req.Engine, err)
	if s.handleStandaloneSecurityError(req, nodeID, err) {
		s.standalone.bannerRepairTarget = standaloneRepairTarget{}
		return
	}
	s.standalone.bannerRepairTarget, s.failure, s.failurePage = standaloneRepairTarget{nodeID, req.Model, req.Engine}, err, orig
}

func (s *viewState) clearStandaloneStartError(nodeID string, req core.StandaloneStartRequest) {
	s.standalone.setLastErrorForTarget(req.Model, nodeID, req.Engine, nil)
	s.standalone.bannerRepairTarget = standaloneRepairTarget{}
}

func (s *viewState) preflightStandaloneStart(orig, nodeID string, req core.StandaloneStartRequest) bool {
	if !req.AllowUnsafeModel {
		if m, ok := s.findModelAsset(req.Model); ok && m.Security != nil && m.Security.Blocked() {
			errPayload := &core.ApiError{
				Code:    modelguard.ErrorCodeBlocked,
				Details: map[string]any{"security_report": m.Security.ToMap()},
			}
			s.handleStandaloneSecurityError(req, nodeID, errPayload)
			s.notify()
			return false
		}
	}
	if req.ForceMemoryOverride {
		return true
	}
	if nodeID == "" {
		s.refreshDrawerMemorySnapshotSync()
		if b, _, _ := s.estimateLocalMemoryBudgetWithFactor(req.Model, req.Engine, req.ContextSize, req.GPULayers, core.ExtraArgsKVFactor(s.serviceParamsEngineFamily(req.Engine), req.ExtraArgs)); b.Known && !b.Enough {
			s.failure, s.failurePage = &core.ApiError{Code: "insufficient_memory", Message: l10n.TRf("core.engine.err.insufficient_memory", "required", svcFmt("%.1f", b.EstimatedGB), "remaining", svcFmt("%.1f", b.RemainingGB))}, orig
			return false
		}
	} else if m, ok := s.findModelAsset(req.Model); ok {
		assess := s.assessDualLayerMemoryFor(m, req.Engine, defaultServiceContextSize(req.ContextSize), req.GPULayers, req.ExtraArgs, core.ServiceIDFor(req.Model, req.Engine))
		if assess.Budget.Known && !assess.Budget.Enough {
			s.failure, s.failurePage = &core.ApiError{Code: "insufficient_memory", Message: l10n.TRf("core.engine.err.insufficient_memory", "required", svcFmt("%.1f", assess.Budget.EstimatedGB), "remaining", svcFmt("%.1f", assess.Budget.RemainingGB))}, orig
			return false
		}
	}
	return true
}

func (s *viewState) checkDownloadIntentSecurity(intent modelDownloadIntent) bool {
	src := cmp.Or(strings.TrimSpace(intent.SourceURL), strings.TrimSpace(intent.RemoteReq.SourceURL))
	name := cmp.Or(strings.TrimSpace(intent.Title), strings.TrimSpace(intent.ModelID), strings.TrimSpace(intent.RemoteReq.Title))
	rep := core.CheckCatalogModelSecurity(src, name)
	if rep == nil && strings.TrimSpace(intent.ModelID) != "" {
		rep = core.CheckCatalogModelSecurity(intent.ModelID, name)
	}
	if rep == nil || !rep.Blocked() {
		return false
	}
	nodeLbl := ""
	if intent.Remote {
		nodeLbl = cmp.Or(strings.TrimSpace(intent.Node.Record.DisplayName), strings.TrimSpace(intent.Node.Record.NodeID))
	}
	s.openSecurityModalForReport(rep, name, src, nodeLbl)
	s.notify()
	return true
}

func (s *viewState) checkLaunchRecipeSecurity(target community.DeepLinkLaunchTarget, installed *core.ModelAsset) bool {
	if installed != nil && installed.Security != nil && installed.Security.Blocked() {
		s.community.pendingLaunchRecipe = nil
		s.openSecurityModalForModel(false, core.NodeSnapshot{}, *installed, cmp.Or(strings.TrimSpace(target.Title), installed.Name), nil)
		s.notify()
		return true
	}
	name := cmp.Or(strings.TrimSpace(target.Title), strings.TrimSpace(target.ArtifactID))
	rep := core.CheckCatalogModelSecurity(target.ArtifactID, name)
	if rep == nil {
		if _, art := findCatalogArtifactByID(target.ArtifactID); art != nil {
			if art.Sources.HF != nil {
				rep = core.CheckCatalogModelSecurity(art.Sources.HF.Repo, name)
			}
			if rep == nil && art.Sources.ModelScope != nil {
				rep = core.CheckCatalogModelSecurity(art.Sources.ModelScope.Repo, name)
			}
		}
	}
	if rep == nil || !rep.Blocked() {
		return false
	}
	s.community.pendingLaunchRecipe = nil
	s.openSecurityModalForReport(rep, name, target.ArtifactID, "")
	s.notify()
	return true
}

func (s *viewState) renderModelSecurityBadge(isRem bool, node core.NodeSnapshot, m mdlModel, title string, pending *pendingAssetDelete) {
	secLbl, secSt, secTip, hasSec := modelSecurityBadgeSpec(m.Security)
	if !hasSec {
		return
	}
	t := design.TokensOf()
	secBtn := ui.ButtonBase().Style(noShrink, sy.Radius(t.Radius.XS)).Label(secLbl + " · " + title).OnClick(s.withNotify(func() {
		s.openSecurityModalForModel(isRem, node, m, title, pending)
	}))
	secBtn.Children(func() {
		smBadge(secLbl, secSt, badgeSoft)
	})
	design.Tooltip(secBtn, secTip)
}

func (s *viewState) renderModelSecurityBlockedReason(m mdlModel) bool {
	if m.Security == nil || !m.Security.Blocked() {
		return false
	}
	_, _, tip, ok := modelSecurityBadgeSpec(m.Security)
	if !ok || tip == "" {
		return false
	}
	t := design.TokensOf()
	sc := design.StateScale(mdlSD)
	ui.Row().Style(growMin0, sy.Align(sy.Center), sy.Gap(t.Space.Rel.Atomic)).Children(func() {
		mdlIcon(remixicon.CircleAlert, 13, semanticAccentColor(sc)).Role(ui.RoleNone)
		reasonEl := mdlTxt(tip, t.Type.Caption, 500, sc.Fg, mdlFill0, mdlOneLn).TruncateMiddle()
		design.TooltipIfTruncated(reasonEl, tip, tip, t.Type.Caption, true)
	})
	return true
}

func (s *viewState) renderModelSecurityBlockedActions(isRem bool, node core.NodeSnapshot, m mdlModel, title string, mOpt moreMenuOptions, quietAttrs []sy.Attr, pending *pendingAssetDelete) bool {
	if m.Security == nil || !m.Security.Blocked() {
		return false
	}
	t := design.TokensOf()
	sc := design.StateScale(mdlSD)
	tipRow(t.Space.Rel.Atomic, func() { moreMenuButton(mOpt) }, quietAttrs...)
	btnLbl := tr("models.security.modal.action.inspect")
	btn := sizedIconLabelButton(mdlBO, mdlMD, buttonIconLeading, remixicon.CircleAlert, btnLbl).
		Style(mdlSelfC, sy.TextColor(sc.Fg)).
		Label(btnLbl + " · " + title).
		OnClick(s.withNotify(func() { s.openSecurityModalForModel(isRem, node, m, title, pending) }))
	if _, _, tip, ok := modelSecurityBadgeSpec(m.Security); ok && tip != "" {
		design.Tooltip(btn, tip)
	}
	return true
}

func renderDownloadTaskStatusBadge(tk core.DownloadTask, bState string, sMinW float32) {
	if isSecurityBlockedApiError(tk.Error) {
		smBadge(tr("models.security.download.blocked_badge"), mdlSD, badgeSoft)
		return
	}
	smBadge(stateLabel(bState), downloadStateKind(bState), badgeSoft).Style(sy.MinWidth(sMinW))
}

func renderDownloadTaskMetaRow(tk core.DownloadTask, meta string) {
	if isSecurityBlockedApiError(tk.Error) && tk.DownloadedBytes == 0 && tk.TotalBytes == nil {
		return
	}
	t := design.TokensOf()
	mS := sy.Of(mdlTnum, mdlOneLine)
	hRow(0, mdlDo(mdlFn(meta != "", func() { mdlIfTip(mdlTxt(meta, t.Type.ShellLabel, 400, t.Color.FgSecondary, mS), meta, t.Type.ShellLabel) }))).Style(mdlMin0, sy.MinHeight(shellLabelLineHeight()))
}

func (s *viewState) renderDownloadSecurityBlockedError(tk core.DownloadTask, name string) bool {
	if !isSecurityBlockedApiError(tk.Error) {
		return false
	}
	t := design.TokensOf()
	sc := design.StateScale(mdlSD)
	rep, hasRep := extractSecurityReportFromError(tk.Error)
	summary := tr("models.security.download.blocked_hint")
	if hasRep {
		if f, ok := rep.PrimaryFinding(); ok {
			summary = securityFindingSummaryText(f)
		}
	}
	renderDownloadErrorSurface("dl-sec-err-"+tk.TaskId,
		func() {
			mdlTxt(tr("models.security.download.blocked_title"), t.Type.Caption, 600, sc.Fg)
			mdlTxt(summary, t.Type.Caption, 400, t.Color.FgSecondary)
		},
		func() {
			if hasRep {
				sizedIconLabelButton(mdlBO, mdlSM, buttonIconLeading, remixicon.CircleAlert, tr("models.security.modal.action.inspect")).
					OnClick(s.withNotify(func() { s.openSecurityModalFromError(name, "", tk.Error) }))
			}
		},
		nil,
	)
	return true
}
