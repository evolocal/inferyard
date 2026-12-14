package design

import (
	"strings"
	"time"
	"unicode/utf8"
)

// StreamBuffer holds arrived text and reveals whole units at a backlog-smoothed rate.
type StreamBuffer struct {
	Key string
	Cfg StreamConfig

	raw        string
	rawRunes   []rune
	units      []StreamTextUnit
	shownRunes int
	shownUnits int
	budget     float64
	front      float64
	rate       float64

	streaming    bool
	startedAt    time.Time
	firstChunkAt time.Time
	endedAt      time.Time
	lastTick     time.Time
	waitFadeBase float32
	waitFadeInit bool

	unitBirth   map[int]time.Time
	latestBirth time.Time
	settled     bool
	announced   bool
}

// NewStreamBuffer creates a buffer. Already-completed content (!streaming)
// initializes directly in the settled state so historical text never animates.
func NewStreamBuffer(key string, cfg StreamConfig, raw string, streaming bool, now time.Time) *StreamBuffer {
	cfg = cfg.normalized()
	b := &StreamBuffer{
		Key:       key,
		Cfg:       cfg,
		rate:      cfg.Speed,
		streaming: streaming,
		startedAt: now,
		lastTick:  now,
		unitBirth: make(map[int]time.Time),
	}
	b.setRaw(raw)
	if !streaming {
		b.shownRunes = len(b.rawRunes)
		b.shownUnits = len(b.units)
		b.front = float64(len(b.rawRunes)) + effectClearDistance(cfg.Effect) + 1
		b.settled = true
		b.announced = true
		return b
	}
	if len(b.rawRunes) > 0 {
		b.firstChunkAt = now
	}
	return b
}

func (b *StreamBuffer) setRaw(raw string) {
	b.raw = raw
	b.rawRunes = []rune(raw)
	b.units = SegmentStreamUnits(raw, b.Cfg.Unit)
}

// Sync updates the arrived text buffer and stream lifecycle state without
// restarting animations for previously shown units.
func (b *StreamBuffer) Sync(raw string, streaming bool, now time.Time) {
	if b.settled && !streaming && raw == b.raw {
		return
	}
	prevRaw := b.raw
	wasStreaming := b.streaming
	b.streaming = streaming

	if raw != prevRaw {
		b.reconcileRaw(prevRaw, raw)
		if b.firstChunkAt.IsZero() && len(b.rawRunes) > 0 {
			b.firstChunkAt = now
		}
		if b.shownRunes < len(b.rawRunes) {
			b.settled = false
			if !streaming {
				b.endedAt = now
			}
		}
	}

	if wasStreaming && !streaming {
		b.endedAt = now
		if len(b.rawRunes) == 0 {
			b.settled = true
		}
	}
	if !wasStreaming && streaming {
		b.endedAt = time.Time{}
		b.settled = false
		b.announced = false
		if len(b.rawRunes) == 0 {
			b.startedAt = now
			b.firstChunkAt = time.Time{}
			b.waitFadeInit = false
			b.waitFadeBase = 0
		} else if b.startedAt.IsZero() {
			b.startedAt = now
		}
	}
}

func (b *StreamBuffer) reconcileRaw(prevRaw, nextRaw string) {
	if strings.HasPrefix(nextRaw, prevRaw) {
		b.appendRawPreservingShown(nextRaw)
		return
	}
	// Handle rolling log tails (both line-aligned and mid-line byte-windowed rolls).
	if dropPrevBytes, dropNextBytes, ok := findRollingOverlap(prevRaw, nextRaw); ok {
		dropPrevRunes := utf8.RuneCountInString(prevRaw[:dropPrevBytes])
		addNextRunes := utf8.RuneCountInString(nextRaw[:dropNextBytes])
		shift := dropPrevRunes - addNextRunes
		b.setRaw(nextRaw)
		b.shownRunes = max(0, min(len(b.rawRunes), b.shownRunes-shift))
		b.front = max(0, b.front-float64(shift))
		shifted := make(map[int]time.Time, len(b.unitBirth))
		for k, ts := range b.unitBirth {
			if nk := k - shift; nk >= 0 {
				shifted[nk] = ts
			}
		}
		b.unitBirth = shifted
		b.shownUnits = countUnitsWithin(b.units, b.shownRunes)
		return
	}
	b.setRaw(nextRaw)
	if b.shownRunes > len(b.rawRunes) {
		b.shownRunes = len(b.rawRunes)
		b.front = min(b.front, float64(b.shownRunes))
	}
	b.shownUnits = countUnitsWithin(b.units, b.shownRunes)
}

// appendRawPreservingShown freezes already-revealed unit boundaries so appending
// text never expands a shown unit or teleports unpaced characters onto screen.
func (b *StreamBuffer) appendRawPreservingShown(nextRaw string) {
	if b.shownUnits <= 0 || b.shownUnits > len(b.units) {
		b.setRaw(nextRaw)
		return
	}
	frozen := b.units[:b.shownUnits]
	splitByte := frozen[len(frozen)-1].EndByte
	splitRune := frozen[len(frozen)-1].EndRune
	if splitByte > len(nextRaw) {
		b.setRaw(nextRaw)
		return
	}
	tailUnits := SegmentStreamUnits(nextRaw[splitByte:], b.Cfg.Unit)
	combined := make([]StreamTextUnit, len(frozen)+len(tailUnits))
	copy(combined, frozen)
	for i, u := range tailUnits {
		combined[len(frozen)+i] = StreamTextUnit{
			StartByte: splitByte + u.StartByte,
			EndByte:   splitByte + u.EndByte,
			StartRune: splitRune + u.StartRune,
			EndRune:   splitRune + u.EndRune,
			Complete:  u.Complete,
		}
	}
	b.raw = nextRaw
	b.rawRunes = []rune(nextRaw)
	b.units = combined
}

func effectClearDistance(e StreamEffect) float64 {
	switch e {
	case StreamEffectSoftEdge:
		return 2.4 * StreamSoftEdgeLetters
	case StreamEffectDecode:
		return StreamDecodeTailLetters
	case StreamEffectPixelTrail:
		return StreamPixelTrailCoarseLetters + StreamPixelTrailFineLetters
	default:
		return 0
	}
}

func effectAgeDurationMs(e StreamEffect, reducedMotion bool) float64 {
	if reducedMotion {
		return StreamReducedMotionFadeMs
	}
	switch e {
	case StreamEffectBlurIn:
		return StreamBlurInDurationMs
	case StreamEffectRise:
		return StreamRiseDurationMs
	case StreamEffectPixelTrail:
		return StreamPixelTrailParticleMs
	default:
		return 0
	}
}

// Advance steps the pace buffer once for frame timestamp now.
// Returns whether the revealed text changed and whether animation is still active.
func (b *StreamBuffer) Advance(now time.Time, reducedMotion bool) (textChanged bool, active bool) {
	if b.settled && !b.WaitActive(now) {
		return false, false
	}
	if b.lastTick.IsZero() {
		b.lastTick = now
	}
	dt := now.Sub(b.lastTick).Seconds()
	if dt < 0 {
		dt = 0
	}
	if dt == 0 && b.shownRunes == 0 && len(b.rawRunes) > 0 && b.budget == 0 {
		dt = 1.0 / 60.0
	}
	if dt > 0.1 {
		dt = 0.1
	}
	b.lastTick = now

	releasableRunes, releasableUnits := b.releasableCount()
	prevShown := b.shownRunes

	if b.streaming {
		backlog := float64(max(0, releasableRunes-b.shownRunes))
		target := max(StreamMinRateFactor*b.Cfg.Speed, backlog/StreamBacklogTargetSec)
		b.rate += (target - b.rate) * min(1.0, dt*StreamRateLerpGain)
	} else {
		remaining := float64(max(0, len(b.rawRunes)-b.shownRunes))
		elapsedEnd := 0.0
		if !b.endedAt.IsZero() {
			elapsedEnd = now.Sub(b.endedAt).Seconds()
		}
		if elapsedEnd >= StreamEndFlushSec {
			b.releaseAll(now)
		} else if remaining > 0 {
			remSec := max(0.016, StreamEndFlushSec-elapsedEnd)
			target := max(b.Cfg.Speed, remaining/remSec)
			b.rate += (target - b.rate) * min(1.0, dt*max(StreamRateLerpGain, 12.0))
		}
	}

	if b.shownUnits < releasableUnits {
		b.budget += b.rate * dt
		for b.shownUnits < releasableUnits {
			u := b.units[b.shownUnits]
			cost := float64(max(1, u.EndRune-u.StartRune))
			if b.budget < cost {
				break
			}
			b.budget -= cost
			b.shownUnits++
			b.shownRunes = u.EndRune
			b.stampBirth(u.StartRune, now)
		}
		if b.shownUnits >= releasableUnits {
			b.budget = 0
		}
	} else {
		b.budget = 0
	}

	b.advanceFront(dt)
	b.settled = b.isSettled(now, reducedMotion)
	if b.settled {
		b.unitBirth = nil
	}
	textChanged = b.shownRunes != prevShown
	active = b.needsTreeFrame(now, releasableUnits, reducedMotion)
	return textChanged, active
}

func (b *StreamBuffer) stampBirth(startRune int, now time.Time) {
	if b.unitBirth == nil {
		b.unitBirth = make(map[int]time.Time)
	}
	if _, exists := b.unitBirth[startRune]; !exists {
		b.unitBirth[startRune] = now
		if now.After(b.latestBirth) {
			b.latestBirth = now
		}
	}
}

func (b *StreamBuffer) needsTreeFrame(now time.Time, releasableUnits int, reducedMotion bool) bool {
	if b.shownUnits < releasableUnits {
		return true
	}
	if !b.streaming && b.shownRunes < len(b.rawRunes) {
		return true
	}
	if !reducedMotion {
		clearDist := effectClearDistance(b.Cfg.Effect)
		if clearDist > 0 {
			frontGoal := float64(b.shownRunes)
			if !b.streaming && b.shownRunes >= len(b.rawRunes) {
				frontGoal = float64(len(b.rawRunes)) + clearDist
			}
			if b.front < frontGoal {
				return true
			}
		}
	}
	if ageMs := effectAgeDurationMs(b.Cfg.Effect, reducedMotion); ageMs > 0 && !b.latestBirth.IsZero() {
		if now.Sub(b.latestBirth).Seconds()*1000 < ageMs {
			return true
		}
	}
	return b.waitNeedsTreeFrame(now, reducedMotion)
}

func (b *StreamBuffer) waitNeedsTreeFrame(now time.Time, reducedMotion bool) bool {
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
	if reducedMotion {
		// Only need one frame to mount at 300ms; once shown, reduced motion is static.
		return elapsedMs < StreamWaitSkipMs+16
	}
	// Rebuild tree during 0..300ms skip and 300..580ms fade-in; after that Painter.AnimationFrame drives rose/shimmer.
	return elapsedMs < StreamWaitSkipMs+StreamWaitFadeInMs+16
}

func (b *StreamBuffer) releasableCount() (runesCount, unitsCount int) {
	if !b.streaming {
		return len(b.rawRunes), len(b.units)
	}
	for i, u := range b.units {
		if !u.Complete {
			return runesCount, i
		}
		runesCount = u.EndRune
	}
	return runesCount, len(b.units)
}

func (b *StreamBuffer) releaseAll(now time.Time) {
	for b.shownUnits < len(b.units) {
		u := b.units[b.shownUnits]
		b.shownUnits++
		b.shownRunes = u.EndRune
		b.stampBirth(u.StartRune, now)
	}
	b.budget = 0
}

func (b *StreamBuffer) advanceFront(dt float64) {
	clearDist := effectClearDistance(b.Cfg.Effect)
	if clearDist <= 0 {
		b.front = float64(b.shownRunes)
		return
	}
	maxFront := float64(b.shownRunes)
	if !b.streaming && b.shownRunes >= len(b.rawRunes) {
		maxFront = float64(len(b.rawRunes)) + clearDist + 1
	}
	stepRate := max(b.rate, b.Cfg.Speed)
	if b.front < float64(b.shownRunes) {
		b.front = min(float64(b.shownRunes), b.front+stepRate*dt)
	} else if !b.streaming && b.shownRunes >= len(b.rawRunes) {
		b.front = min(maxFront, b.front+stepRate*dt)
	}
	if b.front > maxFront {
		b.front = maxFront
	}
}

func (b *StreamBuffer) isSettled(now time.Time, reducedMotion bool) bool {
	if b.streaming || b.shownRunes < len(b.rawRunes) {
		return false
	}
	clearDist := effectClearDistance(b.Cfg.Effect)
	if !reducedMotion && clearDist > 0 && b.front < float64(len(b.rawRunes))+clearDist {
		return false
	}
	ageMs := effectAgeDurationMs(b.Cfg.Effect, reducedMotion)
	if ageMs > 0 && !b.latestBirth.IsZero() && now.Sub(b.latestBirth).Seconds()*1000 < ageMs {
		return false
	}
	return true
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

// VisibleText returns the prefix of raw text currently revealed to the screen.
func (b *StreamBuffer) VisibleText() string {
	if b.shownUnits <= 0 || len(b.units) == 0 {
		return ""
	}
	idx := min(b.shownUnits, len(b.units)) - 1
	return b.raw[:b.units[idx].EndByte]
}

// VisibleUnits returns the slice of revealed units.
func (b *StreamBuffer) VisibleUnits() []StreamTextUnit {
	if b.shownUnits <= 0 {
		return nil
	}
	return b.units[:min(b.shownUnits, len(b.units))]
}

// UnitBirth returns the immutable birth time for a unit starting at startRune.
func (b *StreamBuffer) UnitBirth(startRune int) (time.Time, bool) {
	ts, ok := b.unitBirth[startRune]
	return ts, ok
}

// Front returns the continuous visual front in runes.
func (b *StreamBuffer) Front() float64 { return b.front }

// AllRevealed reports whether every arrived rune has been released to screen.
func (b *StreamBuffer) AllRevealed() bool { return b.shownRunes >= len(b.rawRunes) }

// Settled reports whether all text has arrived, released, and finished animating.
func (b *StreamBuffer) Settled() bool { return b.settled }

// Streaming reports whether the upstream transport is still producing chunks.
func (b *StreamBuffer) Streaming() bool { return b.streaming }

// StartedAt returns when the stream began waiting.
func (b *StreamBuffer) StartedAt() time.Time { return b.startedAt }

// ConsumeCompletionAnnouncement returns true once after the stream has settled.
func (b *StreamBuffer) ConsumeCompletionAnnouncement() bool {
	if !b.settled || b.announced || len(b.rawRunes) == 0 {
		return false
	}
	b.announced = true
	return true
}
