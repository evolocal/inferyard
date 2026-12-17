package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func modelCardGridColumns(count int) int {
	if count <= 0 || compactLayout() {
		return 1
	}
	contentW := estimatedContentWidth()
	return gridColumnsForWidth(contentW, 360, tokens().Space.Rel.Group, 3)
}

func modelCardInnerRadius(t designTokens) float32 { return t.Radius.Inset }

func modelCardShell(key string, selected bool, body func()) {
	modelCardShellLabeled(key, "", selected, body)
}

func modelCardShellLabeled(key, ariaLabel string, selected bool, body func()) ui.Element {
	c := ui.Current()
	t := tokens()
	rad := t.Radius.Surface
	attrs := []style.Attr{
		style.Width(style.Fill), style.MinWidth(0),
		style.Gap(t.Space.Rel.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX), style.Radius(rad),
	}
	bg, elev := t.Color.Surface, t.Elevation.XS
	if selected {
		if c.Theme().Dark {
			bg = t.Color.Elevated
		}
		attrs = append(attrs, style.Background(bg))
	} else {
		hoverAttrs := []style.Attr{style.BorderColor(t.Color.BorderStrong)}
		if c.Theme().Dark {
			hoverAttrs = append(hoverAttrs, style.Background(t.Color.Elevated))
		}
		attrs = append(attrs,
			style.Background(bg),
			style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault),
			style.Hover(hoverAttrs...),
		)
	}
	cardBox := ui.Column().Key(key).Style(attrs...)
	if ariaLabel != "" {
		cardBox.Role(ui.RoleGroup).Label(ariaLabel)
	}
	if selected {
		applyAccentBorderOverlay(cardBox, t.Color.Accent, rad)
	}
	applyShadow(cardBox, elev)
	innerW := max(float32(200), containerWidth(cardBox, 0)-t.Card.PaddingX*2-2)
	cardBox.Children(func() { withContainerWidthHint(innerW, body) })
	return cardBox
}

func modelCardLocalSourcePill(fullPath string) {
	t := tokens()
	label := tr("models.card.local_file")
	if dir := localModelParentDirName(fullPath); dir != "" {
		label = trf("models.card.local_badge_dir", "dir", dir)
	}
	tip := cmp.Or(strings.TrimSpace(fullPath), label)
	row := ui.Row().Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.MinHeight(t.Control.SM), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic))
	var el ui.Element
	row.Children(func() {
		design.Icon(remixicon.HardDrive).Style(style.Width(13), style.Height(13), style.NoShrink(true), style.TextColor(t.Color.FgTertiary))
		el = secondaryCaption(label).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
	})
	tooltipOnParentIfCut(row, el, label, tip, t.Type.Caption)
}

func (s *viewState) modelCardHomepageButtons(title string, links []modelHomepageLink) {
	if len(links) == 0 {
		return
	}
	t := tokens()
	studioTooltipGroup(ui.Row().Style(style.NoShrink(true), style.Height(t.Control.SM), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
		for _, link := range links {
			s.modelCardHomepageIconButton(title, link.URL, link.SourceLabel)
		}
	})
}

func (s *viewState) modelCardHomepageIconButton(title, repoURL, sourceLabel string) {
	if repoURL == "" {
		return
	}
	t := tokens()
	label := trf("models.card.homepage_label", "name", title)
	if sourceLabel != "" {
		label = trf("models.card.homepage_source_label", "source", sourceLabel, "name", title)
	}
	btn := ui.Box().Key("homepage-"+sourceLabel+"-"+repoURL).Style(style.Width(t.Control.SM), style.Height(t.Control.SM), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center), style.Radius(t.Radius.SM)).Role(ui.RoleButton).Focusable().Label(label)
	applyHoverPressBg(btn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false).Children(func() {
		renderModelSourceLogo(repoURL, sourceLabel, 15, t.Color.FgSecondary)
	})
	studioTooltipVisual(btn, label+"\n"+repoURL)
	btn.OnClick(func() {
		s.openDownloadURL(title, repoURL)
		s.notify()
	})
}

func (s *viewState) modelDeleteActionButton(m core.ModelAsset, pending *pendingAssetDelete) {
	if m.Deletable {
		cardDangerIconButton(remixicon.Trash, trf("models.action.delete_label", "name", m.Name)).
			Disabled(s.busy || pending.inspecting).OnClick(func() {
			s.openDeleteConfirm(pending, assetDeleteTarget{kind: "model", name: m.Name, path: m.Path, format: m.Format, sizeBytes: m.SizeBytes})
			s.notify()
		})
	}
}

func modelCardSummarySlot(text string, warn bool) {
	t := tokens()
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(max(18, t.Type.Caption*1.55)), style.Align(style.Center)).Children(func() {
		if text == "" {
			return
		}
		el := ui.Text(text).Style(style.FontSize(t.Type.Caption), style.TextColor(pick(warn, stateColor(stateWarning), t.Color.FgSecondary)), style.Grow(1), style.MinWidth(0), style.MaxLines(2))
		studioTooltipIfTruncated(el, text, text, t.Type.Caption, false)
	})
}

func renderModelCardSpecRow(formatBadge string, specs []string) {
	hWrapCenter(tokens().Space.Rel.Tight, func() {
		if formatBadge != "" {
			inlineBadge(formatBadge, stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
		}
		for _, spec := range specs {
			captionNum(spec).Style(style.SingleLine(true))
		}
	}).Style(style.Width(style.Fill))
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

func renderInstalledModelTitle(opts installedModelCardOpts) {
	t := tokens()
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
		ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			titleEl := ui.Text(opts.title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
			if opts.summaryText != "" && !opts.summaryWarn && opts.model.Available {
				studioTooltipVisual(titleEl, opts.title+"\n"+opts.summaryText)
			} else {
				studioTooltipIfTruncated(titleEl, opts.title, opts.title, t.Type.Body, true)
			}
			if opts.headerBadge != nil {
				opts.headerBadge()
			}
		})
		if opts.sizeVal != "" {
			ui.Text(opts.sizeVal).Style(style.FontWeight(600), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.NoShrink(true), style.SingleLine(true))
		}
	})
}

func (s *viewState) renderInstalledModelCard(opts installedModelCardOpts) {
	t, m := tokens(), opts.model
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

	modelCardShellLabeled(opts.key, opts.title, opts.selected, func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
			modelIconBox(opts.iconHint, installedModelIconSize, modelCardInnerRadius(t))
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				renderInstalledModelTitle(opts)
				renderModelCardSpecRow(pick(opts.showFormat, core.ModelFormatLabel(m.Format), ""), nonEmptyStrings(params, quant, archVal, ctxVal))
			})
		})
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0)).Children(func() {
			s.renderModelEngines(m, opts.engines, opts.catalogMatch)
			if opts.middleBody != nil {
				opts.middleBody()
			}
		})
		if opts.summaryText != "" && (opts.summaryWarn || !m.Available) {
			modelCardSummarySlot(opts.summaryText, opts.summaryWarn)
		}
		ui.Column().Key("installed-card-footer-"+opts.key).Style(style.Width(style.Fill), style.Grow(1), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)).Children(func() {
			cardDivider()
			hCenter(t.Space.Rel.Tight, func() {
				if len(opts.homepages) > 0 {
					s.modelCardHomepageButtons(opts.title, opts.homepages)
					ui.Box().Style(style.Grow(1))
				} else {
					ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(func() { modelCardLocalSourcePill(m.Path) })
				}
				studioTooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), opts.footerActions)
			}).Style(style.Width(style.Fill), style.MinWidth(0))
		})
	})
}

func (s *viewState) installedModelCard(m core.ModelAsset, inventory modelEngineInventory, pending *pendingAssetDelete) {
	t := tokens()
	engines := s.modelEngineChoices(m, inventory)
	titleText := cmp.Or(strings.TrimSpace(m.Name), modelLabel(m))
	homepages, catalogMatch := s.installedModelHomepages(m, s.effectiveDownloadSource())
	summaryText, summaryWarn := "", false
	if !m.Available {
		if reason := cmp.Or(strings.TrimSpace(deviceLabel(m.Reason)), strings.TrimSpace(m.Reason)); reason != "" {
			summaryText, summaryWarn = trf("common.unavailable_reason", "reason", reason), true
		}
	} else if catalogMatch != nil && catalogMatch.Summary != "" {
		summaryText = catalogMatch.Summary
	}
	sizeVal := ""
	if m.SizeBytes != nil && *m.SizeBytes > 0 {
		sizeVal = compactAssetBytes(*m.SizeBytes)
	}
	modelKey := installedModelKey(m)
	s.renderInstalledModelCard(installedModelCardOpts{
		key: "installed-model-card-" + modelKey, title: titleText, iconHint: titleText + " " + s.modelIconHint(m.Name),
		selected: (s.standalone.drawerOpen && s.standalone.modelName == m.Name) || (s.serviceParams.open && s.serviceParams.model == m.Name),
		model:    m, engines: engines, catalogMatch: catalogMatch, homepages: homepages, summaryText: summaryText, summaryWarn: summaryWarn,
		sizeVal: sizeVal, useCatalogMeta: true, showFormat: m.Format != "",
		headerBadge: func() { s.renderModelStandaloneBadge(m) },
		middleBody: func() {
			standaloneSub := s.prepareModelStandaloneSubrow(m)
			collapseRevealPadded("installed-model-standalone-subrow-"+modelKey, standaloneSub.visible(), collapseSpacing{Top: t.Space.Inset.NestedX}, func() {
				s.renderModelStandaloneSubrow(m, standaloneSub)
			})
		},
		footerActions: func() {
			s.modelCardDirHoverButton("local-"+modelKey, m.Name, m.Path, true)
			s.modelDeleteActionButton(m, pending)
			modelTaskAction(s, m)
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

func (s *viewState) remoteInstalledModelCard(node core.NodeSnapshot, inventory modelEngineInventory, m core.ModelAsset, pending *pendingAssetDelete) {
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
	runningSvc, hasRunning := s.findRunningServiceByModelEngine(name, "")
	running := hasRunning && runningSvc.State == "running"
	s.renderInstalledModelCard(installedModelCardOpts{
		key: "remote-inst-model-" + m.Path, title: name, iconHint: name,
		selected: s.serviceParams.open && s.serviceParams.model == name,
		model:    m, engines: engines, catalogMatch: catalogMatch, homepages: homepages, summaryText: summaryText, sizeVal: sizeVal, showFormat: true,
		headerBadge: func() {
			if !m.Available {
				inlineBadge(tr("common.unavailable"), stateWarning, badgeOptions{Style: badgeDot, Size: sizeSM})
				return
			}
			if running {
				inlineBadge(tr("models.serve.badge.running"), stateSuccess, badgeOptions{Style: badgeDot, Size: sizeSM}).Style(style.MinWidth(standaloneBadgeMinWidth()))
			}
		},
		middleBody: func() {
			if !running {
				return
			}
			t := tokens()
			chatLabel := tr("models.serve.action.chat")
			targetID := chatRemoteTargetID(node.Record.NodeID, runningSvc.ServiceID)
			ui.Row().Key("remote-inst-chat-row-"+m.Path).Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Justify(style.End), style.Padding(t.Space.Inset.NestedX, 0, 0, 0)).Children(func() {
				tactileLabeledButton(labeledActionPrimary, remixicon.MessageSquare, chatLabel).
					Label(chatLabel + " · " + name).Style(style.NoShrink(true)).
					Disabled(!node.Online || s.busy || s.chatTargetSwitchBlocked(targetID)).
					OnClick(func() {
						s.openChatForTargetID(targetID)
						s.notify()
					})
			})
		},
		footerActions: func() {
			s.modelCardDirHoverButton("remote-"+node.Record.NodeID+"-"+m.Path, name, m.Path, false)
			if m.Deletable {
				cardDangerIconButton(remixicon.Trash, tr("nodes.lib.delete_remote_asset")).
					Label(tr("nodes.lib.delete_remote_asset") + " · " + name).
					Disabled(!node.Online || s.busy).OnClick(func() {
					s.openRemoteDeleteConfirm(pending, node.Record.NodeID, "model", name, m.Path, m.DeletePath, m.SizeBytes)
					s.notify()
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

func renderCatalogModelCardHeader(opts catalogModelCardOpts, title, sizeText string) {
	t, entry := tokens(), opts.entry
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
		modelIconBox(title+" "+entry.ID+" "+entry.URL, 36, modelCardInnerRadius(t))
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			titleNatW := cachedMeasureTextWidth(title, t.Type.Body, 700, false)
			hWrapCenter(t.Space.Rel.Tight, func() {
				titleEl := ui.Text(title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(min(float32(140), titleNatW+2)), style.MaxWidth(style.Percent(
					100)), style.SingleLine(true)).TruncateMiddle()
				studioTooltipIfTruncated(titleEl, title, title, t.Type.Body, true)
				if opts.fitText != "" {
					inlineBadge(opts.fitText, opts.fitKind, badgeOptions{Style: badgeSoft, Size: sizeSM})
				}
				if isHuggingFaceOnlyCatalogEntry(entry) {
					renderHuggingFaceOnlyBadge()
				}
				if opts.downloaded {
					inlineBadge(tr("downloads.metric.downloaded"), stateSuccess, badgeOptions{Style: badgeSoft, Size: sizeSM})
				} else if opts.downloading {
					inlineBadge(tr("common.state.downloading"), stateActive, badgeOptions{Style: badgeSoft, Size: sizeSM})
				}
			}).Style(style.Width(style.Fill), style.MinWidth(0))
			specParts := nonEmptyStrings(entry.Parameters, entry.Quantization)
			if entry.RecommendedContext > 0 {
				specParts = append(specParts, starterContextShort(entry.RecommendedContext))
			}
			if entry.MinRAMBytes > 0 {
				specParts = append(specParts, tr("models.card.metric.ram")+" "+formatDownloadBytes(entry.MinRAMBytes))
			}
			renderModelCardSpecRow(core.ModelFormatLabel(modelCatalogFormat(entry)), specParts)
		})
		ui.Text(sizeText).Style(style.FontWeight(600), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.NoShrink(true), style.SingleLine(true))
	})
}

func (s *viewState) renderCatalogModelCardFooter(opts catalogModelCardOpts, title, repoSlug string) {
	t, entry := tokens(), opts.entry
	vStack(t.Space.Rel.Tight, func() {
		cardDivider()
		hWrapCenter(t.Space.Rel.Tight, func() {
			ui.Row().Style(style.Grow(1), style.MinWidth(140), style.MaxWidth(style.Percent(100)), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				s.modelCardHomepageButtons(title, opts.homepages)
				if opts.otherHost {
					platText := core.PlatformLabel(entry.Platform)
					platEl := tertiaryCaption(platText).Style(style.MinWidth(0), style.SingleLine(true))
					studioTooltipIfTruncated(platEl, platText, platText, t.Type.Caption, false)
				} else {
					hCenter(t.Space.Rel.Atomic, func() {
						renderBrandEngineIcon(entry.Family, 12, t.Color.FgSecondary)
						engText := modelCatalogEngineLabel(entry)
						engEl := secondaryCaption(engText).Style(style.MinWidth(0), style.SingleLine(true))
						studioTooltipIfTruncated(engEl, engText, engText, t.Type.Caption, false)
					}).Style(style.MinWidth(0), style.NoShrink(true))
				}
				if repoSlug != "" {
					slugEl := ui.Text(repoSlug).Style(style.FontSize(t.Type.ShellDetail), style.TextColor(t.Color.FgTertiary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
					studioTooltipIfTruncated(slugEl, repoSlug, repoSlug, t.Type.ShellDetail, false)
				}
			})
			studioTooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
				cardGhostIconButton(remixicon.Info, tr("downloads.models.details_urls")).
					Label(trf("downloads.models.details_label", "id", entry.ID)).OnClick(opts.onDetails)
				if opts.renderDownloadAction != nil {
					opts.renderDownloadAction()
				}
			})
		}).Style(style.Width(style.Fill), style.MinWidth(0))
	})
}

func (s *viewState) renderCatalogModelCard(opts catalogModelCardOpts) {
	entry := opts.entry
	title := modelCatalogTitle(entry)
	sizeText := pick(entry.Bytes > 0, catalogHumanSize(entry.Bytes), tr("downloads.models.dir_weights"))
	repoSlug := ""
	if len(opts.homepages) > 0 {
		repoSlug = modelCatalogRepoSlug(opts.homepages[0].URL)
	}
	modelCardShellLabeled(opts.key, title, opts.selected, func() {
		renderCatalogModelCardHeader(opts, title, sizeText)
		modelCardSummarySlot(entry.Summary, false)
		ui.Spacer()
		s.renderCatalogModelCardFooter(opts, title, repoSlug)
	})
}
