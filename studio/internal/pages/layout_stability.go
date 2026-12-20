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
	return cachedMeasuredLineHeight(design.TokensOf().Type.Caption, 16)
}
func badgeRowMinHeight() float32 {
	return max(float32(28), captionLineHeight()+design.TokensOf().Space.Rel.Atomic*2+2)
}
func shellLabelLineHeight() float32 {
	return cachedMeasuredLineHeight(design.TokensOf().Type.ShellLabel, 13)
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

func tactileButtonHorizontalChrome(variant design.ButtonVariant, m design.TactileButtonMetrics) float32 {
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
	m := design.TactileButtonMetricsFor(design.SizeMD)
	b := applyButtonVariantStyle(styleButtonSize(design.Button("", variant), design.SizeMD), variant, design.SizeMD).Label(label)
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
	spinnerColor := design.TactileButtonTokensFor(variant, dark).Rest.Label
	b.Children(func() {
		ui.DynamicOn(st.showingSig.Get, func(show bool) {
			if show {
				holdW := st.idleWidth
				if holdW <= 0 {
					holdW = naturalW
				}
				innerW := max(m.IconSize, holdW-chromeW)
				ui.Row().Style(s.Width(innerW), s.Justify(s.Center), s.Align(s.Center)).Children(func() {
					design.DotLoader(dots.PatternSpinner, m.IconSize, spinnerColor, trf("common.loading.action_busy", "label", label))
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
	curLabel      string
	prevLabel     string
	lastW         float32
	fromW         float32
	targetW       float32
	animStartedAt time.Time
}

func morphingLabelButton(key string, variant design.ButtonVariant, size design.ControlSize, label string) ui.Element {
	c := ui.Current()
	m := design.TactileButtonMetricsFor(size)
	b := applyButtonVariantStyle(styleButtonSize(design.Button("", variant).Key(key), size), variant, size).Label(label)
	labelFeat := pick(hasDigit(label), "tnum", "")
	textW := cachedMeasureTextWidth(label, m.LabelSize, 600, labelFeat != "")
	targetW := float32(math.Ceil(float64(textW))) + tactileButtonHorizontalChrome(variant, m) + 2

	st := pageWindowState(morphingButtonKey{key: key}, func() morphingButtonState {
		return morphingButtonState{curLabel: label, lastW: targetW, fromW: targetW, targetW: targetW}
	})

	k := design.MotionPage
	tk := k.Tokens()
	morphDur := max(k.Dur(tk.Duration), time.Millisecond)
	fadeDur := max(k.Dur(tk.Fade), time.Millisecond)
	reduced := !design.MotionAnimated()
	var now time.Time
	if c != nil {
		now = c.Now()
	}

	var (
		prevLabel string
		startW    = targetW
		remW      = morphDur
		fadeStart float32
		remFade   time.Duration
		startedAt time.Time
	)
	if st != nil {
		currentW := st.lastW
		if currentW <= 0 {
			currentW = targetW
		}
		switch {
		case reduced:
			st.curLabel, st.prevLabel = label, ""
			st.lastW, st.fromW, st.targetW, st.animStartedAt = targetW, targetW, targetW, time.Time{}
		case st.curLabel != label:
			st.prevLabel = st.curLabel
			st.curLabel = label
			st.fromW = currentW
			st.targetW = targetW
			st.animStartedAt = now
			startW = currentW
			remW = morphDur
			prevLabel = st.prevLabel
			fadeStart = 0
			remFade = fadeDur
			startedAt = now
		default:
			if st.targetW != targetW {
				st.fromW = currentW
				st.targetW = targetW
				st.animStartedAt = now
				startW = currentW
				remW = morphDur
				startedAt = now
			} else if !st.animStartedAt.IsZero() {
				elapsed := max(time.Duration(0), now.Sub(st.animStartedAt))
				startedAt = st.animStartedAt
				if elapsed < morphDur && currentW != targetW {
					startW = currentW
					remW = max(morphDur-elapsed, time.Millisecond)
				} else {
					st.lastW = targetW
					st.fromW = targetW
				}
				if st.prevLabel != "" {
					if elapsed < fadeDur {
						prevLabel = st.prevLabel
						fadeStart = min(float32(1), float32(elapsed)/float32(fadeDur))
						remFade = max(fadeDur-elapsed, time.Millisecond)
					} else {
						st.prevLabel = ""
					}
				}
				if elapsed >= morphDur && elapsed >= fadeDur {
					st.animStartedAt = time.Time{}
				}
			} else {
				st.lastW = targetW
				st.fromW = targetW
			}
		}
	}

	if !reduced && startW != targetW && remW > 0 {
		wAnim := ui.NewAnimated(startW, ui.Animation{Duration: remW, Ease: design.MotionEaseOut})
		wAnim.Set(targetW)
		b.Style(s.Width(wAnim.Get), s.MaxWidth(s.Percent(100)), s.MinWidth(0), s.Justify(s.Center), s.Align(s.Center))
		if st != nil {
			ui.Effect(func() { st.lastW = wAnim.Get() })
		}
	} else {
		if st != nil {
			st.lastW = targetW
		}
		b.Style(s.Width(targetW), s.MaxWidth(s.Percent(100)), s.MinWidth(0), s.Justify(s.Center), s.Align(s.Center))
	}

	var fadeAnim *ui.Animated
	var showPrev *ui.Signal[bool]
	if !reduced && prevLabel != "" && remFade > 0 {
		fadeAnim = ui.NewAnimated(fadeStart, ui.Animation{Duration: remFade, Ease: ui.EaseOut, NonMotion: true})
		fadeAnim.Set(1)
		showPrev = ui.NewSignal(true)
		if c != nil {
			cancel := c.After(remFade, func() {
				showPrev.Set(false)
				if st != nil && st.curLabel == label && st.animStartedAt.Equal(startedAt) {
					st.prevLabel = ""
				}
			})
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
	t := design.TokensOf()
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
	t := design.TokensOf()
	sample := trf("common.elapsed.running", "duration", formatElapsedDurationFor(design.ContextLocale(), 59*time.Minute+59*time.Second))
	return tabularSampleWidth(sample, t.Type.Caption, 400)
}

type underlineTabIndicatorKey struct {
	key any
}

type underlineTabIndicatorState struct {
	initialized   bool
	lastX         float32
	lastW         float32
	targetX       float32
	targetW       float32
	animStartedAt time.Time
}

func underlineTabIndicatorPersist(key any) *underlineTabIndicatorState {
	if key != nil {
		if st := pageWindowState(underlineTabIndicatorKey{key: key}, func() underlineTabIndicatorState {
			return underlineTabIndicatorState{}
		}); st != nil {
			return st
		}
	}
	return &underlineTabIndicatorState{}
}

func attachUnderlineTabIndicator(list ui.Element, key any, sig *ui.Signal[int], tabEls []ui.Element) {
	c, t := ui.Current(), design.TokensOf()
	in, h := t.Space.Inset.ControlCompact, float32(2)
	st := underlineTabIndicatorPersist(key)
	dur := max(design.MotionDuration(design.TabIndicatorDuration), time.Millisecond)
	anim := ui.Animation{Duration: dur, Ease: design.MotionEaseOut}
	initX, initW := float32(0), float32(0)
	if st.initialized {
		initX, initW = st.lastX, st.lastW
	}
	indX, indW := ui.NewAnimated(initX, anim), ui.NewAnimated(initW, anim)
	hasBounds := false
	var lastBounds ui.Rect
	lastTargetX, lastTargetW := initX, initW
	ui.Effect(func() {
		sig.Get()
		curX, curW := indX.Get(), indW.Get()
		if st.initialized {
			st.lastX, st.lastW = curX, curW
		}
		list.Repaint()
	})
	list.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if idx := sig.Peek(); idx >= 0 && idx < len(tabEls) && tabEls[idx].Valid() {
			lastBounds, hasBounds = tabEls[idx].LayoutBounds(), true
		}
		if !hasBounds {
			return
		}
		targetX, targetW := lastBounds.X-r.X+in, max(0, lastBounds.W-2*in)
		x, w := targetX, targetW
		jump := !st.initialized || !design.MotionAnimated()
		st.initialized = true
		if lastTargetX != targetX || lastTargetW != targetW {
			lastTargetX, lastTargetW = targetX, targetW
			tx, tw := targetX, targetW
			if jump {
				st.lastX, st.lastW, st.targetX, st.targetW, st.animStartedAt = tx, tw, tx, tw, time.Time{}
				c.Post(func() { indX.Jump(tx); indW.Jump(tw) })
			} else {
				now := c.Now()
				if st.targetX == tx && st.targetW == tw && !st.animStartedAt.IsZero() {
					if elapsed := now.Sub(st.animStartedAt); elapsed >= dur {
						st.lastX, st.lastW, st.animStartedAt = tx, tw, time.Time{}
						c.Post(func() { indX.Jump(tx); indW.Jump(tw) })
					} else {
						stepAnim := ui.Animation{Duration: max(dur-max(elapsed, 0), time.Millisecond), Ease: design.MotionEaseOut}
						c.Post(func() { indX.Animate(tx, stepAnim); indW.Animate(tw, stepAnim) })
					}
				} else {
					st.targetX, st.targetW, st.animStartedAt = tx, tw, now
					c.Post(func() { indX.Animate(tx, anim); indW.Animate(tw, anim) })
				}
			}
		}
		if !jump {
			x, w = indX.Peek(), indW.Peek()
		}
		if w > 0 {
			p.Fill(ui.Rect{X: r.X + x, Y: lastBounds.Y + lastBounds.H - h, W: w, H: h}, t.Color.Accent, h/2)
		}
	})
}
