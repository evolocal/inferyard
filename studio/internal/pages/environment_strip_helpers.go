package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func buildEnvStripHost(st core.EnvironmentState, kind design.StateKind) ui.Element {
	c := ui.Current()
	t := design.TokensOf()
	sc := design.StateScale(kind)
	attrs := []style.Attr{
		style.Width(style.Fill),
		style.Padding(t.Space.Inset.NestedX, t.Card.PaddingX),
		style.Gap(t.Space.Rel.Tight),
		style.Radius(t.Radius.Surface),
		style.Background(t.Color.Surface),
		sizeHeightTransition(),
	}
	highContrastFailed := st.Phase == core.EnvPhaseFailed && c.Preferences().HighContrast
	if st.Phase == core.EnvPhaseFailed {
		if !highContrastFailed {
			attrs = append(attrs, style.BorderWidth(t.Card.Edge), style.BorderColor(sc.Border))
		}
	} else {
		attrs = append(attrs, style.BorderWidth(t.Card.Edge), style.BorderColor(t.Color.BorderSubtle))
	}
	host := ui.Column().Key("env-strip-card").Style(attrs...)
	if highContrastFailed {
		applyAccentBorderOverlay(host, sc.Solid, t.Radius.Surface)
	}
	design.ApplyShadow(host, t.Elevation.XS)
	return host
}

func (s *viewState) renderEnvStripHeader(st core.EnvironmentState, inSettings, bound bool) {
	t := design.TokensOf()
	hWrapCenter(t.Space.Rel.Tight, func() {
		hRow(t.Space.Rel.Tight, func() {
			ui.Box().Style(style.Width(15), style.Height(15), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				switch st.Phase {
				case core.EnvPhaseRunning:
					design.DotLoader(dots.PatternOrbit, 14, t.Color.Active.Solid, "")
				case core.EnvPhaseFailed:
					design.Icon(remixicon.CircleAlert).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(design.TokensOf().State.ForKind(design.StateDanger))).Role(ui.RoleNone)
				default:
					design.Icon(remixicon.SlidersHorizontal).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
				}
			})
			ui.Text(s.envStripTitle(st)).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0))
		}).Style(style.Grow(1), style.MinWidth(200))

		design.TooltipGroup(ui.Row().Key("env-strip-actions").Style(style.NoShrink(true), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), siblingPositionTransition()), func() {
			if !inSettings && !bound {
				cfgLabel := tr(pick(s.envConfigOpen, "env.action.hide_config", "env.action.config"))
				ui.Box().Key("env-strip-cfg-wrap").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
					morphingLabelButton("env-strip-cfg-btn", design.ButtonOutline, design.SizeMD, cfgLabel).Expanded(s.envConfigOpen).OnClick(func() {
						s.envConfigOpen = !s.envConfigOpen
						s.notify()
					})
				})
			}
			if label, variant, onClick, ok := s.envStripPrimaryAction(st); ok {
				ui.Box().Key("env-strip-primary-wrap").Style(style.NoShrink(true), collapseTransition()).Children(func() {
					morphingLabelButton("env-strip-primary-btn", variant, design.SizeMD, label).OnClick(func() {
						if onClick != nil {
							onClick()
						}
						s.notify()
					})
				})
			}
		})
	})
}

func renderEnvStripRunningProgress(st core.EnvironmentState, running bool, elapsed time.Duration) {
	t := design.TokensOf()
	collapseReveal("env-strip-running-progress", running, t.Space.Rel.Atomic, func() {
		active := envActiveStep(st.Steps)
		progressVal := -1.0
		detail := tr("env.status.preparing")
		if active != nil {
			if strings.TrimSpace(active.Detail) != "" {
				detail = active.Detail
			}
			if active.Progress != nil {
				progressVal = *active.Progress
				detail = fmt.Sprintf("%s (%.0f%%)", detail, progressVal*100)
			}
		}
		progressBar(progressVal, tr("env.progress.aria"))
		ui.Text(detail).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary))
		collapseReveal("env-strip-slow-notice", elapsed >= loadingSlowThreshold, 0, func() {
			ui.Text(tr("env.status.slow_notice")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgTertiary))
		})
	})
}
