package design

import (
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	StreamFadeDurationMs      = 200.0
	StreamReducedMotionFadeMs = 150.0
	StreamWaitSkipMs          = 300.0
	StreamWaitFadeInMs        = 280.0
	StreamWaitFadeOutMs       = 200.0
	StreamWaitShimmerSec      = 1.6
	StreamWaitRoseSpeedRad    = 2.0
	StreamWaitRoseTrailRad    = 1.6
)

func StreamEaseOut(t float64) float64 {
	t = max(0, min(1, t))
	u := 1 - t
	return 1 - u*u*u
}

type streamChunk struct {
	startRune int
	birth     time.Time
}

type StreamBuffer struct {
	Key                             string
	raw                             string
	rawRunes                        int
	chunks                          []streamChunk
	streaming, waitFadeInit         bool
	settled, announced              bool
	startedAt, firstChunkAt, latest time.Time
	waitFadeBase                    float32
}

func NewStreamBuffer(key, raw string, streaming bool, now time.Time) *StreamBuffer {
	runes := utf8.RuneCountInString(raw)
	b := &StreamBuffer{Key: key, raw: raw, rawRunes: runes, streaming: streaming, startedAt: now}
	if !streaming {
		b.settled, b.announced = true, true
	} else if runes > 0 {
		b.firstChunkAt = now
		b.stampChunk(0, now)
	}
	return b
}

func (b *StreamBuffer) Sync(raw string, streaming bool, now time.Time) {
	if b.settled && !streaming && raw == b.raw {
		return
	}
	prevRaw, wasStreaming := b.raw, b.streaming
	b.streaming = streaming
	if raw != prevRaw {
		prevRunes, nextRunes := b.rawRunes, utf8.RuneCountInString(raw)
		b.raw, b.rawRunes = raw, nextRunes
		if strings.HasPrefix(raw, prevRaw) {
			if nextRunes > prevRunes {
				b.stampChunk(prevRunes, now)
			}
		} else if dp, dn, ok := findRollingOverlap(prevRaw, raw); ok {
			shift := utf8.RuneCountInString(prevRaw[:dp]) - utf8.RuneCountInString(raw[:dn])
			out := b.chunks[:0]
			for _, ch := range b.chunks {
				if pos := max(0, ch.startRune-shift); pos < nextRunes {
					if len(out) > 0 && out[len(out)-1].startRune == pos {
						out[len(out)-1].birth = ch.birth
					} else {
						out = append(out, streamChunk{pos, ch.birth})
					}
				}
			}
			b.chunks = out
			if preserved := max(0, min(nextRunes, prevRunes-shift)); nextRunes > preserved {
				b.stampChunk(preserved, now)
			}
		} else {
			for len(b.chunks) > 0 && b.chunks[len(b.chunks)-1].startRune >= nextRunes {
				b.chunks = b.chunks[:len(b.chunks)-1]
			}
			if nextRunes > prevRunes {
				b.stampChunk(prevRunes, now)
			}
		}
		if b.firstChunkAt.IsZero() && b.rawRunes > 0 {
			b.firstChunkAt = now
		}
		b.settled = false
	}
	if wasStreaming && !streaming && b.rawRunes == 0 {
		b.settled = true
	}
	if !wasStreaming && streaming {
		b.settled, b.announced = false, false
		if b.rawRunes == 0 {
			b.startedAt, b.firstChunkAt, b.waitFadeInit, b.waitFadeBase = now, time.Time{}, false, 0
		} else if b.startedAt.IsZero() {
			b.startedAt = now
		}
	}
}

func (b *StreamBuffer) stampChunk(startRune int, now time.Time) {
	if n := len(b.chunks); n > 0 && (b.chunks[n-1].startRune >= startRune || b.chunks[n-1].birth.Equal(now)) {
		return
	}
	b.chunks = append(b.chunks, streamChunk{startRune, now})
	if now.After(b.latest) {
		b.latest = now
	}
}

func (b *StreamBuffer) Advance(now time.Time, reducedMotion bool) bool {
	if b.settled && !b.WaitActive(now) {
		return false
	}
	anim := !b.latest.IsZero() && now.Sub(b.latest).Seconds()*1000 < pick(reducedMotion, StreamReducedMotionFadeMs, StreamFadeDurationMs)
	if !b.streaming && !anim {
		b.settled, b.chunks = true, nil
	}
	if anim || b.startedAt.IsZero() {
		return anim
	}
	if !b.firstChunkAt.IsZero() {
		vis, _, _ := b.WaitState(now)
		return vis
	}
	return b.streaming && now.Sub(b.startedAt).Seconds()*1000 < StreamWaitSkipMs+StreamWaitFadeInMs+16
}

func (b *StreamBuffer) WaitState(now time.Time) (bool, float32, float32) {
	if b.startedAt.IsZero() {
		return false, 0, 1
	}
	if !b.firstChunkAt.IsZero() {
		durMs := b.firstChunkAt.Sub(b.startedAt).Seconds() * 1000
		if durMs < StreamWaitSkipMs {
			return false, 0, 1
		}
		if !b.waitFadeInit {
			b.waitFadeBase, b.waitFadeInit = float32(StreamEaseOut((durMs-StreamWaitSkipMs)/StreamWaitFadeInMs)), true
		}
		outMs := now.Sub(b.firstChunkAt).Seconds() * 1000
		if outMs >= StreamWaitFadeOutMs {
			return false, 0, 1
		}
		a := b.waitFadeBase * float32(1-StreamEaseOut(outMs/StreamWaitFadeOutMs))
		return a > 0.005, a, 1
	}
	if !b.streaming {
		return false, 0, 1
	}
	el := now.Sub(b.startedAt).Seconds() * 1000
	if el < StreamWaitSkipMs {
		return false, 0, 0.9
	}
	e := float32(StreamEaseOut((el - StreamWaitSkipMs) / StreamWaitFadeInMs))
	return true, e, 0.9 + 0.1*e
}

func (b *StreamBuffer) WaitActive(now time.Time) bool {
	if b.firstChunkAt.IsZero() {
		return b.streaming
	}
	vis, _, _ := b.WaitState(now)
	return vis
}

func (b *StreamBuffer) BirthForRune(globalRune int) (time.Time, bool) {
	idx := sort.Search(len(b.chunks), func(i int) bool { return b.chunks[i].startRune > globalRune }) - 1
	if idx < 0 {
		return time.Time{}, false
	}
	return b.chunks[idx].birth, true
}

func (b *StreamBuffer) VisibleText() string  { return b.raw }
func (b *StreamBuffer) Settled() bool        { return b.settled }
func (b *StreamBuffer) Streaming() bool      { return b.streaming }
func (b *StreamBuffer) StartedAt() time.Time { return b.startedAt }
func (b *StreamBuffer) ConsumeCompletionAnnouncement() bool {
	if !b.settled || b.announced || b.rawRunes == 0 {
		return false
	}
	b.announced = true
	return true
}

type StreamRegistry struct {
	buffers map[string]*StreamBuffer
	order   []string
	active  bool
	tick    *ui.Signal[uint64]
	cancel  func()
}

func (r *StreamRegistry) Tick() *ui.Signal[uint64] {
	if r.tick == nil {
		r.tick = ui.NewSignal(uint64(0))
	}
	return r.tick
}

func (r *StreamRegistry) Sync(key, raw string, streaming bool) *StreamBuffer {
	r.Tick().Get()
	now := ui.Current().Now()
	if r.buffers == nil {
		r.buffers = map[string]*StreamBuffer{}
	}
	buf, ok := r.buffers[key]
	if !ok {
		buf = NewStreamBuffer(key, raw, streaming, now)
		r.buffers[key], r.order = buf, append(r.order, key)
		for len(r.order) > 96 {
			i := 0
			for i < len(r.order) && r.buffers[r.order[i]] != nil && (!r.buffers[r.order[i]].settled || r.buffers[r.order[i]].streaming) {
				i++
			}
			if i >= len(r.order) {
				break
			}
			delete(r.buffers, r.order[i])
			r.order = append(r.order[:i], r.order[i+1:]...)
		}
	} else {
		buf.Sync(raw, streaming, now)
	}
	r.active = r.active || buf.Advance(now, !MotionAnimated())
	return buf
}

func (r *StreamRegistry) FinishIfExists(key string) *StreamBuffer {
	r.Tick().Get()
	buf := r.buffers[key]
	if buf == nil {
		return nil
	}
	now := ui.Current().Now()
	buf.Sync(buf.raw, false, now)
	r.active = r.active || buf.Advance(now, !MotionAnimated())
	return buf
}

func (r *StreamRegistry) FlushFrame() {
	c := safeCurrentContext()
	if !r.active {
		if r.cancel != nil {
			r.cancel()
			r.cancel = nil
		}
		return
	}
	r.active = false
	if c == nil || r.cancel != nil {
		return
	}
	tick := r.Tick()
	r.cancel = c.After(16*time.Millisecond, func() { r.cancel = nil; tick.Update(func(n uint64) uint64 { return n + 1 }) })
}

func (r *StreamRegistry) Has(key string) bool { _, ok := r.buffers[key]; return ok }
func (r *StreamRegistry) IsActive(key string) bool {
	b := r.buffers[key]
	return b != nil && !b.settled
}

func findRollingOverlap(prev, next string) (int, int, bool) {
	match := func(tail string) (int, bool) {
		for idx := 0; idx < len(prev); {
			nl := strings.IndexByte(prev[idx:], '\n')
			if nl < 0 || idx+nl+1 >= len(prev) {
				break
			}
			pos := idx + nl + 1
			if len(prev)-pos >= 8 && strings.HasPrefix(tail, prev[pos:]) {
				return pos, true
			}
			idx = pos
		}
		return 0, false
	}
	if prev == "" || next == "" {
		return 0, 0, false
	}
	if pos, ok := match(next); ok {
		return pos, 0, true
	}
	if nl := strings.IndexByte(next, '\n'); nl >= 0 && nl+1 < len(next) {
		if pos, ok := match(next[nl+1:]); ok {
			return pos, nl + 1, true
		}
	}
	return 0, 0, false
}

type StreamTextOptions struct {
	Key                string
	Spans              []ui.Span
	RuneOffset         int
	SpanRuneOffsets    []int
	Font               ui.Font
	LineHeight         float32
	Color              s.Color
	Dark, Reduced      bool
	NoWrap, Selectable bool
	Buffer             *StreamBuffer
}

func StreamText(text string, opts StreamTextOptions) ui.Element {
	opts.Spans = []ui.Span{{Text: text}}
	return StreamRichText(opts)
}

func StreamRichText(opts StreamTextOptions) ui.Element {
	build := func(spans []ui.Span, transparent bool) ui.Element {
		attrs := []s.Attr{pick(opts.NoWrap, s.NoWrap(true), s.MinWidth(0))}
		add := func(ok bool, a s.Attr) {
			if ok {
				attrs = append(attrs, a)
			}
		}
		add(opts.Font.Family != "", s.Font(opts.Font.Family))
		add(opts.Font.Size > 0, s.FontSize(opts.Font.Size))
		add(opts.Font.Weight > 0, s.FontWeight(s.Weight(opts.Font.Weight)))
		add(opts.Font.Italic, s.Italic(true))
		add(opts.Font.Features != "", s.FontFeatures(opts.Font.Features))
		add(opts.LineHeight > 0, s.LineHeight(opts.LineHeight))
		add(transparent, s.TextColor(s.Transparent))
		add(!transparent && opts.Color.IsSet() && opts.Color.A > 0, s.TextColor(opts.Color))
		el := ui.Spans(spans).Key("st-rt-" + opts.Key).Style(attrs...)
		if opts.Font.Lang != "" {
			el.Lang(opts.Font.Lang)
		}
		if opts.Selectable {
			el.Selectable()
		}
		return el
	}
	if opts.Buffer == nil || opts.Buffer.Settled() || len(opts.Spans) == 0 {
		return build(opts.Spans, false)
	}
	now, total := ui.Current().Now(), 0
	for _, sp := range opts.Spans {
		total += utf8.RuneCountInString(sp.Text)
	}
	endRune := opts.RuneOffset + total
	if len(opts.SpanRuneOffsets) == len(opts.Spans) {
		last := len(opts.Spans) - 1
		endRune = max(endRune, opts.SpanRuneOffsets[last]+utf8.RuneCountInString(opts.Spans[last].Text))
	}
	fadeMs, active := pick(opts.Reduced, StreamReducedMotionFadeMs, StreamFadeDurationMs), false
	if total > 0 && len(opts.Buffer.chunks) > 0 {
		idx := max(0, sort.Search(len(opts.Buffer.chunks), func(i int) bool { return opts.Buffer.chunks[i].startRune > opts.RuneOffset })-1)
		for i := idx; i < len(opts.Buffer.chunks) && opts.Buffer.chunks[i].startRune < endRune; i++ {
			if now.Sub(opts.Buffer.chunks[i].birth).Seconds()*1000 < fadeMs {
				active = true
				break
			}
		}
	}
	if !active {
		return build(opts.Spans, false)
	}
	out := make([]ui.Span, 0, len(opts.Spans)+4)
	pos, useExplicit := opts.RuneOffset, len(opts.SpanRuneOffsets) == len(opts.Spans)
	for si, sp := range opts.Spans {
		if useExplicit {
			pos = opts.SpanRuneOffsets[si]
		}
		if sp.Text == "" {
			continue
		}
		res := s.Resolve(sp.Style)
		baseCol, baseBg := pick(res.TextColor().IsSet() && res.TextColor().A > 0, res.TextColor(), opts.Color), res.Background()
		hasBg := baseBg.IsSet() && baseBg.A > 0
		type ovKey struct {
			c, bg s.Color
			hasBg bool
		}
		var run strings.Builder
		var cur ovKey
		hasCur := false
		flush := func() {
			if !hasCur || run.Len() == 0 {
				return
			}
			cp := sp
			cp.Text = run.String()
			cp.Style = pick(cur.hasBg, s.Of(sp.Style, s.TextColor(cur.c), s.Background(cur.bg)), s.Of(sp.Style, s.TextColor(cur.c)))
			out = append(out, cp)
			run.Reset()
		}
		for _, ch := range sp.Text {
			a := float32(1)
			if ts, ok := opts.Buffer.BirthForRune(pos); ok {
				if age := now.Sub(ts).Seconds() * 1000; age < fadeMs {
					a = float32(StreamEaseOut(age / fadeMs))
				}
			}
			ov := ovKey{c: baseCol.Alpha(a), bg: baseBg.Alpha(a), hasBg: hasBg && a < 1}
			if !hasCur || ov != cur {
				flush()
				cur, hasCur = ov, true
			}
			run.WriteRune(ch)
			pos++
		}
		flush()
	}
	return build(pick(len(out) > 0, out, opts.Spans), true)
}

type StreamWaitOptions struct {
	Key, Label               string
	Font                     ui.Font
	Ink                      s.Color
	Dark, Reduced, Overlayed bool
	Buffer                   *StreamBuffer
}

func StreamWaitIndicator(opts StreamWaitOptions) bool {
	c := ui.Current()
	if opts.Buffer == nil {
		return false
	}
	now := c.Now()
	vis, op, sc := opts.Buffer.WaitState(now)
	initialShown := vis && op > 0.005
	if !initialShown && !opts.Buffer.WaitActive(now) {
		return false
	}
	showSig, opSig, scSig := ui.NewSignal(initialShown), ui.NewSignal(op), ui.NewSignal(sc)
	var cancel func()
	disposed := false
	ui.OnCleanup(func() {
		disposed = true
		if cancel != nil {
			cancel()
		}
	})
	var schedule func(time.Time)
	schedule = func(at time.Time) {
		if disposed || !opts.Buffer.WaitActive(at) {
			return
		}
		v, o, _ := opts.Buffer.WaitState(at)
		var delay time.Duration
		if !v || o <= 0.005 {
			delay = max(16*time.Millisecond, time.Duration(StreamWaitSkipMs)*time.Millisecond-at.Sub(opts.Buffer.StartedAt())+2*time.Millisecond)
		} else if o < 0.995 || !opts.Buffer.firstChunkAt.IsZero() {
			delay = 16 * time.Millisecond
		} else {
			return
		}
		cancel = c.After(delay, func() {
			cancel = nil
			if disposed {
				return
			}
			cur := c.Now()
			cv, co, cs := opts.Buffer.WaitState(cur)
			opSig.Set(co)
			scSig.Set(cs)
			showSig.Set(cv && co > 0.005)
			schedule(cur)
		})
	}
	schedule(now)
	font := opts.Font
	font.Size, font.Weight = pick(font.Size > 0, font.Size, float32(13)), pick(font.Weight != 0, font.Weight, 500)
	square, ink, gap := float32(math.Round(float64(font.Size)*1.5)), pick(opts.Ink.A > 0, opts.Ink, s.RGB(0x14, 0x14, 0x14)), TokensOf().Space.Rel.Tight
	ui.Show(showSig, func() {
		attrs := []s.Attr{s.Align(s.Center), s.Gap(gap), s.Opacity(opSig)}
		if !opts.Reduced {
			attrs = append(attrs, s.Scale(scSig))
		}
		row := ui.Row().Key("stream-wait-" + opts.Key).Style(attrs...).Role(ui.RoleStatus).Label(opts.Label).Busy(opts.Buffer.Streaming())
		if opts.Overlayed {
			row.PassThrough(true)
		}
		row.Children(func() {
			ui.Box().Key("stream-wait-rose-"+opts.Key).Style(s.Width(square), s.Height(square), s.NoShrink(true)).AccessHidden(true).Draw(func(p *ui.Painter, r ui.Rect) {
				side := float64(min(r.W, r.H))
				if side <= 0 {
					return
				}
				u, cx, cy := side/64.0, float64(r.X)+float64(r.W)/2, float64(r.Y)+float64(r.H)/2
				pt := func(th float64) (float32, float32) {
					rad := 26.0 * math.Cos(3*th) * u
					return float32(cx + rad*math.Cos(th)), float32(cy + rad*math.Sin(th))
				}
				var guide ui.Path
				for i := 0; i <= 96; i++ {
					x, y := pt(math.Pi * float64(i) / 96)
					if i == 0 {
						guide.MoveTo(x, y)
					} else {
						guide.LineTo(x, y)
					}
				}
				guide.Close()
				p.StrokePath(&guide, float32(2.4*u), ink.Alpha(pick(opts.Reduced, float32(0.55), float32(0.18))))
				if !opts.Reduced {
					tail := p.Now().Sub(opts.Buffer.StartedAt()).Seconds()*StreamWaitRoseSpeedRad - StreamWaitRoseTrailRad
					for i := range 48 {
						s0, s1 := float64(i)/48, float64(i+1)/48
						sm := (s0 + s1) * 0.5
						x0, y0 := pt(tail + s0*StreamWaitRoseTrailRad)
						x1, y1 := pt(tail + s1*StreamWaitRoseTrailRad)
						var seg ui.Path
						seg.Cap(pick(i == 0 || i == 47, ui.RoundCap, ui.ButtCap)).MoveTo(x0, y0).LineTo(x1, y1)
						if a, w := float32(math.Pow(sm, 1.8)), float32((0.4+7.0*math.Pow(sm, 0.9))*u); a > 0.004 && w > 0.1 {
							p.StrokePath(&seg, w, ink.Alpha(a))
						}
					}
					if opts.Buffer.WaitActive(p.Now()) {
						p.AnimationFrame()
					}
				}
			})
			gs, m := ui.Shape(opts.Label, font), font.Metrics()
			var lw float32
			for _, g := range gs {
				lw = max(lw, g.X+g.Advance)
			}
			ui.Box().Key("stream-wait-lbl-"+opts.Key).Style(s.Width(float32(math.Ceil(float64(lw)))+2), s.Height(float32(math.Ceil(float64(max(font.Size*1.35, m.Ascent+m.Descent))))), s.NoShrink(true)).AccessHidden(true).Draw(func(p *ui.Painter, r ui.Rect) {
				if len(gs) == 0 {
					return
				}
				base := r.Y + (r.H-(m.Ascent+m.Descent))/2 + m.Ascent
				if opts.Reduced {
					p.Glyphs(gs, r.X, base, ink.Alpha(0.72))
					return
				}
				tot := pick(lw > 0, lw, r.W)
				band := max(float32(18), tot*0.32)
				cx := -band + float32(math.Mod(max(0, p.Now().Sub(opts.Buffer.StartedAt()).Seconds()), StreamWaitShimmerSec)/StreamWaitShimmerSec)*(tot+band*2)
				bright := pick(opts.Dark, ink.MixOklab(s.RGB(255, 255, 255), 0.25), ink)
				for i, g := range gs {
					boost := float32(0)
					if d := absDiff(g.X+g.Advance*0.5, cx); d < band {
						boost = 0.5 * (1 + float32(math.Cos(math.Pi*float64(d/band))))
					}
					col := ink.Alpha(0.55 + 0.45*boost)
					if boost > 0.05 && opts.Dark {
						col = col.MixOklab(bright, boost*0.5)
					}
					p.Glyphs(gs[i:i+1], r.X, base, col)
				}
				if opts.Buffer.WaitActive(p.Now()) {
					p.AnimationFrame()
				}
			})
		})
	})
	return initialShown
}
