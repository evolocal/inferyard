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

func (m *mdStreamCursor) nextOffset(text string) int {
	if m == nil || m.buf == nil || m.buf.Settled() || text == "" {
		return 0
	}
	anchor := markdownAnchorSnippet(text)
	if anchor == "" {
		return m.runeCursor
	}
	if idx := strings.Index(m.visible[m.searchByte:], anchor); idx >= 0 {
		m.runeCursor += utf8.RuneCountInString(m.visible[m.searchByte : m.searchByte+idx])
		m.searchByte += idx
		off := m.runeCursor
		m.runeCursor += utf8.RuneCountInString(anchor)
		m.searchByte += len(anchor)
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
	spans := parseChatInlineSpansStreaming(c, raw, m != nil && m.streaming)
	if m == nil || m.buf == nil || m.buf.Settled() {
		el := ui.RichText(c.Key("md-rt-"+key), spans...).FontSize(font.Size).TextColor(color).Selectable()
		if font.Weight > 0 {
			el.FontWeight(font.Weight)
		}
		if font.LineHeight > 0 {
			el.LineHeight(font.LineHeight)
		}
		if font.Features != "" {
			el.FontFeatures(font.Features)
		}
		return el
	}
	off := m.nextOffset(raw)
	return design.StreamRichText(c, design.StreamTextOptions{
		Key:        "md-" + key,
		Spans:      spans,
		RuneOffset: off,
		Font:       font,
		Color:      color,
		Dark:       m.dark,
		Reduced:    m.reduced,
		Selectable: true,
		Buffer:     m.buf,
	})
}

// normalizeStreamingMarkdown prepares in-progress Markdown so streaming answers
// never flash raw half-written markers, partial code fences, or pipe-text headers:
//   - Code blocks show starting from their first complete line.
//   - Tables show as soon as their header row is complete.
//   - Trailing half-written block markers (`#`, `-`, `*`, `>`, `--`, `` ` ``) are hidden.
//
// Once streaming ends (!streaming), raw is returned untouched.
func normalizeStreamingMarkdown(raw string, streaming bool) string {
	if !streaming || raw == "" {
		return raw
	}
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	endsWithNewline := strings.HasSuffix(text, "\n")

	out := make([]string, 0, len(lines))
	inCode := false
	codeStartIdx := -1
	codeCompleteLines := 0

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		isLast := i == len(lines)-1 && !endsWithNewline

		if inCode {
			if strings.HasPrefix(trimmed, "```") {
				out = append(out, line)
				inCode = false
				codeStartIdx = -1
				codeCompleteLines = 0
				continue
			}
			// Hide a half-written closing fence (` or ``) on the trailing incomplete line.
			if isLast && (trimmed == "`" || trimmed == "``") {
				continue
			}
			out = append(out, line)
			if !isLast {
				codeCompleteLines++
			}
			continue
		}

		if strings.HasPrefix(trimmed, "```") {
			// Opening fence must finish its header line and have at least one complete code line.
			inCode = true
			codeStartIdx = len(out)
			codeCompleteLines = 0
			out = append(out, line)
			continue
		}

		// Hide half-written block openers on the trailing incomplete line.
		if isLast && isHalfWrittenBlockOpener(trimmed) {
			continue
		}

		// Table header row completed: if followed by an incomplete separator or EOF,
		// synthesize a separator so the table appears cleanly once its header row completes.
		if !isLast && looksLikeCompleteTableHeader(trimmed) {
			nextIdx := i + 1
			if nextIdx == len(lines)-1 && !endsWithNewline {
				nextTrim := strings.TrimSpace(lines[nextIdx])
				if nextTrim == "" || isPartialTableSeparator(nextTrim) {
					out = append(out, line, buildSyntheticTableSeparator(trimmed))
					i++ // consume partial separator line
					continue
				}
			}
		}

		// Hide a half-written table header line on the last incomplete line before its newline arrives.
		if isLast && strings.HasPrefix(trimmed, "|") && !strings.HasSuffix(trimmed, "|") {
			continue
		}

		out = append(out, line)
	}

	// If an unclosed code block has no complete code line yet, hide it until line 1 finishes.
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
	if !streaming {
		return parseChatInlineSpans(c, raw)
	}
	t := tokens(c)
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
		if sp, next, ok := matchUnclosedStreamingInline(c, t, raw, i); ok {
			flush()
			if sp.Text != "" {
				spans = append(spans, sp)
			}
			i = next
			continue
		}
		plain.WriteByte(raw[i])
		i++
	}
	flush()
	if len(spans) == 0 {
		return nil
	}
	return spans
}

// matchUnclosedStreamingInline handles an unclosed inline marker whose tail
// extends to the end of the current line/block during streaming.
func matchUnclosedStreamingInline(c *ui.Context, t designTokens, raw string, i int) (ui.Span, int, bool) {
	rest := raw[i:]
	if strings.ContainsRune(rest, '\n') {
		return ui.Span{}, i, false
	}
	switch {
	case strings.HasPrefix(rest, "```"):
		return ui.Span{}, i, false
	case strings.HasPrefix(rest, "**"):
		inner := strings.TrimSuffix(rest[2:], "*")
		return ui.Span{Text: inner, Weight: 600}, len(raw), true
	case strings.HasPrefix(rest, "~~"):
		inner := strings.TrimSuffix(rest[2:], "~")
		return ui.Span{Text: inner, Strikethrough: true, Color: t.Color.FgSecondary}, len(raw), true
	case strings.HasPrefix(rest, "`"):
		inner := rest[1:]
		codeBg := pick(c.Theme().Dark, t.Color.SurfaceHover, t.Color.Sunken)
		return ui.Span{
			Text: inner, Font: "monospace", Size: t.Type.Caption,
			Color: t.Color.FgPrimary, Background: codeBg, Radius: 4, PaddingX: 4, PaddingY: 1,
		}, len(raw), true
	case strings.HasPrefix(rest, "*") && (len(rest) == 1 || rest[1] != '*'):
		// Do not swallow lone "* " bullet prefixes; otherwise treat *italic as closed.
		if len(rest) >= 2 && rest[1] == ' ' {
			return ui.Span{}, i, false
		}
		return ui.Span{Text: rest[1:], Italic: true}, len(raw), true
	case rest == "~":
		// Hide half-written ~~ opener.
		return ui.Span{}, len(raw), true
	}
	return ui.Span{}, i, false
}
