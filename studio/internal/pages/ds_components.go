package pages

import (
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type badgeStyle int

const (
	badgeSoft badgeStyle = iota
	badgeOutline
	badgeDot
)

type badgeOptions struct {
	Size        controlSize
	Style       badgeStyle
	Live        bool
	LivePattern dots.PatternName
}

type bannerSize int

const (
	bannerStandard bannerSize = iota
	bannerCompact
)

type noticeBannerOptions struct {
	Key          string
	Kind         stateKind
	Size         bannerSize
	Icon         func() *ui.SVG
	Title        string
	Message      string
	Actions      func()
	Details      func()
	NoTransition bool
}

type emptyStateSurface int

const (
	emptySunken emptyStateSurface = iota
	emptyCard
)

type emptyStateOptions struct {
	Icon        func() *ui.SVG
	Title       string
	Description string
	Surface     emptyStateSurface
	Action      func()
}

func styleButtonSize(c *ui.Context, b ui.Element, size controlSize) ui.Element {
	m := tactileButtonMetricsFor(c, size)
	return b.Shrink(0).
		MinHeight(m.Height).
		Padding(0, m.PaddingX).
		Radius(m.Radius).
		MaxWidthPercent(100).
		AlignSelf(ui.Start).
		FontSize(m.LabelSize).
		FontWeight(600)
}

func applyButtonVariantStyle(c *ui.Context, b ui.Element, variant components.ButtonVariant, size controlSize) ui.Element {
	m := tactileButtonMetricsFor(c, size)
	vt := tactileButtonTokensFor(variant, c.Theme().Dark)
	applyTactileButtonMaterial(c, b, vt, m)
	if variant == components.ButtonLink {
		b.Padding(0, tokens(c).Space.Rel.Atomic, 0, 0).Cursor(ui.CursorPointer)
	}
	return b
}

type tactileTextButtonSpec struct {
	label          string
	leadingIcon    func() *ui.SVG
	labelColor     ui.Color
	underlineColor ui.Color
	hovered        bool
	pressed        bool
}

func renderTactileTextButtonContent(c *ui.Context, b ui.Element, m tactileButtonMetrics, spec tactileTextButtonSpec) {
	nudgeTarget := float32(0)
	if spec.hovered || spec.pressed {
		nudgeTarget = m.ArrowNudgeX
	}
	nudgeX := b.AnimateTo("tactile-arrow-x", nudgeTarget, ui.Animation{
		Duration: scaledButtonDuration(c, buttonTransformDuration),
		Ease:     motionEaseOut,
	})
	ulThick, ulCol := m.UnderlineThickness, spec.underlineColor
	b.Children(func() {
		ui.Row(c).MinWidth(0).AlignItems(ui.Center).Gap(m.ArrowGap).Children(func() {
			if spec.leadingIcon != nil {
				ui.Box(c).Size(m.IconSize, m.IconSize).Shrink(0).
					Padding(0, 0, m.UnderlineOffset, 0).
					AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					remixicon.Icon(c, spec.leadingIcon, m.IconSize, spec.labelColor, b)
				})
			}
			labelWrap := ui.Box(c).MinWidth(0).Padding(0, 0, m.UnderlineOffset, 0)
			labelWrap.Draw(func(p *ui.Painter, r ui.Rect) {
				if ulCol.A > 0 && r.W > 0 {
					y := r.Y + r.H - ulThick
					p.Fill(ui.Rect{X: r.X, Y: y, W: r.W, H: ulThick}, ulCol, 0)
				}
			})
			labelWrap.Children(func() {
				ui.Text(c, spec.label).FontSize(m.LabelSize).FontWeight(600).TextColor(spec.labelColor).MinWidth(0).SingleLine()
			})
			arrowSlot := ui.Box(c).Size(m.ArrowSize, m.ArrowSize).Shrink(0).
				Margin(0, 0, m.UnderlineOffset, 0).
				AlignItems(ui.Center).Justify(ui.Center)
			if nudgeX != 0 {
				arrowSlot.Translate(nudgeX, 0)
			}
			arrowSlot.Children(func() {
				components.Icon(c, remixicon.ArrowRight).Size(m.ArrowSize, m.ArrowSize).TextColor(spec.labelColor).Role(ui.RoleNone)
			})
		})
	})
	if b.Truncated() && spec.label != "" {
		studioTooltip(c, b, spec.label)
	}
}

func dotBadgeSlotSize(size controlSize) float32 {
	if size == sizeSM {
		return 12
	}
	return 14
}

func dotBadgeChrome(c *ui.Context, size controlSize) float32 {
	return dotBadgeSlotSize(size) + tokens(c).Space.Rel.Atomic
}

func dotBadgeMinWidth(c *ui.Context, fontSize, extra float32, labels ...string) float32 {
	var maxW float32
	for _, label := range labels {
		if w := tabularSampleWidth(c, label, fontSize, 400); w > maxW {
			maxW = w
		}
	}
	return maxW + extra
}

func outlineButton(c *ui.Context, label string) ui.Element {
	return sizedButton(c, components.ButtonOutline, sizeMD, label)
}
func tertiaryButton(c *ui.Context, label string) ui.Element {
	return sizedButton(c, components.ButtonOutline, sizeMD, label)
}
func ghostButton(c *ui.Context, label string) ui.Element {
	return sizedButton(c, components.ButtonGhost, sizeMD, label)
}
func textButton(c *ui.Context, label string) ui.Element {
	return sizedButton(c, components.ButtonLink, sizeMD, label)
}

func iconButton(c *ui.Context, icon func() *ui.SVG, label string, style components.IconButtonStyle) ui.Element {
	t := tokens(c)
	rad := t.Radius.Control
	if style == components.IconButtonCompact {
		rad = t.Radius.SM
	}
	b := components.IconButton(c, icon(), "", style).Radius(rad)
	if style == components.IconButtonCompact {
		b.MinWidth(t.Control.XS).MinHeight(t.Control.XS)
	}
	if label != "" {
		b.Label(label)
		studioTooltip(c, b, label)
	}
	return b
}

func sizedButton(c *ui.Context, variant components.ButtonVariant, size controlSize, label string) ui.Element {
	if variant == components.ButtonLink {
		m := tactileButtonMetricsFor(c, size)
		vt := tactileButtonTokensFor(variant, c.Theme().Dark)
		b := styleButtonSize(c, ui.ButtonBase(c).Role(ui.RoleButton).Cursor(ui.CursorPointer), size).
			Padding(0, tokens(c).Space.Rel.Atomic, 0, 0)
		if label != "" {
			b.Label(label)
		}
		labelColor, underlineColor, hovered, pressed := applyTactileButtonMaterial(c, b, vt, m)
		if label != "" {
			renderTactileTextButtonContent(c, b, m, tactileTextButtonSpec{label: label, labelColor: labelColor, underlineColor: underlineColor, hovered: hovered, pressed: pressed})
		}
		return b
	}
	b := styleButtonSize(c, components.Button(c, label, variant), size)
	b = applyButtonVariantStyle(c, b, variant, size)
	if label != "" && b.Truncated() {
		studioTooltip(c, b, label)
	}
	return b
}

func badge(c *ui.Context, label string, kind stateKind, opts badgeOptions) ui.Element {
	t := tokens(c)
	scale := stateScale(c, kind)
	fontSize := t.Type.Caption
	padY, padX := t.Space.Inset.MicroY, t.Space.Inset.NestedX
	if opts.Size == sizeSM {
		fontSize = c.Theme().Rem(.86)
		padY, padX = t.Space.Inset.MicroY, t.Space.Inset.MicroX
	}
	if opts.Style == badgeDot {
		slotSize := dotBadgeSlotSize(opts.Size)
		row := ui.Row(c).Shrink(0).MaxWidthPercent(100).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Label(label)
		var txtEl ui.Element
		row.Children(func() {
			ui.Box(c).Size(slotSize, slotSize).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				if opts.Live {
					pat := opts.LivePattern
					if pat == "" {
						pat = dots.PatternOrbit
					}
					dotLoader(c, pat, slotSize, scale.Solid, "")
				} else {
					dotSize := float32(6)
					if opts.Size == sizeSM {
						dotSize = 5
					}
					ui.Box(c).Size(dotSize, dotSize).Shrink(0).Radius(t.Radius.Full).Background(scale.Solid)
				}
			})
			txtEl = ui.Text(c, label).FontSize(fontSize).FontFeatures("tnum").TextColor(t.Color.FgPrimary).MinWidth(0).SingleLine()
		})
		tooltipOnParentIfTruncated(c, row, txtEl, label, fontSize, 400)
		return row
	}
	el := ui.Box(c).Shrink(0).MaxWidthPercent(100).MinWidth(0).AlignSelf(ui.Start).AlignItems(ui.Center).Justify(ui.Center).
		Padding(padY, padX).Radius(t.Radius.Full).Label(label)
	switch {
	case opts.Style == badgeOutline || c.Preferences().HighContrast:
		el.Background(t.Color.Surface).Border(1, scale.Border)
	default:
		el.Background(scale.SubtleBg).Border(1, ui.Color{})
	}
	var txtEl ui.Element
	el.Children(func() {
		txtEl = ui.Text(c, label).FontSize(fontSize).FontFeatures("tnum").TextColor(scale.Fg).MinWidth(0).SingleLine()
	})
	tooltipOnParentIfTruncated(c, el, txtEl, label, fontSize, 400)
	return el
}

func defaultStateIcon(kind stateKind) func() *ui.SVG {
	switch kind {
	case stateSuccess:
		return remixicon.CircleCheck
	case stateWarning:
		return remixicon.TriangleAlert
	case stateDanger:
		return remixicon.CircleAlert
	default:
		return remixicon.Info
	}
}

func semanticAccentColor(c *ui.Context, scale stateColorScale) ui.Color {
	if c.Preferences().HighContrast {
		return tokens(c).Color.FgPrimary
	}
	if c.Theme().Dark {
		return scale.Fg
	}
	return scale.Solid
}

func applyNeutralNoticeStrip(c *ui.Context, el ui.Element, scale stateColorScale, compact bool) ui.Element {
	t := tokens(c)
	padY, padX := t.Space.Inset.NestedX, t.Space.Inset.Surface
	if compact {
		padY, padX = t.Space.Inset.NestedY, t.Space.Inset.NestedX
	}
	el.Padding(padY, padX).Radius(t.Radius.Inset)
	if c.Preferences().HighContrast {
		return design.ApplyBorderOverlay(el.Background(t.Color.Surface), 1.5, scale.Solid, t.Radius.Inset)
	}
	return el.Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle)
}

func isQuietInlineNotice(opts noticeBannerOptions) bool {
	if opts.Actions != nil || opts.Details != nil {
		return false
	}
	switch opts.Kind {
	case stateWarning, stateDanger:
		return false
	default:
		return true
	}
}

func applyNoticeBannerSurface(c *ui.Context, el ui.Element, kind stateKind, scale stateColorScale, compact, hasDetails bool) ui.Element {
	t := tokens(c)
	if hasDetails {
		el.Padding(t.Card.PaddingY, t.Card.PaddingX).Radius(t.Radius.Surface)
		if c.Preferences().HighContrast {
			return design.ApplyBorderOverlay(el.Background(t.Color.Surface), 1.5, scale.Solid, t.Radius.Surface)
		}
		border := t.Color.BorderDefault
		if kind == stateDanger || kind == stateWarning {
			border = scale.Border
		}
		return applyShadow(el.Background(t.Color.Surface).Border(t.Card.Edge, border), t.Elevation.XS)
	}
	padY, padX := t.Space.Inset.NestedX, t.Space.Inset.Surface
	rad := t.Radius.Inset
	if compact {
		padY, padX = t.Space.Inset.NestedY, t.Space.Inset.NestedX
		rad = t.Radius.Control
	}
	el.Padding(padY, padX).Radius(rad)
	if c.Preferences().HighContrast {
		return design.ApplyBorderOverlay(el.Background(t.Color.Surface), 1.5, scale.Solid, rad)
	}
	if kind == stateDanger || kind == stateWarning {
		return el.Background(scale.SubtleBg).Border(1, scale.Border)
	}
	return el.Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle)
}

func noticeIconBadge(c *ui.Context, icon func() *ui.SVG, scale stateColorScale) {
	t := tokens(c)
	box := ui.Box(c).Size(28, 28).Shrink(0).Radius(t.Radius.Control).
		AlignItems(ui.Center).Justify(ui.Center).
		Background(scale.SubtleBg).
		Border(1, pick(c.Preferences().HighContrast, scale.Solid, ui.Color{}))
	box.Children(func() {
		components.Icon(c, icon).Size(15, 15).TextColor(semanticAccentColor(c, scale)).Role(ui.RoleNone)
	})
}

func renderNoticeBodyText(c *ui.Context, opts noticeBannerOptions, compact, quietInfo bool) {
	t := tokens(c)
	if opts.Title != "" {
		size := t.Type.Body
		if compact {
			size = t.Type.Caption
		}
		balancedText(c, opts.Title).FontWeight(600).FontSize(size).TextColor(t.Color.FgPrimary)
	}
	if opts.Message != "" {
		size := t.Type.Body
		msgColor := t.Color.FgPrimary
		weight := 400
		if opts.Title != "" {
			size = t.Type.Caption
			msgColor = t.Color.FgSecondary
		} else if quietInfo {
			size = t.Type.Caption
			msgColor = t.Color.FgSecondary
		} else if compact {
			size = t.Type.Caption
		} else if opts.Details != nil {
			weight = 500
		}
		el := prettyText(c, opts.Message).FontSize(size).Role(ui.RoleStatus).TextColor(msgColor)
		if weight != 400 {
			el.FontWeight(weight)
		}
	}
}

func noticeBanner(c *ui.Context, opts noticeBannerOptions) {
	if opts.Title == "" && opts.Message == "" && opts.Actions == nil && opts.Details == nil {
		return
	}
	t := tokens(c)
	scale := stateScale(c, opts.Kind)
	icon := opts.Icon
	if icon == nil {
		icon = defaultStateIcon(opts.Kind)
	}
	compact := opts.Size == bannerCompact
	hasDetails := opts.Details != nil
	bannerCtx := c
	hasExplicitKey := opts.Key != ""
	if hasExplicitKey {
		bannerCtx = c.Key(opts.Key)
	}
	if isQuietInlineNotice(opts) {
		renderQuietInlineNotice(c, bannerCtx, opts, icon, scale, hasExplicitKey)
		return
	}
	outerGap := t.Space.Rel.Tight
	if hasDetails {
		outerGap = t.Space.Rel.Group
	}
	col := ui.Column(bannerCtx).FillWidth().Gap(outerGap)
	if !opts.NoTransition {
		if hasExplicitKey {
			col.Transition(collapseTransition(c))
		} else {
			col.Transition(sizeHeightTransition(c))
		}
	}
	strip := applyNoticeBannerSurface(c, col, opts.Kind, scale, compact, hasDetails)
	strip.Children(func() {
		renderNoticeBannerContent(c, opts, icon, scale)
	})
}

func infoBanner(c *ui.Context, message string) {
	if message == "" {
		return
	}
	noticeBanner(c, noticeBannerOptions{Kind: stateInfo, Message: message})
}

func emptyState(c *ui.Context, opts emptyStateOptions) {
	t := tokens(c)
	col := ui.Column(c).FillWidth().AlignItems(ui.Center).Justify(ui.Center).
		Gap(t.Space.Rel.Tight).Padding(t.Card.EmptyPadding, t.Space.Inset.Surface)
	switch opts.Surface {
	case emptyCard:
		applyMaterial(c, col, materialCard)
	case emptySunken:
		applyMaterial(c, col, materialSunken)
	}
	col.Children(func() {
		if opts.Icon != nil {
			components.Icon(c, opts.Icon).Size(28, 28).TextColor(t.Color.FgTertiary)
		}
		if opts.Title != "" {
			balancedText(c, opts.Title).Bold().FontSize(t.Type.Section).TextColor(t.Color.FgPrimary)
		}
		if opts.Description != "" {
			prettyText(c, opts.Description).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		}
		if opts.Action != nil {
			ui.Row(c).Padding(t.Space.Inset.ControlY, 0, 0, 0).Children(opts.Action)
		}
	})
}
