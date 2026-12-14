package design

import (
	"image"
	"math"
	"sync"

	"github.com/egoist/mygo/ui"
)

type pixelBlock struct {
	x, y int
}

type pixelGlyphKey struct {
	r         rune
	family    string
	sizeQ     int // font size quantized to 0.5 DIP
	weight    int
	italic    bool
	cellDevPx int
	scaleQ    int // scale quantized to 0.25
}

type pixelGlyphMask struct {
	cols        int
	rows        int
	ascentUnits float32
	blocks      []pixelBlock
}

const maxPixelGlyphCache = 512

var (
	pixelCacheMu sync.Mutex
	pixelCache   = make(map[pixelGlyphKey]pixelGlyphMask)
	pixelOrder   []pixelGlyphKey
)

// pixelGlyphBlocks rasterizes r at 1/P resolution using ui.Render and cuts its
// alpha channel to solid (> 105 of 255). Results are cached per glyph/cell size.
func pixelGlyphBlocks(r rune, font ui.Font, cellDevPx int, scale float32) pixelGlyphMask {
	if r <= ' ' || cellDevPx < 2 || scale <= 0 {
		return pixelGlyphMask{}
	}
	key := pixelGlyphKey{
		r:         r,
		family:    font.Family,
		sizeQ:     int(math.Round(float64(font.Size * 2))),
		weight:    font.Weight,
		italic:    font.Italic,
		cellDevPx: cellDevPx,
		scaleQ:    int(math.Round(float64(scale * 4))),
	}

	pixelCacheMu.Lock()
	if m, ok := pixelCache[key]; ok {
		pixelCacheMu.Unlock()
		return m
	}
	pixelCacheMu.Unlock()

	mask := rasterizePixelGlyph(r, font, cellDevPx, scale)

	pixelCacheMu.Lock()
	if len(pixelCache) >= maxPixelGlyphCache && len(pixelOrder) > 0 {
		evict := pixelOrder[0]
		pixelOrder = pixelOrder[1:]
		delete(pixelCache, evict)
	}
	if _, exists := pixelCache[key]; !exists {
		pixelOrder = append(pixelOrder, key)
	}
	pixelCache[key] = mask
	pixelCacheMu.Unlock()
	return mask
}

func rasterizePixelGlyph(r rune, font ui.Font, cellDevPx int, scale float32) pixelGlyphMask {
	s := string(r)
	gs := ui.Shape(s, font)
	var adv float32
	for _, g := range gs {
		adv = max(adv, g.X+g.Advance)
	}
	if adv <= 0 {
		adv = font.Size * 0.6
	}
	metrics := font.Metrics()
	totalH := max(font.Size, metrics.Ascent+metrics.Descent)

	cols := max(1, int(math.Ceil(float64(adv*scale)/float64(cellDevPx))))
	rows := max(1, int(math.Ceil(float64(totalH*scale)/float64(cellDevPx))))
	if cols > 48 {
		cols = 48
	}
	if rows > 48 {
		rows = 48
	}

	// Render black glyph on opaque white background at 1/P size so ink coverage
	// equals 255 - R (ui.Render fills an opaque window background, so img.A is 255).
	invP := scale / float32(cellDevPx)
	smallFont := font
	smallFont.Size = max(1, font.Size*invP)
	smallMetrics := smallFont.Metrics()
	smallGlyphs := ui.Shape(s, smallFont)
	baseline := smallMetrics.Ascent

	img := ui.Render(func(c *ui.Context) {
		ui.Box(c).Size(float32(cols), float32(rows)).Background(ui.RGB(255, 255, 255)).Draw(func(p *ui.Painter, rect ui.Rect) {
			p.Glyphs(smallGlyphs, rect.X, rect.Y+baseline, ui.RGB(0, 0, 0))
		})
	}, cols, rows, 1)

	blocks := extractSolidBlocks(img, cols, rows, StreamPixelTrailAlphaCut)
	if len(blocks) == 0 && cols > 0 && rows > 0 {
		// Fallback for hairline glyphs at extreme downscale: preserve a minimal solid core.
		midX := cols / 2
		midY := max(0, min(rows-1, int(math.Round(float64(baseline*0.6)))))
		blocks = []pixelBlock{{x: midX, y: midY}}
	}
	return pixelGlyphMask{cols: cols, rows: rows, ascentUnits: baseline, blocks: blocks}
}

func extractSolidBlocks(img *image.RGBA, cols, rows int, threshold uint8) []pixelBlock {
	if img == nil {
		return nil
	}
	b := img.Bounds()
	w := min(cols, b.Dx())
	h := min(rows, b.Dy())
	var blocks []pixelBlock
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			px := img.RGBAAt(b.Min.X+x, b.Min.Y+y)
			lum := (int(px.R)*299 + int(px.G)*587 + int(px.B)*114) / 1000
			if ink := uint8(255 - lum); ink > threshold {
				blocks = append(blocks, pixelBlock{x: x, y: y})
			}
		}
	}
	return blocks
}

type pixelLayerState struct {
	canvas *ui.Canvas
	w, h   int
}

// paintPixelTrailOverlay draws coarse (newest 8 letters) and fine (next 4 letters)
// hard-edged glyph blocks plus 2 shed particles per letter onto a single offscreen
// canvas in solid ink, then composites the whole layer at 45% opacity with
// pixelated filtering aligned to whole device pixels.
func paintPixelTrailOverlay(
	p *ui.Painter,
	rect ui.Rect,
	state *pixelLayerState,
	layout *ui.TextLayout,
	runes []rune,
	utf16Offs []int,
	runeOffset int,
	font ui.Font,
	ink ui.Color,
	buf *StreamBuffer,
) {
	if layout == nil || len(runes) == 0 || rect.W <= 0 || rect.H <= 0 {
		return
	}
	scale := p.Scale()
	if scale <= 0 {
		scale = 1
	}

	coarsePx := max(2, int(math.Round(float64(StreamPixelTrailPixelEm*font.Size*scale))))
	finePx := max(2, int(math.Round(float64(StreamPixelTrailPixelEm*0.5*font.Size*scale))))
	front := buf.Front()
	now := p.Now()
	lines := layout.Lines()
	totalTrail := StreamPixelTrailCoarseLetters + StreamPixelTrailFineLetters

	type drawBlock struct {
		x, y, w, h float32 // device pixels relative to rect top-left
	}
	var ops []drawBlock

	for i, r := range runes {
		if r <= ' ' {
			continue
		}
		globalIdx := runeOffset + i
		dist := front - float64(globalIdx)
		if dist < -0.5 {
			continue
		}
		inGlyphZone := dist < totalTrail

		birth, hasBirth := buf.UnitBirth(globalIdx)
		ageMs := StreamPixelTrailParticleMs + 1
		if hasBirth {
			ageMs = now.Sub(birth).Seconds() * 1000
		}
		hasParticles := hasBirth && ageMs >= 0 && ageMs < StreamPixelTrailParticleMs
		if !inGlyphZone && !hasParticles {
			continue
		}

		box, baseline, ok := runeBoxAndBaseline(layout, lines, utf16Offs[i], utf16Offs[i+1])
		if !ok {
			continue
		}
		originX := float32(math.Round(float64(box.X * scale)))
		cellRight := originX + float32(math.Ceil(float64(box.W*scale)))

		if inGlyphZone {
			cellPx := coarsePx
			if dist >= StreamPixelTrailCoarseLetters {
				cellPx = finePx
			}
			mask := pixelGlyphBlocks(r, font, cellPx, scale)
			originY := float32(math.Round(float64(baseline*scale - mask.ascentUnits*float32(cellPx))))
			step := float32(cellPx)
			for _, blk := range mask.blocks {
				bx := originX + float32(blk.x)*step
				bw := step
				if bx >= cellRight {
					continue
				}
				if bx+bw > cellRight {
					bw = cellRight - bx
				}
				if bw >= 1 {
					ops = append(ops, drawBlock{x: bx, y: originY + float32(blk.y)*step, w: bw, h: step})
				}
			}
		}

		if hasParticles {
			// Always sample shed blocks from the coarse mask so particles never jump at dist == 8.
			coarseMask := pixelGlyphBlocks(r, font, coarsePx, scale)
			if len(coarseMask.blocks) > 0 {
				particleCell := float32(coarsePx)
				coarseOriginY := float32(math.Round(float64(baseline*scale - coarseMask.ascentUnits*particleCell)))
				t := max(0.0, min(1.0, ageMs/StreamPixelTrailParticleMs))
				eased := float32(StreamEaseOut(t))
				pSize := particleCell
				if t >= 0.55 {
					pSize = max(1, float32(math.Round(float64(particleCell*0.5))))
				}
				halfShift := (particleCell - pSize) * 0.5
				count := min(StreamPixelTrailParticles, len(coarseMask.blocks))
				for k := 0; k < count; k++ {
					h := streamPosHash(uint64(globalIdx), uint64(k+1))
					blk := coarseMask.blocks[int(h%uint64(len(coarseMask.blocks)))]
					driftX := float32(2+(h>>8)%4) * particleCell * eased
					driftY := float32(1+(h>>16)%3) * particleCell * eased
					px := float32(math.Round(float64(originX + float32(blk.x)*particleCell - driftX + halfShift)))
					py := float32(math.Round(float64(coarseOriginY + float32(blk.y)*particleCell - driftY + halfShift)))
					ops = append(ops, drawBlock{x: px, y: py, w: pSize, h: pSize})
				}
			}
		}
	}

	if len(ops) == 0 {
		return
	}

	// Size the offscreen canvas tightly around only the active trail + particles
	// (bucketed in 64px steps) so arbitrarily long logs never hit 4096px limits.
	minX, minY := ops[0].x, ops[0].y
	maxX, maxY := ops[0].x+ops[0].w, ops[0].y+ops[0].h
	for _, op := range ops[1:] {
		minX = min(minX, op.x)
		minY = min(minY, op.y)
		maxX = max(maxX, op.x+op.w)
		maxY = max(maxY, op.y+op.h)
	}
	bx0 := float32(math.Floor(float64(minX)))
	by0 := float32(math.Floor(float64(minY)))
	usedW := max(1, int(math.Ceil(float64(maxX-bx0))))
	usedH := max(1, int(math.Ceil(float64(maxY-by0))))
	if usedW > 4096 || usedH > 4096 {
		return
	}
	bucket := func(n int) int { return min(4096, ((n+63)/64)*64) }
	needW, needH := bucket(usedW), bucket(usedH)
	if state.canvas == nil || state.w < usedW || state.h < usedH || state.w-usedW > 128 || state.h-usedH > 128 {
		state.canvas = ui.NewCanvas(needW, needH)
		state.canvas.Bitmap().Pixelated()
		state.w, state.h = needW, needH
	}
	solidWhite := ui.RGB(255, 255, 255)
	state.canvas.Draw(p, func(cp *ui.Painter) {
		for _, op := range ops {
			cp.Fill(ui.Rect{X: op.x - bx0, Y: op.y - by0, W: op.w, H: op.h}, solidWhite, 0)
		}
	})
	p.ImageRegion(
		state.canvas.Bitmap(),
		ui.Rect{X: 0, Y: 0, W: float32(usedW), H: float32(usedH)},
		ui.Rect{
			X: rect.X + bx0/scale,
			Y: rect.Y + by0/scale,
			W: float32(usedW) / scale,
			H: float32(usedH) / scale,
		},
		ui.ImageOptions{Tint: ink.Alpha(StreamPixelTrailOpacity)},
	)
}

func streamPosHash(pos, salt uint64) uint64 {
	x := (pos+1)*0x9e3779b97f4a7c15 ^ (salt+0x517cc1b727220a95)*0xbf58476d1ce4e5b9
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	return x ^ (x >> 31)
}
