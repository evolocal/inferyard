package pages

import (
	"cmp"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

func remoteDownloadProgressInfo(dl core.RemoteDownloadTask) (ratio, dlProgress float64, progressText string) {
	ratio, dlProgress = 0.0, -1.0
	if dl.TotalBytes > 0 {
		ratio = min(1.0, max(0.0, float64(dl.DownloadedBytes)/float64(dl.TotalBytes)))
		dlProgress = ratio
	} else if dl.Percent != nil {
		ratio = min(1.0, max(0.0, *dl.Percent/100))
		dlProgress = ratio
	}
	progressText = formatDownloadBytes(dl.DownloadedBytes)
	if dl.TotalBytes > 0 {
		progressText += " / " + formatDownloadBytes(dl.TotalBytes)
	}
	if dl.State == "downloading" && dl.BytesPerSecond > 0 {
		progressText += "  " + formatRate(dl.BytesPerSecond)
	}
	if label := remoteDownloadStageText(dl); label != "" {
		progressText = label
	}
	return ratio, dlProgress, progressText
}

func (s *viewState) renderRemoteDownloadRowActions(c *ui.Context, node core.NodeSnapshot, dl core.RemoteDownloadTask) {
	t := tokens(c)
	slotW := max(measuredMDButtonWidth(c, tr(c, "common.action.cancel_download")), squareIconButtonSize(c))
	studioTooltipGroup(c, ui.Row(c).Shrink(0).MinWidth(slotW).MaxWidthPercent(100).MinHeight(t.Control.MD).Justify(ui.End).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
		if dl.State == "failed" {
			updEng := s.nodes.engineUpdateTargets[node.Record.NodeID][dl.TaskID]
			req, canRetry := s.nodeDownloadRetryRequest(node, dl)
			outlineIconButton(c, remixicon.RefreshCw, tr(c, "nodes.lib.dl_retry")).
				Disabled((updEng == "" && !canRetry) || !node.Online || s.busy).OnClick(func() {
				if canRetry {
					s.requestNodeDownloadWithTarget(node, req, updEng, nil)
				} else if updEng != "" {
					s.startRemoteEngineUpdateByName(node, updEng)
				}
			})
			return
		}
		if s.destructiveAction(c, destructiveOption{
			kind: destructiveCancelDownload, id: node.Record.NodeID + ":" + dl.TaskID,
			label: tr(c, "common.action.cancel_download"), confirmLabel: tr(c, "downloads.action.cancel_confirm"),
			prompt: tr(c, "downloads.action.cancel_prompt"), disabled: !node.Online || s.busy,
		}) {
			s.cancelRemoteDownload(node, dl.TaskID)
		}
	})
}

func (s *viewState) renderRemoteDownloadRow(c *ui.Context, node core.NodeSnapshot, dl core.RemoteDownloadTask) {
	t := tokens(c)
	ratio, dlProgress, progressText := remoteDownloadProgressInfo(dl)
	srcLabel := remoteDownloadSourceLabel(dl.Source)
	ui.Column(c.Key("remote-dl-row-"+dl.TaskID)).FillWidth().Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, 0).Children(func() {
		hWrap(c, t.Space.Rel.Tight, func() {
			renderDownloadIconAndDot(c, "remote-dl-dots-"+dl.TaskID, dl.Kind, dl.Title, dl.Stage, dl.State, node.Online && dl.State == "downloading", dlProgress)
			truncTextMiddle(c, dl.Title, t.Type.Body, 700, t.Color.FgPrimary, false).MaxWidthPercent(100)
			if srcLabel != "" {
				smBadge(c, srcLabel, stateNeutral, badgeSoft)
			}
			smBadge(c, tr(c, "nodes.lib.dl_direct_badge"), stateInfo, badgeSoft)
			failLabel := tr(c, "common.state.failed")
			failBadgeW := dotBadgeMinWidth(c, c.Theme().Rem(.86), 2*t.Space.Rel.Tight+2, failLabel)
			ui.Box(c.Key("remote-dl-failed-slot-" + dl.TaskID)).MinWidth(failBadgeW).MinHeight(badgeRowMinHeight(c)).
				Shrink(0).AlignItems(ui.Start).Justify(ui.Center).Children(func() {
				if dl.State == "failed" {
					smBadge(c, failLabel, stateDanger, badgeSoft).MinWidth(failBadgeW)
				}
			})
			ui.Box(c).Grow(1)
			progMinW := tabularSampleWidth(c, "999.99 MiB / 9.99 GiB  999.9 MiB/s", t.Type.Caption, 400)
			ui.Box(c).MaxWidthPercent(100).MinWidth(progMinW).MinHeight(captionLineHeight(c)).AlignItems(ui.End).Justify(ui.Center).Children(func() {
				progEl := captionNum(c, progressText).MinWidth(0).SingleLine()
				studioTooltipIfTruncated(c, progEl, progressText, progressText, t.Type.Caption, false)
			})
			s.renderRemoteDownloadRowActions(c, node, dl)
		}).MinWidth(0)
		remoteDirectMirror := dl.Kind == "model" &&
			(dl.Source == core.DownloadSourceHuggingFace || isHuggingFaceURL(dl.SourceURL)) &&
			(effectiveHFMirrorMode(s.settings) != hfMirrorOff || isHFMirrorURL(dl.SourceURL))
		collapseReveal(c, "remote-dl-err-"+dl.TaskID, dl.State == "failed" && dl.Error != nil, 0, func() {
			verticalFadeScroll(c, "remote-dl-err-scroll-"+dl.TaskID, 160, tr(c, "common.error.details"), func() {
				ui.Text(c, remoteDownloadErrorText(dl.Error, remoteDirectMirror)).FontSize(t.Type.Caption).TextColor(stateColor(c, stateDanger)).MinWidth(0).Selectable()
			})
			if hfHint := remoteModelDownloadHFOnlyHint(dl, remoteDirectMirror); hfHint != "" {
				secondaryCaption(c, hfHint)
			}
		})
		progressBar(c.Key("remote-dl-progbar-"+dl.TaskID), ratio, dl.Title).Transition(siblingPositionTransition(c))
	})
}

func (s *viewState) renderRemoteDownloadsCard(c *ui.Context, node core.NodeSnapshot, downloads []core.RemoteDownloadTask) {
	t := tokens(c)
	applyMaterial(c, ui.Column(c.Key("remote-downloads-card-"+node.Record.NodeID)).FillWidth().Gap(t.Space.Rel.Atomic).Padding(t.Card.Padding), materialCard).Children(func() {
		hRow(c, t.Space.Rel.Atomic, func() {
			truncTextMiddle(c, trf(c, "nodes.lib.dl_section", "node", s.nodeName(c, node)), t.Type.Section, 700, t.Color.FgPrimary, false).Grow(1)
		}).MinWidth(0).Padding(0, 0, t.Space.Inset.ControlY, 0)
		cardDivider(c)
		staggerColumn(c, "remote-dl-list-"+node.Record.NodeID, 0, func(items *staggerList) {
			for i, dl := range downloads {
				idx, item := i, dl
				itemKey := cmp.Or(item.TaskID, strconv.Itoa(idx)+"-"+item.Title)
				items.item("remote-dl-item-"+itemKey, func() {
					if idx > 0 {
						cardDivider(c)
					}
					s.renderRemoteDownloadRow(c, node, item)
				})
			}
		})
	})
}

func (s *viewState) renderRemoteRecommendedTab(c *ui.Context, node core.NodeSnapshot, assets inferyard.AssetScan, opts []starterOption) {
	t := tokens(c)
	if len(opts) == 0 {
		emptyGuideCard(c, emptyGuideOptions{Icon: remixicon.Star, Title: tr(c, "nodes.lib.rec_unavailable"), Surface: emptyCard})
		return
	}
	nodeID := node.Record.NodeID
	selected := s.nodes.remoteStarterSelected[nodeID]
	if selected < 0 || selected >= len(opts) {
		selected = 0
	}
	chosen, name := opts[selected], s.nodeName(c, node)
	hasScoreCol, hasSpeedCol, defaultSpeedKey := starterAnyBenchmark(opts)

	ui.Column(c.Key("remote-starter-card")).FillWidth().Gap(t.Space.Rel.Group).Children(func() {
		hWrap(c, t.Space.Rel.Tight, func() {
			ui.Row(c).Grow(1).MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				heading(c, tr(c, "downloads.starter.heading"), 2)
				mutedNum(c, trf(c, "downloads.starter.options_count_badge", "count", len(opts)))
			})
			ghostButton(c, tr(c, "overview.rec.go_benchmarks")).OnClick(func() { s.switchWorkspace(workspaceBenchmark) })
			remoteModelSourceControl(c, tr(c, "nodes.lib.rec_source_label"), &s.nodes.remoteModelSource)
		})

		chosenIdx := selected
		ui.RadioGroup(c.Key("remote-starter-options-grid"), func() {
			for i, opt := range opts {
				installed := s.isRemoteStarterOptionReady(assets, opt, "", "")
				s.starterOptionRow(c, starterOptionRowSpec{
					key:             "remote-starter-opt-" + opt.ModelID,
					opt:             opt,
					selectedIdx:     &chosenIdx,
					idx:             i,
					installed:       installed,
					onCanvas:        true,
					showScoreCol:    hasScoreCol,
					showSpeedCol:    hasSpeedCol,
					defaultSpeedKey: defaultSpeedKey,
				})
			}
		}).FillWidth().Gap(t.Space.Rel.Group).Label(tr(c, "downloads.starter.heading"))
		if chosenIdx != selected {
			setMap(&s.nodes.remoteStarterSelected, nodeID, chosenIdx)
		}

		s.renderStarterRecommendedArgsStrip(c, "remote-starter-recommended-args", chosen)

		s.renderRemoteStarterActionBar(c, node, assets, chosen, name)
	})
}

func (s *viewState) renderRemoteStarterActionBar(c *ui.Context, node core.NodeSnapshot, assets inferyard.AssetScan, chosen starterOption, name string) {
	t, nodeID := tokens(c), node.Record.NodeID
	barTr := sizeHeightTransition(c)
	if barTr.Duration > 0 {
		barTr.Position = true
	}
	applyMaterial(c, ui.Row(c.Key("remote-starter-action-bar-"+nodeID)).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedX, t.Card.PaddingX).Transition(barTr), materialCard).Children(func() {
		req := remoteStarterRequest(chosen, s.nodes.remoteModelSource, nodeTargetPlatform(node))
		_, hasMatchedModel := s.matchStarterInstalledModel(chosen)
		modelReady := s.isRemoteStarterOptionReady(assets, chosen, req.Title, req.SourceURL)
		_, hasMatchedEngine := s.matchStarterInstalledEngine(chosen)
		if !node.Online {
			secondaryCaption(c, tr(c, "nodes.lib.rec_offline_hint")).Grow(1).MinWidth(180)
		} else if !modelReady && req.SourceURL == "" {
			secondaryCaption(c, tr(c, "nodes.lib.rec_source_unavailable")).Grow(1).MinWidth(180)
		} else {
			ui.Box(c).Grow(1)
		}
		inFlight := remoteDownloadInFlight(node, req.Title, req.SourceURL)
		if !inFlight && modelReady && hasMatchedModel && hasMatchedEngine {
			s.renderStarterInstalledCTAs(c, chosen)
			return
		}
		ctaLabel := pick(inFlight, tr(c, "downloads.action.downloading"), trf(c, "nodes.lib.rec_cta", "node", name))
		ctaVariant := pick(inFlight, components.ButtonSecondary, components.ButtonPrimary)
		ctaDisabled := inFlight || !node.Online || s.busy || req.SourceURL == "" || modelReady
		morphingLabelButton(c, "starter-primary-cta", ctaVariant, sizeMD, ctaLabel).Disabled(ctaDisabled).
			OnClick(func() { s.requestModelDownload(remoteStarterModelDownloadIntent(node, chosen, req)) })
	})
}

func (s *viewState) renderRemoteStorageSummary(c *ui.Context, node core.NodeSnapshot, assets inferyard.AssetScan) {
	t := tokens(c)
	hwSnapshot, _ := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot)
	hw, missing := nodeHardware(hwSnapshot), tr(c, "common.unknown")
	root, used, free := cmp.Or(nodeModelRoot(node, assets), missing), missing, missing
	if assets.TotalModelBytes != nil {
		used = formatDownloadBytes(*assets.TotalModelBytes)
	} else if assets.Definition != "" {
		var total int64
		known := true
		for _, model := range assets.Models {
			if model.SizeBytes == nil {
				known = false
				break
			}
			total += *model.SizeBytes
		}
		if known {
			used = formatDownloadBytes(total)
		}
	}
	if capacity := nodeDiskFree(node, assets, hw); capacity != nil {
		free = formatDownloadBytes(*capacity)
	}
	applyMaterial(c, ui.Column(c.Key("remote-storage-summary-"+node.Record.NodeID)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Transition(sizeHeightTransition(c)), materialSunken).Radius(t.Radius.Control).Children(func() {
		captionNum(c, trf(c, "nodes.lib.storage_line", "root", root, "used", used, "free", free)).MinWidth(0)
		collapseReveal(c, "remote-extra-roots-"+node.Record.NodeID, len(node.Record.ExtraModelsRoots) > 0, t.Space.Rel.Atomic, func() {
			tertiaryCaption(c, tr(c, "nodes.lib.extra_roots_label"))
			for _, extra := range node.Record.ExtraModelsRoots {
				studioTooltipGroup(c, ui.Row(c.Key("extra-root-"+extra)).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
					truncTextMiddle(c, extra, t.Type.Caption, 400, t.Color.FgSecondary, true).Grow(1)
					label := tr(c, "nodes.lib.remove_dir")
					outlineIconButton(c, remixicon.X, label).Label(label + " · " + extra).
						Disabled(!node.Online || s.busy).OnClick(func() { s.changeNodeModelRoot(node, extra, true) })
				})
			}
		})
	})
}

func (s *viewState) renderRemoteModelsCatalog(c *ui.Context, node core.NodeSnapshot, assets inferyard.AssetScan) {
	t := tokens(c)
	nodeID, name := node.Record.NodeID, s.nodeName(c, node)
	s.renderRemoteUnifiedModelCatalog(c, node, assets)

	componentFoldKeyed(c, "remote-custom-model-url-"+nodeID, trf(c, "nodes.lib.custom_url_fold", "node", name), func() {
		trimmed := strings.TrimSpace(s.nodes.remoteCustomURL)
		req, valid := remoteCustomModelRequest(trimmed, s.nodes.remoteModelSource)
		validation := pick(trimmed != "" && !valid, tr(c, "nodes.lib.model_url_invalid"), "")
		canSubmit := node.Online && !s.busy && valid && !remoteDownloadInFlight(node, req.Title, req.SourceURL)
		submit := func() {
			if canSubmit {
				s.requestModelDownload(remoteCustomModelDownloadIntent(node, req, func() {
					if s.nodes.remoteCustomURL == trimmed {
						s.nodes.remoteCustomURL = ""
					}
				}))
			}
		}
		vStack(c, t.Space.Rel.Tight, func() {
			monoFieldWithSubmit(c, tr(c, "nodes.lib.custom_url_label"), "", "", validation, &s.nodes.remoteCustomURL, submit)
			dialogActionsRow(c, func() {
				primaryButton(c, trf(c, "nodes.lib.custom_url_submit", "node", name)).Disabled(!canSubmit).OnClick(submit)
			})
		})
	})
}

func (s *viewState) renderRemoteEnginesCatalog(c *ui.Context, node core.NodeSnapshot, assets inferyard.AssetScan) {
	t := tokens(c)
	platform := nodeTargetPlatform(node)
	families := s.remoteEngineFamilies(node)
	recommended := s.recommendedEngineFamilies()
	applyMaterial(c, ui.Column(c.Key("remote-catalog-engines")).FillWidth().Gap(t.Space.Rel.Group).Padding(t.Card.Padding), materialCard).Children(func() {
		heading(c, trf(c, "nodes.lib.catalog_engines_title", "platform", core.PlatformLabel(platform)), 2)
		ui.Column(c.Key("remote-catalog-engines-body-" + node.Record.NodeID)).FillWidth().MinWidth(0).Transition(sizeHeightTransition(c)).Children(func() {
			if len(families) == 0 {
				secondaryCaption(c, tr(c, "nodes.remote.library_empty"))
				return
			}
			vStack(c, 0, func() {
				for _, family := range families {
					cardDivider(c)
					s.renderRemoteCatalogEngineRow(c, node, assets, family, recommended[family.ID])
				}
			})
		})
	})
}

func (s *viewState) renderRemoteCatalogEngineRow(c *ui.Context, node core.NodeSnapshot, assets inferyard.AssetScan, family core.EngineFamilyCatalog, recommended bool) {
	st, platform := s.remoteEngineUI(), nodeTargetPlatform(node)
	release := resolveEngineReleaseForInstall(st.selectedRelease[family.ID], family.Releases, platform)
	build := pickEngineBuildForPlatformPref(st, family.ID, release, platform, nodePrefersCUDA(node))
	req, targetName, isUpgrade := remoteEngineRequestForTarget(node, family, release, build, false, "")
	installed := remoteEngineInstalled(assets, family.ID)
	exactInstalled := remoteEngineExactBuildInstalled(node, family, release, build)
	showInstalled := exactInstalled || (installed && !isUpgrade && len(release.BuildsForPlatform(platform)) <= 1)
	installable := remoteEngineBuildInstallable(build, platform)
	downloading := remoteDownloadInFlight(node, req.Title, req.SourceURL)

	s.renderCatalogEngineRow(c, catalogEngineRowSpec{
		key: "remote-cat-eng-" + family.ID, selected: s.nodes.remoteEngineDetails == family.ID, showRec: recommended, fam: family, variant: build.Variant,
		statusBadges: func() {
			if downloading || showInstalled || !installable {
				minW := catalogEngineStatusBadgeMinWidth(c)
				ui.Box(c.Key("remote-cat-eng-status-" + family.ID)).Shrink(0).AlignSelf(ui.Center).Transition(collapseTransition(c)).Children(func() {
					switch {
					case downloading:
						smBadge(c, tr(c, "downloads.badge.installing"), stateActive, badgeSoft).MinWidth(minW)
					case showInstalled:
						smBadge(c, tr(c, "downloads.badge.installed"), stateSuccess, badgeSoft).MinWidth(minW)
					default:
						smBadge(c, remoteNonInstallableBadge(c, build.AcquireMode), stateNeutral, badgeSoft)
					}
				})
			}
		},
		metaLine: func() {
			captionNum(c, joinParts([]string{core.DistributionLabel(release.Distribution), release.Version, core.PlatformLabel(build.Platform), build.Variant}))
		},
		actions: func() {
			outlineIconButton(c, remixicon.Info, trf(c, "downloads.engines.versions_urls_label", "id", family.ID)).OnClick(func() {
				s.nodes.remoteEngineDetails, s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineUpgradePath = family.ID, false, ""
				st.selectedRelease[family.ID], st.selectedBuild[family.ID] = release.ID, build.ID
			})
			if installable {
				label := remoteEngineActionLabel(c, isUpgrade)
				primaryIconButton(c, remixicon.Download, label).Label(label + " · " + family.Name).
					Disabled(!node.Online || s.busy || downloading || exactInstalled).
					OnClick(func() { s.requestNodeDownloadWithTarget(node, req, targetName, nil) })
			}
		},
	})
}

func remoteModelFitBadge(c *ui.Context, hw deviceObject, bytes int64) (string, stateKind) {
	if bytes <= 0 || len(hw) == 0 {
		return "", stateNeutral
	}
	raw, err := json.Marshal(hw)
	if err != nil {
		return "", stateNeutral
	}
	profile := catalog.ExtractHardwareProfile(raw)
	switch catalog.ClassifyArtifactFit(profile, bytes) {
	case catalog.FitOptimal, catalog.FitFits:
		return tr(c, "nodes.lib.fit.vram"), stateSuccess
	case catalog.FitTight:
		return tr(c, "nodes.lib.fit.tight"), stateWarning
	case catalog.FitHybrid:
		return tr(c, "nodes.lib.fit.hybrid"), stateInfo
	case catalog.FitIncompatible:
		return tr(c, "nodes.lib.fit.oom"), stateDanger
	default:
		return "", stateNeutral
	}
}
