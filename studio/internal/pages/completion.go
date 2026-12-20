package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"slices"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) completionView() {
	t := design.TokensOf()
	runs, path := s.completionRuns(), s.completedReportPath()
	ui.Column().Key("completion-body").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(120), style.Gap(t.Space.Rel.Group), sizeHeightTransition()).Children(func() {
		if len(runs) == 0 {
			ui.Text(tr("dashboard.completion.empty")).Style(style.TextColor(t.Color.FgSecondary))
			return
		}
		for _, r := range runs {
			host := cardInsetWell(ui.Column().Key("completion-run-"+r.Path).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.NestedX)))
			host.Children(func() {
				hWrap(t.Space.Rel.Tight, func() {
					ui.Box().Style(style.Grow(1), style.MinWidth(140), style.MaxWidth(style.Percent(100))).Children(func() {
						truncTextMiddle(completionRunTitle(r), t.Type.Body, 700, t.Color.FgPrimary, false)
					})
					smBadge(stateLabel(r.Status), historyStatusKind(r.Status), badgeDot)
				})
				cols := contentColumns(200, 2)
				ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
					for _, cell := range []struct {
						label, value string
					}{
						{tr("common.metric.pass_rate"), runPassRate(r)},
						{tr("common.duration"), runDuration(r)},
					} {
						ui.Column().Style(style.Gap(t.Space.Rel.Atomic)).Children(func() {
							secondaryCaption(cell.label)
							ui.Text(cell.value).Style(style.FontWeight(style.Bold), style.FontFeatures("tnum"))
						})
					}
				})
				s.renderRunCommunityShare(host, r)
			})
		}
	})
	s.completionActions(path)
}

func (s *viewState) completionActions(path string) {
	cardDivider()
	design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Wrap(true), style.Align(style.Center), style.Gap(design.TokensOf().Space.Rel.Tight)), func() {
		outlineIconButton(remixicon.RotateCw, tr("dashboard.completion.run_again")).OnClick(func() {
			s.newBenchmark()
			s.notify()
		})
		if path != "" {
			primaryButton(tr("common.action.view_report")).OnClick(func() {
				s.openReport(path)
				s.notify()
			})
		} else {
			primaryButton(tr("dashboard.completion.view_reports")).OnClick(func() {
				s.selected = "reports"
				s.notify()
			})
		}
	})
}

func (s *viewState) completedReportPath() string {
	if s.task.report != "" {
		return s.task.report
	}
	if s.progress != nil {
		return emptyText(s.progress.Report.Path)
	}
	return ""
}

func (s *viewState) completionRuns() []core.RunSummary {
	keys := map[string]bool{}
	for _, path := range s.task.runs {
		keys[path] = true
	}
	if len(keys) == 0 && s.progress != nil {
		for _, id := range s.progress.Report.Runs {
			keys[id] = true
		}
	}
	if len(keys) == 0 {
		return nil
	}
	var runs []core.RunSummary
	for _, run := range s.historyRuns() {
		if keys[run.Path] || keys[run.RunId] {
			runs = append(runs, run)
		}
	}
	return runs
}

func completionRunTitle(run core.RunSummary) string {
	name := text(run.Bundle)
	if model := emptyText(run.ModelName); model != "" {
		return model + " · " + name
	}
	return name
}

func runPassRate(run core.RunSummary) string {
	if run.Score == nil || run.Score.Valid == 0 {
		return "—"
	}
	if gap := run.Score.RateGap(); gap != "" {
		return l10n.TRf("dashboard.completion.pass_rate_gap", "passed", run.Score.Passed, "valid", run.Score.Valid, "gap", gapDescription(*run.Score, gap))
	}
	line := fmt.Sprintf("%d / %d", run.Score.Passed, run.Score.Valid)
	if run.Score.Rate != nil {
		line += fmt.Sprintf(" · %.1f%%", *run.Score.Rate*100)
	}
	return line + failedNote(*run.Score)
}

func failedNote(score core.RunScore) string {
	if score.Failed == 0 {
		return ""
	}
	return l10n.TRf("dashboard.completion.failed_note", "count", score.Failed)
}

func gapDescription(score core.RunScore, gap string) string {
	switch {
	case score.Unscorable > 0:
		return l10n.TRf("dashboard.score.gap_unscorable", "count", score.Unscorable)
	case score.Missing > 0:
		return l10n.TRf("dashboard.score.gap_missing", "count", score.Missing)
	default:
		return l10n.TR("dashboard.score.gap_incomplete")
	}
}

func runDuration(run core.RunSummary) string {
	start, finish := emptyText(run.StartedAt), emptyText(run.FinishedAt)
	if start == "" || finish == "" {
		return "—"
	}
	from, err := time.Parse(time.RFC3339Nano, start)
	if err != nil {
		return "—"
	}
	to, err := time.Parse(time.RFC3339Nano, finish)
	if err != nil || to.Before(from) {
		return "—"
	}
	return formatDurationFor(l10n.CurrentLocale(), to.Sub(from))
}

func formatDurationFor(loc string, d time.Duration) string {
	if d < time.Minute {
		return l10n.Tf(loc, "common.duration.seconds", "seconds", fmt.Sprintf("%.2f", d.Seconds()))
	}
	d = d.Round(time.Second)
	hours, minutes, seconds := int(d/time.Hour), int(d/time.Minute)%60, int(d/time.Second)%60
	if hours > 0 {
		return l10n.Tf(loc, "common.duration.hours_minutes", "hours", hours, "minutes", minutes)
	}
	return l10n.Tf(loc, "common.duration.minutes_seconds", "minutes", minutes, "seconds", seconds)
}

type taskAssets struct{ model, engine bool }

func (s *viewState) availableTaskAssets() taskAssets { return registryTaskAssets(s.registry) }

func registryTaskAssets(reg core.Registry) taskAssets {
	return taskAssets{
		engine: len(reg.Engines) > 0,
		model:  slices.ContainsFunc(reg.Models, func(m core.ModelAsset) bool { return m.Available }),
	}
}

func (s *viewState) selectedModelPath() string {
	if m := s.selectedModel(); m != nil {
		return cleanMatchPath(m.Path)
	}
	return ""
}

func (s *viewState) reconcileSelectedModel(prevModelPath string) bool {
	if s.model == "" || slices.ContainsFunc(s.registry.Models, func(m core.ModelAsset) bool { return m.Name == s.model && m.Available }) {
		return false
	}
	if prevModelPath != "" {
		var matches []string
		for _, model := range s.registry.Models {
			if model.Available && model.Format == "strata_pack" &&
				slices.ContainsFunc(model.CoveredPaths, func(p string) bool { return cleanMatchPath(p) == prevModelPath }) {
				matches = append(matches, model.Name)
			}
		}
		if len(matches) == 1 {
			s.model = matches[0]
			return false
		}
		s.model = ""
		return true
	}
	s.model = ""
	return false
}

func (s *viewState) preparingTask() bool {
	if s.running() != nil || s.binding || s.resumeSource != nil {
		return false
	}
	if s.task.stage != "" {
		return s.task.stage == "prepare_candidate"
	}
	return s.progress != nil && (s.progress.NextAction == "device_check" || s.progress.NextAction == "prepare_candidate")
}

func (s *viewState) needsTaskAssets() bool {
	assets := s.availableTaskAssets()
	return s.preparingTask() && (!assets.model || !assets.engine)
}

func (s *viewState) taskAssetsView() {
	assets, t := s.availableTaskAssets(), design.TokensOf()
	spotOpts := s.modelsCatalogOpts(false, core.NodeSnapshot{})
	spotOpts.keyPrefix = "dashboard"
	spotOpts.showBrowseAll = true
	spotSnap := s.launchableSpotlight(s.modelCatalogSnapshotFor(spotOpts.nodeKey, spotOpts.rawDeviceJSON))
	hasSpotlight := spotSnap.Spotlight.Primary != nil || s.isCatalogSpotlightPending(spotOpts)
	card(tr("onboarding.assets.title"), func() {
		hWrap(t.Space.Rel.Tight, func() {
			for _, asset := range []struct {
				kind, label string
				available   bool
			}{
				{"engine", tr("common.engine"), assets.engine},
				{"model", tr("common.model"), assets.model},
			} {
				status, kind := tr("onboarding.assets.pending"), design.StateNeutral
				if asset.available {
					status, kind = tr("onboarding.assets.found"), design.StateSuccess
				} else if slices.ContainsFunc(s.downloads, func(d core.DownloadTask) bool {
					return (d.Kind == asset.kind || d.Kind == "polystrata") && d.State == "downloading"
				}) {
					status, kind = tr("common.state.downloading"), design.StateActive
				}
				badge(asset.label+" · "+status, kind, badgeOptions{Style: badgeDot})
			}
		})
		collapseReveal("onboarding-assets-refreshing", s.registry.Refreshing, 0, func() {
			ui.Text(tr("onboarding.assets.refreshing")).Style(style.TextColor(t.Color.FgSecondary))
		})
		errorView(s.registry.ModelError)
		shown := map[string]bool{}
		for _, bundle := range s.taskBundles() {
			if reason := emptyText(bundle.BlockedReason); reason != "" && reason != "no_local_model" && !shown[reason] {
				compactNotice(design.StateDanger, human(reason))
				shown[reason] = true
			}
		}
		collapseReveal("onboarding-stop-orphan", s.engineState.State == "orphaned", 0, func() { s.stopOrphanButton() })
		cardDivider()
		design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
			outlineIconButton(remixicon.FolderOpen, tr("onboarding.assets.use_existing")).OnClick(func() {
				if len(s.registry.Engines) == 0 && len(s.registry.Models) > 0 {
					s.openLocalEngineWizard("")
					s.notify()
					return
				}
				s.modelsTab = modelsTabInstalled
				s.navigateTo("models", "")
				s.notify()
			})
			if s.activeDownloadCount() > 0 {
				primaryButton(tr("onboarding.assets.view_install")).OnClick(func() {
					s.navigateTo(s.downloadsPage(), "")
					s.notify()
				})
			} else if !hasSpotlight {
				primaryButton(tr("common.action.go_overview")).OnClick(func() {
					s.navigateTo("overview", "")
					s.notify()
				})
			}
		})
	})
	collapseReveal("dashboard-starter-panel", hasSpotlight && s.activeDownloadCount() == 0, 0, func() {
		s.renderCatalogSpotlight(spotSnap, spotOpts)
	})
}

func (s *viewState) activeDownloadCount() int { return s.countDownloads("downloading") }

func (s *viewState) countDownloads(state string) int {
	count := 0
	for _, task := range s.downloads {
		if task.State == state {
			count++
		}
	}
	return count
}

func (s *viewState) downloadResolved(failed core.DownloadTask, failedIndex int) bool {
	for i, task := range s.downloads {
		if i >= failedIndex {
			break
		}
		if task.Kind != failed.Kind || task.SourceUrl != failed.SourceUrl || task.TaskId == failed.TaskId {
			continue
		}
		if failed.Kind == "polystrata" && failed.DisplayName != "" && task.DisplayName != "" && task.DisplayName != failed.DisplayName {
			continue
		}
		if task.State == "downloading" || task.State == "done" {
			return true
		}
	}
	return false
}

func (s *viewState) liveBundleTask(bundle string) *core.RunTask {
	for i := range s.tasks {
		if t := &s.tasks[i]; t.Kind != "context_speed" && !terminal(t.State) && emptyText(t.Bundle) == bundle {
			return t
		}
	}
	return nil
}

func missingModelResult(r core.WizardResult) bool {
	return r.ExitCode == 2 && len(r.Limitations) == 1 && r.Limitations[0] == "no_local_model"
}
