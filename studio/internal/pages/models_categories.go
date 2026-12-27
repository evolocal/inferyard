package pages

import (
	"cmp"
	"fmt"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const (
	installedCategoryAll   = "all"
	installedCategoryAgent = "agent"
	installedCategoryOther = "other"
)

type categoryChipSpec struct {
	id, label string
	tabular   bool
}

func (s *viewState) renderCategoryChipBar(keyPrefix string, chips []categoryChipSpec, target *string, wrap bool) {
	t := design.TokensOf()
	in, c, ty := t.Space.Inset, t.Color, t.Type
	cs := sy.Of(sy.MinHeight(t.Control.MD), sy.Padding(in.ControlY, in.NestedY), sy.Radius(t.Radius.Control))
	pick(wrap, hWrapCenter, hShrink)(t.Space.Rel.Atomic, func() {
		for _, it := range chips {
			id, lbl, act := it.id, it.label, *target == it.id
			chip := ui.Row().Key(keyPrefix+id).Style(sy.Align(sy.Center), cs).Role(ui.RoleButton).Focusable().Label(lbl).Checked(act)
			if act {
				applySweepSelectableStyle(chip, true, c.BorderStrong, c.BorderDefault)
			} else {
				chip.Style(sy.Background(c.Surface), border1(pick(currentPreferences().HighContrast, c.BorderDefault, c.BorderSubtle)), sy.Hover(sy.Background(c.SurfaceHover), sy.BorderColor(c.BorderDefault)), sy.Pressed(sy.Background(c.SurfacePressed)))
			}
			fg, w, tab, sw := pick(act, mdlStateFg(mdlSA), c.FgSecondary), pick(act, 600, 500), it.tabular, sy.MinWidth(boldStableWidth(lbl, ty.Caption))
			chip.Children(func() { boxOf(func() { truncText(lbl, ty.Caption, w, fg, tab) }, sw, mdlCtrAll) }).OnClick(s.withNotify(func() { *target = id }))
		}
	}).Style(mdlMin0, mdlFullW)
}

func (s *viewState) installedModelAgentReadiness(m core.ModelAsset, inv modelEngineInventory) core.AgentReadiness {
	var catM *core.CatalogEntry
	if e, ok := core.CatalogEntryByURL(m.SourceURL); ok {
		catM = &e
	} else if e, ok := s.matchCatalogEntryForModel(m); ok {
		catM = &e
	}
	ch := s.modelEngineChoices(m, inv)
	eng, _ := s.cardEngine(m, ch)
	recCtx := core.RecommendStandaloneContext(s.activeDevice().Snapshot, m, eng.Family, nil, nil)
	return core.AssessModelAssetAgentReadiness(m, eng.Family, recCtx, catM)
}

func (s *viewState) installedModelAgentBadge(m core.ModelAsset, inv modelEngineInventory, mk string) {
	if !m.Available || s.modelLibrary.installedCategoryFilter == installedCategoryAgent || estimatedContentWidth() < modelCardMinWidth {
		return
	}
	ar := s.installedModelAgentReadiness(m, inv)
	if !ar.Ready {
		return
	}
	t := design.TokensOf()
	c, in, ty := t.Color, t.Space.Inset, t.Type
	el := ui.Row().Key("installed-agent-ready-"+mk).Style(
		noShrink, sy.Align(sy.Center), sy.Gap(t.Space.Rel.Atomic),
		sy.Padding(in.MicroY, in.MicroX), sy.Radius(t.Radius.XS),
		sy.Background(c.SurfaceHover), border1(pick(currentPreferences().HighContrast, c.BorderDefault, c.BorderSubtle)),
	).Children(func() {
		svgGlyph(remixicon.Code, 11, c.FgSecondary)
		ui.Text(tr("models.installed.agent_tag")).Style(
			sy.FontSize(ty.Caption), sy.FontWeight(500), sy.TextColor(c.FgSecondary), noShrink, mdlOneLn,
		)
	})
	mdlTipVis(el, agentReadinessReasonText(ar))
}

func (s *viewState) renderInstalledModelSections(node core.NodeSnapshot, engines modelEngineInventory, usable, unavailable []core.ModelAsset, isRemote bool, pending *pendingAssetDelete) {
	t := design.TokensOf()
	filter := cmp.Or(s.modelLibrary.installedCategoryFilter, installedCategoryAll)
	s.modelLibrary.installedCategoryFilter = filter
	renderCard := func(m core.ModelAsset) {
		pick(isRemote, func() { s.remoteInstalledModelCard(node, engines, m, pending) }, func() { s.installedModelCard(m, engines, pending) })()
	}
	grid := func(key string, items []core.ModelAsset) {
		renderModelCardGrid(key, modelCardGridColumns(len(items)), func() { mdlEach(items, renderCard) })
	}
	agentModels, otherModels := []core.ModelAsset{}, []core.ModelAsset{}
	for _, m := range usable {
		if s.installedModelAgentReadiness(m, engines).Ready {
			agentModels = append(agentModels, m)
		} else {
			otherModels = append(otherModels, m)
		}
	}
	if len(usable)+len(unavailable) > 0 || filter != installedCategoryAll {
		chips := []categoryChipSpec{
			{id: installedCategoryAll, label: trf("models.installed.category.all", "count", len(usable)), tabular: true},
			{id: installedCategoryAgent, label: trf("models.installed.category.agent", "count", len(agentModels)), tabular: true},
			{id: installedCategoryOther, label: trf("models.installed.category.other", "count", len(otherModels)), tabular: true},
		}
		keyRow("installed-category-bar", t.Space.Rel.Tight, func() {
			s.renderCategoryChipBar("installed-cat-", chips, &s.modelLibrary.installedCategoryFilter, true)
		}, fillMin0, sy.Wrap(true), sy.Align(sy.Center))
	}
	sectionHeader := func(key, title string, count int, icon func() *ui.SVG) {
		hCenter(t.Space.Rel.Tight, func() {
			mdlWhen(icon != nil, func() { mdlIcon(icon, 15, t.Color.FgSecondary) })
			heading(title, 3)
			mutedNum(fmt.Sprintf("%d", count))
		}).Key(key)
	}
	showAll := s.withNotify(func() { s.modelLibrary.installedCategoryFilter = installedCategoryAll })
	agentEmpty := func() {
		emptyGuideCard(emptyGuideOptions{
			Icon: remixicon.Code, Title: tr("models.installed.agent.empty_title"), Description: tr("models.installed.agent.empty_desc"), Surface: emptySunken,
			Action: func() {
				hWrapCenter(t.Space.Rel.Tight, func() {
					button(tr("models.installed.agent.empty_cta")).OnClick(s.withNotify(func() {
						s.modelCatalog.recommendedCategory = recommendedCategoryAgent
						s.markModelsTabManual(modelsTabRecommended)
					}))
					ghostButton(tr("models.installed.show_all")).OnClick(showAll)
				})
			},
		})
	}
	switch filter {
	case installedCategoryAgent:
		if len(agentModels) > 0 {
			grid("library-installed-agent-grid", agentModels)
		} else {
			agentEmpty()
		}
	case installedCategoryOther:
		if len(otherModels) > 0 {
			grid("library-installed-other-grid", otherModels)
		} else {
			emptyGuideCard(emptyGuideOptions{
				Icon: remixicon.Layers, Title: tr("models.installed.other.empty_title"), Description: tr("models.installed.other.empty_desc"), Surface: emptySunken,
				Action: func() {
					hWrapCenter(t.Space.Rel.Tight, func() { ghostButton(tr("models.installed.show_all")).OnClick(showAll) })
				},
			})
		}
	default:
		if len(agentModels) > 0 {
			vStack(t.Space.Rel.Tight, func() {
				sectionHeader("installed-agent-section-header", tr("models.installed.agent.heading"), len(agentModels), remixicon.Code)
				grid("library-installed-agent-grid", agentModels)
			}).Key("installed-agent-section")
			if len(otherModels) > 0 {
				vStack(t.Space.Rel.Tight, func() {
					sectionHeader("installed-other-section-header", tr("models.installed.other.heading"), len(otherModels), nil)
					grid("library-installed-other-grid", otherModels)
				}).Key("installed-other-section").Style(sy.Padding(t.Space.Rel.Tight, 0, 0, 0))
			}
		} else if len(usable) > 0 {
			grid("library-installed-models-grid", usable)
		}
		if len(usable) > 0 && len(unavailable) > 0 {
			design.FoldKeyedWith("installed-unavailable-fold-"+node.Record.NodeID, trf("models.installed.fold.unavailable", "count", len(unavailable)), true, false, func() {
				grid("library-installed-models-unavailable-grid", unavailable)
			})
		} else if len(usable) == 0 && len(unavailable) > 0 {
			grid("library-installed-models-grid", unavailable)
		}
	}
}
