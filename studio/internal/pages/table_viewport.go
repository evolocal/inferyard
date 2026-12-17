package pages

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func syncPageTableSelection(s *pageTableState, count int) {
	s.clicked, s.submitted = false, false
	if s.Selected == nil {
		index := -1
		s.Selected = &index
	}
	if s.selectedKey == nil {
		return
	}
	*s.Selected = -1
	for i := range count {
		if s.Key(i) == s.selectedKey {
			*s.Selected = i
			break
		}
	}
}

func resolvePageTableEffectiveWidth(c *ui.Context, s *pageTableState, host ui.Element, winW float32) float32 {
	effectiveW := s.lastViewportW
	if hostW := host.LayoutBounds().W; hostW > 0 {
		effectiveW = hostW
	}
	if s.lastWinW > 0 && s.lastWinW != winW && (effectiveW <= 0 || effectiveW == s.lastViewportW) {
		if design.HasContainerWidthHint(c) {
			effectiveW = estimatedContentWidth(c)
		} else if s.lastViewportW > 0 {
			effectiveW = max(float32(200), s.lastViewportW+(winW-s.lastWinW))
		}
	}
	if effectiveW > 0 {
		return effectiveW
	}
	if est := estimatedContentWidth(c); est > 0 {
		return est
	}
	return winW
}

func computePageTableViewportSpec(c *ui.Context, s *pageTableState, host ui.Element, columns []ui.TableColumn, count int) pageTableViewportSpec {
	normCols := pageTableNormalizedColumns(c, columns)
	least := pageTableLeastWidth(c, s, normCols)
	winW, winH := c.Size()
	effectiveW := resolvePageTableEffectiveWidth(c, s, host, winW)
	needsV := s.scroll.MaxY > 0.5
	if !needsV && !s.unboundedVertical && count > 0 {
		estH := c.Theme().Space(9) + float32(count)*c.Theme().Space(10)
		switch {
		case s.lastViewportH > 0 && estH > s.lastViewportH-s.lastPadB+0.5:
			needsV = true
		case s.lastViewportW == 0 && count > 5:
			needsV = true
		}
	}
	var padR float32
	if needsV {
		padR = scrollbarGutter
	}
	contentW := max(float32(0), effectiveW-padR)
	scrollBoth := contentW > 0 && contentW < least
	var padB float32
	if scrollBoth || s.scroll.MaxX > 0.5 {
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
		canLeft:    scrollBoth && s.scroll.X > 1,
		canRight:   scrollBoth && s.scroll.MaxX > 1 && s.scroll.X < s.scroll.MaxX-1,
		fadeFrac:   fadeFrac,
	}
}

func syncPageTableViewportBounds(c *ui.Context, s *pageTableState, viewport ui.Element, spec pageTableViewportSpec) {
	padChanged := s.lastPadR != spec.padR || s.lastPadB != spec.padB
	s.lastPadR, s.lastPadB = spec.padR, spec.padB
	if b := viewport.LayoutBounds(); b.W > 0 {
		prevNeedsH := s.lastViewportW > 0 && max(float32(0), s.lastViewportW-spec.padR) < spec.least
		nextNeedsH := max(float32(0), b.W-spec.padR) < spec.least
		s.lastViewportW = b.W
		if b.H > 0 {
			s.lastViewportH = b.H
		}
		s.lastWinW, s.lastWinH = spec.winW, spec.winH
		s.zeroWidthProbed = false
		if nextNeedsH != spec.scrollBoth || prevNeedsH != nextNeedsH || padChanged {
			c.After(time.Millisecond)
		}
		return
	}
	if s.lastViewportW == 0 && (!s.zeroWidthProbed || spec.winW != s.lastWinW || spec.winH != s.lastWinH) {
		s.zeroWidthProbed = true
		s.lastWinW, s.lastWinH = spec.winW, spec.winH
		c.After(time.Millisecond)
	}
}

func renderPageTableContent(c *ui.Context, s *pageTableState, label string, spec pageTableViewportSpec, count int, cell func(int, int)) {
	rows := make([]ui.Element, count)
	tbl := components.Table(c, &s.layout, spec.normCols, func() {
		for i := range count {
			rows[i] = renderPageTableRow(c, s, i, cell)
		}
	}).Shrink(0).Label(label)
	if spec.scrollBoth && spec.contentW > 0 {
		tbl.Width(max(spec.contentW, spec.least))
	}
	if i := selectedRow(s, count); i >= 0 {
		rows[i].Bind(&s.focus)
	}
}

func renderPageTableRow(c *ui.Context, s *pageTableState, i int, cell func(int, int)) ui.Element {
	t := tokens(c)
	key := s.Key(i)
	rowLabel := fmt.Sprint(key)
	if s.Label != nil {
		rowLabel = s.Label(i)
	}
	selected := *s.Selected == i
	row := components.TableRow(c, key, rowLabel, selected, func(col int) { cell(i, col) }).FocusRingOffset(-2)
	clicked := row.Clicked()
	submit := row.Shortcut(0, ui.KeyEnter) || row.DoubleClicked()
	if clicked || row.Focused() || submit {
		*s.Selected, s.selectedKey = i, key
		selected = true
		row.AccessSelected(true)
	}
	if selected {
		row.Background(t.Color.AccentSelection).TextColor(t.Color.FgPrimary)
	} else if !row.Pressed() && row.Hovered() {
		row.Background(t.Color.SurfaceHover)
	}
	if clicked {
		s.clicked = true
	}
	if submit {
		s.submitted = true
	}
	return row
}

func renderPageTableScrollButtons(c *ui.Context, s *pageTableState, label string, spec pageTableViewportSpec) {
	// Only render header-aligned scroll chevrons while the table header sits at Top(0);
	// once scrolled vertically, data rows occupy Top(0) and the bottom overlay bar owns horizontal scrolling.
	if s.scroll.Y > 1 {
		return
	}
	step := max(float32(120), spec.contentW*0.6)
	if spec.canLeft {
		renderPageTableScrollButton(c, s, "tbl-left-"+label, true, 0, max(0, s.scroll.X-step))
	}
	if spec.canRight {
		renderPageTableScrollButton(c, s, "tbl-right-"+label, false, spec.padR, min(s.scroll.MaxX, s.scroll.X+step))
	}
}

func renderPageTableScrollButton(c *ui.Context, s *pageTableState, key string, left bool, rightInset, targetX float32) {
	t := tokens(c)
	ariaKey := "common.scroll_right"
	if left {
		ariaKey = "common.scroll_left"
	}
	btn := ui.ButtonBase(c.Key(key)).Absolute().Top(0).Height(c.Theme().Space(8)).Width(20).
		AlignItems(ui.Center).Justify(ui.Center).Label(tr(c, ariaKey))
	if left {
		btn.Left(0)
	} else {
		btn.Right(rightInset)
	}
	btn.Children(func() { drawQuietChevron(c, left, t.Color.FgSecondary) })
	if btn.Clicked() {
		s.scroll.ScrollTo(targetX, s.scroll.Y, ui.Smooth)
	}
}
