package pages

import (
	"fmt"
	"inferyard/studio/internal/design"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type lbFilterPopoverState struct{ open *ui.Signal[bool] }

func leaderboardFilterPopoverSignal() *ui.Signal[bool] {
	st := pageWindowState("lb-filters-popover", func() lbFilterPopoverState {
		return lbFilterPopoverState{open: ui.NewSignal(false)}
	})
	if st != nil && st.open != nil {
		return st.open
	}
	return ui.NewSignal(false)
}

func leaderboardSecondaryFilterCount(f leaderboardFilters) int {
	n := 0
	if f.Hardware != "" {
		n++
	}
	if f.Engine != "" {
		n++
	}
	if f.Quant != "" {
		n++
	}
	if f.Reasoning != "" && f.Reasoning != leaderboardReasonAll {
		n++
	}
	if f.GroupBy != "" && f.GroupBy != leaderboardGroupAuto {
		n++
	}
	return n
}

func (s *viewState) renderLeaderboardFilterBar(lb *leaderboardUIState, opts leaderboardFilterOptions) {
	t := tokens()
	resetPage := func() { lb.page = 0 }
	openSig := leaderboardFilterPopoverSignal()
	secondaryCount := leaderboardSecondaryFilterCount(lb.filters)

	ui.Column().Key("leaderboard-filter-bar").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			bindSignal(&lb.filters.Query, true, func(string) { lb.page = 0 })
			searchQueryBox(&lb.filters.Query, tr("community.leaderboard.search_placeholder"), 240).
				Key("lb-search").
				Style(style.Grow(1), style.MinWidth(180))
			suiteDraft := bindSettingDraft(lb.filters.Suite, func(v string) {
				lb.filters.Suite = v
				if !isOSOpsSuite(v) && isLeaderboardOSSortKey(lb.filters.SortKey) {
					lb.filters.SortKey = leaderboardSortPassRate
					lb.filters.SortAsc = false
				}
				lb.page = 0
			})
			renderLeaderboardSelect("lb-suite", tr("community.leaderboard.filter.suite"), suiteDraft,
				tr("community.leaderboard.filter.all_suites"), opts.Suites, nil, 132)
			renderLeaderboardSortControls(&lb.filters.SortKey, &lb.filters.SortAsc, isOSOpsSuite(lb.filters.Suite), resetPage)
			trigger := renderLeaderboardFiltersTrigger(secondaryCount, openSig)
			s.renderLeaderboardFiltersPopover(trigger, openSig, lb, opts)
		})
		cardDivider()
	})
}

func renderLeaderboardFiltersTrigger(activeCount int, openSig *ui.Signal[bool]) ui.Element {
	c := ui.Current()
	m := tactileButtonMetricsFor(sizeMD)
	b := styleButtonSize(design.Button("", design.ButtonSecondary), sizeMD).
		Key("lb-filters-btn").Label(tr("common.filters")).Expanded(openSig)
	fg, _, _, _ := applyTactileButtonMaterial(b, tactileSecondaryTokens(c.Theme().Dark), m)
	applyButtonOpticalPaddingWithMetrics(b, m, buttonIconLeading)
	b.Children(func() {
		hCenter(m.IconGap, func() {
			remixicon.Icon(remixicon.SlidersHorizontal, m.IconSize, fg, b)
			ui.Text(tr("common.filters")).Style(style.FontSize(m.LabelSize), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
			if activeCount > 0 {
				smBadge(fmt.Sprintf("%d", activeCount), stateActive, badgeSoft)
			}
		})
	}).OnClick(func() {
		openSig.Set(!openSig.Peek())
	})
	return b
}

func (s *viewState) renderLeaderboardFiltersPopover(anchor ui.Element, openSig *ui.Signal[bool], lb *leaderboardUIState, opts leaderboardFilterOptions) {
	t := tokens()
	const popW = float32(312)
	studioPopoverSig(anchor, openSig, popoverMotion{kind: motionMenu, width: popW}, func(panel ui.Element) {
		panel.Key("lb-filters-popover").Label(tr("common.filters")).Style(style.Width(popW), style.MaxWidth(style.Percent(100)))
		popoverBody(panel, func() {
			vStack(t.Space.Rel.Group, func() {
				renderPopoverField := func(label string, build func()) {
					vStack(t.Space.Rel.Atomic, func() {
						secondaryCaption(label)
						build()
					})
				}
				renderPopoverField(tr("community.leaderboard.filter.hardware"), func() {
					hwDraft := bindSettingDraft(lb.filters.Hardware, func(v string) { lb.filters.Hardware = v; lb.page = 0 })
					renderLeaderboardSelect("lb-hw", tr("community.leaderboard.filter.hardware"), hwDraft,
						tr("community.leaderboard.filter.all_hardware"), opts.Hardwares, opts.HWLabels, 0)
				})
				renderPopoverField(tr("community.leaderboard.filter.engine"), func() {
					engDraft := bindSettingDraft(lb.filters.Engine, func(v string) { lb.filters.Engine = v; lb.page = 0 })
					renderLeaderboardSelect("lb-engine", tr("community.leaderboard.filter.engine"), engDraft,
						tr("community.leaderboard.filter.all_engines"), opts.Engines, nil, 0)
				})
				renderPopoverField(tr("community.leaderboard.filter.quant"), func() {
					quantDraft := bindSettingDraft(lb.filters.Quant, func(v string) { lb.filters.Quant = v; lb.page = 0 })
					renderLeaderboardSelect("lb-quant", tr("community.leaderboard.filter.quant"), quantDraft,
						tr("community.leaderboard.filter.all_quants"), opts.Quants, nil, 0)
				})
				renderPopoverField(tr("community.leaderboard.filter.reasoning"), func() {
					reasoningDraft := bindSettingDraft(lb.filters.Reasoning, func(v string) { lb.filters.Reasoning = v; lb.page = 0 })
					segmentedControl(tr("community.leaderboard.filter.reasoning"), reasoningDraft, []design.NativeSelectOption[string]{
						{Value: leaderboardReasonAll, Label: tr("community.leaderboard.reasoning.all")},
						{Value: leaderboardReasonOn, Label: tr("community.leaderboard.reasoning.on")},
						{Value: leaderboardReasonOff, Label: tr("community.leaderboard.reasoning.off")},
					}).Key("lb-reasoning")
				})
				renderPopoverField(tr("community.leaderboard.filter.group"), func() {
					groupDraft := bindSettingDraft(lb.filters.GroupBy, func(v string) { lb.filters.GroupBy = v; lb.page = 0 })
					renderLeaderboardGroupSelect(groupDraft, 0)
				})
				cardDivider()
				ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
					inlineButton(design.ButtonGhost, tr("community.leaderboard.filter.reset")).
						Disabled(!lb.filters.hasActiveFilters() && lb.filters.GroupBy == leaderboardGroupAuto).
						OnClick(func() {
							lb.filters = defaultLeaderboardFilters()
							lb.page = 0
							openSig.Set(false)
							s.notify()
						})
				})
			})
		})
	}, ui.Placement{Side: ui.SideBottom, Align: style.End, EdgeMargin: t.Space.Rel.Group})
}

func renderLeaderboardSelect(key, name string, selected *string, allLabel string, values []string, labels map[string]string, width float32) {
	options := make([]richSelectOption[string], 0, len(values)+1)
	options = append(options, richSelectOption[string]{Value: "", Label: allLabel, Display: allLabel})
	for _, v := range values {
		lbl := v
		if labels != nil && labels[v] != "" {
			lbl = labels[v]
		}
		options = append(options, richSelectOption[string]{Value: v, Label: lbl, Display: lbl})
	}
	wrapAttrs := []style.Attr{style.MinWidth(0)}
	if width > 0 {
		wrapAttrs = append(wrapAttrs, style.Width(width), style.NoShrink(true))
	} else {
		wrapAttrs = append(wrapAttrs, style.Width(style.Fill))
	}
	ui.Box().Key(key + "-wrap").Style(wrapAttrs...).Children(func() {
		renderStudioSelect(studioSelectSpec[string]{
			Key: key, Name: name, Selected: selected, Options: options, MinPopupW: max(width, 190),
		})
	})
}

func renderLeaderboardGroupSelect(selected *string, width float32) {
	options := []richSelectOption[string]{
		{Value: leaderboardGroupAuto, Label: tr("community.leaderboard.group.auto")},
		{Value: leaderboardGroupModel, Label: tr("community.leaderboard.group.model")},
		{Value: leaderboardGroupHardware, Label: tr("community.leaderboard.group.hardware")},
		{Value: leaderboardGroupEngine, Label: tr("community.leaderboard.group.engine")},
		{Value: leaderboardGroupQuant, Label: tr("community.leaderboard.group.quant")},
		{Value: leaderboardGroupNone, Label: tr("community.leaderboard.group.none")},
	}
	wrapAttrs := []style.Attr{style.MinWidth(0)}
	if width > 0 {
		wrapAttrs = append(wrapAttrs, style.Width(width), style.NoShrink(true))
	} else {
		wrapAttrs = append(wrapAttrs, style.Width(style.Fill))
	}
	ui.Box().Key("lb-group-wrap").Style(wrapAttrs...).Children(func() {
		renderStudioSelect(studioSelectSpec[string]{
			Key: "lb-group", Name: tr("community.leaderboard.filter.group"), Selected: selected, Options: options, MinPopupW: 168,
		})
	})
}

func renderLeaderboardSortControls(sortKey *string, sortAsc *bool, showOSSorts bool, onChanged func()) {
	options := []richSelectOption[string]{
		{Value: leaderboardSortPassRate, Label: tr("community.leaderboard.sort.pass_rate")},
	}
	if showOSSorts {
		options = append(options,
			richSelectOption[string]{Value: leaderboardSortOSWindows, Label: tr("community.leaderboard.sort.os_windows")},
			richSelectOption[string]{Value: leaderboardSortOSLinux, Label: tr("community.leaderboard.sort.os_linux")},
			richSelectOption[string]{Value: leaderboardSortOSMacOS, Label: tr("community.leaderboard.sort.os_macos")},
		)
	}
	options = append(options,
		richSelectOption[string]{Value: leaderboardSortSpeed, Label: tr("community.leaderboard.sort.speed")},
		richSelectOption[string]{Value: leaderboardSortMemory, Label: tr("community.leaderboard.sort.memory")},
		richSelectOption[string]{Value: leaderboardSortLatency, Label: tr("community.leaderboard.sort.latency")},
		richSelectOption[string]{Value: leaderboardSortDate, Label: tr("community.leaderboard.sort.date")},
	)
	sortDraft := bindSettingDraft(*sortKey, func(next string) {
		if next == *sortKey {
			return
		}
		*sortKey = next
		*sortAsc = next == leaderboardSortMemory || next == leaderboardSortLatency
		if onChanged != nil {
			onChanged()
		}
	})
	ui.Box().Key("lb-sort-wrap").Style(style.Width(132), style.NoShrink(true)).Children(func() {
		renderStudioSelect(studioSelectSpec[string]{
			Key: "lb-sort", Name: tr("community.leaderboard.filter.sort"), Selected: sortDraft, Options: options, MinPopupW: 168,
		})
	})
	dirLabel := tr(pick(*sortAsc, "community.leaderboard.sort.asc", "community.leaderboard.sort.desc"))
	dirIcon := pick(*sortAsc, remixicon.ArrowUp, remixicon.ChevronDown)
	outlineIconButton(dirIcon, dirLabel).Key("lb-sort-dir").OnClick(func() {
		*sortAsc = !*sortAsc
		if onChanged != nil {
			onChanged()
		}
		notifyActiveView()
	})
}
