package pages

import (
	"strings"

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

func compactNotice(c *ui.Context, kind stateKind, message string) {
	noticeBanner(c, noticeBannerOptions{Kind: kind, Size: bannerCompact, Message: message})
}

func compactNoticeReveal(c *ui.Context, key string, show bool, gap float32, kind stateKind, message string) {
	collapseReveal(c, key, show, gap, func() {
		noticeBanner(c, noticeBannerOptions{Key: key + "-notice", Kind: kind, Size: bannerCompact, Message: message, NoTransition: true})
	})
}

func compactListRowCard(c *ui.Context, key string, build func(iconR float32) listRowOptions, extra func(rowR float32)) {
	t := tokens(c)
	cardEl, rowR := compactCard(c, ui.Column(c.Key(key)).FillWidth(), t.Space.Inset.ControlY)
	iconR := concentricRadius(rowR, t.Space.Rel.Tight)
	cardEl.Children(func() {
		opts := build(iconR)
		opts.Radius = rowR
		opts.BoldTitle = true
		listRow(c, opts)
		if extra != nil {
			extra(rowR)
		}
	})
}

func (s *viewState) copyToClipboard(c *ui.Context, text, copiedMsg, failedMsg string, onCopied func()) {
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
		}
		s.enqueueStatusToast(copiedMsg)
	})
}

func (s *viewState) copyToClipboardKeys(c *ui.Context, text, copiedKey, failedKey string) {
	s.copyToClipboard(c, text, tr(c, copiedKey), tr(c, failedKey), nil)
}

type emptyGuideOptions = emptyStateOptions

func emptyGuideCard(c *ui.Context, opts emptyGuideOptions) { emptyState(c, opts) }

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

func filterableTable(c *ui.Context, opts filterableTableOptions) {
	t := tokens(c)
	ui.Column(c).FillWidth().Gap(t.Space.Rel.Group).Children(func() {
		hasQuery := opts.Query != nil && *opts.Query != ""
		activeFilter := hasQuery || opts.HasActiveFilters
		if opts.Query != nil || opts.Filters != nil || opts.Actions != nil {
			ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				if opts.Query != nil {
					searchQueryBox(c, opts.Query, opts.SearchPlaceholder, 240)
				}
				if opts.Filters != nil {
					opts.Filters()
				}
				if opts.Actions != nil {
					opts.Actions()
				}
				if opts.OnClearFilters != nil {
					outlineIconButton(c, remixicon.X, tr(c, "common.table.clear_filters")).
						Disabled(!activeFilter).OnClick(opts.OnClearFilters)
				}
			})
		}
		ui.Column(c).FillWidth().MinHeight(240).Gap(t.Space.Rel.Group).Transition(sizeHeightTransition(c)).Children(func() {
			switch {
			case opts.TotalCount == 0:
				title := opts.EmptyTitle
				if title == "" {
					title = tr(c, "common.table.empty_title")
				}
				emptyGuideCard(c, emptyGuideOptions{
					Icon:        remixicon.Inbox,
					Title:       title,
					Description: opts.EmptyDescription,
					Surface:     emptySunken,
					Action:      opts.EmptyAction,
				})
			case opts.FilteredCount == 0:
				tableNoMatchEmptyState(c, opts.OnClearFilters)
			default:
				if opts.Table != nil {
					opts.Table()
				}
			}
			lineH := captionLineHeight(c)
			ui.Box(c).FillWidth().MinHeight(lineH).Children(func() {
				if opts.TotalCount > 0 && opts.FilteredCount > 0 {
					summary := trf(c, "common.table.total_count", "count", opts.TotalCount)
					if opts.FilteredCount != opts.TotalCount {
						summary = trf(c, "common.table.filtered_count", "filtered", opts.FilteredCount, "total", opts.TotalCount)
					}
					ui.Text(c, summary).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).FontFeatures("tnum")
				}
			})
		})
	})
}
