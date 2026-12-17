package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) downloadsEngineDrawer() {
	st := s.ensureDownloadsUI()
	drawerTitle := tr("downloads.engine_drawer.title")
	if !st.engineDrawerOpen {
		drawer(&st.engineDrawerOpen, drawerOptions{Label: drawerTitle, Title: drawerTitle}, nil)
		return
	}
	family, ok := s.engineCatalogRegistry().FamilyByID(st.engineDrawerFamilyID)
	if !ok || len(family.Releases) == 0 {
		st.engineDrawerOpen = false
		drawer(&st.engineDrawerOpen, drawerOptions{Label: drawerTitle, Title: drawerTitle}, nil)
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

	drawer(&st.engineDrawerOpen, drawerOptions{Label: drawerTitle, Title: family.Name, Width: currentTheme().Space(145)}, func(ui.Element) {
		t := tokens()
		drawerScrollScaffold("downloads-engine-drawer-scroll", func() {
			if family.Description != "" {
				prettyText(family.Description).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgSecondary))
			}
			ui.Row().Key("engine-drawer-badges-"+family.ID).Style(style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), sizeHeightTransition()).Children(func() {
				smBadge(core.ModelFormatLabel(family.ModelFormat), stateNeutral, badgeOutline)
				if rel.Version != "" {
					smBadge(rel.Version, stateNeutral, badgeSoft)
				}
				smBadge(core.ChannelLabel(rel.Channel), engineChannelState(rel.Channel), badgeSoft)
				if build.Variant != "" {
					smBadge(build.Variant, stateNeutral, badgeOutline)
				}
			})
			prettyText(trf("downloads.platform.supported_line", "platforms", enginePlatformSummary(rel))).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			s.engineDrawerConfigSection(st, engineDrawerConfigSpec{
				family: family, releases: releases, rel: rel, platforms: platforms,
				activePlatform: activePlatform, builds: builds, build: build,
				hostPlatform: hostPlatform, showStableToggle: hasStable && hasNonStable,
			})
			s.engineDrawerArtifactsSection(build)
			s.engineDrawerInstructionsBlock(strings.TrimSpace(build.Note), strings.TrimSpace(build.InstallCommand))
		}, nil)
		s.engineDrawerFooter(st, family, rel, build, hostPlatform)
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

func (s *viewState) engineDrawerConfigSection(st *downloadsUIState, spec engineDrawerConfigSpec) {
	t := tokens()
	vStack(t.Space.Rel.Tight, func() {
		s.engineDrawerSelectors(st, spec)
		s.engineDrawerMetaRows(spec)
	})
}

func (s *viewState) engineDrawerSelectors(st *downloadsUIState, spec engineDrawerConfigSpec) {
	family := spec.family
	collapseReveal("engine-drawer-stable-"+family.ID, spec.showStableToggle, 0, func() {
		bindSignal(&st.drawerStableOnly, true, func(next bool) {
			if nextRel := resolveEngineRelease(st.selectedRelease[family.ID], filterEngineReleases(family.Releases, next)); nextRel.ID != st.selectedRelease[family.ID] {
				st.selectedRelease[family.ID], st.selectedBuild[family.ID] = nextRel.ID, ""
			}
		})
		studioSwitch(&st.drawerStableOnly, tr("downloads.engine_drawer.stable_only"))
	})
	s.engineDrawerVersionField(st, family.ID, spec.releases, spec.rel)
	s.engineDrawerPlatformField(st, family.ID, spec.platforms, spec.activePlatform)
	s.engineDrawerVariantField(st, family.ID, spec.builds, spec.build)
}

func (s *viewState) engineDrawerVersionField(st *downloadsUIState, familyID string, releases []core.EngineRelease, rel core.EngineRelease) {
	collapseReveal("engine-drawer-ver-field-"+familyID, len(releases) > 1, 0, func() {
		opts := make([]design.NativeSelectOption[string], len(releases))
		for i, cand := range releases {
			opts[i] = design.NativeSelectOption[string]{Value: cand.ID, Label: engineReleaseOptionLabel(cand)}
		}
		chosenPtr := pageWindowState("downloads-drawer-ver-sel-"+familyID, func() string { return rel.ID })
		*chosenPtr = rel.ID
		sig := bindSignal(chosenPtr, true, func(next string) {
			st.selectedRelease[familyID], st.selectedBuild[familyID] = next, ""
		})
		if sig.Peek() != rel.ID {
			sig.Set(rel.ID)
		}
		studioSelectField(studioSelectFieldSpec[string]{
			Key: "downloads-drawer-ver-" + familyID, Name: tr("downloads.engine_drawer.select_version"), Selected: chosenPtr, Options: opts,
		})
	})
}

func (s *viewState) engineDrawerPlatformField(st *downloadsUIState, familyID string, platforms []string, activePlatform string) {
	t := tokens()
	collapseReveal("engine-drawer-plat-field-"+familyID, len(platforms) > 1, 0, func() {
		opts := make([]richSelectOption[string], len(platforms))
		for i, plat := range platforms {
			p := plat
			opts[i] = richSelectOption[string]{Value: p, Label: core.PlatformLabel(p), Leading: func() { renderBrandOSIcon(p, 14, t.Color.FgPrimary) }}
		}
		chosenPtr := pageWindowState("downloads-drawer-plat-sel-"+familyID, func() string { return activePlatform })
		*chosenPtr = activePlatform
		sig := bindSignal(chosenPtr, true, func(next string) {
			st.selectedPlatform[familyID], st.selectedBuild[familyID] = next, ""
		})
		if sig.Peek() != activePlatform {
			sig.Set(activePlatform)
		}
		richSelectField("downloads-drawer-plat-"+familyID, tr("downloads.engine_drawer.select_platform"), "", chosenPtr, opts)
	})
}

func (s *viewState) engineDrawerVariantField(st *downloadsUIState, familyID string, builds []core.EnginePlatformBuild, build core.EnginePlatformBuild) {
	collapseReveal("engine-drawer-variant-ctrl-"+familyID, len(builds) > 1, 0, func() {
		opts := make([]design.NativeSelectOption[string], len(builds))
		for i, cand := range builds {
			label := cmp.Or(cand.Variant, cand.ID)
			if cand.Variant != "" && core.ComputeBackendClass(label) == "gpu" && !strings.Contains(strings.ToLower(label), "gpu") {
				label = "GPU · " + label
			}
			opts[i] = design.NativeSelectOption[string]{Value: cand.ID, Label: label}
		}
		chosenPtr := pageWindowState("downloads-drawer-variant-sel-"+familyID, func() string { return build.ID })
		*chosenPtr = build.ID
		sig := bindSignal(chosenPtr, true, func(next string) {
			st.selectedBuild[familyID] = next
		})
		if sig.Peek() != build.ID {
			sig.Set(build.ID)
		}
		studioSelectField(studioSelectFieldSpec[string]{
			Key: "downloads-drawer-variant-" + familyID, Name: tr("downloads.engine_drawer.select_variant"), Selected: chosenPtr, Options: opts,
		})
	})
}

func (s *viewState) engineDrawerMetaRows(spec engineDrawerConfigSpec) {
	t := tokens()
	family, rel, build := spec.family, spec.rel, spec.build
	keyValueRow(tr("downloads.engine_drawer.field.channel"), core.ChannelLabel(rel.Channel), false)
	keyValueRow(tr("downloads.engine_drawer.field.distribution"), core.DistributionLabel(rel.Distribution), false)
	keyValueRowWithIcon(tr("downloads.engine_drawer.field.platform"), core.PlatformLabel(build.Platform), false, func() { renderBrandOSIcon(build.Platform, 14, t.Color.FgPrimary) })
	collapseReveal("engine-drawer-kv-variant-"+family.ID, build.Variant != "", 0, func() {
		if svg, _ := resolveBrandBackendIcon(build.Variant); svg != nil {
			keyValueRowWithIcon(tr("downloads.engine_drawer.field.variant"), build.Variant, false, func() { renderBrandBackendIcon(build.Variant, 14, t.Color.FgPrimary) })
		} else {
			keyValueRow(tr("downloads.engine_drawer.field.variant"), build.Variant, false)
		}
	})
	keyValueRow(tr("downloads.engine_drawer.field.acquire_mode"), core.AcquireModeLabel(build.AcquireMode), false)
	total := build.TotalBytes()
	collapseReveal("engine-drawer-kv-size-"+family.ID, total > 0, 0, func() {
		keyValueRow(tr("downloads.engine_drawer.field.total_size"), catalogHumanSize(total), true)
	})
	compactNoticeReveal("engine-drawer-platform-mismatch-"+family.ID, build.Platform != "any" && build.Platform != spec.hostPlatform, 0, stateWarning, trf("downloads.engine_drawer.platform_mismatch", "platform", core.PlatformLabel(spec.hostPlatform)))
}

func (s *viewState) engineDrawerArtifactsSection(build core.EnginePlatformBuild) {
	t := tokens()
	sectionTitle := tr(pick(len(build.Artifacts) == 1 && build.Artifacts[0].Role == "release_page", "downloads.engine_drawer.section.urls", "downloads.engine_drawer.section.files"))
	vStack(t.Space.Rel.Tight, func() {
		heading(sectionTitle, 3)
		for index, artifact := range build.Artifacts {
			title := cmp.Or(artifact.Label, artifact.Filename)
			applyMaterial(ui.Column().Key(fmt.Sprintf("downloads-art-%s-%d", build.ID, index)).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY)), materialInset).Children(func() {
				hWrap(t.Space.Rel.Atomic, func() {
					balancedText(title).Style(style.FontWeight(style.Bold))
					if artifact.Bytes > 0 {
						badge(catalogHumanSize(artifact.Bytes), stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
					}
				})
				ui.Text(artifact.URL).Selectable().Style(style.FontSize(t.Type.Caption))
				if artifact.Role != "release_page" {
					sha := strings.TrimSpace(artifact.SHA256)
					shaEl := secondaryCaption(pick(sha != "", trf("downloads.engine_drawer.sha256_value", "sha256", sha), tr("downloads.engine_drawer.sha256_missing"))).Selectable()
					if sha != "" {
						shaEl.Style(style.FontFeatures("tnum"))
					}
				}
				studioTooltipGroup(ui.Row().Style(style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
					indexStr := strconv.Itoa(index)
					outlineIconButton(remixicon.Copy, tr("common.copy_url")).Label(trf("downloads.engine_drawer.copy_url_label", "buildId", build.ID, "index", indexStr)).
						OnClick(func() { s.copyDownloadText(tr("downloads.engine_drawer.section.urls"), artifact.URL); s.notify() })
					if sha := strings.TrimSpace(artifact.SHA256); sha != "" {
						outlineIconButton(remixicon.Copy, tr("downloads.action.copy_sha256")).Label(trf("downloads.engine_drawer.copy_sha256_label", "buildId", build.ID, "index", indexStr)).
							OnClick(func() { s.copyDownloadText("SHA-256", sha); s.notify() })
					}
					outlineIconButton(remixicon.ExternalLink, tr("downloads.engine_drawer.btn.open_link")).Label(trf("downloads.engine_drawer.open_link_label", "buildId", build.ID, "index", indexStr)).
						OnClick(func() { s.openDownloadURL(title, artifact.URL); s.notify() })
				})
			})
		}
	}).Key("engine-drawer-artifacts-" + build.ID).Style(sizeHeightTransition())
}

func (s *viewState) engineDrawerInstructionsBlock(note, cmd string) {
	t := tokens()
	collapseReveal("engine-drawer-instructions", note != "" || cmd != "", t.Space.Rel.Tight, func() {
		heading(tr("downloads.engine_drawer.section.instructions"), 3)
		if note != "" {
			prettyText(note).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		}
		if cmd != "" {
			applyMaterial(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY)), materialInset).Children(func() {
				ui.Text(cmd).Style(style.Grow(1), style.MinWidth(0), style.FontSize(t.Type.Caption)).Selectable()
				outlineIconButton(remixicon.Copy, tr("downloads.action.copy_cmd")).OnClick(func() {
					s.copyDownloadText(tr("downloads.copy_subject.install_cmd"), cmd)
					s.notify()
				})
			})
		}
	})
}

type engineDrawerCTA struct {
	variant   design.ButtonVariant
	label     string
	ariaLabel string
	disabled  bool
	onClick   func()
}

func (s *viewState) resolveEngineDrawerCTA(st *downloadsUIState, family core.EngineFamilyCatalog, rel core.EngineRelease, build core.EnginePlatformBuild, hostPlatform string) engineDrawerCTA {
	releaseInstalled := s.isCatalogEngineBuildInstalled(family.ID, rel, build, hostPlatform)
	cta := engineDrawerCTA{variant: design.ButtonPrimary}
	installAria := trf("downloads.engine_drawer.install_version_label", "id", family.ID)
	setInstallCTA := func(active bool, activeKey string, onInstall func()) {
		cta.ariaLabel = installAria
		switch {
		case active:
			cta.label, cta.disabled = tr(activeKey), true
		case releaseInstalled:
			cta.variant, cta.label, cta.disabled = design.ButtonSecondary, tr("downloads.starter.cta.ready"), true
		default:
			cta.label, cta.disabled, cta.onClick = tr("downloads.engine_drawer.install_version"), s.busy, onInstall
		}
	}
	switch {
	case build.AcquireMode == core.EngineAcquireManagedSetup && (build.Platform == hostPlatform || build.Platform == "any"):
		setInstallCTA(s.downloadActive("polystrata") || s.downloadActive(core.ManagedStrataInstallMode), "downloads.action.installing", func() {
			st.engineDrawerOpen = false
			s.acquireManagedSetupEngine(family, rel, build)
			s.notify()
		})
	case build.CanManagedVenvInstallOn(hostPlatform):
		setInstallCTA(s.isEngineFamilyDownloading(family), "downloads.action.installing", func() {
			st.engineDrawerOpen = false
			s.acquireManagedEngine(family, rel, build)
			s.notify()
		})
	case build.CanDirectDownloadOn(hostPlatform):
		setInstallCTA(s.isEngineSourceDownloading(build.PrimaryURL()), "downloads.action.downloading", func() {
			s.acquireEngine(build.PrimaryURL(), "")
			s.notify()
		})
	case build.PrimaryURL() != "":
		cta.variant, cta.label, cta.ariaLabel = design.ButtonOutline, tr("downloads.action.open_download_page"), trf("downloads.action.open_download_page_label", "id", family.ID)
		cta.onClick = func() { s.openDownloadURL(family.Name, build.PrimaryURL()); s.notify() }
	}
	return cta
}

func (s *viewState) engineDrawerFooter(st *downloadsUIState, family core.EngineFamilyCatalog, rel core.EngineRelease, build core.EnginePlatformBuild, hostPlatform string) {
	t := tokens()
	vStack(t.Space.Rel.Tight, func() {
		cardDivider()
		hWrap(t.Space.Rel.Tight, func() {
			hWrapCenter(t.Space.Rel.Atomic, func() {
				if family.SupportsWizard {
					ui.Box().Key("engine-drawer-register-btn").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
						outlineButton(tr("common.action.register_local_engine")).Label(trf("downloads.engine_drawer.register_local_label", "id", family.ID)).OnClick(func() {
							st.engineDrawerOpen = false
							s.openLocalEngineWizard(family.ID)
							s.notify()
						})
					})
				}
				if relURL := engineReleaseLink(family, rel); relURL != "" && relURL != build.PrimaryURL() {
					ui.Box().Key("engine-drawer-release-page").Style(style.NoShrink(true), collapseTransition()).Children(func() {
						ghostButton(tr("downloads.engine_drawer.open_release_page")).OnClick(func() {
							s.openDownloadURL(family.Name+" "+rel.Version, relURL)
							s.notify()
						})
					})
				}
			})
			ui.Box().Style(style.Grow(1))
			cta := s.resolveEngineDrawerCTA(st, family, rel, build, hostPlatform)
			if cta.label != "" {
				ui.Box().Key("engine-drawer-primary-cta-wrap").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
					btn := morphingLabelButton("engine-drawer-primary-cta", cta.variant, sizeMD, cta.label).Disabled(cta.disabled)
					if cta.ariaLabel != "" {
						btn.Label(cta.ariaLabel)
					}
					if cta.onClick != nil {
						btn.OnClick(cta.onClick)
					}
				})
			}
		})
	}).Key("engine-drawer-footer").Style(style.NoShrink(true))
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
