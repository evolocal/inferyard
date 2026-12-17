package design

import (
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// FontScaleFactor returns how much larger the active font size is relative to
// Studio's default font tier across platforms (in-app FontSize + OS TextScale).
func FontScaleFactor() float32 {
	c := ui.Current()
	if c == nil {
		return 1
	}
	scale := FontSizeSpecFor(FontSizeFor()).Scale
	if ts := c.Preferences().TextScale; ts > 1 {
		scale *= ts
	}
	if scale < 1 {
		return 1
	}
	return scale
}

type contentWidthHintState struct {
	shellWidth float32
	stack      []float32
}

func contentWidthHintSlot() *contentWidthHintState {
	return windowState("design.content.width.hint", func() contentWidthHintState {
		return contentWidthHintState{}
	})
}

// SetContentWidthHint records the active shell content area width for Frame-1
// responsive layout fallbacks before containers have measured LayoutBounds.
func SetContentWidthHint(width float32) {
	if st := contentWidthHintSlot(); st != nil {
		st.shellWidth = width
	}
}

// WithContainerWidthHint temporarily overrides EstimatedContentWidth for nested
// containers (dialogs, drawers, cards, split columns) during Frame-1 layout.
func WithContainerWidthHint(width float32, fn func()) {
	if fn == nil {
		return
	}
	st := contentWidthHintSlot()
	if st == nil || width <= 0 {
		fn()
		return
	}
	st.stack = append(st.stack, width)
	defer func() {
		if len(st.stack) > 0 {
			st.stack = st.stack[:len(st.stack)-1]
		}
	}()
	fn()
}

// HasContainerWidthHint reports whether a shell or scoped container width hint
// is active on the current root context.
func HasContainerWidthHint() bool {
	st := contentWidthHintSlot()
	if st == nil {
		return false
	}
	if n := len(st.stack); n > 0 && st.stack[n-1] > 0 {
		return true
	}
	return st.shellWidth > 0
}

// EstimatedContentWidth returns an approximate page content width when a container
// has not completed its first layout pass yet.
func EstimatedContentWidth() float32 {
	c := ui.Current()
	if c == nil {
		return 520
	}
	if st := contentWidthHintSlot(); st != nil {
		if n := len(st.stack); n > 0 && st.stack[n-1] > 0 {
			return st.stack[n-1]
		}
		if st.shellWidth > 0 {
			return st.shellWidth
		}
	}
	winW := c.Size().Get().Width
	if winW <= 0 {
		return 520
	}
	return max(float32(280), winW-232-TokensOf().Space.Inset.Page*2)
}

// ContainerWidth returns el's measured width from layout, falling back to fallback
// (or EstimatedContentWidth when fallback <= 0) before the first layout pass.
func ContainerWidth(el ui.Element, fallback float32) float32 {
	if el.Valid() {
		if w := el.LayoutBounds().W; w > 0 {
			return w
		}
		if w := el.Bounds().W; w > 0 {
			return w
		}
	}
	if fallback > 0 {
		return fallback
	}
	return EstimatedContentWidth()
}

// CompactForWidth evaluates a container-width breakpoint scaled by the active font size.
func CompactForWidth(containerW, thresholdAtDefault float32) bool {
	return containerW > 0 && containerW < thresholdAtDefault*FontScaleFactor()
}

// GridColumnsForWidth chooses between 1 and maxCols columns so each column keeps at
// least minColWidth (scaled by FontScaleFactor) inside containerW.
func GridColumnsForWidth(containerW, minColWidth, gap float32, maxCols int) int {
	if maxCols <= 1 || containerW <= 0 || minColWidth <= 0 {
		return 1
	}
	need := minColWidth * FontScaleFactor()
	for cols := maxCols; cols >= 1; cols-- {
		perCol := (containerW - gap*float32(cols-1)) / float32(cols)
		if perCol >= need {
			return cols
		}
	}
	return 1
}

// FitMetricScale returns a shared font size (between 85% and 100% of baseSize) so
// every comparable number in samples fits availW without truncating digits.
func FitMetricScale(samples []string, baseSize float32, weight int, availW float32) float32 {
	c := ui.Current()
	if c == nil || availW <= 0 || baseSize <= 0 || len(samples) == 0 {
		return baseSize
	}
	var maxW float32
	attrs := style.Of(style.FontSize(baseSize), style.FontWeight(style.Weight(weight)), style.FontFeatures("tnum"))
	for _, s := range samples {
		if s == "" {
			continue
		}
		if layout := c.ShapeText(s, attrs, 0); layout != nil && layout.Width > maxW {
			maxW = layout.Width
		}
	}
	if maxW <= availW || maxW <= 0 {
		return baseSize
	}
	ratio := availW / maxW
	if ratio < 0.85 {
		ratio = 0.85
	}
	return baseSize * ratio
}

// CompactNumber formats large numbers with k/M/B suffixes when full digits do not fit.
func CompactNumber(v float64) string {
	abs := math.Abs(v)
	switch {
	case abs >= 1e9:
		return fmt.Sprintf("%.1fB", v/1e9)
	case abs >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case abs >= 1e4:
		return fmt.Sprintf("%.1fk", v/1e3)
	case abs >= 1e3:
		return fmt.Sprintf("%.2fk", v/1e3)
	default:
		return fmt.Sprintf("%.1f", v)
	}
}

// CompactTimestamp shortens an ISO/Studio timestamp ("2026-12-09 14:30:22") by format
// rather than cutting characters mid-digit.
func CompactTimestamp(full string, fontSize float32, availW float32) string {
	c := ui.Current()
	trimmed := strings.TrimSpace(full)
	if trimmed == "" || c == nil || availW <= 0 {
		return trimmed
	}
	attrs := style.Of(style.FontSize(fontSize), style.FontFeatures("tnum"))
	fits := func(s string) bool {
		var w float32
		if layout := c.ShapeText(s, attrs, 0); layout != nil {
			w = layout.Width
		}
		return w <= availW
	}
	if fits(trimmed) {
		return trimmed
	}
	// Try dropping seconds, then year, then time.
	candidates := make([]string, 0, 4)
	if len(trimmed) >= 16 && (trimmed[10] == ' ' || trimmed[10] == 'T') {
		noSec := trimmed[:10] + " " + trimmed[11:16]
		candidates = append(candidates, noSec)
		if len(trimmed) >= 16 {
			candidates = append(candidates, trimmed[5:10]+" "+trimmed[11:16])
		}
		candidates = append(candidates, trimmed[5:10])
	}
	for _, cand := range candidates {
		if fits(cand) {
			return cand
		}
	}
	if len(candidates) > 0 {
		return candidates[len(candidates)-1]
	}
	return trimmed
}

// TruncateCodeGroups keeps leading and trailing whole groups of a hash, UUID, key,
// or delimited identifier, dropping whole middle groups rather than splitting a group.
func TruncateCodeGroups(s string, keepHead, keepTail int) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || keepHead <= 0 || keepTail <= 0 {
		return trimmed
	}
	for _, sep := range []string{"-", ":", " "} {
		if strings.Contains(trimmed, sep) {
			parts := strings.Split(trimmed, sep)
			if len(parts) > keepHead+keepTail {
				head := strings.Join(parts[:keepHead], sep)
				tail := strings.Join(parts[len(parts)-keepTail:], sep)
				return head + "…" + tail
			}
		}
	}
	runes := []rune(trimmed)
	groupLen := 4
	minKeep := (keepHead + keepTail) * groupLen
	if len(runes) <= minKeep+2 {
		return trimmed
	}
	return string(runes[:keepHead*groupLen]) + "…" + string(runes[len(runes)-keepTail*groupLen:])
}

// GraphemeByteOffsets returns sorted UTF-8 byte offsets of every Unicode grapheme
// cluster boundary in s (including 0 and len(s)), using MyGo's text boundary engine.
func GraphemeByteOffsets(s string) []int {
	if s == "" {
		return []int{0}
	}
	layout := ui.ShapeText(s, style.Attr{}, 0)
	if layout == nil {
		return runeByteOffsets(s)
	}
	// NextBoundary operates on rune indices in MyGo 1.0; map rune index -> UTF-8 byte offset.
	runeToByte := runeByteOffsets(s)
	runeCount := len(runeToByte) - 1

	offsets := []int{0}
	pos := 0
	for pos < runeCount {
		next := layout.NextBoundary(pos)
		if next <= pos || next > runeCount {
			break
		}
		if bi := runeToByte[next]; bi > offsets[len(offsets)-1] {
			offsets = append(offsets, bi)
		}
		pos = next
	}
	if offsets[len(offsets)-1] != len(s) {
		offsets = append(offsets, len(s))
	}
	return offsets
}

func runeByteOffsets(s string) []int {
	offsets := make([]int, 0, utf8.RuneCountInString(s)+1)
	for bi := range s {
		offsets = append(offsets, bi)
	}
	offsets = append(offsets, len(s))
	return offsets
}

func isOpeningPunct(r rune) bool {
	switch r {
	case '（', '「', '『', '《', '【', '〈', '“', '‘', '(', '[', '{':
		return true
	}
	return false
}

func measureCanvasSpanWidth(p *ui.Painter, span ui.Span) float32 {
	if span.Text == "" {
		return 0
	}
	var layout *ui.TextLayout
	if p != nil {
		layout = p.ShapeText(span.Text, span.Style, 0)
	} else {
		layout = ui.ShapeText(span.Text, span.Style, 0)
	}
	if layout == nil {
		return 0
	}
	return layout.Width
}

// FitCanvasSingleLine measures span with p.ShapeText and truncates on whole
// Unicode grapheme cluster boundaries (never splitting emoji sequences).
// When middle is true, it keeps both leading and trailing clusters (preserving
// distinguishing suffixes such as quantization tags or engine names).
func FitCanvasSingleLine(p *ui.Painter, span ui.Span, maxW float32, middle bool) (ui.Span, float32) {
	if maxW <= 0 || span.Text == "" {
		return span, measureCanvasSpanWidth(p, span)
	}
	w := measureCanvasSpanWidth(p, span)
	if w <= maxW {
		return span, w
	}
	offsets := GraphemeByteOffsets(span.Text)
	best := span
	best.Text = "…"
	bestW := measureCanvasSpanWidth(p, best)
	if len(offsets)-1 <= 0 {
		return best, bestW
	}
	if !middle {
		return fitCanvasEndTruncated(p, span, offsets, maxW, best, bestW)
	}
	return fitCanvasMiddleTruncated(p, span, offsets, maxW, best, bestW)
}

func fitCanvasEndTruncated(p *ui.Painter, span ui.Span, offsets []int, maxW float32, best ui.Span, bestW float32) (ui.Span, float32) {
	lo, hi := 0, len(offsets)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		end := trimEndBeforeSpaceOrOpenPunct(span.Text, offsets, mid)
		cand := span
		cand.Text = span.Text[:offsets[end]] + "…"
		cw := measureCanvasSpanWidth(p, cand)
		if cw <= maxW {
			lo, best, bestW = mid, cand, cw
		} else {
			hi = mid - 1
		}
	}
	return best, bestW
}

func trimEndBeforeSpaceOrOpenPunct(text string, offsets []int, end int) int {
	for end > 0 {
		r, _ := utf8.DecodeLastRuneInString(text[:offsets[end]])
		if !unicode.IsSpace(r) && !isOpeningPunct(r) {
			break
		}
		end--
	}
	return end
}

func fitCanvasMiddleTruncated(p *ui.Painter, span ui.Span, offsets []int, maxW float32, best ui.Span, bestW float32) (ui.Span, float32) {
	// Middle truncation: keep ~45% head + ~55% tail so suffixes stay clear.
	n := len(offsets) - 1
	lo, hi := 1, n-1
	for lo <= hi {
		keep := (lo + hi) / 2
		tailCount := max(1, (keep*55+50)/100)
		headCount := max(0, keep-tailCount)
		if headCount+tailCount >= n {
			hi = keep - 1
			continue
		}
		headEnd := offsets[headCount]
		tailStart := offsets[n-tailCount]
		cand := span
		cand.Text = strings.TrimRightFunc(span.Text[:headEnd], unicode.IsSpace) + "…" + strings.TrimLeftFunc(span.Text[tailStart:], unicode.IsSpace)
		cw := measureCanvasSpanWidth(p, cand)
		if cw <= maxW {
			best, bestW = cand, cw
			lo = keep + 1
		} else {
			hi = keep - 1
		}
	}
	return best, bestW
}
