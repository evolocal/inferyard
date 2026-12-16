package pages

import (
	"cmp"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func modelSourceSegmented(c *ui.Context, label string, source *string, mirrorLabel string, onChange func(string)) {
	t, prev := tokens(c), *source
	hWrapCenter(c, t.Space.Rel.Tight, func() {
		secondaryCaption(c, tr(c, "downloads.models.source_label")).Shrink(0).SingleLine().Role(ui.RoleNone)
		segmentedControl(c, label, source, []components.NativeSelectOption[string]{
			{Value: core.DownloadSourceModelScope, Label: cmp.Or(mirrorLabel, "ModelScope")},
			{Value: core.DownloadSourceHuggingFace, Label: "Hugging Face"},
		})
	}).MaxWidthPercent(100).MinWidth(0)
	if onChange != nil && *source != prev {
		onChange(*source)
	}
}

type catalogModelDrawerOpts struct {
	drawerKey, scrollKey, hostPlatform string
	entry                              core.CatalogEntry
	source                             *string
	onSourceChange                     func(string)
	isRemote                           bool
	copyURL, copySHA, renderCTA        func(string)
}

func (s *viewState) renderCatalogModelDrawer(c *ui.Context, open *bool, opts catalogModelDrawerOpts) {
	entry, title := opts.entry, modelCatalogTitle(opts.entry)
	drawerTitle := tr(c, "downloads.model_drawer.title")
	isStrataPack := !opts.isRemote && entry.Format == "strata_pack"
	activeURL, activeSourceLabel := modelCatalogSource(entry, *opts.source)
	versionText := cmp.Or(core.PinnedSourceRevision(activeURL), entry.Revision, tr(c, "downloads.model_drawer.auto_resolve"))

	drawer(c.Key(opts.drawerKey), open, drawerOptions{Label: drawerTitle, Title: title, Width: c.Theme().Space(145)}, func(ui.Element) {
		t := tokens(c)
		drawerScrollScaffold(c, opts.scrollKey, func() {
			if entry.MirrorURL != "" || isStrataPack {
				mirrorLabel := pick(opts.isRemote, remoteDownloadSourceLabel(core.DownloadSourceModelScope), modelCatalogMirrorLabel(entry))
				modelSourceSegmented(c, tr(c, "downloads.model_drawer.source_label"), opts.source, mirrorLabel, opts.onSourceChange)
			} else if isHuggingFaceOnlyCatalogEntry(entry) {
				compactNotice(c, stateWarning, tr(c, "downloads.model_drawer.hf_only_notice"))
			}
			if !opts.isRemote && entry.Summary != "" {
				prettyText(c, entry.Summary).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
			}
			renderCatalogModelDrawerMeta(c, opts, versionText)
			s.renderCatalogModelDrawerSource(c, opts, activeURL, activeSourceLabel)
		}, nil)
		s.renderCatalogModelDrawerFooter(c, open, opts, activeURL)
	})
}

func renderCatalogModelDrawerMeta(c *ui.Context, opts catalogModelDrawerOpts, versionText string) {
	t, entry, local := tokens(c), opts.entry, !opts.isRemote
	addKV := func(show bool, key, value string, mono bool) {
		if show {
			keyValueRow(c, tr(c, key), value, mono)
		}
	}
	vStack(c, t.Space.Rel.Atomic, func() {
		addKV(local && entry.Publisher != "", "downloads.model_drawer.field.publisher", entry.Publisher, false)
		keyValueRow(c, tr(c, "downloads.model_drawer.field.format"), core.ModelFormatLabel(modelCatalogFormat(entry)), false)
		addKV(local && entry.Parameters != "", "downloads.model_drawer.field.parameters", entry.Parameters, true)
		addKV(local && entry.Quantization != "", "downloads.model_drawer.field.quantization", entry.Quantization, false)
		keyValueRow(c, tr(c, "downloads.model_drawer.field.engines"), modelCatalogEngineLabel(entry), false)
		keyValueRow(c, tr(c, "downloads.model_drawer.field.platform"), core.PlatformLabel(entry.Platform), false)
		addKV(entry.Bytes > 0, "downloads.model_drawer.field.file_size", catalogHumanSize(entry.Bytes), true)
		addKV(local && entry.MinRAMBytes > 0, "downloads.model_drawer.field.recommended_ram", formatDownloadBytes(entry.MinRAMBytes), true)
		addKV(local && entry.RecommendedContext > 0, "downloads.model_drawer.field.recommended_context", starterContextShort(entry.RecommendedContext), true)
		keyValueRow(c, tr(c, "downloads.model_drawer.field.version"), versionText, local)
	})
	if local && entry.Platform != "any" && entry.Platform != opts.hostPlatform {
		compactNotice(c, stateWarning, trf(c, "downloads.model_drawer.platform_mismatch", "platform", core.PlatformLabel(entry.Platform)))
	}
}

func (s *viewState) renderCatalogModelDrawerSource(c *ui.Context, opts catalogModelDrawerOpts, activeURL, activeSourceLabel string) {
	t, entry, title := tokens(c), opts.entry, modelCatalogTitle(opts.entry)
	if !opts.isRemote && entry.Format == "strata_pack" {
		cmd := fmt.Sprintf("inferyard model acquire-polystrata --installation %s --family %s --model %s --context %d --model-source %s",
			s.polystrataInstalledCLIPath(), entry.PolystrataFamily, entry.PolystrataModel, entry.RecommendedContext, *opts.source)
		heading(c, tr(c, "downloads.model_drawer.cli_acquire"), 3)
		applyMaterial(c, ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY), materialInset).Children(func() {
			ui.Text(c, cmd).Grow(1).MinWidth(0).Selectable().FontSize(t.Type.Caption)
			outlineIconButton(c, remixicon.Copy, tr(c, "downloads.action.copy_cmd")).OnClick(func() { s.copyDownloadText(c, tr(c, "downloads.copy_subject.install_cmd"), cmd) })
		})
		return
	}
	heading(c, tr(c, "downloads.engine_drawer.section.urls"), 3)
	usingMirror := entry.MirrorURL != "" && *opts.source == core.DownloadSourceModelScope
	hasSHA := !usingMirror && activeURL == entry.URL && entry.SHA256 != ""
	sourceLabelW := max(
		boldStableWidth(c, "Hugging Face", t.Type.Body),
		boldStableWidth(c, cmp.Or(modelCatalogMirrorLabel(entry), "ModelScope"), t.Type.Body),
		boldStableWidth(c, activeSourceLabel, t.Type.Body),
	)
	applyMaterial(c, ui.Column(c.Key(opts.drawerKey+"-source-inset-"+entry.ID)).FillWidth().Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedY).Transition(sizeHeightTransition(c)), materialInset).Children(func() {
		hWrap(c, t.Space.Rel.Atomic, func() {
			ui.Box(c).MinWidth(sourceLabelW).AlignItems(ui.Start).Children(func() {
				balancedText(c, activeSourceLabel).Bold()
			})
			if !opts.isRemote && entry.Bytes > 0 {
				badge(c, catalogHumanSize(entry.Bytes), stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
			}
		})
		ui.Text(c, activeURL).MinWidth(0).Selectable().FontSize(t.Type.Caption)
		collapseReveal(c, opts.drawerKey+"-sha-"+entry.ID, hasSHA, 0, func() {
			captionNum(c, trf(c, "downloads.engine_drawer.sha256_value", "sha256", entry.SHA256)).MinWidth(0).Selectable()
		})
		studioTooltipGroup(c, ui.Row(c).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
			outlineIconButton(c, remixicon.Copy, tr(c, "common.copy_url")).Label(trf(c, "downloads.model_drawer.copy_url_label", "id", entry.ID)).OnClick(func() { opts.copyURL(activeURL) })
			if opts.isRemote || entry.SHA256 != "" {
				outlineIconButton(c, remixicon.Copy, tr(c, "downloads.action.copy_sha256")).Label(trf(c, "downloads.model_drawer.copy_sha256_label", "id", entry.ID)).Disabled(!hasSHA).OnClick(func() { opts.copySHA(entry.SHA256) })
			}
			outlineIconButton(c, remixicon.ExternalLink, tr(c, "downloads.action.open_link")).Label(trf(c, "downloads.model_drawer.open_link_label", "id", entry.ID)).OnClick(func() { s.openDownloadURL(c, title, activeURL) })
		})
	})
}

func (s *viewState) renderCatalogModelDrawerFooter(c *ui.Context, open *bool, opts catalogModelDrawerOpts, activeURL string) {
	t, entry, title := tokens(c), opts.entry, modelCatalogTitle(opts.entry)
	vStack(c.Key(opts.drawerKey+"-footer"), t.Space.Rel.Tight, func() {
		cardDivider(c)
		hWrap(c, t.Space.Rel.Tight, func() {
			repoURL := modelCatalogRepoURL(activeURL)
			if !opts.isRemote && repoURL == "" {
				repoURL = strings.TrimSpace(entry.HomepageURL)
			}
			if repoURL != "" && repoURL != activeURL {
				outlineButton(c, tr(c, "downloads.model_drawer.open_repo")).OnClick(func() { s.openDownloadURL(c, title, repoURL) })
			}
			if opts.isRemote && button(c, tr(c, "common.close")).Clicked() {
				*open = false
			}
			ui.Box(c).Grow(1)
			if opts.renderCTA != nil {
				opts.renderCTA(activeURL)
			}
		})
	}).Shrink(0)
}

func (s *viewState) downloadsModelDrawer(c *ui.Context) {
	st := s.ensureDownloadsUI()
	if !st.modelDrawerOpen {
		drawerTitle := tr(c, "downloads.model_drawer.title")
		drawer(c.Key("downloads-model-detail-drawer"), &st.modelDrawerOpen, drawerOptions{Label: drawerTitle, Title: drawerTitle}, nil)
		return
	}
	entry, ok := core.CatalogEntryByID(st.modelDrawerID)
	if !ok || entry.Kind != core.CatalogModel {
		st.modelDrawerOpen = false
		drawerTitle := tr(c, "downloads.model_drawer.title")
		drawer(c.Key("downloads-model-detail-drawer"), &st.modelDrawerOpen, drawerOptions{Label: drawerTitle, Title: drawerTitle}, nil)
		return
	}
	s.renderCatalogModelDrawer(c, &st.modelDrawerOpen, catalogModelDrawerOpts{
		drawerKey: "downloads-model-detail-drawer", scrollKey: "downloads-model-drawer-scroll",
		entry: entry, source: &st.modelSource, onSourceChange: st.setDirectModelSource, hostPlatform: s.downloadsHostPlatform(),
		copyURL: func(u string) { s.copyDownloadText(c, tr(c, "downloads.engine_drawer.section.urls"), u) },
		copySHA: func(sha string) { s.copyDownloadText(c, "SHA-256", sha) },
		renderCTA: func(activeURL string) {
			downloading := s.isModelEntryDownloading(entry)
			ctaVariant := pick(downloading, components.ButtonSecondary, components.ButtonPrimary)
			ctaLabel := tr(c, pick(downloading, "downloads.action.downloading", "downloads.model_drawer.download_this"))
			dlBtn := morphingLabelButton(c, "model-drawer-download-cta", ctaVariant, sizeMD, ctaLabel).
				Label(trf(c, "downloads.model_drawer.download_this_label", "id", entry.ID)).Disabled(downloading || s.busy)
			if !downloading && dlBtn.Clicked() {
				st.modelDrawerOpen = false
				s.requestModelDownload(localCatalogEntryDownloadIntent(entry, st.modelSource, activeURL))
			}
		},
	})
}

func (s *viewState) polystrataInstalledCLIPath() string {
	quote := func(p string) string { return pick(strings.ContainsAny(p, " \t"), fmt.Sprintf("%q", p), p) }
	fallback := ""
	for _, eng := range s.registry.Engines {
		if p := strings.TrimSpace(eng.Path); eng.Family == "polystrata" && p != "" {
			if s.eligibility(eng.Name).State == core.EngineCheckEligible {
				return quote(p)
			}
			fallback = cmp.Or(fallback, p)
		}
	}
	return pick(fallback != "", quote(fallback), "./polystrata/installation.json")
}

func modelTaskMatchesEntry(task core.DownloadTask, entry core.CatalogEntry) bool {
	if entry.Format == "strata_pack" {
		want := "polystrata://" + strings.TrimSpace(entry.PolystrataFamily) + "/" + strings.TrimSpace(entry.PolystrataModel)
		if task.Kind == "polystrata_model" {
			return strings.EqualFold(strings.TrimSpace(task.SourceUrl), want)
		}
		return task.Kind == "polystrata" && task.State == "downloading" && task.RequestedSourceUrl != "" && strings.EqualFold(strings.TrimSpace(task.RequestedSourceUrl), want)
	}
	if task.Kind != "model" {
		return false
	}
	for _, src := range []string{task.SourceUrl, task.RequestedSourceUrl} {
		if src != "" && (src == entry.URL || (entry.MirrorURL != "" && src == entry.MirrorURL)) {
			return true
		}
	}
	return false
}

func modelAssetMatchesOutDir(assetPath, outDir string) bool {
	asset, dir := filepath.Clean(strings.TrimSpace(assetPath)), filepath.Clean(strings.TrimSpace(outDir))
	if asset == "" || dir == "" || asset == "." || dir == "." {
		return false
	}
	rel, err := filepath.Rel(dir, asset)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)))
}

func (s *viewState) isModelEntryDownloaded(entry core.CatalogEntry) bool {
	if entry.Format == "strata_pack" {
		fam, size := strings.ToLower(strings.TrimSpace(entry.PolystrataFamily)), strings.ToLower(strings.TrimSpace(entry.PolystrataModel))
		availableByPath := map[string]bool{}
		for _, m := range s.registry.Models {
			if !m.Available || m.Format != "strata_pack" {
				continue
			}
			if cleaned := cleanMatchPath(m.Path); cleaned != "" {
				availableByPath[cleaned] = true
			}
			if strataAssetMatches(strataAssetPrimaryText(m), fam, size) {
				return true
			}
		}
		for _, task := range s.downloads {
			if task.State == "done" && task.ModelConfigPath != nil && modelTaskMatchesEntry(task, entry) && availableByPath[cleanMatchPath(*task.ModelConfigPath)] {
				return true
			}
		}
		return false
	}
	for _, task := range s.downloads {
		if task.State != "done" || !modelTaskMatchesEntry(task, entry) {
			continue
		}
		for _, m := range s.registry.Models {
			if m.Available && modelAssetMatchesOutDir(m.Path, task.OutDir) {
				return true
			}
		}
	}
	return false
}

func (s *viewState) isModelEntryDownloading(entry core.CatalogEntry) bool {
	for _, task := range s.downloads {
		if task.State == "downloading" && modelTaskMatchesEntry(task, entry) && s.downloadTaskInCurrentWorkspace(task) {
			return true
		}
	}
	return false
}

func modelCatalogMirrorLabel(entry core.CatalogEntry) string {
	return cmp.Or(entry.MirrorLabel, "ModelScope")
}

func modelCatalogSource(entry core.CatalogEntry, source string) (activeURL, activeLabel string) {
	if entry.Format == "strata_pack" {
		return entry.HomepageURL, pick(source == "modelscope", "ModelScope", "Hugging Face")
	}
	if source == "modelscope" && entry.MirrorURL != "" {
		return entry.MirrorURL, modelCatalogMirrorLabel(entry)
	}
	return entry.URL, "Hugging Face"
}

func modelCatalogTitle(entry core.CatalogEntry) string {
	title := entry.Title
	for _, key := range []string{"downloads.model.title_suffix.gguf", "downloads.model.title_suffix.directory", "downloads.model.title_suffix.ninfer"} {
		title = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(title, l10n.TR(key)), l10n.T(l10n.LanguageZhHans, key)), l10n.T(l10n.LanguageEn, key))
	}
	return strings.TrimSuffix(strings.TrimSuffix(title, " (Directory Model)"), " (NInfer Container)")
}

func modelCatalogFormat(entry core.CatalogEntry) string {
	switch entry.Format {
	case "directory", "ninfer", "strata_pack":
		return entry.Format
	default:
		return "gguf"
	}
}

func modelCatalogEngineLabel(entry core.CatalogEntry) string {
	switch entry.Family {
	case "vllm":
		return pick(entry.Platform == "darwin/arm64", "vllm-metal", "vLLM")
	case "llama-cpp":
		lower := strings.ToLower(entry.URL)
		return pick(strings.Contains(lower, "ptq1_0") || strings.Contains(lower, "pq2_0"), l10n.TR("downloads.engine.label.llama_prismml"), "llama.cpp")
	default:
		return engineFamilyTitle(entry.Family, entry.Family)
	}
}

func modelCatalogRepoURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if strings.EqualFold(u.Host, "modelscope.cn") && len(parts) >= 3 && parts[0] == "models" {
		return u.Scheme + "://" + u.Host + "/models/" + parts[1] + "/" + parts[2]
	}
	if len(parts) >= 2 {
		return u.Scheme + "://" + u.Host + "/" + parts[0] + "/" + parts[1]
	}
	return ""
}
