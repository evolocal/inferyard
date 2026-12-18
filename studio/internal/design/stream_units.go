package design

import (
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

// StreamUnit controls how much text releases at once from the pace buffer.
type StreamUnit uint8

const (
	StreamUnitLetter StreamUnit = iota
	StreamUnitWord
	StreamUnitPhrase
)

// StreamEffect selects the visual transition applied to newly revealed units.
type StreamEffect uint8

const (
	StreamEffectSoftEdge StreamEffect = iota
	StreamEffectDecode
	StreamEffectPixelTrail
	StreamEffectBlurIn
	StreamEffectRise
)

// Named default streaming constants (chosen defaults, no runtime tuning panel).
const (
	StreamDefaultSpeedCharsPerSec = 110.0
	StreamBacklogTargetSec        = 0.4
	StreamMinRateFactor           = 0.4
	StreamRateLerpGain            = 5.0
	StreamEndFlushSec             = 0.3

	StreamWaitSkipMs       = 300.0
	StreamWaitFadeInMs     = 280.0
	StreamWaitFadeOutMs    = 200.0
	StreamWaitShimmerSec   = 1.6
	StreamWaitRoseSpeedRad = 2.0
	StreamWaitRoseTrailRad = 1.6

	StreamSoftEdgeLetters = 18.0
	StreamSoftEdgeTint    = 0.85
	StreamSoftEdgeHueSpan = 140.0

	StreamDecodeTailLetters = 7.0
	StreamDecodeFlickerMs   = 55
	StreamDecodeStrength    = 0.55

	StreamPixelTrailCoarseLetters = 8.0
	StreamPixelTrailFineLetters   = 4.0
	StreamPixelTrailPixelEm       = 0.19
	StreamPixelTrailOpacity       = 0.45
	StreamPixelTrailParticles     = 2
	StreamPixelTrailParticleMs    = 240.0
	StreamPixelTrailAlphaCut      = 105

	StreamBlurInDurationMs = 400.0
	StreamBlurInClearFrac  = 0.60
	StreamBlurInSigmaEm    = 0.09

	StreamRiseDurationMs = 500.0
	StreamRiseDistanceEm = 0.13
	StreamRiseBlurEm     = 0.06

	StreamReducedMotionFadeMs = 150.0

	streamMaxIncompleteWordRunes = 32
	streamMaxRegistryEntries     = 96
)

// StreamConfig configures a single streamed text surface.
type StreamConfig struct {
	Effect StreamEffect
	Unit   StreamUnit
	Speed  float64 // characters per second; <= 0 uses StreamDefaultSpeedCharsPerSec
}

func (c StreamConfig) normalized() StreamConfig {
	if c.Speed <= 0 {
		c.Speed = StreamDefaultSpeedCharsPerSec
	}
	return c
}

// StreamTextUnit describes one indivisible reveal unit in a stream.
type StreamTextUnit struct {
	StartByte int
	EndByte   int
	StartRune int
	EndRune   int
	Complete  bool
}

// StreamEaseOut evaluates CSS cubic-bezier(0, 0, 0.2, 1).
func StreamEaseOut(t float64) float64 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	u := t
	for range 6 {
		x := u*u*(0.6+0.4*u) - t
		dx := u * (1.2 + 1.2*u)
		if math.Abs(x) < 1e-5 || dx < 1e-6 {
			break
		}
		u = max(0, min(1, u-x/dx))
	}
	return u * u * (3 - 2*u)
}

func isCJKChar(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r) ||
		unicode.Is(unicode.Bopomofo, r) ||
		(r >= 0x3000 && r <= 0x303F) ||
		(r >= 0xFF00 && r <= 0xFFEF)
}

func isClosingPunct(r rune) bool {
	switch r {
	case '。', '，', '、', '；', '：', '！', '？', '”', '’', '」', '』', '）', '》', '】', '〉', '〕', '…', '—', '～',
		'.', ',', ';', ':', '!', '?', ')', ']', '}', '"', '\'':
		return true
	}
	return false
}

func isPhraseTerminator(r rune) bool {
	switch r {
	case ',', '.', ';', ':', '!', '?', '，', '。', '；', '：', '！', '？', '、', '\n':
		return true
	}
	return false
}

func isCombiningMark(r rune) bool {
	return unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Mc, r)
}

// SegmentStreamUnits splits s into letter, word, or phrase units according to
// Section 2: CJK words reveal one character at a time with closing punctuation
// attached; phrases group through punctuation and stay incomplete until closed.
func SegmentStreamUnits(s string, unit StreamUnit) []StreamTextUnit {
	if s == "" {
		return nil
	}
	runes := []rune(s)
	byteOffs := make([]int, len(runes)+1)
	b := 0
	for i, r := range runes {
		byteOffs[i] = b
		b += utf8.RuneLen(r)
	}
	byteOffs[len(runes)] = b

	switch unit {
	case StreamUnitLetter:
		return segmentLetters(runes, byteOffs)
	case StreamUnitWord:
		return segmentWords(runes, byteOffs)
	case StreamUnitPhrase:
		return segmentPhrases(runes, byteOffs)
	default:
		return segmentLetters(runes, byteOffs)
	}
}

func segmentLetters(runes []rune, byteOffs []int) []StreamTextUnit {
	out := make([]StreamTextUnit, 0, len(runes))
	for i := 0; i < len(runes); {
		j := i + 1
		for j < len(runes) && isCombiningMark(runes[j]) {
			j++
		}
		out = append(out, StreamTextUnit{
			StartByte: byteOffs[i], EndByte: byteOffs[j],
			StartRune: i, EndRune: j, Complete: true,
		})
		i = j
	}
	return out
}

func segmentWords(runes []rune, byteOffs []int) []StreamTextUnit {
	out := make([]StreamTextUnit, 0, len(runes)/2+1)
	n := len(runes)
	for i := 0; i < n; {
		r := runes[i]
		if r == '\n' {
			out = append(out, StreamTextUnit{
				StartByte: byteOffs[i], EndByte: byteOffs[i+1],
				StartRune: i, EndRune: i + 1, Complete: true,
			})
			i++
			continue
		}
		if r == ' ' || r == '\t' {
			j := i + 1
			for j < n && (runes[j] == ' ' || runes[j] == '\t') {
				j++
			}
			out = append(out, StreamTextUnit{
				StartByte: byteOffs[i], EndByte: byteOffs[j],
				StartRune: i, EndRune: j, Complete: true,
			})
			i = j
			continue
		}
		if isCJKChar(r) {
			j := i + 1
			for j < n && isCombiningMark(runes[j]) {
				j++
			}
			for j < n && isClosingPunct(runes[j]) {
				j++
			}
			out = append(out, StreamTextUnit{
				StartByte: byteOffs[i], EndByte: byteOffs[j],
				StartRune: i, EndRune: j, Complete: true,
			})
			i = j
			continue
		}
		j := i + 1
		for j < n && runes[j] != '\n' && runes[j] != ' ' && runes[j] != '\t' && !isCJKChar(runes[j]) {
			j++
		}
		complete := j < n || (j-i) >= streamMaxIncompleteWordRunes || isClosingPunct(runes[j-1])
		for j < n && (runes[j] == ' ' || runes[j] == '\t') {
			j++
			complete = true
		}
		out = append(out, StreamTextUnit{
			StartByte: byteOffs[i], EndByte: byteOffs[j],
			StartRune: i, EndRune: j, Complete: complete,
		})
		i = j
	}
	return out
}

func segmentPhrases(runes []rune, byteOffs []int) []StreamTextUnit {
	out := make([]StreamTextUnit, 0, len(runes)/8+1)
	n := len(runes)
	for i := 0; i < n; {
		j := i
		closed := false
		for j < n {
			if isPhraseTerminator(runes[j]) {
				term := runes[j]
				j++
				if term != '\n' {
					for j < n && (isClosingPunct(runes[j]) || runes[j] == ' ' || runes[j] == '\t') {
						j++
					}
				}
				closed = true
				break
			}
			j++
		}
		out = append(out, StreamTextUnit{
			StartByte: byteOffs[i], EndByte: byteOffs[j],
			StartRune: i, EndRune: j, Complete: closed,
		})
		i = j
	}
	return out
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
func (r *StreamRegistry) Sync(key string, cfg StreamConfig, raw string, streaming bool) *StreamBuffer {
	r.Tick().Get()
	c := ui.Current()
	if r.buffers == nil {
		r.buffers = make(map[string]*StreamBuffer)
	}
	now := c.Now()
	buf, ok := r.buffers[key]
	if !ok {
		buf = NewStreamBuffer(key, cfg, raw, streaming, now)
		r.buffers[key] = buf
		r.order = append(r.order, key)
		r.evictOldest()
	} else {
		buf.Cfg = cfg.normalized()
		buf.Sync(raw, streaming, now)
	}
	_, active := buf.Advance(now, !MotionAnimated())
	if active {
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
	_, active := buf.Advance(now, !MotionAnimated())
	if active {
		r.active = true
	}
	return buf
}

// FlushFrame schedules at most one animation frame for the page if any stream
// is still revealing or animating, and stops once everything has settled.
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

func countUnitsWithin(units []StreamTextUnit, shownRunes int) int {
	n := 0
	for n < len(units) && units[n].EndRune <= shownRunes {
		n++
	}
	return n
}
