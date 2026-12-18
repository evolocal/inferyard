package pages

import (
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
)

func collapseTransition() s.Attr        { return design.CollapseTransition() }
func sizeHeightTransition() s.Attr      { return design.SizeHeightTransition() }
func siblingPositionTransition() s.Attr { return design.SiblingPositionTransition() }
func collapseReveal(key string, visible bool, gap float32, fn func()) {
	design.CollapseReveal(key, visible, gap, fn)
}

type collapseSpacing = design.CollapseSpacing

func collapseRevealPadded(key string, visible bool, sp collapseSpacing, fn func()) {
	design.CollapseRevealPadded(key, visible, sp, fn)
}
func captionLineHeight() float32 {
	return cachedMeasuredLineHeight(tokens().Type.Caption, 16)
}
func badgeRowMinHeight() float32 {
	return max(float32(28), captionLineHeight()+tokens().Space.Rel.Atomic*2+2)
}
func shellLabelLineHeight() float32 {
	return cachedMeasuredLineHeight(tokens().Type.ShellLabel, 13)
}
func boldStableWidth(label string, size float32) float32 {
	return float32(math.Ceil(float64(cachedMeasureTextWidth(label, size, 700, hasDigit(label))))) + 2
}
func tabularSampleWidth(sample string, size float32, weight int) float32 {
	return float32(math.Ceil(float64(cachedMeasureTextWidth(sample, size, weight, true)))) + 2
}
func kvLabelWidth() float32 { return design.KVLabelWidth() }

type busyHoldButtonKey struct {
	variant design.ButtonVariant
	label   string
}

type busyHoldButtonState struct {
	idleWidth  float32
	lastLabel  string
	prevIdle   bool
	active     bool
	startedAt  time.Time
	shownAt    time.Time
	showing    bool
	showingSig *ui.Signal[bool]
	cancel     func()
	timerGen   uint64
}

func tactileButtonHorizontalChrome(variant design.ButtonVariant, m tactileButtonMetrics) float32 {
	if variant == design.ButtonLink {
		return m.ArrowNudgeX + 4*m.U
	}
	return m.PaddingX*2 + m.Border*2
}

func updateBusyHoldSpinnerState(c *ui.Context, st *busyHoldButtonState, active bool) bool {
	clearTimer := func() {
		st.timerGen++
		if st.cancel != nil {
			st.cancel()
			st.cancel = nil
		}
	}
	if st.showingSig == nil {
		st.showingSig = ui.NewSignal(false).OwnedWrite()
	}
	if c == nil {
		clearTimer()
		st.active = active
		st.showing = active
		st.showingSig.Set(active)
		return active
	}
	now := c.Now()
	if active {
		if !st.active {
			st.active = true
			st.startedAt = now
		}
		if st.showing {
			// Already visible (e.g. rapid retry during LoadingMinShow): cancel pending hide
			// without resetting shownAt so minimum display time is not restarted.
			clearTimer()
			st.showingSig.Set(true)
		} else if elapsed := now.Sub(st.startedAt); elapsed < design.LoadingDelay {
			clearTimer()
			st.showingSig.Set(false)
			st.cancel = c.After(design.LoadingDelay-elapsed, func() {
				st.cancel = nil
				if !st.active {
					return
				}
				if !st.showing {
					st.showing = true
					st.shownAt = c.Now()
				}
				st.showingSig.Set(true)
			})
		} else {
			clearTimer()
			st.showing, st.shownAt = true, now
			st.showingSig.Set(true)
		}
	} else {
		st.active = false
		st.startedAt = time.Time{}
		if st.showing {
			if shownFor := now.Sub(st.shownAt); shownFor < design.LoadingMinShow {
				clearTimer()
				st.showingSig.Set(true)
				st.cancel = c.After(design.LoadingMinShow-shownFor, func() {
					st.cancel = nil
					if st.active {
						return
					}
					st.showing = false
					st.shownAt = time.Time{}
					st.showingSig.Set(false)
				})
			} else {
				clearTimer()
				st.showing, st.shownAt = false, time.Time{}
				st.showingSig.Set(false)
			}
		} else {
			clearTimer()
			st.showingSig.Set(false)
		}
	}
	if st.cancel != nil {
		gen := st.timerGen
		ui.OnCleanup(func() {
			if st.timerGen == gen && st.cancel != nil {
				st.cancel()
				st.cancel = nil
			}
		})
	}
	return st.showing
}

func busyHoldButton(variant design.ButtonVariant, label string, active bool) ui.Element {
	c := ui.Current()
	m := tactileButtonMetricsFor(sizeMD)
	b := applyButtonVariantStyle(styleButtonSize(design.Button("", variant), sizeMD), variant, sizeMD).Label(label)
	st := pageWindowState(busyHoldButtonKey{variant: variant, label: label}, func() busyHoldButtonState {
		return busyHoldButtonState{lastLabel: label, showingSig: ui.NewSignal(false).OwnedWrite()}
	})
	if st == nil {
		st = &busyHoldButtonState{lastLabel: label, showingSig: ui.NewSignal(false).OwnedWrite()}
	}
	showSpinner := updateBusyHoldSpinnerState(c, st, active)
	if st.lastLabel != label && !active && !showSpinner {
		st.lastLabel = label
		st.idleWidth = 0
		st.prevIdle = false
	}
	textW := cachedMeasureTextWidth(label, m.LabelSize, 600, false)
	chromeW := tactileButtonHorizontalChrome(variant, m)
	naturalW := float32(math.Ceil(float64(textW))) + chromeW
	if !showSpinner && st.prevIdle && (!active || st.idleWidth <= 0) {
		if measured := b.LayoutBounds().W; measured > 0 {
			st.idleWidth = measured
		}
	}
	st.prevIdle = !active && !showSpinner
	applyButtonOpticalPaddingWithMetrics(b, m, buttonIconNone)
	ui.Effect(func() {
		show := st.showingSig.Get()
		if sz := b.Size().Get(); sz.Width > 0 && !active && !show {
			st.idleWidth = sz.Width
		}
	})
	dark := c != nil && ui.Untrack(c.Theme).Dark
	spinnerColor := tactileButtonTokensFor(variant, dark).Rest.Label
	b.Children(func() {
		ui.DynamicOn(st.showingSig.Get, func(show bool) {
			if show {
				holdW := st.idleWidth
				if holdW <= 0 {
					holdW = naturalW
				}
				innerW := max(m.IconSize, holdW-chromeW)
				ui.Row().Style(s.Width(innerW), s.Justify(s.Center), s.Align(s.Center)).Children(func() {
					dotLoader(dots.PatternSpinner, m.IconSize, spinnerColor, trf("common.loading.action_busy", "label", label))
				})
				return
			}
			lblEl := ui.Text(label).Style(s.FontSize(m.LabelSize), s.FontWeight(600), s.MinWidth(0), s.SingleLine(true))
			tooltipOnParentIfTruncated(b, lblEl, label, m.LabelSize, 600)
		})
	})
	return b
}

type morphingButtonKey struct {
	key string
}

type morphingButtonState struct {
	curLabel string
	lastW    float32
}

func morphingLabelButton(key string, variant design.ButtonVariant, size controlSize, label string) ui.Element {
	c := ui.Current()
	m := tactileButtonMetricsFor(size)
	b := applyButtonVariantStyle(styleButtonSize(design.Button("", variant).Key(key), size), variant, size).Label(label)
	labelFeat := pick(hasDigit(label), "tnum", "")
	textW := cachedMeasureTextWidth(label, m.LabelSize, 600, labelFeat != "")
	targetW := float32(math.Ceil(float64(textW))) + tactileButtonHorizontalChrome(variant, m) + 2

	st := pageWindowState(morphingButtonKey{key: key}, func() morphingButtonState {
		return morphingButtonState{curLabel: label, lastW: targetW}
	})
	prevLabel := ""
	startW := targetW
	if st != nil {
		if st.curLabel != label {
			prevLabel = st.curLabel
			if st.lastW > 0 {
				startW = st.lastW
			}
			st.curLabel = label
		} else if st.lastW > 0 {
			startW = st.lastW
		}
		st.lastW = targetW
	}

	k := motionPage
	tk := k.Tokens()
	morphDur := max(k.Dur(tk.Duration), time.Millisecond)
	fadeDur := max(k.Dur(tk.Fade), time.Millisecond)
	reduced := !motionAnimated()

	var wAnim *ui.Animated
	if !reduced && startW != targetW {
		wAnim = ui.NewAnimated(startW, ui.Animation{Duration: morphDur, Ease: motionEaseOut})
		wAnim.Set(targetW)
		b.Style(s.Width(wAnim.Get), s.MaxWidth(s.Percent(100)), s.MinWidth(0), s.Justify(s.Center), s.Align(s.Center))
		if st != nil {
			ui.Effect(func() { st.lastW = wAnim.Get() })
		}
	} else {
		b.Style(s.Width(targetW), s.MaxWidth(s.Percent(100)), s.MinWidth(0), s.Justify(s.Center), s.Align(s.Center))
	}

	var fadeAnim *ui.Animated
	var showPrev *ui.Signal[bool]
	if !reduced && prevLabel != "" {
		fadeAnim = ui.NewAnimated(0, ui.Animation{Duration: fadeDur, Ease: ui.EaseOut, NonMotion: true})
		fadeAnim.Set(1)
		showPrev = ui.NewSignal(true)
		if c != nil {
			cancel := c.After(fadeDur, func() { showPrev.Set(false) })
			ui.OnCleanup(cancel)
		}
	}

	var cur ui.Element
	b.Children(func() {
		ui.Box().Style(s.Width(s.Fill), s.MinWidth(0), s.Overflow(s.Clip), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
			if showPrev != nil {
				ui.Show(showPrev, func() {
					prevAttrs := []s.Attr{s.FontSize(m.LabelSize), s.FontWeight(600), s.MinWidth(0), s.SingleLine(true)}
					if hasDigit(prevLabel) {
						prevAttrs = append(prevAttrs, s.FontFeatures("tnum"))
					}
					ui.Box().Style(
						s.Position(s.Absolute), s.Left(0), s.Right(0), s.Top(0), s.Bottom(0),
						s.Align(s.Center), s.Justify(s.Center),
						ui.LiveOpacity(func() float32 { return max(0, min(1, 1-fadeAnim.Get())) }),
					).PassThrough(true).Children(func() {
						ui.Text(prevLabel).Style(prevAttrs...)
					})
				})
			}
			curAttrs := []s.Attr{s.FontSize(m.LabelSize), s.FontWeight(600), s.MinWidth(0), s.SingleLine(true)}
			if labelFeat != "" {
				curAttrs = append(curAttrs, s.FontFeatures(labelFeat))
			}
			if fadeAnim != nil {
				curAttrs = append(curAttrs, ui.LiveOpacity(fadeAnim))
			}
			cur = ui.Text(label).Style(curAttrs...)
		})
	})
	tooltipOnParentIfTruncated(b, cur, label, m.LabelSize, 600)
	return b
}

func stableFieldMessageSlot(hint, errMsg string) ui.Element {
	t := tokens()
	lineH := captionLineHeight()
	var msgEl ui.Element
	slot := ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.MinHeight(lineH), sizeHeightTransition())
	slot.Children(func() {
		switch {
		case errMsg != "":
			msgEl = prettyText(errMsg).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.Danger.Fg)).Role(ui.RoleAlert)
		case hint != "":
			msgEl = prettyText(hint).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary))
		default:
			ui.Box().Style(s.Height(lineH))
		}
	})
	return msgEl
}

func selectFieldStableHint[T comparable](name, description string, selected *T, options []design.NativeSelectOption[T]) {
	studioSelectField(studioSelectFieldSpec[T]{Name: name, Description: description, Selected: selected, Options: options, StableHint: true})
}

func elapsedPillMinWidth() float32 {
	t := tokens()
	sample := trf("common.elapsed.running", "duration", formatElapsedDurationFor(contextLocale(), 59*time.Minute+59*time.Second))
	return tabularSampleWidth(sample, t.Type.Caption, 400)
}
