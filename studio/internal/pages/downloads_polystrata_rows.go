package pages

import (
	"cmp"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type cancellingDownloadsState struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (c *cancellingDownloadsState) set(id string, active bool) {
	if c == nil || id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ids == nil {
		if !active {
			return
		}
		c.ids = map[string]bool{}
	}
	if active {
		c.ids[id] = true
	} else {
		delete(c.ids, id)
	}
}

func (c *cancellingDownloadsState) has(id string) bool {
	if c == nil || id == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ids[id]
}

func cancellingDownloadsStore() *cancellingDownloadsState {
	return pageWindowState("pages.cancelling_downloads", func() cancellingDownloadsState {
		return cancellingDownloadsState{ids: map[string]bool{}}
	})
}

func polystrataActionSlotWidth(taskKind string) float32 {
	t := tokens()
	dismissW := squareIconButtonSize()
	cancelW := measuredMDButtonWidth(tr("downloads.polystrata.cancel_install"))
	if taskKind == "engine_update" {
		return max(cancelW, dismissW)
	}
	retryW := max(
		measuredMDButtonWidth(tr("downloads.polystrata.resume_install")),
		measuredMDButtonWidth(tr("downloads.polystrata.retry_install")),
	)
	w := max(cancelW, retryW+t.Space.Rel.Tight+dismissW)
	if taskKind != "engine" {
		benchW := measuredMDButtonWidth(tr("downloads.polystrata.go_benchmark"))
		w = max(w, benchW+t.Space.Rel.Tight+dismissW)
	}
	return w
}

// polystrataDownloadTaskCard renders a guided install as a regular download row;
// running installs add the phase stepper, progress and live log below the row.
func (s *viewState) polystrataDownloadTaskCard(task core.DownloadTask) {
	c := ui.Current()
	t := tokens()
	name := downloadDisplayName(task)
	pendingHere := s.pendingDestructive.kind == string(destructiveCancelDownload) && s.pendingDestructive.id == task.TaskId
	running := !terminal(task.State) || pendingHere
	cancelStore := cancellingDownloadsStore()
	if terminal(task.State) {
		cancelStore.set(task.TaskId, false)
	}
	cancelling := !terminal(task.State) && cancelStore.has(task.TaskId)
	logPath := strings.TrimSpace(emptyText(task.LogPath))
	ratio, barLabel := polystrataProgressBarValues(task)
	loc := contextLocale()
	stateMinW := dotBadgeMinWidth(c.Theme().Rem(.86), 2*t.Space.Rel.Tight+2,
		tr("downloads.badge.installing"), tr("downloads.badge.installed"),
		stateLabelFor(loc, "cancelling"), stateLabelFor(loc, "failed"), stateLabelFor(loc, "cancelled"))
	actionSlotW := polystrataActionSlotWidth(task.Kind)
	ui.Column().Key(task.TaskId).Label(name).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			renderDownloadIconAndDot("dl-dots-"+task.TaskId, pick(task.Kind == "polystrata_model", "model", "engine"), name, task.Stage, task.State, running, ratio)
			truncTextMiddle(name, t.Type.Caption, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			smBadge(polystrataTaskKindLabel(task.Kind), stateNeutral, badgeOutline)
			badgeState := task.State
			if cancelling {
				badgeState = "cancelling"
			}
			label, kind := polystrataStateBadge(badgeState)
			smBadge(label, kind, badgeSoft).Style(style.MinWidth(stateMinW))
			ui.Box().Style(style.Grow(1))
			ui.Row().Style(style.NoShrink(true), style.MinWidth(actionSlotW), style.MaxWidth(style.Percent(100)), style.MinHeight(t.Control.MD), style.Justify(style.End), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				s.polystrataDownloadActions(task, running, cancelling, cancelStore)
			})
		}).Style(style.Width(style.Fill), style.MinWidth(0))
		collapseReveal("polystrata-running-"+task.TaskId, running, t.Space.Rel.Tight, func() {
			s.polystrataRunningBody(task, ratio, barLabel)
		})
		collapseReveal("polystrata-failed-phase-"+task.TaskId, !running && task.State == "failed", 0, func() {
			phaseProgress(phaseProgressOptions{
				Labels: polystrataPhaseLabels(task), Current: polystrataFailedPhaseIndex(task), Failed: true,
				RowLabel: tr("downloads.polystrata.phase_row_label"),
			})
		})
		// The stepper already marks the failed phase, so the error view omits its stage line.
		collapseReveal("polystrata-error-"+task.TaskId, task.Error != nil, 0, func() {
			err, pendingKey := s.downloadErrorForTask(task)
			s.downloadErrorViewWithOptions(err, false, false, pendingKey)
		})
		// Some installs prefill LogPath without writing it; hide the toggle until the log has content.
		hasLog := logPath != "" && (running || task.State == "failed") && s.readDownloadLogSnippet(task.TaskId, logPath) != ""
		collapseReveal("polystrata-log-"+task.TaskId, hasLog, 0, func() {
			s.polystrataInstallLogSection(task.TaskId, logPath, running)
		})
		if task.Kind != core.ManagedStrataInstallMode && task.Kind != "engine_update" {
			s.polystrataRuntimeProxyGuidance(task)
		}
		s.modelMirrorFallbackNotice(task)
	})
}

func (s *viewState) polystrataRunningBody(task core.DownloadTask, ratio float64, barLabel string) {
	t := tokens()
	phaseProgress(phaseProgressOptions{
		Labels: polystrataPhaseLabels(task), Current: polystrataPhaseIndex(task),
		RowLabel: tr("downloads.polystrata.phase_row_label"),
	})
	byteParts := polystrataByteStatusParts(task)
	hRow(0, func() {
		attrs := []style.Attr{
			style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"),
			style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true),
		}
		if len(byteParts) > 0 {
			status := strings.Join(byteParts, " · ")
			statusEl := ui.Text(status).Style(attrs...)
			studioTooltipIfTruncated(statusEl, status, status, t.Type.ShellLabel, false)
			return
		}
		sig, initial := s.polystrataPhaseElapsedSignal(cmp.Or(task.StageStartedAt, task.StartedAt))
		if sig != nil {
			statusEl := ui.Textf("%s", sig).Style(attrs...)
			studioTooltipIfTruncated(statusEl, initial, initial, t.Type.ShellLabel, false)
		} else if initial != "" {
			statusEl := ui.Text(initial).Style(attrs...)
			studioTooltipIfTruncated(statusEl, initial, initial, t.Type.ShellLabel, false)
		}
	}).Style(style.MinWidth(0), style.MinHeight(shellLabelLineHeight()))
	progressBar(ratio, barLabel).Style(style.Height(4))
	live := s.polystrataLiveCaption(task)
	hRow(0, func() {
		if live != "" {
			// Monospace glyphs read larger; keep the log line below the status line.
			sz := max(10, t.Type.ShellLabel-1)
			liveEl := ui.Text(live).Style(style.Font("monospace"), style.FontSize(sz), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true))
			studioTooltipIfTruncated(liveEl, live, live, sz, false)
		}
	}).Style(style.MinWidth(0), style.MinHeight(shellLabelLineHeight()))
}

// polystrataStatusParts lists only the progress fields the task reports:
// bytes · rate · ETA, or the elapsed time of the current phase without byte progress.
// The stepper names the phase and the bar shows overall progress, so neither repeats here.
func (s *viewState) polystrataStatusParts(task core.DownloadTask) []string {
	if byteParts := polystrataByteStatusParts(task); len(byteParts) > 0 {
		return byteParts
	}
	return appendNonEmpty(nil, s.polystrataPhaseElapsed(cmp.Or(task.StageStartedAt, task.StartedAt)))
}

func formatPolystrataPhaseElapsedFor(loc string, elapsed time.Duration) string {
	return l10n.Tf(loc, "common.elapsed.running", "duration", formatDownloadETA(max(1, elapsed.Seconds())))
}

func (s *viewState) polystrataPhaseElapsedSignal(startedAt string) (*ui.Signal[string], string) {
	loc := contextLocale()
	return liveElapsedSignal(safeCurrentContext(), startedAt, func(elapsed time.Duration) string {
		return formatPolystrataPhaseElapsedFor(loc, elapsed)
	}, nil)
}

// polystrataPhaseElapsed formats elapsed time like download ETAs ("2m 14s") without scheduling rebuilds.
func (s *viewState) polystrataPhaseElapsed(startedAt string) string {
	started, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(startedAt))
	if err != nil {
		return ""
	}
	elapsed := max(time.Duration(0), s.currentClock().Sub(started))
	return formatPolystrataPhaseElapsedFor(contextLocale(), elapsed)
}

// polystrataByteStatusParts returns bytes · rate · ETA, or nil when the phase reports no bytes.
func polystrataByteStatusParts(task core.DownloadTask) []string {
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
		parts = append(parts, trf("downloads.eta.remaining", "eta", formatDownloadETA(float64(*task.TotalBytes-task.DownloadedBytes)/(*task.BytesPerSecond))))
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
	case "cancelling":
		return stateLabel(state), stateWarning
	case "failed", "cancelled":
		return stateLabel(state), downloadStateKind(state)
	default:
		return l10n.TR("downloads.badge.installing"), stateActive
	}
}

func (s *viewState) polystrataDownloadActions(task core.DownloadTask, running, cancelling bool, cancelStore *cancellingDownloadsState) {
	if running {
		s.destructiveDialog(destructiveOption{
			kind: destructiveCancelDownload, id: task.TaskId,
			label: tr("downloads.polystrata.cancel_install"), confirmLabel: tr("downloads.polystrata.cancel_install_confirm"),
			dismissLabel: tr("downloads.polystrata.resume_install"), prompt: tr("downloads.polystrata.cancel_install_prompt"),
			disabled: s.busy || cancelling,
		}, func() {
			cancelStore.set(task.TaskId, true)
			s.workDownload(func() (string, *core.ApiError) {
				_, e := s.service.CancelDownload(task.TaskId)
				if e != nil {
					cancelStore.set(task.TaskId, false)
				}
				return l10n.TR("downloads.polystrata.toast.cancel_requested"), e
			})
			s.notify()
		})
		return
	}
	switch task.State {
	case "done":
		// Benchmark preselection resolves PolyStrata/Strata installs; managed engines and updates only dismiss.
		if task.Kind != "engine" && task.Kind != "engine_update" {
			button(tr("downloads.polystrata.go_benchmark")).Disabled(s.busy).OnClick(func() {
				s.startBenchmarkFromPolystrataTask(task)
				s.notify()
			})
		}
	case "failed", "cancelled":
		if task.Kind != "engine_update" {
			cancelled := task.State == "cancelled"
			retryLabel := tr(pick(cancelled, "downloads.polystrata.resume_install", "downloads.polystrata.retry_install"))
			retryDoneKey := pick(cancelled, "downloads.polystrata.toast.resumed", "downloads.polystrata.toast.retried")
			button(retryLabel).Disabled(s.busy || s.downloadRetryActive(task)).OnClick(func() {
				s.workDownload(func() (string, *core.ApiError) {
					_, e := s.service.RetryDownload(task.TaskId)
					return l10n.TR(retryDoneKey), e
				})
				s.notify()
			})
		}
	default:
		return
	}
	dismissLabel := tr("downloads.action.dismiss")
	outlineIconButton(remixicon.X, dismissLabel).Label(dismissLabel + " · " + downloadDisplayName(task)).OnClick(func() {
		s.dismissDownloadTask(task)
		s.notify()
	})
}
