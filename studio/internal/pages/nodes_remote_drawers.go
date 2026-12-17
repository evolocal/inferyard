package pages

import (
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
)

func (s *viewState) remoteModelDrawer(node core.NodeSnapshot, assets inferyard.AssetScan) {
	entry, ok := core.CatalogEntryByID(s.nodes.remoteModelDetails)
	open := bindSettingDraft(ok && entry.Kind == core.CatalogModel, func(next bool) {
		if !next {
			s.nodes.remoteModelDetails = ""
		}
	})
	title := modelCatalogTitle(entry)
	s.renderCatalogModelDrawer(open, catalogModelDrawerOpts{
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
	open := bindSettingDraft(family.ID != "", func(next bool) {
		if !next {
			clearDetails()
		}
	})
	drawer(open, drawerOptions{
		Label: tr("downloads.engine_drawer.title"), Title: family.Name, Width: currentTheme().Space(145),
	}, func(panel ui.Element) {
		panel.Key("remote-engine-drawer")
		t, st, platform := tokens(), s.remoteEngineUI(), nodeTargetPlatform(node)
		hasStable, hasNonStable := engineChannelMix(family.Releases)
		releases := filterEngineReleases(family.Releases, st.drawerStableOnly)
		release := resolveEngineReleaseForInstall(st.selectedRelease[family.ID], releases, platform)
		build := pickEngineBuildForPlatformPref(st, family.ID, release, platform, nodePrefersCUDA(node))
		drawerScrollScaffold("remote-engine-drawer-scroll", func() {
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
		}, func() {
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
		})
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
