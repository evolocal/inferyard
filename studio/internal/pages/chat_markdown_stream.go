package pages

import (
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

type mdStreamCursor struct {
	buf        *design.StreamBuffer
	visible    string
	searchByte int
	runeCursor int
	streaming  bool
	dark       bool
	reduced    bool
}

func (m *mdStreamCursor) nextBlockOffset(rawText string) int {
	if m == nil || m.buf == nil || m.buf.Settled() || rawText == "" {
		return 0
	}
	anchor := markdownAnchorSnippet(rawText)
	if anchor == "" {
		return m.runeCursor
	}
	if idx := strings.Index(m.visible[m.searchByte:], anchor); idx >= 0 {
		m.runeCursor += utf8.RuneCountInString(m.visible[m.searchByte : m.searchByte+idx])
		m.searchByte += idx
		off := m.runeCursor
		// Advance cursor past the entire block's raw length so subsequent short headings/cells
		// never match inside an earlier paragraph.
		advBytes := min(len(rawText), len(m.visible)-m.searchByte)
		m.runeCursor += utf8.RuneCountInString(m.visible[m.searchByte : m.searchByte+advBytes])
		m.searchByte += advBytes
		return off
	}
	return m.runeCursor
}

func markdownAnchorSnippet(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if nl := strings.IndexByte(s, '\n'); nl >= 0 {
		s = strings.TrimSpace(s[:nl])
	}
	s = strings.TrimLeft(s, "*`~#> ")
	if idx := strings.IndexAny(s, "*`~"); idx > 0 {
		s = s[:idx]
	}
	runes := []rune(s)
	if len(runes) > 16 {
		runes = runes[:16]
	}
	return string(runes)
}

func (m *mdStreamCursor) renderInline(c *ui.Context, key, raw string, font ui.Font, color ui.Color) ui.Element {
	if font.Lang == "" {
		font.Lang = uiLang(c)
	}
	streaming := m != nil && m.streaming
	var off int
	if m != nil && m.buf != nil && !m.buf.Settled() {
		off = m.nextBlockOffset(raw)
	}
	spans, spanOffsets := parseChatInlineSpansWithOffsets(c, raw, streaming, off)
	var buf *design.StreamBuffer
	if m != nil {
		buf = m.buf
	}
	return design.StreamRichText(c, design.StreamTextOptions{
		Key:             "md-" + key,
		Spans:           spans,
		RuneOffset:      off,
		SpanRuneOffsets: spanOffsets,
		Font:            font,
		Color:           color,
		Dark:            c.Theme().Dark,
		Reduced:         !motionAnimated(c),
		Selectable:      true,
		Buffer:          buf,
	})
}

// mapCodeSpanOffsets maps syntax-highlighted spans (whose tabs were expanded to 4 spaces)
// back to original raw rune offsets inside the StreamBuffer.
func mapCodeSpanOffsets(rawCode string, spans []ui.Span, baseRuneOff int) []int {
	if len(spans) == 0 {
		return nil
	}
	rawRunes := []rune(strings.TrimRight(rawCode, "\n"))
	rawForFormatted := make([]int, 0, len(rawRunes)+16)
	for ri, r := range rawRunes {
		if r == '\t' {
			rawForFormatted = append(rawForFormatted, ri, ri, ri, ri)
		} else {
			rawForFormatted = append(rawForFormatted, ri)
		}
	}
	offs := make([]int, len(spans))
	fmtIdx := 0
	for i, sp := range spans {
		if fmtIdx < len(rawForFormatted) {
			offs[i] = baseRuneOff + rawForFormatted[fmtIdx]
		} else {
			offs[i] = baseRuneOff + len(rawRunes)
		}
		fmtIdx += len([]rune(sp.Text))
	}
	return offs
}

// normalizeStreamingMarkdown prepares in-progress Markdown so streaming answers
// never flash raw half-written markers, empty code fences, or pipe-text headers:
//   - Code blocks show starting from their first complete line.
//   - Tables show as soon as their header row is complete.
//   - Trailing half-written block markers (`#`, `-`, `*`, `>`, `--`, `` ` ``) are hidden.
//
// Once streaming ends and all text is revealed (!streaming), raw is returned untouched.
func normalizeStreamingMarkdown(raw string, streaming bool) string {
	if !streaming || raw == "" {
		return raw
	}
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	endsWithNewline := strings.HasSuffix(text, "\n")
	lines := strings.Split(text, "\n")
	if endsWithNewline && len(lines) > 0 {
		lines = lines[:len(lines)-1]
	}

	out := make([]string, 0, len(lines)+1)
	inCode := false
	inTable := false
	codeStartIdx := -1
	codeCompleteLines := 0

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		isIncomplete := i == len(lines)-1 && !endsWithNewline

		if inCode {
			if strings.HasPrefix(trimmed, "```") {
				out = append(out, line)
				inCode = false
				codeStartIdx = -1
				codeCompleteLines = 0
				continue
			}
			if isIncomplete && (trimmed == "`" || trimmed == "``") {
				continue
			}
			out = append(out, line)
			if !isIncomplete {
				codeCompleteLines++
			}
			continue
		}

		if inTable {
			if trimmed == "" || isTableRowBoundary(trimmed) {
				inTable = false
			} else {
				out = append(out, line)
				continue
			}
		}

		if strings.HasPrefix(trimmed, "```") {
			inCode = true
			codeStartIdx = len(out)
			codeCompleteLines = 0
			out = append(out, line)
			continue
		}

		if isIncomplete && isHalfWrittenBlockOpener(trimmed) {
			continue
		}

		// Table header row completed (newline arrived): emit real or synthetic separator
		// and enter inTable so subsequent separator/body rows never trigger another header.
		if !isIncomplete && !isTableSeparatorLine(trimmed) && looksLikeCompleteTableHeader(trimmed) {
			if i == len(lines)-1 {
				out = append(out, line, buildSyntheticTableSeparator(trimmed))
				inTable = true
				continue
			}
			nextIdx := i + 1
			if isTableSeparatorLine(lines[nextIdx]) {
				out = append(out, line, lines[nextIdx])
				inTable = true
				i++
				continue
			}
			nextIncomplete := nextIdx == len(lines)-1 && !endsWithNewline
			if nextIncomplete {
				nextTrim := strings.TrimSpace(lines[nextIdx])
				if nextTrim == "" || isPartialTableSeparator(nextTrim) {
					out = append(out, line, buildSyntheticTableSeparator(trimmed))
					inTable = true
					i++
					continue
				}
			}
		}

		// Hide an incomplete table header line before its newline arrives so raw pipes never flash.
		if isIncomplete && strings.HasPrefix(trimmed, "|") {
			continue
		}

		out = append(out, line)
	}

	if inCode && codeStartIdx >= 0 && codeCompleteLines == 0 {
		out = out[:codeStartIdx]
	}

	return strings.Join(out, "\n")
}

func isHalfWrittenBlockOpener(trimmed string) bool {
	switch trimmed {
	case "`", "``", "#", "##", "###", "-", "--", "*", "**", ">":
		return true
	}
	return false
}

func looksLikeCompleteTableHeader(trimmed string) bool {
	if strings.Count(trimmed, "|") < 2 {
		return false
	}
	cells := splitTableRow(trimmed)
	nonEmpty := 0
	for _, cell := range cells {
		if cell != "" {
			nonEmpty++
		}
	}
	return len(cells) >= 2 && nonEmpty >= 1
}

func isPartialTableSeparator(trimmed string) bool {
	for _, r := range trimmed {
		if r != '|' && r != '-' && r != ':' && r != ' ' && r != '\t' {
			return false
		}
	}
	return true
}

func buildSyntheticTableSeparator(headerLine string) string {
	cols := max(1, len(splitTableRow(headerLine)))
	parts := make([]string, cols)
	for i := range parts {
		parts[i] = "---"
	}
	return "| " + strings.Join(parts, " | ") + " |"
}

// parseChatInlineSpansStreaming parses inline Markdown spans while treating
// unclosed **bold**, *italic*, `code`, and ~~strike~~ runs as closed and hiding
// half-written markers during streaming.
func parseChatInlineSpansStreaming(c *ui.Context, raw string, streaming bool) []ui.Span {
	spans, _ := parseChatInlineSpansWithOffsets(c, raw, streaming, 0)
	return spans
}

func parseChatInlineSpansWithOffsets(c *ui.Context, raw string, streaming bool, baseRuneOff int) ([]ui.Span, []int) {
	t := tokens(c)
	var spans []ui.Span
	var offs []int
	var plain strings.Builder
	plainStartRune := -1
	rawRunePos := baseRuneOff

	flush := func() {
		if plain.Len() > 0 {
			spans = append(spans, ui.Span{Text: plain.String()})
			offs = append(offs, plainStartRune)
			plain.Reset()
			plainStartRune = -1
		}
	}

	for i := 0; i < len(raw); {
		if sp, next, ok := matchChatInlineSpan(c, raw, i); ok {
			flush()
			markerRunes := markerPrefixRunes(raw[i:])
			spans = append(spans, sp)
			offs = append(offs, rawRunePos+markerRunes)
			rawRunePos += utf8.RuneCountInString(raw[i:next])
			i = next
			continue
		}
		if streaming {
			if sp, next, markerRunes, ok := matchUnclosedStreamingInline(c, t, raw, i); ok {
				flush()
				if sp.Text != "" {
					spans = append(spans, sp)
					offs = append(offs, rawRunePos+markerRunes)
				}
				rawRunePos += utf8.RuneCountInString(raw[i:next])
				i = next
				continue
			}
		}
		_, sz := utf8.DecodeRuneInString(raw[i:])
		if plainStartRune < 0 {
			plainStartRune = rawRunePos
		}
		plain.WriteString(raw[i : i+sz])
		rawRunePos++
		i += sz
	}
	flush()
	if len(spans) == 0 && !streaming {
		return []ui.Span{{Text: raw}}, []int{baseRuneOff}
	}
	return spans, offs
}

func markerPrefixRunes(rest string) int {
	switch {
	case strings.HasPrefix(rest, "**"), strings.HasPrefix(rest, "~~"):
		return 2
	case strings.HasPrefix(rest, "`"), strings.HasPrefix(rest, "*"):
		return 1
	default:
		return 0
	}
}

func matchUnclosedStreamingInline(c *ui.Context, t designTokens, raw string, i int) (ui.Span, int, int, bool) {
	rest := raw[i:]
	if strings.ContainsRune(rest, '\n') {
		return ui.Span{}, i, 0, false
	}
	switch {
	case strings.HasPrefix(rest, "```"):
		return ui.Span{}, i, 0, false
	case rest == "``":
		return ui.Span{}, len(raw), 2, true
	case strings.HasPrefix(rest, "**"):
		inner := strings.TrimSuffix(rest[2:], "*")
		return ui.Span{Text: inner, Weight: 600}, len(raw), 2, true
	case strings.HasPrefix(rest, "~~"):
		inner := strings.TrimSuffix(rest[2:], "~")
		return ui.Span{Text: inner, Strikethrough: true, Color: t.Color.FgSecondary}, len(raw), 2, true
	case strings.HasPrefix(rest, "`"):
		inner := rest[1:]
		codeBg := pick(c.Theme().Dark, t.Color.SurfaceHover, t.Color.Sunken)
		return ui.Span{
			Text: inner, Font: "monospace", Size: t.Type.Caption,
			Color: t.Color.FgPrimary, Background: codeBg, Radius: 4, PaddingX: 4, PaddingY: 1,
		}, len(raw), 1, true
	case strings.HasPrefix(rest, "*") && (len(rest) == 1 || rest[1] != '*'):
		if len(rest) >= 2 && rest[1] == ' ' {
			return ui.Span{}, i, 0, false
		}
		return ui.Span{Text: rest[1:], Italic: true}, len(raw), 1, true
	case rest == "~":
		return ui.Span{}, len(raw), 1, true
	}
	return ui.Span{}, i, 0, false
}
