package pages

import (
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/icons/kubai"
)

func hasAnySweepAxisInput(values map[core.RunParamField]map[string]bool, custom map[core.RunParamField]string) bool {
	for _, picked := range values {
		for _, on := range picked {
			if on {
				return true
			}
		}
	}
	for _, raw := range custom {
		if strings.TrimSpace(raw) != "" {
			return true
		}
	}
	return false
}

func (s *viewState) renderSweepBundlePill() {
	t := tokens()
	text := trf("sweep.bundle.summary", "bundle", core.SweepBundle)
	pill := ui.Row().Style(style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedX), style.Radius(t.Radius.Full), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle)).Label(text)
	var txtEl ui.Element
	pill.Children(func() {
		design.Icon(kubai.SlidersHorizontal).Style(style.Width(13), style.Height(13), style.NoShrink(true), style.TextColor(t.Color.FgSecondary))
		txtEl = captionNum(text).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
	})
	studioTooltipIfTruncated(txtEl, text, text, t.Type.Caption, false)
}

func sweepCheckIndicatorSized(checked bool, boxSize, iconSize, rad float32) {
	t := tokens()
	if checked {
		fill := t.Color.Active.Solid
		ui.Box().Style(style.Width(boxSize), style.Height(boxSize), style.Radius(rad), style.NoShrink(true), style.Background(fill), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			design.Icon(kubai.Check).Style(style.Width(iconSize), style.Height(iconSize), style.TextColor(solidContrastFg(fill))).Role(ui.RoleNone)
		})
		return
	}
	ui.Box().Style(style.Width(boxSize), style.Height(boxSize), style.Radius(rad), style.NoShrink(true), style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(t.Color.BorderStrong))
}

func sweepCheckIndicator(checked bool) {
	sweepCheckIndicatorSized(checked, 15, 11, max(float32(4), tokens().Radius.SM-1))
}

func applySweepSelectableStyle(el ui.Element, selected bool, hoverBorder, defaultBorder style.Color) {
	c := ui.Current()
	t := tokens()
	if selected {
		scale := stateScale(stateActive)
		el.Style(
			style.Background(scale.SubtleBg),
			style.BorderWidth(1),
			style.BorderColor(pick(c.Preferences().HighContrast, scale.Solid, scale.Border)),
		)
		return
	}
	el.Style(
		style.Background(t.Color.Surface),
		style.BorderWidth(1),
		style.BorderColor(defaultBorder),
		style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(hoverBorder)),
		style.Pressed(style.Background(t.Color.SurfacePressed), style.BorderColor(t.Color.BorderStrong)),
	)
}

func sweepOptionChip(key, label string, checked *bool) {
	sweepOptionChipSig(key, label, bindSignal(checked, true))
}

func sweepOptionChipSig(key, label string, sig *ui.Signal[bool]) {
	t, scale := tokens(), stateScale(stateActive)
	checked := sig.Peek()
	chip := ui.CheckboxBase(sig).Key(key).Label(label).Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.MinHeight(28), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlX), style.Radius(t.Radius.Control))
	applySweepSelectableStyle(chip, checked, t.Color.BorderStrong, t.Color.BorderDefault)
	labelW := boldStableWidth(label, t.Type.Caption)
	chip.Children(func() {
		sweepCheckIndicatorSized(checked, 12, 9, 3)
		ui.Box().Style(style.MinWidth(labelW)).Children(func() {
			attrs := []style.Attr{style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(pick(checked, scale.Fg, t.Color.FgPrimary)), style.SingleLine(true)}
			if checked {
				attrs = append(attrs, style.FontWeight(style.Bold))
			}
			ui.Text(label).Style(attrs...)
		})
	})
}

func sweepSectionHeader(title string, leading, trailing func()) {
	t := tokens()
	hWrap(t.Space.Rel.Tight, func() {
		ui.Row().Style(style.Grow(1), style.MinWidth(120), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			if leading != nil {
				leading()
			}
			balancedText(title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0))
		})
		if trailing != nil {
			ui.Row().Style(style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(trailing)
		}
	}).Style(style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Background(t.Color.Surface.Alpha(.65)))
}

func sweepSectionFrame(key string) ui.Element {
	t := tokens()
	return ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Radius(t.Radius.Inset), style.Background(t.Color.Sunken.Alpha(.45)), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Overflow(style.Clip))
}

func sweepPlanExcludeDetail(status, reason string, estGB, availGB *float64) string {
	if status != core.SweepItemExcluded || reason == "" {
		return ""
	}
	detail := sweepExcludeLabelFor(reason)
	if estGB != nil && availGB != nil {
		est, avail := formatSweepMemoryPair(*estGB, *availGB)
		detail += " · " + trf("sweep.preview.memory", "estimated", est, "available", avail)
	}
	return detail
}

type sweepPreviewScrollKey struct{ key string }

func renderSweepPlanPreview(key, summary string, count int, rowFn func(i int)) {
	if count == 0 {
		return
	}
	t := tokens()
	ui.Column().Key(key).Style(style.Width(style.Fill), style.MinHeight(120), style.Radius(t.Radius.Inset), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Overflow(style.Clip), sizeHeightTransition()).
		Children(func() {
			hWrap(t.Space.Rel.Tight, func() {
				design.Icon(kubai.List).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgSecondary), style.NoShrink(true))
				ui.Text(tr("sweep.section.preview")).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.NoShrink(true), style.SingleLine(true))
				ui.Box().Style(style.Grow(1))
				prettyText(summary).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary))
			}).Style(style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Background(t.Color.Surface))
			cardDivider()
			previewHost := ui.Column().Key("sweep-preview-scroll-host-"+key).Style(style.Width(style.Fill), style.MaxHeight(220))
			var previewScroll *ui.ScrollState
			if slot := pageWindowState(sweepPreviewScrollKey{key: key}, ui.NewScrollState); slot != nil {
				previewScroll = *slot
			}
			if previewScroll == nil {
				previewScroll = ui.NewScrollState()
			}
			previewHost.Children(func() {
				sc := design.ScrollView(design.ScrollViewOptions{}).Key("sweep-preview-scroll-"+key).
					Style(style.Width(style.Fill), style.MaxHeight(220)).TrackScroll(previewScroll).Scrollbars(false)
				sc.Children(func() {
					vStack(t.Space.Rel.Atomic, func() {
						for i := range count {
							rowFn(i)
						}
					}).Style(style.Padding(t.Space.Inset.ControlY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.ControlY, t.Space.Inset.NestedY))
				})
				design.RenderOverlayScrollbars(previewHost, sc, design.OverlayScrollbarOptions{
					Key:          "sweep-preview-" + key,
					Scroll:       previewScroll,
					Vertical:     true,
					HitZoneWidth: scrollbarGutter,
					SurfaceColor: t.Color.Sunken,
				})
			})
		})
}
