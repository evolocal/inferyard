package pages

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func (w *viewState) runServiceReady(b inferyard.BundleProgress) bool {
	return w.engineState.State == "running" || (b.NextAction == "run" && b.BoundPath != nil)
}

func (w *viewState) modelMetadata(name string) string {
	for _, m := range w.registry.Models {
		if m.Name != name {
			continue
		}
		var parts []string
		if m.Architecture != "" {
			parts = append(parts, l10n.TRf("dashboard.model_meta.arch", "arch", m.Architecture))
		}
		if m.SizeBytes != nil {
			parts = append(parts, l10n.TRf("dashboard.model_meta.size_gib", "gib", fmt.Sprintf("%.1f", float64(*m.SizeBytes)/(1<<30))))
		}
		return strings.Join(parts, " · ")
	}
	return ""
}

func bundleDescription(bundle inferyard.BundleProgress) string {
	if text := inferyard.ResolveLocalizedText(bundle.Description, l10n.CurrentLocale()); text != "" {
		return text
	}
	switch bundle.Bundle {
	case inferyard.DefaultBundleCore:
		return l10n.TR("dashboard.bundle.desc_core")
	case inferyard.DefaultBundlePelican:
		return l10n.TR("dashboard.bundle.desc_pelican")
	case inferyard.DefaultBundleOSOps:
		return l10n.TR("dashboard.bundle.desc_os_ops")
	default:
		return ""
	}
}

func (s *viewState) renderBundlePicker(c *ui.Context, keyPrefix, requiredSlotKey string, bundles []inferyard.BundleProgress, showPhase bool, selectedCount int) {
	t := tokens(c)
	ui.Field(c, tr(c, "common.task_set"), func() {
		gridHost := ui.Box(c).FillWidth().MinWidth(0)
		cols := gridColumnsForWidth(c, containerWidth(c, gridHost, 0), 260, t.Space.Rel.Tight, min(3, max(1, len(bundles))))
		gridHost.Children(func() {
			ui.Grid(c).FillWidth().Columns(cols).Gap(t.Space.Rel.Tight).Children(func() {
				for _, bundle := range bundles {
					checked := s.selectedBundles[bundle.Bundle]
					tile := ui.Column(c.Key(keyPrefix + bundle.Bundle)).FillWidth().MinWidth(0).
						Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedX).Radius(t.Radius.Control)
					bg, border := t.Color.Sunken, t.Color.BorderSubtle
					if checked {
						bg = pick(c.Theme().Dark, t.Color.Elevated, t.Color.Surface)
						applyAccentBorderOverlay(tile, t.Color.Accent, t.Radius.Control)
					} else {
						if tile.Hovered() {
							bg, border = t.Color.SurfaceHover, t.Color.BorderStrong
						}
						tile.Border(1, border)
					}
					tile.Background(bg)
					var cbChanged bool
					tile.Children(func() {
						hWrap(c, t.Space.Rel.Tight, func() {
							if components.Checkbox(c, &checked, bundle.Bundle).Changed() {
								cbChanged = true
								s.selectedBundles[bundle.Bundle] = checked
							}
							if showPhase {
								ui.Box(c).Grow(1)
								smBadge(c, stateLabel(bundle.Phase), bundlePhaseKind(bundle.Phase), badgeSoft)
							}
						})
						if desc := bundleDescription(bundle); desc != "" {
							descEl := prettyText(c, desc).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).MinWidth(0).MaxLines(2)
							studioTooltipIfTruncated(c, descEl, desc, desc, t.Type.Caption, false)
						}
					})
					if tile.Clicked() && !cbChanged {
						s.selectedBundles[bundle.Bundle] = !checked
					}
				}
			})
		})
	})
	ui.Box(c.Key(requiredSlotKey)).FillWidth().MinHeight(captionLineHeight(c)).Children(func() {
		if selectedCount == 0 {
			ui.Text(c, tr(c, "dashboard.candidate.select_bundle_required")).FontSize(t.Type.Caption).TextColor(stateColor(c, stateWarning))
		}
	})
}

func (s *viewState) bundleSelection(c *ui.Context) {
	if checked := s.checkedBundles(); s.progress != nil {
		s.renderBundlePicker(c, "bundle-card-", "bundle-required-slot", s.progress.Bundles, true, len(checked))
	}
}

func bundleStatusBadgeMinWidth(c *ui.Context, bundle string) float32 {
	t, loc := tokens(c), contextLocale(c)
	raw := dotBadgeMinWidth(c, t.Type.Caption, 14+t.Space.Rel.Atomic,
		bundle+" · "+stateLabelFor(loc, "run_complete"), bundle+" · "+stateLabelFor(loc, "run_incomplete"),
		bundle+" · "+stateLabelFor(loc, "bound_missing"), bundle+" · "+stateLabelFor(loc, "running"),
		bundle+" · "+stateLabelFor(loc, "starting"), bundle+" · "+stateLabelFor(loc, "cancelling"),
		bundle+" · "+l10n.T(loc, "common.task.queued"),
		bundle+" · "+l10n.T(loc, "common.task.exit.blocked"), bundle+" · "+l10n.T(loc, "common.task.exit.incomplete"),
		bundle+" · "+l10n.T(loc, "common.task.exit.tool_error"),
		bundle+" · "+l10n.T(loc, "common.task.prep.switching_service"), bundle+" · "+l10n.T(loc, "common.task.prep.starting_engine"),
		bundle+" · "+l10n.T(loc, "common.task.prep.binding"),
		trf(c, "dashboard.bundle.failed_badge", "bundle", bundle))
	return min(raw, max(float32(180), estimatedContentWidth(c)*0.45))
}

func blockedPlan(b inferyard.BundleProgress) bool {
	args, e := inferyard.SplitCommand(emptyText(b.NextCommand))
	return e == nil && slices.Contains(args, "--plan")
}

func (s *viewState) taskBundles() []inferyard.BundleProgress {
	if s.progress == nil {
		return nil
	}
	if len(s.task.bundles) == 0 {
		return s.progress.Bundles
	}
	return selectedProgress(s.progress, s.task.bundles).Bundles
}

func (s *viewState) takeWorkspaceDeviceRequest() (core.WizardRequest, bool) {
	if s.progress == nil || s.progress.DevicePreflight.Status != "missing" || s.deviceChecked == s.progress.Workspace {
		return core.WizardRequest{}, false
	}
	s.deviceChecked = s.progress.Workspace
	return core.WizardRequest{Command: s.nextCommand()}, true
}

func (s *viewState) verifyTaskEngines() {
	if s.service == nil || (s.win == nil && s.updateWindow == nil) || s.engineVerifyPending {
		return
	}
	unchecked := s.hasUncheckedRegistryEngine()
	if !unchecked && (s.win == nil || s.task.stage != "prepare_candidate" || s.busy || s.refreshing) {
		return
	}
	now := time.Now()
	if !unchecked && !s.task.lastVerify.IsZero() && now.Sub(s.task.lastVerify) < 5*time.Second {
		return
	}
	s.task.lastVerify, s.engineVerifyPending = now, true
	go func() {
		s.service.VerifyEngines()
		s.updateView(func() {
			s.engineVerifyPending = false
			if s.ctx == nil || s.ctx.Err() == nil {
				s.checks = s.service.EngineChecks()
			}
		})
	}()
}

func (s *viewState) checkWorkspaceDevice() {
	if s.progress == nil || s.progress.DevicePreflight.Status != "missing" || s.busy || s.ready.CLI.Status != "ok" || s.needsTaskAssets() {
		return
	}
	if s.service == nil {
		return
	}
	request, ok := s.takeWorkspaceDeviceRequest()
	if !ok {
		return
	}
	s.guideWork(func() (string, *core.ApiError) {
		r, e := s.service.WizardExecute(s.ctx, request)
		if e != nil {
			return "", e
		}
		if missingModelResult(r) {
			return "", nil
		}
		if r.ExitCode != 0 {
			return "", wizardFailure(r)
		}
		return l10n.TR("dashboard.toast.device_check_done"), nil
	})
}
