package pages

import (
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

func (s *viewState) catalogModelCard(st *downloadsUIState, entry core.CatalogEntry) {
	activeURL, activeSourceLabel := modelCatalogSource(entry, st.modelSource)
	downloading := s.isModelEntryDownloading(entry)
	s.renderCatalogModelCard(catalogModelCardOpts{
		key: "downloads-model-" + entry.ID, entry: entry, selected: st.modelDrawerOpen && st.modelDrawerID == entry.ID,
		downloaded: s.isModelEntryDownloaded(entry), downloading: downloading,
		sourceLabel: activeSourceLabel, homepages: modelCatalogHomepages(entry, st.modelSource),
		onDetails: func() { st.openModelDrawer(entry.ID); s.notify() },
		renderDownloadAction: func() {
			lbl := trf("downloads.models.download_label", "id", entry.ID)
			if downloading {
				cardGhostIconButton(kubai.Download, tr("downloads.action.downloading")).Label(lbl).Disabled(true)
				return
			}
			cardPrimaryIconButton(kubai.Download, tr("downloads.action.download")).Label(lbl).Disabled(s.busy).OnClick(func() {
				s.requestModelDownload(localCatalogEntryDownloadIntent(entry, st.modelSource, activeURL))
				s.notify()
			})
		},
	})
}

func (s *viewState) remoteCatalogModelCard(node core.NodeSnapshot, assets inferyard.AssetScan, hw deviceObject, entry core.CatalogEntry) {
	activeURL, activeSourceLabel := modelCatalogSource(entry, s.nodes.remoteModelSource)
	title := modelCatalogTitle(entry)
	installed, downloading := remoteCatalogModelInstalled(assets, entry), remoteDownloadInFlight(node, title, activeURL)
	fitText, fitKind := remoteModelFitBadge(hw, entry.Bytes)
	s.renderCatalogModelCard(catalogModelCardOpts{
		key: "remote-cat-model-" + entry.ID, entry: entry, selected: s.nodes.remoteModelDetails == entry.ID,
		downloaded: installed, downloading: downloading, fitText: fitText, fitKind: fitKind,
		sourceLabel: activeSourceLabel, homepages: modelCatalogHomepages(entry, s.nodes.remoteModelSource),
		onDetails: func() { s.nodes.remoteModelDetails = entry.ID; s.notify() },
		renderDownloadAction: func() {
			dlLabel := tr("nodes.lib.download_to_node")
			cardPrimaryIconButton(kubai.Download, dlLabel).Label(dlLabel + " · " + title).
				Disabled(!node.Online || s.busy || installed || downloading).
				OnClick(func() {
					s.requestModelDownload(remoteCatalogEntryDownloadIntent(node, entry, s.nodes.remoteModelSource))
					s.notify()
				})
		},
	})
}

func splitCatalogModelsByPlatform(platform string, excludeStrata bool) (supported, otherPlatform []core.CatalogEntry) {
	for _, entry := range core.Catalog() {
		if entry.Kind != core.CatalogModel || !entry.Downloadable() || (excludeStrata && entry.Format == "strata_pack") {
			continue
		}
		if entry.Platform == "any" || entry.Platform == platform {
			supported = append(supported, entry)
		} else {
			otherPlatform = append(otherPlatform, entry)
		}
	}
	return supported, otherPlatform
}

func splitDownloadableCatalogModels(platform string) (supported, otherPlatform []core.CatalogEntry) {
	return splitCatalogModelsByPlatform(platform, false)
}

func (s *viewState) otherPlatformModelCard(st *downloadsUIState, entry core.CatalogEntry) {
	_, activeSourceLabel := modelCatalogSource(entry, st.modelSource)
	s.renderCatalogModelCard(catalogModelCardOpts{
		key: "downloads-other-model-" + entry.ID, entry: entry, selected: st.modelDrawerOpen && st.modelDrawerID == entry.ID,
		otherHost: true, sourceLabel: activeSourceLabel, homepages: modelCatalogHomepages(entry, st.modelSource),
		onDetails: func() { st.openModelDrawer(entry.ID); s.notify() },
	})
}

func (s *viewState) remoteOtherPlatformModelCard(entry core.CatalogEntry) {
	_, activeSourceLabel := modelCatalogSource(entry, s.nodes.remoteModelSource)
	s.renderCatalogModelCard(catalogModelCardOpts{
		key: "remote-other-model-" + entry.ID, entry: entry, selected: s.nodes.remoteModelDetails == entry.ID,
		otherHost: true, sourceLabel: activeSourceLabel, homepages: modelCatalogHomepages(entry, s.nodes.remoteModelSource),
		onDetails: func() { s.nodes.remoteModelDetails = entry.ID; s.notify() },
	})
}
