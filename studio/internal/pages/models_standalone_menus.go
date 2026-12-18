package pages

import (
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) appendInstalledModelMenuLinks(items []moreMenuItem, title string, links []modelHomepageLink) []moreMenuItem {
	for _, link := range links {
		u, src := link.URL, link.SourceLabel
		if u == "" {
			continue
		}
		lbl := trf("models.card.homepage_label", "name", title)
		if src != "" {
			lbl = trf("models.card.homepage_source_label", "source", src, "name", title)
		}
		items = append(items, moreMenuItem{
			Label:   lbl,
			Icon:    remixicon.Globe,
			OnClick: func() { s.openDownloadURL(title, u) },
		})
	}
	return items
}

func (s *viewState) installedModelMoreItems(m core.ModelAsset, titleText string, engines modelEngineChoices, homepages []modelHomepageLink, sub modelStandaloneSubrow, pending *pendingAssetDelete) []moreMenuItem {
	var items []moreMenuItem
	if sub.rowState == "preparing" || sub.rowState == "starting" || sub.rowState == "running" || sub.rowState == "stopping" {
		if sub.endpoint != "" {
			items = append(items, moreMenuItem{Label: tr("engine.action.copy_endpoint"), Icon: remixicon.Copy, OnClick: func() { s.copyServiceEndpoint(sub.svc) }})
		}
		if sub.webOK {
			items = append(items, moreMenuItem{Label: tr("common.action.open_web_ui"), Icon: remixicon.ExternalLink, OnClick: func() { s.openEngineWebUI(sub.webURL) }})
		}
	}
	if sub.logPath != "" {
		items = append(items, moreMenuItem{Label: tr("common.action.open_log"), Icon: remixicon.FileText, OnClick: func() { s.openEngineCardLog(sub.logPath) }})
	}
	firstModelSection := len(items) > 0
	addModelItem := func(it moreMenuItem) {
		if firstModelSection {
			it.DividerBefore = true
			firstModelSection = false
		}
		items = append(items, it)
	}
	if m.Path != "" {
		addModelItem(moreMenuItem{Label: tr("models.card.open_dir_action"), Icon: remixicon.FolderOpen, Disabled: s.busy, OnClick: func() { s.revealAsset("model", m.Name) }})
		addModelItem(moreMenuItem{Label: tr("models.card.copy_path"), Icon: remixicon.Copy, OnClick: func() { s.copyToClipboardKeys(m.Path, "common.copied", "common.copy_failed") }})
	}
	if m.Available && len(engines.ready)+len(engines.install) >= 2 {
		addModelItem(moreMenuItem{Label: tr("models.card.compare"), Icon: remixicon.Cpu, OnClick: func() {
			s.modelLibrary.compareKey, s.modelLibrary.compareOpen = s.modelEngineKey(m), true
		}})
	}
	if m.Available && len(engines.ready) > 0 {
		if eng, _ := s.cardEngine(m, engines); engines.speed(eng).ReportRef != "" {
			reportRef := engines.speed(eng).ReportRef
			addModelItem(moreMenuItem{Label: tr("common.action.view_report"), Icon: remixicon.FileText, OnClick: func() { s.openReport(reportRef) }})
		}
	}
	items = s.appendInstalledModelMenuLinks(items, titleText, homepages)
	if m.Deletable {
		items = append(items, moreMenuItem{
			Label: trf("models.action.delete_label", "name", m.Name), Icon: remixicon.Trash, Danger: true,
			Disabled: s.busy || pending.inspecting, DividerBefore: len(items) > 0,
			OnClick: func() {
				s.openDeleteConfirm(pending, assetDeleteTarget{kind: "model", name: m.Name, path: m.Path, format: m.Format, sizeBytes: m.SizeBytes})
			},
		})
	}
	return items
}

func (s *viewState) remoteInstalledModelMoreItems(node core.NodeSnapshot, m core.ModelAsset, name string, engines modelEngineChoices, homepages []modelHomepageLink, pending *pendingAssetDelete) []moreMenuItem {
	var items []moreMenuItem
	if m.Path != "" {
		items = append(items, moreMenuItem{Label: tr("models.card.copy_path"), Icon: remixicon.Copy, OnClick: func() { s.copyToClipboardKeys(m.Path, "common.copied", "common.copy_failed") }})
	}
	if m.Available && len(engines.ready)+len(engines.install) >= 2 {
		items = append(items, moreMenuItem{Label: tr("models.card.compare"), Icon: remixicon.Cpu, OnClick: func() {
			s.modelLibrary.compareKey, s.modelLibrary.compareOpen = s.modelEngineKey(m), true
		}})
	}
	items = s.appendInstalledModelMenuLinks(items, name, homepages)
	if m.Deletable {
		items = append(items, moreMenuItem{
			Label: tr("nodes.lib.delete_remote_asset"), Icon: remixicon.Trash, Danger: true,
			Disabled: !node.Online || s.busy, DividerBefore: len(items) > 0,
			OnClick: func() {
				s.openRemoteDeleteConfirm(pending, node.Record.NodeID, "model", name, m.Path, m.DeletePath, m.SizeBytes)
			},
		})
	}
	return items
}
