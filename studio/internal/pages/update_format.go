package pages

import (
	"cmp"
	"errors"
	"fmt"
	"inferyard/studio/internal/design"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func updateBadgePresentationFor(locale string, st core.UpdateState) (label string, kind design.StateKind, icon func() *ui.SVG, animated bool) {
	ver := ""
	if st.Release != nil {
		ver = st.Release.Version
	}
	switch st.State {
	case core.UpdateAvailable:
		if ver == "" {
			return l10n.T(locale, "update.badge.available"), design.StateActive, remixicon.ArrowUp, false
		}
		return l10n.Tf(locale, "update.badge.available_version", "version", ver), design.StateActive, remixicon.ArrowUp, false
	case core.UpdateDownloading:
		if st.TotalBytes != nil && *st.TotalBytes > 0 && st.DownloadedBytes >= 0 {
			pct := min(100.0, float64(st.DownloadedBytes)*100/float64(*st.TotalBytes))
			return l10n.Tf(locale, "update.badge.downloading_pct", "pct", fmt.Sprintf("%.0f", pct)), design.StateActive, remixicon.Download, true
		}
		return l10n.T(locale, "update.badge.downloading"), design.StateActive, remixicon.Download, true
	case core.UpdateVerifying:
		return l10n.T(locale, "update.badge.verifying"), design.StateActive, remixicon.RefreshCw, true
	case core.UpdateApplying:
		return l10n.T(locale, "update.badge.applying"), design.StateActive, remixicon.RefreshCw, true
	case core.UpdateError:
		if st.Release != nil {
			return l10n.T(locale, "update.badge.error"), design.StateDanger, remixicon.CircleAlert, false
		}
	}
	return "", design.StateNeutral, remixicon.Info, false
}

func updateSettingsStatusFor(locale string, st core.UpdateState) (string, design.StateKind) {
	switch st.State {
	case core.UpdateChecking:
		if st.ManualCheck {
			return l10n.T(locale, "update.status.checking"), design.StateActive
		}
	case core.UpdateUpToDate:
		return l10n.T(locale, "update.status.up_to_date"), design.StateSuccess
	case core.UpdateAvailable:
		if st.Release != nil {
			return l10n.Tf(locale, "update.status.available_version", "version", st.Release.Version), design.StateActive
		}
		return l10n.T(locale, "update.badge.available"), design.StateActive
	case core.UpdateDownloading:
		return l10n.Tf(locale, "update.status.downloading", "progress", formatUpdateProgress(st)), design.StateActive
	case core.UpdateVerifying:
		return l10n.T(locale, "update.status.verifying"), design.StateActive
	case core.UpdateReadyToApply:
		if st.Release != nil {
			return l10n.Tf(locale, "update.status.ready_version", "version", st.Release.Version), design.StateSuccess
		}
		return l10n.T(locale, "update.status.ready"), design.StateSuccess
	case core.UpdateApplying:
		return l10n.T(locale, "update.status.applying"), design.StateActive
	case core.UpdateError:
		return cmp.Or(st.ErrorMessage, l10n.T(locale, "update.status.check_failed")), design.StateDanger
	}
	return "", design.StateNeutral
}

func isUpdateCheckError(code string) bool {
	switch code {
	case "update_check_failed", "update_network_error", "update_timeout", "update_rate_limited",
		"update_parse_failed", "update_invalid_proxy", "update_invalid_url", "update_version_invalid":
		return true
	}
	return false
}

func formatUpdateProgress(st core.UpdateState) string {
	done := formatBytes(&st.DownloadedBytes)
	if st.TotalBytes != nil && *st.TotalBytes > 0 {
		done += " / " + formatBytes(st.TotalBytes)
	}
	if st.BytesPerSecond != nil && *st.BytesPerSecond > 0 {
		bps := int64(*st.BytesPerSecond)
		done += " · " + formatBytes(&bps) + "/s"
	}
	return done
}

func formatUpdateWorkloadWarningFor(locale string, w core.UpdateActiveWorkloads) string {
	switch {
	case w.ActiveRuns > 0 && w.ActiveDownloads > 0:
		return l10n.Tf(locale, "update.workload.both", "runs", w.ActiveRuns, "downloads", w.ActiveDownloads)
	case w.ActiveRuns > 0:
		return l10n.Tf(locale, "update.workload.runs_only", "runs", w.ActiveRuns)
	case w.ActiveDownloads > 0:
		return l10n.Tf(locale, "update.workload.downloads_only", "downloads", w.ActiveDownloads)
	default:
		return ""
	}
}

func updateReleaseURL(rel *core.UpdateRelease) string {
	if rel != nil {
		if raw := strings.TrimSpace(rel.ReleaseURL); strings.HasPrefix(raw, "https://") {
			return raw
		}
	}
	return ""
}

func updateChangelogURL(st core.UpdateState) string {
	return cmp.Or(updateReleaseURL(st.Release), core.DefaultReleasesURL)
}

func formatReleasePublishedDate(raw string) string {
	if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(raw)); err == nil {
		return parsed.UTC().Format("2006-01-02")
	}
	return ""
}

func updateRestartTooltipFor(locale string, st core.UpdateState) string {
	if st.Release != nil {
		if ver := strings.TrimPrefix(strings.TrimSpace(st.Release.Version), "v"); ver != "" {
			return l10n.Tf(locale, "update.tooltip.restart_to_update_version", "version", ver)
		}
	}
	return l10n.T(locale, "update.tooltip.restart_to_update")
}

func (s *viewState) activateReadyUpdateRestart() {
	if s.updateRPCBusy {
		return
	}
	if s.service != nil {
		s.updateState.Workloads = s.service.ActiveUpdateWorkloads()
	}
	if s.effectiveUpdateWorkloads().Any() {
		s.updateDialogOpen = true
		return
	}
	s.triggerUpdateApply(false)
}

var openUpdatePathFunc = core.OpenPathInOS

func (s *viewState) applyUpdateState(next core.UpdateState) {
	if next.State != "" && (s.updateState.State == "" || next.Seq >= s.updateState.Seq) {
		s.updateState = next
	}
}

func (s *viewState) triggerUpdateCheck() {
	if s.updateRPCBusy {
		return
	}
	checkFn := s.updateCheckFn
	if checkFn == nil && s.service != nil {
		checkFn = s.service.CheckForUpdate
	}
	if checkFn == nil {
		return
	}
	ctx := s.nodeContext()
	s.updateRPCBusy = true
	go func() {
		st, _ := checkFn(ctx)
		s.runOnUI(func() {
			s.updateRPCBusy = false
			s.applyUpdateState(st)
		})
	}()
}

func (s *viewState) triggerUpdateStart() {
	startFn := s.updateStartFn
	if startFn == nil && s.service != nil {
		startFn = s.service.StartOneClickUpdate
	}
	if startFn != nil {
		startFn()
	}
}

func (s *viewState) triggerUpdateCancel() {
	cancelFn := s.updateCancelFn
	if cancelFn == nil && s.service != nil {
		cancelFn = s.service.CancelUpdate
	}
	if cancelFn != nil {
		s.applyUpdateState(cancelFn())
	}
}

func (s *viewState) triggerUpdateApply(confirmStop bool) {
	if s.updateRPCBusy {
		return
	}
	applyFn := s.updateApplyFn
	if applyFn == nil && s.service != nil {
		applyFn = s.service.ApplyUpdate
	}
	if applyFn == nil {
		return
	}
	ctx := s.nodeContext()
	s.updateRPCBusy = true
	go func() {
		st, err := applyFn(ctx, confirmStop)
		s.runOnUI(func() {
			s.updateRPCBusy = false
			s.applyUpdateState(st)
			if errors.Is(err, core.ErrUpdateWorkloadActive) || st.State == core.UpdateError {
				s.updateDialogOpen = true
			}
		})
	}()
}

func (s *viewState) triggerUpdateRetry() {
	if s.updateRPCBusy {
		return
	}
	st := s.currentUpdateState()
	if st.Release != nil && st.Release.AssetURL != "" && st.Release.ChecksumsURL != "" && !isUpdateCheckError(st.ErrorCode) {
		s.triggerUpdateStart()
		return
	}
	s.triggerUpdateCheck()
}

func (s *viewState) openUpdateURL(rawURL string) {
	c := ui.Current()
	rawURL = strings.TrimSpace(rawURL)
	if !strings.HasPrefix(rawURL, "https://") {
		return
	}
	c.OpenURLThen(rawURL, func(err error) {
		if err != nil {
			s.enqueueErrorToast(l10n.TR("update.toast.release_open_failed"))
		}
	})
}

func (s *viewState) openUpdatePath(path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	if err := openUpdatePathFunc(path); err != nil {
		s.enqueueErrorToast(l10n.TR("update.toast.package_open_failed"))
	}
}
