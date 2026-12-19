package pages

import (
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

type remoteDrawerStateKey struct{ key string }

type remoteDrawerState struct {
	openSig    *ui.Signal[bool]
	lastSynced bool
	onClose    func()
	gen        uint64
}

func (s *viewState) syncRemoteDrawerOpen(key string, isOpen bool, onClose func()) *ui.Signal[bool] {
	st := pageWindowState(remoteDrawerStateKey{key: key}, func() remoteDrawerState {
		return remoteDrawerState{openSig: ui.NewSignal(isOpen).OwnedWrite(), lastSynced: isOpen}
	})
	if st == nil {
		return ui.NewSignal(isOpen).OwnedWrite()
	}
	if st.openSig == nil {
		st.openSig = ui.NewSignal(isOpen).OwnedWrite()
		st.lastSynced = isOpen
	}
	st.gen++
	myGen := st.gen
	st.onClose = onClose
	ui.OnCleanup(func() {
		if st.gen == myGen {
			st.onClose = nil
		}
	})
	st.lastSynced = isOpen
	if st.openSig.Peek() != isOpen {
		st.openSig.Set(isOpen)
	}
	watchChanges(st.openSig.Get, func(next, _ bool) {
		if next == st.lastSynced {
			return
		}
		st.lastSynced = next
		if !next {
			if fn := st.onClose; fn != nil {
				fn()
			}
			s.notify()
		}
	})
	return st.openSig
}

func (s *viewState) remoteModelDrawer(node core.NodeSnapshot, assets inferyard.AssetScan) {
	entry, ok := core.CatalogEntryByID(s.nodes.remoteModelDetails)
	openSig := s.syncRemoteDrawerOpen("remote-model-detail-drawer", ok && entry.Kind == core.CatalogModel, func() {
		s.nodes.remoteModelDetails = ""
	})
	title := modelCatalogTitle(entry)
	s.renderCatalogModelDrawerSig(openSig, catalogModelDrawerOpts{
		drawerKey: "remote-model-detail-drawer", scrollKey: "remote-model-drawer-scroll",
		entry: entry, source: &s.nodes.remoteModelSource, hostPlatform: nodeTargetPlatform(node), isRemote: true,
		copyURL: func(u string) { s.copyNodeText(u) }, copySHA: func(sha string) { s.copyNodeText(sha) },
		renderCTA: func(activeURL string) {
			if entry.Platform == "any" || entry.Platform == nodeTargetPlatform(node) {
				primaryButton(tr("nodes.lib.download_to_node")).
					Disabled(!node.Online || s.busy || remoteCatalogModelInstalled(assets, entry) || remoteDownloadInFlight(node, title, activeURL)).
					OnClick(func() {
						s.nodes.remoteModelDetails = ""
						s.requestModelDownload(remoteCatalogEntryDownloadIntent(node, entry, s.nodes.remoteModelSource))
						s.notify()
					})
			}
		},
	})
}

func (s *viewState) remoteEngineDrawer(node core.NodeSnapshot) {
	var family core.EngineFamilyCatalog
	if s.nodes.remoteEngineDetails != "" {
		for _, cand := range s.remoteEngineFamilies(node) {
			if cand.ID == s.nodes.remoteEngineDetails {
				family = cand
				break
			}
		}
	}
	clearDetails := func() {
		s.nodes.remoteEngineDetails, s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineUpgradePath = "", false, ""
	}
	openSig := s.syncRemoteDrawerOpen("remote-engine-detail-drawer", family.ID != "", clearDetails)
	st, platform := s.remoteEngineUI(), nodeTargetPlatform(node)
	var releases []core.EngineRelease
	var release core.EngineRelease
	var build core.EnginePlatformBuild
	var hasStable, hasNonStable bool
	if family.ID != "" && len(family.Releases) > 0 {
		hasStable, hasNonStable = engineChannelMix(family.Releases)
		releases = filterEngineReleases(family.Releases, st.drawerStableOnly)
		release = resolveEngineReleaseForInstall(st.selectedRelease[family.ID], releases, platform)
		build = pickEngineBuildForPlatformPref(st, family.ID, release, platform, nodePrefersCUDA(node))
	}
	homepageURL := core.EngineFamilyHomepageURL(family.ID, "", release.Version, release.Distribution)
	primaryURL := build.PrimaryURL()
	drawerOpts := drawerOptions{
		Key:        "remote-engine-detail-drawer",
		Label:      tr("downloads.engine_drawer.title"),
		Title:      family.Name,
		Subtitle:   joinParts(nonEmptyStrings(core.ModelFormatLabel(family.ModelFormat), release.Version, core.PlatformLabel(platform))),
		ID:         family.ID,
		CopyableID: true,
		ScrollKey:  "remote-engine-drawer-scroll",
		Width:      currentTheme().Space(145),
	}
	if family.ID != "" {
		drawerOpts.HeaderToolsKey = [2]string{homepageURL, primaryURL}
		drawerOpts.HeaderTools = func() {
			if homepageURL != "" {
				cardGhostIconButton(remixicon.Globe, trf("downloads.engines.homepage_label", "id", family.ID)).OnClick(func() {
					s.openDownloadURL(family.Name, homepageURL)
					s.notify()
				})
			}
			if primaryURL != "" {
				cardGhostIconButton(remixicon.Copy, tr("common.copy_url")).OnClick(func() {
					s.copyNodeText(primaryURL)
					s.notify()
				})
			}
		}
		drawerOpts.Footer = func() {
			button(tr("common.close")).OnClick(func() {
				clearDetails()
				s.notify()
			})
			ui.Box().Style(style.Grow(1))
			installable := remoteEngineBuildInstallable(build, platform)
			req, targetName, isUpgrade := remoteEngineRequestForTarget(node, family, release, build, s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineUpgradePath)
			ctaLabel := pick(installable, remoteEngineActionLabel(isUpgrade), remoteNonInstallableBadge(build.AcquireMode))
			ctaDisabled := !installable || !node.Online || s.busy || remoteEngineExactBuildInstalled(node, family, release, build) || remoteDownloadInFlight(node, req.Title, req.SourceURL)
			morphingLabelButton("remote-engine-drawer-cta", design.ButtonPrimary, sizeMD, ctaLabel).Disabled(ctaDisabled).OnClick(func() {
				if installable {
					s.requestNodeDownloadWithTarget(node, req, targetName, nil)
					s.notify()
				}
			})
		}
	}
	drawerSig(openSig, drawerOpts, func(panel ui.Element) {
		panel.Key("remote-engine-drawer")
		t := tokens()
		if family.Description != "" {
			ui.Text(family.Description).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgSecondary))
		}
		s.engineDrawerConfigSection(st, engineDrawerConfigSpec{
			family: family, releases: releases, rel: release, platforms: []string{platform},
			activePlatform: platform, builds: release.BuildsForPlatform(platform), build: build,
			hostPlatform: platform, showStableToggle: hasStable && hasNonStable,
		})
		s.engineDrawerArtifactsSection(build)
		s.engineDrawerInstructionsBlock(strings.TrimSpace(build.Note), remoteEngineInstallCommand(node, build, platform))
	})
}

func remoteModelSourceControl(label string, source *string) {
	modelSourceSegmented(label, source, remoteDownloadSourceLabel(core.DownloadSourceModelScope), nil)
}

func (s *viewState) remoteEngineUI() *downloadsUIState {
	st := &s.nodes.remoteEngineSelection
	if st.selectedRelease == nil {
		st.selectedRelease, st.selectedBuild, st.selectedPlatform = map[string]string{}, map[string]string{}, map[string]string{}
	}
	return st
}
