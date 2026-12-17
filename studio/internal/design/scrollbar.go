package design

import (
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// ScrollbarThumbWidth is the resting visual width of Studio scrollbars in DIPs.
	// While dragged, MyGo widens the thumb inward by 2 DIPs when ThumbWidth+2 <= TrackWidth.
	ScrollbarThumbWidth float32 = 4
	// ScrollbarHighContrastThumbWidth increases resting visibility under High Contrast.
	ScrollbarHighContrastThumbWidth float32 = 5
	// ScrollbarHoverThumbWidth is the widened visual width of overlay scrollbars on hover/drag.
	ScrollbarHoverThumbWidth float32 = 8
	// ScrollbarTrackWidth is the scrollbar track and pointer hit target width in DIPs.
	ScrollbarTrackWidth float32 = 10
	// ScrollbarHitZoneWidth is the edge pointer hit zone width for Studio overlay scrollbars.
	ScrollbarHitZoneWidth float32 = 16
	// ScrollbarGutter is the minimum clear edge padding inside a scroll container so content
	// and interactive controls never sit under the scrollbar track or dragged thumb.
	ScrollbarGutter float32 = 12
	// ScrollbarMinLength is the minimum thumb length in DIPs for built-in MyGo scrollbars.
	ScrollbarMinLength float32 = 28
	// ScrollbarMinThumbLength is the minimum thumb length floor in DIPs for Studio overlay scrollbars.
	ScrollbarMinThumbLength float32 = 32
	// ScrollbarMaxThumbRatio caps overlay scrollbar thumb length at 40% of usable track length.
	ScrollbarMaxThumbRatio float32 = 0.40
	// ScrollbarEndInset is the inset between the thumb and each end of the track in DIPs.
	ScrollbarEndInset float32 = 3
	// ScrollbarEdgeInset is the inset between the resting thumb and the container edge in DIPs.
	ScrollbarEdgeInset float32 = 3
	// ScrollbarFadeDelay is how long an idle WhenScrolling overlay bar waits before fading out.
	ScrollbarFadeDelay = 800 * time.Millisecond
	// ScrollbarFadeDuration is the fade-out duration for idle WhenScrolling overlay bars.
	ScrollbarFadeDuration = 200 * time.Millisecond
	// ScrollbarBubbleFadeDuration is the fade-out duration of the drag position bubble after release.
	ScrollbarBubbleFadeDuration = 140 * time.Millisecond
)

// ScrollbarStyleFor returns the Studio scrollbar style for the active text color and mode.
func ScrollbarStyleFor(text s.Color, dark, highContrast bool) ui.ScrollbarStyle {
	if highContrast {
		return ui.ScrollbarStyle{
			TrackWidth: ScrollbarTrackWidth,
			ThumbWidth: ScrollbarHighContrastThumbWidth,
			MinLength:  ScrollbarMinLength,
			Thumb:      text.Alpha(.45),
			Hover:      text.Alpha(.65),
			Active:     text.Alpha(.85),
		}
	}
	thumbA, hoverA, activeA := float32(.40), float32(.50), float32(.60)
	if dark {
		thumbA, hoverA, activeA = .40, .52, .64
	}
	return ui.ScrollbarStyle{
		TrackWidth: ScrollbarTrackWidth,
		ThumbWidth: ScrollbarThumbWidth,
		MinLength:  ScrollbarMinLength,
		Thumb:      text.Alpha(thumbA),
		Hover:      text.Alpha(hoverA),
		Active:     text.Alpha(activeA),
	}
}

// ComputeScrollbarThumb returns the local start coordinate and length of a capped scrollbar thumb.
// Length is capped at maxRatio * usableTrack (e.g. 40%) and floored at minLen (clamped to usableTrack).
func ComputeScrollbarThumb(trackLen, viewLen, contentLen, offset, minLen, maxRatio, endInset float32) (start, length float32) {
	if endInset < 0 {
		endInset = 0
	}
	inner := max(trackLen-2*endInset, 0)
	if inner <= 0 || viewLen <= 0 || contentLen <= viewLen+0.5 {
		return endInset, 0
	}
	raw := inner * (viewLen / contentLen)
	if maxRatio > 0 && maxRatio < 1 {
		raw = min(raw, inner*maxRatio)
	}
	if minLen > 0 {
		raw = max(raw, minLen)
	}
	length = min(raw, inner)
	travel := max(inner-length, 0)
	reach := contentLen - viewLen
	frac := float32(0)
	if reach > 0 {
		frac = max(0, min(offset/reach, 1))
	}
	return endInset + travel*frac, length
}

// ComputeScrollbarOffsetAt converts a local thumb start position back into a scroll offset.
func ComputeScrollbarOffsetAt(thumbStart, trackLen, thumbLen, viewLen, contentLen, endInset float32) float32 {
	if endInset < 0 {
		endInset = 0
	}
	inner := max(trackLen-2*endInset, 0)
	travel := inner - thumbLen
	reach := contentLen - viewLen
	if travel <= 0 || reach <= 0 {
		return 0
	}
	frac := max(0, min((thumbStart-endInset)/travel, 1))
	return frac * reach
}

// EaseScrollbarThumbLength exponentially eases a scrollbar thumb length toward target.
func EaseScrollbarThumbLength(current, target, dtSeconds float32) float32 {
	if target <= 0 {
		return 0
	}
	if current <= 0 || dtSeconds <= 0 {
		return target
	}
	alpha := float32(1 - math.Exp(float64(-14*dtSeconds)))
	return current + (target-current)*alpha
}

// ComputeLandmarkDockWidth computes the macOS-dock-style magnified width of a landmark tick.
func ComputeLandmarkDockWidth(pointerY, tickY float32) float32 {
	dist := pointerY - tickY
	if dist < 0 {
		dist = -dist
	}
	t := max(float32(0), 1-dist/100)
	return 6 + 20*float32(math.Pow(float64(t), 1.6))
}

// ApplyScrollRightBleed expands a scroll container rightward into its parent's right
// padding (when parentPad >= ScrollbarGutter) and restores identical inner right padding.
// Content stays aligned with non-scrolling siblings while the scrollbar glides inside the
// outer margin gutter without overlapping controls.
//
// Callers must not chain FillWidth() on the returned element, since FillWidth locks width
// to 100% of parent content and prevents negative-margin stretching in MyGo columns.
func ApplyScrollRightBleed(el ui.Element, parentPad float32) ui.Element {
	if parentPad >= ScrollbarGutter {
		return el.Style(
			s.AlignSelf(s.Stretch),
			s.MinWidth(0),
			s.Margin(0, -parentPad, 0, 0),
			s.Padding(0, parentPad, 0, 0),
		)
	}
	return el.Style(
		s.Width(s.Fill),
		s.MinWidth(0),
		s.Padding(0, ScrollbarGutter, 0, 0),
	)
}
