package pages

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

const tactileButtonMaterialRefHeight = design.TactileButtonMaterialRefHeight

type tactileButtonMetrics = design.TactileButtonMetrics

func tactileButtonMetricsFor(size controlSize) tactileButtonMetrics {
	return design.TactileButtonMetricsFor(size)
}
func scaledButtonDuration(d time.Duration) time.Duration {
	return design.ScaledButtonDuration(d)
}
func applyTactileButtonMaterial(b ui.Element, vt tactileVariantTokens, m tactileButtonMetrics) (labelColor, underlineColor s.Color, hovered, pressed bool) {
	labelColor, underlineColor, hovered, pressed = design.ApplyTactileButtonMaterial(b, vt, m)
	if hub := activeWindowHub(); hub != nil {
		c := safeCurrentContext()
		b.OnPress(func(down bool) {
			if !down {
				hub.scheduleReleasePressHold(c)
			}
		})
	}
	return labelColor, underlineColor, hovered, pressed
}
func applyDeferredButtonFace(b ui.Element, rad float32, hoverBg, pressedBg, hoverBorder, pressedBorder s.Color) {
	design.ApplyDeferredButtonFace(b, rad, hoverBg, pressedBg, hoverBorder, pressedBorder)
}
