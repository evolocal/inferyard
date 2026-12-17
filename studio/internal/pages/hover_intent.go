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

func frameNow() time.Time                      { return design.FrameNow() }
func pointInRect(x, y float32, r ui.Rect) bool { return design.PointInRect(x, y, r) }
func syncHoverCoordinator() *hoverCoordinator  { return design.SyncHoverCoordinator() }
func suppressTooltipFor(anchor ui.Element) {
	design.SuppressTooltipFor(anchor)
}
func studioTooltipGroup(container ui.Element, children func()) ui.Element {
	return design.TooltipGroup(container, children)
}
func studioTooltip(anchor ui.Element, text string) ui.Element {
	return design.Tooltip(anchor, text)
}
func studioTooltipVisual(anchor ui.Element, text string) ui.Element {
	return design.TooltipVisual(anchor, text)
}
func studioTooltipIfTruncated(el ui.Element, displayedText, fullText string, fontSize float32, bold bool) {
	design.TooltipIfTruncated(el, displayedText, fullText, fontSize, bold)
}
func withDisabledTooltip(tip string, render func() ui.Element) ui.Element {
	return design.WithDisabledTooltip(tip, render)
}
