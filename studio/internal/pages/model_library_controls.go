package pages

import (
	"inferyard/studio/internal/design"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type modelLibraryUIState struct {
	enginePicks                        map[modelEngineKey]string
	compareKey                         modelEngineKey
	compareOpen                        bool
	recommendedPage                    int
	installedQuery, installedLastQuery string
	installedEngineFilter              string
	installedEngineName                string
	installedPage                      int
	catalogQuery, catalogLastQuery     string
	catalogPage                        int
}

func (st *modelLibraryUIState) normalizeInstalledEngineFilter() string {
	if st == nil {
		return "all"
	}
	if strings.TrimSpace(st.installedEngineFilter) == "" {
		st.installedEngineFilter = "all"
	}
	if st.installedEngineFilter == "all" {
		st.installedEngineName = ""
	}
	return st.installedEngineFilter
}

func syncQueryPage(query string, last *string, page *int) {
	if query != *last {
		*last, *page = query, 0
	}
}

func (st *modelLibraryUIState) syncInstalledQuery() {
	syncQueryPage(st.installedQuery, &st.installedLastQuery, &st.installedPage)
}
func (st *modelLibraryUIState) syncCatalogQuery() {
	syncQueryPage(st.catalogQuery, &st.catalogLastQuery, &st.catalogPage)
}

func modelCardPageSize(cols int) int { return pick(cols >= 3, 6, 4) }

func paginateModelSlice[T any](items []T, page *int, pageSize int) ([]T, int, int) {
	if pageSize <= 0 {
		pageSize = 4
	}
	return paginateSlice(items, page, pageSize)
}

func installedModelMatchesEngine(m core.ModelAsset, family, defaultBackend string, engines []core.EngineAsset) bool {
	if family == "" || family == "all" {
		return true
	}
	if !m.Available {
		return false
	}
	if len(engines) > 0 {
		return slices.ContainsFunc(engines, func(eng core.EngineAsset) bool {
			return core.CompatibleStandaloneEngine(m, eng)
		})
	}
	eng := core.EngineAsset{Family: family, Backend: defaultBackend}
	if family == "llama-cpp" {
		return m.Format == "gguf"
	}
	return core.CompatibleStandaloneEngine(m, eng)
}

func (s *viewState) installedEngineFilterFamilies(models []core.ModelAsset, active string) []string {
	out := make([]string, 0, len(catalogEngineFilterOrder))
	for _, family := range catalogEngineFilterOrder {
		if family == active {
			out = append(out, family)
			continue
		}
		engines := s.installedFilterEngines(family, "")
		defaultBackend := s.uninstalledFilterBackend(family, "")
		if slices.ContainsFunc(models, func(m core.ModelAsset) bool {
			return installedModelMatchesEngine(m, family, defaultBackend, engines)
		}) {
			out = append(out, family)
		}
	}
	return out
}

func (s *viewState) renderInstalledEngineSelect(models []core.ModelAsset) {
	t := tokens()
	active := s.modelLibrary.normalizeInstalledEngineFilter()
	opts := []richSelectOption[string]{{Value: "all", Label: tr("models.catalog.engine.all"), Leading: func() {
		design.Icon(remixicon.Cpu).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.FgSecondary))
	}}}
	for _, family := range s.installedEngineFilterFamilies(models, active) {
		opts = append(opts, richSelectOption[string]{Value: family, Label: engineFamilyTitle(family, family), Leading: func() {
			renderBrandEngineIcon(family, 14, t.Color.FgPrimary)
		}})
	}
	ui.Box().Key("installed-engine-select-wrap").Style(style.Width(catalogEngineSelectWidth()), style.MaxWidth(style.Percent(100)), style.NoShrink(true)).Children(func() {
		bindSignal(&s.modelLibrary.installedEngineFilter, true, func(string) {
			s.modelLibrary.installedEngineName, s.modelLibrary.installedPage = "", 0
		})
		renderStudioSelect(studioSelectSpec[string]{
			Key: "installed-engine-select", Name: tr("models.catalog.engine.label"),
			Selected: &s.modelLibrary.installedEngineFilter, Options: opts, MinPopupW: 160, Rich: true,
		})
	})
}

func (s *viewState) filterInstalledModelsWithEngine(models []core.ModelAsset, query, family, engineName string) []core.ModelAsset {
	if strings.TrimSpace(family) == "" {
		family = "all"
	}
	var engines []core.EngineAsset
	var defaultBackend string
	if family != "all" {
		engines = s.installedFilterEngines(family, engineName)
		defaultBackend = s.uninstalledFilterBackend(family, "")
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if family == "all" && q == "" {
		return models
	}
	out := make([]core.ModelAsset, 0, len(models))
	for _, m := range models {
		if family != "all" && !installedModelMatchesEngine(m, family, defaultBackend, engines) {
			continue
		}
		if q != "" {
			parts := []string{
				m.Name, modelLabel(m), m.Format, core.ModelFormatLabel(m.Format),
				m.Architecture, formatModelBrandArch(m.Architecture), inferModelQuantBadge(m.Name), m.Path,
			}
			if entry, ok := s.matchCatalogEntryForModel(m); ok {
				parts = append(parts, entry.Publisher, entry.Parameters, entry.Quantization, entry.Summary, modelCatalogEngineLabel(entry))
			}
			if !strings.Contains(strings.ToLower(strings.Join(parts, " ")), q) {
				continue
			}
		}
		out = append(out, m)
	}
	return out
}

func (s *viewState) filterInstalledModels(models []core.ModelAsset, query string) []core.ModelAsset {
	return s.filterInstalledModelsWithEngine(models, query, s.modelLibrary.normalizeInstalledEngineFilter(), s.modelLibrary.installedEngineName)
}

func filterCatalogModels(entries []core.CatalogEntry, query string) []core.CatalogEntry {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return entries
	}
	out := make([]core.CatalogEntry, 0, len(entries))
	for _, e := range entries {
		parts := []string{
			e.ID, e.Title, modelCatalogTitle(e), e.Publisher, e.Architecture, e.Parameters,
			e.Quantization, e.Family, modelCatalogEngineLabel(e), core.ModelFormatLabel(modelCatalogFormat(e)), e.Summary, e.URL,
		}
		if strings.Contains(strings.ToLower(strings.Join(parts, " ")), q) {
			out = append(out, e)
		}
	}
	return out
}

type paginatedGridHeightState struct {
	fullPageH       float32
	lastScopeKey    string
	lastCols        int
	lastMeasuredW   float32
	lastPageWasFull bool
}

type paginatedModelGridOpts struct {
	key            string
	scopeKey       string
	cols           int
	pageItemsCount int
	pageSize       int
	totalPages     int
	header         func()
}

func resetPaginatedGridHeightIfNeeded(st *paginatedGridHeightState, opts paginatedModelGridOpts, measuredW float32) {
	widthChanged := st.lastMeasuredW > 0 && measuredW > 0 && math.Abs(float64(measuredW-st.lastMeasuredW)) > 16
	if st.lastScopeKey != opts.scopeKey || st.lastCols != opts.cols || widthChanged {
		st.fullPageH = 0
		st.lastPageWasFull = false
	}
	if measuredW > 0 {
		st.lastMeasuredW = measuredW
	}
	st.lastScopeKey = opts.scopeKey
	st.lastCols = opts.cols
}

// renderPaginatedModelGrid keeps the paginated content slot at the tallest
// full-page height (including an optional page-0 header like the filtered
// spotlight card) while multi-page pagination is active so flipping pages keeps
// the pagination bar anchored under the pointer without stretching cards.
func renderPaginatedModelGrid(opts paginatedModelGridOpts, buildCards func()) {
	t := tokens()
	slot := ui.Column().Key(opts.key+"-slot").Style(style.Width(style.Fill), style.MinWidth(0))
	st := pageWindowState("paginated-grid-h-"+opts.key, func() paginatedGridHeightState { return paginatedGridHeightState{} })
	resetPaginatedGridHeightIfNeeded(st, opts, slot.LayoutBounds().W)
	gridW := containerWidth(slot, 0)
	perCardW := max(float32(220), (gridW-t.Space.Rel.Group*float32(max(0, opts.cols-1)))/float32(max(1, opts.cols)))
	slot.Children(func() {
		body := ui.Column().Key(opts.key+"-body").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0))
		if opts.totalPages > 1 {
			if st.lastPageWasFull {
				if h := body.LayoutBounds().H; h > st.fullPageH {
					st.fullPageH = h
				}
			}
			if st.fullPageH > 0 {
				slot.Style(style.MinHeight(st.fullPageH))
			}
			st.lastPageWasFull = opts.pageItemsCount == opts.pageSize
		} else {
			st.fullPageH = 0
			st.lastPageWasFull = false
		}
		body.Children(func() {
			if opts.header != nil {
				opts.header()
			}
			ui.Box().Key(opts.key).Style(style.Width(style.Fill), style.Columns(style.Repeat(opts.cols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
				withContainerWidthHint(perCardW, buildCards)
			})
		})
	})
}

func modelCardSearchControl(key string, query *string, placeholder string) ui.Element {
	t := tokens()
	phW := cachedMeasureTextWidth(placeholder, t.Type.Body, 0, false)
	targetW := max(float32(236), min(float32(340), phW+72))
	host := ui.Box().Key(key).Style(style.Width(targetW), style.MaxWidth(style.Percent(100)), style.NoShrink(true))
	availW := estimatedContentWidth()
	fallbackW := targetW
	if availW > 0 && availW < fallbackW {
		fallbackW = availW
	}
	hostW := containerWidth(host, fallbackW)
	if availW > 0 && availW < hostW {
		hostW = availW
	}
	activePlaceholder := placeholder
	if hostW > 0 && phW+70 > hostW {
		activePlaceholder = tr("common.select.search_placeholder")
	}
	host.Children(func() {
		querySig := bindSignal(query, false)
		box := studioTextBox(query, design.TextBoxOptions{
			Placeholder: activePlaceholder,
			LeadingIcon: remixicon.Search(),
			OnSubmit:    notifyActiveView,
		}).Style(style.Width(style.Fill), style.Padding(t.Space.Inset.ControlY, t.Space.Scale.S8, t.Space.Inset.ControlY, t.Space.Scale.S9)).Label(placeholder)

		box.OnShortcut(0, ui.KeyEscape, func() {
			if querySig.Peek() != "" {
				*query = ""
				querySig.Set("")
				notifyActiveView()
			}
		})
		ui.Show(func() bool { return strings.TrimSpace(querySig.Get()) != "" }, func() {
			ui.Row().Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Right(7), style.Align(style.Center), style.Justify(style.Center)).PassThrough(true).Children(func() {
				clearBtn := ui.Box().Key(key+"-clear").Style(style.Width(20), style.Height(20), style.Radius(t.Radius.Full), style.Align(style.Center), style.Justify(style.Center)).Group().Role(ui.RoleButton).Focusable().
					Label(tr("models.search.clear") + " · " + placeholder)
				applyHoverPressBg(clearBtn, t.Color.Sunken, t.Color.SurfaceHover, t.Color.SurfacePressed, false).Children(func() {
					design.Icon(remixicon.X).Style(
						style.Width(12), style.Height(12), style.TextColor(t.Color.FgSecondary),
						style.GroupHover(style.TextColor(t.Color.FgPrimary)),
						style.GroupPressed(style.TextColor(t.Color.FgPrimary)),
					)
				})
				studioTooltipVisual(clearBtn, tr("models.search.clear"))
				clearBtn.OnClick(func() {
					*query = ""
					querySig.Set("")
					notifyActiveView()
				})
			})
		})
	})
	return host
}

func modelCardSearchNoMatch(onClear func()) {
	emptyGuideCard(emptyGuideOptions{
		Icon: remixicon.FileSearch, Title: tr("models.search.no_match_title"),
		Description: tr("models.search.no_match_desc"), Surface: emptySunken,
		Action: func() {
			if onClear != nil {
				ghostButton(tr("models.search.clear")).OnClick(onClear)
			}
		},
	})
}

func paginationPageWindow(cur, total int) []int {
	if total <= 7 {
		pages := make([]int, total)
		for i := range total {
			pages[i] = i
		}
		return pages
	}
	start, end := max(1, cur-1), min(total-2, cur+1)
	if cur <= 2 {
		start, end = 1, 3
	} else if cur >= total-3 {
		start, end = total-4, total-2
	}
	pages := make([]int, 0, 7)
	pages = append(pages, 0)
	if start > 1 {
		pages = append(pages, -1)
	}
	for i := start; i <= end; i++ {
		pages = append(pages, i)
	}
	if end < total-2 {
		pages = append(pages, -1)
	}
	pages = append(pages, total-1)
	return pages
}

func modelPaginationScopeKey(key string) string {
	switch {
	case strings.Contains(key, "catalog"):
		return "library.section.catalog_models"
	case strings.Contains(key, "recommended"):
		return "models.recommended.more_heading"
	default:
		return "models.section.installed_models"
	}
}

func modelCardPaginationBar(key string, page *int, totalPages, totalCount int) {
	collapseReveal(key+"-wrap", totalPages > 1, 0, func() {
		t := tokens()
		cur := min(max(0, *page), totalPages-1)
		*page = cur
		ui.Row().Key(key).Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, 0, 0, 0)).Children(func() {
			captionNum(trf("models.pagination.status", "page", cur+1, "totalPages", totalPages, "count", totalCount))
			ui.Box().Style(style.Grow(1))
			sectionScope := tr(modelPaginationScopeKey(key))
			studioTooltipGroup(ui.Row().Style(style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
				compactPaginationIconButton(remixicon.ArrowLeft, tr("models.pagination.prev")).
					Label(tr("models.pagination.prev") + " · " + sectionScope).Disabled(cur == 0).OnClick(func() {
					*page = cur - 1
					notifyActiveView()
				})
				for slotIdx, idx := range paginationPageWindow(cur, totalPages) {
					if idx < 0 {
						ui.Box().Key(key+"-ell-"+strconv.Itoa(slotIdx)).Style(style.MinWidth(18), style.MinHeight(t.Control.SM), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
							ui.Text("…").Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgTertiary), style.SingleLine(true))
						})
						continue
					}
					active := idx == cur
					pageStr := strconv.Itoa(idx + 1)
					btnAttrs := []style.Attr{
						style.MinWidth(t.Control.SM), style.MinHeight(t.Control.SM),
						style.Padding(0, t.Space.Inset.ControlCompact), style.Radius(t.Radius.SM),
						style.Align(style.Center), style.Justify(style.Center),
						style.BorderWidth(1), style.BorderColor(pick(active, t.Color.Accent, style.Transparent)),
					}
					if active {
						btnAttrs = append(btnAttrs, style.Background(t.Color.AccentSubtleBg))
					}
					btn := ui.Box().Key(key + "-p-" + strconv.Itoa(idx)).Style(btnAttrs...).
						Role(ui.RoleButton).Focusable().AccessSelected(active).
						Label(trf("models.pagination.page_btn_label", "page", idx+1) + " · " + sectionScope)
					if !active {
						btn.Group()
						applyHoverPressBg(btn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
					}
					btn.Children(func() {
						ui.Box().Style(style.MinWidth(boldStableWidth(pageStr, t.Type.Caption)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
							txtAttrs := []style.Attr{style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.SingleLine(true)}
							if active {
								txtAttrs = append(txtAttrs, style.TextColor(t.Color.FgPrimary), style.FontWeight(style.Bold))
							} else {
								txtAttrs = append(txtAttrs,
									style.TextColor(t.Color.FgSecondary),
									style.GroupHover(style.TextColor(t.Color.FgPrimary)),
									style.GroupPressed(style.TextColor(t.Color.FgPrimary)),
								)
							}
							ui.Text(pageStr).Style(txtAttrs...)
						})
					})
					btn.OnClick(func() {
						*page = idx
						notifyActiveView()
					})
				}
				compactPaginationIconButton(remixicon.ArrowRight, tr("models.pagination.next")).
					Label(tr("models.pagination.next") + " · " + sectionScope).Disabled(cur >= totalPages-1).OnClick(func() {
					*page = cur + 1
					notifyActiveView()
				})
			})
		})
	})
}
