package pages

import (
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func apiErrorSummary(e *core.ApiError) string {
	headline, extraLines := resolveErrorBannerCopy(e)
	parts := make([]string, 0, 1+len(extraLines))
	if headline != "" {
		parts = append(parts, headline)
	}
	return strings.Join(append(parts, extraLines...), " · ")
}

func compactNotice(kind design.StateKind, message string) {
	noticeBanner(noticeBannerOptions{Kind: kind, Size: bannerCompact, Message: message})
}

func compactNoticeReveal(key string, show bool, gap float32, kind design.StateKind, message string) {
	collapseReveal(key, show, gap, func() {
		noticeBanner(noticeBannerOptions{Key: key + "-notice", Kind: kind, Size: bannerCompact, Message: message, NoTransition: true})
	})
}

func compactListRowCard(key string, build func(iconR float32) listRowOptions, extra func(rowR float32)) {
	t := design.TokensOf()
	cardEl, rowR := compactCard(ui.Column().Key(key).Style(style.Width(style.Fill)), t.Space.Inset.ControlY)
	iconR := design.ConcentricRadius(rowR, t.Space.Rel.Tight)
	cardEl.Children(func() {
		opts := build(iconR)
		opts.Radius = rowR
		opts.BoldTitle = true
		listRow(opts)
		if extra != nil {
			extra(rowR)
		}
	})
}

func (s *viewState) copyToClipboard(text, copiedMsg, failedMsg string, onCopied func()) {
	c := ui.Current()
	if strings.TrimSpace(text) == "" {
		return
	}
	c.WriteClipboardThen(text, func(err error) {
		if err != nil {
			s.enqueueErrorToast(failedMsg)
			return
		}
		if onCopied != nil {
			onCopied()
			s.notify()
		}
		s.enqueueStatusToast(copiedMsg)
	})
}

func (s *viewState) copyToClipboardKeys(text, copiedKey, failedKey string) {
	s.copyToClipboard(text, tr(copiedKey), tr(failedKey), nil)
}

type emptyGuideOptions = emptyStateOptions

func emptyGuideCard(opts emptyGuideOptions) { emptyState(opts) }

type kpiItem struct {
	Label  string
	Value  string
	Detail string
	Note   string
}

type filterableTableOptions struct {
	SearchPlaceholder string
	Query             *string
	Filters           func()
	Actions           func()
	HasActiveFilters  bool
	OnClearFilters    func()
	TotalCount        int
	FilteredCount     int
	EmptyTitle        string
	EmptyDescription  string
	EmptyAction       func()
	Table             func()
}

func filterableTable(opts filterableTableOptions) {
	t := design.TokensOf()
	var onClear func()
	if opts.OnClearFilters != nil {
		onClear = func() {
			opts.OnClearFilters()
			notifyActiveView()
		}
	}
	ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group)).Children(func() {
		hasQuery := opts.Query != nil && *opts.Query != ""
		activeFilter := hasQuery || opts.HasActiveFilters
		if opts.Query != nil || opts.Filters != nil || opts.Actions != nil {
			ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				if opts.Query != nil {
					searchQueryBox(opts.Query, opts.SearchPlaceholder, 240)
				}
				if opts.Filters != nil {
					opts.Filters()
				}
				if opts.Actions != nil {
					opts.Actions()
				}
				if onClear != nil {
					outlineIconButton(remixicon.X, tr("common.table.clear_filters")).
						Disabled(!activeFilter).OnClick(onClear)
				}
			})
		}
		ui.Column().Style(style.Width(style.Fill), style.MinHeight(240), style.Gap(t.Space.Rel.Group), sizeHeightTransition()).Children(func() {
			switch {
			case opts.TotalCount == 0:
				title := opts.EmptyTitle
				if title == "" {
					title = tr("common.table.empty_title")
				}
				emptyGuideCard(emptyGuideOptions{
					Icon:        remixicon.Inbox,
					Title:       title,
					Description: opts.EmptyDescription,
					Surface:     emptySunken,
					Action:      opts.EmptyAction,
				})
			case opts.FilteredCount == 0:
				tableNoMatchEmptyState(onClear)
			default:
				if opts.Table != nil {
					opts.Table()
				}
			}
			lineH := captionLineHeight()
			ui.Box().Style(style.Width(style.Fill), style.MinHeight(lineH)).Children(func() {
				if opts.TotalCount > 0 && opts.FilteredCount > 0 {
					summary := trf("common.table.total_count", "count", opts.TotalCount)
					if opts.FilteredCount != opts.TotalCount {
						summary = trf("common.table.filtered_count", "filtered", opts.FilteredCount, "total", opts.TotalCount)
					}
					ui.Text(summary).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.FontFeatures("tnum"))
				}
			})
		})
	})
}
