package pages

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/icons/kubai"
)

func renderModelSourceLogo(c *ui.Context, rawURL, sourceLabel string, size float32, fallbackTint ui.Color) {
	hint := strings.ToLower(strings.TrimSpace(rawURL + " " + sourceLabel))
	switch {
	case strings.Contains(hint, "huggingface"):
		ui.Image(c, svgBrandHuggingFace).Size(size, size).Shrink(0)
	case strings.Contains(hint, "modelscope"):
		ui.Image(c, svgBrandModelScope).Size(size, size).Shrink(0)
	default:
		components.Icon(c, kubai.Globe).Size(size, size).Shrink(0).TextColor(fallbackTint)
	}
}

func brandIconTileBg(c *ui.Context) ui.Color {
	t := tokens(c)
	if c.Theme().Dark {
		return t.Color.Elevated
	}
	return t.Color.Sunken
}

func brandIconBox(c *ui.Context, size, radius float32, render func()) {
	t := tokens(c)
	if radius <= 0 {
		radius = t.Radius.SM
	}
	ui.Box(c).Size(size, size).Radius(radius).Shrink(0).
		Background(brandIconTileBg(c)).Border(1, t.Color.BorderSubtle).
		AlignItems(ui.Center).Justify(ui.Center).Children(render)
}

func modelIconBox(c *ui.Context, modelName string, size, radius float32) {
	brandIconBox(c, size, radius, func() { renderBrandModelIcon(c, modelName, size*0.64) })
}

func engineIconKind(name string) stateKind {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch {
	case hasAnySubstring(lower, "polystrata", "strata"):
		return stateSuccess
	case strings.Contains(lower, "omlx"):
		return stateActive
	case strings.Contains(lower, "mlx"):
		return stateActive
	case strings.Contains(lower, "llama"):
		return stateInfo
	default:
		return stateNeutral
	}
}

func engineIconBox(c *ui.Context, name string, size, radius float32) {
	brandIconBox(c, size, radius, func() { renderBrandEngineIcon(c, name, size*0.62, tokens(c).Color.FgPrimary) })
}

func enginePillWithHint(c *ui.Context, label, hint string) {
	if strings.TrimSpace(hint) == "" {
		hint = label
	}
	engineBadge(c, label, hint, engineIconKind(hint), 400)
}

func engineBadge(c *ui.Context, label, hint string, kind stateKind, weight int) ui.Element {
	t := tokens(c)
	scale := stateScale(c, kind)
	fontSize := c.Theme().Rem(.86)
	pill := ui.Row(c).Shrink(0).MaxWidthPercent(100).MinWidth(0).AlignSelf(ui.Center).AlignItems(ui.Center).MinHeight(22).Gap(t.Space.Rel.Atomic).
		Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).Radius(t.Radius.Full).Background(scale.SubtleBg).
		Border(1, pick(c.Preferences().HighContrast, scale.Border, ui.Color{})).Label(label)
	var txtEl ui.Element
	pill.Children(func() {
		renderBrandEngineIcon(c, hint, 12, scale.Fg)
		txtEl = ui.Text(c, label).FontSize(fontSize).FontWeight(weight).FontFeatures("tnum").TextColor(scale.Fg).MinWidth(0).SingleLine().TruncateMiddle()
	})
	tooltipOnParentIfTruncated(c, pill, txtEl, label, fontSize, weight)
	return pill
}

func (s *viewState) modelIconHint(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	base := displayName(trimmed)
	for _, m := range s.activeRegistry().Models {
		if m.Name == trimmed || modelLabel(m) == trimmed || (base != "" && m.Name == base) {
			return trimmed + " " + m.Name + " " + displayName(m.Path) + " " + m.Architecture
		}
	}
	return trimmed
}

func (s *viewState) engineIconHint(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	for _, e := range s.activeRegistry().Engines {
		if e.Name == trimmed {
			return engineFamilyTitle(e.Family, e.Name) + " " + e.Family + " " + trimmed
		}
	}
	return trimmed
}

func (s *viewState) enginePill(c *ui.Context, name string) {
	enginePillWithHint(c, name, s.engineIconHint(name))
}

func inlineBadge(c *ui.Context, label string, kind stateKind, opts badgeOptions) ui.Element {
	return badge(c, label, kind, opts).AlignSelf(ui.Center)
}

func inlineButton(c *ui.Context, variant components.ButtonVariant, label string) ui.Element {
	return sizedButton(c, variant, sizeSM, label).AlignSelf(ui.Center)
}

func chevronBox(c *ui.Context, expanded bool) {
	t := tokens(c)
	chev := kubai.ChevronRight
	if expanded {
		chev = kubai.ChevronDown
	}
	ui.Box(c).Size(20, 20).Shrink(0).AlignSelf(ui.Center).
		AlignItems(ui.Center).Justify(ui.Center).Children(func() {
		components.Icon(c, chev).Size(14, 14).TextColor(t.Color.FgSecondary)
	})
}

func sidebarIconSlot(c *ui.Context, fn func()) {
	ui.Box(c).Size(16, 16).Shrink(0).AlignSelf(ui.Center).
		AlignItems(ui.Center).Justify(ui.Center).Children(fn)
}

func compactCard(c *ui.Context, el ui.Element, pad float32) (ui.Element, float32) {
	t := tokens(c)
	outer := t.Radius.LG
	return applyMaterial(c, el.Padding(pad), materialCard).Radius(outer), concentricRadius(outer, pad)
}
