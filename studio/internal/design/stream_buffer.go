package design

import (
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

// Named streaming reveal and wait-indicator timing defaults.
const (
	StreamFadeDurationMs      = 200.0
	StreamReducedMotionFadeMs = 150.0

	StreamWaitSkipMs       = 300.0
	StreamWaitFadeInMs     = 280.0
	StreamWaitFadeOutMs    = 200.0
	StreamWaitShimmerSec   = 1.6
	StreamWaitRoseSpeedRad = 2.0
	StreamWaitRoseTrailRad = 1.6

	streamMaxRegistryEntries = 96
)

// StreamEaseOut evaluates a smooth cubic ease-out curve on [0, 1].
func StreamEaseOut(t float64) float64 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	u := 1 - t
	return 1 - u*u*u
}

func streamFadeDurationMs(reducedMotion bool) float64 {
	if reducedMotion {
		return StreamReducedMotionFadeMs
	}
	return StreamFadeDurationMs
}

type streamChunk struct {
	startRune int
	birth     time.Time
}

// StreamBuffer tracks arrived streamed text and per-chunk birth timestamps so
// newly appended chunks fade in smoothly while settled prefixes remain static.
type StreamBuffer struct {
	Key string

	raw      string
	rawRunes int
	chunks   []streamChunk

	streaming    bool
	startedAt    time.Time
	firstChunkAt time.Time
	waitFadeBase float32
	waitFadeInit bool

	latestBirth time.Time
	settled     bool
	announced   bool
}

// NewStreamBuffer creates a buffer. Completed content (!streaming) initializes
// directly in the settled state so historical text never animates.
func NewStreamBuffer(key, raw string, streaming bool, now time.Time) *StreamBuffer {
	runes := utf8.RuneCountInString(raw)
	b := &StreamBuffer{
		Key:       key,
		raw:       raw,
		rawRunes:  runes,
		streaming: streaming,
		startedAt: now,
	}
	if !streaming {
		b.settled = true
		b.announced = true
		return b
	}
	if runes > 0 {
		b.firstChunkAt = now
		b.stampChunk(0, now)
	}
	return b
}

// Sync updates arrived text and stream lifecycle without restarting animations
// for previously received text.
func (b *StreamBuffer) Sync(raw string, streaming bool, now time.Time) {
	if b.settled && !streaming && raw == b.raw {
		return
	}
	prevRaw := b.raw
	wasStreaming := b.streaming
	b.streaming = streaming

	if raw != prevRaw {
		b.reconcileRaw(prevRaw, raw, now)
		if b.firstChunkAt.IsZero() && b.rawRunes > 0 {
			b.firstChunkAt = now
		}
		b.settled = false
	}

	if wasStreaming && !streaming && b.rawRunes == 0 {
		b.settled = true
	}
	if !wasStreaming && streaming {
		b.settled = false
		b.announced = false
		if b.rawRunes == 0 {
			b.startedAt = now
			b.firstChunkAt = time.Time{}
			b.waitFadeInit = false
			b.waitFadeBase = 0
		} else if b.startedAt.IsZero() {
			b.startedAt = now
		}
	}
}

func (b *StreamBuffer) reconcileRaw(prevRaw, nextRaw string, now time.Time) {
	prevRunes := b.rawRunes
	nextRunes := utf8.RuneCountInString(nextRaw)
	b.raw = nextRaw
	b.rawRunes = nextRunes

	if strings.HasPrefix(nextRaw, prevRaw) {
		if nextRunes > prevRunes {
			b.stampChunk(prevRunes, now)
		}
		return
	}
	if dropPrevBytes, dropNextBytes, ok := findRollingOverlap(prevRaw, nextRaw); ok {
		dropPrevRunes := utf8.RuneCountInString(prevRaw[:dropPrevBytes])
		addNextRunes := utf8.RuneCountInString(nextRaw[:dropNextBytes])
		shift := dropPrevRunes - addNextRunes
		b.shiftChunks(shift, nextRunes)
		preserved := max(0, min(nextRunes, prevRunes-shift))
		if nextRunes > preserved {
			b.stampChunk(preserved, now)
		}
		return
	}
	b.truncateChunks(nextRunes)
	if nextRunes > prevRunes {
		b.stampChunk(prevRunes, now)
	}
}

func (b *StreamBuffer) stampChunk(startRune int, now time.Time) {
	if n := len(b.chunks); n > 0 {
		last := &b.chunks[n-1]
		if last.startRune >= startRune {
			return
		}
		if last.birth.Equal(now) {
			return
		}
	}
	b.chunks = append(b.chunks, streamChunk{startRune: startRune, birth: now})
	if now.After(b.latestBirth) {
		b.latestBirth = now
	}
}

func (b *StreamBuffer) shiftChunks(shift, maxRunes int) {
	if len(b.chunks) == 0 {
		return
	}
	out := b.chunks[:0]
	for _, ch := range b.chunks {
		pos := ch.startRune - shift
		if pos < 0 {
			pos = 0
		}
		if pos >= maxRunes {
			continue
		}
		if len(out) > 0 && out[len(out)-1].startRune == pos {
			out[len(out)-1] = streamChunk{startRune: pos, birth: ch.birth}
		} else {
			out = append(out, streamChunk{startRune: pos, birth: ch.birth})
		}
	}
	b.chunks = out
}

func (b *StreamBuffer) truncateChunks(maxRunes int) {
	n := len(b.chunks)
	for n > 0 && b.chunks[n-1].startRune >= maxRunes {
		n--
	}
	b.chunks = b.chunks[:n]
}

// Advance updates settled state for frame timestamp now and reports whether
// another animation frame is needed.
func (b *StreamBuffer) Advance(now time.Time, reducedMotion bool) bool {
	if b.settled && !b.WaitActive(now) {
		return false
	}
	fadeMs := streamFadeDurationMs(reducedMotion)
	animating := !b.latestBirth.IsZero() && now.Sub(b.latestBirth).Seconds()*1000 < fadeMs
	if !b.streaming && !animating {
		b.settled = true
		b.chunks = nil
	}
	return animating || b.waitNeedsTreeFrame(now)
}

func (b *StreamBuffer) waitNeedsTreeFrame(now time.Time) bool {
	if b.startedAt.IsZero() {
		return false
	}
	if !b.firstChunkAt.IsZero() {
		vis, _, _ := b.WaitState(now)
		return vis
	}
	if !b.streaming {
		return false
	}
	elapsedMs := now.Sub(b.startedAt).Seconds() * 1000
	return elapsedMs < StreamWaitSkipMs+StreamWaitFadeInMs+16
}

// WaitState reports whether the wait indicator should draw, along with its opacity and scale.
func (b *StreamBuffer) WaitState(now time.Time) (visible bool, opacity float32, scale float32) {
	if b.startedAt.IsZero() {
		return false, 0, 1
	}
	if !b.firstChunkAt.IsZero() {
		waitShownDurMs := b.firstChunkAt.Sub(b.startedAt).Seconds() * 1000
		if waitShownDurMs < StreamWaitSkipMs {
			return false, 0, 1
		}
		if !b.waitFadeInit {
			inFrac := min(1.0, max(0.0, (waitShownDurMs-StreamWaitSkipMs)/StreamWaitFadeInMs))
			b.waitFadeBase = float32(StreamEaseOut(inFrac))
			b.waitFadeInit = true
		}
		outElapsedMs := now.Sub(b.firstChunkAt).Seconds() * 1000
		if outElapsedMs >= StreamWaitFadeOutMs {
			return false, 0, 1
		}
		outFrac := max(0.0, outElapsedMs/StreamWaitFadeOutMs)
		alpha := b.waitFadeBase * float32(1.0-StreamEaseOut(outFrac))
		return alpha > 0.005, alpha, 1
	}
	if !b.streaming {
		return false, 0, 1
	}
	elapsedMs := now.Sub(b.startedAt).Seconds() * 1000
	if elapsedMs < StreamWaitSkipMs {
		return false, 0, 0.9
	}
	inFrac := min(1.0, (elapsedMs-StreamWaitSkipMs)/StreamWaitFadeInMs)
	e := float32(StreamEaseOut(inFrac))
	return true, e, 0.9 + 0.1*e
}

// WaitActive reports whether the wait indicator is still pending or fading out.
func (b *StreamBuffer) WaitActive(now time.Time) bool {
	if b.firstChunkAt.IsZero() {
		return b.streaming
	}
	vis, _, _ := b.WaitState(now)
	return vis
}

// BirthForRune returns the birth timestamp of the chunk containing globalRune.
func (b *StreamBuffer) BirthForRune(globalRune int) (time.Time, bool) {
	if len(b.chunks) == 0 {
		return time.Time{}, false
	}
	idx := sort.Search(len(b.chunks), func(i int) bool {
		return b.chunks[i].startRune > globalRune
	}) - 1
	if idx < 0 {
		return time.Time{}, false
	}
	return b.chunks[idx].birth, true
}

func (b *StreamBuffer) blockFadeActive(startRune, endRune int, now time.Time, fadeMs float64) bool {
	if len(b.chunks) == 0 || endRune <= startRune {
		return false
	}
	idx := sort.Search(len(b.chunks), func(i int) bool {
		return b.chunks[i].startRune > startRune
	}) - 1
	if idx < 0 {
		idx = 0
	}
	for i := idx; i < len(b.chunks) && b.chunks[i].startRune < endRune; i++ {
		if now.Sub(b.chunks[i].birth).Seconds()*1000 < fadeMs {
			return true
		}
	}
	return false
}

// VisibleText returns the arrived text currently shown on screen.
func (b *StreamBuffer) VisibleText() string { return b.raw }

// Settled reports whether all text has arrived and finished fading in.
func (b *StreamBuffer) Settled() bool { return b.settled }

// Streaming reports whether the upstream transport is still producing chunks.
func (b *StreamBuffer) Streaming() bool { return b.streaming }

// StartedAt returns when the stream began waiting.
func (b *StreamBuffer) StartedAt() time.Time { return b.startedAt }

// ConsumeCompletionAnnouncement returns true once after the stream has settled.
func (b *StreamBuffer) ConsumeCompletionAnnouncement() bool {
	if !b.settled || b.announced || b.rawRunes == 0 {
		return false
	}
	b.announced = true
	return true
}

// StreamRegistry coordinates all StreamBuffers for a view under one frame loop.
type StreamRegistry struct {
	buffers map[string]*StreamBuffer
	order   []string
	active  bool
	tick    *ui.Signal[uint64]
	cancel  func()
}

// Tick returns the reactive tick signal incremented when active streams advance.
func (r *StreamRegistry) Tick() *ui.Signal[uint64] {
	if r.tick == nil {
		r.tick = ui.NewSignal(uint64(0))
	}
	return r.tick
}

// Sync looks up or creates the StreamBuffer for key and advances it once for c.Now().
func (r *StreamRegistry) Sync(key, raw string, streaming bool) *StreamBuffer {
	r.Tick().Get()
	c := ui.Current()
	if r.buffers == nil {
		r.buffers = make(map[string]*StreamBuffer)
	}
	now := c.Now()
	buf, ok := r.buffers[key]
	if !ok {
		buf = NewStreamBuffer(key, raw, streaming, now)
		r.buffers[key] = buf
		r.order = append(r.order, key)
		r.evictOldest()
	} else {
		buf.Sync(raw, streaming, now)
	}
	if buf.Advance(now, !MotionAnimated()) {
		r.active = true
	}
	return buf
}

// FinishIfExists transitions an existing buffer to streaming=false and advances
// it once so abandoned streams settle and release auto-follow/wait indicators.
func (r *StreamRegistry) FinishIfExists(key string) *StreamBuffer {
	r.Tick().Get()
	c := ui.Current()
	if r.buffers == nil {
		return nil
	}
	buf, ok := r.buffers[key]
	if !ok {
		return nil
	}
	now := c.Now()
	buf.Sync(buf.raw, false, now)
	if buf.Advance(now, !MotionAnimated()) {
		r.active = true
	}
	return buf
}

// FlushFrame schedules at most one animation frame for the page if any stream
// is still animating, and stops once everything has settled.
func (r *StreamRegistry) FlushFrame() {
	c := ui.Current()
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
	r.cancel = c.After(16*time.Millisecond, func() {
		r.cancel = nil
		tick.Update(func(n uint64) uint64 { return n + 1 })
	})
}

// Has reports whether a StreamBuffer is currently registered for key.
func (r *StreamRegistry) Has(key string) bool {
	if r.buffers == nil {
		return false
	}
	_, ok := r.buffers[key]
	return ok
}

// IsActive reports whether the buffer for key exists and has not yet settled.
func (r *StreamRegistry) IsActive(key string) bool {
	if r.buffers == nil {
		return false
	}
	b, ok := r.buffers[key]
	return ok && !b.settled
}

func (r *StreamRegistry) evictOldest() {
	for len(r.order) > streamMaxRegistryEntries {
		evicted := false
		for i, k := range r.order {
			if b, ok := r.buffers[k]; !ok || (b.settled && !b.streaming) {
				delete(r.buffers, k)
				r.order = append(r.order[:i], r.order[i+1:]...)
				evicted = true
				break
			}
		}
		if !evicted {
			return
		}
	}
}

func findRollingOverlap(prev, next string) (dropPrevBytes, dropNextBytes int, ok bool) {
	if prev == "" || next == "" {
		return 0, 0, false
	}
	if pos, matched := findLineSuffixMatch(prev, next); matched {
		return pos, 0, true
	}
	if nl := strings.IndexByte(next, '\n'); nl >= 0 && nl+1 < len(next) {
		if pos, matched := findLineSuffixMatch(prev, next[nl+1:]); matched {
			return pos, nl + 1, true
		}
	}
	return 0, 0, false
}

func findLineSuffixMatch(prev, nextTail string) (int, bool) {
	for idx := 0; idx < len(prev); {
		nl := strings.IndexByte(prev[idx:], '\n')
		if nl < 0 {
			break
		}
		pos := idx + nl + 1
		if pos >= len(prev) {
			break
		}
		suffix := prev[pos:]
		if len(suffix) >= 8 && strings.HasPrefix(nextTail, suffix) {
			return pos, true
		}
		idx = pos
	}
	return 0, false
}
