package pages

import (
	"cmp"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) downloadsEnginesTab() {
	st, t, hostPlatform := s.ensureDownloadsUI(), tokens(), s.downloadsHostPlatform()
	recommended := s.recommendedEngineFamilies()
	prefersCUDA := s.localPrefersCUDA()
	managed, externalApps, otherPlatform, hasSupportedManaged := s.engineCatalogGroups(st, hostPlatform)
	vStack(t.Space.Rel.Section, func() {
		collapseReveal("downloads-catalog-engines-section", len(managed) > 0, t.Space.Rel.Tight, func() {
			heading(tr("library.section.catalog_engines"), 2)
			applyMaterial(ui.Column().Style(style.MinWidth(0), style.Width(style.Fill), style.Padding(t.Space.Inset.ControlY, t.Card.PaddingX), style.Gap(0)), materialCard).Children(func() {
				staggerColumn("downloads-catalog-engines-list", 0, func(items *staggerList) {
					for i, fam := range managed {
						idx, family := i, fam
						items.item("cat-eng-"+family.ID, func() {
							if idx > 0 {
								cardDivider()
							}
							rel := resolveEngineReleaseForInstall(st.selectedRelease[family.ID], family.ReleasesForPlatform(hostPlatform, false), hostPlatform)
							s.engineFamilyRow(recommended[family.ID], family, rel, pickEngineBuildForPlatformPref(st, family.ID, rel, hostPlatform, prefersCUDA), hostPlatform)
						})
					}
				})
			})
		})
		if len(managed) == 0 && !hasSupportedManaged {
			secondaryCaption(tr("downloads.engines.none_available"))
		}
		s.renderExternalEngineApps(st, hostPlatform, externalApps, recommended)
		if len(otherPlatform) > 0 {
			componentFoldKeyed("downloads-other-platform-engines", trf("downloads.engines.other_platform_fold", "count", strconv.Itoa(len(otherPlatform))), func() {
				vStack(0, func() {
					for i, fam := range otherPlatform {
						if i > 0 {
							cardDivider()
						}
						s.otherPlatformEngineRow(fam)
					}
				})
			})
		}
		urlSig := bindSignal(&st.customEngineURL, false)
		componentFoldKeyed("downloads-custom-engine-url", tr("downloads.engines.custom_url_fold"), func() {
			vStack(t.Space.Rel.Tight, func() {
				submitEngineURL := func() {
					raw := urlSig.Peek()
					st.customEngineURL = raw
					trimmed := strings.TrimSpace(raw)
					if !s.busy && trimmed != "" && downloadURLError(trimmed) == "" {
						s.acquireEngine(trimmed, "")
					}
					s.notify()
				}
				monoFieldWithSubmit(tr("downloads.engines.custom_url_label"), "", "", downloadURLError(st.customEngineURL), &st.customEngineURL, submitEngineURL)
				ui.Dynamic(func() {
					raw := urlSig.Get()
					st.customEngineURL = raw
					trimmed := strings.TrimSpace(raw)
					canDownload := !s.busy && trimmed != "" && downloadURLError(trimmed) == ""
					dialogActionsRow(func() {
						primaryButton(tr("downloads.engines.download_verify")).Disabled(!canDownload).OnClick(submitEngineURL)
					})
				})
			})
		})
	}).Key("downloads-engines-tab")
}

func (s *viewState) renderExternalEngineApps(st *downloadsUIState, hostPlatform string, externalApps []core.EngineFamilyCatalog, recommended map[string]bool) {
	if len(externalApps) > 0 {
		groupedSection(tr("downloads.engines.external_apps"), nil, func() {
			vStack(0, func() {
				for i, fam := range externalApps {
					if i > 0 {
						cardDivider()
					}
					rel := resolveEngineRelease(st.selectedRelease[fam.ID], fam.ReleasesForPlatform(hostPlatform, false))
					s.externalEngineAppRow(recommended[fam.ID], fam, rel, pickEngineBuildForPlatform(st, fam.ID, rel, hostPlatform))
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

func catalogEngineStatusBadgeMinWidth() float32 {
	c := ui.Current()
	t := tokens()
	return dotBadgeMinWidth(c.Theme().Rem(.86), 2*t.Space.Rel.Tight+2,
		tr("downloads.badge.installing"),
		tr("downloads.badge.installed"),
		tr("common.badge.linked"),
	)
}

type catalogEngineRowSpec struct {
	key          string
	selected     bool
	showRec      bool
	fam          core.EngineFamilyCatalog
	statusBadges func()
	metaLine     func()
	openLabel    string
	onOpen       func()
	actions      func()
}

func (s *viewState) renderCatalogEngineRow(spec catalogEngineRowSpec) {
	t := tokens()
	rowAttrs := []style.Attr{
		style.Width(style.Fill), style.Align(style.Center),
		style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.ControlY), style.Radius(t.Radius.Control),
	}
	if spec.selected {
		rowAttrs = append(rowAttrs, style.Background(t.Color.AccentSelection))
	} else if spec.onOpen != nil {
		rowAttrs = append(rowAttrs,
			style.Cursor(style.CursorPointer),
			style.Hover(style.Background(t.Color.SurfaceHover)),
			style.Pressed(style.Background(t.Color.SurfacePressed)),
		)
	}
	row := ui.Row().Key(spec.key).Style(rowAttrs...)
	row.Children(func() {
		mainArea := ui.Row().Key(spec.key+"-open").Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Group))
		if spec.onOpen != nil {
			mainArea.Role(ui.RoleGroup).Focusable().Label(cmp.Or(spec.openLabel, spec.fam.Name)).OnClick(spec.onOpen)
		}
		mainArea.Children(func() {
			engineIconBox(spec.fam.Name+" "+spec.fam.ID, 36, t.Radius.Control)
			ui.Column().Key(spec.key+"-body").Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), sizeHeightTransition()).Children(func() {
				hWrapCenter(t.Space.Rel.Tight, func() {
					if spec.onOpen != nil {
						truncTextNoFocus(spec.fam.Name, t.Type.Body, 700, t.Color.FgPrimary, false)
					} else {
						truncText(spec.fam.Name, t.Type.Body, 700, t.Color.FgPrimary, false)
					}
					if spec.showRec {
						ui.Box().Key(spec.key+"-rec-badge").Style(style.NoShrink(true), style.AlignSelf(style.Center), collapseTransition()).Children(func() {
							smBadge(tr("engines.badge.recommended"), stateActive, badgeSoft)
						})
					}
					if spec.statusBadges != nil {
						spec.statusBadges()
					}
				})
				if spec.metaLine != nil {
					spec.metaLine()
				}
				if spec.fam.Description != "" {
					prettyText(spec.fam.Description).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
				}
			})
		})
		ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			if spec.actions != nil {
				actWrap := ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
				studioTooltipGroup(actWrap, spec.actions)
			}
			if spec.onOpen != nil {
				design.Icon(remixicon.ChevronRight).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
			}
		})
	})
}

func engineReleaseMetaParts(rel core.EngineRelease, build core.EnginePlatformBuild) []string {
	return slices.Compact(nonEmptyStrings(core.DistributionLabel(rel.Distribution), rel.Version, core.PlatformLabel(build.Platform), build.Variant))
}

func (s *viewState) engineFamilyRow(recommended bool, fam core.EngineFamilyCatalog, rel core.EngineRelease, build core.EnginePlatformBuild, hostPlatform string) {
	st := s.ensureDownloadsUI()
	releaseInstalled, installing := s.isCatalogEngineBuildInstalled(fam.ID, rel, build, hostPlatform), s.isEngineFamilyDownloading(fam)
	s.renderCatalogEngineRow(catalogEngineRowSpec{
		key: "downloads-engine-" + fam.ID, selected: st.engineDrawerOpen && st.engineDrawerFamilyID == fam.ID,
		showRec: recommended, fam: fam,
		openLabel: trf("downloads.engines.versions_urls_label", "id", fam.ID),
		onOpen: func() {
			st.openEngineDrawer(fam.ID, rel.ID, build.Platform, build.ID)
			s.notify()
		},
		statusBadges: func() {
			if releaseInstalled || installing {
				minW := catalogEngineStatusBadgeMinWidth()
				ui.Box().Key("cat-eng-status-"+fam.ID).Style(style.NoShrink(true), style.AlignSelf(style.Center), collapseTransition()).Children(func() {
					if releaseInstalled {
						smBadge(tr("downloads.badge.installed"), stateSuccess, badgeSoft).Style(style.MinWidth(minW))
					} else {
						smBadge(tr("downloads.badge.installing"), stateActive, badgeSoft).Style(style.MinWidth(minW))
					}
				})
			}
		},
		metaLine: func() {
			metaParts := append([]string{core.ModelFormatLabel(fam.ModelFormat)}, engineReleaseMetaParts(rel, build)...)
			if ch := core.ChannelLabel(rel.Channel); ch != "" {
				metaParts = append(metaParts, ch)
			}
			if total := build.TotalBytes(); total > 0 {
				metaParts = append(metaParts, catalogHumanSize(total))
			}
			captionNum(joinParts(slices.Compact(nonEmptyStrings(metaParts...)))).Style(style.MinWidth(0))
		},
		actions: func() {
			if homepage := core.EngineFamilyHomepageURL(fam.ID, "", rel.Version, rel.Distribution); homepage != "" {
				label := trf("downloads.engines.homepage_label", "id", fam.ID)
				cardGhostIconButton(remixicon.Globe, label).Label(label).OnClick(func() {
					s.openDownloadURL(fam.Name, homepage)
					s.notify()
				})
			}
			renderInstallBtn := func(active bool, onInstall func()) {
				btn := primaryIconButton(remixicon.Download, trf("downloads.engines.install_label", "id", fam.ID))
				if active || releaseInstalled {
					btn.Disabled(true)
				} else {
					btn.Disabled(s.busy).OnClick(func() {
						onInstall()
						s.notify()
					})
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
				outlineIconButton(remixicon.ExternalLink, trf("downloads.action.open_download_page_label", "id", fam.ID)).OnClick(func() {
					s.openDownloadURL(fam.Name, build.PrimaryURL())
					s.notify()
				})
			}
		},
	})
}

func (s *viewState) externalEngineAppRow(recommended bool, fam core.EngineFamilyCatalog, rel core.EngineRelease, build core.EnginePlatformBuild) {
	s.renderCatalogEngineRow(catalogEngineRowSpec{
		key: "downloads-ext-" + fam.ID, showRec: recommended, fam: fam,
		statusBadges: func() {
			if s.isEngineFamilyInstalled(fam.ID) {
				minW := catalogEngineStatusBadgeMinWidth()
				ui.Box().Key("cat-ext-status-"+fam.ID).Style(style.NoShrink(true), style.AlignSelf(style.Center), collapseTransition()).Children(func() {
					smBadge(tr("common.badge.linked"), stateSuccess, badgeSoft).Style(style.MinWidth(minW))
				})
			}
		},
		metaLine: func() {
			metaParts := append([]string{core.ModelFormatLabel(fam.ModelFormat)}, engineReleaseMetaParts(rel, build)...)
			captionNum(joinParts(slices.Compact(nonEmptyStrings(metaParts...))))
		},
		actions: func() {
			outlineIconButton(remixicon.ExternalLink, trf("downloads.engines.open_website_label", "id", fam.ID)).OnClick(func() {
				s.openDownloadURL(fam.Name, build.PrimaryURL())
				s.notify()
			})
			outlineIconButton(remixicon.Link, trf("downloads.engines.link_label", "id", fam.ID)).OnClick(func() {
				s.openLocalEngineWizard(fam.ID)
				s.notify()
			})
		},
	})
}

func (s *viewState) otherPlatformEngineRow(fam core.EngineFamilyCatalog) {
	st, t := s.ensureDownloadsUI(), tokens()
	rel := resolveEngineRelease(st.selectedRelease[fam.ID], fam.Releases)
	firstPlatform := "any"
	if platforms := rel.Platforms(); len(platforms) > 0 {
		firstPlatform = platforms[0]
	}
	firstBuild := rel.Builds[0]
	if builds := rel.BuildsForPlatform(firstPlatform); len(builds) > 0 {
		firstBuild = builds[0]
	}
	s.renderCatalogEngineRow(catalogEngineRowSpec{
		key: "downloads-other-engine-" + fam.ID, selected: st.engineDrawerOpen && st.engineDrawerFamilyID == fam.ID, fam: fam,
		openLabel: trf("downloads.engines.versions_urls_label", "id", fam.ID),
		onOpen: func() {
			st.openEngineDrawer(fam.ID, rel.ID, firstPlatform, firstBuild.ID)
			s.notify()
		},
		metaLine: func() {
			metaParts := nonEmptyStrings(core.ModelFormatLabel(fam.ModelFormat), enginePlatformSummary(rel))
			prettyText(joinParts(metaParts)).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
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
