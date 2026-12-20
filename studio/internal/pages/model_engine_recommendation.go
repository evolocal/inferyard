package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

// A choice belongs to this machine and asset, never to another copy with the same name.
type modelEngineKey struct{ node, path, name string }

func (s *viewState) modelEngineKey(m core.ModelAsset) modelEngineKey {
	return modelEngineKey{s.activeNodeID(), m.Path, m.Name}
}

func (s *viewState) selectedModelEngine(m core.ModelAsset, opts []design.NativeSelectOption[string]) string {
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

func (ch modelEngineChoices) reason(m core.ModelAsset, e core.EngineAsset, entry *core.CatalogEntry) string {
	if core.IsPrismOnlyGGUF(m) {
		return tr("models.card.prism_required")
	}
	if entry != nil && entry.Family == e.Family {
		return tr("models.card.catalog_engine")
	}
	if len(ch.ready)+len(ch.install) == 1 {
		return tr("models.card.only_engine")
	}
	return trf("models.card.supports_format", "format", core.ModelFormatLabel(m.Format))
}

func (ch modelEngineChoices) renderSpeeds(engine core.EngineAsset, speed float64) {
	t := design.TokensOf()
	full := trf("models.card.measured", "rate", fmt.Sprintf("%.1f", speed))
	for _, other := range ch.ready {
		if rate := ch.speed(other).TokensPerSecond; other.Family != engine.Family && rate > 0 {
			full += "  " + fmt.Sprintf("%s %.1f tok/s", modelEngineLabel(other), rate)
			break
		}
	}
	row := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center))
	var txtEl ui.Element
	row.Children(func() {
		txtEl = captionNum(full).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
	})
	tooltipOnParentIfTruncated(row, txtEl, full, t.Type.Caption, 400)
}

func modelEngineLaunchSlotWidth(engineLabel string) float32 {
	m := design.TactileButtonMetricsFor(design.SizeMD)
	text := trf("models.card.launch", "engine", engineLabel)
	tw := cachedMeasureTextWidth(text, m.LabelSize, 600, false)
	chrome := m.PaddingX + m.IconPaddingX + m.Border*2
	return max(squareIconButtonSize(), float32(math.Ceil(float64(tw)))+m.IconSize+m.IconGap+chrome)
}

func (s *viewState) renderModelEngineInstall(m core.ModelAsset, eng core.EngineAsset, releaseID string, primary bool) {
	label := modelEngineLabel(eng)
	btn := sizedIconLabelButton(pick(primary, design.ButtonPrimary, design.ButtonGhost), pick(primary, design.SizeMD, design.SizeSM), buttonIconLeading, remixicon.Download, trf("models.card.install_engine", "engine", label)).
		Style(style.AlignSelf(style.Center)).Label(trf("models.card.install_engine_label", "engine", label, "model", m.Name)).
		Disabled(!s.activeNodeOnline() || s.busy)
	design.TooltipVisual(btn, computeBackendChoiceLabel(label+" "+core.EngineDisplayVersion(eng), eng.Backend))
	btn.OnClick(func() {
		s.openModelEngineInstall(eng, releaseID)
		s.notify()
	})
}

func (s *viewState) modelEngineStart(m core.ModelAsset, e core.EngineAsset) {
	remote := s.remoteView()
	label := tr(pick(remote, "nodes.lib.serve_on_node", "common.start")) + " · " + m.Name
	reason := ""
	if !remote {
		reason = s.standaloneStartBlockReason()
		if reason == "" && s.serveProbing {
			reason = tr("models.serve.blocked.probing")
		}
	}
	text := trf("models.card.launch", "engine", modelEngineLabel(e))
	btn := sizedIconLabelButton(design.ButtonPrimary, design.SizeMD, buttonIconLeading, remixicon.Play, text).
		Style(style.AlignSelf(style.Center)).Label(label).Description(text).Disabled(reason != "" || s.busy || !s.activeNodeOnline())
	if reason != "" {
		btn.Description(reason)
		design.TooltipVisual(btn, reason)
	}
	btn.OnClick(func() {
		if remote {
			s.openServiceParamsDrawerForModel(m)
			s.navigateTo("services", "")
		} else {
			s.requestStandaloneStart(m, false)
		}
		s.notify()
	})
}

func modelEngineWellMinHeight(title, engLabel string) float32 {
	t := design.TokensOf()
	headerRow := max(squareIconButtonSize(), t.Type.Body)
	singleH := max(float32(72), t.Space.Rel.Tight*2+headerRow+t.Space.Rel.Atomic+captionLineHeight()+2)
	if engLabel == "" {
		return singleH
	}
	leftMinW := max(float32(178), 22+boldStableWidth(title, t.Type.Body))
	needW := leftMinW + t.Space.Rel.Tight + modelEngineLaunchSlotWidth(engLabel) + t.Space.Rel.Group*2
	if innerW := estimatedContentWidth(); innerW > 0 && innerW < needW {
		return max(singleH, t.Space.Rel.Tight*2+headerRow+t.Space.Rel.Atomic+captionLineHeight()+t.Space.Rel.Tight+t.Control.MD+2)
	}
	return singleH
}

func (s *viewState) renderModelEngines(m core.ModelAsset, ch modelEngineChoices, entry *core.CatalogEntry) {
	if !m.Available {
		return
	}
	t := design.TokensOf()
	modelKey := installedModelKey(m)
	ui.Column().Key("model-engine-section-"+modelKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group)).Children(func() {
		if len(ch.ready)+len(ch.install) == 0 {
			s.renderModelEngineEmptyWell(m, ch)
			return
		}
		e, manual := s.cardEngine(m, ch)
		s.renderModelEngineReadyWell(m, ch, entry, e, manual)
		s.renderOtherEngines(m, ch, e)
	})
}

func (s *viewState) renderModelEngineEmptyWell(m core.ModelAsset, ch modelEngineChoices) {
	t := design.TokensOf()
	modelKey := installedModelKey(m)
	wellBg := pick(ch.checking, t.Color.AccentSubtleBg, t.Color.Sunken)
	candLabel, candTitle := "", ""
	if ch.checking && ch.checkingEngine != nil {
		candLabel = modelEngineLabel(*ch.checkingEngine)
		candTitle = trf("models.card.recommended_engine", "engine", candLabel)
	}
	ui.Row().Key("model-engine-well-"+modelKey).Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(modelEngineWellMinHeight(candTitle, candLabel)), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Inset), style.Background(wellBg)).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Start), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			if ch.checking {
				inlineBadge(tr("engine.badge.checking"), design.StateActive, badgeOptions{Size: design.SizeSM, Live: true})
			} else {
				secondaryCaption(tr("models.card.no_compatible_engine"))
			}
		})
		if !s.remoteView() {
			ui.Row().Key("model-engine-action-"+modelKey).Style(style.NoShrink(true), style.MinHeight(t.Control.MD), style.Justify(style.End), style.Align(style.Center)).Children(func() {
				s.renderModelStandalonePrimaryAction(m, ch.checking)
			})
		}
	})
}

func (s *viewState) renderModelEngineReadyWell(m core.ModelAsset, ch modelEngineChoices, entry *core.CatalogEntry, e core.EngineAsset, manual bool) {
	t := design.TokensOf()
	modelKey := installedModelKey(m)
	installed := len(ch.ready) > 0
	key := pick(installed, "models.card.recommended_engine", "models.card.recommend_install")
	if manual {
		key = "models.card.selected_engine"
	}
	engLabel := modelEngineLabel(e)
	title := trf(key, "engine", engLabel)
	rowState := ""
	if !s.remoteView() {
		rowState, _, _, _, _ = s.standaloneRowState(m)
	}
	titleWidth := 22 + boldStableWidth(title, t.Type.Body)
	rec := ch.speed(e)
	ui.Row().Key("model-engine-well-"+modelKey).Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(modelEngineWellMinHeight(title, pick(installed, engLabel, ""))), style.Align(style.Center), style.Justify(style.End), style.Wrap(true), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Inset), style.Background(t.Color.AccentSubtleBg)).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(max(178, titleWidth)), style.MaxWidth(style.Percent(100)), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			row := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
			row.Children(func() {
				renderBrandEngineIcon(e.Family, 16, design.StateScale(design.StateInfo).Fg)
				ui.Text(title).Style(style.FontSize(t.Type.Body), style.FontWeight(600), style.TextColor(design.StateScale(design.StateInfo).Fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
			})
			design.TooltipVisual(row, computeBackendChoiceLabel(e.Name, s.engineComputeBackend(e)))
			if speed := rec.TokensPerSecond; installed && speed > 0 {
				ch.renderSpeeds(e, speed)
			} else {
				reason := ch.reason(m, e, entry)
				rEl := secondaryCaption(reason).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
				design.TooltipIfTruncated(rEl, reason, reason, t.Type.Caption, false)
			}
		})
		actionAttrs := []style.Attr{style.NoShrink(true), style.MinHeight(t.Control.MD), style.Justify(style.End), style.Align(style.Center)}
		if installed {
			actionAttrs = append(actionAttrs, style.MinWidth(modelEngineLaunchSlotWidth(engLabel)))
		}
		actionSlot := ui.Row().Key("model-engine-action-" + modelKey).Style(actionAttrs...)
		actionSlot.Children(func() {
			switch {
			case !s.remoteView() && rowState != "" && (installed || rowState != "failed"):
				s.renderModelStandalonePrimaryAction(m, installed || ch.checking)
			case !installed:
				s.renderModelEngineInstall(m, e, ch.releases[e.Name], true)
			default:
				s.modelEngineStart(m, e)
			}
		})
	})
}

func (s *viewState) renderOtherEngines(m core.ModelAsset, ch modelEngineChoices, e core.EngineAsset) {
	t := design.TokensOf()
	if len(ch.ready)+len(ch.install) < 2 {
		return
	}
	var badgeBuilders []func()
	var hiddenLabels []string
	for _, alt := range ch.ready {
		if alt.Name == e.Name {
			continue
		}
		eng := alt
		lbl := modelEngineLabel(eng)
		if len(badgeBuilders) >= 2 {
			hiddenLabels = append(hiddenLabels, lbl)
		}
		badgeBuilders = append(badgeBuilders, func() { engineBadge(lbl, eng.Family, design.StateNeutral, 400) })
	}
	for _, alt := range ch.install {
		if alt.Name == e.Name {
			continue
		}
		eng := alt
		lbl := modelEngineLabel(eng)
		if len(badgeBuilders) >= 2 {
			hiddenLabels = append(hiddenLabels, lbl)
		}
		badgeBuilders = append(badgeBuilders, func() { smBadge(lbl, design.StateNeutral, badgeOutline) })
	}
	if len(badgeBuilders) == 0 {
		return
	}
	label := tr("models.card.compare")
	row := ui.Row().Style(
		style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center),
		style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX),
		style.Radius(t.Radius.Control), style.Cursor(style.CursorPointer),
		style.Hover(style.Background(t.Color.SurfaceHover)),
		style.Pressed(style.Background(t.Color.SurfacePressed)),
	).Role(ui.RoleButton).Focusable().Label(label + " · " + m.Name).OnClick(func() {
		s.modelLibrary.compareKey, s.modelLibrary.compareOpen = s.modelEngineKey(m), true
		s.notify()
	})
	row.Children(func() {
		capBadges(badgeBuilders, 2, strings.Join(hiddenLabels, tr("common.list_separator")))
		ui.Box().Style(style.Grow(1))
		secondaryCaption(label).Style(style.SingleLine(true))
		design.Icon(remixicon.ChevronRight).Style(style.Width(13), style.Height(13), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
	})
}
