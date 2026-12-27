package pages

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type recordingSVGStage struct{ docs []string }

func (r *recordingSVGStage) loadHTML(h string)        { r.docs = append(r.docs, h) }
func (r *recordingSVGStage) native() ui.NativeWebView { return nil }
func (r *recordingSVGStage) destroy()                 {}

func TestSVGStageBackgroundModesAndCacheKeyHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" fill="white"/></svg>`
	defDoc, ok := buildSVGPreviewHTML(svg)
	t3Assert(t, ok && strings.Contains(defDoc, "conic-gradient(") && strings.Contains(defDoc, "background-size:16px 16px") && !strings.Contains(defDoc, "background:#ffffff"), "default checkerboard html: %s", defDoc)
	lightDoc, ok := buildSVGPreviewHTMLWithBackground(svg, svgStageBgLight)
	darkDoc, ok2 := buildSVGPreviewHTMLWithBackground(svg, svgStageBgDark)
	t3Assert(t, ok && ok2 && lightDoc != defDoc && darkDoc != defDoc && lightDoc != darkDoc && !strings.Contains(lightDoc, "conic-gradient(") && !strings.Contains(darkDoc, "conic-gradient("), "background variants must differ")
	checkerDoc, ok := buildSVGPreviewHTMLWithBackground(svg, svgStageBgCheckerboard)
	t3Assert(t, ok && checkerDoc == defDoc, "checkerboard default must match explicit checkerboard")
	lightThemeDoc, okL := buildSVGPreviewHTMLWithTheme(svg, svgStageBgCheckerboard, false)
	darkThemeDoc, okD := buildSVGPreviewHTMLWithTheme(svg, svgStageBgCheckerboard, true)
	lt1, lt2 := svgStageCheckerTiles(false)
	dt1, dt2 := svgStageCheckerTiles(true)
	t3Assert(t, okL && okD && lightThemeDoc == defDoc && lightThemeDoc != darkThemeDoc, "theme checkerboard variants must differ")
	t3Assert(t, lt1 != lt2 && dt1 != dt2, "checker tiles must contrast: light=%v/%v dark=%v/%v", lt1, lt2, dt1, dt2)
	t3Assert(t, lt1.R > 180 && lt2.R > 140 && dt1.R < 80 && dt2.R < 100, "checker luminance out of range: light=%v/%v dark=%v/%v", lt1, lt2, dt1, dt2)
	t3Assert(t, !strings.Contains(lightThemeDoc, "rgb(255,255,255)") && !strings.Contains(darkThemeDoc, "rgb(255,255,255)"), "checkerboard must not use pure white tiles")
	t3Assert(t, svgStageBackdropColor(svgStageBgCheckerboard, false) != svgStageBackdropColor(svgStageBgCheckerboard, true) && svgStageWebViewBackground(svgStageBgCheckerboard, false) != svgStageWebViewBackground(svgStageBgCheckerboard, true), "backdrop must follow theme")
	_, rest, _ := strings.Cut(defDoc, `src="data:image/svg+xml;base64,`)
	b64, _, _ := strings.Cut(rest, `"`)
	raw, err := base64.StdEncoding.DecodeString(b64)
	t3Assert(t, err == nil && strings.Contains(string(raw), `fill="white"`), "embedded svg = %q err=%v", string(raw), err)

	rep := &reportViewState{}
	stage := &recordingSVGStage{}
	rep.svgStage = stage
	item := core.ReportSVGOutput{CaseID: "white-1", Status: "ok", SVG: &svg}
	v := &viewState{}
	t3Assert(t, v.ensureSVGStage(rep, item) && len(stage.docs) == 1, "initial load")
	key0 := rep.svgLoadedKey
	t3Assert(t, strings.Contains(key0, string(svgStageBgCheckerboard)) && strings.Contains(key0, "light") && strings.Contains(stage.docs[0], "conic-gradient("), "checkerboard key/html: %q", key0)
	t3Assert(t, v.ensureSVGStage(rep, item) && len(stage.docs) == 1, "same background must not reload")
	rep.svgBg = svgStageBgLight
	t3Assert(t, v.ensureSVGStage(rep, item) && len(stage.docs) == 2 && rep.svgLoadedKey != key0 && !strings.Contains(stage.docs[1], "conic-gradient("), "light reload")
	key1 := rep.svgLoadedKey
	t3Assert(t, strings.Contains(key1, string(svgStageBgLight)), "light key: %q", key1)
	rep.svgBg = svgStageBgDark
	t3Assert(t, v.ensureSVGStage(rep, item) && len(stage.docs) == 3 && rep.svgLoadedKey != key1 && stage.docs[2] != stage.docs[1], "dark reload")
	t3Assert(t, strings.Contains(rep.svgLoadedKey, string(svgStageBgDark)), "dark key: %q", rep.svgLoadedKey)
	drep, dstage := &reportViewState{svgBg: svgStageBgCheckerboard}, &recordingSVGStage{}
	drep.svgStage = dstage
	renderSecurityThemed(t, true, func() { v.ensureSVGStage(drep, item) }, 400, 300)
	dbase, _ := svgStageCheckerTiles(true)
	t3Assert(t, len(dstage.docs) == 1 && strings.Contains(drep.svgLoadedKey, "dark") && strings.Contains(dstage.docs[0], "background-color:"+svgCSSColor(dbase)), "dark theme html/key: %q %s", drep.svgLoadedKey, pick(len(dstage.docs) > 0, dstage.docs[0], ""))
}

func TestSVGStageLightOnlyDetectionAndHintHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	white := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" fill="white"/></svg>`
	whiteHex := `<svg xmlns="http://www.w3.org/2000/svg"><path d="M0 0h10v10z" fill="#fff"/><circle cx="4" cy="4" r="2" fill="#ffffff"/></svg>`
	whiteGroup := `<svg xmlns="http://www.w3.org/2000/svg"><g fill="white"><circle cx="4" cy="4" r="2"/></g></svg>`
	mixed := `<svg xmlns="http://www.w3.org/2000/svg"><rect width="64" height="64" fill="#f8fafc"/><circle cx="10" cy="10" r="4"/></svg>`
	dark := `<svg xmlns="http://www.w3.org/2000/svg"><rect width="64" height="64" fill="#111827"/></svg>`
	t3Assert(t, svgIsLightOnly(white) && svgIsLightOnly(whiteHex) && svgIsLightOnly(whiteGroup) && !svgIsLightOnly(mixed) && !svgIsLightOnly(dark), "light detection")

	svc, root := newTestService(t, core.UserSettings{})
	raw := reportFixture(t)
	idx := t3ParseReport(t, raw)
	r0 := &idx.Runs[0]
	r0.Facets.BundleLabel, r0.Dashboard.Categories = inferyard.DefaultBundlePelican+" · 1.0.0", []core.ReportCategory{}
	r0.Dashboard.Quality = core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: ptr(int64(0)), Denominator: ptr(int64(0)), Excluded: ptr(int64(0))}, Reason: ptr("quality_incomplete_or_not_applicable")}
	r0.Summary.CompletionRate = core.ReportCounts{Numerator: ptr(int64(1)), Denominator: ptr(int64(1)), Excluded: ptr(int64(0))}
	lat := 1200.0
	r0.Dashboard.Latency = core.ReportLatency{SampleCount: ptr(int64(1)), Excluded: ptr(int64(0)), Min: &lat, P50: &lat, Max: &lat}
	r0.Requests = []core.ReportRequest{{CaseID: "svg-white-01", CategoryLabel: "svg", State: "completed", Quality: ptr("not_applicable"), LatencyMS: &lat, Prompt: ptr("Generate white SVG"), Response: ptr(white)}}
	r0.SVGOutputs = []core.ReportSVGOutput{{CaseID: "svg-white-01", Prompt: "Generate white SVG", Status: "ok", SVG: &white, Bytes: int64(len(white))}}
	t3WriteRuns(t, root, "white-svg-report", idx.Runs...)
	_, reports, apiErr := svc.Reports()
	t3Assert(t, apiErr == nil && len(reports) == 1, "seeded reports: len=%d err=%v", len(reports), apiErr)
	s := readyState("reports")
	s.ctx, s.service, s.reports = t.Context(), svc, reports
	s.openReport("white-svg-report")
	tt := t3Render(t, s.view, 1280, 2200)
	requireTexts(t, tt, tr("reports.svg.title"), tr("reports.svg.status.ok"), tr("reports.svg.not_scored"), tr("reports.svg.light_hint"), tr("reports.svg.light_hint_switch_dark"), tr("reports.svg.background.checker"), tr("reports.svg.background.light"), tr("reports.svg.background.dark"))
	t3ClickCheck(t, tt, tr("reports.svg.background.dark"), func() bool {
		return s.openedReport != nil && s.openedReport.svgBg == svgStageBgDark && strings.Contains(s.openedReport.svgLoadedKey, string(svgStageBgDark))
	})
	requireNoTexts(t, tt, tr("reports.svg.light_hint"), tr("reports.svg.light_hint_switch_dark"))
	t3ClickCheck(t, tt, tr("reports.svg.background.light"), func() bool {
		return s.openedReport != nil && s.openedReport.svgBg == svgStageBgLight && strings.Contains(s.openedReport.svgLoadedKey, string(svgStageBgLight))
	})
	requireTexts(t, tt, tr("reports.svg.light_hint"), tr("reports.svg.light_hint_switch_dark"))
	t3ClickCheck(t, tt, tr("reports.svg.light_hint_switch_dark"), func() bool {
		return s.openedReport != nil && s.openedReport.svgBg == svgStageBgDark && strings.Contains(s.openedReport.svgLoadedKey, string(svgStageBgDark))
	})
	requireNoTexts(t, tt, tr("reports.svg.light_hint"), tr("reports.svg.light_hint_switch_dark"))
	t3ClickCheck(t, tt, tr("reports.svg.background.checker"), func() bool {
		return s.openedReport != nil && s.openedReport.svgBg == svgStageBgCheckerboard && strings.Contains(s.openedReport.svgLoadedKey, string(svgStageBgCheckerboard))
	})
	requireTexts(t, tt, tr("reports.svg.light_hint"), tr("reports.svg.light_hint_switch_dark"))
}
