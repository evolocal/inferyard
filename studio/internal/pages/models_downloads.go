package pages

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) downloadDisplayPriority(task core.DownloadTask, index int) int {
	if task.State == "downloading" {
		return 0
	}
	if task.State == "failed" && !s.downloadResolved(task, index) {
		return 1
	}
	return 2
}

func isEngineDownloadKind(kind string) bool {
	return core.IsEngineDownloadKind(kind)
}

func (s *viewState) orderedDownloads() []core.DownloadTask {
	type rankedTask struct {
		task     core.DownloadTask
		priority int
	}
	ranked := make([]rankedTask, 0, len(s.downloads))
	for i, task := range s.downloads {
		if !s.isDownloadDismissed(task) {
			ranked = append(ranked, rankedTask{task: task, priority: s.downloadDisplayPriority(task, i)})
		}
	}
	slices.SortStableFunc(ranked, func(a, b rankedTask) int {
		if d := cmp.Compare(a.priority, b.priority); d != 0 {
			return d
		}
		ae, be := isEngineDownloadKind(a.task.Kind), isEngineDownloadKind(b.task.Kind)
		if ae != be {
			return pick(ae, -1, 1)
		}
		return 0
	})
	tasks := make([]core.DownloadTask, len(ranked))
	for i, item := range ranked {
		tasks[i] = item.task
	}
	return tasks
}

func (s *viewState) downloadsView(c *ui.Context, scope downloadsScope) {
	tasks := slices.DeleteFunc(s.orderedDownloads(), func(task core.DownloadTask) bool { return !scope.includes(task.Kind) })
	if len(tasks) == 0 {
		ui.Text(c, tr(c, "downloads.tasks.empty"))
		return
	}
	list := ui.Column(c.Key("downloads-task-list")).FillWidth()
	items := beginStaggerList(c, list, 0)
	list.Children(func() {
		for idx, item := range tasks {
			itemKey := cmp.Or(item.TaskId, fmt.Sprintf("idx-%d-%s", idx, item.OutName))
			items.item("dl-task-"+itemKey, func() {
				if idx > 0 {
					cardDivider(c)
				}
				s.downloadTaskCard(c, item)
			})
		}
		items.end()
	})
}

func downloadDisplayName(task core.DownloadTask) string {
	return cmp.Or(task.DisplayName, task.OutName)
}

func formatDownloadBytes(v int64) string {
	switch {
	case v >= 1073741824:
		return fmt.Sprintf("%.2f GiB", float64(v)/1073741824)
	case v >= 1048576:
		return fmt.Sprintf("%.2f MiB", float64(v)/1048576)
	case v >= 1024:
		return fmt.Sprintf("%.1f KiB", float64(v)/1024)
	default:
		return fmt.Sprintf("%d B", v)
	}
}

func formatDownloadETA(seconds float64) string {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 1 {
		return l10n.TR("downloads.eta.almost_done")
	}
	total := int64(math.Round(seconds))
	if total < 60 {
		return fmt.Sprintf("%02ds", total)
	}
	if total < 3600 {
		return fmt.Sprintf("%dm %02ds", total/60, total%60)
	}
	return fmt.Sprintf("%dh %02dm", total/3600, (total%3600)/60)
}

func downloadStateKind(state string) stateKind {
	switch state {
	case "done":
		return stateSuccess
	case "failed":
		return stateDanger
	case "downloading":
		return stateActive
	default:
		return stateNeutral
	}
}

func downloadStateColor(c *ui.Context, state string) ui.Color {
	return stateColor(c, downloadStateKind(state))
}

func renderDownloadIconAndDot(c *ui.Context, dotKey, kind, iconHint, stage, state string, spinning bool, progress float64) {
	t := tokens(c)
	if kind == "engine" || kind == "engine_update" {
		engineIconBox(c, iconHint, 22, t.Radius.XS)
	} else {
		modelIconBox(c, iconHint, 22, t.Radius.XS)
	}
	ui.Box(c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
		if spinning {
			downloadStageDot(c, dotKey, stage, progress, 14)
		} else {
			ui.Box(c).Size(6, 6).Radius(t.Radius.Full).Background(stateScale(c, downloadStateKind(state)).Solid)
		}
	})
}

func measuredMDButtonWidth(c *ui.Context, label string) float32 {
	m := tactileButtonMetricsFor(c, sizeMD)
	w := cachedMeasureTextWidth(c, label, m.LabelSize, 600, false)
	return float32(math.Ceil(float64(w))) + tactileButtonHorizontalChrome(components.ButtonOutline, m) + 2
}

func downloadActionSlotWidth(c *ui.Context, isEngineUpdate bool) float32 {
	t := tokens(c)
	cancelW := measuredMDButtonWidth(c, tr(c, "common.action.cancel_download"))
	dismissW := squareIconButtonSize(c)
	if isEngineUpdate {
		return max(cancelW, dismissW)
	}
	retryW := max(
		measuredMDButtonWidth(c, tr(c, "downloads.action.resume")),
		measuredMDButtonWidth(c, tr(c, "downloads.action.recreate")),
	)
	return max(cancelW, retryW+t.Space.Rel.Tight+dismissW)
}

func (s *viewState) downloadTaskCard(c *ui.Context, task core.DownloadTask) {
	if isGuidedInstallTask(task) {
		s.polystrataDownloadTaskCard(c, task)
		return
	}
	t := tokens(c)
	kind := tr(c, pick(task.Kind == "engine", "common.engine", pick(task.Kind == "engine_update", "downloads.kind.engine_update", "common.model")))
	indeterminate := (task.Kind == "engine" && task.TotalBytes == nil && task.DownloadedBytes == 0 && task.BytesPerSecond == nil && task.Stage == "") || task.Kind == "engine_update"
	meta := downloadTaskMetaLine(c, task, indeterminate)
	loc := contextLocale(c)
	stateMinW := dotBadgeMinWidth(c, c.Theme().Rem(.86), 2*t.Space.Rel.Tight+2,
		stateLabelFor(loc, "downloading"), stateLabelFor(loc, "done"), stateLabelFor(loc, "failed"), stateLabelFor(loc, "cancelled"), stateLabelFor(loc, "queued"))
	actionSlotW := downloadActionSlotWidth(c, task.Kind == "engine_update")
	fromHF, hfOnly, _ := modelDownloadSourceState(task)
	directHFMirror := task.Kind == "model" && fromHF && effectiveHFMirrorMode(s.settings) != hfMirrorOff
	ui.Column(c.Key(task.TaskId)).FillWidth().Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, 0).Children(func() {
		hWrapCenter(c, t.Space.Rel.Tight, func() {
			dlName := downloadDisplayName(task)
			iconHint := pick(task.Kind != "engine" && task.Kind != "engine_update", dlName+" "+task.OutName, dlName)
			dlProgress := -1.0
			if !indeterminate && task.TotalBytes != nil {
				dlProgress = progressValue(task.DownloadedBytes, task.TotalBytes)
			}
			renderDownloadIconAndDot(c, "dl-dots-"+task.TaskId, task.Kind, iconHint, task.Stage, task.State, task.State == "downloading", dlProgress)
			truncTextMiddle(c, dlName, t.Type.Caption, 700, t.Color.FgPrimary, false).MaxWidthPercent(100)
			smBadge(c, kind, stateNeutral, badgeOutline)
			if hfOnly {
				renderHuggingFaceOnlyBadge(c)
			}
			smBadge(c, stateLabel(task.State), downloadStateKind(task.State), badgeSoft).MinWidth(stateMinW)
			ui.Box(c).Grow(1)
			ui.Row(c).Shrink(0).MinWidth(actionSlotW).MaxWidthPercent(100).MinHeight(t.Control.MD).Justify(ui.End).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				s.downloadActions(c, task)
			})
		}).FillWidth().MinWidth(0)
		hRow(c, 0, func() {
			if meta != "" {
				metaEl := ui.Text(c, meta).FontSize(t.Type.ShellLabel).FontFeatures("tnum").TextColor(t.Color.FgSecondary).MinWidth(0).SingleLine()
				studioTooltipIfTruncated(c, metaEl, meta, meta, t.Type.ShellLabel, false)
			}
		}).MinWidth(0).MinHeight(shellLabelLineHeight(c))
		collapseReveal(c, "dl-progress-"+task.TaskId, task.State == "downloading" && task.TotalBytes != nil, 0, func() {
			progressBar(c, progressValue(task.DownloadedBytes, task.TotalBytes), tr(c, "downloads.progress.download_label")).Height(4)
		})
		collapseReveal(c, "dl-error-"+task.TaskId, task.Error != nil, 0, func() { s.downloadErrorViewWithDirectMirror(c, task.Error, true, directHFMirror) })
		s.modelDownloadSourceGuidance(c, task)
	})
}

func downloadTaskSamePinnedSource(a, b core.DownloadTask) bool {
	return a.Kind == b.Kind && a.SourceUrl != "" && a.SourceUrl == b.SourceUrl
}

func (s *viewState) downloadTaskInCurrentWorkspace(task core.DownloadTask) bool {
	if task.Kind == "polystrata" || task.Kind == "polystrata_model" {
		return true
	}
	root := emptyText(s.settings.Effective.ModelsRoot)
	if task.Kind == "engine" {
		if s.service != nil && s.service.BoundPaths() != nil {
			root = s.service.BoundPaths().Engines
		} else if ws := emptyText(s.settings.Effective.WorkspaceRoot); ws != "" {
			root = filepath.Join(ws, "engines")
		} else {
			root = ""
		}
	}
	if root == "" || task.OutDir == "" {
		return true
	}
	if !filepath.IsAbs(task.OutDir) {
		return false
	}
	_, err := core.Resolve(root, task.OutDir)
	return err == nil
}

func (s *viewState) downloadRetryActive(task core.DownloadTask) bool {
	isPoly := task.Kind == "polystrata" || task.Kind == "polystrata_model"
	for _, other := range s.downloads {
		if other.TaskId == task.TaskId || other.State != "downloading" {
			continue
		}
		if (isPoly && (other.Kind == "polystrata" || other.Kind == "polystrata_model")) ||
			(downloadTaskSamePinnedSource(task, other) && s.downloadTaskInCurrentWorkspace(other)) {
			return true
		}
	}
	return false
}

func (s *viewState) downloadActions(c *ui.Context, task core.DownloadTask) {
	pendingHere := s.pendingDestructive.kind == string(destructiveCancelDownload) && s.pendingDestructive.id == task.TaskId
	if task.State == "downloading" || pendingHere {
		if s.destructiveAction(c, destructiveOption{
			kind: destructiveCancelDownload, id: task.TaskId, label: tr(c, "common.action.cancel_download"),
			confirmLabel: tr(c, "downloads.action.cancel_confirm"), prompt: tr(c, "downloads.action.cancel_prompt"), disabled: s.busy,
		}) {
			s.workDownload(func() (string, *core.ApiError) {
				_, e := s.service.CancelDownload(task.TaskId)
				return l10n.TR("downloads.toast.cancel_requested"), e
			})
		}
	}
	if task.State != "failed" && task.State != "cancelled" {
		return
	}
	if task.Kind != "engine_update" {
		cancelled := task.State == "cancelled"
		btnKey := pick(cancelled, "downloads.action.resume", "downloads.action.recreate")
		toastKey := pick(cancelled, "downloads.toast.resumed", "downloads.toast.recreated")
		button(c, tr(c, btnKey)).Disabled(s.busy || s.downloadRetryActive(task)).OnClick(func() {
			s.workDownload(func() (string, *core.ApiError) {
				_, e := s.service.RetryDownload(task.TaskId)
				return l10n.TR(toastKey), e
			})
		})
	}
	dismissLabel := tr(c, "downloads.action.dismiss")
	outlineIconButton(c, remixicon.X, dismissLabel).Label(dismissLabel + " · " + downloadDisplayName(task)).OnClick(func() {
		s.dismissDownloadTask(task)
	})
}

func readLogTail(path string, maxBytes int64) string {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	offset := max(int64(0), info.Size()-maxBytes)
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return ""
	}
	buf, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil || len(buf) == 0 {
		return ""
	}
	if offset > 0 {
		for len(buf) > 0 && !utf8.Valid(buf[:1]) && !utf8.RuneStart(buf[0]) {
			buf = buf[1:]
		}
	}
	return strings.TrimSpace(string(buf))
}

func downloadDismissSignature(task core.DownloadTask) string {
	if task.Error == nil {
		return task.State + "\x00"
	}
	return task.State + "\x00" + task.Error.Code + "\x00" + task.Error.Message
}

func (s *viewState) isDownloadDismissed(task core.DownloadTask) bool {
	return task.TaskId != "" && terminal(task.State) && len(s.dismissedDownloadIDs) > 0 && s.dismissedDownloadIDs[task.TaskId] == downloadDismissSignature(task)
}

func (s *viewState) dismissDownloadTask(task core.DownloadTask) {
	if task.TaskId != "" && terminal(task.State) {
		setMap(&s.dismissedDownloadIDs, task.TaskId, downloadDismissSignature(task))
	}
}

func renderDownloadLogSnippet(c *ui.Context, caption, body string) {
	diagnosticLogBlock(c, "dl-log-"+caption, caption, body, false)
}

func (s *viewState) downloadErrorView(c *ui.Context, e *core.ApiError, showFailureStage bool) {
	s.downloadErrorViewWithDirectMirror(c, e, showFailureStage, false)
}

func (s *viewState) downloadErrorViewWithDirectMirror(c *ui.Context, e *core.ApiError, showFailureStage, directMirror bool) {
	if e == nil {
		return
	}
	t := tokens(c)
	blockers := extractPreflightBlockers(e.Details)
	failureStage := strings.TrimSpace(stringDetail(e.Details, "failure_stage"))
	blockerCodes, blockerLines := buildPreflightBlockerIndex(blockers)
	message, matchedKnown := resolveDownloadErrorHeadline(e, blockers, blockerCodes, failureStage, directMirror)
	dangerLines := collectDownloadErrorLines(e, message, blockerCodes, blockerLines, directMirror)
	shownLines := make(map[string]bool, len(dangerLines))
	for _, line := range dangerLines {
		prettyText(c, line).TextColor(stateColor(c, stateDanger))
		shownLines[line] = true
	}
	if showFailureStage && failureStage != "" {
		prettyText(c, trf(c, "downloads.error.failure_stage", "stage", downloadFailureStageLabel(failureStage))).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
	}
	s.renderDownloadPreflightBlockers(c, blockers, shownLines)
	renderDownloadErrorSnippets(c, e, matchedKnown, shownLines)
}

func downloadStageDot(c *ui.Context, key, stage string, progress float64, size float32) {
	t := tokens(c)
	if stage == "verifying" || stage == "verifying_installation" {
		dotProgressMorph(c, key, dots.PatternScan, 0, size, t.Color.Active.Solid, "")
		return
	}
	dotProgressRing(c, key, progress, size, t.Color.Active.Solid, "")
}

func downloadStageLabel(stage string) string {
	if stage == "downloading" {
		return l10n.TR("common.state.downloading")
	}
	msg, _ := l10nLookupPrefix("", "downloads.stage.", stage)
	return msg
}

func engineTaskStatus(task core.DownloadTask) string {
	prefix := pick(task.Kind == "engine_update", "downloads.engine_update.", "downloads.engine_archive.")
	switch task.State {
	case "downloading", "done", "failed", "cancelled":
		return l10n.TR(prefix + task.State)
	}
	return l10n.TR(prefix + "unknown")
}

func downloadTaskKnownTotalMetaLine(c *ui.Context, task core.DownloadTask, total int64) string {
	pct := max(0.0, progressValue(task.DownloadedBytes, task.TotalBytes)*100)
	parts := []string{fmt.Sprintf("%s / %s (%.1f%%)", formatDownloadBytes(task.DownloadedBytes), formatDownloadBytes(total), pct)}
	if task.BytesPerSecond != nil && *task.BytesPerSecond > 0 {
		parts = append(parts, formatRate(*task.BytesPerSecond))
		if task.State == "downloading" && task.DownloadedBytes < total && (task.Stage == "" || task.Stage == "downloading") {
			parts = append(parts, trf(c, "downloads.eta.remaining", "eta", formatDownloadETA(float64(total-task.DownloadedBytes)/(*task.BytesPerSecond))))
		}
	} else if st := downloadStageLabel(task.Stage); task.State == "downloading" && st != "" && task.Stage != "downloading" {
		parts = append(parts, st)
	}
	return strings.Join(parts, "  ")
}

func downloadTaskMetaLine(c *ui.Context, task core.DownloadTask, indeterminate bool) string {
	if indeterminate {
		return engineTaskStatus(task)
	}
	if task.TotalBytes != nil {
		return downloadTaskKnownTotalMetaLine(c, task, *task.TotalBytes)
	}
	parts := []string{formatDownloadBytes(task.DownloadedBytes)}
	if task.BytesPerSecond != nil && *task.BytesPerSecond > 0 {
		parts = append(parts, formatRate(*task.BytesPerSecond))
	}
	return strings.Join(appendNonEmpty(parts, downloadStageLabel(task.Stage)), "  ")
}
