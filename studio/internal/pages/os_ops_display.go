package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
)

type osOpsPlatform struct {
	ID       string
	LabelKey string
}

// canonicalOSOpsPlatforms locks the cross-surface OS display order everywhere.
var canonicalOSOpsPlatforms = [3]osOpsPlatform{
	{ID: "os_windows", LabelKey: "common.os.windows"},
	{ID: "os_linux", LabelKey: "common.os.linux"},
	{ID: "os_macos", LabelKey: "common.os.macos"},
}

type osOpsScoreItem struct {
	ID       string
	LabelKey string
	HasValue bool
	Passed   *int
	Total    *int
	PassRate *float64
}

type osOpsBreakdown struct {
	Items [3]osOpsScoreItem
	Any   bool
}

func isOSOpsSuite(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return lower == "zh-os-ops" ||
		strings.HasPrefix(lower, "zh-os-ops-") ||
		strings.HasPrefix(lower, "zh-os-ops ") ||
		strings.HasPrefix(lower, "zh-os-ops·") ||
		strings.HasPrefix(lower, "zh-os-ops@")
}

func isOSOpsCategoryID(id string) bool {
	return id == "os_windows" || id == "os_linux" || id == "os_macos"
}

func osOpsShortLabel(id string) string {
	for _, p := range canonicalOSOpsPlatforms {
		if p.ID == id {
			return tr(p.LabelKey)
		}
	}
	return ""
}

func initOSOpsBreakdown() osOpsBreakdown {
	var bd osOpsBreakdown
	for i, p := range canonicalOSOpsPlatforms {
		bd.Items[i] = osOpsScoreItem{ID: p.ID, LabelKey: p.LabelKey}
	}
	return bd
}

func osOpsBreakdownFromCategories(cats []core.ReportCategory) osOpsBreakdown {
	bd := initOSOpsBreakdown()
	if len(cats) == 0 {
		return bd
	}
	byID := make(map[string]core.ReportCategory, len(cats))
	for _, c := range cats {
		byID[strings.TrimSpace(c.ID)] = c
	}
	for i, p := range canonicalOSOpsPlatforms {
		c, ok := byID[p.ID]
		if !ok || c.Rate.Numerator == nil || c.Rate.Denominator == nil || *c.Rate.Denominator <= 0 || *c.Rate.Numerator < 0 || *c.Rate.Numerator > *c.Rate.Denominator {
			continue
		}
		passed, total := int(*c.Rate.Numerator), int(*c.Rate.Denominator)
		rate := float64(passed) / float64(total)
		bd.Items[i].HasValue = true
		bd.Items[i].Passed = &passed
		bd.Items[i].Total = &total
		bd.Items[i].PassRate = &rate
		bd.Any = true
	}
	return bd
}

func osOpsBreakdownFromCategoryScores(scores map[string]catalog.CategoryScore) osOpsBreakdown {
	bd := initOSOpsBreakdown()
	if len(scores) == 0 {
		return bd
	}
	for i, p := range canonicalOSOpsPlatforms {
		sc, ok := scores[p.ID]
		if !ok || sc.Total <= 0 || sc.Passed < 0 || sc.Passed > sc.Total {
			continue
		}
		passed, total := sc.Passed, sc.Total
		rate := sc.PassRate
		if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 || rate > 1 || (rate == 0 && passed > 0) {
			rate = float64(passed) / float64(total)
		}
		bd.Items[i].HasValue = true
		bd.Items[i].Passed = &passed
		bd.Items[i].Total = &total
		bd.Items[i].PassRate = &rate
		bd.Any = true
	}
	return bd
}

func osOpsBreakdownFromMedianRates(rates map[string]float64) osOpsBreakdown {
	bd := initOSOpsBreakdown()
	if len(rates) == 0 {
		return bd
	}
	for i, p := range canonicalOSOpsPlatforms {
		r, ok := rates[p.ID]
		if !ok || math.IsNaN(r) || math.IsInf(r, 0) || r < 0 || r > 1 {
			continue
		}
		val := r
		bd.Items[i].HasValue = true
		bd.Items[i].PassRate = &val
		bd.Any = true
	}
	return bd
}

func osOpsBreakdownFromLeaderboardRow(row leaderboardRow) osOpsBreakdown {
	if bd := osOpsBreakdownFromCategoryScores(row.CategoryScores); bd.Any {
		return bd
	}
	return osOpsBreakdownFromMedianRates(row.MedianCategoryPassRates)
}

func osOpsPassRateFor(row leaderboardRow, osID string) *float64 {
	bd := osOpsBreakdownFromLeaderboardRow(row)
	for _, item := range bd.Items {
		if item.ID == osID {
			return item.PassRate
		}
	}
	return nil
}

func formatOSOpsMetricCell(item osOpsScoreItem) string {
	if !item.HasValue || item.PassRate == nil {
		return "—"
	}
	if item.Passed != nil && item.Total != nil && *item.Total > 0 {
		return fmt.Sprintf("%d/%d · %.0f%%", *item.Passed, *item.Total, *item.PassRate*100)
	}
	return fmt.Sprintf("%.1f%%", *item.PassRate*100)
}

func formatBatchOSOpsCell(item osOpsScoreItem, complete bool) string {
	if !item.HasValue || item.PassRate == nil {
		return "—"
	}
	if !complete {
		return formatOSOpsCompactValue(item)
	}
	return formatOSOpsMetricCell(item)
}

func formatOSOpsCompactValue(item osOpsScoreItem) string {
	if !item.HasValue || item.PassRate == nil {
		return "—"
	}
	if item.Passed != nil && item.Total != nil && *item.Total > 0 {
		return fmt.Sprintf("%d/%d", *item.Passed, *item.Total)
	}
	return fmt.Sprintf("%.1f%%", *item.PassRate*100)
}

func formatOSOpsInlineText(bd osOpsBreakdown) string {
	if !bd.Any {
		return ""
	}
	parts := make([]string, 0, len(bd.Items))
	for _, item := range bd.Items {
		parts = append(parts, tr(item.LabelKey)+" "+formatOSOpsCompactValue(item))
	}
	return strings.Join(parts, " · ")
}

func osOpsRateDotColor(item osOpsScoreItem) style.Color {
	t := design.TokensOf()
	if !item.HasValue || item.PassRate == nil {
		return t.Color.BorderStrong
	}
	if *item.PassRate >= 0.8 {
		return t.Color.Success.Solid
	}
	if *item.PassRate >= 0.5 {
		return t.Color.Info.Solid
	}
	return t.Color.Warning.Solid
}

func renderOSOpsInlineStrip(bd osOpsBreakdown, compact bool) {
	if !bd.Any {
		return
	}
	t := design.TokensOf()
	hWrapCenter(t.Space.Rel.Atomic, func() {
		for _, item := range bd.Items {
			val := formatOSOpsMetricCell(item)
			if compact {
				val = formatOSOpsCompactValue(item)
			}
			missing := !item.HasValue || val == "—"
			ui.Row().Style(
				style.Align(style.Center),
				style.Gap(t.Space.Rel.Atomic),
				style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX),
				style.Radius(t.Radius.SM),
				style.Background(t.Color.Sunken),
				style.NoShrink(true),
			).Children(func() {
				ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.NoShrink(true), style.Background(osOpsRateDotColor(item)))
				ui.Text(tr(item.LabelKey)).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgSecondary), style.SingleLine(true))
				ui.Text(val).Style(
					style.FontSize(t.Type.ShellLabel),
					style.FontWeight(600),
					style.FontFeatures("tnum"),
					style.TextColor(pick(missing, t.Color.FgTertiary, t.Color.FgPrimary)),
					style.SingleLine(true),
				)
			})
		}
	}).Style(style.Width(style.Fill), style.MinWidth(0))
}

func renderReportOSOpsSummaryBand(bd osOpsBreakdown, complete bool) {
	if !bd.Any {
		return
	}
	t := design.TokensOf()
	renderCell := func(item osOpsScoreItem) {
		missing := !item.HasValue || item.PassRate == nil
		valText := "—"
		pctText := ""
		if !missing {
			if item.Passed != nil && item.Total != nil && *item.Total > 0 {
				valText = fmt.Sprintf("%d / %d", *item.Passed, *item.Total)
			}
			if complete {
				pctText = fmt.Sprintf("%.0f%%", *item.PassRate*100)
			}
		}
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.NoShrink(true), style.Background(osOpsRateDotColor(item)))
				secondaryCaption(tr(item.LabelKey)).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true))
				if pctText != "" {
					captionNum(pctText).Style(style.NoShrink(true), style.SingleLine(true))
				}
			})
			ui.Text(valText).Style(
				style.FontSize(t.Type.Metric),
				style.FontWeight(600),
				style.FontFeatures("tnum"),
				style.TextColor(pick(missing, t.Color.FgTertiary, t.Color.FgPrimary)),
				style.SingleLine(true),
			).Selectable()
			if !missing && complete {
				barColor := osOpsRateDotColor(item)
				ratio := *item.PassRate
				ui.Box().Style(style.Width(style.Fill), style.Height(4)).Draw(func(p *ui.Painter, r ui.Rect) {
					if r.W <= 0 || r.H <= 0 {
						return
					}
					rad := r.H / 2
					p.Fill(r, t.Color.BorderDefault, rad)
					if fillW := r.W * float32(max(0, min(1, ratio))); fillW > 0 {
						p.Fill(ui.Rect{X: r.X, Y: r.Y, W: min(r.W, max(r.H, fillW)), H: r.H}, barColor, rad)
					}
				})
			}
		})
	}
	responsiveHost(func(w float32) {
		if compactForWidth(w, defaultCompactContainerWidth) {
			ui.Column().Key("report-os-ops-band").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0)).Children(func() {
				for i, item := range bd.Items {
					if i > 0 {
						cardDivider()
					}
					renderCell(item)
				}
			})
			return
		}
		ui.Row().Key("report-os-ops-band").Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Stretch), style.Gap(0)).Children(func() {
			for i, item := range bd.Items {
				if i > 0 {
					cardVerticalDivider()
				}
				renderCell(item)
			}
		})
	})
}

type compareCategoryRow struct {
	ID    string
	Label string
	Left  *core.ReportCategory
	Right *core.ReportCategory
}

func buildCompareCategoryRows(left, right []core.ReportCategory) (rows []compareCategoryRow, allOSOps bool) {
	if len(left) == 0 && len(right) == 0 {
		return nil, false
	}
	leftByID := make(map[string]core.ReportCategory, len(left))
	rightByID := make(map[string]core.ReportCategory, len(right))
	hasAnyOS := false
	for _, c := range left {
		id := strings.TrimSpace(c.ID)
		if id != "" {
			leftByID[id] = c
			if isOSOpsCategoryID(id) {
				hasAnyOS = true
			}
		}
	}
	for _, c := range right {
		id := strings.TrimSpace(c.ID)
		if id != "" {
			rightByID[id] = c
			if isOSOpsCategoryID(id) {
				hasAnyOS = true
			}
		}
	}
	seen := map[string]bool{}
	addID := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		var lPtr, rPtr *core.ReportCategory
		if c, ok := leftByID[id]; ok {
			cp := c
			lPtr = &cp
		}
		if c, ok := rightByID[id]; ok {
			cp := c
			rPtr = &cp
		}
		lbl := osOpsShortLabel(id)
		if lbl == "" {
			lbl = categoryLabelFor(id)
			if lbl == "" || lbl == id {
				if lPtr != nil && strings.TrimSpace(lPtr.Label) != "" {
					lbl = categoryLabelFor(lPtr.Label)
				} else if rPtr != nil && strings.TrimSpace(rPtr.Label) != "" {
					lbl = categoryLabelFor(rPtr.Label)
				}
			}
		}
		rows = append(rows, compareCategoryRow{ID: id, Label: lbl, Left: lPtr, Right: rPtr})
	}
	if hasAnyOS {
		for _, p := range canonicalOSOpsPlatforms {
			addID(p.ID)
		}
	}
	for _, c := range left {
		addID(strings.TrimSpace(c.ID))
	}
	for _, c := range right {
		addID(strings.TrimSpace(c.ID))
	}
	allOSOps = hasAnyOS && len(rows) == len(canonicalOSOpsPlatforms)
	return rows, allOSOps
}

func categoryRateValue(c *core.ReportCategory) (rate float64, passed, total int64, ok bool) {
	if c == nil || c.Rate.Numerator == nil || c.Rate.Denominator == nil || *c.Rate.Denominator <= 0 || *c.Rate.Numerator < 0 || *c.Rate.Numerator > *c.Rate.Denominator {
		return 0, 0, 0, false
	}
	return float64(*c.Rate.Numerator) / float64(*c.Rate.Denominator), *c.Rate.Numerator, *c.Rate.Denominator, true
}

func formatCompareCategoryCell(c *core.ReportCategory, complete bool) string {
	rate, passed, total, ok := categoryRateValue(c)
	if !ok {
		return compareMissing
	}
	if !complete {
		return fmt.Sprintf("%d/%d", passed, total)
	}
	return fmt.Sprintf("%.1f%% (%d/%d)", rate*100, passed, total)
}

func formatCompareCategoryDelta(left, right *core.ReportCategory, leftComplete, rightComplete bool) (text string, sign int) {
	if !leftComplete || !rightComplete {
		return compareMissing, 0
	}
	lr, _, _, lok := categoryRateValue(left)
	rr, _, _, rok := categoryRateValue(right)
	if !lok || !rok {
		return compareMissing, 0
	}
	diffPct := (rr - lr) * 100
	if math.Abs(diffPct) < 0.05 {
		return "0.0%", 0
	}
	if diffPct > 0 {
		return fmt.Sprintf("+%.1f%%", diffPct), 1
	}
	return fmt.Sprintf("%.1f%%", diffPct), -1
}
