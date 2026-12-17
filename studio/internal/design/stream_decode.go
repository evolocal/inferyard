package design

import (
	"strings"

	s "github.com/egoist/mygo/style"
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

type pixelLayerStateKey string

// renderOverlayStreamText renders base text with the active trailing letters
// kept in place (transparent) while painting Decode stand-ins or Pixel trail
// blocks in an accessibility-hidden overlay canvas.
func renderOverlayStreamText(opts StreamTextOptions, eff StreamEffect) ui.Element {
	front := opts.Buffer.Front()
	hideDist := StreamDecodeTailLetters
	if eff == StreamEffectPixelTrail {
		hideDist = StreamPixelTrailCoarseLetters + StreamPixelTrailFineLetters
	}
	masked := splitStyledSpans(opts.Spans, opts.RuneOffset, opts.SpanRuneOffsets, opts.Color, func(pos int, base streamBaseSpan) streamSpanOverlay {
		dist := front - float64(pos)
		if dist < hideDist {
			ov := streamSpanOverlay{color: s.Transparent, hasColor: true}
			if base.bg.IsSet() && base.bg.A > 0 {
				ov.bg = s.Transparent
				ov.hasBg = true
			}
			return ov
		}
		return explicitColorOverlay(base)
	})

	box := ui.Box().Key("st-ov-wrap-" + opts.Key)
	if !opts.NoWrap {
		box.Style(s.Width(s.Fill), s.MinWidth(0))
	}
	var pixState *pixelLayerState
	if opts.Key != "" {
		pixState = windowState(pixelLayerStateKey(opts.Key), func() pixelLayerState { return pixelLayerState{} })
	}
	if pixState == nil {
		pixState = &pixelLayerState{}
	}

	box.Children(func() {
		buildBaseRichText(opts.Key, masked, opts, true)

		ui.Box().Key("st-ov-canvas-"+opts.Key).
			Style(s.Position(s.Absolute), s.Width(s.Fill), s.Height(s.Fill)).PassThrough(true).AccessHidden(true).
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
	layout := ui.ShapeRichText(opts.Spans, streamFontStyle(opts.Font, opts.LineHeight), wrapW)
	if layout == nil {
		return
	}
	var allText strings.Builder
	for _, sp := range opts.Spans {
		allText.WriteString(sp.Text)
	}
	runes := []rune(allText.String())

	switch eff {
	case StreamEffectDecode:
		paintDecodeOverlay(p, rect, layout, runes, opts)
	case StreamEffectPixelTrail:
		paintPixelTrailOverlay(p, rect, pixState, layout, runes, opts.RuneOffset, opts.Font, opts.Color, opts.Buffer)
	}
}

func runeBoxAndBaseline(layout *ui.TextLayout, start, end int) (ui.Rect, float32, bool) {
	rects := layout.Selection(start, end)
	if len(rects) == 0 || rects[0].W <= 0 {
		return ui.Rect{}, 0, false
	}
	box := ui.Rect(rects[0])
	lines := layout.Lines
	for i := range lines {
		ln := &lines[i]
		if start >= ln.Start && start < ln.End {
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
	opts StreamTextOptions,
) {
	front := opts.Buffer.Front()
	tick := uint64(max(0, p.Now().UnixMilli()/StreamDecodeFlickerMs))

	for i, r := range runes {
		if r <= ' ' {
			continue
		}
		globalIdx := opts.RuneOffset + i
		dist := front - float64(globalIdx)
		if dist < 0 || dist >= StreamDecodeTailLetters {
			continue
		}
		box, baseline, ok := runeBoxAndBaseline(layout, i, i+1)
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
