package pages

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) downloadsEngineDrawer(c *ui.Context) {
	st := s.ensureDownloadsUI()
	c.Key("downloads-engine-detail-drawer")
	drawerTitle := tr(c, "downloads.engine_drawer.title")
	if !st.engineDrawerOpen {
		drawer(c, &st.engineDrawerOpen, drawerOptions{Label: drawerTitle, Title: drawerTitle}, nil)
		return
	}
	family, ok := s.engineCatalogRegistry().FamilyByID(st.engineDrawerFamilyID)
	if !ok || len(family.Releases) == 0 {
		st.engineDrawerOpen = false
		drawer(c, &st.engineDrawerOpen, drawerOptions{Label: drawerTitle, Title: drawerTitle}, nil)
		return
	}

	hostPlatform := s.downloadsHostPlatform()
	hasStable, hasNonStable := engineChannelMix(family.Releases)
	releases := filterEngineReleases(family.Releases, st.drawerStableOnly && hasStable)
	rel := resolveEngineRelease(st.selectedRelease[family.ID], releases)
	platforms := rel.Platforms()
	activePlatform := resolveEnginePlatform(st.selectedPlatform[family.ID], hostPlatform, platforms)
	builds := rel.BuildsForPlatform(activePlatform)
	build := pickEngineBuildForIDPref(st.selectedBuild[family.ID], builds, activePlatform == hostPlatform && s.localPrefersCUDA())

	drawer(c, &st.engineDrawerOpen, drawerOptions{Label: drawerTitle, Title: family.Name, Width: c.Theme().Space(145)}, func(ui.Element) {
		t := tokens(c)
		drawerScrollScaffold(c, "downloads-engine-drawer-scroll", func() {
			if family.Description != "" {
				prettyText(c, family.Description).FontSize(t.Type.Body).TextColor(t.Color.FgSecondary)
			}
			ui.Row(c.Key("engine-drawer-badges-" + family.ID)).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Transition(sizeHeightTransition(c)).Children(func() {
				smBadge(c, core.ModelFormatLabel(family.ModelFormat), stateNeutral, badgeOutline)
				if rel.Version != "" {
					smBadge(c, rel.Version, stateNeutral, badgeSoft)
				}
				smBadge(c, core.ChannelLabel(rel.Channel), engineChannelState(rel.Channel), badgeSoft)
				if build.Variant != "" {
					smBadge(c, build.Variant, stateNeutral, badgeOutline)
				}
			})
			prettyText(c, trf(c, "downloads.platform.supported_line", "platforms", enginePlatformSummary(rel))).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
			s.engineDrawerConfigSection(c, st, engineDrawerConfigSpec{
				family: family, releases: releases, rel: rel, platforms: platforms,
				activePlatform: activePlatform, builds: builds, build: build,
				hostPlatform: hostPlatform, showStableToggle: hasStable && hasNonStable,
			})
			s.engineDrawerArtifactsSection(c, build)
			s.engineDrawerInstructionsBlock(c, strings.TrimSpace(build.Note), strings.TrimSpace(build.InstallCommand))
		}, nil)
		s.engineDrawerFooter(c, st, family, rel, build, hostPlatform)
	})
}

type engineDrawerConfigSpec struct {
	family           core.EngineFamilyCatalog
	releases         []core.EngineRelease
	rel              core.EngineRelease
	platforms        []string
	activePlatform   string
	builds           []core.EnginePlatformBuild
	build            core.EnginePlatformBuild
	hostPlatform     string
	showStableToggle bool
}

func (s *viewState) engineDrawerConfigSection(c *ui.Context, st *downloadsUIState, spec engineDrawerConfigSpec) {
	t := tokens(c)
	vStack(c, t.Space.Rel.Tight, func() {
		s.engineDrawerSelectors(c, st, spec)
		s.engineDrawerMetaRows(c, spec)
	})
}

func (s *viewState) engineDrawerSelectors(c *ui.Context, st *downloadsUIState, spec engineDrawerConfigSpec) {
	family := spec.family
	collapseReveal(c, "engine-drawer-stable-"+family.ID, spec.showStableToggle, 0, func() {
		prev := st.drawerStableOnly
		components.Switch(c, &st.drawerStableOnly, tr(c, "downloads.engine_drawer.stable_only"))
		if st.drawerStableOnly != prev {
			if nextRel := resolveEngineRelease(st.selectedRelease[family.ID], filterEngineReleases(family.Releases, st.drawerStableOnly)); nextRel.ID != st.selectedRelease[family.ID] {
				st.selectedRelease[family.ID], st.selectedBuild[family.ID] = nextRel.ID, ""
			}
		}
	})
	s.engineDrawerVersionField(c, st, family.ID, spec.releases, spec.rel)
	s.engineDrawerPlatformField(c, st, family.ID, spec.platforms, spec.activePlatform)
	s.engineDrawerVariantField(c, st, family.ID, spec.builds, spec.build)
}

func (s *viewState) engineDrawerVersionField(c *ui.Context, st *downloadsUIState, familyID string, releases []core.EngineRelease, rel core.EngineRelease) {
	collapseReveal(c, "engine-drawer-ver-field-"+familyID, len(releases) > 1, 0, func() {
		opts := make([]components.NativeSelectOption[string], len(releases))
		for i, cand := range releases {
			opts[i] = components.NativeSelectOption[string]{Value: cand.ID, Label: engineReleaseOptionLabel(cand)}
		}
		chosenID := rel.ID
		studioSelectField(c, studioSelectFieldSpec[string]{
			Key: "downloads-drawer-ver-" + familyID, Name: tr(c, "downloads.engine_drawer.select_version"), Selected: &chosenID, Options: opts,
		})
		if chosenID != rel.ID {
			st.selectedRelease[familyID], st.selectedBuild[familyID] = chosenID, ""
		}
	})
}

func (s *viewState) engineDrawerPlatformField(c *ui.Context, st *downloadsUIState, familyID string, platforms []string, activePlatform string) {
	t := tokens(c)
	collapseReveal(c, "engine-drawer-plat-field-"+familyID, len(platforms) > 1, 0, func() {
		opts := make([]richSelectOption[string], len(platforms))
		for i, plat := range platforms {
			p := plat
			opts[i] = richSelectOption[string]{Value: p, Label: core.PlatformLabel(p), Leading: func() { renderBrandOSIcon(c, p, 14, t.Color.FgPrimary) }}
		}
		chosenPlat := activePlatform
		richSelectField(c, "downloads-drawer-plat-"+familyID, tr(c, "downloads.engine_drawer.select_platform"), "", &chosenPlat, opts)
		if chosenPlat != activePlatform {
			st.selectedPlatform[familyID], st.selectedBuild[familyID] = chosenPlat, ""
		}
	})
}

func (s *viewState) engineDrawerVariantField(c *ui.Context, st *downloadsUIState, familyID string, builds []core.EnginePlatformBuild, build core.EnginePlatformBuild) {
	collapseReveal(c, "engine-drawer-variant-ctrl-"+familyID, len(builds) > 1, 0, func() {
		opts := make([]components.NativeSelectOption[string], len(builds))
		for i, cand := range builds {
			label := cmp.Or(cand.Variant, cand.ID)
			if cand.Variant != "" && core.ComputeBackendClass(label) == "gpu" && !strings.Contains(strings.ToLower(label), "gpu") {
				label = "GPU · " + label
			}
			opts[i] = components.NativeSelectOption[string]{Value: cand.ID, Label: label}
		}
		chosenBuild := build.ID
		studioSelectField(c, studioSelectFieldSpec[string]{
			Key: "downloads-drawer-variant-" + familyID, Name: tr(c, "downloads.engine_drawer.select_variant"), Selected: &chosenBuild, Options: opts,
		})
		if chosenBuild != build.ID {
			st.selectedBuild[familyID] = chosenBuild
		}
	})
}

func (s *viewState) engineDrawerMetaRows(c *ui.Context, spec engineDrawerConfigSpec) {
	t := tokens(c)
	family, rel, build := spec.family, spec.rel, spec.build
	keyValueRow(c, tr(c, "downloads.engine_drawer.field.channel"), core.ChannelLabel(rel.Channel), false)
	keyValueRow(c, tr(c, "downloads.engine_drawer.field.distribution"), core.DistributionLabel(rel.Distribution), false)
	keyValueRowWithIcon(c, tr(c, "downloads.engine_drawer.field.platform"), core.PlatformLabel(build.Platform), false, func() { renderBrandOSIcon(c, build.Platform, 14, t.Color.FgPrimary) })
	collapseReveal(c, "engine-drawer-kv-variant-"+family.ID, build.Variant != "", 0, func() {
		if svg, _ := resolveBrandBackendIcon(build.Variant); svg != nil {
			keyValueRowWithIcon(c, tr(c, "downloads.engine_drawer.field.variant"), build.Variant, false, func() { renderBrandBackendIcon(c, build.Variant, 14, t.Color.FgPrimary) })
		} else {
			keyValueRow(c, tr(c, "downloads.engine_drawer.field.variant"), build.Variant, false)
		}
	})
	keyValueRow(c, tr(c, "downloads.engine_drawer.field.acquire_mode"), core.AcquireModeLabel(build.AcquireMode), false)
	total := build.TotalBytes()
	collapseReveal(c, "engine-drawer-kv-size-"+family.ID, total > 0, 0, func() {
		keyValueRow(c, tr(c, "downloads.engine_drawer.field.total_size"), catalogHumanSize(total), true)
	})
	compactNoticeReveal(c, "engine-drawer-platform-mismatch-"+family.ID, build.Platform != "any" && build.Platform != spec.hostPlatform, 0, stateWarning, trf(c, "downloads.engine_drawer.platform_mismatch", "platform", core.PlatformLabel(spec.hostPlatform)))
}

func (s *viewState) engineDrawerArtifactsSection(c *ui.Context, build core.EnginePlatformBuild) {
	t := tokens(c)
	sectionTitle := tr(c, pick(len(build.Artifacts) == 1 && build.Artifacts[0].Role == "release_page", "downloads.engine_drawer.section.urls", "downloads.engine_drawer.section.files"))
	vStack(c.Key("engine-drawer-artifacts"), t.Space.Rel.Tight, func() {
		heading(c, sectionTitle, 3)
		for index, artifact := range build.Artifacts {
			title := cmp.Or(artifact.Label, artifact.Filename)
			applyMaterial(c, ui.Column(c.Key(fmt.Sprintf("downloads-art-%s-%d", build.ID, index))).FillWidth().Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedY), materialInset).Children(func() {
				hWrap(c, t.Space.Rel.Atomic, func() {
					balancedText(c, title).Bold()
					if artifact.Bytes > 0 {
						badge(c, catalogHumanSize(artifact.Bytes), stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
					}
				})
				ui.Text(c, artifact.URL).Selectable().FontSize(t.Type.Caption)
				if artifact.Role != "release_page" {
					sha := strings.TrimSpace(artifact.SHA256)
					shaEl := secondaryCaption(c, pick(sha != "", trf(c, "downloads.engine_drawer.sha256_value", "sha256", sha), tr(c, "downloads.engine_drawer.sha256_missing"))).Selectable()
					if sha != "" {
						shaEl.FontFeatures("tnum")
					}
				}
				studioTooltipGroup(c, ui.Row(c).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
					indexStr := strconv.Itoa(index)
					outlineIconButton(c, remixicon.Copy, tr(c, "common.copy_url")).Label(trf(c, "downloads.engine_drawer.copy_url_label", "buildId", build.ID, "index", indexStr)).
						OnClick(func() { s.copyDownloadText(c, tr(c, "downloads.engine_drawer.section.urls"), artifact.URL) })
					if sha := strings.TrimSpace(artifact.SHA256); sha != "" {
						outlineIconButton(c, remixicon.Copy, tr(c, "downloads.action.copy_sha256")).Label(trf(c, "downloads.engine_drawer.copy_sha256_label", "buildId", build.ID, "index", indexStr)).
							OnClick(func() { s.copyDownloadText(c, "SHA-256", sha) })
					}
					outlineIconButton(c, remixicon.ExternalLink, tr(c, "downloads.engine_drawer.btn.open_link")).Label(trf(c, "downloads.engine_drawer.open_link_label", "buildId", build.ID, "index", indexStr)).
						OnClick(func() { s.openDownloadURL(c, title, artifact.URL) })
				})
			})
		}
	}).Transition(sizeHeightTransition(c))
}

func (s *viewState) engineDrawerInstructionsBlock(c *ui.Context, note, cmd string) {
	t := tokens(c)
	collapseReveal(c, "engine-drawer-instructions", note != "" || cmd != "", t.Space.Rel.Tight, func() {
		heading(c, tr(c, "downloads.engine_drawer.section.instructions"), 3)
		if note != "" {
			prettyText(c, note).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		}
		if cmd != "" {
			applyMaterial(c, ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY), materialInset).Children(func() {
				ui.Text(c, cmd).Grow(1).MinWidth(0).Selectable().FontSize(t.Type.Caption)
				outlineIconButton(c, remixicon.Copy, tr(c, "downloads.action.copy_cmd")).OnClick(func() {
					s.copyDownloadText(c, tr(c, "downloads.copy_subject.install_cmd"), cmd)
				})
			})
		}
	})
}

type engineDrawerCTA struct {
	variant   components.ButtonVariant
	label     string
	ariaLabel string
	disabled  bool
	onClick   func()
}

func (s *viewState) resolveEngineDrawerCTA(c *ui.Context, st *downloadsUIState, family core.EngineFamilyCatalog, rel core.EngineRelease, build core.EnginePlatformBuild, hostPlatform string) engineDrawerCTA {
	releaseInstalled := s.isCatalogEngineBuildInstalled(family.ID, rel, build, hostPlatform)
	cta := engineDrawerCTA{variant: components.ButtonPrimary}
	installAria := trf(c, "downloads.engine_drawer.install_version_label", "id", family.ID)
	setInstallCTA := func(active bool, activeKey string, onInstall func()) {
		cta.ariaLabel = installAria
		switch {
		case active:
			cta.label, cta.disabled = tr(c, activeKey), true
		case releaseInstalled:
			cta.variant, cta.label, cta.disabled = components.ButtonSecondary, tr(c, "downloads.starter.cta.ready"), true
		default:
			cta.label, cta.disabled, cta.onClick = tr(c, "downloads.engine_drawer.install_version"), s.busy, onInstall
		}
	}
	switch {
	case build.AcquireMode == core.EngineAcquireManagedSetup && (build.Platform == hostPlatform || build.Platform == "any"):
		setInstallCTA(s.downloadActive("polystrata") || s.downloadActive(core.ManagedStrataInstallMode), "downloads.action.installing", func() {
			st.engineDrawerOpen = false
			s.acquireManagedSetupEngine(family, rel, build)
		})
	case build.CanManagedVenvInstallOn(hostPlatform):
		setInstallCTA(s.isEngineFamilyDownloading(family), "downloads.action.installing", func() {
			st.engineDrawerOpen = false
			s.acquireManagedEngine(family, rel, build)
		})
	case build.CanDirectDownloadOn(hostPlatform):
		setInstallCTA(s.isEngineSourceDownloading(build.PrimaryURL()), "downloads.action.downloading", func() { s.acquireEngine(build.PrimaryURL(), "") })
	case build.PrimaryURL() != "":
		cta.variant, cta.label, cta.ariaLabel = components.ButtonOutline, tr(c, "downloads.action.open_download_page"), trf(c, "downloads.action.open_download_page_label", "id", family.ID)
		cta.onClick = func() { s.openDownloadURL(c, family.Name, build.PrimaryURL()) }
	}
	return cta
}

func (s *viewState) engineDrawerFooter(c *ui.Context, st *downloadsUIState, family core.EngineFamilyCatalog, rel core.EngineRelease, build core.EnginePlatformBuild, hostPlatform string) {
	t := tokens(c)
	vStack(c.Key("downloads-engine-drawer-footer"), t.Space.Rel.Tight, func() {
		cardDivider(c)
		hWrap(c, t.Space.Rel.Tight, func() {
			hWrapCenter(c, t.Space.Rel.Atomic, func() {
				if family.SupportsWizard {
					ui.Box(c.Key("engine-drawer-register-btn")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
						outlineButton(c, tr(c, "common.action.register_local_engine")).Label(trf(c, "downloads.engine_drawer.register_local_label", "id", family.ID)).OnClick(func() {
							st.engineDrawerOpen = false
							s.openLocalEngineWizard(family.ID)
						})
					})
				}
				if relURL := engineReleaseLink(family, rel); relURL != "" && relURL != build.PrimaryURL() {
					ui.Box(c.Key("engine-drawer-release-page")).Shrink(0).Transition(collapseTransition(c)).Children(func() {
						ghostButton(c, tr(c, "downloads.engine_drawer.open_release_page")).OnClick(func() { s.openDownloadURL(c, family.Name+" "+rel.Version, relURL) })
					})
				}
			})
			ui.Box(c).Grow(1)
			cta := s.resolveEngineDrawerCTA(c, st, family, rel, build, hostPlatform)
			if cta.label != "" {
				ui.Box(c.Key("engine-drawer-primary-cta-wrap")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
					btn := morphingLabelButton(c, "engine-drawer-primary-cta", cta.variant, sizeMD, cta.label).Disabled(cta.disabled)
					if cta.ariaLabel != "" {
						btn.Label(cta.ariaLabel)
					}
					if cta.onClick != nil && btn.Clicked() {
						cta.onClick()
					}
				})
			}
		})
	}).Shrink(0)
}

func engineChannelMix(releases []core.EngineRelease) (hasStable, hasNonStable bool) {
	for _, rel := range releases {
		if rel.Channel == core.ReleaseStable || rel.Channel == core.ReleaseLatest {
			hasStable = true
		} else {
			hasNonStable = true
		}
	}
	return hasStable, hasNonStable
}

func filterEngineReleases(releases []core.EngineRelease, stableOnly bool) []core.EngineRelease {
	if !stableOnly {
		return releases
	}
	var out []core.EngineRelease
	for _, rel := range releases {
		if rel.Channel == core.ReleaseStable || rel.Channel == core.ReleaseLatest {
			out = append(out, rel)
		}
	}
	return pick(len(out) == 0, releases, out)
}

func resolveEngineRelease(wantID string, releases []core.EngineRelease) core.EngineRelease {
	for _, rel := range releases {
		if rel.ID == wantID {
			return rel
		}
	}
	return releases[0]
}
