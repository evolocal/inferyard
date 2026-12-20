package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func (s *viewState) renderRemoteDownloadRowActions(node core.NodeSnapshot, dl core.RemoteDownloadTask) {
	t := design.TokensOf()
	slotW := max(measuredMDButtonWidth(tr("common.action.cancel_download")), squareIconButtonSize())
	design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.MinWidth(slotW), style.MaxWidth(style.Percent(100)), style.MinHeight(t.Control.MD), style.Justify(style.End), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
		if dl.State == "failed" {
			updEng := s.nodes.engineUpdateTargets[node.Record.NodeID][dl.TaskID]
			req, canRetry := s.nodeDownloadRetryRequest(node, dl)
			outlineIconButton(remixicon.RefreshCw, tr("nodes.lib.dl_retry")).
				Disabled((updEng == "" && !canRetry) || !node.Online || s.busy).OnClick(func() {
				if canRetry {
					s.requestNodeDownloadWithTarget(node, req, updEng, nil)
				} else if updEng != "" {
					s.startRemoteEngineUpdateByName(node, updEng)
				}
				s.notify()
			})
			return
		}
		s.destructiveAction(destructiveOption{
			kind: destructiveCancelDownload, id: node.Record.NodeID + ":" + dl.TaskID,
			label: tr("common.action.cancel_download"), confirmLabel: tr("downloads.action.cancel_confirm"),
			prompt: tr("downloads.action.cancel_prompt"), disabled: !node.Online || s.busy,
		}, func() {
			s.cancelRemoteDownload(node, dl.TaskID)
		})
	})
}

func (s *viewState) renderRemoteDownloadRow(node core.NodeSnapshot, dl core.RemoteDownloadTask) {
	t := design.TokensOf()
	ratio, dlProgress, progressText := remoteDownloadProgressInfo(dl)
	srcLabel := remoteDownloadSourceLabel(dl.Source)
	ui.Column().Key("remote-dl-row-"+dl.TaskID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
		hWrap(t.Space.Rel.Tight, func() {
			renderDownloadIconAndDot("remote-dl-dots-"+dl.TaskID, dl.Kind, dl.Title, dl.Stage, dl.State, node.Online && dl.State == "downloading", dlProgress)
			truncTextMiddle(dl.Title, t.Type.Body, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			if srcLabel != "" {
				smBadge(srcLabel, design.StateNeutral, badgeSoft)
			}
			smBadge(tr("nodes.lib.dl_direct_badge"), design.StateInfo, badgeSoft)
			failLabel := tr("common.state.failed")
			failBadgeW := dotBadgeMinWidth(currentTheme().Rem(.86), 2*t.Space.Rel.Tight+2, failLabel)
			ui.Box().Key("remote-dl-failed-slot-"+dl.TaskID).Style(style.MinWidth(failBadgeW), style.MinHeight(badgeRowMinHeight()), style.NoShrink(true), style.Align(style.Start), style.Justify(style.Center)).Children(func() {
				if dl.State == "failed" {
					smBadge(failLabel, design.StateDanger, badgeSoft).Style(style.MinWidth(failBadgeW))
				}
			})
			ui.Box().Style(style.Grow(1))
			progMinW := tabularSampleWidth("999.99 MiB / 9.99 GiB  999.9 MiB/s", t.Type.Caption, 400)
			ui.Box().Style(style.MaxWidth(style.Percent(100)), style.MinWidth(progMinW), style.MinHeight(captionLineHeight()), style.Align(style.End), style.Justify(style.Center)).Children(func() {
				progEl := captionNum(progressText).Style(style.MinWidth(0), style.SingleLine(true))
				design.TooltipIfTruncated(progEl, progressText, progressText, t.Type.Caption, false)
			})
			s.renderRemoteDownloadRowActions(node, dl)
		}).Style(style.MinWidth(0))
		remoteDirectMirror := dl.Kind == "model" &&
			(dl.Source == core.DownloadSourceHuggingFace || isHuggingFaceURL(dl.SourceURL)) &&
			effectiveHFMirrorMode(s.settings) == hfMirrorBySetting
		collapseReveal("remote-dl-err-"+dl.TaskID, dl.State == "failed" && dl.Error != nil, 0, func() {
			errText := remoteDownloadErrorText(dl.Error, remoteDirectMirror)
			verticalFadeScroll("remote-dl-err-scroll-"+dl.TaskID, 160, tr("common.error.details"), func() {
				ui.Text(errText).Style(style.FontSize(t.Type.Caption), style.TextColor(design.TokensOf().State.ForKind(design.StateDanger)), style.MinWidth(0)).Selectable()
			})
			if hfHint := remoteModelDownloadHFOnlyHint(dl, remoteDirectMirror); hfHint != "" {
				secondaryCaption(hfHint)
			}
			hWrapCenter(t.Space.Rel.Tight, func() {
				renderErrorFeedbackActions(s, node.Record.NodeID, dl.Error, errText)
			})
		})
		progressBar(ratio, dl.Title).Key("remote-dl-progress-" + dl.TaskID).Style(siblingPositionTransition())
	})
}

func (s *viewState) renderRemoteDownloadsCard(node core.NodeSnapshot, downloads []core.RemoteDownloadTask) {
	t := design.TokensOf()
	design.ApplyMaterial(ui.Column().Key("remote-downloads-card-"+node.Record.NodeID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Card.Padding)), design.MaterialCard).Children(func() {
		hRow(t.Space.Rel.Atomic, func() {
			truncTextMiddle(trf("nodes.lib.dl_section", "node", s.nodeName(node)), t.Type.Section, 700, t.Color.FgPrimary, false).Style(style.Grow(1))
		}).Style(style.MinWidth(0), style.Padding(0, 0, t.Space.Inset.ControlY, 0))
		cardDivider()
		staggerColumn("remote-dl-list-"+node.Record.NodeID, 0, func(items *design.StaggerList) {
			for i, dl := range downloads {
				idx, item := i, dl
				itemKey := cmp.Or(item.TaskID, strconv.Itoa(idx)+"-"+item.Title)
				items.Item("remote-dl-item-"+itemKey, func() {
					if idx > 0 {
						cardDivider()
					}
					s.renderRemoteDownloadRow(node, item)
				})
			}
		})
	})
}

func (s *viewState) renderRemoteStorageSummary(node core.NodeSnapshot, assets inferyard.AssetScan) {
	t := design.TokensOf()
	hwSnapshot, _ := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot)
	hw, missing := nodeHardware(hwSnapshot), tr("common.unknown")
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
	design.ApplyMaterial(ui.Column().Key("remote-storage-summary-"+node.Record.NodeID).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), sizeHeightTransition()), design.MaterialSunken).Style(style.Radius(t.Radius.Control)).Children(func() {
		captionNum(trf("nodes.lib.storage_line", "root", root, "used", used, "free", free)).Style(style.MinWidth(0))
		collapseReveal("remote-extra-roots-"+node.Record.NodeID, len(node.Record.ExtraModelsRoots) > 0, t.Space.Rel.Atomic, func() {
			tertiaryCaption(tr("nodes.lib.extra_roots_label"))
			for _, extra := range node.Record.ExtraModelsRoots {
				design.TooltipGroup(ui.Row().Key("extra-root-"+extra).Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
					truncTextMiddle(extra, t.Type.Caption, 400, t.Color.FgSecondary, true).Style(style.Grow(1))
					label := tr("nodes.lib.remove_dir")
					outlineIconButton(remixicon.X, label).Label(label + " · " + extra).
						Disabled(!node.Online || s.busy).OnClick(func() { s.changeNodeModelRoot(node, extra, true); s.notify() })
				})
			}
		})
	})
}

func (s *viewState) renderRemoteModelsCatalog(node core.NodeSnapshot, assets inferyard.AssetScan) {
	t := design.TokensOf()
	nodeID, name := node.Record.NodeID, s.nodeName(node)
	s.renderRemoteUnifiedModelCatalog(node, assets)

	design.FoldKeyed("remote-custom-model-url-"+nodeID, trf("nodes.lib.custom_url_fold", "node", name), func() {
		bindSignal(&s.nodes.remoteCustomURL, true)
		trimmed := strings.TrimSpace(s.nodes.remoteCustomURL)
		req, valid := remoteCustomModelRequest(trimmed, s.nodes.remoteModelSource)
		validation := pick(trimmed != "" && !valid, tr("nodes.lib.model_url_invalid"), "")
		canSubmit := node.Online && !s.busy && valid && !remoteDownloadInFlight(node, req.Title, req.SourceURL)
		submit := func() {
			if canSubmit {
				s.requestModelDownload(remoteCustomModelDownloadIntent(node, req, func() {
					if s.nodes.remoteCustomURL == trimmed {
						s.nodes.remoteCustomURL = ""
					}
				}))
				s.notify()
			}
		}
		vStack(t.Space.Rel.Tight, func() {
			monoFieldWithSubmit(tr("nodes.lib.custom_url_label"), "", "", validation, &s.nodes.remoteCustomURL, submit)
			dialogActionsRow(func() {
				primaryButton(trf("nodes.lib.custom_url_submit", "node", name)).Disabled(!canSubmit).OnClick(submit)
			})
		})
	})
}

func (s *viewState) renderRemoteEnginesCatalog(node core.NodeSnapshot, assets inferyard.AssetScan) {
	t := design.TokensOf()
	platform := nodeTargetPlatform(node)
	families := s.remoteEngineFamilies(node)
	recommended := s.recommendedEngineFamilies()
	design.ApplyMaterial(ui.Column().Key("remote-catalog-engines").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.Padding)), design.MaterialCard).Children(func() {
		heading(trf("nodes.lib.catalog_engines_title", "platform", core.PlatformLabel(platform)), 2)
		ui.Column().Key("remote-catalog-engines-body-"+node.Record.NodeID).Style(style.Width(style.Fill), style.MinWidth(0), sizeHeightTransition()).Children(func() {
			if len(families) == 0 {
				secondaryCaption(tr("nodes.remote.library_empty"))
				return
			}
			vStack(0, func() {
				for _, family := range families {
					cardDivider()
					s.renderRemoteCatalogEngineRow(node, assets, family, recommended[family.ID])
				}
			})
		})
	})
}

func (s *viewState) renderRemoteCatalogEngineRow(node core.NodeSnapshot, assets inferyard.AssetScan, family core.EngineFamilyCatalog, recommended bool) {
	st, platform := s.remoteEngineUI(), nodeTargetPlatform(node)
	release := resolveEngineReleaseForInstall(st.selectedRelease[family.ID], family.Releases, platform)
	build := pickEngineBuildForPlatformPref(st, family.ID, release, platform, nodePrefersCUDA(node))
	req, targetName, isUpgrade := remoteEngineRequestForTarget(node, family, release, build, false, "")
	installed := remoteEngineInstalled(assets, family.ID)
	exactInstalled := remoteEngineExactBuildInstalled(node, family, release, build)
	showInstalled := exactInstalled || (installed && !isUpgrade && len(release.BuildsForPlatform(platform)) <= 1)
	installable := remoteEngineBuildInstallable(build, platform)
	downloading := remoteDownloadInFlight(node, req.Title, req.SourceURL)

	s.renderCatalogEngineRow(catalogEngineRowSpec{
		key: "remote-cat-eng-" + family.ID, selected: s.nodes.remoteEngineDetails == family.ID, showRec: recommended, fam: family,
		openLabel: trf("downloads.engines.versions_urls_label", "id", family.ID),
		onOpen: func() {
			s.nodes.remoteEngineDetails, s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineUpgradePath = family.ID, false, ""
			st.selectedRelease[family.ID], st.selectedBuild[family.ID] = release.ID, build.ID
			s.notify()
		},
		statusBadges: func() {
			if downloading || showInstalled || !installable {
				minW := catalogEngineStatusBadgeMinWidth()
				ui.Box().Key("remote-cat-eng-status-"+family.ID).Style(style.NoShrink(true), style.AlignSelf(style.Center), collapseTransition()).Children(func() {
					switch {
					case downloading:
						smBadge(tr("downloads.badge.installing"), design.StateActive, badgeSoft).Style(style.MinWidth(minW))
					case showInstalled:
						smBadge(tr("downloads.badge.installed"), design.StateSuccess, badgeSoft).Style(style.MinWidth(minW))
					default:
						smBadge(remoteNonInstallableBadge(build.AcquireMode), design.StateNeutral, badgeSoft)
					}
				})
			}
		},
		metaLine: func() {
			metaParts := nonEmptyStrings(core.ModelFormatLabel(family.ModelFormat), core.DistributionLabel(release.Distribution), release.Version, core.PlatformLabel(build.Platform), build.Variant)
			captionNum(joinParts(metaParts))
		},
		actions: func() {
			if homepage := core.EngineFamilyHomepageURL(family.ID, "", release.Version, release.Distribution); homepage != "" {
				label := trf("downloads.engines.homepage_label", "id", family.ID)
				cardGhostIconButton(remixicon.Globe, label).Label(label).OnClick(func() {
					s.openDownloadURL(family.Name, homepage)
					s.notify()
				})
			}
			if installable {
				label := remoteEngineActionLabel(isUpgrade)
				primaryIconButton(remixicon.Download, label).Label(label + " · " + family.Name).
					Disabled(!node.Online || s.busy || downloading || exactInstalled).
					OnClick(func() { s.requestNodeDownloadWithTarget(node, req, targetName, nil); s.notify() })
			}
		},
	})
}
