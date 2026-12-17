package pages

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type pageTableState struct {
	layout            components.TableState
	scroll            ui.ScrollState
	lastViewportW     float32
	lastViewportH     float32
	lastPadR          float32
	lastPadB          float32
	lastWinW          float32
	lastWinH          float32
	zeroWidthProbed   bool
	unboundedVertical bool
	Selected          *int
	Key               func(int) any
	Label             func(int) string
	selectedKey       any
	focus             ui.Handle
	clicked           bool
	submitted         bool
}

func pageTableMinColWidth(c *ui.Context, col ui.TableColumn, minFlex float32) float32 {
	w := max(col.MinWidth, minFlex)
	if col.Title != "" {
		tw := cachedMeasureTextWidth(c, col.Title, tokens(c).Type.Body, 600, false)
		need := tw + c.Theme().Space(5) + 8
		if col.Sortable {
			need += 14
		}
		if need > w {
			w = need
		}
	}
	return w
}

func pageTableNormalizedColumns(c *ui.Context, columns []ui.TableColumn) []ui.TableColumn {
	minFlex := c.Theme().Rem(5.5)
	out := make([]ui.TableColumn, len(columns))
	for i, col := range columns {
		if col.Width <= 0 && !col.Fixed {
			col.MinWidth = pageTableMinColWidth(c, col, minFlex)
		} else if col.Sortable && col.Width > 0 && !col.Fixed {
			col.Width = max(col.Width, pageTableMinColWidth(c, col, 0))
		}
		out[i] = col
	}
	return out
}

func pageTableLeastWidth(c *ui.Context, s *pageTableState, columns []ui.TableColumn) float32 {
	var least float32
	minFlex := c.Theme().Rem(5.5)
	for _, col := range columns {
		id := col.ID
		if id == "" {
			id = col.Title
		}
		w := col.Width
		if v, ok := s.layout.Columns.Widths[id]; ok && !col.Fixed {
			w = v
		}
		if w > 0 {
			least += w
		} else {
			least += pageTableMinColWidth(c, col, minFlex)
		}
	}
	return least
}

func (s *pageTableState) Focus(c *ui.Context) { s.focus.Focus(c) }

func pageTable(c *ui.Context, s *pageTableState, label string, columns []ui.TableColumn, count int, cell func(int, int)) ui.Element {
	syncPageTableSelection(s, count)
	host := ui.Box(c).FillWidth().MinWidth(0)
	spec := computePageTableViewportSpec(c, s, host, columns, count)
	axes := components.ScrollVertical
	if spec.scrollBoth {
		axes = components.ScrollBoth
	}
	var viewport ui.Element
	host.Children(func() {
		viewport = components.ScrollView(c, components.ScrollViewOptions{Axes: axes}).FillWidth().MinWidth(0).
			TrackScroll(&s.scroll).Scrollbars(false)
		if spec.padR > 0 || spec.padB > 0 {
			// Reserve scrollbar lanes via transparent borders so MyGo natively clips content,
			// blocks clicks in the gutter, and aligns ScrollIntoView with the visible viewport.
			viewport.BorderWidth(0, spec.padR, spec.padB, 0).BorderColor(ui.Transparent)
		}
		var rightClearFrac float32
		if spec.padR > 0 && spec.effectiveW > 0 {
			rightClearFrac = spec.padR / spec.effectiveW
		}
		if g, ok := horizontalFadeMaskClearRight(spec.canLeft, spec.canRight, spec.fadeFrac, rightClearFrac); ok {
			viewport.MaskLinearGradient(g)
		}
		syncPageTableViewportBounds(c, s, viewport, spec)
		viewport.Children(func() {
			renderPageTableContent(c, s, label, spec, count, cell)
		})
		design.RenderOverlayScrollbars(c, host, viewport, design.OverlayScrollbarOptions{
			Key:              "tbl-" + label,
			Scroll:           &s.scroll,
			Vertical:         true,
			Horizontal:       spec.scrollBoth || s.scroll.MaxX > 0.5,
			HitZoneWidth:     scrollbarGutter,
			StickyHorizontal: s.unboundedVertical || s.scroll.MaxY <= 0.5,
			SurfaceColor:     tokens(c).Color.Surface,
		})
		renderPageTableScrollButtons(c, s, label, spec)
	})
	return viewport
}

func insetTableBox(c *ui.Context, key string, transition bool, body func()) {
	box := ui.Box(c)
	if key != "" {
		box = ui.Box(c.Key(key))
	}
	box.FillWidth().MinWidth(0).Clip()
	if transition {
		box.Transition(sizeHeightTransition(c))
	}
	applyMaterial(c, box, materialInset)
	innerW := max(float32(200), containerWidth(c, box, 0)-2)
	box.Children(func() { withContainerWidthHint(c, innerW, body) })
}

func paginateSlice[T any](items []T, page *int, pageSize int) ([]T, int, int) {
	if pageSize <= 0 {
		pageSize = 50
	}
	totalPages := max(1, (len(items)+pageSize-1)/pageSize)
	cur := min(max(0, *page), totalPages-1)
	*page = cur
	if len(items) == 0 {
		return nil, 0, 1
	}
	start := cur * pageSize
	return items[start:min(start+pageSize, len(items))], cur, totalPages
}

func renderPagerArrows(c *ui.Context, page *int, totalPages int, prevTip, nextTip string) {
	if outlineIconButton(c, remixicon.ArrowLeft, prevTip).Disabled(totalPages <= 1 || *page == 0).Clicked() {
		*page--
	}
	if outlineIconButton(c, remixicon.ArrowRight, nextTip).Disabled(totalPages <= 1 || *page >= totalPages-1).Clicked() {
		*page++
	}
}

func renderPagerBar(c *ui.Context, page *int, totalPages int, statusText, prevTip, nextTip string, minHeight float32) {
	t := tokens(c)
	row := ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight)
	if minHeight > 0 {
		row.MinHeight(minHeight)
	}
	studioTooltipGroup(c, row, func() {
		ui.Text(c, statusText).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgSecondary).SingleLine()
		ui.Box(c).Grow(1)
		renderPagerArrows(c, page, totalPages, prevTip, nextTip)
	})
}

func searchQueryBox(c *ui.Context, query *string, placeholder string, width float32) ui.Element {
	box := studioTextBox(c, query).Width(width).MaxWidthPercent(100)
	if placeholder != "" {
		box.Placeholder(placeholder).Label(placeholder)
	}
	if box.Focused() && *query != "" && box.Shortcut(0, ui.KeyEscape) {
		*query = ""
	}
	return box
}

func tableNoMatchEmptyState(c *ui.Context, onClear func()) {
	emptyState(c, emptyStateOptions{
		Icon:        remixicon.FileSearch,
		Title:       tr(c, "common.table.no_match_title"),
		Description: tr(c, "common.table.no_match_desc"),
		Surface:     emptySunken,
		Action: func() {
			if onClear != nil {
				ghostButton(c, tr(c, "common.table.clear_filters")).OnClick(onClear)
			}
		},
	})
}

type flexTableCol struct {
	Title string
	Width float32 // 0 => Grow(1).MinWidth(0)
	Right bool
}

func flexTableHeader(c *ui.Context, padX, colGap float32, roleRow bool, cols []flexTableCol) {
	t := tokens(c)
	row := ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(colGap).Padding(t.Space.Inset.NestedY, padX).Background(t.Color.Sunken)
	if roleRow {
		row.Role(ui.RoleRow)
	}
	hdr := func(text string) ui.Element {
		el := ui.Text(c, text).FontSize(t.Type.ShellLabel).FontWeight(600).TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine()
		if roleRow {
			el.Role(ui.RoleColumnHeader)
		}
		studioTooltipIfTruncated(c, el, text, text, t.Type.ShellLabel, true)
		return el
	}
	row.Children(func() {
		for _, col := range cols {
			switch {
			case col.Title == "":
				ui.Box(c).Width(col.Width).Shrink(0)
			case col.Width <= 0:
				hdr(col.Title).Grow(1).MinWidth(0)
			case col.Right:
				ui.Row(c).Width(col.Width).Shrink(0).Justify(ui.End).ClipX().Children(func() { hdr(col.Title) })
			default:
				hdr(col.Title).Width(col.Width).Shrink(0)
			}
		}
	})
}

func secondaryCaption(c *ui.Context, text string) ui.Element {
	t := tokens(c)
	return ui.Text(c, text).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
}

func tertiaryCaption(c *ui.Context, text string) ui.Element {
	t := tokens(c)
	return ui.Text(c, text).FontSize(t.Type.Caption).TextColor(t.Color.FgTertiary)
}

type kvDecoded struct {
	raw  []byte
	data any
}

func kvview(c *ui.Context, key string, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		return
	}
	c.Key(key)
	container := ui.Column(c)
	cache := ui.Local(container, "decoded", func() kvDecoded { return kvDecoded{} })
	if !bytes.Equal(cache.raw, raw) {
		var data any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if decoder.Decode(&data) != nil {
			return
		}
		cache.raw, cache.data = raw, data
	}
	open := ui.Local(container, "expanded", func() map[string]*bool { return map[string]*bool{} })
	container.Children(func() {
		if values, ok := cache.data.(map[string]any); ok && stringMap(values) {
			ui.Form(c, func() {
				for _, key := range kvKeys(values) {
					ui.Field(c.Key(key), key, func() { ui.Text(c, kvValue(c, key, values[key])).Selectable() })
				}
			})
			return
		}
		tree := ui.TreeBase(c)
		tree.Root.FillWidth().Children(func() { kvChildren(c, tree, cache.data, "", *open) })
	})
}

func stringMap(values map[string]any) bool {
	if len(values) == 0 {
		return false
	}
	for _, value := range values {
		if _, ok := value.(string); !ok {
			return false
		}
	}
	return true
}

func kvKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func kvChildren(c *ui.Context, tree ui.TreeParts, data any, path string, open map[string]*bool) {
	switch value := data.(type) {
	case map[string]any:
		if len(value) == 0 {
			ui.Text(c, tr(c, "common.none")).Selectable()
		}
		for _, key := range kvKeys(value) {
			kvNode(c, tree, key, value[key], path, open)
		}
	case []any:
		if len(value) == 0 {
			ui.Text(c, tr(c, "common.none")).Selectable()
		}
		for i, item := range value {
			kvNode(c, tree, fmt.Sprintf("[%d]", i), item, path, open)
		}
	default:
		ui.Text(c, kvValue(c, "", value)).Selectable()
	}
}

func kvNode(c *ui.Context, tree ui.TreeParts, label string, value any, parent string, open map[string]*bool) {
	encoded, _ := json.Marshal(label)
	path := parent + "/" + string(encoded)
	theme := c.Theme()
	t := tokens(c)
	c.Key(path)
	switch value.(type) {
	case map[string]any, []any:
		if open[path] == nil {
			expanded := true
			open[path] = &expanded
		}
		exp := open[path]
		p := tree.Item(exp)
		row := p.Row.MinHeight(t.Control.SM).Gap(t.Space.Rel.Atomic).AlignItems(ui.Center).
			Padding(0, t.Space.Inset.NestedY, 0, t.Space.Inset.ControlY+t.Space.Scale.S4*float32(p.Depth())).Radius(theme.Radius)
		if row.Hovered() {
			row.Background(t.Color.SurfaceHover)
		}
		if row.Clicked() {
			*exp = !*exp
		}
		k := motionAccordion
		tk := k.Tokens(c)
		turn := float32(0)
		if *exp {
			turn = 1
		}
		if !c.Preferences().ReduceMotion {
			turn = row.AnimateTo("kv-chevron", turn, k.Curve(c, tk.Duration, motionEaseOut))
		}
		row.Children(func() {
			foldArrow(c, 90*turn)
			lbl := ui.Text(c, label).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).SingleLine()
			tooltipOnParentIfTruncated(c, row, lbl, label, t.Type.Caption, 400)
		})
		if grp := p.Group(func() { kvChildren(c, tree, value, path, open) }); grp.Valid() {
			grp.Transition(collapseTransition(c))
		}
	default:
		p := tree.Item(nil)
		row := p.Row.MinHeight(t.Control.SM).Gap(t.Space.Rel.Tight).AlignItems(ui.Center).
			Padding(0, t.Space.Inset.NestedY, 0, t.Space.Inset.ControlY+t.Space.Scale.S4*float32(p.Depth())).Radius(theme.Radius)
		if row.Hovered() {
			row.Background(t.Color.SurfaceHover)
		}
		row.Children(func() {
			ui.Box(c).Size(theme.Space(4), theme.Space(4)).Shrink(0).Role(ui.RoleNone)
			keyEl := ui.Text(c, label).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).MaxWidthPercent(45).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, keyEl, label, label, t.Type.Caption, false)
			valStr := kvValue(c, label, value)
			valEl := ui.Text(c, valStr).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).Selectable()
			if kvIsNumericValue(label, value, valStr) {
				valEl.FontFeatures("tnum")
			}
		})
	}
}

func kvIsNumericValue(key string, value any, formatted string) bool {
	if strings.HasSuffix(key, "_bytes") || key == "bytes" {
		return true
	}
	switch value.(type) {
	case json.Number, int, int32, int64, uint, uint32, uint64, float32, float64:
		return true
	default:
		return hasDigit(formatted)
	}
}

func kvValue(c *ui.Context, key string, value any) string {
	if value == nil {
		return tr(c, "common.missing")
	}
	if strings.HasSuffix(key, "_bytes") || key == "bytes" {
		if n, ok := value.(json.Number); ok {
			if size, err := n.Int64(); err == nil {
				return formatBytes(&size)
			}
		}
	}
	return fmt.Sprint(value)
}
