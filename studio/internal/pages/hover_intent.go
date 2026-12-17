package pages

import (
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

const (
	labelOpenDelay    = design.LabelOpenDelay
	labelWarmWindow   = design.LabelWarmWindow
	cardOpenDelay     = design.CardOpenDelay
	cardCloseGrace    = design.CardCloseGrace
	cardEnterDuration = design.CardEnterDuration
	cardExitDuration  = design.CardExitDuration

	pointerVelocityWindow       = design.PointerVelocityWindow
	pointerFastThresholdPxPerMs = design.PointerFastThresholdPxPerMs
)

type hoverCoordinator = design.HoverCoordinator

func frameNow(c *ui.Context) time.Time                     { return design.FrameNow(c) }
func pointInRect(x, y float32, r ui.Rect) bool             { return design.PointInRect(x, y, r) }
func syncHoverCoordinator(c *ui.Context) *hoverCoordinator { return design.SyncHoverCoordinator(c) }
func suppressTooltipFor(c *ui.Context, anchor ui.Element) {
	design.SuppressTooltipFor(c, anchor)
}
func studioTooltipGroup(c *ui.Context, container ui.Element, children func()) ui.Element {
	return design.TooltipGroup(c, container, children)
}
func studioTooltip(c *ui.Context, anchor ui.Element, text string) ui.Element {
	return design.Tooltip(c, anchor, text)
}
func studioTooltipVisual(c *ui.Context, anchor ui.Element, text string) ui.Element {
	return design.TooltipVisual(c, anchor, text)
}
func studioTooltipIfTruncated(c *ui.Context, el ui.Element, displayedText, fullText string, fontSize float32, bold bool) {
	design.TooltipIfTruncated(c, el, displayedText, fullText, fontSize, bold)
}
func withDisabledTooltip(c *ui.Context, tip string, render func() ui.Element) ui.Element {
	return design.WithDisabledTooltip(c, tip, render)
}
