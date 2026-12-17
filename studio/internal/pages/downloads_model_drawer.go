package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func modelSourceSegmented(label string, source *string, mirrorLabel string, onChange func(string)) {
	t := tokens()
	if onChange != nil && source != nil {
		bindSignal(source, true, onChange)
	}
	hWrapCenter(t.Space.Rel.Tight, func() {
		secondaryCaption(tr("downloads.models.source_label")).Style(style.NoShrink(true), style.SingleLine(true)).Role(ui.RoleNone)
		segmentedControl(label, source, []design.NativeSelectOption[string]{
			{Value: core.DownloadSourceModelScope, Label: cmp.Or(mirrorLabel, "ModelScope")},
			{Value: core.DownloadSourceHuggingFace, Label: "Hugging Face"},
		})
	}).Style(style.MaxWidth(style.Percent(100)), style.MinWidth(0))
}

type catalogModelDrawerOpts struct {
	drawerKey, scrollKey, hostPlatform string
	entry                              core.CatalogEntry
	source                             *string
	onSourceChange                     func(string)
	isRemote                           bool
	copyURL, copySHA, renderCTA        func(string)
}

func (s *viewState) renderCatalogModelDrawer(open *bool, opts catalogModelDrawerOpts) {
	entry, title := opts.entry, modelCatalogTitle(opts.entry)
	drawerTitle := tr("downloads.model_drawer.title")
	isStrataPack := !opts.isRemote && entry.Format == "strata_pack"
	activeURL, activeSourceLabel := modelCatalogSource(entry, *opts.source)
	versionText := cmp.Or(core.PinnedSourceRevision(activeURL), entry.Revision, tr("downloads.model_drawer.auto_resolve"))

	drawer(open, drawerOptions{Label: drawerTitle, Title: title, Width: currentTheme().Space(145)}, func(ui.Element) {
		t := tokens()
		drawerScrollScaffold(opts.scrollKey, func() {
			if entry.MirrorURL != "" || isStrataPack {
				mirrorLabel := pick(opts.isRemote, remoteDownloadSourceLabel(core.DownloadSourceModelScope), modelCatalogMirrorLabel(entry))
				modelSourceSegmented(tr("downloads.model_drawer.source_label"), opts.source, mirrorLabel, opts.onSourceChange)
			} else if isHuggingFaceOnlyCatalogEntry(entry) {
				compactNotice(stateWarning, tr("downloads.model_drawer.hf_only_notice"))
			}
			if !opts.isRemote && entry.Summary != "" {
				prettyText(entry.Summary).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			}
			renderCatalogModelDrawerMeta(opts, versionText)
			s.renderCatalogModelDrawerSource(opts, activeURL, activeSourceLabel)
		}, nil)
		s.renderCatalogModelDrawerFooter(open, opts, activeURL)
	})
}

func renderCatalogModelDrawerMeta(opts catalogModelDrawerOpts, versionText string) {
	t, entry, local := tokens(), opts.entry, !opts.isRemote
	addKV := func(show bool, key, value string, mono bool) {
		if show {
			keyValueRow(tr(key), value, mono)
		}
	}
	vStack(t.Space.Rel.Atomic, func() {
		addKV(local && entry.Publisher != "", "downloads.model_drawer.field.publisher", entry.Publisher, false)
		keyValueRow(tr("downloads.model_drawer.field.format"), core.ModelFormatLabel(modelCatalogFormat(entry)), false)
		addKV(local && entry.Parameters != "", "downloads.model_drawer.field.parameters", entry.Parameters, true)
		addKV(local && entry.Quantization != "", "downloads.model_drawer.field.quantization", entry.Quantization, false)
		keyValueRow(tr("downloads.model_drawer.field.engines"), modelCatalogEngineLabel(entry), false)
		keyValueRow(tr("downloads.model_drawer.field.platform"), core.PlatformLabel(entry.Platform), false)
		addKV(entry.Bytes > 0, "downloads.model_drawer.field.file_size", catalogHumanSize(entry.Bytes), true)
		addKV(local && entry.MinRAMBytes > 0, "downloads.model_drawer.field.recommended_ram", formatDownloadBytes(entry.MinRAMBytes), true)
		addKV(local && entry.RecommendedContext > 0, "downloads.model_drawer.field.recommended_context", starterContextShort(entry.RecommendedContext), true)
		keyValueRow(tr("downloads.model_drawer.field.version"), versionText, local)
	})
	if local && entry.Platform != "any" && entry.Platform != opts.hostPlatform {
		compactNotice(stateWarning, trf("downloads.model_drawer.platform_mismatch", "platform", core.PlatformLabel(entry.Platform)))
	}
}

func (s *viewState) renderCatalogModelDrawerSource(opts catalogModelDrawerOpts, activeURL, activeSourceLabel string) {
	t, entry, title := tokens(), opts.entry, modelCatalogTitle(opts.entry)
	if !opts.isRemote && entry.Format == "strata_pack" {
		cmd := fmt.Sprintf("inferyard model acquire-polystrata --installation %s --family %s --model %s --context %d --model-source %s",
			s.polystrataInstalledCLIPath(), entry.PolystrataFamily, entry.PolystrataModel, entry.RecommendedContext, *opts.source)
		heading(tr("downloads.model_drawer.cli_acquire"), 3)
		applyMaterial(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY)), materialInset).Children(func() {
			ui.Text(cmd).Style(style.Grow(1), style.MinWidth(0), style.FontSize(t.Type.Caption)).Selectable()
			outlineIconButton(remixicon.Copy, tr("downloads.action.copy_cmd")).OnClick(func() {
				s.copyDownloadText(tr("downloads.copy_subject.install_cmd"), cmd)
				s.notify()
			})
		})
		return
	}
	heading(tr("downloads.engine_drawer.section.urls"), 3)
	usingMirror := entry.MirrorURL != "" && *opts.source == core.DownloadSourceModelScope
	hasSHA := !usingMirror && activeURL == entry.URL && entry.SHA256 != ""
	sourceLabelW := max(
		boldStableWidth("Hugging Face", t.Type.Body),
		boldStableWidth(cmp.Or(modelCatalogMirrorLabel(entry), "ModelScope"), t.Type.Body),
		boldStableWidth(activeSourceLabel, t.Type.Body),
	)
	applyMaterial(ui.Column().Key(opts.drawerKey+"-source-inset-"+entry.ID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY), sizeHeightTransition()), materialInset).Children(func() {
		hWrap(t.Space.Rel.Atomic, func() {
			ui.Box().Style(style.MinWidth(sourceLabelW), style.Align(style.Start)).Children(func() {
				balancedText(activeSourceLabel).Style(style.FontWeight(style.Bold))
			})
			if !opts.isRemote && entry.Bytes > 0 {
				badge(catalogHumanSize(entry.Bytes), stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
			}
		})
		ui.Text(activeURL).Style(style.MinWidth(0), style.FontSize(t.Type.Caption)).Selectable()
		collapseReveal(opts.drawerKey+"-sha-"+entry.ID, hasSHA, 0, func() {
			captionNum(trf("downloads.engine_drawer.sha256_value", "sha256", entry.SHA256)).Style(style.MinWidth(0)).Selectable()
		})
		studioTooltipGroup(ui.Row().Style(style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
			outlineIconButton(remixicon.Copy, tr("common.copy_url")).Label(trf("downloads.model_drawer.copy_url_label", "id", entry.ID)).OnClick(func() {
				opts.copyURL(activeURL)
				s.notify()
			})
			if opts.isRemote || entry.SHA256 != "" {
				outlineIconButton(remixicon.Copy, tr("downloads.action.copy_sha256")).Label(trf("downloads.model_drawer.copy_sha256_label", "id", entry.ID)).Disabled(!hasSHA).OnClick(func() {
					opts.copySHA(entry.SHA256)
					s.notify()
				})
			}
			outlineIconButton(remixicon.ExternalLink, tr("downloads.action.open_link")).Label(trf("downloads.model_drawer.open_link_label", "id", entry.ID)).OnClick(func() {
				s.openDownloadURL(title, activeURL)
				s.notify()
			})
		})
	})
}

func (s *viewState) renderCatalogModelDrawerFooter(open *bool, opts catalogModelDrawerOpts, activeURL string) {
	t, entry, title := tokens(), opts.entry, modelCatalogTitle(opts.entry)
	vStack(t.Space.Rel.Tight, func() {
		cardDivider()
		hWrap(t.Space.Rel.Tight, func() {
			repoURL := modelCatalogRepoURL(activeURL)
			if !opts.isRemote && repoURL == "" {
				repoURL = strings.TrimSpace(entry.HomepageURL)
			}
			if repoURL != "" && repoURL != activeURL {
				outlineButton(tr("downloads.model_drawer.open_repo")).OnClick(func() {
					s.openDownloadURL(title, repoURL)
					s.notify()
				})
			}
			if opts.isRemote {
				button(tr("common.close")).OnClick(func() {
					*open = false
					s.notify()
				})
			}
			ui.Box().Style(style.Grow(1))
			if opts.renderCTA != nil {
				opts.renderCTA(activeURL)
			}
		})
	}).Key(opts.drawerKey + "-footer").Style(style.NoShrink(true))
}

func (s *viewState) downloadsModelDrawer() {
	st := s.ensureDownloadsUI()
	if !st.modelDrawerOpen {
		drawerTitle := tr("downloads.model_drawer.title")
		drawer(&st.modelDrawerOpen, drawerOptions{Label: drawerTitle, Title: drawerTitle}, nil)
		return
	}
	entry, ok := core.CatalogEntryByID(st.modelDrawerID)
	if !ok || entry.Kind != core.CatalogModel {
		st.modelDrawerOpen = false
		drawerTitle := tr("downloads.model_drawer.title")
		drawer(&st.modelDrawerOpen, drawerOptions{Label: drawerTitle, Title: drawerTitle}, nil)
		return
	}
	s.renderCatalogModelDrawer(&st.modelDrawerOpen, catalogModelDrawerOpts{
		drawerKey: "downloads-model-detail-drawer", scrollKey: "downloads-model-drawer-scroll",
		entry: entry, source: &st.modelSource, onSourceChange: st.setDirectModelSource, hostPlatform: s.downloadsHostPlatform(),
		copyURL: func(u string) { s.copyDownloadText(tr("downloads.engine_drawer.section.urls"), u) },
		copySHA: func(sha string) { s.copyDownloadText("SHA-256", sha) },
		renderCTA: func(activeURL string) {
			downloading := s.isModelEntryDownloading(entry)
			ctaVariant := pick(downloading, design.ButtonSecondary, design.ButtonPrimary)
			ctaLabel := tr(pick(downloading, "downloads.action.downloading", "downloads.model_drawer.download_this"))
			dlBtn := morphingLabelButton("model-drawer-download-cta", ctaVariant, sizeMD, ctaLabel).
				Label(trf("downloads.model_drawer.download_this_label", "id", entry.ID)).Disabled(downloading || s.busy)
			if !downloading {
				dlBtn.OnClick(func() {
					st.modelDrawerOpen = false
					s.requestModelDownload(localCatalogEntryDownloadIntent(entry, st.modelSource, activeURL))
					s.notify()
				})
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
