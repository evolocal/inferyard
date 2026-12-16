package pages

import (
	"fmt"
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

// A choice belongs to this machine and asset, never to another copy with the same name.
type modelEngineKey struct{ node, path, name string }

func (s *viewState) modelEngineKey(m core.ModelAsset) modelEngineKey {
	return modelEngineKey{s.activeNodeID(), m.Path, m.Name}
}

func (s *viewState) selectedModelEngine(m core.ModelAsset, opts []components.NativeSelectOption[string]) string {
	if name := s.modelLibrary.enginePicks[s.modelEngineKey(m)]; name != "" && hasSelectOption(opts, name) {
		return name
	}
	return firstStandaloneEngine(opts)
}

func (s *viewState) cardEngine(m core.ModelAsset, choices modelEngineChoices) (eng core.EngineAsset, manual bool) {
	key := s.modelEngineKey(m)
	if name := s.modelLibrary.enginePicks[key]; name != "" {
		for _, e := range choices.ready {
			if e.Name == name {
				return e, true
			}
		}
		delete(s.modelLibrary.enginePicks, key)
	}
	if len(choices.ready) > 0 {
		return choices.ready[0], false
	}
	return choices.install[0], false
}

func (ch modelEngineChoices) speed(eng core.EngineAsset) core.EngineSpeedRecord {
	return ch.evidence.RecommendationRecord(eng)
}

func (ch modelEngineChoices) reason(c *ui.Context, m core.ModelAsset, e core.EngineAsset, entry *core.CatalogEntry) string {
	if core.IsPrismOnlyGGUF(m) {
		return tr(c, "models.card.prism_required")
	}
	if entry != nil && entry.Family == e.Family {
		return tr(c, "models.card.catalog_engine")
	}
	if len(ch.ready)+len(ch.install) == 1 {
		return tr(c, "models.card.only_engine")
	}
	return trf(c, "models.card.supports_format", "format", core.ModelFormatLabel(m.Format))
}

func (ch modelEngineChoices) renderSpeeds(c *ui.Context, engine core.EngineAsset, speed float64) {
	t := tokens(c)
	full := trf(c, "models.card.measured", "rate", fmt.Sprintf("%.1f", speed))
	for _, other := range ch.ready {
		if rate := ch.speed(other).TokensPerSecond; other.Family != engine.Family && rate > 0 {
			full += "  " + fmt.Sprintf("%s %.1f tok/s", modelEngineLabel(other), rate)
			break
		}
	}
	row := ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center)
	var txtEl ui.Element
	row.Children(func() {
		txtEl = captionNum(c, full).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
	})
	tooltipOnParentIfTruncated(c, row, txtEl, full, t.Type.Caption, 400)
}

func modelEngineLaunchSlotWidth(c *ui.Context, engineLabel string) float32 {
	m := tactileButtonMetricsFor(c, sizeMD)
	text := trf(c, "models.card.launch", "engine", engineLabel)
	tw, _ := c.MeasureText(0, ui.Span{Text: text, Size: m.LabelSize, Weight: 600})
	chrome := m.PaddingX + m.IconPaddingX + m.Border*2
	return max(squareIconButtonSize(c), float32(math.Ceil(float64(tw)))+m.IconSize+m.IconGap+chrome)
}

func (s *viewState) renderModelEngineInstall(c *ui.Context, m core.ModelAsset, eng core.EngineAsset, releaseID string, primary bool) {
	label := modelEngineLabel(eng)
	btn := sizedIconLabelButton(c, pick(primary, components.ButtonPrimary, components.ButtonGhost), pick(primary, sizeMD, sizeSM), buttonIconLeading, remixicon.Download, trf(c, "models.card.install_engine", "engine", label)).
		AlignSelf(ui.Center).Label(trf(c, "models.card.install_engine_label", "engine", label, "model", m.Name)).
		Disabled(!s.activeNodeOnline() || s.busy)
	studioTooltipVisual(c, btn, computeBackendChoiceLabel(label+" "+core.EngineDisplayVersion(eng), eng.Backend))
	if btn.Clicked() {
		s.openModelEngineInstall(eng, releaseID)
	}
}

func (s *viewState) modelEngineStart(c *ui.Context, m core.ModelAsset, e core.EngineAsset) {
	remote := s.remoteView()
	label := tr(c, pick(remote, "nodes.lib.serve_on_node", "common.start")) + " · " + m.Name
	reason := ""
	if !remote {
		reason = s.standaloneStartBlockReason()
		if reason == "" && s.serveProbing {
			reason = tr(c, "models.serve.blocked.probing")
		}
	}
	text := trf(c, "models.card.launch", "engine", modelEngineLabel(e))
	btn := sizedIconLabelButton(c, components.ButtonPrimary, sizeMD, buttonIconLeading, remixicon.Play, text).
		Label(label).Description(text).Disabled(reason != "" || s.busy || !s.activeNodeOnline())
	if reason != "" {
		btn.Description(reason)
		studioTooltipVisual(c, btn, reason)
	}
	if btn.Clicked() {
		if remote {
			s.openServiceParamsDrawerForModel(m)
			s.navigateTo("services", "")
		} else {
			s.requestStandaloneStart(m, false)
		}
	}
}

func modelEngineWellMinHeight(c *ui.Context, title, engLabel string) float32 {
	t := tokens(c)
	headerRow := max(squareIconButtonSize(c), t.Type.Body)
	singleH := max(float32(72), t.Space.Rel.Tight*2+headerRow+t.Space.Rel.Atomic+captionLineHeight(c)+2)
	if engLabel == "" {
		return singleH
	}
	leftMinW := max(float32(178), 22+boldStableWidth(c, title, t.Type.Body))
	needW := leftMinW + t.Space.Rel.Tight + modelEngineLaunchSlotWidth(c, engLabel) + t.Space.Rel.Group*2
	if innerW := estimatedContentWidth(c); innerW > 0 && innerW < needW {
		return max(singleH, t.Space.Rel.Tight*2+headerRow+t.Space.Rel.Atomic+captionLineHeight(c)+t.Space.Rel.Tight+t.Control.MD+2)
	}
	return singleH
}

func (s *viewState) renderModelEngines(c *ui.Context, m core.ModelAsset, ch modelEngineChoices, entry *core.CatalogEntry) {
	if !m.Available {
		return
	}
	t := tokens(c)
	modelKey := installedModelKey(m)
	ui.Column(c.Key("model-engine-section-" + modelKey)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Children(func() {
		if len(ch.ready)+len(ch.install) == 0 {
			s.renderModelEngineEmptyWell(c, m, ch)
			return
		}
		e, manual := s.cardEngine(m, ch)
		s.renderModelEngineReadyWell(c, m, ch, entry, e, manual)
		s.renderOtherEngines(c, m, ch, e)
	})
}

func (s *viewState) renderModelEngineEmptyWell(c *ui.Context, m core.ModelAsset, ch modelEngineChoices) {
	t := tokens(c)
	modelKey := installedModelKey(m)
	wellBg := pick(ch.checking, t.Color.AccentSubtleBg, t.Color.Sunken)
	candLabel, candTitle := "", ""
	if ch.checking && ch.checkingEngine != nil {
		candLabel = modelEngineLabel(*ch.checkingEngine)
		candTitle = trf(c, "models.card.recommended_engine", "engine", candLabel)
	}
	ui.Row(c.Key("model-engine-well-"+modelKey)).FillWidth().MinWidth(0).MinHeight(modelEngineWellMinHeight(c, candTitle, candLabel)).
		AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(t.Radius.Inset).Background(wellBg).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).AlignItems(ui.Start).Gap(t.Space.Rel.Atomic).Children(func() {
			if ch.checking {
				inlineBadge(c, tr(c, "engine.badge.checking"), stateActive, badgeOptions{Size: sizeSM, Live: true})
			} else {
				secondaryCaption(c, tr(c, "models.card.no_compatible_engine"))
			}
		})
		if !s.remoteView() {
			ui.Row(c.Key("model-engine-action-" + modelKey)).Shrink(0).MinHeight(t.Control.MD).Justify(ui.End).AlignItems(ui.Center).Children(func() {
				s.renderModelStandalonePrimaryAction(c, m, ch.checking)
			})
		}
	})
}

func (s *viewState) renderModelEngineReadyWell(c *ui.Context, m core.ModelAsset, ch modelEngineChoices, entry *core.CatalogEntry, e core.EngineAsset, manual bool) {
	t := tokens(c)
	modelKey := installedModelKey(m)
	installed := len(ch.ready) > 0
	key := pick(installed, "models.card.recommended_engine", "models.card.recommend_install")
	if manual {
		key = "models.card.selected_engine"
	}
	engLabel := modelEngineLabel(e)
	title := trf(c, key, "engine", engLabel)
	rowState := ""
	if !s.remoteView() {
		rowState, _, _, _, _ = s.standaloneRowState(m)
	}
	titleWidth := 22 + boldStableWidth(c, title, t.Type.Body)
	singleEngine := len(ch.ready)+len(ch.install) < 2
	rec := ch.speed(e)
	ui.Row(c.Key("model-engine-well-"+modelKey)).FillWidth().MinWidth(0).MinHeight(modelEngineWellMinHeight(c, title, pick(installed, engLabel, ""))).
		AlignItems(ui.Center).Justify(ui.End).Wrap().Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(t.Radius.Inset).Background(t.Color.AccentSubtleBg).Children(func() {
		ui.Column(c).Grow(1).MinWidth(max(178, titleWidth)).MaxWidthPercent(100).Gap(t.Space.Rel.Atomic).Children(func() {
			row := ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight)
			row.Children(func() {
				renderBrandEngineIcon(c, e.Family, 16, stateScale(c, stateInfo).Fg)
				ui.Text(c, title).FontSize(t.Type.Body).FontWeight(600).TextColor(stateScale(c, stateInfo).Fg).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
				if singleEngine && installed && rec.ReportRef != "" {
					cardGhostIconButton(c, remixicon.FileText, trf(c, "models.evidence.open_report_label", "model", m.Name)).OnClick(func() { s.openReport(rec.ReportRef) })
				}
			})
			studioTooltipVisual(c, row, computeBackendChoiceLabel(e.Name, s.engineComputeBackend(e)))
			if speed := rec.TokensPerSecond; installed && speed > 0 {
				ch.renderSpeeds(c, e, speed)
			} else {
				reason := ch.reason(c, m, e, entry)
				rEl := secondaryCaption(c, reason).MinWidth(0).SingleLine().TruncateMiddle()
				studioTooltipIfTruncated(c, rEl, reason, reason, t.Type.Caption, false)
			}
		})
		actionSlot := ui.Row(c.Key("model-engine-action-" + modelKey)).Shrink(0).MinHeight(t.Control.MD).Justify(ui.End).AlignItems(ui.Center)
		if installed {
			actionSlot.MinWidth(modelEngineLaunchSlotWidth(c, engLabel))
		}
		actionSlot.Children(func() {
			switch {
			case !s.remoteView() && rowState != "" && (installed || rowState != "failed"):
				s.renderModelStandalonePrimaryAction(c, m, installed || ch.checking)
			case !installed:
				s.renderModelEngineInstall(c, m, e, ch.releases[e.Name], true)
			default:
				s.modelEngineStart(c, m, e)
			}
		})
	})
}

func (s *viewState) renderOtherEngines(c *ui.Context, m core.ModelAsset, ch modelEngineChoices, e core.EngineAsset) {
	t := tokens(c)
	installed := len(ch.ready) > 0
	if len(ch.ready)+len(ch.install) < 2 {
		return
	}
	ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
		for _, alt := range ch.ready {
			if alt.Name != e.Name {
				engineBadge(c, modelEngineLabel(alt), alt.Family, stateNeutral, 400)
			}
		}
		for _, alt := range ch.install {
			if alt.Name != e.Name {
				s.renderModelEngineInstall(c, m, alt, ch.releases[alt.Name], false)
			}
		}
		ui.Box(c).Grow(1)
		if rec := ch.speed(e); installed && rec.ReportRef != "" {
			cardGhostIconButton(c, remixicon.FileText, trf(c, "models.evidence.open_report_label", "model", m.Name)).OnClick(func() { s.openReport(rec.ReportRef) })
		}
		label := tr(c, "models.card.compare")
		if sizedIconLabelButton(c, components.ButtonGhost, sizeSM, buttonIconTrailing, remixicon.ChevronRight, label).Label(label + " · " + m.Name).Clicked() {
			s.modelLibrary.compareKey, s.modelLibrary.compareOpen = s.modelEngineKey(m), true
		}
	})
}
