package pages

import (
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

type (
	resourceHoverGroupState = design.ResourceHoverGroupState
	resourcePlotOptions     = design.ResourcePlotOptions
)

func resourceLinePlot(grp *resourceHoverGroupState, state *design.ChartState, data design.ChartData, opts resourcePlotOptions) ui.Element {
	return design.ResourceLinePlot(grp, state, data, opts)
}
