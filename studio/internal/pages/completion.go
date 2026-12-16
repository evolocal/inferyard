package pages

import (
	"fmt"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) completionView(c *ui.Context) {
	t := tokens(c)
	runs, path := s.completionRuns(), s.completedReportPath()
	ui.Column(c.Key("completion-body")).FillWidth().MinWidth(0).MinHeight(120).
		Gap(t.Space.Rel.Group).Transition(sizeHeightTransition(c)).Children(func() {
		if len(runs) == 0 {
			ui.Text(c, tr(c, "dashboard.completion.empty")).TextColor(t.Color.FgSecondary)
			return
		}
		for _, r := range runs {
			host := applyMaterial(c, ui.Column(c.Key("completion-run-"+r.Path)).FillWidth().Gap(t.Space.Rel.Group).Padding(t.Space.Inset.NestedX), materialSunken)
			host.Children(func() {
				hWrap(c, t.Space.Rel.Tight, func() {
					ui.Box(c).Grow(1).MinWidth(140).MaxWidthPercent(100).Children(func() {
						truncTextMiddle(c, completionRunTitle(r), t.Type.Body, 700, t.Color.FgPrimary, false)
					})
					smBadge(c, stateLabel(r.Status), historyStatusKind(r.Status), badgeDot)
				})
				ui.Grid(c).FillWidth().Columns(pick(compactLayout(c), 1, 3)).Gap(t.Space.Rel.Group).Children(func() {
					for _, cell := range []struct {
						label, value string
						tnum         bool
					}{
						{tr(c, "common.metric.pass_rate"), runPassRate(r), true},
						{tr(c, "common.duration"), runDuration(r), true},
						{tr(c, "common.status"), stateLabel(r.Status), false},
					} {
						ui.Column(c).Gap(t.Space.Rel.Atomic).Children(func() {
							secondaryCaption(c, cell.label)
							val := ui.Text(c, cell.value).Bold()
							if cell.tnum {
								val.FontFeatures("tnum")
							}
						})
					}
				})
				s.renderRunCommunityShare(c, host, r)
			})
		}
	})
	s.completionActions(c, path)
}

func (s *viewState) completionActions(c *ui.Context, path string) {
	cardDivider(c)
	studioTooltipGroup(c, ui.Row(c).FillWidth().Justify(ui.End).Wrap().AlignItems(ui.Center).Gap(tokens(c).Space.Rel.Tight), func() {
		outlineIconButton(c, remixicon.RotateCw, tr(c, "dashboard.completion.run_again")).OnClick(s.newBenchmark)
		if path != "" {
			primaryIconButton(c, remixicon.Eye, tr(c, "common.action.view_report")).OnClick(func() { s.openReport(path) })
		} else {
			primaryIconButton(c, remixicon.Eye, tr(c, "dashboard.completion.view_reports")).OnClick(func() { s.selected = "reports" })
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

func (s *viewState) taskAssetsView(c *ui.Context) {
	assets, rec, t := s.availableTaskAssets(), s.starterRecommendation(), tokens(c)
	hasStarter := s.hasStarterContent(rec)
	card(c, tr(c, "onboarding.assets.title"), func() {
		hWrap(c, t.Space.Rel.Tight, func() {
			for _, asset := range []struct {
				kind, label string
				available   bool
			}{
				{"engine", tr(c, "common.engine"), assets.engine},
				{"model", tr(c, "common.model"), assets.model},
			} {
				status, kind := tr(c, "onboarding.assets.pending"), stateNeutral
				if asset.available {
					status, kind = tr(c, "onboarding.assets.found"), stateSuccess
				} else if slices.ContainsFunc(s.downloads, func(d core.DownloadTask) bool {
					return (d.Kind == asset.kind || d.Kind == "polystrata") && d.State == "downloading"
				}) {
					status, kind = tr(c, "common.state.downloading"), stateActive
				}
				badge(c, asset.label+" · "+status, kind, badgeOptions{Style: badgeDot})
			}
		})
		collapseReveal(c, "onboarding-assets-refreshing", s.registry.Refreshing, 0, func() {
			ui.Text(c, tr(c, "onboarding.assets.refreshing")).TextColor(t.Color.FgSecondary)
		})
		errorView(c, s.registry.ModelError)
		shown := map[string]bool{}
		for _, bundle := range s.taskBundles() {
			if reason := emptyText(bundle.BlockedReason); reason != "" && reason != "no_local_model" && !shown[reason] {
				compactNotice(c, stateDanger, human(reason))
				shown[reason] = true
			}
		}
		collapseReveal(c, "onboarding-stop-orphan", s.engineState.State == "orphaned", 0, func() { s.stopOrphanButton(c) })
		cardDivider(c)
		studioTooltipGroup(c, ui.Row(c).FillWidth().Justify(ui.End).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
			outlineIconButton(c, remixicon.FolderOpen, tr(c, "onboarding.assets.use_existing")).OnClick(func() {
				if len(s.registry.Engines) == 0 && len(s.registry.Models) > 0 {
					s.openLocalEngineWizard("")
					return
				}
				s.modelsTab = modelsTabInstalled
				s.navigateTo("models", "")
			})
			if s.activeDownloadCount() > 0 {
				primaryButton(c, tr(c, "onboarding.assets.view_install")).OnClick(func() { s.navigateTo(s.downloadsPage(), "") })
			} else if !hasStarter {
				primaryButton(c, tr(c, "common.action.go_overview")).OnClick(func() { s.navigateTo("overview", "") })
			}
		})
	})
	collapseReveal(c, "dashboard-starter-panel", hasStarter && s.activeDownloadCount() == 0, 0, func() {
		s.renderStarterRecommendationPanel(c, "dashboard")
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
