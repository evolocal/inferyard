package pages

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
)

func reportListRunTitle(run core.ReportListRun) string {
	if title := emptyText(run.Title); title != "" {
		return displayValue(title)
	}
	return reportText(run.Model)
}

func reportDistinctModelCount(report core.ReportSummary) int {
	seen := map[string]bool{}
	for _, run := range report.RunSummaries {
		if m := reportListRunTitle(run); m != "" && m != "—" {
			seen[m] = true
		}
	}
	return len(seen)
}

func reportSharedBundleLabel(report core.ReportSummary) (string, bool) {
	if len(report.RunSummaries) == 0 {
		return "", false
	}
	shared := ""
	for _, run := range report.RunSummaries {
		b := strings.TrimSpace(run.BundleLabel)
		if b == "" || (shared != "" && shared != b) {
			return "", false
		}
		shared = b
	}
	return displayValue(shared), true
}

func reportSummaryAllDecode(report core.ReportSummary) bool {
	if len(report.RunSummaries) == 0 {
		return false
	}
	for _, run := range report.RunSummaries {
		if run.DecodeTPS == nil {
			return false
		}
	}
	return true
}

func reportListRunSpeed(run core.ReportListRun, preferDecode bool) *float64 {
	return pick(preferDecode, run.DecodeTPS, run.OutputTPS)
}

func reportHeadingFor(c *ui.Context, report core.ReportSummary) string {
	if report.Unreadable {
		return trf(c, "reports.list.unreadable_heading", "id", report.ReportId)
	}
	if len(report.RunSummaries) == 0 {
		return report.ReportId
	}
	primary := reportListRunTitle(report.RunSummaries[0])
	if models := reportDistinctModelCount(report); models > 1 {
		return trf(c, "reports.list.multi_model_heading", "model", primary, "count", models)
	}
	return primary
}

func reportSubheadingFor(c *ui.Context, report core.ReportSummary) string {
	var parts []string
	if len(report.RunSummaries) <= 1 {
		parts = appendNonEmpty(parts, reportBundleLabel(report))
	} else if shared, ok := reportSharedBundleLabel(report); ok {
		parts = appendNonEmpty(parts, shared)
	}
	parts = append(parts, trf(c, "reports.list.run_count", "count", len(report.RunIds)))
	if report.ModifiedAt != nil {
		parts = append(parts, trf(c, "reports.list.updated_inline", "time", displayValue(formatTimestamp(*report.ModifiedAt))))
	}
	return joinParts(parts)
}

func reportBundleLabel(report core.ReportSummary) string {
	for _, run := range report.RunSummaries {
		if run.BundleLabel != "" {
			return displayValue(run.BundleLabel)
		}
	}
	return ""
}

func shortReportBundleLabel(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if head, _, ok := strings.Cut(trimmed, " · "); ok && strings.TrimSpace(head) != "" {
		return strings.TrimSpace(head)
	}
	return trimmed
}

func joinNonEmptyParts(parts ...string) string {
	return strings.Join(nonEmptyStrings(parts...), " · ")
}

type reportCardMeta struct {
	multi, sharedBundle, multiContext bool
	heading                           string
}

func newReportCardMeta(c *ui.Context, report core.ReportSummary) reportCardMeta {
	_, sharedBundle := reportSharedBundleLabel(report)
	return reportCardMeta{
		multi: len(report.RunSummaries) > 1, sharedBundle: sharedBundle,
		multiContext: reportSummaryMultiContext(report), heading: reportHeadingFor(c, report),
	}
}

func reportSummaryMultiContext(report core.ReportSummary) bool {
	seen := map[int64]bool{}
	for _, run := range report.RunSummaries {
		if run.ContextSize != nil && *run.ContextSize > 0 {
			seen[*run.ContextSize] = true
		}
	}
	return len(seen) > 1
}

func reportQualityDotColor(c *ui.Context, q core.ReportQuality, ratio float64) ui.Color {
	t := tokens(c)
	return pick(!q.Complete, t.Color.Active.Solid, pick(ratio < 0.5, t.Color.Warning.Solid, t.Color.Success.Solid))
}

func formatReportListTimestamp(raw string) (short, full string) {
	return cachedFormatReportListTimestamp(raw)
}
