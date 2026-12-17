package design

import (
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/l10n"
)

func CollapseTransition() s.Attr {
	if !MotionAnimated() {
		return s.Attr{}
	}
	k := MotionAccordion
	tk := k.Tokens()
	collapsed := s.Of(s.Collapse(true), s.Opacity(0))
	return s.Of(
		ui.Animate(&ui.Transition{
			Animation:    ui.Animation{Duration: max(k.Dur(tk.Duration), time.Millisecond), Ease: MotionEaseOut},
			ExitDuration: max(k.Dur(tk.Exit), time.Millisecond),
			ExitEase:     MotionEaseOut,
			Position:     true,
			Height:       true,
			Opacity:      true,
		}),
		s.Enter(collapsed),
		s.Exit(collapsed),
	)
}

func SizeHeightTransition() s.Attr {
	if !MotionAnimated() {
		return s.Attr{}
	}
	k := MotionAccordion
	tk := k.Tokens()
	return ui.Animate(&ui.Transition{
		Animation: ui.Animation{Duration: max(k.Dur(tk.Duration), time.Millisecond), Ease: MotionEaseOut},
		Height:    true,
	})
}

func SiblingPositionTransition() s.Attr {
	if !MotionAnimated() {
		return s.Attr{}
	}
	k := MotionAccordion
	tk := k.Tokens()
	return ui.Animate(&ui.Transition{
		Animation:    ui.Animation{Duration: max(k.Dur(tk.Duration), time.Millisecond), Ease: MotionEaseOut},
		ExitDuration: max(k.Dur(tk.Exit), time.Millisecond),
		ExitEase:     MotionEaseIn,
		Position:     true,
	})
}

type CollapseSpacing struct {
	Gap    float32
	Top    float32
	Bottom float32
}

func CollapseReveal(key string, visible bool, gap float32, fn func()) {
	CollapseRevealPadded(key, visible, CollapseSpacing{Gap: gap}, fn)
}

// CollapseRevealPadded reveals a keyed column with optional vertical padding
// folded into the collapsing box so closed slots take 0px height and 0px gap
// while open slots animate padding and content together without gap snaps.
func CollapseRevealPadded(key string, visible bool, sp CollapseSpacing, fn func()) {
	if !visible {
		return
	}
	attrs := []s.Attr{
		s.Width(s.Fill),
		s.MinWidth(0),
		s.Gap(sp.Gap),
		CollapseTransition(),
	}
	if sp.Top > 0 || sp.Bottom > 0 {
		attrs = append(attrs, s.Padding(sp.Top, 0, sp.Bottom, 0))
	}
	ui.Column().Key(key).Style(attrs...).Children(fn)
}

func SingleLineHeight(size float32) float32 {
	c := ui.Current()
	latinH := c.ShapeText("Ag", s.FontSize(size), 0).Height
	cjkSample := l10n.T(l10n.LanguageZhHans, "common.save")
	cjkH := c.ShapeText(cjkSample, s.FontSize(size), 0).Height
	return max(latinH, cjkH)
}

func measuredLineHeight(size, floor float32) float32 {
	return max(floor, float32(math.Ceil(float64(SingleLineHeight(size)))))
}

func CaptionLineHeight() float32 {
	return measuredLineHeight(TokensOf().Type.Caption, 16)
}

func BadgeRowMinHeight() float32 {
	t := TokensOf()
	return max(float32(28), CaptionLineHeight()+t.Space.Inset.MicroY*2+2)
}

func ShellLabelLineHeight() float32 {
	return measuredLineHeight(TokensOf().Type.ShellLabel, 13)
}

func BoldStableWidth(label string, size float32) float32 {
	c := ui.Current()
	st := s.Of(s.FontSize(size), s.FontWeight(s.Bold))
	for i := 0; i < len(label); i++ {
		if label[i] >= '0' && label[i] <= '9' {
			st = s.Of(st, s.FontFeatures("tnum"))
			break
		}
	}
	w := c.ShapeText(label, st, 0).Width
	return float32(math.Ceil(float64(w))) + 2
}

func TabularSampleWidth(sample string, size float32, weight int) float32 {
	c := ui.Current()
	st := s.Of(s.FontSize(size), s.FontWeight(s.Weight(weight)), s.FontFeatures("tnum"))
	w := c.ShapeText(sample, st, 0).Width
	return float32(math.Ceil(float64(w))) + 2
}

func KVLabelWidth() float32 {
	return KVLabelWidthFor(EstimatedContentWidth())
}

func KVLabelWidthFor(containerW float32) float32 {
	c := ui.Current()
	base := max(float32(124), float32(math.Ceil(float64(c.Theme().Rem(11)))))
	if containerW > 0 {
		capW := containerW * 0.34
		if containerW < 440 {
			capW = min(capW, 128)
		}
		return max(float32(88), min(base, capW))
	}
	return min(base, 188)
}

const (
	LoadingDelay         = 300 * time.Millisecond
	LoadingMinShow       = 500 * time.Millisecond
	LoadingSlowThreshold = 10 * time.Second
)

type delayedLoadingKey struct {
	key string
}

type delayedLoadingState struct {
	startedAt time.Time
	shownAt   time.Time
	showing   bool
	tick      *ui.Signal[uint64]
	cancel    func()
}

type delayedTickKey struct{}

// DelayedTick returns a per-window signal bumped whenever any DelayedElapsed
// threshold timer fires, allowing outer ui.DynamicOn boundaries to subscribe.
func DelayedTick() *ui.Signal[uint64] {
	slot := windowState(delayedTickKey{}, func() *ui.Signal[uint64] {
		return ui.NewSignal(uint64(0)).OwnedWrite()
	})
	if slot == nil {
		return nil
	}
	return *slot
}

func DelayedElapsed(host ui.Element, key string, active bool) (bool, time.Duration) {
	c := ui.Current()
	if c == nil {
		return active, 0
	}
	state := windowState(delayedLoadingKey{key: key}, func() delayedLoadingState {
		return delayedLoadingState{tick: ui.NewSignal(uint64(0)).OwnedWrite()}
	})
	if state == nil {
		return active, 0
	}
	if state.tick != nil {
		_ = state.tick.Get()
	}
	scheduleTick := func(d time.Duration) {
		if state.cancel != nil {
			state.cancel()
			state.cancel = nil
		}
		if d <= 0 || state.tick == nil {
			return
		}
		tick := state.tick
		windowTick := DelayedTick()
		state.cancel = c.After(d, func() {
			state.cancel = nil
			tick.Set(tick.Peek() + 1)
			if windowTick != nil {
				windowTick.Set(windowTick.Peek() + 1)
			}
		})
	}
	now := c.Now()
	if active {
		if state.startedAt.IsZero() {
			state.startedAt = now
		}
		elapsed := now.Sub(state.startedAt)
		switch {
		case elapsed < LoadingDelay:
			scheduleTick(LoadingDelay - elapsed)
		default:
			if !state.showing {
				state.showing, state.shownAt = true, now
			}
			if elapsed < LoadingSlowThreshold {
				scheduleTick(LoadingSlowThreshold - elapsed)
			} else if state.cancel != nil {
				state.cancel()
				state.cancel = nil
			}
		}
		return state.showing, elapsed
	}
	state.startedAt = time.Time{}
	if state.showing {
		if shownFor := now.Sub(state.shownAt); shownFor < LoadingMinShow {
			scheduleTick(LoadingMinShow - shownFor)
			return true, 0
		}
		state.showing, state.shownAt = false, time.Time{}
	}
	if state.cancel != nil {
		state.cancel()
		state.cancel = nil
	}
	return false, 0
}

func DelayedVisible(host ui.Element, key string, active bool) bool {
	visible, _ := DelayedElapsed(host, key, active)
	return visible
}
