package pages

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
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
	emitIf(s.scroll == nil, func() { s.scroll = ui.NewScrollState() })
	return s.scroll
}
func (s *pageTableState) selectedSignal() *ui.Signal[int] {
	emitIf(s.selectedSig == nil, func() {
		init := -1
		emitIf(s.Selected != nil, func() { init = *s.Selected })
		s.selectedSig = ui.NewSignal(init).OwnedWrite()
	})
	return s.selectedSig
}
func (s *pageTableState) Focus() { emitIf(s.focus.Valid(), func() { s.focus.Focus() }) }

type pageTableViewportSpec struct {
	least, winW, winH, effectiveW, contentW, padR, padB, fadeFrac float32
	scrollBoth, canLeft, canRight                                 bool
}

func pageTableMinColWidth(col ui.TableColumn, minFlex float32) float32 {
	w := max(col.MinWidth, minFlex)
	if col.Title != "" {
		w = max(w, cachedMeasureTextWidth(col.Title, design.TokensOf().Type.Body, 600, false)+ui.Untrack(ui.Current().Theme).Space(5)+8+pick(col.Sortable, float32(14), float32(0)))
	}
	return w
}
func pageTable(s *pageTableState, label string, columns []ui.TableColumn, count int, cell func(int, int)) ui.Element {
	s.clicked, s.submitted, s.pendingClick, s.pendingSubmit = s.pendingClick, s.pendingSubmit, false, false
	emitIf(s.Selected == nil, func() { idx := -1; s.Selected = &idx })
	emitIf(s.selectedKey != nil, func() {
		*s.Selected = -1
		for i := range count {
			if s.Key(i) == s.selectedKey {
				*s.Selected = i
				break
			}
		}
	})
	if sig := s.selectedSignal(); sig.Peek() != *s.Selected {
		sig.Set(*s.Selected)
	}
	c, t, scroll := ui.Current(), design.TokensOf(), s.scrollState()
	minFlex, normCols, least, hasFlex := ui.Untrack(c.Theme).Rem(5.5), make([]ui.TableColumn, len(columns)), float32(0), false
	for i, col := range columns {
		if col.Width <= 0 && !col.Fixed {
			col.MinWidth = pageTableMinColWidth(col, minFlex)
			hasFlex = true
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
	if !hasFlex && len(normCols) > 0 {
		// Prevent trailing blank elastic space when every column specifies a fixed width
		// and all columns fit inside a wide layoutDataCanvas.
		promoted := 0
		for i := range normCols {
			col := &normCols[i]
			_, resized := s.layout.Columns.Widths[cmp.Or(col.ID, col.Title)]
			if !col.Fixed && !resized && col.MaxWidth == 0 && col.Width > 0 && col.Align != style.End {
				col.MinWidth = max(col.MinWidth, col.Width)
				col.Width = 0
				promoted++
			}
		}
		if promoted == 0 {
			for i := len(normCols) - 1; i >= 0; i-- {
				col := &normCols[i]
				_, resized := s.layout.Columns.Widths[cmp.Or(col.ID, col.Title)]
				if !col.Fixed && !resized && col.MaxWidth == 0 && col.Width > 0 {
					col.MinWidth = max(col.MinWidth, col.Width)
					col.Width = 0
					break
				}
			}
		}
	}
	host := ui.Box().Style(fillMin0)
	specFn := func() pageTableViewportSpec {
		ws, effW := c.Size().Get(), cmp.Or(host.Size().Get().Width, host.LayoutBounds().W, s.lastViewportW)
		emitIf(s.lastWinW > 0 && s.lastWinW != ws.Width && (effW <= 0 || effW == s.lastViewportW), func() {
			effW = pick(design.HasContainerWidthHint(), estimatedContentWidth(), pick(s.lastViewportW > 0, max(float32(200), s.lastViewportW+(ws.Width-s.lastWinW)), effW))
		})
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
		viewport = design.ScrollView(design.ScrollViewOptions{Axes: design.ScrollVertical}).Style(fillMin0,
			style.Overflow(func() style.OverflowMode { return pick(specFn().scrollBoth, style.ScrollBoth, style.Scroll) }),
			style.Dynamic(func() style.Attr { sp := specFn(); return style.BorderWidth(style.Pad(0, sp.padR, sp.padB, 0)) }),
			style.BorderColor(style.Transparent),
		).TrackScroll(scroll).Scrollbars(false)
		ui.Effect(func() {
			sp := specFn()
			s.lastPadR, s.lastPadB = sp.padR, sp.padB
			if b := viewport.LayoutBounds(); viewport.Size().Get().Width > 0 {
				sz := viewport.Size().Get()
				s.lastViewportW, s.lastWinW, s.lastWinH = sz.Width, sp.winW, sp.winH
				emitIf(sz.Height > 0, func() { s.lastViewportH = sz.Height })
			} else if b.W > 0 {
				s.lastViewportW, s.lastViewportH, s.lastWinW, s.lastWinH = b.W, b.H, sp.winW, sp.winH
			}
			if g, ok := horizontalFadeMaskClearRight(sp.canLeft, sp.canRight, sp.fadeFrac, pick(sp.padR > 0 && sp.effectiveW > 0, sp.padR/max(1, sp.effectiveW), float32(0))); ok {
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
			rows, selSig, pendingRow := make([]ui.Element, count), s.selectedSignal(), ui.Element{}
			design.Table(&s.layout, normCols, func() {
				for i := range count {
					idx, key := i, s.Key(i)
					rowLabel := fmt.Sprint(key)
					emitIf(s.Label != nil, func() { rowLabel = s.Label(idx) })
					isSel := func() bool { return selSig.Get() == idx }
					row := design.TableRow(key, rowLabel, false, func(col int) { cell(idx, col) })
					selectRow := func() { *s.Selected, s.selectedKey = idx, key; selSig.Set(idx); s.focus = row }
					submitRow := notifyClick(func() { selectRow(); s.submitted, s.pendingSubmit = true, true })
					row.AccessSelected(isSel).Style(
						style.Radius(0),
						style.TextColor(t.Color.FgPrimary),
						style.Dynamic(func() style.Attr {
							if isSel() {
								return style.Of(
									style.Background(t.Color.AccentSelection),
									style.Hover(style.Background(t.Color.AccentSelection)),
									style.Pressed(style.Background(t.Color.SurfacePressed)),
								)
							}
							return style.Of(
								style.Background(style.Transparent),
								style.Hover(style.Background(t.Color.SurfaceHover)),
								style.Pressed(style.Background(t.Color.SurfacePressed)),
							)
						}),
					).DrawOver(func(p *ui.Painter, r ui.Rect) {
						if selSig.Peek() == idx && r.H > 0 {
							p.Fill(ui.Rect{X: r.X, Y: r.Y, W: 2, H: r.H}, design.TokensOf().Color.Accent, 0)
						}
					}).OnClick(notifyClick(func() { selectRow(); s.clicked, s.pendingClick = true, true })).
						OnFocus(func(f bool) { emitIf(f, func() { selectRow(); pendingRow = row; clearGutter(row) }) }).
						OnShortcut(0, ui.KeyEnter, submitRow).OnPointer(func(ev ui.PointerEvent) {
						emitIf(ev.Kind == ui.PointerPress && ev.Clicks == 2 && ev.Button == 0, submitRow)
					})
					ui.Effect(func() {
						_ = selSig.Get()
						row.Repaint()
					})
					rows[idx] = row
				}
			}).Style(noShrink, style.Width(func() style.Length {
				sp := specFn()
				return pick(sp.scrollBoth && sp.contentW > 0, style.Px(max(sp.contentW, sp.least)), style.Fill)
			})).Label(label)
			watchChanges(scroll.Y, func(_, _ float32) {
				emitIf(pendingRow.Valid(), func() { r := pendingRow; pendingRow = ui.Element{}; clearGutter(r) })
			})
			emitIf(selectedRow(s, count) >= 0, func() { rows[selectedRow(s, count)].Ref(&s.focus) })
		})
		ui.DynamicOn(func() bool { return s.unboundedVertical || scroll.MaxY() <= 0.5 }, func(sticky bool) {
			design.RenderOverlayScrollbars(host, viewport, design.OverlayScrollbarOptions{Key: "tbl-" + label, Scroll: scroll, Vertical: true, Horizontal: true, HitZoneWidth: scrollbarGutter, StickyHorizontal: sticky, SurfaceColor: t.Color.Surface})
		})
		renderBtn := func(key string, left bool) {
			ui.ButtonBase().Key(key).Style(style.Position(style.Absolute), style.Top(0), style.Height(func() float32 { return c.Theme().Space(8) }),
				style.Width(20), centerXY, pick(left, style.Left(0), style.Right(func() float32 { return specFn().padR }))).Label(tr(pick(left, "common.scroll_left", "common.scroll_right"))).
				Children(func() { drawQuietChevron(left, t.Color.FgSecondary) }).OnClick(func() {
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
	box := ui.Box().Style(fillMin0, style.Overflow(style.Clip), style.Background(t.Color.Surface), style.Shadow(style.BoxShadow{}), styleIf(transition, sizeHeightTransition()))
	emitIf(key != "", func() { box.Key(key) })
	if hc {
		design.ApplyBorderOverlay(box.Style(style.Radius(t.Radius.Inset)), 1.5, t.Color.BorderStrong, t.Radius.Inset)
	} else {
		box.Style(style.Radius(t.Radius.None), style.BorderWidth(t.Card.Border, 0, t.Card.Border, 0), style.BorderColor(t.Color.BorderSubtle))
	}
	box.Children(func() {
		withContainerWidthHint(max(float32(200), containerWidth(box, 0)-pick(hc, float32(2), float32(0))), body)
	})
}
func numericColumnOf(col ui.TableColumn) ui.TableColumn { col.Align = style.End; return col }
func paginateSlice[T any](items []T, page *int, pageSize int) ([]T, int, int) {
	pageSize = pick(pageSize > 0, pageSize, 50)
	totalPages := max(1, (len(items)+pageSize-1)/pageSize)
	cur := min(max(0, *page), totalPages-1)
	*page = cur
	return pick[[]T](len(items) > 0, items[cur*pageSize:min((cur+1)*pageSize, len(items))], nil), cur, totalPages
}
func renderPagerArrows(page *int, totalPages int, prevTip, nextTip string) {
	pageSig := bindSignal(page, false)
	step := func(delta int) {
		if next := pageSig.Peek() + delta; next >= 0 && next < totalPages {
			emitIf(page != nil, func() { *page = next })
			pageSig.Set(next)
			notifyActiveView()
		}
	}
	outlineIconButton(remixicon.ArrowLeft, prevTip).Disabled(func() bool { return totalPages <= 1 || pageSig.Get() == 0 }).OnClick(func() { step(-1) })
	outlineIconButton(remixicon.ArrowRight, nextTip).Disabled(func() bool { return totalPages <= 1 || pageSig.Get() >= totalPages-1 }).OnClick(func() { step(1) })
}
func renderPagerBar(page *int, totalPages int, statusText, prevTip, nextTip string, minHeight float32) {
	tipRow(design.TokensOf().Space.Rel.Tight, func() {
		captionNum(statusText).Style(style.SingleLine(true))
		ui.Box().Style(style.Grow(1))
		renderPagerArrows(page, totalPages, prevTip, nextTip)
	}, wFill, style.Wrap(true), styleIf(minHeight > 0, style.MinHeight(minHeight)))
}
func searchQueryBox(query *string, placeholder string, width float32) ui.Element {
	type searchBoxKey struct{ ptr *string }
	sig := bindSignal(query, false)
	box := studioTextBox(query, design.TextBoxOptions{Placeholder: placeholder}).Style(style.Width(width), maxFill)
	emitIf(query != nil, func() { box.Key(searchBoxKey{query}) })
	emitIf(placeholder != "", func() { box.Label(placeholder) })
	return box.OnShortcut(0, ui.KeyEscape, func() {
		emitIf(query != nil && (*query != "" || sig.Peek() != ""), func() {
			*query = ""
			sig.Set("")
			notifyActiveView()
		})
	})
}
func tableNoMatchEmptyState(onClear func()) {
	emptyState(emptyStateOptions{Icon: remixicon.FileSearch, Title: tr("common.table.no_match_title"), Description: tr("common.table.no_match_desc"), Surface: emptySunken, Action: func() {
		emitIf(onClear != nil, func() { ghostButton(tr("common.table.clear_filters")).OnClick(onClear) })
	}})
}

type flexTableCol struct {
	Title string
	Width float32
	Right bool
}

func flexTableHeader(padX, colGap float32, roleRow bool, cols []flexTableCol) {
	t := design.TokensOf()
	hdr := func(text string) ui.Element {
		el := shellTxt(text, t.Color.FgTertiary, style.FontWeight(600), singleMin0)
		emitIf(roleRow, func() { el.Role(ui.RoleColumnHeader) })
		tipTrunc(el, text, t.Type.ShellLabel, true)
		return el
	}
	row := rowOf(colGap, func() {
		for _, col := range cols {
			switch {
			case col.Title == "":
				ui.Box().Style(style.Width(col.Width), noShrink)
			case col.Width <= 0:
				hdr(col.Title).Style(growMin0)
			case col.Right:
				rowOf(0, func() { hdr(col.Title) }, style.Width(col.Width), noShrink, style.Justify(style.End), style.Overflow(style.ClipX))
			default:
				hdr(col.Title).Style(style.Width(col.Width), noShrink)
			}
		}
	}, wFill, style.Padding(t.Space.Inset.NestedY, padX), style.Background(t.Color.Sunken))
	emitIf(roleRow, func() { row.Role(ui.RoleRow) })
}
func secondaryCaption(text string) ui.Element {
	return capTxt(text, design.TokensOf().Color.FgSecondary)
}
func tertiaryCaption(text string) ui.Element { return capTxt(text, design.TokensOf().Color.FgTertiary) }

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
	state := pageStateOr(kvKey{key}, func() kvTreeState { return kvTreeState{open: map[string]*ui.Signal[bool]{}} })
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
		if n, ok := v.(json.Number); ok && (strings.HasSuffix(k, "_bytes") || k == "bytes") {
			if sz, err := n.Int64(); err == nil {
				return formatBytes(&sz)
			}
		}
		return fmt.Sprint(v)
	}
	var renderChildren func(any, string, int)
	renderNode := func(label string, v any, parent string, depth int) {
		t, theme := design.TokensOf(), currentTheme()
		enc, _ := json.Marshal(label)
		p := parent + "/" + string(enc)
		rowBase := style.Of(wFill, style.MinHeight(t.Control.SM), style.Align(style.Center), style.Padding(0, t.Space.Inset.NestedY, 0, t.Space.Inset.ControlY+t.Space.Scale.S4*float32(depth)), style.Radius(theme.Radius), style.Hover(style.Background(t.Color.SurfaceHover)))
		switch v.(type) {
		case map[string]any, []any:
			emitIf(state.open == nil, func() { state.open = map[string]*ui.Signal[bool]{} })
			expSig, ok := state.open[p]
			emitIf(!ok, func() { expSig = ui.NewSignal(true); state.open[p] = expSig })
			row := ui.ButtonBase().Key(p).Role(ui.RoleTreeItem).Expanded(expSig).Style(rowBase, style.Gap(t.Space.Rel.Atomic), style.Justify(style.Start)).OnClick(func() { expSig.Set(!expSig.Peek()) })
			targetDeg := func() float32 { return pick(expSig.Get(), float32(90), float32(0)) }
			row.Children(func() {
				k := design.MotionAccordion
				design.FoldArrow(0).Style(pick(design.MotionAnimated(), ui.LivePose(ui.AnimatedPose{Rotate: ui.AnimateTo(targetDeg, k.Curve(k.Tokens().Duration, design.MotionEaseOut))}), style.Rotate(targetDeg)))
				tooltipOnParentIfTruncated(row, capTxt(label, t.Color.FgPrimary, growMin0, style.SingleLine(true)), label, t.Type.Caption, 400)
			})
			ui.Show(expSig, func() {
				ui.Column().Style(wFill, collapseTransition()).Role(ui.RoleGroup).Children(func() { renderChildren(v, p, depth+1) })
			})
		default:
			keyRow(p, t.Space.Rel.Tight, func() {
				ui.Box().Style(style.Width(theme.Space(4)), style.Height(theme.Space(4)), noShrink).Role(ui.RoleNone)
				tipTrunc(capTxt(label, t.Color.FgSecondary, style.MaxWidth(style.Percent(45)), singleMin0), label, t.Type.Caption, false)
				valStr := kvVal(label, v)
				capTxt(valStr, t.Color.FgPrimary, growMin0, styleIf(strings.HasSuffix(label, "_bytes") || label == "bytes" || hasDigit(valStr), style.FontFeatures("tnum"))).Selectable()
			}, rowBase).Role(ui.RoleTreeItem)
		}
	}
	renderChildren = func(data any, parent string, depth int) {
		switch v := data.(type) {
		case map[string]any:
			emitIf(len(v) == 0, func() { ui.Text(tr("common.none")).Selectable() })
			for _, k := range slices.Sorted(maps.Keys(v)) {
				renderNode(k, v[k], parent, depth)
			}
		case []any:
			emitIf(len(v) == 0, func() { ui.Text(tr("common.none")).Selectable() })
			for i, item := range v {
				renderNode(fmt.Sprintf("[%d]", i), item, parent, depth)
			}
		default:
			ui.Text(kvVal("", v)).Selectable()
		}
	}
	ui.Column().Key(key).Style(wFill).Children(func() {
		if m, ok := state.data.(map[string]any); ok && len(m) > 0 && !slices.ContainsFunc(slices.Collect(maps.Values(m)), func(v any) bool { _, ok := v.(string); return !ok }) {
			ui.Form(func() {
				for _, k := range slices.Sorted(maps.Keys(m)) {
					ui.Field(k, func() { ui.Text(kvVal(k, m[k])).Selectable() }).Key(k)
				}
			})
			return
		}
		ui.Column().Style(wFill).Role(ui.RoleTree).Children(func() { renderChildren(state.data, "", 0) })
	})
}

// --- Shared Table Metric & Formatting Primitives ---

func tblFlexEntry(compact bool, key string, compactGap, wideGap float32) ui.Element {
	return pick(compact, ui.Column, ui.Row)().Key(key).Style(growMin0, styleIf(!compact, style.Align(style.Center)), style.Gap(pick(compact, compactGap, wideGap)))
}
func tblColRow(w float32, gap float32, right bool, fn func(), a ...style.Attr) ui.Element {
	return ui.Row().Style(append([]style.Attr{style.Width(w), noShrink, style.MinWidth(0), style.Align(style.Center), style.Gap(gap), styleIf(right, style.Justify(style.End))}, a...)...).Children(fn)
}
func tblColStack(w float32, gap float32, fn func(), a ...style.Attr) ui.Element {
	return ui.Column().Style(append([]style.Attr{style.Width(w), noShrink, style.MinWidth(0), style.Gap(gap)}, a...)...).Children(fn)
}
func tblOrDash(ok bool, fn func()) {
	if ok {
		fn()
	} else {
		tertiaryCaption("—")
	}
}
func tblGiB(bytes float64) string { return fmt.Sprintf("%.2f GiB", bytes/(1<<30)) }
func reportRatioBar(ratio float64, width, height float32, color style.Color) {
	t, r := design.TokensOf(), max(0, min(1, ratio))
	ui.Box().Style(style.Width(width), style.Height(height), noShrink).Draw(func(p *ui.Painter, rect ui.Rect) {
		if rect.W > 0 && rect.H > 0 {
			rad := rect.H / 2
			p.Fill(rect, t.Color.BorderDefault, rad)
			emitIf(rect.W*float32(r) > 0, func() {
				p.Fill(ui.Rect{X: rect.X, Y: rect.Y, W: min(rect.W, max(rect.H, rect.W*float32(r))), H: rect.H}, color, rad)
			})
		}
	})
}
func reportTruncatedTooltip(el ui.Element, disp, full string, fs float32, w int) {
	design.TooltipIfTruncatedStyled(el, disp, full, design.TooltipStyleOptions{FontSize: fs, FontWeight: w, AlignStart: true, ShowArrow: true})
}
func collapseExclusivityBadge(key, status string) {
	if s := strings.TrimSpace(status); s == core.ExclusivityExclusive || s == core.ExclusivityExternal {
		collapseSlot(key, func() { exclusivityBadge(s) })
	}
}
func isElementTextTruncated(el ui.Element, disp, full string, fs float32, w int) bool {
	return design.ElementTextTruncated(el, disp, full, fs, w)
}
func appendTruncatedTip(tips *[]string, el ui.Element, text string, fs float32, w int) {
	emitIf(tips != nil && isElementTextTruncated(el, text, text, fs, w) && !slices.Contains(*tips, text), func() { *tips = append(*tips, text) })
}
func joinNonEmptyParts(parts ...string) string {
	return strings.Join(nonEmptyStrings(parts...), " · ")
}
func reportQualityDotColor(q core.ReportQuality, ratio float64) style.Color {
	t := design.TokensOf()
	return pick(!q.Complete, t.Color.Active.Solid, pick(ratio < 0.5, t.Color.Warning.Solid, t.Color.Success.Solid))
}
func reportListRunTitle(run core.ReportListRun) string {
	return pick(emptyText(run.Title) != "", displayValue(emptyText(run.Title)), reportText(run.Model))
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
	primary, n := reportListRunTitle(report.RunSummaries[0]), reportDistinctModelCount(report)
	return pick(n > 1, trf("reports.list.multi_model_heading", "model", primary, "count", n), primary)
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
	emitIf(report.ModifiedAt != nil, func() {
		parts = append(parts, trf("reports.list.updated_inline", "time", displayValue(formatTimestamp(*report.ModifiedAt))))
	})
	return joinParts(parts)
}
func renderSpeedTokens(val string, weight style.Weight) {
	t := design.TokensOf()
	ui.Row().Style(style.Align(style.Baseline), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		capTxt(val, t.Color.FgPrimary, style.FontWeight(weight), tnumSingle, noShrink)
		shellTxt("tok/s", t.Color.FgTertiary, singleEnd)
	})
}

// --- Unified Reports Flex Table ---


type reportTableLayout struct {
	compact, hasActions                                          bool
	padX, colGap, engineW, passW, throughputW, memoryW, actionsW float32
}

func (s *viewState) reportsTableView() {
	t := design.TokensOf()
	if s.reportsError != nil {
		errorRecoveryBanner(s.reportsError, func() { refreshIconButton(tr("reports.list.retry_load"), false).OnClick(notifyClick(s.refreshAction)) })
		return
	}
	host := ui.Column().Key("reports-table-host").Style(fillMin0, style.MinHeight(240), style.Gap(t.Space.Rel.Group), sizeHeightTransition())
	loading := !s.loaded || s.hydrating
	showLoading := delayedVisible(host, "reports-table-load", loading)
	host.Children(func() {
		if loading {
			emitIf(showLoading, func() {
				design.ApplyMaterial(rowOf(t.Space.Rel.Tight, func() {
					activitySpinner(tr("reports.list.loading"))
					secondaryCaption(tr("reports.list.loading"))
				}, wFill, style.MinHeight(240), centerXY, style.Padding(t.Card.Padding)).Key("reports-table-loading"), design.MaterialCard)
			})
			return
		}
		reports := s.reportSummaries()
		if len(reports) == 0 {
			emptyState(emptyStateOptions{
				Icon: remixicon.FileText, Title: tr("reports.list.empty_title"), Description: tr("reports.list.empty_description"), Surface: emptyCard,
				Action: func() {
					hWrapCenter(t.Space.Rel.Tight, func() {
						primaryButton(tr("shell.nav.new_task")).OnClick(notifyClick(s.newBenchmark))
						emitIf(len(s.sweeps) > 0, func() {
							outlineButton(tr("reports.action.view_batches")).OnClick(notifyClick(func() { s.reportsTab = reportsTabSweeps }))
						})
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
		querySig := bindSignal(&s.reportsUI.query, false)
		filterReports := func(rawQuery string) (bool, []core.UnifiedReportSummary) {
			q := strings.ToLower(strings.TrimSpace(rawQuery))
			active := q != "" || s.reportsUI.sourceFilter != ""
			if !active {
				return false, reports
			}
			return true, retainSlice(reports, func(rep core.UnifiedReportSummary) bool {
				sid := sweepByRef[rep.ReportRef]
				if (s.reportsUI.sourceFilter == "standalone" && sid != "") || (s.reportsUI.sourceFilter == "sweep" && sid == "") {
					return false
				}
				if q == "" {
					return true
				}
				parts := []string{rep.ReportId, rep.ReportRef, unifiedReportNodeName(rep), reportHeadingFor(rep.ReportSummary)}
				emitIf(sid != "", func() { parts = append(parts, "sweep", sid, sweepShortID(sid), tr("sweep.history.badge")) })
				for _, run := range rep.RunSummaries {
					parts = append(parts, run.RunID, run.Model, run.Engine, run.BundleLabel, run.Backend, core.ComputeBackendLabel(run.Backend), emptyText(run.Title))
				}
				return strings.Contains(strings.ToLower(strings.Join(parts, " ")), q)
			})
		}
		initialActive, _ := filterReports(querySig.Peek())
		clearFilters := notifyClick(func() {
			s.reportsUI.query, s.reportsUI.sourceFilter = "", ""
			querySig.Set("")
		})
		collapseReveal("reports-table-toolbar-wrap", len(reports) >= 2 || hasSweeps || initialActive, 0, func() {
			toolbar := ui.Row().Key("reports-table-toolbar").Style(fillMin0, style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
			fullPH := tr("reports.list.search_placeholder")
			phW := cachedMeasureTextWidth(fullPH, t.Type.Body, 0, false)
			searchW := min(min(float32(300), max(float32(240), float32(math.Ceil(float64(phW)))+28)), max(float32(180), containerWidth(toolbar, 0)-32))
			toolbar.Children(func() {
				searchQueryBox(&s.reportsUI.query, pick(phW+24 > searchW, tr("common.select.search_placeholder"), fullPH), searchW).Label(fullPH)
				emitIf(hasSweeps || s.reportsUI.sourceFilter != "", func() {
					collapseSlot("reports-source-filter", func() {
						segmentedControl(tr("reports.list.filter_label"), &s.reportsUI.sourceFilter, []design.NativeSelectOption[string]{
							{Value: "", Label: tr("dashboard.history.filter.all")}, {Value: "standalone", Label: tr("reports.list.filter.standalone")}, {Value: "sweep", Label: tr("sweep.history.badge")},
						})
					})
				})
				ui.Box().Style(style.Grow(1))
				totalTxt := trf("common.table.total_count", "count", len(reports))
				countMinW := max(tabularSampleWidth(totalTxt, t.Type.Caption, 400), tabularSampleWidth(trf("common.table.filtered_count", "filtered", len(reports), "total", len(reports)), t.Type.Caption, 400))
				ui.Dynamic(func() {
					curQ := querySig.Get()
					s.reportsUI.query = curQ
					activeFilter, filtered := filterReports(curQ)
					summary := pick(len(filtered) != len(reports), trf("common.table.filtered_count", "filtered", len(filtered), "total", len(reports)), totalTxt)
					boxOf(func() { captionNum(summary).Style(style.SingleLine(true)) }, style.MinWidth(countMinW), noShrink, style.Align(style.End), siblingPositionTransition()).Key("reports-toolbar-count")
					siblingSlot("reports-toolbar-clear", func() {
						outlineIconButton(remixicon.X, tr("common.table.clear_filters")).Disabled(!activeFilter).OnClick(clearFilters)
					})
				})
			})
		})
		boxOf(func() {
			ui.Dynamic(func() {
				curQ := querySig.Get()
				s.reportsUI.query = curQ
				_, filtered := filterReports(curQ)
				keyCol("reports-table-results", 0, func() {
					if len(filtered) == 0 {
						tableNoMatchEmptyState(clearFilters)
						return
					}
					multiSource := len(s.nodes.snapshots) > 1 || s.hasCachedRemoteReports()
					responsiveHost(func(w float32) {
						layout := computeReportTableLayout(reports, sweepByRef, w)
						design.ApplyMaterial(keyCol("reports-unified-table", 0, func() {
							emitIf(!layout.compact, func() {
								flexTableHeader(layout.padX, layout.colGap, false, []flexTableCol{
									{Title: tr("reports.list.col.model")}, {Title: tr("common.engine"), Width: layout.engineW},
									{Title: tr("reports.metrics.answer_pass"), Width: layout.passW}, {Title: tr("reports.list.col.throughput"), Width: layout.throughputW, Right: true},
									{Title: tr("common.memory"), Width: layout.memoryW, Right: true}, {Title: pick(layout.hasActions, tr("reports.list.col.actions"), ""), Width: layout.actionsW, Right: true},
								})
								cardDivider()
							})
							for idx, rep := range filtered {
								emitIf(idx > 0, func() { cardDivider() })
								s.renderUnifiedReportRow(rep, multiSource, sweepByRef[rep.ReportRef], layout)
							}
						}, style.Overflow(style.Clip)), design.MaterialCard)
					})
				}, style.MinHeight(220), sizeHeightTransition())
			})
		}, fillMin0, siblingPositionTransition()).Key("reports-table-results-slot")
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
		hasSw, remote := sweepByRef[rep.ReportRef] != "", rep.IsRemote && rep.SourceOnline
		sec := pick(hasSw && remote, 1, min(2, pick(hasSw, 1, 0)+pick(remote, 2, 0)))
		maxActions = max(maxActions, pick(!rep.Unreadable && len(rep.RunSummaries) > 1, 1, 0)+sec)
	}
	actionsW := pick(maxActions > 0, max(max(float32(56), hdrW("reports.list.col.actions")), float32(maxActions)*squareIconButtonSize()+float32(max(0, maxActions-1))*t.Space.Rel.Tight), t.Space.Scale.S6)
	availW := max(float32(0), pick(containerW > 0, containerW, estimatedContentWidth())-2*padX)
	return reportTableLayout{availW > 0 && availW-(engineW+passW+throughputW+memoryW+actionsW+5*colGap) < 210, maxActions > 0, padX, colGap, engineW, passW, throughputW, memoryW, actionsW}
}
func (s *viewState) renderUnifiedReportRow(rep core.UnifiedReportSummary, multiSource bool, sweepID string, layout reportTableLayout) {
	c, t, report := ui.Current(), design.TokensOf(), rep.ReportSummary
	rowKey, headingText := "unified-report-"+rep.ReportRef, reportHeadingFor(report)
	totalRuns, expanded := len(report.RunSummaries), s.expandedReportCards[rowKey]
	canToggle, exclusivity := !report.Unreadable && totalRuns > 1, pick(rep.IsRemote, rep.Exclusivity, s.reportExclusivity(report.ReportId))
	modelHint := ""
	emitIf(!report.Unreadable, func() {
		modelHint = cmp.Or(pick(totalRuns > 0, s.modelIconHint(reportText(report.RunSummaries[0].Model)), ""), s.modelIconHint(headingText))
	})
	allDecode := totalRuns > 0 && !slices.ContainsFunc(report.RunSummaries, func(r core.ReportListRun) bool { return r.DecodeTPS == nil })
	speedLabel, engines, firstEng, backend, ctxText := tr(pick(allDecode, "common.metric.decode_short", "common.metric.output_throughput")), map[string]bool{}, "", "", ""
	if bs := reportSummaryBackends(report); len(bs) == 1 {
		backend = core.ComputeBackendLabel(bs[0])
	}
	emitIf(totalRuns == 1 && report.RunSummaries[0].ContextSize != nil && *report.RunSummaries[0].ContextSize > 0, func() { ctxText = formatContextTokens(*report.RunSummaries[0].ContextSize) })
	var bestPass, bestSpeed, maxMem float64 = -1, -1, -1
	var passText, speedVal, memText string
	var hasPass, hasSpeed, hasMem bool
	passDot := t.Color.BorderStrong
	for _, run := range report.RunSummaries {
		if eng := strings.TrimSpace(run.Engine); eng != "" {
			firstEng, engines[eng] = cmp.Or(firstEng, eng), true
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
			hasMem, maxMem, memText = true, *run.PeakRSSBytes, tblGiB(*run.PeakRSSBytes)
		}
	}
	engCount, passLabel := len(engines), pick(totalRuns != 1, trf("reports.list.best_inline", "value", passText), passText)
	var extraActions func()
	if sweepID != "" || (rep.IsRemote && rep.SourceOnline) {
		var items []moreMenuItem
		emitIf(sweepID != "", func() {
			items = append(items, moreMenuItem{Label: tr("sweep.history.open_batch"), Icon: remixicon.SlidersHorizontal, OnClick: func() { s.openSweepFromReports(sweepID, "") }})
		})
		emitIf(rep.IsRemote && rep.SourceOnline, func() {
			items = append(items, moreMenuItem{Label: tr("nodes.reports.resume"), Icon: remixicon.Play, Disabled: s.busy || !rep.CanResume, OnClick: func() { s.runRemoteReport(rep, "resume") }},
				moreMenuItem{Label: tr("nodes.reports.rerun"), Icon: remixicon.RotateCw, Disabled: s.busy || !rep.CanRerun, OnClick: func() { s.runRemoteReport(rep, "rerun") }})
		})
		extraActions = func() {
			if len(items) > 2 {
				moreMenuButton(moreMenuOptions{ID: "report-row-" + rep.ReportRef, Items: items}).Style(style.AlignSelf(style.Center))
				return
			}
			for _, it := range items {
				btn := outlineIconButton(it.Icon, it.Label).Style(style.AlignSelf(style.Center)).Disabled(it.Disabled).OnClick(notifyClick(it.OnClick))
				emitIf(it.Label == tr("sweep.history.open_batch"), func() { btn.Label(trf("reports.list.open_batch_aria", "id", report.ReportId)) })
			}
		}
	}
	keyCol(rowKey, 0, func() {
		ui.Row().Style(wFill, style.Align(pick(layout.compact, style.Start, style.Center)), style.Gap(layout.colGap), style.Padding(t.Space.Inset.NestedX, layout.padX), hoverSelStyle(false)).Children(func() {
			tblFlexEntry(layout.compact, "open-"+rowKey, t.Space.Rel.Atomic, layout.colGap).Role(ui.RoleButton).Focusable().
				Label(trf("reports.list.open_aria", "id", report.ReportId)).OnClick(notifyClick(func() { s.openReport(rep.ReportRef) })).Children(func() {
				distinctModels := pick(report.Unreadable, 0, reportDistinctModelCount(report))
				rowOf(t.Space.Rel.Tight, func() {
					if report.Unreadable {
						centeredSlot(30, 30, func() { svgGlyph(remixicon.CircleAlert, 16, semanticAccentColor(t.Color.Danger)) })
					} else {
						modelIconBox(modelHint, 30, t.Radius.SM)
					}
					vGrow(t.Space.Rel.Atomic, func() {
						hWrapCenter(t.Space.Rel.Tight, func() {
							titleStr := headingText
							if distinctModels > 1 && totalRuns > 0 {
								titleStr = reportListRunTitle(report.RunSummaries[0])
							}
							design.TooltipIfTruncated(bodyTxt(titleStr, t.Color.FgPrimary, style.FontWeight(600), singleMin0, style.Shrink(1)).TruncateMiddle(), titleStr, headingText, t.Type.Body, true)
							emitIf(distinctModels > 1, func() { smBadge(trf("common.models_count", "count", distinctModels), design.StateNeutral, badgeSoft) })
							emitIf(sweepID != "", func() { smBadge(tr("sweep.history.badge"), design.StateInfo, badgeOutline) })
							emitIf(!report.Unreadable && exclusivity == core.ExclusivityExternal, func() { smBadge(tr("reports.exclusivity.external"), design.StateWarning, badgeSoft) })
						}).Style(fillMin0)
						if report.Unreadable {
							msg := tr("reports.list.unreadable_body")
							tipTrunc(capTxt(msg, t.Color.Danger.Fg, singleMin0), msg, t.Type.Caption, false)
						} else {
							renderReportRowMetaLine(report, rep.IsRemote || multiSource, rep.IsRemote, unifiedReportNodeName(rep), rep.SourceOnline, rep.VerifiedFromRaw, exclusivity)
							emitIf(totalRuns == 1, func() {
								if osOps := osOpsBreakdownFromCategories(report.RunSummaries[0].Categories); osOps.Any {
									renderOSOpsInlineStrip(osOps, true)
								}
							})
						}
					})
				}, growMin0)
				if report.Unreadable {
					return
				}
				if layout.compact {
					engSummary := joinNonEmptyParts(pick(engCount > 1, trf("reports.list.engines_count", "count", engCount), firstEng), backend, pick(engCount > 1, "", ctxText))
					emitIf(engSummary != "" || hasPass || hasSpeed || hasMem, func() {
						boxOf(func() {
							hWrapCenter(t.Space.Rel.Group, func() {
								emitIf(engSummary != "", func() {
									hCenter(t.Space.Rel.Atomic, func() {
										emitIf(engCount <= 1 && firstEng != "", func() { renderBrandEngineIcon(firstEng, 11, t.Color.FgSecondary) })
										reportTruncatedTooltip(captionNum(engSummary).Style(singleMin0), engSummary, engSummary, t.Type.Caption, 400)
									}).Style(style.MinWidth(0))
								})
								emitIf(hasPass, func() {
									hCenter(t.Space.Rel.Atomic, func() {
										capTxt(passLabel, t.Color.FgPrimary, style.FontWeight(600), tnumSingle, noShrink)
										reportRatioBar(bestPass, 44, 4, passDot)
									})
								})
								emitIf(hasSpeed, func() {
									ui.Row().Style(style.Align(style.Baseline), style.Gap(t.Space.Rel.Atomic)).Label(speedLabel + " " + speedVal + " tok/s").Children(func() {
										renderSpeedTokens(speedVal, 600)
										shellTxt(speedLabel, t.Color.FgTertiary, singleEnd)
									})
								})
								emitIf(hasMem, func() { captionNum(memText).Style(style.SingleLine(true)) })
							}).Style(wFill, style.Padding(t.Space.Inset.ControlY, 0, 0, 0))
						}, wFill, style.PaddingStart(t.Space.Scale.S10))
					})
					return
				}
				tblColStack(layout.engineW, t.Space.Rel.Atomic, func() {
					switch {
					case engCount > 1:
						et := trf("reports.list.engines_count", "count", engCount)
						reportTruncatedTooltip(capTxt(et, t.Color.FgPrimary, tnumSingle, style.MinWidth(0)), et, et, t.Type.Caption, 400)
						emitIf(backend != "", func() { truncText(backend, t.Type.ShellLabel, 400, t.Color.FgTertiary, false) })
					case firstEng != "":
						fillRow(t.Space.Rel.Atomic, func() {
							renderBrandEngineIcon(firstEng, 12, t.Color.FgSecondary)
							reportTruncatedTooltip(capTxt(firstEng, t.Color.FgPrimary, singleMin0, style.Shrink(1)).TruncateMiddle(), firstEng, firstEng, t.Type.Caption, 400)
						})
						if sub := joinNonEmptyParts(backend, ctxText); sub != "" {
							truncTextMiddle(sub, t.Type.ShellLabel, 400, t.Color.FgTertiary, true)
						}
					case backend != "":
						truncText(backend, t.Type.Caption, 400, t.Color.FgSecondary, false)
						emitIf(ctxText != "", func() { truncText(ctxText, t.Type.ShellLabel, 400, t.Color.FgTertiary, true) })
					case ctxText != "":
						captionNum(ctxText).Style(singleMin0)
					default:
						tertiaryCaption("—")
					}
				})
				tblColStack(layout.passW, t.Space.Rel.Atomic, func() {
					tblOrDash(hasPass, func() {
						capTxt(passLabel, t.Color.FgPrimary, style.FontWeight(600), tnumSingle, noShrink)
						reportRatioBar(bestPass, min(layout.passW-16, 88), 4, passDot)
					})
				})
				speedCol := tblColStack(layout.throughputW, t.Space.Rel.Atomic, func() {
					tblOrDash(hasSpeed, func() {
						renderSpeedTokens(speedVal, 600)
						truncText(speedLabel, t.Type.ShellLabel, 400, t.Color.FgTertiary, false).Style(style.MaxWidth(layout.throughputW))
					})
				}, style.Align(style.End))
				emitIf(hasSpeed, func() { speedCol.Label(speedLabel + " " + speedVal + " tok/s") })
				tblColRow(layout.memoryW, 0, true, func() { tblOrDash(hasMem, func() { captionNum(memText).Style(singleEnd) }) })
			})
			hasRowActions := extraActions != nil || canToggle
			emitIf(hasRowActions || !layout.compact, func() {
				tipRow(t.Space.Rel.Tight, func() {
					emitIf(extraActions != nil, extraActions)
					emitIf(canToggle, func() {
						tLbl, tIcon := pick(expanded, tr("reports.list.collapse_runs"), trf("reports.list.expand_runs", "count", totalRuns)), pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown)
						btn := pick(expanded && !c.Preferences().HighContrast, func() ui.Element {
							return studioSquareIconButton(tIcon, tLbl, design.TactileLightTintedTokens(t.Color.AccentSelection, t.Color.AccentSelection, t.Color.SurfacePressed, t.Color.Accent.Alpha(.38), t.Color.Accent.Alpha(.55), t.Color.Accent.Alpha(.65), t.Color.Accent, c.Theme().Dark))
						}, func() ui.Element { return outlineIconButton(tIcon, tLbl) })()
						btn.Style(style.AlignSelf(style.Center)).Expanded(expanded).OnClick(notifyClick(func() { setMap(&s.expandedReportCards, rowKey, !expanded) }))
					})
					emitIf(!hasRowActions, func() { svgGlyph(remixicon.ChevronRight, 14, t.Color.FgTertiary) })
				}, noShrink, style.Justify(style.End), styleIf(!layout.compact, style.Width(layout.actionsW)))
			})
		})
		emitIf(canToggle, func() { s.renderReportExpandedSubRows(rowKey, rep.ReportRef, report, allDecode, expanded, layout) })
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
	if trimmed := strings.TrimSpace(emptyText(report.ModifiedAt)); trimmed != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, trimmed); err != nil {
			shortTS, fullTS = displayValue(trimmed), displayValue(trimmed)
		} else {
			loc := parsed.Local()
			shortTS, fullTS = loc.Format(pick(loc.Year() == time.Now().Year(), "01-02 15:04", "2006-01-02")), loc.Format("2006-01-02 15:04:05")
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
				hCenter(t.Space.Rel.Atomic, func() { tertiaryCaption("·").Style(singleEnd); fn() }).Style(style.MinWidth(0))
			} else {
				fn()
			}
			hasPrev = true
		}
		emitIf(showSource && sourceName != "", func() {
			emit(func() {
				maxW := c.Theme().Rem(11)
				if !isRemote {
					reportTruncatedTooltip(capTxt(sourceName, t.Color.FgSecondary, style.FontWeight(500), style.MaxWidth(maxW), singleMin0, style.Shrink(1)).TruncateMiddle(), sourceName, sourceName, t.Type.Caption, 500)
					return
				}
				tips := appendNonEmpty([]string{trf("nodes.reports.remote", "node", sourceName), tr(pick(verifiedFromRaw, "nodes.reports.verified", "nodes.reports.unverified"))}, pick(!sourceOnline, tr("nodes.reports.offline"), ""))
				cluster := rowOf(t.Space.Rel.Atomic, func() {
					ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), noShrink, pick(sourceOnline, style.Background(t.Color.Success.Solid), style.Of(style.BorderWidth(1.25), style.BorderColor(t.Color.FgTertiary))))
					capTxt(sourceName, t.Color.FgSecondary, style.FontWeight(500), style.MaxWidth(maxW), singleMin0, style.Shrink(1)).TruncateMiddle()
					svgGlyph(pick(verifiedFromRaw, remixicon.CircleCheck, remixicon.Info), 12, pick(verifiedFromRaw, semanticAccentColor(t.Color.Success), t.Color.FgTertiary))
				}, style.MinWidth(0), style.Shrink(1))
				design.Tooltip(cluster, strings.Join(tips, " · "))
			})
		})
		emitIf(showExcl, func() {
			emit(func() { capTxt(tr("reports.exclusivity.exclusive"), semanticAccentColor(t.Color.Success), singleEnd) })
		})
		emitIf(bundleLabel != "", func() {
			emit(func() {
				reportTruncatedTooltip(secondaryCaption(bundleLabel).Style(singleMin0, style.Shrink(1)).TruncateMiddle(), bundleLabel, fullBundle, t.Type.Caption, 400)
			})
		})
		emitIf(runCountText != "", func() { emit(func() { captionNum(runCountText).Style(singleEnd) }) })
		emitIf(shortTS != "", func() {
			emit(func() {
				el := mutedNum(shortTS).Style(singleEnd)
				emitIf(fullTS != "" && fullTS != shortTS, func() { design.Tooltip(el, fullTS) })
			})
		})
	}).Style(fillMin0)
}
func (s *viewState) renderReportExpandedSubRows(rowKey, reportRef string, report core.ReportSummary, allDecode, expanded bool, layout reportTableLayout) {
	t, totalRuns, multiBackend, headingText := design.TokensOf(), len(report.RunSummaries), len(reportSummaryBackends(report)) > 1, reportHeadingFor(report)
	_, sharedBundle := reportSharedBundleLabel(report)
	seenCtx := map[int64]bool{}
	for _, r := range report.RunSummaries {
		emitIf(r.ContextSize != nil && *r.ContextSize > 0, func() { seenCtx[*r.ContextSize] = true })
	}
	multiCtx := len(seenCtx) > 1
	collapseReveal(rowKey+"-extra-runs", expanded, 0, func() {
		guideX, guideColor, rtl, leftPad := layout.padX+14, t.Color.BorderDefault, ui.Current().Direction() == ui.RightToLeft, layout.padX+t.Space.Scale.S9
		numMinW := max(float32(26), tabularSampleWidth(fmt.Sprintf("#%d", max(100, totalRuns)), t.Type.Caption, 400))
		ui.Column().Style(wFill, style.Background(t.Color.Sunken)).Children(func() {
			cardDivider()
			for idx, r := range report.RunSummaries {
				runIdx, r := idx, r
				emitIf(runIdx > 0, func() {
					ui.Box().Style(wFill, style.PaddingEnd(layout.padX), style.PaddingStart(leftPad)).Draw(func(p *ui.Painter, rect ui.Rect) {
						emitIf(rect.H > 0, func() {
							p.Fill(ui.Rect{X: pick(rtl, rect.X+rect.W-guideX-2, rect.X+guideX), Y: rect.Y, W: 2, H: rect.H}, guideColor, 0)
						})
					}).Children(func() { cardDivider() })
				})
				ctxStr := pick(r.ContextSize != nil && *r.ContextSize > 0, func() string { return formatContextTokens(*r.ContextSize) }, func() string { return "" })()
				pref := appendNonEmpty(nil, pick(r.Model != "" && (totalRuns > 1 || reportText(r.Model) != headingText), reportListRunTitle(r), ""), r.Engine, pick(multiCtx, ctxStr, ""), pick(!sharedBundle && r.BundleLabel != "", displayValue(r.BundleLabel), ""))
				pfx := pick(len(pref) > 0, strings.Join(pref, " · ")+" · ", "")
				rowLine := pfx + tr("reports.list.pass_unrecorded")
				emitIf(r.Quality.Numerator != nil && r.Quality.Denominator != nil, func() {
					rowLine = pfx + trf("reports.list.pass_rate", "rate", reportRate(r.Quality.StudioCounts))
					emitIf(!r.Quality.Complete, func() { rowLine = trf("reports.list.pass_rate_partial", "line", rowLine) })
				})
				hasRatio, ratio, dotColor := r.Quality.Numerator != nil && r.Quality.Denominator != nil && *r.Quality.Denominator > 0, 0.0, t.Color.BorderStrong
				emitIf(hasRatio, func() {
					ratio = float64(*r.Quality.Numerator) / float64(*r.Quality.Denominator)
					dotColor = reportQualityDotColor(r.Quality, ratio)
				})
				engMeta := joinNonEmptyParts(cmp.Or(strings.TrimSpace(r.Engine), pick(!multiBackend, core.ComputeBackendLabel(r.Backend), "")), ctxStr)
				speed, title, osOps := pick(allDecode, r.DecodeTPS, r.OutputTPS), reportListRunTitle(r), osOpsBreakdownFromCategories(r.Categories)
				row := pick(layout.compact, ui.Column, ui.Row)().Key(fmt.Sprintf("%s-run-%d", rowKey, runIdx)).Style(wFill, style.PaddingY(t.Space.Inset.NestedY), style.PaddingEnd(layout.padX), style.PaddingStart(leftPad), styleIf(!layout.compact, style.Align(style.Center)), style.Gap(pick(layout.compact, t.Space.Rel.Atomic, layout.colGap)))
				applyHoverPressBg(row.Role(ui.RoleButton).Focusable().Label(rowLine).OnClick(notifyClick(func() { s.openReportAtRun(reportRef, runIdx) })), style.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
				row.Draw(func(p *ui.Painter, rect ui.Rect) {
					topPad, botPad := pick(runIdx == 0, float32(6), float32(0)), pick(runIdx == totalRuns-1, float32(6), float32(0))
					if h := rect.H - topPad - botPad; h > 0 {
						p.Fill(ui.Rect{X: pick(rtl, rect.X+rect.W-guideX-2, rect.X+guideX), Y: rect.Y + topPad, W: 2, H: h}, guideColor, 1)
					}
				})
				titleRow := func(grow, trailChev bool) {
					rowOf(t.Space.Rel.Tight, func() {
						mutedNum(fmt.Sprintf("#%d", runIdx+1)).Style(style.MinWidth(numMinW), singleEnd)
						tooltipOnParentIfTruncated(row, capTxt(title, t.Color.FgPrimary, style.FontWeight(500), growMin0, style.SingleLine(true)).TruncateMiddle(), title, t.Type.Caption, 500)
						emitIf(trailChev, func() { svgGlyph(remixicon.ChevronRight, 14, t.Color.FgTertiary) })
					}, style.MinWidth(0), pick(grow, style.Grow(1), wFill))
				}
				row.Children(func() {
					if layout.compact {
						titleRow(false, true)
						hWrapCenter(t.Space.Rel.Tight, func() {
							emitIf(multiBackend, func() { computeBackendBadge(r.Backend) })
							emitIf(engMeta != "", func() { captionNum(engMeta).Style(singleMin0) })
							emitIf(hasRatio, func() {
								hCenter(t.Space.Rel.Atomic, func() {
									colorDot(5, dotColor)
									capTxt(reportRate(r.Quality.StudioCounts), t.Color.FgPrimary, style.FontWeight(500), tnumSingle, noShrink)
								})
							})
							emitIf(speed != nil, func() { renderSpeedTokens(reportDecimal(*speed), 500) })
							emitIf(r.PeakRSSBytes != nil, func() { captionNum(tblGiB(*r.PeakRSSBytes)).Style(singleEnd) })
						}).Style(wFill, style.PaddingStart(t.Space.Scale.S7))
						emitIf(osOps.Any, func() {
							boxOf(func() { renderOSOpsInlineStrip(osOps, true) }, wFill, style.PaddingStart(t.Space.Scale.S7))
						})
						return
					}
					if osOps.Any {
						vGrow(t.Space.Rel.Atomic, func() {
							titleRow(false, false)
							boxOf(func() { renderOSOpsInlineStrip(osOps, true) }, wFill, style.PaddingStart(t.Space.Scale.S7))
						})
					} else {
						titleRow(true, false)
					}
					tblColRow(layout.engineW, t.Space.Rel.Atomic, false, func() {
						if hasBadge := multiBackend && computeBackendBadge(r.Backend); engMeta != "" || !hasBadge {
							el := captionNum(nonEmptyOrMissing(engMeta)).Style(singleMin0, style.Shrink(1)).TruncateMiddle()
							emitIf(engMeta != "", func() { tooltipOnParentIfTruncated(row, el, engMeta, t.Type.Caption, 400) })
						}
					})
					tblColRow(layout.passW, t.Space.Rel.Atomic, false, func() {
						tblOrDash(hasRatio, func() {
							rateW := max(float32(72), tabularSampleWidth("120 / 120", t.Type.Caption, 600))
							colorDot(6, dotColor)
							capTxt(reportRate(r.Quality.StudioCounts), t.Color.FgPrimary, tnumSingle, style.Width(rateW), noShrink)
							reportRatioBar(ratio, max(20, layout.passW-rateW-18), 4, dotColor)
						})
					})
					tblColRow(layout.throughputW, 0, true, func() { tblOrDash(speed != nil, func() { renderSpeedTokens(reportDecimal(*speed), 600) }) })
					tblColRow(layout.memoryW, 0, true, func() {
						tblOrDash(r.PeakRSSBytes != nil, func() { captionNum(tblGiB(*r.PeakRSSBytes)).Style(style.SingleLine(true)) })
					})
					tblColRow(layout.actionsW, 0, true, func() { svgGlyph(remixicon.ChevronRight, 14, t.Color.FgTertiary) }, style.PaddingEnd(t.Space.Inset.NestedY))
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
	return design.StateScale(pick(pf.NewFail > 0, pick(pf.NetDelta < 0, design.StateDanger, design.StateWarning), design.StateSuccess)).Fg
}
func renderSweepTuningBadges(it core.SweepItem) {
	emitIf(it.Lossy, func() { smBadge(tr("sweep.result.lossy"), design.StateWarning, badgeOutline) })
	emitIf(it.ParamMismatchCount > 0, func() {
		badge(tr("sweep.result.param_mismatch"), design.StateDanger, badgeOptions{Size: design.SizeSM})
	})
	emitIf(it.NoiseStatus == tuning.NoisePaused || it.NoiseStatus == tuning.NoiseNoisy, func() {
		paused := it.NoiseStatus == tuning.NoisePaused
		badge(tr(pick(paused, "sweep.result.noise_paused", "sweep.result.noise_noisy")), pick(paused, design.StateDanger, design.StateWarning), badgeOptions{Size: design.SizeSM})
	})
}
func sweepStatusWarningFlags(rec core.SweepRecord, it core.SweepItem) []string {
	return appendNonEmpty(nil,
		pick(it.Exclusivity == core.ExclusivityExternal, tr("sweep.result.interfered"), ""),
		pick(it.Lossy, tr("sweep.result.lossy"), ""),
		pick(it.ParamMismatchCount > 0, tr("sweep.result.param_mismatch"), ""),
		pick(it.NoiseStatus == tuning.NoisePaused, tr("sweep.result.noise_paused"), pick(it.NoiseStatus == tuning.NoiseNoisy, tr("sweep.result.noise_noisy"), "")),
		pick(core.SweepUnranked(it, core.SweepDisplayMetric(rec)), tr("sweep.result.unranked"), pick(sweepBelowFloor(rec, it), tr("sweep.result.below_floor"), "")),
	)
}
func (s *viewState) computeSweepTableLayout() sweepTableLayout {
	c, t := ui.Current(), design.TokensOf()
	padX, colGap, rem, badgeFont := t.Card.Padding, t.Space.Rel.Tight, c.Theme().Rem(1), c.Theme().Rem(.86)
	roundW := func(floor, mult float32) float32 { return max(floor, float32(math.Round(float64(rem*mult)))) }
	idxW := max(roundW(42, 3.4), tabularSampleWidth("#999", t.Type.Caption, 700)+18)
	var maxSt float32
	for _, st := range [7]string{core.SweepItemRunning, core.SweepItemDone, core.SweepItemFailed, core.SweepItemExcluded, core.SweepItemSkipped, core.SweepItemSmokeBlocked, core.SweepItemPending} {
		maxSt = max(maxSt, tabularSampleWidth(sweepItemStatusLabelFor(st), badgeFont, 400))
	}
	statusW := max(roundW(96, 7.6), maxSt+max(t.Space.Rel.Tight*2+6, 12+t.Space.Rel.Atomic+4)+tabularSampleWidth("+9", badgeFont, 400)+t.Space.Inset.MicroX*2+t.Space.Rel.Atomic+2)
	passW := max(roundW(120, 9.6), 20+tabularSampleWidth("100.0%", t.Type.Caption, 600)+tabularSampleWidth("1000/1000", t.Type.ShellLabel, 400))
	speedW, memW, toggleW := max(roundW(112, 9.0), tabularSampleWidth("1024.00 tok/s", t.Type.Caption, 700)+4), max(roundW(88, 7.2), tabularSampleWidth("1024.00 GiB", t.Type.Caption, 400)+4), float32(28)
	availW := c.Size().Get().Width
	if availW > 0 {
		availW = max(float32(0), s.shellContentAreaWidth()-2*t.Space.Inset.Page-2*padX)
	}
	return sweepTableLayout{c.Preferences().TextScale > 1 || (availW > 0 && availW-(idxW+statusW+passW+speedW+memW+toggleW+6*colGap) < 220*fontScaleFactor()), padX, colGap, idxW, statusW, passW, speedW, memW, toggleW}
}
func (s *viewState) renderSweepTableSection(spec sweepTableSectionSpec) {
	t, r, layout := design.TokensOf(), s.sweepResultUI(), s.computeSweepTableLayout()
	emitIf(spec.table.Selected == nil, func() { idx := -1; spec.table.Selected = &idx })
	emitIf(spec.table.selectedKey == nil && !r.dismissedAutoExpand[spec.kind] && (spec.rec.Recommendation == nil || spec.rec.Recommendation.Index == nil) && spec.rec.State != core.SweepStateRunning, func() {
		if idx := slices.IndexFunc(spec.items, func(it core.SweepItem) bool { return it.Status == core.SweepItemFailed }); idx >= 0 {
			spec.table.selectedKey = spec.items[idx].Index
		}
	})
	*spec.table.Selected = pick(spec.table.selectedKey != nil, slices.IndexFunc(spec.items, func(it core.SweepItem) bool { return it.Index == spec.table.selectedKey }), -1)
	idColTitle := pick(spec.kind == sweepTableRound1, tr("common.col.model_engine"), pick(spec.kind == sweepTableRound2, tr("sweep.table.col.combo_params"), tr("sweep.table.col.config")))
	renderPassVal := func(pass sweepPassRateDisplay) {
		ui.Row().Style(style.Align(style.Baseline), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			colorDot(6, pass.dot).Style(style.AlignSelf(style.Center))
			hoverTooltipIfTruncated(capTxt(pass.primary, t.Color.FgPrimary, style.FontWeight(600), tnumSingle, style.MinWidth(0)), pass.primary, pass.primary, t.Type.Caption, 600)
			emitIf(pass.counts != "", func() {
				hoverTooltipIfTruncated(shellTxt(pass.counts, t.Color.FgTertiary, tnumSingle, style.MinWidth(0)), pass.counts, pass.counts, t.Type.ShellLabel, 400)
			})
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
		el := capTxt(speedStr, col, style.FontWeight(style.Weight(w)), tnumSingle, style.MinWidth(0))
		emitIf(speedStr != "—", func() { hoverTooltipIfTruncated(el, speedStr, speedStr, t.Type.Caption, w) })
	}
	vStack(t.Space.Rel.Tight, func() {
		hWrap(t.Space.Rel.Tight, func() {
			tipTrunc(txtOf(spec.title, t.Type.Section, t.Color.FgPrimary, style.FontWeight(600), singleMin0), spec.title, t.Type.Section, true)
			mutedNum(fmt.Sprintf("%d", len(spec.items))).Style(noShrink)
			emitIf(spec.kind == sweepTableRound1 && len(spec.promoted) > 0, func() {
				smBadge(trf("sweep.combo.promoted_count", "count", len(spec.promoted)), design.StateSuccess, badgeSoft)
			})
			emitIf(layout.compact, func() {
				ui.Spacer()
				shellTxt(sweepSpeedTitleFor(core.SweepDisplayMetric(spec.rec)), t.Color.FgTertiary, singleEnd)
			})
		})
		tableCard := design.ApplyMaterial(ui.Column().Style(fillMin0, style.Gap(0), style.Overflow(style.Clip)), design.MaterialCard)
		emitIf(!layout.compact, func() { tableCard.Role(ui.RoleTable).Label(spec.title) })
		rowEls := make([]ui.Element, len(spec.items))
		tableCard.Children(func() {
			emitIf(!layout.compact, func() {
				flexTableHeader(layout.padX, layout.colGap, true, []flexTableCol{
					{Title: "#", Width: layout.idxW}, {Title: idColTitle}, {Title: tr("common.status"), Width: layout.statusW},
					{Title: tr("common.metric.pass_rate"), Width: layout.passW}, {Title: sweepSpeedTitleFor(core.SweepDisplayMetric(spec.rec)), Width: layout.speedW, Right: true},
					{Title: tr("sweep.table.col.peak_memory"), Width: layout.memW, Right: true}, {Width: layout.toggleW},
				})
				cardDivider()
			})
			for i, item := range spec.items {
				rowIdx, it := i, item
				emitIf(rowIdx > 0, func() { cardDivider() })
				selected, winner, excluded := *spec.table.Selected == rowIdx, sweepIsRecommendedItem(spec.rec, it.Index), it.Status == core.SweepItemExcluded
				vStack(0, func() {
					restBg := pick(selected, t.Color.AccentSelection, pick(winner, design.StateScale(design.StateSuccess).SubtleBg.Alpha(.38), pick(it.Status == core.SweepItemRunning, t.Color.Active.SubtleBg.Alpha(.32), style.Transparent)))
					rowEl := ui.Row().Style(wFill, style.MinHeight(max(float32(48), captionLineHeight()+28)),
						style.Align(pick(layout.compact, style.Start, style.Center)), style.Gap(layout.colGap),
						style.Padding(t.Space.Inset.NestedX, layout.padX), sizeHeightTransition(), style.Background(restBg),
						style.Pressed(style.Background(t.Color.SurfacePressed)), styleIf(!selected, style.Hover(style.Background(t.Color.SurfaceHover))),
					)
					emitIf(selected, func() {
						rowEl.DrawOver(func(p *ui.Painter, r ui.Rect) {
							if r.H > 0 {
								p.Fill(ui.Rect{X: r.X, Y: r.Y, W: 2, H: r.H}, design.TokensOf().Color.Accent, 0)
							}
						})
					})
					rowEl.Children(func() {
						mainBtn := tblFlexEntry(layout.compact, fmt.Sprintf("sweep-row-%s-%d", spec.rec.ID, it.Index), t.Space.Rel.Tight, layout.colGap).Role(pick(layout.compact, ui.RoleButton, ui.RoleRow))
						selectRow := s.withNotify(func() { *spec.table.Selected, spec.table.selectedKey = rowIdx, it.Index })
						mainBtn.Focusable().FocusRingOffset(-2).Label(fmt.Sprintf("#%d", it.Index+1)).AccessSelected(selected).OnClick(selectRow).OnShortcut(0, ui.KeyEnter, selectRow)
						emitIf(selected, func() { mainBtn.Ref(&spec.table.focus) })
						var rowTips []string
						renderIdx := func(w float32, asCell bool) {
							lbl, sc := fmt.Sprintf("#%d", it.Index+1), design.StateScale(design.StateSuccess)
							box := hShrink(t.Space.Rel.Atomic, func() {
								centeredSlot(11, 11, func() { emitIf(winner, func() { svgGlyph(remixicon.Star, 11, sc.Fg) }) })
								boxOf(func() {
									capTxt(lbl, pick(winner, sc.Fg, pick(excluded, t.Color.FgTertiary, t.Color.FgSecondary)), style.FontWeight(pick(winner, style.Bold, style.Weight(400))), tnumSingle)
								}, style.MinWidth(boldStableWidth(lbl, t.Type.Caption)), noShrink)
							}).Style(styleIf(w > 0, style.Width(w)))
							emitIf(asCell, func() { box.Role(ui.RoleCell) })
						}
						renderStatus := func(w float32, asCell bool) {
							rw := rowOf(t.Space.Rel.Atomic, func() {
								isRun := spec.rec.State == core.SweepStateRunning && it.Status == core.SweepItemRunning
								badge(sweepItemStatusLabelFor(it.Status), sweepItemStateKind(it.Status), badgeOptions{Size: design.SizeSM, Style: pick(isRun, badgeDot, badgeSoft), Live: isRun})
								if flags := sweepStatusWarningFlags(spec.rec, it); len(flags) > 0 {
									tip := strings.Join(flags, tr("common.list_separator"))
									if chip := overflowBadgeChip(len(flags), tip); chip.Valid() {
										chip.Label(fmt.Sprintf("+%d · %s", len(flags), tip))
									}
								}
							}, noShrink, style.MinWidth(0), style.Wrap(true), styleIf(w > 0, style.Width(w)))
							emitIf(asCell, func() { rw.Role(ui.RoleCell) })
						}
						renderReasons := func() {
							for _, reason := range [2]string{sweepExcludeSummary(it), pick(it.Status == core.SweepItemSmokeBlocked, sweepSmokeSummaryText(spec.rec, it), "")} {
								emitIf(reason != "", func() {
									appendTruncatedTip(&rowTips, tertiaryCaption(reason).Style(singleMin0).TruncateMiddle(), reason, t.Type.Caption, 400)
								})
							}
						}
						renderIdentity := func(asCell bool) {
							titleFg, subFg := pick(excluded, t.Color.FgTertiary, t.Color.FgPrimary), pick(excluded, t.Color.FgTertiary, t.Color.FgSecondary)
							if spec.kind != sweepTableRound1 && spec.kind != sweepTableRound2 {
								cell := vGrow(t.Space.Rel.Atomic, func() {
									hWrap(t.Space.Rel.Tight, func() { renderSweepParamChipsOn(spec.rec, it, excluded, selected) })
									renderReasons()
								})
								emitIf(asCell, func() { cell.Role(ui.RoleCell) })
								return
							}
							cell := rowOf(t.Space.Rel.Tight, func() {
								modelIconBox(s.modelIconHint(it.Request.Model), 28, t.Radius.SM)
								vGrow(t.Space.Rel.Atomic, func() {
									fillRow(t.Space.Rel.Tight, func() {
										appendTruncatedTip(&rowTips, bodyTxt(it.Request.Model, titleFg, style.FontWeight(600), singleMin0, style.Shrink(1)).TruncateMiddle(), it.Request.Model, t.Type.Body, 600)
										emitIf(spec.kind == sweepTableRound1 && slices.Contains(spec.promoted, it.Index), func() { smBadge(tr("sweep.combo.promoted"), design.StateSuccess, badgeOutline) })
									})
									emitIf(spec.kind == sweepTableRound2, func() {
										hWrap(t.Space.Rel.Atomic, func() { renderSweepParamChipsOn(spec.rec, it, excluded, selected) })
									})
									isR2 := spec.kind == sweepTableRound2
									iconSz, engSz, engFg := pick(isR2, float32(11), float32(12)), pick(isR2, t.Type.ShellLabel, t.Type.Caption), pick(isR2, t.Color.FgTertiary, subFg)
									fillRow(t.Space.Rel.Atomic, func() {
										renderBrandEngineIcon(s.engineIconHint(it.Request.Engine), iconSz, engFg)
										appendTruncatedTip(&rowTips, txtOf(it.Request.Engine, engSz, engFg, singleMin0, style.Shrink(1)).TruncateMiddle(), it.Request.Engine, engSz, 400)
									})
									renderReasons()
								})
							}, growMin0)
							emitIf(asCell, func() { cell.Role(ui.RoleCell) })
						}
						pass, flips := summarizeSweepPassRate(it.Metrics), formatSweepPairedFlips(it.PairedFlips)
						speedStr, memStr := formatSweepSpeed(it.Metrics, core.SweepDisplayMetric(spec.rec)), formatSweepPeakMemory(it.Metrics)
						renderFlips := func(withTip bool) {
							emitIf(flips != "", func() {
								el := shellTxt(flips, sweepPairedFlipsColor(it.PairedFlips), tnumSingle, style.MinWidth(0))
								emitIf(withTip, func() { hoverTooltipIfTruncated(el, flips, flips, t.Type.ShellLabel, 400) })
							})
						}
						mainBtn.Children(func() {
							if layout.compact {
								fillRow(layout.colGap, func() { renderIdx(0, false); renderIdentity(false); renderStatus(0, false) })
								collapseReveal(fmt.Sprintf("sweep-compact-metrics-%s-%d", spec.rec.ID, it.Index), pass.hasValue || speedStr != "—" || memStr != "—", 0, func() {
									hWrap(t.Space.Rel.Group, func() {
										emitIf(pass.hasValue, func() {
											hCenter(t.Space.Rel.Atomic, func() {
												renderPassVal(pass)
												renderFlips(false)
												emitIf(pass.complete, func() { reportRatioBar(pass.ratio, 44, 4, pass.dot) })
											})
										})
										emitIf(speedStr != "—", func() { renderSpeed(it, speedStr, winner, 600) })
										emitIf(memStr != "—", func() { captionNum(memStr).Style(style.SingleLine(true)) })
									}).Style(style.MinHeight(captionLineHeight()))
								})
								return
							}
							renderIdx(layout.idxW, true)
							renderIdentity(true)
							renderStatus(layout.statusW, true)
							lineH := captionLineHeight()
							tblColStack(layout.passW, t.Space.Rel.Atomic, func() {
								rowOf(t.Space.Rel.Atomic, func() { tblOrDash(pass.hasValue, func() { renderPassVal(pass) }) }, style.MinHeight(lineH), style.MinWidth(0))
								renderFlips(true)
								boxOf(func() { emitIf(pass.hasValue && pass.complete, func() { miniProgressBar(pass.ratio, pass.dot, 92) }) }, wFill, style.Height(4))
							}, style.MinHeight(lineH+8), style.Justify(style.Center)).Role(ui.RoleCell)
							tblColRow(layout.speedW, 0, true, func() { renderSpeed(it, speedStr, winner, 500) }).Role(ui.RoleCell)
							tblColRow(layout.memW, 0, true, func() {
								el := capTxt(memStr, pick(memStr == "—", t.Color.FgTertiary, t.Color.FgSecondary), tnumSingle)
								emitIf(memStr != "—", func() { hoverTooltipIfTruncated(el, memStr, memStr, t.Type.Caption, 400) })
							}).Role(ui.RoleCell)
						})
						emitIf(len(rowTips) > 0, func() { design.Tooltip(mainBtn, strings.Join(rowTips, " · ")) })
						rowEls[rowIdx] = mainBtn
						applyHoverPressBg(ui.ButtonBase().Key(fmt.Sprintf("sweep-row-toggle-%s-%d", spec.rec.ID, it.Index)).
							Style(style.Width(layout.toggleW), style.Height(layout.toggleW), noShrink, style.Radius(t.Radius.Control), centerXY).
							Label(trf(pick(selected, "sweep.action.collapse_row", "sweep.action.expand_row"), "index", it.Index+1)).Expanded(selected),
							style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false).OnClick(notifyClick(func() {
							if *spec.table.Selected == rowIdx {
								*spec.table.Selected, spec.table.selectedKey = -1, nil
								setMap(&r.dismissedAutoExpand, spec.kind, true)
							} else {
								*spec.table.Selected, spec.table.selectedKey = rowIdx, it.Index
							}
						})).Children(func() {
							svgGlyph(pick(selected, remixicon.ChevronUp, remixicon.ChevronDown), 14, pick(selected, t.Color.FgPrimary, t.Color.FgTertiary))
						})
					})
					collapseReveal(fmt.Sprintf("sweep-detail-wrap-%s-%d", spec.rec.ID, it.Index), selected, 0, func() { s.renderSweepItemDetail(spec.rec, it, r, spec.table, layout) })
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
