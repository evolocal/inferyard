package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func (s *viewState) renderBundlePicker(keyPrefix, requiredSlotKey string, bundles []inferyard.BundleProgress, showPhase bool, selectedCount int) {
	t := design.TokensOf()
	ui.Field(tr("common.task_set"), func() {
		gridHost := ui.Box().Style(style.Width(style.Fill), style.MinWidth(0))
		cols := gridColumnsForWidth(containerWidth(gridHost, 0), 260, t.Space.Rel.Tight, min(3, max(1, len(bundles))))
		gridHost.Children(func() {
			ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Tight)).Children(func() {
				for _, bundle := range bundles {
					bundle := bundle
					bundleName := bundle.Bundle
					checked := s.selectedBundles[bundleName]
					tileAttrs := []style.Attr{
						style.Width(style.Fill), style.MinWidth(0),
						style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedX), style.Radius(t.Radius.Control),
					}
					if checked {
						tileAttrs = append(tileAttrs, style.Background(pick(currentTheme().Dark, t.Color.Elevated, t.Color.Surface)))
					} else {
						tileAttrs = append(tileAttrs,
							style.Background(t.Color.Sunken),
							style.BorderWidth(1),
							style.BorderColor(t.Color.BorderSubtle),
							style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderStrong)),
						)
					}
					tile := ui.Column().Key(keyPrefix + bundleName).Style(tileAttrs...)
					if checked {
						applyAccentBorderOverlay(tile, t.Color.Accent, t.Radius.Control)
					}
					cbSig := ui.NewSignal(checked)
					ui.Watch(cbSig.Get, func(v, _ bool) {
						if s.selectedBundles[bundleName] != v {
							s.selectedBundles[bundleName] = v
							s.notify()
						}
					})
					tile.OnClick(func() {
						next := !s.selectedBundles[bundleName]
						s.selectedBundles[bundleName] = next
						cbSig.Set(next)
						s.notify()
					})
					tile.Children(func() {
						hWrap(t.Space.Rel.Tight, func() {
							design.Checkbox(cbSig, bundleName)
							if showPhase {
								ui.Box().Style(style.Grow(1))
								smBadge(stateLabel(bundle.Phase), bundlePhaseKind(bundle.Phase), badgeSoft)
							}
						})
						if desc := bundleDescription(bundle); desc != "" {
							descEl := prettyText(desc).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.MaxLines(2))
							design.TooltipIfTruncated(descEl, desc, desc, t.Type.Caption, false)
						}
					})
				}
			})
		})
	})
	ui.Box().Key(requiredSlotKey).Style(style.Width(style.Fill), style.MinHeight(captionLineHeight())).Children(func() {
		if selectedCount == 0 {
			ui.Text(tr("dashboard.candidate.select_bundle_required")).Style(style.FontSize(t.Type.Caption), style.TextColor(design.TokensOf().State.ForKind(design.StateWarning)))
		}
	})
}

func (s *viewState) bundleSelection() {
	if checked := s.checkedBundles(); s.progress != nil {
		s.renderBundlePicker("bundle-card-", "bundle-required-slot", s.progress.Bundles, true, len(checked))
	}
}

func bundleStatusBadgeMinWidth(bundle string) float32 {
	t, loc := design.TokensOf(), design.ContextLocale()
	raw := dotBadgeMinWidth(t.Type.Caption, 14+t.Space.Rel.Atomic,
		bundle+" · "+stateLabelFor(loc, "run_complete"), bundle+" · "+stateLabelFor(loc, "run_incomplete"),
		bundle+" · "+stateLabelFor(loc, "bound_missing"), bundle+" · "+stateLabelFor(loc, "running"),
		bundle+" · "+stateLabelFor(loc, "starting"), bundle+" · "+stateLabelFor(loc, "cancelling"),
		bundle+" · "+l10n.T(loc, "common.task.queued"),
		bundle+" · "+l10n.T(loc, "common.task.exit.blocked"), bundle+" · "+l10n.T(loc, "common.task.exit.incomplete"),
		bundle+" · "+l10n.T(loc, "common.task.exit.tool_error"),
		bundle+" · "+l10n.T(loc, "common.task.prep.switching_service"), bundle+" · "+l10n.T(loc, "common.task.prep.starting_engine"),
		bundle+" · "+l10n.T(loc, "common.task.prep.binding"),
		trf("dashboard.bundle.failed_badge", "bundle", bundle))
	return min(raw, max(float32(180), estimatedContentWidth()*0.45))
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
