package pages

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

type mdBlockKind int

const (
	mdParagraph mdBlockKind = iota
	mdHeading
	mdCode
	mdBulletList
	mdOrderedList
	mdQuote
	mdTable
	mdRule
)

type mdBlock struct {
	kind    mdBlockKind
	level   int
	lang    string
	text    string
	items   []string
	headers []string
	rows    [][]string
}

func parseMarkdownBlocks(raw string) []mdBlock {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var out []mdBlock
	for i := 0; i < len(lines); {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			i++
			continue
		}
		blk, next := scanMarkdownBlock(lines, i, trimmed)
		if blk.kind != mdParagraph || blk.text != "" {
			out = append(out, blk)
		}
		i = next
	}
	return out
}

func scanMarkdownBlock(lines []string, i int, trimmed string) (mdBlock, int) {
	if strings.HasPrefix(trimmed, "```") {
		return scanCodeBlock(lines, i, trimmed)
	}
	if trimmed == "---" || trimmed == "***" {
		return mdBlock{kind: mdRule}, i + 1
	}
	if lvl, text, ok := parseHeadingLine(trimmed); ok {
		return mdBlock{kind: mdHeading, level: lvl, text: text}, i + 1
	}
	if isTableStart(lines, i, trimmed) {
		return scanTableBlock(lines, i)
	}
	if strings.HasPrefix(trimmed, ">") {
		return scanQuoteBlock(lines, i)
	}
	if _, ok := parseBulletLine(trimmed); ok {
		return scanListBlock(lines, i, mdBulletList, parseBulletLine)
	}
	if _, ok := parseOrderedLine(trimmed); ok {
		return scanListBlock(lines, i, mdOrderedList, parseOrderedLine)
	}
	return scanParagraphBlock(lines, i)
}

func scanCodeBlock(lines []string, i int, trimmed string) (mdBlock, int) {
	lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
	i++
	var buf []string
	for i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
		buf = append(buf, lines[i])
		i++
	}
	if i < len(lines) {
		i++
	}
	return mdBlock{kind: mdCode, lang: lang, text: strings.TrimRight(strings.Join(buf, "\n"), "\n")}, i
}

func isTableStart(lines []string, i int, trimmed string) bool {
	return strings.Contains(trimmed, "|") && i+1 < len(lines) && isTableSeparatorLine(lines[i+1])
}

func isTableRowBoundary(trimmed string) bool {
	if trimmed == "" || !strings.Contains(trimmed, "|") {
		return true
	}
	if strings.HasPrefix(trimmed, "```") || trimmed == "---" || trimmed == "***" || strings.HasPrefix(trimmed, ">") {
		return true
	}
	if _, _, ok := parseHeadingLine(trimmed); ok {
		return true
	}
	if _, ok := parseBulletLine(trimmed); ok {
		return true
	}
	_, ok := parseOrderedLine(trimmed)
	return ok
}

func scanTableBlock(lines []string, i int) (mdBlock, int) {
	headers := splitTableRow(lines[i])
	i += 2
	var rows [][]string
	for i < len(lines) {
		trimmed := strings.TrimSpace(lines[i])
		if isTableRowBoundary(trimmed) {
			break
		}
		rows = append(rows, splitTableRow(lines[i]))
		i++
	}
	return mdBlock{kind: mdTable, headers: headers, rows: rows}, i
}

func scanQuoteBlock(lines []string, i int) (mdBlock, int) {
	var q []string
	for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">") {
		q = append(q, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), ">")))
		i++
	}
	return mdBlock{kind: mdQuote, text: strings.Join(q, "\n")}, i
}

func scanListBlock(lines []string, i int, kind mdBlockKind, parse func(string) (string, bool)) (mdBlock, int) {
	var items []string
	for i < len(lines) {
		item, ok := parse(strings.TrimSpace(lines[i]))
		if !ok {
			break
		}
		items = append(items, item)
		i++
	}
	return mdBlock{kind: kind, items: items}, i
}

func isParagraphStop(lines []string, i int) bool {
	t := strings.TrimSpace(lines[i])
	if t == "" || strings.HasPrefix(t, "```") || t == "---" || strings.HasPrefix(t, ">") {
		return true
	}
	if _, _, ok := parseHeadingLine(t); ok {
		return true
	}
	if _, ok := parseBulletLine(t); ok {
		return true
	}
	if _, ok := parseOrderedLine(t); ok {
		return true
	}
	return isTableStart(lines, i, t)
}

func scanParagraphBlock(lines []string, i int) (mdBlock, int) {
	var para []string
	for i < len(lines) && !isParagraphStop(lines, i) {
		para = append(para, lines[i])
		i++
	}
	return mdBlock{kind: mdParagraph, text: strings.TrimSpace(strings.Join(para, "\n"))}, i
}

func parseHeadingLine(trimmed string) (int, string, bool) {
	n := 0
	for n < len(trimmed) && n < 3 && trimmed[n] == '#' {
		n++
	}
	if n == 0 || n >= len(trimmed) || trimmed[n] != ' ' {
		return 0, "", false
	}
	return n, strings.TrimSpace(trimmed[n+1:]), true
}

func parseBulletLine(trimmed string) (string, bool) {
	if len(trimmed) > 2 && (trimmed[0] == '-' || trimmed[0] == '*') && trimmed[1] == ' ' {
		return strings.TrimSpace(trimmed[2:]), true
	}
	return "", false
}

func parseOrderedLine(trimmed string) (string, bool) {
	j := 0
	for j < len(trimmed) && trimmed[j] >= '0' && trimmed[j] <= '9' {
		j++
	}
	if j > 0 && j+1 < len(trimmed) && trimmed[j] == '.' && trimmed[j+1] == ' ' {
		return strings.TrimSpace(trimmed[j+2:]), true
	}
	return "", false
}

func isTableSeparatorLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if !strings.Contains(trimmed, "|") || !strings.Contains(trimmed, "-") {
		return false
	}
	for _, r := range trimmed {
		if r != '|' && r != '-' && r != ':' && r != ' ' && r != '\t' {
			return false
		}
	}
	cells := splitTableRow(trimmed)
	if len(cells) == 0 {
		return false
	}
	for _, cell := range cells {
		if !strings.Contains(cell, "-") {
			return false
		}
	}
	return true
}

func splitTableRow(line string) []string {
	trimmed := strings.Trim(strings.TrimSpace(line), "|")
	parts := strings.Split(trimmed, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func (s *viewState) renderChatMarkdownBlocks(c *ui.Context, msgID, raw string, buf *design.StreamBuffer) {
	t := tokens(c)
	// Keep progressive Markdown active throughout both SSE streaming and the ~0.3s end-flush.
	streaming := buf != nil && (buf.Streaming() || !buf.AllRevealed())
	normalized := normalizeStreamingMarkdown(raw, streaming)
	blocks := parseMarkdownBlocks(normalized)
	cur := &mdStreamCursor{
		buf:       buf,
		visible:   raw,
		streaming: streaming,
		dark:      c.Theme().Dark,
		reduced:   !motionAnimated(c),
	}
	for idx, blk := range blocks {
		key := fmt.Sprintf("%s-%d", msgID, idx)
		ui.Column(c.Key(fmt.Sprintf("md-blk-%s-%d-%d", msgID, idx, blk.kind))).FillWidth().MinWidth(0).Children(func() {
			switch blk.kind {
			case mdHeading:
				size := pick(blk.level <= 2, t.Type.Section*1.12, t.Type.Body*1.04)
				topPad := pick(idx == 0, float32(0), t.Space.Rel.Tight)
				ui.Box(c.Key("md-h-"+key)).FillWidth().Padding(topPad, 0, 0, 0).Children(func() {
					cur.renderInline(c, "h-"+key, blk.text, ui.Font{
						Family: geistFontFamily, Size: size, Weight: 600, LineHeight: 1.4,
					}, t.Color.FgPrimary)
				})
			case mdParagraph:
				cur.renderInline(c, "p-"+key, blk.text, ui.Font{
					Family: geistFontFamily, Size: t.Type.Body, LineHeight: 1.65,
				}, t.Color.FgPrimary)
			case mdBulletList:
				ui.Column(c.Key("md-ul-" + key)).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
					for j, item := range blk.items {
						ui.Row(c.Key(fmt.Sprintf("ul-%d", j))).FillWidth().AlignItems(ui.Start).Gap(t.Space.Rel.Tight).Padding(0, 0, 0, t.Space.Inset.ControlY).Children(func() {
							ui.Box(c).Width(14).Shrink(0).Padding(t.Space.Inset.NestedY, 0, 0, t.Space.Inset.ControlY).Children(func() {
								ui.Box(c).Size(4.5, 4.5).Radius(t.Radius.Full).Background(t.Color.FgTertiary)
							})
							cur.renderInline(c, fmt.Sprintf("ul-%s-%d", key, j), item, ui.Font{
								Family: geistFontFamily, Size: t.Type.Body, LineHeight: 1.6,
							}, t.Color.FgPrimary).Grow(1).MinWidth(0)
						})
					}
				})
			case mdOrderedList:
				ui.Column(c.Key("md-ol-" + key)).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
					for j, item := range blk.items {
						ui.Row(c.Key(fmt.Sprintf("ol-%d", j))).FillWidth().AlignItems(ui.Start).Gap(t.Space.Rel.Tight).Children(func() {
							ui.Text(c, fmt.Sprintf("%d.", j+1)).FontSize(t.Type.Body).LineHeight(1.6).FontFeatures("tnum").
								TextColor(t.Color.FgTertiary).MinWidth(20).Shrink(0).SingleLine()
							cur.renderInline(c, fmt.Sprintf("ol-%s-%d", key, j), item, ui.Font{
								Family: geistFontFamily, Size: t.Type.Body, LineHeight: 1.6,
							}, t.Color.FgPrimary).Grow(1).MinWidth(0)
						})
					}
				})
			case mdQuote:
				ui.Row(c.Key("md-q-" + key)).FillWidth().Gap(t.Space.Rel.Group).Padding(t.Space.Inset.ControlY).Children(func() {
					ui.Box(c).Width(2.5).FillHeight().Shrink(0).Radius(2).Background(t.Color.BorderStrong)
					cur.renderInline(c, "q-"+key, blk.text, ui.Font{
						Family: geistFontFamily, Size: t.Type.Body, LineHeight: 1.6,
					}, t.Color.FgSecondary).Grow(1).MinWidth(0)
				})
			case mdTable:
				s.renderChatMarkdownTable(c, key, blk.headers, blk.rows, cur)
			case mdRule:
				ui.Box(c.Key("md-hr-"+key)).FillWidth().Padding(t.Space.Inset.ControlY, 0).Children(func() { cardDivider(c) })
			case mdCode:
				s.renderChatMarkdownCodeBlock(c, key, blk.lang, blk.text, cur)
			}
		})
	}
}

func (s *viewState) renderChatMarkdownTable(c *ui.Context, key string, headers []string, rows [][]string, cur *mdStreamCursor) {
	t := tokens(c)
	cols := len(headers)
	if cols == 0 {
		return
	}
	outer := ui.Column(c.Key("md-tbl-"+key)).FillWidth().MinWidth(0).Radius(t.Radius.Control).Clip().
		Background(t.Color.Surface).Border(1, t.Color.BorderSubtle)
	availW := max(float32(220), containerWidth(c, outer, 0)-2)
	minColW := max(float32(110), 110*fontScaleFactor(c))
	tableW := max(availW, float32(cols)*minColW)
	outer.Children(func() {
		studioHorizontalOverlayScroll(c, "md-tbl-"+key, horizontalOverlayOptions{
			SurfaceColor:     t.Color.Surface,
			StickyHorizontal: true,
			ReserveBottomPad: true,
		}, func() {
			ui.Column(c).Width(tableW).Shrink(0).Children(func() {
				ui.Grid(c).FillWidth().Columns(cols).Background(t.Color.Sunken).Children(func() {
					for hi, h := range headers {
						ui.Box(c).FillWidth().MinWidth(0).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Children(func() {
							cur.renderInline(c, fmt.Sprintf("th-%s-%d", key, hi), h, ui.Font{
								Family: geistFontFamily, Size: t.Type.Caption, Weight: 600,
							}, t.Color.FgSecondary).MinWidth(0)
						})
					}
				})
				for rIdx, row := range rows {
					cardDivider(c)
					ui.Grid(c.Key(fmt.Sprintf("r-%d", rIdx))).FillWidth().Columns(cols).Children(func() {
						for ci := range cols {
							cell := ""
							if ci < len(row) {
								cell = row[ci]
							}
							ui.Box(c).FillWidth().MinWidth(0).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Children(func() {
								cur.renderInline(c, fmt.Sprintf("td-%s-%d-%d", key, rIdx, ci), cell, ui.Font{
									Family: geistFontFamily, Size: t.Type.Caption, LineHeight: 1.45, Features: "tnum",
								}, t.Color.FgPrimary).MinWidth(0)
							})
						}
					})
				}
			})
		})
	})
}

func (s *viewState) renderChatMarkdownCodeBlock(c *ui.Context, key, rawLang, rawCode string, cur *mdStreamCursor) {
	t := tokens(c)
	lang := strings.TrimSpace(rawLang)
	displayLang := lang
	if displayLang == "" {
		displayLang = tr(c, "chat.code.plain")
	}
	codeBg := pick(c.Theme().Dark, t.Color.Sunken, t.Color.Surface)
	headBg := pick(c.Theme().Dark, t.Color.Surface, t.Color.Sunken)
	formatted := formatChatCodeBody(rawCode)
	ui.Column(c.Key("chat-code-"+key)).FillWidth().MinWidth(0).Radius(10).Clip().
		Background(codeBg).Border(1, t.Color.BorderSubtle).Children(func() {
		ui.Row(c).FillWidth().MinWidth(0).MinHeight(32).AlignItems(ui.Center).Background(headBg).
			Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY, t.Space.Inset.ControlY, t.Space.Inset.NestedX).Gap(t.Space.Rel.Tight).Children(func() {
			langEl := ui.Text(c, displayLang).Font("monospace").FontWeight(500).FontSize(t.Type.ShellLabel).
				TextColor(t.Color.FgSecondary).Grow(1).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, langEl, displayLang, displayLang, t.Type.ShellLabel, false)
			s.renderChatCopyAction(c, "code-"+key, tr(c, "chat.action.copy_code"), rawCode, true)
		})
		cardDivider(c)
		studioHorizontalOverlayScroll(c, "md-code-"+key, horizontalOverlayOptions{
			SurfaceColor:     codeBg,
			StickyHorizontal: true,
			ReserveBottomPad: true,
		}, func() {
			ui.Box(c).Shrink(0).Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface).Children(func() {
				spans := highlightCodeSpans(formatted, lang, c.Theme().Dark, t.Color.FgPrimary)
				var buf *design.StreamBuffer
				var off int
				var spanOffs []int
				if cur != nil && cur.buf != nil {
					buf = cur.buf
					if !buf.Settled() {
						off = cur.nextBlockOffset(rawCode)
						spanOffs = mapCodeSpanOffsets(rawCode, spans, off)
					}
				}
				design.StreamRichText(c, design.StreamTextOptions{
					Key:             "code-" + key,
					Spans:           spans,
					RuneOffset:      off,
					SpanRuneOffsets: spanOffs,
					Font:            ui.Font{Family: "monospace", Size: t.Type.Caption, LineHeight: 1.58, Lang: uiLang(c)},
					Color:           t.Color.FgPrimary,
					Dark:            c.Theme().Dark,
					Reduced:         !motionAnimated(c),
					NoWrap:          true,
					Selectable:      true,
					Buffer:          buf,
				})
			})
		})
	})
}

func parseChatInlineSpans(c *ui.Context, raw string) []ui.Span {
	var spans []ui.Span
	var plain strings.Builder
	flush := func() {
		if plain.Len() > 0 {
			spans = append(spans, ui.Span{Text: plain.String()})
			plain.Reset()
		}
	}
	for i := 0; i < len(raw); {
		if sp, next, ok := matchChatInlineSpan(c, raw, i); ok {
			flush()
			spans = append(spans, sp)
			i = next
			continue
		}
		plain.WriteByte(raw[i])
		i++
	}
	flush()
	if len(spans) == 0 {
		return []ui.Span{{Text: raw}}
	}
	return spans
}

func matchDelimitedInline(raw string, i int, delim string) (string, int, bool) {
	if !strings.HasPrefix(raw[i:], delim) {
		return "", i, false
	}
	start := i + len(delim)
	end := strings.Index(raw[start:], delim)
	if end <= 0 {
		return "", i, false
	}
	inner := raw[start : start+end]
	if strings.ContainsRune(inner, '\n') {
		return "", i, false
	}
	return inner, start + end + len(delim), true
}

func chatInlineCodeSpan(c *ui.Context, text string) ui.Span {
	t := tokens(c)
	codeBg := pick(c.Theme().Dark, t.Color.SurfaceHover, t.Color.Sunken)
	return ui.Span{
		Text: text, Font: "monospace", Size: t.Type.Caption,
		Color: t.Color.FgPrimary, Background: codeBg, Radius: t.Radius.XS,
		PaddingX: t.Space.Rel.Atomic, PaddingY: t.Space.Scale.Zero,
	}
}

func matchChatInlineSpan(c *ui.Context, raw string, i int) (ui.Span, int, bool) {
	t := tokens(c)
	if code, next, ok := matchDelimitedInline(raw, i, "`"); ok {
		return chatInlineCodeSpan(c, code), next, true
	}
	if inner, next, ok := matchDelimitedInline(raw, i, "**"); ok {
		return ui.Span{Text: inner, Weight: 600}, next, true
	}
	if inner, next, ok := matchDelimitedInline(raw, i, "~~"); ok {
		return ui.Span{Text: inner, Strikethrough: true, Color: t.Color.FgSecondary}, next, true
	}
	if raw[i] == '*' && (i+1 >= len(raw) || raw[i+1] != '*') {
		if inner, next, ok := matchDelimitedInline(raw, i, "*"); ok {
			return ui.Span{Text: inner, Italic: true}, next, true
		}
	}
	return ui.Span{}, i, false
}
