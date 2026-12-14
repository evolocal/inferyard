package design

import "github.com/egoist/mygo/ui"

const (
	// ScrollbarThumbWidth is the resting visual width of Studio scrollbars in DIPs.
	// While dragged, MyGo widens the thumb inward by 2 DIPs when ThumbWidth+2 <= TrackWidth.
	ScrollbarThumbWidth float32 = 4
	// ScrollbarHighContrastThumbWidth increases resting visibility under High Contrast.
	ScrollbarHighContrastThumbWidth float32 = 5
	// ScrollbarTrackWidth is the scrollbar track and pointer hit target width in DIPs.
	ScrollbarTrackWidth float32 = 10
	// ScrollbarGutter is the minimum clear edge padding inside a scroll container so content
	// and interactive controls never sit under the scrollbar track or dragged thumb.
	ScrollbarGutter float32 = 12
	// ScrollbarMinLength is the minimum thumb length in DIPs for long scrollable views.
	ScrollbarMinLength float32 = 28
)

// ScrollbarStyleFor returns the Studio scrollbar style for the active text color and mode.
func ScrollbarStyleFor(text ui.Color, dark, highContrast bool) ui.ScrollbarStyle {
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
	thumbA, hoverA, activeA := float32(.18), float32(.34), float32(.50)
	if dark {
		thumbA, hoverA, activeA = .22, .38, .54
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

// ApplyScrollRightBleed expands a scroll container rightward into its parent's right
// padding (when parentPad >= ScrollbarGutter) and restores identical inner right padding.
// Content stays aligned with non-scrolling siblings while the scrollbar glides inside the
// outer margin gutter without overlapping controls.
//
// Callers must not chain FillWidth() on the returned element, since FillWidth locks width
// to 100% of parent content and prevents negative-margin stretching in MyGo columns.
func ApplyScrollRightBleed(el ui.Element, parentPad float32) ui.Element {
	if parentPad >= ScrollbarGutter {
		return el.AlignSelf(ui.Stretch).MinWidth(0).
			Margin(0, -parentPad, 0, 0).
			Padding(0, parentPad, 0, 0)
	}
	return el.FillWidth().MinWidth(0).Padding(0, ScrollbarGutter, 0, 0)
}

// RenderScrollGutterMasks paints viewport-pinned background strips along the right and/or
// bottom scrollbar lanes of an enclosing scroll container. MyGo pins Absolute children to
// the scroll viewport and paints them after flow content (inside the container's clip rect)
// yet before scrollbars, so scrolling content never shows through behind either scrollbar.
func RenderScrollGutterMasks(c *ui.Context, bg ui.Color, right, bottom bool) {
	if right {
		ui.Box(c).Absolute().Top(0).Right(0).Bottom(0).Width(ScrollbarGutter).
			Background(bg).PassThrough()
	}
	if bottom {
		ui.Box(c).Absolute().Left(0).Right(0).Bottom(0).Height(ScrollbarGutter).
			Background(bg).PassThrough()
	}
}
