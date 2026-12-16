package pages

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
)

func collapseTransition(c *ui.Context) ui.ElementTransition { return design.CollapseTransition(c) }
func sizeHeightTransition(c *ui.Context) ui.ElementTransition {
	return design.SizeHeightTransition(c)
}
func siblingPositionTransition(c *ui.Context) ui.ElementTransition {
	return design.SiblingPositionTransition(c)
}
func collapseReveal(c *ui.Context, key string, visible bool, gap float32, fn func()) {
	design.CollapseReveal(c, key, visible, gap, fn)
}

type collapseSpacing = design.CollapseSpacing

func collapseRevealPadded(c *ui.Context, key string, visible bool, sp collapseSpacing, fn func()) {
	design.CollapseRevealPadded(c, key, visible, sp, fn)
}
func captionLineHeight(c *ui.Context) float32 {
	return cachedMeasuredLineHeight(c, tokens(c).Type.Caption, 16)
}
func badgeRowMinHeight(c *ui.Context) float32 {
	return max(float32(28), captionLineHeight(c)+tokens(c).Space.Rel.Atomic*2+2)
}
func shellLabelLineHeight(c *ui.Context) float32 {
	return cachedMeasuredLineHeight(c, tokens(c).Type.ShellLabel, 13)
}
func boldStableWidth(c *ui.Context, label string, size float32) float32 {
	return float32(math.Ceil(float64(cachedMeasureTextWidth(c, label, size, 700, hasDigit(label))))) + 2
}
func tabularSampleWidth(c *ui.Context, sample string, size float32, weight int) float32 {
	return float32(math.Ceil(float64(cachedMeasureTextWidth(c, sample, size, weight, true)))) + 2
}
func kvLabelWidth(c *ui.Context) float32 { return design.KVLabelWidth(c) }

type busyHoldButtonState struct {
	idleWidth float32
	lastLabel string
	prevIdle  bool
}

func tactileButtonHorizontalChrome(variant components.ButtonVariant, m tactileButtonMetrics) float32 {
	if variant == components.ButtonLink {
		return m.ArrowNudgeX + 4*m.U
	}
	return m.PaddingX*2 + m.Border*2
}

func busyHoldButton(c *ui.Context, variant components.ButtonVariant, label string, active bool) ui.Element {
	m := tactileButtonMetricsFor(c, sizeMD)
	b := applyButtonVariantStyle(c, styleButtonSize(c, components.Button(c, "", variant), sizeMD), variant, sizeMD).Label(label)
	showSpinner := delayedVisible(c, b, "btn-spinner", active)
	st := ui.Local(b, "busy-hold-w", func() busyHoldButtonState {
		return busyHoldButtonState{lastLabel: label}
	})
	if st.lastLabel != label && !active && !showSpinner {
		st.lastLabel = label
		st.idleWidth = 0
		st.prevIdle = false
	}
	textW := cachedMeasureTextWidth(c, label, m.LabelSize, 600, false)
	naturalW := float32(math.Ceil(float64(textW))) + tactileButtonHorizontalChrome(variant, m)
	if !showSpinner && st.prevIdle && (!active || st.idleWidth <= 0) {
		if measured := b.LayoutBounds().W; measured > 0 {
			st.idleWidth = measured
		}
	}
	st.prevIdle = !active && !showSpinner
	applyButtonOpticalPaddingWithMetrics(b, m, buttonIconNone)
	if showSpinner {
		holdW := st.idleWidth
		if holdW <= 0 {
			holdW = naturalW
		}
		spinnerColor := tactileButtonTokensFor(variant, c.Theme().Dark).Rest.Label
		b.Width(holdW).Justify(ui.Center).AlignItems(ui.Center)
		b.Children(func() {
			dotLoader(c, dots.PatternSpinner, m.IconSize, spinnerColor, trf(c, "common.loading.action_busy", "label", label))
		})
		return b
	}
	var lblEl ui.Element
	b.Children(func() {
		lblEl = ui.Text(c, label).FontSize(m.LabelSize).FontWeight(600).MinWidth(0).SingleLine()
	})
	tooltipOnParentIfTruncated(c, b, lblEl, label, m.LabelSize, 600)
	return b
}

type morphingButtonState struct {
	curLabel  string
	prevLabel string
	changedAt time.Time
}

func morphingLabelButton(c *ui.Context, key string, variant components.ButtonVariant, size controlSize, label string) ui.Element {
	m := tactileButtonMetricsFor(c, size)
	b := applyButtonVariantStyle(c, styleButtonSize(c, components.Button(c.Key(key), "", variant), size), variant, size).Label(label)
	labelFeat := pick(hasDigit(label), "tnum", "")
	textW := cachedMeasureTextWidth(c, label, m.LabelSize, 600, labelFeat != "")
	targetW := float32(math.Ceil(float64(textW))) + tactileButtonHorizontalChrome(variant, m) + 2

	st := ui.Local(b, "morph-label", func() morphingButtonState {
		return morphingButtonState{curLabel: label}
	})
	now := c.Now()
	if st.curLabel != label {
		st.prevLabel = st.curLabel
		st.curLabel = label
		st.changedAt = now
	}

	k := motionPage
	tk := k.Tokens(c)
	morphDur := max(k.Dur(c, tk.Duration), time.Millisecond)
	fadeDur := max(k.Dur(c, tk.Fade), time.Millisecond)

	reduced := !motionAnimated(c)
	w := targetW
	if !reduced {
		w = b.AnimateWith("morph-w", targetW, morphDur, motionEaseOut)
	}
	b.Width(w).MaxWidthPercent(100).MinWidth(0).Justify(ui.Center).AlignItems(ui.Center)

	crossFading := !reduced && st.prevLabel != "" && !st.changedAt.IsZero() && now.Sub(st.changedAt) < fadeDur
	progress := float32(1)
	if crossFading {
		progress = float32(now.Sub(st.changedAt)) / float32(fadeDur)
		if progress < 0 {
			progress = 0
		} else if progress > 1 {
			progress = 1
		}
		c.After(16 * time.Millisecond)
	} else {
		st.prevLabel = ""
	}

	var cur ui.Element
	b.Children(func() {
		ui.Box(c).FillWidth().MinWidth(0).Clip().AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if crossFading {
				ui.Box(c).Absolute().Left(0).Right(0).Top(0).Bottom(0).
					AlignItems(ui.Center).Justify(ui.Center).Opacity(1 - progress).PassThrough().Children(func() {
					prevEl := ui.Text(c, st.prevLabel).FontSize(m.LabelSize).FontWeight(600).MinWidth(0).SingleLine()
					if hasDigit(st.prevLabel) {
						prevEl.FontFeatures("tnum")
					}
				})
			}
			cur = ui.Text(c, label).FontSize(m.LabelSize).FontWeight(600).MinWidth(0).SingleLine()
			if labelFeat != "" {
				cur.FontFeatures(labelFeat)
			}
			if crossFading {
				cur.Opacity(progress)
			}
		})
	})
	tooltipOnParentIfTruncated(c, b, cur, label, m.LabelSize, 600)
	return b
}

func stableFieldMessageSlot(c *ui.Context, hint, errMsg string) ui.Element {
	t := tokens(c)
	lineH := captionLineHeight(c)
	var msgEl ui.Element
	slot := ui.Column(c).FillWidth().MinWidth(0).MinHeight(lineH).
		Transition(sizeHeightTransition(c))
	slot.Children(func() {
		switch {
		case errMsg != "":
			msgEl = prettyText(c, errMsg).FontSize(t.Type.Caption).TextColor(t.Color.Danger.Fg).Role(ui.RoleAlert)
		case hint != "":
			msgEl = prettyText(c, hint).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		default:
			ui.Box(c).Height(lineH)
		}
	})
	return msgEl
}

func selectFieldStableHint[T comparable](c *ui.Context, name, description string, selected *T, options []components.NativeSelectOption[T]) {
	studioSelectField(c, studioSelectFieldSpec[T]{Name: name, Description: description, Selected: selected, Options: options, StableHint: true})
}

func elapsedPillMinWidth(c *ui.Context) float32 {
	t := tokens(c)
	sample := trf(c, "common.elapsed.running", "duration", formatElapsedDurationFor(contextLocale(c), 59*time.Minute+59*time.Second))
	return tabularSampleWidth(c, sample, t.Type.Caption, 400)
}
