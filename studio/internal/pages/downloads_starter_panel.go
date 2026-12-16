package pages

import (
	"cmp"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func wrapStarterPanelCard(c *ui.Context, onCanvas bool, minH float32, pad []float32, body func()) {
	t := tokens(c)
	col := ui.Column(c.Key("downloads-starter-card")).FillWidth().Gap(t.Space.Rel.Group).Transition(sizeHeightTransition(c))
	if onCanvas {
		col.Children(body)
		return
	}
	if minH > 0 {
		col.MinHeight(minH)
	}
	padX := t.Card.PaddingX
	if len(pad) == 1 {
		padX = pad[0]
	} else if len(pad) >= 2 {
		padX = pad[1]
	}
	innerW := max(float32(200), containerWidth(c, col, 0)-padX*2-2)
	applyMaterial(c, col.Padding(pad...), materialCard).Children(func() {
		withContainerWidthHint(c, innerW, body)
	})
}

func renderStarterDetectingPanel(c *ui.Context, onCanvas bool) {
	t := tokens(c)
	wrapStarterPanelCard(c, onCanvas, 340, []float32{t.Card.Padding}, func() {
		detecting := tr(c, "downloads.starter.badge.detecting")
		hWrapCenter(c, t.Space.Rel.Atomic, func() {
			heading(c, tr(c, "downloads.starter.heading"), 3)
			smBadge(c, detecting, stateActive, badgeSoft)
		}).FillWidth()
		if onCanvas {
			renderStarterDetectingCanvasSkeleton(c, detecting)
			return
		}
		renderStarterDetectingCardSkeleton(c, detecting)
	})
}

func renderStarterDetectingCanvasSkeleton(c *ui.Context, detecting string) {
	t := tokens(c)
	ui.Column(c.Key("starter-detecting-skeleton-rows")).FillWidth().Gap(t.Space.Rel.Group).Children(func() {
		for i := range 3 {
			applyMaterial(c, ui.Column(c.Key("starter-skel-row-"+string(rune('0'+i)))).FillWidth().MinHeight(68).Justify(ui.Center).Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), materialCard).Children(func() {
				components.Skeleton(c, components.SkeletonOptions{Lines: 2, Label: detecting})
			})
		}
	})
	applyMaterial(c, ui.Row(c.Key("starter-action-bar")).FillWidth().MinHeight(t.Control.MD+24).AlignItems(ui.Center).Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), materialCard).Children(func() {
		components.Skeleton(c, components.SkeletonOptions{Lines: 1, Label: detecting})
	})
}

func renderStarterDetectingCardSkeleton(c *ui.Context, detecting string) {
	t := tokens(c)
	prettyText(c, tr(c, "downloads.starter.detecting_desc")).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
	sunkenColumn(c, t.Space.Inset.NestedY, t.Space.Inset.NestedX, 0, func() {
		components.Skeleton(c, components.SkeletonOptions{Lines: 1, Label: tr(c, "downloads.starter.detecting_desc")})
	})
	ui.Column(c.Key("starter-detecting-skeleton-rows")).FillWidth().Gap(t.Space.Rel.Tight).Children(func() {
		for i := range 3 {
			applyMaterial(c, ui.Column(c.Key("starter-card-skel-row-"+string(rune('0'+i)))).FillWidth().MinWidth(0).MinHeight(68).
				Justify(ui.Center).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), materialSunken).Radius(t.Radius.Surface).Children(func() {
				components.Skeleton(c, components.SkeletonOptions{Lines: 2, Label: detecting})
			})
		}
	})
	cardDivider(c)
	ui.Row(c).FillWidth().MinHeight(t.Control.MD).AlignItems(ui.Center).Children(func() {
		components.Skeleton(c, components.SkeletonOptions{Lines: 1, Label: detecting})
	})
}

func (s *viewState) renderStarterBlockedPanel(c *ui.Context, rec core.StarterRecommendation, meta starterPanelMeta) {
	t := tokens(c)
	applyMaterial(c, ui.Column(c.Key("downloads-starter-card")).FillWidth().Gap(t.Space.Rel.Group).Padding(t.Card.PaddingY, t.Card.PaddingX).Transition(sizeHeightTransition(c)), materialCard).Children(func() {
		hWrapCenter(c, t.Space.Rel.Tight, func() {
			vGrow(c, t.Space.Rel.Atomic, func() {
				hWrapCenter(c, t.Space.Rel.Atomic, func() {
					heading(c, tr(c, "downloads.starter.heading"), 3)
					smBadge(c, tr(c, "downloads.starter.badge.unavailable"), stateWarning, badgeSoft)
				})
				if meta.hwSummary != "" {
					prettyText(c, trf(c, "downloads.starter.hw_line", "summary", meta.hwSummary)).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgSecondary)
				}
				prettyText(c, cmp.Or(deviceLabel(rec.Reason), tr(c, "downloads.starter.blocked_default"))).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
				if notes := localizedDeviceNotes(rec.Notes); len(notes) > 0 {
					prettyText(c, strings.Join(notes, tr(c, "common.semicolon_separator"))).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
				}
			})
			hWrapCenter(c, t.Space.Rel.Atomic, func() {
				outlineButton(c, tr(c, "downloads.starter.redetect")).Disabled(s.deviceCollectionBlocked()).OnClick(s.refreshDevice)
				button(c, tr(c, "downloads.starter.view_device")).OnClick(meta.openHwPopover)
				if meta.showCollapse {
					ghostButton(c, tr(c, "common.collapse")).OnClick(func() { s.setStarterPanelExpanded(false) })
				}
			})
		}).FillWidth()
	})
}

func (s *viewState) renderStarterPanelHeader(c *ui.Context, meta starterPanelMeta, optCount int) {
	t := tokens(c)
	hWrapCenter(c, t.Space.Rel.Tight, func() {
		hWrapCenter(c, t.Space.Rel.Tight, func() {
			countText := trf(c, "downloads.starter.options_count_badge", "count", optCount)
			if meta.onCanvas {
				heading(c, tr(c, "downloads.starter.heading"), 2)
				mutedNum(c, countText).Shrink(0).SingleLine()
			} else {
				heading(c, tr(c, "downloads.starter.heading"), 3)
				smBadge(c, countText, stateNeutral, badgeSoft)
			}
		}).Grow(1).MinWidth(0)
		studioTooltipGroup(c, ui.Row(c).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
			if meta.contextMode == "overview" {
				inlineButton(c, components.ButtonGhost, tr(c, "overview.rec.go_benchmarks")).OnClick(func() { s.switchWorkspace(workspaceBenchmark) })
			} else {
				refreshIconButton(c, tr(c, "downloads.starter.redetect"), s.device.Refreshing || s.actionBusy("refresh-device")).Disabled(s.deviceCollectionBlocked()).OnClick(s.refreshDevice)
			}
			if meta.showCollapse {
				outlineButton(c, tr(c, "common.collapse")).OnClick(func() { s.setStarterPanelExpanded(false) })
			}
		})
	}).FillWidth()
}

func renderStarterPanelHardwareStrip(c *ui.Context, meta starterPanelMeta) {
	if meta.hwSummary == "" || meta.onCanvas {
		return
	}
	t := tokens(c)
	applyMaterial(c, ui.Row(c.Key("starter-hardware-strip")).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), materialSunken).Children(func() {
		hWrapCenter(c, t.Space.Rel.Atomic, func() {
			renderBrandHardwareIcon(c, meta.hwSummary, 14, remixicon.Cpu, t.Color.FgSecondary)
			ui.Text(c, trf(c, "downloads.starter.hw_line", "summary", meta.hwSummary)).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).FontFeatures("tnum")
		}).Grow(1).MinWidth(0)
		inlineButton(c, components.ButtonGhost, tr(c, "downloads.starter.device_details")).OnClick(meta.openHwPopover)
	})
}

func (s *viewState) renderStarterXcodeCLTHint(c *ui.Context, rec core.StarterRecommendation, chosen starterOption) {
	t := tokens(c)
	needsXcodeCLT := chosen.Engine == "polystrata" && chosen.ModelFormat == "strata_pack" && slices.Contains(rec.Notes, "xcode_clt_missing")
	collapseReveal(c, "starter-xcode-clt-reveal", needsXcodeCLT, 0, func() {
		applyMaterial(c, ui.Row(c.Key("starter-xcode-clt-hint")).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedY), materialInset).Children(func() {
			smBadge(c, tr(c, "downloads.starter.xcode_badge"), stateWarning, badgeSoft)
			prettyText(c, tr(c, "downloads.starter.xcode_desc")).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
			ui.Text(c, "xcode-select --install").Selectable().FontSize(t.Type.Caption)
			outlineButton(c, tr(c, "downloads.action.copy_cmd")).Label(tr(c, "downloads.starter.copy_xcode_cmd_label")).OnClick(func() {
				s.copyDownloadText(c, tr(c, "downloads.copy_subject.install_cmd"), "xcode-select --install")
			})
		})
	})
}

func (s *viewState) renderStarterOptionsPanel(c *ui.Context, st *downloadsUIState, rec core.StarterRecommendation, opts []starterOption, meta starterPanelMeta) {
	t := tokens(c)
	wrapStarterPanelCard(c, meta.onCanvas, 0, []float32{t.Card.PaddingY, t.Card.PaddingX}, func() {
		s.renderStarterPanelHeader(c, meta, len(opts))
		renderStarterPanelHardwareStrip(c, meta)
		compactNoticeReveal(c, "starter-reason-notice", rec.Reason != "" && rec.Reason != "polystrata_hardware_fit" && rec.Reason != "benchmark_hardware_fit", 0, stateInfo, deviceLabel(rec.Reason))

		hasScoreCol, hasSpeedCol, defaultSpeedKey := starterAnyBenchmark(opts)
		ui.RadioGroup(c.Key("starter-options-grid"), func() {
			for i, opt := range opts {
				s.starterOptionTile(c, starterOptionTileSpec{
					st: st, idx: i, opt: opt, onCanvas: meta.onCanvas,
					showScoreCol: hasScoreCol, showSpeedCol: hasSpeedCol, defaultSpeedKey: defaultSpeedKey,
				})
			}
		}).FillWidth().Gap(pick(meta.onCanvas, t.Space.Rel.Group, t.Space.Rel.Tight)).Label(tr(c, "downloads.starter.heading"))

		chosen := opts[st.starterChoice]
		s.renderStarterRecommendedArgsStrip(c, "starter-recommended-args", chosen)
		s.renderStarterXcodeCLTHint(c, rec, chosen)

		notes := starterCardNotes(rec.Notes, chosen.Engine == "polystrata")
		collapseReveal(c, "starter-notes-reveal", len(notes) > 0, 0, func() {
			prettyText(c, trf(c, "downloads.starter.notes_line", "notes", strings.Join(notes, tr(c, "common.semicolon_separator")))).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		})
		s.renderStarterActionBar(c, st, chosen, meta.contextMode, meta.onCanvas)
	})
}
