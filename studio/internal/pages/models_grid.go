package pages

import (
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func inferModelQuantBadge(name string) string {
	tag, ok := mdlFind(mdlQuantTags, func(t string) bool { return strings.Contains(strings.ToUpper(name), t) })
	if !ok {
		return ""
	}
	switch tag {
	case "2BIT", "2-BIT":
		return "2-bit"
	case "3BIT", "3-BIT":
		return "3-bit"
	case "4BIT", "4-BIT":
		return "4-bit"
	case "6BIT", "6-BIT":
		return "6-bit"
	case "8BIT", "8-BIT":
		return "8-bit"
	default:
		return tag
	}
}

func modelCardGridColumns(n int) int {
	if n <= 0 {
		return 1
	}
	gap := float32(12)
	if safeCurrentContext() != nil {
		gap = design.TokensOf().Space.Rel.Group
	}
	availW := centeredInnerWidth(estimatedContentWidth(), layoutMaxAdaptiveGrid)
	return adaptiveGridColumns(availW, modelCardMinWidth, gap, 3)
}

func modelCardShellLabeled(key, ariaLabel string, sel bool, body func()) ui.Element {
	dk, t := ui.Current().Theme().Dark, design.TokensOf()
	c := t.Color
	box := ui.Column().Key(key).Style(fillMin0, sy.Gap(t.Space.Rel.Group), sy.Padding(t.Card.PaddingY, t.Card.PaddingX), sy.Radius(t.Radius.Surface), sy.Background(pick(sel && dk, c.Elevated, c.Surface)), styleIf(sel, border1(c.BorderStrong)), styleIf(!sel, border1(c.BorderSubtle), sy.Hover(sy.BorderColor(c.BorderStrong), styleIf(dk, sy.Background(c.Elevated)))))
	mdlWhen(ariaLabel != "", func() { box.Role(ui.RoleGroup).Label(ariaLabel) })
	return withCardInnerWidth(box, t.Card.PaddingX, body)
}

func modelGridCardShell(key, ariaLabel string, sel bool, body func()) ui.Element {
	dk, hc, t := ui.Current().Theme().Dark, currentPreferences().HighContrast, design.TokensOf()
	c, in := t.Color, t.Space.Inset
	box := ui.Column().Key(key).Group().Style(
		fillMin0,
		sy.Gap(t.Space.Rel.Section),
		sy.Padding(in.Surface),
		sy.Radius(t.Radius.Surface),
		sy.Background(pick(sel && dk, c.Elevated, c.Surface)),
		styleIf(sel, border1(c.BorderStrong)),
		styleIf(!sel, border1(pick(hc, c.BorderDefault, c.BorderSubtle)), sy.Hover(sy.BorderColor(c.BorderStrong), styleIf(dk, sy.Background(c.Elevated)))),
	)
	mdlWhen(ariaLabel != "", func() { box.Role(ui.RoleGroup).Label(ariaLabel) })
	return withCardInnerWidth(box, in.Surface, body)
}

func (s *viewState) modelCardHomepageButtons(title string, links []modelHomepageLink) {
	mdlWhen(len(links) > 0, func() {
		t := design.TokensOf()
		tipRow(t.Space.Rel.Atomic, func() {
			for _, l := range links {
				if u, src := l.URL, l.SourceLabel; u != "" {
					lbl := pick(src != "", trf("models.card.homepage_source_label", "source", src, "name", title), trf("models.card.homepage_label", "name", title))
					btn := ui.Box().Style(sy.Width(t.Control.SM), sy.Height(t.Control.SM), noShrink, centerXY, sy.Radius(t.Radius.SM)).Key("homepage-" + src + "-" + u).Role(ui.RoleButton).Focusable().Label(lbl)
					mdlTipVis(mdlHoverBg(btn, sy.Transparent).Children(func() { renderModelSourceLogo(u, src, 15, t.Color.FgSecondary) }).OnClick(s.withNotify(func() { s.openDownloadURL(title, u) })), lbl+"\n"+u)
				}
			}
		}, noShrink, sy.Height(t.Control.SM))
	})
}

func renderModelCardGrid(key string, _ int, buildCards func()) {
	t := design.TokensOf()
	layoutAdaptiveGridKeyed(key, modelCardMinWidth, 3, t.Space.Rel.Group, func(int) {
		emitIf(buildCards != nil, buildCards)
	}).Key(key + "-slot")
}

func modelCardSearchControl(key string, query *string, ph string) ui.Element {
	t, availW := design.TokensOf(), estimatedContentWidth()
	in, c, phW := t.Space.Inset, t.Color, cachedMeasureTextWidth(ph, t.Type.Body, 0, false)
	targetW := max(float32(236), min(float32(340), phW+72))
	host := ui.Box().Style(sy.Width(targetW), mdlFullW, mdlNoShr).Key(key)
	hostW := min(containerWidth(host, pick(availW > 0 && availW < targetW, availW, targetW)), pick(availW > 0, availW, float32(1e9)))
	return host.Children(func() {
		sig, clrL := bindSignal(query, false), tr("models.search.clear")
		clrQ, boxS := func() { *query = ""; sig.Set(""); notifyActiveView() }, sy.Of(mdlFill, sy.Padding(in.ControlY, t.Space.Scale.S8, in.ControlY, t.Space.Scale.S9))
		studioTextBox(query, design.TextBoxOptions{Placeholder: pick(hostW > 0 && phW+70 > hostW, tr("common.select.search_placeholder"), ph), LeadingIcon: remixicon.Search(), OnSubmit: notifyActiveView}).Style(boxS).Label(ph).OnShortcut(0, ui.KeyEscape, func() { mdlWhen(sig.Peek() != "", clrQ) })
		clrS, xBtn := sy.Of(sy.Position(sy.Absolute), sy.Top(0), sy.Bottom(0), sy.Right(t.Space.Rel.Tight), sy.Justify(sy.Center)), func() {
			mdlHoverXBtn(key+"-clear", clrL+" · "+ph, clrL, t.Control.XS, 12, c.Sunken, c.FgSecondary, false, clrQ)
		}
		ui.Show(func() bool { return mdlTrim(sig.Get()) != "" }, func() { rowOf(0, xBtn, clrS).PassThrough(true) })
	})
}

func modelCardSearchNoMatch(onClear func()) {
	emptyGuideCard(emptyGuideOptions{Icon: remixicon.FileSearch, Title: tr("models.search.no_match_title"), Description: tr("models.search.no_match_desc"), Surface: emptySunken, Action: func() { mdlWhen(onClear != nil, func() { ghostButton(tr("models.search.clear")).OnClick(onClear) }) }})
}
