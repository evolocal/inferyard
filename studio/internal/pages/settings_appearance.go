package pages

import (
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) themeFor(c *ui.Context) *ui.Theme {
	design.SetWindowAccent(c, s.accentMode)
	design.SetWindowFontSize(c, s.fontSizeMode)
	setActiveAccent(s.accentMode)
	setActiveFontSize(s.fontSizeMode)
	s.syncNativeThemeIfNeeded()
	return resolveStudioTheme(c, s.themeMode)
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
		setActiveAccent(s.accentMode)
	}
}

func (s *viewState) appearanceSettingRows(c *ui.Context) {
	t := tokens(c)
	selected, idx := normalizeThemeMode(s.themeMode), 0
	for i, opt := range appearanceOptions {
		if opt.value == selected {
			idx = i
			break
		}
	}

	vStack(c, t.Space.Rel.Group, func() {
		hRow(c, t.Space.Rel.Tight, func() {
			ui.Text(c, tr(c, "common.appearance")).FontWeight(600).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).SingleLine()
			if selected == core.ThemeSystem {
				secondaryCaption(c, tr(c, pick(c.Theme().Dark, "settings.appearance.current_dark", "settings.appearance.current_light"))).SingleLine()
			}
		})

		seg := ui.SegmentedBase(c, &idx, len(appearanceOptions))
		trackW := containerWidth(c, seg.Track, 0)
		estTileW := max(float32(80), (trackW-t.Space.Rel.Group*float32(max(0, len(appearanceOptions)-1)))/float32(max(1, len(appearanceOptions))))
		seg.Track.FillWidth().Gap(t.Space.Rel.Group).AlignItems(ui.Stretch).Label(tr(c, "settings.appearance.mode_label")).
			Children(func() {
				for i, opt := range appearanceOptions {
					s.appearanceOptionTile(c, seg.Segment(i), opt, i == idx, estTileW)
				}
			}).FillEqually()
		if seg.Track.Changed() && idx >= 0 && idx < len(appearanceOptions) {
			s.changeThemeMode(appearanceOptions[idx].value)
		}

		cardDivider(c)
		s.accentColorRow(c)
		cardDivider(c)
		s.fontSizeRow(c)
	}).MinWidth(0)
}

func (s *viewState) appearanceOptionTile(c *ui.Context, item ui.Element, opt appearanceOption, active bool, fallbackW float32) {
	t := tokens(c)
	optLabel := tr(c, opt.labelKey)
	bg, border := t.Color.Sunken, pick(c.Preferences().HighContrast, t.Color.BorderDefault, t.Color.BorderSubtle)
	if active {
		bg, border = pick(c.Theme().Dark, t.Color.Elevated, t.Color.Surface), t.Color.Accent
	} else if item.Hovered() {
		bg, border = t.Color.SurfaceHover, t.Color.BorderStrong
	}

	item.MinWidth(0).Padding(t.Space.Inset.NestedY).Radius(t.Radius.Floating).Background(bg).Label(optLabel)
	if active {
		applyAccentBorderOverlay(item, t.Color.Accent, t.Radius.Floating)
		applyShadow(item, t.Elevation.XS)
	} else {
		item.Border(1, border)
	}

	tileW := containerWidth(c, item, fallbackW)
	innerW := tileW - t.Space.Rel.Tight*2
	tightTile := innerW > 0 && innerW < 115
	var labelEl ui.Element
	item.Children(func() {
		vStack(c, t.Space.Rel.Tight, func() {
			appearancePreviewThumb(c, opt.value, t.Color.BorderDefault)
			hRow(c, t.Space.Rel.Tight, func() {
				if !tightTile {
					components.Icon(c, opt.icon).Size(14, 14).Shrink(0).TextColor(pick(active, t.Color.FgPrimary, t.Color.FgSecondary))
				}
				labelEl = ui.Text(c, optLabel).Grow(1).MinWidth(0).Shrink(1).SingleLine().TextColor(pick(active, t.Color.FgPrimary, t.Color.FgSecondary))
				if active {
					labelEl.Bold()
				}
				checkCircle := ui.Box(c).Size(16, 16).Shrink(0).Radius(t.Radius.Full).AlignItems(ui.Center).Justify(ui.Center)
				if active {
					checkCircle.Background(t.Color.Accent).Children(func() {
						components.Icon(c, remixicon.Check).Size(10, 10).TextColor(t.Color.FgOnAccent)
					})
				} else {
					checkCircle.Border(1.5, t.Color.BorderStrong)
				}
			}).MinWidth(0)
		}).MinWidth(0)
	})
	tooltipOnParentIfTruncated(c, item, labelEl, optLabel, t.Type.Body, pick(active, 700, 400))
}

func appearancePreviewThumb(c *ui.Context, mode string, frameBorder ui.Color) {
	accent := activeAccentFor(c)
	ui.Box(c).FillWidth().Height(72).Radius(6).Draw(func(p *ui.Painter, r ui.Rect) {
		drawThemePreview(p, r, mode, accent, frameBorder)
	})
}

func drawThemePreview(p *ui.Painter, r ui.Rect, mode, accent string, frameBorder ui.Color) {
	if r.W <= 2 || r.H <= 2 {
		return
	}
	const thumbRadius float32 = 6
	inner := ui.Rect{X: r.X + 1, Y: r.Y + 1, W: r.W - 2, H: r.H - 2}
	innerRadius := max(1, thumbRadius-1)

	lightPal := paletteForAccent(accent, false)
	darkPal := paletteForAccent(accent, true)
	switch normalizeThemeMode(mode) {
	case core.ThemeLight:
		p.Clip(inner, innerRadius, func() { drawStudioMockup(p, r, lightPal) })
		p.Stroke(r, lightPal.Border, thumbRadius, 1)
	case core.ThemeDark:
		p.Clip(inner, innerRadius, func() { drawStudioMockup(p, r, darkPal) })
		p.Stroke(r, darkPal.Border, thumbRadius, 1)
	default:
		mid := r.W / 2
		leftClip := ui.Rect{X: inner.X, Y: inner.Y, W: mid - 1, H: inner.H}
		rightClip := ui.Rect{X: r.X + mid, Y: inner.Y, W: r.W - mid - 1, H: inner.H}
		p.Clip(inner, innerRadius, func() {
			p.Clip(leftClip, 0, func() { drawStudioMockup(p, r, lightPal) })
			p.Clip(rightClip, 0, func() { drawStudioMockup(p, r, darkPal) })
			p.Fill(ui.Rect{X: r.X + mid - 0.5, Y: inner.Y, W: 1, H: inner.H}, frameBorder, 0)
		})
		p.Stroke(r, frameBorder, thumbRadius, 1)
	}
}

func drawStudioMockup(p *ui.Painter, r ui.Rect, pal paletteColors) {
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
	p.Stroke(cardRect, pal.Border, 5, 1)
	p.Fill(ui.Rect{X: cx + 7, Y: cardY + 6, W: cw * 0.42, H: 4}, pal.Text.Alpha(.75), 2)
	p.Fill(ui.Rect{X: cx + 7, Y: cardY + 14, W: cw * 0.56, H: 3}, pal.Muted.Alpha(.55), 1.5)
	p.Fill(ui.Rect{X: cx + cw - 24, Y: cardY + 7, W: 17, H: 10}, pal.Accent, 4)

	kpiY := cardY + cardH + 5
	kpiH, kpiW := r.Y+r.H-pad-kpiY, (cw-6)/2
	if kpiH < 12 || kpiW <= 10 {
		return
	}
	for i, dotColor := range [2]ui.Color{pal.Info, pal.Success} {
		kx := cx + float32(i)*(kpiW+6)
		kpiRect := ui.Rect{X: kx, Y: kpiY, W: kpiW, H: kpiH}
		p.Fill(kpiRect, pal.Surface, 4)
		p.Stroke(kpiRect, pal.Border, 4, 1)
		p.Fill(ui.Rect{X: kx + 6, Y: kpiY + 5, W: 4, H: 4}, dotColor, 2)
		p.Fill(ui.Rect{X: kx + 13, Y: kpiY + 5.5, W: max(8, kpiW*0.38), H: 3}, pal.Muted.Alpha(.55), 1.5)
		p.Fill(ui.Rect{X: kx + 6, Y: kpiY + 12, W: max(12, kpiW*0.52), H: 4}, pal.Text.Alpha(.75), 2)
	}
}

func (s *viewState) accentColorRow(c *ui.Context) {
	t := tokens(c)
	selected := core.NormalizeAccent(s.accentMode)
	spec, dark := studioAccentSpecFor(selected), c.Theme().Dark
	rim := t.Color.FgPrimary.Alpha(pick(dark, float32(.20), float32(.12)))

	hWrap(c, t.Space.Rel.Tight, func() {
		ui.Column(c).Grow(1).MinWidth(140).Gap(t.Space.Rel.Atomic).Children(func() {
			ui.Text(c, tr(c, "settings.appearance.accent_label")).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary)
			secondaryCaption(c, tr(c, spec.LabelKey))
		})
		chosen := selected
		studioTooltipGroup(c, ui.Box(c), func() {
			ui.RadioGroup(c, func() {
				for _, cand := range studioAccentSpecs() {
					active := cand.ID == chosen
					swatchColor := pick(dark, cand.Dark.Accent, cand.Light.Accent)
					label := tr(c, cand.LabelKey)
					ring := ui.RadioBase(c.Key("accent-"+cand.ID), &chosen, cand.ID).Size(30, 30).Radius(t.Radius.Full).
						AlignItems(ui.Center).Justify(ui.Center).Label(label)
					switch {
					case active:
						ring.Border(2, swatchColor).Background(t.Color.Surface)
					case ring.Hovered():
						ring.Border(2, t.Color.BorderStrong)
					default:
						ring.Border(2, ui.Color{})
					}
					ring.Children(func() {
						ui.Box(c).Size(22, 22).Radius(t.Radius.Full).Background(swatchColor).Border(1, rim)
					})
					studioTooltip(c, ring, label)
				}
			}).Row().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Label(tr(c, "settings.appearance.accent_label"))
		})
		if chosen != selected {
			s.changeAccentMode(chosen)
		}
	}).Padding(t.Space.Inset.ControlY, 0, 0, 0)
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
	setActiveAccent(next)
	s.accentPersist.persist(s, settingPersistSpec[string]{
		key: "accent", value: next, clearSettings: true,
		commit: func(saved core.SettingsResponse) {
			s.settings.Settings.Accent, s.settings.Effective.Accent = saved.Settings.Accent, accentFromSettings(saved)
		},
		apply: func(resp core.SettingsResponse) {
			s.accentMode = accentFromSettings(resp)
			setActiveAccent(s.accentMode)
		},
		rollback: func(*core.SettingsResponse, string) {
			s.accentMode = accentFromSettings(s.settings)
			setActiveAccent(s.accentMode)
		},
	})
}
