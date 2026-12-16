package pages

import (
	"math"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type modelLibraryUIState struct {
	enginePicks                        map[modelEngineKey]string
	compareKey                         modelEngineKey
	compareOpen                        bool
	recommendedPage                    int
	installedQuery, installedLastQuery string
	installedPage                      int
	catalogQuery, catalogLastQuery     string
	catalogPage                        int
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

func (s *viewState) filterInstalledModels(models []core.ModelAsset, query string) []core.ModelAsset {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return models
	}
	out := make([]core.ModelAsset, 0, len(models))
	for _, m := range models {
		parts := []string{
			m.Name, modelLabel(m), m.Format, core.ModelFormatLabel(m.Format),
			m.Architecture, formatModelBrandArch(m.Architecture), inferModelQuantBadge(m.Name), m.Path,
		}
		if entry, ok := s.matchCatalogEntryForModel(m); ok {
			parts = append(parts, entry.Publisher, entry.Parameters, entry.Quantization, entry.Summary, modelCatalogEngineLabel(entry))
		}
		if strings.Contains(strings.ToLower(strings.Join(parts, " ")), q) {
			out = append(out, m)
		}
	}
	return out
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
func renderPaginatedModelGrid(c *ui.Context, opts paginatedModelGridOpts, buildCards func()) {
	t := tokens(c)
	slot := ui.Column(c.Key(opts.key + "-slot")).FillWidth().MinWidth(0)
	st := ui.Local(slot, "paginated-grid-h", func() paginatedGridHeightState { return paginatedGridHeightState{} })
	resetPaginatedGridHeightIfNeeded(st, opts, slot.LayoutBounds().W)
	gridW := containerWidth(c, slot, 0)
	perCardW := max(float32(220), (gridW-t.Space.Rel.Group*float32(max(0, opts.cols-1)))/float32(max(1, opts.cols)))
	slot.Children(func() {
		body := ui.Column(c.Key(opts.key + "-body")).FillWidth().MinWidth(0).Gap(0)
		if opts.totalPages > 1 {
			if st.lastPageWasFull {
				if h := body.LayoutBounds().H; h > st.fullPageH {
					st.fullPageH = h
				}
			}
			if st.fullPageH > 0 {
				slot.MinHeight(st.fullPageH)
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
			ui.Grid(c.Key(opts.key)).FillWidth().Columns(opts.cols).Gap(t.Space.Rel.Group).Children(func() {
				withContainerWidthHint(c, perCardW, buildCards)
			})
		})
	})
}

func modelCardSearchControl(c *ui.Context, key string, query *string, placeholder string) ui.Element {
	t := tokens(c)
	phW, _ := c.MeasureText(0, ui.Span{Text: placeholder, Size: t.Type.Body})
	targetW := max(float32(236), min(float32(340), phW+72))
	host := ui.Box(c.Key(key)).Width(targetW).MaxWidthPercent(100).Shrink(0)
	availW := estimatedContentWidth(c)
	fallbackW := targetW
	if availW > 0 && availW < fallbackW {
		fallbackW = availW
	}
	hostW := containerWidth(c, host, fallbackW)
	if availW > 0 && availW < hostW {
		hostW = availW
	}
	activePlaceholder := placeholder
	if hostW > 0 && phW+70 > hostW {
		activePlaceholder = tr(c, "common.select.search_placeholder")
	}
	host.Children(func() {
		box := studioTextBox(c, query, components.TextBoxOptions{LeadingIcon: remixicon.Search()}).
			FillWidth().Placeholder(activePlaceholder).Label(placeholder).
			Padding(t.Space.Inset.ControlY, t.Space.Scale.S8, t.Space.Inset.ControlY, t.Space.Scale.S9)
		if box.Focused() && *query != "" && box.Shortcut(0, ui.KeyEscape) {
			*query = ""
		}
		if strings.TrimSpace(*query) != "" {
			ui.Row(c).Absolute().Top(0).Bottom(0).Right(7).AlignItems(ui.Center).Justify(ui.Center).PassThrough().Children(func() {
				clearBtn := ui.Box(c.Key(key+"-clear")).Size(20, 20).Radius(t.Radius.Full).
					AlignItems(ui.Center).Justify(ui.Center).Role(ui.RoleButton).Focusable().
					Label(tr(c, "models.search.clear") + " · " + placeholder)
				fg := hoverPressColor(clearBtn, t.Color.FgSecondary, t.Color.FgPrimary, t.Color.FgPrimary, false)
				applyHoverPressBg(clearBtn, t.Color.Sunken, t.Color.SurfaceHover, t.Color.SurfacePressed, false).Children(func() {
					components.Icon(c, remixicon.X).Size(12, 12).TextColor(fg)
				})
				studioTooltipVisual(c, clearBtn, tr(c, "models.search.clear"))
				if clearBtn.Clicked() {
					*query = ""
				}
			})
		}
	})
	return host
}

func modelCardSearchNoMatch(c *ui.Context, onClear func()) {
	emptyGuideCard(c, emptyGuideOptions{
		Icon: remixicon.FileSearch, Title: tr(c, "models.search.no_match_title"),
		Description: tr(c, "models.search.no_match_desc"), Surface: emptySunken,
		Action: func() {
			if onClear != nil {
				ghostButton(c, tr(c, "models.search.clear")).OnClick(onClear)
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

func modelCardPaginationBar(c *ui.Context, key string, page *int, totalPages, totalCount int) {
	collapseReveal(c, key+"-wrap", totalPages > 1, 0, func() {
		t := tokens(c)
		cur := min(max(0, *page), totalPages-1)
		*page = cur
		ui.Row(c.Key(key)).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.ControlY, 0, 0, 0).Children(func() {
			captionNum(c, trf(c, "models.pagination.status", "page", cur+1, "totalPages", totalPages, "count", totalCount))
			ui.Box(c).Grow(1)
			sectionScope := tr(c, modelPaginationScopeKey(key))
			studioTooltipGroup(c, ui.Row(c).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
				compactPaginationIconButton(c, remixicon.ArrowLeft, tr(c, "models.pagination.prev")).
					Label(tr(c, "models.pagination.prev") + " · " + sectionScope).Disabled(cur == 0).OnClick(func() { *page = cur - 1 })
				for slotIdx, idx := range paginationPageWindow(cur, totalPages) {
					if idx < 0 {
						ui.Box(c.Key(key + "-ell-" + strconv.Itoa(slotIdx))).MinWidth(18).MinHeight(t.Control.SM).
							AlignItems(ui.Center).Justify(ui.Center).Children(func() {
							ui.Text(c, "…").FontSize(t.Type.Caption).TextColor(t.Color.FgTertiary).SingleLine()
						})
						continue
					}
					active := idx == cur
					pageStr := strconv.Itoa(idx + 1)
					btn := ui.Box(c.Key(key+"-p-"+strconv.Itoa(idx))).MinWidth(t.Control.SM).MinHeight(t.Control.SM).
						Padding(0, t.Space.Inset.ControlCompact).Radius(t.Radius.SM).AlignItems(ui.Center).Justify(ui.Center).
						Border(1, pick(active, t.Color.Accent, ui.Color{})).
						Role(ui.RoleButton).Focusable().AccessSelected(active).
						Label(trf(c, "models.pagination.page_btn_label", "page", idx+1) + " · " + sectionScope)
					fg := t.Color.FgPrimary
					if active {
						btn.Background(t.Color.AccentSubtleBg)
					} else {
						applyHoverPressBg(btn, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
						fg = hoverPressColor(btn, t.Color.FgSecondary, t.Color.FgPrimary, t.Color.FgPrimary, false)
					}
					btn.Children(func() {
						ui.Box(c).MinWidth(boldStableWidth(c, pageStr, t.Type.Caption)).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
							txt := ui.Text(c, pageStr).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(fg).SingleLine()
							if active {
								txt.Bold()
							}
						})
					})
					if btn.Clicked() {
						*page = idx
					}
				}
				compactPaginationIconButton(c, remixicon.ArrowRight, tr(c, "models.pagination.next")).
					Label(tr(c, "models.pagination.next") + " · " + sectionScope).Disabled(cur >= totalPages-1).OnClick(func() { *page = cur + 1 })
			})
		})
	})
}
