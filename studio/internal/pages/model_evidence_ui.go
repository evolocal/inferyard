package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) modelEvidenceFor(modelName string) (core.ModelEvidenceSummary, bool) {
	if len(s.modelEvidence) == 0 {
		return core.ModelEvidenceSummary{}, false
	}
	key := core.NormalizeModelEvidenceKey(modelName)
	if key == "" {
		return core.ModelEvidenceSummary{}, false
	}
	summary, ok := s.modelEvidence[key]
	return summary, ok && summary.Best != nil
}

func (s *viewState) ensureModelEvidenceLoaded() {
	if s.modelEvidence != nil || s.service == nil || s.modelEvidenceLoading {
		return
	}
	if s.win == nil && s.updateWindow == nil {
		ev := s.service.ModelBenchmarkEvidence()
		if ev == nil {
			ev = map[string]core.ModelEvidenceSummary{}
		}
		s.modelEvidence = ev
		return
	}
	if s.ctx != nil && s.ctx.Err() != nil {
		return
	}
	svc := s.service
	s.modelEvidenceLoading = true
	go func() {
		ev := svc.ModelBenchmarkEvidence()
		if ev == nil {
			ev = map[string]core.ModelEvidenceSummary{}
		}
		s.updateViewIfActive(func() {
			s.modelEvidenceLoading = false
			if s.modelEvidence == nil {
				s.modelEvidence = ev
			}
		})
	}()
}

func matchModelEvidenceSpeed(summary core.ModelEvidenceSummary, wantEngine string) (*core.EngineSpeedRecord, bool) {
	if wantEngine != "" {
		for _, rec := range summary.ByEngine {
			if core.NormalizeEvidenceEngineKey(rec.Engine) == wantEngine {
				cp := rec
				return &cp, true
			}
		}
		return nil, false
	}
	if summary.Best != nil {
		cp := *summary.Best
		return &cp, true
	}
	return nil, false
}

func (s *viewState) bestSpeedForService(svc core.EngineState) (*core.EngineSpeedRecord, bool) {
	candidates := appendNonEmpty(nil, strings.TrimSpace(svc.ModelName), strings.TrimSpace(svc.Model))
	if len(candidates) == 0 {
		return nil, false
	}
	engine := cmp.Or(strings.TrimSpace(svc.Family), strings.TrimSpace(svc.EngineName), strings.TrimSpace(svc.Adapter))
	wantEngine := core.NormalizeEvidenceEngineKey(engine)
	if s.modelEvidence == nil && s.service != nil {
		s.ensureModelEvidenceLoaded()
	}
	for _, model := range candidates {
		summary, ok := s.modelEvidenceFor(model)
		if !ok {
			continue
		}
		return matchModelEvidenceSpeed(summary, wantEngine)
	}
	return nil, false
}

func serviceMemoryDisplay(state core.EngineState) string {
	gb, measured, known := core.ServiceMemoryUsage(state)
	if !known {
		return "—"
	}
	return trf(pick(measured, "services.card.metric.memory_measured", "services.card.metric.memory_estimated"), "gb", fmt.Sprintf("%.1f", gb))
}

func exclusivityBadge(status string) {
	switch strings.TrimSpace(status) {
	case core.ExclusivityExclusive:
		inlineBadge(tr("reports.exclusivity.exclusive"), design.StateSuccess, badgeOptions{Size: design.SizeSM})
	case core.ExclusivityExternal:
		inlineBadge(tr("reports.exclusivity.external"), design.StateWarning, badgeOptions{Size: design.SizeSM})
	}
}

func fetchRemoteReportExclusivity(svc *core.Service, nodeID, reportID string) string {
	if svc == nil {
		return core.ExclusivityUnknown
	}
	if meta, err := svc.RemoteReportMetadata(nodeID, reportID); err == nil {
		if excl := strings.TrimSpace(meta.Exclusivity); excl != "" {
			return excl
		}
	}
	return core.ExclusivityUnknown
}

func (s *viewState) remoteReportExclusivity(ref, nodeID, reportID string) string {
	for _, rep := range s.reportSummaries() {
		if rep.ReportRef == ref && strings.TrimSpace(rep.Exclusivity) != "" {
			return rep.Exclusivity
		}
	}
	if cached, ok := s.nodes.remoteReportExclusivities[ref]; ok {
		return cached
	}
	if s.service == nil {
		return core.ExclusivityUnknown
	}
	if s.win == nil && s.updateWindow == nil {
		status := fetchRemoteReportExclusivity(s.service, nodeID, reportID)
		setMap(&s.nodes.remoteReportExclusivities, ref, status)
		return status
	}
	if !s.nodes.remoteReportExclLoading[ref] && (s.ctx == nil || s.ctx.Err() == nil) {
		svc := s.service
		setMap(&s.nodes.remoteReportExclLoading, ref, true)
		go func() {
			status := fetchRemoteReportExclusivity(svc, nodeID, reportID)
			s.updateViewIfActive(func() {
				delete(s.nodes.remoteReportExclLoading, ref)
				setMap(&s.nodes.remoteReportExclusivities, ref, status)
			})
		}()
	}
	return core.ExclusivityUnknown
}

func (s *viewState) reportExclusivity(ref string) string {
	ref = strings.TrimSpace(ref)
	if nodeID, reportID, remote := remoteReportReferenceParts(ref); remote {
		return s.remoteReportExclusivity(ref, nodeID, reportID)
	}
	if ref == "" {
		return core.ExclusivityUnknown
	}
	keys := []string{ref}
	if base := filepath.Base(ref); base != "" && base != "." && base != "/" {
		keys = append(keys, base)
	}
	for _, k := range keys {
		if status := strings.TrimSpace(s.reportExclusivities[k]); status != "" {
			return status
		}
	}
	return core.ExclusivityUnknown
}

func displayEngineUpdateVersion(eng core.EngineAsset, rawLatest string) string {
	trimmed := strings.TrimSpace(rawLatest)
	if trimmed == "" {
		return ""
	}
	return cmp.Or(core.EngineDisplayVersion(core.EngineAsset{
		Name: eng.Name, Family: eng.Family, Distribution: eng.Distribution, Backend: eng.Backend, Version: trimmed,
	}), trimmed)
}

func (s *viewState) renderEngineUpdateBadge(eng core.EngineAsset) {
	upd, ok := s.activeEngineUpdateMap()[eng.Name]
	rawLatest := strings.TrimSpace(upd.LatestVersion)
	repairOnly := upd.IsComponentRepairOnly()
	if !ok || !upd.HasUpdate || upd.LatestInstalled || (!repairOnly && rawLatest == "") {
		return
	}
	t := design.TokensOf()
	dispLatest := displayEngineUpdateVersion(eng, rawLatest)
	availLabel := trf("models.engine.update_available", "version", dispLatest)
	sampleAvail := trf("models.engine.update_available", "version", "v0.0.00")
	updatingLabel := tr("models.engine.action.updating")
	badgeKind := design.StateInfo
	tooltipText := pick(dispLatest != rawLatest, rawLatest, "")
	if repairOnly {
		availLabel = tr("models.engine.repair_needed")
		updatingLabel = tr("models.engine.action.repairing")
		badgeKind = design.StateWarning
		tooltipText = strings.Join(upd.MissingComponents, ", ")
	}
	minW := dotBadgeMinWidth(currentTheme().Rem(.86), 2*t.Space.Rel.Tight+2, availLabel, sampleAvail, updatingLabel)
	ui.Box().Key("eng-update-badge-"+eng.Name).Style(style.NoShrink(true), style.AlignSelf(style.Center), collapseTransition()).Children(func() {
		if s.activeEngineUpdateTaskActive(eng, upd) {
			inlineBadge(updatingLabel, design.StateActive, badgeOptions{Size: design.SizeSM, Live: true}).Style(style.MinWidth(minW))
			return
		}
		badge := inlineBadge(availLabel, badgeKind, badgeOptions{Size: design.SizeSM}).Style(style.MinWidth(minW))
		if tooltipText != "" {
			design.TooltipVisual(badge, tooltipText)
		}
	})
}

func (s *viewState) renderEngineUpdateAction(eng core.EngineAsset) {
	upd, ok := s.activeEngineUpdateMap()[eng.Name]
	repairOnly := upd.IsComponentRepairOnly()
	if !ok || !upd.HasUpdate || upd.LatestInstalled || (!repairOnly && strings.TrimSpace(upd.LatestVersion) == "") {
		return
	}
	updateLabel := trf("models.engine.action.update_label", "name", eng.Name)
	targetLabel := updateLabel
	if repairOnly {
		updateLabel = trf("models.engine.action.repair_label", "name", eng.Name, "components", strings.Join(upd.MissingComponents, ", "))
		targetLabel = updateLabel
	} else if target := strings.TrimSpace(upd.LatestVersion); target != "" {
		targetLabel = trf("models.engine.action.update_to_label", "name", eng.Name, "version", target)
	}
	if s.activeEngineUpdateTaskActive(eng, upd) {
		inProgressLabel := tr(pick(repairOnly, "models.engine.action.repairing", "models.engine.action.updating"))
		ui.Box().Label(inProgressLabel).Style(style.NoShrink(true), style.AlignSelf(style.Center)).Children(func() {
			outlineIconButton(remixicon.CircleArrowUp, inProgressLabel).
				Label(updateLabel).Description(targetLabel).Disabled(true)
		})
		return
	}
	if upd.CanOneClickUpdate() {
		oneClickLabel := tr(pick(repairOnly, "models.engine.action.repair_components", "models.engine.action.one_click_update"))
		ui.Box().Label(oneClickLabel).Style(style.NoShrink(true), style.AlignSelf(style.Center)).Children(func() {
			primaryIconButton(remixicon.CircleArrowUp, oneClickLabel).
				Label(updateLabel).Description(targetLabel).Disabled(s.busy || !s.activeNodeOnline()).
				OnClick(func() {
					s.updateActiveEngine(eng, upd)
					s.notify()
				})
		})
		return
	}
	isHintCmd := strings.TrimSpace(upd.HintCommand) != ""
	updateIcon := pick(isHintCmd, remixicon.Copy, remixicon.CircleArrowUp)
	tooltipText := tr(pick(isHintCmd, "models.engine.action.copy_update_cmd", "models.engine.action.update"))
	ui.Box().Label(tooltipText).Style(style.NoShrink(true), style.AlignSelf(style.Center)).Children(func() {
		outlineIconButton(updateIcon, tooltipText).
			Label(updateLabel).Description(targetLabel).Disabled(s.busy || !s.activeNodeOnline()).OnClick(func() {
			if isHintCmd {
				s.copyDownloadText(tr("downloads.copy_subject.install_cmd"), upd.HintCommand)
				s.notify()
				return
			}
			if upd.Source == "remote" && strings.TrimSpace(upd.ReleaseID) == "" && strings.TrimSpace(upd.ReleaseURL) != "" {
				s.openDownloadURL(eng.Name, upd.ReleaseURL)
				s.notify()
				return
			}
			if s.remoteView() {
				st := s.remoteEngineUI()
				if strings.TrimSpace(upd.ReleaseID) != "" {
					st.selectedRelease[upd.Family] = upd.ReleaseID
				}
				delete(st.selectedBuild, upd.Family)
				s.nodes.remoteEngineUpgradeExplicit = true
				s.nodes.remoteEngineUpgradePath = pick(eng.Deletable, eng.Path, "")
				s.nodes.remoteEngineDetails = upd.Family
				s.notify()
				return
			}
			s.triggerEngineUpdate(eng, upd)
			s.notify()
		})
	})
}

func pickUpdateCatalogRelease(upd core.EngineUpdateInfo, preferred, all []core.EngineRelease) (core.EngineRelease, bool) {
	wantID := strings.TrimSpace(upd.ReleaseID)
	wantVer := cmp.Or(strings.TrimSpace(upd.ReleaseVersion), strings.TrimSpace(upd.LatestVersion))
	for _, list := range [][]core.EngineRelease{preferred, all} {
		if wantID != "" {
			for _, rel := range list {
				if rel.ID == wantID {
					return rel, true
				}
			}
		}
		if wantVer != "" {
			for _, rel := range list {
				if strings.EqualFold(strings.TrimSpace(rel.Version), wantVer) {
					return rel, true
				}
			}
		}
	}
	return core.EngineRelease{}, false
}

func (s *viewState) triggerEngineUpdate(eng core.EngineAsset, upd core.EngineUpdateInfo) {
	familyID := strings.TrimSpace(eng.Family)
	if familyID == "" {
		lower := strings.ToLower(eng.Name)
		for _, pair := range [][2]string{{"polystrata", "polystrata"}, {"llama", "llama-cpp"}, {"omlx", "omlx"}, {"mlx", "mlx-lm"}, {"vllm", "vllm"}} {
			if strings.Contains(lower, pair[0]) {
				familyID = pair[1]
				break
			}
		}
	}
	fam, ok := s.engineCatalogRegistry().FamilyByID(familyID)
	if !ok {
		s.openLocalEngineWizard(familyID)
		return
	}
	st, hostPlatform := s.ensureDownloadsUI(), s.downloadsHostPlatform()
	hostReleases := fam.ReleasesForPlatform(hostPlatform, false)
	if len(hostReleases) == 0 {
		hostReleases = fam.Releases
	}
	if len(hostReleases) == 0 {
		s.openLocalEngineWizard(familyID)
		return
	}
	rel, matched := pickUpdateCatalogRelease(upd, hostReleases, fam.Releases)
	if !matched {
		rel = resolveEngineRelease(st.selectedRelease[fam.ID], hostReleases)
	}
	if rel.Channel != core.ReleaseStable && rel.Channel != core.ReleaseLatest {
		st.drawerStableOnly = false
	}
	st.selectedRelease[fam.ID], st.selectedBuild[fam.ID] = rel.ID, ""
	build := pickEngineBuildForPlatform(st, fam.ID, rel, hostPlatform)
	st.openEngineDrawer(fam.ID, rel.ID, build.Platform, build.ID)
}
