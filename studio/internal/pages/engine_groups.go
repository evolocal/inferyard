package pages

import (
	"cmp"
	"slices"
	"sort"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

type engineFamilyGroup struct {
	FamilyID         string
	Title            string
	Primary          core.EngineAsset
	Engines          []core.EngineAsset
	Variants         []string
	UpdateCount      int
	HasPrimaryUpdate bool
	UnavailableCount int
	CleanableCount   int
	CatalogFamilyID  string
	DefaultNames     map[string]bool
	DuplicateVer     map[string]bool
}

type pendingEngineCleanup struct {
	seq        uint64
	open       bool
	inspecting bool
	familyID   string
	familyName string
	plan       core.OldEngineCleanupPlan
}

func hasActionableEngineUpdate(updateMap map[string]core.EngineUpdateInfo, name string) bool {
	upd, ok := updateMap[name]
	return ok && upd.HasUpdate && !upd.LatestInstalled && (upd.IsComponentRepairOnly() || strings.TrimSpace(upd.LatestVersion) != "")
}

func engineUpdateDedupKey(eng core.EngineAsset, upd core.EngineUpdateInfo) string {
	if upd.Action == core.EngineUpdateActionVenv {
		return "venv:" + eng.Name
	}
	track := cmp.Or(strings.TrimSpace(eng.TrackKey), core.EngineDefaultTrackKey(eng))
	return track + ":" + strings.TrimSpace(upd.LatestVersion)
}

func (s *viewState) buildEngineFamilyGroup(
	famID string, list []core.EngineAsset, st enginesTabState, updateMap map[string]core.EngineUpdateInfo, stateByName map[string]string,
) engineFamilyGroup {
	defaultNames := computeEffectiveGroupDefaults(list)
	primary := pickGroupPrimaryEngine(famID, list, defaultNames)
	var variants []string
	verCounts, updTargets := map[string]int{}, map[string]struct{}{}
	unavailCount := 0
	for _, eng := range list {
		if v := core.EngineVariantLabel(eng); v != "" && !slices.Contains(variants, v) {
			variants = append(variants, v)
		}
		verCounts[core.EngineDisplayVersion(eng)]++
		if hasActionableEngineUpdate(updateMap, eng.Name) {
			updTargets[engineUpdateDedupKey(eng, updateMap[eng.Name])] = struct{}{}
		}
		if !st.isRemote && stateByName[eng.Name] == core.EngineCheckIneligible {
			unavailCount++
		}
	}
	sort.Strings(variants)
	dupVer := map[string]bool{}
	for ver, count := range verCounts {
		if count > 1 {
			dupVer[ver] = true
		}
	}
	cleanableCount := 0
	if !st.isRemote && len(list) > 1 {
		cleanableCount = len(core.CleanupCandidateEngines(famID, list, stateByName))
	}
	return engineFamilyGroup{
		FamilyID: famID, Title: engineFamilyTitle(famID, list[0].Name), Primary: primary, Engines: list,
		Variants: variants, UpdateCount: len(updTargets), HasPrimaryUpdate: hasActionableEngineUpdate(updateMap, primary.Name),
		UnavailableCount: unavailCount, CleanableCount: cleanableCount,
		CatalogFamilyID: s.installableCatalogFamilyID(famID, st.isRemote, st.node),
		DefaultNames:    defaultNames, DuplicateVer: dupVer,
	}
}

func (s *viewState) groupInstalledEngines(st enginesTabState) []engineFamilyGroup {
	ordered := orderedEngineRows(st.reg.Engines)
	byFamily := map[string][]core.EngineAsset{}
	for _, eng := range ordered {
		famID := core.EngineFamilyKey(eng.Family, eng.Name)
		byFamily[famID] = append(byFamily[famID], eng)
	}
	updateMap := s.activeEngineUpdateMap()
	stateByName := map[string]string{}
	if !st.isRemote {
		for _, eng := range ordered {
			stateByName[eng.Name] = s.eligibility(eng.Name).State
		}
	}
	groups := make([]engineFamilyGroup, 0, len(byFamily))
	for famID, list := range byFamily {
		groups = append(groups, s.buildEngineFamilyGroup(famID, list, st, updateMap, stateByName))
	}
	sort.SliceStable(groups, func(i, j int) bool {
		li, lj := strings.ToLower(groups[i].Title), strings.ToLower(groups[j].Title)
		if li != lj {
			return li < lj
		}
		return groups[i].FamilyID < groups[j].FamilyID
	})
	return groups
}

func computeEffectiveGroupDefaults(list []core.EngineAsset) map[string]bool {
	defaults := map[string]bool{}
	trackCovered := map[string]bool{}
	for _, eng := range list {
		track := cmp.Or(strings.TrimSpace(eng.TrackKey), core.EngineDefaultTrackKey(eng))
		if eng.IsDefault {
			defaults[eng.Name] = true
			trackCovered[track] = true
		}
	}
	for _, eng := range list {
		track := cmp.Or(strings.TrimSpace(eng.TrackKey), core.EngineDefaultTrackKey(eng))
		if !trackCovered[track] {
			defaults[eng.Name] = true
			trackCovered[track] = true
		}
	}
	return defaults
}

func pickGroupPrimaryEngine(famID string, list []core.EngineAsset, defaultNames map[string]bool) core.EngineAsset {
	for _, eng := range list {
		track := cmp.Or(strings.TrimSpace(eng.TrackKey), core.EngineDefaultTrackKey(eng))
		if track == famID && defaultNames[eng.Name] {
			return eng
		}
	}
	for _, eng := range list {
		if defaultNames[eng.Name] {
			return eng
		}
	}
	return list[0]
}

func (s *viewState) installableCatalogFamilyID(famID string, isRemote bool, node core.NodeSnapshot) string {
	fam, ok := s.engineCatalogRegistry().FamilyByID(famID)
	if !ok || fam.ExternalApp {
		return ""
	}
	platform := s.downloadsHostPlatform()
	if isRemote {
		platform = nodeTargetPlatform(node)
	}
	if len(fam.ReleasesForPlatform(platform, false)) == 0 {
		return ""
	}
	return fam.ID
}

func (s *viewState) openEngineInstallDrawer(famID string, isRemote bool) {
	if famID == "" {
		return
	}
	if isRemote {
		s.nodes.remoteEngineUpgradeExplicit = true
		s.nodes.remoteEngineUpgradePath = ""
		s.nodes.remoteEngineDetails = famID
		return
	}
	st := s.ensureDownloadsUI()
	st.engineDrawerFamilyID = famID
	st.engineDrawerOpen = true
}

func (s *viewState) setDefaultEngineAction(eng core.EngineAsset) {
	if s.busy || eng.Name == "" {
		return
	}
	setFn := s.setDefaultEngineFn
	if setFn == nil {
		if s.service == nil {
			return
		}
		setFn = s.service.SetDefaultEngine
	}
	targetTrack := cmp.Or(strings.TrimSpace(eng.TrackKey), core.EngineDefaultTrackKey(eng))
	s.work(func() (string, *core.ApiError) {
		if _, err := setFn(eng.Name); err != nil {
			return "", err
		}
		s.updateView(func() {
			if cur, ok := s.findEngineAsset(s.engine); ok {
				if cmp.Or(strings.TrimSpace(cur.TrackKey), core.EngineDefaultTrackKey(cur)) == targetTrack {
					s.engine = eng.Name
				}
			}
		})
		return l10n.TRf("models.engine.toast.default_updated", "name", eng.Name), nil
	})
}

func (s *viewState) openEngineCleanupConfirm(pending *pendingEngineCleanup, familyID, familyName string) {
	pending.seq++
	seq := pending.seq
	if s.service == nil {
		return
	}
	finish := func(plan core.OldEngineCleanupPlan, err *core.ApiError) {
		if err != nil {
			*pending = pendingEngineCleanup{seq: seq}
			s.submissionFailed(err)
			return
		}
		if len(plan.Items) == 0 {
			*pending = pendingEngineCleanup{seq: seq}
			s.enqueueStatusToast(l10n.TR("models.engine.cleanup.empty"))
			return
		}
		*pending = pendingEngineCleanup{
			seq: seq, open: true, familyID: familyID, familyName: familyName, plan: plan,
		}
	}
	if s.win == nil && s.updateWindow == nil {
		plan, err := s.service.InspectOldEngineCleanup(familyID)
		finish(plan, err)
		return
	}
	*pending = pendingEngineCleanup{seq: seq, inspecting: true, familyID: familyID, familyName: familyName}
	originPage, svc := s.selected, s.service
	go func() {
		plan, err := svc.InspectOldEngineCleanup(familyID)
		s.runOnUI(func() {
			if pending.seq != seq || !pending.inspecting {
				return
			}
			pending.inspecting = false
			if err != nil {
				*pending = pendingEngineCleanup{seq: seq}
				s.submissionFailedOnPage(originPage, err)
				return
			}
			finish(plan, nil)
		})
	}()
}

func engineCleanupConfirmMessage(p pendingEngineCleanup) string {
	var sizeClause string
	if p.plan.HasSizedItems {
		sizeClause = l10n.TRf("models.delete.clause.size", "size", compactAssetBytes(p.plan.TotalBytes))
	}
	lines := make([]string, 0, len(p.plan.Items))
	for _, it := range p.plan.Items {
		line := "• " + it.Name
		if it.ReclaimableBytes != nil {
			line += " (" + compactAssetBytes(*it.ReclaimableBytes) + ")"
		}
		lines = append(lines, line)
	}
	return l10n.TRf("models.engine.cleanup.message",
		"family", p.familyName,
		"count", len(p.plan.Items),
		"sizeClause", sizeClause,
		"items", strings.Join(lines, "\n"),
	)
}

func (s *viewState) engineCleanupDialog(pending *pendingEngineCleanup) {
	if !pending.open && !pending.inspecting {
		*pending = pendingEngineCleanup{seq: pending.seq}
	}
	title := tr("models.engine.cleanup.dialog_title")
	confirmAlertDialog(&pending.open, title, title, engineCleanupConfirmMessage(*pending), tr("models.engine.cleanup.confirm_button"), "", true,
		func() {
			items, seq := pending.plan.Items, pending.seq
			*pending = pendingEngineCleanup{seq: seq}
			s.notify()
			if s.service == nil || len(items) == 0 {
				return
			}
			s.work(func() (string, *core.ApiError) {
				deleted, err := s.service.CleanupOldEngines(items)
				if err != nil {
					return "", err
				}
				return l10n.TRf("models.engine.cleanup.toast_done", "count", deleted), nil
			})
		},
		func() {
			*pending = pendingEngineCleanup{seq: pending.seq}
			s.notify()
		},
	)
}

func (s *viewState) engineMetaSubtitleParts(eng core.EngineAsset, isRemote, isDefault, showDisambiguator bool, extraMeta ...string) []string {
	var parts []string
	if disp := core.EngineDisplayVersion(eng); disp != "" {
		parts = append(parts, disp)
	}
	if variant := core.EngineVariantLabel(eng); variant != "" {
		parts = append(parts, variant)
	}
	if backend := strings.TrimSpace(core.ComputeBackendLabel(s.engineComputeBackend(eng))); backend != "" {
		parts = append(parts, backend)
	}
	if isDefault {
		parts = append(parts, l10n.TR("models.engine.badge.default"))
	}
	parts = append(parts, l10n.TR(pick(eng.Managed, "models.engine.badge.managed", "common.badge.linked")))
	if isRemote {
		if p := strings.TrimSpace(eng.Path); p != "" {
			parts = append(parts, p)
		}
		for _, meta := range extraMeta {
			if trimmed := strings.TrimSpace(meta); trimmed != "" {
				parts = append(parts, trimmed)
			}
		}
		return parts
	}
	if clean := s.engineCleanSubtitle(eng, showDisambiguator, extraMeta...); clean != "" {
		parts = append(parts, clean)
	}
	return parts
}

func (s *viewState) engineCleanSubtitle(eng core.EngineAsset, showDisambiguator bool, extraMeta ...string) string {
	var parts []string
	if src := strings.TrimSpace(eng.Source); src != "" {
		parts = append(parts, src)
	}
	if showDisambiguator {
		if slug := core.EngineDisambiguatorLabel(eng); slug != "" {
			parts = append(parts, slug)
		}
	}
	for _, meta := range extraMeta {
		if trimmed := strings.TrimSpace(meta); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	if detail := s.engineEligibilityDetail(eng); detail != "" {
		parts = append(parts, detail)
	}
	if len(parts) == 0 && eng.Family != "" {
		parts = append(parts, eng.Family)
	}
	return joinParts(parts)
}

func (s *viewState) engineEligibilityDetail(eng core.EngineAsset) string {
	el := s.eligibility(eng.Name)
	switch el.State {
	case core.EngineCheckEligible:
		return ""
	case core.EngineCheckChecking:
		return l10n.TR("engine.detail.checking")
	case core.EngineCheckIneligible:
		if el.Release != "" {
			return l10n.TRf("engine.detail.ineligible_release", "reason", human(el.Reason), "release", el.Release)
		}
		return l10n.TRf("common.unavailable_reason", "reason", human(el.Reason))
	default:
		if !s.checks.Supported {
			return l10n.TR("engine.detail.unverified_cli_old")
		}
		var parts []string
		if el.Reason != "" {
			parts = append(parts, l10n.TRf("engine.detail.unverified_reason", "reason", human(el.Reason)))
		} else {
			parts = append(parts, l10n.TR("engine.badge.unknown"))
		}
		if el.Detail != "" {
			parts = append(parts, el.Detail)
		}
		return joinParts(parts)
	}
}
