package pages

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
)

type dotMatrixOptions = design.DotMatrixOptions

func dotLoaderGrid(size float32) int { return design.DotLoaderGrid(size) }
func dotStatusGrid(size float32) int { return design.DotStatusGrid(size) }

func dotLoader(pattern dots.PatternName, size float32, color s.Color, label string) ui.Element {
	return design.DotLoader(pattern, size, color, label)
}
func dotStatusMorph(key string, pattern dots.PatternName, size float32, color s.Color, label string) ui.Element {
	return design.DotStatusMorph(key, pattern, size, color, label)
}
func dotProgressMorph(key string, pattern dots.PatternName, value float64, size float32, color s.Color, label string) ui.Element {
	return design.DotProgressMorph(key, pattern, value, size, color, label)
}
func dotProgressRing(key string, value float64, size float32, color s.Color, label string) ui.Element {
	return design.DotProgressRing(key, value, size, color, label)
}
func dotMatrix(opts dotMatrixOptions) ui.Element {
	return design.DotMatrix(opts)
}
