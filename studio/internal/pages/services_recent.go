package pages

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderRecentServicesBlock() {
	entries, unavailableKeys := s.visibleRecentServiceEntries()
	if len(entries) == 0 {
		return
	}
	t := design.TokensOf()
	vStack(t.Space.Rel.Group, func() {
		hRow(t.Space.Rel.Tight, func() {
			hRow(t.Space.Rel.Tight, func() {
				heading(tr("services.section.recent"), 3)
				if len(entries) > 1 {
					smBadge(fmt.Sprintf("%d", len(entries)), design.StateNeutral, badgeSoft)
				}
			}).Style(style.Grow(1), style.MinWidth(0))
			if len(unavailableKeys) > 0 {
				quietTextActionButton(trf("services.recent.action.prune_unavailable", "count", len(unavailableKeys))).
					OnClick(func() {
						s.pruneUnavailableRecentPresets(unavailableKeys)
						s.notify()
					})
			}
		}).Style(style.MinHeight(badgeRowMinHeight()))
		s.renderRecentServicesSurface(entries)
	}).Key("recent-services-block")
}

func quietTextActionButton(label string) ui.Element {
	t := design.TokensOf()
	b := ui.ButtonBase().Group().Style(
		style.NoShrink(true), style.MinHeight(24),
		style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact),
		style.Radius(t.Radius.XS), style.Align(style.Center), style.Justify(style.Center),
	).Label(label)
	applyHoverPressBg(b, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
	b.Children(func() {
		ui.Text(label).Style(
			style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.SingleLine(true),
			style.TextColor(t.Color.FgSecondary),
			style.GroupHover(style.TextColor(t.Color.FgPrimary)),
			style.GroupPressed(style.TextColor(t.Color.FgPrimary)),
		)
	})
	return b
}

func (s *viewState) renderRecentServicesSurface(entries []recentServiceEntry) {
	t := design.TokensOf()
	canLaunchBase, compact := s.activeCanLaunchService(), isCompactContent(0)
	collapsible := len(entries) > recentServicesCollapseThreshold
	expanded := !collapsible || s.recentServicesExpandedForActiveNode()
	visibleCount := pick(collapsible && !expanded, recentServicesDefaultVisible, len(entries))
	outerR, pad := t.Radius.LG, t.Space.Inset.ControlY
	rowR := design.ConcentricRadius(outerR, pad)

	surface := design.ApplyMaterial(ui.Column().Key("recent-services-surface").Style(style.Width(style.Fill), style.Padding(pad)), design.MaterialCard).Style(style.Radius(outerR))
	compact = isCompactContainer(surface, 0) || compact
	surface.Children(func() {
		staggerColumn("recent-services-list", 0, func(items *design.StaggerList) {
			for i := 0; i < visibleCount; i++ {
				entry := entries[i]
				items.Item("recent-row-"+recentPresetUniqueID(entry.preset), func() {
					if i > 0 {
						s.renderRecentRowDivider(entry.preset, entries[i-1].preset)
					}
					s.renderRecentServiceRow(entry, rowR, canLaunchBase, compact)
				})
			}
		})
		if collapsible {
			s.renderRecentCollapseFooter(expanded, len(entries)-visibleCount, rowR)
		}
	})
}

func (s *viewState) renderRecentRowDivider(current, prev core.ServicePreset) {
	t := design.TokensOf()
	bg := pick(s.isRecentPresetSelected(current) || s.isRecentPresetSelected(prev), style.Transparent, t.Color.BorderSubtle)
	ui.Box().Style(style.Width(style.Fill), style.PaddingStart(t.Space.Scale.S12), style.PaddingEnd(t.Space.Inset.NestedX)).Children(func() {
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(bg))
	})
}

func (s *viewState) renderRecentCollapseFooter(expanded bool, hiddenCount int, rowR float32) {
	t := design.TokensOf()
	label := pick(expanded, tr("services.recent.action.collapse"), trf("services.recent.action.expand_more", "count", hiddenCount))
	icon := pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown)
	footer := ui.ButtonBase().Key("recent-services-toggle-expand").Group().Style(
		style.Width(style.Fill), style.MinHeight(30),
		style.Margin(t.Space.Rel.Atomic, 0, 0, 0),
		style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedX),
		style.Radius(max(t.Radius.SM, rowR-2)),
		style.Align(style.Center), style.Justify(style.Center),
	).Label(label).OnClick(func() {
		s.setRecentServicesExpandedForActiveNode(!expanded)
		s.notify()
	})
	applyHoverPressBg(footer, t.Color.Sunken, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
	footer.Children(func() {
		fgAttrs := style.Of(
			style.TextColor(t.Color.FgSecondary),
			style.GroupHover(style.TextColor(t.Color.FgPrimary)),
			style.GroupPressed(style.TextColor(t.Color.FgPrimary)),
		)
		hCenter(t.Space.Rel.Atomic, func() {
			ui.Text(label).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), fgAttrs, style.SingleLine(true))
			design.Icon(icon).Style(style.Width(13), style.Height(13), fgAttrs).Role(ui.RoleNone)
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

func (s *viewState) renderRecentServiceRow(entry recentServiceEntry, rowR float32, canLaunchBase, compact bool) {
	t := design.TokensOf()
	preset := entry.preset
	presetName := strings.TrimSpace(preset.PresetName)
	selected, preparing := s.isRecentPresetSelected(preset), s.standalone.isPreparing(preset.Model)
	agoLabel, fullTS := s.formatRecentStartedAgo(preset.LastStartedAt, compact)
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

	rowAttrs := []style.Attr{
		style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight),
		style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(rowR), style.MinHeight(54),
	}
	if selected {
		rowAttrs = append(rowAttrs, style.Background(t.Color.AccentSelection))
	} else {
		rowAttrs = append(rowAttrs, style.Hover(style.Background(t.Color.SurfaceHover)))
	}
	row := ui.Row().Key(info.rowKey).Style(rowAttrs...)
	if selected {
		accent := t.Color.Accent
		row.Draw(func(p *ui.Painter, r ui.Rect) {
			if barH := max(0, r.H-20); barH > 0 {
				p.Fill(ui.Rect{X: r.X + 2, Y: r.Y + 10, W: 3, H: barH}, accent, 1.5)
			}
		})
	}

	row.Children(func() {
		s.renderRecentServiceRowBody(info)
		renderRecentServiceAgo(info.agoLabel, info.fullTS, info.compact)
		s.renderRecentServiceRowActions(info)
	})
}

func (s *viewState) renderRecentServiceRowBody(info recentRowViewInfo) {
	c := ui.Current()
	t := design.TokensOf()
	preset := info.entry.preset
	body := ui.Row().Key("body-"+info.rowKey).Style(style.Grow(1), style.MinWidth(0), style.Overflow(style.ClipX), style.Align(style.Center), style.Gap(t.Space.Rel.Group)).
		Role(ui.RoleButton).Focusable().Label(tr("common.params") + " · " + info.bodyLabel).
		OnClick(func() {
			s.openServiceParamsDrawerForPreset(preset)
			s.notify()
		})
	refs := recentBodyTipRefs{titleWeight: pick(info.entry.modelAvailable, 700, 400)}
	titleNatW := c.ShapeText(info.displayTitle, style.Of(style.FontSize(t.Type.Body), style.FontWeight(style.Weight(refs.titleWeight))), 0).Width
	body.Children(func() {
		s.renderRecentServiceRowIcon(info.entry)
		vGrow(t.Space.Rel.Atomic, func() {
			refs.titleEl, refs.presetEl = s.renderRecentServiceTitleRow(info, refs.titleWeight, titleNatW)
			refs.tailEl, refs.tailText, refs.tailJoined = s.renderRecentMetadataRow(info.entry, info.agoLabel, info.compact)
		})
	})
	attachRecentBodyTooltips(body, info, refs)
}

func (s *viewState) renderRecentServiceRowIcon(entry recentServiceEntry) {
	t := design.TokensOf()
	if entry.modelAvailable {
		modelIconBox(s.modelIconHint(entry.preset.Model), 32, t.Radius.SM)
		return
	}
	iconAttrs := []style.Attr{
		style.Width(32), style.Height(32), style.Radius(t.Radius.SM), style.NoShrink(true),
		style.AlignSelf(style.Center), style.Background(t.Color.Sunken),
		style.Align(style.Center), style.Justify(style.Center),
	}
	if currentPreferences().HighContrast {
		iconAttrs = append(iconAttrs, style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault))
	}
	ui.Box().Style(iconAttrs...).Children(func() {
		renderBrandModelIcon(s.modelIconHint(entry.preset.Model), 20)
	})
}

func (s *viewState) renderRecentServiceTitleRow(info recentRowViewInfo, titleWeight int, titleNatW float32) (ui.Element, ui.Element) {
	t := design.TokensOf()
	var titleEl, presetEl ui.Element
	hWrap(t.Space.Rel.Tight, func() {
		titleEl = truncTextMiddleNoFocus(info.displayTitle, t.Type.Body, titleWeight,
			pick(info.entry.modelAvailable, t.Color.FgPrimary, t.Color.FgTertiary), false).
			Style(style.MinWidth(min(float32(140), titleNatW+2)), style.MaxWidth(style.Percent(100)))
		if info.entry.modelAvailable {
			s.enginePill(info.entry.preset.Engine)
		}
		if info.presetName != "" {
			presetEl = smBadge(info.presetName, design.StateNeutral, badgeOutline)
		}
		if info.entry.preset.LANAccess && info.entry.modelAvailable {
			smBadge(tr("common.lan"), design.StateWarning, badgeSoft)
		}
		if !info.entry.modelAvailable {
			smBadge(tr("services.recent.badge.model_missing"), design.StateNeutral, badgeOutline)
		}
	}).Style(style.MinWidth(0))
	return titleEl, presetEl
}

func attachRecentBodyTooltips(body ui.Element, info recentRowViewInfo, refs recentBodyTipRefs) {
	c := ui.Current()
	t := design.TokensOf()
	var bodyTips []string
	if isElementTextTruncated(refs.titleEl, info.displayTitle, info.entry.preset.Model, t.Type.Body, refs.titleWeight) {
		bodyTips = append(bodyTips, info.entry.preset.Model)
	}
	if info.presetName != "" && refs.presetEl.Valid() {
		presetNatW := c.ShapeText(info.presetName, style.FontSize(currentTheme().Rem(.86)), 0).Width
		if bw := refs.presetEl.LayoutBounds().W; bw > 0 && presetNatW > bw {
			bodyTips = append(bodyTips, info.presetName)
		}
	}
	if refs.tailJoined != "" && refs.tailEl.Valid() && isElementTextTruncated(refs.tailEl, refs.tailText, refs.tailJoined, t.Type.Caption, 400) {
		bodyTips = append(bodyTips, refs.tailJoined)
	}
	if len(bodyTips) > 0 {
		design.Tooltip(body, strings.Join(bodyTips, "\n"))
	}
}

func recentServiceAgoMinWidth() float32 {
	size := design.TokensOf().Type.Caption
	samples := []string{
		tr("services.recent.time.yesterday"),
		trf("common.time.minutes_ago", "count", 59),
		trf("common.time.hours_ago", "count", 23),
		trf("nodes.time.days_ago", "count", 29),
		"2026/12/31",
	}
	w := float32(68)
	for _, sample := range samples {
		w = max(w, tabularSampleWidth(sample, size, 400))
	}
	return w
}

func renderRecentServiceAgo(agoLabel, fullTS string, compact bool) {
	if compact || agoLabel == "" {
		return
	}
	agoMinW := recentServiceAgoMinWidth()
	ui.Box().Style(style.MinWidth(agoMinW), style.NoShrink(true), style.Align(style.End)).Children(func() {
		timeEl := mutedNum(agoLabel).Style(style.SingleLine(true))
		if fullTS != "" {
			design.Tooltip(timeEl, fullTS)
		}
	})
}

func (s *viewState) renderRecentServiceRowActions(info recentRowViewInfo) {
	t := design.TokensOf()
	preset := info.entry.preset
	design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
		removeLabel := tr(pick(info.presetName != "", "services.recent.action.delete_preset", "services.recent.action.remove"))
		removeAccessible := removeLabel + " · " + info.bodyLabel
		if !info.entry.modelAvailable {
			recentVisibleDangerIconButton(remixicon.Trash, removeLabel).Label(removeAccessible).
				OnClick(func() {
					s.requestDeleteRecentPreset(preset)
					s.notify()
				})
			return
		}
		cardDangerIconButton(remixicon.X, removeLabel).Label(removeAccessible).
			OnClick(func() {
				s.requestDeleteRecentPreset(preset)
				s.notify()
			})

		paramsLabel := tr("common.params")
		paramsBtn := cardGhostIconButton(remixicon.SlidersHorizontal, paramsLabel)
		if info.entry.memBlocked || info.selected {
			paramsBtn = recentEmphasizedParamsButton(paramsLabel, info.selected)
		}
		paramsBtn.Label(paramsLabel + " · " + preset.Model).
			OnClick(func() {
				s.openServiceParamsDrawerForPreset(preset)
				s.notify()
			})

		launchIcon := pick(info.entry.siblingRunning, remixicon.RotateCw, remixicon.Play)
		launchLabel := tr(pick(info.entry.siblingRunning, "services.recent.action.switch_restart", "common.start"))
		disabledReason := s.recentLaunchDisabledReason(info.entry, info.canLaunchBase, info.preparing)
		iconButtonWithTooltip(disabledReason, func() ui.Element {
			return cardPrimaryIconButton(launchIcon, pick(disabledReason == "", launchLabel, "")).
				Label(launchLabel + " · " + preset.Model).Disabled(!info.canLaunch)
		}).OnClick(func() {
			s.startFromPresetWithRestart(preset, pick(info.entry.siblingRunning, info.entry.runningSvc.ServiceID, ""))
			s.notify()
		})
	})
}

func (s *viewState) renderRecentMetadataRow(entry recentServiceEntry, agoLabel string, compact bool) (ui.Element, string, string) {
	t := design.TokensOf()
	var tailEl ui.Element
	var tailText, joined string
	hWrap(t.Space.Rel.Atomic, func() {
		s.renderRecentMetadataChips(entry)
		var tailColor style.Color
		joined, tailColor = recentMetadataTail(entry, agoLabel, compact)
		if joined != "" {
			tailText = "· " + joined
			tailEl = truncTextNoFocus(tailText, t.Type.Caption, 400, tailColor, true).Style(style.MaxWidth(style.Percent(100)))
		}
	}).Key("recent-meta-"+recentPresetUniqueID(entry.preset)).Style(style.MinWidth(0), sizeHeightTransition())
	return tailEl, tailText, joined
}

func (s *viewState) renderRecentMetadataChips(entry recentServiceEntry) {
	if ctx := formatContextTokens(entry.ctxSize); ctx != "" {
		recentMetaChip(ctx, false)
	}
	if !entry.modelAvailable {
		return
	}
	for _, chip := range s.recentPresetTuningChips(entry.family, entry.preset) {
		recentMetaChip(chip, false)
	}
	if entry.memBlocked {
		recentMetaChip(trf("services.recent.chip.memory_shortfall",
			"est", fmt.Sprintf("%.1f", entry.budget.EstimatedGB),
			"remaining", fmt.Sprintf("%.1f", entry.budget.RemainingGB)), true)
	} else if entry.budget.Known && entry.budget.EstimatedGB > 0 {
		recentMetaChip(trf("services.recent.chip.memory_est", "est", fmt.Sprintf("%.1f", entry.budget.EstimatedGB)), false)
	}
}

func recentMetadataTail(entry recentServiceEntry, agoLabel string, compact bool) (string, style.Color) {
	t := design.TokensOf()
	var tailParts []string
	tailColor := t.Color.FgSecondary
	switch {
	case !entry.modelAvailable:
		tailParts = appendNonEmpty(tailParts, strings.TrimSpace(entry.preset.Engine))
	case entry.siblingRunning:
		tailParts = append(tailParts, tr("services.recent.sibling_running"))
		tailColor = t.Color.Success.Fg
	case !entry.memBlocked:
		if entry.preset.Port > 0 {
			tailParts = append(tailParts, fmt.Sprintf(":%d", entry.preset.Port))
		} else if !compact {
			tailParts = append(tailParts, tr("services.recent.port_auto"))
		}
	}
	if compact && agoLabel != "" {
		tailParts = append(tailParts, agoLabel)
	}
	return strings.Join(tailParts, " · "), tailColor
}

func recentMetaChip(label string, danger bool) {
	t := design.TokensOf()
	bg := pick(danger, t.Color.Danger.SubtleBg, t.Color.Sunken)
	fg := pick(danger, t.Color.Danger.Fg, t.Color.FgSecondary)
	chipAttrs := []style.Attr{
		style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.MinWidth(0),
		style.AlignSelf(style.Center), style.Align(style.Center),
		style.MinHeight(max(float32(18), currentTheme().Rem(1.4))),
		style.Padding(0, t.Space.Inset.MicroX), style.Radius(t.Radius.XS), style.Background(bg),
	}
	if currentPreferences().HighContrast {
		chipAttrs = append(chipAttrs, style.BorderWidth(1), style.BorderColor(pick(danger, t.Color.Danger.Border, t.Color.BorderDefault)))
	}
	chip := ui.Row().Style(chipAttrs...)
	var txt ui.Element
	chip.Children(func() {
		txtAttrs := []style.Attr{style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(fg), style.MinWidth(0), style.SingleLine(true)}
		if danger {
			txtAttrs = append(txtAttrs, style.FontWeight(style.Bold))
		}
		txt = ui.Text(label).Style(txtAttrs...)
	})
	tooltipOnParentIfTruncated(chip, txt, label, t.Type.ShellLabel, pick(danger, 700, 400))
}

func recentEmphasizedParamsButton(label string, selected bool) ui.Element {
	t := design.TokensOf()
	border := pick(selected, t.Color.Accent.Alpha(.38), t.Color.BorderStrong)
	fg := pick(selected, t.Color.Accent, t.Color.FgPrimary)
	bg := pick(selected, t.Color.AccentSubtleBg, t.Color.Surface)
	return cardSquareIconButton(remixicon.SlidersHorizontal, label, cardSquareButtonStyle{
		iconSize: 14, bg: bg, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
		border: border, hoverBorder: t.Color.BorderStrong, pressedBorder: t.Color.BorderStrong,
		fg: fg, hoverFg: fg,
	})
}

func recentVisibleDangerIconButton(icon func() *ui.SVG, label string) ui.Element {
	c := ui.Current()
	t, theme := design.TokensOf(), c.Theme()
	danger := t.State.Danger
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: t.Color.Surface, hoverBg: theme.Surface.Mix(danger, .14), pressedBg: theme.Surface.Mix(danger, .24),
		border: t.Color.BorderDefault, hoverBorder: danger.Alpha(.48), pressedBorder: danger.Alpha(.68),
		fg: t.Color.FgSecondary, hoverFg: danger,
	})
}
