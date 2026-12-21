package pages

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

// --- Unified Scrollable Data Table (pageTable), Pager, Search & KV Tree ---

type pageTableState struct {
	layout                                                               design.TableState
	scroll                                                               *ui.ScrollState
	selectedSig                                                          *ui.Signal[int]
	lastViewportW, lastViewportH, lastPadR, lastPadB, lastWinW, lastWinH float32
	unboundedVertical                                                    bool
	Selected                                                             *int
	Key                                                                  func(int) any
	Label                                                                func(int) string
	selectedKey                                                          any
	focus                                                                ui.Element
	clicked, submitted, pendingClick, pendingSubmit                      bool
}

func (s *pageTableState) scrollState() *ui.ScrollState {
	if s.scroll == nil {
		s.scroll = ui.NewScrollState()
	}
	return s.scroll
}

func (s *pageTableState) selectedSignal() *ui.Signal[int] {
	if s.selectedSig == nil {
		init := -1
		if s.Selected != nil {
			init = *s.Selected
		}
		s.selectedSig = ui.NewSignal(init).OwnedWrite()
	}
	return s.selectedSig
}

func (s *pageTableState) Focus() {
	if s.focus.Valid() {
		s.focus.Focus()
	}
}

type pageTableViewportSpec struct {
	least, winW, winH, effectiveW, contentW, padR, padB, fadeFrac float32
	scrollBoth, canLeft, canRight                                 bool
}

func pageTableMinColWidth(col ui.TableColumn, minFlex float32) float32 {
	w := max(col.MinWidth, minFlex)
	if col.Title != "" {
		need := cachedMeasureTextWidth(col.Title, design.TokensOf().Type.Body, 600, false) + ui.Untrack(ui.Current().Theme).Space(5) + 8 + pick(col.Sortable, float32(14), float32(0))
		w = max(w, need)
	}
	return w
}

func pageTable(s *pageTableState, label string, columns []ui.TableColumn, count int, cell func(int, int)) ui.Element {
	s.clicked, s.submitted, s.pendingClick, s.pendingSubmit = s.pendingClick, s.pendingSubmit, false, false
	if s.Selected == nil {
		idx := -1
		s.Selected = &idx
	}
	if s.selectedKey != nil {
		*s.Selected = -1
		for i := range count {
			if s.Key(i) == s.selectedKey {
				*s.Selected = i
				break
			}
		}
	}
	if sig := s.selectedSignal(); sig.Peek() != *s.Selected {
		sig.Set(*s.Selected)
	}
	c, t, scroll := ui.Current(), design.TokensOf(), s.scrollState()
	minFlex := ui.Untrack(c.Theme).Rem(5.5)
	normCols := make([]ui.TableColumn, len(columns))
	var least float32
	for i, col := range columns {
		if col.Width <= 0 && !col.Fixed {
			col.MinWidth = pageTableMinColWidth(col, minFlex)
		} else if col.Sortable && col.Width > 0 && !col.Fixed {
			col.Width = max(col.Width, pageTableMinColWidth(col, 0))
		}
		normCols[i] = col
		w := col.Width
		if v, ok := s.layout.Columns.Widths[cmp.Or(col.ID, col.Title)]; ok && !col.Fixed {
			w = v
		}
		least += pick(w > 0, w, pageTableMinColWidth(col, minFlex))
	}
	host := ui.Box().Style(style.Width(style.Fill), style.MinWidth(0))
	specFn := func() pageTableViewportSpec {
		ws, effW := c.Size().Get(), s.lastViewportW
		if hw := cmp.Or(host.Size().Get().Width, host.LayoutBounds().W); hw > 0 {
			effW = hw
		}
		if s.lastWinW > 0 && s.lastWinW != ws.Width && (effW <= 0 || effW == s.lastViewportW) {
			if design.HasContainerWidthHint() {
				effW = estimatedContentWidth()
			} else if s.lastViewportW > 0 {
				effW = max(float32(200), s.lastViewportW+(ws.Width-s.lastWinW))
			}
		}
		effW = cmp.Or(effW, estimatedContentWidth(), ws.Width)
		maxY, maxX, curX := scroll.MaxY(), scroll.MaxX(), scroll.X()
		padR := pick(maxY > 0.5 || (s.lastViewportW == 0 && !s.unboundedVertical && count > 10), scrollbarGutter, float32(0))
		contentW := max(float32(0), effW-padR)
		scrollBoth := contentW > 0 && contentW < least
		padB := pick(scrollBoth || maxX > 0.5, scrollbarGutter, float32(0))
		fadeFrac := pick(contentW > 0, min(float32(0.12), max(float32(0.03), 24/max(1, contentW))), float32(0.06))
		return pageTableViewportSpec{least, ws.Width, ws.Height, effW, contentW, padR, padB, fadeFrac, scrollBoth, scrollBoth && curX > 1, scrollBoth && maxX > 1 && curX < maxX-1}
	}
	var viewport ui.Element
	host.Children(func() {
		viewport = design.ScrollView(design.ScrollViewOptions{Axes: design.ScrollVertical}).Style(
			style.Width(style.Fill), style.MinWidth(0),
			style.Overflow(func() style.OverflowMode { return pick(specFn().scrollBoth, style.ScrollBoth, style.Scroll) }),
			style.Dynamic(func() style.Attr { sp := specFn(); return style.BorderWidth(style.Pad(0, sp.padR, sp.padB, 0)) }),
			style.BorderColor(style.Transparent),
		).TrackScroll(scroll).Scrollbars(false)
		ui.Effect(func() {
			sp := specFn()
			s.lastPadR, s.lastPadB = sp.padR, sp.padB
			if sz := viewport.Size().Get(); sz.Width > 0 {
				s.lastViewportW, s.lastWinW, s.lastWinH = sz.Width, sp.winW, sp.winH
				if sz.Height > 0 {
					s.lastViewportH = sz.Height
				}
			} else if b := viewport.LayoutBounds(); b.W > 0 {
				s.lastViewportW, s.lastViewportH, s.lastWinW, s.lastWinH = b.W, b.H, sp.winW, sp.winH
			}
			rightClear := pick(sp.padR > 0 && sp.effectiveW > 0, sp.padR/max(1, sp.effectiveW), float32(0))
			if g, ok := horizontalFadeMaskClearRight(sp.canLeft, sp.canRight, sp.fadeFrac, rightClear); ok {
				viewport.Mask(ui.Mask{Image: g})
			} else {
				viewport.Mask()
			}
		})
		clearGutter := func(row ui.Element) {
			if s.lastPadB <= 0 || !viewport.Valid() || !row.Valid() {
				return
			}
			if vpB, rowB := viewport.Bounds(), row.Bounds(); vpB.H > 0 && rowB.H > 0 {
				if over := (rowB.Y + rowB.H) - (vpB.Y + vpB.H - s.lastPadB); over > 0.5 {
					if targetY := min(scroll.MaxY(), scroll.Y()+over); targetY > scroll.Y()+0.25 {
						scroll.ScrollTo(scroll.X(), targetY)
					}
				}
			}
		}
		viewport.Children(func() {
			rows, selSig := make([]ui.Element, count), s.selectedSignal()
			var pendingRow ui.Element
			design.Table(&s.layout, normCols, func() {
				for i := range count {
					idx, key := i, s.Key(i)
					rowLabel := fmt.Sprint(key)
					if s.Label != nil {
						rowLabel = s.Label(idx)
					}
					isSel := func() bool { return selSig.Get() == idx }
					row := design.TableRow(key, rowLabel, *s.Selected == idx, func(col int) { cell(idx, col) }).FocusRingOffset(-2)
					selectRow := func() { *s.Selected, s.selectedKey = idx, key; selSig.Set(idx); s.focus = row }
					submitRow := func() { selectRow(); s.submitted, s.pendingSubmit = true, true; notifyActiveView() }
					row.Selected(isSel).AccessSelected(isSel).Style(
						style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(style.Palette.SurfacePressed)),
						style.When(isSel, style.Of(style.Background(t.Color.AccentSelection), style.TextColor(t.Color.FgPrimary))),
					).OnClick(func() { selectRow(); s.clicked, s.pendingClick = true, true; notifyActiveView() }).
						OnFocus(func(f bool) {
							if f {
								selectRow()
								pendingRow = row
								clearGutter(row)
							}
						}).OnShortcut(0, ui.KeyEnter, submitRow).OnPointer(func(ev ui.PointerEvent) {
						if ev.Kind == ui.PointerPress && ev.Clicks == 2 && ev.Button == 0 {
							submitRow()
						}
					})
					rows[idx] = row
				}
			}).Style(style.NoShrink(true), style.Width(func() style.Length {
				if sp := specFn(); sp.scrollBoth && sp.contentW > 0 {
					return style.Px(max(sp.contentW, sp.least))
				}
				return style.Fill
			})).Label(label)
			watchChanges(scroll.Y, func(_, _ float32) {
				if pendingRow.Valid() {
					r := pendingRow
					pendingRow = ui.Element{}
					clearGutter(r)
				}
			})
			if i := selectedRow(s, count); i >= 0 {
				rows[i].Ref(&s.focus)
			}
		})
		ui.DynamicOn(func() bool { return s.unboundedVertical || scroll.MaxY() <= 0.5 }, func(sticky bool) {
			design.RenderOverlayScrollbars(host, viewport, design.OverlayScrollbarOptions{
				Key: "tbl-" + label, Scroll: scroll, Vertical: true, Horizontal: true, HitZoneWidth: scrollbarGutter, StickyHorizontal: sticky, SurfaceColor: t.Color.Surface,
			})
		})
		renderBtn := func(key string, left bool) {
			attrs := []style.Attr{style.Position(style.Absolute), style.Top(0), style.Height(func() float32 { return c.Theme().Space(8) }), style.Width(20), style.Align(style.Center), style.Justify(style.Center)}
			attrs = append(attrs, pick(left, style.Left(0), style.Right(func() float32 { return specFn().padR })))
			btn := ui.ButtonBase().Key(key).Style(attrs...).Label(tr(pick(left, "common.scroll_left", "common.scroll_right")))
			btn.Children(func() { drawQuietChevron(left, t.Color.FgSecondary) })
			btn.OnClick(func() {
				curX, curY, maxX, step := ui.Untrack(scroll.X), ui.Untrack(scroll.Y), ui.Untrack(scroll.MaxX), max(float32(120), ui.Untrack(specFn).contentW*0.6)
				scroll.ScrollTo(pick(left, max(0, curX-step), min(maxX, curX+step)), curY, ui.Smooth)
			})
		}
		ui.Show(func() bool { return scroll.Y() <= 1 && specFn().canLeft }, func() { renderBtn("tbl-left-"+label, true) })
		ui.Show(func() bool { return scroll.Y() <= 1 && specFn().canRight }, func() { renderBtn("tbl-right-"+label, false) })
	})
	return viewport
}

func insetTableBox(key string, transition bool, body func()) {
	t, hc := design.TokensOf(), currentPreferences().HighContrast
	box := ui.Box()
	if key != "" {
		box = box.Key(key)
	}
	attrs := []style.Attr{style.Width(style.Fill), style.MinWidth(0), style.Overflow(style.Clip), style.Background(t.Color.Surface), style.Shadow(style.BoxShadow{})}
	if transition {
		attrs = append(attrs, sizeHeightTransition())
	}
	if hc {
		box.Style(append(attrs, style.Radius(t.Radius.Inset))...)
		design.ApplyBorderOverlay(box, 1.5, t.Color.BorderStrong, t.Radius.Inset)
	} else {
		box.Style(append(attrs, style.Radius(t.Radius.None), style.BorderWidth(t.Card.Border, 0, t.Card.Border, 0), style.BorderColor(t.Color.BorderSubtle))...)
	}
	box.Children(func() {
		withContainerWidthHint(max(float32(200), containerWidth(box, 0)-pick(hc, float32(2), float32(0))), body)
	})
}

func numericColumnOf(col ui.TableColumn) ui.TableColumn { col.Align = style.End; return col }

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
	return items[cur*pageSize : min((cur+1)*pageSize, len(items))], cur, totalPages
}

func renderPagerArrows(page *int, totalPages int, prevTip, nextTip string) {
	pageSig := bindSignal(page, false)
	step := func(delta int) {
		if next := pageSig.Peek() + delta; next >= 0 && next < totalPages {
			if page != nil {
				*page = next
			}
			pageSig.Set(next)
			notifyActiveView()
		}
	}
	outlineIconButton(remixicon.ArrowLeft, prevTip).Disabled(func() bool { return totalPages <= 1 || pageSig.Get() == 0 }).OnClick(func() { step(-1) })
	outlineIconButton(remixicon.ArrowRight, nextTip).Disabled(func() bool { return totalPages <= 1 || pageSig.Get() >= totalPages-1 }).OnClick(func() { step(1) })
}

func renderPagerBar(page *int, totalPages int, statusText, prevTip, nextTip string, minHeight float32) {
	t := design.TokensOf()
	attrs := []style.Attr{style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)}
	if minHeight > 0 {
		attrs = append(attrs, style.MinHeight(minHeight))
	}
	design.TooltipGroup(ui.Row().Style(attrs...), func() {
		captionNum(statusText).Style(style.SingleLine(true))
		ui.Box().Style(style.Grow(1))
		renderPagerArrows(page, totalPages, prevTip, nextTip)
	})
}

func searchQueryBox(query *string, placeholder string, width float32) ui.Element {
	box := studioTextBox(query, design.TextBoxOptions{Placeholder: placeholder}).Style(style.Width(width), style.MaxWidth(style.Percent(100)))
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
		Icon: remixicon.FileSearch, Title: tr("common.table.no_match_title"), Description: tr("common.table.no_match_desc"), Surface: emptySunken,
		Action: func() {
			if onClear != nil {
				ghostButton(tr("common.table.clear_filters")).OnClick(onClear)
			}
		},
	})
}

type flexTableCol struct {
	Title string
	Width float32
	Right bool
}

func flexTableHeader(padX, colGap float32, roleRow bool, cols []flexTableCol) {
	t := design.TokensOf()
	row := ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(colGap), style.Padding(t.Space.Inset.NestedY, padX), style.Background(t.Color.Sunken))
	if roleRow {
		row.Role(ui.RoleRow)
	}
	hdr := func(text string) ui.Element {
		el := ui.Text(text).Style(style.FontSize(t.Type.ShellLabel), style.FontWeight(600), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true))
		if roleRow {
			el.Role(ui.RoleColumnHeader)
		}
		design.TooltipIfTruncated(el, text, text, t.Type.ShellLabel, true)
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
	return ui.Text(text).Style(style.FontSize(design.TokensOf().Type.Caption), style.TextColor(design.TokensOf().Color.FgSecondary))
}
func tertiaryCaption(text string) ui.Element {
	return ui.Text(text).Style(style.FontSize(design.TokensOf().Type.Caption), style.TextColor(design.TokensOf().Color.FgTertiary))
}

type kvTreeState struct {
	raw  []byte
	data any
	open map[string]*ui.Signal[bool]
}

func kvview(key string, value any) {
	type kvKey struct{ key string }
	raw, err := json.Marshal(value)
	if err != nil {
		return
	}
	state := pageWindowState(kvKey{key: key}, func() kvTreeState { return kvTreeState{open: map[string]*ui.Signal[bool]{}} })
	if state == nil {
		state = &kvTreeState{open: map[string]*ui.Signal[bool]{}}
	}
	if !bytes.Equal(state.raw, raw) {
		var data any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if dec.Decode(&data) != nil {
			return
		}
		state.raw, state.data = raw, data
	}
	kvVal := func(k string, v any) string {
		if v == nil {
			return tr("common.missing")
		}
		if strings.HasSuffix(k, "_bytes") || k == "bytes" {
			if n, ok := v.(json.Number); ok {
				if sz, err := n.Int64(); err == nil {
					return formatBytes(&sz)
				}
			}
		}
		return fmt.Sprint(v)
	}
	sortedKeys := func(m map[string]any) []string {
		ks := make([]string, 0, len(m))
		for k := range m {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return ks
	}
	var renderChildren func(any, string, int)
	renderNode := func(label string, v any, parent string, depth int) {
		c, t := ui.Current(), design.TokensOf()
		enc, _ := json.Marshal(label)
		p, theme := parent+"/"+string(enc), ui.Untrack(c.Theme)
		indent := t.Space.Inset.ControlY + t.Space.Scale.S4*float32(depth)
		switch v.(type) {
		case map[string]any, []any:
			if state.open == nil {
				state.open = map[string]*ui.Signal[bool]{}
			}
			expSig, ok := state.open[p]
			if !ok {
				expSig = ui.NewSignal(true)
				state.open[p] = expSig
			}
			row := ui.ButtonBase().Key(p).Role(ui.RoleTreeItem).Expanded(expSig).Style(
				style.Width(style.Fill), style.MinHeight(t.Control.SM), style.Gap(t.Space.Rel.Atomic),
				style.Align(style.Center), style.Justify(style.Start), style.Padding(0, t.Space.Inset.NestedY, 0, indent),
				style.Radius(theme.Radius), style.Hover(style.Background(t.Color.SurfaceHover)),
			).OnClick(func() { expSig.Set(!expSig.Peek()) })
			targetDeg := func() float32 { return pick(expSig.Get(), float32(90), float32(0)) }
			row.Children(func() {
				if design.MotionAnimated() {
					k := design.MotionAccordion
					design.FoldArrow(0).Style(ui.LivePose(ui.AnimatedPose{Rotate: ui.AnimateTo(targetDeg, k.Curve(k.Tokens().Duration, design.MotionEaseOut))}))
				} else {
					design.FoldArrow(0).Style(style.Rotate(targetDeg))
				}
				lbl := ui.Text(label).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
				tooltipOnParentIfTruncated(row, lbl, label, t.Type.Caption, 400)
			})
			ui.Show(expSig, func() {
				ui.Column().Style(style.Width(style.Fill), collapseTransition()).Role(ui.RoleGroup).Children(func() { renderChildren(v, p, depth+1) })
			})
		default:
			ui.Row().Key(p).Role(ui.RoleTreeItem).Style(
				style.Width(style.Fill), style.MinHeight(t.Control.SM), style.Gap(t.Space.Rel.Tight),
				style.Align(style.Center), style.Padding(0, t.Space.Inset.NestedY, 0, indent),
				style.Radius(theme.Radius), style.Hover(style.Background(t.Color.SurfaceHover)),
			).Children(func() {
				ui.Box().Style(style.Width(theme.Space(4)), style.Height(theme.Space(4)), style.NoShrink(true)).Role(ui.RoleNone)
				el := ui.Text(label).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MaxWidth(style.Percent(45)), style.MinWidth(0), style.SingleLine(true))
				design.TooltipIfTruncated(el, label, label, t.Type.Caption, false)
				valStr := kvVal(label, v)
				va := []style.Attr{style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0)}
				if strings.HasSuffix(label, "_bytes") || label == "bytes" || hasDigit(valStr) {
					va = append(va, style.FontFeatures("tnum"))
				}
				ui.Text(valStr).Style(va...).Selectable()
			})
		}
	}
	renderChildren = func(data any, parent string, depth int) {
		switch v := data.(type) {
		case map[string]any:
			if len(v) == 0 {
				ui.Text(tr("common.none")).Selectable()
			}
			for _, k := range sortedKeys(v) {
				renderNode(k, v[k], parent, depth)
			}
		case []any:
			if len(v) == 0 {
				ui.Text(tr("common.none")).Selectable()
			}
			for i, item := range v {
				renderNode(fmt.Sprintf("[%d]", i), item, parent, depth)
			}
		default:
			ui.Text(kvVal("", v)).Selectable()
		}
	}
	ui.Column().Key(key).Style(style.Width(style.Fill)).Children(func() {
		if m, ok := state.data.(map[string]any); ok && len(m) > 0 {
			allStr := true
			for _, v := range m {
				if _, ok := v.(string); !ok {
					allStr = false
					break
				}
			}
			if allStr {
				ui.Form(func() {
					for _, k := range sortedKeys(m) {
						ui.Field(k, func() { ui.Text(kvVal(k, m[k])).Selectable() }).Key(k)
					}
				})
				return
			}
		}
		ui.Column().Style(style.Width(style.Fill)).Role(ui.RoleTree).Children(func() { renderChildren(state.data, "", 0) })
	})
}

// --- Shared Table Metric & Formatting Primitives ---

func reportRatioBar(ratio float64, width, height float32, color style.Color) {
	t, r := design.TokensOf(), max(0, min(1, ratio))
	ui.Box().Style(style.Width(width), style.Height(height), style.NoShrink(true)).Draw(func(p *ui.Painter, rect ui.Rect) {
		if rect.W > 0 && rect.H > 0 {
			rad := rect.H / 2
			p.Fill(rect, t.Color.BorderDefault, rad)
			if fw := rect.W * float32(r); fw > 0 {
				p.Fill(ui.Rect{X: rect.X, Y: rect.Y, W: min(rect.W, max(rect.H, fw)), H: rect.H}, color, rad)
			}
		}
	})
}

func reportTruncatedTooltip(el ui.Element, disp, full string, fs float32, w int) {
	design.TooltipIfTruncatedStyled(el, disp, full, design.TooltipStyleOptions{FontSize: fs, FontWeight: w, AlignStart: true, ShowArrow: true})
}

func collapseExclusivityBadge(key, status string) {
	if s := strings.TrimSpace(status); s == core.ExclusivityExclusive || s == core.ExclusivityExternal {
		ui.Box().Key(key).Style(style.NoShrink(true), collapseTransition()).Children(func() { exclusivityBadge(s) })
	}
}

func isElementTextTruncated(el ui.Element, disp, full string, fs float32, w int) bool {
	return design.ElementTextTruncated(el, disp, full, fs, w)
}

func appendTruncatedTip(tips *[]string, el ui.Element, text string, fs float32, w int) {
	if tips != nil && isElementTextTruncated(el, text, text, fs, w) && !slices.Contains(*tips, text) {
		*tips = append(*tips, text)
	}
}

func joinNonEmptyParts(parts ...string) string {
	return strings.Join(nonEmptyStrings(parts...), " · ")
}

func reportQualityDotColor(q core.ReportQuality, ratio float64) style.Color {
	t := design.TokensOf()
	return pick(!q.Complete, t.Color.Active.Solid, pick(ratio < 0.5, t.Color.Warning.Solid, t.Color.Success.Solid))
}

func reportListRunTitle(run core.ReportListRun) string {
	if title := emptyText(run.Title); title != "" {
		return displayValue(title)
	}
	return reportText(run.Model)
}

func reportDistinctModelCount(report core.ReportSummary) int {
	seen := map[string]bool{}
	for _, r := range report.RunSummaries {
		if m := reportListRunTitle(r); m != "" && m != "—" {
			seen[m] = true
		}
	}
	return len(seen)
}

func reportSharedBundleLabel(report core.ReportSummary) (string, bool) {
	if len(report.RunSummaries) == 0 {
		return "", false
	}
	shared := ""
	for _, r := range report.RunSummaries {
		b := strings.TrimSpace(r.BundleLabel)
		if b == "" || (shared != "" && shared != b) {
			return "", false
		}
		shared = b
	}
	return displayValue(shared), true
}

func reportHeadingFor(report core.ReportSummary) string {
	if report.Unreadable {
		return trf("reports.list.unreadable_heading", "id", report.ReportId)
	}
	if len(report.RunSummaries) == 0 {
		return report.ReportId
	}
	primary := reportListRunTitle(report.RunSummaries[0])
	if n := reportDistinctModelCount(report); n > 1 {
		return trf("reports.list.multi_model_heading", "model", primary, "count", n)
	}
	return primary
}

func reportSubheadingFor(report core.ReportSummary) string {
	var parts []string
	if len(report.RunSummaries) <= 1 {
		for _, r := range report.RunSummaries {
			if r.BundleLabel != "" {
				parts = append(parts, displayValue(r.BundleLabel))
				break
			}
		}
	} else if shared, ok := reportSharedBundleLabel(report); ok {
		parts = appendNonEmpty(parts, shared)
	}
	parts = append(parts, trf("reports.list.run_count", "count", len(report.RunIds)))
	if report.ModifiedAt != nil {
		parts = append(parts, trf("reports.list.updated_inline", "time", displayValue(formatTimestamp(*report.ModifiedAt))))
	}
	return joinParts(parts)
}

// renderSpeedTokens renders a tabular "123.4 tok/s" speed cell (used in reports + subrows).
func renderSpeedTokens(val string, weight style.Weight) {
	t := design.TokensOf()
	ui.Row().Style(style.Align(style.Baseline), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		ui.Text(val).Style(style.FontSize(t.Type.Caption), style.FontWeight(weight), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.NoShrink(true), style.SingleLine(true))
		ui.Text("tok/s").Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.NoShrink(true), style.SingleLine(true))
	})
}

// --- Unified Reports Flex Table ---

const reportTableSidebarW float32 = 232

type reportTableLayout struct {
	compact, hasActions                                          bool
	padX, colGap, engineW, passW, throughputW, memoryW, actionsW float32
}

func (s *viewState) reportsTableView() {
	t := design.TokensOf()
	if s.reportsError != nil {
		errorRecoveryBanner(s.reportsError, func() {
			refreshIconButton(tr("reports.list.retry_load"), false).OnClick(func() { s.refreshAction(); notifyActiveView() })
		})
		return
	}
	host := ui.Column().Key("reports-table-host").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(240), style.Gap(t.Space.Rel.Group), sizeHeightTransition())
	loading := !s.loaded || s.hydrating
	showLoading := delayedVisible(host, "reports-table-load", loading)
	host.Children(func() {
		if loading {
			if showLoading {
				design.ApplyMaterial(ui.Row().Key("reports-table-loading").Style(style.Width(style.Fill), style.MinHeight(240), style.Align(style.Center), style.Justify(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Card.Padding)), design.MaterialCard).Children(func() {
					activitySpinner(tr("reports.list.loading"))
					secondaryCaption(tr("reports.list.loading"))
				})
			}
			return
		}
		reports := s.reportSummaries()
		if len(reports) == 0 {
			emptyState(emptyStateOptions{
				Icon: remixicon.FileText, Title: tr("reports.list.empty_title"), Description: tr("reports.list.empty_description"), Surface: emptyCard,
				Action: func() {
					hWrapCenter(t.Space.Rel.Tight, func() {
						primaryButton(tr("shell.nav.new_task")).OnClick(func() { s.newBenchmark(); notifyActiveView() })
						if len(s.sweeps) > 0 {
							outlineButton(tr("reports.action.view_batches")).OnClick(func() { s.reportsTab = reportsTabSweeps; notifyActiveView() })
						}
					}).Style(style.Justify(style.Center))
				},
			})
			return
		}
		lookupCache, sweepByRef, hasSweeps := map[string]sweepRunLookup{}, make(map[string]string, len(reports)), false
		for _, rep := range reports {
			nk := cmp.Or(strings.TrimSpace(rep.NodeID), core.LocalNodeID)
			lu, ok := lookupCache[nk]
			if !ok {
				lu = s.buildSweepRunLookupForNode(nk)
				lookupCache[nk] = lu
			}
			if sid := lu.sweepIDForUnifiedReport(rep); sid != "" {
				sweepByRef[rep.ReportRef], hasSweeps = sid, true
			}
		}
		q := strings.ToLower(strings.TrimSpace(s.reportsUI.query))
		activeFilter, filtered := q != "" || s.reportsUI.sourceFilter != "", reports
		if activeFilter {
			filtered = make([]core.UnifiedReportSummary, 0, len(reports))
			for _, rep := range reports {
				sid := sweepByRef[rep.ReportRef]
				if (s.reportsUI.sourceFilter == "standalone" && sid != "") || (s.reportsUI.sourceFilter == "sweep" && sid == "") {
					continue
				}
				if q != "" {
					parts := []string{rep.ReportId, rep.ReportRef, unifiedReportNodeName(rep), reportHeadingFor(rep.ReportSummary)}
					if sid != "" {
						parts = append(parts, "sweep", sid, sweepShortID(sid), tr("sweep.history.badge"))
					}
					for _, run := range rep.RunSummaries {
						parts = append(parts, run.RunID, run.Model, run.Engine, run.BundleLabel, run.Backend, core.ComputeBackendLabel(run.Backend), emptyText(run.Title))
					}
					if !strings.Contains(strings.ToLower(strings.Join(parts, " ")), q) {
						continue
					}
				}
				filtered = append(filtered, rep)
			}
		}
		collapseReveal("reports-table-toolbar-wrap", len(reports) >= 2 || hasSweeps || activeFilter, 0, func() {
			_ = bindSignal(&s.reportsUI.query, true)
			toolbar := ui.Row().Key("reports-table-toolbar").Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
			fullPH := tr("reports.list.search_placeholder")
			phW := cachedMeasureTextWidth(fullPH, t.Type.Body, 0, false)
			searchW := min(min(float32(300), max(float32(240), float32(math.Ceil(float64(phW)))+28)), max(float32(180), containerWidth(toolbar, 0)-32))
			toolbar.Children(func() {
				searchQueryBox(&s.reportsUI.query, pick(phW+24 > searchW, tr("common.select.search_placeholder"), fullPH), searchW).Label(fullPH)
				if hasSweeps || s.reportsUI.sourceFilter != "" {
					ui.Box().Key("reports-source-filter").Style(style.NoShrink(true), collapseTransition()).Children(func() {
						segmentedControl(tr("reports.list.filter_label"), &s.reportsUI.sourceFilter, []design.NativeSelectOption[string]{
							{Value: "", Label: tr("dashboard.history.filter.all")}, {Value: "standalone", Label: tr("reports.list.filter.standalone")}, {Value: "sweep", Label: tr("sweep.history.badge")},
						})
					})
				}
				ui.Box().Style(style.Grow(1))
				totalTxt := trf("common.table.total_count", "count", len(reports))
				summary := pick(len(filtered) != len(reports), trf("common.table.filtered_count", "filtered", len(filtered), "total", len(reports)), totalTxt)
				countMinW := max(tabularSampleWidth(totalTxt, t.Type.Caption, 400), tabularSampleWidth(trf("common.table.filtered_count", "filtered", len(reports), "total", len(reports)), t.Type.Caption, 400))
				ui.Box().Key("reports-toolbar-count").Style(style.MinWidth(countMinW), style.NoShrink(true), style.Align(style.End), siblingPositionTransition()).Children(func() { captionNum(summary).Style(style.SingleLine(true)) })
				ui.Box().Key("reports-toolbar-clear").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
					outlineIconButton(remixicon.X, tr("common.table.clear_filters")).Disabled(!activeFilter).OnClick(func() { s.reportsUI.query, s.reportsUI.sourceFilter = "", ""; notifyActiveView() })
				})
			})
		})
		ui.Box().Key("reports-table-results-slot").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
			ui.Column().Key("reports-table-results").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(220), sizeHeightTransition()).Children(func() {
				if len(filtered) == 0 {
					tableNoMatchEmptyState(func() { s.reportsUI.query, s.reportsUI.sourceFilter = "", ""; notifyActiveView() })
					return
				}
				multiSource := len(s.nodes.snapshots) > 1 || s.hasCachedRemoteReports()
				responsiveHost(func(w float32) {
					layout := computeReportTableLayout(reports, sweepByRef, w)
					design.ApplyMaterial(ui.Column().Key("reports-unified-table").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Overflow(style.Clip)), design.MaterialCard).Children(func() {
						if !layout.compact {
							flexTableHeader(layout.padX, layout.colGap, false, []flexTableCol{
								{Title: tr("reports.list.col.model")}, {Title: tr("common.engine"), Width: layout.engineW},
								{Title: tr("reports.metrics.answer_pass"), Width: layout.passW},
								{Title: tr("reports.list.col.throughput"), Width: layout.throughputW, Right: true},
								{Title: tr("common.memory"), Width: layout.memoryW, Right: true},
								{Title: pick(layout.hasActions, tr("reports.list.col.actions"), ""), Width: layout.actionsW, Right: true},
							})
							cardDivider()
						}
						for idx, rep := range filtered {
							if idx > 0 {
								cardDivider()
							}
							s.renderUnifiedReportRow(rep, multiSource, sweepByRef[rep.ReportRef], layout)
						}
					})
				})
			})
		})
	})
}

func computeReportTableLayout(reports []core.UnifiedReportSummary, sweepByRef map[string]string, containerW float32) reportTableLayout {
	t, rem := design.TokensOf(), currentTheme().Rem(1)
	padX, colGap := t.Card.Padding, t.Space.Rel.Tight
	colW := func(minW, mult float32) float32 { return max(minW, float32(math.Round(float64(rem*mult)))) }
	hdrW := func(key string) float32 { return tabularSampleWidth(tr(key), t.Type.ShellLabel, 600) }
	engineW := max(colW(106, 8.2), max(hdrW("common.engine"), tabularSampleWidth("llama-server", t.Type.Caption, 400)+18))
	passW := max(colW(116, 9.2), max(hdrW("reports.metrics.answer_pass"), max(tabularSampleWidth(trf("reports.list.best_inline", "value", "120 / 120"), t.Type.Caption, 600)+14, max(float32(72), tabularSampleWidth("120 / 120", t.Type.Caption, 600))+42)))
	throughputW := max(colW(108, 8.2), max(hdrW("reports.list.col.throughput"), max(tabularSampleWidth(tr("common.metric.output_throughput"), t.Type.ShellLabel, 400), tabularSampleWidth("999.99", t.Type.Caption, 600)+3+tabularSampleWidth("tok/s", t.Type.ShellLabel, 400))))
	memoryW := max(colW(78, 6.2), max(hdrW("common.memory"), tabularSampleWidth("128.45 GiB", t.Type.Caption, 400)))
	maxActions := 0
	for _, rep := range reports {
		sec := min(2, pick(sweepByRef[rep.ReportRef] != "", 1, 0)+pick(rep.IsRemote && rep.SourceOnline, 2, 0))
		if sweepByRef[rep.ReportRef] != "" && rep.IsRemote && rep.SourceOnline {
			sec = 1
		}
		maxActions = max(maxActions, pick(!rep.Unreadable && len(rep.RunSummaries) > 1, 1, 0)+sec)
	}
	actionsW := pick(maxActions > 0, max(max(float32(56), hdrW("reports.list.col.actions")), float32(maxActions)*squareIconButtonSize()+float32(max(0, maxActions-1))*t.Space.Rel.Tight), t.Space.Scale.S6)
	availW := max(float32(0), pick(containerW > 0, containerW, estimatedContentWidth())-2*padX)
	return reportTableLayout{availW > 0 && availW-(engineW+passW+throughputW+memoryW+actionsW+5*colGap) < 210, maxActions > 0, padX, colGap, engineW, passW, throughputW, memoryW, actionsW}
}

func (s *viewState) renderUnifiedReportRow(rep core.UnifiedReportSummary, multiSource bool, sweepID string, layout reportTableLayout) {
	c, t, report := ui.Current(), design.TokensOf(), rep.ReportSummary
	rowKey, headingText := "unified-report-"+rep.ReportRef, reportHeadingFor(report)
	totalRuns, expanded := len(report.RunSummaries), s.expandedReportCards["unified-report-"+rep.ReportRef]
	canToggle := !report.Unreadable && totalRuns > 1
	exclusivity := pick(rep.IsRemote, rep.Exclusivity, s.reportExclusivity(report.ReportId))
	modelHint := ""
	if !report.Unreadable {
		modelHint = s.modelIconHint(headingText)
		if totalRuns > 0 {
			modelHint += " " + s.modelIconHint(reportText(report.RunSummaries[0].Model))
		}
	}
	allDecode := totalRuns > 0 && !slices.ContainsFunc(report.RunSummaries, func(r core.ReportListRun) bool { return r.DecodeTPS == nil })
	speedLabel, engines, firstEng, backend, ctxText := tr(pick(allDecode, "speed.metric.decode", "common.metric.output_throughput")), map[string]bool{}, "", "", ""
	if bs := reportSummaryBackends(report); len(bs) == 1 {
		backend = core.ComputeBackendLabel(bs[0])
	}
	if totalRuns == 1 && report.RunSummaries[0].ContextSize != nil && *report.RunSummaries[0].ContextSize > 0 {
		ctxText = formatContextTokens(*report.RunSummaries[0].ContextSize)
	}
	var bestPass, bestSpeed, maxMem float64 = -1, -1, -1
	var passText, speedVal, memText string
	var hasPass, hasSpeed, hasMem bool
	passDot := t.Color.BorderStrong
	for _, run := range report.RunSummaries {
		if eng := strings.TrimSpace(run.Engine); eng != "" {
			if firstEng == "" {
				firstEng = eng
			}
			engines[eng] = true
		}
		if run.Quality.Numerator != nil && run.Quality.Denominator != nil && *run.Quality.Denominator > 0 {
			if ratio := float64(*run.Quality.Numerator) / float64(*run.Quality.Denominator); !hasPass || ratio > bestPass {
				hasPass, bestPass, passText, passDot = true, ratio, reportRate(run.Quality.StudioCounts), reportQualityDotColor(run.Quality, ratio)
			}
		}
		if sp := pick(allDecode, run.DecodeTPS, run.OutputTPS); sp != nil && (!hasSpeed || *sp > bestSpeed) {
			hasSpeed, bestSpeed, speedVal = true, *sp, reportDecimal(*sp)
		}
		if run.PeakRSSBytes != nil && (!hasMem || *run.PeakRSSBytes > maxMem) {
			hasMem, maxMem, memText = true, *run.PeakRSSBytes, fmt.Sprintf("%.2f GiB", *run.PeakRSSBytes/(1<<30))
		}
	}
	engCount, passLabel := len(engines), pick(totalRuns != 1, trf("reports.list.best_inline", "value", passText), passText)
	var extraActions func()
	if sweepID != "" || (rep.IsRemote && rep.SourceOnline) {
		var items []moreMenuItem
		if sweepID != "" {
			items = append(items, moreMenuItem{Label: tr("sweep.history.open_batch"), Icon: remixicon.SlidersHorizontal, OnClick: func() { s.openSweepFromReports(sweepID, "") }})
		}
		if rep.IsRemote && rep.SourceOnline {
			items = append(items,
				moreMenuItem{Label: tr("nodes.reports.resume"), Icon: remixicon.Play, Disabled: s.busy || !rep.CanResume, OnClick: func() { s.runRemoteReport(rep, "resume") }},
				moreMenuItem{Label: tr("nodes.reports.rerun"), Icon: remixicon.RotateCw, Disabled: s.busy || !rep.CanRerun, OnClick: func() { s.runRemoteReport(rep, "rerun") }},
			)
		}
		if len(items) > 2 {
			extraActions = func() {
				moreMenuButton(moreMenuOptions{ID: "report-row-" + rep.ReportRef, Items: items}).Style(style.AlignSelf(style.Center))
			}
		} else {
			extraActions = func() {
				if sweepID != "" {
					outlineIconButton(remixicon.SlidersHorizontal, tr("sweep.history.open_batch")).Style(style.AlignSelf(style.Center)).Label(trf("reports.list.open_batch_aria", "id", report.ReportId)).OnClick(func() { s.openSweepFromReports(sweepID, ""); notifyActiveView() })
				}
				if rep.IsRemote && rep.SourceOnline {
					outlineIconButton(remixicon.Play, tr("nodes.reports.resume")).Style(style.AlignSelf(style.Center)).Disabled(s.busy || !rep.CanResume).OnClick(func() { s.runRemoteReport(rep, "resume"); notifyActiveView() })
					outlineIconButton(remixicon.RotateCw, tr("nodes.reports.rerun")).Style(style.AlignSelf(style.Center)).Disabled(s.busy || !rep.CanRerun).OnClick(func() { s.runRemoteReport(rep, "rerun"); notifyActiveView() })
				}
			}
		}
	}
	ui.Column().Key(rowKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(pick(layout.compact, style.Start, style.Center)), style.Gap(layout.colGap), style.Padding(t.Space.Inset.NestedX, layout.padX), style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed))).Children(func() {
			var mainBtn ui.Element
			if layout.compact {
				mainBtn = ui.Column().Key("open-"+rowKey).Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic))
			} else {
				mainBtn = ui.Row().Key("open-"+rowKey).Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(layout.colGap))
			}
			mainBtn.Role(ui.RoleButton).Focusable().Label(trf("reports.list.open_aria", "id", report.ReportId)).OnClick(func() { s.openReport(rep.ReportRef); notifyActiveView() }).Children(func() {
				distinctModels := pick(report.Unreadable, 0, reportDistinctModelCount(report))
				ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
					if report.Unreadable {
						ui.Box().Style(style.Width(30), style.Height(30), style.Radius(t.Radius.SM), style.NoShrink(true), style.Background(t.Color.Danger.SubtleBg), style.BorderWidth(1), style.BorderColor(t.Color.Danger.Border), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
							design.Icon(remixicon.CircleAlert).Style(style.Width(15), style.Height(15), style.TextColor(semanticAccentColor(t.Color.Danger)))
						})
					} else {
						modelIconBox(modelHint, 30, t.Radius.SM)
					}
					vGrow(t.Space.Rel.Atomic, func() {
						hWrapCenter(t.Space.Rel.Tight, func() {
							titleStr := headingText
							if distinctModels > 1 && totalRuns > 0 {
								titleStr = reportListRunTitle(report.RunSummaries[0])
							}
							design.TooltipIfTruncated(ui.Text(titleStr).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle(), titleStr, headingText, t.Type.Body, true)
							if distinctModels > 1 {
								smBadge(trf("common.models_count", "count", distinctModels), design.StateNeutral, badgeSoft)
							}
							if sweepID != "" {
								smBadge(tr("sweep.history.badge"), design.StateInfo, badgeOutline)
							}
							if !report.Unreadable && exclusivity == core.ExclusivityExternal {
								smBadge(tr("reports.exclusivity.external"), design.StateWarning, badgeSoft)
							}
						}).Style(style.Width(style.Fill), style.MinWidth(0))
						if report.Unreadable {
							msg := tr("reports.list.unreadable_body")
							design.TooltipIfTruncated(ui.Text(msg).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.Danger.Fg), style.MinWidth(0), style.SingleLine(true)), msg, msg, t.Type.Caption, false)
						} else {
							renderReportRowMetaLine(report, rep.IsRemote || multiSource, rep.IsRemote, unifiedReportNodeName(rep), rep.SourceOnline, rep.VerifiedFromRaw, exclusivity)
							if totalRuns == 1 {
								if osOps := osOpsBreakdownFromCategories(report.RunSummaries[0].Categories); osOps.Any {
									renderOSOpsInlineStrip(osOps, true)
								}
							}
						}
					})
				})
				if !report.Unreadable {
					if layout.compact {
						engSummary := joinNonEmptyParts(pick(engCount > 1, trf("reports.list.engines_count", "count", engCount), firstEng), backend, pick(engCount > 1, "", ctxText))
						if engSummary != "" || hasPass || hasSpeed || hasMem {
							ui.Box().Style(style.Width(style.Fill), style.PaddingStart(t.Space.Scale.S10)).Children(func() {
								hWrapCenter(t.Space.Rel.Group, func() {
									if engSummary != "" {
										hCenter(t.Space.Rel.Atomic, func() {
											if engCount <= 1 && firstEng != "" {
												renderBrandEngineIcon(firstEng, 11, t.Color.FgSecondary)
											}
											reportTruncatedTooltip(captionNum(engSummary).Style(style.MinWidth(0), style.SingleLine(true)), engSummary, engSummary, t.Type.Caption, 400)
										}).Style(style.MinWidth(0))
									}
									if hasPass {
										hCenter(t.Space.Rel.Atomic, func() {
											ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.NoShrink(true), style.Background(passDot))
											ui.Text(passLabel).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.NoShrink(true), style.SingleLine(true))
											reportRatioBar(bestPass, 44, 4, passDot)
										})
									}
									if hasSpeed {
										ui.Row().Style(style.Align(style.Baseline), style.Gap(t.Space.Rel.Atomic)).Label(speedLabel + " " + speedVal + " tok/s").Children(func() {
											renderSpeedTokens(speedVal, 600)
											ui.Text(speedLabel).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.NoShrink(true), style.SingleLine(true))
										})
									}
									if hasMem {
										captionNum(memText).Style(style.SingleLine(true))
									}
								}).Style(style.Width(style.Fill), style.Padding(t.Space.Inset.ControlY, 0, 0, 0))
							})
						}
					} else {
						ui.Column().Style(style.Width(layout.engineW), style.NoShrink(true), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
							switch {
							case engCount > 1:
								et := trf("reports.list.engines_count", "count", engCount)
								reportTruncatedTooltip(ui.Text(et).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)), et, et, t.Type.Caption, 400)
								if backend != "" {
									truncText(backend, t.Type.ShellLabel, 400, t.Color.FgTertiary, false)
								}
							case firstEng != "":
								hCenter(t.Space.Rel.Atomic, func() {
									renderBrandEngineIcon(firstEng, 12, t.Color.FgSecondary)
									reportTruncatedTooltip(ui.Text(firstEng).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle(), firstEng, firstEng, t.Type.Caption, 400)
								}).Style(style.Width(style.Fill), style.MinWidth(0))
								if sub := joinNonEmptyParts(backend, ctxText); sub != "" {
									truncTextMiddle(sub, t.Type.ShellLabel, 400, t.Color.FgTertiary, true)
								}
							case backend != "":
								truncText(backend, t.Type.Caption, 400, t.Color.FgSecondary, false)
								if ctxText != "" {
									truncText(ctxText, t.Type.ShellLabel, 400, t.Color.FgTertiary, true)
								}
							case ctxText != "":
								captionNum(ctxText).Style(style.MinWidth(0), style.SingleLine(true))
							default:
								tertiaryCaption("—")
							}
						})
						ui.Column().Style(style.Width(layout.passW), style.NoShrink(true), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
							if !hasPass {
								tertiaryCaption("—")
								return
							}
							hCenter(t.Space.Rel.Atomic, func() {
								ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.NoShrink(true), style.Background(passDot))
								ui.Text(passLabel).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.NoShrink(true), style.SingleLine(true))
							}).Style(style.Width(style.Fill))
							reportRatioBar(bestPass, min(layout.passW-16, 88), 4, passDot)
						})
						speedCol := ui.Column().Style(style.Width(layout.throughputW), style.NoShrink(true), style.MinWidth(0), style.Align(style.End), style.Gap(t.Space.Rel.Atomic))
						if hasSpeed {
							speedCol.Label(speedLabel + " " + speedVal + " tok/s")
						}
						speedCol.Children(func() {
							if !hasSpeed {
								tertiaryCaption("—")
								return
							}
							renderSpeedTokens(speedVal, 600)
							truncText(speedLabel, t.Type.ShellLabel, 400, t.Color.FgTertiary, false).Style(style.MaxWidth(layout.throughputW))
						})
						ui.Row().Style(style.Width(layout.memoryW), style.NoShrink(true), style.MinWidth(0), style.Justify(style.End)).Children(func() {
							if hasMem {
								captionNum(memText).Style(style.NoShrink(true), style.SingleLine(true))
							} else {
								tertiaryCaption("—")
							}
						})
					}
				}
			})
			hasRowActions := extraActions != nil || canToggle
			if hasRowActions || !layout.compact {
				aa := []style.Attr{style.NoShrink(true), style.Justify(style.End), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)}
				if !layout.compact {
					aa = append(aa, style.Width(layout.actionsW))
				}
				design.TooltipGroup(ui.Row().Style(aa...), func() {
					if extraActions != nil {
						extraActions()
					}
					if canToggle {
						tLbl, tIcon := pick(expanded, tr("reports.list.collapse_runs"), trf("reports.list.expand_runs", "count", totalRuns)), pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown)
						btn := outlineIconButton(tIcon, tLbl)
						if expanded && !c.Preferences().HighContrast {
							btn = studioSquareIconButton(tIcon, tLbl, design.TactileLightTintedTokens(t.Color.AccentSelection, t.Color.AccentSelection, t.Color.SurfacePressed, t.Color.Accent.Alpha(.38), t.Color.Accent.Alpha(.55), t.Color.Accent.Alpha(.65), t.Color.Accent, c.Theme().Dark))
						}
						btn.Style(style.AlignSelf(style.Center)).Expanded(expanded).OnClick(func() { setMap(&s.expandedReportCards, rowKey, !expanded); notifyActiveView() })
					}
					if !hasRowActions {
						design.Icon(remixicon.ChevronRight).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
					}
				})
			}
		})
		if canToggle {
			s.renderReportExpandedSubRows(rowKey, rep.ReportRef, report, allDecode, expanded, layout)
		}
	})
}

func renderReportRowMetaLine(report core.ReportSummary, showSource, isRemote bool, sourceName string, sourceOnline, verifiedFromRaw bool, exclusivity string) {
	c, t := ui.Current(), design.TokensOf()
	fullBundle, runCountText := "", ""
	if len(report.RunSummaries) <= 1 {
		for _, r := range report.RunSummaries {
			if r.BundleLabel != "" {
				fullBundle = displayValue(r.BundleLabel)
				break
			}
		}
	} else {
		if shared, ok := reportSharedBundleLabel(report); ok {
			fullBundle = shared
		}
		runCountText = trf("reports.list.run_count", "count", len(report.RunIds))
	}
	bundleLabel := strings.TrimSpace(fullBundle)
	if head, _, ok := strings.Cut(bundleLabel, " · "); ok && strings.TrimSpace(head) != "" {
		bundleLabel = strings.TrimSpace(head)
	}
	var shortTS, fullTS string
	if report.ModifiedAt != nil {
		if trimmed := strings.TrimSpace(*report.ModifiedAt); trimmed != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, trimmed); err != nil {
				shortTS, fullTS = displayValue(trimmed), displayValue(trimmed)
			} else {
				loc := parsed.Local()
				shortTS, fullTS = loc.Format(pick(loc.Year() == time.Now().Year(), "01-02 15:04", "2006-01-02")), loc.Format("2006-01-02 15:04:05")
			}
		}
	}
	showExcl := exclusivity == core.ExclusivityExclusive
	if !showSource && !showExcl && bundleLabel == "" && runCountText == "" && shortTS == "" {
		return
	}
	hWrapCenter(t.Space.Rel.Atomic, func() {
		hasPrev := false
		emit := func(fn func()) {
			if hasPrev {
				hCenter(t.Space.Rel.Atomic, func() { tertiaryCaption("·").Style(style.NoShrink(true), style.SingleLine(true)); fn() }).Style(style.MinWidth(0))
			} else {
				fn()
			}
			hasPrev = true
		}
		if showSource && sourceName != "" {
			emit(func() {
				maxW := c.Theme().Rem(11)
				if !isRemote {
					reportTruncatedTooltip(ui.Text(sourceName).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.TextColor(t.Color.FgSecondary), style.MaxWidth(maxW), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle(), sourceName, sourceName, t.Type.Caption, 500)
					return
				}
				tips := []string{trf("nodes.reports.remote", "node", sourceName), tr(pick(verifiedFromRaw, "nodes.reports.verified", "nodes.reports.unverified"))}
				if !sourceOnline {
					tips = append(tips, tr("nodes.reports.offline"))
				}
				cluster := ui.Row().Style(style.MinWidth(0), style.Shrink(1), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic))
				cluster.Children(func() {
					ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.NoShrink(true), pick(sourceOnline, style.Background(t.Color.Success.Solid), style.Of(style.BorderWidth(1.25), style.BorderColor(t.Color.FgTertiary))))
					ui.Text(sourceName).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.TextColor(t.Color.FgSecondary), style.MaxWidth(maxW), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle()
					design.Icon(pick(verifiedFromRaw, remixicon.CircleCheck, remixicon.Info)).Style(style.Width(12), style.Height(12), style.NoShrink(true), style.TextColor(pick(verifiedFromRaw, semanticAccentColor(t.Color.Success), t.Color.FgTertiary))).Role(ui.RoleNone)
				})
				design.Tooltip(cluster, strings.Join(tips, " · "))
			})
		}
		if showExcl {
			emit(func() {
				ui.Text(tr("reports.exclusivity.exclusive")).Style(style.FontSize(t.Type.Caption), style.TextColor(semanticAccentColor(t.Color.Success)), style.NoShrink(true), style.SingleLine(true))
			})
		}
		if bundleLabel != "" {
			emit(func() {
				reportTruncatedTooltip(secondaryCaption(bundleLabel).Style(style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle(), bundleLabel, fullBundle, t.Type.Caption, 400)
			})
		}
		if runCountText != "" {
			emit(func() { captionNum(runCountText).Style(style.NoShrink(true), style.SingleLine(true)) })
		}
		if shortTS != "" {
			emit(func() {
				el := mutedNum(shortTS).Style(style.NoShrink(true), style.SingleLine(true))
				if fullTS != "" && fullTS != shortTS {
					design.Tooltip(el, fullTS)
				}
			})
		}
	}).Style(style.Width(style.Fill), style.MinWidth(0))
}

func (s *viewState) renderReportExpandedSubRows(rowKey, reportRef string, report core.ReportSummary, allDecode, expanded bool, layout reportTableLayout) {
	t, totalRuns, multiBackend := design.TokensOf(), len(report.RunSummaries), len(reportSummaryBackends(report)) > 1
	_, sharedBundle := reportSharedBundleLabel(report)
	seenCtx := map[int64]bool{}
	for _, r := range report.RunSummaries {
		if r.ContextSize != nil && *r.ContextSize > 0 {
			seenCtx[*r.ContextSize] = true
		}
	}
	multiCtx, headingText := len(seenCtx) > 1, reportHeadingFor(report)
	collapseReveal(rowKey+"-extra-runs", expanded, 0, func() {
		guideX, guideColor, rtl, leftPad := layout.padX+14, t.Color.BorderDefault, ui.Current().Direction() == ui.RightToLeft, layout.padX+t.Space.Scale.S9
		numMinW := max(float32(26), tabularSampleWidth(fmt.Sprintf("#%d", max(100, totalRuns)), t.Type.Caption, 400))
		ui.Column().Style(style.Width(style.Fill), style.Background(t.Color.Sunken)).Children(func() {
			cardDivider()
			for idx, run := range report.RunSummaries {
				runIdx, r := idx, run
				if runIdx > 0 {
					ui.Box().Style(style.Width(style.Fill), style.PaddingEnd(layout.padX), style.PaddingStart(leftPad)).Draw(func(p *ui.Painter, rect ui.Rect) {
						if rect.H > 0 {
							p.Fill(ui.Rect{X: pick(rtl, rect.X+rect.W-guideX-2, rect.X+guideX), Y: rect.Y, W: 2, H: rect.H}, guideColor, 0)
						}
					}).Children(func() { cardDivider() })
				}
				var pref []string
				if r.Model != "" && (totalRuns > 1 || reportText(r.Model) != headingText) {
					pref = append(pref, reportListRunTitle(r))
				}
				pref = appendNonEmpty(pref, r.Engine)
				if r.ContextSize != nil && *r.ContextSize > 0 && multiCtx {
					pref = append(pref, formatContextTokens(*r.ContextSize))
				}
				if !sharedBundle && r.BundleLabel != "" {
					pref = append(pref, displayValue(r.BundleLabel))
				}
				pfx := pick(len(pref) > 0, strings.Join(pref, " · ")+" · ", "")
				rowLine := pfx + tr("reports.list.pass_unrecorded")
				if r.Quality.Numerator != nil && r.Quality.Denominator != nil {
					rowLine = pfx + trf("reports.list.pass_rate", "rate", reportRate(r.Quality.StudioCounts))
					if !r.Quality.Complete {
						rowLine = trf("reports.list.pass_rate_partial", "line", rowLine)
					}
				}
				hasRatio := r.Quality.Numerator != nil && r.Quality.Denominator != nil && *r.Quality.Denominator > 0
				ratio, dotColor := 0.0, t.Color.BorderStrong
				if hasRatio {
					ratio = float64(*r.Quality.Numerator) / float64(*r.Quality.Denominator)
					dotColor = reportQualityDotColor(r.Quality, ratio)
				}
				engMeta := strings.TrimSpace(r.Engine)
				if engMeta == "" && !multiBackend {
					engMeta = core.ComputeBackendLabel(r.Backend)
				}
				if r.ContextSize != nil && *r.ContextSize > 0 {
					engMeta = joinNonEmptyParts(engMeta, formatContextTokens(*r.ContextSize))
				}
				speed, title, osOps := pick(allDecode, r.DecodeTPS, r.OutputTPS), reportListRunTitle(r), osOpsBreakdownFromCategories(r.Categories)
				var row ui.Element
				if layout.compact {
					row = ui.Column().Key(fmt.Sprintf("%s-run-%d", rowKey, runIdx)).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.PaddingY(t.Space.Inset.NestedY), style.PaddingEnd(layout.padX), style.PaddingStart(leftPad))
				} else {
					row = ui.Row().Key(fmt.Sprintf("%s-run-%d", rowKey, runIdx)).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(layout.colGap), style.PaddingY(t.Space.Inset.NestedY), style.PaddingEnd(layout.padX), style.PaddingStart(leftPad))
				}
				row.Role(ui.RoleButton).Focusable().Label(rowLine).OnClick(func() { s.openReportAtRun(reportRef, runIdx); notifyActiveView() })
				applyHoverPressBg(row, style.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
				row.Draw(func(p *ui.Painter, rect ui.Rect) {
					y0, h := rect.Y+pick(runIdx == 0, float32(6), float32(0)), rect.H-pick(runIdx == 0, float32(6), float32(0))-pick(runIdx == totalRuns-1, float32(6), float32(0))
					if h > 0 {
						p.Fill(ui.Rect{X: pick(rtl, rect.X+rect.W-guideX-2, rect.X+guideX), Y: y0, W: 2, H: h}, guideColor, 1)
					}
				})
				row.Children(func() {
					if layout.compact {
						hCenter(t.Space.Rel.Tight, func() {
							mutedNum(fmt.Sprintf("#%d", runIdx+1)).Style(style.MinWidth(numMinW), style.NoShrink(true), style.SingleLine(true))
							tooltipOnParentIfTruncated(row, ui.Text(title).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle(), title, t.Type.Caption, 500)
							design.Icon(remixicon.ChevronRight).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgTertiary), style.NoShrink(true)).Role(ui.RoleNone)
						}).Style(style.Width(style.Fill), style.MinWidth(0))
						hWrapCenter(t.Space.Rel.Tight, func() {
							if multiBackend {
								computeBackendBadge(r.Backend)
							}
							if engMeta != "" {
								captionNum(engMeta).Style(style.MinWidth(0), style.SingleLine(true))
							}
							if hasRatio {
								hCenter(t.Space.Rel.Atomic, func() {
									ui.Box().Style(style.Width(5), style.Height(5), style.Radius(t.Radius.Full), style.NoShrink(true), style.Background(dotColor))
									ui.Text(reportRate(r.Quality.StudioCounts)).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.NoShrink(true), style.SingleLine(true))
								})
							}
							if speed != nil {
								renderSpeedTokens(reportDecimal(*speed), 500)
							}
							if r.PeakRSSBytes != nil {
								captionNum(fmt.Sprintf("%.2f GiB", *r.PeakRSSBytes/(1<<30))).Style(style.NoShrink(true), style.SingleLine(true))
							}
						}).Style(style.Width(style.Fill), style.PaddingStart(t.Space.Scale.S7))
						if osOps.Any {
							ui.Box().Style(style.Width(style.Fill), style.PaddingStart(t.Space.Scale.S7)).Children(func() { renderOSOpsInlineStrip(osOps, true) })
						}
						return
					}
					titleRow := func(grow bool) {
						ui.Row().Style(style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), pick(grow, style.Grow(1), style.Width(style.Fill))).Children(func() {
							mutedNum(fmt.Sprintf("#%d", runIdx+1)).Style(style.MinWidth(numMinW), style.NoShrink(true), style.SingleLine(true))
							tooltipOnParentIfTruncated(row, ui.Text(title).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle(), title, t.Type.Caption, 500)
						})
					}
					if osOps.Any {
						vGrow(t.Space.Rel.Atomic, func() {
							titleRow(false)
							ui.Box().Style(style.Width(style.Fill), style.PaddingStart(t.Space.Scale.S7)).Children(func() { renderOSOpsInlineStrip(osOps, true) })
						})
					} else {
						titleRow(true)
					}
					ui.Row().Style(style.Width(layout.engineW), style.NoShrink(true), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
						if hasBadge := multiBackend && computeBackendBadge(r.Backend); engMeta != "" || !hasBadge {
							el := captionNum(nonEmptyOrMissing(engMeta)).Style(style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle()
							if engMeta != "" {
								tooltipOnParentIfTruncated(row, el, engMeta, t.Type.Caption, 400)
							}
						}
					})
					ui.Row().Style(style.Width(layout.passW), style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
						if !hasRatio {
							tertiaryCaption("—")
							return
						}
						rateW := max(float32(72), tabularSampleWidth("120 / 120", t.Type.Caption, 600))
						ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.NoShrink(true), style.Background(dotColor))
						ui.Text(reportRate(r.Quality.StudioCounts)).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.Width(rateW), style.NoShrink(true), style.SingleLine(true))
						reportRatioBar(ratio, max(20, layout.passW-rateW-18), 4, dotColor)
					})
					ui.Row().Style(style.Width(layout.throughputW), style.NoShrink(true), style.Justify(style.End), style.Align(style.Center)).Children(func() {
						if speed != nil {
							renderSpeedTokens(reportDecimal(*speed), 600)
						} else {
							tertiaryCaption("—")
						}
					})
					ui.Row().Style(style.Width(layout.memoryW), style.NoShrink(true), style.Justify(style.End)).Children(func() {
						if r.PeakRSSBytes != nil {
							captionNum(fmt.Sprintf("%.2f GiB", *r.PeakRSSBytes/(1<<30))).Style(style.SingleLine(true))
						} else {
							tertiaryCaption("—")
						}
					})
					ui.Row().Style(style.Width(layout.actionsW), style.NoShrink(true), style.Justify(style.End), style.PaddingEnd(t.Space.Inset.NestedY)).Children(func() {
						design.Icon(remixicon.ChevronRight).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
					})
				})
			}
		})
	})
}

// --- Unified Sweep Result Flex Table ---

type sweepTableKind int

const (
	sweepTableParams sweepTableKind = iota
	sweepTableRound1
	sweepTableRound2
)

type sweepTableLayout struct {
	compact                                                   bool
	padX, colGap, idxW, statusW, passW, speedW, memW, toggleW float32
}

type sweepTableSectionSpec struct {
	rec      core.SweepRecord
	kind     sweepTableKind
	icon     func() *ui.SVG
	title    string
	items    []core.SweepItem
	promoted []int
	table    *pageTableState
}

func sweepExcludeSummary(it core.SweepItem) string {
	return sweepPlanExcludeDetail(it.Status, it.Reason, it.EstimatedGB, it.AvailableGB)
}

func formatSweepSmokeThresholdPct(rec core.SweepRecord) string {
	return strconv.FormatFloat(math.Round(pick(rec.SmokeMinPassRate > 0, rec.SmokeMinPassRate, core.SweepDefaultSmokeMinPassRate)*1000)/10, 'f', -1, 64)
}

func sweepSmokeSummaryText(rec core.SweepRecord, it core.SweepItem) string {
	threshold := formatSweepSmokeThresholdPct(rec)
	hasMetrics := it.SmokeMetrics != nil && it.SmokeMetrics.Passed != nil && it.SmokeMetrics.Valid != nil && *it.SmokeMetrics.Valid > 0
	if it.Status == core.SweepItemSmokeBlocked {
		if it.SmokeReason == core.SweepSmokeReasonBelowThreshold && hasMetrics {
			return trf("sweep.smoke.reason.below_threshold", "passed", *it.SmokeMetrics.Passed, "valid", *it.SmokeMetrics.Valid, "rate", fmt.Sprintf("%.1f", float64(*it.SmokeMetrics.Passed)*100/float64(*it.SmokeMetrics.Valid)), "threshold", threshold)
		}
		return tr(pick(it.SmokeReason == core.SweepSmokeReasonRunFailed, "sweep.smoke.reason.run_failed", "sweep.smoke.reason.quality_missing"))
	}
	if it.SmokePassed && hasMetrics {
		return trf("sweep.smoke.reason.passed", "passed", *it.SmokeMetrics.Passed, "valid", *it.SmokeMetrics.Valid, "rate", fmt.Sprintf("%.1f", float64(*it.SmokeMetrics.Passed)*100/float64(*it.SmokeMetrics.Valid)), "threshold", threshold)
	}
	return ""
}

func formatSweepPairedFlips(pf *tuning.PairedFlips) string {
	if pf == nil || (pf.NewPass == 0 && pf.NewFail == 0) {
		return ""
	}
	return fmt.Sprintf("+%d / -%d", pf.NewPass, pf.NewFail)
}

func sweepPairedFlipsColor(pf *tuning.PairedFlips) style.Color {
	if pf == nil {
		return design.TokensOf().Color.FgTertiary
	}
	if pf.NewFail > 0 {
		return design.StateScale(pick(pf.NetDelta < 0, design.StateDanger, design.StateWarning)).Fg
	}
	return design.StateScale(design.StateSuccess).Fg
}

func renderSweepTuningBadges(it core.SweepItem) {
	if it.Lossy {
		badge(tr("sweep.result.lossy"), design.StateWarning, badgeOptions{Size: design.SizeSM, Style: badgeOutline})
	}
	if it.ParamMismatchCount > 0 {
		badge(tr("sweep.result.param_mismatch"), design.StateDanger, badgeOptions{Size: design.SizeSM})
	}
	if it.NoiseStatus == tuning.NoisePaused {
		badge(tr("sweep.result.noise_paused"), design.StateDanger, badgeOptions{Size: design.SizeSM})
	} else if it.NoiseStatus == tuning.NoiseNoisy {
		badge(tr("sweep.result.noise_noisy"), design.StateWarning, badgeOptions{Size: design.SizeSM})
	}
}

func sweepStatusWarningFlags(rec core.SweepRecord, it core.SweepItem) []string {
	var flags []string
	if it.Exclusivity == core.ExclusivityExternal {
		flags = append(flags, tr("sweep.result.interfered"))
	}
	if it.Lossy {
		flags = append(flags, tr("sweep.result.lossy"))
	}
	if it.ParamMismatchCount > 0 {
		flags = append(flags, tr("sweep.result.param_mismatch"))
	}
	if it.NoiseStatus == tuning.NoisePaused {
		flags = append(flags, tr("sweep.result.noise_paused"))
	} else if it.NoiseStatus == tuning.NoiseNoisy {
		flags = append(flags, tr("sweep.result.noise_noisy"))
	}
	if core.SweepUnranked(it, core.SweepDisplayMetric(rec)) {
		flags = append(flags, tr("sweep.result.unranked"))
	} else if sweepBelowFloor(rec, it) {
		flags = append(flags, tr("sweep.result.below_floor"))
	}
	return flags
}

func (s *viewState) computeSweepTableLayout() sweepTableLayout {
	c, t := ui.Current(), design.TokensOf()
	padX, colGap, rem, badgeFont := t.Card.Padding, t.Space.Rel.Tight, c.Theme().Rem(1), c.Theme().Rem(.86)
	roundW := func(floor, mult float32) float32 { return max(floor, float32(math.Round(float64(rem*mult)))) }
	idxW := max(roundW(42, 3.4), tabularSampleWidth("#999", t.Type.Caption, 700)+18)
	var maxSt float32
	for _, st := range []string{core.SweepItemRunning, core.SweepItemDone, core.SweepItemFailed, core.SweepItemExcluded, core.SweepItemSkipped, core.SweepItemSmokeBlocked, core.SweepItemPending} {
		maxSt = max(maxSt, tabularSampleWidth(sweepItemStatusLabelFor(st), badgeFont, 400))
	}
	statusW := max(roundW(96, 7.6), maxSt+max(t.Space.Rel.Tight*2+6, 12+t.Space.Rel.Atomic+4)+tabularSampleWidth("+9", badgeFont, 400)+t.Space.Inset.MicroX*2+t.Space.Rel.Atomic+2)
	passW := max(roundW(120, 9.6), 20+tabularSampleWidth("100.0%", t.Type.Caption, 600)+tabularSampleWidth("1000/1000", t.Type.ShellLabel, 400))
	speedW := max(roundW(112, 9.0), tabularSampleWidth("1024.00 tok/s", t.Type.Caption, 700)+4)
	memW, toggleW := max(roundW(88, 7.2), tabularSampleWidth("1024.00 GiB", t.Type.Caption, 400)+4), float32(28)
	availW := c.Size().Get().Width
	if availW > 0 {
		if s.shell != nil && s.shell.LeftExpanded() {
			availW -= reportTableSidebarW
		}
		availW -= 2*t.Space.Inset.Page + 2*padX
	}
	compact := c.Preferences().TextScale > 1 || (availW > 0 && availW-(idxW+statusW+passW+speedW+memW+toggleW+6*colGap) < 220*fontScaleFactor())
	return sweepTableLayout{compact, padX, colGap, idxW, statusW, passW, speedW, memW, toggleW}
}

func (s *viewState) renderSweepTableSection(spec sweepTableSectionSpec) {
	t, r, layout := design.TokensOf(), s.sweepResultUI(), s.computeSweepTableLayout()
	if spec.table.Selected == nil {
		idx := -1
		spec.table.Selected = &idx
	}
	if spec.table.selectedKey == nil && !r.dismissedAutoExpand[spec.kind] && (spec.rec.Recommendation == nil || spec.rec.Recommendation.Index == nil) && spec.rec.State != core.SweepStateRunning {
		for _, it := range spec.items {
			if it.Status == core.SweepItemFailed {
				spec.table.selectedKey = it.Index
				break
			}
		}
	}
	*spec.table.Selected = -1
	if spec.table.selectedKey != nil {
		for i, it := range spec.items {
			if it.Index == spec.table.selectedKey {
				*spec.table.Selected = i
				break
			}
		}
	}
	idColTitle := pick(spec.kind == sweepTableRound1, tr("common.col.model_engine"), pick(spec.kind == sweepTableRound2, tr("sweep.table.col.combo_params"), tr("sweep.table.col.config")))
	renderPassVal := func(pass sweepPassRateDisplay) {
		ui.Row().Style(style.Align(style.Baseline), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.NoShrink(true), style.AlignSelf(style.Center), style.Background(pass.dot))
			hoverTooltipIfTruncated(ui.Text(pass.primary).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)), pass.primary, pass.primary, t.Type.Caption, 600)
			if pass.counts != "" {
				hoverTooltipIfTruncated(ui.Text(pass.counts).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true)), pass.counts, pass.counts, t.Type.ShellLabel, 400)
			}
		})
	}
	renderSpeed := func(it core.SweepItem, speedStr string, winner bool, normalW int) {
		w, col := normalW, t.Color.FgPrimary
		switch {
		case speedStr == "—":
			col = t.Color.FgTertiary
		case winner:
			w, col = 700, design.StateScale(design.StateSuccess).Fg
		case sweepBelowFloor(spec.rec, it):
			w, col = 600, design.StateScale(design.StateWarning).Fg
		}
		el := ui.Text(speedStr).Style(style.FontSize(t.Type.Caption), style.FontWeight(style.Weight(w)), style.FontFeatures("tnum"), style.TextColor(col), style.MinWidth(0), style.SingleLine(true))
		if speedStr != "—" {
			hoverTooltipIfTruncated(el, speedStr, speedStr, t.Type.Caption, w)
		}
	}
	vStack(t.Space.Rel.Tight, func() {
		hWrap(t.Space.Rel.Tight, func() {
			ui.Row().Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				if spec.icon != nil {
					design.Icon(spec.icon).Style(style.Width(15), style.Height(15), style.TextColor(t.Color.FgSecondary), style.NoShrink(true)).Role(ui.RoleNone)
				}
				design.TooltipIfTruncated(ui.Text(spec.title).Style(style.FontWeight(600), style.FontSize(t.Type.Section), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)), spec.title, spec.title, t.Type.Section, true)
			})
			smBadge(fmt.Sprintf("%d", len(spec.items)), design.StateNeutral, badgeSoft)
			if spec.kind == sweepTableRound1 && len(spec.promoted) > 0 {
				smBadge(trf("sweep.combo.promoted_count", "count", len(spec.promoted)), design.StateSuccess, badgeOutline)
			}
			if layout.compact {
				ui.Spacer()
				ui.Text(sweepSpeedTitleFor(core.SweepDisplayMetric(spec.rec))).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.NoShrink(true), style.SingleLine(true))
			}
		})
		tableCard := design.ApplyMaterial(ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Overflow(style.Clip)), design.MaterialCard)
		if !layout.compact {
			tableCard.Role(ui.RoleTable).Label(spec.title)
		}
		rowEls := make([]ui.Element, len(spec.items))
		tableCard.Children(func() {
			if !layout.compact {
				flexTableHeader(layout.padX, layout.colGap, true, []flexTableCol{
					{Title: "#", Width: layout.idxW}, {Title: idColTitle}, {Title: tr("common.status"), Width: layout.statusW},
					{Title: tr("common.metric.pass_rate"), Width: layout.passW},
					{Title: sweepSpeedTitleFor(core.SweepDisplayMetric(spec.rec)), Width: layout.speedW, Right: true},
					{Title: tr("sweep.table.col.peak_memory"), Width: layout.memW, Right: true}, {Width: layout.toggleW},
				})
				cardDivider()
			}
			for i, item := range spec.items {
				rowIdx, it := i, item
				if rowIdx > 0 {
					cardDivider()
				}
				selected, winner, excluded := *spec.table.Selected == rowIdx, sweepIsRecommendedItem(spec.rec, it.Index), it.Status == core.SweepItemExcluded
				vStack(0, func() {
					restBg := pick(selected, t.Color.AccentSelection, pick(winner, design.StateScale(design.StateSuccess).SubtleBg.Alpha(.38), pick(it.Status == core.SweepItemRunning, t.Color.Active.SubtleBg.Alpha(.32), style.Transparent)))
					rowAttrs := []style.Attr{
						style.Width(style.Fill), style.MinHeight(max(float32(48), captionLineHeight()+28)),
						style.Align(pick(layout.compact, style.Start, style.Center)), style.Gap(layout.colGap),
						style.Padding(t.Space.Inset.NestedX, layout.padX), sizeHeightTransition(), style.Background(restBg), style.Pressed(style.Background(t.Color.SurfacePressed)),
					}
					if !selected {
						rowAttrs = append(rowAttrs, style.Hover(style.Background(t.Color.SurfaceHover)))
					}
					ui.Row().Style(rowAttrs...).Children(func() {
						rowKey := fmt.Sprintf("sweep-row-%s-%d", spec.rec.ID, it.Index)
						var mainBtn ui.Element
						if layout.compact {
							mainBtn = ui.Column().Key(rowKey).Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Tight)).Role(ui.RoleButton)
						} else {
							mainBtn = ui.Row().Key(rowKey).Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(layout.colGap)).Role(ui.RoleRow)
						}
						selectRow := func() { *spec.table.Selected, spec.table.selectedKey = rowIdx, it.Index; s.notify() }
						mainBtn.Focusable().Label(fmt.Sprintf("#%d", it.Index+1)).AccessSelected(selected).OnClick(selectRow).OnShortcut(0, ui.KeyEnter, selectRow)
						if selected {
							mainBtn.Ref(&spec.table.focus)
						}
						var rowTips []string
						renderIdx := func(w float32, asCell bool) {
							lbl, sc := fmt.Sprintf("#%d", it.Index+1), design.StateScale(design.StateSuccess)
							a := []style.Attr{style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.NoShrink(true)}
							if w > 0 {
								a = append(a, style.Width(w))
							}
							box := ui.Row().Style(a...)
							if asCell {
								box.Role(ui.RoleCell)
							}
							box.Children(func() {
								ui.Box().Style(style.Width(11), style.Height(11), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
									if winner {
										design.Icon(remixicon.Star).Style(style.Width(11), style.Height(11), style.TextColor(sc.Fg)).Role(ui.RoleNone)
									}
								})
								ui.Box().Style(style.MinWidth(boldStableWidth(lbl, t.Type.Caption)), style.NoShrink(true)).Children(func() {
									ui.Text(lbl).Style(style.FontWeight(pick(winner, style.Bold, style.Weight(400))), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(pick(winner, sc.Fg, pick(excluded, t.Color.FgTertiary, t.Color.FgSecondary))), style.SingleLine(true))
								})
							})
						}
						renderStatus := func(w float32, asCell bool) {
							a := []style.Attr{style.NoShrink(true), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Align(style.Center), style.Wrap(true)}
							if w > 0 {
								a = append(a, style.Width(w))
							}
							rw := ui.Row().Style(a...)
							if asCell {
								rw.Role(ui.RoleCell)
							}
							rw.Children(func() {
								badge(sweepItemStatusLabelFor(it.Status), sweepItemStateKind(it.Status), badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: spec.rec.State == core.SweepStateRunning && it.Status == core.SweepItemRunning})
								if flags := sweepStatusWarningFlags(spec.rec, it); len(flags) > 0 {
									tip := strings.Join(flags, tr("common.list_separator"))
									if chip := overflowBadgeChip(len(flags), tip); chip.Valid() {
										chip.Label(fmt.Sprintf("+%d · %s", len(flags), tip))
									}
								}
							})
						}
						renderReasons := func() {
							for _, reason := range []string{sweepExcludeSummary(it), pick(it.Status == core.SweepItemSmokeBlocked, sweepSmokeSummaryText(spec.rec, it), "")} {
								if reason != "" {
									appendTruncatedTip(&rowTips, tertiaryCaption(reason).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle(), reason, t.Type.Caption, 400)
								}
							}
						}
						renderIdentity := func(asCell bool) {
							titleFg, subFg := pick(excluded, t.Color.FgTertiary, t.Color.FgPrimary), pick(excluded, t.Color.FgTertiary, t.Color.FgSecondary)
							if spec.kind != sweepTableRound1 && spec.kind != sweepTableRound2 {
								cell := ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic))
								if asCell {
									cell.Role(ui.RoleCell)
								}
								cell.Children(func() {
									hWrap(t.Space.Rel.Tight, func() { renderSweepParamChipsOn(spec.rec, it, excluded, selected) })
									renderReasons()
								})
								return
							}
							cell := ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
							if asCell {
								cell.Role(ui.RoleCell)
							}
							cell.Children(func() {
								modelIconBox(s.modelIconHint(it.Request.Model), 28, t.Radius.SM)
								vGrow(t.Space.Rel.Atomic, func() {
									hRow(t.Space.Rel.Tight, func() {
										appendTruncatedTip(&rowTips, ui.Text(it.Request.Model).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(titleFg), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle(), it.Request.Model, t.Type.Body, 600)
										if spec.kind == sweepTableRound1 && slices.Contains(spec.promoted, it.Index) {
											smBadge(tr("sweep.combo.promoted"), design.StateSuccess, badgeOutline)
										}
									}).Style(style.MinWidth(0))
									if spec.kind == sweepTableRound2 {
										hWrap(t.Space.Rel.Atomic, func() { renderSweepParamChipsOn(spec.rec, it, excluded, selected) })
									}
									isR2 := spec.kind == sweepTableRound2
									iconSz, engSz, engFg := pick(isR2, float32(11), float32(12)), pick(isR2, t.Type.ShellLabel, t.Type.Caption), pick(isR2, t.Color.FgTertiary, subFg)
									hRow(t.Space.Rel.Atomic, func() {
										renderBrandEngineIcon(s.engineIconHint(it.Request.Engine), iconSz, engFg)
										appendTruncatedTip(&rowTips, ui.Text(it.Request.Engine).Style(style.FontSize(engSz), style.TextColor(engFg), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle(), it.Request.Engine, engSz, 400)
									}).Style(style.MinWidth(0))
									renderReasons()
								})
							})
						}
						pass, flips := summarizeSweepPassRate(it.Metrics), formatSweepPairedFlips(it.PairedFlips)
						speedStr, memStr := formatSweepSpeed(it.Metrics, core.SweepDisplayMetric(spec.rec)), formatSweepPeakMemory(it.Metrics)
						mainBtn.Children(func() {
							if layout.compact {
								hRow(layout.colGap, func() { renderIdx(0, false); renderIdentity(false); renderStatus(0, false) }).Style(style.MinWidth(0))
								collapseReveal(fmt.Sprintf("sweep-compact-metrics-%s-%d", spec.rec.ID, it.Index), pass.hasValue || speedStr != "—" || memStr != "—", 0, func() {
									hWrap(t.Space.Rel.Group, func() {
										if pass.hasValue {
											hCenter(t.Space.Rel.Atomic, func() {
												renderPassVal(pass)
												if flips != "" {
													ui.Text(flips).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(sweepPairedFlipsColor(it.PairedFlips)), style.MinWidth(0), style.SingleLine(true))
												}
												if pass.complete {
													reportRatioBar(pass.ratio, 44, 4, pass.dot)
												}
											})
										}
										if speedStr != "—" {
											renderSpeed(it, speedStr, winner, 600)
										}
										if memStr != "—" {
											captionNum(memStr).Style(style.SingleLine(true))
										}
									}).Style(style.MinHeight(captionLineHeight()))
								})
								return
							}
							renderIdx(layout.idxW, true)
							renderIdentity(true)
							renderStatus(layout.statusW, true)
							lineH := captionLineHeight()
							ui.Column().Role(ui.RoleCell).Style(style.Width(layout.passW), style.MinHeight(lineH+8), style.NoShrink(true), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Justify(style.Center)).Children(func() {
								ui.Row().Style(style.MinHeight(lineH), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
									if pass.hasValue {
										renderPassVal(pass)
									} else {
										tertiaryCaption("—").Style(style.SingleLine(true))
									}
								})
								if flips != "" {
									hoverTooltipIfTruncated(ui.Text(flips).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(sweepPairedFlipsColor(it.PairedFlips)), style.MinWidth(0), style.SingleLine(true)), flips, flips, t.Type.ShellLabel, 400)
								}
								ui.Box().Style(style.Width(style.Fill), style.Height(4)).Children(func() {
									if pass.hasValue && pass.complete {
										miniProgressBar(pass.ratio, pass.dot, 92)
									}
								})
							})
							ui.Row().Role(ui.RoleCell).Style(style.Width(layout.speedW), style.NoShrink(true), style.MinWidth(0), style.Justify(style.End), style.Align(style.Center)).Children(func() { renderSpeed(it, speedStr, winner, 500) })
							ui.Row().Role(ui.RoleCell).Style(style.Width(layout.memW), style.NoShrink(true), style.MinWidth(0), style.Justify(style.End), style.Align(style.Center)).Children(func() {
								el := ui.Text(memStr).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(pick(memStr == "—", t.Color.FgTertiary, t.Color.FgSecondary)), style.SingleLine(true))
								if memStr != "—" {
									hoverTooltipIfTruncated(el, memStr, memStr, t.Type.Caption, 400)
								}
							})
						})
						if len(rowTips) > 0 {
							design.Tooltip(mainBtn, strings.Join(rowTips, " · "))
						}
						rowEls[rowIdx] = mainBtn
						toggleBtn := ui.ButtonBase().Key(fmt.Sprintf("sweep-row-toggle-%s-%d", spec.rec.ID, it.Index)).
							Style(style.Width(layout.toggleW), style.Height(layout.toggleW), style.NoShrink(true), style.Radius(t.Radius.Control), style.Align(style.Center), style.Justify(style.Center)).
							Label(trf(pick(selected, "sweep.action.collapse_row", "sweep.action.expand_row"), "index", it.Index+1)).Expanded(selected)
						applyHoverPressBg(toggleBtn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
						toggleBtn.OnClick(func() {
							if *spec.table.Selected == rowIdx {
								*spec.table.Selected, spec.table.selectedKey = -1, nil
								setMap(&r.dismissedAutoExpand, spec.kind, true)
							} else {
								*spec.table.Selected, spec.table.selectedKey = rowIdx, it.Index
							}
							notifyActiveView()
						}).Children(func() {
							design.Icon(pick(selected, remixicon.ChevronUp, remixicon.ChevronDown)).Style(style.Width(14), style.Height(14), style.TextColor(pick(selected, t.Color.FgPrimary, t.Color.FgTertiary))).Role(ui.RoleNone)
						})
					})
					collapseReveal(fmt.Sprintf("sweep-detail-wrap-%s-%d", spec.rec.ID, it.Index), selected, 0, func() {
						s.renderSweepItemDetail(spec.rec, it, r, spec.table, layout)
					})
				}).Key(fmt.Sprintf("sweep-row-wrap-%s-%d", spec.rec.ID, it.Index)).Style(style.MinWidth(0))
			}
		})
		for i, rowEl := range rowEls {
			if !rowEl.Valid() {
				continue
			}
			idx := i
			move := func(j int) {
				if j >= 0 && j < len(rowEls) && rowEls[j].Valid() {
					*spec.table.Selected, spec.table.selectedKey = j, spec.items[j].Index
					rowEls[j].Focus()
					rowEls[j].ScrollIntoView(ui.ScrollIntoViewOptions{})
					notifyActiveView()
				}
			}
			rowEl.OnShortcut(0, ui.KeyUp, func() { move(idx - 1) }).OnShortcut(0, ui.KeyDown, func() { move(idx + 1) }).OnShortcut(0, ui.KeyHome, func() { move(0) }).OnShortcut(0, ui.KeyEnd, func() { move(len(rowEls) - 1) })
		}
	}).Key(fmt.Sprintf("sweep-table-section-%s-%d", spec.rec.ID, spec.kind)).Style(style.MinWidth(0))
}
