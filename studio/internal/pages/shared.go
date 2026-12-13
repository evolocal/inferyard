package pages

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func stateBanner(c *ui.Context, kind stateKind, icon func() *ui.SVG, fn func(foreground ui.Color)) {
	stateBannerKeyed(c, "", kind, icon, fn)
}

func stateBannerKeyed(c *ui.Context, key string, kind stateKind, icon func() *ui.SVG, fn func(foreground ui.Color)) {
	t := tokens(c)
	scale := stateScale(c, kind)
	ctx := c
	tr := sizeHeightTransition(c)
	if key != "" {
		ctx = c.Key(key)
		tr = collapseTransition(c)
	}
	applyNeutralNoticeStrip(c, ui.Column(ctx).FillWidth().Gap(t.Density.Tight).Transition(tr), scale, false).Children(func() {
		ui.Row(c).AlignItems(ui.Start).Gap(t.Density.Stack).Children(func() {
			ui.Box(c).Padding(2, 0, 0, 0).Shrink(0).Children(func() {
				components.Icon(c, icon).Size(15, 15).TextColor(semanticAccentColor(c, scale))
			})
			vGrow(c, t.Density.Tight, func() { fn(t.Color.FgPrimary) })
		})
	})
}

func errorView(c *ui.Context, e *core.ApiError) { errorRecoveryBanner(c, e, nil) }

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

func warningBanner(c *ui.Context, message string) {
	if message == "" {
		return
	}
	stateBannerKeyed(c, "", stateWarning, remixicon.TriangleAlert, func(foreground ui.Color) {
		prettyText(c, message).Role(ui.RoleStatus).TextColor(foreground)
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
	runs, seen := []core.RunSummary{}, map[string]bool{}
	add := func(r core.RunSummary) {
		if !seen[r.Path] {
			seen[r.Path] = true
			runs = append(runs, r)
		}
	}
	for _, b := range s.history.Batches {
		for _, r := range b.Runs {
			add(r)
		}
	}
	for _, r := range s.history.StandaloneRuns {
		add(r)
	}
	return runs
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
	if parsed, err := time.Parse(time.RFC3339Nano, raw); raw != "" && err == nil {
		return parsed.Local().Format("2006-01-02 15:04:05")
	}
	return raw
}

func computeBackendStateKind(backend string) stateKind {
	switch core.ComputeBackendClass(backend) {
	case "gpu":
		return stateInfo
	case "cpu":
		return stateWarning
	default:
		return stateNeutral
	}
}

func computeBackendBadge(c *ui.Context, backend string) bool {
	return computeBackendBadgeWithSize(c, backend, false)
}

func computeBackendBadgeCompact(c *ui.Context, backend string) bool {
	return computeBackendBadgeWithSize(c, backend, true)
}

func computeBackendBadgeWithSize(c *ui.Context, backend string, compact bool) bool {
	label := core.ComputeBackendLabel(backend)
	if label == "" {
		return false
	}
	t, kind := tokens(c), computeBackendStateKind(backend)
	padY, padX := t.Density.Tight, t.Density.Row
	if compact {
		padY, padX = 1, max(float32(6), t.Density.Row-2)
	}
	if svg, _ := resolveBrandBackendIcon(backend); svg == nil {
		b := inlineBadge(c, label, kind, badgeOptions{Style: badgeSoft, Size: sizeSM})
		if compact {
			b.Padding(padY, padX)
		}
		return true
	}
	scale := stateScale(c, kind)
	fontSize := c.Theme().Rem(.86)
	pill := ui.Row(c).Shrink(0).MaxWidthPercent(100).MinWidth(0).AlignSelf(ui.Center).AlignItems(ui.Center).Gap(t.Density.Tight).
		Padding(padY, padX).Radius(t.Radius.Full).Label(label)
	if c.Preferences().HighContrast {
		pill.Background(t.Color.Surface).Border(1, scale.Border)
	} else {
		pill.Background(scale.SubtleBg).Border(1, ui.Color{})
	}
	var txtEl ui.Element
	pill.Children(func() {
		renderBrandBackendIcon(c, backend, 12, scale.Fg)
		txtEl = ui.Text(c, label).FontSize(fontSize).FontFeatures("tnum").TextColor(scale.Fg).MinWidth(0).SingleLine()
	})
	tooltipOnParentIfTruncated(c, pill, txtEl, label, fontSize, 400)
	return true
}

func computeBackendBadges(c *ui.Context, raw string) {
	for _, b := range core.ComputeBackendList(raw) {
		computeBackendBadge(c, b)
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
