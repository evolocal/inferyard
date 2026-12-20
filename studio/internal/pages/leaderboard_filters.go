package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"math"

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
	t := design.TokensOf()
	resetPage := func() { lb.page = 0 }
	openSig := leaderboardFilterPopoverSignal()
	secondaryCount := leaderboardSecondaryFilterCount(lb.filters)

	ui.Column().Key("leaderboard-filter-bar").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			bindSignal(&lb.filters.Query, true, func(string) { lb.page = 0 })
			searchQueryBox(&lb.filters.Query, tr("community.leaderboard.search_placeholder"), 240).
				Key("lb-search").
				Style(style.Grow(1), style.MinWidth(180))
			bindSignal(&lb.filters.Suite, false, func(v string) {
				if !isOSOpsSuite(v) && isLeaderboardOSSortKey(lb.filters.SortKey) {
					lb.filters.SortKey = leaderboardSortPassRate
					lb.filters.SortAsc = false
				}
				lb.page = 0
			})
			allSuitesLabel := tr("community.leaderboard.filter.all_suites")
			suiteLabels := make([]string, 0, len(opts.Suites)+1)
			suiteLabels = append(suiteLabels, allSuitesLabel)
			suiteLabels = append(suiteLabels, opts.Suites...)
			renderLeaderboardSelect("lb-suite", tr("community.leaderboard.filter.suite"), &lb.filters.Suite,
				allSuitesLabel, opts.Suites, nil, leaderboardToolbarSelectWidth(132, suiteLabels...))
			renderLeaderboardSortControls(&lb.filters.SortKey, &lb.filters.SortAsc, isOSOpsSuite(lb.filters.Suite), resetPage)
			trigger := renderLeaderboardFiltersTrigger(secondaryCount, openSig)
			s.renderLeaderboardFiltersPopover(trigger, openSig, lb, opts)
		})
		cardDivider()
	})
}

func leaderboardToolbarSelectWidth(minW float32, labels ...string) float32 {
	t := design.TokensOf()
	chrome := t.Space.Inset.ControlX + t.Space.Scale.S7 + 6
	w := minW
	for _, lbl := range labels {
		if measured := float32(math.Ceil(float64(cachedMeasureTextWidth(lbl, t.Type.Body, 400, false)))) + chrome; measured > w {
			w = measured
		}
	}
	return min(float32(220), w)
}

func renderLeaderboardFiltersTrigger(activeCount int, openSig *ui.Signal[bool]) ui.Element {
	c := ui.Current()
	m := design.TactileButtonMetricsFor(design.SizeLG)
	b := styleButtonSize(design.Button("", design.ButtonSecondary), design.SizeLG).
		Key("lb-filters-btn").Label(tr("common.filters")).Expanded(openSig).
		Style(style.AlignSelf(style.Center))
	fg, _, _, _ := applyTactileButtonMaterial(b, design.TactileSecondaryTokens(c.Theme().Dark), m)
	applyButtonOpticalPaddingWithMetrics(b, m, buttonIconLeading)
	b.Children(func() {
		hCenter(m.IconGap, func() {
			design.Icon(remixicon.SlidersHorizontal).Style(style.Width(m.IconSize), style.Height(m.IconSize), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
			ui.Text(tr("common.filters")).Style(style.FontSize(m.LabelSize), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
			if activeCount > 0 {
				smBadge(fmt.Sprintf("%d", activeCount), design.StateActive, badgeSoft)
			}
		})
	}).OnClick(func() {
		openSig.Set(!openSig.Peek())
	})
	return b
}

func (s *viewState) renderLeaderboardFiltersPopover(anchor ui.Element, openSig *ui.Signal[bool], lb *leaderboardUIState, opts leaderboardFilterOptions) {
	t := design.TokensOf()
	const popW = float32(312)
	studioPopoverSig(anchor, openSig, popoverMotion{kind: design.MotionMenu, width: popW}, func(panel ui.Element) {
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
					bindSignal(&lb.filters.Hardware, false, func(string) { lb.page = 0 })
					renderLeaderboardSelect("lb-hw", tr("community.leaderboard.filter.hardware"), &lb.filters.Hardware,
						tr("community.leaderboard.filter.all_hardware"), opts.Hardwares, opts.HWLabels, 0)
				})
				renderPopoverField(tr("community.leaderboard.filter.engine"), func() {
					bindSignal(&lb.filters.Engine, false, func(string) { lb.page = 0 })
					renderLeaderboardSelect("lb-engine", tr("community.leaderboard.filter.engine"), &lb.filters.Engine,
						tr("community.leaderboard.filter.all_engines"), opts.Engines, nil, 0)
				})
				renderPopoverField(tr("community.leaderboard.filter.quant"), func() {
					bindSignal(&lb.filters.Quant, false, func(string) { lb.page = 0 })
					renderLeaderboardSelect("lb-quant", tr("community.leaderboard.filter.quant"), &lb.filters.Quant,
						tr("community.leaderboard.filter.all_quants"), opts.Quants, nil, 0)
				})
				renderPopoverField(tr("community.leaderboard.filter.reasoning"), func() {
					bindSignal(&lb.filters.Reasoning, false, func(string) { lb.page = 0 })
					segmentedControl(tr("community.leaderboard.filter.reasoning"), &lb.filters.Reasoning, []design.NativeSelectOption[string]{
						{Value: leaderboardReasonAll, Label: tr("community.leaderboard.reasoning.all")},
						{Value: leaderboardReasonOn, Label: tr("community.leaderboard.reasoning.on")},
						{Value: leaderboardReasonOff, Label: tr("community.leaderboard.reasoning.off")},
					}).Key("lb-reasoning")
				})
				renderPopoverField(tr("community.leaderboard.filter.group"), func() {
					bindSignal(&lb.filters.GroupBy, false, func(string) { lb.page = 0 })
					renderLeaderboardGroupSelect(&lb.filters.GroupBy, 0)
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
	bindSignal(sortKey, false, func(next string) {
		*sortAsc = next == leaderboardSortMemory || next == leaderboardSortLatency
		if onChanged != nil {
			onChanged()
		}
	})
	sortLabels := make([]string, len(options))
	for i, opt := range options {
		sortLabels[i] = opt.Label
	}
	sortW := leaderboardToolbarSelectWidth(132, sortLabels...)
	ui.Box().Key("lb-sort-wrap").Style(style.Width(sortW), style.NoShrink(true)).Children(func() {
		renderStudioSelect(studioSelectSpec[string]{
			Key: "lb-sort", Name: tr("community.leaderboard.filter.sort"), Selected: sortKey, Options: options, MinPopupW: max(sortW, 168),
		})
	})
	dirLabel := tr(pick(*sortAsc, "community.leaderboard.sort.asc", "community.leaderboard.sort.desc"))
	dirIcon := pick(*sortAsc, remixicon.ArrowUp, remixicon.ArrowDown)
	m := design.TactileButtonMetricsFor(design.SizeLG)
	dirBtn := ui.ButtonBase().Key("lb-sort-dir").Label(dirLabel).Style(
		style.Width(m.Height), style.Height(m.Height), style.NoShrink(true),
		style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center),
	)
	design.Tooltip(dirBtn, dirLabel)
	fg, _, _, _ := applyTactileButtonMaterial(dirBtn, neutralTactileIconFace(), m)
	dirBtn.Children(func() {
		design.Icon(dirIcon).Style(style.Width(m.IconSize), style.Height(m.IconSize), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
	}).OnClick(func() {
		*sortAsc = !*sortAsc
		if onChanged != nil {
			onChanged()
		}
		notifyActiveView()
	})
}

type leaderboardTableLayout struct {
	compact, osOpsCols, hasToggle                         bool
	padX, colGap, passW, osW, speedW, memW, latW, toggleW float32
}

func hasExpandableLeaderboardGroup(groups []leaderboardGroup) bool {
	for _, g := range groups {
		if len(g.Rest) > 0 {
			return true
		}
	}
	return false
}

func computeLeaderboardTableLayout(containerW float32, osOpsCols, hasToggle bool) leaderboardTableLayout {
	t, rem := design.TokensOf(), currentTheme().Rem(1)
	padX, colGap := t.Card.Padding, t.Space.Rel.Tight
	colW := func(minW, mult float32) float32 { return max(minW, float32(math.Round(float64(rem*mult)))) }
	hdrW := func(key string) float32 { return tabularSampleWidth(tr(key), t.Type.ShellLabel, 600) }
	cellW := func(sample string) float32 { return tabularSampleWidth(sample, t.Type.Caption, 600) + 4 }
	osW := max(colW(88, 7.0), cellW("10/10 · 100%"))
	for _, p := range canonicalOSOpsPlatforms {
		osW = max(osW, hdrW(p.LabelKey))
	}
	var toggleW float32
	if hasToggle {
		sm := design.TactileButtonMetricsFor(design.SizeSM)
		chrome := tactileButtonHorizontalChrome(design.ButtonGhost, sm) + 2
		expW := float32(math.Ceil(float64(cachedMeasureTextWidth(trf("community.leaderboard.group.expand", "count", 99), sm.LabelSize, 600, false)))) + chrome
		colLblW := float32(math.Ceil(float64(cachedMeasureTextWidth(tr("community.leaderboard.group.collapse"), sm.LabelSize, 600, false)))) + chrome
		toggleW = max(colW(80, 6.4), max(expW, colLblW))
	}
	lay := leaderboardTableLayout{
		osOpsCols: osOpsCols, hasToggle: hasToggle, padX: padX, colGap: colGap,
		passW:   max(colW(112, 9.0), max(hdrW("community.leaderboard.col.pass_rate"), cellW("100.0% (120/120)"))),
		osW:     osW,
		speedW:  max(colW(126, 10.0), max(hdrW("community.leaderboard.col.speed"), cellW("152.4 tok/s (148-156)"))),
		memW:    max(colW(78, 6.2), max(hdrW("community.leaderboard.col.memory"), cellW("128.4 GiB"))),
		latW:    max(colW(72, 5.8), max(hdrW("community.leaderboard.col.latency"), cellW("123.45 s"))),
		toggleW: toggleW,
	}
	fixedW := lay.passW + lay.speedW + lay.memW + lay.latW + 4*colGap
	if osOpsCols {
		fixedW += 3 * (lay.osW + colGap)
	}
	if hasToggle {
		fixedW += lay.toggleW + colGap
	}
	if containerW <= 0 {
		containerW = estimatedContentWidth()
	}
	availW := max(float32(0), containerW-2*padX)
	lay.compact = availW > 0 && availW-fixedW < 230
	return lay
}
