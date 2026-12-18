package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type toastKind int

const (
	toastKindStatus toastKind = iota
	toastKindAction
	toastKindProgress
	toastKindDanger
	toastKindWarning
)

type toastSpec struct {
	ID            string
	Kind          toastKind
	Title         string
	Action        string
	OnAction      func()
	RestoredTitle string
	Duration      time.Duration
	Phase         int
	CloseOnly     bool
	FromProgress  bool
}

type toastRenderData struct {
	ID           string
	Kind         toastKind
	Phase        int
	CreatedAt    time.Time
	Duration     time.Duration
	ShowClose    bool
	FromProgress bool
}

type toastCountdownState struct {
	phase     int
	startedAt time.Time
	elapsed   time.Duration
	lastFrame time.Time
}

var toastResizeEase = ui.CubicBezier(0.32, 0.72, 0, 1)

func statusToastDuration(title string) time.Duration {
	switch n := utf8.RuneCountInString(strings.TrimSpace(title)); {
	case n <= 10:
		return 2000 * time.Millisecond
	case n <= 20:
		return 2600 * time.Millisecond
	default:
		return 3200 * time.Millisecond
	}
}

func (s *viewState) enqueueToast(spec toastSpec) {
	if strings.TrimSpace(spec.Title) != "" || spec.CloseOnly {
		s.pendingToasts = append(s.pendingToasts, spec)
		if !s.flushingToasts && safeCurrentContext() != nil && activeFrameViewState() == nil {
			s.flushToasts()
		}
	}
}

func (s *viewState) enqueueSimpleToast(id string, kind toastKind, title string, duration time.Duration) {
	if title = strings.TrimSpace(title); title != "" {
		s.enqueueToast(toastSpec{ID: id, Kind: kind, Title: title, Duration: duration})
	}
}

func (s *viewState) enqueueStatusToast(title string) {
	s.enqueueSimpleToast("studio-status-toast", toastKindStatus, title, statusToastDuration(title))
}

func (s *viewState) enqueueErrorToast(title string) {
	s.enqueueSimpleToast("studio-error-toast", toastKindDanger, title, 4*time.Second)
}

func (s *viewState) enqueueActionToast(id, title, actionLabel, restoredTitle string, duration time.Duration, onAction func()) {
	if duration < 5*time.Second {
		duration = 6 * time.Second
	}
	s.enqueueToast(toastSpec{
		ID: cmp.Or(id, "studio-action-toast"), Kind: toastKindAction, Title: strings.TrimSpace(title),
		Action: actionLabel, OnAction: onAction, RestoredTitle: strings.TrimSpace(restoredTitle), Duration: duration,
	})
}

func (s *viewState) enqueueProgressToast(id, title string) {
	s.enqueueToast(toastSpec{ID: cmp.Or(id, "studio-progress-toast"), Kind: toastKindProgress, Title: strings.TrimSpace(title), Duration: -1})
}

func (s *viewState) resolveProgressToast(id, title, actionLabel string, onAction func()) {
	s.enqueueToast(toastSpec{
		ID: cmp.Or(id, "studio-progress-toast"), Kind: toastKindStatus, Title: strings.TrimSpace(title),
		Action: actionLabel, OnAction: onAction, Duration: pick(actionLabel != "", 4*time.Second, 2200*time.Millisecond),
		Phase: 1, FromProgress: true,
	})
}

func (s *viewState) failProgressToast(id, title string) {
	s.enqueueToast(toastSpec{
		ID: cmp.Or(id, "studio-progress-toast"), Kind: toastKindDanger, Title: strings.TrimSpace(title),
		Duration: 4 * time.Second, Phase: 1, FromProgress: true,
	})
}

type toastRenderStore struct {
	byID            map[string]toastRenderData
	viewportMounted bool
}

func toastRenderDataStore() *toastRenderStore {
	return pageWindowState("pages.toast_render_data", func() toastRenderStore {
		return toastRenderStore{byID: map[string]toastRenderData{}}
	})
}

func setToastRenderData(id string, data toastRenderData) {
	if st := toastRenderDataStore(); st != nil {
		st.byID[id] = data
	}
}

func getToastRenderData(toast ui.Toast) toastRenderData {
	if st := toastRenderDataStore(); st != nil {
		if data, ok := st.byID[toast.ID]; ok {
			return data
		}
	}
	return toastRenderData{
		ID: toast.ID, Kind: toastKindStatus, Phase: 1,
		Duration: cmp.Or(toast.Timeout, statusToastDuration(toast.Title)), ShowClose: toast.Action != "",
	}
}

func deleteToastRenderDataIfPhase(id string, phase int) {
	if st := toastRenderDataStore(); st != nil {
		if cur, ok := st.byID[id]; ok && (phase == 0 || cur.Phase == phase) {
			delete(st.byID, id)
		}
	}
}

func (s *viewState) flushToasts() {
	if s.flushingToasts {
		return
	}
	s.flushingToasts = true
	defer func() { s.flushingToasts = false }()
	c := ui.Current()
	if s.pendingToast != "" {
		message := s.pendingToast
		s.pendingToast = ""
		s.enqueueStatusToast(message)
	}
	if len(s.pendingToasts) == 0 {
		return
	}
	queue := s.pendingToasts
	s.pendingToasts = nil
	now := frameNow()
	for _, spec := range queue {
		if spec.CloseOnly {
			c.CloseToast(spec.ID)
			deleteToastRenderDataIfPhase(spec.ID, 0)
			if s.activeToastID == spec.ID {
				s.activeToastID = ""
			}
			continue
		}
		if s.activeToastID != "" && s.activeToastID != spec.ID {
			c.CloseToast(s.activeToastID)
		}
		s.activeToastID = spec.ID
		s.toastPhase++
		phase := s.toastPhase
		timeout := cmp.Or(spec.Duration, statusToastDuration(spec.Title))
		var onAction func()
		if spec.OnAction != nil {
			specCopy := spec
			onAction = func() {
				specCopy.OnAction()
				if specCopy.RestoredTitle != "" {
					s.enqueueToast(toastSpec{ID: specCopy.ID, Kind: toastKindStatus, Title: specCopy.RestoredTitle, Duration: 1500 * time.Millisecond, Phase: 1})
					s.flushToasts()
				}
			}
		}
		setToastRenderData(spec.ID, toastRenderData{
			ID: spec.ID, Kind: spec.Kind, Phase: phase, CreatedAt: now, Duration: timeout,
			ShowClose: spec.Kind == toastKindAction || spec.Action != "", FromProgress: spec.FromProgress,
		})
		idCopy := spec.ID
		c.AddToast(ui.Toast{
			ID: spec.ID, Title: spec.Title, Timeout: timeout, Action: spec.Action, OnAction: onAction,
			OnClose: func() { deleteToastRenderDataIfPhase(idCopy, phase) },
		})
	}
}

func studioToasts() {
	if st := toastRenderDataStore(); st != nil {
		if st.viewportMounted {
			return
		}
		st.viewportMounted = true
	}
	interactiveToasts := ui.NewSignal(0).OwnedWrite()
	ui.ToastViewportBase(func(viewport ui.Element) {
		viewport.Style(
			style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Start),
			style.Margin(func() style.Edges {
				t := tokens()
				return style.Pad(t.Space.Inset.NestedY, t.Space.Inset.Surface, 0, t.Space.Inset.Surface)
			}),
		).IgnoreInput(func() bool { return interactiveToasts.Get() == 0 })
	}, func(parts ui.ToastParts) {
		t, reduced := tokens(), currentPreferences().ReduceMotion
		exitAttr := pick(reduced, style.Exit(style.Opacity(0)), style.Exit(style.Y(-6), style.Scale(0.96), style.Opacity(0)))
		pillAnim := ui.Animate(&ui.Transition{
			Animation:    ui.Animation{Duration: motionDuration(pick(reduced, toastReducedDuration, toastResizeDuration)), Ease: toastResizeEase},
			ExitDuration: motionDuration(motionToast.Tokens().Exit), ExitEase: ui.EaseIn,
			Position: !reduced, Width: true, Height: true, Colors: reduced, Opacity: true, Pose: !reduced,
		})
		data := getToastRenderData(parts.Toast)
		interactive := data.ShowClose || parts.Action != ""
		if interactive {
			interactiveToasts.Update(func(n int) int { return n + 1 })
			ui.OnCleanup(func() { interactiveToasts.Update(func(n int) int { return max(0, n-1) }) })
		}
		hovered := ui.NewSignal(false)
		if interactive {
			parts.Root.OnHover(func(in bool) { hovered.Set(in) })
		} else {
			parts.Root.IgnoreInput(true)
		}
		pausedFn := func() bool { return interactive && (hovered.Get() || parts.Root.FocusWithin()) }
		padRight := pick(interactive, t.Space.Inset.NestedY, t.Space.Inset.NestedX)
		pill := applyShadow(
			parts.Root.Style(
				style.MinHeight(t.Control.MD+4), style.MaxWidth(560),
				style.Padding(t.Space.Inset.NestedY, padRight, t.Space.Inset.NestedY, t.Space.Inset.NestedY),
				style.Radius(t.Radius.Floating), style.Overflow(style.Clip),
				style.Background(t.Color.Elevated), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault),
				style.Origin(0.5, 0), pillAnim, exitAttr,
			),
			t.Elevation.MD,
		)
		edgeEntrance(pill, -1)
		hCenter(t.Space.Rel.Tight, func() {
			studioToastIcon(data, pausedFn, reduced)
			studioToastBody(parts, data, reduced)
		}).Style(style.MinWidth(0))
	})
}

func toastIconColorsAndGlyph(t designTokens, kind toastKind) (bg, fg style.Color, icon func() *ui.SVG) {
	switch kind {
	case toastKindDanger:
		return t.Color.Danger.SubtleBg, t.Color.Danger.Fg, remixicon.CircleAlert
	case toastKindWarning:
		return t.Color.Warning.SubtleBg, t.Color.Warning.Fg, remixicon.TriangleAlert
	default:
		return t.Color.Success.SubtleBg, t.Color.Success.Fg, remixicon.Check
	}
}

func studioToastIcon(data toastRenderData, pausedFn func() bool, reduced bool) {
	t := tokens()
	iconTransition := style.Of(
		ui.Animate(&ui.Transition{
			Animation:    ui.Animation{Duration: motionDuration(toastContentDuration), Ease: toastResizeEase},
			ExitDuration: motionDuration(toastIconExitDuration),
			ExitEase:     ui.EaseIn,
			Opacity:      true,
			Pose:         true,
		}),
		style.Enter(style.Scale(0.5), style.Rotate(-40), style.Blur(4), style.Opacity(0)),
		style.Exit(style.Scale(0.5), style.Blur(4), style.Opacity(0)),
	)
	if reduced {
		iconTransition = style.Of(
			ui.Animate(&ui.Transition{
				Animation:    ui.Animation{Duration: motionDuration(toastReducedDuration), Ease: ui.EaseOut},
				ExitDuration: motionDuration(toastReducedDuration),
				Opacity:      true,
			}),
			style.Enter(style.Opacity(0)),
			style.Exit(style.Opacity(0)),
		)
	}

	innerRadius := concentricRadius(t.Radius.Floating, t.Space.Rel.Tight)
	slotSize := max(float32(24), currentTheme().Rem(1.9))
	ui.Box().Style(style.Width(slotSize), style.Height(slotSize), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
		if data.Kind == toastKindProgress || ((data.Kind == toastKindStatus || data.Kind == toastKindDanger) && data.FromProgress) {
			bg, fg, pat := t.Color.Active.SubtleBg, t.Color.Active.Fg, dots.PatternOrbit
			switch data.Kind {
			case toastKindStatus:
				bg, fg, pat = t.Color.Success.SubtleBg, t.Color.Success.Fg, dots.PatternCheck
			case toastKindDanger:
				bg, fg, pat = t.Color.Danger.SubtleBg, t.Color.Danger.Fg, dots.PatternCross
			}
			ui.Box().Key("toast-dots-slot-"+data.ID).Style(style.Width(slotSize), style.Height(slotSize), style.Radius(innerRadius), style.Align(style.Center), style.Justify(style.Center), style.Background(bg)).Children(func() {
				dotStatusMorph("toast-dots-"+data.ID, pat, 16, fg, "")
			})
			return
		}
		slot := ui.Box().Key(fmt.Sprintf("toast-icon-%d-%d", data.Kind, data.Phase)).
			Style(style.Width(slotSize), style.Height(slotSize), style.Radius(innerRadius), style.Align(style.Center), style.Justify(style.Center), iconTransition)
		if data.Kind == toastKindAction {
			slot.Style(style.Background(t.Color.AccentSubtleBg)).Children(func() { studioCountdownRing(data, pausedFn, reduced) })
			return
		}
		bg, fg, glyph := toastIconColorsAndGlyph(t, data.Kind)
		slot.Style(style.Background(bg)).Children(func() {
			design.Icon(glyph).Style(style.Width(14), style.Height(14), style.TextColor(fg)).Role(ui.RoleNone)
		})
	})
}

func studioToastBody(parts ui.ToastParts, data toastRenderData, reduced bool) {
	t := tokens()
	exitAttr := style.Exit(style.Y(-5), style.Blur(4), style.Opacity(0))
	if reduced {
		exitAttr = style.Exit(style.Opacity(0))
	}
	contentTransition := style.Of(
		ui.Animate(&ui.Transition{
			Animation:    ui.Animation{Duration: motionDuration(toastContentDuration), Ease: toastResizeEase},
			ExitDuration: motionDuration(motionToast.Tokens().Exit),
			ExitEase:     motionEaseIn,
			Opacity:      true,
			Pose:         !reduced,
		}),
		exitAttr,
	)
	innerRadius := concentricRadius(t.Radius.Floating, t.Space.Rel.Tight)
	body := ui.Row().Key(fmt.Sprintf("toast-body-%d", data.Phase)).Style(style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.MinWidth(0), contentTransition)
	contentEntrance(body, motionToast, 0, 6)
	body.Children(func() {
		titleEl := ui.Text(parts.Title).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MaxWidth(420), style.MinWidth(0), style.MaxLines(2))
		studioTooltipIfTruncated(titleEl, parts.Title, parts.Title, t.Type.Body, false)
		if parts.Action != "" || data.ShowClose {
			hShrink(t.Space.Rel.Atomic, func() {
				if parts.Action != "" {
					btn := parts.ActionButton().Style(
						style.MinHeight(t.Control.SM),
						style.Padding(0, t.Space.Inset.NestedX),
						style.Radius(innerRadius),
						style.Align(style.Center),
						style.Justify(style.Center),
					).Label(parts.Action)
					applyHoverPressBg(btn, style.Transparent, t.Color.AccentSubtleBg, t.Color.AccentSelection, false)
					btn.Children(func() {
						ui.Text(parts.Action).Style(style.FontSize(t.Type.Caption), style.FontWeight(style.Bold), style.TextColor(t.Color.Active.Fg), style.SingleLine(true))
					})
				}
				if data.ShowClose {
					closeLabel := tr("common.toast.dismiss")
					closeBtn := parts.CloseButton().Style(
						style.Width(t.Control.SM),
						style.Height(t.Control.SM),
						style.Radius(innerRadius),
						style.Align(style.Center),
						style.Justify(style.Center),
					).Label(closeLabel)
					applyHoverPressBg(closeBtn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
					closeBtn.Children(func() { remixicon.Icon(remixicon.X, 14, t.Color.FgSecondary, closeBtn) })
					studioTooltip(closeBtn, closeLabel)
				}
			})
		}
	})
}

func studioCountdownRing(data toastRenderData, pausedFn func() bool, reduced bool) {
	c := ui.Current()
	t, now := tokens(), frameNow()
	total := data.Duration
	if total <= 0 {
		total = 6 * time.Second
	}
	cd := &toastCountdownState{phase: data.Phase, startedAt: now, lastFrame: now}
	secsSig := ui.NewSignal(max(1, int(math.Ceil(total.Seconds()))))
	paused := false
	var cancelTimer func()
	clearTimer := func() {
		if cancelTimer != nil {
			cancelTimer()
			cancelTimer = nil
		}
	}
	ui.OnCleanup(clearTimer)

	ringSize := max(float32(24), currentTheme().Rem(1.9))
	rad := ringSize/2 - 3.5
	ring := ui.Box().Style(style.Width(ringSize), style.Height(ringSize), style.Align(style.Center), style.Justify(style.Center))

	var scheduleReduced func()
	scheduleReduced = func() {
		clearTimer()
		if !reduced || paused {
			return
		}
		remaining := max(0, total-cd.elapsed)
		if remaining <= 0 {
			return
		}
		secs := max(1, int(math.Ceil(remaining.Seconds())))
		wait := remaining - time.Duration(secs-1)*time.Second + 15*time.Millisecond
		if wait <= 0 {
			wait = 200 * time.Millisecond
		}
		cancelTimer = c.After(wait, func() {
			cancelTimer = nil
			tNow := c.Now()
			if !paused && !cd.lastFrame.IsZero() {
				if delta := tNow.Sub(cd.lastFrame); delta > 0 && delta < 2*time.Second {
					cd.elapsed += delta
				}
			}
			cd.lastFrame = tNow
			rem := max(0, total-cd.elapsed)
			secsSig.Set(max(1, int(math.Ceil(rem.Seconds()))))
			ring.Repaint()
			scheduleReduced()
		})
	}

	ui.Effect(func() {
		nextPaused := pausedFn()
		if nextPaused != paused {
			paused = nextPaused
			cd.lastFrame = c.Now()
			if paused {
				clearTimer()
			} else {
				scheduleReduced()
				ring.Repaint()
			}
		}
	})
	if reduced {
		scheduleReduced()
	}

	ring.Draw(func(p *ui.Painter, r ui.Rect) {
		pNow := p.Now()
		if !paused && !cd.lastFrame.IsZero() {
			if delta := pNow.Sub(cd.lastFrame); delta > 0 && delta < 2*time.Second {
				cd.elapsed += delta
			}
		}
		cd.lastFrame = pNow
		remaining := max(0, total-cd.elapsed)
		fraction := float64(remaining) / float64(total)
		secs := max(1, int(math.Ceil(remaining.Seconds())))
		if secs != secsSig.Peek() {
			c.Post(func() { secsSig.Set(secs) })
		}
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		p.Border(ui.Rect{X: cx - rad, Y: cy - rad, W: rad * 2, H: rad * 2}, t.Color.Active.Solid.Alpha(.18), 1.75, rad)
		if fraction > 0.01 {
			start := -math.Pi / 2
			p.StrokePolyline(arcPoints(cx, cy, rad, start, start+2*math.Pi*fraction, 24), 1.75, t.Color.Active.Solid)
		}
		if !paused && remaining > 0 && !reduced && !p.ReduceMotion() {
			p.RepaintNext()
		}
	}).Children(func() {
		ui.Textf("%d", secsSig).Style(style.FontSize(currentTheme().Rem(.80)), style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
	})
}

func arcPoints(cx, cy, radius float32, startAngle, endAngle float64, segments int) [][2]float32 {
	segments = max(2, segments)
	pts := make([][2]float32, 0, segments+1)
	for i := 0; i <= segments; i++ {
		a := startAngle + (endAngle-startAngle)*float64(i)/float64(segments)
		pts = append(pts, [2]float32{cx + radius*float32(math.Cos(a)), cy + radius*float32(math.Sin(a))})
	}
	return pts
}
