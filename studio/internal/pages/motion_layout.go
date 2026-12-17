package pages

import (
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

type (
	motionKind     = design.MotionKind
	motionTokenSet = design.MotionTokenSet
	viewSwap       = design.ViewSwap
)

type staggerList struct{ inner *design.StaggerList }

func (l *staggerList) item(key string, fn func()) { l.inner.Item(key, fn) }
func (l *staggerList) end()                       { l.inner.End() }

const (
	motionMenu      = design.MotionMenu
	motionSubmenu   = design.MotionSubmenu
	motionPanel     = design.MotionPanel
	motionPreview   = design.MotionPreview
	motionTooltip   = design.MotionTooltip
	motionAccordion = design.MotionAccordion
	motionList      = design.MotionList
	motionToast     = design.MotionToast
	motionPage      = design.MotionPage
	motionSheet     = design.MotionSheet
	motionKindCount = design.MotionKindCount

	buttonTransformDuration = design.ButtonTransformDuration
	buttonShadowDuration    = design.ButtonShadowDuration
	buttonColorDuration     = design.ButtonColorDuration
	notifStackCardDuration  = design.NotifStackCardDuration
	toastResizeDuration     = design.ToastResizeDuration
	toastReducedDuration    = design.ToastReducedDuration
	toastContentDuration    = design.ToastContentDuration
	toastIconExitDuration   = design.ToastIconExitDuration
	tabIndicatorDuration    = design.TabIndicatorDuration
	statusDotPulseDuration  = design.StatusDotPulseDuration
)

var (
	motionEaseOut    = design.MotionEaseOut
	motionEaseIn     = design.MotionEaseIn
	motionEaseRecede = design.MotionEaseRecede
)

func motionDuration(d time.Duration) time.Duration {
	return design.MotionDuration(d)
}
func motionAnimated() bool                  { return design.MotionAnimated() }
func motionBounceEase(y1 float64) ui.Easing { return design.MotionBounceEase(y1) }
func springFromRatio(ratio float64, land time.Duration) (stiffness, damping float64) {
	return design.SpringFromRatio(ratio, land)
}
func bezierPeak(x1, y1, x2 float64) (peak, at float64) { return design.BezierPeak(x1, y1, x2) }
func springPeak(stiffness, damping float64) (peak float64, at time.Duration) {
	return design.SpringPeak(stiffness, damping)
}
func panelSpring() ui.Animation { return design.PanelSpring() }
func beginViewSwap(host ui.Element, key string, order int, horizontal bool) viewSwap {
	return design.BeginViewSwap(host, key, order, horizontal)
}
func beginViewSwapKeyed(slot string, host ui.Element, key string, order int, horizontal bool) viewSwap {
	return design.BeginViewSwapKeyed(slot, host, key, order, horizontal)
}
func tabPanel(key string, index int, gap float32, fn func()) {
	design.TabPanel(key, index, gap, fn)
}
func beginStaggerList(host ui.Element, gap float32) *staggerList {
	return &staggerList{inner: design.BeginStaggerList(host, gap)}
}
func componentFoldKeyed(key, title string, fn func()) {
	design.FoldKeyed(key, title, fn)
}
func foldKeyedWith(key, title string, compact, withDivider bool, fn func()) {
	design.FoldKeyedWith(key, title, compact, withDivider, fn)
}
func componentFold(title string, fn func()) { design.Fold(title, fn) }
func foldArrow(degrees float32) ui.Element  { return design.FoldArrow(degrees) }
