package pages

import (
	"cmp"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

// --- Overview Local Model Priority Card (P1) ---

type overviewLocalModelCandidate struct {
	model           core.ModelAsset
	sourceKind      string // "recent_download", "recent_used", "installed"
	preferredEngine string
}

func (s *viewState) overviewPreferredLocalModel() (overviewLocalModelCandidate, bool) {
	reg := s.activeRegistry()
	avail := keepWhere(reg.Models, func(m core.ModelAsset) bool { return m.Available })
	if len(avail) == 0 {
		return overviewLocalModelCandidate{}, false
	}

	dlModel, dlAt, hasDL := s.latestCompletedModelForActiveNode()

	var usedModel core.ModelAsset
	var usedAt time.Time
	var usedEng string
	hasUsed := false
	for i, p := range s.activeRecentServices() {
		m, ok := findOne(avail, func(x core.ModelAsset) bool { return x.Name == p.Model })
		if !ok {
			continue
		}
		ts := parseStudioTimestamp(p.LastStartedAt)
		if !hasUsed || ts.After(usedAt) || (ts.Equal(usedAt) && i == 0 && usedAt.IsZero()) {
			usedModel, usedAt, usedEng, hasUsed = m, ts, p.Engine, true
		}
	}
	if !hasUsed && strings.TrimSpace(s.standalone.lastModel) != "" {
		if m, ok := findOne(avail, func(x core.ModelAsset) bool { return x.Name == s.standalone.lastModel }); ok {
			usedModel, hasUsed = m, true
		}
	}

	switch {
	case hasDL && hasUsed:
		if usedAt.After(dlAt) {
			return overviewLocalModelCandidate{model: usedModel, sourceKind: "recent_used", preferredEngine: usedEng}, true
		}
		return overviewLocalModelCandidate{model: dlModel, sourceKind: "recent_download"}, true
	case hasDL:
		return overviewLocalModelCandidate{model: dlModel, sourceKind: "recent_download"}, true
	case hasUsed:
		return overviewLocalModelCandidate{model: usedModel, sourceKind: "recent_used", preferredEngine: usedEng}, true
	}

	inv := s.modelEngineInventory(reg.Engines)
	if readyM, ok := findOne(avail, func(m core.ModelAsset) bool { return len(s.modelEngineChoices(m, inv).ready) > 0 }); ok {
		return overviewLocalModelCandidate{model: readyM, sourceKind: "installed"}, true
	}
	return overviewLocalModelCandidate{model: avail[0], sourceKind: "installed"}, true
}

func (s *viewState) renderOverviewLocalModelCard(isRemote bool, _ core.NodeSnapshot) {
	active, preparing := s.effectiveManagedServices(), s.pendingStandalonePreparations()
	if len(active) > 0 || len(preparing) > 0 {
		return
	}
	cand, ok := s.overviewPreferredLocalModel()
	if !ok {
		return
	}
	t, reg, nodeID := design.TokensOf(), s.activeRegistry(), s.activeNodeID()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	m := cand.model
	inv := s.modelEngineInventory(reg.Engines)
	ch := s.modelEngineChoices(m, inv)
	title := cmp.Or(strings.TrimSpace(m.Name), modelLabel(m))
	sizeVal := ""
	if m.SizeBytes != nil && *m.SizeBytes > 0 {
		sizeVal = pick(isRemote, formatDownloadBytes(*m.SizeBytes), compactAssetBytes(*m.SizeBytes))
	}
	quant := inferModelQuantBadge(title)
	specs := nonEmptyStrings(core.ModelFormatLabel(m.Format), quant, sizeVal)
	sourceBadgeKey := map[string]string{
		"recent_download": "overview.local_ready.badge.recent_download",
		"recent_used":     "overview.local_ready.badge.recent_used",
		"installed":       "overview.local_ready.badge.installed",
	}[cand.sourceKind]

	var chosenEng core.EngineAsset
	hasReady := len(ch.ready) > 0
	if hasReady {
		if cand.preferredEngine != "" {
			if matched, found := findOne(ch.ready, func(e core.EngineAsset) bool { return e.Name == cand.preferredEngine }); found {
				chosenEng = matched
			}
		}
		if chosenEng.Name == "" {
			chosenEng, _ = s.cardEngine(m, ch)
		}
	} else if len(ch.install) > 0 {
		chosenEng = ch.install[0]
	}

	vStack(g.Tight, func() {
		rowOf(g.Tight, func() {
			hCenter(g.Tight, func() {
				heading(tr("overview.local_ready.heading"), 3)
				smBadge(tr(sourceBadgeKey), pick(cand.sourceKind == "recent_download", design.StateSuccess, design.StateInfo), badgeSoft)
			}).Style(style.MinWidth(0))
			trailingIconButton(design.ButtonGhost, tr("downloads.action.view_installed"), remixicon.ArrowRight).Style(noShrink).OnClick(s.withNotify(func() { s.openInstalledModel(m) }))
		}, fillMin0, style.Wrap(true), style.Justify(style.SpaceBetween))

		card := design.ApplyMaterial(ui.Column().Key("overview-local-model-card-"+nodeID).Style(wFill, style.Gap(g.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard)
		card.Children(func() {
			rowOf(g.Group, func() {
				modelIconBox(title+" "+s.modelIconHint(m.Name), installedModelIconSize, t.Radius.Control)
				vStack(g.Atomic, func() {
					hWrap(g.Tight, func() {
						truncTextMiddle(title, ty.CardTitle, 700, c.FgPrimary, false).Style(style.Shrink(1))
					})
					if len(specs) > 0 {
						hWrap(g.Tight, func() {
							for _, sp := range specs {
								captionNum(sp).Style(singleMin0)
							}
						})
					}
					if chosenEng.Name != "" {
						engLbl := modelEngineLabel(chosenEng)
						hCenter(g.Atomic, func() {
							renderBrandEngineIcon(chosenEng.Family, 14, pick(hasReady, c.FgSecondary, c.FgTertiary))
							secondaryCaption(trf(pick(hasReady, "overview.local_ready.engine_ready", "overview.local_ready.engine_missing"), "engine", engLbl)).Style(singleMin0).TruncateMiddle()
						}).Style(style.MinWidth(0))
					} else if ch.checking {
						inlineBadge(tr("engine.badge.checking"), design.StateActive, badgeOptions{Size: design.SizeSM, Live: true})
					} else {
						secondaryCaption(tr("models.card.no_compatible_engine"))
					}
				}).Style(style.Grow(1), style.MinWidth(180))

				hWrap(g.Tight, func() {
					switch {
					case hasReady:
						rsn := pick(isRemote, "", cmp.Or(s.standaloneStartBlockReason(), pick(s.serveProbing, tr("models.serve.blocked.probing"), "")))
						dis := rsn != "" || s.busy || !s.activeNodeOnline()
						emitIf(engineSupportsOptimization(chosenEng.Family, isRemote), func() {
							leadingIconButton(design.ButtonOutline, remixicon.SlidersHorizontal, tr("sweep.entry.overview_action")).Key("overview-local-optimize").Style(noShrink).Disabled(s.busy || !s.activeNodeOnline()).OnClick(s.withNotify(func() { s.openOptimizePage(chosenEng.Name, m.Name, true) }))
						})
						outlineButton(tr("overview.rec.action.configure_run")).Style(noShrink).Disabled(dis).OnClick(s.withNotify(func() { s.openServiceParamsDrawerForModelEngine(m, chosenEng.Name) }))
						btn := sizedIconLabelButton(design.ButtonPrimary, design.SizeMD, buttonIconLeading, remixicon.Play, tr("common.action.start_model")).Style(noShrink).Disabled(dis).OnClick(s.withNotify(func() { s.launchModelWithBudgetFallback(m, chosenEng.Name) }))
						design.WithDisabledTooltip(rsn, func() ui.Element { return btn })
					case ch.checking:
						outlineButton(tr("engine.badge.checking")).Style(noShrink).Disabled(true)
					case len(ch.install) > 0:
						engLbl := modelEngineLabel(chosenEng)
						outlineButton(tr("downloads.action.view_installed")).Style(noShrink).OnClick(s.withNotify(func() { s.openInstalledModel(m) }))
						sizedIconLabelButton(design.ButtonPrimary, design.SizeMD, buttonIconLeading, remixicon.Download, trf("models.card.install_engine", "engine", engLbl)).Style(noShrink).Disabled(!s.activeNodeOnline() || s.busy).OnClick(s.withNotify(func() { s.openModelEngineInstall(chosenEng, ch.releases[chosenEng.Name]) }))
					default:
						button(tr("downloads.action.view_installed")).Style(noShrink).OnClick(s.withNotify(func() { s.openInstalledModel(m) }))
					}
				}).Style(style.AlignSelf(style.Center), style.Justify(style.End), noShrink)
			}, wFill, style.Wrap(true), style.Align(style.Center), style.Padding(0, in.MicroX, 0, 0))
		})
	}).Key("overview-local-ready-" + nodeID)
}
