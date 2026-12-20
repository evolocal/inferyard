package pages

import (
	"image"
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
)

func animatedReactiveTester(t *testing.T, s *viewState, w, h float32, fn func()) *ui.Tester {
	t.Helper()
	prevInstant := design.MotionInstant()
	t.Cleanup(func() { design.SetMotionInstant(prevInstant) })
	tt := ui.NewTesterWith(func() {
		c := ui.Current()
		design.SetMotionInstant(false)
		s.updateWindow = func(f func()) { c.Post(f) }
		ui.Themed(studioTheme).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			design.OverlayHost()
			s.reactiveSection(fn)()
		})
	}, w, h, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
	t.Cleanup(tt.Close)
	tt.Frame()
	return tt
}

func settleAnim(tt *ui.Tester, d time.Duration) { tt.Advance(d); tt.Frame() }

func triggerRebuildStep(s *viewState, tt *ui.Tester, mutate func()) {
	s.updateView(mutate)
	tt.Frame()
	tt.Advance(16 * time.Millisecond)
}

func assertNoOwnedWrites(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", w)
	}
}

func accentBarCentroidX(im *image.RGBA, r ui.Rect, accent style.Color) (float32, int) {
	if im == nil {
		return 0, 0
	}
	b := im.Bounds()
	x0, y0 := max(b.Min.X, int(r.X)), max(b.Min.Y, int(r.Y+r.H)-5)
	x1, y1 := min(b.Max.X, int(r.X+r.W)), min(b.Max.Y, int(r.Y+r.H)+2)
	var sumX float64
	var count int
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := im.RGBAAt(x, y)
			dr, dg, db := int(c.R)-int(accent.R), int(c.G)-int(accent.G), int(c.B)-int(accent.B)
			if dr*dr+dg*dg+db*db < 1800 {
				sumX += float64(x)
				count++
			}
		}
	}
	if count == 0 {
		return 0, 0
	}
	return float32(sumX / float64(count)), count
}

func TestControlsRebuildB7LeaderboardSelectStaysOpenAndNoGhostExit(t *testing.T) {
	s := readyState("community")
	lb := s.ensureLeaderboardInited()
	lb.page = 3
	opts := leaderboardFilterOptions{
		Suites: []string{"os-ops", "zh-core"}, Hardwares: []string{"m3-max", "rtx-4090"},
		Engines: []string{"llama-cpp", "mlx-lm"}, Quants: []string{"Q4_K_M", "Q8_0"},
	}
	tt := animatedReactiveTester(t, s, 960, 560, func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(16)).Children(func() { s.renderLeaderboardFilterBar(lb, opts) })
	})
	settleAnim(tt, 400*time.Millisecond)

	click(t, tt, tr("community.leaderboard.filter.suite"))
	settleAnim(tt, 400*time.Millisecond)
	requireFind(t, tt, "zh-core")

	triggerRebuildStep(s, tt, func() { s.refreshing = true })
	requireFind(t, tt, "zh-core")
	if tt.Animating() {
		t.Fatal("lb-suite popup triggered ghost exit or entrance replay on revSig rebuild")
	}
	click(t, tt, "zh-core")
	tt.Frame()
	if lb.filters.Suite != "zh-core" || lb.page != 0 {
		t.Fatalf("after select zh-core: suite=%q page=%d, want zh-core / 0", lb.filters.Suite, lb.page)
	}
	settleAnim(tt, 300*time.Millisecond)

	lb.page = 2
	click(t, tt, tr("community.leaderboard.filter.sort"))
	settleAnim(tt, 400*time.Millisecond)
	memLabel := tr("community.leaderboard.sort.memory")
	requireFind(t, tt, memLabel)

	triggerRebuildStep(s, tt, func() { s.refreshing = false })
	requireFind(t, tt, memLabel)
	if tt.Animating() {
		t.Fatal("lb-sort popup triggered ghost exit or entrance replay on revSig rebuild")
	}
	click(t, tt, memLabel)
	settleAnim(tt, 300*time.Millisecond)
	if lb.filters.SortKey != leaderboardSortMemory || !lb.filters.SortAsc || lb.page != 0 {
		t.Fatalf("after memory sort: key=%q asc=%t page=%d", lb.filters.SortKey, lb.filters.SortAsc, lb.page)
	}
	assertNoOwnedWrites(t, tt)
}

func TestControlsRebuildB8SearchableSelectPreservesQueryAndOpenAcrossRebuild(t *testing.T) {
	s := readyState("dashboard")
	selected := ""
	options := []string{"101 · llama-server", "202 · vllm-serve", "303 · mlx-lm"}
	tt := animatedReactiveTester(t, s, 640, 420, func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(16)).Children(func() {
			searchableSelectField(&selected, searchableSelectSpec{
				Name: "Manual Process", Placeholder: "Filter processes", EmptyFormat: "No match: %s", Options: options,
			})
		})
	})
	settleAnim(tt, 300*time.Millisecond)

	click(t, tt, "Manual Process")
	tt.Type("vllm")
	settleAnim(tt, 400*time.Millisecond)
	requireFind(t, tt, "202 · vllm-serve")
	if _, ok := tt.Find("101 · llama-server"); ok {
		t.Fatal("expected non-matching option to be filtered out")
	}

	triggerRebuildStep(s, tt, func() { s.refreshing = true })
	requireFind(t, tt, "202 · vllm-serve")
	if _, ok := tt.Find("101 · llama-server"); ok {
		t.Fatal("searchable select lost filtering state after rebuild")
	}
	if tt.Animating() {
		t.Fatal("searchable select replayed entrance or ghost exit on rebuild while open")
	}

	click(t, tt, "202 · vllm-serve")
	settleAnim(tt, 300*time.Millisecond)
	if selected != "202 · vllm-serve" {
		t.Fatalf("selected=%q want 202 · vllm-serve", selected)
	}

	triggerRebuildStep(s, tt, func() { selected = "303 · mlx-lm" })
	if _, open := tt.Find("101 · llama-server"); open {
		t.Fatal("external Go update must not open searchable select popup")
	}
	if info, ok := tt.AccessByRole(ui.RoleComboBox, "Manual Process"); !ok || info.Value != "303 · mlx-lm" {
		t.Fatalf("combobox value=%q ok=%t, want 303 · mlx-lm", info.Value, ok)
	}
	assertNoOwnedWrites(t, tt)
}

func TestControlsRebuildB11UnderlineTabIndicatorAnimatesAcrossRebuild(t *testing.T) {
	s := readyState("overview")
	tabIdx := 0
	var listEl ui.Element
	var accentColor style.Color
	tt := animatedReactiveTester(t, s, 520, 160, func() {
		accentColor = design.TokensOf().Color.Accent
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.RGB(255, 255, 255)), style.Padding(16)).Children(func() {
			listEl = studioUnderlineTabs(&tabIdx, "Overview Tab", "Longer Benchmarks Tab").List
		})
	})
	settleAnim(tt, 300*time.Millisecond)

	listRect := listEl.Bounds()
	tab0X, n0 := accentBarCentroidX(tt.Image(), listRect, accentColor)
	if n0 == 0 {
		t.Fatalf("expected underline indicator pixels on tab 0, listRect=%+v", listRect)
	}
	click(t, tt, "Longer Benchmarks Tab")
	if tabIdx != 1 {
		t.Fatalf("tabIdx=%d want 1", tabIdx)
	}
	tt.Advance(48 * time.Millisecond)
	if !tt.Animating() {
		t.Fatal("expected underline tab indicator to animate smoothly after rebuild instead of jumping")
	}
	midX, nMid := accentBarCentroidX(tt.Image(), listRect, accentColor)
	if nMid == 0 {
		t.Fatal("expected underline indicator pixels mid-flight")
	}
	s.updateView(func() { s.refreshing = true })
	tt.Frame()
	midAfterRebuildX, _ := accentBarCentroidX(tt.Image(), listRect, accentColor)

	settleAnim(tt, 300*time.Millisecond)
	tab1X, n1 := accentBarCentroidX(tt.Image(), listRect, accentColor)
	if n1 == 0 || tab1X <= tab0X+40 {
		t.Fatalf("expected tab 1 indicator right of tab 0: n1=%d tab0X=%.1f tab1X=%.1f", n1, tab0X, tab1X)
	}
	if !(midX > tab0X+4 && midX < tab1X-4) {
		t.Fatalf("underline indicator jumped instead of sliding: tab0X=%.1f midX=%.1f tab1X=%.1f", tab0X, midX, tab1X)
	}
	if midAfterRebuildX < midX-2 || midAfterRebuildX >= tab1X-2 {
		t.Fatalf("mid-flight rebuild caused indicator jump: midX=%.1f after=%.1f tab1X=%.1f", midX, midAfterRebuildX, tab1X)
	}
	assertNoOwnedWrites(t, tt)
}

func TestControlsRebuildB12ResourceMetricGridPreservesHoverAcrossRebuild(t *testing.T) {
	s := readyState("reports")
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	v1, v2, v3 := 22.5, 48.0, 35.0
	src := core.ResourceSource{Metric: "service_cpu_percent", Name: "CPU", Unit: "%"}
	series := resourceSeriesData([]core.ResourceSample{
		{Seq: 1, Utc: t0.Format(time.RFC3339Nano), ReadStartedNs: 0, ReadFinishedNs: 100_000_000, Value: &v1, Source: src},
		{Seq: 2, Utc: t0.Add(time.Second).Format(time.RFC3339Nano), ReadStartedNs: 1_000_000_000, ReadFinishedNs: 1_100_000_000, Value: &v2, Source: src},
		{Seq: 3, Utc: t0.Add(2 * time.Second).Format(time.RFC3339Nano), ReadStartedNs: 2_000_000_000, ReadFinishedNs: 2_100_000_000, Value: &v3, Source: src},
	})
	var grp *design.ResourceHoverGroupState
	tt := animatedReactiveTester(t, s, 680, 360, func() {
		visible := visibleResourceMetrics(series)
		grp = pageWindowState(resourceHoverGroupKey{}, func() design.ResourceHoverGroupState { return design.ResourceHoverGroupState{} })
		ui.Column().Style(style.Width(style.Fill), style.Padding(16)).Children(func() { renderResourceMetricGrid(visible, series, 1) })
	})
	tt.Frame()

	plotInfo := requireRole(t, tt, ui.RoleGroup, trf("chart.resource.curve_label", "metric", tr("chart.metric.service_cpu_percent")))
	tt.MoveTo(ui.Point{X: plotInfo.Bounds.X + plotInfo.Bounds.W*0.5, Y: plotInfo.Bounds.Y + plotInfo.Bounds.H*0.5})
	settleAnim(tt, design.LabelOpenDelay+60*time.Millisecond)
	if grp == nil || !grp.PointerActive || grp.HoverChartID == 0 {
		t.Fatalf("expected active hover state before rebuild, got %+v", grp)
	}

	triggerRebuildStep(s, tt, func() { s.refreshing = true })
	if !grp.PointerActive || grp.HoverChartID == 0 {
		t.Fatalf("revSig rebuild wiped resource grid hover state: %+v", grp)
	}

	tt.MoveTo(ui.Point{X: 2, Y: 2})
	tt.Frame()
	if grp.PointerActive || grp.HoverChartID != 0 {
		t.Fatalf("expected pointer leave to clear hover state, got %+v", grp)
	}
	assertNoOwnedWrites(t, tt)
}

func TestControlsRebuildB13MorphingLabelButtonSurvivesConcurrentRebuild(t *testing.T) {
	s := readyState("dashboard")
	label := "Save"
	var btn ui.Element
	tt := animatedReactiveTester(t, s, 480, 140, func() {
		ui.Row().Style(style.Width(style.Fill), style.Padding(16)).Children(func() {
			btn = morphingLabelButton("b13-test-btn", design.ButtonPrimary, design.SizeMD, label)
		})
	})
	settleAnim(tt, 300*time.Millisecond)
	shortW := btn.Bounds().W

	s.updateView(func() { label = "Confirm Overwrite Preset" })
	tt.Frame()
	tt.Advance(80 * time.Millisecond)
	if !tt.HasText("Save") {
		t.Fatal("expected previous label Save to remain visible during crossfade at 80ms")
	}
	midW := btn.Bounds().W

	s.updateView(func() { s.refreshing = true })
	tt.Frame()
	if !tt.HasText("Save") {
		t.Fatal("concurrent rebuild abruptly cut off in-flight label crossfade")
	}
	midAfterW := btn.Bounds().W

	settleAnim(tt, 180*time.Millisecond)
	longW := btn.Bounds().W
	if longW <= shortW+40 {
		t.Fatalf("expected wider settled button: shortW=%.1f longW=%.1f", shortW, longW)
	}
	if !(midW > shortW+2 && midW < longW-2) {
		t.Fatalf("expected intermediate width at 80ms: shortW=%.1f midW=%.1f longW=%.1f", shortW, midW, longW)
	}
	if midAfterW < midW-1 || midAfterW >= longW-1 {
		t.Fatalf("concurrent rebuild caused width jump: midW=%.1f after=%.1f longW=%.1f", midW, midAfterW, longW)
	}
	if tt.HasText("Save") || tt.Animating() {
		t.Fatalf("expected morph and crossfade to finish on original schedule: hasPrev=%t animating=%t", tt.HasText("Save"), tt.Animating())
	}
	assertNoOwnedWrites(t, tt)
}

func TestControlsRebuildB15DynamicCollapseBannersDoNotFlickerOnTyping(t *testing.T) {
	t.Run("standalone_drawer_notice_stable_while_typing", func(t *testing.T) {
		m := core.ModelAsset{Name: "demo-model", Available: true, Format: "gguf", ContextLength: ptr(int64(8192))}
		eng := core.EngineAsset{Name: "llama-cpp", Family: "llama-cpp", Backend: "metal"}
		s := newRegistryState("models", []core.EngineAsset{eng}, []core.ModelAsset{m})
		s.standalone.drawerOpen, s.standalone.modelName, s.standalone.engineName = true, m.Name, eng.Name
		s.standalone.contextPreset, s.standalone.customContext = standaloneCustomContext, "abc"
		var ctxSig *ui.Signal[string]
		tt := animatedReactiveTester(t, s, 720, 640, func() {
			ctxSig = bindSignal(&s.standalone.customContext, false)
			s.standaloneDrawer()
		})
		settleAnim(tt, 500*time.Millisecond)
		_, errText := s.resolvedStandaloneContext(m)
		before := requireFind(t, tt, errText)

		ctxSig.Set("abcd")
		tt.Frame()
		tt.Advance(16 * time.Millisecond)
		after := requireFind(t, tt, errText)
		if after.H < before.H*0.9 || tt.Animating() {
			t.Fatalf("standalone context error flickered on keystroke: before=%+v after=%+v animating=%t", before, after, tt.Animating())
		}
		assertNoOwnedWrites(t, tt)
	})

	t.Run("downloads_resolution_panel_stable_on_whitespace_edit", func(t *testing.T) {
		s := readyState("downloads")
		st := s.ensureDownloadsUI()
		src := "https://huggingface.co/org/repo/resolve/main/model.gguf"
		st.customModelURL, st.customModelResolve.source = src, src
		st.customModelResolve.resolved = &inferyard.ModelResolve{Revision: "rev123", Filename: "model.gguf", PinnedURL: src, Bytes: ptr(int64(1048576))}
		var urlSig *ui.Signal[string]
		tt := animatedReactiveTester(t, s, 720, 480, func() {
			urlSig = bindSignal(&st.customModelURL, false)
			ui.Column().Style(style.Width(style.Fill), style.Padding(16)).Children(func() { s.customModelURLFold(st) })
		})
		click(t, tt, tr("downloads.models.custom_url_fold"))
		settleAnim(tt, 500*time.Millisecond)
		revText := trf("downloads.models.resolved_revision", "revision", "rev123")
		requireFind(t, tt, revText)

		urlSig.Set(src + " ")
		tt.Frame()
		tt.Advance(16 * time.Millisecond)
		requireFind(t, tt, revText)
		if tt.Animating() {
			t.Fatal("downloads resolution reveal flickered on whitespace edit")
		}
		assertNoOwnedWrites(t, tt)
	})

	t.Run("sweep_overwrite_notice_stable_across_rebuild_and_clean_dismiss", func(t *testing.T) {
		s := readyState("benchmarks")
		rec := core.SweepRecord{ID: "sw-1", NodeID: core.LocalNodeID}
		item := core.SweepItem{SweepPlanItem: core.SweepPlanItem{Index: 0, Request: core.StandaloneStartRequest{Model: "m1", Engine: "llama-cpp"}}}
		s.recentServices = []core.ServicePreset{{NodeID: core.LocalNodeID, Model: "m1", Engine: "llama-cpp", PresetName: "fast"}}
		r := &sweepResultState{saveItemIndex: 0, saveNameDraft: "fast", saveConfirmOverwrite: true}
		var draftSig *ui.Signal[string]
		tt := animatedReactiveTester(t, s, 640, 320, func() {
			draftSig = bindSignal(&r.saveNameDraft, false)
			ui.Column().Style(style.Width(style.Fill), style.Padding(16)).Children(func() { s.renderSweepSavePresetForm(rec, item, r) })
		})
		settleAnim(tt, 500*time.Millisecond)
		promptText := trf("sweep.preset.overwrite_prompt", "name", "fast")
		before := requireFind(t, tt, promptText)

		triggerRebuildStep(s, tt, func() { s.refreshing = true })
		after := requireFind(t, tt, promptText)
		if after.H < before.H*0.9 || tt.Animating() {
			t.Fatalf("sweep overwrite notice flickered on rebuild: before=%+v after=%+v animating=%t", before, after, tt.Animating())
		}
		draftSig.Set("fast2")
		settleAnim(tt, 400*time.Millisecond)
		if r.saveConfirmOverwrite {
			t.Fatal("expected editing preset name to clear saveConfirmOverwrite")
		}
		draftSig.Set("fast23")
		tt.Frame()
		tt.Advance(16 * time.Millisecond)
		if tt.Animating() {
			t.Fatal("typing in preset name while notice is hidden triggered collapse animation")
		}
		assertNoOwnedWrites(t, tt)
	})

	t.Run("catalog_versions_banner_stable_while_searching", func(t *testing.T) {
		s := newRegistryState("models", []core.EngineAsset{{Name: "llama-cpp", Family: "llama-cpp", Backend: "metal"}}, nil)
		snap, catUI := engineTestCatalog(), s.ensureModelCatalogUI()
		catUI.engineFilter = "llama-cpp"
		opts := unifiedCatalogOpts{nodeKey: "local", targetLabel: "Local", source: &s.ensureDownloadsUI().modelSource}
		var qSig *ui.Signal[string]
		tt := animatedReactiveTester(t, s, 880, 640, func() {
			qSig = bindSignal(&s.modelLibrary.catalogQuery, false)
			ui.Column().Style(style.Width(style.Fill), style.Padding(16)).Children(func() { s.renderCatalogDirectory(catUI, snap, opts) })
		})
		settleAnim(tt, 500*time.Millisecond)

		qSig.Set("Qwen")
		tt.Frame()
		tt.Advance(16 * time.Millisecond)
		if tt.Animating() {
			t.Fatal("catalog search keystroke triggered collapse exit/enter flicker on directory banners")
		}
		assertNoOwnedWrites(t, tt)
	})
}

func TestControlsRebuildPersistedStateDoesNotLeakContext(t *testing.T) {
	cycle := func() weak.Pointer[ui.Context] {
		var wp weak.Pointer[ui.Context]
		s, selVal, searchVal, tabIdx := readyState("dashboard"), "a", "", 0
		t0, v := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 10.0
		series := resourceSeriesData([]core.ResourceSample{
			{Seq: 1, Utc: t0.Format(time.RFC3339Nano), Value: &v, Source: core.ResourceSource{Metric: "service_cpu_percent", Name: "CPU", Unit: "%"}},
		})
		tt := ui.NewTester(func() {
			wp = weak.Make(ui.Current())
			ui.Themed(studioTheme).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				s.reactiveSection(func() {
					renderStudioSelect(studioSelectSpec[string]{
						Key: "gc-sel", Name: "GCSel", Selected: &selVal,
						Options: []richSelectOption[string]{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}},
					})
					searchableSelectField(&searchVal, searchableSelectSpec{Name: "GCSearch", Options: []string{"one", "two"}})
					studioUnderlineTabs(&tabIdx, "T1", "T2")
					renderResourceMetricGrid(visibleResourceMetrics(series), series, 1)
					morphingLabelButton("gc-morph", design.ButtonPrimary, design.SizeMD, "Go")
				})()
			})
		}, 640, 480)
		tt.Frame()
		tt.Close()
		return wp
	}

	var wps []weak.Pointer[ui.Context]
	for range 6 {
		wps = append(wps, cycle())
	}
	for range 8 {
		runtime.GC()
		runtime.Gosched()
	}
	live := 0
	for _, wp := range wps {
		if wp.Value() != nil {
			live++
		}
	}
	if live != 0 {
		t.Fatalf("expected all closed window contexts to be GC'd, live=%d/%d", live, len(wps))
	}
}
