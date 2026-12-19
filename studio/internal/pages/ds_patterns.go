package pages

import (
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

func compactNotice(kind stateKind, message string) {
	noticeBanner(noticeBannerOptions{Kind: kind, Size: bannerCompact, Message: message})
}

func compactNoticeReveal(key string, show bool, gap float32, kind stateKind, message string) {
	collapseReveal(key, show, gap, func() {
		noticeBanner(noticeBannerOptions{Key: key + "-notice", Kind: kind, Size: bannerCompact, Message: message, NoTransition: true})
	})
}

func compactListRowCard(key string, build func(iconR float32) listRowOptions, extra func(rowR float32)) {
	compactListRowCardWithSubtitleSignal(key, nil, build, extra)
}

func compactListRowCardWithSubtitleSignal(key string, subtitleSig *ui.Signal[string], build func(iconR float32) listRowOptions, extra func(rowR float32)) {
	t := tokens()
	cardEl, rowR := compactCard(ui.Column().Key(key).Style(style.Width(style.Fill)), t.Space.Inset.ControlY)
	iconR := concentricRadius(rowR, t.Space.Rel.Tight)
	cardEl.Children(func() {
		opts := build(iconR)
		opts.Radius = rowR
		opts.BoldTitle = true
		listRowWithSubtitleSignal(opts, subtitleSig)
		if extra != nil {
			extra(rowR)
		}
	})
}

func listRowWithSubtitleSignal(opts listRowOptions, subtitleSig *ui.Signal[string]) ui.Element {
	if subtitleSig == nil {
		return listRow(opts)
	}
	t := tokens()
	radius := opts.Radius
	if radius <= 0 {
		radius = concentricRadius(t.Radius.Inset, t.Space.Rel.Atomic)
	}
	var bgAttr style.Attr
	switch {
	case opts.Selected:
		bgAttr = style.Background(t.Color.AccentSelection)
	case opts.OnClick != nil:
		bgAttr = style.Hover(style.Background(t.Color.SurfaceHover))
	}
	row := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(radius), bgAttr).Label(opts.Title)
	rowW := containerWidth(row, 0)
	wrapTrailing := opts.Trailing != nil && compactForWidth(rowW, 560)
	if opts.OnClick != nil {
		row.Role(ui.RoleButton).Focusable().OnClick(opts.OnClick)
	}
	var titleEl, subEl ui.Element
	row.Children(func() {
		if opts.Leading != nil {
			opts.Leading()
		}
		ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			titleEl, subEl = renderListRowTextColumnSignal(opts, subtitleSig, wrapTrailing, rowW)
			if opts.Trailing != nil {
				ui.Row().Style(style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(opts.Trailing)
			}
		})
	})
	attachListRowSignalTooltips(row, titleEl, subEl, opts, subtitleSig)
	return row
}

func renderListRowTextColumnSignal(opts listRowOptions, subtitleSig *ui.Signal[string], wrapTrailing bool, rowW float32) (titleEl, subEl ui.Element) {
	t := tokens()
	minTitleW := pick(wrapTrailing, float32(180), float32(140))
	if !opts.BoldTitle && opts.Title != "" {
		boldW := boldStableWidth(opts.Title, t.Type.Body)
		capW := max(minTitleW, rowW*0.55)
		if boldW > minTitleW {
			minTitleW = min(boldW, capW)
		}
	}
	ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(minTitleW), style.MaxWidth(style.Percent(100)), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		titleAttrs := []style.Attr{style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)}
		if opts.Selected || opts.BoldTitle {
			titleAttrs = append(titleAttrs, style.FontWeight(style.Bold))
		}
		titleEl = ui.Text(opts.Title).Style(titleAttrs...)
		if opts.MiddleTruncate {
			titleEl.TruncateMiddle()
		}
		subEl = ui.Textf("%s", subtitleSig).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true))
		if opts.MiddleTruncate {
			subEl.TruncateMiddle()
		}
	})
	return titleEl, subEl
}

func attachListRowSignalTooltips(row, titleEl, subEl ui.Element, opts listRowOptions, subtitleSig *ui.Signal[string]) {
	t := tokens()
	titleWeight := 400
	if opts.Selected || opts.BoldTitle {
		titleWeight = 700
	}
	if opts.OnClick != nil {
		var titleCut, subCut ui.Reader[bool]
		if titleEl.Valid() {
			titleCut = titleEl.Truncated()
		}
		if subEl.Valid() {
			subCut = subEl.Truncated()
		}
		ui.Dynamic(func() {
			var tips []string
			if titleCut != nil && titleCut.Get() {
				tips = append(tips, opts.Title)
			}
			if subCut != nil && subCut.Get() {
				if sub := subtitleSig.Peek(); sub != "" {
					tips = append(tips, sub)
				}
			}
			if len(tips) > 0 {
				studioTooltip(row, strings.Join(tips, "\n"))
			}
		})
		return
	}
	studioTooltipIfTruncated(titleEl, opts.Title, opts.Title, t.Type.Body, titleWeight >= 700)
	if initial := subtitleSig.Peek(); initial != "" {
		studioTooltipIfTruncated(subEl, initial, initial, t.Type.Caption, false)
	}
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
	t := tokens()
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
