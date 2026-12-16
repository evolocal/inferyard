package pages

import (
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type workspaceModeOption struct {
	id, label, aria string
	icon            func() *ui.SVG
	showDot         bool
	dotKind         stateKind
	dotPulse        bool
}

type workspaceModeItemStyle struct {
	minH, itemR float32
	inSettings  bool
}

func (s *viewState) workspaceModeOptions(c *ui.Context, activeWS string, inSettings bool) []workspaceModeOption {
	return []workspaceModeOption{
		{
			id: workspaceInference, label: tr(c, "workspace.inference"), aria: tr(c, "workspace.inference.aria"),
			icon: remixicon.Layers, showDot: (activeWS != workspaceInference || inSettings) && s.inferenceWorkspaceActive(),
			dotKind: stateSuccess, dotPulse: false,
		},
		{
			id: workspaceBenchmark, label: tr(c, "workspace.benchmark"), aria: tr(c, "workspace.benchmark.aria"),
			icon: remixicon.Gauge, showDot: (activeWS != workspaceBenchmark || inSettings) && s.benchmarkWorkspaceActive(),
			dotKind: stateActive, dotPulse: true,
		},
	}
}

func styleWorkspaceModeItem(c *ui.Context, item ui.Element, selected bool) ui.Color {
	t := tokens(c)
	fg := pick(selected, t.Color.FgPrimary, t.Color.FgSecondary)
	if selected {
		activeBorder := pick(c.Preferences().HighContrast, t.Color.Accent, t.Color.BorderSubtle)
		applyShadow(item.Background(t.Color.Surface).Border(1, activeBorder), t.Elevation.XS)
		return fg
	}
	item.Border(1, ui.Transparent)
	if item.Pressed() {
		item.Background(t.Color.SurfacePressed)
		return t.Color.FgPrimary
	}
	if item.Hovered() {
		item.Background(t.Color.SurfaceHover)
		return t.Color.FgPrimary
	}
	return fg
}

func renderWorkspaceModeDot(c *ui.Context, mode workspaceModeOption) {
	if !mode.showDot {
		return
	}
	t := tokens(c)
	dot := ui.Box(c.Key("ws-dot-"+mode.id)).Absolute().Top(4).Right(4).Size(6, 6).Shrink(0).Radius(t.Radius.Full).
		Background(stateColor(c, mode.dotKind)).PassThrough()
	if mode.dotPulse && motionAnimated(c) {
		phase := dot.Loop("ws-dot-"+mode.id, motionDuration(c, statusDotPulseDuration), ui.Linear)
		dot.Opacity(.5 + .5*float32((math.Sin(float64(phase)*2*math.Pi)+1)/2))
	}
}

func workspaceModeTextThreshold(c *ui.Context) float32 {
	t := tokens(c)
	var maxLabelW float32
	for _, key := range []string{"workspace.inference", "workspace.benchmark"} {
		w := cachedMeasureTextWidth(c, tr(c, key), t.Type.Caption, 700, false)
		if w > maxLabelW {
			maxLabelW = w
		}
	}
	return float32(math.Ceil(float64(maxLabelW))) + 13 + t.Space.Rel.Atomic + t.Space.Inset.ControlY*2 + 2
}

func (s *viewState) renderWorkspaceModeItem(c *ui.Context, chosenWS *string, mode workspaceModeOption, style workspaceModeItemStyle) bool {
	t := tokens(c)
	selected := !style.inSettings && *chosenWS == mode.id
	item := ui.RadioBase(c, chosenWS, mode.id).Grow(1).Basis(0).MinWidth(0).MinHeight(style.minH).
		AlignItems(ui.Center).Justify(ui.Center).Padding(0, t.Space.Inset.ControlY).Radius(style.itemR).Label(mode.aria)
	fg := styleWorkspaceModeItem(c, item, selected)
	itemW := item.LayoutBounds().W
	if itemW <= 0 {
		sw := s.shellSidebarWidth()
		if winW, _ := c.Size(); winW > 0 && winW < sw {
			sw = winW
		}
		itemW = max(float32(0), (sw-t.Space.Rel.Tight*2-11)/2)
	}
	iconOnly := itemW > 0 && itemW < workspaceModeTextThreshold(c)
	var txt ui.Element
	item.Children(func() {
		hCenter(c, t.Space.Rel.Atomic, func() {
			components.Icon(c, mode.icon).Size(13, 13).Shrink(0).TextColor(pick(selected, t.Color.Accent, fg)).Role(ui.RoleNone)
			if !iconOnly {
				ui.Box(c).Basis(boldStableWidth(c, mode.label, t.Type.Caption)).Shrink(1).MinWidth(0).AlignItems(ui.Center).Children(func() {
					txt = ui.Text(c, mode.label).FontSize(t.Type.Caption).TextColor(fg).MinWidth(0).SingleLine()
					if selected {
						txt.Bold()
					}
				})
			}
		}).MaxWidthPercent(100).MinWidth(0).Justify(ui.Center)
		renderWorkspaceModeDot(c, mode)
	})
	if iconOnly {
		studioTooltip(c, item, mode.label)
	} else {
		tooltipOnParentIfTruncated(c, item, txt, mode.label, t.Type.Caption, pick(selected, 700, 400))
	}
	if !item.Clicked() {
		return false
	}
	s.closeSidebarPopoversExcept(nil)
	s.switchWorkspace(mode.id)
	return true
}
