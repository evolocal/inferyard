package design

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/l10n"
)

func CollapseTransition(c *ui.Context) ui.ElementTransition {
	if !MotionAnimated(c) {
		return ui.ElementTransition{Duration: -1, ExitDuration: -1}
	}
	k := MotionAccordion
	tk := k.Tokens(c)
	return ui.ElementTransition{
		Duration:     k.Dur(c, tk.Duration),
		Ease:         MotionEaseOut,
		ExitDuration: k.Dur(c, tk.Exit),
		ExitEase:     MotionEaseOut,
		Position:     true,
		Height:       true,
		Enter:        &ui.Motion{Collapse: true, Opacity: 0},
		Exit:         &ui.Motion{Collapse: true, Opacity: 0},
	}
}

func SizeHeightTransition(c *ui.Context) ui.ElementTransition {
	if !MotionAnimated(c) {
		return ui.ElementTransition{Duration: -1, ExitDuration: -1}
	}
	k := MotionAccordion
	tk := k.Tokens(c)
	return ui.ElementTransition{
		Duration: k.Dur(c, tk.Duration),
		Ease:     MotionEaseOut,
		Height:   true,
	}
}

func SiblingPositionTransition(c *ui.Context) ui.ElementTransition {
	if !MotionAnimated(c) {
		return ui.ElementTransition{Duration: -1, ExitDuration: -1}
	}
	k := MotionAccordion
	tk := k.Tokens(c)
	return ui.ElementTransition{
		Duration:     k.Dur(c, tk.Duration),
		Ease:         MotionEaseOut,
		ExitDuration: k.Dur(c, tk.Exit),
		ExitEase:     MotionEaseIn,
		Position:     true,
	}
}

type CollapseSpacing struct {
	Gap    float32
	Top    float32
	Bottom float32
}

func CollapseReveal(c *ui.Context, key string, visible bool, gap float32, fn func()) {
	CollapseRevealPadded(c, key, visible, CollapseSpacing{Gap: gap}, fn)
}

// CollapseRevealPadded reveals a keyed column with optional vertical padding
// folded into the collapsing box so closed slots take 0px height and 0px gap
// while open slots animate padding and content together without gap snaps.
func CollapseRevealPadded(c *ui.Context, key string, visible bool, sp CollapseSpacing, fn func()) {
	if !visible {
		return
	}
	col := ui.Column(c.Key(key)).FillWidth().MinWidth(0).Gap(sp.Gap).
		Transition(CollapseTransition(c))
	if sp.Top > 0 || sp.Bottom > 0 {
		col.Padding(sp.Top, 0, sp.Bottom, 0)
	}
	col.Children(fn)
}

func SingleLineHeight(c *ui.Context, size float32) float32 {
	_, latinH := c.MeasureText(0, ui.Span{Text: "Ag", Size: size})
	cjkSample := l10n.T(l10n.LanguageZhHans, "common.save")
	_, cjkH := c.MeasureText(0, ui.Span{Text: cjkSample, Size: size})
	return max(latinH, cjkH)
}

func measuredLineHeight(c *ui.Context, size, floor float32) float32 {
	return max(floor, float32(math.Ceil(float64(SingleLineHeight(c, size)))))
}

func CaptionLineHeight(c *ui.Context) float32 {
	return measuredLineHeight(c, TokensOf(c).Type.Caption, 16)
}

func BadgeRowMinHeight(c *ui.Context) float32 {
	t := TokensOf(c)
	return max(float32(28), CaptionLineHeight(c)+t.Space.Inset.MicroY*2+2)
}

func ShellLabelLineHeight(c *ui.Context) float32 {
	return measuredLineHeight(c, TokensOf(c).Type.ShellLabel, 13)
}

func BoldStableWidth(c *ui.Context, label string, size float32) float32 {
	span := ui.Span{Text: label, Size: size, Weight: 700}
	for i := 0; i < len(label); i++ {
		if label[i] >= '0' && label[i] <= '9' {
			span.Features = "tnum"
			break
		}
	}
	w, _ := c.MeasureText(0, span)
	return float32(math.Ceil(float64(w))) + 2
}

func TabularSampleWidth(c *ui.Context, sample string, size float32, weight int) float32 {
	span := ui.Span{Text: sample, Size: size, Weight: weight, Features: "tnum"}
	w, _ := c.MeasureText(0, span)
	return float32(math.Ceil(float64(w))) + 2
}

func KVLabelWidth(c *ui.Context) float32 {
	return KVLabelWidthFor(c, EstimatedContentWidth(c))
}

func KVLabelWidthFor(c *ui.Context, containerW float32) float32 {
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

type delayedLoadingState struct {
	startedAt time.Time
	shownAt   time.Time
	showing   bool
}

func DelayedElapsed(c *ui.Context, host ui.Element, key string, active bool) (bool, time.Duration) {
	state := ui.Local(host, "delayed-"+key, func() delayedLoadingState { return delayedLoadingState{} })
	now := c.Now()
	if active {
		if state.startedAt.IsZero() {
			state.startedAt = now
		}
		elapsed := now.Sub(state.startedAt)
		if elapsed >= LoadingDelay {
			if !state.showing {
				state.showing, state.shownAt = true, now
			}
		} else {
			c.After(LoadingDelay - elapsed)
		}
		if elapsed < LoadingSlowThreshold {
			c.After(LoadingSlowThreshold - elapsed)
		}
		return state.showing, elapsed
	}
	state.startedAt = time.Time{}
	if state.showing {
		if shownFor := now.Sub(state.shownAt); shownFor < LoadingMinShow {
			c.After(LoadingMinShow - shownFor)
			return true, 0
		}
		state.showing, state.shownAt = false, time.Time{}
	}
	return false, 0
}

func DelayedVisible(c *ui.Context, host ui.Element, key string, active bool) bool {
	visible, _ := DelayedElapsed(c, host, key, active)
	return visible
}
