package pages

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

// polystrataDownloadTaskCard renders a running install as a phase card and a
// finished one as a compact row that matches regular download rows.
func (s *viewState) polystrataDownloadTaskCard(c *ui.Context, task core.DownloadTask) {
	pendingHere := s.pendingDestructive.kind == string(destructiveCancelDownload) && s.pendingDestructive.id == task.TaskId
	if terminal(task.State) && !pendingHere {
		s.polystrataTerminalRow(c, task)
		return
	}
	s.polystrataActiveCard(c, task)
}

// polystrataStatusParts lists only the progress fields the task reports:
// stage · bytes · rate · ETA, or stage · percent · elapsed without byte progress.
func (s *viewState) polystrataStatusParts(c *ui.Context, task core.DownloadTask) []string {
	labels := polystrataPhaseLabels(c, task)
	stage := cmp.Or(downloadStageLabel(task.Stage), labels[min(polystrataPhaseIndex(task), len(labels)-1)])
	if byteParts := polystrataByteStatusParts(c, task); len(byteParts) > 0 {
		return append([]string{stage}, byteParts...)
	}
	parts := []string{stage}
	if task.Percent != nil {
		parts = append(parts, fmt.Sprintf("%.0f%%", max(0, min(100, *task.Percent))))
	}
	return appendNonEmpty(parts, s.formatTaskElapsed(c, cmp.Or(task.StageStartedAt, task.StartedAt)))
}

// polystrataByteStatusParts returns bytes · rate · ETA, or nil when the phase reports no bytes.
func polystrataByteStatusParts(c *ui.Context, task core.DownloadTask) []string {
	hasTotal := task.TotalBytes != nil && *task.TotalBytes > 0
	var parts []string
	switch {
	case hasTotal:
		parts = []string{fmt.Sprintf("%s / %s", formatDownloadBytes(task.DownloadedBytes), formatDownloadBytes(*task.TotalBytes))}
	case task.DownloadedBytes > 0:
		parts = []string{formatDownloadBytes(task.DownloadedBytes)}
	default:
		return nil
	}
	if task.BytesPerSecond == nil || *task.BytesPerSecond <= 0 {
		return parts
	}
	parts = append(parts, formatRate(*task.BytesPerSecond))
	if hasTotal && task.DownloadedBytes < *task.TotalBytes {
		parts = append(parts, trf(c, "downloads.eta.remaining", "eta", formatDownloadETA(float64(*task.TotalBytes-task.DownloadedBytes)/(*task.BytesPerSecond))))
	}
	return parts
}

// polystrataLiveCaption is the latest installer line core reports in Detail,
// falling back to the newest line of the install log.
func (s *viewState) polystrataLiveCaption(task core.DownloadTask) string {
	if detail := strings.TrimSpace(emptyText(task.Detail)); detail != "" {
		return detail
	}
	if snippet := s.readDownloadLogSnippet(task.TaskId, strings.TrimSpace(emptyText(task.LogPath))); snippet != "" {
		lines := strings.Split(snippet, "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			if line := strings.TrimSpace(lines[i]); line != "" {
				return line
			}
		}
	}
	return ""
}

func (s *viewState) polystrataActiveCard(c *ui.Context, task core.DownloadTask) {
	t := tokens(c)
	name := downloadDisplayName(task)
	logPath := strings.TrimSpace(emptyText(task.LogPath))
	applyMaterial(c, ui.Column(c.Key(task.TaskId)).Label(name).FillWidth().MinWidth(0).Gap(t.Density.Stack).Padding(t.Card.Padding), materialInset).Children(func() {
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Density.CardGap).Children(func() {
			ui.Row(c).Grow(1).MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Density.Row).Children(func() {
				balancedText(c, name).Bold().FontSize(t.Type.Section)
				ui.Text(c, polystrataTaskKindLabel(c, task.Kind)).FontSize(t.Type.Caption).TextColor(t.Color.FgTertiary)
			})
			s.polystrataInstallHeaderAction(c, task)
		})
		phaseProgress(c, phaseProgressOptions{
			Labels: polystrataPhaseLabels(c, task), Current: polystrataPhaseIndex(task),
			RowLabel: tr(c, "downloads.polystrata.phase_row_label"),
		})
		ratio, barLabel := polystrataProgressBarValues(c, task)
		progressBar(c, ratio, barLabel).Height(t.Density.Tight)
		status := strings.Join(s.polystrataStatusParts(c, task), " · ")
		statusEl := ui.Text(c, status).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgSecondary).MinWidth(0).SingleLine()
		studioTooltipIfTruncated(c, statusEl, status, status, t.Type.Caption, false)
		if live := s.polystrataLiveCaption(task); live != "" {
			sz := max(11, t.Type.Caption-1)
			liveEl := ui.Text(c, live).Font("monospace").FontSize(sz).TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, liveEl, live, live, sz, false)
		}
		if logPath != "" {
			s.polystrataInstallLogSection(c, task.TaskId, logPath)
		}
		collapseReveal(c, "polystrata-error-"+task.TaskId, task.Error != nil, 0, func() { s.downloadErrorView(c, task.Error) })
	})
}

func polystrataTerminalBadge(state string) (string, stateKind) {
	if state == "done" {
		return l10n.TR("downloads.badge.installed"), stateSuccess
	}
	return stateLabel(state), downloadStateKind(state)
}

func (s *viewState) polystrataTerminalRow(c *ui.Context, task core.DownloadTask) {
	t := tokens(c)
	name := downloadDisplayName(task)
	logPath := strings.TrimSpace(emptyText(task.LogPath))
	ui.Column(c.Key(task.TaskId)).FillWidth().Gap(6).Padding(7, 0).Children(func() {
		hWrapCenter(c, t.Density.Row, func() {
			renderDownloadIconAndDot(c, "dl-dots-"+task.TaskId, pick(task.Kind == "polystrata_model", "model", "engine"), name, task.Stage, task.State, false, -1)
			truncTextMiddle(c, name, t.Type.Caption, 700, t.Color.FgPrimary, false).MaxWidthPercent(100)
			smBadge(c, polystrataTaskKindLabel(c, task.Kind), stateNeutral, badgeOutline)
			label, kind := polystrataTerminalBadge(task.State)
			smBadge(c, label, kind, badgeSoft)
			ui.Box(c).Grow(1)
			ui.Row(c).Shrink(0).MaxWidthPercent(100).MinHeight(t.Control.MD).Justify(ui.End).AlignItems(ui.Center).Gap(t.Density.Row).Children(func() {
				s.polystrataDownloadActions(c, task)
			})
		}).FillWidth().MinWidth(0)
		if task.State == "failed" {
			phaseProgress(c, phaseProgressOptions{
				Labels: polystrataPhaseLabels(c, task), Current: polystrataFailedPhaseIndex(task), Failed: true,
				RowLabel: tr(c, "downloads.polystrata.phase_row_label"),
			})
		}
		collapseReveal(c, "polystrata-error-"+task.TaskId, task.Error != nil, 0, func() { s.downloadErrorView(c, task.Error) })
		if task.State == "failed" && logPath != "" {
			s.polystrataInstallLogSection(c, task.TaskId, logPath)
		}
		if task.Kind != core.ManagedStrataInstallMode {
			s.polystrataRuntimeProxyGuidance(c, task)
		}
	})
}

func (s *viewState) polystrataDownloadActions(c *ui.Context, task core.DownloadTask) {
	name := downloadDisplayName(task)
	switch task.State {
	case "done":
		ghostButton(c, tr(c, "downloads.polystrata.go_benchmark")).Disabled(s.busy).OnClick(func() {
			s.startBenchmarkFromPolystrataTask(task)
		})
	case "failed", "cancelled":
		cancelled := task.State == "cancelled"
		retryLabel := tr(c, pick(cancelled, "downloads.polystrata.resume_install", "downloads.polystrata.retry_install"))
		retryDoneKey := pick(cancelled, "downloads.polystrata.toast.resumed", "downloads.polystrata.toast.retried")
		button(c, retryLabel).Disabled(s.busy || s.downloadRetryActive(task)).OnClick(func() {
			s.workDownload(func() (string, *core.ApiError) {
				_, e := s.service.RetryDownload(task.TaskId)
				return l10n.TR(retryDoneKey), e
			})
		})
	default:
		return
	}
	dismissLabel := tr(c, "downloads.action.dismiss")
	outlineIconButton(c, remixicon.X, dismissLabel).Label(dismissLabel + " · " + name).OnClick(func() { s.dismissDownloadTask(task) })
}
