package pages

import (
	"cmp"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) flushToasts(c *ui.Context) {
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
	now := frameNow(c)
	for _, spec := range queue {
		if spec.CloseOnly {
			c.CloseToast(spec.ID)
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
		timeout := spec.Duration
		if timeout == 0 {
			timeout = statusToastDuration(spec.Title)
		}
		var onAction func()
		if spec.OnAction != nil {
			specCopy := spec
			onAction = func() {
				specCopy.OnAction()
				if specCopy.RestoredTitle != "" {
					s.enqueueToast(toastSpec{ID: specCopy.ID, Kind: toastKindStatus, Title: specCopy.RestoredTitle, Duration: 1500 * time.Millisecond, Phase: 1})
				}
			}
		}
		c.AddToast(ui.Toast{
			ID: spec.ID, Title: spec.Title, Timeout: timeout, Action: spec.Action, OnAction: onAction,
			Data: toastRenderData{
				ID: spec.ID, Kind: spec.Kind, Phase: s.toastPhase, CreatedAt: now, Duration: timeout,
				ShowClose: spec.Kind == toastKindAction || spec.Action != "", FromProgress: spec.FromProgress,
			},
		})
	}
}

func studioToasts(c *ui.Context) {
	t, reduced := tokens(c), c.Preferences().ReduceMotion
	exitMotion := pick(reduced, &ui.Motion{Opacity: 0}, &ui.Motion{Y: -6, Scale: .96, Opacity: 0})
	exitDuration := motionDuration(c, motionToast.Tokens(c).Exit)
	resizeDuration := motionDuration(c, pick(reduced, toastReducedDuration, toastResizeDuration))

	ui.ToastViewportBase(c, func(viewport ui.Element, toasts []ui.Toast) {
		viewport.AlignItems(ui.Center).Justify(ui.Start).Padding(t.Space.Inset.NestedY, t.Space.Inset.Surface, t.Space.Inset.Surface, t.Space.Inset.Surface)
		if len(toasts) == 0 {
			return
		}
		toast := toasts[len(toasts)-1]
		data, ok := toast.Data.(toastRenderData)
		if !ok {
			data = toastRenderData{Kind: toastKindStatus, Phase: 1, Duration: statusToastDuration(toast.Title), ShowClose: toast.Action != ""}
		}
		parts := ui.ToastBase(c, toast)
		paused := viewport.Hovered() || viewport.FocusWithin()
		padRight := pick(data.ShowClose || toast.Action != "", t.Space.Inset.NestedY, t.Space.Inset.NestedX)
		pill := applyShadow(
			parts.Root.MinHeight(t.Control.MD+4).MaxWidth(560).
				Padding(t.Space.Inset.NestedY, padRight, t.Space.Inset.NestedY, t.Space.Inset.NestedY).
				Radius(t.Radius.Floating).Clip().Background(t.Color.Elevated).Border(1, t.Color.BorderDefault),
			t.Elevation.MD,
		).Transition(ui.ElementTransition{
			Duration: resizeDuration, Ease: toastResizeEase, ExitDuration: exitDuration, ExitEase: ui.EaseIn,
			Position: !reduced, Width: true, Height: true, Colors: reduced, Exit: exitMotion,
		})
		edgeEntrance(c, pill.TransformOrigin(.5, 0), -1)
		pill.Children(func() {
			hCenter(c, t.Space.Rel.Tight, func() {
				studioToastIcon(c, pill, data, paused, reduced)
				studioToastBody(c, parts, toast, data, reduced)
			}).MinWidth(0)
		})
	})
}

func toastIconColorsAndGlyph(t designTokens, kind toastKind) (bg, fg ui.Color, icon func() *ui.SVG) {
	switch kind {
	case toastKindDanger:
		return t.Color.Danger.SubtleBg, t.Color.Danger.Fg, remixicon.CircleAlert
	case toastKindWarning:
		return t.Color.Warning.SubtleBg, t.Color.Warning.Fg, remixicon.TriangleAlert
	default:
		return t.Color.Success.SubtleBg, t.Color.Success.Fg, remixicon.Check
	}
}

func studioToastIcon(c *ui.Context, host ui.Element, data toastRenderData, paused, reduced bool) {
	t := tokens(c)
	iconTransition := ui.ElementTransition{
		Duration: motionDuration(c, toastContentDuration), Ease: toastResizeEase, ExitDuration: motionDuration(c, toastIconExitDuration), ExitEase: ui.EaseIn,
		Enter: &ui.Motion{Scale: .5, Rotate: -40, Blur: 4, Opacity: 0}, Exit: &ui.Motion{Scale: .5, Blur: 4, Opacity: 0},
	}
	if reduced {
		iconTransition = ui.ElementTransition{
			Duration: motionDuration(c, toastReducedDuration), ExitDuration: motionDuration(c, toastReducedDuration),
			Enter: &ui.Motion{Opacity: 0}, Exit: &ui.Motion{Opacity: 0},
		}
	}

	innerRadius := concentricRadius(t.Radius.Floating, t.Space.Rel.Tight)
	slotSize := max(float32(24), c.Theme().Rem(1.9))
	ui.Box(c).Size(slotSize, slotSize).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
		if data.Kind == toastKindProgress || ((data.Kind == toastKindStatus || data.Kind == toastKindDanger) && data.FromProgress) {
			bg, fg, pat := t.Color.Active.SubtleBg, t.Color.Active.Fg, dots.PatternOrbit
			switch data.Kind {
			case toastKindStatus:
				bg, fg, pat = t.Color.Success.SubtleBg, t.Color.Success.Fg, dots.PatternCheck
			case toastKindDanger:
				bg, fg, pat = t.Color.Danger.SubtleBg, t.Color.Danger.Fg, dots.PatternCross
			}
			ui.Box(c.Key("toast-dots-slot-"+data.ID)).Size(slotSize, slotSize).Radius(innerRadius).
				AlignItems(ui.Center).Justify(ui.Center).Background(bg).Children(func() {
				dotStatusMorph(c, "toast-dots-"+data.ID, pat, 16, fg, "")
			})
			return
		}
		slot := ui.Box(c.Key(fmt.Sprintf("toast-icon-%d-%d", data.Kind, data.Phase))).
			Size(slotSize, slotSize).Radius(innerRadius).AlignItems(ui.Center).Justify(ui.Center).Transition(iconTransition)
		if data.Kind == toastKindAction {
			slot.Background(t.Color.AccentSubtleBg).Children(func() { studioCountdownRing(c, host, data, paused, reduced) })
			return
		}
		bg, fg, glyph := toastIconColorsAndGlyph(t, data.Kind)
		slot.Background(bg).Children(func() { components.Icon(c, glyph).Size(14, 14).TextColor(fg).Role(ui.RoleNone) })
	})
}

func studioToastBody(c *ui.Context, parts ui.ToastParts, toast ui.Toast, data toastRenderData, reduced bool) {
	t := tokens(c)
	contentTransition := ui.ElementTransition{
		Duration: motionDuration(c, toastContentDuration), Ease: toastResizeEase,
		ExitDuration: motionDuration(c, motionToast.Tokens(c).Exit), ExitEase: motionEaseIn,
		Exit: pick(reduced, &ui.Motion{Opacity: 0}, &ui.Motion{Y: -5, Blur: 4, Opacity: 0}),
	}
	innerRadius := concentricRadius(t.Radius.Floating, t.Space.Rel.Tight)
	body := ui.Row(c.Key(fmt.Sprintf("toast-body-%d", data.Phase))).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).MinWidth(0).Transition(contentTransition)
	contentEntrance(c, body, motionToast, 0, 6)
	body.Children(func() {
		titleEl := ui.Text(c, toast.Title).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).MaxWidth(420).MinWidth(0).MaxLines(2)
		studioTooltipIfTruncated(c, titleEl, toast.Title, toast.Title, t.Type.Body, false)
		if toast.Action != "" || data.ShowClose {
			hShrink(c, t.Space.Rel.Atomic, func() {
				if toast.Action != "" {
					btn := parts.ActionButton().MinHeight(t.Control.SM).Padding(0, t.Space.Inset.NestedX).Radius(innerRadius).
						AlignItems(ui.Center).Justify(ui.Center).Label(toast.Action)
					applyHoverPressBg(btn, ui.Color{}, t.Color.AccentSubtleBg, t.Color.AccentSelection, false)
					btn.Children(func() {
						ui.Text(c, toast.Action).FontSize(t.Type.Caption).Bold().TextColor(t.Color.Active.Fg).SingleLine()
					})
				}
				if data.ShowClose {
					closeLabel := tr(c, "common.toast.dismiss")
					closeBtn := parts.CloseButton().Size(t.Control.SM, t.Control.SM).Radius(innerRadius).
						AlignItems(ui.Center).Justify(ui.Center).Label(closeLabel)
					applyHoverPressBg(closeBtn, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
					closeBtn.Children(func() { remixicon.Icon(c, remixicon.X, 14, t.Color.FgSecondary, closeBtn) })
					studioTooltip(c, closeBtn, closeLabel)
				}
			})
		}
	})
}

func studioCountdownRing(c *ui.Context, host ui.Element, data toastRenderData, paused, reduced bool) {
	t, now := tokens(c), frameNow(c)
	cd := ui.Local(host, "countdown", func() toastCountdownState {
		return toastCountdownState{phase: data.Phase, startedAt: now, lastFrame: now}
	})
	if cd.phase != data.Phase {
		cd.phase, cd.startedAt, cd.elapsed, cd.lastFrame = data.Phase, now, 0, now
	} else {
		if !paused && !cd.lastFrame.IsZero() {
			if delta := now.Sub(cd.lastFrame); delta > 0 && delta < 2*time.Second {
				cd.elapsed += delta
			}
		}
		cd.lastFrame = now
	}
	total := data.Duration
	if total <= 0 {
		total = 6 * time.Second
	}
	remaining := max(0, total-cd.elapsed)
	fraction, secs := float64(remaining)/float64(total), max(1, int(math.Ceil(remaining.Seconds())))
	if reduced && !paused && remaining > 0 {
		if wait := remaining - time.Duration(secs-1)*time.Second + 15*time.Millisecond; wait > 0 {
			c.After(wait)
		}
	}

	ringSize := max(float32(24), c.Theme().Rem(1.9))
	rad := ringSize/2 - 3.5
	ui.Box(c).Size(ringSize, ringSize).AlignItems(ui.Center).Justify(ui.Center).Draw(func(p *ui.Painter, r ui.Rect) {
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		p.Stroke(ui.Rect{X: cx - rad, Y: cy - rad, W: rad * 2, H: rad * 2}, t.Color.Active.Solid.Alpha(.18), rad, 1.75)
		if fraction > 0.01 {
			start := -math.Pi / 2
			p.StrokePolyline(arcPoints(cx, cy, rad, start, start+2*math.Pi*fraction, 24), 1.75, t.Color.Active.Solid)
		}
		if !paused && remaining > 0 && !reduced {
			p.AnimationFrame()
		}
	}).Children(func() {
		ui.Text(c, fmt.Sprintf("%d", secs)).FontSize(c.Theme().Rem(.80)).Bold().FontFeatures("tnum").TextColor(t.Color.FgPrimary).SingleLine()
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
