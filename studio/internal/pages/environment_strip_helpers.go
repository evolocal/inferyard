package pages

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func buildEnvStripHost(c *ui.Context, st core.EnvironmentState, kind stateKind) ui.Element {
	t := tokens(c)
	sc := stateScale(c, kind)
	host := ui.Column(c.Key("env-strip-card")).FillWidth().Padding(t.Space.Inset.NestedX, t.Card.PaddingX).Gap(t.Space.Rel.Tight).
		Radius(t.Radius.Surface).Background(t.Color.Surface).Transition(sizeHeightTransition(c))
	if st.Phase == core.EnvPhaseFailed {
		if c.Preferences().HighContrast {
			applyAccentBorderOverlay(host, sc.Solid, t.Radius.Surface)
		} else {
			host.Border(t.Card.Edge, sc.Border)
		}
	} else {
		host.Border(t.Card.Edge, t.Color.BorderSubtle)
	}
	applyShadow(host, t.Elevation.XS)
	return host
}

func (s *viewState) renderEnvStripHeader(c *ui.Context, st core.EnvironmentState, inSettings, bound bool) {
	t := tokens(c)
	hWrapCenter(c, t.Space.Rel.Tight, func() {
		hRow(c, t.Space.Rel.Tight, func() {
			ui.Box(c).Size(15, 15).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				switch st.Phase {
				case core.EnvPhaseRunning:
					dotLoader(c, dots.PatternOrbit, 14, t.Color.Active.Solid, "")
				case core.EnvPhaseFailed:
					components.Icon(c, remixicon.CircleAlert).Size(15, 15).Shrink(0).TextColor(stateColor(c, stateDanger)).Role(ui.RoleNone)
				default:
					components.Icon(c, remixicon.SlidersHorizontal).Size(15, 15).Shrink(0).TextColor(t.Color.FgSecondary).Role(ui.RoleNone)
				}
			})
			ui.Text(c, s.envStripTitle(c, st)).FontWeight(600).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0)
		}).Grow(1).MinWidth(200)

		studioTooltipGroup(c, ui.Row(c.Key("env-strip-actions")).Shrink(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
			Transition(siblingPositionTransition(c)), func() {
			if !inSettings && !bound {
				cfgLabel := tr(c, pick(s.envConfigOpen, "env.action.hide_config", "env.action.config"))
				ui.Box(c.Key("env-strip-cfg-wrap")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
					if morphingLabelButton(c, "env-strip-cfg-btn", components.ButtonOutline, sizeMD, cfgLabel).Expanded(s.envConfigOpen).Clicked() {
						s.envConfigOpen = !s.envConfigOpen
					}
				})
			}
			if label, variant, onClick, ok := s.envStripPrimaryAction(c, st); ok {
				ui.Box(c.Key("env-strip-primary-wrap")).Shrink(0).Transition(collapseTransition(c)).Children(func() {
					morphingLabelButton(c, "env-strip-primary-btn", variant, sizeMD, label).OnClick(onClick)
				})
			}
		})
	})
}

func renderEnvStripRunningProgress(c *ui.Context, st core.EnvironmentState, running bool, elapsed time.Duration) {
	t := tokens(c)
	collapseReveal(c, "env-strip-running-progress", running, t.Space.Rel.Atomic, func() {
		active := envActiveStep(st.Steps)
		progressVal := -1.0
		detail := tr(c, "env.status.preparing")
		if active != nil {
			if strings.TrimSpace(active.Detail) != "" {
				detail = active.Detail
			}
			if active.Progress != nil {
				progressVal = *active.Progress
				detail = fmt.Sprintf("%s (%.0f%%)", detail, progressVal*100)
			}
		}
		progressBar(c, progressVal, tr(c, "env.progress.aria"))
		ui.Text(c, detail).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgSecondary)
		collapseReveal(c, "env-strip-slow-notice", elapsed >= loadingSlowThreshold, 0, func() {
			ui.Text(c, tr(c, "env.status.slow_notice")).FontSize(t.Type.Caption).TextColor(t.Color.FgTertiary)
		})
	})
}
