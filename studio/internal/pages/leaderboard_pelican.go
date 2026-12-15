package pages

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/community"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderPelicanGallery(c *ui.Context) {
	lb := s.ensureLeaderboardInited()
	t := tokens(c)
	if lb.pelicanError != "" {
		noticeBanner(c, noticeBannerOptions{
			Key:     "pelican-fetch-error",
			Kind:    stateDanger,
			Size:    bannerCompact,
			Message: trf(c, "community.pelican.load_failed", "error", lb.pelicanError),
			Actions: func() {
				if inlineButton(c, components.ButtonSecondary, tr(c, "common.retry")).Clicked() {
					s.ensurePelicanLoaded(true)
				}
			},
		})
	}
	if lb.pelicanFetching && len(lb.pelicanRows) == 0 {
		sunkenColumn(c.Key("pelican-loading"), t.Density.Section, t.Density.Page, t.Density.Row, func() {
			hCenter(c, t.Density.Row, func() {
				dotLoader(c, dots.PatternOrbit, 16, t.Color.Accent, tr(c, "community.pelican.loading"))
				secondaryCaption(c, tr(c, "community.pelican.loading"))
			})
			components.Skeleton(c, components.SkeletonOptions{Lines: 4, Label: tr(c, "community.pelican.loading")})
		})
		return
	}

	ui.Row(c.Key("pelican-toolbar")).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Density.Row).Children(func() {
		searchQueryBox(c.Key("pelican-search"), &lb.pelicanQuery, tr(c, "community.pelican.search_placeholder"), 260).
			Grow(1).MinWidth(180)
		countText := trf(c, "community.pelican.count", "loaded", len(lb.pelicanRows))
		if lb.pelicanHasTotal && lb.pelicanTotal > 0 {
			countText = trf(c, "community.pelican.count_total", "loaded", len(lb.pelicanRows), "total", lb.pelicanTotal)
		}
		tertiaryCaption(c, countText).SingleLine()
	})

	filtered := filterPelicanEntries(lb.pelicanRows, lb.pelicanQuery)
	if len(filtered) == 0 {
		emptyState(c, emptyStateOptions{
			Icon:        remixicon.Layers,
			Title:       tr(c, "community.pelican.empty_title"),
			Description: tr(c, "community.pelican.empty_desc"),
			Surface:     emptyCard,
		})
		return
	}

	host := ui.Box(c.Key("pelican-grid-host")).FillWidth().MinWidth(0)
	hostW := containerWidth(c, host, 680)
	cols := gridColumnsForWidth(c, hostW, 240, t.Density.CardGap, 3)
	host.Children(func() {
		ui.Grid(c).FillWidth().Columns(cols).Gap(t.Density.CardGap).Children(func() {
			for _, item := range filtered {
				s.renderPelicanCard(c, lb, item)
			}
		})
	})

	hasMore := lb.pelicanHasTotal && len(lb.pelicanRows) < lb.pelicanTotal
	if !lb.pelicanHasTotal && len(lb.pelicanRows) > 0 && len(lb.pelicanRows)%pelicanPageSize == 0 {
		hasMore = true
	}
	if hasMore {
		ui.Row(c.Key("pelican-load-more")).FillWidth().Justify(ui.Center).Padding(t.Density.Tight, 0).Children(func() {
			lbl := tr(c, pick(lb.pelicanFetching, "community.pelican.loading", "community.pelican.load_more"))
			btn := secondaryActionButton(c, lbl, lb.pelicanFetching).Disabled(lb.pelicanFetching)
			if !lb.pelicanFetching && btn.Clicked() {
				s.loadPelicanSVGs(false)
			}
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
		fields := []string{
			r.ModelTitle, r.ArtifactID, r.ModelQuantization, r.Engine, r.Backend,
			r.HardwareLabel, r.HardwareClass, r.SubmitterLogin, r.CaseID,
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

func (s *viewState) renderPelicanCard(c *ui.Context, lb *leaderboardUIState, item community.PublicSVGEntry) {
	t := tokens(c)
	title, quant := pelicanTitle(item, lb.metaIdx)
	cardKey := fmt.Sprintf("pelican-%d-%s", item.SubmissionID, item.CaseID)
	parsedSVG := lb.cachedPelicanSVG(item)

	card := applyMaterial(c, ui.Column(c.Key(cardKey)).FillWidth().MinWidth(0).Gap(t.Density.Tight).
		Padding(t.Density.Row), materialCard)
	card.Children(func() {
		preview := ui.Box(c.Key(cardKey+"-preview")).FillWidth().Height(164).
			Radius(t.Radius.Control).Background(ui.Hex("#ffffff")).Border(1, t.Color.BorderSubtle).
			AlignItems(ui.Center).Justify(ui.Center).Clip().
			Role(ui.RoleButton).Focusable().Label(trf(c, "community.pelican.preview_aria", "model", title)).
			Cursor(ui.CursorZoomIn)
		if preview.Clicked() {
			s.openPelicanLightbox(item)
		}
		preview.Children(func() {
			if parsedSVG != nil {
				ui.Box(c).Fill().Padding(t.Density.Tight).Draw(func(p *ui.Painter, r ui.Rect) {
					p.Image(parsedSVG, r, ui.Contain)
				})
				return
			}
			ui.Column(c).AlignItems(ui.Center).Gap(4).Children(func() {
				remixicon.Icon(c, remixicon.Layers, 20, t.Color.FgTertiary, preview)
				tertiaryCaption(c, tr(c, "community.pelican.click_to_inspect")).SingleLine()
			})
		})

		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Density.Tight).Children(func() {
			el := ui.Text(c, title).FontSize(t.Type.Caption).FontWeight(600).TextColor(t.Color.FgPrimary).
				Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
			studioTooltipIfTruncated(c, el, title, title, t.Type.Caption, false)
			if quant != "" {
				smBadge(c, quant, stateNeutral, badgeSoft)
			}
		})

		hwLabel := strings.TrimSpace(item.HardwareLabel)
		if hwLabel == "" {
			hwLabel = formatHardwareFallback(item.HardwareClass)
		}
		metaLine := fmt.Sprintf("%s/%s · %s", item.Engine, item.Backend, hwLabel)
		tertiaryCaption(c, metaLine).MinWidth(0).SingleLine().TruncateMiddle()

		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Density.Tight).Children(func() {
			if item.SpeedTPS != nil {
				captionNum(c, fmt.Sprintf("%.1f tok/s", *item.SpeedTPS)).TextColor(t.Color.FgSecondary).SingleLine()
			}
			ui.Spacer(c)
			if strings.TrimSpace(item.SubmitterLogin) != "" {
				if textButton(c.Key(cardKey+"-user"), "@"+item.SubmitterLogin).Clicked() {
					s.openPublicUserProfile(item.SubmitterLogin, "leaderboard")
				}
			} else {
				tertiaryCaption(c, formatShortISODate(item.VerifiedAt)).SingleLine()
			}
		})
	})
}

func (s *viewState) renderPelicanLightboxDialog(c *ui.Context) {
	lb := &s.community.leaderboard
	if !lb.lightboxOpen || lb.lightboxItem == nil {
		if lb.lightboxStage != nil {
			s.releasePelicanSVGStage()
		}
		return
	}
	item := *lb.lightboxItem
	title, quant := pelicanTitle(item, lb.metaIdx)
	open := lb.lightboxOpen
	winW, winH := c.Size()
	modalW := min(float32(920), max(float32(360), winW-64))
	stageH := min(float32(460), max(float32(260), winH-260))

	studioDialogWidth(c.Key("pelican-lightbox-dialog"), &open, components.DialogOptions{Label: title}, modalW, func(panel ui.Element) {
		panel.Children(func() {
			t := tokens(c)
			design.DialogScrollScaffold(c, "pelican-lightbox-scroll",
				func() {
					hCenter(c, t.Density.Tight, func() {
						truncText(c, title, t.Type.CardTitle, 600, t.Color.FgPrimary, false)
						if quant != "" {
							smBadge(c, quant, stateNeutral, badgeSoft)
						}
						smBadge(c, item.CaseID, stateNeutral, badgeSoft)
					})
				},
				func() {
					s.renderPelicanLightboxStage(c, lb, item, stageH)
					s.renderPelicanLightboxMeta(c, item, &open)
				},
				func() {
					if outlineButton(c, tr(c, "common.close")).Clicked() {
						open = false
					}
					ui.Spacer(c)
					if leadingIconButton(c, components.ButtonGhost, remixicon.ExternalLink, tr(c, "community.action.open_in_browser")).Clicked() {
						c.OpenURLThen(community.PelicanWebURL(), nil)
					}
					if leadingIconButton(c, components.ButtonSecondary, remixicon.Copy, tr(c, "community.pelican.copy_svg")).Clicked() {
						s.copyToClipboardKeys(c, item.SVG, "community.pelican.copied", "community.pelican.copy_failed")
					}
				},
			)
		})
	})
	lb.lightboxOpen = open
	if !lb.lightboxOpen {
		lb.lightboxItem = nil
		s.releasePelicanSVGStage()
	}
}

func (s *viewState) renderPelicanLightboxStage(c *ui.Context, lb *leaderboardUIState, item community.PublicSVGEntry, stageH float32) {
	t := tokens(c)
	box := ui.Box(c.Key("pelican-lightbox-stage")).FillWidth().Height(stageH).
		Radius(t.Radius.Control).Background(ui.Hex("#ffffff")).Border(1, t.Color.BorderSubtle).
		AlignItems(ui.Center).Justify(ui.Center).Clip()
	box.Children(func() {
		if s.ensurePelicanLightboxStage(item.SVG) && lb.lightboxStage != nil && lb.lightboxStage.native() != nil {
			ui.WebView(c.Key("pelican-lightbox-webview"), lb.lightboxStage.native()).Fill()
			return
		}
		if parsed := lb.cachedPelicanSVG(item); parsed != nil {
			ui.Box(c).Fill().Padding(t.Density.Section).Draw(func(p *ui.Painter, r ui.Rect) {
				p.Image(parsed, r, ui.Contain)
			})
			return
		}
		tertiaryCaption(c, tr(c, "community.pelican.preview_unavailable"))
	})
}

func (s *viewState) renderPelicanLightboxMeta(c *ui.Context, item community.PublicSVGEntry, dialogOpen *bool) {
	t := tokens(c)
	hwLabel := strings.TrimSpace(item.HardwareLabel)
	if hwLabel == "" {
		hwLabel = formatHardwareFallback(item.HardwareClass)
	}
	sunkenColumn(c.Key("pelican-lightbox-meta"), t.Density.Row, t.Density.Stack, t.Density.Tight, func() {
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Density.Row).Children(func() {
			smBadge(c, item.Engine+"/"+item.Backend, stateNeutral, badgeSoft)
			secondaryCaption(c, hwLabel).SingleLine()
			if item.SpeedTPS != nil {
				captionNum(c, fmt.Sprintf("%.1f tok/s", *item.SpeedTPS)).SingleLine()
			}
			if item.VerifiedAt != "" {
				tertiaryCaption(c, formatShortISODate(item.VerifiedAt)).SingleLine()
			}
			ui.Spacer(c)
			if strings.TrimSpace(item.SubmitterLogin) != "" {
				if textButton(c.Key("pelican-lightbox-user"), "@"+item.SubmitterLogin).Clicked() {
					*dialogOpen = false
					s.openPublicUserProfile(item.SubmitterLogin, "leaderboard")
				}
			}
		})
	})
}
