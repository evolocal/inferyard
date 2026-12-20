package pages

import (
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/icons/kubai"
)

func renderModelSourceLogo(rawURL, sourceLabel string, size float32, fallbackTint style.Color) {
	hint := strings.ToLower(strings.TrimSpace(rawURL + " " + sourceLabel))
	switch {
	case strings.Contains(hint, "huggingface"):
		ui.Image(svgBrandHuggingFace.get()).Style(style.Width(size), style.Height(size), style.NoShrink(true))
	case strings.Contains(hint, "modelscope"):
		ui.Image(svgBrandModelScope.get()).Style(style.Width(size), style.Height(size), style.NoShrink(true))
	default:
		design.Icon(kubai.Globe).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(fallbackTint))
	}
}

func brandIconTileBg() style.Color {
	c := ui.Current()
	t := design.TokensOf()
	if c != nil && c.Theme().Dark {
		return t.Color.Elevated
	}
	return t.Color.Sunken
}

func brandIconBox(size, radius float32, render func()) {
	t := design.TokensOf()
	if radius <= 0 {
		radius = t.Radius.SM
	}
	ui.Box().Style(
		style.Width(size),
		style.Height(size),
		style.Radius(radius),
		style.NoShrink(true),
		style.Background(brandIconTileBg),
		style.BorderWidth(1),
		style.BorderColor(func() style.Color { return design.TokensOf().Color.BorderSubtle }),
		style.Align(style.Center),
		style.Justify(style.Center),
	).Children(render)
}

func modelIconBox(modelName string, size, radius float32) {
	brandIconBox(size, radius, func() { renderBrandModelIcon(modelName, size*0.64) })
}

func engineIconKind(name string) design.StateKind {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch {
	case hasAnySubstring(lower, "polystrata", "strata"):
		return design.StateSuccess
	case strings.Contains(lower, "omlx"):
		return design.StateActive
	case strings.Contains(lower, "mlx"):
		return design.StateActive
	case strings.Contains(lower, "llama"):
		return design.StateInfo
	default:
		return design.StateNeutral
	}
}

func engineIconBox(name string, size, radius float32) {
	brandIconBox(size, radius, func() { renderBrandEngineIcon(name, size*0.62, design.TokensOf().Color.FgPrimary) })
}

func enginePillWithHint(label, hint string) {
	if strings.TrimSpace(hint) == "" {
		hint = label
	}
	engineBadge(label, hint, engineIconKind(hint), 400)
}

func engineBadge(label, hint string, kind design.StateKind, weight int) ui.Element {
	c := ui.Current()
	t := design.TokensOf()
	scale := design.StateScale(kind)
	fontSize := ui.Untrack(c.Theme).Rem(.86)
	borderColor := func() style.Color {
		if c != nil && c.Preferences().HighContrast {
			return design.StateScale(kind).Border
		}
		return style.Transparent
	}
	pill := ui.Row().Style(
		style.NoShrink(true),
		style.MaxWidth(style.Percent(100)),
		style.MinWidth(0),
		style.AlignSelf(style.Center),
		style.Align(style.Center),
		style.MinHeight(22),
		style.Gap(t.Space.Rel.Atomic),
		style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY),
		style.Radius(t.Radius.Full),
		style.Background(func() style.Color { return design.StateScale(kind).SubtleBg }),
		style.BorderWidth(1),
		style.BorderColor(borderColor),
	).Label(label)
	var txtEl ui.Element
	pill.Children(func() {
		renderBrandEngineIcon(hint, 12, scale.Fg)
		txtEl = ui.Text(label).Style(
			style.FontSize(func() float32 { return c.Theme().Rem(.86) }),
			style.FontWeight(style.Weight(weight)),
			style.FontFeatures("tnum"),
			style.TextColor(func() style.Color { return design.StateScale(kind).Fg }),
			style.MinWidth(0),
			style.SingleLine(true),
		).TruncateMiddle()
	})
	tooltipOnParentIfTruncated(pill, txtEl, label, fontSize, weight)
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

func (s *viewState) enginePill(name string) {
	enginePillWithHint(name, s.engineIconHint(name))
}

func inlineBadge(label string, kind design.StateKind, opts badgeOptions) ui.Element {
	return badge(label, kind, opts).Style(style.AlignSelf(style.Center))
}

func inlineButton(variant design.ButtonVariant, label string) ui.Element {
	return sizedButton(variant, design.SizeSM, label).Style(style.AlignSelf(style.Center))
}

func chevronBox(expanded bool) {
	chev := kubai.ChevronRight
	if expanded {
		chev = kubai.ChevronDown
	}
	ui.Box().Style(style.Width(20), style.Height(20), style.NoShrink(true), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
		design.Icon(chev).Style(style.Width(14), style.Height(14), style.TextColor(func() style.Color { return design.TokensOf().Color.FgSecondary }))
	})
}

func sidebarIconSlot(fn func()) {
	ui.Box().Style(style.Width(16), style.Height(16), style.NoShrink(true), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center)).Children(fn)
}

func compactCard(el ui.Element, pad float32) (ui.Element, float32) {
	t := design.TokensOf()
	outer := t.Radius.LG
	return design.ApplyMaterial(el.Style(style.Padding(pad)), design.MaterialCard).Style(style.Radius(outer)), design.ConcentricRadius(outer, pad)
}
