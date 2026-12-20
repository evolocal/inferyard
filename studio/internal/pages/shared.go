package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"path"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func stateBanner(kind design.StateKind, icon func() *ui.SVG, fn func(foreground style.Color)) {
	stateBannerKeyed("", kind, icon, fn)
}

func stateBannerKeyed(key string, kind design.StateKind, icon func() *ui.SVG, fn func(foreground style.Color)) {
	t := design.TokensOf()
	scale := design.StateScale(kind)
	trans := sizeHeightTransition()
	col := ui.Column()
	if key != "" {
		col = col.Key(key)
		trans = collapseTransition()
	}
	applyNeutralNoticeStrip(col.Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), trans), scale, false).Children(func() {
		ui.Row().Style(style.Align(style.Start), style.Gap(t.Space.Rel.Group)).Children(func() {
			ui.Box().Style(style.NoShrink(true)).Children(func() {
				design.Icon(icon).Style(style.Width(15), style.Height(15), style.TextColor(semanticAccentColor(scale)))
			})
			vGrow(t.Space.Rel.Atomic, func() { fn(t.Color.FgPrimary) })
		})
	})
}

func errorView(e *core.ApiError) { errorRecoveryBanner(e, nil) }

var conflictReasonAliases = map[string]string{
	"run_active":             "common.conflict.run_or_engine_active",
	"engine_active":          "common.conflict.run_or_engine_active",
	"workspace_busy":         "err.workspace_busy",
	"sweep_active":           "sweep.conflict.active",
	"sweep_services_running": "sweep.conflict.services_running",
	"sweep_not_interrupted":  "sweep.conflict.not_interrupted",
}

func conflictReasonLabel(reason string) string { return conflictReasonLabelFor("", reason) }

func conflictReasonLabelFor(locale, reason string) string {
	if key, ok := conflictReasonAliases[reason]; ok {
		return l10n.T(locale, key)
	}
	if msg, ok := l10nLookupPrefix(locale, "common.conflict.", reason); ok {
		return msg
	}
	return ""
}

func warningBanner(message string) {
	if message == "" {
		return
	}
	stateBannerKeyed("", design.StateWarning, remixicon.TriangleAlert, func(foreground style.Color) {
		prettyText(message).Role(ui.RoleStatus).Style(style.TextColor(foreground))
	})
}

func taskLabel(t core.RunTask) string { return taskLabelFor("", t) }

func taskLabelFor(locale string, t core.RunTask) string {
	if !terminal(t.State) && t.PreparationStage != "" {
		if msg, ok := l10nLookupPrefix(locale, "common.task.prep.", t.PreparationStage); ok {
			return msg
		}
	}
	if t.Exit != nil {
		switch t.Exit.ExitCode {
		case inferyard.ExitComplete:
			return l10n.T(locale, "common.task.exit.complete")
		case inferyard.ExitBlocked:
			return l10n.T(locale, "common.task.exit.blocked")
		case inferyard.ExitIncomplete:
			return l10n.T(locale, "common.task.exit.incomplete")
		case inferyard.ExitToolError:
			return l10n.T(locale, "common.task.exit.tool_error")
		case inferyard.ExitCancelled:
			return l10n.T(locale, "common.state.cancelled")
		}
	}
	if t.State == "starting" && t.Queued {
		return l10n.T(locale, "common.task.queued")
	}
	return stateLabelFor(locale, t.State)
}

func stateLabel(v string) string { return stateLabelFor("", v) }

func stateLabelFor(locale, v string) string {
	if v == "" {
		return l10n.T(locale, "common.missing")
	}
	if msg, ok := l10nLookupPrefix(locale, "common.state.", v); ok {
		return msg
	}
	return v
}

func (s *viewState) historyRuns() []core.RunSummary {
	return s.cachedHistoryRuns()
}

func formatRate(v float64) string {
	switch {
	case v >= 1048576:
		return fmt.Sprintf("%.2f MiB/s", v/1048576)
	case v >= 1024:
		return fmt.Sprintf("%.1f KiB/s", v/1024)
	default:
		return fmt.Sprintf("%d B/s", int64(v))
	}
}

func groupedInt(v int64) string {
	s := fmt.Sprintf("%d", v)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	for i := range len(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func displayName(value string) string {
	if value == "" {
		return ""
	}
	return path.Base(strings.ReplaceAll(value, "\\", "/"))
}

func displayValue(value string) string {
	if filepath.IsAbs(value) || strings.HasPrefix(value, "\\\\") ||
		len(value) > 2 && value[1] == ':' && (value[2] == '\\' || value[2] == '/') {
		return displayName(value)
	}
	return value
}

func formatBytes(value *int64) string {
	if value == nil {
		return l10n.TR("common.missing")
	}
	switch v := *value; {
	case v >= 1073741824 || v <= -1073741824:
		return fmt.Sprintf("%.2f GiB", float64(v)/1073741824)
	case v >= 1048576 || v <= -1048576:
		return fmt.Sprintf("%.2f MiB", float64(v)/1048576)
	default:
		return fmt.Sprintf("%d B", v)
	}
}

func formatDurationMs(value *float64) string {
	if value == nil {
		return "—"
	}
	if *value < 1000 {
		return fmt.Sprintf("%.0f ms", *value)
	}
	return fmt.Sprintf("%.2f s", *value/1000)
}

func formatTimestamp(raw string) string {
	return cachedFormatTimestamp(raw)
}

func computeBackendStateKind(backend string) design.StateKind {
	switch core.ComputeBackendClass(backend) {
	case "gpu":
		return design.StateInfo
	case "cpu":
		return design.StateWarning
	default:
		return design.StateNeutral
	}
}

func computeBackendBadge(backend string) bool {
	return computeBackendBadgeWithSize(backend, false)
}

func computeBackendBadgeCompact(backend string) bool {
	return computeBackendBadgeWithSize(backend, true)
}

func computeBackendBadgeWithSize(backend string, compact bool) bool {
	c := ui.Current()
	label := core.ComputeBackendLabel(backend)
	if label == "" {
		return false
	}
	t, kind := design.TokensOf(), computeBackendStateKind(backend)
	padY, padX := t.Space.Inset.MicroY, t.Space.Inset.MicroX
	if compact {
		padY, padX = 0, t.Space.Inset.MicroX
	}
	if svg, _ := resolveBrandBackendIcon(backend); svg == nil {
		b := inlineBadge(label, kind, badgeOptions{Style: badgeSoft, Size: design.SizeSM})
		if compact {
			b.Style(style.Padding(padY, padX))
		}
		return true
	}
	scale := design.StateScale(kind)
	fontSize := c.Theme().Rem(.86)
	pill := ui.Row().Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.AlignSelf(style.Center), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(padY, padX), style.Radius(t.Radius.Full)).Label(label)
	if c.Preferences().HighContrast {
		pill.Style(style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(scale.Border))
	} else {
		pill.Style(style.Background(scale.SubtleBg), style.BorderWidth(1), style.BorderColor(style.Transparent))
	}
	var txtEl ui.Element
	pill.Children(func() {
		renderBrandBackendIcon(backend, 12, scale.Fg)
		txtEl = ui.Text(label).Style(style.FontSize(fontSize), style.FontFeatures("tnum"), style.TextColor(scale.Fg), style.MinWidth(0), style.SingleLine(true))
	})
	tooltipOnParentIfTruncated(pill, txtEl, label, fontSize, 400)
	return true
}

func computeBackendBadges(raw string) {
	for _, b := range core.ComputeBackendList(raw) {
		computeBackendBadge(b)
	}
}

func computeBackendChoiceLabel(name, backend string) string {
	label := core.ComputeBackendLabel(backend)
	if label == "" || strings.HasPrefix(name, "["+label+"]") {
		return name
	}
	return "[" + label + "] " + name
}

func (s *viewState) engineComputeBackend(eng core.EngineAsset) string {
	if !s.remoteView() {
		if b := core.BackendFromEligibility(s.eligibility(eng.Name)); b != "" {
			return b
		}
	}
	if b := core.NormalizeComputeBackend(eng.Backend); b != "" {
		return b
	}
	return core.DetectEngineBackend(core.EngineBackendQuery{Family: eng.Family, EnginePath: eng.Path, Name: eng.Name, Distribution: eng.Distribution})
}

func (s *viewState) engineComputeBackendByName(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	for _, eng := range s.activeRegistry().Engines {
		if eng.Name == trimmed {
			return s.engineComputeBackend(eng)
		}
	}
	return core.NormalizeComputeBackend(trimmed)
}

func (s *viewState) serviceComputeBackend(state core.EngineState) string {
	var asset *core.EngineAsset
	for i := range s.activeRegistry().Engines {
		eng := &s.activeRegistry().Engines[i]
		if (state.EngineName != "" && eng.Name == state.EngineName) ||
			(state.Executable != "" && cleanMatchPath(eng.Path) == cleanMatchPath(state.Executable)) {
			asset = eng
			break
		}
	}
	var el *core.EngineEligibility
	if !s.remoteView() && asset != nil {
		v := s.eligibility(asset.Name)
		el = &v
	}
	return core.DetectServiceBackend(state, asset, el)
}

func reportSummaryBackends(report core.ReportSummary) []string {
	seen, out := map[string]bool{}, []string(nil)
	for _, run := range report.RunSummaries {
		if b := core.NormalizeComputeBackend(run.Backend); b != "" && !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	return out
}

func (s *viewState) speedTaskBackend(r *speedTask) string {
	if r == nil {
		return ""
	}
	if r.backend != "" {
		return r.backend
	}
	if r.selectionEngine != "" {
		if b := s.engineComputeBackendByName(r.selectionEngine); b != "" {
			return b
		}
	}
	if r.engine != "" {
		return s.engineComputeBackendByName(r.engine)
	}
	return ""
}
