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
		drawer(&st.engineDrawerOpen, drawerOptions{Key: "downloads-engine-detail-drawer", Label: drawerTitle, Title: drawerTitle}, nil)
		return
	}
	family, ok := s.engineCatalogRegistry().FamilyByID(st.engineDrawerFamilyID)
	if !ok || len(family.Releases) == 0 {
		st.engineDrawerOpen = false
		drawer(&st.engineDrawerOpen, drawerOptions{Key: "downloads-engine-detail-drawer", Label: drawerTitle, Title: drawerTitle}, nil)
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

	subtitle := joinParts(nonEmptyStrings(core.ModelFormatLabel(family.ModelFormat), rel.Version))
	homepageURL := core.EngineFamilyHomepageURL(family.ID, "", rel.Version, rel.Distribution)
	relURL := engineReleaseLink(family, rel)
	primaryURL := build.PrimaryURL()

	drawer(&st.engineDrawerOpen, drawerOptions{
		Key:            "downloads-engine-detail-drawer",
		Label:          drawerTitle,
		Title:          family.Name,
		Subtitle:       subtitle,
		ID:             family.ID,
		CopyableID:     true,
		ScrollKey:      "downloads-engine-drawer-scroll",
		Width:          currentTheme().Space(145),
		HeaderToolsKey: [3]string{homepageURL, relURL, primaryURL},
		HeaderTools: func() {
			if homepageURL != "" {
				cardGhostIconButton(remixicon.Globe, trf("downloads.engines.homepage_label", "id", family.ID)).OnClick(func() {
					s.openDownloadURL(family.Name, homepageURL)
					s.notify()
				})
			}
			if relURL != "" && relURL != primaryURL && relURL != homepageURL {
				cardGhostIconButton(remixicon.ExternalLink, tr("downloads.engine_drawer.open_release_page")).OnClick(func() {
					s.openDownloadURL(family.Name+" "+rel.Version, relURL)
					s.notify()
				})
			}
			if primaryURL != "" {
				cardGhostIconButton(remixicon.Copy, tr("common.copy_url")).OnClick(func() {
					s.copyDownloadText(tr("downloads.engine_drawer.section.urls"), primaryURL)
					s.notify()
				})
			}
		},
		Footer: func() {
			s.engineDrawerFooter(st, family, rel, build, hostPlatform)
		},
	}, func(ui.Element) {
		t := design.TokensOf()
		if family.Description != "" {
			prettyText(family.Description).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgSecondary))
		}
		s.engineDrawerConfigSection(st, engineDrawerConfigSpec{
			family: family, releases: releases, rel: rel, platforms: platforms,
			activePlatform: activePlatform, builds: builds, build: build,
			hostPlatform: hostPlatform, showStableToggle: hasStable && hasNonStable,
		})
		s.engineDrawerArtifactsSection(build)
		s.engineDrawerInstructionsBlock(strings.TrimSpace(build.Note), strings.TrimSpace(build.InstallCommand))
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
	t := design.TokensOf()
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
	t := design.TokensOf()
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
	t := design.TokensOf()
	family, rel, build := spec.family, spec.rel, spec.build
	platformSub := ""
	if len(rel.Platforms()) > 1 {
		platformSub = enginePlatformSummary(rel)
	}
	items := []factGridItem{
		{
			Label: tr("downloads.engine_drawer.field.channel"),
			ValueNode: func() {
				smBadge(core.ChannelLabel(rel.Channel), engineChannelState(rel.Channel), badgeSoft)
			},
		},
		{
			Label: tr("downloads.engine_drawer.field.distribution"),
			Value: core.DistributionLabel(rel.Distribution),
		},
		{
			Label:   tr("downloads.engine_drawer.field.platform"),
			Value:   core.PlatformLabel(build.Platform),
			Leading: func() { renderBrandOSIcon(build.Platform, 14, t.Color.FgPrimary) },
			Subtext: platformSub,
		},
	}
	if build.Variant != "" {
		variantItem := factGridItem{
			Label: tr("downloads.engine_drawer.field.variant"),
			Value: build.Variant,
		}
		if svg, _ := resolveBrandBackendIcon(build.Variant); svg != nil {
			v := build.Variant
			variantItem.Leading = func() { renderBrandBackendIcon(v, 14, t.Color.FgPrimary) }
		}
		items = append(items, variantItem)
	}
	items = append(items, factGridItem{
		Label: tr("downloads.engine_drawer.field.acquire_mode"),
		Value: core.AcquireModeLabel(build.AcquireMode),
	})
	if total := build.TotalBytes(); total > 0 {
		items = append(items, factGridItem{
			Label:     tr("downloads.engine_drawer.field.total_size"),
			Value:     catalogHumanSize(total),
			Monospace: true,
		})
	}
	factGridWell(items, factGridOptions{MaxCols: 3, MinColWidth: 152})
	compactNoticeReveal("engine-drawer-platform-mismatch-"+family.ID, build.Platform != "any" && build.Platform != spec.hostPlatform, 0, design.StateWarning, trf("downloads.engine_drawer.platform_mismatch", "platform", core.PlatformLabel(spec.hostPlatform)))
}

func (s *viewState) renderEngineDrawerArtifactTile(build core.EnginePlatformBuild, index int, artifact core.EngineArtifact) {
	t := design.TokensOf()
	title := cmp.Or(artifact.Label, artifact.Filename)
	sha := strings.TrimSpace(artifact.SHA256)
	indexStr := strconv.Itoa(index)
	cardInsetWell(ui.Column().Key(fmt.Sprintf("downloads-art-%s-%d", build.ID, index)).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				truncTextMiddle(title, t.Type.Body, 600, t.Color.FgPrimary, false).Style(style.Grow(1), style.MinWidth(0))
				if artifact.Bytes > 0 {
					captionNum(catalogHumanSize(artifact.Bytes)).Style(style.NoShrink(true), style.SingleLine(true))
				}
			})
			design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
				cardGhostIconButton(remixicon.Copy, tr("common.copy_url")).
					Label(trf("downloads.engine_drawer.copy_url_label", "buildId", build.ID, "index", indexStr)).
					OnClick(func() { s.copyDownloadText(tr("downloads.engine_drawer.section.urls"), artifact.URL); s.notify() })
				if sha != "" {
					moreMenuButton(moreMenuOptions{
						ID:      fmt.Sprintf("eng-art-more-%s-%d", build.ID, index),
						Tooltip: tr("common.more") + " · " + title,
						Items: []moreMenuItem{
							{
								Label: tr("downloads.action.copy_sha256"),
								Icon:  remixicon.Copy,
								OnClick: func() {
									s.copyDownloadText("SHA-256", sha)
								},
							},
							{
								Label: tr("downloads.engine_drawer.btn.open_link"),
								Icon:  remixicon.ExternalLink,
								OnClick: func() {
									s.openDownloadURL(title, artifact.URL)
								},
							},
						},
					})
				} else {
					cardGhostIconButton(remixicon.ExternalLink, tr("downloads.engine_drawer.btn.open_link")).
						Label(trf("downloads.engine_drawer.open_link_label", "buildId", build.ID, "index", indexStr)).
						OnClick(func() { s.openDownloadURL(title, artifact.URL); s.notify() })
				}
			})
		})
		urlEl := ui.Text(artifact.URL).Selectable().Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
		design.TooltipIfTruncated(urlEl, artifact.URL, artifact.URL, t.Type.Caption, false)
		if artifact.Role != "release_page" && sha != "" {
			factGrid([]factGridItem{{
				Label:      "SHA-256",
				Value:      sha,
				Monospace:  true,
				SingleLine: true,
				Copyable:   true,
			}}, factGridOptions{MaxCols: 1})
		}
	})
}

func (s *viewState) engineDrawerArtifactsSection(build core.EnginePlatformBuild) {
	t := design.TokensOf()
	sectionTitle := tr(pick(len(build.Artifacts) == 1 && build.Artifacts[0].Role == "release_page", "downloads.engine_drawer.section.urls", "downloads.engine_drawer.section.files"))
	vStack(t.Space.Rel.Tight, func() {
		heading(sectionTitle, 3)
		host := ui.Box().Style(style.Width(style.Fill), style.MinWidth(0))
		cols := 1
		if len(build.Artifacts) > 1 {
			cols = responsiveColumns(host, 240, 2)
		}
		host.Children(func() {
			ui.Box().Style(
				style.Width(style.Fill),
				style.MinWidth(0),
				style.Columns(style.Repeat(cols, style.Fr(1))),
				style.Gap(t.Space.Rel.Tight),
			).Children(func() {
				for index, artifact := range build.Artifacts {
					s.renderEngineDrawerArtifactTile(build, index, artifact)
				}
			})
		})
	}).Key("engine-drawer-artifacts-" + build.ID).Style(sizeHeightTransition())
}

func (s *viewState) engineDrawerInstructionsBlock(note, cmd string) {
	t := design.TokensOf()
	collapseReveal("engine-drawer-instructions", note != "" || cmd != "", t.Space.Rel.Tight, func() {
		heading(tr("downloads.engine_drawer.section.instructions"), 3)
		if note != "" {
			prettyText(note).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		}
		if cmd != "" {
			cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(func() {
				ui.Text(cmd).Style(style.Grow(1), style.MinWidth(0), style.FontSize(t.Type.Caption)).Selectable()
				cardGhostIconButton(remixicon.Copy, tr("downloads.action.copy_cmd")).OnClick(func() {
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
	if family.SupportsWizard {
		ui.Box().Key("engine-drawer-register-btn").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
			outlineButton(tr("common.action.register_local_engine")).Label(trf("downloads.engine_drawer.register_local_label", "id", family.ID)).OnClick(func() {
				st.engineDrawerOpen = false
				s.openLocalEngineWizard(family.ID)
				s.notify()
			})
		})
	}
	ui.Box().Style(style.Grow(1))
	cta := s.resolveEngineDrawerCTA(st, family, rel, build, hostPlatform)
	if cta.label != "" {
		ui.Box().Key("engine-drawer-primary-cta-wrap").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
			btn := morphingLabelButton("engine-drawer-primary-cta", cta.variant, design.SizeMD, cta.label).Disabled(cta.disabled)
			if cta.ariaLabel != "" {
				btn.Label(cta.ariaLabel)
			}
			if cta.onClick != nil {
				btn.OnClick(cta.onClick)
			}
		})
	}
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
