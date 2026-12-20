package pages

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type appearanceOption struct {
	value    string
	labelKey string
	icon     func() *ui.SVG
}

var appearanceOptions = []appearanceOption{
	{value: core.ThemeSystem, labelKey: "common.follow_system", icon: remixicon.Monitor},
	{value: core.ThemeLight, labelKey: "common.theme.light", icon: remixicon.Sun},
	{value: core.ThemeDark, labelKey: "common.theme.dark", icon: remixicon.Moon},
}

func themeFromSettings(v core.SettingsResponse) string {
	return effectiveSettingValue(v.Effective.Theme, v.Settings.Theme, normalizeThemeMode)
}

func accentFromSettings(v core.SettingsResponse) string {
	return effectiveSettingValue(v.Effective.Accent, v.Settings.Accent, core.NormalizeAccent)
}

func (s *viewState) syncNativeThemeIfNeeded() {
	mode := normalizeThemeMode(s.themeMode)
	if s.appliedThemeMode == mode {
		return
	}
	if s.applyNativeTheme != nil {
		s.appliedThemeMode = mode
		s.applyNativeTheme(mode)
		return
	}
	if s.win == nil {
		return
	}
	s.appliedThemeMode = mode
	syncNativeTheme(mode)
}

func (s *viewState) themeFor() *ui.Theme {
	design.SetWindowAccent(s.accentMode)
	design.SetWindowFontSize(s.fontSizeMode)
	design.SetDefaultAccent(s.accentMode)
	setActiveFontSize(s.fontSizeMode)
	s.syncNativeThemeIfNeeded()
	return resolveStudioTheme(s.themeMode)
}

func (s *viewState) loadThemeSettings(v core.SettingsResponse) {
	s.loadAccentSettings(v)
	s.loadFontSizeSettings(v)
	if !s.themePersist.saving {
		s.themeMode = themeFromSettings(v)
		s.syncNativeThemeIfNeeded()
	}
}

func (s *viewState) loadAccentSettings(v core.SettingsResponse) {
	if !s.accentPersist.saving {
		s.accentMode = accentFromSettings(v)
		design.SetDefaultAccent(s.accentMode)
	}
}

func (s *viewState) appearanceSettingRows() {
	t := design.TokensOf()
	selected, idx := normalizeThemeMode(s.themeMode), 0
	for i, opt := range appearanceOptions {
		if opt.value == selected {
			idx = i
			break
		}
	}

	vStack(t.Space.Rel.Group, func() {
		hRow(t.Space.Rel.Tight, func() {
			ui.Text(tr("common.appearance")).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			if selected == core.ThemeSystem {
				secondaryCaption(tr(pick(currentTheme().Dark, "settings.appearance.current_dark", "settings.appearance.current_light"))).Style(style.SingleLine(true))
			}
		})

		idxSig := ui.NewSignal(idx)
		watchChanges(idxSig.Get, func(next, _ int) {
			if next >= 0 && next < len(appearanceOptions) {
				s.changeThemeMode(appearanceOptions[next].value)
				s.notify()
			}
		})
		seg := ui.SegmentedBase(idxSig)
		trackW := containerWidth(seg.Group, 0)
		estTileW := max(float32(80), (trackW-t.Space.Rel.Group*float32(max(0, len(appearanceOptions)-1)))/float32(max(1, len(appearanceOptions))))
		seg.Group.Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group), style.Align(style.Stretch)).Label(tr("settings.appearance.mode_label")).
			Children(func() {
				for i, opt := range appearanceOptions {
					s.appearanceOptionTile(seg.Segment(), opt, i == idx, estTileW)
				}
			})

		cardDivider()
		s.accentColorRow()
		cardDivider()
		s.fontSizeRow()
	}).Style(style.MinWidth(0))
}

func (s *viewState) appearanceOptionTile(item ui.Element, opt appearanceOption, active bool, fallbackW float32) {
	t := design.TokensOf()
	optLabel := tr(opt.labelKey)
	bg, border := t.Color.Sunken, pick(currentPreferences().HighContrast, t.Color.BorderDefault, t.Color.BorderSubtle)
	if active {
		bg, border = pick(currentTheme().Dark, t.Color.Elevated, t.Color.Surface), t.Color.Accent
	}

	itemAttrs := []style.Attr{
		style.Grow(1), style.Basis(0), style.MinWidth(0),
		style.Padding(t.Space.Inset.NestedY), style.Radius(t.Radius.Floating), style.Background(bg),
	}
	if !active {
		itemAttrs = append(itemAttrs,
			style.BorderWidth(1), style.BorderColor(border),
			style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderStrong)),
		)
	}
	item.Style(itemAttrs...).Label(optLabel)
	if active {
		applyAccentBorderOverlay(item, t.Color.Accent, t.Radius.Floating)
		design.ApplyShadow(item, t.Elevation.XS)
	}

	tileW := containerWidth(item, fallbackW)
	innerW := tileW - t.Space.Rel.Tight*2
	tightTile := innerW > 0 && innerW < 115
	var labelEl ui.Element
	item.Children(func() {
		vStack(t.Space.Rel.Tight, func() {
			appearancePreviewThumb(opt.value, t.Color.BorderDefault)
			hRow(t.Space.Rel.Tight, func() {
				if !tightTile {
					design.Icon(opt.icon).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(pick(active, t.Color.FgPrimary, t.Color.FgSecondary)))
				}
				labelAttrs := []style.Attr{style.Grow(1), style.MinWidth(0), style.Shrink(1), style.SingleLine(true), style.TextColor(pick(active, t.Color.FgPrimary, t.Color.FgSecondary))}
				if active {
					labelAttrs = append(labelAttrs, style.FontWeight(style.Bold))
				}
				labelEl = ui.Text(optLabel).Style(labelAttrs...)
				checkAttrs := []style.Attr{style.Width(16), style.Height(16), style.NoShrink(true), style.Radius(t.Radius.Full), style.Align(style.Center), style.Justify(style.Center)}
				if active {
					checkAttrs = append(checkAttrs, style.Background(t.Color.Accent))
					ui.Box().Style(checkAttrs...).Children(func() {
						design.Icon(remixicon.Check).Style(style.Width(10), style.Height(10), style.TextColor(t.Color.FgOnAccent))
					})
				} else {
					checkAttrs = append(checkAttrs, style.BorderWidth(1.5), style.BorderColor(t.Color.BorderStrong))
					ui.Box().Style(checkAttrs...)
				}
			}).Style(style.MinWidth(0))
		}).Style(style.MinWidth(0))
	})
	tooltipOnParentIfTruncated(item, labelEl, optLabel, t.Type.Body, pick(active, 700, 400))
}

func appearancePreviewThumb(mode string, frameBorder style.Color) {
	accent := design.AccentFor()
	ui.Box().Style(style.Width(style.Fill), style.Height(72), style.Radius(6)).Draw(func(p *ui.Painter, r ui.Rect) {
		drawThemePreview(p, r, mode, accent, frameBorder)
	})
}

func drawThemePreview(p *ui.Painter, r ui.Rect, mode, accent string, frameBorder style.Color) {
	if r.W <= 2 || r.H <= 2 {
		return
	}
	const thumbRadius float32 = 6
	inner := ui.Rect{X: r.X + 1, Y: r.Y + 1, W: r.W - 2, H: r.H - 2}
	innerRadius := max(1, thumbRadius-1)

	lightPal := design.PaletteForAccent(accent, false)
	darkPal := design.PaletteForAccent(accent, true)
	switch normalizeThemeMode(mode) {
	case core.ThemeLight:
		p.Clip(inner, innerRadius, func() { drawStudioMockup(p, r, lightPal) })
		p.Border(r, lightPal.Border, 1, thumbRadius)
	case core.ThemeDark:
		p.Clip(inner, innerRadius, func() { drawStudioMockup(p, r, darkPal) })
		p.Border(r, darkPal.Border, 1, thumbRadius)
	default:
		mid := r.W / 2
		leftClip := ui.Rect{X: inner.X, Y: inner.Y, W: mid - 1, H: inner.H}
		rightClip := ui.Rect{X: r.X + mid, Y: inner.Y, W: r.W - mid - 1, H: inner.H}
		p.Clip(inner, innerRadius, func() {
			p.Clip(leftClip, 0, func() { drawStudioMockup(p, r, lightPal) })
			p.Clip(rightClip, 0, func() { drawStudioMockup(p, r, darkPal) })
			p.Fill(ui.Rect{X: r.X + mid - 0.5, Y: inner.Y, W: 1, H: inner.H}, frameBorder, 0)
		})
		p.Border(r, frameBorder, 1, thumbRadius)
	}
}

func drawStudioMockup(p *ui.Painter, r ui.Rect, pal design.PaletteColors) {
	p.Fill(r, pal.Background, 0)
	sideW := max(28, r.W*0.24)
	p.Fill(ui.Rect{X: r.X, Y: r.Y, W: sideW, H: r.H}, pal.Sunken, 0)
	p.Fill(ui.Rect{X: r.X + sideW, Y: r.Y, W: 1, H: r.H}, pal.Border, 0)
	for i := range 3 {
		p.Fill(ui.Rect{X: r.X + 7 + float32(i)*6, Y: r.Y + 7, W: 3.5, H: 3.5}, pal.BorderStrong, 1.75)
	}
	navY := r.Y + 17
	p.Fill(ui.Rect{X: r.X + 6, Y: navY, W: sideW - 12, H: 8}, pal.Accent, 3)
	p.Fill(ui.Rect{X: r.X + 6, Y: navY + 13, W: (sideW - 14) * 0.85, H: 4}, pal.BorderStrong, 2)
	p.Fill(ui.Rect{X: r.X + 6, Y: navY + 21, W: (sideW - 14) * 0.70, H: 4}, pal.BorderStrong, 2)

	const pad float32 = 8
	cx, cw := r.X+sideW+1+pad, r.W-sideW-1-2*pad
	if cw <= 16 {
		return
	}
	p.Fill(ui.Rect{X: cx, Y: r.Y + 7, W: min(44, cw*0.32), H: 4.5}, pal.Text.Alpha(.82), 2)

	cardY := r.Y + 16
	const cardH float32 = 24
	cardRect := ui.Rect{X: cx, Y: cardY, W: cw, H: cardH}
	p.Fill(cardRect, pal.Surface, 5)
	p.Border(cardRect, pal.Border, 1, 5)
	p.Fill(ui.Rect{X: cx + 7, Y: cardY + 6, W: cw * 0.42, H: 4}, pal.Text.Alpha(.75), 2)
	p.Fill(ui.Rect{X: cx + 7, Y: cardY + 14, W: cw * 0.56, H: 3}, pal.Muted.Alpha(.55), 1.5)
	p.Fill(ui.Rect{X: cx + cw - 24, Y: cardY + 7, W: 17, H: 10}, pal.Accent, 4)

	kpiY := cardY + cardH + 5
	kpiH, kpiW := r.Y+r.H-pad-kpiY, (cw-6)/2
	if kpiH < 12 || kpiW <= 10 {
		return
	}
	for i, dotColor := range [2]style.Color{pal.Info, pal.Success} {
		kx := cx + float32(i)*(kpiW+6)
		kpiRect := ui.Rect{X: kx, Y: kpiY, W: kpiW, H: kpiH}
		p.Fill(kpiRect, pal.Surface, 4)
		p.Border(kpiRect, pal.Border, 1, 4)
		p.Fill(ui.Rect{X: kx + 6, Y: kpiY + 5, W: 4, H: 4}, dotColor, 2)
		p.Fill(ui.Rect{X: kx + 13, Y: kpiY + 5.5, W: max(8, kpiW*0.38), H: 3}, pal.Muted.Alpha(.55), 1.5)
		p.Fill(ui.Rect{X: kx + 6, Y: kpiY + 12, W: max(12, kpiW*0.52), H: 4}, pal.Text.Alpha(.75), 2)
	}
}

func (s *viewState) accentColorRow() {
	t := design.TokensOf()
	selected := core.NormalizeAccent(s.accentMode)
	spec, dark := design.AccentSpecFor(selected), currentTheme().Dark
	rim := t.Color.FgPrimary.Alpha(pick(dark, float32(.20), float32(.12)))

	hWrap(t.Space.Rel.Tight, func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(140), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			ui.Text(tr("settings.appearance.accent_label")).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
			secondaryCaption(tr(spec.LabelKey))
		})
		chosenSig := ui.NewSignal(selected)
		watchChanges(chosenSig.Get, func(next, _ string) {
			if next != "" {
				s.changeAccentMode(next)
				s.notify()
			}
		})
		design.TooltipGroup(ui.Box(), func() {
			ui.RadioGroup(func() {
				for _, cand := range design.AllAccentSpecs() {
					active := cand.ID == selected
					swatchColor := pick(dark, cand.Dark.Accent, cand.Light.Accent)
					label := tr(cand.LabelKey)
					ringAttrs := []style.Attr{
						style.Width(30), style.Height(30), style.Radius(t.Radius.Full),
						style.Align(style.Center), style.Justify(style.Center), style.BorderWidth(2),
					}
					if active {
						ringAttrs = append(ringAttrs, style.BorderColor(swatchColor), style.Background(t.Color.Surface))
					} else {
						ringAttrs = append(ringAttrs, style.BorderColor(style.Transparent), style.Hover(style.BorderColor(t.Color.BorderStrong)))
					}
					ring := ui.RadioBase(chosenSig, cand.ID).Key("accent-" + cand.ID).Style(ringAttrs...).Label(label)
					ring.Children(func() {
						ui.Box().Style(style.Width(22), style.Height(22), style.Radius(t.Radius.Full), style.Background(swatchColor), style.BorderWidth(1), style.BorderColor(rim))
					})
					design.Tooltip(ring, label)
				}
			}).Style(style.Direction(style.Horizontal), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Label(tr("settings.appearance.accent_label"))
		})
	}).Style(style.Padding(t.Space.Inset.ControlY, 0, 0, 0))
}

func (s *viewState) changeThemeMode(mode string) {
	next := normalizeThemeMode(mode)
	if next == normalizeThemeMode(s.themeMode) {
		return
	}
	s.themeMode = next
	s.syncNativeThemeIfNeeded()
	s.themePersist.persist(s, settingPersistSpec[string]{
		key: "theme", value: next, clearSettings: true,
		commit: func(saved core.SettingsResponse) {
			s.settings.Settings.Theme, s.settings.Effective.Theme = saved.Settings.Theme, themeFromSettings(saved)
		},
		apply: func(resp core.SettingsResponse) { s.themeMode = themeFromSettings(resp); s.syncNativeThemeIfNeeded() },
		rollback: func(*core.SettingsResponse, string) {
			s.themeMode = themeFromSettings(s.settings)
			s.syncNativeThemeIfNeeded()
		},
	})
}

func (s *viewState) changeAccentMode(accent string) {
	next := core.NormalizeAccent(accent)
	if next == core.NormalizeAccent(s.accentMode) {
		return
	}
	s.accentMode = next
	design.SetDefaultAccent(next)
	s.accentPersist.persist(s, settingPersistSpec[string]{
		key: "accent", value: next, clearSettings: true,
		commit: func(saved core.SettingsResponse) {
			s.settings.Settings.Accent, s.settings.Effective.Accent = saved.Settings.Accent, accentFromSettings(saved)
		},
		apply: func(resp core.SettingsResponse) {
			s.accentMode = accentFromSettings(resp)
			design.SetDefaultAccent(s.accentMode)
		},
		rollback: func(*core.SettingsResponse, string) {
			s.accentMode = accentFromSettings(s.settings)
			design.SetDefaultAccent(s.accentMode)
		},
	})
}
