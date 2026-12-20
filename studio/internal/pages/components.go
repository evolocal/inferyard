package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"math"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func card(title string, fn func()) {
	t := design.TokensOf()
	col := design.ApplyMaterial(ui.Column().Style(s.MinWidth(0), s.Gap(t.Space.Rel.Group), s.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard)
	innerW := max(float32(200), containerWidth(col, 0)-t.Card.PaddingX*2-2)
	col.Children(func() {
		heading(title, 2)
		withContainerWidthHint(innerW, fn)
	})
}

func statusBadge(label string, color s.Color) ui.Element {
	theme := currentTheme()
	t := design.TokensOf()
	background, foreground := badgeSurfaceColors(theme, color)
	borderColor := s.Transparent
	if currentPreferences().HighContrast {
		background = s.Palette.Surface
		borderColor = color
	}
	el := ui.Box().Style(s.NoShrink(true), s.MaxWidth(s.Percent(100)), s.MinWidth(0), s.AlignSelf(s.Start), s.Align(s.Center), s.Justify(s.Center), s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), s.Radius(t.Radius.Full), s.Background(background), s.BorderWidth(1), s.BorderColor(borderColor)).Label(label)
	var txtEl ui.Element
	el.Children(func() {
		txtEl = ui.Text(label).Style(s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), s.TextColor(foreground), s.MinWidth(0), s.SingleLine(true))
	})
	tooltipOnParentIfTruncated(el, txtEl, label, t.Type.Caption, 400)
	return el
}

func solidContrastFg(solid s.Color) s.Color {
	lum := 0.2126*float64(solid.R) + 0.7152*float64(solid.G) + 0.0722*float64(solid.B)
	if lum > 152 {
		return s.Hex("#111827")
	}
	return s.Hex("#ffffff")
}

func badgeSurfaceColors(t *ui.Theme, tint s.Color) (background, foreground s.Color) {
	return t.Surface.Mix(tint, .12), tint.Mix(t.Text, .3)
}

type phaseProgressOptions struct {
	Labels   []string
	Current  int
	RowLabel string
	Failed   bool
}

func phaseProgress(o phaseProgressOptions) {
	t := design.TokensOf()
	row := ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)).Label(o.RowLabel)
	showConnectors := !compactForWidth(containerWidth(row, 0), 500)
	row.Children(func() {
		for i, label := range o.Labels {
			if i > 0 && showConnectors {
				renderPhaseConnector(i <= o.Current)
			}
			renderPhaseStep(o, i, label)
		}
	})
}

func renderPhaseConnector(completed bool) {
	t := design.TokensOf()
	lineColor := t.Color.BorderDefault
	if completed {
		lineColor = t.Color.Success.Solid.Alpha(.55)
	}
	ui.Box().Style(s.Height(2), s.MinWidth(10), s.MaxWidth(28), s.Grow(1), s.Radius(t.Radius.Full), s.Background(lineColor))
}

func renderPhaseStep(o phaseProgressOptions, i int, label string) {
	t := design.TokensOf()
	stepNum := fmt.Sprintf("%d", i+1)
	labelW := boldStableWidth(label, t.Type.Caption)
	switch {
	case i < o.Current:
		renderCompletedPhaseStep(label, labelW)
	case i == o.Current:
		renderActivePhaseStep(o.Failed, stepNum, label, labelW)
	default:
		renderPendingPhaseStep(stepNum, label, labelW)
	}
}

func renderCompletedPhaseStep(label string, labelW float32) {
	t := design.TokensOf()
	ui.Row().Style(s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX, t.Space.Inset.MicroY, t.Space.Inset.MicroY), s.Radius(t.Radius.Full), s.BorderWidth(1), s.BorderColor(s.Transparent)).Children(func() {
		ui.Box().Style(s.Width(20), s.Height(20), s.Radius(t.Radius.Full), s.NoShrink(true), s.Background(t.Color.Success.SubtleBg), s.BorderWidth(1), s.BorderColor(t.Color.Success.Border), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
			design.Icon(remixicon.Check).Style(s.Width(12), s.Height(12), s.TextColor(t.Color.Success.Fg))
		})
		ui.Box().Style(s.MinWidth(labelW)).Children(func() {
			ui.Text(label).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgPrimary), s.SingleLine(true))
		})
	})
}

func renderActivePhaseStep(failed bool, stepNum, label string, labelW float32) {
	t := design.TokensOf()
	stepFontSize := currentTheme().Rem(.86)
	scale := t.Color.Active
	if failed {
		scale = t.Color.Danger
	}
	pill := ui.Row().Style(s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX, t.Space.Inset.MicroY, t.Space.Inset.MicroY), s.Radius(t.Radius.Full), s.Background(scale.SubtleBg), s.BorderWidth(1), s.BorderColor(scale.Border)).
		Description(trf("common.phase.current", "label", label))
	pill.Children(func() {
		if failed {
			ui.Box().Style(s.Width(20), s.Height(20), s.Radius(t.Radius.Full), s.NoShrink(true), s.Background(scale.Solid), s.BorderWidth(1), s.BorderColor(s.Transparent), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				ui.Text(stepNum).Style(s.FontWeight(s.Bold), s.FontSize(stepFontSize), s.FontFeatures("tnum"), s.TextColor(solidContrastFg(scale.Solid)), s.SingleLine(true))
			})
		} else {
			ui.Box().Style(s.Width(20), s.Height(20), s.Radius(t.Radius.Full), s.NoShrink(true), s.Background(scale.SubtleBg), s.BorderWidth(1), s.BorderColor(scale.Border), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				design.DotLoader(dots.PatternSpinner, 14, scale.Fg, "")
			})
		}
		ui.Box().Style(s.MinWidth(labelW)).Children(func() {
			ui.Text(label).Style(s.FontWeight(s.Bold), s.FontSize(t.Type.Caption), s.TextColor(scale.Fg), s.SingleLine(true))
		})
	})
}

func renderPendingPhaseStep(stepNum, label string, labelW float32) {
	t := design.TokensOf()
	stepFontSize := currentTheme().Rem(.86)
	ui.Row().Style(s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX, t.Space.Inset.MicroY, t.Space.Inset.MicroY), s.Radius(t.Radius.Full), s.BorderWidth(1), s.BorderColor(s.Transparent)).Children(func() {
		ui.Box().Style(s.Width(20), s.Height(20), s.Radius(t.Radius.Full), s.NoShrink(true), s.Background(t.Color.Sunken), s.BorderWidth(1), s.BorderColor(t.Color.BorderSubtle), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
			ui.Text(stepNum).Style(s.FontSize(stepFontSize), s.FontFeatures("tnum"), s.TextColor(t.Color.FgTertiary), s.SingleLine(true))
		})
		ui.Box().Style(s.MinWidth(labelW)).Children(func() {
			ui.Text(label).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgTertiary), s.SingleLine(true))
		})
	})
}

func metricCard(label, value, detail, note string) {
	t := design.TokensOf()
	box := design.ApplyMaterial(ui.Column().Style(s.MinWidth(0), s.Gap(t.Metric.Gap), s.Padding(t.Metric.PaddingY, t.Metric.PaddingX)), design.MaterialCard)
	fallbackW := min(float32(240), estimatedContentWidth())
	valSize := fitMetricScale([]string{value}, t.Type.MetricLarge, 700, max(float32(100), containerWidth(box, fallbackW)-t.Metric.PaddingX*2))
	box.Children(func() {
		ui.Text(label).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary))
		ui.Text(value).Style(s.FontWeight(s.Bold), s.FontSize(valSize), s.FontFeatures("tnum")).Selectable()
		if detail != "" {
			prettyText(detail).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary))
		}
		if note != "" {
			prettyText(note).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgTertiary))
		}
	})
}

func selectField[T comparable](name, description string, selected *T, options []design.NativeSelectOption[T]) {
	studioSelectField(studioSelectFieldSpec[T]{Name: name, Description: description, Selected: selected, Options: options})
}

func renderDisabledSelectControl(name, placeholder string) {
	t := design.TokensOf()
	ui.Box().Style(s.Width(s.Fill)).Disabled(true).Children(func() {
		empty := ""
		parts := studioSelect(&empty)
		var txt ui.Element
		parts.Trigger.
			Style(s.Width(s.Fill), s.MinWidth(0)).
			Disabled(true).
			Label(name).Value(placeholder).
			Children(func() {
				txt = design.Text(placeholder).Style(s.TextColor(t.Color.FgSecondary), s.MinWidth(0), s.SingleLine(true))
			})
		tooltipOnParentIfTruncated(parts.Trigger, txt, placeholder, t.Type.Body, 400)
	})
}

func disabledSelectField(name, description, placeholder string) {
	f := ui.Field(name, func() { renderDisabledSelectControl(name, placeholder) })
	if description != "" {
		f.Description(description)
	}
}

func disabledSelectFieldStableHint(name, description, placeholder string) {
	t := design.TokensOf()
	var msgEl ui.Element
	f := ui.Field(name, func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(t.Space.Rel.Atomic)).Children(func() {
			renderDisabledSelectControl(name, placeholder)
			msgEl = stableFieldMessageSlot(description, "")
		})
	})
	if description != "" && msgEl.Valid() {
		f.DescribedBy(msgEl)
	}
}

func applySegmentedItemBg(item ui.Element, active, disabled bool) {
	t := design.TokensOf()
	border := t.Color.BorderSubtle
	if currentPreferences().HighContrast {
		border = design.TokensOf().State.ForKind(design.StateActive)
	}
	activeShadow := s.BoxShadow{}
	if t.Elevation.XS.Color.IsSet() && t.Elevation.XS.Color.A > 0 {
		activeShadow = s.BoxShadow{
			X: t.Elevation.XS.X, Y: t.Elevation.XS.Y,
			Blur: t.Elevation.XS.Blur, Spread: t.Elevation.XS.Spread,
			Color: t.Elevation.XS.Color,
		}
	}
	checkedStyle := s.Checked(
		s.Background(t.Color.Surface),
		s.BorderWidth(1),
		s.BorderColor(border),
		s.Shadow(activeShadow),
	)
	applyHoverPressBg(item, s.Transparent, t.Color.Surface.Alpha(.6), t.Color.SurfacePressed, disabled).
		Style(s.BorderWidth(1), s.BorderColor(s.Transparent), checkedStyle)
}

func styleSegmentedItem(item ui.Element, label string, active, disabled bool, segHeight, itemRadius float32) {
	t := design.TokensOf()
	numOpt := hasDigit(label)
	boldW := cachedMeasureTextWidth(label, t.Type.Body, 600, numOpt)
	item.Style(
		s.NoShrink(true),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.MinWidth(float32(math.Ceil(float64(boldW)))+t.Space.Inset.ControlX*2+2),
		s.MinHeight(segHeight),
		s.Padding(0, t.Space.Inset.ControlX),
		s.Radius(itemRadius),
		s.FontWeight(500),
		s.TextColor(t.Color.FgSecondary),
		s.Checked(s.FontWeight(600), s.TextColor(t.Color.FgPrimary)),
	).Label(label).Disabled(disabled)
	applySegmentedItemBg(item, active, disabled)
	item.Children(func() {
		attrs := []s.Attr{s.SingleLine(true)}
		if numOpt {
			attrs = append(attrs, s.FontFeatures("tnum"))
		}
		ui.Text(label).Style(attrs...)
	})
}

func segmentedControl[T comparable](name string, selected *T, options []design.NativeSelectOption[T]) ui.Element {
	if len(options) == 0 {
		return ui.Element{}
	}
	t := design.TokensOf()
	selSig := bindSignal(selected, true)
	indexFor := func(val T) int {
		for i, option := range options {
			if option.Value == val {
				return i
			}
		}
		return 0
	}
	idx := indexFor(selSig.Peek())
	idxSig := ui.NewSignal(idx)
	watchChanges(selSig.Get, func(val, _ T) {
		if next := indexFor(val); idxSig.Peek() != next {
			idxSig.Set(next)
		}
	})
	watchChanges(idxSig.Get, func(i, _ int) {
		if i >= 0 && i < len(options) && !options[i].Disabled {
			if selSig.Peek() != options[i].Value {
				selSig.Set(options[i].Value)
			}
		}
	})
	var trackEl, activeEl ui.Element
	stripHost := horizontalFadeStrip("seg-"+name, fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true}, func() {
		seg := ui.SegmentedBase(idxSig)
		trackEl = seg.Group
		trackRadius, trackPad := t.Radius.Floating, t.Space.Inset.ControlY
		itemRadius := design.ConcentricRadius(trackRadius, trackPad)
		segHeight := max(float32(20), t.Control.MD-trackPad*2-2)
		trackBorder := s.Transparent
		if currentPreferences().HighContrast {
			trackBorder = t.Color.BorderStrong
		}
		seg.Group.Style(
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(t.Space.Rel.Atomic),
			s.MinHeight(t.Control.MD),
			s.Padding(trackPad),
			s.Radius(trackRadius),
			s.Background(t.Color.Sunken),
			s.BorderWidth(1),
			s.BorderColor(trackBorder),
		).Label(name).Children(func() {
			for i, option := range options {
				segEl := seg.Segment()
				styleSegmentedItem(segEl, option.Label, i == idx, option.Disabled, segHeight, itemRadius)
				if i == idx {
					activeEl = segEl
				}
			}
		})
	})
	ensureSelectedVisible(stripHost, trackEl, activeEl, "seg-last", idx)
	return stripHost
}

func segmentedField[T comparable](name, description string, selected *T, options []design.NativeSelectOption[T]) {
	if len(options) == 0 {
		return
	}
	f := ui.Field(name, func() {
		segmentedControl(name, selected, options).Style(s.AlignSelf(s.Start))
	})
	if description != "" {
		f.Description(description)
	}
}

func segmentedFieldStableHint[T comparable](name, description string, selected *T, options []design.NativeSelectOption[T]) {
	if len(options) == 0 {
		return
	}
	t := design.TokensOf()
	var msgEl ui.Element
	f := ui.Field(name, func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(t.Space.Rel.Atomic)).Children(func() {
			segmentedControl(name, selected, options).Style(s.AlignSelf(s.Start))
			msgEl = stableFieldMessageSlot(description, "")
		})
	})
	if description != "" && msgEl.Valid() {
		f.DescribedBy(msgEl)
	}
}

type popoverMotion struct {
	kind  design.MotionKind
	width float32
}

type popoverPanelMeta struct {
	motion       popoverMotion
	animateEnter bool
}

type popoverOpenKey struct{ owner any }

type popoverOpenState struct {
	shown       bool
	activePanel ui.Element
}

func popoverMotionStore() *map[ui.Element]popoverPanelMeta {
	return pageWindowState("pages.popover_motion", func() map[ui.Element]popoverPanelMeta { return map[ui.Element]popoverPanelMeta{} })
}

func applyPopoverExitTransition(panel ui.Element, kind design.MotionKind) {
	if !panel.Valid() {
		return
	}
	side := design.AttachedSide(panel)
	exitAttrs := []s.Attr{s.Opacity(0), s.Scale(0.96)}
	if kind == design.MotionSubmenu && side.DX != 0 {
		exitAttrs = append(exitAttrs, s.X(-side.DX*4))
	} else {
		exitAttrs = append(exitAttrs, s.Y(-pick(side.DY == 0, float32(1), side.DY)*4))
	}
	panel.Style(design.ExitTransition(kind, exitAttrs...))
}

func studioPopover(anchor ui.Element, open *bool, motion popoverMotion, build func(panel ui.Element), place ...ui.Placement) {
	studioPopoverKeyed(anchor, open, bindSignal(open, true), motion, build, place...)
}

func studioPopoverSig(anchor ui.Element, open *ui.Signal[bool], motion popoverMotion, build func(panel ui.Element), place ...ui.Placement) {
	studioPopoverKeyed(anchor, open, open, motion, build, place...)
}

func studioPopoverKeyed(anchor ui.Element, owner any, open *ui.Signal[bool], motion popoverMotion, build func(panel ui.Element), place ...ui.Placement) {
	if open == nil {
		return
	}
	t := design.TokensOf()
	st := pageWindowState(popoverOpenKey{owner: owner}, func() popoverOpenState { return popoverOpenState{} })
	if st != nil {
		reset := func() { st.shown, st.activePanel = false, ui.Element{} }
		if !open.Peek() {
			reset()
		}
		ui.Watch(open.Get, func(v, _ bool) {
			if !v {
				reset()
			}
		})
	}
	ui.Effect(func() {
		if open.Get() {
			design.SuppressTooltipFor(anchor)
		}
	})
	pl := ui.Placement{EdgeMargin: t.Space.Rel.Group}
	if len(place) > 0 {
		pl = place[0]
		if pl.EdgeMargin == 0 {
			pl.EdgeMargin = t.Space.Rel.Group
		}
	}
	ui.PopoverBase(anchor, open, func(panel ui.Element) {
		animateEnter := true
		if st != nil {
			prev := st.activePanel
			sameFlushReopen := st.shown && prev.Valid() && prev != panel && prev.LayoutBounds() == (ui.Rect{})
			animateEnter = !st.shown || sameFlushReopen
			if prev.Valid() && prev != panel {
				prev.Style(ui.Animate(nil))
			}
			st.shown, st.activePanel = true, panel
			ui.OnCleanup(func() {
				if st.activePanel == panel {
					st.activePanel = ui.Element{}
				}
			})
		}
		design.ApplyMaterial(
			panel.Lang(uiLang()).Style(s.Direction(s.Vertical), s.Padding(t.Card.Padding), s.Gap(t.Space.Rel.Group), s.Margin(t.Space.Rel.Tight, 0, 0, 0), s.TextColor(t.Color.FgPrimary), s.Overflow(s.Clip)),
			design.MaterialFloating,
		).Style(s.Radius(t.Radius.Surface))
		if store := popoverMotionStore(); store != nil {
			(*store)[panel] = popoverPanelMeta{motion: motion, animateEnter: animateEnter}
			ui.OnCleanup(func() { delete(*store, panel) })
		}
		if build != nil {
			build(panel)
		}
		if animateEnter {
			design.AttachedEntrance(panel, motion.kind, motion.width)
		} else {
			applyPopoverExitTransition(panel, motion.kind)
		}
	}, pl)
	// Registered after ui.PopoverBase so outer Dynamic disposal strips the
	// active panel's exit transition before PopoverBase pops the layer on
	// live rebuilds, while preserving exit animations on real close.
	ui.Effect(func() {
		ui.OnCleanup(func() {
			if open.Peek() && st != nil && st.activePanel.Valid() {
				st.activePanel.Style(ui.Animate(nil))
			}
		})
	})
}

func popoverBody(panel ui.Element, fn func()) {
	t := design.TokensOf()
	kind, motionWidth, animateEnter := design.MotionMenu, float32(0), true
	if store := popoverMotionStore(); store != nil {
		if m, ok := (*store)[panel]; ok {
			kind, motionWidth, animateEnter = m.motion.kind, m.motion.width, m.animateEnter
		}
	}
	popW := panel.LayoutBounds().W
	if popW <= 0 {
		popW = motionWidth
	}
	innerW := float32(0)
	if popW > 0 {
		innerW = max(float32(160), popW-t.Card.Padding*2-2)
	}
	side := design.AttachedSide(panel)
	var x, y float32
	if kind == design.MotionSubmenu && side.DX != 0 {
		x = -side.DX * 8
	} else {
		y = -side.DY * 6
	}
	panel.Children(func() {
		body := ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.Gap(t.Space.Rel.Group))
		if animateEnter {
			design.ContentEntrance(body, kind, x, y)
		}
		body.Children(func() { withContainerWidthHint(innerW, fn) })
	})
}
