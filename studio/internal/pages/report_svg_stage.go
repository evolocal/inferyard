package pages

import (
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
)

const (
	svgStageHeight, svgStageMaxHTML = 420, 1024 * 1024
	svgNamespaceURI                 = "http://www.w3.org/2000/svg"
	svgStageFrameHead               = `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src data:; style-src 'unsafe-inline';"><style>html,body{margin:0;padding:0;width:100%;height:100%;overflow:hidden;`
	svgStageFrameBody               = `display:flex;align-items:center;justify-content:center;}img{display:block;max-width:100%;max-height:100%;width:auto;height:auto;object-fit:contain;}</style></head><body><img src="data:image/svg+xml;base64,`
	svgStageFrameSuffix             = `" alt=""></body></html>`
)

var (
	svgLeadingProlog = regexp.MustCompile(`^(?:\s+|<\?[\s\S]*?\?>|<!--[\s\S]*?-->)*`)
	svgRootAttrRe    = regexp.MustCompile(`([A-Za-z_:][\w:.-]*)\s*=\s*("[^"]*"|'[^']*')`)
	svgPaintAttrRe   = regexp.MustCompile(`(?i)(?:fill|stroke)\s*[:=]\s*["']?([^"';\s>]+)`)
	svgAnyTagRe      = regexp.MustCompile(`(?i)<(/?)([a-z][\w:-]*)([^>]*)>`)
	svgFillAttrRe    = regexp.MustCompile(`(?i)\bfill\s*=\s*["']([^"']*)["']`)
	svgStyleFillRe   = regexp.MustCompile(`(?i)\bfill\s*:\s*([^;"'\s>]+)`)
)

const (
	svgStageBgCheckerboard svgStageBackground = "checkerboard"
	svgStageBgLight        svgStageBackground = "light"
	svgStageBgDark         svgStageBackground = "dark"
)

type (
	svgStageBackground string
	svgStageView       interface {
		loadHTML(html string)
		native() ui.NativeWebView
		destroy()
	}
	mygoSVGStage struct{ view *mygo.WebView }
)

func (b svgStageBackground) normalized() svgStageBackground {
	switch b {
	case svgStageBgLight, svgStageBgDark:
		return b
	default:
		return svgStageBgCheckerboard
	}
}
func svgCSSColor(c s.Color) string { return fmt.Sprintf("rgb(%d,%d,%d)", c.R, c.G, c.B) }
func svgStageCheckerTiles(dark bool) (s.Color, s.Color) {
	p := design.PaletteFor(dark)
	if dark {
		return p.Surface.Mix(p.SurfacePressed, 0.55), p.BorderSubtle.Mix(p.BorderStrong, 0.35)
	}
	return p.Surface.Mix(p.Border, 0.95), p.BorderStrong.Mix(p.Text, 0.05)
}
func svgStageBackdropColor(bg svgStageBackground, dark bool) s.Color {
	switch bg.normalized() {
	case svgStageBgLight:
		return design.PaletteFor(false).Background
	case svgStageBgDark:
		return design.PaletteFor(true).Background
	default:
		base, _ := svgStageCheckerTiles(dark)
		return base
	}
}
func svgStageCanvasCSS(bg svgStageBackground, dark bool) string {
	switch bg.normalized() {
	case svgStageBgLight, svgStageBgDark:
		return "background:" + svgCSSColor(svgStageBackdropColor(bg, dark)) + ";"
	default:
		base, tile := svgStageCheckerTiles(dark)
		b, t := svgCSSColor(base), svgCSSColor(tile)
		return "background-color:" + b + ";background-image:conic-gradient(" + t + " 0 25%," + b + " 0 50%," + t + " 0 75%," + b + " 0);background-size:16px 16px;"
	}
}
func svgStageWebViewBackground(bg svgStageBackground, dark bool) string {
	c := svgStageBackdropColor(bg, dark)
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}
func svgStageDarkTheme() (dark bool) {
	defer func() { _ = recover() }()
	return ui.Current().Theme().Dark
}
func svgBackgroundOptions() []design.NativeSelectOption[svgStageBackground] {
	return []design.NativeSelectOption[svgStageBackground]{
		{Value: svgStageBgCheckerboard, Label: tr("reports.svg.background.checker")},
		{Value: svgStageBgLight, Label: tr("reports.svg.background.light")},
		{Value: svgStageBgDark, Label: tr("reports.svg.background.dark")},
	}
}
func svgStageToolbar(rep *reportViewState) {
	t := design.TokensOf()
	hWrap(t.Space.Rel.Tight, func() {
		secondaryCaption(tr("reports.svg.background.label"))
		ui.Spacer()
		segmentedControl(tr("reports.svg.background.label"), &rep.svgBg, svgBackgroundOptions())
	})
}
func svgColorLuminance(raw string) (float64, bool) {
	v := strings.Trim(strings.ToLower(strings.TrimSpace(raw)), `"'`)
	switch v {
	case "white":
		return 1, true
	case "black":
		return 0, true
	}
	if strings.HasPrefix(v, "#") {
		h := v[1:]
		if len(h) == 3 || len(h) == 4 {
			h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
		}
		if len(h) < 6 {
			return 0, false
		}
		r, err1 := strconv.ParseUint(h[0:2], 16, 8)
		g, err2 := strconv.ParseUint(h[2:4], 16, 8)
		b, err3 := strconv.ParseUint(h[4:6], 16, 8)
		if err1 != nil || err2 != nil || err3 != nil {
			return 0, false
		}
		return (0.2126*float64(r) + 0.7152*float64(g) + 0.0722*float64(b)) / 255, true
	}
	if strings.HasPrefix(v, "rgb(") && strings.HasSuffix(v, ")") {
		parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(v, "rgb("), ")"), ",")
		if len(parts) == 3 {
			vals := [3]float64{}
			for i, p := range parts {
				n, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
				if err != nil {
					return 0, false
				}
				vals[i] = n
			}
			return (0.2126*vals[0] + 0.7152*vals[1] + 0.0722*vals[2]) / 255, true
		}
	}
	return 0, false
}
func svgFillValue(attrs string) (string, bool) {
	if m := svgFillAttrRe.FindStringSubmatch(attrs); m != nil {
		return strings.TrimSpace(m[1]), true
	}
	if m := svgStyleFillRe.FindStringSubmatch(attrs); m != nil {
		return strings.TrimSpace(m[1]), true
	}
	return "", false
}
func svgIsLightOnly(svg string) bool {
	if svg == "" {
		return false
	}
	light, dark := false, false
	for _, m := range svgPaintAttrRe.FindAllStringSubmatch(svg, -1) {
		lum, ok := svgColorLuminance(m[1])
		if !ok {
			continue
		}
		if lum >= 0.86 {
			light = true
		} else if lum <= 0.32 {
			dark = true
		}
	}
	stack := []string{}
	for _, m := range svgAnyTagRe.FindAllStringSubmatch(svg, -1) {
		closing, tag, attrs := m[1] == "/", strings.ToLower(m[2]), m[3]
		selfClose := strings.HasSuffix(strings.TrimSpace(attrs), "/")
		inherited := ""
		if len(stack) > 0 {
			inherited = stack[len(stack)-1]
		}
		if closing {
			if (tag == "g" || tag == "svg") && len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		if tag == "g" || tag == "svg" {
			if v, ok := svgFillValue(attrs); ok {
				inherited = v
			}
			if !selfClose {
				stack = append(stack, inherited)
			}
			continue
		}
		if !slices.Contains([]string{"rect", "circle", "ellipse", "polygon", "path", "text"}, tag) {
			continue
		}
		fill, ok := svgFillValue(attrs)
		if !ok {
			fill = inherited
		}
		v := strings.ToLower(strings.TrimSpace(fill))
		if v == "" {
			v = "black"
		}
		if v == "none" || v == "transparent" {
			continue
		}
		lum, known := svgColorLuminance(v)
		if !known {
			continue
		}
		if lum <= 0.32 {
			dark = true
		} else if lum >= 0.86 {
			light = true
		}
	}
	return light && !dark
}
func (m *mygoSVGStage) ok() bool                 { return m.view != nil && !m.view.IsDestroyed() }
func (m *mygoSVGStage) loadHTML(h string)        { rptWhen(m.ok(), func() { m.view.Page().LoadHTML(h, "") }) }
func (m *mygoSVGStage) native() ui.NativeWebView { return pick(m.ok(), ui.NativeWebView(m.view), nil) }
func (m *mygoSVGStage) destroy()                 { rptWhen(m.ok(), func() { m.view.Destroy() }); m.view = nil }
func ensureSVGNamespace(svg string) (string, bool) {
	off := pick(strings.HasPrefix(svg, "\ufeff"), len("\ufeff"), 0)
	body, dec := svg[off:], xml.NewDecoder(strings.NewReader(svg[off:]))
	dec.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) { return input, nil }
	var root xml.StartElement
	for found := false; !found; {
		tok, err := dec.Token()
		if err != nil {
			return pick(err == io.EOF, "", svg), err != io.EOF
		}
		root, found = tok.(xml.StartElement)
	}
	if root.Name.Local != "svg" || (root.Name.Space != "" && root.Name.Space != svgNamespaceURI) {
		return "", false
	}
	pos, end, q := off+svgLeadingProlog.FindStringIndex(body)[1], -1, byte(0)
	if root.Name.Space == svgNamespaceURI || !strings.HasPrefix(svg[pos:], "<svg") || pos+4 >= len(svg) || !strings.ContainsRune(">/ \t\n\r", rune(svg[pos+4])) {
		return svg, true
	}
	for i := pos + 4; i < len(svg) && end < 0; i++ {
		ch := svg[i]
		q, end = pick(q != 0, pick(ch == q, byte(0), q), pick(ch == '\'' || ch == '"', ch, q)), pick(q == 0 && ch == '>', i, end)
	}
	if end < 0 {
		return svg, true
	}
	attrs := svg[pos+4 : end]
	ms := svgRootAttrRe.FindAllStringSubmatchIndex(attrs, -1)
	if k := slices.IndexFunc(ms, func(m []int) bool { return attrs[m[2]:m[3]] == "xmlns" }); k >= 0 {
		return svg[:pos+4+ms[k][4]+1] + svgNamespaceURI + svg[pos+4+ms[k][5]-1:], true
	}
	return svg[:pos+4] + ` xmlns="` + svgNamespaceURI + `"` + svg[pos+4:], true
}
func buildSVGPreviewHTML(svg string) (string, bool) {
	return buildSVGPreviewHTMLWithTheme(svg, svgStageBgCheckerboard, false)
}
func buildSVGPreviewHTMLWithBackground(svg string, bg svgStageBackground) (string, bool) {
	return buildSVGPreviewHTMLWithTheme(svg, bg, false)
}
func buildSVGPreviewHTMLWithTheme(svg string, bg svgStageBackground, dark bool) (string, bool) {
	r, ok := pick(len(svg) > 0 && len(svg) <= inferyard.StudioMaxSVGBytes, func() (string, bool) { return ensureSVGNamespace(svg) }, func() (string, bool) { return "", false })()
	doc := pick(ok, svgStageFrameHead+svgStageCanvasCSS(bg, dark)+svgStageFrameBody+base64.StdEncoding.EncodeToString([]byte(r))+svgStageFrameSuffix, "")
	return doc, ok && len(doc) <= svgStageMaxHTML
}
func (v *viewState) createSVGStage(bg svgStageBackground, dark bool) (svgStageView, error) {
	if v.newSVGStage != nil || v.win == nil {
		return pick(v.newSVGStage != nil, v.newSVGStage, func() (svgStageView, error) { return nil, errors.New("window unavailable") })()
	}
	w, err := v.win.NewWebView(mygo.WebViewOptions{BackgroundColor: svgStageWebViewBackground(bg, dark), ScrollToContainer: true, Page: mygo.PageOptions{Untrusted: true}})
	return pick(err == nil, svgStageView(&mygoSVGStage{view: w}), nil), err
}
func (v *viewState) ensureSVGStage(rep *reportViewState, item core.ReportSVGOutput) bool {
	bg, dark := rep.svgBg.normalized(), svgStageDarkTheme()
	key, valid := rptPtr(item.SVG), item.Status == "ok" && item.SVG != nil
	cacheKey := key + "\x00" + string(bg) + "\x00" + pick(dark, "dark", "light")
	if valid && rep.svgLoadedKey == cacheKey {
		return rep.svgStage != nil
	}
	doc, ok := pick(valid, func() (string, bool) { return buildSVGPreviewHTMLWithTheme(key, bg, dark) }, func() (string, bool) { return "", false })()
	if !ok {
		rep.releaseSVGStage()
		return false
	}
	if rep.svgStage == nil {
		st, err := pick(rep.svgStageErr, func() (svgStageView, error) { return nil, errors.New("") }, func() (svgStageView, error) { return v.createSVGStage(bg, dark) })()
		if err != nil {
			rep.svgStageErr, rep.svgLoadedKey = true, cacheKey
			return false
		}
		rep.svgStage = st
	}
	rep.svgLoadedKey = cacheKey
	rep.svgStage.loadHTML(doc)
	return true
}
