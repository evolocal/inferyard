package pages

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) openShareCard(c *ui.Context, spec shareCardSpec) {
	if len(spec.Entries) == 0 {
		return
	}
	dark, loc := false, l10n.CurrentLocale()
	if c != nil {
		dark, loc = c.Theme().Dark, contextLocale(c)
	}
	s.shareCard = &shareCardDialogState{
		open: true, spec: spec,
		opts: shareCardOptions{
			Template: spec.DefaultTemplate, Ratio: shareCardDefaultRatio, ThemeMode: core.ThemeSystem,
			Accent: activeAccentFor(c), StudioDark: dark, Locale: loc,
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

	s.runShareCardAsync(func() func() {
		pngBytes, img, err := renderShareCardPNG(spec, opts)
		var bmp *ui.Bitmap
		var w, h int
		if err == nil && img != nil {
			bmp, w, h = ui.NewBitmap(img), img.Bounds().Dx(), img.Bounds().Dy()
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

func (s *viewState) shareCardDialog(c *ui.Context) {
	st := s.shareCard
	open, title := st != nil && st.open, tr(c, "share_card.action.export")
	if !open {
		studioDialog(c.Key("share-card-dialog"), &open, components.DialogOptions{Label: title}, nil)
		return
	}
	curAccent, curDark, curLoc := activeAccentFor(c), c.Theme().Dark, contextLocale(c)
	if st.opts.Accent != curAccent || st.opts.StudioDark != curDark || st.opts.Locale != curLoc {
		st.opts.Accent, st.opts.StudioDark, st.opts.Locale = curAccent, curDark, curLoc
		s.triggerShareCardRender()
	}

	winW, winH := c.Size()
	metrics := shareCardDialogMetrics{
		modalW:   min(float32(1040), max(float32(320), winW-64)),
		previewH: min(float32(504), max(float32(240), winH-244)),
	}
	studioDialogWidth(c.Key("share-card-dialog"), &open, components.DialogOptions{Label: title}, metrics.modalW, func(panel ui.Element) {
		panel.Children(func() {
			s.shareCardDialogScaffold(c, st, title, metrics)
		})
	})
	if !open && st.zoomed {
		st.zoomed = false
	} else if !open {
		s.closeShareCard()
	}
}

func (s *viewState) shareCardDialogScaffold(c *ui.Context, st *shareCardDialogState, title string, metrics shareCardDialogMetrics) {
	t := tokens(c)
	scrollKey := pick(st.zoomed, "share-card-zoom-scroll", "share-card-dialog-scroll")
	design.DialogScrollScaffold(c, scrollKey,
		func() {
			hCenter(c, t.Space.Rel.Tight, func() {
				truncText(c, title, t.Type.CardTitle, 650, t.Color.FgPrimary, false)
				if st.rendering || st.exporting {
					dotLoader(c, dots.PatternOrbit, 14, t.Color.Accent, "")
					ui.Text(c, tr(c, pick(st.rendering, "share_card.dialog.rendering", "share_card.dialog.exporting"))).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).SingleLine()
				} else if st.preview != nil && metrics.modalW >= 570 {
					ui.Text(c, trf(c, "share_card.dialog.size_badge", "width", st.imgW, "height", st.imgH)).FontFeatures("tnum").FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).SingleLine()
				}
				ui.Spacer(c)
				zoomLabel := tr(c, pick(st.zoomed, "share_card.dialog.edit", "share_card.dialog.zoom"))
				zoomMinW := leadingIconButtonMinWidth(c, tr(c, "share_card.dialog.zoom"), tr(c, "share_card.dialog.edit"))
				leadingIconButton(c, components.ButtonGhost, pick(st.zoomed, remixicon.ArrowLeft, remixicon.Search), zoomLabel).
					MinWidth(zoomMinW).Disabled(st.preview == nil).OnClick(func() {
					if st.preview != nil {
						st.zoomed = !st.zoomed
					}
				})
				outlineIconButton(c, remixicon.X, tr(c, "common.close")).OnClick(s.closeShareCard)
			}).FillWidth().MinWidth(0)
		},
		func() {
			if st.zoomed {
				if st.preview != nil {
					renderShareCardPreview(c, st, true)
				} else {
					s.renderShareCardStage(c, st, metrics.previewH)
				}
				return
			}
			if metrics.modalW < 600 {
				s.renderShareCardStage(c, st, min(metrics.previewH, 300))
				s.renderShareCardControls(c, st)
				return
			}
			ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Start).Gap(t.Space.Rel.Section).Children(func() {
				ui.Box(c).Grow(1).MinWidth(0).Children(func() { s.renderShareCardStage(c, st, metrics.previewH) })
				ui.Box(c).Width(224).Shrink(0).Children(func() { s.renderShareCardControls(c, st) })
			})
		},
		func() {
			if strings.TrimSpace(st.spec.Hardware) != "" {
				if components.Checkbox(c, &st.opts.HideHardware, tr(c, "share_card.field.hide_hardware")).Changed() {
					if st.opts.HideHardware {
						st.preview = nil
					}
					s.triggerShareCardRender()
				}
			}
			ui.Spacer(c)
			button(c, tr(c, "common.cancel")).OnClick(s.closeShareCard)
			leadingIconButton(c, components.ButtonSecondary, remixicon.Download, tr(c, "share_card.dialog.save")).Disabled(!st.canExport()).OnClick(func() { s.saveShareCardImage(c) })
			leadingIconButton(c, components.ButtonPrimary, remixicon.Copy, tr(c, "share_card.dialog.copy")).Disabled(!st.canExport()).OnClick(func() { s.copyShareCardImage(c) })
		},
	)
}

func (s *viewState) renderShareCardStage(c *ui.Context, st *shareCardDialogState, previewH float32) {
	t := tokens(c)
	applyMaterial(c, ui.Box(c).FillWidth().Height(previewH).Radius(t.Radius.Control).
		AlignItems(ui.Center).Justify(ui.Center).Padding(t.Space.Inset.NestedX).Gap(t.Space.Rel.Tight), materialSunken).Children(func() {
		switch {
		case st.preview != nil:
			renderShareCardPreview(c, st, false)
		case st.rendering:
			dotLoader(c, dots.PatternOrbit, 20, t.Color.Accent, "")
		case st.renderErr != "":
			prettyText(c, tr(c, "share_card.dialog.render_failed")).FontSize(t.Type.Caption).TextColor(t.Color.Danger.Fg)
			button(c, tr(c, "common.retry")).OnClick(s.triggerShareCardRender)
		}
	})
}

func renderShareCardPreview(c *ui.Context, st *shareCardDialogState, zoomed bool) {
	bmp := st.preview
	preview := ui.ButtonBase(c.Key("share-card-preview")).FillWidth().FocusRingOffset(-2).
		Cursor(pick(zoomed, ui.CursorZoomOut, ui.CursorZoomIn)).
		Label(tr(c, pick(zoomed, "share_card.dialog.collapse", "share_card.dialog.expand")))
	if zoomed {
		preview.AspectRatio(float32(st.imgW) / float32(st.imgH)).Shrink(0)
	} else {
		preview.Fill()
	}
	preview.OnClick(func() { st.zoomed = !zoomed }).Draw(func(p *ui.Painter, r ui.Rect) {
		bw, bh := ui.ImageSize(bmp)
		if bw <= 0 || bh <= 0 || r.W <= 0 || r.H <= 0 {
			return
		}
		scale := min(r.W/bw, r.H/bh)
		dw, dh := bw*scale, bh*scale
		dst := ui.Rect{X: r.X + (r.W-dw)/2, Y: r.Y + (r.H-dh)/2, W: dw, H: dh}
		if !zoomed {
			p.Shadow(dst, 5, 0, 3, 10, 0, ui.RGBA(0, 0, 0, 0.12))
		}
		p.Image(bmp, dst, ui.Contain)
	})
}

func (s *viewState) renderShareCardControls(c *ui.Context, st *shareCardDialogState) {
	t, prev := tokens(c), st.opts
	rankMetrics := shareCardRankMetrics(st.spec.Entries)
	showRankBy := st.opts.Template == shareTemplateLeaderboard && len(rankMetrics) > 1
	vStack(c, t.Space.Rel.Group, func() {
		if len(st.spec.AllowedTemplates) > 1 {
			renderShareCardTemplatePicker(c, st)
		}
		ui.Column(c.Key("share-card-rank-and-ratio")).FillWidth().Gap(0).Children(func() {
			collapseRevealPadded(c, "share-card-rank-by", showRankBy, collapseSpacing{Bottom: t.Space.Inset.NestedX}, func() {
				shareCardSegmented(c, tr(c, "share_card.field.rank_by"), &st.opts.RankByScore, []shareCardSegOpt[bool]{
					{Label: tr(c, shareCardMetricKey(rankMetrics[0])), Value: false},
					{Label: tr(c, "common.metric.score"), Value: true},
				})
			})
			ui.Column(c.Key("share-card-ratio-wrap")).FillWidth().Transition(siblingPositionTransition(c)).Children(func() {
				shareCardSegmented(c, tr(c, "share_card.field.ratio"), &st.opts.Ratio, []shareCardSegOpt[shareCardRatio]{
					{Label: tr(c, "share_card.ratio.landscape"), Value: shareRatioLandscape},
					{Label: tr(c, "share_card.ratio.portrait"), Value: shareRatioPortrait},
				})
			})
		})
		ui.Column(c.Key("share-card-appearance-wrap")).FillWidth().Transition(siblingPositionTransition(c)).Children(func() {
			shareCardSegmented(c, tr(c, "common.appearance"), &st.opts.ThemeMode, []shareCardSegOpt[string]{
				{Label: tr(c, "share_card.theme.follow"), Value: core.ThemeSystem},
				{Label: tr(c, "common.theme.light"), Value: core.ThemeLight},
				{Label: tr(c, "common.theme.dark"), Value: core.ThemeDark},
			})
		})
	}).Transition(sizeHeightTransition(c))
	if prev != st.opts {
		s.triggerShareCardRender()
	}
}

func renderShareCardTemplatePicker(c *ui.Context, st *shareCardDialogState) {
	t := tokens(c)
	icons := [...]func() *ui.SVG{
		shareTemplateQwenGrid: remixicon.Layers, shareTemplatePareto: remixicon.Activity,
		shareTemplateSingle: remixicon.FileText, shareTemplateLeaderboard: remixicon.List,
	}
	vStack(c, t.Space.Rel.Tight, func() {
		balancedText(c, tr(c, "share_card.field.template")).FontSize(t.Type.Caption).FontWeight(600).TextColor(t.Color.FgSecondary)
		ui.RadioGroup(c.Key("share-card-template"), func() {
			for _, tpl := range st.spec.AllowedTemplates {
				active, label := st.opts.Template == tpl, tr(c, shareCardTemplateLabelKey(tpl))
				item := ui.RadioBase(c, &st.opts.Template, tpl).FillWidth().MinWidth(0).Height(t.Control.SM).Radius(t.Radius.Control).
					Padding(0, t.Space.Inset.ControlX).Gap(t.Space.Rel.Tight).AlignItems(ui.Center).Justify(ui.Start).Label(label)
				switch {
				case active:
					item.Background(t.Color.AccentSelection).Border(1, pick(c.Preferences().HighContrast, t.Color.Accent, t.Color.Accent.Alpha(0.45)))
				case item.Pressed():
					item.Background(t.Color.SurfacePressed).Border(1, t.Color.BorderStrong)
				case item.Hovered():
					item.Background(t.Color.SurfaceHover).Border(1, t.Color.BorderDefault)
				default:
					item.Background(t.Color.Surface).Border(1, t.Color.BorderDefault)
				}
				var txt ui.Element
				item.Children(func() {
					fg := pick(active, t.Color.Chart[0], t.Color.FgSecondary)
					components.Icon(c, icons[tpl]).Size(14, 14).Shrink(0).TextColor(fg).Role(ui.RoleNone)
					txt = ui.Text(c, label).FontSize(t.Type.Caption).Grow(1).MinWidth(0).SingleLine().TextColor(pick(active, fg, t.Color.FgPrimary))
					if active {
						txt.FontWeight(650)
					}
					ui.Box(c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
						if active {
							components.Icon(c, remixicon.Check).Size(14, 14).Shrink(0).TextColor(fg).Role(ui.RoleNone)
						}
					})
				})
				tooltipOnParentIfTruncated(c, item, txt, label, t.Type.Caption, pick(active, 650, 400))
			}
		}).FillWidth().Gap(t.Space.Rel.Atomic).Label(tr(c, "share_card.field.template"))
	})
}

type shareCardSegOpt[T comparable] struct {
	Label string
	Value T
}

func shareCardSegmented[T comparable](c *ui.Context, title string, selected *T, options []shareCardSegOpt[T]) {
	t, idx := tokens(c), 0
	for i, opt := range options {
		if opt.Value == *selected {
			idx = i
			break
		}
	}
	vStack(c, t.Space.Rel.Tight, func() {
		balancedText(c, title).FontSize(t.Type.Caption).FontWeight(600).TextColor(t.Color.FgSecondary)
		seg := ui.SegmentedBase(c, &idx, len(options))
		itemR := concentricRadius(t.Radius.Control, t.Space.Inset.ControlY)
		seg.Track.FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.ControlY).Radius(t.Radius.Control).
			Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle).Label(title).Children(func() {
			for i, opt := range options {
				active := i == idx
				item := seg.Segment(i).Grow(1).Basis(0).MinWidth(boldStableWidth(c, opt.Label, t.Type.Caption)+t.Space.Inset.ControlCompact*2).
					AlignItems(ui.Center).Justify(ui.Center).Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact).Radius(itemR).Label(opt.Label)
				applySegmentedItemBg(c, item, active, false)
				item.Children(func() {
					lbl := ui.Text(c, opt.Label).FontSize(t.Type.Caption).SingleLine().TextColor(pick(active, t.Color.FgPrimary, t.Color.FgSecondary))
					if active {
						lbl.FontWeight(600)
					}
				})
			}
		})
		if seg.Track.Changed() && idx >= 0 && idx < len(options) {
			*selected = options[idx].Value
		}
	})
}
