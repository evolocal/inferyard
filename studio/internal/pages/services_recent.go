package pages

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderRecentServicesBlock(c *ui.Context) {
	entries, unavailableKeys := s.visibleRecentServiceEntries()
	if len(entries) == 0 {
		return
	}
	t := tokens(c)
	vStack(c.Key("recent-services-block"), t.Space.Rel.Group, func() {
		hRow(c, t.Space.Rel.Tight, func() {
			hRow(c, t.Space.Rel.Tight, func() {
				heading(c, tr(c, "services.section.recent"), 3)
				if len(entries) > 1 {
					smBadge(c, fmt.Sprintf("%d", len(entries)), stateNeutral, badgeSoft)
				}
			}).Grow(1).MinWidth(0)
			if len(unavailableKeys) > 0 {
				quietTextActionButton(c, trf(c, "services.recent.action.prune_unavailable", "count", len(unavailableKeys))).
					OnClick(func() { s.pruneUnavailableRecentPresets(unavailableKeys) })
			}
		}).MinHeight(badgeRowMinHeight(c))
		s.renderRecentServicesSurface(c, entries)
	})
}

func quietTextActionButton(c *ui.Context, label string) ui.Element {
	t := tokens(c)
	b := ui.ButtonBase(c).Shrink(0).MinHeight(24).Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact).Radius(t.Radius.XS).
		AlignItems(ui.Center).Justify(ui.Center).Label(label)
	applyHoverPressBg(b, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
	b.Children(func() {
		fg := pick(b.Hovered() || b.Pressed(), t.Color.FgPrimary, t.Color.FgSecondary)
		ui.Text(c, label).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(fg).SingleLine()
	})
	return b
}

func (s *viewState) renderRecentServicesSurface(c *ui.Context, entries []recentServiceEntry) {
	t := tokens(c)
	canLaunchBase, compact := s.activeCanLaunchService(), compactLayout(c)
	collapsible := len(entries) > recentServicesCollapseThreshold
	expanded := !collapsible || s.recentServicesExpandedForActiveNode()
	visibleCount := pick(collapsible && !expanded, recentServicesDefaultVisible, len(entries))
	outerR, pad := t.Radius.LG, t.Space.Inset.ControlY
	rowR := concentricRadius(outerR, pad)

	applyMaterial(c, ui.Column(c.Key("recent-services-surface")).FillWidth().Padding(pad), materialCard).Radius(outerR).Children(func() {
		staggerColumn(c, "recent-services-list", 0, func(items *staggerList) {
			for i := 0; i < visibleCount; i++ {
				entry := entries[i]
				items.item("recent-row-"+recentPresetUniqueID(entry.preset), func() {
					if i > 0 {
						s.renderRecentRowDivider(c, entry.preset, entries[i-1].preset)
					}
					s.renderRecentServiceRow(c, entry, rowR, canLaunchBase, compact)
				})
			}
		})
		if collapsible {
			s.renderRecentCollapseFooter(c, expanded, len(entries)-visibleCount, rowR)
		}
	})
}

func (s *viewState) renderRecentRowDivider(c *ui.Context, current, prev core.ServicePreset) {
	t := tokens(c)
	bg := pick(s.isRecentPresetSelected(current) || s.isRecentPresetSelected(prev), ui.RGBA(0, 0, 0, 0), t.Color.BorderSubtle)
	ui.Box(c).FillWidth().Padding(0, t.Space.Inset.NestedX, 0, t.Space.Scale.S12).Children(func() { ui.Box(c).FillWidth().Height(1).Background(bg) })
}

func (s *viewState) renderRecentCollapseFooter(c *ui.Context, expanded bool, hiddenCount int, rowR float32) {
	t := tokens(c)
	label := pick(expanded, tr(c, "services.recent.action.collapse"), trf(c, "services.recent.action.expand_more", "count", hiddenCount))
	icon := pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown)
	footer := ui.ButtonBase(c.Key("recent-services-toggle-expand")).FillWidth().MinHeight(30).
		Margin(t.Space.Rel.Atomic, 0, 0, 0).Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedX).Radius(max(t.Radius.SM, rowR-2)).
		AlignItems(ui.Center).Justify(ui.Center).Label(label).
		OnClick(func() { s.setRecentServicesExpandedForActiveNode(!expanded) })
	applyHoverPressBg(footer, t.Color.Sunken, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
	footer.Children(func() {
		hCenter(c, t.Space.Rel.Atomic, func() {
			fg := pick(footer.Hovered() || footer.Pressed(), t.Color.FgPrimary, t.Color.FgSecondary)
			ui.Text(c, label).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(fg).SingleLine()
			components.Icon(c, icon).Size(13, 13).TextColor(fg).Role(ui.RoleNone)
		})
	})
}

type recentRowViewInfo struct {
	entry         recentServiceEntry
	presetName    string
	displayTitle  string
	bodyLabel     string
	rowKey        string
	agoLabel      string
	fullTS        string
	selected      bool
	preparing     bool
	canLaunchBase bool
	canLaunch     bool
	compact       bool
}

type recentBodyTipRefs struct {
	titleEl     ui.Element
	presetEl    ui.Element
	tailEl      ui.Element
	tailText    string
	tailJoined  string
	titleWeight int
}

func (s *viewState) renderRecentServiceRow(c *ui.Context, entry recentServiceEntry, rowR float32, canLaunchBase, compact bool) {
	t := tokens(c)
	preset := entry.preset
	presetName := strings.TrimSpace(preset.PresetName)
	selected, preparing := s.isRecentPresetSelected(preset), s.standalone.isPreparing(preset.Model)
	agoLabel, fullTS := s.formatRecentStartedAgo(c, preset.LastStartedAt, compact)
	info := recentRowViewInfo{
		entry: entry, presetName: presetName,
		displayTitle:  recentPresetDisplayTitle(preset.Model),
		bodyLabel:     preset.Model + pick(presetName != "", " · "+presetName, ""),
		rowKey:        "recent-svc-" + recentPresetUniqueID(preset),
		agoLabel:      agoLabel,
		fullTS:        fullTS,
		selected:      selected,
		preparing:     preparing,
		canLaunchBase: canLaunchBase,
		canLaunch:     canLaunchBase && !preparing && entry.modelAvailable && !entry.memBlocked,
		compact:       compact,
	}

	row := ui.Row(c.Key(info.rowKey)).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(rowR).MinHeight(54)
	if selected {
		accent := t.Color.Accent
		row.Background(t.Color.AccentSelection).Draw(func(p *ui.Painter, r ui.Rect) {
			if barH := max(0, r.H-20); barH > 0 {
				p.Fill(ui.Rect{X: r.X + 2, Y: r.Y + 10, W: 3, H: barH}, accent, 1.5)
			}
		})
	} else if row.Hovered() {
		row.Background(t.Color.SurfaceHover)
	}

	row.Children(func() {
		s.renderRecentServiceRowBody(c, info)
		renderRecentServiceAgo(c, info.agoLabel, info.fullTS, info.compact)
		s.renderRecentServiceRowActions(c, info)
	})
}

func (s *viewState) renderRecentServiceRowBody(c *ui.Context, info recentRowViewInfo) {
	t := tokens(c)
	preset := info.entry.preset
	body := ui.Row(c.Key("body-" + info.rowKey)).Grow(1).MinWidth(0).ClipX().AlignItems(ui.Center).Gap(t.Space.Rel.Group).
		Role(ui.RoleButton).Focusable().Label(tr(c, "common.params") + " · " + info.bodyLabel).
		OnClick(func() { s.openServiceParamsDrawerForPreset(preset) })
	refs := recentBodyTipRefs{titleWeight: pick(info.entry.modelAvailable, 700, 400)}
	titleNatW, _ := c.MeasureText(0, ui.Span{Text: info.displayTitle, Size: t.Type.Body, Weight: refs.titleWeight})
	body.Children(func() {
		s.renderRecentServiceRowIcon(c, info.entry)
		vGrow(c, t.Space.Rel.Atomic, func() {
			refs.titleEl, refs.presetEl = s.renderRecentServiceTitleRow(c, info, refs.titleWeight, titleNatW)
			refs.tailEl, refs.tailText, refs.tailJoined = s.renderRecentMetadataRow(c, info.entry, info.agoLabel, info.compact)
		})
	})
	attachRecentBodyTooltips(c, body, info, refs)
}

func (s *viewState) renderRecentServiceRowIcon(c *ui.Context, entry recentServiceEntry) {
	t := tokens(c)
	if entry.modelAvailable {
		modelIconBox(c, s.modelIconHint(entry.preset.Model), 32, t.Radius.SM)
		return
	}
	ui.Box(c).Size(32, 32).Radius(t.Radius.SM).Shrink(0).AlignSelf(ui.Center).
		Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle).
		AlignItems(ui.Center).Justify(ui.Center).Children(func() {
		renderBrandModelIcon(c, s.modelIconHint(entry.preset.Model), 20)
	})
}

func (s *viewState) renderRecentServiceTitleRow(c *ui.Context, info recentRowViewInfo, titleWeight int, titleNatW float32) (ui.Element, ui.Element) {
	t := tokens(c)
	var titleEl, presetEl ui.Element
	hWrap(c, t.Space.Rel.Tight, func() {
		titleEl = truncTextMiddleNoFocus(c, info.displayTitle, t.Type.Body, titleWeight,
			pick(info.entry.modelAvailable, t.Color.FgPrimary, t.Color.FgTertiary), false).
			MinWidth(min(float32(140), titleNatW+2)).MaxWidthPercent(100)
		if info.entry.modelAvailable {
			s.enginePill(c, info.entry.preset.Engine)
		}
		if info.presetName != "" {
			presetEl = smBadge(c, info.presetName, stateNeutral, badgeOutline)
		}
		if info.entry.preset.LANAccess && info.entry.modelAvailable {
			smBadge(c, tr(c, "common.lan"), stateWarning, badgeSoft)
		}
		if !info.entry.modelAvailable {
			smBadge(c, tr(c, "services.recent.badge.model_missing"), stateNeutral, badgeOutline)
		}
	}).MinWidth(0)
	return titleEl, presetEl
}

func attachRecentBodyTooltips(c *ui.Context, body ui.Element, info recentRowViewInfo, refs recentBodyTipRefs) {
	t := tokens(c)
	var bodyTips []string
	if isElementTextTruncated(c, refs.titleEl, info.displayTitle, info.entry.preset.Model, t.Type.Body, refs.titleWeight) {
		bodyTips = append(bodyTips, info.entry.preset.Model)
	}
	if info.presetName != "" && refs.presetEl.Valid() {
		presetNatW, _ := c.MeasureText(0, ui.Span{Text: info.presetName, Size: c.Theme().Rem(.86)})
		if bw := refs.presetEl.LayoutBounds().W; bw > 0 && presetNatW > bw {
			bodyTips = append(bodyTips, info.presetName)
		}
	}
	if refs.tailJoined != "" && refs.tailEl.Valid() && isElementTextTruncated(c, refs.tailEl, refs.tailText, refs.tailJoined, t.Type.Caption, 400) {
		bodyTips = append(bodyTips, refs.tailJoined)
	}
	if len(bodyTips) > 0 {
		studioTooltip(c, body, strings.Join(bodyTips, "\n"))
	}
}

func recentServiceAgoMinWidth(c *ui.Context) float32 {
	size := tokens(c).Type.Caption
	samples := []string{
		tr(c, "services.recent.time.yesterday"),
		trf(c, "common.time.minutes_ago", "count", 59),
		trf(c, "common.time.hours_ago", "count", 23),
		trf(c, "nodes.time.days_ago", "count", 29),
		"2026/12/31",
	}
	w := float32(68)
	for _, sample := range samples {
		w = max(w, tabularSampleWidth(c, sample, size, 400))
	}
	return w
}

func renderRecentServiceAgo(c *ui.Context, agoLabel, fullTS string, compact bool) {
	if compact || agoLabel == "" {
		return
	}
	agoMinW := recentServiceAgoMinWidth(c)
	ui.Box(c).MinWidth(agoMinW).Shrink(0).AlignItems(ui.End).Children(func() {
		timeEl := mutedNum(c, agoLabel).SingleLine()
		if fullTS != "" {
			studioTooltip(c, timeEl, fullTS)
		}
	})
}

func (s *viewState) renderRecentServiceRowActions(c *ui.Context, info recentRowViewInfo) {
	t := tokens(c)
	preset := info.entry.preset
	studioTooltipGroup(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
		removeLabel := tr(c, pick(info.presetName != "", "services.recent.action.delete_preset", "services.recent.action.remove"))
		removeAccessible := removeLabel + " · " + info.bodyLabel
		if !info.entry.modelAvailable {
			recentVisibleDangerIconButton(c, remixicon.Trash, removeLabel).Label(removeAccessible).
				OnClick(func() { s.requestDeleteRecentPreset(preset) })
			return
		}
		cardDangerIconButton(c, remixicon.X, removeLabel).Label(removeAccessible).
			OnClick(func() { s.requestDeleteRecentPreset(preset) })

		paramsLabel := tr(c, "common.params")
		paramsBtn := cardGhostIconButton(c, remixicon.SlidersHorizontal, paramsLabel)
		if info.entry.memBlocked || info.selected {
			paramsBtn = recentEmphasizedParamsButton(c, paramsLabel, info.selected)
		}
		paramsBtn.Label(paramsLabel + " · " + preset.Model).
			OnClick(func() { s.openServiceParamsDrawerForPreset(preset) })

		launchIcon := pick(info.entry.siblingRunning, remixicon.RotateCw, remixicon.Play)
		launchLabel := tr(c, pick(info.entry.siblingRunning, "services.recent.action.switch_restart", "common.start"))
		disabledReason := s.recentLaunchDisabledReason(c, info.entry, info.canLaunchBase, info.preparing)
		iconButtonWithTooltip(c, disabledReason, func() ui.Element {
			return cardPrimaryIconButton(c, launchIcon, pick(disabledReason == "", launchLabel, "")).
				Label(launchLabel + " · " + preset.Model).Disabled(!info.canLaunch)
		}).OnClick(func() {
			s.startFromPresetWithRestart(preset, pick(info.entry.siblingRunning, info.entry.runningSvc.ServiceID, ""))
		})
	})
}

func (s *viewState) renderRecentMetadataRow(c *ui.Context, entry recentServiceEntry, agoLabel string, compact bool) (ui.Element, string, string) {
	t := tokens(c)
	var tailEl ui.Element
	var tailText, joined string
	hWrap(c.Key("recent-meta-"+recentPresetUniqueID(entry.preset)), t.Space.Rel.Atomic, func() {
		s.renderRecentMetadataChips(c, entry)
		var tailColor ui.Color
		joined, tailColor = recentMetadataTail(c, entry, agoLabel, compact)
		if joined != "" {
			tailText = "· " + joined
			tailEl = truncTextNoFocus(c, tailText, t.Type.Caption, 400, tailColor, true).MaxWidthPercent(100)
		}
	}).MinWidth(0).Transition(sizeHeightTransition(c))
	return tailEl, tailText, joined
}

func (s *viewState) renderRecentMetadataChips(c *ui.Context, entry recentServiceEntry) {
	if ctx := formatContextTokens(entry.ctxSize); ctx != "" {
		recentMetaChip(c, ctx, false)
	}
	if !entry.modelAvailable {
		return
	}
	for _, chip := range s.recentPresetTuningChips(c, entry.family, entry.preset) {
		recentMetaChip(c, chip, false)
	}
	if entry.memBlocked {
		recentMetaChip(c, trf(c, "services.recent.chip.memory_shortfall",
			"est", fmt.Sprintf("%.1f", entry.budget.EstimatedGB),
			"remaining", fmt.Sprintf("%.1f", entry.budget.RemainingGB)), true)
	} else if entry.budget.Known && entry.budget.EstimatedGB > 0 {
		recentMetaChip(c, trf(c, "services.recent.chip.memory_est", "est", fmt.Sprintf("%.1f", entry.budget.EstimatedGB)), false)
	}
}

func recentMetadataTail(c *ui.Context, entry recentServiceEntry, agoLabel string, compact bool) (string, ui.Color) {
	t := tokens(c)
	var tailParts []string
	tailColor := t.Color.FgSecondary
	switch {
	case !entry.modelAvailable:
		tailParts = appendNonEmpty(tailParts, strings.TrimSpace(entry.preset.Engine))
	case entry.siblingRunning:
		tailParts = append(tailParts, tr(c, "services.recent.sibling_running"))
		tailColor = t.Color.Success.Fg
	case !entry.memBlocked:
		if entry.preset.Port > 0 {
			tailParts = append(tailParts, fmt.Sprintf(":%d", entry.preset.Port))
		} else if !compact {
			tailParts = append(tailParts, tr(c, "services.recent.port_auto"))
		}
	}
	if compact && agoLabel != "" {
		tailParts = append(tailParts, agoLabel)
	}
	return strings.Join(tailParts, " · "), tailColor
}

func recentMetaChip(c *ui.Context, label string, danger bool) {
	t := tokens(c)
	bg := pick(danger, t.Color.Danger.SubtleBg, t.Color.Sunken)
	fg := pick(danger, t.Color.Danger.Fg, t.Color.FgSecondary)
	chip := ui.Row(c).Shrink(0).MaxWidthPercent(100).MinWidth(0).AlignSelf(ui.Center).AlignItems(ui.Center).
		MinHeight(max(float32(18), c.Theme().Rem(1.4))).Padding(0, t.Space.Inset.MicroX).Radius(t.Radius.XS).Background(bg)
	if c.Preferences().HighContrast {
		chip.Border(1, pick(danger, t.Color.Danger.Border, t.Color.BorderDefault))
	}
	var txt ui.Element
	chip.Children(func() {
		txt = ui.Text(c, label).FontSize(t.Type.ShellLabel).FontFeatures("tnum").TextColor(fg).MinWidth(0).SingleLine()
		if danger {
			txt.Bold()
		}
	})
	tooltipOnParentIfTruncated(c, chip, txt, label, t.Type.ShellLabel, pick(danger, 700, 400))
}

func recentEmphasizedParamsButton(c *ui.Context, label string, selected bool) ui.Element {
	t := tokens(c)
	border := pick(selected, t.Color.Accent.Alpha(.38), t.Color.BorderStrong)
	fg := pick(selected, t.Color.Accent, t.Color.FgPrimary)
	bg := pick(selected, t.Color.AccentSubtleBg, t.Color.Surface)
	return cardSquareIconButton(c, remixicon.SlidersHorizontal, label, cardSquareButtonStyle{
		iconSize: 14, bg: bg, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
		border: border, hoverBorder: t.Color.BorderStrong, pressedBorder: t.Color.BorderStrong,
		fg: fg, hoverFg: fg,
	})
}

func recentVisibleDangerIconButton(c *ui.Context, icon func() *ui.SVG, label string) ui.Element {
	t, theme := tokens(c), c.Theme()
	danger := t.State.Danger
	return cardSquareIconButton(c, icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: t.Color.Surface, hoverBg: theme.Surface.Mix(danger, .14), pressedBg: theme.Surface.Mix(danger, .24),
		border: t.Color.BorderDefault, hoverBorder: danger.Alpha(.48), pressedBorder: danger.Alpha(.68),
		fg: t.Color.FgSecondary, hoverFg: danger,
	})
}
