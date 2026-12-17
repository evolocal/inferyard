package pages

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/catalog"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func makeOSOpsCategories(win, lin, mac *int64) []core.ReportCategory {
	var cats []core.ReportCategory
	add := func(id, lbl string, n *int64) {
		if n == nil {
			return
		}
		cats = append(cats, core.ReportCategory{
			ID: id, Label: lbl,
			Rate: core.ReportCounts{Numerator: ptr(*n), Denominator: ptr(int64(10)), Excluded: ptr(int64(0))},
		})
	}
	add("os_macos", "macOS Operations", mac)
	add("os_linux", "Linux Operations", lin)
	add("os_windows", "Windows Operations", win)
	return cats
}

func TestOSOpsBreakdownCanonicalOrderAndMissingInvariant(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))

	// Intentionally pass out-of-order categories with missing Windows score.
	bd := osOpsBreakdownFromCategories(makeOSOpsCategories(nil, ptr(int64(8)), ptr(int64(9))))
	if !bd.Any {
		t.Fatal("expected Any=true")
	}
	if bd.Items[0].ID != "os_windows" || bd.Items[1].ID != "os_linux" || bd.Items[2].ID != "os_macos" {
		t.Fatalf("unexpected canonical OS order: %+v", bd.Items)
	}
	if bd.Items[0].HasValue || bd.Items[0].PassRate != nil || formatOSOpsMetricCell(bd.Items[0]) != "—" {
		t.Fatalf("missing Windows score must stay nil / render —, got %+v (%q)", bd.Items[0], formatOSOpsMetricCell(bd.Items[0]))
	}
	if got := formatOSOpsMetricCell(bd.Items[1]); got != "8/10 · 80%" {
		t.Fatalf("Linux cell = %q, want 8/10 · 80%%", got)
	}
	if got := formatOSOpsMetricCell(bd.Items[2]); got != "9/10 · 90%" {
		t.Fatalf("macOS cell = %q, want 9/10 · 90%%", got)
	}

	// Median aggregate rates format as percentages and keep missing OS as —.
	med := osOpsBreakdownFromMedianRates(map[string]float64{"os_macos": 0.9, "os_windows": 0.6})
	if formatOSOpsMetricCell(med.Items[0]) != "60.0%" || formatOSOpsMetricCell(med.Items[1]) != "—" || formatOSOpsMetricCell(med.Items[2]) != "90.0%" {
		t.Fatalf("unexpected median cells: %q / %q / %q", formatOSOpsMetricCell(med.Items[0]), formatOSOpsMetricCell(med.Items[1]), formatOSOpsMetricCell(med.Items[2]))
	}

	// Leaderboard OS sorting puts missing values last in both desc and asc order.
	rows := []leaderboardRow{
		{Key: "missing", Suite: "zh-os-ops"},
		{Key: "low", Suite: "zh-os-ops", CategoryScores: map[string]catalog.CategoryScore{"os_windows": {Passed: 4, Total: 10, PassRate: 0.4}}},
		{Key: "high", Suite: "zh-os-ops", CategoryScores: map[string]catalog.CategoryScore{"os_windows": {Passed: 8, Total: 10, PassRate: 0.8}}},
	}
	desc := sortLeaderboardRows(rows, leaderboardSortOSWindows, false)
	if desc[0].Key != "high" || desc[1].Key != "low" || desc[2].Key != "missing" {
		t.Fatalf("desc sort by os_windows wrong: %v", []string{desc[0].Key, desc[1].Key, desc[2].Key})
	}
	asc := sortLeaderboardRows(rows, leaderboardSortOSWindows, true)
	if asc[0].Key != "low" || asc[1].Key != "high" || asc[2].Key != "missing" {
		t.Fatalf("asc sort by os_windows wrong: %v", []string{asc[0].Key, asc[1].Key, asc[2].Key})
	}
}

func TestOSOpsLeaderboardPublicUserAndSpaceDisplay(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := readyState("leaderboard")
	lb := s.ensureLeaderboardInited()
	lb.officialRows = []leaderboardRow{
		{
			Key: "official-os-ops", ArtifactID: "model-fable5", ModelTitle: "Qwen4 Fable-5",
			Quantization: "Q4_K_M", HardwareKey: "apple-m5", HardwareLabel: "Apple M5 Pro 64GB",
			Engine: "llama-cpp", Backend: "metal", Suite: "zh-os-ops", BundleVersion: "1.0.0",
			ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.7667), Passed: ptr(23), Total: ptr(30),
			SpeedTPS: ptr(66.98),
			CategoryScores: map[string]catalog.CategoryScore{
				"os_windows": {Passed: 6, Total: 10, PassRate: 0.6},
				"os_linux":   {Passed: 8, Total: 10, PassRate: 0.8},
				"os_macos":   {Passed: 9, Total: 10, PassRate: 0.9},
			},
		},
		{
			Key: "official-os-ops-partial", ArtifactID: "model-partial", ModelTitle: "Partial Model",
			HardwareKey: "apple-m5", HardwareLabel: "Apple M5 Pro 64GB",
			Engine: "llama-cpp", Backend: "metal", Suite: "zh-os-ops", BundleVersion: "1.0.0",
			ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.85), Passed: ptr(17), Total: ptr(20),
			SpeedTPS: ptr(50.0),
			CategoryScores: map[string]catalog.CategoryScore{
				"os_linux": {Passed: 8, Total: 10, PassRate: 0.8},
				"os_macos": {Passed: 9, Total: 10, PassRate: 0.9},
			},
		},
		{
			Key: "official-core", ArtifactID: "model-core", ModelTitle: "Core Only Model",
			HardwareKey: "apple-m5", HardwareLabel: "Apple M5 Pro 64GB",
			Engine: "llama-cpp", Backend: "metal", Suite: "zh-core", BundleVersion: "3.1.0",
			ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.95), Passed: ptr(114), Total: ptr(120),
			SpeedTPS: ptr(70.0),
		},
	}

	// All Suites view: renders inline 3-OS strip for zh-os-ops rows.
	tt := renderThemed(s.view, 1280, 960)
	requireTexts(t, tt, "Windows", "6/10 · 60%", "Linux", "8/10 · 80%", "macOS", "9/10 · 90%", "Core Only Model")

	// Filtered to zh-os-ops: switches to dedicated Windows/Linux/macOS metric cells & keeps missing as —.
	lb.filters.Suite = "zh-os-ops"
	s.notify()
	settleFrames(tt)
	requireTexts(t, tt, "Windows", "Linux", "macOS", "6/10 · 60%", "8/10 · 80%", "9/10 · 90%", "—")
	requireNoTexts(t, tt, "Core Only Model")

	// Community Aggregates tab renders median_category_pass_rates percentages.
	lb.tab = leaderboardTabAggregates
	lb.publicLoaded = true
	lb.aggregates = []community.AggregateEntry{{
		ArtifactID: "model-fable5", HardwareClass: "apple-m5", Engine: "llama-cpp", Backend: "metal",
		Suite: "zh-os-ops", BundleVersion: "1.0.0", ReasoningMode: "on", SpeedMetric: "decode_tps",
		MedianTPS: ptr(66.9), MedianPassRate: ptr(0.7667), SampleCount: 3, ContributorCount: 2,
		MedianCategoryPassRates: map[string]float64{"os_windows": 0.6, "os_linux": 0.8, "os_macos": 0.9},
	}}
	s.notify()
	settleFrames(tt)
	requireTexts(t, tt, "60.0%", "80.0%", "90.0%")

	// Public User Profile renders inline 3-OS strip for zh-os-ops public submissions.
	s.community.publicUser = publicUserUIState{
		login: "alice", loadedLogin: "alice", returnPage: "leaderboard",
		profile: &community.PublicUserProfile{GitHubLogin: "alice", DisplayName: "Alice Ops"},
		submissions: []community.PublicSubmission{{
			ID: 55, ArtifactID: "model-fable5", ModelTitle: "Qwen4 Fable-5",
			Engine: "llama-cpp", Backend: "metal", Suite: "zh-os-ops", BundleVersion: "1.0.0",
			ReasoningMode: "on", SpeedMetric: "decode_tps", SpeedTPS: ptr(66.98),
			Passed: ptr(23), Total: ptr(30), PassRate: ptr(0.7667),
			HardwareLabel: "Apple M5 Pro 64GB", SubmitterLogin: "alice",
			CategoryScores: map[string]community.CategoryScore{
				"os_windows": {Passed: 6, Total: 10, PassRate: 0.6},
				"os_linux":   {Passed: 8, Total: 10, PassRate: 0.8},
				"os_macos":   {Passed: 9, Total: 10, PassRate: 0.9},
			},
		}},
	}
	s.notify()
	settleFrames(tt)
	requireTexts(t, tt, "Alice Ops", "Windows", "6/10 · 60%", "Linux", "8/10 · 80%", "macOS", "9/10 · 90%")
	s.clearPublicUserState()

	// My Space submissions renders inline 3-OS strip for zh-os-ops submission.
	sp := &s.community.space
	sp.submissions = []community.MySubmission{{
		ID: 42, ArtifactID: "model-fable5", Engine: "llama-cpp", Backend: "metal",
		Suite: "zh-os-ops", BundleVersion: "1.0.0", ReasoningMode: "on",
		Passed: ptr(23), Total: ptr(30), PassRate: ptr(0.7667), SpeedTPS: ptr(66.98),
		HardwareLabel: "Apple M5 Pro 64GB", Visibility: "public", Status: "approved",
		CreatedAt: "2026-12-16T00:00:00Z",
		CategoryScores: map[string]community.CategoryScore{
			"os_windows": {Passed: 6, Total: 10, PassRate: 0.6},
			"os_linux":   {Passed: 8, Total: 10, PassRate: 0.8},
			"os_macos":   {Passed: 9, Total: 10, PassRate: 0.9},
		},
	}}
	ttSpace := renderThemed(func() { s.renderSpaceSubmissionsList(sp) }, 1100, 600)
	requireTexts(t, ttSpace, "Windows", "6/10 · 60%", "Linux", "8/10 · 80%", "macOS", "9/10 · 90%")
}

func TestOSOpsReportDetailBatchListAndCompareUI(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	svc, root := newTestService(t, core.UserSettings{})
	baseRaw := reportFixture(t)

	makeOSOpsRun := func(id, model string, win, lin, mac *int64) core.ReportRun {
		idx, err := inferyard.ParseStudioReport(baseRaw)
		if err != nil {
			t.Fatal(err)
		}
		run := idx.Runs[0]
		run.Source.RunID, run.Source.Path = id, filepath.Join(root, "results", id)
		run.Model, run.Profile.Title = model, ptr(model)
		run.Facets.BundleLabel = "zh-os-ops · 1.0.0"
		var sum, den int64
		for _, v := range []*int64{win, lin, mac} {
			if v != nil {
				sum += *v
				den += 10
			}
		}
		run.Dashboard.Quality = core.ReportQuality{
			StudioCounts: core.ReportCounts{Numerator: ptr(sum), Denominator: ptr(den), Excluded: ptr(int64(0))},
			Complete:     true,
		}
		run.Dashboard.Categories = makeOSOpsCategories(win, lin, mac)
		return run
	}

	// 1. Single-run detail hero 3-OS band + Reports list single-run row.
	singleIdx := &core.ReportIndex{
		SchemaVersion: inferyard.StudioReportSchemaVersion,
		Kind:          inferyard.StudioReportKind,
		Runs:          []core.ReportRun{makeOSOpsRun("r-single", "Qwen4-Fable5", ptr(int64(6)), ptr(int64(8)), ptr(int64(9)))},
	}
	writeReportIndexFixture(t, root, "os-ops-single", singleIdx)

	// 2. All-zh-os-ops batch report (second run missing Windows -> must show —).
	batchIdx := &core.ReportIndex{
		SchemaVersion: inferyard.StudioReportSchemaVersion,
		Kind:          inferyard.StudioReportKind,
		Runs: []core.ReportRun{
			makeOSOpsRun("r-b1", "Model-A", ptr(int64(6)), ptr(int64(8)), ptr(int64(9))),
			makeOSOpsRun("r-b2", "Model-B", nil, ptr(int64(7)), ptr(int64(10))),
		},
	}
	writeReportIndexFixture(t, root, "os-ops-batch", batchIdx)

	// 3. Mixed batch report (zh-core + zh-os-ops).
	coreIdx, err := inferyard.ParseStudioReport(baseRaw)
	if err != nil {
		t.Fatal(err)
	}
	mixedIdx := &core.ReportIndex{
		SchemaVersion: inferyard.StudioReportSchemaVersion,
		Kind:          inferyard.StudioReportKind,
		Runs: []core.ReportRun{
			coreIdx.Runs[0],
			makeOSOpsRun("r-mix-os", "Mixed-OS-Model", ptr(int64(6)), ptr(int64(8)), ptr(int64(9))),
		},
	}
	writeReportIndexFixture(t, root, "mixed-batch", mixedIdx)

	_, reports, apiErr := svc.Reports()
	if apiErr != nil || len(reports) != 3 {
		t.Fatalf("Reports() failed: len=%d err=%v", len(reports), apiErr)
	}

	// Verify Reports list shows 3-OS compact strip on single-run and expanded sub-run rows.
	s := readyState("reports")
	s.ctx, s.service, s.reports = t.Context(), svc, reports
	ttList := renderThemed(s.reportsTableView, 1280, 1200)
	requireTexts(t, ttList, "Qwen4-Fable5", "Windows", "6/10", "Linux", "8/10", "macOS", "9/10")

	// Open single-run zh-os-ops detail -> top hero KPI card renders 3-OS band above the fold.
	s.openReport("os-ops-single")
	ttDetail := renderThemed(s.view, 1280, 1600)
	requireTexts(t, ttDetail, "Windows", "6 / 10", "60%", "Linux", "8 / 10", "80%", "macOS", "9 / 10", "90%")

	// Open all-zh-os-ops batch -> Batch Overview has Windows / Linux / macOS columns.
	s.openReport("os-ops-batch")
	ttBatch := renderThemed(s.view, 1400, 1600)
	facets := s.openedReport.batchFacets()
	if !facets.allOSOps || !facets.hasOSOps {
		t.Fatalf("expected allOSOps=true hasOSOps=true, got %+v", facets)
	}
	requireTexts(t, ttBatch, "Windows", "Linux", "macOS", "6/10 · 60%", "7/10 · 70%", "10/10 · 100%", "—")

	// Open mixed batch -> allOSOps=false, hasOSOps=true, inline 3-OS summary inside Quality cell.
	s.openReport("mixed-batch")
	ttMixed := renderThemed(s.view, 1400, 1600)
	mixedFacets := s.openedReport.batchFacets()
	if mixedFacets.allOSOps || !mixedFacets.hasOSOps || !mixedFacets.multiBundle {
		t.Fatalf("expected mixed batch facets, got %+v", mixedFacets)
	}
	requireTexts(t, ttMixed, "Windows 6/10 · Linux 8/10 · macOS 9/10")

	// Report Compare View -> renders Cross-OS comparison card with Side A, Side B, and delta.
	leftRun := makeOSOpsRun("cmp-a", "Qwen4-Fable5", ptr(int64(6)), ptr(int64(8)), ptr(int64(9)))
	rightRun := makeOSOpsRun("cmp-b", "Qwen4-Fable5", ptr(int64(8)), ptr(int64(8)), ptr(int64(8)))
	writeReportIndexFixture(t, root, "cmp-left", &core.ReportIndex{SchemaVersion: 3, Kind: inferyard.StudioReportKind, Runs: []core.ReportRun{leftRun}})
	writeReportIndexFixture(t, root, "cmp-right", &core.ReportIndex{SchemaVersion: 3, Kind: inferyard.StudioReportKind, Runs: []core.ReportRun{rightRun}})
	cmpRes, apiErr := svc.CompareReports("cmp-left", "cmp-right")
	if apiErr != nil {
		t.Fatalf("CompareReports: %v", apiErr)
	}
	s.nodes.compareOpen = true
	s.nodes.comparison = cmpRes
	ttCmp := renderThemed(s.reportCompareView, 1280, 1200)
	requireTexts(t, ttCmp,
		l10n.TR("nodes.compare.os_breakdown"),
		"Windows", "60.0% (6/10)", "80.0% (8/10)", "+20.0%",
		"Linux", "80.0% (8/10)", "0.0%",
		"macOS", "90.0% (9/10)", "-10.0%",
	)
}

func TestBuildSubmissionFromReportRunCarriesOSOpsCategoryScores(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "sealed-os-ops")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evBytes := []byte("")
	sum := sha256.Sum256(evBytes)
	if err := os.WriteFile(filepath.Join(runDir, "events.jsonl"), evBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(map[string]any{
		"schema_version": 3, "run_id": "sealed-os-ops", "sealed": true,
		"files": map[string]any{
			"events.jsonl": map[string]any{"sha256": hex.EncodeToString(sum[:]), "bytes": 0, "derived": false},
		},
	})
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), manifest, 0o644); err != nil {
		t.Fatal(err)
	}

	run := core.ReportRun{
		Model:  "model-qwen3-0.6b-q8",
		Facets: core.ReportFacets{BundleLabel: "zh-os-ops · 1.0.0"},
		Profile: core.ReportProfile{
			Engine:  core.ReportEngine{Family: ptr("llama-cpp"), Backend: "metal"},
			Machine: core.ReportMachine{CPU: ptr("Apple M5 Pro")},
		},
		Dashboard: core.ReportDashboard{
			Quality: core.ReportQuality{
				StudioCounts: core.ReportCounts{Numerator: ptr(int64(23)), Denominator: ptr(int64(30)), Excluded: ptr(int64(0))},
				Complete:     true,
			},
			Categories: makeOSOpsCategories(ptr(int64(6)), ptr(int64(8)), ptr(int64(9))),
		},
	}
	payload, err := buildSubmissionFromReportRun(runDir, run, "public", "")
	if err != nil {
		t.Fatalf("buildSubmissionFromReportRun: %v", err)
	}
	if payload.Suite != "zh-os-ops" || len(payload.CategoryScores) != 3 {
		t.Fatalf("unexpected payload suite=%q category_scores=%+v", payload.Suite, payload.CategoryScores)
	}
	if payload.CategoryScores["os_windows"].Passed != 6 || payload.CategoryScores["os_linux"].Passed != 8 || payload.CategoryScores["os_macos"].Passed != 9 {
		t.Fatalf("unexpected OS scores in submission payload: %+v", payload.CategoryScores)
	}
	if strings.TrimSpace(payload.SourceManifestSHA256) == "" {
		t.Fatal("expected non-empty manifest sha256")
	}
}
