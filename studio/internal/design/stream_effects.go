package design

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

// StreamTextOptions configures rendering for a streamed rich/plain text block.
type StreamTextOptions struct {
	Key             string
	Spans           []ui.Span
	RuneOffset      int
	SpanRuneOffsets []int // optional raw rune start offset per span (overrides contiguous offset)
	Font            ui.Font
	Color           ui.Color
	Dark            bool
	Reduced         bool
	NoWrap          bool
	Selectable      bool
	Buffer          *StreamBuffer
}

// StreamText renders plain text using StreamRichText.
func StreamText(c *ui.Context, text string, opts StreamTextOptions) ui.Element {
	opts.Spans = []ui.Span{{Text: text}}
	return StreamRichText(c, opts)
}

// StreamRichText renders spans with the active StreamBuffer's transition effect.
// Once settled (or when Buffer is nil), it renders plain ui.RichText with
// identical font, wrapping, and dimensions.
func StreamRichText(c *ui.Context, opts StreamTextOptions) ui.Element {
	if opts.Buffer == nil || opts.Buffer.Settled() || len(opts.Spans) == 0 {
		return buildBaseRichText(c, opts.Key, opts.Spans, opts, false)
	}
	now := c.Now()
	eff := opts.Buffer.Cfg.Effect
	totalRunes := countSpansRunes(opts.Spans)
	if totalRunes == 0 {
		return buildBaseRichText(c, opts.Key, opts.Spans, opts, false)
	}

	// Fast path: if every rune in this block is already settled, render plain text directly.
	if blockAlreadySettled(opts.Buffer, opts.RuneOffset, totalRunes, opts.SpanRuneOffsets, opts.Spans, now, opts.Reduced) {
		return buildBaseRichText(c, opts.Key, opts.Spans, opts, false)
	}

	if opts.Reduced {
		styled := styleSpansReducedMotion(opts.Spans, opts.RuneOffset, opts.SpanRuneOffsets, opts.Color, opts.Buffer, now)
		return buildBaseRichText(c, opts.Key, styled, opts, true)
	}

	switch eff {
	case StreamEffectBlurIn:
		styled := styleSpansBlurIn(opts.Spans, opts.RuneOffset, opts.SpanRuneOffsets, opts.Font.Size, opts.Color, opts.Buffer, now)
		return buildBaseRichText(c, opts.Key, styled, opts, true)
	case StreamEffectRise:
		styled := styleSpansRise(opts.Spans, opts.RuneOffset, opts.SpanRuneOffsets, opts.Font.Size, opts.Color, opts.Buffer, now)
		return buildBaseRichText(c, opts.Key, styled, opts, true)
	case StreamEffectSoftEdge:
		styled := styleSpansSoftEdge(opts.Spans, opts.RuneOffset, opts.SpanRuneOffsets, opts.Color, opts.Dark, opts.Buffer)
		return buildBaseRichText(c, opts.Key, styled, opts, true)
	case StreamEffectDecode:
		return renderOverlayStreamText(c, opts, StreamEffectDecode)
	case StreamEffectPixelTrail:
		return renderOverlayStreamText(c, opts, StreamEffectPixelTrail)
	default:
		return buildBaseRichText(c, opts.Key, opts.Spans, opts, false)
	}
}

func buildBaseRichText(c *ui.Context, key string, spans []ui.Span, opts StreamTextOptions, transparentFallback bool) ui.Element {
	el := ui.RichText(c.Key("st-rt-"+key), spans...)
	if opts.Font.Family != "" {
		el.Font(opts.Font.Family)
	}
	if opts.Font.Size > 0 {
		el.FontSize(opts.Font.Size)
	}
	if opts.Font.Weight > 0 {
		el.FontWeight(opts.Font.Weight)
	}
	if opts.Font.LineHeight > 0 {
		el.LineHeight(opts.Font.LineHeight)
	}
	if opts.Font.Features != "" {
		el.FontFeatures(opts.Font.Features)
	}
	if transparentFallback {
		el.TextColor(ui.Transparent)
	} else if opts.Color.A > 0 {
		el.TextColor(opts.Color)
	}
	if opts.NoWrap {
		el.NoWrap()
	} else {
		el.MinWidth(0)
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

func baseSpanColor(sp ui.Span, fallback ui.Color) ui.Color {
	if sp.Color.A > 0 {
		return sp.Color
	}
	return fallback
}

// splitStyledSpans applies styleFn(globalRuneIdx, baseSpan) per rune while
// coalescing adjacent runes with identical visual attributes into single spans.
func splitStyledSpans(
	spans []ui.Span,
	runeOffset int,
	spanOffsets []int,
	styleFn func(globalRune int, base ui.Span) ui.Span,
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
		var runBuf strings.Builder
		var curStyle ui.Span
		hasCur := false
		flush := func() {
			if !hasCur || runBuf.Len() == 0 {
				return
			}
			curStyle.Text = runBuf.String()
			out = append(out, curStyle)
			runBuf.Reset()
		}
		for _, r := range runes {
			styled := styleFn(pos, sp)
			styled.Text = ""
			if hasCur && styled == curStyle {
				runBuf.WriteRune(r)
			} else {
				flush()
				curStyle = styled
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

func withExplicitColor(base ui.Span, fallback ui.Color) ui.Span {
	out := base
	out.Color = baseSpanColor(base, fallback)
	return out
}

func styleSpansReducedMotion(spans []ui.Span, runeOffset int, spanOffsets []int, fallback ui.Color, buf *StreamBuffer, now time.Time) []ui.Span {
	return splitStyledSpans(spans, runeOffset, spanOffsets, func(pos int, base ui.Span) ui.Span {
		ts, ok := unitBirthForRune(buf, pos)
		if !ok {
			return withExplicitColor(base, fallback)
		}
		ageMs := now.Sub(ts).Seconds() * 1000
		if ageMs >= StreamReducedMotionFadeMs {
			return withExplicitColor(base, fallback)
		}
		alpha := float32(StreamEaseOut(max(0, ageMs/StreamReducedMotionFadeMs)))
		out := base
		out.Color = baseSpanColor(base, fallback).Alpha(alpha)
		if out.Background.A > 0 {
			out.Background = out.Background.Alpha(alpha)
		}
		return out
	})
}

func styleSpansBlurIn(spans []ui.Span, runeOffset int, spanOffsets []int, fontSize float32, fallback ui.Color, buf *StreamBuffer, now time.Time) []ui.Span {
	if fontSize <= 0 {
		fontSize = 14
	}
	blurClearMs := StreamBlurInDurationMs * StreamBlurInClearFrac
	maxSigma := StreamBlurInSigmaEm * fontSize
	return splitStyledSpans(spans, runeOffset, spanOffsets, func(pos int, base ui.Span) ui.Span {
		ts, ok := unitBirthForRune(buf, pos)
		if !ok {
			return withExplicitColor(base, fallback)
		}
		ageMs := now.Sub(ts).Seconds() * 1000
		if ageMs >= StreamBlurInDurationMs {
			return withExplicitColor(base, fallback)
		}
		opacity := float32(StreamEaseOut(max(0, ageMs/StreamBlurInDurationMs)))
		col := baseSpanColor(base, fallback)
		out := base
		if out.Background.A > 0 {
			out.Background = out.Background.Alpha(opacity)
		}
		// Blur clears within the first 60% of duration; drop filter completely once gone.
		if ageMs < blurClearMs {
			blurFrac := float32(1.0 - StreamEaseOut(max(0, ageMs/blurClearMs)))
			sigma := maxSigma * blurFrac
			if sigma > 0.05 {
				out.Color = col.Alpha(opacity * (1.0 - 0.80*blurFrac))
				out.Shadow = ui.NewTextShadow(0, 0, sigma, col.Alpha(opacity*0.85*blurFrac))
				return out
			}
		}
		out.Color = col.Alpha(opacity)
		return out
	})
}

func styleSpansRise(spans []ui.Span, runeOffset int, spanOffsets []int, fontSize float32, fallback ui.Color, buf *StreamBuffer, now time.Time) []ui.Span {
	if fontSize <= 0 {
		fontSize = 14
	}
	maxLift := StreamRiseDistanceEm * fontSize
	maxBlur := StreamRiseBlurEm * fontSize
	return splitStyledSpans(spans, runeOffset, spanOffsets, func(pos int, base ui.Span) ui.Span {
		ts, ok := unitBirthForRune(buf, pos)
		if !ok {
			return withExplicitColor(base, fallback)
		}
		ageMs := now.Sub(ts).Seconds() * 1000
		if ageMs >= StreamRiseDurationMs {
			return withExplicitColor(base, fallback)
		}
		e := float32(StreamEaseOut(max(0, ageMs/StreamRiseDurationMs)))
		rem := 1.0 - e
		col := baseSpanColor(base, fallback)
		out := base
		out.BaselineShift = base.BaselineShift - maxLift*rem
		if out.Background.A > 0 {
			out.Background = out.Background.Alpha(e)
		}
		if sigma := maxBlur * rem; sigma > 0.05 {
			out.Color = col.Alpha(e * (1.0 - 0.65*rem))
			out.Shadow = ui.NewTextShadow(0, 0, sigma, col.Alpha(e*0.75*rem))
		} else {
			out.Color = col.Alpha(e)
		}
		return out
	})
}

func streamAccentOklch(h float32, dark bool) ui.Color {
	if dark {
		return ui.Oklch(0.80, 0.15, h)
	}
	return ui.Oklch(0.62, 0.21, h)
}

func styleSpansSoftEdge(spans []ui.Span, runeOffset int, spanOffsets []int, fallback ui.Color, dark bool, buf *StreamBuffer) []ui.Span {
	front := buf.Front()
	clearDist := 2.4 * StreamSoftEdgeLetters
	return splitStyledSpans(spans, runeOffset, spanOffsets, func(pos int, base ui.Span) ui.Span {
		dist := front - float64(pos)
		if dist >= clearDist {
			return withExplicitColor(base, fallback)
		}
		if dist <= 0 {
			out := base
			out.Color = ui.Transparent
			if out.Background.A > 0 {
				out.Background = ui.Transparent
			}
			return out
		}
		alpha := float32(min(1.0, dist/StreamSoftEdgeLetters))
		u := min(1.0, dist/clearDist)
		h := float32(300.0 + StreamSoftEdgeHueSpan*(0.5-u))
		tintMix := float32(StreamSoftEdgeTint * (1.0 - u*u))
		col := baseSpanColor(base, fallback).MixOklab(streamAccentOklch(h, dark), tintMix).Alpha(alpha)
		out := base
		out.Color = col
		if out.Background.A > 0 {
			out.Background = out.Background.Alpha(alpha)
		}
		return out
	})
}
