package pages

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

const (
	layoutMaxWorkbench        = float32(1360)
	layoutBreakWorkbench      = float32(1080)
	layoutMaxSplitInspector   = float32(1440)
	layoutBreakSplitInspector = float32(1080)
	layoutMaxFocusedFlow      = float32(1240)
	layoutMaxFocusedDualEmpty = float32(1120)
	layoutBreakFocusedDual    = float32(960)
	layoutMaxDataCanvas       = float32(1440)
	layoutMaxAdaptiveGrid     = float32(1480)
	modelCardMinWidth         = float32(400)
	layoutInspectorDefaultW   = float32(380)
	layoutInspectorMinW       = float32(320)
	layoutInspectorMaxW       = float32(440)
)

// adaptiveGridColumns computes responsive column count for an available width,
// clamping to [1, maxCols] and accounting for the active font scale when inside a UI context.
func adaptiveGridColumns(availW, minCardW, gap float32, maxCols int) int {
	if maxCols <= 1 || availW <= 0 || minCardW <= 0 {
		return 1
	}
	if gap < 0 {
		gap = 0
	}
	need := minCardW
	if safeCurrentContext() != nil {
		need = minCardW * fontScaleFactor()
	}
	cols := int((availW + gap + 1e-3) / (need + gap))
	return max(1, min(maxCols, cols))
}

func clampInspectorWidth(w float32) float32 {
	if w <= 0 {
		return layoutInspectorDefaultW
	}
	return max(layoutInspectorMinW, min(layoutInspectorMaxW, w))
}

func centeredInnerWidth(availW, maxW float32) float32 {
	if maxW <= 0 {
		return availW
	}
	if availW <= 0 {
		return maxW
	}
	return min(availW, maxW)
}

// centeredCanvas horizontally centers its child column up to maxW while filling 100% width
// below maxW, propagating the exact effective inner width via withContainerWidthHint.
func centeredCanvas(maxW float32, fn func()) ui.Element {
	outer := ui.Row().Style(fillMin0, style.Justify(style.Center))
	availW := containerWidth(outer, 0)
	innerW := centeredInnerWidth(availW, maxW)
	outer.Children(func() {
		ui.Column().Style(fillMin0, styleIf(maxW > 0, style.MaxWidth(maxW))).Children(func() {
			emitIf(fn != nil, func() {
				withContainerWidthHint(innerW, fn)
			})
		})
	})
	return outer
}

// layoutWorkbench renders an asymmetric 7:5 two-column workbench centered up to 1360px
// at content widths >= 1080px, stacking primary above secondary cleanly below the breakpoint.
func layoutWorkbench(primary, secondary func()) ui.Element {
	return layoutWorkbenchRatio(layoutMaxWorkbench, layoutBreakWorkbench, 7, 5, primary, secondary)
}

// layoutWorkbenchRatio renders a centered two-column workbench with custom max width,
// responsive stack breakpoint, and column fraction ratio.
func layoutWorkbenchRatio(maxW, breakW float32, leftFr, rightFr float32, primary, secondary func()) ui.Element {
	t := design.TokensOf()
	gap := t.Space.Rel.Section
	if breakW <= 0 {
		breakW = layoutBreakWorkbench
	}
	if leftFr <= 0 {
		leftFr = 7
	}
	if rightFr <= 0 {
		rightFr = 5
	}
	return centeredCanvas(maxW, func() {
		effW := estimatedContentWidth()
		if primary == nil || secondary == nil || compactForWidth(effW, breakW) {
			ui.Column().Style(fillMin0, style.Gap(gap)).Children(func() {
				emitIf(primary != nil, primary)
				emitIf(secondary != nil, secondary)
			})
			return
		}
		totalFr := leftFr + rightFr
		avail := max(float32(0), effW-gap)
		leftW := max(float32(200), avail*(leftFr/totalFr))
		rightW := max(float32(200), avail*(rightFr/totalFr))
		ui.Box().Style(fillMin0, style.Columns(style.Tracks(style.Fr(leftFr), style.Fr(rightFr))), style.Gap(gap), style.Align(style.Start)).Children(func() {
			ui.Column().Style(fillMin0, style.Gap(t.Space.Rel.Group)).Children(func() {
				withContainerWidthHint(leftW, primary)
			})
			ui.Column().Style(fillMin0, style.Gap(t.Space.Rel.Group)).Children(func() {
				withContainerWidthHint(rightW, secondary)
			})
		})
	})
}

// layoutSplitInspector renders a centered master-detail split (max 1440px) with a flexible
// main column and a right-side inspector rail (clamped 320..440px, default 380px) at >= 1080px,
// stacking vertically below 1080px.
func layoutSplitInspector(mainFn, inspectorFn func(), inspectorWidth float32) ui.Element {
	t := design.TokensOf()
	gap := t.Space.Rel.Section
	inspW := clampInspectorWidth(inspectorWidth)
	return centeredCanvas(layoutMaxSplitInspector, func() {
		effW := estimatedContentWidth()
		if mainFn == nil || inspectorFn == nil || compactForWidth(effW, layoutBreakSplitInspector) {
			ui.Column().Style(fillMin0, style.Gap(gap)).Children(func() {
				emitIf(mainFn != nil, mainFn)
				emitIf(inspectorFn != nil, inspectorFn)
			})
			return
		}
		mainW := max(float32(240), effW-inspW-gap)
		ui.Box().Style(fillMin0, style.Columns(style.Tracks(style.Fr(1), style.Fixed(inspW))), style.Gap(gap), style.Align(style.Start)).Children(func() {
			ui.Column().Style(fillMin0, style.Gap(t.Space.Rel.Group)).Children(func() {
				withContainerWidthHint(mainW, mainFn)
			})
			ui.Column().Style(fillMin0, style.Gap(t.Space.Rel.Group)).Children(func() {
				withContainerWidthHint(inspW, inspectorFn)
			})
		})
	})
}

// layoutFocusedFlow centers focused configuration and workflow pages up to 1240px.
func layoutFocusedFlow(fn func()) ui.Element {
	return centeredCanvas(layoutMaxFocusedFlow, fn)
}

// layoutFocusedDualEmpty centers empty states up to 1120px in two equal columns at >= 960px,
// collapsing to a single column below 960px.
func layoutFocusedDualEmpty(leftFn, rightFn func()) ui.Element {
	t := design.TokensOf()
	gap := t.Space.Rel.Section
	return centeredCanvas(layoutMaxFocusedDualEmpty, func() {
		effW := estimatedContentWidth()
		if leftFn == nil || rightFn == nil || compactForWidth(effW, layoutBreakFocusedDual) {
			ui.Column().Style(fillMin0, style.Gap(gap)).Children(func() {
				emitIf(leftFn != nil, leftFn)
				emitIf(rightFn != nil, rightFn)
			})
			return
		}
		colW := max(float32(200), (effW-gap)/2)
		ui.Box().Style(fillMin0, style.Columns(style.Tracks(style.Fr(1), style.Fr(1))), style.Gap(gap), style.Align(style.Start)).Children(func() {
			ui.Column().Style(fillMin0, style.Gap(t.Space.Rel.Group)).Children(func() {
				withContainerWidthHint(colW, leftFn)
			})
			ui.Column().Style(fillMin0, style.Gap(t.Space.Rel.Group)).Children(func() {
				withContainerWidthHint(colW, rightFn)
			})
		})
	})
}

// layoutDataCanvas centers dense data tables and leaderboards up to 1440px.
func layoutDataCanvas(fn func()) ui.Element {
	return centeredCanvas(layoutMaxDataCanvas, fn)
}

// layoutAdaptiveGrid centers a responsive card grid up to 1480px, calculating column count
// from the real centered inner width and propagating each card's effective width hint to fn.
func layoutAdaptiveGrid(minCardW float32, maxCols int, gap float32, fn func(cols int)) ui.Element {
	t := design.TokensOf()
	if minCardW <= 0 {
		minCardW = modelCardMinWidth
	}
	if gap <= 0 {
		gap = t.Space.Rel.Group
	}
	return centeredCanvas(layoutMaxAdaptiveGrid, func() {
		effW := estimatedContentWidth()
		cols := adaptiveGridColumns(effW, minCardW, gap, maxCols)
		cardW := max(float32(180), (effW-gap*float32(max(0, cols-1)))/float32(max(1, cols)))
		gridCols(cols, gap).Children(func() {
			emitIf(fn != nil, func() {
				withContainerWidthHint(cardW, func() { fn(cols) })
			})
		})
	})
}
