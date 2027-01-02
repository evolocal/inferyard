package pages

import (
	"cmp"
	"math"
	"slices"
	"strings"

	st "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func lbSearch(k, phK string, q *string, w float32, p *int) ui.Element {
	bindSignal(q, false, func(string) { emitIf(p != nil, func() { *p = 0 }) })
	return searchQueryBox(q, tr(phK), w).Key(k).Style(st.Grow(1), st.MinWidth(180))
}

func (s *viewState) leaderboardLocalHardwareCandidates() []string {
	snap, err := parseDeviceSnapshot(s.device.Snapshot)
	if err != nil || snap == nil {
		return nil
	}
	hw, missing := snap.object("hardware"), tr("common.unknown")
	cpu := deviceMeasurementFor(hw, "cpu_model", false)
	if cpu == missing {
		cpu = ""
	}
	var out []string
	add := func(raw string) {
		if k := community.NormalizeHardwareClass(raw); k != "" && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	if memBytes, ok := sweepDeviceBytes(hw["memory_total_bytes"]); ok && memBytes > 0 && cpu != "" {
		gb := int(math.Round(float64(memBytes) / float64(1<<30)))
		add(lbFmt("%s %dGB", cpu, gb))
		add(lbFmt("%s %d GiB", cpu, gb))
	}
	if line := s.benchmarkHardwareLine(); line != "" {
		add(line)
	}
	return out
}

func (s *viewState) renderLeaderboardLocalHardwareStrip(lb *leaderboardUIState, availHW []string) {
	t := lbTok()
	hwLine := s.benchmarkHardwareLine()
	var localHWKey string
	for _, cand := range s.leaderboardLocalHardwareCandidates() {
		if slices.Contains(availHW, cand) {
			localHWKey = cand
			break
		}
	}
	label := tr("community.leaderboard.local_hw_unknown")
	if hwLine != "" {
		label = trf("community.leaderboard.local_hw_label", "hardware", hwLine)
	}
	sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, 0, func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			renderBrandHardwareIcon(hwLine, 14, remixicon.Cpu, t.Color.FgSecondary)
			capTxt(label, pick(hwLine != "", t.Color.FgPrimary, t.Color.FgSecondary), st.FontWeight(pick(hwLine != "", st.Weight(600), st.Weight(400))), st.FontFeatures("tnum"), lbMin0, st.Grow(1))
			emitIf(localHWKey != "", func() {
				active := lb.filters.Hardware == localHWKey
				btnLbl := tr(pick(active, "community.leaderboard.local_hw_filter_active", "community.leaderboard.local_hw_filter"))
				sizedButton(pick(active, design.ButtonSecondary, design.ButtonOutline), design.SizeSM, btnLbl).
					Key("lb-local-hw-filter").
					OnClick(s.lbN(func() {
						if lb.filters.Hardware == localHWKey {
							lb.filters.Hardware = ""
						} else {
							lb.filters.Hardware = localHWKey
						}
						lb.page = 0
					}))
			})
		}).Style(fillMin0)
	}).Key("leaderboard-local-hw-anchor")
}

func lbNormalizeOSOpsSort(f *leaderboardFilters) {
	emitIf(!isOSOpsSuite(f.Suite) && (f.SortKey == leaderboardSortOSWindows || f.SortKey == leaderboardSortOSLinux || f.SortKey == leaderboardSortOSMacOS), func() { f.SortKey, f.SortAsc = leaderboardSortPassRate, false })
}

func communityAggregateRowKey(a community.AggregateEntry) string {
	rsn := strings.ToLower(lbTrim(a.ReasoningMode))
	if rsn == "" {
		rsn = leaderboardReasonOff
	}
	agentID := lbTrim(a.AgentID)
	contextTier := a.ContextTier
	scenarioID := lbTrim(a.ScenarioID)
	if m := a.MedianAgentMetrics; m != nil {
		if agentID == "" {
			agentID = lbTrim(m.AgentID)
		}
		if contextTier <= 0 && m.ContextTier > 0 {
			contextTier = int(m.ContextTier)
		}
		if scenarioID == "" {
			scenarioID = lbTrim(m.ScenarioID)
		}
	}
	return lbFmt(
		"%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%d|%s",
		lbTrim(a.ArtifactID),
		lbTrim(a.HardwareClass),
		lbTrim(a.Engine),
		lbTrim(a.Backend),
		lbTrim(a.Suite),
		lbTrim(a.BundleVersion),
		lbTrim(a.ScorerVersion),
		rsn,
		lbTrim(a.SpeedMetric),
		agentID,
		contextTier,
		scenarioID,
	)
}

func aggregateToLeaderboardRow(a community.AggregateEntry, metaIdx map[string]leaderboardArtifactMeta, hw hardwareIndex) leaderboardRow {
	mm := resolveLeaderboardModelMeta(metaIdx, a.ArtifactID, "", "", "")
	hk, rsn := hw.resolve(a.HardwareClass), pick(strings.EqualFold(a.ReasoningMode, "on"), leaderboardReasonOn, leaderboardReasonOff)
	return leaderboardRow{
		Key:                     "agg|" + communityAggregateRowKey(a),
		ArtifactID:              a.ArtifactID,
		ModelTitle:              mm.Title,
		Quantization:            mm.Quantization,
		Publisher:               mm.Publisher,
		ArtifactPublisher:       mm.ArtifactPublisher,
		BaseModel:               mm.BaseModel,
		SourceURL:               mm.SourceURL,
		HardwareKey:             hk,
		HardwareLabel:           hw.label(hk),
		Engine:                  a.Engine,
		Backend:                 a.Backend,
		Suite:                   a.Suite,
		BundleVersion:           a.BundleVersion,
		ReasoningMode:           rsn,
		PassRate:                a.MedianPassRate,
		MedianCategoryPassRates: a.MedianCategoryPassRates,
		LaunchConfig:            a.RecommendedLaunchConfig,
		AgentID:                 lbTrim(a.AgentID),
		AgentMetrics:            a.MedianAgentMetrics,
		SpeedTPS:                a.MedianTPS,
		SpeedMetric:             a.SpeedMetric,
		SpeedRange:              pick(a.SampleCount > 1 && a.P25TPS != nil && a.P75TPS != nil, lbFmt("%.0f-%.0f", lbPtr(a.P25TPS), lbPtr(a.P75TPS)), ""),
		PeakMemBytes:            a.MedianPeakMemBytes,
		PeakGPUMemBytes:         a.MedianPeakGPUMemBytes,
		LatencyP50Ms:            a.MedianLatencyP50Ms,
		Date:                    a.UpdatedAt,
		SampleCount:             a.SampleCount,
		ContributorCount:        a.ContributorCount,
		ContextTier:             a.ContextTier,
	}
}

func (s *viewState) renderLeaderboardTableTab(lb *leaderboardUIState) {
	s.lbRetryBanner("leaderboard-fetch-error", "community.leaderboard.load_failed", pick(lb.tab != leaderboardTabOfficial, lb.publicError, ""), func() { s.ensureLeaderboardPublicLoaded(true) })
	rawRows := lb.officialRows
	if lb.tab != leaderboardTabOfficial {
		hw := buildHardwareIndex(lb.officialRows, lb.submissions, lb.aggregates)
		if lb.tab == leaderboardTabAggregates {
			rawRows = lbFilterMap(lb.aggregates, func(a community.AggregateEntry) (leaderboardRow, bool) {
				return aggregateToLeaderboardRow(a, lb.metaIdx, hw), a.Suite != community.SVGSuite
			})
		} else {
			rawRows = lbFilterMap(lb.submissions, func(sub community.PublicSubmission) (leaderboardRow, bool) {
				return submissionToLeaderboardRow(sub, lb.metaIdx, hw, false), sub.Suite != community.SVGSuite
			})
		}
	}
	rawRows = filterLeaderboardSecurityRows(rawRows)
	var opts [4][]string
	hwLbl := map[string]string{}
	for _, r := range rawRows {
		for i, v := range [4]string{r.HardwareKey, r.Engine, r.Quantization, r.Suite} {
			emitIf(v != "" && !slices.Contains(opts[i], v), func() { opts[i] = append(opts[i], v); emitIf(i == 0, func() { hwLbl[v] = r.HardwareLabel }) })
		}
	}
	for i := range 4 {
		slices.SortFunc(opts[i], func(a, b string) int {
			return cmp.Compare(pick(i == 0, strings.ToLower(hwLbl[a]), a), pick(i == 0, strings.ToLower(hwLbl[b]), b))
		})
	}
	if lb.tab == leaderboardTabOfficial || lb.publicLoaded {
		for i, p := range [4]*string{&lb.filters.Hardware, &lb.filters.Engine, &lb.filters.Quant, &lb.filters.Suite} {
			emitIf(*p != "" && !slices.Contains(opts[i], *p), func() { *p = "" })
		}
		lbNormalizeOSOpsSort(&lb.filters)
	}
	qSig := bindSignal(&lb.filters.Query, false, func(string) { lb.page = 0 })
	filteredSorted := func(q string) []leaderboardRow {
		f := lb.filters
		f.Query = q
		return sortLeaderboardRows(filterLeaderboardRows(rawRows, f), f.SortKey, f.SortAsc)
	}
	s.renderLeaderboardLocalHardwareStrip(lb, opts[0])
	ui.Dynamic(func() {
		sorted := filteredSorted(qSig.Get())
		models, hws, bestRate, bestSpeed := map[string]struct{}{}, map[string]struct{}{}, -1.0, -1.0
		for _, r := range sorted {
			emitIf(r.ModelTitle != "", func() { models[r.ModelTitle] = struct{}{} })
			emitIf(r.HardwareKey != "", func() { hws[r.HardwareKey] = struct{}{} })
			emitIf(r.PassRate != nil, func() { bestRate = max(bestRate, *r.PassRate) })
			emitIf(r.SpeedTPS != nil, func() { bestSpeed = max(bestSpeed, *r.SpeedTPS) })
		}
		kpiStrip([]kpiStripItem{
			{Icon: remixicon.Box, Label: tr("community.leaderboard.kpi.models"), Value: lbFmt("%d", len(models)), Sub: trf("community.leaderboard.kpi.records_sub", "count", len(sorted))}, {Icon: remixicon.CircleCheck, Label: tr("community.leaderboard.kpi.best_pass"), Value: pick(bestRate >= 0, lbFmt("%.1f%%", bestRate*100), "—")},
			{Icon: remixicon.Gauge, Label: tr("community.leaderboard.kpi.best_speed"), Value: pick(bestSpeed >= 0, lbFmt("%.1f", bestSpeed), "—"), Unit: pick(bestSpeed >= 0, "tok/s", "")}, {Icon: remixicon.Cpu, Label: tr("community.leaderboard.kpi.hardware"), Value: lbFmt("%d", len(hws))},
		})
	})
	s.renderLeaderboardFilterBar(lb, hwLbl, opts, qSig)
	ui.Dynamic(func() {
		q := qSig.Get()
		sorted := filteredSorted(q)
		curFilters := lb.filters
		curFilters.Query = q
		if lb.tab != leaderboardTabOfficial && lb.publicFetching && len(rawRows) == 0 {
			renderCommunityLoadingCard("leaderboard-loading", "community.leaderboard.loading", 4)
		} else if len(sorted) == 0 {
			fe, rLbl, onReset := len(rawRows) > 0 && curFilters.hasActiveFilters(), tr("community.leaderboard.filter.reset"), s.lbN(func() { lb.filters, lb.page = defaultLeaderboardFilters(), 0; qSig.Set("") })
			communityEmptyCard(pick(fe, remixicon.Search, remixicon.Globe), tr(pick(fe, "community.leaderboard.empty.filtered_title", "community.leaderboard.empty.title")), tr(pick(fe, "community.leaderboard.empty.filtered_desc", "community.leaderboard.empty.desc")), pick(fe, func() { outlineButton(rLbl).OnClick(onReset) }, (func())(nil)))
		} else {
			eff := pick(lb.filters.GroupBy == "" || lb.filters.GroupBy == leaderboardGroupAuto, pick(lb.tab == leaderboardTabSubmissions, leaderboardGroupNone, leaderboardGroupModel), lb.filters.GroupBy)
			groups := groupLeaderboardRows(sorted, eff)
			s.renderLeaderboardResultsCard("leaderboard-list", trf("community.leaderboard.results_heading", "rows", len(sorted), "groups", len(groups)), groups, &lb.page, isOSOpsSuite(lb.filters.Suite), eff != leaderboardGroupNone, true)
		}
	})
}

func leaderboardSecondaryFilterCount(f leaderboardFilters) (n int) {
	for _, on := range [6]bool{f.Hardware != "", f.Engine != "", f.Quant != "", f.Reasoning != "" && f.Reasoning != leaderboardReasonAll, f.GroupBy != "" && f.GroupBy != leaderboardGroupAuto, f.IncludeSmoke} {
		n += pick(on, 1, 0)
	}
	return
}

func (s *viewState) renderLeaderboardFilterBar(lb *leaderboardUIState, hwLbl map[string]string, opts [4][]string, qSig *ui.Signal[string]) {
	t, f, rp, openSig := lbTok(), &lb.filters, func(string) { lb.page = 0 }, *pageWindowState("lb-filters-popover", func() *ui.Signal[bool] { return ui.NewSignal(false) })
	rel, fLbl, rLbl := t.Space.Rel, tr("common.filters"), tr("community.leaderboard.filter.reset")
	sel := func(k, l string, v *string, o []richSelectOption[string], autoW bool, minW float32) {
		attrs, name := []st.Attr{fillMin0}, tr(l)
		if autoW {
			w := float32(132)
			for _, x := range o {
				w = max(w, float32(math.Ceil(float64(cachedMeasureTextWidth(x.Label, t.Type.Body, 400, false))))+t.Space.Inset.ControlX+t.Space.Scale.S7+6)
			}
			w = min(220, w)
			attrs, minW = []st.Attr{lbMin0, st.Width(w), lbNoShr}, max(w, minW)
		}
		sp := studioSelectSpec[string]{Key: k, Name: name, Selected: v, Options: o, MinPopupW: minW}
		box := func() { lbBox(func() { renderStudioSelect(sp) }, attrs...).Key(k + "-wrap") }
		lbDo(autoW, box, func() { bindSignal(v, false, rp); vStack(rel.Atomic, func() { secondaryCaption(name); box() }) })
	}
	optsOf := func(allK string, vals []string, m map[string]string) []richSelectOption[string] {
		return append([]richSelectOption[string]{{Label: tr(allK), Display: tr(allK)}}, lbMap(vals, func(v string) richSelectOption[string] {
			return richSelectOption[string]{Value: v, Label: cmp.Or(m[v], v), Display: cmp.Or(m[v], v)}
		})...)
	}
	vStack(rel.Tight, func() {
		toolbarRow(func() {
			lbSearch("lb-search", "community.leaderboard.search_placeholder", &f.Query, 240, &lb.page)
			bindSignal(&f.Suite, false, func(string) { lbNormalizeOSOpsSort(f); lb.page = 0 })
			sel("lb-suite", "community.leaderboard.filter.suite", &f.Suite, optsOf("community.leaderboard.filter.all_suites", opts[3], nil), true, 190)
			sortPairs := lbPush([]string{leaderboardSortPassRate, "community.leaderboard.sort.pass_rate"}, isOSOpsSuite(f.Suite), leaderboardSortOSWindows, "community.leaderboard.sort.os_windows", leaderboardSortOSLinux, "community.leaderboard.sort.os_linux", leaderboardSortOSMacOS, "community.leaderboard.sort.os_macos")
			sortOpts := trSelectOpts(append(sortPairs, leaderboardSortSpeed, "community.leaderboard.sort.speed", leaderboardSortMemory, "community.leaderboard.sort.memory", leaderboardSortLatency, "community.leaderboard.sort.latency", leaderboardSortDate, "community.leaderboard.sort.date")...)
			bindSignal(&f.SortKey, false, func(n string) { f.SortAsc, lb.page = n == leaderboardSortMemory || n == leaderboardSortLatency, 0 })
			sel("lb-sort", "community.leaderboard.filter.sort", &f.SortKey, sortOpts, true, 168)
			m, dirLbl, dirIc := design.TactileButtonMetricsFor(design.SizeLG), tr(pick(f.SortAsc, "community.leaderboard.sort.asc", "community.leaderboard.sort.desc")), pick(f.SortAsc, remixicon.ArrowUp, remixicon.ArrowDown)
			dirBtn := ui.ButtonBase().Key("lb-sort-dir").Label(dirLbl).Style(st.Width(m.Height), st.Height(m.Height), lbNoShr, st.AlignSelf(st.Center), centerXY)
			design.Tooltip(dirBtn, dirLbl)
			dirFg, _, _, _ := applyTactileButtonMaterial(dirBtn, neutralTactileIconFace(), m)
			dirBtn.Children(func() {
				remixicon.IconWithHover(dirIc, m.IconSize, dirFg, neutralTactileIconFace().Hover.Label, dirBtn)
			}).OnClick(s.lbN(func() { f.SortAsc, lb.page = !f.SortAsc, 0 }))
			cnt := leaderboardSecondaryFilterCount(*f)
			var trig ui.Element
			if cnt > 0 {
				trig = sizedButton(lbBSec, design.SizeLG, "").Key("lb-filters-btn").Label(fLbl).Expanded(openSig).Style(st.AlignSelf(st.Center))
				applyButtonOpticalPaddingWithMetrics(trig, m, buttonIconLeading)
				trigTok := design.TactileSecondaryTokens(ui.Current().Theme().Dark)
				if currentPreferences().HighContrast {
					trigTok = design.HighContrastVariantTokens(trigTok)
				}
				fSt := st.Of(st.FontSize(m.LabelSize), st.FontWeight(600), lb1Line)
				trig.Children(func() {
					hCenter(m.IconGap, func() {
						remixicon.IconWithHover(remixicon.SlidersHorizontal, m.IconSize, trigTok.Rest.Label, trigTok.Hover.Label, trig)
						lbT(fLbl, fSt)
						lbSoft(lbFmt("%d", cnt), lbSAct)
					})
				})
			} else {
				trig = sizedIconLabelButton(lbBSec, design.SizeLG, buttonIconLeading, remixicon.SlidersHorizontal, fLbl).Key("lb-filters-btn").Expanded(openSig).Style(st.AlignSelf(st.Center))
			}
			trig.OnClick(func() { openSig.Set(!openSig.Peek()) })
			studioPopoverSig(trig, openSig, popoverMotion{kind: design.MotionMenu, width: 312}, func(panel ui.Element) {
				panel.Key("lb-filters-popover").Label(fLbl).Style(st.Width(312), st.MaxWidth(st.Percent(100)))
				popoverBody(panel, func() {
					vStack(rel.Group, func() {
						sel("lb-hw", "community.leaderboard.filter.hardware", &f.Hardware, optsOf("community.leaderboard.filter.all_hardware", opts[0], hwLbl), false, 190)
						sel("lb-engine", "community.leaderboard.filter.engine", &f.Engine, optsOf("community.leaderboard.filter.all_engines", opts[1], nil), false, 190)
						sel("lb-quant", "community.leaderboard.filter.quant", &f.Quant, optsOf("community.leaderboard.filter.all_quants", opts[2], nil), false, 190)
						rLblF, rOpts := tr("community.leaderboard.filter.reasoning"), trNativeOpts(false, leaderboardReasonAll, "community.leaderboard.reasoning.all", leaderboardReasonOn, "community.leaderboard.reasoning.on", leaderboardReasonOff, "community.leaderboard.reasoning.off")
						bindSignal(&f.Reasoning, false, rp)
						vStack(rel.Atomic, func() { secondaryCaption(rLblF); segmentedControl(rLblF, &f.Reasoning, rOpts).Key("lb-reasoning") })
						sel("lb-group", "community.leaderboard.filter.group", &f.GroupBy, trSelectOpts(leaderboardGroupAuto, "community.leaderboard.group.auto", leaderboardGroupModel, "community.leaderboard.group.model", leaderboardGroupHardware, "community.leaderboard.group.hardware", leaderboardGroupEngine, "community.leaderboard.group.engine", leaderboardGroupQuant, "community.leaderboard.group.quant", leaderboardGroupNone, "community.leaderboard.group.none"), false, 168)
						design.Checkbox(bindSignal(&f.IncludeSmoke, true, func(bool) { lb.page = 0 }), tr("community.leaderboard.filter.include_smoke")).Key("lb-include-smoke")
						cardDivider()
						reset := s.lbN(func() {
							*f, lb.page = defaultLeaderboardFilters(), 0
							emitIf(qSig != nil, func() { qSig.Set("") })
							openSig.Set(false)
						})
						lbEndRow(func() {
							ghostButton(rLbl).Disabled(func() bool {
								cur := *f
								emitIf(qSig != nil, func() { cur.Query = qSig.Get() })
								return !cur.hasActiveFilters() && cur.GroupBy == leaderboardGroupAuto
							}).OnClick(reset)
						})
					})
				})
			}, ui.Placement{Side: ui.SideBottom, Align: st.End, EdgeMargin: rel.Group})
		})
		cardDivider()
	}).Key("leaderboard-filter-bar").Style(lbMin0)
}
