package design

import (
	"strings"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// StreamTextOptions configures rendering for a streamed rich/plain text block.
type StreamTextOptions struct {
	Key             string
	Spans           []ui.Span
	RuneOffset      int
	SpanRuneOffsets []int // optional raw rune start offset per span (overrides contiguous offset)
	Font            ui.Font
	LineHeight      float32
	Color           s.Color
	Dark            bool
	Reduced         bool
	NoWrap          bool
	Selectable      bool
	Buffer          *StreamBuffer
}

// StreamText renders plain text using StreamRichText.
func StreamText(text string, opts StreamTextOptions) ui.Element {
	opts.Spans = []ui.Span{{Text: text}}
	return StreamRichText(opts)
}

// StreamRichText renders spans with smooth opacity fade-in for newly arrived
// chunks. Once settled (or when Buffer is nil), it renders plain ui.Spans with
// identical font, wrapping, and dimensions.
func StreamRichText(opts StreamTextOptions) ui.Element {
	c := ui.Current()
	if opts.Buffer == nil || opts.Buffer.Settled() || len(opts.Spans) == 0 {
		return buildBaseRichText(opts.Key, opts.Spans, opts, false)
	}
	now := c.Now()
	totalRunes := countSpansRunes(opts.Spans)
	if totalRunes == 0 {
		return buildBaseRichText(opts.Key, opts.Spans, opts, false)
	}
	endRune := opts.RuneOffset + totalRunes
	if len(opts.SpanRuneOffsets) == len(opts.Spans) {
		last := len(opts.Spans) - 1
		endRune = max(endRune, opts.SpanRuneOffsets[last]+utf8.RuneCountInString(opts.Spans[last].Text))
	}
	fadeMs := streamFadeDurationMs(opts.Reduced)
	if !opts.Buffer.blockFadeActive(opts.RuneOffset, endRune, now, fadeMs) {
		return buildBaseRichText(opts.Key, opts.Spans, opts, false)
	}
	styled := styleSpansFadeIn(opts.Spans, opts.RuneOffset, opts.SpanRuneOffsets, opts.Color, opts.Buffer, now, fadeMs)
	return buildBaseRichText(opts.Key, styled, opts, true)
}

func streamFontStyle(font ui.Font, lineHeight float32) s.Attr {
	var attrs [6]s.Attr
	n := 0
	if font.Family != "" {
		attrs[n] = s.Font(font.Family)
		n++
	}
	if font.Size > 0 {
		attrs[n] = s.FontSize(font.Size)
		n++
	}
	if font.Weight > 0 {
		attrs[n] = s.FontWeight(s.Weight(font.Weight))
		n++
	}
	if font.Italic {
		attrs[n] = s.Italic(true)
		n++
	}
	if font.Features != "" {
		attrs[n] = s.FontFeatures(font.Features)
		n++
	}
	if lineHeight > 0 {
		attrs[n] = s.LineHeight(lineHeight)
		n++
	}
	return s.Of(attrs[:n]...)
}

func buildBaseRichText(key string, spans []ui.Span, opts StreamTextOptions, transparentFallback bool) ui.Element {
	var attrs [4]s.Attr
	n := 0
	attrs[n] = streamFontStyle(opts.Font, opts.LineHeight)
	n++
	if transparentFallback {
		attrs[n] = s.TextColor(s.Transparent)
		n++
	} else if opts.Color.IsSet() && opts.Color.A > 0 {
		attrs[n] = s.TextColor(opts.Color)
		n++
	}
	if opts.NoWrap {
		attrs[n] = s.NoWrap(true)
		n++
	} else {
		attrs[n] = s.MinWidth(0)
		n++
	}
	el := ui.Spans(spans).Key("st-rt-" + key).Style(attrs[:n]...)
	if opts.Font.Lang != "" {
		el.Lang(opts.Font.Lang)
	}
	if opts.Selectable {
		el.Selectable()
	}
	return el
}

func countSpansRunes(spans []ui.Span) int {
	n := 0
	for _, sp := range spans {
		n += utf8.RuneCountInString(sp.Text)
	}
	return n
}

type streamSpanOverlay struct {
	color    s.Color
	bg       s.Color
	hasBg    bool
}

func applyStreamOverlay(base ui.Span, text string, ov streamSpanOverlay) ui.Span {
	var attrs [3]s.Attr
	n := 0
	attrs[n] = base.Style
	n++
	attrs[n] = s.TextColor(ov.color)
	n++
	if ov.hasBg {
		attrs[n] = s.Background(ov.bg)
		n++
	}
	out := base
	out.Text = text
	out.Style = s.Of(attrs[:n]...)
	return out
}

func styleSpansFadeIn(
	spans []ui.Span,
	runeOffset int,
	spanOffsets []int,
	fallback s.Color,
	buf *StreamBuffer,
	now time.Time,
	fadeMs float64,
) []ui.Span {
	out := make([]ui.Span, 0, len(spans)+4)
	pos := runeOffset
	useExplicit := len(spanOffsets) == len(spans)
	for si, sp := range spans {
		if useExplicit {
			pos = spanOffsets[si]
		}
		if sp.Text == "" {
			continue
		}
		r := s.Resolve(sp.Style)
		baseColor := fallback
		if c := r.TextColor(); c.IsSet() && c.A > 0 {
			baseColor = c
		}
		baseBg := r.Background()
		hasBaseBg := baseBg.IsSet() && baseBg.A > 0

		var runBuf strings.Builder
		var curOv streamSpanOverlay
		hasCur := false
		flush := func() {
			if !hasCur || runBuf.Len() == 0 {
				return
			}
			out = append(out, applyStreamOverlay(sp, runBuf.String(), curOv))
			runBuf.Reset()
		}
		for _, ch := range sp.Text {
			alpha := float32(1.0)
			if ts, ok := buf.BirthForRune(pos); ok {
				ageMs := now.Sub(ts).Seconds() * 1000
				if ageMs < fadeMs {
					alpha = float32(StreamEaseOut(max(0, ageMs/fadeMs)))
				}
			}
			ov := streamSpanOverlay{color: baseColor.Alpha(alpha)}
			if hasBaseBg && alpha < 1.0 {
				ov.bg = baseBg.Alpha(alpha)
				ov.hasBg = true
			}
			if hasCur && ov == curOv {
				runBuf.WriteRune(ch)
			} else {
				flush()
				curOv = ov
				hasCur = true
				runBuf.WriteRune(ch)
			}
			pos++
		}
		flush()
	}
	if len(out) == 0 {
		return spans
	}
	return out
}
