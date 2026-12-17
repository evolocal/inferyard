package pages

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
)

func (s *viewState) remoteModelDrawer(c *ui.Context, node core.NodeSnapshot, assets inferyard.AssetScan) {
	entry, ok := core.CatalogEntryByID(s.nodes.remoteModelDetails)
	open := ok && entry.Kind == core.CatalogModel
	title := modelCatalogTitle(entry)
	s.renderCatalogModelDrawer(c, &open, catalogModelDrawerOpts{
		drawerKey: "remote-model-detail-drawer", scrollKey: "remote-model-drawer-scroll",
		entry: entry, source: &s.nodes.remoteModelSource, hostPlatform: nodeTargetPlatform(node), isRemote: true,
		copyURL: func(u string) { s.copyNodeText(c, u) }, copySHA: func(sha string) { s.copyNodeText(c, sha) },
		renderCTA: func(activeURL string) {
			if entry.Platform == "any" || entry.Platform == nodeTargetPlatform(node) {
				primaryButton(c, tr(c, "nodes.lib.download_to_node")).
					Disabled(!node.Online || s.busy || remoteCatalogModelInstalled(assets, entry) || remoteDownloadInFlight(node, title, activeURL)).
					OnClick(func() {
						s.nodes.remoteModelDetails = ""
						s.requestModelDownload(remoteCatalogEntryDownloadIntent(node, entry, s.nodes.remoteModelSource))
					})
			}
		},
	})
	if !open {
		s.nodes.remoteModelDetails = ""
	}
}

func (s *viewState) remoteEngineDrawer(c *ui.Context, node core.NodeSnapshot) {
	var family core.EngineFamilyCatalog
	if s.nodes.remoteEngineDetails != "" {
		for _, cand := range s.remoteEngineFamilies(node) {
			if cand.ID == s.nodes.remoteEngineDetails {
				family = cand
				break
			}
		}
	}
	open := family.ID != ""
	drawer(c.Key("remote-engine-detail-drawer"), &open, drawerOptions{
		Label: tr(c, "downloads.engine_drawer.title"), Title: family.Name, Width: c.Theme().Space(145),
	}, func(ui.Element) {
		t, st, platform := tokens(c), s.remoteEngineUI(), nodeTargetPlatform(node)
		hasStable, hasNonStable := engineChannelMix(family.Releases)
		releases := filterEngineReleases(family.Releases, st.drawerStableOnly)
		release := resolveEngineReleaseForInstall(st.selectedRelease[family.ID], releases, platform)
		build := pickEngineBuildForPlatformPref(st, family.ID, release, platform, nodePrefersCUDA(node))
		drawerScrollScaffold(c, "remote-engine-drawer-scroll", func() {
			if family.Description != "" {
				ui.Text(c, family.Description).FontSize(t.Type.Body).TextColor(t.Color.FgSecondary)
			}
			s.engineDrawerConfigSection(c, st, engineDrawerConfigSpec{
				family: family, releases: releases, rel: release, platforms: []string{platform},
				activePlatform: platform, builds: release.BuildsForPlatform(platform), build: build,
				hostPlatform: platform, showStableToggle: hasStable && hasNonStable,
			})
			s.engineDrawerArtifactsSection(c, build)
			s.engineDrawerInstructionsBlock(c, strings.TrimSpace(build.Note), remoteEngineInstallCommand(node, build, platform))
		}, func() {
			if button(c, tr(c, "common.close")).Clicked() {
				open = false
			}
			ui.Box(c).Grow(1)
			installable := remoteEngineBuildInstallable(build, platform)
			req, targetName, isUpgrade := remoteEngineRequestForTarget(node, family, release, build, s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineUpgradePath)
			ctaLabel := pick(installable, remoteEngineActionLabel(c, isUpgrade), remoteNonInstallableBadge(c, build.AcquireMode))
			ctaDisabled := !installable || !node.Online || s.busy || remoteEngineExactBuildInstalled(node, family, release, build) || remoteDownloadInFlight(node, req.Title, req.SourceURL)
			btn := morphingLabelButton(c, "remote-engine-drawer-cta", design.ButtonPrimary, sizeMD, ctaLabel).Disabled(ctaDisabled)
			if installable && btn.Clicked() {
				s.requestNodeDownloadWithTarget(node, req, targetName, nil)
			}
		})
	})
	if !open {
		s.nodes.remoteEngineDetails, s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineUpgradePath = "", false, ""
	}
}

func remoteModelSourceControl(c *ui.Context, label string, source *string) {
	modelSourceSegmented(c, label, source, remoteDownloadSourceLabel(core.DownloadSourceModelScope), nil)
}

func (s *viewState) remoteEngineUI() *downloadsUIState {
	st := &s.nodes.remoteEngineSelection
	if st.selectedRelease == nil {
		st.selectedRelease, st.selectedBuild, st.selectedPlatform = map[string]string{}, map[string]string{}, map[string]string{}
	}
	return st
}
