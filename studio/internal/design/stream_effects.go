package design

import (
	"strings"
	"time"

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

// StreamRichText renders spans with the active StreamBuffer's transition effect.
// Once settled (or when Buffer is nil), it renders plain ui.RichText with
// identical font, wrapping, and dimensions.
func StreamRichText(opts StreamTextOptions) ui.Element {
	c := ui.Current()
	if opts.Buffer == nil || opts.Buffer.Settled() || len(opts.Spans) == 0 {
		return buildBaseRichText(opts.Key, opts.Spans, opts, false)
	}
	now := c.Now()
	eff := opts.Buffer.Cfg.Effect
	totalRunes := countSpansRunes(opts.Spans)
	if totalRunes == 0 {
		return buildBaseRichText(opts.Key, opts.Spans, opts, false)
	}

	// Fast path: if every rune in this block is already settled, render plain text directly.
	if blockAlreadySettled(opts.Buffer, opts.RuneOffset, totalRunes, opts.SpanRuneOffsets, opts.Spans, now, opts.Reduced) {
		return buildBaseRichText(opts.Key, opts.Spans, opts, false)
	}

	if opts.Reduced {
		styled := styleSpansReducedMotion(opts.Spans, opts.RuneOffset, opts.SpanRuneOffsets, opts.Color, opts.Buffer, now)
		return buildBaseRichText(opts.Key, styled, opts, true)
	}

	switch eff {
	case StreamEffectBlurIn:
		styled := styleSpansBlurIn(opts.Spans, opts.RuneOffset, opts.SpanRuneOffsets, opts.Font.Size, opts.Color, opts.Buffer, now)
		return buildBaseRichText(opts.Key, styled, opts, true)
	case StreamEffectRise:
		styled := styleSpansRise(opts.Spans, opts.RuneOffset, opts.SpanRuneOffsets, opts.Font.Size, opts.Color, opts.Buffer, now)
		return buildBaseRichText(opts.Key, styled, opts, true)
	case StreamEffectSoftEdge:
		styled := styleSpansSoftEdge(opts.Spans, opts.RuneOffset, opts.SpanRuneOffsets, opts.Color, opts.Dark, opts.Buffer)
		return buildBaseRichText(opts.Key, styled, opts, true)
	case StreamEffectDecode:
		return renderOverlayStreamText(opts, StreamEffectDecode)
	case StreamEffectPixelTrail:
		return renderOverlayStreamText(opts, StreamEffectPixelTrail)
	default:
		return buildBaseRichText(opts.Key, opts.Spans, opts, false)
	}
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
		n += len([]rune(sp.Text))
	}
	return n
}

func blockAlreadySettled(buf *StreamBuffer, runeOffset, runeCount int, spanOffsets []int, spans []ui.Span, now time.Time, reduced bool) bool {
	endRune := runeOffset + runeCount
	if len(spanOffsets) == len(spans) && len(spans) > 0 {
		last := len(spans) - 1
		endRune = max(endRune, spanOffsets[last]+len([]rune(spans[last].Text)))
	}
	if !reduced {
		clearDist := effectClearDistance(buf.Cfg.Effect)
		if clearDist > 0 && buf.Front()-float64(endRune-1) < clearDist {
			return false
		}
	}
	durMs := effectAgeDurationMs(buf.Cfg.Effect, reduced)
	if durMs <= 0 {
		return true
	}
	for _, u := range buf.VisibleUnits() {
		if u.EndRune <= runeOffset {
			continue
		}
		if u.StartRune >= endRune {
			break
		}
		if ts, ok := buf.UnitBirth(u.StartRune); ok {
			if now.Sub(ts).Seconds()*1000 < durMs {
				return false
			}
		}
	}
	return true
}

func unitBirthForRune(buf *StreamBuffer, globalRune int) (time.Time, bool) {
	if ts, ok := buf.UnitBirth(globalRune); ok {
		return ts, true
	}
	units := buf.VisibleUnits()
	lo, hi := 0, len(units)-1
	for lo <= hi {
		mid := (lo + hi) / 2
		u := units[mid]
		if globalRune < u.StartRune {
			hi = mid - 1
		} else if globalRune >= u.EndRune {
			lo = mid + 1
		} else {
			return buf.UnitBirth(u.StartRune)
		}
	}
	return time.Time{}, false
}

type streamBaseSpan struct {
	color         s.Color
	bg            s.Color
	baselineShift float32
}

// streamSpanOverlay is a comparable style key describing per-rune visual overrides
// layered on top of a base ui.Span, allowing adjacent runes with identical visual
// attributes to coalesce without comparing non-comparable ui.Span values.
type streamSpanOverlay struct {
	color         s.Color
	hasColor      bool
	bg            s.Color
	hasBg         bool
	baselineShift float32
	hasBaseline   bool
	shadowBlur    float32
	shadowColor   s.Color
	hasShadow     bool
}

func resolveBaseSpan(sp ui.Span, fallback s.Color) streamBaseSpan {
	r := s.Resolve(sp.Style)
	col := fallback
	if c := r.TextColor(); c.IsSet() && c.A > 0 {
		col = c
	}
	return streamBaseSpan{
		color:         col,
		bg:            r.Background(),
		baselineShift: r.BaselineShift(),
	}
}

func applyStreamOverlay(base ui.Span, text string, ov streamSpanOverlay) ui.Span {
	var attrs [5]s.Attr
	n := 0
	attrs[n] = base.Style
	n++
	if ov.hasColor {
		attrs[n] = s.TextColor(ov.color)
		n++
	}
	if ov.hasBg {
		attrs[n] = s.Background(ov.bg)
		n++
	}
	if ov.hasBaseline {
		attrs[n] = s.BaselineShift(ov.baselineShift)
		n++
	}
	if ov.hasShadow {
		attrs[n] = ui.TextShadow(0, 0, ov.shadowBlur, ov.shadowColor)
		n++
	}
	out := base
	out.Text = text
	out.Style = s.Of(attrs[:n]...)
	return out
}

// splitStyledSpans applies styleFn(globalRuneIdx, baseMeta) per rune while
// coalescing adjacent runes with identical visual attributes into single spans.
func splitStyledSpans(
	spans []ui.Span,
	runeOffset int,
	spanOffsets []int,
	fallback s.Color,
	styleFn func(globalRune int, base streamBaseSpan) streamSpanOverlay,
) []ui.Span {
	out := make([]ui.Span, 0, len(spans)+8)
	pos := runeOffset
	useExplicit := len(spanOffsets) == len(spans)
	for si, sp := range spans {
		if useExplicit {
			pos = spanOffsets[si]
		}
		runes := []rune(sp.Text)
		if len(runes) == 0 {
			continue
		}
		baseMeta := resolveBaseSpan(sp, fallback)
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
		for _, r := range runes {
			ov := styleFn(pos, baseMeta)
			if hasCur && ov == curOv {
				runBuf.WriteRune(r)
			} else {
				flush()
				curOv = ov
				hasCur = true
				runBuf.WriteRune(r)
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

func explicitColorOverlay(base streamBaseSpan) streamSpanOverlay {
	return streamSpanOverlay{color: base.color, hasColor: true}
}

func styleSpansReducedMotion(spans []ui.Span, runeOffset int, spanOffsets []int, fallback s.Color, buf *StreamBuffer, now time.Time) []ui.Span {
	return splitStyledSpans(spans, runeOffset, spanOffsets, fallback, func(pos int, base streamBaseSpan) streamSpanOverlay {
		ts, ok := unitBirthForRune(buf, pos)
		if !ok {
			return explicitColorOverlay(base)
		}
		ageMs := now.Sub(ts).Seconds() * 1000
		if ageMs >= StreamReducedMotionFadeMs {
			return explicitColorOverlay(base)
		}
		alpha := float32(StreamEaseOut(max(0, ageMs/StreamReducedMotionFadeMs)))
		ov := streamSpanOverlay{color: base.color.Alpha(alpha), hasColor: true}
		if base.bg.IsSet() && base.bg.A > 0 {
			ov.bg = base.bg.Alpha(alpha)
			ov.hasBg = true
		}
		return ov
	})
}

func styleSpansBlurIn(spans []ui.Span, runeOffset int, spanOffsets []int, fontSize float32, fallback s.Color, buf *StreamBuffer, now time.Time) []ui.Span {
	if fontSize <= 0 {
		fontSize = 14
	}
	blurClearMs := StreamBlurInDurationMs * StreamBlurInClearFrac
	maxSigma := StreamBlurInSigmaEm * fontSize
	return splitStyledSpans(spans, runeOffset, spanOffsets, fallback, func(pos int, base streamBaseSpan) streamSpanOverlay {
		ts, ok := unitBirthForRune(buf, pos)
		if !ok {
			return explicitColorOverlay(base)
		}
		ageMs := now.Sub(ts).Seconds() * 1000
		if ageMs >= StreamBlurInDurationMs {
			return explicitColorOverlay(base)
		}
		opacity := float32(StreamEaseOut(max(0, ageMs/StreamBlurInDurationMs)))
		ov := streamSpanOverlay{hasColor: true}
		if base.bg.IsSet() && base.bg.A > 0 {
			ov.bg = base.bg.Alpha(opacity)
			ov.hasBg = true
		}
		// Blur clears within the first 60% of duration; drop filter completely once gone.
		if ageMs < blurClearMs {
			blurFrac := float32(1.0 - StreamEaseOut(max(0, ageMs/blurClearMs)))
			sigma := maxSigma * blurFrac
			if sigma > 0.05 {
				ov.color = base.color.Alpha(opacity * (1.0 - 0.80*blurFrac))
				ov.shadowBlur = sigma
				ov.shadowColor = base.color.Alpha(opacity * 0.85 * blurFrac)
				ov.hasShadow = true
				return ov
			}
		}
		ov.color = base.color.Alpha(opacity)
		return ov
	})
}

func styleSpansRise(spans []ui.Span, runeOffset int, spanOffsets []int, fontSize float32, fallback s.Color, buf *StreamBuffer, now time.Time) []ui.Span {
	if fontSize <= 0 {
		fontSize = 14
	}
	maxLift := StreamRiseDistanceEm * fontSize
	maxBlur := StreamRiseBlurEm * fontSize
	return splitStyledSpans(spans, runeOffset, spanOffsets, fallback, func(pos int, base streamBaseSpan) streamSpanOverlay {
		ts, ok := unitBirthForRune(buf, pos)
		if !ok {
			return explicitColorOverlay(base)
		}
		ageMs := now.Sub(ts).Seconds() * 1000
		if ageMs >= StreamRiseDurationMs {
			return explicitColorOverlay(base)
		}
		e := float32(StreamEaseOut(max(0, ageMs/StreamRiseDurationMs)))
		rem := 1.0 - e
		ov := streamSpanOverlay{
			hasColor:      true,
			baselineShift: base.baselineShift - maxLift*rem,
			hasBaseline:   true,
		}
		if base.bg.IsSet() && base.bg.A > 0 {
			ov.bg = base.bg.Alpha(e)
			ov.hasBg = true
		}
		if sigma := maxBlur * rem; sigma > 0.05 {
			ov.color = base.color.Alpha(e * (1.0 - 0.65*rem))
			ov.shadowBlur = sigma
			ov.shadowColor = base.color.Alpha(e * 0.75 * rem)
			ov.hasShadow = true
		} else {
			ov.color = base.color.Alpha(e)
		}
		return ov
	})
}

func streamAccentOklch(h float32, dark bool) s.Color {
	if dark {
		return s.Oklch(0.80, 0.15, h)
	}
	return s.Oklch(0.62, 0.21, h)
}

func styleSpansSoftEdge(spans []ui.Span, runeOffset int, spanOffsets []int, fallback s.Color, dark bool, buf *StreamBuffer) []ui.Span {
	front := buf.Front()
	clearDist := 2.4 * StreamSoftEdgeLetters
	return splitStyledSpans(spans, runeOffset, spanOffsets, fallback, func(pos int, base streamBaseSpan) streamSpanOverlay {
		dist := front - float64(pos)
		if dist >= clearDist {
			return explicitColorOverlay(base)
		}
		if dist <= 0 {
			ov := streamSpanOverlay{color: s.Transparent, hasColor: true}
			if base.bg.IsSet() && base.bg.A > 0 {
				ov.bg = s.Transparent
				ov.hasBg = true
			}
			return ov
		}
		alpha := float32(min(1.0, dist/StreamSoftEdgeLetters))
		u := min(1.0, dist/clearDist)
		h := float32(300.0 + StreamSoftEdgeHueSpan*(0.5-u))
		tintMix := float32(StreamSoftEdgeTint * (1.0 - u*u))
		ov := streamSpanOverlay{
			color:    base.color.MixOklab(streamAccentOklch(h, dark), tintMix).Alpha(alpha),
			hasColor: true,
		}
		if base.bg.IsSet() && base.bg.A > 0 {
			ov.bg = base.bg.Alpha(alpha)
			ov.hasBg = true
		}
		return ov
	})
}
