package pages

import (
	"fmt"
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func card(c *ui.Context, title string, fn func()) {
	t := tokens(c)
	col := applyMaterial(c, ui.Column(c).MinWidth(0).Gap(t.Space.Rel.Group).Padding(t.Card.PaddingY, t.Card.PaddingX), materialCard)
	innerW := max(float32(200), containerWidth(c, col, 0)-t.Card.PaddingX*2-2)
	col.Children(func() {
		heading(c, title, 2)
		withContainerWidthHint(c, innerW, fn)
	})
}

func statusBadge(c *ui.Context, label string, color ui.Color) ui.Element {
	theme := c.Theme()
	t := tokens(c)
	background, foreground := badgeSurfaceColors(theme, color)
	borderColor := ui.Color{}
	if c.Preferences().HighContrast {
		background = theme.Surface
		borderColor = color
	}
	el := ui.Box(c).Shrink(0).MaxWidthPercent(100).MinWidth(0).AlignSelf(ui.Start).AlignItems(ui.Center).Justify(ui.Center).
		Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX).Radius(t.Radius.Full).
		Background(background).Border(1, borderColor).Label(label)
	var txtEl ui.Element
	el.Children(func() {
		txtEl = ui.Text(c, label).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(foreground).MinWidth(0).SingleLine()
	})
	tooltipOnParentIfTruncated(c, el, txtEl, label, t.Type.Caption, 400)
	return el
}

func solidContrastFg(solid ui.Color) ui.Color {
	lum := 0.2126*float64(solid.R) + 0.7152*float64(solid.G) + 0.0722*float64(solid.B)
	if lum > 152 {
		return ui.Hex("#111827")
	}
	return ui.Hex("#ffffff")
}

func badgeSurfaceColors(t *ui.Theme, tint ui.Color) (background, foreground ui.Color) {
	return t.Surface.Mix(tint, .12), tint.Mix(t.Text, .3)
}

type phaseProgressOptions struct {
	Labels   []string
	Current  int
	RowLabel string
	Failed   bool
}

func phaseProgress(c *ui.Context, o phaseProgressOptions) {
	t := tokens(c)
	row := ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Label(o.RowLabel)
	showConnectors := !compactForWidth(c, containerWidth(c, row, 0), 500)
	row.Children(func() {
		for i, label := range o.Labels {
			if i > 0 && showConnectors {
				renderPhaseConnector(c, i <= o.Current)
			}
			renderPhaseStep(c, o, i, label)
		}
	})
}

func renderPhaseConnector(c *ui.Context, completed bool) {
	t := tokens(c)
	lineColor := t.Color.BorderDefault
	if completed {
		lineColor = t.Color.Success.Solid.Alpha(.55)
	}
	ui.Box(c).Height(2).MinWidth(10).MaxWidth(28).Grow(1).Radius(t.Radius.Full).Background(lineColor)
}

func renderPhaseStep(c *ui.Context, o phaseProgressOptions, i int, label string) {
	t := tokens(c)
	stepNum := fmt.Sprintf("%d", i+1)
	labelW := boldStableWidth(c, label, t.Type.Caption)
	switch {
	case i < o.Current:
		renderCompletedPhaseStep(c, label, labelW)
	case i == o.Current:
		renderActivePhaseStep(c, o.Failed, stepNum, label, labelW)
	default:
		renderPendingPhaseStep(c, stepNum, label, labelW)
	}
}

func renderCompletedPhaseStep(c *ui.Context, label string, labelW float32) {
	t := tokens(c)
	ui.Row(c).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
		Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX, t.Space.Inset.MicroY, t.Space.Inset.MicroY).Radius(t.Radius.Full).Border(1, ui.Color{}).Children(func() {
		ui.Box(c).Size(20, 20).Radius(t.Radius.Full).Shrink(0).
			Background(t.Color.Success.SubtleBg).Border(1, t.Color.Success.Border).
			AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			components.Icon(c, remixicon.Check).Size(12, 12).TextColor(t.Color.Success.Fg)
		})
		ui.Box(c).MinWidth(labelW).Children(func() {
			ui.Text(c, label).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).SingleLine()
		})
	})
}

func renderActivePhaseStep(c *ui.Context, failed bool, stepNum, label string, labelW float32) {
	t := tokens(c)
	stepFontSize := c.Theme().Rem(.86)
	scale := t.Color.Active
	if failed {
		scale = t.Color.Danger
	}
	pill := ui.Row(c).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
		Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX, t.Space.Inset.MicroY, t.Space.Inset.MicroY).Radius(t.Radius.Full).
		Background(scale.SubtleBg).Border(1, scale.Border).
		Description(trf(c, "common.phase.current", "label", label))
	pill.Children(func() {
		if failed {
			ui.Box(c).Size(20, 20).Radius(t.Radius.Full).Shrink(0).
				Background(scale.Solid).Border(1, ui.Color{}).
				AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				ui.Text(c, stepNum).Bold().FontSize(stepFontSize).FontFeatures("tnum").TextColor(solidContrastFg(scale.Solid)).SingleLine()
			})
		} else {
			ui.Box(c).Size(20, 20).Radius(t.Radius.Full).Shrink(0).
				Background(scale.SubtleBg).Border(1, scale.Border).
				AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				dotLoader(c, dots.PatternSpinner, 14, scale.Fg, "")
			})
		}
		ui.Box(c).MinWidth(labelW).Children(func() {
			ui.Text(c, label).Bold().FontSize(t.Type.Caption).TextColor(scale.Fg).SingleLine()
		})
	})
}

func renderPendingPhaseStep(c *ui.Context, stepNum, label string, labelW float32) {
	t := tokens(c)
	stepFontSize := c.Theme().Rem(.86)
	ui.Row(c).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
		Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX, t.Space.Inset.MicroY, t.Space.Inset.MicroY).Radius(t.Radius.Full).Border(1, ui.Color{}).Children(func() {
		ui.Box(c).Size(20, 20).Radius(t.Radius.Full).Shrink(0).
			Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle).
			AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			ui.Text(c, stepNum).FontSize(stepFontSize).FontFeatures("tnum").TextColor(t.Color.FgTertiary).SingleLine()
		})
		ui.Box(c).MinWidth(labelW).Children(func() {
			ui.Text(c, label).FontSize(t.Type.Caption).TextColor(t.Color.FgTertiary).SingleLine()
		})
	})
}

func metricCard(c *ui.Context, label, value, detail, note string) {
	t := tokens(c)
	box := applyMaterial(c, ui.Column(c).MinWidth(0).Gap(t.Metric.Gap).Padding(t.Metric.PaddingY, t.Metric.PaddingX), materialCard)
	fallbackW := min(float32(240), estimatedContentWidth(c))
	valSize := fitMetricScale(c, []string{value}, t.Type.MetricLarge, 700, max(float32(100), containerWidth(c, box, fallbackW)-t.Metric.PaddingX*2))
	box.Children(func() {
		ui.Text(c, label).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		ui.Text(c, value).Bold().FontSize(valSize).FontFeatures("tnum").Selectable()
		if detail != "" {
			prettyText(c, detail).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		}
		if note != "" {
			prettyText(c, note).FontSize(t.Type.Caption).TextColor(t.Color.FgTertiary)
		}
	})
}

func selectField[T comparable](c *ui.Context, name, description string, selected *T, options []components.NativeSelectOption[T]) {
	studioSelectField(c, studioSelectFieldSpec[T]{Name: name, Description: description, Selected: selected, Options: options})
}

func renderDisabledSelectControl(c *ui.Context, name, placeholder string) {
	t := tokens(c)
	ui.Box(c).FillWidth().Disabled(true).Children(func() {
		empty := ""
		parts := studioSelect(c, &empty)
		var txt ui.Element
		parts.Trigger.
			Disabled(true).
			FillWidth().MinWidth(0).
			Label(name).Value(placeholder).
			Children(func() {
				txt = components.Text(c, placeholder).TextColor(t.Color.FgSecondary).MinWidth(0).SingleLine()
			})
		tooltipOnParentIfTruncated(c, parts.Trigger, txt, placeholder, t.Type.Body, 400)
	})
}

func disabledSelectField(c *ui.Context, name, description, placeholder string) {
	f := ui.Field(c, name, func() { renderDisabledSelectControl(c, name, placeholder) })
	if description != "" {
		f.Description(description)
	}
}

func disabledSelectFieldStableHint(c *ui.Context, name, description, placeholder string) {
	t := tokens(c)
	var msgEl ui.Element
	f := ui.Field(c, name, func() {
		ui.Column(c).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
			renderDisabledSelectControl(c, name, placeholder)
			msgEl = stableFieldMessageSlot(c, description, "")
		})
	})
	if description != "" && msgEl.Valid() {
		f.DescribedBy(msgEl)
	}
}

func applySegmentedItemBg(c *ui.Context, item ui.Element, active, disabled bool) {
	t := tokens(c)
	if active {
		border := t.Color.BorderSubtle
		if c.Preferences().HighContrast {
			border = stateColor(c, stateActive)
		}
		applyShadow(item.Background(t.Color.Surface).Border(1, border), t.Elevation.XS)
		return
	}
	applyHoverPressBg(item, ui.Color{}, t.Color.Surface.Alpha(.6), t.Color.SurfacePressed, disabled).Border(1, ui.Color{})
}

func styleSegmentedItem(c *ui.Context, item ui.Element, label string, active, disabled bool, segHeight, itemRadius float32) {
	t := tokens(c)
	numOpt := hasDigit(label)
	span := ui.Span{Text: label, Size: t.Type.Body, Weight: 600}
	if numOpt {
		span.Features = "tnum"
	}
	boldW, _ := c.MeasureText(0, span)
	item.Shrink(0).AlignItems(ui.Center).Justify(ui.Center).
		MinWidth(float32(math.Ceil(float64(boldW)))+t.Space.Inset.ControlX*2+2).
		MinHeight(segHeight).Padding(0, t.Space.Inset.ControlX).Radius(itemRadius).
		Label(label).Disabled(disabled)
	applySegmentedItemBg(c, item, active, disabled)
	item.Children(func() {
		txt := ui.Text(c, label).SingleLine()
		if numOpt {
			txt.FontFeatures("tnum")
		}
		if active {
			txt.FontWeight(600).TextColor(t.Color.FgPrimary)
		} else {
			txt.FontWeight(500).TextColor(t.Color.FgSecondary)
		}
	})
}

func segmentedControl[T comparable](c *ui.Context, name string, selected *T, options []components.NativeSelectOption[T]) ui.Element {
	if len(options) == 0 {
		return ui.Element{}
	}
	t := tokens(c)
	idx := 0
	for i, option := range options {
		if option.Value == *selected {
			idx = i
			break
		}
	}
	var trackEl, activeEl ui.Element
	stripHost := horizontalFadeStrip(c, "seg-"+name, fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true}, func() {
		seg := ui.SegmentedBase(c, &idx, len(options))
		trackEl = seg.Track
		trackRadius, trackPad := t.Radius.Floating, t.Space.Inset.ControlY
		itemRadius := concentricRadius(trackRadius, trackPad)
		segHeight := max(float32(20), t.Control.MD-trackPad*2-2)
		seg.Track.Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
			MinHeight(t.Control.MD).Padding(trackPad).Radius(trackRadius).
			Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle).Label(name).
			Children(func() {
				for i, option := range options {
					segEl := seg.Segment(i)
					styleSegmentedItem(c, segEl, option.Label, i == idx, option.Disabled, segHeight, itemRadius)
					if i == idx {
						activeEl = segEl
					}
				}
			})
		if seg.Track.Changed() && idx >= 0 && idx < len(options) && !options[idx].Disabled {
			*selected = options[idx].Value
		}
	})
	ensureSelectedVisible(c, stripHost, trackEl, activeEl, "seg-last", idx)
	return stripHost
}

func segmentedField[T comparable](c *ui.Context, name, description string, selected *T, options []components.NativeSelectOption[T]) {
	if len(options) == 0 {
		return
	}
	f := ui.Field(c, name, func() {
		segmentedControl(c, name, selected, options).AlignSelf(ui.Start)
	})
	if description != "" {
		f.Description(description)
	}
}

func segmentedFieldStableHint[T comparable](c *ui.Context, name, description string, selected *T, options []components.NativeSelectOption[T]) {
	if len(options) == 0 {
		return
	}
	t := tokens(c)
	var msgEl ui.Element
	f := ui.Field(c, name, func() {
		ui.Column(c).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
			segmentedControl(c, name, selected, options).AlignSelf(ui.Start)
			msgEl = stableFieldMessageSlot(c, description, "")
		})
	})
	if description != "" && msgEl.Valid() {
		f.DescribedBy(msgEl)
	}
}

type popoverMotion struct {
	kind  motionKind
	width float32
}

func studioPopover(c *ui.Context, anchor ui.Element, open *bool, motion popoverMotion, build func(panel ui.Element)) ui.Element {
	t := tokens(c)
	if open != nil && *open {
		suppressTooltipFor(c, anchor)
	}
	return ui.PopoverBase(c, anchor, open, func(panel ui.Element) {
		applyMaterial(c, panel.Lang(uiLang(c)).Column().Padding(t.Card.Padding).Gap(t.Space.Rel.Group).
			Margin(t.Space.Rel.Tight, 0, 0, 0).TextColor(t.Color.FgPrimary).Clip().
			AttachEdgeMargin(t.Space.Rel.Group), materialFloating).
			Radius(t.Radius.Surface)
		if k := ui.Local(panel, "motion.kind", func() motionKind { return motion.kind }); k != nil {
			*k = motion.kind
		}
		if pw := ui.Local(panel, "motion.width", func() float32 { return motion.width }); pw != nil {
			*pw = motion.width
		}
		if build != nil {
			build(panel)
		}
		attachedEntrance(c, panel, motion.kind, motion.width)
	})
}

func popoverBody(c *ui.Context, panel ui.Element, fn func()) {
	t := tokens(c)
	kind := motionMenu
	if k := ui.Local(panel, "motion.kind", func() motionKind { return motionMenu }); k != nil {
		kind = *k
	}
	popW := panel.LayoutBounds().W
	if popW <= 0 {
		if pw := ui.Local(panel, "motion.width", func() float32 { return 0 }); pw != nil {
			popW = *pw
		}
	}
	innerW := float32(0)
	if popW > 0 {
		innerW = max(float32(160), popW-t.Card.Padding*2-2)
	}
	side := attachedSide(panel)
	var x, y float32
	if kind == motionSubmenu && side.DX != 0 {
		x = -side.DX * 8
	} else {
		y = -side.DY * 6
	}
	panel.Children(func() {
		body := ui.Column(c).FillWidth().Grow(1).MinHeight(0).Gap(t.Space.Rel.Group)
		contentEntrance(c, body, kind, x, y)
		body.Children(func() {
			withContainerWidthHint(c, innerW, fn)
		})
	})
}
