package design

import (
	"maps"
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// TableState keeps the column layout and sort order of a Table.
type TableState struct {
	Columns ui.TableLayout
	Sort    *ui.SortOrder
	OnSort  func()

	drag tableDrag
	rev  *ui.Signal[uint64]
}

func (s *TableState) track() {
	if s.rev != nil {
		s.rev.Get()
	}
}

func (s *TableState) touch() {
	if s.rev != nil {
		s.rev.Set(s.rev.Peek() + 1)
	}
}

type tableDrag struct {
	id            string
	startX        float32
	dx            float32
	moving        bool
	suppressClick bool
}

type tableColumns struct {
	state   *TableState
	columns []ui.TableColumn
	order   []int
}

func tableColumnID(col *ui.TableColumn) string {
	if col.ID != "" {
		return col.ID
	}
	return col.Title
}

func newTableColumns(s *TableState, columns []ui.TableColumn) *tableColumns {
	l := &tableColumns{state: s, columns: columns}
	var movable []int
	for _, id := range s.Columns.Order {
		j := slices.IndexFunc(columns, func(col ui.TableColumn) bool { return tableColumnID(&col) == id })
		if j >= 0 && !columns[j].Fixed && !slices.Contains(movable, j) {
			movable = append(movable, j)
		}
	}
	for j := range columns {
		if !columns[j].Fixed && !slices.Contains(movable, j) {
			movable = append(movable, j)
		}
	}
	for j := range columns {
		if columns[j].Fixed {
			l.order = append(l.order, j)
		} else {
			l.order = append(l.order, movable[0])
			movable = movable[1:]
		}
	}
	return l
}

func (l *tableColumns) orderPos(colIdx int) int {
	l.state.track()
	if pos := slices.Index(l.order, colIdx); pos >= 0 {
		return pos
	}
	return colIdx
}

func (l *tableColumns) leastWidth() float32 {
	l.state.track()
	var total float32
	for _, j := range l.order {
		if w, ok := l.width(&l.columns[j]); ok {
			total += w
		} else {
			total += l.flexMin(&l.columns[j])
		}
	}
	return total
}

func (l *tableColumns) flexMin(col *ui.TableColumn) float32 {
	c := ui.Current()
	return max(col.MinWidth, c.Theme().Space(15))
}

func (l *tableColumns) width(col *ui.TableColumn) (float32, bool) {
	w := col.Width
	if v, ok := l.state.Columns.Widths[tableColumnID(col)]; ok && !col.Fixed {
		w = v
	}
	if w <= 0 {
		return 0, false
	}
	return clampTableWidth(col, w), true
}

func clampTableWidth(col *ui.TableColumn, w float32) float32 {
	if col.MaxWidth > 0 {
		w = min(w, col.MaxWidth)
	}
	return max(w, col.MinWidth, 16)
}

func (l *tableColumns) setWidth(col *ui.TableColumn, w float32) {
	widths := maps.Clone(l.state.Columns.Widths)
	if widths == nil {
		widths = map[string]float32{}
	}
	widths[tableColumnID(col)] = clampTableWidth(col, w)
	l.state.Columns.Widths = widths
}

func (l *tableColumns) cells(role ui.AccessRole, fill func(col int)) []ui.Element {
	c := ui.Current()
	boxes := make([]ui.Element, len(l.columns))
	for j := range l.columns {
		col := &l.columns[j]
		colIdx := j
		box := ui.Row().Key(tableColumnID(col)).Role(role).Style(style.Dynamic(func() style.Attr {
			l.state.track()
			t := c.Theme()
			attrs := style.Of(
				style.Padding(t.Space(2), t.Space(3)),
				style.Align(style.Center),
				style.MinWidth(0),
				style.Overflow(style.Clip),
				style.Order(l.orderPos(colIdx)),
			)
			if w, ok := l.width(col); ok {
				attrs = style.Of(attrs, style.Width(w), style.NoShrink(true))
			} else {
				attrs = style.Of(attrs, style.Basis(0), style.Grow(1), style.Shrink(1), style.MinWidth(l.flexMin(col)))
			}
			switch col.Align {
			case style.Center:
				attrs = style.Of(attrs, style.Justify(style.Center))
			case style.End:
				attrs = style.Of(attrs, style.Justify(style.End))
			}
			return attrs
		}))
		box.Children(func() {
			if fill != nil {
				fill(colIdx)
			}
		})
		boxes[j] = box
	}
	return boxes
}

func (l *tableColumns) header() ui.Element {
	c := ui.Current()
	s := l.state
	head := ui.Row().Style(
		style.Width(style.Fill),
		style.Height(func() float32 { return c.Theme().Space(8) }),
		style.NoShrink(true),
		style.Align(style.Stretch),
		style.Overflow(style.Clip),
	).Role(ui.RoleRow)
	head.Children(func() {
		heads := l.cells(ui.RoleColumnHeader, func(j int) {
			col := &l.columns[j]
			id := tableColumnID(col)
			isSorted := func() bool {
				s.track()
				return s.Sort != nil && col.Sortable && s.Sort.Column == id
			}
			Text(col.Title).Style(
				style.SingleLine(true),
				style.FontWeight(style.Semibold),
				style.TextColor(func() style.Color {
					if isSorted() {
						return style.Palette.Text
					}
					return style.Palette.TextMuted
				}),
			)
			ui.Show(isSorted, func() {
				tableSortArrow(func() bool {
					s.track()
					return s.Sort != nil && s.Sort.Descending
				})
			})
		})
		for j := range l.columns {
			l.headerInput(heads, j, &l.columns[j])
		}
	})
	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.NoShrink(true), style.Background(style.Palette.Border)).Role(ui.RoleNone)
	return head
}

func (l *tableColumns) headerInput(heads []ui.Element, j int, col *ui.TableColumn) {
	c := ui.Current()
	s, h, id := l.state, heads[j], tableColumnID(col)
	if !col.Fixed {
		h.Style(style.Dynamic(func() style.Attr {
			s.track()
			if s.drag.moving && s.drag.id == id {
				return style.Of(
					style.X(s.drag.dx),
					style.Background(style.Palette.Text.Alpha(.1)),
					style.Opacity(.9),
					style.ZIndex(1),
				)
			}
			return style.Attr{}
		}))
		h.OnPointer(func(ev ui.PointerEvent) {
			if ev.Button != 0 {
				return
			}
			switch ev.Kind {
			case ui.PointerPress:
				s.drag = tableDrag{id: id, startX: ev.Window.X}
			case ui.PointerMove:
				if s.drag.id != id {
					return
				}
				s.drag.dx = ev.Window.X - s.drag.startX
				if !s.drag.moving && max(s.drag.dx, -s.drag.dx) > 4 {
					s.drag.moving = true
				}
				if s.drag.moving {
					l.move(heads)
					s.touch()
				}
			case ui.PointerRelease, ui.PointerCancel:
				if s.drag.id != id {
					return
				}
				moved := s.drag.moving
				lb := h.LayoutBounds()
				inside := ev.Kind == ui.PointerRelease && ev.X >= 0 && ev.X <= lb.W && ev.Y >= 0 && ev.Y <= lb.H
				s.drag = tableDrag{suppressClick: moved && inside}
				s.touch()
			}
		})
	}
	if s.Sort != nil && col.Sortable {
		h.OnClick(func() {
			if s.drag.suppressClick {
				s.drag.suppressClick = false
				return
			}
			if s.Sort.Column == id {
				s.Sort.Descending = !s.Sort.Descending
			} else {
				*s.Sort = ui.SortOrder{Column: id}
			}
			s.touch()
			if s.OnSort != nil {
				s.OnSort()
			}
		})
	}
	if col.Fixed {
		return
	}
	h.Children(func() {
		edge := ui.Box().Style(
			style.Position(style.Absolute),
			style.Top(0),
			style.Bottom(0),
			style.Right(0),
			style.Width(func() float32 { return c.Theme().Space(2) }),
			style.Cursor(style.CursorResizeEW),
			style.Disabled(style.Cursor(style.CursorDefault)),
		).Role(ui.RoleNone)
		var resizing bool
		var startX, startW float32
		edge.OnPointer(func(ev ui.PointerEvent) {
			if ev.Button != 0 {
				return
			}
			switch ev.Kind {
			case ui.PointerPress:
				pos := slices.Index(l.order, j)
				for m := 0; m < pos; m++ {
					colIdx := l.order[m]
					if _, ok := l.width(&l.columns[colIdx]); !ok {
						l.setWidth(&l.columns[colIdx], heads[colIdx].Bounds().W)
					}
				}
				w, ok := l.width(col)
				if !ok {
					w = h.Bounds().W
				}
				resizing = true
				startX = ev.Window.X
				startW = w
			case ui.PointerMove:
				if !resizing {
					return
				}
				l.setWidth(col, startW+(ev.Window.X-startX))
				s.touch()
			case ui.PointerRelease, ui.PointerCancel:
				resizing = false
			}
		})
		edge.Draw(func(p *ui.Painter, r ui.Rect) {
			color := style.Palette.Border
			if !p.Disabled() && (p.Hovered() || p.Pressed()) {
				color = style.Palette.TextMuted
			}
			p.Fill(ui.Rect{X: r.X + r.W - 1, Y: r.Y + r.H/4, W: 1, H: r.H / 2}, color, 0)
		})
	})
}

func (l *tableColumns) move(heads []ui.Element) {
	s := l.state
	at := slices.IndexFunc(l.order, func(j int) bool { return tableColumnID(&l.columns[j]) == s.drag.id })
	if at < 0 {
		return
	}
	to := at
	switch {
	case s.drag.dx > 0 && at+1 < len(l.order):
		if next := heads[l.order[at+1]].Bounds(); next.W > 0 && s.drag.dx > next.W/2 {
			to = at + 1
		}
	case s.drag.dx < 0 && at > 0:
		if prev := heads[l.order[at-1]].Bounds(); prev.W > 0 && -s.drag.dx > prev.W/2 {
			to = at - 1
		}
	}
	if to == at || l.columns[l.order[to]].Fixed {
		return
	}
	w := heads[l.order[to]].Bounds().W
	if to > at {
		s.drag.startX += w
		s.drag.dx -= w
	} else {
		s.drag.startX -= w
		s.drag.dx += w
	}
	l.order[at], l.order[to] = l.order[to], l.order[at]
	ids := make([]string, len(l.order))
	for k, j := range l.order {
		ids[k] = tableColumnID(&l.columns[j])
	}
	s.Columns.Order = ids
}

func tableSortArrow(descending func() bool) {
	c := ui.Current()
	var desc bool
	el := ui.Box().Style(
		style.Width(10),
		style.Height(10),
		style.NoShrink(true),
		style.Margin(func() style.Edges { return style.Pad(0, 0, 0, c.Theme().Space(1)) }),
	).Role(ui.RoleNone)
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		var path ui.Path
		if desc {
			path.MoveTo(r.X+r.W*.1, r.Y+r.H*.3).LineTo(r.X+r.W*.5, r.Y+r.H*.7).LineTo(r.X+r.W*.9, r.Y+r.H*.3)
		} else {
			path.MoveTo(r.X+r.W*.1, r.Y+r.H*.7).LineTo(r.X+r.W*.5, r.Y+r.H*.3).LineTo(r.X+r.W*.9, r.Y+r.H*.7)
		}
		p.StrokePath(&path, 1.5, style.Palette.TextMuted)
	})
	ui.Effect(func() {
		desc = descending()
		el.Repaint()
	})
}

type tableScopeKey struct{}
type tableScope struct {
	layout *tableColumns
	rows   []ui.Element
}

// Table builds a non-virtualized table of TableRows under a header of columns.
func Table(state *TableState, columns []ui.TableColumn, rows func()) ui.Element {
	if state == nil {
		state = &TableState{}
	}
	if state.rev == nil {
		state.rev = ui.NewSignal(uint64(0))
	}
	state.drag = tableDrag{}
	layout := newTableColumns(state, columns)
	e := ui.Column().Style(
		style.Width(style.Fill),
		style.MinWidth(layout.leastWidth),
		style.Overflow(style.Clip),
	).Role(ui.RoleTable)
	slot := windowState(tableScopeKey{}, func() *tableScope { return nil })
	previous := *slot
	scope := &tableScope{layout: layout}
	*slot = scope
	defer func() { *slot = previous }()
	e.Children(func() {
		layout.header()
		if rows != nil {
			rows()
		}
	})
	for i, row := range scope.rows {
		rowIdx := i
		focus := func(j int) {
			if j >= 0 && j < len(scope.rows) {
				scope.rows[j].Focus()
				scope.rows[j].ScrollIntoView(ui.ScrollIntoViewOptions{})
			}
		}
		row.OnShortcut(0, ui.KeyUp, func() { focus(rowIdx - 1) }).
			OnShortcut(0, ui.KeyDown, func() { focus(rowIdx + 1) }).
			OnShortcut(0, ui.KeyHome, func() { focus(0) }).
			OnShortcut(0, ui.KeyEnd, func() { focus(len(scope.rows) - 1) })
	}
	return e
}

// TableRow builds one row of a Table with aligned column cells.
func TableRow(key any, label string, selected bool, cell func(col int)) ui.Element {
	c := ui.Current()
	slot := windowState(tableScopeKey{}, func() *tableScope { return nil })
	if slot == nil || *slot == nil {
		panic("design.TableRow: outside Table")
	}
	scope := *slot
	bg := style.Transparent
	switch {
	case selected:
		bg = style.Palette.Text.Alpha(.1)
	case len(scope.rows)%2 == 1:
		bg = style.Palette.Text.Alpha(.025)
	}
	e := ui.ButtonBase().Key(key).Label(label).Role(ui.RoleRow).Style(
		style.Width(style.Fill),
		style.MinWidth(0),
		style.MinHeight(func() float32 { return c.Theme().Space(8) }),
		style.Justify(style.Start),
		style.Align(style.Stretch),
		style.Gap(0),
		style.Radius(func() float32 { return c.Theme().Radius }),
		style.Background(bg),
		style.TextColor(style.Palette.Text),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		style.Pressed(style.Background(style.Palette.SurfacePressed)),
		style.Checked(style.Background(style.Palette.Text.Alpha(.1))),
	).FocusRing(true).Selected(selected)
	scope.rows = append(scope.rows, e)
	e.Children(func() { scope.layout.cells(ui.RoleCell, cell) })
	return e
}
