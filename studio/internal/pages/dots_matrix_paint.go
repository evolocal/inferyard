package pages

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

const (
	loadingDelay         = design.LoadingDelay
	loadingMinShow       = design.LoadingMinShow
	loadingSlowThreshold = design.LoadingSlowThreshold
)

func delayedElapsed(c *ui.Context, host ui.Element, key string, active bool) (bool, time.Duration) {
	return design.DelayedElapsed(c, host, key, active)
}

func delayedVisible(c *ui.Context, host ui.Element, key string, active bool) bool {
	return design.DelayedVisible(c, host, key, active)
}

type spinIconState struct {
	spinning  bool
	startedAt time.Time
	angle     float64
	stopAt    float64
}

func actionButton(c *ui.Context, variant components.ButtonVariant, label string, active bool) ui.Element {
	return busyHoldButton(c, variant, label, active)
}
func primaryActionButton(c *ui.Context, label string, active bool) ui.Element {
	return actionButton(c, components.ButtonPrimary, label, active)
}
func secondaryActionButton(c *ui.Context, label string, active bool) ui.Element {
	return actionButton(c, components.ButtonSecondary, label, active)
}

func skeletonCard(c *ui.Context, title string, lines int, label string) {
	t := tokens(c)
	lineH := max(float32(20), captionLineHeight(c)+8)
	minH := float32(lines)*lineH + t.Card.Padding*2 + t.Space.Rel.Group
	if title != "" {
		minH += max(float32(24), t.Type.Section*1.6)
	}
	applyMaterial(c, ui.Column(c).MinWidth(0).MinHeight(minH).Gap(t.Space.Rel.Group).Padding(t.Card.Padding), materialCard).
		Children(func() {
			if title != "" {
				heading(c, title, 2)
			}
			components.Skeleton(c, components.SkeletonOptions{Lines: lines, Label: label})
		})
}

func pageLoadingSkeleton(c *ui.Context) { pageLoadingSkeletonFor(c, "") }

func pageLoadingSkeletonFor(c *ui.Context, page string) {
	t := tokens(c)
	contentW := estimatedContentWidth(c)
	switch page {
	case "overview":
		skeletonCard(c, "", 2, tr(c, "common.loading.primary_content"))
		if contentW >= 560*fontScaleFactor(c) {
			ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Stretch).Gap(t.Space.Rel.Group).Children(func() {
				ui.Column(c.Key("ov-skel-primary")).Grow(3).MinWidth(280).Children(func() {
					skeletonCard(c, "", 4, tr(c, "common.loading.primary_content"))
				})
				ui.Column(c.Key("ov-skel-sides")).Grow(2).MinWidth(240).Gap(t.Space.Rel.Tight).Children(func() {
					for i := range 2 {
						ui.Box(c.Key("ov-skel-" + string(rune('0'+i)))).FillWidth().Children(func() {
							skeletonCard(c, "", 2, tr(c, "common.loading.detail_content"))
						})
					}
				})
			})
		} else {
			skeletonCard(c, "", 4, tr(c, "common.loading.primary_content"))
			for i := range 2 {
				ui.Box(c.Key("ov-skel-" + string(rune('0'+i)))).FillWidth().Children(func() {
					skeletonCard(c, "", 2, tr(c, "common.loading.detail_content"))
				})
			}
		}
	case "services":
		cols := gridColumnsForWidth(c, contentW, 158, t.Space.Rel.Group, 3)
		ui.Grid(c).FillWidth().Columns(cols).Gap(t.Space.Rel.Group).Children(func() {
			for range 3 {
				skeletonCard(c, "", 2, tr(c, "common.loading.primary_content"))
			}
		})
		skeletonCard(c, "", 4, tr(c, "common.loading.detail_content"))
	case "models":
		cols := modelCardGridColumns(c, 4)
		ui.Grid(c).FillWidth().Columns(cols).Gap(t.Space.Rel.Group).Children(func() {
			for range cols * 2 {
				skeletonCard(c, "", 3, tr(c, "common.loading.primary_content"))
			}
		})
	default:
		skeletonCard(c, "", 4, tr(c, "common.loading.primary_content"))
		skeletonCard(c, "", 5, tr(c, "common.loading.detail_content"))
	}
}

func detailLoadingSkeleton(c *ui.Context) {
	skeletonCard(c, tr(c, "common.loading.task_summary_title"), 4, tr(c, "common.loading.task_summary_label"))
	skeletonCard(c, tr(c, "common.loading.live_progress_title"), 6, tr(c, "common.loading.case_progress_label"))
	skeletonCard(c, tr(c, "common.loading.resource_chart_title"), 5, tr(c, "common.loading.resource_samples_label"))
}

func (s *viewState) currentClock(c *ui.Context) time.Time {
	return c.Now()
}

func (s *viewState) formatTaskElapsed(c *ui.Context, startedAt string) string {
	raw := strings.TrimSpace(startedAt)
	if raw == "" {
		return ""
	}
	started, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return ""
	}
	elapsed := max(time.Duration(0), s.currentClock(c).Sub(started))
	c.After(time.Second - (elapsed % time.Second))
	return trf(c, "common.elapsed.running", "duration", formatElapsedDurationFor(contextLocale(c), elapsed))
}

func formatElapsedDurationFor(locale string, d time.Duration) string {
	if d < time.Second {
		return l10n.T(locale, "common.duration.under_second")
	}
	secs := int64(d / time.Second)
	if secs < 60 {
		return l10n.Tf(locale, "common.duration.seconds", "seconds", secs)
	}
	mins := secs / 60
	if mins < 60 {
		return l10n.Tf(locale, "common.duration.minutes_seconds", "minutes", mins, "seconds", secs%60)
	}
	return l10n.Tf(locale, "common.duration.hours_minutes", "hours", mins/60, "minutes", mins%60)
}
