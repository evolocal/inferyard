package design

import (
	"strings"
	"unicode/utf16"

	"github.com/egoist/mygo/ui"
)

const (
	decodeWideStandIns   = "acenorsuvxz0235689=+*"
	decodeNarrowStandIns = "il1!:;|."
	decodeNarrowChars    = "ijlftIr1!.,;:'\"|()[]-"
)

var (
	decodeWideRunes   = []rune(decodeWideStandIns)
	decodeNarrowRunes = []rune(decodeNarrowStandIns)
	// Common full-width CJK glyph code points for Decode visual stand-ins (not UI copy).
	decodeCJKRunes = []rune{
		0x7684, 0x4E00, 0x662F, 0x5728, 0x4E0D, 0x4E86, 0x6709, 0x548C,
		0x4EBA, 0x8FD9, 0x4E2D, 0x5927, 0x4E3A, 0x4E0A, 0x4E2A, 0x56FD,
		0x6211, 0x4EE5, 0x8981, 0x4ED6, 0x65F6, 0x6765, 0x7528, 0x4EEC,
		0x751F, 0x5230, 0x4F5C, 0x5730, 0x4E8E, 0x51FA, 0x5C31, 0x5206,
		0x5BF9, 0x6210, 0x4F1A, 0x53EF, 0x4E3B, 0x53D1, 0x5E74, 0x52A8,
		0x540C, 0x5DE5, 0x4E5F, 0x80FD, 0x4E0B, 0x8FC7, 0x5B50, 0x8BF4,
		0x4EA7, 0x79CD, 0x9762, 0x800C, 0x65B9, 0x540E, 0x591A, 0x5B9A,
		0x884C, 0x5B66, 0x6CD5, 0x6240, 0x6C11, 0x5F97, 0x7ECF, 0x5341,
		0x4E09, 0x4E4B, 0x8FDB, 0x7740, 0x7B49, 0x90E8, 0x5EA6, 0x5BB6,
		0x7535, 0x529B, 0x91CC, 0x5982, 0x6C34, 0x5316, 0x9AD8, 0x81EA,
		0x4E8C, 0x7406, 0x8D77, 0x5C0F, 0x7269, 0x73B0, 0x5B9E, 0x52A0,
		0x91CF, 0x90FD, 0x4E24, 0x4F53, 0x5236, 0x673A, 0x5F53, 0x4F7F,
	}
)

// renderOverlayStreamText renders base text with the active trailing letters
// kept in place (transparent) while painting Decode stand-ins or Pixel trail
// blocks in an accessibility-hidden overlay canvas.
func renderOverlayStreamText(c *ui.Context, opts StreamTextOptions, eff StreamEffect) ui.Element {
	front := opts.Buffer.Front()
	hideDist := StreamDecodeTailLetters
	if eff == StreamEffectPixelTrail {
		hideDist = StreamPixelTrailCoarseLetters + StreamPixelTrailFineLetters
	}
	masked := splitStyledSpans(opts.Spans, opts.RuneOffset, opts.SpanRuneOffsets, func(pos int, base ui.Span) ui.Span {
		dist := front - float64(pos)
		if dist < hideDist {
			out := base
			out.Color = ui.Transparent
			if out.Background.A > 0 {
				out.Background = ui.Transparent
			}
			return out
		}
		return withExplicitColor(base, opts.Color)
	})

	box := ui.Box(c.Key("st-ov-wrap-" + opts.Key))
	if !opts.NoWrap {
		box.FillWidth().MinWidth(0)
	}
	pixState := ui.Local(box, "pixelLayer", func() pixelLayerState { return pixelLayerState{} })

	box.Children(func() {
		buildBaseRichText(c, opts.Key, masked, opts, true)

		ui.Box(c.Key("st-ov-canvas-"+opts.Key)).
			Absolute().Fill().PassThrough().AccessHidden(true).
			Draw(func(p *ui.Painter, rect ui.Rect) {
				paintOverlayEffect(p, rect, pixState, opts, eff)
				if !opts.Buffer.Settled() {
					p.AnimationFrame()
				}
			})
	})
	return box
}

func paintOverlayEffect(
	p *ui.Painter,
	rect ui.Rect,
	pixState *pixelLayerState,
	opts StreamTextOptions,
	eff StreamEffect,
) {
	if rect.W <= 0 || rect.H <= 0 {
		return
	}
	wrapW := rect.W
	if opts.NoWrap {
		wrapW = 0
	}
	layout := ui.ShapeRichText(opts.Spans, opts.Font, wrapW)
	var allText strings.Builder
	for _, sp := range opts.Spans {
		allText.WriteString(sp.Text)
	}
	runes := []rune(allText.String())
	utf16Offs := buildUTF16Offsets(runes)

	switch eff {
	case StreamEffectDecode:
		paintDecodeOverlay(p, rect, layout, runes, utf16Offs, opts)
	case StreamEffectPixelTrail:
		paintPixelTrailOverlay(p, rect, pixState, layout, runes, utf16Offs, opts.RuneOffset, opts.Font, opts.Color, opts.Buffer)
	}
}

func buildUTF16Offsets(runes []rune) []int {
	offs := make([]int, len(runes)+1)
	cur := 0
	for i, r := range runes {
		offs[i] = cur
		cur += utf16.RuneLen(r)
	}
	offs[len(runes)] = cur
	return offs
}

func runeBoxAndBaseline(layout *ui.TextLayout, lines []ui.TextLine, uStart, uEnd int) (ui.Rect, float32, bool) {
	rects := layout.SelectionRects(ui.TextInputRange{Start: uStart, End: uEnd})
	if len(rects) == 0 || rects[0].W <= 0 {
		return ui.Rect{}, 0, false
	}
	box := rects[0]
	for _, ln := range lines {
		if uStart >= ln.Start && uStart < ln.End {
			return box, ln.Baseline, true
		}
	}
	if len(lines) > 0 {
		return box, lines[len(lines)-1].Baseline, true
	}
	return box, box.Y + box.H*0.8, true
}

func paintDecodeOverlay(
	p *ui.Painter,
	rect ui.Rect,
	layout *ui.TextLayout,
	runes []rune,
	utf16Offs []int,
	opts StreamTextOptions,
) {
	front := opts.Buffer.Front()
	tick := uint64(max(0, p.Now().UnixMilli()/StreamDecodeFlickerMs))
	lines := layout.Lines()

	for i, r := range runes {
		if r <= ' ' {
			continue
		}
		globalIdx := opts.RuneOffset + i
		dist := front - float64(globalIdx)
		if dist < 0 || dist >= StreamDecodeTailLetters {
			continue
		}
		box, baseline, ok := runeBoxAndBaseline(layout, lines, utf16Offs[i], utf16Offs[i+1])
		if !ok {
			continue
		}
		standIn := pickDecodeStandIn(r, uint64(globalIdx), tick)
		gs := ui.Shape(string(standIn), opts.Font)
		if len(gs) == 0 {
			continue
		}
		var adv float32
		for _, g := range gs {
			adv = max(adv, g.X+g.Advance)
		}
		cx := rect.X + box.X + (box.W-adv)*0.5

		t := max(0.0, min(1.0, dist/StreamDecodeTailLetters))
		h := float32(300.0 + 120.0*(0.5-t))
		alpha := float32(StreamDecodeStrength * (0.55 + 0.45*t))
		col := streamAccentOklch(h, opts.Dark).Alpha(alpha)
		p.Glyphs(gs, cx, rect.Y+baseline, col)
	}
}

func pickDecodeStandIn(r rune, pos, tick uint64) rune {
	h := streamPosHash(pos, tick)
	if isCJKChar(r) {
		return decodeCJKRunes[int(h%uint64(len(decodeCJKRunes)))]
	}
	if strings.ContainsRune(decodeNarrowChars, r) {
		return decodeNarrowRunes[int(h%uint64(len(decodeNarrowRunes)))]
	}
	return decodeWideRunes[int(h%uint64(len(decodeWideRunes)))]
}
