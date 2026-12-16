package pages

import (
	"cmp"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) downloadsEnginesTab(c *ui.Context) {
	st, t, hostPlatform := s.ensureDownloadsUI(), tokens(c), s.downloadsHostPlatform()
	recommended := s.recommendedEngineFamilies()
	prefersCUDA := s.localPrefersCUDA()
	managed, externalApps, otherPlatform, hasSupportedManaged := s.engineCatalogGroups(st, hostPlatform)
	vStack(c.Key("downloads-engines-tab"), t.Space.Rel.Section, func() {
		collapseReveal(c, "downloads-catalog-engines-section", len(managed) > 0, t.Space.Rel.Tight, func() {
			heading(c, tr(c, "library.section.catalog_engines"), 2)
			applyMaterial(c, ui.Column(c).MinWidth(0).FillWidth().Padding(t.Space.Inset.ControlY, t.Card.PaddingX).Gap(0), materialCard).Children(func() {
				staggerColumn(c, "downloads-catalog-engines-list", 0, func(items *staggerList) {
					for i, fam := range managed {
						idx, family := i, fam
						items.item("cat-eng-"+family.ID, func() {
							if idx > 0 {
								cardDivider(c)
							}
							rel := resolveEngineReleaseForInstall(st.selectedRelease[family.ID], family.ReleasesForPlatform(hostPlatform, false), hostPlatform)
							s.engineFamilyRow(c, recommended[family.ID], family, rel, pickEngineBuildForPlatformPref(st, family.ID, rel, hostPlatform, prefersCUDA), hostPlatform)
						})
					}
				})
			})
		})
		if len(managed) == 0 && !hasSupportedManaged {
			secondaryCaption(c, tr(c, "downloads.engines.none_available"))
		}
		s.renderExternalEngineApps(c, st, hostPlatform, externalApps, recommended)
		if len(otherPlatform) > 0 {
			componentFoldKeyed(c, "downloads-other-platform-engines", trf(c, "downloads.engines.other_platform_fold", "count", strconv.Itoa(len(otherPlatform))), func() {
				vStack(c, 0, func() {
					for i, fam := range otherPlatform {
						if i > 0 {
							cardDivider(c)
						}
						s.otherPlatformEngineRow(c, fam)
					}
				})
			})
		}
		componentFoldKeyed(c, "downloads-custom-engine-url", tr(c, "downloads.engines.custom_url_fold"), func() {
			vStack(c, t.Space.Rel.Tight, func() {
				trimmed := strings.TrimSpace(st.customEngineURL)
				canDownload := !s.busy && trimmed != "" && downloadURLError(trimmed) == ""
				monoFieldWithSubmit(c, tr(c, "downloads.engines.custom_url_label"), "", "", downloadURLError(st.customEngineURL), &st.customEngineURL, func() {
					if canDownload {
						s.acquireEngine(trimmed, "")
					}
				})
				dialogActionsRow(c, func() {
					primaryButton(c, tr(c, "downloads.engines.download_verify")).Disabled(!canDownload).OnClick(func() { s.acquireEngine(trimmed, "") })
				})
			})
		})
	})
}

func (s *viewState) renderExternalEngineApps(c *ui.Context, st *downloadsUIState, hostPlatform string, externalApps []core.EngineFamilyCatalog, recommended map[string]bool) {
	if len(externalApps) > 0 {
		groupedSection(c, tr(c, "downloads.engines.external_apps"), nil, func() {
			vStack(c, 0, func() {
				for i, fam := range externalApps {
					if i > 0 {
						cardDivider(c)
					}
					rel := resolveEngineRelease(st.selectedRelease[fam.ID], fam.ReleasesForPlatform(hostPlatform, false))
					s.externalEngineAppRow(c, recommended[fam.ID], fam, rel, pickEngineBuildForPlatform(st, fam.ID, rel, hostPlatform))
				}
			})
		})
	}
}

func (s *viewState) engineCatalogGroups(st *downloadsUIState, hostPlatform string) (managed, externalApps, otherPlatform []core.EngineFamilyCatalog, hasSupportedManaged bool) {
	for _, fam := range s.engineCatalogRegistry().Families() {
		hostReleases := fam.ReleasesForPlatform(hostPlatform, false)
		switch {
		case len(hostReleases) == 0:
			otherPlatform = append(otherPlatform, fam)
		case fam.ExternalApp:
			externalApps = append(externalApps, fam)
		default:
			hasSupportedManaged = true
			if s.shouldShowLocalCatalogFamily(st, fam, hostReleases, hostPlatform) {
				managed = append(managed, fam)
			}
		}
	}

	return managed, externalApps, otherPlatform, hasSupportedManaged
}

func catalogEngineStatusBadgeMinWidth(c *ui.Context) float32 {
	t := tokens(c)
	return dotBadgeMinWidth(c, c.Theme().Rem(.86), 2*t.Space.Rel.Tight+2,
		tr(c, "downloads.badge.installing"),
		tr(c, "downloads.badge.installed"),
		tr(c, "common.badge.linked"),
	)
}

type catalogEngineRowSpec struct {
	key          string
	selected     bool
	showRec      bool
	fam          core.EngineFamilyCatalog
	variant      string
	statusBadges func()
	metaLine     func()
	actions      func()
}

func (s *viewState) renderCatalogEngineRow(c *ui.Context, spec catalogEngineRowSpec) {
	t := tokens(c)
	row := ui.Row(c.Key(spec.key)).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Group).Padding(t.Space.Inset.NestedX, t.Space.Inset.ControlY).Radius(t.Radius.Control)
	if spec.selected {
		row.Background(t.Color.AccentSelection)
	}
	row.Children(func() {
		engineIconBox(c, spec.fam.Name+" "+spec.fam.ID, 36, t.Radius.Control)
		ui.Column(c.Key(spec.key + "-body")).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).Transition(sizeHeightTransition(c)).Children(func() {
			hWrapCenter(c, t.Space.Rel.Tight, func() {
				truncText(c, spec.fam.Name, t.Type.Body, 700, t.Color.FgPrimary, false)
				if spec.showRec {
					ui.Box(c.Key(spec.key + "-rec-badge")).Shrink(0).AlignSelf(ui.Center).Transition(collapseTransition(c)).Children(func() {
						smBadge(c, tr(c, "engines.badge.recommended"), stateActive, badgeSoft)
					})
				}
				if spec.variant != "" {
					computeBackendBadges(c, spec.variant)
				}
				smBadge(c, core.ModelFormatLabel(spec.fam.ModelFormat), stateNeutral, badgeOutline)
				if spec.statusBadges != nil {
					spec.statusBadges()
				}
			})
			if spec.metaLine != nil {
				spec.metaLine()
			}
			if spec.fam.Description != "" {
				prettyText(c, spec.fam.Description).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
			}
		})
		studioTooltipGroup(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight), spec.actions)
	})
}

func engineReleaseMetaParts(rel core.EngineRelease, build core.EnginePlatformBuild) []string {
	return slices.Compact(nonEmptyStrings(core.DistributionLabel(rel.Distribution), rel.Version, core.PlatformLabel(build.Platform), build.Variant))
}

func (s *viewState) engineFamilyRow(c *ui.Context, recommended bool, fam core.EngineFamilyCatalog, rel core.EngineRelease, build core.EnginePlatformBuild, hostPlatform string) {
	st, t := s.ensureDownloadsUI(), tokens(c)
	releaseInstalled, installing := s.isCatalogEngineBuildInstalled(fam.ID, rel, build, hostPlatform), s.isEngineFamilyDownloading(fam)
	s.renderCatalogEngineRow(c, catalogEngineRowSpec{
		key: "downloads-engine-" + fam.ID, selected: st.engineDrawerOpen && st.engineDrawerFamilyID == fam.ID,
		showRec: recommended, fam: fam, variant: build.Variant,
		statusBadges: func() {
			if releaseInstalled || installing {
				minW := catalogEngineStatusBadgeMinWidth(c)
				ui.Box(c.Key("cat-eng-status-" + fam.ID)).Shrink(0).AlignSelf(ui.Center).Transition(collapseTransition(c)).Children(func() {
					if releaseInstalled {
						smBadge(c, tr(c, "downloads.badge.installed"), stateSuccess, badgeSoft).MinWidth(minW)
					} else {
						smBadge(c, tr(c, "downloads.badge.installing"), stateActive, badgeSoft).MinWidth(minW)
					}
				})
			}
		},
		metaLine: func() {
			hWrapCenter(c, t.Space.Rel.Tight, func() {
				metaParts := engineReleaseMetaParts(rel, build)
				if total := build.TotalBytes(); total > 0 {
					metaParts = append(metaParts, catalogHumanSize(total))
				}
				captionNum(c, joinParts(metaParts)).MinWidth(0)
				smBadge(c, core.ChannelLabel(rel.Channel), engineChannelState(rel.Channel), badgeSoft)
			}).MinWidth(0)
		},
		actions: func() {
			infoLabel := trf(c, "downloads.engines.versions_urls_label", "id", fam.ID)
			outlineIconButton(c, remixicon.Info, infoLabel).Label(infoLabel).OnClick(func() { st.openEngineDrawer(fam.ID, rel.ID, build.Platform, build.ID) })
			if homepage := core.EngineFamilyHomepageURL(fam.ID, "", rel.Version, rel.Distribution); homepage != "" {
				label := trf(c, "downloads.engines.homepage_label", "id", fam.ID)
				outlineIconButton(c, remixicon.Globe, label).Label(label).OnClick(func() { s.openDownloadURL(c, fam.Name, homepage) })
			}
			renderInstallBtn := func(active bool, onInstall func()) {
				btn := primaryIconButton(c, remixicon.Download, trf(c, "downloads.engines.install_label", "id", fam.ID))
				if active || releaseInstalled {
					btn.Disabled(true)
				} else {
					btn.Disabled(s.busy).OnClick(onInstall)
				}
			}
			switch {
			case build.AcquireMode == core.EngineAcquireManagedSetup && (build.Platform == hostPlatform || build.Platform == "any"):
				renderInstallBtn(s.downloadActive("polystrata") || s.downloadActive(core.ManagedStrataInstallMode), func() { s.acquireManagedSetupEngine(fam, rel, build) })
			case build.CanManagedVenvInstallOn(hostPlatform):
				renderInstallBtn(installing, func() { s.acquireManagedEngine(fam, rel, build) })
			case build.CanDirectDownloadOn(hostPlatform):
				renderInstallBtn(s.isEngineSourceDownloading(build.PrimaryURL()), func() { s.acquireEngine(build.PrimaryURL(), "") })
			case build.PrimaryURL() != "":
				outlineIconButton(c, remixicon.ExternalLink, trf(c, "downloads.action.open_download_page_label", "id", fam.ID)).OnClick(func() { s.openDownloadURL(c, fam.Name, build.PrimaryURL()) })
			}
		},
	})
}

func (s *viewState) externalEngineAppRow(c *ui.Context, recommended bool, fam core.EngineFamilyCatalog, rel core.EngineRelease, build core.EnginePlatformBuild) {
	s.renderCatalogEngineRow(c, catalogEngineRowSpec{
		key: "downloads-ext-" + fam.ID, showRec: recommended, fam: fam, variant: build.Variant,
		statusBadges: func() {
			if s.isEngineFamilyInstalled(fam.ID) {
				minW := catalogEngineStatusBadgeMinWidth(c)
				ui.Box(c.Key("cat-ext-status-" + fam.ID)).Shrink(0).AlignSelf(ui.Center).Transition(collapseTransition(c)).Children(func() {
					smBadge(c, tr(c, "common.badge.linked"), stateSuccess, badgeSoft).MinWidth(minW)
				})
			}
		},
		metaLine: func() {
			captionNum(c, joinParts(engineReleaseMetaParts(rel, build)))
		},
		actions: func() {
			outlineIconButton(c, remixicon.ExternalLink, trf(c, "downloads.engines.open_website_label", "id", fam.ID)).OnClick(func() { s.openDownloadURL(c, fam.Name, build.PrimaryURL()) })
			outlineIconButton(c, remixicon.Link, trf(c, "downloads.engines.link_label", "id", fam.ID)).OnClick(func() { s.openLocalEngineWizard(fam.ID) })
		},
	})
}

func (s *viewState) otherPlatformEngineRow(c *ui.Context, fam core.EngineFamilyCatalog) {
	st, t := s.ensureDownloadsUI(), tokens(c)
	rel := resolveEngineRelease(st.selectedRelease[fam.ID], fam.Releases)
	firstPlatform := "any"
	if platforms := rel.Platforms(); len(platforms) > 0 {
		firstPlatform = platforms[0]
	}
	firstBuild := rel.Builds[0]
	if builds := rel.BuildsForPlatform(firstPlatform); len(builds) > 0 {
		firstBuild = builds[0]
	}
	s.renderCatalogEngineRow(c, catalogEngineRowSpec{
		key: "downloads-other-engine-" + fam.ID, selected: st.engineDrawerOpen && st.engineDrawerFamilyID == fam.ID, fam: fam,
		metaLine: func() {
			prettyText(c, trf(c, "downloads.platform.supported_line", "platforms", enginePlatformSummary(rel))).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		},
		actions: func() {
			infoLabel := trf(c, "downloads.engines.versions_urls_label", "id", fam.ID)
			outlineIconButton(c, remixicon.Info, infoLabel).Label(infoLabel).OnClick(func() { st.openEngineDrawer(fam.ID, rel.ID, firstPlatform, firstBuild.ID) })
		},
	})
}

func (s *viewState) isEngineFamilyInstalled(familyID string) bool {
	for _, eng := range s.registry.Engines {
		if eng.Family == familyID || (familyID == "llama-cpp" && eng.Family == "" && strings.Contains(strings.ToLower(eng.Name), "llama")) {
			return true
		}
	}
	return false
}

func normalizeCatalogEngineVersion(raw string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), "v")
}

func (s *viewState) isCatalogEngineReleaseInstalled(famID string, rel core.EngineRelease) bool {
	if !s.isEngineFamilyInstalled(famID) {
		return false
	}
	wantVer := normalizeCatalogEngineVersion(rel.Version)
	if wantVer == "" {
		return true
	}
	for _, eng := range s.registry.Engines {
		if eng.Family != famID && !(famID == "llama-cpp" && eng.Family == "" && strings.Contains(strings.ToLower(eng.Name), "llama")) {
			continue
		}
		if normalizeCatalogEngineVersion(eng.Version) == wantVer || strings.Contains(strings.ToLower(eng.Name), wantVer) {
			return true
		}
		el := s.eligibility(eng.Name)
		if normalizeCatalogEngineVersion(el.Version) == wantVer || (el.State == core.EngineCheckEligible && normalizeCatalogEngineVersion(el.Release) == wantVer) {
			return true
		}
	}
	return false
}

func (s *viewState) isEngineSourceDownloading(sourceURL string) bool {
	if sourceURL == "" {
		return false
	}
	for _, task := range s.downloads {
		if task.Kind == "engine" && task.State == "downloading" && task.SourceUrl == sourceURL && s.downloadTaskInCurrentWorkspace(task) {
			return true
		}
	}
	return false
}

func (s *viewState) isEngineFamilyDownloading(fam core.EngineFamilyCatalog) bool {
	for _, task := range s.downloads {
		if task.State != "downloading" {
			continue
		}
		if fam.ID == "polystrata" && task.Kind == "polystrata" {
			return true
		}
		if (task.Kind != "engine" && task.Kind != "engine_install") || !s.downloadTaskInCurrentWorkspace(task) {
			continue
		}
		if strings.HasPrefix(task.RequestedSourceUrl, fam.ID+":") {
			return true
		}
		for _, rel := range fam.Releases {
			for _, build := range rel.Builds {
				if build.PrimaryURL() != "" && task.SourceUrl == build.PrimaryURL() {
					return true
				}
			}
		}
		if fam.ID == "llama-cpp" && (task.DisplayName == "llama-server" || strings.Contains(strings.ToLower(task.SourceUrl), "llama")) {
			return true
		}
	}
	return false
}

func resolveEngineReleaseForInstall(wantID string, releases []core.EngineRelease, hostPlatform string) core.EngineRelease {
	for _, release := range releases {
		if release.ID == wantID {
			return release
		}
	}
	for _, release := range releases {
		for _, build := range release.Builds {
			if build.CanDirectDownloadOn(hostPlatform) || build.CanManagedVenvInstallOn(hostPlatform) || build.AcquireMode == core.EngineAcquireManagedSetup {
				return release
			}
		}
	}
	return resolveEngineRelease(wantID, releases)
}

func enginePlatformSummary(rel core.EngineRelease) string {
	platforms := rel.Platforms()
	labels := make([]string, len(platforms))
	for i, plat := range platforms {
		labels[i] = core.PlatformLabel(plat)
	}
	return strings.Join(labels, l10n.TR("common.list_separator"))
}

func (s *viewState) acquirePolystrataSetup(req core.PolystrataSetupRequest) {
	s.workDownload(func() (string, *core.ApiError) {
		_, e := s.service.CreatePolystrataSetup(req)
		return l10n.TR("downloads.toast.polystrata_started"), e
	})
}

func polystrataEngineRequestForBuild(rel core.EngineRelease, build core.EnginePlatformBuild) core.PolystrataSetupRequest {
	req := core.PolystrataSetupRequest{EngineOnly: true, DisplayVersion: strings.TrimSpace(rel.Version), Backend: pick(strings.HasPrefix(build.Platform, "darwin/"), "metal", "cuda")}
	for _, art := range build.Artifacts {
		switch art.Role {
		case "source":
			req.Source = cmp.Or(req.Source, strings.TrimSpace(art.URL))
		case "engine":
			if req.PrebuiltSource == "" {
				req.PrebuiltSource, req.PrebuiltSHA256 = strings.TrimSpace(art.URL), strings.TrimSpace(art.SHA256)
			}
		}
	}
	return req
}

func (s *viewState) acquirePolystrataEngine(rel core.EngineRelease, build core.EnginePlatformBuild) {
	s.acquirePolystrataSetup(polystrataEngineRequestForBuild(rel, build))
}

func (s *viewState) acquireManagedSetupEngine(family core.EngineFamilyCatalog, rel core.EngineRelease, build core.EnginePlatformBuild) {
	if family.ID == inferyard.StrataFamily {
		s.acquireStrataEngine(rel, build)
		return
	}
	s.acquirePolystrataEngine(rel, build)
}

func strataEngineRequestForBuild(rel core.EngineRelease, build core.EnginePlatformBuild) core.StrataSetupRequest {
	req := core.StrataSetupRequest{DisplayVersion: strings.TrimSpace(rel.Version)}
	for _, art := range build.Artifacts {
		switch art.Role {
		case "engine":
			req.TerminalURL, req.TerminalSHA256 = strings.TrimSpace(art.URL), strings.TrimSpace(art.SHA256)
		case "update_feed":
			if dir, _ := path.Split(strings.TrimSpace(art.URL)); dir != "" {
				req.FeedURL = strings.TrimSuffix(dir, "/")
			}
		}
	}
	return req
}

func (s *viewState) acquireStrataEngine(rel core.EngineRelease, build core.EnginePlatformBuild) {
	req := strataEngineRequestForBuild(rel, build)
	s.workDownload(func() (string, *core.ApiError) {
		_, e := s.service.CreateStrataSetup(req, nil)
		return l10n.TR("downloads.toast.queued"), e
	})
}

func (s *viewState) acquirePolystrataModel(req core.PolystrataModelRequest) {
	s.workDownload(func() (string, *core.ApiError) {
		_, e := s.service.CreatePolystrataModelAcquire(req)
		return l10n.TR("downloads.toast.queued"), e
	})
}

func (s *viewState) acquirePolystrataModelEntry(entry core.CatalogEntry, modelSource string) {
	s.acquirePolystrataModel(core.PolystrataModelRequest{
		CatalogID: entry.ID, Title: modelCatalogTitle(entry), Family: entry.PolystrataFamily,
		Model: entry.PolystrataModel, Context: int(entry.RecommendedContext), ModelSource: modelSource, TotalBytes: entry.Bytes,
	})
}
