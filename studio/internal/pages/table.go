package pages

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type pageTableState struct {
	layout            design.TableState
	scroll            *ui.ScrollState
	selectedSig       *ui.Signal[int]
	lastViewportW     float32
	lastViewportH     float32
	lastPadR          float32
	lastPadB          float32
	lastWinW          float32
	lastWinH          float32
	unboundedVertical bool
	Selected          *int
	Key               func(int) any
	Label             func(int) string
	selectedKey       any
	focus             ui.Element
	clicked           bool
	submitted         bool
	pendingClick      bool
	pendingSubmit     bool
}

func (s *pageTableState) scrollState() *ui.ScrollState {
	if s.scroll == nil {
		s.scroll = ui.NewScrollState()
	}
	return s.scroll
}

func (s *pageTableState) selectedSignal() *ui.Signal[int] {
	if s.selectedSig == nil {
		initIdx := -1
		if s.Selected != nil {
			initIdx = *s.Selected
		}
		s.selectedSig = ui.NewSignal(initIdx).OwnedWrite()
	}
	return s.selectedSig
}

func (s *pageTableState) Focus() {
	if s.focus.Valid() {
		s.focus.Focus()
	}
}

func pageTable(s *pageTableState, label string, columns []ui.TableColumn, count int, cell func(int, int)) ui.Element {
	syncPageTableSelection(s, count)
	scroll := s.scrollState()
	normCols := pageTableNormalizedColumns(columns)
	least := pageTableLeastWidth(s, normCols)
	host := ui.Box().Style(style.Width(style.Fill), style.MinWidth(0))
	specFn := func() pageTableViewportSpec {
		return computePageTableViewportSpec(s, host, scroll, normCols, least, count)
	}
	var viewport ui.Element
	host.Children(func() {
		viewport = design.ScrollView(design.ScrollViewOptions{Axes: design.ScrollVertical}).Style(
			style.Width(style.Fill),
			style.MinWidth(0),
			style.Overflow(func() style.OverflowMode {
				if specFn().scrollBoth {
					return style.ScrollBoth
				}
				return style.Scroll
			}),
			// Reserve scrollbar lanes via transparent borders so MyGo natively clips content,
			// blocks clicks in the gutter, and aligns ScrollIntoView with the visible viewport.
			style.Dynamic(func() style.Attr {
				sp := specFn()
				return style.BorderWidth(style.Pad(0, sp.padR, sp.padB, 0))
			}),
			style.BorderColor(style.Transparent),
		).TrackScroll(scroll).Scrollbars(false)

		ui.Effect(func() {
			sp := specFn()
			syncPageTableViewportBounds(s, viewport, sp)
			var rightClearFrac float32
			if sp.padR > 0 && sp.effectiveW > 0 {
				rightClearFrac = sp.padR / sp.effectiveW
			}
			if g, ok := horizontalFadeMaskClearRight(sp.canLeft, sp.canRight, sp.fadeFrac, rightClearFrac); ok {
				viewport.Mask(ui.Mask{Image: g})
			} else {
				viewport.Mask()
			}
		})
		viewport.Children(func() {
			renderPageTableContent(s, viewport, label, normCols, specFn, count, cell)
		})
		ui.DynamicOn(func() bool {
			return s.unboundedVertical || scroll.MaxY() <= 0.5
		}, func(sticky bool) {
			design.RenderOverlayScrollbars(host, viewport, design.OverlayScrollbarOptions{
				Key:              "tbl-" + label,
				Scroll:           scroll,
				Vertical:         true,
				Horizontal:       true,
				HitZoneWidth:     scrollbarGutter,
				StickyHorizontal: sticky,
				SurfaceColor:     tokens().Color.Surface,
			})
		})
		renderPageTableScrollButtons(s, label, specFn)
	})
	return viewport
}

func insetTableBox(key string, transition bool, body func()) {
	t := tokens()
	box := ui.Box()
	if key != "" {
		box = box.Key(key)
	}
	highContrast := currentPreferences().HighContrast
	attrs := make([]style.Attr, 0, 8)
	attrs = append(attrs, style.Width(style.Fill), style.MinWidth(0), style.Overflow(style.Clip), style.Background(t.Color.Surface), style.Shadow(style.BoxShadow{}))
	if transition {
		attrs = append(attrs, sizeHeightTransition())
	}
	if highContrast {
		box.Style(append(attrs, style.Radius(t.Radius.Inset))...)
		design.ApplyBorderOverlay(box, 1.5, t.Color.BorderStrong, t.Radius.Inset)
	} else {
		box.Style(append(attrs, style.Radius(t.Radius.None), style.BorderWidth(t.Card.Border, 0, t.Card.Border, 0), style.BorderColor(t.Color.BorderSubtle))...)
	}
	innerW := max(float32(200), containerWidth(box, 0)-pick(highContrast, float32(2), float32(0)))
	box.Children(func() { withContainerWidthHint(innerW, body) })
}

// numericColumn builds a right-aligned (style.End) ui.TableColumn for numeric
// metrics, counts, durations, and percentages.
func numericColumn(title string, minWidth float32) ui.TableColumn {
	return ui.TableColumn{Title: title, MinWidth: minWidth, Align: style.End}
}

// numericColumnOf returns col with right-aligned (style.End) alignment preserved
// alongside custom ID, Width, Sortable, or Fixed fields.
func numericColumnOf(col ui.TableColumn) ui.TableColumn {
	col.Align = style.End
	return col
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

func renderPagerArrows(page *int, totalPages int, prevTip, nextTip string) {
	pageSig := bindSignal(page, false)
	outlineIconButton(remixicon.ArrowLeft, prevTip).
		Disabled(func() bool { return totalPages <= 1 || pageSig.Get() == 0 }).
		OnClick(func() {
			if cur := pageSig.Peek(); cur > 0 {
				next := cur - 1
				if page != nil {
					*page = next
				}
				pageSig.Set(next)
				notifyActiveView()
			}
		})
	outlineIconButton(remixicon.ArrowRight, nextTip).
		Disabled(func() bool { return totalPages <= 1 || pageSig.Get() >= totalPages-1 }).
		OnClick(func() {
			if cur := pageSig.Peek(); cur < totalPages-1 {
				next := cur + 1
				if page != nil {
					*page = next
				}
				pageSig.Set(next)
				notifyActiveView()
			}
		})
}

func renderPagerBar(page *int, totalPages int, statusText, prevTip, nextTip string, minHeight float32) {
	t := tokens()
	attrs := []style.Attr{style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)}
	if minHeight > 0 {
		attrs = append(attrs, style.MinHeight(minHeight))
	}
	row := ui.Row().Style(attrs...)
	studioTooltipGroup(row, func() {
		ui.Text(statusText).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.SingleLine(true))
		ui.Box().Style(style.Grow(1))
		renderPagerArrows(page, totalPages, prevTip, nextTip)
	})
}

func searchQueryBox(query *string, placeholder string, width float32) ui.Element {
	box := studioTextBox(query, design.TextBoxOptions{Placeholder: placeholder}).
		Style(style.Width(width), style.MaxWidth(style.Percent(100)))
	if placeholder != "" {
		box.Label(placeholder)
	}
	box.OnShortcut(0, ui.KeyEscape, func() {
		if query != nil && *query != "" {
			*query = ""
			notifyActiveView()
		}
	})
	return box
}

func tableNoMatchEmptyState(onClear func()) {
	emptyState(emptyStateOptions{
		Icon:        remixicon.FileSearch,
		Title:       tr("common.table.no_match_title"),
		Description: tr("common.table.no_match_desc"),
		Surface:     emptySunken,
		Action: func() {
			if onClear != nil {
				ghostButton(tr("common.table.clear_filters")).OnClick(onClear)
			}
		},
	})
}

type flexTableCol struct {
	Title string
	Width float32 // 0 => Grow(1).MinWidth(0)
	Right bool
}

func flexTableHeader(padX, colGap float32, roleRow bool, cols []flexTableCol) {
	t := tokens()
	row := ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(colGap), style.Padding(t.Space.Inset.NestedY, padX), style.Background(t.Color.Sunken))
	if roleRow {
		row.Role(ui.RoleRow)
	}
	hdr := func(text string) ui.Element {
		el := ui.Text(text).Style(style.FontSize(t.Type.ShellLabel), style.FontWeight(600), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true))
		if roleRow {
			el.Role(ui.RoleColumnHeader)
		}
		studioTooltipIfTruncated(el, text, text, t.Type.ShellLabel, true)
		return el
	}
	row.Children(func() {
		for _, col := range cols {
			switch {
			case col.Title == "":
				ui.Box().Style(style.Width(col.Width), style.NoShrink(true))
			case col.Width <= 0:
				hdr(col.Title).Style(style.Grow(1), style.MinWidth(0))
			case col.Right:
				ui.Row().Style(style.Width(col.Width), style.NoShrink(true), style.Justify(style.End), style.Overflow(style.ClipX)).Children(func() { hdr(col.Title) })
			default:
				hdr(col.Title).Style(style.Width(col.Width), style.NoShrink(true))
			}
		}
	})
}

func secondaryCaption(text string) ui.Element {
	t := tokens()
	return ui.Text(text).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
}

func tertiaryCaption(text string) ui.Element {
	t := tokens()
	return ui.Text(text).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgTertiary))
}

type kvTreeStateKey struct {
	key string
}

type kvTreeState struct {
	raw  []byte
	data any
	open map[string]*ui.Signal[bool]
}

func (st *kvTreeState) signalFor(path string) *ui.Signal[bool] {
	if st == nil {
		return ui.NewSignal(true)
	}
	if st.open == nil {
		st.open = map[string]*ui.Signal[bool]{}
	}
	sig, ok := st.open[path]
	if !ok {
		sig = ui.NewSignal(true)
		st.open[path] = sig
	}
	return sig
}

func kvview(key string, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		return
	}
	state := pageWindowState(kvTreeStateKey{key: key}, func() kvTreeState {
		return kvTreeState{open: map[string]*ui.Signal[bool]{}}
	})
	if state == nil {
		state = &kvTreeState{open: map[string]*ui.Signal[bool]{}}
	}
	if !bytes.Equal(state.raw, raw) {
		var data any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if decoder.Decode(&data) != nil {
			return
		}
		state.raw, state.data = raw, data
	}
	container := ui.Column().Key(key).Style(style.Width(style.Fill))
	container.Children(func() {
		if values, ok := state.data.(map[string]any); ok && stringMap(values) {
			ui.Form(func() {
				for _, k := range kvKeys(values) {
					ui.Field(k, func() { ui.Text(kvValue(k, values[k])).Selectable() }).Key(k)
				}
			})
			return
		}
		ui.Column().Style(style.Width(style.Fill)).Role(ui.RoleTree).Children(func() {
			kvChildren(state.data, "", 0, state)
		})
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

func kvChildren(data any, path string, depth int, state *kvTreeState) {
	switch value := data.(type) {
	case map[string]any:
		if len(value) == 0 {
			ui.Text(tr("common.none")).Selectable()
		}
		for _, key := range kvKeys(value) {
			kvNode(key, value[key], path, depth, state)
		}
	case []any:
		if len(value) == 0 {
			ui.Text(tr("common.none")).Selectable()
		}
		for i, item := range value {
			kvNode(fmt.Sprintf("[%d]", i), item, path, depth, state)
		}
	default:
		ui.Text(kvValue("", value)).Selectable()
	}
}

func kvNode(label string, value any, parent string, depth int, state *kvTreeState) {
	c := ui.Current()
	encoded, _ := json.Marshal(label)
	path := parent + "/" + string(encoded)
	theme := ui.Untrack(c.Theme)
	t := tokens()
	indent := t.Space.Inset.ControlY + t.Space.Scale.S4*float32(depth)
	switch value.(type) {
	case map[string]any, []any:
		expSig := state.signalFor(path)
		row := ui.ButtonBase().Key(path).Role(ui.RoleTreeItem).Expanded(expSig).Style(
			style.Width(style.Fill),
			style.MinHeight(t.Control.SM),
			style.Gap(t.Space.Rel.Atomic),
			style.Align(style.Center),
			style.Justify(style.Start),
			style.Padding(0, t.Space.Inset.NestedY, 0, indent),
			style.Radius(theme.Radius),
			style.Hover(style.Background(t.Color.SurfaceHover)),
		).OnClick(func() {
			expSig.Set(!expSig.Peek())
		})
		targetDeg := func() float32 {
			if expSig.Get() {
				return 90
			}
			return 0
		}
		var deg *ui.Animated
		if motionAnimated() {
			k := motionAccordion
			deg = ui.AnimateTo(targetDeg, k.Curve(k.Tokens().Duration, motionEaseOut))
		}
		row.Children(func() {
			if deg != nil {
				foldArrow(0).Style(ui.LivePose(ui.AnimatedPose{Rotate: deg}))
			} else {
				foldArrow(0).Style(style.Rotate(targetDeg))
			}
			lbl := ui.Text(label).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			tooltipOnParentIfTruncated(row, lbl, label, t.Type.Caption, 400)
		})
		ui.Show(expSig, func() {
			ui.Column().Style(style.Width(style.Fill), collapseTransition()).Role(ui.RoleGroup).Children(func() {
				kvChildren(value, path, depth+1, state)
			})
		})
	default:
		row := ui.Row().Key(path).Role(ui.RoleTreeItem).Style(
			style.Width(style.Fill),
			style.MinHeight(t.Control.SM),
			style.Gap(t.Space.Rel.Tight),
			style.Align(style.Center),
			style.Padding(0, t.Space.Inset.NestedY, 0, indent),
			style.Radius(theme.Radius),
			style.Hover(style.Background(t.Color.SurfaceHover)),
		)
		row.Children(func() {
			ui.Box().Style(style.Width(theme.Space(4)), style.Height(theme.Space(4)), style.NoShrink(true)).Role(ui.RoleNone)
			keyEl := ui.Text(label).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MaxWidth(style.Percent(45)), style.MinWidth(0), style.SingleLine(true))
			studioTooltipIfTruncated(keyEl, label, label, t.Type.Caption, false)
			valStr := kvValue(label, value)
			valAttrs := []style.Attr{style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0)}
			if kvIsNumericValue(label, value, valStr) {
				valAttrs = append(valAttrs, style.FontFeatures("tnum"))
			}
			ui.Text(valStr).Style(valAttrs...).Selectable()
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

func kvValue(key string, value any) string {
	if value == nil {
		return tr("common.missing")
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
