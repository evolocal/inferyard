package pages

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

type pageOverlayLandmarkEntry struct {
	id uint64
	lm design.ScrollbarLandmark
}

type pageOverlayRegistry struct {
	rev        *ui.Signal[uint64]
	generation uint64
	nextID     uint64
	building   bool
	scrollEl   ui.Element
	scrollSt   *ui.ScrollState
	landmarks  []pageOverlayLandmarkEntry
	groupLabel func(scrollY float32) string
}

func pageOverlaySlot() *pageOverlayRegistry {
	return pageWindowState("pages.page_overlay_registry", func() pageOverlayRegistry {
		return pageOverlayRegistry{rev: ui.NewSignal(uint64(0))}
	})
}

func notifyOverlayRegistry(reg *pageOverlayRegistry) {
	if reg == nil || reg.building || reg.rev == nil {
		return
	}
	rev := reg.rev
	if c := ui.Current(); c != nil {
		c.Post(func() { rev.Update(func(n uint64) uint64 { return n + 1 }) })
		return
	}
	rev.Update(func(n uint64) uint64 { return n + 1 })
}

func resetPageOverlayRegistry() *pageOverlayRegistry {
	reg := pageOverlaySlot()
	if reg != nil {
		reg.generation++
		reg.landmarks = reg.landmarks[:0]
		reg.groupLabel = nil
		reg.scrollEl = ui.Element{}
		reg.scrollSt = nil
	}
	return reg
}

func (r *pageOverlayRegistry) snapshotLandmarks() []design.ScrollbarLandmark {
	if r == nil || len(r.landmarks) == 0 {
		return nil
	}
	out := make([]design.ScrollbarLandmark, len(r.landmarks))
	for i, entry := range r.landmarks {
		out[i] = entry.lm
	}
	return out
}

func registerPageLandmark(label, preview, tag string, target ui.Element) {
	if label == "" {
		return
	}
	reg := pageOverlaySlot()
	if reg == nil {
		return
	}
	reg.nextID++
	id := reg.nextID
	gen := reg.generation
	reg.landmarks = append(reg.landmarks, pageOverlayLandmarkEntry{
		id: id,
		lm: design.ScrollbarLandmark{
			Label:   label,
			Preview: preview,
			Tag:     tag,
			Target:  target,
		},
	})
	notifyOverlayRegistry(reg)
	c := ui.Current()
	ui.OnCleanup(func() {
		if reg.generation != gen {
			return
		}
		for i, entry := range reg.landmarks {
			if entry.id == id {
				reg.landmarks = append(reg.landmarks[:i], reg.landmarks[i+1:]...)
				if !reg.building && reg.rev != nil {
					rev := reg.rev
					if c != nil {
						c.Post(func() { rev.Update(func(n uint64) uint64 { return n + 1 }) })
					}
				}
				break
			}
		}
	})
}

func registerPageGroupLabel(fn func(scrollY float32) string) {
	if reg := pageOverlaySlot(); reg != nil {
		reg.groupLabel = fn
		notifyOverlayRegistry(reg)
	}
}

func renderPageLandmarkSection(key, label string, body func()) {
	el := ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0))
	el.Children(body)
	registerPageLandmark(label, "", "", el)
}

func renderPageScrollOverlay(page string, pageSt *ui.ScrollState, swap design.ViewSwap, body func()) {
	if pageSt == nil {
		pageSt = ui.NewScrollState()
	}
	host := ui.Column().Key("page-scroll-host-"+page).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill))
	swap.Enter(host)
	reg := resetPageOverlayRegistry()
	host.Children(func() {
		scroll := ui.ScrollView().Key(page).Style(
			style.Grow(1),
			style.MinHeight(0),
			style.Width(style.Fill),
			style.Padding(func() style.Edges {
				t := design.TokensOf()
				return style.Pad(t.Space.Inset.NestedY, t.Space.Inset.Page, t.Space.Inset.Page, t.Space.Inset.Page)
			}),
		).TrackScroll(pageSt).Scrollbars(false)

		scrollRect := scroll.Bounds()
		if scrollRect.W <= 0 || scrollRect.H <= 0 {
			scrollRect = scroll.LayoutBounds()
		}
		if reg != nil {
			reg.scrollEl = scroll
			reg.scrollSt = pageSt
			reg.building = true
			ui.OnCleanup(func() {
				if reg.scrollEl == scroll {
					reg.scrollEl = ui.Element{}
				}
			})
		}
		scroll.Children(func() {
			design.WithParentScrollViewport(scrollRect, ui.Untrack(pageSt.Y), body)
		})
		if reg != nil {
			reg.building = false
		}
		ui.Dynamic(func() {
			var landmarks []design.ScrollbarLandmark
			var groupLabel func(float32) string
			if reg != nil {
				if reg.rev != nil {
					_ = reg.rev.Get()
				}
				landmarks = reg.snapshotLandmarks()
				groupLabel = reg.groupLabel
			}
			design.RenderOverlayScrollbars(host, scroll, design.OverlayScrollbarOptions{
				Key:          "page-" + page,
				Scroll:       pageSt,
				Vertical:     true,
				SurfaceColor: design.TokensOf().Color.Canvas,
				Landmarks:    landmarks,
				GroupLabel:   groupLabel,
			})
		})
	})
}

type scrollGroupAnchor struct {
	label  string
	target ui.Element
}

type resolvedGroupSpan struct {
	label string
	topY  float32
}

// buildGroupLabelLookup converts per-item layout targets into a content-space lookup
// resolved against live element bounds during drag.
func buildGroupLabelLookup(sc ui.Element, scrollY func() float32, anchors []scrollGroupAnchor) func(float32) string {
	if len(anchors) == 0 || !sc.Valid() {
		return nil
	}
	copied := append([]scrollGroupAnchor(nil), anchors...)
	return func(contentY float32) string {
		if !sc.Valid() {
			return ""
		}
		scRect := sc.Bounds()
		if scRect.H <= 0 {
			scRect = sc.LayoutBounds()
		}
		var curScrollY float32
		if scrollY != nil {
			curScrollY = ui.Untrack(scrollY)
		}
		return lookupGroupLabelRect(scRect, curScrollY, copied, contentY)
	}
}

func buildGroupLabelLookupFromParent(anchors []scrollGroupAnchor) func(float32) string {
	if len(anchors) == 0 {
		return nil
	}
	if reg := pageOverlaySlot(); reg != nil && reg.scrollEl.Valid() {
		var scrollY func() float32
		if reg.scrollSt != nil {
			scrollY = reg.scrollSt.Y
		}
		return buildGroupLabelLookup(reg.scrollEl, scrollY, anchors)
	}
	vp, curScrollY, ok := design.ParentScrollViewport()
	if !ok {
		return nil
	}
	return buildGroupLabelLookupRect(vp, curScrollY, anchors)
}

func buildGroupLabelLookupRect(scRect ui.Rect, curScrollY float32, anchors []scrollGroupAnchor) func(float32) string {
	if len(anchors) == 0 || scRect.H <= 0 {
		return nil
	}
	copied := append([]scrollGroupAnchor(nil), anchors...)
	if lookupGroupLabelRect(scRect, curScrollY, copied, 0) == "" {
		return nil
	}
	return func(contentY float32) string {
		return lookupGroupLabelRect(scRect, curScrollY, copied, contentY)
	}
}

func lookupGroupLabelRect(scRect ui.Rect, curScrollY float32, anchors []scrollGroupAnchor, contentY float32) string {
	if len(anchors) == 0 || scRect.H <= 0 {
		return ""
	}
	spans := make([]resolvedGroupSpan, 0, len(anchors))
	for _, a := range anchors {
		if a.label == "" || !a.target.Valid() {
			continue
		}
		b := a.target.Bounds()
		if b.W <= 0 && b.H <= 0 {
			b = a.target.LayoutBounds()
		}
		if b.W <= 0 && b.H <= 0 {
			continue
		}
		topY := max(0, (b.Y-scRect.Y)+curScrollY)
		if len(spans) > 0 && spans[len(spans)-1].label == a.label {
			continue
		}
		spans = append(spans, resolvedGroupSpan{label: a.label, topY: topY})
	}
	if len(spans) == 0 {
		return ""
	}
	best := spans[0].label
	for _, sp := range spans {
		if sp.topY <= contentY {
			best = sp.label
		} else {
			break
		}
	}
	return best
}

type horizontalOverlayOptions struct {
	SurfaceColor     style.Color
	FadeWidth        float32
	StickyHorizontal bool
	ReserveBottomPad bool
}

type hscrollStateKey struct {
	key string
}

// studioHorizontalOverlayScroll renders a horizontally scrollable code/table block with
// subtle edge fades (no text-blocking edge arrows) and a thin capped horizontal overlay
// scrollbar that sticks to the visible bottom edge when the block is taller than its parent viewport.
func studioHorizontalOverlayScroll(key string, opts horizontalOverlayOptions, build func()) ui.Element {
	t := design.TokensOf()
	host := ui.Column().Key("hscroll-host-"+key).Style(style.Width(style.Fill), style.MinWidth(0))
	var st *ui.ScrollState
	if slot := pageWindowState(hscrollStateKey{key: key}, ui.NewScrollState); slot != nil {
		st = *slot
	}
	if st == nil {
		st = ui.NewScrollState()
	}
	fadeW := opts.FadeWidth
	if fadeW <= 0 {
		fadeW = 24
	}
	surfaceColor := opts.SurfaceColor
	if !surfaceColor.IsSet() || surfaceColor.A == 0 {
		surfaceColor = t.Color.Surface
	}

	host.Children(func() {
		sc := ui.ScrollView().Style(
			style.Direction(style.Horizontal),
			style.Overflow(style.ScrollX),
			style.Width(style.Fill),
			style.MinWidth(0),
		).Key("hscroll-sc-" + key).TrackScroll(st).Scrollbars(false)

		ui.Effect(func() {
			x, maxX := st.X(), st.MaxX()
			hostW := host.Size().Get().Width
			fadeFrac := float32(0.08)
			if hostW > 0 {
				fadeFrac = min(0.16, max(0.04, fadeW/hostW))
			}
			canLeft := x > 1
			canRight := maxX > 1 && x < maxX-1
			if g, ok := horizontalFadeMask(canLeft, canRight, fadeFrac); ok {
				sc.Mask(ui.Mask{Image: g})
			} else {
				sc.Mask()
			}
		})

		sc.Children(func() {
			if opts.ReserveBottomPad {
				ui.Box().Style(
					style.NoShrink(true),
					style.Padding(func() style.Edges {
						if st.MaxX() > 0.5 {
							return style.Pad(0, 0, scrollbarGutter, 0)
						}
						return style.Edges{}
					}),
				).Children(build)
			} else {
				build()
			}
		})
		design.RenderOverlayScrollbars(host, sc, design.OverlayScrollbarOptions{
			Key:              "h-" + key,
			Scroll:           st,
			Horizontal:       true,
			StickyHorizontal: opts.StickyHorizontal,
			SurfaceColor:     surfaceColor,
		})
	})
	return host
}

// buildChatTurnLandmarks converts conversation messages into Section 6 landmarks.
func buildChatTurnLandmarks(messages []core.ChatMessage, targets map[string]ui.Element) []design.ScrollbarLandmark {
	if len(messages) == 0 {
		return nil
	}
	var out []design.ScrollbarLandmark
	for i := 0; i < len(messages); i++ {
		msg := messages[i]
		if msg.Role != "user" {
			continue
		}
		target := targets[msg.ID]
		label := truncateLandmarkText(firstNonEmptyLine(msg.Content), 52)
		if label == "" {
			continue
		}
		var preview, tag string
		if i+1 < len(messages) && messages[i+1].Role != "user" {
			preview, tag = summarizeChatMarkdownReply(messages[i+1].Content, 110)
		}
		out = append(out, design.ScrollbarLandmark{
			Label:   label,
			Preview: preview,
			Tag:     tag,
			Target:  target,
		})
	}
	return out
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func truncateLandmarkText(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

func summarizeChatMarkdownReply(raw string, maxRunes int) (preview, tag string) {
	if strings.TrimSpace(raw) == "" {
		return "", ""
	}
	blocks := parseMarkdownBlocks(raw)
	var parts []string
	var hasCode, hasTable bool
	for _, blk := range blocks {
		switch blk.kind {
		case mdCode:
			hasCode = true
		case mdTable:
			hasTable = true
		case mdRule:
		case mdParagraph, mdHeading, mdQuote:
			if len(parts) < 2 {
				if clean := cleanInlineMarkdown(blk.text); clean != "" {
					parts = append(parts, clean)
				}
			}
		case mdBulletList, mdOrderedList:
			for _, item := range blk.items {
				if len(parts) >= 2 {
					break
				}
				if clean := cleanInlineMarkdown(item); clean != "" {
					parts = append(parts, clean)
				}
			}
		}
	}
	switch {
	case hasCode && hasTable:
		tag = tr("chat.landmark.tag.code_table")
	case hasCode:
		tag = tr("chat.landmark.tag.code")
	case hasTable:
		tag = tr("chat.landmark.tag.table")
	}
	return truncateLandmarkText(strings.Join(parts, " "), maxRunes), tag
}

func cleanInlineMarkdown(s string) string {
	s = strings.ReplaceAll(s, "`", "")
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

func recencyGroupLabel(now, at time.Time) string {
	if at.IsZero() {
		return ""
	}
	at = at.In(now.Location())
	y1, m1, d1 := now.Date()
	y2, m2, d2 := at.Date()
	if y1 == y2 && m1 == m2 && d1 == d2 {
		return tr("common.date.today")
	}
	yest := now.AddDate(0, 0, -1)
	yy, ym, yd := yest.Date()
	if yy == y2 && ym == m2 && yd == d2 {
		return tr("common.date.yesterday")
	}
	if y1 == y2 {
		return at.Format(tr("common.date.month_day"))
	}
	return at.Format(tr("common.date.year_month_day"))
}
