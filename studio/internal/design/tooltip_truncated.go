package design

import (
	"strings"

	"github.com/egoist/mygo/ui"
)

type TooltipStyleOptions struct {
	FontSize   float32
	FontWeight int
	Monospace  bool
	AlignStart bool
	ShowArrow  bool
}

func renderLabelTipOverlayNode(c *ui.Context, coord *HoverCoordinator, target ui.Element, anchorID uint64, text string) ui.Element {
	return renderLabelTipOverlayNodeStyled(c, coord, target, anchorID, text, TooltipStyleOptions{})
}

func renderLabelTipOverlayNodeStyled(c *ui.Context, coord *HoverCoordinator, target ui.Element, anchorID uint64, text string, style TooltipStyleOptions) ui.Element {
	t := TokensOf(c)
	theme := c.Theme()
	tr := TooltipTransition(c, c.Preferences().ReduceMotion)
	atAnchor, selfAnchor := ui.AnchorTop, ui.AnchorBottom
	if style.AlignStart {
		atAnchor, selfAnchor = ui.AnchorTopStart, ui.AnchorBottomStart
	}
	fontSize := style.FontSize
	if fontSize <= 0 {
		fontSize = t.Type.Caption
	}
	tip := ui.Box(c.Key("studio-label-tip")).Lang(ContextLocale(c)).Absolute().PassThrough().Role(ui.RoleTooltip).
		MaxWidth(theme.Space(88)).
		Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX).
		Radius(t.Radius.Control).
		Background(t.Color.FgPrimary).
		TextColor(t.Color.Surface).
		Shadow(0, 2, 8, 0, ui.RGBA(0, 0, 0, .18)).
		AttachTo(target, atAnchor, selfAnchor).
		AttachEdgeMargin(t.Space.Rel.Tight).
		Margin(0, 0, t.Space.Rel.Tight, 0).
		Transition(tr)
	if style.ShowArrow {
		attachTooltipArrow(tip, target, style.AlignStart, t.Color.FgPrimary)
	}
	tip.Children(func() {
		renderTooltipLabelText(c, text, fontSize, style, t.Color.Surface)
	})
	if tip.OverlayShortcut(0, ui.KeyEscape) {
		coord.dismissedID = anchorID
		coord.touchID = 0
	}
	TooltipEntrance(c, tip)
	return tip
}

func attachTooltipArrow(tip, target ui.Element, alignStart bool, bg ui.Color) {
	targetRect := target.Bounds()
	tip.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if r.W < 16 || r.H <= 0 {
			return
		}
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

func renderTooltipLabelText(c *ui.Context, text string, fontSize float32, style TooltipStyleOptions, fg ui.Color) {
	txt := ui.Text(c, text).FontSize(fontSize).TextColor(fg)
	if style.FontWeight >= 700 {
		txt.Bold()
	} else if style.FontWeight > 0 && style.FontWeight != 400 {
		txt.FontWeight(style.FontWeight)
	}
	if style.Monospace {
		txt.Font("monospace")
	}
}

// ElementTextTruncated reports whether el's text was actually truncated by MyGo's
// shaper or differs from fullText (e.g. compact/group-truncated display string).
func ElementTextTruncated(c *ui.Context, el ui.Element, displayedText, fullText string, fontSize float32, weight int) bool {
	if fullText == "" || !el.Valid() {
		return false
	}
	if displayedText != fullText && !strings.Contains(displayedText, fullText) {
		return true
	}
	if el.Truncated() {
		return true
	}
	lb := el.LayoutBounds()
	if lb.H > 0 && lb.W <= 1 && fontSize > 0 {
		return true
	}
	return false
}

func TooltipIfTruncated(c *ui.Context, el ui.Element, displayedText, fullText string, fontSize float32, bold bool) {
	weight := 400
	if bold {
		weight = 600
	}
	TooltipIfTruncatedStyled(c, el, displayedText, fullText, TooltipStyleOptions{
		FontSize:   fontSize,
		FontWeight: weight,
		AlignStart: true,
		ShowArrow:  true,
	})
}

func TooltipIfTruncatedStyled(c *ui.Context, el ui.Element, displayedText, fullText string, style TooltipStyleOptions) {
	if fullText == "" || !el.Valid() {
		return
	}
	if !ElementTextTruncated(c, el, displayedText, fullText, style.FontSize, style.FontWeight) {
		return
	}
	el.Focusable().Label(fullText)
	if el.LongPressed() {
		SyncHoverCoordinator(c).touchID = el.ID()
	}
	el.Description(fullText)
	TooltipVisualStyled(c, el, fullText, style)
}

// TooltipOnParentIfTruncated attaches a start-aligned full-text tooltip to an
// interactive parent without creating a nested Focusable() child inside it.
func TooltipOnParentIfTruncated(c *ui.Context, parent, textEl ui.Element, displayedText, fullText string, style TooltipStyleOptions) {
	if fullText == "" || !parent.Valid() || !textEl.Valid() {
		return
	}
	if !ElementTextTruncated(c, textEl, displayedText, fullText, style.FontSize, style.FontWeight) {
		return
	}
	style.AlignStart = true
	style.ShowArrow = true
	parent.Description(fullText)
	TooltipVisualStyled(c, parent, fullText, style)
}
