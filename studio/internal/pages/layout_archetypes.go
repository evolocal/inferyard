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
	modelCardMinWidth         = float32(440)
	layoutInspectorDefaultW   = float32(380)
	layoutInspectorMinW       = float32(320)
	layoutInspectorMaxW       = float32(440)
)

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

func workbenchSectionHeaderMinHeight() float32 {
	return max(badgeRowMinHeight(), design.TactileButtonMetricsFor(design.SizeMD).Height)
}

func workbenchSection(gap float32, title string, trailing, body func()) ui.Element {
	t := design.TokensOf()
	return ui.Column().Style(fillMin0, style.Gap(gap)).Children(func() {
		hRow(t.Space.Rel.Tight, func() {
			tipTrunc(heading(title, 3).Style(growMin0, style.SingleLine(true)), title, t.Type.Section, true)
			emitIf(trailing != nil, trailing)
		}).Style(fillMin0, style.MinHeight(workbenchSectionHeaderMinHeight()))
		emitIf(body != nil, body)
	})
}

func layoutWorkbench(primary, secondary func()) ui.Element {
	return layoutWorkbenchRatio(layoutMaxWorkbench, layoutBreakWorkbench, 7, 5, primary, secondary)
}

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

func layoutFocusedFlow(fn func()) ui.Element {
	return centeredCanvas(layoutMaxFocusedFlow, fn)
}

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

func layoutDataCanvas(fn func()) ui.Element {
	return centeredCanvas(layoutMaxDataCanvas, fn)
}

func layoutAdaptiveGrid(minCardW float32, maxCols int, gap float32, fn func(cols int)) ui.Element {
	return layoutAdaptiveGridKeyed("", minCardW, maxCols, gap, fn)
}

func layoutAdaptiveGridKeyed(key string, minCardW float32, maxCols int, gap float32, fn func(cols int)) ui.Element {
	t := design.TokensOf()
	if minCardW <= 0 {
		minCardW = modelCardMinWidth
	}
	if gap <= 0 {
		gap = t.Space.Rel.Group
	}
	return centeredCanvas(layoutMaxAdaptiveGrid, func() {
		host := ui.Box().Style(fillMin0)
		if key != "" {
			host.Key("adaptive-grid-host-" + key)
		}
		effW := estimatedContentWidth()
		if measuredW := containerWidth(host, 0); measuredW > 0 && measuredW < effW {
			effW = measuredW
		}
		cols := adaptiveGridColumns(effW, minCardW, gap, maxCols)
		cardW := max(float32(180), (effW-gap*float32(max(0, cols-1)))/float32(max(1, cols)))
		host.Children(func() {
			gridCols(cols, gap).Children(func() {
				emitIf(fn != nil, func() {
					withContainerWidthHint(cardW, func() { fn(cols) })
				})
			})
		})
	})
}
