package pages

import (
	"fmt"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

type pageTableViewportSpec struct {
	normCols   []ui.TableColumn
	least      float32
	winW, winH float32
	effectiveW float32
	contentW   float32
	padR       float32
	padB       float32
	scrollBoth bool
	canLeft    bool
	canRight   bool
	fadeFrac   float32
}

func pageTableMinColWidth(col ui.TableColumn, minFlex float32) float32 {
	c := ui.Current()
	w := max(col.MinWidth, minFlex)
	if col.Title != "" {
		tw := cachedMeasureTextWidth(col.Title, design.TokensOf().Type.Body, 600, false)
		need := tw + ui.Untrack(c.Theme).Space(5) + 8
		if col.Sortable {
			need += 14
		}
		if need > w {
			w = need
		}
	}
	return w
}

func pageTableNormalizedColumns(columns []ui.TableColumn) []ui.TableColumn {
	c := ui.Current()
	minFlex := ui.Untrack(c.Theme).Rem(5.5)
	out := make([]ui.TableColumn, len(columns))
	for i, col := range columns {
		if col.Width <= 0 && !col.Fixed {
			col.MinWidth = pageTableMinColWidth(col, minFlex)
		} else if col.Sortable && col.Width > 0 && !col.Fixed {
			col.Width = max(col.Width, pageTableMinColWidth(col, 0))
		}
		out[i] = col
	}
	return out
}

func pageTableLeastWidth(s *pageTableState, columns []ui.TableColumn) float32 {
	c := ui.Current()
	var least float32
	minFlex := ui.Untrack(c.Theme).Rem(5.5)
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
			least += pageTableMinColWidth(col, minFlex)
		}
	}
	return least
}

func syncPageTableSelection(s *pageTableState, count int) {
	s.clicked, s.submitted = s.pendingClick, s.pendingSubmit
	s.pendingClick, s.pendingSubmit = false, false
	if s.Selected == nil {
		index := -1
		s.Selected = &index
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
	sig := s.selectedSignal()
	if sig.Peek() != *s.Selected {
		sig.Set(*s.Selected)
	}
}

func resolvePageTableEffectiveWidth(s *pageTableState, host ui.Element, winW float32) float32 {
	effectiveW := s.lastViewportW
	if hostW := host.Size().Get().Width; hostW > 0 {
		effectiveW = hostW
	} else if hostW := host.LayoutBounds().W; hostW > 0 {
		effectiveW = hostW
	}
	if s.lastWinW > 0 && s.lastWinW != winW && (effectiveW <= 0 || effectiveW == s.lastViewportW) {
		if design.HasContainerWidthHint() {
			effectiveW = estimatedContentWidth()
		} else if s.lastViewportW > 0 {
			effectiveW = max(float32(200), s.lastViewportW+(winW-s.lastWinW))
		}
	}
	if effectiveW > 0 {
		return effectiveW
	}
	if est := estimatedContentWidth(); est > 0 {
		return est
	}
	return winW
}

func computePageTableViewportSpec(
	s *pageTableState,
	host ui.Element,
	scroll *ui.ScrollState,
	normCols []ui.TableColumn,
	least float32,
	count int,
) pageTableViewportSpec {
	c := ui.Current()
	winSize := c.Size().Get()
	winW, winH := winSize.Width, winSize.Height
	effectiveW := resolvePageTableEffectiveWidth(s, host, winW)
	maxY, maxX, curX := scroll.MaxY(), scroll.MaxX(), scroll.X()
	needsV := maxY > 0.5 || (s.lastViewportW == 0 && !s.unboundedVertical && count > 10)
	var padR float32
	if needsV {
		padR = scrollbarGutter
	}
	contentW := max(float32(0), effectiveW-padR)
	scrollBoth := contentW > 0 && contentW < least
	var padB float32
	if scrollBoth || maxX > 0.5 {
		padB = scrollbarGutter
	}
	fadeFrac := float32(0.06)
	if contentW > 0 {
		fadeFrac = min(0.12, max(0.03, 24/contentW))
	}
	return pageTableViewportSpec{
		normCols:   normCols,
		least:      least,
		winW:       winW,
		winH:       winH,
		effectiveW: effectiveW,
		contentW:   contentW,
		padR:       padR,
		padB:       padB,
		scrollBoth: scrollBoth,
		canLeft:    scrollBoth && curX > 1,
		canRight:   scrollBoth && maxX > 1 && curX < maxX-1,
		fadeFrac:   fadeFrac,
	}
}

func syncPageTableViewportBounds(s *pageTableState, viewport ui.Element, spec pageTableViewportSpec) {
	s.lastPadR, s.lastPadB = spec.padR, spec.padB
	if sz := viewport.Size().Get(); sz.Width > 0 {
		s.lastViewportW = sz.Width
		if sz.Height > 0 {
			s.lastViewportH = sz.Height
		}
		s.lastWinW, s.lastWinH = spec.winW, spec.winH
		return
	}
	if b := viewport.LayoutBounds(); b.W > 0 {
		s.lastViewportW = b.W
		if b.H > 0 {
			s.lastViewportH = b.H
		}
		s.lastWinW, s.lastWinH = spec.winW, spec.winH
	}
}

func renderPageTableContent(
	s *pageTableState,
	viewport ui.Element,
	label string,
	normCols []ui.TableColumn,
	specFn func() pageTableViewportSpec,
	count int,
	cell func(int, int),
) {
	rows := make([]ui.Element, count)
	var pendingGutterRow ui.Element
	tbl := design.Table(&s.layout, normCols, func() {
		for i := range count {
			rows[i] = renderPageTableRow(s, viewport, i, cell, func(r ui.Element) {
				pendingGutterRow = r
				ensurePageTableRowClearsBottomGutter(s, viewport, r)
			})
		}
	}).Style(
		style.NoShrink(true),
		style.Width(func() style.Length {
			sp := specFn()
			if sp.scrollBoth && sp.contentW > 0 {
				return style.Px(max(sp.contentW, sp.least))
			}
			return style.Fill
		}),
	).Label(label)
	_ = tbl
	scroll := s.scrollState()
	watchChanges(scroll.Y, func(_, _ float32) {
		if pendingGutterRow.Valid() {
			r := pendingGutterRow
			pendingGutterRow = ui.Element{}
			ensurePageTableRowClearsBottomGutter(s, viewport, r)
		}
	})
	if i := selectedRow(s, count); i >= 0 {
		rows[i].Ref(&s.focus)
	}
}

func ensurePageTableRowClearsBottomGutter(s *pageTableState, viewport, row ui.Element) {
	if s == nil || s.lastPadB <= 0 || !viewport.Valid() || !row.Valid() {
		return
	}
	vpB := viewport.Bounds()
	rowB := row.Bounds()
	if vpB.H <= 0 || rowB.H <= 0 {
		return
	}
	visibleBottom := vpB.Y + vpB.H - s.lastPadB
	if overshoot := (rowB.Y + rowB.H) - visibleBottom; overshoot > 0.5 {
		scroll := s.scrollState()
		targetY := min(scroll.MaxY(), scroll.Y()+overshoot)
		if targetY > scroll.Y()+0.25 {
			scroll.ScrollTo(scroll.X(), targetY)
		}
	}
}

func renderPageTableRow(s *pageTableState, viewport ui.Element, i int, cell func(int, int), onFocusRow func(ui.Element)) ui.Element {
	t := design.TokensOf()
	key := s.Key(i)
	rowLabel := fmt.Sprint(key)
	if s.Label != nil {
		rowLabel = s.Label(i)
	}
	selSig := s.selectedSignal()
	isSelected := func() bool { return selSig.Get() == i }
	row := design.TableRow(key, rowLabel, *s.Selected == i, func(col int) { cell(i, col) }).FocusRingOffset(-2)
	selectRow := func() {
		*s.Selected, s.selectedKey = i, key
		selSig.Set(i)
		s.focus = row
	}
	row.Selected(isSelected).AccessSelected(isSelected).Style(
		style.Hover(style.Background(t.Color.SurfaceHover)),
		style.Pressed(style.Background(style.Palette.SurfacePressed)),
		style.When(isSelected, style.Of(
			style.Background(t.Color.AccentSelection),
			style.TextColor(t.Color.FgPrimary),
		)),
	).OnClick(func() {
		selectRow()
		s.clicked, s.pendingClick = true, true
		notifyActiveView()
	}).OnFocus(func(focused bool) {
		if focused {
			selectRow()
			if onFocusRow != nil {
				onFocusRow(row)
			}
		}
	}).OnShortcut(0, ui.KeyEnter, func() {
		selectRow()
		s.submitted, s.pendingSubmit = true, true
		notifyActiveView()
	}).OnPointer(func(ev ui.PointerEvent) {
		if ev.Kind == ui.PointerPress && ev.Clicks == 2 && ev.Button == 0 {
			selectRow()
			s.submitted, s.pendingSubmit = true, true
			notifyActiveView()
		}
	})
	return row
}

func renderPageTableScrollButtons(s *pageTableState, label string, specFn func() pageTableViewportSpec) {
	scroll := s.scrollState()
	// Only render header-aligned scroll chevrons while the table header sits at Top(0);
	// once scrolled vertically, data rows occupy Top(0) and the bottom overlay bar owns horizontal scrolling.
	ui.Show(func() bool { return scroll.Y() <= 1 && specFn().canLeft }, func() {
		renderPageTableScrollButton(s, "tbl-left-"+label, true, specFn)
	})
	ui.Show(func() bool { return scroll.Y() <= 1 && specFn().canRight }, func() {
		renderPageTableScrollButton(s, "tbl-right-"+label, false, specFn)
	})
}

func renderPageTableScrollButton(s *pageTableState, key string, left bool, specFn func() pageTableViewportSpec) {
	c := ui.Current()
	t := design.TokensOf()
	scroll := s.scrollState()
	ariaKey := "common.scroll_right"
	if left {
		ariaKey = "common.scroll_left"
	}
	attrs := []style.Attr{
		style.Position(style.Absolute),
		style.Top(0),
		style.Height(func() float32 { return c.Theme().Space(8) }),
		style.Width(20),
		style.Align(style.Center),
		style.Justify(style.Center),
	}
	if left {
		attrs = append(attrs, style.Left(0))
	} else {
		attrs = append(attrs, style.Right(func() float32 { return specFn().padR }))
	}
	btn := ui.ButtonBase().Key(key).Style(attrs...).Label(tr(ariaKey))
	btn.Children(func() { drawQuietChevron(left, t.Color.FgSecondary) })
	btn.OnClick(func() {
		curX := ui.Untrack(scroll.X)
		curY := ui.Untrack(scroll.Y)
		maxX := ui.Untrack(scroll.MaxX)
		sp := ui.Untrack(specFn)
		step := max(float32(120), sp.contentW*0.6)
		targetX := min(maxX, curX+step)
		if left {
			targetX = max(0, curX-step)
		}
		scroll.ScrollTo(targetX, curY, ui.Smooth)
	})
}
