package pages

import (
	"cmp"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func modelCardGridColumns(c *ui.Context, count int) int {
	if count <= 0 || compactLayout(c) {
		return 1
	}
	contentW := estimatedContentWidth(c)
	return gridColumnsForWidth(c, contentW, 360, tokens(c).Space.Rel.Group, 3)
}

func modelCardInnerRadius(t designTokens) float32 { return t.Radius.Inset }

func modelCardShell(c *ui.Context, key string, selected bool, body func()) {
	modelCardShellLabeled(c, key, "", selected, body)
}

func modelCardShellLabeled(c *ui.Context, key, ariaLabel string, selected bool, body func()) ui.Element {
	t := tokens(c)
	rad := t.Radius.Surface
	cardBox := ui.Column(c.Key(key)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Padding(t.Card.PaddingY, t.Card.PaddingX).Radius(rad)
	if ariaLabel != "" {
		cardBox.Role(ui.RoleGroup).Label(ariaLabel)
	}
	bg, border, elev := t.Color.Surface, t.Color.BorderDefault, t.Elevation.XS
	if selected {
		if c.Theme().Dark {
			bg = t.Color.Elevated
		}
		border = t.Color.Accent
		applyAccentBorderOverlay(cardBox, t.Color.Accent, rad)
	} else if cardBox.Hovered() {
		if c.Theme().Dark {
			bg = t.Color.Elevated
		}
		border, elev = t.Color.BorderStrong, t.Elevation.MD
	}
	cardBox.Background(bg)
	if !selected {
		cardBox.Border(1, border)
	}
	applyShadow(cardBox, elev)
	innerW := max(float32(200), containerWidth(c, cardBox, 0)-t.Card.PaddingX*2-2)
	cardBox.Children(func() { withContainerWidthHint(c, innerW, body) })
	return cardBox
}

func modelCardLocalSourcePill(c *ui.Context, fullPath string) {
	t := tokens(c)
	label := tr(c, "models.card.local_file")
	if dir := localModelParentDirName(fullPath); dir != "" {
		label = trf(c, "models.card.local_badge_dir", "dir", dir)
	}
	tip := cmp.Or(strings.TrimSpace(fullPath), label)
	row := ui.Row(c).MinWidth(0).MaxWidthPercent(100).MinHeight(t.Control.SM).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic)
	var el ui.Element
	row.Children(func() {
		components.Icon(c, remixicon.HardDrive).Size(13, 13).Shrink(0).TextColor(t.Color.FgTertiary)
		el = secondaryCaption(c, label).MinWidth(0).SingleLine().TruncateMiddle()
	})
	tooltipOnParentIfCut(c, row, el, label, tip, t.Type.Caption)
}

func (s *viewState) modelCardHomepageButtons(c *ui.Context, title string, links []modelHomepageLink) {
	if len(links) == 0 {
		return
	}
	t := tokens(c)
	studioTooltipGroup(c, ui.Row(c).Shrink(0).Height(t.Control.SM).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
		for _, link := range links {
			s.modelCardHomepageIconButton(c, title, link.URL, link.SourceLabel)
		}
	})
}

func (s *viewState) modelCardHomepageIconButton(c *ui.Context, title, repoURL, sourceLabel string) {
	if repoURL == "" {
		return
	}
	t := tokens(c)
	label := trf(c, "models.card.homepage_label", "name", title)
	if sourceLabel != "" {
		label = trf(c, "models.card.homepage_source_label", "source", sourceLabel, "name", title)
	}
	btn := ui.Box(c.Key("homepage-"+sourceLabel+"-"+repoURL)).Size(t.Control.SM, t.Control.SM).Shrink(0).
		AlignItems(ui.Center).Justify(ui.Center).Radius(t.Radius.SM).Role(ui.RoleButton).Focusable().Label(label)
	applyHoverPressBg(btn, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false).Children(func() {
		renderModelSourceLogo(c, repoURL, sourceLabel, 15, t.Color.FgSecondary)
	})
	studioTooltipVisual(c, btn, label+"\n"+repoURL)
	if btn.Clicked() {
		s.openDownloadURL(c, title, repoURL)
	}
}

func (s *viewState) modelDeleteActionButton(c *ui.Context, m core.ModelAsset, pending *pendingAssetDelete) {
	if m.Deletable {
		cardDangerIconButton(c, remixicon.Trash, trf(c, "models.action.delete_label", "name", m.Name)).
			Disabled(s.busy || pending.inspecting).OnClick(func() {
			s.openDeleteConfirm(pending, assetDeleteTarget{kind: "model", name: m.Name, path: m.Path, format: m.Format, sizeBytes: m.SizeBytes})
		})
	}
}

func modelCardSummarySlot(c *ui.Context, text string, warn bool) {
	t := tokens(c)
	ui.Row(c).FillWidth().MinWidth(0).MinHeight(max(18, t.Type.Caption*1.55)).AlignItems(ui.Center).Children(func() {
		if text == "" {
			return
		}
		el := ui.Text(c, text).FontSize(t.Type.Caption).TextColor(pick(warn, stateColor(c, stateWarning), t.Color.FgSecondary)).Grow(1).MinWidth(0).MaxLines(2)
		studioTooltipIfTruncated(c, el, text, text, t.Type.Caption, false)
	})
}

func renderModelCardSpecRow(c *ui.Context, formatBadge string, specs []string) {
	hWrapCenter(c, tokens(c).Space.Rel.Tight, func() {
		if formatBadge != "" {
			inlineBadge(c, formatBadge, stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
		}
		for _, spec := range specs {
			captionNum(c, spec).SingleLine()
		}
	}).FillWidth()
}

const installedModelIconSize = 36

type installedModelCardOpts struct {
	key, title, iconHint, summaryText, sizeVal string
	selected, summaryWarn, useCatalogMeta      bool
	showFormat                                 bool
	model                                      core.ModelAsset
	engines                                    modelEngineChoices
	catalogMatch                               *core.CatalogEntry
	homepages                                  []modelHomepageLink
	headerBadge, middleBody, footerActions     func()
}

func installedModelKey(m core.ModelAsset) string {
	return m.Name + "|" + m.Path
}

func renderInstalledModelTitle(c *ui.Context, opts installedModelCardOpts) {
	t := tokens(c)
	ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
		ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			titleEl := ui.Text(c, opts.title).Bold().FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).
				Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
			if opts.summaryText != "" && !opts.summaryWarn && opts.model.Available {
				studioTooltipVisual(c, titleEl, opts.title+"\n"+opts.summaryText)
			} else {
				studioTooltipIfTruncated(c, titleEl, opts.title, opts.title, t.Type.Body, true)
			}
			if opts.headerBadge != nil {
				opts.headerBadge()
			}
		})
		if opts.sizeVal != "" {
			ui.Text(c, opts.sizeVal).FontWeight(600).FontSize(t.Type.Caption).FontFeatures("tnum").
				TextColor(t.Color.FgPrimary).Shrink(0).SingleLine()
		}
	})
}

func (s *viewState) renderInstalledModelCard(c *ui.Context, opts installedModelCardOpts) {
	t, m := tokens(c), opts.model
	var params, quant string
	if opts.catalogMatch != nil {
		params, quant = opts.catalogMatch.Parameters, opts.catalogMatch.Quantization
	}
	params, quant = cmp.Or(params, inferModelParamBadge(opts.title)), cmp.Or(quant, inferModelQuantBadge(opts.title))
	archVal := formatModelBrandArch(m.Architecture)
	if archVal == "" && opts.useCatalogMeta && opts.catalogMatch != nil {
		archVal = formatModelBrandArch(opts.catalogMatch.Architecture)
	}
	ctxVal := ""
	if m.ContextLength != nil && *m.ContextLength > 0 {
		ctxVal = starterContextShort(*m.ContextLength)
	} else if opts.useCatalogMeta && opts.catalogMatch != nil && opts.catalogMatch.RecommendedContext > 0 {
		ctxVal = starterContextShort(opts.catalogMatch.RecommendedContext)
	}

	modelCardShellLabeled(c, opts.key, opts.title, opts.selected, func() {
		ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(t.Space.Rel.Tight).Children(func() {
			modelIconBox(c, opts.iconHint, installedModelIconSize, modelCardInnerRadius(t))
			ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
				renderInstalledModelTitle(c, opts)
				renderModelCardSpecRow(c, pick(opts.showFormat, core.ModelFormatLabel(m.Format), ""), nonEmptyStrings(params, quant, archVal, ctxVal))
			})
		})
		ui.Column(c).FillWidth().MinWidth(0).Gap(0).Children(func() {
			s.renderModelEngines(c, m, opts.engines, opts.catalogMatch)
			if opts.middleBody != nil {
				opts.middleBody()
			}
		})
		if opts.summaryText != "" && (opts.summaryWarn || !m.Available) {
			modelCardSummarySlot(c, opts.summaryText, opts.summaryWarn)
		}
		ui.Column(c.Key("installed-card-footer-" + opts.key)).FillWidth().Grow(1).Justify(ui.End).Gap(t.Space.Rel.Tight).Children(func() {
			cardDivider(c)
			hCenter(c, t.Space.Rel.Tight, func() {
				if len(opts.homepages) > 0 {
					s.modelCardHomepageButtons(c, opts.title, opts.homepages)
					ui.Box(c).Grow(1)
				} else {
					ui.Box(c).Grow(1).MinWidth(0).Children(func() { modelCardLocalSourcePill(c, m.Path) })
				}
				studioTooltipGroup(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), opts.footerActions)
			}).FillWidth().MinWidth(0)
		})
	})
}

func (s *viewState) installedModelCard(c *ui.Context, m core.ModelAsset, inventory modelEngineInventory, pending *pendingAssetDelete) {
	t := tokens(c)
	engines := s.modelEngineChoices(m, inventory)
	titleText := cmp.Or(strings.TrimSpace(m.Name), modelLabel(m))
	homepages, catalogMatch := s.installedModelHomepages(m, s.effectiveDownloadSource())
	summaryText, summaryWarn := "", false
	if !m.Available {
		if reason := cmp.Or(strings.TrimSpace(deviceLabel(m.Reason)), strings.TrimSpace(m.Reason)); reason != "" {
			summaryText, summaryWarn = trf(c, "common.unavailable_reason", "reason", reason), true
		}
	} else if catalogMatch != nil && catalogMatch.Summary != "" {
		summaryText = catalogMatch.Summary
	}
	sizeVal := ""
	if m.SizeBytes != nil && *m.SizeBytes > 0 {
		sizeVal = compactAssetBytes(*m.SizeBytes)
	}
	modelKey := installedModelKey(m)
	s.renderInstalledModelCard(c, installedModelCardOpts{
		key: "installed-model-card-" + modelKey, title: titleText, iconHint: titleText + " " + s.modelIconHint(m.Name),
		selected: (s.standalone.drawerOpen && s.standalone.modelName == m.Name) || (s.serviceParams.open && s.serviceParams.model == m.Name),
		model:    m, engines: engines, catalogMatch: catalogMatch, homepages: homepages, summaryText: summaryText, summaryWarn: summaryWarn,
		sizeVal: sizeVal, useCatalogMeta: true, showFormat: m.Format != "",
		headerBadge: func() { s.renderModelStandaloneBadge(c, m) },
		middleBody: func() {
			standaloneSub := s.prepareModelStandaloneSubrow(m)
			collapseRevealPadded(c, "installed-model-standalone-subrow-"+modelKey, standaloneSub.visible(), collapseSpacing{Top: t.Space.Inset.NestedX}, func() {
				s.renderModelStandaloneSubrow(c, m, standaloneSub)
			})
		},
		footerActions: func() {
			s.modelCardDirHoverButton(c, "local-"+modelKey, m.Name, m.Path, true)
			s.modelDeleteActionButton(c, m, pending)
			modelTaskAction(c, s, m)
		},
	})
}

func nonEmptyStrings(items ...string) []string {
	var out []string
	for _, item := range items {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (s *viewState) remoteInstalledModelCard(c *ui.Context, node core.NodeSnapshot, inventory modelEngineInventory, m core.ModelAsset, pending *pendingAssetDelete) {
	name := cmp.Or(m.Name, remotePathBase(m.Path))
	engines := s.modelEngineChoices(m, inventory)
	homepages, catalogMatch := s.remoteInstalledModelHomepages(node, m, s.nodes.remoteModelSource)
	summaryText := ""
	if catalogMatch != nil && catalogMatch.Summary != "" {
		summaryText = catalogMatch.Summary
	}
	sizeVal := ""
	if m.SizeBytes != nil && *m.SizeBytes > 0 {
		sizeVal = formatDownloadBytes(*m.SizeBytes)
	}
	s.renderInstalledModelCard(c, installedModelCardOpts{
		key: "remote-inst-model-" + m.Path, title: name, iconHint: name,
		selected: s.serviceParams.open && s.serviceParams.model == name,
		model:    m, engines: engines, catalogMatch: catalogMatch, homepages: homepages, summaryText: summaryText, sizeVal: sizeVal, showFormat: true,
		headerBadge: func() {
			if !m.Available {
				inlineBadge(c, tr(c, "common.unavailable"), stateWarning, badgeOptions{Style: badgeDot, Size: sizeSM})
			}
		},
		footerActions: func() {
			s.modelCardDirHoverButton(c, "remote-"+node.Record.NodeID+"-"+m.Path, name, m.Path, false)
			if m.Deletable {
				cardDangerIconButton(c, remixicon.Trash, tr(c, "nodes.lib.delete_remote_asset")).
					Label(tr(c, "nodes.lib.delete_remote_asset") + " · " + name).
					Disabled(!node.Online || s.busy).OnClick(func() {
					s.openRemoteDeleteConfirm(pending, node.Record.NodeID, "model", name, m.Path, m.DeletePath, m.SizeBytes)
				})
			}
		},
	})
}

type catalogModelCardOpts struct {
	key, fitText, sourceLabel       string
	entry                           core.CatalogEntry
	selected, downloaded            bool
	downloading, otherHost          bool
	fitKind                         stateKind
	homepages                       []modelHomepageLink
	onDetails, renderDownloadAction func()
}

func renderCatalogModelCardHeader(c *ui.Context, opts catalogModelCardOpts, title, sizeText string) {
	t, entry := tokens(c), opts.entry
	ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Start).Gap(t.Space.Rel.Tight).Children(func() {
		modelIconBox(c, title+" "+entry.ID+" "+entry.URL, 36, modelCardInnerRadius(t))
		ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
			titleNatW, _ := c.MeasureText(0, ui.Span{Text: title, Size: t.Type.Body, Weight: 700})
			hWrapCenter(c, t.Space.Rel.Tight, func() {
				titleEl := ui.Text(c, title).Bold().FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).
					Grow(1).MinWidth(min(float32(140), titleNatW+2)).MaxWidthPercent(100).SingleLine().TruncateMiddle()
				studioTooltipIfTruncated(c, titleEl, title, title, t.Type.Body, true)
				if opts.fitText != "" {
					inlineBadge(c, opts.fitText, opts.fitKind, badgeOptions{Style: badgeSoft, Size: sizeSM})
				}
				if isHuggingFaceOnlyCatalogEntry(entry) {
					renderHuggingFaceOnlyBadge(c)
				}
				if opts.downloaded {
					inlineBadge(c, tr(c, "downloads.metric.downloaded"), stateSuccess, badgeOptions{Style: badgeSoft, Size: sizeSM})
				} else if opts.downloading {
					inlineBadge(c, tr(c, "common.state.downloading"), stateActive, badgeOptions{Style: badgeSoft, Size: sizeSM})
				}
			}).FillWidth().MinWidth(0)
			specParts := nonEmptyStrings(entry.Parameters, entry.Quantization)
			if entry.RecommendedContext > 0 {
				specParts = append(specParts, starterContextShort(entry.RecommendedContext))
			}
			if entry.MinRAMBytes > 0 {
				specParts = append(specParts, tr(c, "models.card.metric.ram")+" "+formatDownloadBytes(entry.MinRAMBytes))
			}
			renderModelCardSpecRow(c, core.ModelFormatLabel(modelCatalogFormat(entry)), specParts)
		})
		ui.Text(c, sizeText).FontWeight(600).FontSize(t.Type.Caption).FontFeatures("tnum").
			TextColor(t.Color.FgPrimary).Shrink(0).SingleLine()
	})
}

func (s *viewState) renderCatalogModelCardFooter(c *ui.Context, opts catalogModelCardOpts, title, repoSlug string) {
	t, entry := tokens(c), opts.entry
	vStack(c, t.Space.Rel.Tight, func() {
		cardDivider(c)
		hWrapCenter(c, t.Space.Rel.Tight, func() {
			ui.Row(c).Grow(1).MinWidth(140).MaxWidthPercent(100).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				s.modelCardHomepageButtons(c, title, opts.homepages)
				if opts.otherHost {
					platText := core.PlatformLabel(entry.Platform)
					platEl := tertiaryCaption(c, platText).MinWidth(0).SingleLine()
					studioTooltipIfTruncated(c, platEl, platText, platText, t.Type.Caption, false)
				} else {
					hCenter(c, t.Space.Rel.Atomic, func() {
						renderBrandEngineIcon(c, entry.Family, 12, t.Color.FgSecondary)
						engText := modelCatalogEngineLabel(entry)
						engEl := secondaryCaption(c, engText).MinWidth(0).SingleLine()
						studioTooltipIfTruncated(c, engEl, engText, engText, t.Type.Caption, false)
					}).MinWidth(0).Shrink(0)
				}
				if repoSlug != "" {
					slugEl := ui.Text(c, repoSlug).FontSize(t.Type.ShellDetail).TextColor(t.Color.FgTertiary).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
					studioTooltipIfTruncated(c, slugEl, repoSlug, repoSlug, t.Type.ShellDetail, false)
				}
			})
			studioTooltipGroup(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
				cardGhostIconButton(c, remixicon.Info, tr(c, "downloads.models.details_urls")).
					Label(trf(c, "downloads.models.details_label", "id", entry.ID)).OnClick(opts.onDetails)
				if opts.renderDownloadAction != nil {
					opts.renderDownloadAction()
				}
			})
		}).FillWidth().MinWidth(0)
	})
}

func (s *viewState) renderCatalogModelCard(c *ui.Context, opts catalogModelCardOpts) {
	entry := opts.entry
	title := modelCatalogTitle(entry)
	sizeText := pick(entry.Bytes > 0, catalogHumanSize(entry.Bytes), tr(c, "downloads.models.dir_weights"))
	repoSlug := ""
	if len(opts.homepages) > 0 {
		repoSlug = modelCatalogRepoSlug(opts.homepages[0].URL)
	}
	modelCardShellLabeled(c, opts.key, title, opts.selected, func() {
		renderCatalogModelCardHeader(c, opts, title, sizeText)
		modelCardSummarySlot(c, entry.Summary, false)
		ui.Spacer(c)
		s.renderCatalogModelCardFooter(c, opts, title, repoSlug)
	})
}
