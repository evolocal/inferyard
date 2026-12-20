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
	t := design.TokensOf()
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
	s.renderCatalogModelDrawerSig(bindSignal(open, true), opts)
}

func (s *viewState) renderCatalogModelDrawerSig(open *ui.Signal[bool], opts catalogModelDrawerOpts) {
	entry, title := opts.entry, modelCatalogTitle(opts.entry)
	drawerTitle := tr("downloads.model_drawer.title")
	isStrataPack := !opts.isRemote && entry.Format == "strata_pack"
	activeURL, activeSourceLabel := modelCatalogSource(entry, *opts.source)
	versionText := cmp.Or(core.PinnedSourceRevision(activeURL), entry.Revision, tr("downloads.model_drawer.auto_resolve"))
	repoURL := modelCatalogRepoURL(activeURL)
	if !opts.isRemote && repoURL == "" {
		repoURL = strings.TrimSpace(entry.HomepageURL)
	}
	subtitle := ""
	if !opts.isRemote && entry.Publisher != "" {
		subtitle = entry.Publisher
	}

	drawerSig(open, drawerOptions{
		Key:        opts.drawerKey,
		Label:      drawerTitle,
		Title:      title,
		Subtitle:   subtitle,
		ID:         entry.ID,
		CopyableID: true,
		ScrollKey:  opts.scrollKey,
		Width:      currentTheme().Space(145),
		HeaderToolsKey: struct {
			repoURL, activeURL string
			isStrataPack       bool
		}{repoURL: repoURL, activeURL: activeURL, isStrataPack: isStrataPack},
		HeaderTools: func() {
			if repoURL != "" && repoURL != activeURL {
				cardGhostIconButton(remixicon.Globe, tr("downloads.model_drawer.open_repo")).OnClick(func() {
					s.openDownloadURL(title, repoURL)
					s.notify()
				})
			}
			if !isStrataPack && activeURL != "" {
				cardGhostIconButton(remixicon.Copy, tr("common.copy_url")).OnClick(func() {
					opts.copyURL(activeURL)
					s.notify()
				})
			}
		},
		Footer: func() {
			if opts.isRemote {
				button(tr("common.close")).OnClick(func() {
					if open != nil {
						open.Set(false)
					}
				})
			}
			ui.Box().Style(style.Grow(1))
			if opts.renderCTA != nil {
				opts.renderCTA(activeURL)
			}
		},
	}, func(ui.Element) {
		t := design.TokensOf()
		if entry.MirrorURL != "" || isStrataPack {
			mirrorLabel := pick(opts.isRemote, remoteDownloadSourceLabel(core.DownloadSourceModelScope), modelCatalogMirrorLabel(entry))
			modelSourceSegmented(tr("downloads.model_drawer.source_label"), opts.source, mirrorLabel, opts.onSourceChange)
		} else if isHuggingFaceOnlyCatalogEntry(entry) {
			compactNotice(design.StateWarning, tr("downloads.model_drawer.hf_only_notice"))
		}
		if !opts.isRemote && entry.Summary != "" {
			prettyText(entry.Summary).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		}
		renderCatalogModelDrawerMeta(opts, versionText)
		s.renderCatalogModelDrawerSource(opts, activeURL, activeSourceLabel)
	})
}

func renderCatalogModelDrawerMeta(opts catalogModelDrawerOpts, versionText string) {
	t, entry, local := design.TokensOf(), opts.entry, !opts.isRemote
	var items []factGridItem
	add := func(show bool, key, value string, mono bool) {
		if show {
			items = append(items, factGridItem{Label: tr(key), Value: value, Monospace: mono})
		}
	}
	add(true, "downloads.model_drawer.field.format", core.ModelFormatLabel(modelCatalogFormat(entry)), false)
	add(local && entry.Parameters != "", "downloads.model_drawer.field.parameters", entry.Parameters, true)
	add(local && entry.Quantization != "", "downloads.model_drawer.field.quantization", entry.Quantization, false)
	add(true, "downloads.model_drawer.field.engines", modelCatalogEngineLabel(entry), false)
	items = append(items, factGridItem{
		Label:   tr("downloads.model_drawer.field.platform"),
		Value:   core.PlatformLabel(entry.Platform),
		Leading: func() { renderBrandOSIcon(entry.Platform, 14, t.Color.FgPrimary) },
	})
	add(entry.Bytes > 0, "downloads.model_drawer.field.file_size", catalogHumanSize(entry.Bytes), true)
	add(local && entry.MinRAMBytes > 0, "downloads.model_drawer.field.recommended_ram", formatDownloadBytes(entry.MinRAMBytes), true)
	add(local && entry.RecommendedContext > 0, "downloads.model_drawer.field.recommended_context", starterContextShort(entry.RecommendedContext), true)
	items = append(items, factGridItem{
		Label:      tr("downloads.model_drawer.field.version"),
		Value:      versionText,
		Monospace:  local,
		SingleLine: true,
		Copyable:   local && versionText != "" && versionText != tr("downloads.model_drawer.auto_resolve"),
	})
	factGridWell(items, factGridOptions{MaxCols: 3, MinColWidth: 152})
	if local && entry.Platform != "any" && entry.Platform != opts.hostPlatform {
		compactNotice(design.StateWarning, trf("downloads.model_drawer.platform_mismatch", "platform", core.PlatformLabel(entry.Platform)))
	}
}

func (s *viewState) renderCatalogModelDrawerSource(opts catalogModelDrawerOpts, activeURL, activeSourceLabel string) {
	t, entry, title := design.TokensOf(), opts.entry, modelCatalogTitle(opts.entry)
	if !opts.isRemote && entry.Format == "strata_pack" {
		cmd := fmt.Sprintf("inferyard model acquire-polystrata --installation %s --family %s --model %s --context %d --model-source %s",
			s.polystrataInstalledCLIPath(), entry.PolystrataFamily, entry.PolystrataModel, entry.RecommendedContext, *opts.source)
		heading(tr("downloads.model_drawer.cli_acquire"), 3)
		cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(func() {
			ui.Text(cmd).Style(style.Grow(1), style.MinWidth(0), style.FontSize(t.Type.Caption)).Selectable()
			cardGhostIconButton(remixicon.Copy, tr("downloads.action.copy_cmd")).OnClick(func() {
				s.copyDownloadText(tr("downloads.copy_subject.install_cmd"), cmd)
				s.notify()
			})
		})
		return
	}
	heading(tr("downloads.engine_drawer.section.urls"), 3)
	usingMirror := entry.MirrorURL != "" && *opts.source == core.DownloadSourceModelScope
	hasSHA := !usingMirror && activeURL == entry.URL && entry.SHA256 != ""
	cardInsetWell(ui.Column().Key(opts.drawerKey+"-source-inset-"+entry.ID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), sizeHeightTransition())).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			hWrapCenter(t.Space.Rel.Atomic, func() {
				balancedText(activeSourceLabel).Style(style.FontWeight(style.Bold))
				if !opts.isRemote && entry.Bytes > 0 {
					captionNum(catalogHumanSize(entry.Bytes)).Style(style.SingleLine(true))
				}
			}).Style(style.Grow(1), style.MinWidth(0))
			design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
				cardGhostIconButton(remixicon.Copy, tr("common.copy_url")).
					Label(trf("downloads.model_drawer.copy_url_label", "id", entry.ID)).
					OnClick(func() {
						opts.copyURL(activeURL)
						s.notify()
					})
				if opts.isRemote || entry.SHA256 != "" {
					moreMenuButton(moreMenuOptions{
						ID:      opts.drawerKey + "-source-more-" + entry.ID,
						Tooltip: tr("common.more") + " · " + entry.ID,
						Items: []moreMenuItem{
							{
								Label:    tr("downloads.action.copy_sha256"),
								Icon:     remixicon.Copy,
								Disabled: !hasSHA,
								OnClick: func() {
									opts.copySHA(entry.SHA256)
								},
							},
							{
								Label: tr("downloads.action.open_link"),
								Icon:  remixicon.ExternalLink,
								OnClick: func() {
									s.openDownloadURL(title, activeURL)
								},
							},
						},
					})
				} else {
					cardGhostIconButton(remixicon.ExternalLink, tr("downloads.action.open_link")).
						Label(trf("downloads.model_drawer.open_link_label", "id", entry.ID)).
						OnClick(func() {
							s.openDownloadURL(title, activeURL)
							s.notify()
						})
				}
			})
		})
		ui.Text(activeURL).Style(style.MinWidth(0), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary)).Selectable()
		collapseReveal(opts.drawerKey+"-sha-"+entry.ID, hasSHA, 0, func() {
			factGrid([]factGridItem{{
				Label:      "SHA-256",
				Value:      entry.SHA256,
				Monospace:  true,
				SingleLine: true,
				Copyable:   true,
			}}, factGridOptions{MaxCols: 1})
		})
	})
}

func (s *viewState) downloadsModelDrawer() {
	st := s.ensureDownloadsUI()
	if !st.modelDrawerOpen {
		drawerTitle := tr("downloads.model_drawer.title")
		drawer(&st.modelDrawerOpen, drawerOptions{Key: "downloads-model-detail-drawer", Label: drawerTitle, Title: drawerTitle}, nil)
		return
	}
	entry, ok := core.CatalogEntryByID(st.modelDrawerID)
	if !ok || entry.Kind != core.CatalogModel {
		st.modelDrawerOpen = false
		drawerTitle := tr("downloads.model_drawer.title")
		drawer(&st.modelDrawerOpen, drawerOptions{Key: "downloads-model-detail-drawer", Label: drawerTitle, Title: drawerTitle}, nil)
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
			dlBtn := morphingLabelButton("model-drawer-download-cta", ctaVariant, design.SizeMD, ctaLabel).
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
