package pages

import (
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

const (
	loadingDelay         = design.LoadingDelay
	loadingMinShow       = design.LoadingMinShow
	loadingSlowThreshold = design.LoadingSlowThreshold
)

func delayedElapsed(host ui.Element, key string, active bool) (bool, time.Duration) {
	return design.DelayedElapsed(host, key, active)
}

func delayedVisible(host ui.Element, key string, active bool) bool {
	return design.DelayedVisible(host, key, active)
}

type spinIconState struct {
	spinning  bool
	startedAt time.Time
	angle     float64
	stopAt    float64
}

func actionButton(variant design.ButtonVariant, label string, active bool) ui.Element {
	return busyHoldButton(variant, label, active)
}
func primaryActionButton(label string, active bool) ui.Element {
	return actionButton(design.ButtonPrimary, label, active)
}
func secondaryActionButton(label string, active bool) ui.Element {
	return actionButton(design.ButtonSecondary, label, active)
}

func skeletonCard(title string, lines int, label string) {
	t := tokens()
	lineH := max(float32(20), captionLineHeight()+8)
	minH := float32(lines)*lineH + t.Card.Padding*2 + t.Space.Rel.Group
	if title != "" {
		minH += max(float32(24), t.Type.Section*1.6)
	}
	applyMaterial(ui.Column().Style(style.MinWidth(0), style.MinHeight(minH), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.Padding)), materialCard).
		Children(func() {
			if title != "" {
				heading(title, 2)
			}
			design.Skeleton(design.SkeletonOptions{Lines: lines, Label: label})
		})
}

func pageLoadingSkeleton() { pageLoadingSkeletonFor("") }

func pageLoadingSkeletonFor(page string) {
	t := tokens()
	switch page {
	case "overview":
		skeletonCard("", 2, tr("common.loading.primary_content"))
		ui.Show(func() bool { return estimatedContentWidth() >= 560*fontScaleFactor() }, func() {
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Stretch), style.Gap(t.Space.Rel.Group)).Children(func() {
				ui.Column().Key("ov-skel-primary").Style(style.Grow(3), style.MinWidth(280)).Children(func() {
					skeletonCard("", 4, tr("common.loading.primary_content"))
				})
				ui.Column().Key("ov-skel-sides").Style(style.Grow(2), style.MinWidth(240), style.Gap(t.Space.Rel.Tight)).Children(func() {
					for i := range 2 {
						ui.Box().Key("ov-skel-" + string(rune('0'+i))).Style(style.Width(style.Fill)).Children(func() {
							skeletonCard("", 2, tr("common.loading.detail_content"))
						})
					}
				})
			})
		}, func() {
			skeletonCard("", 4, tr("common.loading.primary_content"))
			for i := range 2 {
				ui.Box().Key("ov-skel-" + string(rune('0'+i))).Style(style.Width(style.Fill)).Children(func() {
					skeletonCard("", 2, tr("common.loading.detail_content"))
				})
			}
		})
	case "services":
		ui.Box().Style(
			style.Width(style.Fill),
			style.Columns(func() style.TrackList {
				cols := gridColumnsForWidth(estimatedContentWidth(), 158, tokens().Space.Rel.Group, 3)
				return style.Repeat(cols, style.Fr(1))
			}),
			style.Gap(t.Space.Rel.Group),
		).Children(func() {
			for range 3 {
				skeletonCard("", 2, tr("common.loading.primary_content"))
			}
		})
		skeletonCard("", 4, tr("common.loading.detail_content"))
	case "models":
		cols := modelCardGridColumns(4)
		ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
			for range cols * 2 {
				skeletonCard("", 3, tr("common.loading.primary_content"))
			}
		})
	default:
		skeletonCard("", 4, tr("common.loading.primary_content"))
		skeletonCard("", 5, tr("common.loading.detail_content"))
	}
}

func detailLoadingSkeleton() {
	skeletonCard(tr("common.loading.task_summary_title"), 4, tr("common.loading.task_summary_label"))
	skeletonCard(tr("common.loading.live_progress_title"), 6, tr("common.loading.case_progress_label"))
	skeletonCard(tr("common.loading.resource_chart_title"), 5, tr("common.loading.resource_samples_label"))
}

func (s *viewState) currentClock() time.Time {
	c := ui.Current()
	return c.Now()
}

type elapsedClockState struct {
	tick    *ui.Signal[uint64]
	cancel  func()
	nextDue time.Time
}

func (s *viewState) formatTaskElapsed(startedAt string) string {
	c := ui.Current()
	raw := strings.TrimSpace(startedAt)
	if raw == "" {
		return ""
	}
	started, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return ""
	}
	now := s.currentClock()
	elapsed := max(time.Duration(0), now.Sub(started))
	if c != nil {
		if clk := pageWindowState("pages.elapsed_clock", func() elapsedClockState {
			return elapsedClockState{tick: ui.NewSignal(uint64(0)).OwnedWrite()}
		}); clk != nil {
			if clk.tick != nil {
				_ = clk.tick.Get()
			}
			wait := max(time.Millisecond, time.Second-(elapsed%time.Second))
			due := now.Add(wait)
			if clk.cancel == nil || clk.nextDue.IsZero() || due.Before(clk.nextDue) {
				if clk.cancel != nil {
					clk.cancel()
				}
				clk.nextDue = due
				tick := clk.tick
				clk.cancel = c.After(wait, func() {
					clk.cancel = nil
					clk.nextDue = time.Time{}
					if tick != nil {
						tick.Set(tick.Peek() + 1)
					}
					s.notify()
				})
			}
		}
	}
	return trf("common.elapsed.running", "duration", formatElapsedDurationFor(contextLocale(), elapsed))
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
