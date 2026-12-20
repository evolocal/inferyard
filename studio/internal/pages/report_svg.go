package pages

import (
	"encoding/base64"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

const (
	svgStageHeight      = 420
	svgStageMaxHTML     = 1024 * 1024
	svgNamespaceURI     = "http://www.w3.org/2000/svg"
	svgDefaultNamespace = ` xmlns="http://www.w3.org/2000/svg"`
	svgCategoryLabel    = "svg"
	svgStageFramePrefix = `<!doctype html><html><head><meta charset="utf-8">` +
		`<meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src data:; style-src 'unsafe-inline';">` +
		`<style>html,body{margin:0;padding:0;width:100%;height:100%;overflow:hidden;background:#ffffff;display:flex;align-items:center;justify-content:center;}` +
		`img{display:block;max-width:100%;max-height:100%;width:auto;height:auto;object-fit:contain;}</style>` +
		`</head><body><img src="data:image/svg+xml;base64,`
	svgStageFrameSuffix = `" alt=""></body></html>`
)

var svgLeadingProlog = regexp.MustCompile(`^(?:\s+|<\?[\s\S]*?\?>|<!--[\s\S]*?-->)*`)

type svgStageView interface {
	loadHTML(html string)
	native() ui.NativeWebView
	destroy()
}

type mygoSVGStage struct{ view *mygo.WebView }

func (m *mygoSVGStage) loadHTML(html string) {
	if m.view != nil && !m.view.IsDestroyed() {
		m.view.Page().LoadHTML(html, "")
	}
}

func (m *mygoSVGStage) native() ui.NativeWebView {
	if m.view == nil || m.view.IsDestroyed() {
		return nil
	}
	return m.view
}

func (m *mygoSVGStage) destroy() {
	if m.view != nil && !m.view.IsDestroyed() {
		m.view.Destroy()
	}
	m.view = nil
}

func parseRootSVGElement(body string) (xml.StartElement, bool, error) {
	dec := xml.NewDecoder(strings.NewReader(body))
	dec.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) { return input, nil }
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return xml.StartElement{}, false, nil
		}
		if err != nil {
			return xml.StartElement{}, false, err
		}
		if se, ok := tok.(xml.StartElement); ok {
			return se, true, nil
		}
	}
}

func isXMLWS(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }

func findRootXMLNSValueSpan(attrs string) (start, end int, found bool) {
	for i, n := 0, len(attrs); i < n; {
		for i < n && (isXMLWS(attrs[i]) || attrs[i] == '/') {
			i++
		}
		if i >= n {
			break
		}
		nameStart := i
		for i < n && attrs[i] != '=' && !isXMLWS(attrs[i]) && attrs[i] != '/' {
			i++
		}
		name := attrs[nameStart:i]
		for i < n && isXMLWS(attrs[i]) {
			i++
		}
		if i >= n || attrs[i] != '=' {
			continue
		}
		i++
		for i < n && isXMLWS(attrs[i]) {
			i++
		}
		if i >= n || (attrs[i] != '"' && attrs[i] != '\'') {
			continue
		}
		quote := attrs[i]
		i++
		valStart := i
		for i < n && attrs[i] != quote {
			i++
		}
		if i >= n {
			break
		}
		valEnd := i
		i++
		if name == "xmlns" {
			return valStart, valEnd, true
		}
	}
	return 0, 0, false
}

func ensureSVGNamespace(svg string) (string, bool) {
	bodyOffset := pick(strings.HasPrefix(svg, "\ufeff"), len("\ufeff"), 0)
	body := svg[bodyOffset:]
	root, found, err := parseRootSVGElement(body)
	if err != nil {
		return svg, true
	}
	if !found || root.Name.Local != "svg" {
		return "", false
	}
	if root.Name.Space == svgNamespaceURI {
		return svg, true
	}
	if root.Name.Space != "" {
		return "", false
	}
	pos := bodyOffset
	if prolog := svgLeadingProlog.FindStringIndex(body); prolog != nil {
		pos += prolog[1]
	}
	if !strings.HasPrefix(svg[pos:], "<svg") || pos+4 >= len(svg) {
		return svg, true
	}
	if next := svg[pos+4]; next != '>' && next != '/' && !isXMLWS(next) {
		return svg, true
	}
	end := findXMLTagEnd(svg, pos+4)
	if end < 0 {
		return svg, true
	}
	if valStart, valEnd, ok := findRootXMLNSValueSpan(svg[pos+4 : end]); ok {
		return svg[:pos+4+valStart] + svgNamespaceURI + svg[pos+4+valEnd:], true
	}
	return svg[:pos+4] + svgDefaultNamespace + svg[pos+4:], true
}

func findXMLTagEnd(s string, pos int) int {
	var quote byte
	for i := pos; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
		} else if ch == '>' {
			return i
		}
	}
	return -1
}

func buildSVGPreviewHTML(svg string) (string, bool) {
	if len(svg) == 0 || len(svg) > inferyard.StudioMaxSVGBytes {
		return "", false
	}
	renderSVG, ok := ensureSVGNamespace(svg)
	if !ok {
		return "", false
	}
	doc := svgStageFramePrefix + base64.StdEncoding.EncodeToString([]byte(renderSVG)) + svgStageFrameSuffix
	return doc, len(doc) <= svgStageMaxHTML
}

func (r *reportViewState) releaseSVGStage() {
	if r == nil {
		return
	}
	if r.svgStage != nil {
		r.svgStage.destroy()
		r.svgStage = nil
	}
	r.svgLoadedKey, r.svgStageErr = "", false
}

func (s *viewState) closeOpenedReport() {
	s.reportReturnSweepID = ""
	if s.openedReport != nil {
		s.openedReport.releaseSVGStage()
		s.openedReport = nil
	}
}

func (s *viewState) createSVGStage() (svgStageView, error) {
	if s.newSVGStage != nil {
		return s.newSVGStage()
	}
	if s.win == nil {
		return nil, errors.New("window unavailable")
	}
	v, err := s.win.NewWebView(mygo.WebViewOptions{
		BackgroundColor: "#ffffff", ScrollToContainer: true, Page: mygo.PageOptions{Untrusted: true},
	})
	if err != nil {
		return nil, err
	}
	return &mygoSVGStage{view: v}, nil
}

func runHasSVGCases(run core.ReportRun) bool {
	return slices.ContainsFunc(run.Requests, func(req core.ReportRequest) bool {
		return req.CategoryLabel == svgCategoryLabel || strings.EqualFold(strings.TrimSpace(req.CategoryLabel), "svg")
	})
}

func svgCaseLatencyMS(run core.ReportRun, outputs []core.ReportSVGOutput, index int) *float64 {
	if index < 0 || index >= len(outputs) {
		return nil
	}
	target, occ := outputs[index].CaseID, 0
	for i := range index {
		if outputs[i].CaseID == target {
			occ++
		}
	}
	find := func(requireSVG bool) *float64 {
		seen := 0
		for _, req := range run.Requests {
			if req.CaseID != target || (requireSVG && req.CategoryLabel != svgCategoryLabel) {
				continue
			}
			if seen == occ {
				return req.LatencyMS
			}
			seen++
		}
		return nil
	}
	if lat := find(true); lat != nil {
		return lat
	}
	return find(false)
}

func (s *viewState) ensureSVGStage(report *reportViewState, item core.ReportSVGOutput) bool {
	if item.Status != "ok" || item.SVG == nil {
		report.releaseSVGStage()
		return false
	}
	key := *item.SVG
	if report.svgStage != nil && report.svgLoadedKey == key {
		return true
	}
	if report.svgStage == nil && report.svgStageErr && report.svgLoadedKey == key {
		return false
	}
	doc, ok := buildSVGPreviewHTML(key)
	if !ok {
		report.releaseSVGStage()
		return false
	}
	if report.svgStage == nil && !report.svgStageErr {
		stage, err := s.createSVGStage()
		if err != nil {
			report.svgStageErr, report.svgLoadedKey = true, key
			return false
		}
		report.svgStage, report.svgLoadedKey = stage, ""
	}
	if report.svgStage == nil {
		report.svgLoadedKey = key
		return false
	}
	if report.svgLoadedKey != key {
		report.svgStage.loadHTML(doc)
		report.svgLoadedKey = key
	}
	return true
}

func (s *viewState) reportSVGSection(report *reportViewState, run core.ReportRun) {
	t, outputs := design.TokensOf(), run.SVGOutputs
	if len(outputs) == 0 {
		report.releaseSVGStage()
		if !runHasSVGCases(run) {
			return
		}
		reportSectionCard(remixicon.Layers, tr("reports.svg.title"), nil, func() {
			infoBanner(tr("reports.svg.regenerate_hint"))
		})
		return
	}
	if report.svgIndex < 0 || report.svgIndex >= len(outputs) {
		report.svgIndex = 0
	}
	var trailing func()
	if len(outputs) > 1 {
		trailing = func() { reportSVGCasePicker(report, outputs) }
	}
	reportSectionCard(remixicon.Layers, tr("reports.svg.title"), trailing, func() {
		item := outputs[report.svgIndex]
		sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
			svgItemHeader(run, outputs, report.svgIndex)
			ui.Column().Key("report-svg-prompt").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(captionLineHeight()), sizeHeightTransition()).Children(func() {
				if item.Prompt != "" {
					prettyText(item.Prompt).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary)).Selectable()
				}
			})
		})
		validSVG := item.Status == "ok" && item.SVG != nil
		s.reportSVGStage(report, item, validSVG)
		reportSVGSourceFold(run.Source.RunID, item, validSVG)
	})
}

func reportSVGCasePicker(report *reportViewState, outputs []core.ReportSVGOutput) {
	t, pickerLabel := design.TokensOf(), tr("reports.svg.select_case")
	hWrapCenter(t.Space.Rel.Tight, func() {
		secondaryCaption(pickerLabel).Style(style.SingleLine(true), style.NoShrink(true)).Role(ui.RoleNone)
		picker := studioSelect(&report.svgIndex)
		picker.Trigger.Key("report-svg-picker")
		querySig := ui.NewSignal("")
		ui.Watch(picker.Open, func(open, prev bool) {
			if prev && !open && querySig.Peek() != "" {
				querySig.Set("")
			}
		})
		current := outputs[report.svgIndex].CaseID
		var curEl ui.Element
		picker.Trigger.Style(style.Width(220), style.MaxWidth(style.Percent(100))).Label(pickerLabel).Value(current).Children(func() {
			curEl = ui.Text(current).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
		})
		tooltipOnParentIfTruncated(picker.Trigger, curEl, current, t.Type.Caption, 400)
		picker.Popup(func(ui.Element) {
			reportSVGCasePickerPopup(picker, report, outputs, querySig)
		})
	}).Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)))
}

func reportSVGCasePickerPopup(picker *studioSelectParts[int], report *reportViewState, outputs []core.ReportSVGOutput, querySig *ui.Signal[string]) {
	t, pickerLabel := design.TokensOf(), tr("reports.svg.select_case")
	if len(outputs) >= selectSearchThreshold {
		ph := tr("common.select.search_placeholder")
		picker.SelectParts.SearchField(querySig).Placeholder(ph).Label(pickerLabel + " · " + ph)
	}
	verticalFadeScroll("report-svg-case-list", 260, pickerLabel, func() {
		ui.Dynamic(func() {
			q := querySig.Get()
			matched := 0
			for i, item := range outputs {
				if !selectQueryMatches(q, item.CaseID) {
					continue
				}
				matched++
				itemEl := picker.Item(i).Label(item.CaseID)
				var txtEl ui.Element
				var overflowed bool
				itemEl.Children(func() { txtEl, overflowed = studioSelectItemRowFaded(item.CaseID, i == report.svgIndex, false) })
				if overflowed {
					design.TooltipVisual(itemEl, item.CaseID)
				} else {
					tooltipOnParentIfTruncated(itemEl, txtEl, item.CaseID, t.Type.Body, pick(i == report.svgIndex, 500, 400))
				}
			}
			if matched == 0 {
				studioSelectNoMatch(q, len(outputs))
			}
		})
	})
}

func (s *viewState) reportSVGStage(report *reportViewState, item core.ReportSVGOutput, validSVG bool) {
	t := design.TokensOf()
	if !validSVG {
		report.releaseSVGStage()
		design.ApplyMaterial(ui.Box().Key("report-svg-stage").Style(style.Width(style.Fill), style.Height(svgStageHeight), style.Align(style.Center), style.Justify(style.Center), style.Padding(t.Space.Inset.Surface)), design.MaterialSunken).Children(func() {
			compactNotice(design.StateWarning, svgStatusMessage(item.Status))
		})
		return
	}
	if s.ensureSVGStage(report, item) {
		ui.Box().Key("report-svg-stage").Style(style.Width(style.Fill), style.Height(svgStageHeight), style.Background(style.Hex("#ffffff")), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault), style.Radius(t.Radius.Inset), style.Overflow(style.Clip)).Children(func() {
			ui.WebView(report.svgStage.native()).Key("report-svg-webview").Style(style.Width(style.Fill), style.Height(svgStageHeight), style.Radius(t.Radius.Inset)).Label(trf("reports.svg.stage_aria", "case_id", item.CaseID))
		})
		return
	}
	design.ApplyMaterial(ui.Box().Key("report-svg-stage").Style(style.Width(style.Fill), style.Height(svgStageHeight), style.Align(style.Center), style.Justify(style.Center), style.Padding(t.Space.Inset.Surface)), design.MaterialSunken).Children(func() {
		infoBanner(tr("reports.svg.webview_unavailable"))
	})
}

type svgSourceScrollKey struct {
	key string
}

func reportSVGSourceFold(runID string, item core.ReportSVGOutput, validSVG bool) {
	t := design.TokensOf()
	collapseReveal("report-svg-source-wrap", validSVG, 0, func() {
		design.FoldKeyed("svg-source-"+runID+"-"+item.CaseID, tr("reports.svg.source_fold"), func() {
			scrollKey := "report-svg-source-scroll-" + runID + "-" + item.CaseID
			frame := design.ApplyMaterial(ui.Column().Key("svg-src-frame-"+runID+"-"+item.CaseID).Style(style.Width(style.Fill), style.MinWidth(0), style.MaxHeight(260), style.Overflow(style.Clip)), design.MaterialSunken)
			var st *ui.ScrollState
			if slot := pageWindowState(svgSourceScrollKey{key: scrollKey}, ui.NewScrollState); slot != nil {
				st = *slot
			}
			if st == nil {
				st = ui.NewScrollState()
			}
			frame.Children(func() {
				sc := design.ScrollView(design.ScrollViewOptions{Axes: design.ScrollBoth}).Key(scrollKey).Style(
					style.Width(style.Fill),
					style.MinWidth(0),
					style.MaxHeight(260),
					style.Dynamic(func() style.Attr {
						_ = frame.Size().Get()
						padR := pick(st.MaxY() > 0.5, scrollbarGutter, float32(0))
						padB := pick(st.MaxX() > 0.5, scrollbarGutter, float32(0))
						return style.BorderWidth(style.Pad(0, padR, padB, 0))
					}),
					style.BorderColor(style.Transparent),
				).TrackScroll(st).Scrollbars(false)
				sc.Children(func() {
					ui.Column().Style(style.Padding(t.Space.Inset.NestedX, t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.NestedX)).Children(func() {
						ui.Text(*item.SVG).Style(style.Font("monospace"), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.NoWrap(true)).Selectable()
					})
				})
				design.RenderOverlayScrollbars(frame, sc, design.OverlayScrollbarOptions{
					Key:          scrollKey,
					Scroll:       st,
					Vertical:     true,
					Horizontal:   true,
					HitZoneWidth: scrollbarGutter,
					SurfaceColor: t.Color.Sunken,
				})
			})
		})
	})
}

func svgStatusKind(status string) design.StateKind {
	return pick(status == "ok", design.StateSuccess, design.StateWarning)
}

func svgItemHeader(run core.ReportRun, outputs []core.ReportSVGOutput, index int) {
	t, item := design.TokensOf(), outputs[index]
	hWrapCenter(t.Space.Rel.Tight, func() {
		truncText(item.CaseID, t.Type.Body, 700, t.Color.FgPrimary, true)
		smBadge(svgStatusLabel(item.Status), svgStatusKind(item.Status), badgeSoft)
		ui.Box().Style(style.Grow(1))
		meta := trf("reports.svg.meta_bytes", "bytes", item.Bytes)
		if latency := svgCaseLatencyMS(run, outputs, index); latency != nil {
			meta += " · " + trf("reports.svg.meta_latency", "latency", reportScaled(latency, 1000, "s"))
		}
		captionNum(meta).Style(style.SingleLine(true))
	}).Style(style.Width(style.Fill))
}

func svgStatusLabel(status string) string {
	if msg, ok := l10nLookupPrefix(design.ContextLocale(), "reports.svg.status.", status); ok {
		return msg
	}
	return reportText(status)
}

func svgStatusMessage(status string) string {
	if msg, ok := l10nLookupPrefix(design.ContextLocale(), "reports.svg.message.", status); ok {
		return msg
	}
	return tr("reports.svg.message.not_found")
}
