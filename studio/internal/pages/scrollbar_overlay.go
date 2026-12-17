package pages

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

type pageOverlayRegistry struct {
	landmarks  []design.ScrollbarLandmark
	groupLabel func(scrollY float32) string
}

func pageOverlaySlot(c *ui.Context) *pageOverlayRegistry {
	if c == nil {
		return nil
	}
	root := c.Root()
	if !root.Valid() {
		return nil
	}
	return ui.Local(root, "pages.page_overlay_registry", func() pageOverlayRegistry { return pageOverlayRegistry{} })
}

func resetPageOverlayRegistry(c *ui.Context) *pageOverlayRegistry {
	reg := pageOverlaySlot(c)
	if reg != nil {
		reg.landmarks = reg.landmarks[:0]
		reg.groupLabel = nil
	}
	return reg
}

func registerPageLandmark(c *ui.Context, label, preview, tag string, handle *ui.Handle) {
	if label == "" {
		return
	}
	if reg := pageOverlaySlot(c); reg != nil {
		reg.landmarks = append(reg.landmarks, design.ScrollbarLandmark{
			Label:   label,
			Preview: preview,
			Tag:     tag,
			Handle:  handle,
		})
	}
}

func registerPageGroupLabel(c *ui.Context, fn func(scrollY float32) string) {
	if reg := pageOverlaySlot(c); reg != nil {
		reg.groupLabel = fn
	}
}

func renderPageLandmarkSection(c *ui.Context, handles map[string]*ui.Handle, key, label string, body func()) {
	h := handles[key]
	if h == nil {
		h = &ui.Handle{}
		handles[key] = h
	}
	ui.Column(c.Key(key)).FillWidth().MinWidth(0).Bind(h).Children(body)
	registerPageLandmark(c, label, "", "", h)
}

func renderPageScrollOverlay(c *ui.Context, page string, pageSt *ui.ScrollState, swap viewSwap, body func()) {
	t := tokens(c)
	host := ui.Column(c.Key("page-scroll-host-" + page)).Grow(1).MinHeight(0).FillWidth()
	swap.Enter(c, host)
	reg := resetPageOverlayRegistry(c)
	host.Children(func() {
		scroll := ui.Scroll(c.Key(page)).Grow(1).MinHeight(0).FillWidth().TrackScroll(pageSt).Scrollbars(false).
			Padding(t.Space.Inset.NestedY, t.Space.Inset.Page, t.Space.Inset.Page, t.Space.Inset.Page)
		scrollRect := scroll.Bounds()
		if scrollRect.W <= 0 || scrollRect.H <= 0 {
			scrollRect = scroll.LayoutBounds()
		}
		scroll.Children(func() {
			design.WithParentScrollViewport(c, scrollRect, pageSt.Y, body)
		})
		var landmarks []design.ScrollbarLandmark
		var groupLabel func(float32) string
		if reg != nil {
			landmarks = reg.landmarks
			groupLabel = reg.groupLabel
		}
		design.RenderOverlayScrollbars(c, host, scroll, design.OverlayScrollbarOptions{
			Key:          "page-" + page,
			Scroll:       pageSt,
			Vertical:     true,
			SurfaceColor: t.Color.Canvas,
			Landmarks:    landmarks,
			GroupLabel:   groupLabel,
		})
	})
}

type scrollGroupAnchor struct {
	label  string
	handle *ui.Handle
}

type resolvedGroupSpan struct {
	label string
	topY  float32
}

// buildGroupLabelLookup converts per-item layout handles into a fast content-space lookup
// that stays accurate mid-drag before the next frame builds.
func buildGroupLabelLookup(c *ui.Context, sc ui.Element, curScrollY float32, anchors []scrollGroupAnchor) func(float32) string {
	if len(anchors) == 0 || !sc.Valid() {
		return nil
	}
	scRect := sc.Bounds()
	if scRect.H <= 0 {
		scRect = sc.LayoutBounds()
	}
	return buildGroupLabelLookupRect(c, scRect, curScrollY, anchors)
}

func buildGroupLabelLookupFromParent(c *ui.Context, anchors []scrollGroupAnchor) func(float32) string {
	vp, curScrollY, ok := design.ParentScrollViewport(c)
	if !ok {
		return nil
	}
	return buildGroupLabelLookupRect(c, vp, curScrollY, anchors)
}

func buildGroupLabelLookupRect(c *ui.Context, scRect ui.Rect, curScrollY float32, anchors []scrollGroupAnchor) func(float32) string {
	if len(anchors) == 0 || scRect.H <= 0 {
		return nil
	}
	spans := make([]resolvedGroupSpan, 0, len(anchors))
	for _, a := range anchors {
		if a.label == "" || a.handle == nil {
			continue
		}
		b := a.handle.Bounds(c)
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
		return nil
	}
	return func(contentY float32) string {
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
}

type horizontalOverlayOptions struct {
	SurfaceColor     ui.Color
	FadeWidth        float32
	StickyHorizontal bool
	ReserveBottomPad bool
}

// studioHorizontalOverlayScroll renders a horizontally scrollable code/table block with
// subtle edge fades (no text-blocking edge arrows) and a thin capped horizontal overlay
// scrollbar that sticks to the visible bottom edge when the block is taller than its parent viewport.
func studioHorizontalOverlayScroll(c *ui.Context, key string, opts horizontalOverlayOptions, build func()) ui.Element {
	t := tokens(c)
	host := ui.Column(c.Key("hscroll-host-" + key)).FillWidth().MinWidth(0)
	st := ui.Local(host, "hscroll", func() ui.ScrollState { return ui.ScrollState{} })
	probed := ui.Local(host, "hscroll-probed", func() bool { return false })
	if !*probed {
		*probed = true
		c.After(time.Millisecond)
	}
	fadeW := opts.FadeWidth
	if fadeW <= 0 {
		fadeW = 24
	}
	hostW := host.LayoutBounds().W
	if hostW <= 0 {
		hostW = host.Bounds().W
	}
	fadeFrac := float32(0.08)
	if hostW > 0 {
		fadeFrac = min(0.16, max(0.04, fadeW/hostW))
	}
	canLeft := st.X > 1
	canRight := st.MaxX > 1 && st.X < st.MaxX-1
	surfaceColor := opts.SurfaceColor
	if surfaceColor.A == 0 {
		surfaceColor = t.Color.Surface
	}

	host.Children(func() {
		sc := ui.ScrollHorizontal(c.Key("hscroll-sc-" + key)).FillWidth().MinWidth(0).
			TrackScroll(st).Scrollbars(false)
		if g, ok := horizontalFadeMask(canLeft, canRight, fadeFrac); ok {
			sc.MaskLinearGradient(g)
		}
		sc.Children(func() {
			if opts.ReserveBottomPad && st.MaxX > 0.5 {
				ui.Box(c).Shrink(0).Padding(0, 0, scrollbarGutter, 0).Children(build)
			} else {
				build()
			}
		})
		design.RenderOverlayScrollbars(c, host, sc, design.OverlayScrollbarOptions{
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
func buildChatTurnLandmarks(c *ui.Context, messages []core.ChatMessage, handles map[string]*ui.Handle) []design.ScrollbarLandmark {
	if len(messages) == 0 {
		return nil
	}
	var out []design.ScrollbarLandmark
	for i := 0; i < len(messages); i++ {
		msg := messages[i]
		if msg.Role != "user" {
			continue
		}
		h := handles[msg.ID]
		label := truncateLandmarkText(firstNonEmptyLine(msg.Content), 52)
		if label == "" {
			continue
		}
		var preview, tag string
		if i+1 < len(messages) && messages[i+1].Role != "user" {
			reply := messages[i+1].Content
			preview = summarizeMarkdownPreview(reply, 110)
			tag = markdownLandmarkTag(c, reply)
		}
		out = append(out, design.ScrollbarLandmark{
			Label:   label,
			Preview: preview,
			Tag:     tag,
			Handle:  h,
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

func summarizeMarkdownPreview(raw string, maxRunes int) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	var parts []string
	inFence := false
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence || trimmed == "" || trimmed == "---" || trimmed == "***" {
			continue
		}
		if strings.HasPrefix(trimmed, "|") && strings.Contains(trimmed[1:], "|") {
			continue
		}
		trimmed = strings.TrimLeft(trimmed, "#>*- ")
		trimmed = strings.ReplaceAll(trimmed, "`", "")
		trimmed = strings.ReplaceAll(trimmed, "**", "")
		if trimmed == "" {
			continue
		}
		parts = append(parts, trimmed)
		if len(parts) >= 2 {
			break
		}
	}
	return truncateLandmarkText(strings.Join(parts, " "), maxRunes)
}

func markdownLandmarkTag(c *ui.Context, raw string) string {
	hasCode := strings.Contains(raw, "```")
	hasTable := false
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for i := 0; i+1 < len(lines); i++ {
		if isTableStart(lines, i, strings.TrimSpace(lines[i])) {
			hasTable = true
			break
		}
	}
	switch {
	case hasCode && hasTable:
		return tr(c, "chat.landmark.tag.code_table")
	case hasCode:
		return tr(c, "chat.landmark.tag.code")
	case hasTable:
		return tr(c, "chat.landmark.tag.table")
	default:
		return ""
	}
}

func recencyGroupLabel(c *ui.Context, now, at time.Time) string {
	if at.IsZero() {
		return ""
	}
	y1, m1, d1 := now.Date()
	y2, m2, d2 := at.Date()
	if y1 == y2 && m1 == m2 && d1 == d2 {
		return tr(c, "common.date.today")
	}
	yest := now.AddDate(0, 0, -1)
	yy, ym, yd := yest.Date()
	if yy == y2 && ym == m2 && yd == d2 {
		return tr(c, "common.date.yesterday")
	}
	if now.Sub(at) < 7*24*time.Hour && now.After(at) {
		return at.Format("Mon, Jan 2")
	}
	if y1 == y2 {
		return at.Format("Jan 2")
	}
	return at.Format("2006-01-02")
}
