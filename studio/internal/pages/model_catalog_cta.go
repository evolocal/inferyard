package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func catalogSourcePref(opts unifiedCatalogOpts) string {
	if opts.source != nil && strings.TrimSpace(*opts.source) != "" {
		return *opts.source
	}
	return "huggingface"
}

func catalogDownloadButton(key string, compact, downloading bool, bytes int64) ui.Element {
	lbl := tr(pick(downloading, "downloads.action.downloading", "downloads.action.download"))
	if !compact && !downloading && bytes > 0 {
		lbl = trf("models.catalog.spot.download_size", "size", catalogHumanSize(bytes))
	}
	size := pick(compact, design.SizeSM, design.SizeMD)
	variant := pick(downloading || compact, design.ButtonSecondary, design.ButtonPrimary)
	return morphingLabelButton(key, variant, size, lbl).Style(style.AlignSelf(style.Center))
}

func compactCatalogCTASlotWidth() float32 {
	c := ui.Current()
	t := design.TokensOf()
	m := design.TactileButtonMetricsFor(design.SizeSM)
	measureSM := func(label string) float32 {
		w := cachedMeasureTextWidth(label, m.LabelSize, 600, false)
		return float32(math.Ceil(float64(w))) + tactileButtonHorizontalChrome(design.ButtonSecondary, m) + 2
	}
	dlW := measureSM(tr("downloads.action.download"))
	ingW := measureSM(tr("downloads.action.downloading"))
	instW := dotBadgeMinWidth(c.Theme().Rem(.86), 2*t.Space.Rel.Tight+2, tr("downloads.badge.installed"))
	return max(dlW, max(ingW, instW))
}

func (s *viewState) renderRemoteCatalogVariantCTAWithKey(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, opts unifiedCatalogOpts, compact bool, ctaKey string) {
	t := design.TokensOf()
	entry := core.CatalogEntryFromVariant(fam, v, design.ContextLocale())
	req := remoteCatalogModelRequest(entry, catalogSourcePref(opts))
	downloading := remoteDownloadInFlight(opts.remoteNode, req.Title, req.SourceURL)
	rowAttrs := []style.Attr{style.NoShrink(true), style.MinHeight(pick(compact, t.Control.SM, t.Control.MD)), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)}
	if compact {
		rowAttrs = append(rowAttrs, style.MinWidth(compactCatalogCTASlotWidth()))
	}
	row := ui.Row().Style(rowAttrs...)
	row.Children(func() {
		if !downloading && s.renderInstalledCatalogVariant(fam, v, entry, compact) {
			return
		}
		key := cmp.Or(ctaKey, "cat-dl-remote-"+opts.nodeKey+"-"+entry.ID)
		btn := catalogDownloadButton(key, compact, downloading, entry.Bytes)
		btn.Label(trf("downloads.model_drawer.download_this_label", "id", entry.ID))
		btn.Disabled(downloading || !opts.remoteNode.Online || s.busy || req.SourceURL == "")
		if !downloading {
			btn.OnClick(func() {
				s.modelCatalog.drawerOpen = false
				s.requestModelDownload(remoteCatalogVariantDownloadIntent(opts.remoteNode, fam, v, entry, req))
				s.notify()
			})
		}
	})
}

func isPolystrataCatalogEntry(entry core.CatalogEntry) bool {
	return entry.Format == "strata_pack" || strings.TrimSpace(entry.PolystrataFamily) != ""
}

func (s *viewState) triggerLocalCatalogDownload(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, entry core.CatalogEntry, sourcePref, activeURL string) {
	s.modelCatalog.drawerOpen = false
	if !isPolystrataCatalogEntry(entry) && activeURL == "" {
		return
	}
	s.requestModelDownload(localCatalogVariantDownloadIntent(fam, v, entry, sourcePref, activeURL))
}

func starterOptionFromVariant(v inferyard.ModelCatalogVariant, locale string) starterOption {
	engine := core.CatalogVariantEngineFamily(v)
	var famPtr, sizePtr *string
	if v.PolystrataFamily != "" {
		f := v.PolystrataFamily
		famPtr = &f
	}
	if v.PolystrataModel != "" {
		sz := v.PolystrataModel
		sizePtr = &sz
	}
	return starterOption{
		Engine:             engine,
		Backend:            v.Fit.Backend,
		ModelID:            v.ID,
		ModelTitle:         v.Title.ForLocale(locale),
		Family:             famPtr,
		Size:               sizePtr,
		ModelFormat:        v.Format,
		RecommendedContext: v.RecommendedContext,
		RecommendedArgs:    append([]string(nil), v.RecommendedArgs...),
	}
}

func catalogPreferredURL(entry core.CatalogEntry, sourcePref string) string {
	if entry.ModelScopeOnly() {
		return entry.MirrorURL
	}
	if sourcePref == "modelscope" && entry.MirrorURL != "" {
		return entry.MirrorURL
	}
	return entry.URL
}

func (s *viewState) renderCatalogVariantCTA(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, opts unifiedCatalogOpts, compact bool) {
	s.renderCatalogVariantCTAWithKey(fam, v, opts, compact, "")
}

func (s *viewState) renderCatalogVariantCTAWithKey(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, opts unifiedCatalogOpts, compact bool, ctaKey string) {
	if opts.isRemote {
		s.renderRemoteCatalogVariantCTAWithKey(fam, v, opts, compact, ctaKey)
		return
	}
	t := design.TokensOf()
	entry := core.CatalogEntryFromVariant(fam, v, design.ContextLocale())
	sourcePref := catalogSourcePref(opts)
	downloading := s.isModelEntryDownloading(entry)
	rowAttrs := []style.Attr{style.NoShrink(true), style.MinHeight(pick(compact, t.Control.SM, t.Control.MD)), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)}
	if compact {
		rowAttrs = append(rowAttrs, style.MinWidth(compactCatalogCTASlotWidth()))
	}
	row := ui.Row().Style(rowAttrs...)
	row.Children(func() {
		if !downloading && s.renderInstalledCatalogVariant(fam, v, entry, compact) {
			return
		}
		activeURL := catalogPreferredURL(entry, sourcePref)
		key := cmp.Or(ctaKey, "cat-dl-local-"+entry.ID)
		btn := catalogDownloadButton(key, compact, downloading, entry.Bytes)
		btn.Label(trf("downloads.model_drawer.download_this_label", "id", entry.ID))
		btn.Disabled(downloading || s.busy || (activeURL == "" && !isPolystrataCatalogEntry(entry)))
		if !downloading {
			btn.OnClick(func() {
				s.triggerLocalCatalogDownload(fam, v, entry, sourcePref, activeURL)
				s.notify()
			})
		}
	})
}

func (s *viewState) renderInstalledCatalogVariant(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, entry core.CatalogEntry, compact bool) bool {
	if s.remoteView() || s.catalogEngineFilterActive() {
		plan := s.catalogLaunchFor(fam, v)
		if !plan.installed && (s.remoteView() || !s.isModelEntryDownloaded(entry)) {
			return false
		}
		if !compact && plan.canLaunch() {
			svc, running := s.findRunningServiceByModelEngine(plan.model.Name, plan.engine.Name)
			s.renderInstalledServiceActions(svc, running, func(configure bool) {
				s.modelCatalog.drawerOpen = false
				s.launchStarterPair(plan.opt, plan.model, plan.engine, configure)
				s.notify()
			})
			return true
		}
	} else if opt := starterOptionFromVariant(v, design.ContextLocale()); s.isStarterOptionInstalled(opt) {
		if !compact {
			s.renderStarterInstalledCTAs(opt)
			return true
		}
	} else if !s.isCatalogModelInstalled(entry) {
		return false
	}
	smBadge(tr("downloads.badge.installed"), design.StateSuccess, badgeSoft)
	return true
}

func (s *viewState) isCatalogModelInstalled(entry core.CatalogEntry) bool {
	for _, m := range s.registry.Models {
		if entry.URL != "" && (m.SourceURL == entry.URL || (entry.MirrorURL != "" && m.SourceURL == entry.MirrorURL)) {
			return true
		}
	}
	return false
}
