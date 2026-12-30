package widgets

import (
	"fmt"
	"math"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type BadgeStyle int

const (
	BadgeSoft BadgeStyle = iota
	BadgeOutline
	BadgeDot
)

type BadgeOptions struct {
	Size        design.ControlSize
	Style       BadgeStyle
	Live        bool
	LivePattern dots.PatternName
}

func DotBadgeSlotSize(size design.ControlSize) float32 {
	return Pick(size == design.SizeSM, float32(12), float32(14))
}
func DotBadgeChrome(size design.ControlSize) float32 {
	return DotBadgeSlotSize(size) + design.TokensOf().Space.Rel.Atomic
}
func PillTextBadge(label string, fontSize, padY, padX float32, bg, bdr, fg style.Color, leading func()) ui.Element {
	t, txtEl := design.TokensOf(), ui.Element{}
	el := RowOf(0, func() {
		EmitIf(leading != nil, leading)
		txtEl = TxtOf(label, fontSize, fg, style.FontWeight(500), TNumSingle, style.MinWidth(0))
	}, NoShrink, MaxFill, style.MinWidth(0), style.AlignSelf(style.Start), CenterXY,
		StyleIf(leading != nil, style.Gap(t.Space.Rel.Atomic)), style.Padding(padY, padX), style.Radius(t.Radius.XS), style.Background(bg), Border1(bdr)).Label(label)
	TooltipOnParentIfTruncated(el, txtEl, label, fontSize, 500)
	return el
}
func Badge(label string, kind design.StateKind, opts BadgeOptions) ui.Element {
	c, t, scale := ui.Current(), design.TokensOf(), design.StateScale(kind)
	fontSize, padY, padX := Pick(opts.Size == design.SizeSM, c.Theme().Rem(.86), t.Type.Caption), max(float32(1), t.Space.Inset.MicroY/2), Pick(opts.Size == design.SizeSM, t.Space.Inset.MicroX, t.Space.Inset.ControlCompact)
	if opts.Style == BadgeDot {
		pat := Pick(opts.LivePattern != "", opts.LivePattern, dots.PatternOrbit)
		slotSize, txtEl := Pick(opts.Live && pat == dots.PatternRadar, max(DotBadgeSlotSize(opts.Size), float32(14)), DotBadgeSlotSize(opts.Size)), ui.Element{}
		txtFg := Pick(kind == design.StateNeutral, t.Color.FgSecondary, scale.Fg)
		row := RowOf(t.Space.Rel.Atomic, func() {
			CenteredSlot(slotSize, slotSize, func() {
				if opts.Live {
					design.DotLoader(pat, slotSize, scale.Solid, "")
				} else {
					ColorDot(Pick(opts.Size == design.SizeSM, float32(5), float32(6)), scale.Solid)
				}
			})
			txtEl = TxtOf(label, fontSize, txtFg, style.FontWeight(Pick(kind == design.StateNeutral, 500, 600)), TNumSingle, style.MinWidth(0))
		}, NoShrink, MaxFill, style.MinWidth(0)).Label(label)
		TooltipOnParentIfTruncated(row, txtEl, label, fontSize, 600)
		return row
	}
	outlined := opts.Style == BadgeOutline || c.Preferences().HighContrast
	bdrCol := Pick(c.Preferences().HighContrast, scale.Border, Pick(outlined, t.Color.BorderDefault, Pick(kind == design.StateNeutral, t.Color.BorderSubtle, scale.Border.Alpha(.65))))
	return PillTextBadge(label, fontSize, padY, padX, Pick(outlined, t.Color.Surface, scale.SubtleBg), bdrCol, scale.Fg, nil)
}
func InlineBadge(label string, kind design.StateKind, opts BadgeOptions) ui.Element {
	return Badge(label, kind, opts).Style(style.AlignSelf(style.Center))
}
func SMBadge(label string, kind design.StateKind, st BadgeStyle) ui.Element {
	return InlineBadge(label, kind, BadgeOptions{Size: design.SizeSM, Style: st})
}
func StatusBadge(label string, color style.Color) ui.Element {
	theme, t, hc := CurrentTheme(), design.TokensOf(), HighContrast()
	return PillTextBadge(label, t.Type.Caption, t.Space.Inset.MicroY, t.Space.Inset.ControlCompact, Pick(hc, style.Palette.Surface, theme.Surface.Mix(color, .12)), Pick(hc, color, color.Alpha(.28)), color.Mix(theme.Text, .3), nil)
}
func AdaptiveStatusBadge(label string, kind design.StateKind, opts BadgeOptions, compactToDot bool) ui.Element {
	if !compactToDot {
		return InlineBadge(label, kind, opts)
	}
	t, scale := design.TokensOf(), design.StateScale(kind)
	slot := CenteredSlot(18, 18, func() {
		if opts.Live {
			pat := Pick(opts.LivePattern != "", opts.LivePattern, dots.PatternOrbit)
			design.DotLoader(pat, Pick(pat == dots.PatternRadar, float32(14), float32(12)), scale.Solid, "")
		} else {
			ColorDot(7, scale.Solid)
		}
	}).Style(style.Radius(t.Radius.Full)).Role(ui.RoleStatus).Label(label).Focusable()
	design.Tooltip(slot, label)
	return slot
}
func OverflowBadgeChip(hiddenCount int, tooltip string) ui.Element {
	if hiddenCount <= 0 {
		return ui.Element{}
	}
	el := SMBadge(fmt.Sprintf("+%d", hiddenCount), design.StateNeutral, BadgeSoft)
	EmitIf(tooltip != "", func() { design.Tooltip(el, tooltip) })
	return el
}
func CapBadges(badges []func(), maxVisible int, overflowTooltip string) {
	for i := range min(len(badges), max(0, maxVisible)) {
		EmitIf(badges[i] != nil, badges[i])
	}
	EmitIf(len(badges) > max(0, maxVisible), func() { OverflowBadgeChip(len(badges)-max(0, maxVisible), overflowTooltip) })
}

type BannerSize int

const (
	BannerDefault BannerSize = iota
	BannerCompact
)

type NoticeBannerOptions struct {
	Key, Title, Message string
	Kind                design.StateKind
	Size                BannerSize
	Icon                func() *ui.SVG
	Actions, Details    func()
	NoTransition        bool
}

func DefaultStateIcon(kind design.StateKind) func() *ui.SVG {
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
func SemanticAccentColor(scale design.StateColorScale) style.Color {
	c := ui.Current()
	return Pick(c.Preferences().HighContrast, design.TokensOf().Color.FgPrimary, Pick(c.Theme().Dark, scale.Fg, scale.Solid))
}
func renderNoticeBodyText(opts NoticeBannerOptions, compact, quietInfo bool) {
	t := design.TokensOf()
	EmitIf(opts.Title != "", func() {
		BalancedText(opts.Title).Style(style.FontWeight(600), style.FontSize(Pick(compact, t.Type.Caption, t.Type.Body)), style.TextColor(t.Color.FgPrimary))
	})
	EmitIf(opts.Message != "", func() {
		size, fg, weight := t.Type.Body, t.Color.FgPrimary, 400
		switch {
		case opts.Title != "" || quietInfo:
			size, fg = t.Type.Caption, t.Color.FgSecondary
		case compact:
			size = t.Type.Caption
		case opts.Details != nil:
			weight = 500
		}
		PrettyText(opts.Message).Style(style.FontSize(size), style.TextColor(fg), WeightAttr(weight)).Role(ui.RoleStatus)
	})
}
func NoticeIconBadge(icon func() *ui.SVG, scale design.StateColorScale) {
	BoxOf(func() { SVGGlyph(icon, 16, SemanticAccentColor(scale)) }, NoShrink)
}
func ApplyNeutralNoticeStrip(el ui.Element, scale design.StateColorScale, compact bool) ui.Element {
	t := design.TokensOf()
	return HCBorderOr(el.Style(style.Padding(Pick(compact, t.Space.Inset.NestedY, t.Space.Inset.NestedX), Pick(compact, t.Space.Inset.NestedX, t.Space.Inset.Surface)), style.Radius(t.Radius.Inset)), t.Radius.Inset, scale.Solid, t.Color.Sunken, style.Transparent)
}
func NoticeBanner(opts NoticeBannerOptions) {
	if opts.Title == "" && opts.Message == "" && opts.Actions == nil && opts.Details == nil {
		return
	}
	c, t, scale := ui.Current(), design.TokensOf(), design.StateScale(opts.Kind)
	icon := opts.Icon
	if icon == nil {
		icon = DefaultStateIcon(opts.Kind)
	}
	compact, hasDetails, hasKey := opts.Size == BannerCompact, opts.Details != nil, opts.Key != ""
	transAttr := StyleIf(!opts.NoTransition, Pick(hasKey, design.CollapseTransition(), design.SizeHeightTransition()))
	if opts.Actions == nil && !hasDetails && opts.Kind != design.StateWarning && opts.Kind != design.StateDanger {
		row := ui.Row().Style(WFill, style.Align(Pick(opts.Title != "", style.Start, style.Center)), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, 0), transAttr)
		EmitIf(hasKey, func() { row.Key(opts.Key) })
		row.Children(func() {
			if opts.Kind == design.StateSuccess || opts.Icon != nil {
				BoxOf(func() { SVGGlyph(icon, 14, SemanticAccentColor(scale)) }, NoShrink)
			}
			VGrow(t.Space.Rel.Atomic, func() { renderNoticeBodyText(opts, compact, opts.Kind != design.StateSuccess) })
		})
		return
	}
	col := ui.Column().Style(WFill, style.Gap(Pick(hasDetails, t.Space.Rel.Group, t.Space.Rel.Tight)), transAttr)
	EmitIf(hasKey, func() { col.Key(opts.Key) })
	isAlert := opts.Kind == design.StateDanger || opts.Kind == design.StateWarning
	if hasDetails {
		col.Style(style.Padding(t.Card.PaddingY, t.Card.PaddingX), style.Radius(t.Radius.Surface))
		if c.Preferences().HighContrast {
			design.ApplyBorderOverlay(col.Style(style.Background(t.Color.Surface)), 1.5, scale.Solid, t.Radius.Surface)
		} else {
			col.Style(style.Background(t.Color.Surface), style.BorderWidth(t.Card.Edge), style.BorderColor(Pick(opts.Kind == design.StateDanger, scale.Border, t.Color.BorderSubtle)))
		}
	} else {
		padY, padX, rad := Pick(compact, t.Space.Inset.NestedY, t.Space.Inset.NestedX), Pick(compact, t.Space.Inset.NestedX, t.Space.Inset.Surface), Pick(compact, t.Radius.Control, t.Radius.Inset)
		HCBorderOr(col.Style(style.Padding(padY, padX), style.Radius(rad)), rad, scale.Solid, Pick(isAlert, scale.SubtleBg, t.Color.Sunken), Pick(opts.Kind == design.StateDanger, scale.Border, style.Transparent))
	}
	boxedIcon := hasDetails || (!compact && opts.Title != "")
	col.Children(func() {
		ui.Row().Style(WFill, style.Align(Pick(!boxedIcon && opts.Title != "" && opts.Actions == nil, style.Start, style.Center)), style.Wrap(true), style.Gap(Pick(compact, t.Space.Rel.Tight, t.Space.Rel.Group))).Children(func() {
			if boxedIcon {
				NoticeIconBadge(icon, scale)
			} else {
				BoxOf(func() { SVGGlyph(icon, 15, SemanticAccentColor(scale)) }, NoShrink)
			}
			ui.Column().Style(style.Grow(1), style.MinWidth(140), style.Gap(t.Space.Rel.Atomic)).Children(func() { renderNoticeBodyText(opts, compact, false) })
			EmitIf(opts.Actions != nil, func() { HWrapCenter(t.Space.Rel.Tight, opts.Actions).Style(MaxFill) })
		})
		EmitIf(hasDetails, func() { ui.Column().Style(FillMin0, style.Gap(t.Space.Rel.Group)).Children(opts.Details) })
	})
}
func InfoBanner(msg string) {
	EmitIf(msg != "", func() { NoticeBanner(NoticeBannerOptions{Kind: design.StateInfo, Message: msg}) })
}
func WarningBanner(msg string) {
	EmitIf(msg != "", func() { NoticeBanner(NoticeBannerOptions{Kind: design.StateWarning, Message: msg}) })
}
func CompactNotice(kind design.StateKind, msg string) {
	NoticeBanner(NoticeBannerOptions{Kind: kind, Size: BannerCompact, Message: msg})
}
func CompactNoticeReveal(key string, show bool, gap float32, kind design.StateKind, msg string) {
	design.CollapseReveal(key, show, gap, func() {
		NoticeBanner(NoticeBannerOptions{Key: key + "-notice", Kind: kind, Size: BannerCompact, Message: msg, NoTransition: true})
	})
}

type EmptyStateSurface int

const (
	EmptySunken EmptyStateSurface = iota
	EmptyCard
)

type EmptyStateOptions struct {
	Icon               func() *ui.SVG
	Title, Description string
	Surface            EmptyStateSurface
	Action             func()
}

func EmptyState(opts EmptyStateOptions) {
	t := design.TokensOf()
	design.ApplyMaterial(ui.Column().Style(WFill, CenterXY, style.Gap(t.Space.Rel.Tight), style.Padding(t.Card.EmptyPadding, t.Space.Inset.Surface)), Pick(opts.Surface == EmptyCard, design.MaterialCard, design.MaterialSunken)).Children(func() {
		EmitIf(opts.Icon != nil, func() { SVGGlyph(opts.Icon, 28, t.Color.FgTertiary) })
		EmitIf(opts.Title != "", func() {
			BalancedText(opts.Title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Section), style.TextColor(t.Color.FgPrimary))
		})
		EmitIf(opts.Description != "", func() {
			PrettyText(opts.Description).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		})
		EmitIf(opts.Action != nil, func() { ui.Row().Style(style.Padding(t.Space.Inset.ControlY, 0, 0, 0)).Children(opts.Action) })
	})
}
func ProgressBar(value float64, label string) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	EmitIf(math.IsNaN(value) || math.IsInf(value, 0) || value > 1, func() { value = -1 })
	fillColor := Pick(value >= 1, t.Color.Success.Solid, t.Color.Active.Solid)
	sheenColor := fillColor.Mix(style.RGB(255, 255, 255), .24)
	return ui.Box().Style(style.Height(c.Theme().Space(2)), WFill).Role(ui.RoleProgress).Range(0, 1, value).Label(label).Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		rad := min(float32(1.5), r.H/3)
		p.Fill(r, t.Color.BorderSubtle, rad)
		if r.H >= 5 {
			inner := ui.Rect{X: r.X + 1, Y: r.Y + 1, W: max(0, r.W-2), H: max(0, r.H-2)}
			p.Fill(inner, t.Color.Sunken, min(float32(1), inner.H/3))
		}
		x, w := r.X, r.W*float32(value)
		if value < 0 {
			phase := 0.25
			if !p.ReduceMotion() {
				p.RepaintNext()
				phase = float64(p.Now().UnixMilli()%1400) / 1400
			}
			w = r.W * 0.32
			x = r.X + (r.W-w)*float32((1-math.Cos(phase*2*math.Pi))/2)
		} else if value > 0 && value < 1 {
			w = min(r.W, max(r.H, w))
		}
		if w > 0 {
			p.Clip(r, rad, func() {
				fillRect := ui.Rect{X: x, Y: r.Y, W: w, H: r.H}
				p.Fill(fillRect, fillColor, rad)
				if !p.ReduceMotion() && value > 0 && value < 1 && w >= 24 {
					p.RepaintNext()
					phase, bandW := float32(p.Now().UnixMilli()%1800)/1800, max(18, w*0.35)
					p.Clip(fillRect, rad, func() { p.Fill(ui.Rect{X: x - bandW + (w+bandW*2)*phase, Y: r.Y, W: bandW, H: r.H}, sheenColor, rad) })
				}
			})
		}
	})
}
func MiniProgressBar(ratio float64, barColor style.Color, maxW float32) ui.Element {
	t, clamped := design.TokensOf(), max(0, min(1, ratio))
	return ui.Box().Style(WFill, style.Height(4), StyleIf(maxW > 0, style.MaxWidth(maxW))).Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W > 0 && r.H > 0 {
			rad := min(float32(1), r.H/3)
			p.Fill(r, t.Color.BorderSubtle, rad)
			if clamped > 0 {
				p.Fill(ui.Rect{X: r.X, Y: r.Y, W: min(r.W, max(r.H, r.W*float32(clamped))), H: r.H}, barColor, rad)
			}
		}
	})
}
func SkeletonCard(title string, lines int, label string, captionLineH float32) {
	t := design.TokensOf()
	if captionLineH <= 0 {
		captionLineH = defaultSingleLineHeight(t.Type.Caption, 16)
	}
	minH := float32(lines)*max(float32(20), captionLineH+8) + t.Card.Padding*2 + t.Space.Rel.Group + Pick(title != "", max(float32(24), t.Type.Section*1.6), float32(0))
	design.ApplyMaterial(ui.Column().Style(style.MinWidth(0), style.MinHeight(minH), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.Padding)), design.MaterialCard).Children(func() {
		EmitIf(title != "", func() { Heading(title, 2) })
		design.Skeleton(design.SkeletonOptions{Lines: lines, Label: label})
	})
}
