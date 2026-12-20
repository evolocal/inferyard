package pages

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderPelicanGallery() {
	lb := s.ensureLeaderboardInited()
	t := design.TokensOf()
	if lb.pelicanError != "" {
		noticeBanner(noticeBannerOptions{
			Key:     "pelican-fetch-error",
			Kind:    design.StateDanger,
			Size:    bannerCompact,
			Message: trf("community.pelican.load_failed", "error", lb.pelicanError),
			Actions: func() {
				inlineButton(design.ButtonSecondary, tr("common.retry")).OnClick(func() {
					s.ensurePelicanLoaded(true)
					s.notify()
				})
			},
		})
	}
	if lb.pelicanFetching && len(lb.pelicanRows) == 0 {
		sunkenColumn(t.Space.Inset.Surface, t.Space.Inset.Page, t.Space.Rel.Tight, func() {
			hCenter(t.Space.Rel.Tight, func() {
				design.DotLoader(dots.PatternOrbit, 16, t.Color.Accent, tr("community.pelican.loading"))
				secondaryCaption(tr("community.pelican.loading"))
			})
			design.Skeleton(design.SkeletonOptions{Lines: 4, Label: tr("community.pelican.loading")})
		}).Key("pelican-loading")
		return
	}

	ui.Row().Key("pelican-toolbar").Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
		bindSignal(&lb.pelicanQuery, true)
		searchQueryBox(&lb.pelicanQuery, tr("community.pelican.search_placeholder"), 260).
			Key("pelican-search").
			Style(style.Grow(1), style.MinWidth(180))
		countText := trf("community.pelican.count", "loaded", len(lb.pelicanRows))
		if lb.pelicanHasTotal && lb.pelicanTotal > 0 {
			countText = trf("community.pelican.count_total", "loaded", len(lb.pelicanRows), "total", lb.pelicanTotal)
		}
		tertiaryCaption(countText).Style(style.SingleLine(true))
	})

	filtered := filterPelicanEntries(lb.pelicanRows, lb.pelicanQuery)
	if len(filtered) == 0 {
		emptyState(emptyStateOptions{
			Icon:        remixicon.Layers,
			Title:       tr("community.pelican.empty_title"),
			Description: tr("community.pelican.empty_desc"),
			Surface:     emptyCard,
		})
	} else {
		host := ui.Box().Key("pelican-grid-host").Style(style.Width(style.Fill), style.MinWidth(0))
		hostW := containerWidth(host, 680)
		cols := gridColumnsForWidth(hostW, 240, t.Space.Rel.Group, 3)
		host.Children(func() {
			ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
				for _, item := range filtered {
					s.renderPelicanCard(lb, item)
				}
			})
		})
	}

	hasMore := lb.pelicanHasTotal && len(lb.pelicanRows) < lb.pelicanTotal
	if !lb.pelicanHasTotal && len(lb.pelicanRows) > 0 && len(lb.pelicanRows)%pelicanPageSize == 0 {
		hasMore = true
	}
	if hasMore {
		ui.Row().Key("pelican-load-more").Style(style.Width(style.Fill), style.Justify(style.Center), style.Padding(t.Space.Inset.ControlY, 0)).Children(func() {
			lbl := tr(pick(lb.pelicanFetching, "community.pelican.loading", "community.pelican.load_more"))
			secondaryActionButton(lbl, lb.pelicanFetching).Disabled(lb.pelicanFetching).OnClick(func() {
				if !lb.pelicanFetching {
					s.loadPelicanSVGs(false)
					s.notify()
				}
			})
		})
	}
}

func filterPelicanEntries(rows []community.PublicSVGEntry, query string) []community.PublicSVGEntry {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return rows
	}
	out := make([]community.PublicSVGEntry, 0, len(rows))
	for _, r := range rows {
		if matchesHandleQuery(r.SubmitterLogin, q) {
			out = append(out, r)
			continue
		}
		fields := []string{
			r.ModelTitle, r.ArtifactID, r.ModelQuantization, r.Engine, r.Backend,
			r.HardwareLabel, r.HardwareClass, r.CaseID,
		}
		for _, f := range fields {
			if strings.Contains(strings.ToLower(f), q) {
				out = append(out, r)
				break
			}
		}
	}
	return out
}

func pelicanTitle(item community.PublicSVGEntry, metaIdx map[string]leaderboardArtifactMeta) (string, string) {
	meta := metaIdx[item.ArtifactID]
	title := strings.TrimSpace(meta.Title)
	if title == "" {
		title = strings.TrimSpace(item.ModelTitle)
	}
	if title == "" {
		title = item.ArtifactID
	}
	quant := strings.TrimSpace(meta.Quantization)
	if quant == "" {
		quant = strings.TrimSpace(item.ModelQuantization)
	}
	return title, quant
}

func (s *viewState) renderPelicanCard(lb *leaderboardUIState, item community.PublicSVGEntry) {
	t := design.TokensOf()
	title, quant := pelicanTitle(item, lb.metaIdx)
	cardKey := fmt.Sprintf("pelican-%d-%s", item.SubmissionID, item.CaseID)
	parsedSVG := lb.cachedPelicanSVG(item)

	card := design.ApplyMaterial(ui.Column().Key(cardKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY)), design.MaterialCard)
	card.Children(func() {
		preview := ui.Box().Key(cardKey+"-preview").Style(style.Width(style.Fill), style.Height(164), style.Radius(t.Radius.Control), style.Background(style.Hex("#ffffff")), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Align(style.Center), style.Justify(style.Center), style.Overflow(style.Clip), style.Cursor(style.CursorZoomIn)).Role(ui.RoleButton).Focusable().Label(trf("community.pelican.preview_aria", "model", title))

		preview.OnClick(func() {
			s.openPelicanLightbox(item)
			s.notify()
		})
		preview.Children(func() {
			if parsedSVG != nil {
				ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(t.Space.Inset.ControlY)).Draw(func(p *ui.Painter, r ui.Rect) {
					p.Image(parsedSVG, r, ui.Contain)
				})
				return
			}
			ui.Column().Style(style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				design.Icon(remixicon.Layers).Style(style.Width(20), style.Height(20), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
				tertiaryCaption(tr("community.pelican.click_to_inspect")).Style(style.SingleLine(true))
			})
		})

		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			el := ui.Text(title).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
			design.TooltipIfTruncated(el, title, title, t.Type.Caption, false)
			if quant != "" {
				smBadge(quant, design.StateNeutral, badgeSoft)
			}
		})

		hwLabel := strings.TrimSpace(item.HardwareLabel)
		if hwLabel == "" {
			hwLabel = formatHardwareFallback(item.HardwareClass)
		}
		metaLine := fmt.Sprintf("%s/%s · %s", item.Engine, item.Backend, hwLabel)
		tertiaryCaption(metaLine).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()

		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			if item.SpeedTPS != nil {
				captionNum(fmt.Sprintf("%.1f tok/s", *item.SpeedTPS)).Style(style.TextColor(t.Color.FgSecondary), style.SingleLine(true))
			}
			ui.Spacer()
			if strings.TrimSpace(item.SubmitterLogin) != "" {
				textButton("@" + item.SubmitterLogin).Key(cardKey + "-submitter").OnClick(func() {
					s.openPublicUserProfile(item.SubmitterLogin, "leaderboard")
				})
			} else {
				tertiaryCaption(formatShortISODate(item.VerifiedAt)).Style(style.SingleLine(true))
			}
		})
	})
}

func (s *viewState) renderPelicanLightboxDialog() {
	lb := &s.community.leaderboard
	if !lb.lightboxOpen || lb.lightboxItem == nil {
		if lb.lightboxStage != nil {
			s.releasePelicanSVGStage()
		}
		return
	}
	item := *lb.lightboxItem
	title, quant := pelicanTitle(item, lb.metaIdx)
	winSize := currentWindowSize()
	modalW := min(float32(920), max(float32(360), winSize.Width-64))
	stageH := min(float32(460), max(float32(260), winSize.Height-260))

	closeLightbox := func() {
		lb.lightboxOpen = false
		lb.lightboxItem = nil
		s.releasePelicanSVGStage()
		s.notify()
	}
	openSig := bindSignal(&lb.lightboxOpen, true, func(isOpen bool) {
		if !isOpen {
			lb.lightboxItem = nil
			s.releasePelicanSVGStage()
		}
	})
	studioDialogSig(openSig, design.DialogOptions{Label: title}, modalW, func(panel ui.Element) {
		panel.Key("pelican-lightbox-dialog")
		t := design.TokensOf()
		design.DialogScrollScaffold("pelican-lightbox-scroll",
			func() {
				hCenter(t.Space.Rel.Atomic, func() {
					truncText(title, t.Type.CardTitle, 600, t.Color.FgPrimary, false)
					if quant != "" {
						smBadge(quant, design.StateNeutral, badgeSoft)
					}
					smBadge(item.CaseID, design.StateNeutral, badgeSoft)
				})
			},
			func() {
				s.renderPelicanLightboxStage(lb, item, stageH)
				s.renderPelicanLightboxMeta(item, closeLightbox)
			},
			func() {
				outlineButton(tr("common.close")).OnClick(closeLightbox)
				ui.Spacer()
				leadingIconButton(design.ButtonSecondary, remixicon.Copy, tr("community.pelican.copy_svg")).OnClick(func() {
					s.copyToClipboardKeys(item.SVG, "community.pelican.copied", "community.pelican.copy_failed")
				})
			},
		)
	})
}

func (s *viewState) renderPelicanLightboxStage(lb *leaderboardUIState, item community.PublicSVGEntry, stageH float32) {
	t := design.TokensOf()
	box := ui.Box().Key("pelican-lightbox-stage").Style(style.Width(style.Fill), style.Height(stageH), style.Radius(t.Radius.Control), style.Background(style.Hex("#ffffff")), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Align(style.Center), style.Justify(style.Center), style.Overflow(style.Clip))
	box.Children(func() {
		if s.ensurePelicanLightboxStage(item.SVG) && lb.lightboxStage != nil && lb.lightboxStage.native() != nil {
			ui.WebView(lb.lightboxStage.native()).Key("pelican-lightbox-webview").Style(style.Width(style.Fill), style.Height(style.Fill))
			return
		}
		if parsed := lb.cachedPelicanSVG(item); parsed != nil {
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(t.Space.Inset.Surface)).Draw(func(p *ui.Painter, r ui.Rect) {
				p.Image(parsed, r, ui.Contain)
			})
			return
		}
		tertiaryCaption(tr("community.pelican.preview_unavailable"))
	})
}

func (s *viewState) renderPelicanLightboxMeta(item community.PublicSVGEntry, onClose func()) {
	t := design.TokensOf()
	hwLabel := strings.TrimSpace(item.HardwareLabel)
	if hwLabel == "" {
		hwLabel = formatHardwareFallback(item.HardwareClass)
	}
	sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			smBadge(item.Engine+"/"+item.Backend, design.StateNeutral, badgeSoft)
			secondaryCaption(hwLabel).Style(style.SingleLine(true))
			if item.SpeedTPS != nil {
				captionNum(fmt.Sprintf("%.1f tok/s", *item.SpeedTPS)).Style(style.SingleLine(true))
			}
			if item.VerifiedAt != "" {
				tertiaryCaption(formatShortISODate(item.VerifiedAt)).Style(style.SingleLine(true))
			}
			ui.Spacer()
			if strings.TrimSpace(item.SubmitterLogin) != "" {
				textButton("@" + item.SubmitterLogin).Key("pelican-lightbox-submitter").OnClick(func() {
					if onClose != nil {
						onClose()
					}
					s.openPublicUserProfile(item.SubmitterLogin, "leaderboard")
				})
			}
		})
	}).Key("pelican-lightbox-meta")
}
