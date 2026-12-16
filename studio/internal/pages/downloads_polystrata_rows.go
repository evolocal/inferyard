package pages

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func polystrataActionSlotWidth(c *ui.Context, taskKind string) float32 {
	t := tokens(c)
	dismissW := squareIconButtonSize(c)
	cancelW := measuredMDButtonWidth(c, tr(c, "downloads.polystrata.cancel_install"))
	if taskKind == "engine_update" {
		return max(cancelW, dismissW)
	}
	retryW := max(
		measuredMDButtonWidth(c, tr(c, "downloads.polystrata.resume_install")),
		measuredMDButtonWidth(c, tr(c, "downloads.polystrata.retry_install")),
	)
	w := max(cancelW, retryW+t.Space.Rel.Tight+dismissW)
	if taskKind != "engine" {
		benchW := measuredMDButtonWidth(c, tr(c, "downloads.polystrata.go_benchmark"))
		w = max(w, benchW+t.Space.Rel.Tight+dismissW)
	}
	return w
}

// polystrataDownloadTaskCard renders a guided install as a regular download row;
// running installs add the phase stepper, progress and live log below the row.
func (s *viewState) polystrataDownloadTaskCard(c *ui.Context, task core.DownloadTask) {
	t := tokens(c)
	name := downloadDisplayName(task)
	pendingHere := s.pendingDestructive.kind == string(destructiveCancelDownload) && s.pendingDestructive.id == task.TaskId
	running := !terminal(task.State) || pendingHere
	logPath := strings.TrimSpace(emptyText(task.LogPath))
	ratio, barLabel := polystrataProgressBarValues(c, task)
	loc := contextLocale(c)
	stateMinW := dotBadgeMinWidth(c, c.Theme().Rem(.86), 2*t.Space.Rel.Tight+2,
		tr(c, "downloads.badge.installing"), tr(c, "downloads.badge.installed"),
		stateLabelFor(loc, "failed"), stateLabelFor(loc, "cancelled"))
	actionSlotW := polystrataActionSlotWidth(c, task.Kind)
	ui.Column(c.Key(task.TaskId)).Label(name).FillWidth().Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, 0).Children(func() {
		hWrapCenter(c, t.Space.Rel.Tight, func() {
			renderDownloadIconAndDot(c, "dl-dots-"+task.TaskId, pick(task.Kind == "polystrata_model", "model", "engine"), name, task.Stage, task.State, running, ratio)
			truncTextMiddle(c, name, t.Type.Caption, 700, t.Color.FgPrimary, false).MaxWidthPercent(100)
			smBadge(c, polystrataTaskKindLabel(c, task.Kind), stateNeutral, badgeOutline)
			label, kind := polystrataStateBadge(task.State)
			smBadge(c, label, kind, badgeSoft).MinWidth(stateMinW)
			ui.Box(c).Grow(1)
			ui.Row(c).Shrink(0).MinWidth(actionSlotW).MaxWidthPercent(100).MinHeight(t.Control.MD).Justify(ui.End).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				s.polystrataDownloadActions(c, task, running)
			})
		}).FillWidth().MinWidth(0)
		collapseReveal(c, "polystrata-running-"+task.TaskId, running, t.Space.Rel.Tight, func() {
			s.polystrataRunningBody(c, task, ratio, barLabel)
		})
		collapseReveal(c, "polystrata-failed-phase-"+task.TaskId, !running && task.State == "failed", 0, func() {
			phaseProgress(c, phaseProgressOptions{
				Labels: polystrataPhaseLabels(c, task), Current: polystrataFailedPhaseIndex(task), Failed: true,
				RowLabel: tr(c, "downloads.polystrata.phase_row_label"),
			})
		})
		// The stepper already marks the failed phase, so the error view omits its stage line.
		collapseReveal(c, "polystrata-error-"+task.TaskId, task.Error != nil, 0, func() { s.downloadErrorView(c, task.Error, false) })
		// Some installs prefill LogPath without writing it; hide the toggle until the log has content.
		hasLog := logPath != "" && (running || task.State == "failed") && s.readDownloadLogSnippet(task.TaskId, logPath) != ""
		collapseReveal(c, "polystrata-log-"+task.TaskId, hasLog, 0, func() {
			s.polystrataInstallLogSection(c, task.TaskId, logPath, running)
		})
		if task.Kind != core.ManagedStrataInstallMode && task.Kind != "engine_update" {
			s.polystrataRuntimeProxyGuidance(c, task)
		}
	})
}

func (s *viewState) polystrataRunningBody(c *ui.Context, task core.DownloadTask, ratio float64, barLabel string) {
	t := tokens(c)
	phaseProgress(c, phaseProgressOptions{
		Labels: polystrataPhaseLabels(c, task), Current: polystrataPhaseIndex(task),
		RowLabel: tr(c, "downloads.polystrata.phase_row_label"),
	})
	status := strings.Join(s.polystrataStatusParts(c, task), " · ")
	hRow(c, 0, func() {
		if status != "" {
			statusEl := ui.Text(c, status).FontSize(t.Type.ShellLabel).FontFeatures("tnum").TextColor(t.Color.FgSecondary).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, statusEl, status, status, t.Type.ShellLabel, false)
		}
	}).MinWidth(0).MinHeight(shellLabelLineHeight(c))
	progressBar(c, ratio, barLabel).Height(4)
	live := s.polystrataLiveCaption(task)
	hRow(c, 0, func() {
		if live != "" {
			// Monospace glyphs read larger; keep the log line below the status line.
			sz := max(10, t.Type.ShellLabel-1)
			liveEl := ui.Text(c, live).Font("monospace").FontSize(sz).TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, liveEl, live, live, sz, false)
		}
	}).MinWidth(0).MinHeight(shellLabelLineHeight(c))
}

// polystrataStatusParts lists only the progress fields the task reports:
// bytes · rate · ETA, or the elapsed time of the current phase without byte progress.
// The stepper names the phase and the bar shows overall progress, so neither repeats here.
func (s *viewState) polystrataStatusParts(c *ui.Context, task core.DownloadTask) []string {
	if byteParts := polystrataByteStatusParts(c, task); len(byteParts) > 0 {
		return byteParts
	}
	return appendNonEmpty(nil, s.polystrataPhaseElapsed(c, cmp.Or(task.StageStartedAt, task.StartedAt)))
}

// polystrataPhaseElapsed formats elapsed time like download ETAs ("2m 14s") and ticks each second.
func (s *viewState) polystrataPhaseElapsed(c *ui.Context, startedAt string) string {
	started, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(startedAt))
	if err != nil {
		return ""
	}
	elapsed := max(time.Duration(0), s.currentClock(c).Sub(started))
	c.After(time.Second - (elapsed % time.Second))
	return trf(c, "common.elapsed.running", "duration", formatDownloadETA(max(1, elapsed.Seconds())))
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

func polystrataStateBadge(state string) (string, stateKind) {
	switch state {
	case "done":
		return l10n.TR("downloads.badge.installed"), stateSuccess
	case "failed", "cancelled":
		return stateLabel(state), downloadStateKind(state)
	default:
		return l10n.TR("downloads.badge.installing"), stateActive
	}
}

func (s *viewState) polystrataDownloadActions(c *ui.Context, task core.DownloadTask, running bool) {
	if running {
		if s.destructiveAction(c, destructiveOption{
			kind: destructiveCancelDownload, id: task.TaskId,
			label: tr(c, "downloads.polystrata.cancel_install"), confirmLabel: tr(c, "downloads.polystrata.cancel_install_confirm"),
			dismissLabel: tr(c, "downloads.polystrata.resume_install"), prompt: tr(c, "downloads.polystrata.cancel_install_prompt"),
			disabled: s.busy,
		}) {
			s.workDownload(func() (string, *core.ApiError) {
				_, e := s.service.CancelDownload(task.TaskId)
				return l10n.TR("downloads.polystrata.toast.cancel_requested"), e
			})
		}
		return
	}
	switch task.State {
	case "done":
		// Benchmark preselection resolves PolyStrata/Strata installs; managed engines and updates only dismiss.
		if task.Kind != "engine" && task.Kind != "engine_update" {
			button(c, tr(c, "downloads.polystrata.go_benchmark")).Disabled(s.busy).OnClick(func() {
				s.startBenchmarkFromPolystrataTask(task)
			})
		}
	case "failed", "cancelled":
		if task.Kind != "engine_update" {
			cancelled := task.State == "cancelled"
			retryLabel := tr(c, pick(cancelled, "downloads.polystrata.resume_install", "downloads.polystrata.retry_install"))
			retryDoneKey := pick(cancelled, "downloads.polystrata.toast.resumed", "downloads.polystrata.toast.retried")
			button(c, retryLabel).Disabled(s.busy || s.downloadRetryActive(task)).OnClick(func() {
				s.workDownload(func() (string, *core.ApiError) {
					_, e := s.service.RetryDownload(task.TaskId)
					return l10n.TR(retryDoneKey), e
				})
			})
		}
	default:
		return
	}
	dismissLabel := tr(c, "downloads.action.dismiss")
	outlineIconButton(c, remixicon.X, dismissLabel).Label(dismissLabel + " · " + downloadDisplayName(task)).OnClick(func() { s.dismissDownloadTask(task) })
}
