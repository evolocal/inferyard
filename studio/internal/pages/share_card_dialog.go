package pages

import (
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type shareCardDialogState struct {
	open, rendering, exporting, zoomed bool
	spec                               shareCardSpec
	opts                               shareCardOptions
	renderSeq                          uint64
	renderErr                          string
	pngBytes                           []byte
	preview                            *ui.Bitmap
	imgW, imgH                         int
}

func (st *shareCardDialogState) canExport() bool {
	return st != nil && st.open && !st.rendering && !st.exporting && len(st.pngBytes) > 0
}

func (s *viewState) shareCardHardwareForNode(nodeID string) string {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" || nodeID == core.LocalNodeID {
		return shareCardHardwareFromDeviceSnapshot(s.device.Snapshot)
	}
	if node, ok := s.findNode(nodeID); ok {
		return shareCardHardwareFromDeviceSnapshot(node.DeviceSnapshot.Snapshot)
	}
	return ""
}

func currentUIContext() (c *ui.Context) {
	defer func() {
		if recover() != nil {
			c = nil
		}
	}()
	return ui.Current()
}

func (s *viewState) openShareCard(spec shareCardSpec) {
	if len(spec.Entries) == 0 {
		return
	}
	dark, loc, accent := false, l10n.CurrentLocale(), design.DefaultAccent()
	if c := currentUIContext(); c != nil {
		dark, loc, accent = c.Theme().Dark, design.ContextLocale(), design.AccentFor()
	}
	s.shareCard = &shareCardDialogState{
		open: true, spec: spec,
		opts: shareCardOptions{
			Template: spec.DefaultTemplate, Ratio: shareCardDefaultRatio, ThemeMode: core.ThemeSystem,
			Accent: accent, StudioDark: dark, Locale: loc,
		},
	}
	s.triggerShareCardRender()
}

func (s *viewState) closeShareCard() {
	if st := s.shareCard; st != nil {
		st.open, st.rendering, st.exporting, st.zoomed = false, false, false, false
		st.pngBytes, st.preview = nil, nil
	}
}

func (s *viewState) runShareCardAsync(work func() func()) {
	if s.win == nil && s.updateWindow == nil {
		if apply := work(); apply != nil {
			apply()
		}
		if currentUIContext() != nil {
			notifyActiveView()
		}
		return
	}
	go func() {
		if apply := work(); apply != nil {
			s.updateView(apply)
		}
	}()
}

func (s *viewState) triggerShareCardRender() {
	st := s.shareCard
	if st == nil || !st.open {
		return
	}
	st.renderSeq++
	seq, spec, opts := st.renderSeq, st.spec, st.opts
	st.rendering, st.renderErr, st.pngBytes = true, "", nil

	// Rasterize with ui.Render on the UI thread (MyGo 1.0's reactive graph is
	// process-global and single-threaded), then encode PNG off-thread.
	img, renderErr := renderShareCardRGBA(spec, opts)
	var bmp *ui.Bitmap
	var w, h int
	if renderErr == nil && img != nil {
		bmp, w, h = ui.NewBitmap(img), img.Bounds().Dx(), img.Bounds().Dy()
	}

	s.runShareCardAsync(func() func() {
		var pngBytes []byte
		err := renderErr
		if err == nil {
			pngBytes, err = encodeShareCardPNG(img)
		}
		return func() {
			if s.shareCard != st || !st.open || st.renderSeq != seq {
				return
			}
			st.rendering = false
			if err != nil {
				st.renderErr, st.preview, st.zoomed = err.Error(), nil, false
				return
			}
			st.pngBytes, st.preview, st.imgW, st.imgH = pngBytes, bmp, w, h
		}
	})
}

var shareCardTemplateKeys = [...]string{
	shareTemplateQwenGrid: "share_card.template.qwen_grid", shareTemplatePareto: "share_card.template.pareto",
	shareTemplateSingle: "share_card.template.single", shareTemplateLeaderboard: "share_card.template.leaderboard",
}

func shareCardTemplateLabelKey(tpl shareCardTemplate) string {
	if int(tpl) < len(shareCardTemplateKeys) {
		return shareCardTemplateKeys[tpl]
	}
	return shareCardTemplateKeys[shareTemplateQwenGrid]
}

type shareCardDialogMetrics struct {
	modalW, previewH float32
}

func (s *viewState) shareCardDialog() {
	c := ui.Current()
	st := s.shareCard
	if st == nil || !st.open {
		return
	}
	title := tr("share_card.action.export")
	curAccent, curDark, curLoc := design.AccentFor(), currentTheme().Dark, design.ContextLocale()
	if st.opts.Accent != curAccent || st.opts.StudioDark != curDark || st.opts.Locale != curLoc {
		st.opts.Accent, st.opts.StudioDark, st.opts.Locale = curAccent, curDark, curLoc
		c.Post(func() {
			s.triggerShareCardRender()
			notifyActiveView()
		})
	}

	sz := currentWindowSize()
	metrics := shareCardDialogMetrics{
		modalW:   min(float32(1040), max(float32(320), sz.Width-64)),
		previewH: min(float32(504), max(float32(240), sz.Height-244)),
	}
	openSig := ui.NewSignal(true)
	ui.Watch(openSig.Get, func(cur, prev bool) {
		if prev && !cur {
			if st.zoomed {
				st.zoomed = false
				openSig.Set(true)
			} else {
				s.closeShareCard()
			}
			notifyActiveView()
		}
	})
	studioDialogSig(openSig, design.DialogOptions{Key: "share-card-dialog", Label: title}, metrics.modalW, func(panel ui.Element) {
		panel.Key("share-card-dialog").Children(func() {
			s.shareCardDialogScaffold(st, title, metrics)
		})
	})
}

func (s *viewState) shareCardDialogScaffold(st *shareCardDialogState, title string, metrics shareCardDialogMetrics) {
	t := design.TokensOf()
	scrollKey := pick(st.zoomed, "share-card-zoom-scroll", "share-card-dialog-scroll")
	design.DialogScrollScaffold(scrollKey,
		func() {
			hCenter(t.Space.Rel.Tight, func() {
				truncText(title, t.Type.CardTitle, 650, t.Color.FgPrimary, false)
				if st.rendering || st.exporting {
					design.DotLoader(dots.PatternOrbit, 14, t.Color.Accent, "")
					ui.Text(tr(pick(st.rendering, "share_card.dialog.rendering", "share_card.dialog.exporting"))).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.SingleLine(true))
				} else if st.preview != nil && metrics.modalW >= 570 {
					ui.Text(trf("share_card.dialog.size_badge", "width", st.imgW, "height", st.imgH)).Style(style.FontFeatures("tnum"), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.SingleLine(true))
				}
				ui.Spacer()
				zoomLabel := tr(pick(st.zoomed, "share_card.dialog.edit", "share_card.dialog.zoom"))
				zoomMinW := leadingIconButtonMinWidth(tr("share_card.dialog.zoom"), tr("share_card.dialog.edit"))
				leadingIconButton(design.ButtonGhost, pick(st.zoomed, remixicon.ArrowLeft, remixicon.Search), zoomLabel).
					Style(style.MinWidth(zoomMinW)).Disabled(st.preview == nil).OnClick(func() {
					if st.preview != nil {
						st.zoomed = !st.zoomed
						notifyActiveView()
					}
				})
				outlineIconButton(remixicon.X, tr("common.close")).OnClick(func() {
					s.closeShareCard()
					notifyActiveView()
				})
			}).Style(style.Width(style.Fill), style.MinWidth(0))
		},
		func() {
			if st.zoomed {
				if st.preview != nil {
					renderShareCardPreview(st, true)
				} else {
					s.renderShareCardStage(st, metrics.previewH)
				}
				return
			}
			if metrics.modalW < 600 {
				s.renderShareCardStage(st, min(metrics.previewH, 300))
				s.renderShareCardControls(st)
				return
			}
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Gap(t.Space.Rel.Section)).Children(func() {
				ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(func() { s.renderShareCardStage(st, metrics.previewH) })
				ui.Box().Style(style.Width(224), style.NoShrink(true)).Children(func() { s.renderShareCardControls(st) })
			})
		},
		func() {
			if strings.TrimSpace(st.spec.Hardware) != "" {
				hideSig := bindLocalSignal(&st.opts.HideHardware, true, func(hide bool) {
					if hide {
						st.preview = nil
					}
					s.triggerShareCardRender()
				})
				design.Checkbox(hideSig, tr("share_card.field.hide_hardware"))
			}
			ui.Spacer()
			button(tr("common.cancel")).OnClick(func() {
				s.closeShareCard()
				notifyActiveView()
			})
			leadingIconButton(design.ButtonSecondary, remixicon.Download, tr("share_card.dialog.save")).Disabled(!st.canExport()).OnClick(func() { s.saveShareCardImage() })
			leadingIconButton(design.ButtonPrimary, remixicon.Copy, tr("share_card.dialog.copy")).Disabled(!st.canExport()).OnClick(func() { s.copyShareCardImage() })
		},
	)
}

func (s *viewState) renderShareCardStage(st *shareCardDialogState, previewH float32) {
	t := design.TokensOf()
	design.ApplyMaterial(ui.Box().Style(style.Width(style.Fill), style.Height(previewH), style.Radius(t.Radius.Control), style.Align(style.Center), style.Justify(style.Center), style.Padding(t.Space.Inset.NestedX), style.Gap(t.Space.Rel.Tight)), design.MaterialSunken).Children(func() {
		switch {
		case st.preview != nil:
			renderShareCardPreview(st, false)
		case st.rendering:
			design.DotLoader(dots.PatternOrbit, 20, t.Color.Accent, "")
		case st.renderErr != "":
			prettyText(tr("share_card.dialog.render_failed")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.Danger.Fg))
			button(tr("common.retry")).OnClick(func() {
				s.triggerShareCardRender()
				notifyActiveView()
			})
		}
	})
}

func renderShareCardPreview(st *shareCardDialogState, zoomed bool) {
	bmp := st.preview
	previewAttrs := []style.Attr{
		style.Width(style.Fill),
		style.Cursor(pick(zoomed, style.CursorZoomOut, style.CursorZoomIn)),
	}
	if zoomed {
		previewAttrs = append(previewAttrs, style.AspectRatio(float32(st.imgW)/float32(st.imgH)), style.NoShrink(true))
	} else {
		previewAttrs = append(previewAttrs, style.Height(style.Fill))
	}
	preview := ui.ButtonBase().Key("share-card-preview").Style(previewAttrs...).FocusRingOffset(-2).
		Label(tr(pick(zoomed, "share_card.dialog.collapse", "share_card.dialog.expand")))
	preview.OnClick(func() {
		st.zoomed = !zoomed
		notifyActiveView()
	}).Draw(func(p *ui.Painter, r ui.Rect) {
		bw, bh := ui.ImageSize(bmp)
		if bw <= 0 || bh <= 0 || r.W <= 0 || r.H <= 0 {
			return
		}
		scale := min(r.W/bw, r.H/bh)
		dw, dh := bw*scale, bh*scale
		dst := ui.Rect{X: r.X + (r.W-dw)/2, Y: r.Y + (r.H-dh)/2, W: dw, H: dh}
		if !zoomed {
			p.Shadow(dst, 5, 0, 3, 10, 0, style.RGBA(0, 0, 0, 0.12))
		}
		p.Image(bmp, dst, ui.Contain)
	})
}

func (s *viewState) renderShareCardControls(st *shareCardDialogState) {
	t := design.TokensOf()
	rankMetrics := shareCardRankMetrics(st.spec.Entries)
	showRankBy := st.opts.Template == shareTemplateLeaderboard && len(rankMetrics) > 1
	rerender := func() { s.triggerShareCardRender() }
	vStack(t.Space.Rel.Group, func() {
		if len(st.spec.AllowedTemplates) > 1 {
			renderShareCardTemplatePicker(st, rerender)
		}
		ui.Column().Key("share-card-rank-and-ratio").Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
			collapseRevealPadded("share-card-rank-by", showRankBy, collapseSpacing{Bottom: t.Space.Inset.NestedX}, func() {
				shareCardSegmented(tr("share_card.field.rank_by"), &st.opts.RankByScore, rerender, []shareCardSegOpt[bool]{
					{Label: tr(shareCardMetricKey(rankMetrics[0])), Value: false},
					{Label: tr("common.metric.score"), Value: true},
				})
			})
			ui.Column().Key("share-card-ratio-wrap").Style(style.Width(style.Fill), siblingPositionTransition()).Children(func() {
				shareCardSegmented(tr("share_card.field.ratio"), &st.opts.Ratio, rerender, []shareCardSegOpt[shareCardRatio]{
					{Label: tr("share_card.ratio.landscape"), Value: shareRatioLandscape},
					{Label: tr("share_card.ratio.portrait"), Value: shareRatioPortrait},
				})
			})
		})
		ui.Column().Key("share-card-appearance-wrap").Style(style.Width(style.Fill), siblingPositionTransition()).Children(func() {
			shareCardSegmented(tr("common.appearance"), &st.opts.ThemeMode, rerender, []shareCardSegOpt[string]{
				{Label: tr("share_card.theme.follow"), Value: core.ThemeSystem},
				{Label: tr("common.theme.light"), Value: core.ThemeLight},
				{Label: tr("common.theme.dark"), Value: core.ThemeDark},
			})
		})
	}).Style(sizeHeightTransition())
}

func renderShareCardTemplatePicker(st *shareCardDialogState, onChange func()) {
	t := design.TokensOf()
	tplSig := bindLocalSignal(&st.opts.Template, true, func(shareCardTemplate) {
		if onChange != nil {
			onChange()
		}
	})
	icons := [...]func() *ui.SVG{
		shareTemplateQwenGrid: remixicon.Layers, shareTemplatePareto: remixicon.Activity,
		shareTemplateSingle: remixicon.FileText, shareTemplateLeaderboard: remixicon.List,
	}
	highContrast := currentPreferences().HighContrast
	vStack(t.Space.Rel.Tight, func() {
		balancedText(tr("share_card.field.template")).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(t.Color.FgSecondary))
		ui.RadioGroup(func() {
			for _, tpl := range st.spec.AllowedTemplates {
				active, label := st.opts.Template == tpl, tr(shareCardTemplateLabelKey(tpl))
				itemAttrs := []style.Attr{
					style.Width(style.Fill), style.MinWidth(0), style.Height(t.Control.SM),
					style.Radius(t.Radius.Control), style.Padding(0, t.Space.Inset.ControlX),
					style.Gap(t.Space.Rel.Tight), style.Align(style.Center), style.Justify(style.Start),
					style.BorderWidth(1),
				}
				if active {
					itemAttrs = append(itemAttrs,
						style.Background(t.Color.AccentSelection),
						style.BorderColor(pick(highContrast, t.Color.Accent, t.Color.Accent.Alpha(0.45))),
					)
				} else {
					itemAttrs = append(itemAttrs,
						style.Background(t.Color.Surface),
						style.BorderColor(t.Color.BorderDefault),
						style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderDefault)),
						style.Pressed(style.Background(t.Color.SurfacePressed), style.BorderColor(t.Color.BorderStrong)),
					)
				}
				item := ui.RadioBase(tplSig, tpl).Style(itemAttrs...).Label(label)
				var txt ui.Element
				item.Children(func() {
					fg := pick(active, t.Color.Chart[0], t.Color.FgSecondary)
					design.Icon(icons[tpl]).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
					txtAttrs := []style.Attr{
						style.FontSize(t.Type.Caption), style.Grow(1), style.MinWidth(0),
						style.SingleLine(true), style.TextColor(pick(active, fg, t.Color.FgPrimary)),
					}
					if active {
						txtAttrs = append(txtAttrs, style.FontWeight(650))
					}
					txt = ui.Text(label).Style(txtAttrs...)
					ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						if active {
							design.Icon(remixicon.Check).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
						}
					})
				})
				tooltipOnParentIfTruncated(item, txt, label, t.Type.Caption, pick(active, 650, 400))
			}
		}).Key("share-card-template").
			Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic)).Label(tr("share_card.field.template"))
	})
}

type shareCardSegOpt[T comparable] struct {
	Label string
	Value T
}

func shareCardSegmented[T comparable](title string, selected *T, onChange func(), options []shareCardSegOpt[T]) {
	t, idx := design.TokensOf(), 0
	for i, opt := range options {
		if opt.Value == *selected {
			idx = i
			break
		}
	}
	idxSig := ui.NewSignal(idx)
	initialized := false
	ui.Watch(idxSig.Get, func(cur, _ int) {
		if !initialized {
			initialized = true
			return
		}
		if cur >= 0 && cur < len(options) && *selected != options[cur].Value {
			*selected = options[cur].Value
			if onChange != nil {
				onChange()
			}
			notifyActiveView()
		}
	})
	vStack(t.Space.Rel.Tight, func() {
		balancedText(title).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(t.Color.FgSecondary))
		seg := ui.SegmentedBase(idxSig)
		itemR := design.ConcentricRadius(t.Radius.Control, t.Space.Inset.ControlY)
		seg.Group.Style(
			style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic),
			style.Padding(t.Space.Inset.ControlY), style.Radius(t.Radius.Control),
			style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle),
		).Label(title).Children(func() {
			for i, opt := range options {
				active := i == idx
				item := seg.Segment().Style(
					style.Grow(1), style.Basis(0),
					style.MinWidth(boldStableWidth(opt.Label, t.Type.Caption)+t.Space.Inset.ControlCompact*2),
					style.Align(style.Center), style.Justify(style.Center),
					style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact), style.Radius(itemR),
				).Label(opt.Label)
				applySegmentedItemBg(item, active, false)
				item.Children(func() {
					lblAttrs := []style.Attr{
						style.FontSize(t.Type.Caption), style.SingleLine(true),
						style.TextColor(pick(active, t.Color.FgPrimary, t.Color.FgSecondary)),
					}
					if active {
						lblAttrs = append(lblAttrs, style.FontWeight(600))
					}
					ui.Text(opt.Label).Style(lblAttrs...)
				})
			}
		})
	})
}
