package pages

import (
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

const (
	authDiskCheckInterval = 250 * time.Millisecond
	maxTextMeasureEntries = 2048
	maxTimestampEntries   = 512
)

var communityAuthDiskRev atomic.Uint64

func invalidateCommunityAuthDiskCache() { communityAuthDiskRev.Add(1) }

func currentAuthDiskStampFor(path, supaURL string) string {
	info, err := os.Stat(path)
	if err != nil {
		return supaURL + "|missing"
	}
	return fmt.Sprintf("%s|%s|%d|%d", supaURL, path, info.Size(), info.ModTime().UnixNano())
}

type textMeasureKey struct {
	text    string
	size    float32
	weight  int
	tabular bool
	lang    string
	rem     float32
}

type textHeightKey struct {
	size float32
	lang string
	rem  float32
}

type badgeWidthCacheKey struct {
	lang     string
	fontSize float32
	rem      float32
	extra    float32
	scale    float32
}

type textMeasureCache struct {
	widths        map[textMeasureKey]float32
	heights       map[textHeightKey]float32
	taskStatusKey badgeWidthCacheKey
	taskStatusVal float32
	taskStatusOK  bool
	sweepStateKey badgeWidthCacheKey
	sweepStateVal float32
	sweepStateOK  bool
}

func textMeasureCacheFor(c *ui.Context) *textMeasureCache {
	if c == nil {
		return nil
	}
	root := c.Root()
	if !root.Valid() {
		return nil
	}
	return ui.Local(root, "pages.text_measure_cache", func() textMeasureCache {
		return textMeasureCache{
			widths:  make(map[textMeasureKey]float32, 64),
			heights: make(map[textHeightKey]float32, 8),
		}
	})
}

func cachedMeasureTextWidth(c *ui.Context, text string, size float32, weight int, tabular bool) float32 {
	if text == "" || c == nil {
		return 0
	}
	cache := textMeasureCacheFor(c)
	if cache == nil {
		span := ui.Span{Text: text, Size: size, Weight: weight}
		if tabular {
			span.Features = "tnum"
		}
		w, _ := c.MeasureText(0, span)
		return w
	}
	key := textMeasureKey{text: text, size: size, weight: weight, tabular: tabular, lang: uiLang(c), rem: c.Theme().Rem(1)}
	if w, ok := cache.widths[key]; ok {
		return w
	}
	if len(cache.widths) >= maxTextMeasureEntries {
		clear(cache.widths)
	}
	span := ui.Span{Text: text, Size: size, Weight: weight}
	if tabular {
		span.Features = "tnum"
	}
	w, _ := c.MeasureText(0, span)
	cache.widths[key] = w
	return w
}

func cachedSingleLineHeight(c *ui.Context, size float32) float32 {
	if c == nil {
		return 0
	}
	cache := textMeasureCacheFor(c)
	key := textHeightKey{size: size, lang: uiLang(c), rem: c.Theme().Rem(1)}
	if cache != nil {
		if h, ok := cache.heights[key]; ok {
			return h
		}
		if len(cache.heights) >= 64 {
			clear(cache.heights)
		}
	}
	_, latinH := c.MeasureText(0, ui.Span{Text: "Ag", Size: size})
	_, cjkH := c.MeasureText(0, ui.Span{Text: l10n.T(l10n.LanguageZhHans, "common.save"), Size: size})
	h := max(latinH, cjkH)
	if cache != nil {
		cache.heights[key] = h
	}
	return h
}

func cachedMeasuredLineHeight(c *ui.Context, size, floor float32) float32 {
	return max(floor, float32(math.Ceil(float64(cachedSingleLineHeight(c, size)))))
}

func cachedTaskStatusBadgeMinWidth(c *ui.Context) float32 {
	loc, fontSize, rem := contextLocale(c), c.Theme().Rem(.86), c.Theme().Rem(1)
	extra, scale := 12+tokens(c).Space.Rel.Atomic, fontScaleFactor(c)
	key := badgeWidthCacheKey{lang: loc, fontSize: fontSize, rem: rem, extra: extra, scale: scale}
	cache := textMeasureCacheFor(c)
	if cache != nil && cache.taskStatusOK && cache.taskStatusKey == key {
		return cache.taskStatusVal
	}
	raw := dotBadgeMinWidth(c, fontSize, extra,
		stateLabelFor(loc, "starting"), stateLabelFor(loc, "running"), stateLabelFor(loc, "cancelling"),
		stateLabelFor(loc, "done"), stateLabelFor(loc, "failed"), stateLabelFor(loc, "cancelled"), stateLabelFor(loc, "queued"),
		l10n.T(loc, "common.task.queued"), l10n.T(loc, "common.task.exit.complete"),
		l10n.T(loc, "common.task.exit.blocked"), l10n.T(loc, "common.task.exit.incomplete"), l10n.T(loc, "common.task.exit.tool_error"),
		l10n.T(loc, "common.task.prep.switching_service"), l10n.T(loc, "common.task.prep.starting_engine"), l10n.T(loc, "common.task.prep.binding"))
	w := min(raw, float32(168)*scale)
	if cache != nil {
		cache.taskStatusKey, cache.taskStatusVal, cache.taskStatusOK = key, w, true
	}
	return w
}

func cachedSweepStateBadgeMinWidth(c *ui.Context) float32 {
	loc, fontSize, rem := contextLocale(c), c.Theme().Rem(.86), c.Theme().Rem(1)
	extra := 12 + tokens(c).Space.Rel.Atomic
	key := badgeWidthCacheKey{lang: loc, fontSize: fontSize, rem: rem, extra: extra}
	cache := textMeasureCacheFor(c)
	if cache != nil && cache.sweepStateOK && cache.sweepStateKey == key {
		return cache.sweepStateVal
	}
	w := dotBadgeMinWidth(c, fontSize, extra,
		sweepStateLabelFor(c, core.SweepStateRunning), sweepStateLabelFor(c, core.SweepStateCompleted),
		sweepStateLabelFor(c, core.SweepStateInterrupted), sweepStateLabelFor(c, core.SweepStateCancelled), sweepStateLabelFor(c, "preparing"))
	if cache != nil {
		cache.sweepStateKey, cache.sweepStateVal, cache.sweepStateOK = key, w, true
	}
	return w
}

func cachedFitMetricScale(c *ui.Context, samples []string, baseSize float32, weight int, availW float32) float32 {
	if c == nil || availW <= 0 || baseSize <= 0 || len(samples) == 0 {
		return baseSize
	}
	var maxW float32
	for _, s := range samples {
		if s == "" {
			continue
		}
		if w := cachedMeasureTextWidth(c, s, baseSize, weight, true); w > maxW {
			maxW = w
		}
	}
	if maxW <= availW || maxW <= 0 {
		return baseSize
	}
	return baseSize * max(float32(0.85), availW/maxW)
}

func cachedCompactTimestamp(c *ui.Context, full string, fontSize, availW float32) string {
	trimmed := strings.TrimSpace(full)
	if trimmed == "" || c == nil || availW <= 0 {
		return trimmed
	}
	fits := func(s string) bool { return cachedMeasureTextWidth(c, s, fontSize, 0, true) <= availW }
	if fits(trimmed) {
		return trimmed
	}
	if len(trimmed) >= 16 && (trimmed[10] == ' ' || trimmed[10] == 'T') {
		candidates := [3]string{trimmed[:10] + " " + trimmed[11:16], trimmed[5:10] + " " + trimmed[11:16], trimmed[5:10]}
		for _, cand := range candidates {
			if fits(cand) {
				return cand
			}
		}
		return candidates[2]
	}
	return trimmed
}

type reportListTSKey struct {
	raw      string
	year     int
	yearDay  int
	tzOffset int
}

type reportListTSVal struct{ short, full string }

type plainTSKey struct {
	raw      string
	tzOffset int
}

var (
	tsFormatMu       sync.Mutex
	reportListTSMemo = make(map[reportListTSKey]reportListTSVal, 64)
	plainTSMemo      = make(map[plainTSKey]string, 64)
)

func cachedFormatReportListTimestamp(raw string) (short, full string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	now := time.Now()
	_, tzOffset := now.Zone()
	key := reportListTSKey{raw: trimmed, year: now.Year(), yearDay: now.YearDay(), tzOffset: tzOffset}
	tsFormatMu.Lock()
	if hit, ok := reportListTSMemo[key]; ok {
		tsFormatMu.Unlock()
		return hit.short, hit.full
	}
	tsFormatMu.Unlock()

	var val reportListTSVal
	if parsed, err := time.Parse(time.RFC3339Nano, trimmed); err != nil {
		d := displayValue(trimmed)
		val = reportListTSVal{short: d, full: d}
	} else {
		local := parsed.Local()
		val = reportListTSVal{
			short: local.Format(pick(local.Year() == key.year, "01-02 15:04", "2006-01-02")),
			full:  local.Format("2006-01-02 15:04:05"),
		}
	}
	tsFormatMu.Lock()
	if len(reportListTSMemo) >= maxTimestampEntries {
		clear(reportListTSMemo)
	}
	reportListTSMemo[key] = val
	tsFormatMu.Unlock()
	return val.short, val.full
}

func cachedFormatTimestamp(raw string) string {
	if raw == "" {
		return ""
	}
	_, tzOffset := time.Now().Zone()
	key := plainTSKey{raw: raw, tzOffset: tzOffset}
	tsFormatMu.Lock()
	if hit, ok := plainTSMemo[key]; ok {
		tsFormatMu.Unlock()
		return hit
	}
	tsFormatMu.Unlock()

	formatted := raw
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		formatted = parsed.Local().Format("2006-01-02 15:04:05")
	}
	tsFormatMu.Lock()
	if len(plainTSMemo) >= maxTimestampEntries {
		clear(plainTSMemo)
	}
	plainTSMemo[key] = formatted
	tsFormatMu.Unlock()
	return formatted
}
