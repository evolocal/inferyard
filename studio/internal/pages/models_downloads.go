package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func (s *viewState) downloadsView(scope downloadsScope) {
	tasks := slices.DeleteFunc(s.orderedDownloads(), func(task core.DownloadTask) bool { return !scope.includes(task.Kind) })
	if len(tasks) == 0 {
		ui.Text(tr("downloads.tasks.empty"))
		return
	}
	list := ui.Column().Key("downloads-task-list").Style(style.Width(style.Fill))
	items := design.BeginStaggerListKeyed("downloads-task-list", 0)
	list.Children(func() {
		for idx, item := range tasks {
			itemKey := cmp.Or(item.TaskId, fmt.Sprintf("idx-%d-%s", idx, item.OutName))
			items.Item("dl-task-"+itemKey, func() {
				if idx > 0 {
					cardDivider()
				}
				s.downloadTaskCard(item)
			})
		}
		items.End()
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

func downloadStateKind(state string) design.StateKind {
	switch state {
	case "done":
		return design.StateSuccess
	case "cancelling":
		return design.StateWarning
	case "failed":
		return design.StateDanger
	case "downloading":
		return design.StateActive
	default:
		return design.StateNeutral
	}
}

func downloadStateColor(state string) style.Color {
	return design.TokensOf().State.ForKind(downloadStateKind(state))
}

func renderDownloadIconAndDot(dotKey, kind, iconHint, stage, state string, spinning bool, progress float64) {
	t := design.TokensOf()
	if kind == "engine" || kind == "engine_update" {
		engineIconBox(iconHint, 22, t.Radius.XS)
	} else {
		modelIconBox(iconHint, 22, t.Radius.XS)
	}
	ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
		if spinning {
			downloadStageDot(dotKey, stage, progress, 14)
		} else {
			ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.Background(design.StateScale(downloadStateKind(state)).Solid))
		}
	})
}

func measuredMDButtonWidth(label string) float32 {
	m := design.TactileButtonMetricsFor(design.SizeMD)
	w := cachedMeasureTextWidth(label, m.LabelSize, 600, false)
	return float32(math.Ceil(float64(w))) + tactileButtonHorizontalChrome(design.ButtonOutline, m) + 2
}

func downloadActionSlotWidth(taskKind string) float32 {
	t := design.TokensOf()
	cancelW := measuredMDButtonWidth(tr("common.action.cancel_download"))
	dismissW := squareIconButtonSize()
	if taskKind == "engine_update" {
		return max(cancelW, dismissW)
	}
	retryW := max(
		measuredMDButtonWidth(tr("downloads.action.resume")),
		measuredMDButtonWidth(tr("downloads.action.recreate")),
	)
	w := max(cancelW, retryW+t.Space.Rel.Tight+dismissW)
	if doneW := downloadCompletionSlotWidth(taskKind); doneW > 0 {
		w = max(w, doneW+t.Space.Rel.Tight+dismissW)
	}
	return w
}

func (s *viewState) downloadTaskCard(task core.DownloadTask) {
	c := ui.Current()
	if isGuidedInstallTask(task) {
		s.polystrataDownloadTaskCard(task)
		return
	}
	t := design.TokensOf()
	kind := tr(pick(task.Kind == "engine", "common.engine", pick(task.Kind == "engine_update", "downloads.kind.engine_update", "common.model")))
	indeterminate := (task.Kind == "engine" && task.TotalBytes == nil && task.DownloadedBytes == 0 && task.BytesPerSecond == nil && task.Stage == "") || task.Kind == "engine_update"
	meta := downloadTaskMetaLine(task, indeterminate)
	cancelStore := cancellingDownloadsStore()
	if terminal(task.State) {
		cancelStore.set(task.TaskId, false)
	}
	cancelling := !terminal(task.State) && cancelStore.has(task.TaskId)
	badgeState := task.State
	if cancelling {
		badgeState = "cancelling"
	}
	loc := design.ContextLocale()
	stateMinW := dotBadgeMinWidth(c.Theme().Rem(.86), 2*t.Space.Rel.Tight+2,
		stateLabelFor(loc, "downloading"), stateLabelFor(loc, "cancelling"), stateLabelFor(loc, "done"), stateLabelFor(loc, "failed"), stateLabelFor(loc, "cancelled"), stateLabelFor(loc, "queued"))
	actionSlotW := downloadActionSlotWidth(task.Kind)
	fromHF, hfOnly, _ := modelDownloadSourceState(task)
	directHFMirror := task.Kind == "model" && fromHF && effectiveHFMirrorMode(s.settings) != hfMirrorOff
	ui.Column().Key(task.TaskId).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			dlName := downloadDisplayName(task)
			iconHint := pick(task.Kind != "engine" && task.Kind != "engine_update", dlName+" "+task.OutName, dlName)
			dlProgress := -1.0
			if !indeterminate && task.TotalBytes != nil {
				dlProgress = progressValue(task.DownloadedBytes, task.TotalBytes)
			}
			renderDownloadIconAndDot("dl-dots-"+task.TaskId, task.Kind, iconHint, task.Stage, task.State, task.State == "downloading", dlProgress)
			truncTextMiddle(dlName, t.Type.Caption, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			smBadge(kind, design.StateNeutral, badgeOutline)
			if hfOnly {
				renderHuggingFaceOnlyBadge()
			}
			smBadge(stateLabel(badgeState), downloadStateKind(badgeState), badgeSoft).Style(style.MinWidth(stateMinW))
			ui.Box().Style(style.Grow(1))
			ui.Row().Style(style.NoShrink(true), style.MinWidth(actionSlotW), style.MaxWidth(style.Percent(100)), style.MinHeight(t.Control.MD), style.Justify(style.End), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				s.downloadActions(task, cancelling, cancelStore)
			})
		}).Style(style.Width(style.Fill), style.MinWidth(0))
		hRow(0, func() {
			if meta != "" {
				metaEl := ui.Text(meta).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true))
				design.TooltipIfTruncated(metaEl, meta, meta, t.Type.ShellLabel, false)
			}
		}).Style(style.MinWidth(0), style.MinHeight(shellLabelLineHeight()))
		collapseReveal("dl-progress-"+task.TaskId, task.State == "downloading" && task.TotalBytes != nil, 0, func() {
			progressBar(progressValue(task.DownloadedBytes, task.TotalBytes), tr("downloads.progress.download_label")).Style(style.Height(4))
		})
		collapseReveal("dl-error-"+task.TaskId, task.Error != nil, 0, func() {
			err, pendingKey := s.downloadErrorForTask(task)
			s.downloadErrorViewWithOptions(err, true, directHFMirror, pendingKey)
		})
		s.modelDownloadSourceGuidance(task)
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
	if task.Kind == "engine" || task.Kind == core.ManagedStrataInstallMode {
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
	isPoly := task.Kind == "polystrata" || task.Kind == "polystrata_model" || task.Kind == core.ManagedStrataInstallMode
	for _, other := range s.downloads {
		if other.TaskId == task.TaskId || other.State != "downloading" {
			continue
		}
		otherPoly := other.Kind == "polystrata" || other.Kind == "polystrata_model" || other.Kind == core.ManagedStrataInstallMode
		if (isPoly && otherPoly) ||
			(downloadTaskSamePinnedSource(task, other) && s.downloadTaskInCurrentWorkspace(other)) {
			return true
		}
	}
	return false
}

func (s *viewState) downloadActions(task core.DownloadTask, cancelling bool, cancelStore *cancellingDownloadsState) {
	pendingHere := s.pendingDestructive.kind == string(destructiveCancelDownload) && s.pendingDestructive.id == task.TaskId
	if task.State == "downloading" || pendingHere {
		s.destructiveDialog(destructiveOption{
			kind: destructiveCancelDownload, id: task.TaskId, label: tr("common.action.cancel_download"),
			confirmLabel: tr("downloads.action.cancel_confirm"), prompt: tr("downloads.action.cancel_prompt"), disabled: s.busy || cancelling,
		}, func() {
			cancelStore.set(task.TaskId, true)
			s.workDownload(func() (string, *core.ApiError) {
				_, e := s.service.CancelDownload(task.TaskId)
				if e != nil {
					cancelStore.set(task.TaskId, false)
				}
				return l10n.TR("downloads.toast.cancel_requested"), e
			})
			s.notify()
		})
		return
	}
	switch task.State {
	case "done":
		s.renderDownloadCompletionAction(task)
	case "failed", "cancelled":
		if task.Kind != "engine_update" {
			cancelled := task.State == "cancelled"
			btnKey := pick(cancelled, "downloads.action.resume", "downloads.action.recreate")
			toastKey := pick(cancelled, "downloads.toast.resumed", "downloads.toast.recreated")
			button(tr(btnKey)).Disabled(s.busy || s.downloadRetryActive(task)).OnClick(func() {
				s.workDownload(func() (string, *core.ApiError) {
					_, e := s.service.RetryDownload(task.TaskId)
					return l10n.TR(toastKey), e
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

func renderDownloadLogSnippet(caption, body string) {
	diagnosticLogBlock("dl-log-"+caption, caption, body, false)
}

func enrichDownloadFeedbackError(e *core.ApiError, logSnippet string) *core.ApiError {
	if e == nil {
		return nil
	}
	trimmed := strings.TrimSpace(logSnippet)
	if trimmed == "" || strings.TrimSpace(stringDetail(e.Details, "log_tail")) != "" || strings.TrimSpace(stringDetail(e.Details, "output_tail")) != "" {
		return e
	}
	cp := *e
	cp.Details = maps.Clone(e.Details)
	if cp.Details == nil {
		cp.Details = map[string]any{}
	}
	cp.Details["log_tail"] = trimmed
	return &cp
}

func (s *viewState) downloadErrorForTask(task core.DownloadTask) (*core.ApiError, string) {
	if task.Error == nil {
		return nil, ""
	}
	logPath := strings.TrimSpace(emptyText(task.LogPath))
	if logPath == "" {
		return task.Error, ""
	}
	enriched := enrichDownloadFeedbackError(task.Error, s.readDownloadLogSnippet(task.TaskId, logPath))
	pendingKey := ""
	if strings.TrimSpace(stringDetail(enriched.Details, "log_tail")) == "" && strings.TrimSpace(stringDetail(enriched.Details, "output_tail")) == "" {
		pendingKey = downloadLogTailKey(task.TaskId, logPath)
	}
	return enriched, pendingKey
}

func (s *viewState) downloadErrorView(e *core.ApiError, showFailureStage bool) {
	s.downloadErrorViewWithOptions(e, showFailureStage, false, "")
}

func (s *viewState) downloadErrorViewWithDirectMirror(e *core.ApiError, showFailureStage, directMirror bool) {
	s.downloadErrorViewWithOptions(e, showFailureStage, directMirror, "")
}

func (s *viewState) downloadErrorViewWithOptions(e *core.ApiError, showFailureStage, directMirror bool, pendingLogKey string) {
	if e == nil {
		return
	}
	t := design.TokensOf()
	blockers := extractPreflightBlockers(e.Details)
	failureStage := strings.TrimSpace(stringDetail(e.Details, "failure_stage"))
	blockerCodes, blockerLines := buildPreflightBlockerIndex(blockers)
	message, matchedKnown := resolveDownloadErrorHeadline(e, blockers, blockerCodes, failureStage, directMirror)
	dangerLines := collectDownloadErrorLines(e, message, blockerCodes, blockerLines, directMirror)
	shownLines := make(map[string]bool, len(dangerLines))
	for _, line := range dangerLines {
		prettyText(line).Style(style.TextColor(design.TokensOf().State.ForKind(design.StateDanger)))
		shownLines[line] = true
	}
	if showFailureStage && failureStage != "" {
		prettyText(trf("downloads.error.failure_stage", "stage", downloadFailureStageLabel(failureStage))).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
	}
	s.renderDownloadPreflightBlockers(blockers, shownLines)
	renderDownloadErrorSnippets(e, matchedKnown, shownLines)
	hWrapCenter(t.Space.Rel.Tight, func() {
		renderErrorFeedbackActionsWithLogKey(s, "", e, message, pendingLogKey)
	})
}

func downloadStageDot(key, stage string, progress float64, size float32) {
	t := design.TokensOf()
	if stage == "verifying" || stage == "verifying_installation" {
		design.DotProgressMorph(key, dots.PatternScan, 0, size, t.Color.Active.Solid, "")
		return
	}
	design.DotProgressRing(key, progress, size, t.Color.Active.Solid, "")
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

func downloadTaskKnownTotalMetaLine(task core.DownloadTask, total int64) string {
	pct := max(0.0, progressValue(task.DownloadedBytes, task.TotalBytes)*100)
	parts := []string{fmt.Sprintf("%s / %s (%.1f%%)", formatDownloadBytes(task.DownloadedBytes), formatDownloadBytes(total), pct)}
	if task.BytesPerSecond != nil && *task.BytesPerSecond > 0 {
		parts = append(parts, formatRate(*task.BytesPerSecond))
		if task.State == "downloading" && task.DownloadedBytes < total && (task.Stage == "" || task.Stage == "downloading") {
			parts = append(parts, trf("downloads.eta.remaining", "eta", formatDownloadETA(float64(total-task.DownloadedBytes)/(*task.BytesPerSecond))))
		}
	} else if st := downloadStageLabel(task.Stage); task.State == "downloading" && st != "" && task.Stage != "downloading" {
		parts = append(parts, st)
	}
	return strings.Join(parts, "  ")
}

func downloadTaskMetaLine(task core.DownloadTask, indeterminate bool) string {
	if indeterminate {
		return engineTaskStatus(task)
	}
	if task.TotalBytes != nil {
		return downloadTaskKnownTotalMetaLine(task, *task.TotalBytes)
	}
	parts := []string{formatDownloadBytes(task.DownloadedBytes)}
	if task.BytesPerSecond != nil && *task.BytesPerSecond > 0 {
		parts = append(parts, formatRate(*task.BytesPerSecond))
	}
	return strings.Join(appendNonEmpty(parts, downloadStageLabel(task.Stage)), "  ")
}
