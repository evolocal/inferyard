package pages

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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
	Size        design.ControlSize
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
	Kind         design.StateKind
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

func styleButtonSize(b ui.Element, size design.ControlSize) ui.Element {
	m := design.TactileButtonMetricsFor(size)
	return b.Style(
		s.NoShrink(true),
		s.MinHeight(m.Height),
		s.Padding(0, m.PaddingX),
		s.Radius(m.Radius),
		s.MaxWidth(s.Percent(100)),
		s.AlignSelf(s.Start),
		s.FontSize(m.LabelSize),
		s.FontWeight(600),
	)
}

func applyButtonVariantStyle(b ui.Element, variant design.ButtonVariant, size design.ControlSize) ui.Element {
	c := ui.Current()
	m := design.TactileButtonMetricsFor(size)
	vt := design.TactileButtonTokensFor(variant, c.Theme().Dark)
	applyTactileButtonMaterial(b, vt, m)
	if variant == design.ButtonLink {
		b.Style(s.Padding(0, design.TokensOf().Space.Rel.Atomic, 0, 0), s.Cursor(s.CursorPointer))
	}
	return b
}

type tactileTextButtonSpec struct {
	label          string
	leadingIcon    func() *ui.SVG
	labelColor     s.Color
	underlineColor s.Color
	hovered        bool
	pressed        bool
}

func renderTactileTextButtonContent(b ui.Element, m design.TactileButtonMetrics, spec tactileTextButtonSpec) {
	b.Group()
	ulThick, ulCol := m.UnderlineThickness, spec.underlineColor
	var labelEl ui.Element
	b.Children(func() {
		ui.Row().Style(s.MinWidth(0), s.Align(s.Center), s.Gap(m.ArrowGap)).Children(func() {
			if spec.leadingIcon != nil {
				ui.Box().Style(s.Width(m.IconSize), s.Height(m.IconSize), s.NoShrink(true), s.Padding(0, 0, m.UnderlineOffset, 0), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					design.Icon(spec.leadingIcon).Style(s.Width(m.IconSize), s.Height(m.IconSize), s.NoShrink(true), s.TextColor(spec.labelColor)).Role(ui.RoleNone)
				})
			}
			labelWrap := ui.Box().Style(s.MinWidth(0), s.Padding(0, 0, m.UnderlineOffset, 0))
			labelWrap.Draw(func(p *ui.Painter, r ui.Rect) {
				if ulCol.A > 0 && r.W > 0 {
					y := r.Y + r.H - ulThick
					p.Fill(ui.Rect{X: r.X, Y: y, W: r.W, H: ulThick}, ulCol, 0)
				}
			})
			labelWrap.Children(func() {
				labelEl = ui.Text(spec.label).Style(s.FontSize(m.LabelSize), s.FontWeight(600), s.MinWidth(0), s.SingleLine(true))
			})
			arrowAttrs := []s.Attr{
				s.Width(m.ArrowSize), s.Height(m.ArrowSize), s.NoShrink(true),
				s.Margin(0, 0, m.UnderlineOffset, 0), s.Align(s.Center), s.Justify(s.Center),
				s.GroupHover(s.X(m.ArrowNudgeX)),
			}
			if !design.MotionInstant() {
				arrowAttrs = append(arrowAttrs, ui.Animate(&ui.Transition{
					Animation: ui.Animation{Duration: design.ScaledButtonDuration(design.ButtonTransformDuration), Ease: design.MotionEaseOut},
					Pose:      true,
				}))
			}
			arrowSlot := ui.Box().Style(arrowAttrs...)
			arrowSlot.Children(func() {
				design.Icon(remixicon.ArrowRight).Style(s.Width(m.ArrowSize), s.Height(m.ArrowSize), s.TextColor(spec.labelColor)).Role(ui.RoleNone)
			})
		})
	})
	if spec.label != "" {
		tooltipOnParentIfTruncated(b, labelEl, spec.label, m.LabelSize, 600)
	}
}

func dotBadgeSlotSize(size design.ControlSize) float32 {
	if size == design.SizeSM {
		return 12
	}
	return 14
}

func dotBadgeChrome(size design.ControlSize) float32 {
	return dotBadgeSlotSize(size) + design.TokensOf().Space.Rel.Atomic
}

func dotBadgeMinWidth(fontSize, extra float32, labels ...string) float32 {
	var maxW float32
	for _, label := range labels {
		if w := tabularSampleWidth(label, fontSize, 400); w > maxW {
			maxW = w
		}
	}
	return maxW + extra
}

func outlineButton(label string) ui.Element {
	return sizedButton(design.ButtonOutline, design.SizeMD, label)
}
func tertiaryButton(label string) ui.Element {
	return sizedButton(design.ButtonOutline, design.SizeMD, label)
}
func ghostButton(label string) ui.Element {
	return sizedButton(design.ButtonGhost, design.SizeMD, label)
}
func textButton(label string) ui.Element {
	return sizedButton(design.ButtonLink, design.SizeMD, label)
}

func iconButton(icon func() *ui.SVG, label string, st design.IconButtonStyle) ui.Element {
	t := design.TokensOf()
	rad := t.Radius.Control
	if st == design.IconButtonCompact {
		rad = t.Radius.SM
	}
	b := design.IconButton(icon(), "", st).Style(s.Radius(rad))
	if st == design.IconButtonCompact {
		b.Style(s.MinWidth(t.Control.XS), s.MinHeight(t.Control.XS))
	}
	if label != "" {
		b.Label(label)
		design.Tooltip(b, label)
	}
	return b
}

func sizedButton(variant design.ButtonVariant, size design.ControlSize, label string) ui.Element {
	c := ui.Current()
	if variant == design.ButtonLink {
		m := design.TactileButtonMetricsFor(size)
		vt := design.TactileButtonTokensFor(variant, c.Theme().Dark)
		b := styleButtonSize(ui.ButtonBase().Role(ui.RoleButton).Style(s.Cursor(s.CursorPointer)), size).
			Style(s.Padding(0, design.TokensOf().Space.Rel.Atomic, 0, 0))
		if label != "" {
			b.Label(label)
		}
		labelColor, underlineColor, hovered, pressed := applyTactileButtonMaterial(b, vt, m)
		if label != "" {
			renderTactileTextButtonContent(b, m, tactileTextButtonSpec{label: label, labelColor: labelColor, underlineColor: underlineColor, hovered: hovered, pressed: pressed})
		}
		return b
	}
	b := styleButtonSize(design.Button(label, variant), size)
	b = applyButtonVariantStyle(b, variant, size)
	if label != "" {
		tooltipOnParentIfTruncated(b, b, label, design.TactileButtonMetricsFor(size).LabelSize, 600)
	}
	return b
}

func badge(label string, kind design.StateKind, opts badgeOptions) ui.Element {
	c := ui.Current()
	t := design.TokensOf()
	scale := design.StateScale(kind)
	fontSize := t.Type.Caption
	padY, padX := t.Space.Inset.MicroY, t.Space.Inset.NestedX
	if opts.Size == design.SizeSM {
		fontSize = c.Theme().Rem(.86)
		padY, padX = t.Space.Inset.MicroY, t.Space.Inset.MicroX
	}
	if opts.Style == badgeDot {
		slotSize := dotBadgeSlotSize(opts.Size)
		row := ui.Row().Style(s.NoShrink(true), s.MaxWidth(s.Percent(100)), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)).Label(label)
		var txtEl ui.Element
		row.Children(func() {
			ui.Box().Style(s.Width(slotSize), s.Height(slotSize), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				if opts.Live {
					pat := opts.LivePattern
					if pat == "" {
						pat = dots.PatternOrbit
					}
					design.DotLoader(pat, slotSize, scale.Solid, "")
				} else {
					dotSize := float32(6)
					if opts.Size == design.SizeSM {
						dotSize = 5
					}
					ui.Box().Style(s.Width(dotSize), s.Height(dotSize), s.NoShrink(true), s.Radius(t.Radius.Full), s.Background(scale.Solid))
				}
			})
			txtEl = ui.Text(label).Style(s.FontSize(fontSize), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.MinWidth(0), s.SingleLine(true))
		})
		tooltipOnParentIfTruncated(row, txtEl, label, fontSize, 400)
		return row
	}
	el := ui.Box().Style(s.NoShrink(true), s.MaxWidth(s.Percent(100)), s.MinWidth(0), s.AlignSelf(s.Start), s.Align(s.Center), s.Justify(s.Center), s.Padding(padY, padX), s.Radius(t.Radius.Full)).Label(label)
	switch {
	case opts.Style == badgeOutline || c.Preferences().HighContrast:
		el.Style(s.Background(t.Color.Surface), s.BorderWidth(1), s.BorderColor(scale.Border))
	default:
		el.Style(s.Background(scale.SubtleBg), s.BorderWidth(1), s.BorderColor(s.Transparent))
	}
	var txtEl ui.Element
	el.Children(func() {
		txtEl = ui.Text(label).Style(s.FontSize(fontSize), s.FontFeatures("tnum"), s.TextColor(scale.Fg), s.MinWidth(0), s.SingleLine(true))
	})
	tooltipOnParentIfTruncated(el, txtEl, label, fontSize, 400)
	return el
}

func defaultStateIcon(kind design.StateKind) func() *ui.SVG {
	switch kind {
	case design.StateSuccess:
		return remixicon.CircleCheck
	case design.StateWarning:
		return remixicon.TriangleAlert
	case design.StateDanger:
		return remixicon.CircleAlert
	default:
		return remixicon.Info
	}
}

func semanticAccentColor(scale design.StateColorScale) s.Color {
	c := ui.Current()
	if c.Preferences().HighContrast {
		return design.TokensOf().Color.FgPrimary
	}
	if c.Theme().Dark {
		return scale.Fg
	}
	return scale.Solid
}

func applyNeutralNoticeStrip(el ui.Element, scale design.StateColorScale, compact bool) ui.Element {
	c := ui.Current()
	t := design.TokensOf()
	padY, padX := t.Space.Inset.NestedX, t.Space.Inset.Surface
	if compact {
		padY, padX = t.Space.Inset.NestedY, t.Space.Inset.NestedX
	}
	el.Style(s.Padding(padY, padX), s.Radius(t.Radius.Inset))
	if c.Preferences().HighContrast {
		return design.ApplyBorderOverlay(el.Style(s.Background(t.Color.Surface)), 1.5, scale.Solid, t.Radius.Inset)
	}
	return el.Style(s.Background(t.Color.Sunken), s.BorderWidth(1), s.BorderColor(t.Color.BorderSubtle))
}

func isQuietInlineNotice(opts noticeBannerOptions) bool {
	if opts.Actions != nil || opts.Details != nil {
		return false
	}
	switch opts.Kind {
	case design.StateWarning, design.StateDanger:
		return false
	default:
		return true
	}
}

func applyNoticeBannerSurface(el ui.Element, kind design.StateKind, scale design.StateColorScale, compact, hasDetails bool) ui.Element {
	c := ui.Current()
	t := design.TokensOf()
	if hasDetails {
		el.Style(s.Padding(t.Card.PaddingY, t.Card.PaddingX), s.Radius(t.Radius.Surface))
		if c.Preferences().HighContrast {
			return design.ApplyBorderOverlay(el.Style(s.Background(t.Color.Surface)), 1.5, scale.Solid, t.Radius.Surface)
		}
		border := t.Color.BorderDefault
		if kind == design.StateDanger || kind == design.StateWarning {
			border = scale.Border
		}
		return design.ApplyShadow(el.Style(s.Background(t.Color.Surface), s.BorderWidth(t.Card.Edge), s.BorderColor(border)), t.Elevation.XS)
	}
	padY, padX := t.Space.Inset.NestedX, t.Space.Inset.Surface
	rad := t.Radius.Inset
	if compact {
		padY, padX = t.Space.Inset.NestedY, t.Space.Inset.NestedX
		rad = t.Radius.Control
	}
	el.Style(s.Padding(padY, padX), s.Radius(rad))
	if c.Preferences().HighContrast {
		return design.ApplyBorderOverlay(el.Style(s.Background(t.Color.Surface)), 1.5, scale.Solid, rad)
	}
	if kind == design.StateDanger || kind == design.StateWarning {
		return el.Style(s.Background(scale.SubtleBg), s.BorderWidth(1), s.BorderColor(scale.Border))
	}
	return el.Style(s.Background(t.Color.Sunken), s.BorderWidth(1), s.BorderColor(t.Color.BorderSubtle))
}

func noticeIconBadge(icon func() *ui.SVG, scale design.StateColorScale) {
	t := design.TokensOf()
	box := ui.Box().Style(s.Width(28), s.Height(28), s.NoShrink(true), s.Radius(t.Radius.Control), s.Align(s.Center), s.Justify(s.Center), s.Background(scale.SubtleBg), s.BorderWidth(1), s.BorderColor(pick(currentPreferences().HighContrast, scale.Solid, s.Transparent)))
	box.Children(func() {
		design.Icon(icon).Style(s.Width(15), s.Height(15), s.TextColor(semanticAccentColor(scale))).Role(ui.RoleNone)
	})
}

func renderNoticeBodyText(opts noticeBannerOptions, compact, quietInfo bool) {
	t := design.TokensOf()
	if opts.Title != "" {
		size := t.Type.Body
		if compact {
			size = t.Type.Caption
		}
		balancedText(opts.Title).Style(s.FontWeight(600), s.FontSize(size), s.TextColor(t.Color.FgPrimary))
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
		el := prettyText(opts.Message).Style(s.FontSize(size), s.TextColor(msgColor)).Role(ui.RoleStatus)
		if weight != 400 {
			el.Style(s.FontWeight(weight))
		}
	}
}

func noticeBanner(opts noticeBannerOptions) {
	if opts.Title == "" && opts.Message == "" && opts.Actions == nil && opts.Details == nil {
		return
	}
	t := design.TokensOf()
	scale := design.StateScale(opts.Kind)
	icon := opts.Icon
	if icon == nil {
		icon = defaultStateIcon(opts.Kind)
	}
	compact := opts.Size == bannerCompact
	hasDetails := opts.Details != nil
	hasExplicitKey := opts.Key != ""
	if isQuietInlineNotice(opts) {
		renderQuietInlineNotice(opts, icon, scale, hasExplicitKey)
		return
	}
	outerGap := t.Space.Rel.Tight
	if hasDetails {
		outerGap = t.Space.Rel.Group
	}
	col := ui.Column().Style(s.Width(s.Fill), s.Gap(outerGap))
	if hasExplicitKey {
		col.Key(opts.Key)
	}
	if !opts.NoTransition {
		if hasExplicitKey {
			col.Style(collapseTransition())
		} else {
			col.Style(sizeHeightTransition())
		}
	}
	strip := applyNoticeBannerSurface(col, opts.Kind, scale, compact, hasDetails)
	strip.Children(func() {
		renderNoticeBannerContent(opts, icon, scale)
	})
}

func infoBanner(message string) {
	if message == "" {
		return
	}
	noticeBanner(noticeBannerOptions{Kind: design.StateInfo, Message: message})
}

func emptyState(opts emptyStateOptions) {
	t := design.TokensOf()
	col := ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Gap(t.Space.Rel.Tight), s.Padding(t.Card.EmptyPadding, t.Space.Inset.Surface))
	switch opts.Surface {
	case emptyCard:
		design.ApplyMaterial(col, design.MaterialCard)
	case emptySunken:
		design.ApplyMaterial(col, design.MaterialSunken)
	}
	col.Children(func() {
		if opts.Icon != nil {
			design.Icon(opts.Icon).Style(s.Width(28), s.Height(28), s.TextColor(t.Color.FgTertiary))
		}
		if opts.Title != "" {
			balancedText(opts.Title).Style(s.FontWeight(s.Bold), s.FontSize(t.Type.Section), s.TextColor(t.Color.FgPrimary))
		}
		if opts.Description != "" {
			prettyText(opts.Description).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary))
		}
		if opts.Action != nil {
			ui.Row().Style(s.Padding(t.Space.Inset.ControlY, 0, 0, 0)).Children(opts.Action)
		}
	})
}
