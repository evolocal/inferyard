package design

import "github.com/egoist/mygo/ui"

// ChartSeries holds values aligned with ChartData.Labels.
// Non-finite values are treated as gaps; ID must be nonempty and stable.
type ChartSeries struct {
	ID, Label string
	Values    []float64
	Color     ui.Color
}

// ChartData is borrowed for a frame and never mutated by chart renderers.
type ChartData struct {
	Labels []string
	Series []ChartSeries
}

// ChartState retains interactive selection state across frames.
// Index is a category index with -1 meaning no selection.
type ChartState struct {
	Index  int
	Hidden map[string]bool
}
