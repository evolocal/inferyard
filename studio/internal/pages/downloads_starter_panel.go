package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type starterPanelMeta struct {
	contextMode   string
	hwSummary     string
	onCanvas      bool
	showCollapse  bool
	openHwPopover func()
}

func wrapStarterPanelCard(onCanvas bool, minH float32, pad []float32, body func()) {
	t := tokens()
	colAttrs := []style.Attr{style.Width(style.Fill), style.Gap(t.Space.Rel.Group), sizeHeightTransition()}
	if !onCanvas {
		if minH > 0 {
			colAttrs = append(colAttrs, style.MinHeight(minH))
		}
		if len(pad) > 0 {
			colAttrs = append(colAttrs, style.Padding(pad[0], pad[1:]...))
		}
	}
	col := ui.Column().Key("downloads-starter-card").Style(colAttrs...)
	if onCanvas {
		col.Children(body)
		return
	}
	padX := t.Card.PaddingX
	if len(pad) == 1 {
		padX = pad[0]
	} else if len(pad) >= 2 {
		padX = pad[1]
	}
	innerW := max(float32(200), containerWidth(col, 0)-padX*2-2)
	applyMaterial(col, materialCard).Children(func() {
		withContainerWidthHint(innerW, body)
	})
}

func renderStarterDetectingPanel(onCanvas bool) {
	t := tokens()
	wrapStarterPanelCard(onCanvas, 340, []float32{t.Card.Padding}, func() {
		detecting := tr("downloads.starter.badge.detecting")
		hWrapCenter(t.Space.Rel.Atomic, func() {
			heading(tr("downloads.starter.heading"), 3)
			smBadge(detecting, stateActive, badgeSoft)
		}).Style(style.Width(style.Fill))
		if onCanvas {
			renderStarterDetectingCanvasSkeleton(detecting)
			return
		}
		renderStarterDetectingCardSkeleton(detecting)
	})
}

func renderStarterDetectingCanvasSkeleton(detecting string) {
	t := tokens()
	ui.Column().Key("starter-detecting-skeleton-rows").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group)).Children(func() {
		for i := range 3 {
			applyMaterial(ui.Column().Key("starter-skel-row-"+string(rune('0'+i))).Style(style.Width(style.Fill), style.MinHeight(68), style.Justify(style.Center), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)), materialCard).Children(func() {
				design.Skeleton(design.SkeletonOptions{Lines: 2, Label: detecting})
			})
		}
	})
	applyMaterial(ui.Row().Key("starter-action-bar").Style(style.Width(style.Fill), style.MinHeight(t.Control.MD+24), style.Align(style.Center), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)), materialCard).Children(func() {
		design.Skeleton(design.SkeletonOptions{Lines: 1, Label: detecting})
	})
}

func renderStarterDetectingCardSkeleton(detecting string) {
	t := tokens()
	prettyText(tr("downloads.starter.detecting_desc")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
	sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, 0, func() {
		design.Skeleton(design.SkeletonOptions{Lines: 1, Label: tr("downloads.starter.detecting_desc")})
	})
	ui.Column().Key("starter-detecting-skeleton-rows").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight)).Children(func() {
		for i := range 3 {
			applyMaterial(ui.Column().Key("starter-card-skel-row-"+string(rune('0'+i))).Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(68), style.Justify(style.Center), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)), materialSunken).Style(style.Radius(t.Radius.Surface)).Children(func() {
				design.Skeleton(design.SkeletonOptions{Lines: 2, Label: detecting})
			})
		}
	})
	cardDivider()
	ui.Row().Style(style.Width(style.Fill), style.MinHeight(t.Control.MD), style.Align(style.Center)).Children(func() {
		design.Skeleton(design.SkeletonOptions{Lines: 1, Label: detecting})
	})
}

func (s *viewState) renderStarterBlockedPanel(rec core.StarterRecommendation, meta starterPanelMeta) {
	t := tokens()
	applyMaterial(ui.Column().Key("downloads-starter-card").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX), sizeHeightTransition()), materialCard).Children(func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			vGrow(t.Space.Rel.Atomic, func() {
				hWrapCenter(t.Space.Rel.Atomic, func() {
					heading(tr("downloads.starter.heading"), 3)
					smBadge(tr("downloads.starter.badge.unavailable"), stateWarning, badgeSoft)
				})
				if meta.hwSummary != "" {
					hWrapCenter(t.Space.Rel.Atomic, func() {
						renderBrandHardwareIcon(meta.hwSummary, 14, remixicon.Cpu, t.Color.FgSecondary)
						prettyText(meta.hwSummary).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary))
					})
				}
				prettyText(cmp.Or(deviceLabel(rec.Reason), tr("downloads.starter.blocked_default"))).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
				if notes := localizedDeviceNotes(rec.Notes); len(notes) > 0 {
					prettyText(strings.Join(notes, tr("common.semicolon_separator"))).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
				}
			})
			hWrapCenter(t.Space.Rel.Atomic, func() {
				outlineButton(tr("downloads.starter.redetect")).Disabled(s.deviceCollectionBlocked()).OnClick(func() {
					s.refreshDevice()
					s.notify()
				})
				button(tr("downloads.starter.view_device")).OnClick(meta.openHwPopover)
				if meta.showCollapse {
					ghostButton(tr("common.collapse")).OnClick(func() {
						s.setStarterPanelExpanded(false)
						s.notify()
					})
				}
			})
		}).Style(style.Width(style.Fill))
	})
}

func (s *viewState) renderStarterPanelHeader(meta starterPanelMeta, optCount int) {
	t := tokens()
	hWrapCenter(t.Space.Rel.Tight, func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			countText := trf("downloads.starter.options_count_badge", "count", optCount)
			if meta.onCanvas {
				heading(tr("downloads.starter.heading"), 2)
				mutedNum(countText).Style(style.NoShrink(true), style.SingleLine(true))
			} else {
				heading(tr("downloads.starter.heading"), 3)
				smBadge(countText, stateNeutral, badgeSoft)
			}
		}).Style(style.Grow(1), style.MinWidth(0))
		studioTooltipGroup(ui.Row().Style(style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
			if meta.contextMode == "overview" {
				inlineButton(design.ButtonGhost, tr("overview.rec.go_benchmarks")).OnClick(func() {
					s.switchWorkspace(workspaceBenchmark)
					s.notify()
				})
			} else {
				refreshIconButton(tr("downloads.starter.redetect"), s.device.Refreshing || s.actionBusy("refresh-device")).Disabled(s.deviceCollectionBlocked()).OnClick(func() {
					s.refreshDevice()
					s.notify()
				})
			}
			if meta.showCollapse {
				outlineButton(tr("common.collapse")).OnClick(func() {
					s.setStarterPanelExpanded(false)
					s.notify()
				})
			}
		})
	}).Style(style.Width(style.Fill))
}

func renderStarterPanelHardwareStrip(meta starterPanelMeta) {
	if meta.hwSummary == "" || meta.onCanvas {
		return
	}
	t := tokens()
	applyMaterial(ui.Row().Key("starter-hardware-strip").Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)), materialSunken).Children(func() {
		hWrapCenter(t.Space.Rel.Atomic, func() {
			renderBrandHardwareIcon(meta.hwSummary, 14, remixicon.Cpu, t.Color.FgSecondary)
			ui.Text(meta.hwSummary).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.FontFeatures("tnum"))
		}).Style(style.Grow(1), style.MinWidth(0))
		inlineButton(design.ButtonGhost, tr("downloads.starter.device_details")).OnClick(meta.openHwPopover)
	})
}

func (s *viewState) renderStarterXcodeCLTHint(rec core.StarterRecommendation, chosen starterOption) {
	t := tokens()
	needsXcodeCLT := chosen.Engine == "polystrata" && chosen.ModelFormat == "strata_pack" && slices.Contains(rec.Notes, "xcode_clt_missing")
	collapseReveal("starter-xcode-clt-reveal", needsXcodeCLT, 0, func() {
		applyMaterial(ui.Row().Key("starter-xcode-clt-hint").Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY)), materialInset).Children(func() {
			smBadge(tr("downloads.starter.xcode_badge"), stateWarning, badgeSoft)
			prettyText(tr("downloads.starter.xcode_desc")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			ui.Text("xcode-select --install").Selectable().Style(style.FontSize(t.Type.Caption))
			outlineButton(tr("downloads.action.copy_cmd")).Label(tr("downloads.starter.copy_xcode_cmd_label")).OnClick(func() {
				s.copyDownloadText(tr("downloads.copy_subject.install_cmd"), "xcode-select --install")
				s.notify()
			})
		})
	})
}

func (s *viewState) renderStarterOptionsPanel(st *downloadsUIState, rec core.StarterRecommendation, opts []starterOption, meta starterPanelMeta) {
	t := tokens()
	wrapStarterPanelCard(meta.onCanvas, 0, []float32{t.Card.PaddingY, t.Card.PaddingX}, func() {
		s.renderStarterPanelHeader(meta, len(opts))
		renderStarterPanelHardwareStrip(meta)
		compactNoticeReveal("starter-reason-notice", rec.Reason != "" && rec.Reason != "polystrata_hardware_fit" && rec.Reason != "benchmark_hardware_fit", 0, stateInfo, deviceLabel(rec.Reason))

		hasScoreCol, hasSpeedCol, defaultSpeedKey := starterAnyBenchmark(opts)
		listHost := ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(pick(meta.onCanvas, t.Space.Rel.Atomic, float32(0))))
		listW := containerWidth(listHost, 0)
		compact := starterRowCompact(listW, meta.onCanvas, hasScoreCol, hasSpeedCol, defaultSpeedKey)
		listHost.Children(func() {
			if !compact {
				renderStarterOptionsHeaderRow(meta.onCanvas, hasScoreCol, hasSpeedCol, defaultSpeedKey)
				if !meta.onCanvas {
					cardDivider()
				}
			}
			ui.RadioGroup(func() {
				for i, opt := range opts {
					if !meta.onCanvas && i > 0 {
						cardDivider()
					}
					s.starterOptionTile(starterOptionTileSpec{
						st: st, idx: i, opt: opt, onCanvas: meta.onCanvas,
						compact: compact, listWidth: listW,
						showScoreCol: hasScoreCol, showSpeedCol: hasSpeedCol, defaultSpeedKey: defaultSpeedKey,
					})
				}
			}).Key("starter-options-grid").
				Style(style.Width(style.Fill), style.Gap(pick(meta.onCanvas, t.Space.Rel.Group, float32(0)))).Label(tr("downloads.starter.heading"))
		})

		chosen := opts[st.starterChoice]
		s.renderStarterRecommendedArgsStrip("starter-recommended-args", chosen)
		s.renderStarterXcodeCLTHint(rec, chosen)

		notes := starterCardNotes(rec.Notes, chosen.Engine == "polystrata")
		collapseReveal("starter-notes-reveal", len(notes) > 0, 0, func() {
			prettyText(strings.Join(notes, tr("common.semicolon_separator"))).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		})
		s.renderStarterActionBar(st, chosen, meta.contextMode, meta.onCanvas)
	})
}
