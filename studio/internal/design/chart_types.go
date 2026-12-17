package design

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	base "github.com/egoist/mygo/ui/chart"
)

// ChartSeries holds values aligned with ChartData.Labels.
// Non-finite values are treated as gaps; ID must be nonempty and stable.
type ChartSeries struct {
	ID, Label string
	Values    []float64
	Color     s.Color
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

// ResourceHoverGroupState coordinates hover warm-up across sibling resource charts.
type ResourceHoverGroupState struct {
	HoverChartID                 uint64
	HoverSince, LastActiveAt     time.Time
	PointerActive, AnyOverInPass bool
}

// ResourcePlotOptions configures a ResourceLinePlot instance.
type ResourcePlotOptions struct {
	ID, Label, Description string
	Height                 float32
	Detail                 func(int)
}

type resourcePlotStateKey string

type resourcePlotInteraction struct {
	index     int
	px, py    float32
	over      bool
	byPointer bool
	dismissed bool
	active    bool
}

type resourcePlotTipKey struct {
	show      bool
	selected  int
	byPointer bool
}

type resourcePlotSpec struct {
	grp       *ResourceHoverGroupState
	state     *ChartState
	data      ChartData
	opts      ResourcePlotOptions
	plotH     float32
	seriesIdx []int
	allValues [][]float64
	y         base.Linear

	theme     *ui.Theme
	tok       Tokens
	coord     *HoverCoordinator
	xs        []float32
	axes      base.Axes
	axisSize  float32
	leftAxisW float32
	tickWidth float32
}
