package design

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type TooltipStyleOptions struct {
	FontSize   float32
	FontWeight int
	Monospace  bool
	AlignStart bool
	ShowArrow  bool
}

func tooltipPlacement(opts TooltipStyleOptions, offset float32) ui.Placement {
	align := s.Center
	if opts.AlignStart {
		align = s.Start
	}
	return ui.Placement{
		Side:       ui.SideTop,
		Align:      align,
		Offset:     offset,
		EdgeMargin: offset,
	}
}

func attachStyledTooltip(anchor ui.Element, textFn func() string, opts TooltipStyleOptions, allowLongPress bool) ui.Element {
	if !anchor.Valid() || textFn == nil {
		return ui.Element{}
	}
	coord := SyncHoverCoordinator()
	id := anchor.ID()
	key := anchorKey(id)
	offset := ui.Untrack(func() float32 { return TokensOf().Space.Rel.Tight })
	place := tooltipPlacement(opts, offset)
	anchor.TooltipPlacement(place)

	resolvedText := func() string {
		dismissed := coord.dismissedKey.Get()
		txt := textFn()
		if txt == "" || dismissed == key || coord.isSuppressed(id) {
			return ""
		}
		return txt
	}

	ui.TooltipBase(anchor, resolvedText, func(tip ui.Element) {
		styleLabelTipNode(tip, anchor, resolvedText, opts)
	})

	if allowLongPress {
		anchor.OnLongPress(func() {
			if ui.Untrack(resolvedText) != "" {
				coord.showTouch(id)
			}
		})
	}

	ui.Show(func() bool {
		active := coord.activeKey.Get()
		txt := resolvedText()
		return active == key && txt != ""
	}, func() {
		ui.AttachTo(anchor, place, func(tip ui.Element) {
			styleLabelTipNode(tip, anchor, resolvedText, opts)
			tip.OverlayShortcut(0, ui.KeyEscape, func() {
				coord.dismiss(id)
			})
		})
	})

	return ui.Element{}
}

func styleLabelTipNode(tip, target ui.Element, text func() string, opts TooltipStyleOptions) {
	c := ui.Current()
	t := ui.Untrack(TokensOf)
	theme := ui.Untrack(c.Theme)
	reduced := ui.Untrack(func() bool { return c.Preferences().ReduceMotion })
	fontSize := opts.FontSize
	if fontSize <= 0 {
		fontSize = t.Type.Caption
	}
	tip.Key("studio-label-tip").
		Lang(ContextLocale()).
		Style(
			s.MaxWidth(theme.Space(88)),
			s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX),
			s.Radius(t.Radius.Control),
			s.Background(t.Color.FgPrimary),
			s.TextColor(t.Color.Surface),
			s.Shadow(s.BoxShadow{X: 0, Y: 2, Blur: 8, Spread: 0, Color: s.RGBA(0, 0, 0, .18)}),
			TooltipTransition(reduced),
		).
		PassThrough(true).
		Role(ui.RoleTooltip).
		Hidden(func() bool { return text() == "" })
	if opts.ShowArrow {
		attachTooltipArrow(tip, target, opts.AlignStart, t.Color.FgPrimary)
	}
	tip.Children(func() {
		renderTooltipLabelText(text, fontSize, opts, t.Color.Surface)
	})
	TooltipEntrance(tip)
}

func attachTooltipArrow(tip, target ui.Element, alignStart bool, bg s.Color) {
	tip.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if r.W < 16 || r.H <= 0 {
			return
		}
		targetRect := target.Bounds()
		ax := r.X + min(float32(14), r.W/2)
		if !alignStart {
			ax = r.X + r.W/2
		}
		if targetRect.W > 0 {
			tx := targetRect.X + min(float32(14), targetRect.W/2)
			if !alignStart {
				tx = targetRect.X + targetRect.W/2
			}
			ax = max(r.X+8, min(r.X+r.W-8, tx))
		}
		var tri ui.Path
		if targetRect.H > 0 && r.Y >= targetRect.Y+targetRect.H-2 {
			tri.MoveTo(ax-4, r.Y).LineTo(ax, r.Y-4).LineTo(ax+4, r.Y).Close()
		} else {
			tri.MoveTo(ax-4, r.Y+r.H).LineTo(ax, r.Y+r.H+4).LineTo(ax+4, r.Y+r.H).Close()
		}
		p.FillPath(&tri, bg)
	})
}

func renderTooltipLabelText(text func() string, fontSize float32, opts TooltipStyleOptions, fg s.Color) {
	attrs := []s.Attr{s.FontSize(fontSize), s.TextColor(fg)}
	if opts.FontWeight >= 700 {
		attrs = append(attrs, s.FontWeight(s.Bold))
	} else if opts.FontWeight > 0 && opts.FontWeight != 400 {
		attrs = append(attrs, s.FontWeight(s.Weight(opts.FontWeight)))
	}
	if opts.Monospace {
		attrs = append(attrs, s.Font("monospace"))
	}
	ui.Text(text).Style(attrs...)
}

// ElementTextTruncated reports whether el's text was actually truncated by MyGo's
// shaper or differs from fullText (e.g. compact/group-truncated display string).
func ElementTextTruncated(el ui.Element, displayedText, fullText string, fontSize float32, weight int) bool {
	if fullText == "" || !el.Valid() {
		return false
	}
	if displayedText != fullText && !strings.Contains(displayedText, fullText) {
		return true
	}
	if el.Truncated().Get() {
		return true
	}
	lb := el.LayoutBounds()
	if lb.H > 0 && lb.W <= 1 && fontSize > 0 {
		return true
	}
	return false
}

func TooltipIfTruncated(el ui.Element, displayedText, fullText string, fontSize float32, bold bool) {
	weight := 400
	if bold {
		weight = 600
	}
	TooltipIfTruncatedStyled(el, displayedText, fullText, TooltipStyleOptions{
		FontSize:   fontSize,
		FontWeight: weight,
		AlignStart: true,
		ShowArrow:  true,
	})
}

func TooltipIfTruncatedStyled(el ui.Element, displayedText, fullText string, opts TooltipStyleOptions) {
	if fullText == "" || !el.Valid() {
		return
	}
	alwaysCut := displayedText != fullText && !strings.Contains(displayedText, fullText)
	if alwaysCut {
		el.Focusable().Label(fullText).Description(fullText)
		TooltipVisualStyled(el, fullText, opts)
		return
	}
	cut := el.Truncated()
	tipText := func() string {
		if cut.Get() {
			return fullText
		}
		if lb := el.LayoutBounds(); lb.H > 0 && lb.W <= 1 && opts.FontSize > 0 {
			return fullText
		}
		return ""
	}
	madeFocusable := false
	ui.Effect(func() {
		truncated := cut.Get()
		if !truncated {
			if lb := el.LayoutBounds(); lb.H > 0 && lb.W <= 1 && opts.FontSize > 0 {
				truncated = true
			}
		}
		if truncated {
			madeFocusable = true
			el.TabStop(true)
		} else if madeFocusable {
			el.TabStop(false)
		}
	})
	el.Label(func() string {
		if tipText() != "" {
			return fullText
		}
		return ""
	})
	attachStyledTooltip(el, tipText, opts, false)
}

// TooltipOnParentIfTruncated attaches a start-aligned full-text tooltip to an
// interactive parent without creating a nested Focusable() child inside it.
func TooltipOnParentIfTruncated(parent, textEl ui.Element, displayedText, fullText string, opts TooltipStyleOptions) {
	if fullText == "" || !parent.Valid() || !textEl.Valid() {
		return
	}
	opts.AlignStart = true
	opts.ShowArrow = true
	alwaysCut := displayedText != fullText && !strings.Contains(displayedText, fullText)
	if alwaysCut {
		parent.Description(fullText)
		TooltipVisualStyled(parent, fullText, opts)
		return
	}
	cut := textEl.Truncated()
	tipText := func() string {
		if cut.Get() {
			return fullText
		}
		if lb := textEl.LayoutBounds(); lb.H > 0 && lb.W <= 1 && opts.FontSize > 0 {
			return fullText
		}
		return ""
	}
	attachStyledTooltip(parent, tipText, opts, false)
}
