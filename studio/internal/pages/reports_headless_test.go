package pages

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/agentbench"
	"inferyard/internal/catalog"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const t3PelicanSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 80" width="120" height="80"><rect width="120" height="80" fill="#f8fafc"/><circle cx="40" cy="50" r="14"/></svg>`

func t3ParseReport(t *testing.T, raw []byte) core.ReportIndex {
	t.Helper()
	idx, err := inferyard.ParseStudioReport(raw)
	t3Assert(t, err == nil, "parse report: %v", err)
	return idx
}
func t3WriteRuns(t *testing.T, root, reportID string, runs ...core.ReportRun) {
	t.Helper()
	idx := &core.ReportIndex{SchemaVersion: inferyard.StudioReportSchemaVersion, Kind: inferyard.StudioReportKind, Runs: runs}
	for i := range idx.Runs {
		if tp := idx.Runs[i].Dashboard.Throughput; tp != nil && tp.DecodeTokensPerSecond == nil && tp.DecodeTokensPerSecondReason == nil {
			tp.DecodeTokensPerSecondReason = ptr("decode_speed_unavailable")
		}
	}
	raw, err := json.Marshal(idx)
	t3Assert(t, err == nil, "marshal report: %v", err)
	t3ParseReport(t, raw)
	writeTestFile(t, filepath.Join(root, "reports", reportID, "studio.json"), raw)
}
func t3SevenRunBatch(t *testing.T) []core.ReportRun {
	t.Helper()
	raw := reportFixture(t)
	runs := t3ParseReport(t, raw).Runs
	runs[0].Source.RunID, runs[0].Source.Path, runs[0].Model, runs[0].Profile.Title, runs[0].ContextSize, runs[0].Profile.Engine.Adapter = "run-0", "/ws/results/run-0", "Preview-Model-Q4.gguf", ptr("Preview-Model-Q4.gguf"), ptr(int64(8192)), "local_openai_v1"
	for _, sp := range []struct {
		id, model, fam string
		bin            *string
		ctx, passed    int64
		tps, lat, rss  float64
	}{
		{"run-1", "Preview-Small.gguf", "mlx-lm", ptr("/engines/mlx-lm"), 8192, 10, 54.2, 615.0, 3.8},
		{"20261201T110312Z-a84e40e29aa24d4da2b3ab571385cf2d", "Qwen3.8-27B-4bit", "mlx-lm", nil, 8192, 12, 13.52, 463.1, 14.48},
		{"20261201T142133Z-4046898e7f214f3690c73e9205c4a1da", "Qwen3.6-35B-A3B-4bit", "mlx-lm", nil, 8192, 11, 36.77, 178.0, 18.68},
		{"20261201T143040Z-1efcc426d6ed44958aa101cc76faee3e", "GPT-OSS-20B-MXFP4-Q8", "vllm", nil, 8192, 11, 69.00, 1494.6, 13.84},
		{"20261201T144512Z-9bc1426d6ed44958aa101cc76faee991", "Qwen3.6-35B-A3B-8bit", "vllm", nil, 32768, 12, 26.89, 248.4, 37.78},
		{"20261201T150218Z-7de1426d6ed44958aa101cc76faee552", "Qwen3.8-Flash-Next-Q2_0", "polystrata", nil, 8192, 11, 9.90, 912.0, 38.54},
	} {
		ex, mp := t3ParseReport(t, raw).Runs[0], min(sp.passed, int64(8))
		ex.Source.RunID, ex.Source.Path, ex.Model, ex.ContextSize, ex.Profile.Title = sp.id, "/ws/results/"+sp.id, sp.model, ptr(sp.ctx), ptr(sp.model)
		ex.Profile.Engine.BinaryPath, ex.Profile.Engine.Family, ex.Profile.Engine.Adapter = sp.bin, ptr(sp.fam), "local_openai_v1"
		ex.Dashboard.Quality = core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: ptr(sp.passed), Denominator: ptr(int64(13)), Excluded: ptr(int64(0))}, Complete: true}
		ex.Dashboard.Categories = []core.ReportCategory{{ID: "math", Label: "math", Rate: core.ReportCounts{Numerator: ptr(mp), Denominator: ptr(int64(8)), Excluded: ptr(int64(0))}}, {ID: "qa", Label: "qa", Rate: core.ReportCounts{Numerator: ptr(sp.passed - mp), Denominator: ptr(int64(5)), Excluded: ptr(int64(0))}}}
		ex.Dashboard.Throughput.OutputTokensPerSecond, ex.Dashboard.SampledPeakRSSBytes, ex.Dashboard.SampledPeakRSSReason, ex.Dashboard.Latency = ptr(sp.tps), ptr(sp.rss*float64(1<<30)), nil, core.ReportLatency{SampleCount: ex.Dashboard.Latency.SampleCount, Excluded: ex.Dashboard.Latency.Excluded, Min: ptr(sp.lat), P50: ptr(sp.lat), Max: ptr(sp.lat)}
		runs = append(runs, ex)
	}
	return runs
}
func t3UnifiedReport(id, nodeID, nodeName, model string, remote bool) core.UnifiedReportSummary {
	return core.UnifiedReportSummary{
		ReportSummary: core.ReportSummary{ReportId: id, Path: "/ws/reports/" + id, RunIds: []string{"run-" + id}, RunSummaries: []core.ReportListRun{{RunID: "run-" + id, Model: model, Engine: "llama.cpp", BundleLabel: "zh-core"}}},
		ReportRef:     pick(remote, "remote://"+nodeID+"/"+id, id), NodeID: nodeID, NodeName: nodeName, IsRemote: remote, SourceOnline: true, CanResume: remote, CanRerun: remote,
	}
}
func t3OSOpsCats(omit bool, sc [3]*[2]int64) ([]core.ReportCategory, core.ReportCounts) {
	ids, lbls := [3]string{"os_windows", "os_linux", "os_macos"}, [3]string{"Windows Ops", "Linux Ops", "macOS Ops"}
	var cats []core.ReportCategory
	var tN, tD, tE int64
	for _, i := range [3]int{2, 1, 0} {
		if sc[i] == nil && omit {
			continue
		}
		var n, d int64
		if sc[i] != nil {
			n, d = sc[i][0], sc[i][1]
		}
		tN, tD, tE = tN+n, tD+d, tE+(10-d)
		cats = append(cats, core.ReportCategory{ID: ids[i], Label: lbls[i], Rate: core.ReportCounts{Numerator: ptr(n), Denominator: ptr(d), Excluded: ptr(10 - d)}})
	}
	return cats, core.ReportCounts{Numerator: ptr(tN), Denominator: ptr(tD), Excluded: ptr(tE)}
}

type t3ShareCardSink struct {
	copied [][]byte
	saved  []string
}

func (s *t3ShareCardSink) CopyPNG(d []byte) error {
	s.copied = append(s.copied, slices.Clone(d))
	return nil
}
func (s *t3ShareCardSink) SavePNG(_ *mygo.Window, _, name string, _ []byte) (string, bool, error) {
	s.saved = append(s.saved, name)
	return "/tmp/" + name, false, nil
}
func t3SampleBatchRuns() []core.ReportRun {
	catIDs := [6]string{"instruction", "extraction", "qa", "math", "classification", "structured"}
	var runs []core.ReportRun
	for _, sp := range []struct {
		id, model, eng string
		passed         int64
		dec, out, rss  float64
		cats           [6]int64
	}{
		{"20261204T080000Z-qwen4", "Qwen4-35B-A3B-Q4_K_M", "llama.cpp", 103, 64.0, 37.3, 30.7, [6]int64{19, 18, 18, 18, 18, 12}},
		{"20261204T081000Z-qwen36", "Qwen3.6-35B-A3B-8bit", "mlx-lm", 104, 31.3, 31.3, 25.6, [6]int64{20, 20, 20, 20, 20, 4}},
		{"20261204T082000Z-qwen80", "Qwen3-Next-80B-A3B-4bit", "mlx-lm", 103, 34.3, 34.3, 16.7, [6]int64{20, 20, 20, 20, 20, 3}},
		{"20261204T083000Z-glm53", "GLM-5.3-Flash-152E-IQ2", "llama.cpp", 102, 20.9, 17.8, 51.7, [6]int64{17, 19, 20, 20, 20, 6}},
	} {
		cs := make([]core.ReportCategory, 6)
		for j, cid := range catIDs {
			cs[j] = core.ReportCategory{ID: cid, Label: cid, Rate: core.ReportCounts{Numerator: ptr(sp.cats[j]), Denominator: ptr(int64(20))}}
		}
		tot, p, d, o := int64(120), sp.passed, sp.dec, sp.out
		runs = append(runs, core.ReportRun{
			Source: core.ReportSource{RunID: sp.id, Path: "/Users/secret-user/results/" + sp.id}, Model: sp.model, ContextSize: ptr(int64(8192)), Facets: core.ReportFacets{BundleLabel: "zh-core · 1.0"},
			Profile:   core.ReportProfile{Engine: core.ReportEngine{BinaryPath: ptr("/Users/secret-user/private/engines/llama-server"), Adapter: sp.eng, Backend: "metal"}, Machine: core.ReportMachine{CPU: ptr("Apple M5 Pro"), MemoryTotalBytes: ptr(int64(64) << 30)}},
			Summary:   inferyard.StudioSummary{CompletionRate: core.ReportCounts{Numerator: &tot, Denominator: &tot}, StopReason: "completed"},
			Dashboard: core.ReportDashboard{Quality: core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: &p, Denominator: &tot}, Complete: true}, Categories: cs, Latency: core.ReportLatency{P50: ptr(2410.0), P95: ptr(6840.0)}, SampledPeakRSSBytes: ptr(sp.rss * float64(1<<30)), SampledMinimumAvailableBytes: ptr(20.5 * float64(1<<30)), Throughput: &core.ReportThroughput{DecodeTokensPerSecond: &d, OutputTokensPerSecond: &o}},
		})
	}
	return runs
}

func TestReportsTabsFiltersCompareAndLeaderboardHeadless(t *testing.T) {
	t.Run("tabs_filters_remote_actions_drawer_and_compare_picker", func(t *testing.T) {
		s, updates := readyState("reports"), make(chan func(), 16)
		s.ctx, s.updateWindow, s.nodes.reportsLoaded = t.Context(), func(fn func()) { updates <- fn }, true
		s.nodes.snapshots = []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: core.LocalNodeID, Transport: core.NodeTransportLocal}, Online: true}, {Record: core.NodeRecord{NodeID: "node-gpu", DisplayName: "Linux GPU", Platform: "linux/amd64"}, Online: true}}
		s.nodes.unifiedReports = []core.UnifiedReportSummary{t3UnifiedReport("local-solo", core.LocalNodeID, core.LocalNodeID, "Alpha-Solo-Q4.gguf", false), t3UnifiedReport("local-sweep", core.LocalNodeID, core.LocalNodeID, "Beta-Sweep-Q4.gguf", false), t3UnifiedReport("rem-1", "node-gpu", "Linux GPU", "Gamma-Remote-Q8.gguf", true)}
		for i, m := range []string{"Alpha-8B.gguf", "Beta-14B.gguf", "Cobalt-4B.gguf", "Delta-7B.gguf", "Echo-3B.gguf", "Falcon-7B.gguf"} {
			s.history.StandaloneRuns = append(s.history.StandaloneRuns, core.RunSummary{RunId: fmt.Sprintf("run-%02d", i), Path: fmt.Sprintf("/ws/results/run-%02d", i), Status: "complete", ModelName: ptr(m), Bundle: ptr("zh-core")})
		}
		sweepReq := core.StandaloneStartRequest{Model: "Beta-Sweep-Q4.gguf", Engine: "llama.cpp", ContextSize: 8192}
		s.sweeps = []core.SweepRecord{{ID: "sweep-101", NodeID: core.LocalNodeID, State: "done", Family: "llama-cpp", Base: sweepReq, Items: []core.SweepItem{{SweepPlanItem: core.SweepPlanItem{Index: 0, Status: "done", Request: sweepReq}, ReportPath: "/ws/reports/local-sweep"}}}}
		var resumedRef, rerunRef, gotL, gotR string
		recAct := func(dst *string, tid string) func(context.Context, string, string) ([]core.RunTask, *core.ApiError) {
			return func(_ context.Context, n, r string) ([]core.RunTask, *core.ApiError) {
				*dst = n + "/" + r
				return []core.RunTask{{TaskId: tid, State: "queued"}}, nil
			}
		}
		s.nodes.resumeRemoteFn, s.nodes.rerunRemoteFn = recAct(&resumedRef, "resume-1"), recAct(&rerunRef, "rerun-1")
		s.nodes.compareReportsFn = func(l, r string) (*core.ReportComparison, *core.ApiError) {
			gotL, gotR = l, r
			q := core.ReportCompareMetrics{Passed: ptr(int64(11)), Valid: ptr(int64(12)), Rate: ptr(11.0 / 12.0)}
			return &core.ReportComparison{LeftRef: l, RightRef: r, LeftQuality: q, RightQuality: q, Runs: []core.ReportCompareRun{{LeftRunID: "r-l", RightRunID: "r-r", Model: "Gamma-Remote-Q8.gguf", LeftModel: "Gamma-Remote-Q8.gguf", RightModel: "Alpha-Solo-Q4.gguf", Left: &core.ReportCompareMetrics{OutputTokensPerSecond: ptr(48.5), LatencyP50Ms: ptr(210.0)}, Right: &core.ReportCompareMetrics{OutputTokensPerSecond: ptr(31.2), LatencyP50Ms: ptr(340.0)}}}}, nil
		}
		tt := t3Render(t, s.view, 1280, 1800)
		for _, tc := range []struct {
			lbl, want string
			tab       int
		}{{tr("common.agent_interaction"), tr("reports.agent_bench.empty_title"), reportsTabAgentBench}, {tr("sweep.tab"), "Beta-Sweep-Q4.gguf", reportsTabSweeps}, {tr("reports.tab.reports"), "Alpha-Solo-Q4.gguf", reportsTabList}} {
			info := requireRole(t, tt, ui.RoleTab, tc.lbl)
			tt.ClickAt(info.Bounds.Center())
			settleFrames(tt)
			t3Assert(t, s.reportsTab == tc.tab, "after %s", tc.lbl)
			requireTexts(t, tt, tc.want)
			if tc.tab == reportsTabAgentBench {
				requireTexts(t, tt, tr("reports.agent_bench.empty_description"), tr("agent_bench.action.new"))
			}
		}
		for _, tc := range [][4]string{{tr("reports.list.filter.standalone"), "standalone", "Alpha-Solo-Q4.gguf", "Beta-Sweep-Q4.gguf"}, {tr("sweep.history.badge"), "sweep", "Beta-Sweep-Q4.gguf", "Alpha-Solo-Q4.gguf"}, {tr("dashboard.history.filter.all"), "", "Gamma-Remote-Q8.gguf", ""}} {
			t3ClickCheck(t, tt, tc[0], func() bool { return s.reportsUI.sourceFilter == tc[1] })
			requireTexts(t, tt, tc[2])
			if tc[3] != "" {
				requireNoTexts(t, tt, tc[3])
			}
		}
		replaceTextBoxInput(t, tt, tr("reports.list.search_placeholder"), "Gamma-Remote", false)
		t3Assert(t, s.reportsUI.query == "Gamma-Remote", "query = %q", s.reportsUI.query)
		requireTexts(t, tt, "Gamma-Remote-Q8.gguf", trf("common.table.filtered_count", "filtered", 1, "total", 3))
		requireNoTexts(t, tt, "Alpha-Solo-Q4.gguf", "Beta-Sweep-Q4.gguf")
		for _, act := range []struct {
			lbl string
			ref *string
		}{{tr("nodes.reports.resume"), &resumedRef}, {tr("nodes.reports.rerun"), &rerunRef}} {
			click(t, tt, act.lbl)
			drainNodeUpdates(t, updates, act.lbl, func() bool { return !s.busy && *act.ref != "" })
			settleFrames(tt)
			t3Assert(t, *act.ref == "node-gpu/rem-1" && s.failure == nil, "remote %s: %q %+v", act.lbl, *act.ref, s.failure)
		}
		t3ClickCheck(t, tt, tr("common.table.clear_filters"), func() bool { return s.reportsUI.query == "" })
		requireTexts(t, tt, "Alpha-Solo-Q4.gguf", "Beta-Sweep-Q4.gguf", "Gamma-Remote-Q8.gguf")
		t3ClickCheck(t, tt, tr("reports.action.create_from_history"), func() bool { return s.reportDialogOpen })
		searchLbl := tr("reports.dialog.sources_list_aria") + " · " + tr("common.select.search_placeholder")
		replaceTextBoxInput(t, tt, searchLbl, "Falcon", false)
		requireTexts(t, tt, "Falcon-7B.gguf")
		requireNoTexts(t, tt, "Alpha-8B.gguf")
		t3ClickCheck(t, tt, "Falcon-7B.gguf", func() bool { return s.reportChoices.Has("/ws/results/run-05") && s.reportChoices.Len() == 1 })
		t3ClickCheck(t, tt, "Falcon-7B.gguf", func() bool { return s.reportChoices.Len() == 0 })
		replaceTextBoxInput(t, tt, searchLbl, "", false)
		t3ClickCheck(t, tt, tr("common.select_all"), func() bool { return s.reportChoices.Len() == 6 })
		t3ClickCheck(t, tt, tr("common.clear_selection"), func() bool { return s.reportChoices.Len() == 0 })
		rlClickSettle(t, tt, "Alpha-8B.gguf")
		t3ClickCheck(t, tt, tr("common.close"), func() bool { return s.reportDiscardConfirm && s.reportDialogOpen })
		requireTexts(t, tt, tr("reports.dialog.discard_title"))
		t3ClickCheck(t, tt, tr("reports.dialog.discard_cancel"), func() bool { return !s.reportDiscardConfirm && s.reportDialogOpen && s.reportChoices.Len() == 1 })
		rlClickSettle(t, tt, tr("common.close"))
		t3ClickCheck(t, tt, tr("reports.dialog.discard_confirm"), func() bool { return !s.reportDiscardConfirm && !s.reportDialogOpen && s.reportChoices.Len() == 0 })
		remRef := "remote://node-gpu/rem-1"
		t3ClickCheck(t, tt, tr("nodes.compare.action"), func() bool {
			return s.nodes.comparePickerOpen && s.nodes.compareLeftRef == "local-solo" && s.nodes.compareRightRef == "local-sweep"
		})
		lblA, lblB, lblC := s.comparisonReportNameFor("local-solo"), s.comparisonReportNameFor("local-sweep"), s.comparisonReportNameFor(remRef)
		rlOpenSelect(t, tt, tr("nodes.compare.left"))
		t3Assert(t, requireRole(t, tt, ui.RoleListItem, lblB).Disabled, "right disabled in left")
		rlPickOption(t, tt, lblC)
		rlOpenSelect(t, tt, tr("nodes.compare.right"))
		t3Assert(t, requireRole(t, tt, ui.RoleListItem, lblC).Disabled, "left disabled in right")
		rlPickOption(t, tt, lblA)
		s.nodes.compareRightRef = remRef
		settleFrames(tt)
		t3Assert(t, requireRole(t, tt, ui.RoleButton, tr("nodes.compare.run")).Disabled, "same-report guard")
		s.nodes.compareRightRef = "local-solo"
		settleFrames(tt)
		click(t, tt, tr("nodes.compare.run"))
		drainNodeUpdates(t, updates, "report comparison", func() bool { return !s.nodes.compareLoading && !s.busy })
		settleFrames(tt)
		t3Assert(t, !s.nodes.comparePickerOpen && s.nodes.compareOpen && gotL == remRef && gotR == "local-solo", "compare: %q/%q", gotL, gotR)
		requireTexts(t, tt, "48.5 tok/s", "31.2 tok/s", "Gamma-Remote-Q8.gguf", "Alpha-Solo-Q4.gguf")

		// Empty Agent Interaction tab CTA opens Benchmark flow directly on Agent Interaction tab.
		s.nodes.compareOpen, s.reportsTab = false, reportsTabAgentBench
		t3Notify(s, tt)
		t3ClickCheck(t, tt, tr("agent_bench.action.new"), func() bool {
			return s.selected == "benchmarks" && s.benchFlowOpen && s.agentBench != nil && s.agentBench.selected
		})
	})

	t.Run("sweeps_tab_renders_single_start_cta_in_empty_and_populated_states", func(t *testing.T) {
		s := readyState("reports")
		s.reportsTab = reportsTabSweeps
		startLbl := tr("sweep.action.start")
		tt := t3Render(t, s.view, 1280, 900)

		requireTexts(t, tt, tr("reports.sweeps.empty_title"), tr("reports.sweeps.empty_description"), startLbl)
		t3Assert(t, countText(tt, startLbl) == 1, "empty sweeps tab should render 1 start CTA, got %d", countText(tt, startLbl))
		emptyBtn := requireRole(t, tt, ui.RoleButton, startLbl)
		t3Assert(t, !emptyBtn.Disabled && emptyBtn.Bounds.Y > 120, "empty CTA should be enabled in empty state card: %+v", emptyBtn)
		t3ClickCheck(t, tt, startLbl, func() bool { return s.selected == "optimize" })

		// When task creation is blocked, the single empty-state CTA stays visible and disabled with tooltip feedback.
		s.selected, s.reportsTab = "reports", reportsTabSweeps
		s.tasks = []core.RunTask{{TaskId: "task-running", State: "running"}}
		t3Notify(s, tt)
		t3Assert(t, countText(tt, startLbl) == 1, "blocked empty sweeps tab should render 1 start CTA, got %d", countText(tt, startLbl))
		blockedBtn := requireRole(t, tt, ui.RoleButton, startLbl)
		t3Assert(t, blockedBtn.Disabled && blockedBtn.Bounds.Y > 120, "blocked empty CTA should be disabled in card: %+v", blockedBtn)

		// Once sweep batches exist, header exposes the single start CTA.
		s.tasks = nil
		sweepReq := core.StandaloneStartRequest{Model: "Beta-Sweep-Q4.gguf", Engine: "llama.cpp", ContextSize: 8192}
		s.sweeps = []core.SweepRecord{{ID: "sweep-202", NodeID: core.LocalNodeID, State: "done", Family: "llama-cpp", Base: sweepReq, Items: []core.SweepItem{{SweepPlanItem: core.SweepPlanItem{Index: 0, Status: "done", Request: sweepReq}}}}}
		t3Notify(s, tt)
		requireTexts(t, tt, "Beta-Sweep-Q4.gguf", startLbl)
		t3Assert(t, countText(tt, startLbl) == 1, "populated sweeps tab should render 1 header start CTA, got %d", countText(tt, startLbl))
		hdrBtn := requireRole(t, tt, ui.RoleButton, startLbl)
		t3Assert(t, !hdrBtn.Disabled && hdrBtn.Bounds.Y < 100, "populated CTA should be enabled in header: %+v", hdrBtn)
		t3ClickCheck(t, tt, startLbl, func() bool { return s.selected == "optimize" })
	})

	t.Run("leaderboard_filters_sort_secondary_and_reset", func(t *testing.T) {
		t.Setenv("XDG_CACHE_HOME", t.TempDir())
		t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
		s := readyState("leaderboard")
		lb := &s.community.leaderboard
		lb.filters, lb.filtersInited, lb.officialLoaded = defaultLeaderboardFilters(), true, true
		lb.officialRows = []leaderboardRow{
			{Key: "r1", ArtifactID: "qwen3-8b-q4", ModelTitle: "Qwen3 8B", Quantization: "Q4_K_M", HardwareKey: "apple-m4-max-64gb", HardwareLabel: "Apple M4 Max 64GB", Engine: "llama.cpp", Backend: "metal", Suite: "zh-core", ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.92), SpeedTPS: ptr(58.4), Date: "2026-12-10"},
			{Key: "r2", ArtifactID: "qwen3-14b-8bit", ModelTitle: "Qwen3 14B", Quantization: "8bit", HardwareKey: "nvidia-rtx-4090-24gb", HardwareLabel: "NVIDIA RTX 4090 24GB", Engine: "mlx-lm", Backend: "cuda", Suite: "zh-core", ReasoningMode: leaderboardReasonOff, PassRate: ptr(0.86), SpeedTPS: ptr(84.2), Date: "2026-12-11"},
			{Key: "r3", ArtifactID: "deepseek-r1-q4", ModelTitle: "DeepSeek R1", Quantization: "Q4_K_M", HardwareKey: "nvidia-rtx-4090-24gb", HardwareLabel: "NVIDIA RTX 4090 24GB", Engine: "llama.cpp", Backend: "cuda", Suite: "en-core", ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.95), SpeedTPS: ptr(71.0), Date: "2026-12-12"},
		}
		tt := t3Render(t, s.view, 1280, 1400)
		requireTexts(t, tt, "Qwen3 8B", "Qwen3 14B", "DeepSeek R1")
		rlSelectOption(t, tt, tr("community.leaderboard.filter.suite"), "zh-core")
		t3Assert(t, lb.filters.Suite == "zh-core", "suite = %q", lb.filters.Suite)
		requireTexts(t, tt, "Qwen3 8B", "Qwen3 14B")
		requireNoTexts(t, tt, "DeepSeek R1")
		rlSelectOption(t, tt, tr("community.leaderboard.filter.sort"), tr("community.leaderboard.sort.speed"))
		t3Assert(t, lb.filters.SortKey == leaderboardSortSpeed && !lb.filters.SortAsc, "sort")
		t3ClickCheck(t, tt, tr("community.leaderboard.sort.desc"), func() bool { return lb.filters.SortAsc })
		t3ClickCheck(t, tt, tr("community.leaderboard.sort.asc"), func() bool { return !lb.filters.SortAsc })
		rlClickSettle(t, tt, tr("common.filters"))
		for _, sel := range [][2]string{{tr("community.leaderboard.filter.hardware"), "Apple M4 Max 64GB"}, {tr("community.leaderboard.filter.engine"), "llama.cpp"}, {tr("community.leaderboard.filter.quant"), "Q4_K_M"}, {tr("community.leaderboard.filter.group"), tr("community.leaderboard.group.hardware")}} {
			rlSelectOption(t, tt, sel[0], sel[1])
		}
		t3ClickCheck(t, tt, tr("community.leaderboard.reasoning.on"), func() bool {
			return leaderboardSecondaryFilterCount(lb.filters) == 5 && lb.filters.Hardware == "apple-m4-max-64gb" && lb.filters.Engine == "llama.cpp" && lb.filters.Quant == "Q4_K_M" && lb.filters.Reasoning == leaderboardReasonOn && lb.filters.GroupBy == leaderboardGroupHardware
		})
		requireTexts(t, tt, "5", "Qwen3 8B")
		requireNoTexts(t, tt, "Qwen3 14B")
		t3ClickCheck(t, tt, tr("community.leaderboard.filter.reset"), func() bool {
			return lb.filters == defaultLeaderboardFilters() && leaderboardSecondaryFilterCount(lb.filters) == 0
		})
		requireTexts(t, tt, "Qwen3 8B", "Qwen3 14B", "DeepSeek R1")
	})
}

func TestReportsDetailBatchPaginationRetryAndSVGHeadless(t *testing.T) {
	svc, root := newTestService(t, core.UserSettings{})
	t3WriteRuns(t, root, "compare-report", t3SevenRunBatch(t)...)
	_, reports, apiErr := svc.Reports()
	t3Assert(t, apiErr == nil && len(reports) == 1, "seeded reports: len=%d err=%v", len(reports), apiErr)
	s := readyState("reports")
	s.ctx, s.service, s.reports = t.Context(), svc, reports
	s.openReport("compare-report")
	tt := t3Render(t, s.view, 1280, 2200)
	open := func(id string) { s.openReport(id); t3Notify(s, tt) }

	t.Run("batch_overview_nav_expanded_list_and_manual_create", func(t *testing.T) {
		t3Assert(t, s.openedReport != nil && s.openedReport.index != nil && len(s.openedReport.index.Runs) == 7, "7 runs")
		requireTexts(t, tt, tr("reports.batch.title"), trf("reports.list.run_count", "count", 7), "Preview-Model-Q4.gguf", "Qwen3.6-35B-A3B-8bit", "Qwen3.8-Flash-Next-Q2_0", "PolyStrata · 8K", "vLLM · 32K")
		requireNoTexts(t, tt, "local_openai_v1", "9bc1426d6ed44958aa101cc76faee991")
		rlClickSettle(t, tt, "53.8% · 12.25 tok/s")
		requireTexts(t, tt, "69.00 tok/s · 13.84 GiB", "92.3% (12/13)")
		setQ := func(q string) { s.openedReport.runQuery = q; syncTestSignals(tt); tt.Frame() }
		setQ("nonexistent-model-xyz")
		requireTexts(t, tt, tr("reports.detail.search_runs_empty"))
		setQ("polystrata")
		t3ClickCheck(t, tt, "9.90 tok/s · 38.54 GiB", func() bool { return s.openedReport.run == 6 && tt.HasText("PolyStrata · GPU · Metal") })
		t3ClickCheck(t, tt, tr("reports.detail.prev_run"), func() bool { return s.openedReport.run == 5 && tt.HasText("vLLM · GPU · Metal") })
		t3ClickCheck(t, tt, tr("reports.detail.next_run"), func() bool { return s.openedReport.run == 6 })
		t3ClickCheck(t, tt, tr("reports.batch.collapse"), func() bool { return s.openedReport.overviewCollapsed && !tt.HasText("GPT-OSS-20B-MXFP4-Q8") })
		t3ClickCheck(t, tt, tr("reports.batch.expand"), func() bool { return !s.openedReport.overviewCollapsed && tt.HasText("GPT-OSS-20B-MXFP4-Q8") })
		rlClickSettle(t, tt, tr("reports.detail.back"))
		expandToggle := trf("reports.list.expand_runs", "count", 7)
		requireTexts(t, tt, trf("reports.list.multi_model_heading", "model", "Preview-Model-Q4.gguf", "count", 7), expandToggle)
		rlClickSettle(t, tt, expandToggle)
		t3ClickCheck(t, tt, "Qwen3.6-35B-A3B-8bit · vLLM · 32K · "+trf("reports.list.pass_rate", "rate", "12 / 13"), func() bool { return s.openedReport != nil && s.openedReport.run == 5 })
		runA, runB := filepath.Join(root, "results", "hist-a"), filepath.Join(root, "results", "hist-b")
		t3Assert(t, os.CopyFS(runA, os.DirFS(filepath.Join("..", "..", "..", "internal", "reporting", "testdata", "sealed_run"))) == nil && os.CopyFS(runB, os.DirFS(filepath.Join("..", "..", "..", "internal", "reporting", "testdata", "sealed_run_b"))) == nil, "copy sealed_run")
		s.closeOpenedReport()
		s.history = core.RunHistoryResponse{StandaloneRuns: []core.RunSummary{{RunId: "sealed_run", Path: runA, Status: "complete", ModelName: ptr("Fixture-Model-Q4.gguf"), Bundle: ptr("zh-core")}, {RunId: "sealed_run_b", Path: runB, Status: "complete", ModelName: ptr("Fixture-Small-Q4.gguf"), Bundle: ptr("zh-core")}}}
		drain := withWindowUpdates(s, 8)
		t3Notify(s, tt)
		t3ClickCheck(t, tt, tr("reports.action.create_from_history"), func() bool { return s.reportDialogOpen && len(s.historyRuns()) >= 2 })
		s.reportChoices.Add(runA)
		s.reportChoices.Add(runB)
		t3Notify(s, tt)
		click(t, tt, tr("reports.dialog.create"))
		drain(t, 2)
		t3Assert(t, s.lastManualReportID != "", "manual report failed: %+v", s.failure)
		s.updateWindow = nil
		open(s.lastManualReportID)
		rlClickSettle(t, tt, tr("reports.batch.sort_default"))
		t3ClickCheck(t, tt, tr("reports.batch.sort_speed"), func() bool { return s.openedReport.overviewSort == batchOverviewSortSpeed })
	})

	t.Run("requests_filter_case_drawer_pagination_retry_and_pelican_svg", func(t *testing.T) {
		raw, lat := reportFixture(t), 320.0
		mkReq := func(id, cat, q, p, r string) core.ReportRequest {
			return core.ReportRequest{CaseID: id, CategoryLabel: cat, State: "completed", Quality: ptr(q), LatencyMS: &lat, Prompt: ptr(p), Response: ptr(r)}
		}
		reqIdx := t3ParseReport(t, raw)
		reqIdx.Runs[0].Requests = []core.ReportRequest{mkReq("case-pass-01", "math", "pass", "2+2", "4"), mkReq("case-fail-02", "qa", "fail", "Capital of Atlantis?", "Unknown Island"), mkReq("case-unscorable-03", "math", "unscorable", "Paradox", "Incomplete"), mkReq("case-pass-04", "qa", "pass", "Boiling?", "100C"), mkReq("case-fail-05", "math", "fail", "Integrate x", "wrong")}
		reqIdx.Runs[0].Dashboard.Latency.SampleCount, reqIdx.Runs[0].Dashboard.Latency.Excluded = ptr(int64(5)), ptr(int64(0))
		t3WriteRuns(t, root, "req-filter-report", reqIdx.Runs...)
		open("req-filter-report")
		for _, tc := range [][4]string{{tr("reports.quality.pass"), "pass", "case-pass-01", "case-fail-02"}, {tr("reports.quality.fail"), "fail", "case-fail-02", "case-pass-01"}, {tr("reports.quality.unscorable"), "unscorable", "case-unscorable-03", "case-pass-01"}, {tr("dashboard.history.filter.all"), "", "case-pass-01", ""}} {
			t3ClickCheck(t, tt, tc[0], func() bool { return s.openedReport.requestsFilter == tc[1] })
			requireTexts(t, tt, tc[2])
			if tc[3] != "" {
				requireNoTexts(t, tt, tc[3])
			}
		}
		replaceTextBoxInput(t, tt, tr("reports.tables.requests.search_placeholder"), "case-fail-02", false)
		t3Assert(t, s.openedReport.requestsQuery == "case-fail-02", "requestsQuery = %q", s.openedReport.requestsQuery)
		requireNoTexts(t, tt, "case-pass-01")
		t3ClickCheck(t, tt, "case-fail-02", func() bool { return s.openedReport.detailCaseOpen && s.openedReport.detailCaseIndex == 1 })
		requireRole(t, tt, ui.RoleDialog, tr("detail.case_drawer.title"))
		requireTexts(t, tt, "Capital of Atlantis?", "Unknown Island")
		t3KeyCheck(t, tt, 0, ui.KeyEscape, func() bool { return !s.openedReport.detailCaseOpen })
		longIdx := t3ParseReport(t, raw)
		for i := range 52 {
			longIdx.Runs[0].Requests = append(longIdx.Runs[0].Requests, core.ReportRequest{CaseID: fmt.Sprintf("long-case-%03d", i), CategoryLabel: "math", State: "completed"})
		}
		longIdx.Runs[0].Dashboard.Latency.Excluded = ptr(int64(len(longIdx.Runs[0].Requests)) - *longIdx.Runs[0].Dashboard.Latency.SampleCount)
		t3WriteRuns(t, root, "long-report", longIdx.Runs...)
		open("long-report")
		t3Assert(t, tt.HasText("long-case-000") && !tt.HasText("long-case-051"), "page 1")
		t3ClickCheck(t, tt, tr("common.pagination.next_cases"), func() bool { return s.openedReport.requestsPage == 1 && tt.HasText("long-case-051") })
		t3ClickCheck(t, tt, tr("common.pagination.prev_cases"), func() bool { return s.openedReport.requestsPage == 0 })
		brokenPath := filepath.Join(root, "reports", "broken-report", "studio.json")
		writeTestFile(t, brokenPath, []byte("{corrupt json"))
		open("broken-report")
		t3Assert(t, s.openedReport != nil && s.openedReport.failure != nil && tt.HasText(tr("reports.detail.retry_read")), "retry_read banner")
		writeTestFile(t, brokenPath, raw)
		t3ClickCheck(t, tt, tr("reports.detail.retry_read"), func() bool {
			return s.openedReport.failure == nil && s.openedReport.index != nil && len(s.openedReport.index.Runs) > 0
		})
		pelIdx, svgStr, pLat := t3ParseReport(t, raw), t3PelicanSVG, 2480.0
		r0 := &pelIdx.Runs[0]
		r0.Facets.BundleLabel, r0.Dashboard.Categories = inferyard.DefaultBundlePelican+" · 1.0.0", []core.ReportCategory{}
		r0.Dashboard.Quality = core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: ptr(int64(0)), Denominator: ptr(int64(0)), Excluded: ptr(int64(0))}, Reason: ptr("quality_incomplete_or_not_applicable")}
		r0.Summary.CompletionRate, r0.Dashboard.Latency = core.ReportCounts{Numerator: ptr(int64(1)), Denominator: ptr(int64(1)), Excluded: ptr(int64(0))}, core.ReportLatency{SampleCount: ptr(int64(1)), Excluded: ptr(int64(0)), Min: &pLat, P50: &pLat, Max: &pLat}
		r0.Requests = []core.ReportRequest{{CaseID: "svg-pelican-01", CategoryLabel: "svg", State: "completed", Quality: ptr("not_applicable"), LatencyMS: &pLat, Prompt: ptr("Generate SVG"), Response: ptr(svgStr)}}
		r0.SVGOutputs = []core.ReportSVGOutput{{CaseID: "svg-pelican-01", Prompt: "Generate SVG", Status: "ok", SVG: &svgStr, Bytes: int64(len(svgStr))}}
		t3WriteRuns(t, root, "pelican-report", pelIdx.Runs...)
		open("pelican-report")
		requireTexts(t, tt, tr("reports.svg.title"), tr("reports.svg.source_fold"), "svg-pelican-01")
		t3Assert(t, !strings.Contains(strings.Join(tt.Texts(), "\n"), "<svg"), "SVG source collapsed")
		t3ClickCheck(t, tt, tr("reports.svg.source_fold"), func() bool { return strings.Contains(strings.Join(tt.Texts(), "\n"), "<svg") })
	})
}

func TestReportSVGPreviewSandboxAndNamespace(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
		ok             bool
	}{
		{"script_sandboxed", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><circle r="6"><animate attributeName="r" values="6;9;6" dur="1s" repeatCount="indefinite"/></circle></svg>`, `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><circle r="6"><animate attributeName="r" values="6;9;6" dur="1s" repeatCount="indefinite"/></circle></svg>`, true},
		{"prefixed_ns", `<svg:svg xmlns:svg="http://www.w3.org/2000/svg"><svg:circle r="4"/></svg:svg>`, `<svg:svg xmlns:svg="http://www.w3.org/2000/svg"><svg:circle r="4"/></svg:svg>`, true},
		{"bare_svg", `<svg viewBox="0 0 64 64"><circle r="6"/></svg>`, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><circle r="6"/></svg>`, true},
		{"empty_double_xmlns", `<svg xmlns="" viewBox="0 0 64 64"><circle r="4"/></svg>`, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><circle r="4"/></svg>`, true},
		{"empty_single_xmlns", `<svg xmlns:xlink="http://www.w3.org/1999/xlink" xmlns=''><circle r="4"/></svg>`, `<svg xmlns:xlink="http://www.w3.org/1999/xlink" xmlns='http://www.w3.org/2000/svg'><circle r="4"/></svg>`, true},
		{"xmlns_in_attr", `<svg aria-label="sample xmlns=''"><circle r="6"/></svg>`, `<svg xmlns="http://www.w3.org/2000/svg" aria-label="sample xmlns=''"><circle r="6"/></svg>`, true},
		{"utf8_bom", "\ufeff<svg><circle r=\"4\"/></svg>", "\ufeff<svg xmlns=\"http://www.w3.org/2000/svg\"><circle r=\"4\"/></svg>", true},
		{"xml_prolog", "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!-- pelican -->\n<svg xmlns:xlink=\"http://www.w3.org/1999/xlink\"><circle r=\"4\"/></svg>", "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!-- pelican -->\n<svg xmlns=\"http://www.w3.org/2000/svg\" xmlns:xlink=\"http://www.w3.org/1999/xlink\"><circle r=\"4\"/></svg>", true},
		{"iso_8859_1", `<?xml version="1.0" encoding="ISO-8859-1"?><svg><circle r="4"/></svg>`, `<?xml version="1.0" encoding="ISO-8859-1"?><svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`, true},
		{"us_ascii", `<?xml version="1.0" encoding="US-ASCII"?><svg><circle r="4"/></svg>`, `<?xml version="1.0" encoding="US-ASCII"?><svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`, true},
		{"non_svg_ns", `<svg xmlns="http://example.com"><circle r="4"/></svg>`, "", false},
		{"empty", "", "", false},
		{"oversized", strings.Repeat("a", inferyard.StudioMaxSVGBytes+1), "", false},
	} {
		doc, gotOK := buildSVGPreviewHTML(tc.in)
		t3Assert(t, gotOK == tc.ok, "%s: ok=%v want %v", tc.name, gotOK, tc.ok)
		if gotOK {
			t3Assert(t, strings.Contains(doc, "default-src 'none'; img-src data:; style-src 'unsafe-inline';") && !strings.Contains(doc, "<svg") && !strings.Contains(doc, "<script>"), "%s: CSP/raw leak", tc.name)
			_, rest, ok := strings.Cut(doc, `src="data:image/svg+xml;base64,`)
			b64, _, ok2 := strings.Cut(rest, `"`)
			raw, err := base64.StdEncoding.DecodeString(b64)
			t3Assert(t, ok && ok2 && err == nil && string(raw) == tc.want, "%s: embedded = %q want %q", tc.name, string(raw), tc.want)
		}
	}
}

func TestOSOpsBreakdownDisplayIncompleteAndStudioHeadless(t *testing.T) {
	t.Run("canonical_order_missing_median_sort_and_community_surfaces", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		cats, _ := t3OSOpsCats(true, [3]*[2]int64{nil, {8, 10}, {9, 10}})
		bd := osOpsBreakdownFromCategories(cats)
		t3Assert(t, bd.Any && bd.Items[0].ID == "os_windows" && bd.Items[1].ID == "os_linux" && bd.Items[2].ID == "os_macos" && !bd.Items[0].HasValue && bd.Items[0].PassRate == nil && formatOSOpsMetricCell(bd.Items[0]) == "—" && formatOSOpsMetricCell(bd.Items[1]) == "8/10 · 80%" && formatOSOpsMetricCell(bd.Items[2]) == "9/10 · 90%", "bd = %+v", bd)
		med := osOpsBreakdownFromMedianRates(map[string]float64{"os_macos": 0.9, "os_windows": 0.6})
		t3Assert(t, formatOSOpsMetricCell(med.Items[0]) == "60.0%" && formatOSOpsMetricCell(med.Items[1]) == "—" && formatOSOpsMetricCell(med.Items[2]) == "90.0%", "med = %+v", med)
		sortRows := []leaderboardRow{{Key: "missing", Suite: "zh-os-ops"}, {Key: "low", Suite: "zh-os-ops", CategoryScores: map[string]catalog.CategoryScore{"os_windows": {Passed: 4, Total: 10, PassRate: 0.4}}}, {Key: "high", Suite: "zh-os-ops", CategoryScores: map[string]catalog.CategoryScore{"os_windows": {Passed: 8, Total: 10, PassRate: 0.8}}}}
		desc, asc := sortLeaderboardRows(sortRows, leaderboardSortOSWindows, false), sortLeaderboardRows(sortRows, leaderboardSortOSWindows, true)
		t3Assert(t, desc[0].Key == "high" && desc[2].Key == "missing" && asc[0].Key == "low" && asc[2].Key == "missing", "sort wrong")
		s := readyState("leaderboard")
		lb := s.ensureLeaderboardInited()
		catScores := map[string]catalog.CategoryScore{"os_windows": {Passed: 6, Total: 10, PassRate: 0.6}, "os_linux": {Passed: 8, Total: 10, PassRate: 0.8}, "os_macos": {Passed: 9, Total: 10, PassRate: 0.9}}
		commScores := map[string]community.CategoryScore{"os_windows": {Passed: 6, Total: 10, PassRate: 0.6}, "os_linux": {Passed: 8, Total: 10, PassRate: 0.8}, "os_macos": {Passed: 9, Total: 10, PassRate: 0.9}}
		lb.officialRows = []leaderboardRow{
			{Key: "o1", ArtifactID: "model-fable5", ModelTitle: "Qwen4 Fable-5", Quantization: "Q4_K_M", HardwareKey: "apple-m5", HardwareLabel: "Apple M5 Pro 64GB", Engine: "llama-cpp", Backend: "metal", Suite: "zh-os-ops", BundleVersion: "1.0.0", ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.7667), Passed: ptr(23), Total: ptr(30), SpeedTPS: ptr(66.98), CategoryScores: catScores},
			{Key: "o2", ArtifactID: "model-partial", ModelTitle: "Partial Model", HardwareKey: "apple-m5", HardwareLabel: "Apple M5 Pro 64GB", Engine: "llama-cpp", Backend: "metal", Suite: "zh-os-ops", BundleVersion: "1.0.0", ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.85), Passed: ptr(17), Total: ptr(20), SpeedTPS: ptr(50.0), CategoryScores: map[string]catalog.CategoryScore{"os_linux": {Passed: 8, Total: 10, PassRate: 0.8}, "os_macos": {Passed: 9, Total: 10, PassRate: 0.9}}},
			{Key: "o3", ArtifactID: "model-core", ModelTitle: "Core Only Model", HardwareKey: "apple-m5", HardwareLabel: "Apple M5 Pro 64GB", Engine: "llama-cpp", Backend: "metal", Suite: "zh-core", BundleVersion: "3.1.0", ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.95), Passed: ptr(114), Total: ptr(120), SpeedTPS: ptr(70.0)},
		}
		tt := t3Render(t, s.view, 1280, 960)
		osStrip := []string{"Windows", "6/10 · 60%", "Linux", "8/10 · 80%", "macOS", "9/10 · 90%"}
		requireTexts(t, tt, append(slices.Clone(osStrip), "Core Only Model")...)
		lb.filters.Suite = "zh-os-ops"
		t3Notify(s, tt)
		requireTexts(t, tt, append(slices.Clone(osStrip), "—")...)
		requireNoTexts(t, tt, "Core Only Model")
		lb.tab, lb.publicLoaded, lb.aggregates = leaderboardTabAggregates, true, []community.AggregateEntry{{ArtifactID: "model-fable5", HardwareClass: "apple-m5", Engine: "llama-cpp", Backend: "metal", Suite: "zh-os-ops", BundleVersion: "1.0.0", ReasoningMode: "on", SpeedMetric: "decode_tps", MedianTPS: ptr(66.9), MedianPassRate: ptr(0.7667), SampleCount: 3, ContributorCount: 2, MedianCategoryPassRates: map[string]float64{"os_windows": 0.6, "os_linux": 0.8, "os_macos": 0.9}}}
		t3Notify(s, tt)
		requireTexts(t, tt, "60.0%", "80.0%", "90.0%")
		s.community.publicUser = publicUserUIState{login: "alice", loadedLogin: "alice", returnPage: "leaderboard", profile: &community.PublicUserProfile{GitHubLogin: "alice", DisplayName: "Alice Ops"}, submissions: []community.PublicSubmission{{ID: 55, ArtifactID: "model-fable5", ModelTitle: "Qwen4 Fable-5", Engine: "llama-cpp", Backend: "metal", Suite: "zh-os-ops", BundleVersion: "1.0.0", ReasoningMode: "on", SpeedMetric: "decode_tps", SpeedTPS: ptr(66.98), Passed: ptr(23), Total: ptr(30), PassRate: ptr(0.7667), HardwareLabel: "Apple M5 Pro 64GB", SubmitterLogin: "alice", CategoryScores: commScores}}}
		t3Notify(s, tt)
		requireTexts(t, tt, append([]string{"Alice Ops"}, osStrip...)...)
		s.clearPublicUserState()
		sp := &s.community.space
		sp.submissions = []community.MySubmission{{ID: 42, ArtifactID: "model-fable5", Engine: "llama-cpp", Backend: "metal", Suite: "zh-os-ops", BundleVersion: "1.0.0", ReasoningMode: "on", Passed: ptr(23), Total: ptr(30), PassRate: ptr(0.7667), SpeedTPS: ptr(66.98), HardwareLabel: "Apple M5 Pro 64GB", Visibility: "public", Status: "approved", CreatedAt: "2026-12-16T00:00:00Z", CategoryScores: commScores}}
		requireTexts(t, t3Render(t, func() { s.renderSpaceSubmissionsList(sp) }, 1100, 600), osStrip...)
	})

	t.Run("report_detail_batch_compare_submission_and_incomplete", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		svc, root := newTestService(t, core.UserSettings{})
		baseRaw, sc689 := reportFixture(t), [3]*[2]int64{{6, 10}, {8, 10}, {9, 10}}
		mk := func(id, m string, comp, omit bool, sc [3]*[2]int64) core.ReportRun {
			run := t3ParseReport(t, baseRaw).Runs[0]
			cats, cnt := t3OSOpsCats(omit, sc)
			run.Source.RunID, run.Source.Path, run.Model, run.Profile.Title, run.Facets.BundleLabel = id, filepath.Join(root, "results", id), m, ptr(m), "zh-os-ops · 1.0.0"
			run.Dashboard.Quality, run.Dashboard.Categories = core.ReportQuality{StudioCounts: cnt, Complete: comp, Reason: pick(comp, (*string)(nil), ptr("incomplete_run"))}, cats
			return run
		}
		t3WriteRuns(t, root, "os-ops-single", mk("r-single", "Qwen4-Fable5", true, true, sc689))
		t3WriteRuns(t, root, "os-ops-batch", mk("r-b1", "Model-A", true, true, sc689), mk("r-b2", "Model-B", true, true, [3]*[2]int64{nil, {7, 10}, {10, 10}}))
		t3WriteRuns(t, root, "mixed-batch", t3ParseReport(t, baseRaw).Runs[0], mk("r-mix", "Mixed-OS-Model", true, true, sc689))
		_, reports, apiErr := svc.Reports()
		t3Assert(t, apiErr == nil && len(reports) == 3, "reports: %d %v", len(reports), apiErr)
		s := readyState("reports")
		s.ctx, s.service, s.reports, s.expandedReportCards = t.Context(), svc, reports, map[string]bool{"unified-report-os-ops-batch": true}
		requireTexts(t, t3Render(t, s.reportsTableView, 1280, 1200), "Qwen4-Fable5", "Model-B", "Windows", "6/10", "Linux", "8/10", "macOS", "9/10", "7/10", "10/10")
		requireTexts(t, t3Render(t, s.reportsTableView, 540, 1400), "Model-B", "7/10", "10/10")
		s.openReport("os-ops-single")
		tt := t3Render(t, s.view, 1400, 1600)
		open := func(id string) { s.openReport(id); t3Notify(s, tt) }
		requireTexts(t, tt, "Windows", "6 / 10", "60%", "Linux", "8 / 10", "80%", "macOS", "9 / 10", "90%")
		open("os-ops-batch")
		t3Assert(t, s.openedReport.batchFacets().allOSOps && s.openedReport.batchFacets().hasOSOps, "allOSOps")
		requireTexts(t, tt, "Windows", "Linux", "macOS", "6/10 · 60%", "7/10 · 70%", "10/10 · 100%", "—")
		open("mixed-batch")
		mf := s.openedReport.batchFacets()
		t3Assert(t, !mf.allOSOps && mf.hasOSOps && mf.multiBundle, "mixed = %+v", mf)
		requireTexts(t, tt, "Windows 6/10 · Linux 8/10 · macOS 9/10")
		t3WriteRuns(t, root, "cmp-l", mk("ca", "Qwen4-Fable5", true, true, sc689))
		t3WriteRuns(t, root, "cmp-r", mk("cb", "Qwen4-Fable5", true, true, [3]*[2]int64{{8, 10}, {8, 10}, {8, 10}}))
		cmpRes, apiErr := svc.CompareReports("cmp-l", "cmp-r")
		t3Assert(t, apiErr == nil, "CompareReports: %v", apiErr)
		s.nodes.compareOpen, s.nodes.comparison = true, cmpRes
		requireTexts(t, t3Render(t, s.reportCompareView, 1280, 1200), tr("nodes.compare.os_breakdown"), "Windows", "60.0% (6/10)", "80.0% (8/10)", "+20.0%", "Linux", "80.0% (8/10)", "0.0%", "macOS", "90.0% (9/10)", "-10.0%")
		s.nodes.compareOpen = false
		runDir, sum := filepath.Join(t.TempDir(), "sealed-os-ops"), sha256.Sum256(nil)
		writeTestFile(t, filepath.Join(runDir, "events.jsonl"), nil)
		man, _ := json.Marshal(map[string]any{"schema_version": 3, "run_id": "sealed-os-ops", "sealed": true, "files": map[string]any{"events.jsonl": map[string]any{"sha256": hex.EncodeToString(sum[:]), "bytes": 0, "derived": false}}})
		writeTestFile(t, filepath.Join(runDir, "manifest.json"), man)
		subCats, subCnt := t3OSOpsCats(true, sc689)
		payload, err := buildSubmissionFromReportRun(runDir, core.ReportRun{Model: "model-qwen3-0.6b-q8", Facets: core.ReportFacets{BundleLabel: "zh-os-ops · 1.0.0"}, Profile: core.ReportProfile{Engine: core.ReportEngine{Family: ptr("llama-cpp"), Backend: "metal"}, Machine: core.ReportMachine{CPU: ptr("Apple M5 Pro")}}, Dashboard: core.ReportDashboard{Quality: core.ReportQuality{StudioCounts: subCnt, Complete: true}, Categories: subCats}}, "public", "")
		t3Assert(t, err == nil && payload.Suite == "zh-os-ops" && len(payload.CategoryScores) == 3 && payload.CategoryScores["os_windows"].Passed == 6 && payload.CategoryScores["os_linux"].Passed == 8 && payload.CategoryScores["os_macos"].Passed == 9 && strings.TrimSpace(payload.SourceManifestSHA256) != "", "payload = %+v err=%v", payload, err)
		pRun, zRun := mk("r-p", "Partial-Model", false, false, [3]*[2]int64{{0, 1}, nil, nil}), mk("r-z", "Zero-Model", true, false, [3]*[2]int64{{0, 10}, {0, 10}, {0, 10}})
		t3WriteRuns(t, root, "os-inc-batch", pRun, zRun)
		t3WriteRuns(t, root, "os-inc-p", pRun)
		t3WriteRuns(t, root, "os-inc-z", zRun)
		open("os-inc-batch")
		requireTexts(t, tt, "0/1", "0/10 · 0%")
		requireNoTexts(t, tt, "0/1 · 0%", "0/1 · 0.0%")
		cmpInc, apiErr := svc.CompareReports("os-inc-p", "os-inc-z")
		t3Assert(t, apiErr == nil && len(cmpInc.Runs) == 1, "cmpInc: %v", apiErr)
		ttCmp := t3Render(t, func() { s.compareRunCategoriesCard(0, cmpInc.Runs[0], "Partial", "Complete") }, 1280, 900)
		requireTexts(t, ttCmp, "Windows", "0/1", "0.0% (0/10)", "—")
		requireNoTexts(t, ttCmp, "0.0% (0/1)")
		t3Assert(t, !slices.ContainsFunc(ttCmp.Texts(), func(s string) bool { return strings.TrimSpace(s) == "0.0%" }), "incomplete delta rendered 0.0%%")
	})

	t.Run("bundle_canonical_context_floor_and_remote_reuse", func(t *testing.T) {
		t3Assert(t, inferyard.CanonicalBundleName("zh-os-ops-v1") == inferyard.DefaultBundleOSOps && inferyard.CanonicalBundleName("zh-svg-pelican-v1") == inferyard.DefaultBundlePelican, "canonical names")
		s := testState()
		s.progress = &inferyard.WorkspaceProgress{Bundles: []inferyard.BundleProgress{{Bundle: inferyard.DefaultBundleCore, Phase: "candidate_missing"}, {Bundle: inferyard.DefaultBundlePelican, Phase: "candidate_missing"}, {Bundle: inferyard.DefaultBundleOSOps, Phase: "candidate_missing"}}}
		s.selectedBundles, s.settings.Effective.ReasoningMode = map[string]bool{inferyard.DefaultBundleCore: false, inferyard.DefaultBundlePelican: false, inferyard.DefaultBundleOSOps: true}, core.ReasoningModeOn
		t3Assert(t, s.minReusableStandaloneContext("polystrata", core.ModelAsset{}, false) == defaultBenchmarkContextSize, "reasoning on ctx")
		s.settings.Effective.ReasoningMode = core.ReasoningModeOff
		t3Assert(t, s.minReusableStandaloneContext("polystrata", core.ModelAsset{}, false) == engineMinReusableContext("polystrata"), "reasoning off ctx")
		mkRemote := func() (*viewState, chan func(), **core.RemoteCandidateBenchmarkRequest) {
			sr, u := seedHeadlessNodesState("benchmarks", true), make(chan func(), 32)
			var capReq *core.RemoteCandidateBenchmarkRequest
			sr.updateWindow = func(fn func()) { u <- fn }
			sr.nodes.startCandidateBenchmarkFn = func(_ context.Context, _ string, req core.RemoteCandidateBenchmarkRequest) (core.RunTask, *core.ApiError) {
				capReq = ptr(req)
				return core.RunTask{TaskId: "rem-1", Kind: "run", State: "running", Bundle: ptr(req.Bundles[0])}, nil
			}
			return sr, u, &capReq
		}
		sr, u, capPtr := mkRemote()
		sr.openRemoteNewBenchmark()
		tt := t3Render(t, sr.view, 1280, 1200)
		requireTexts(t, tt, inferyard.DefaultBundleCore, inferyard.DefaultBundlePelican, inferyard.DefaultBundleOSOps)
		t3Assert(t, slices.Equal(sr.remoteSelectedBundleIDs(), []string{inferyard.DefaultBundleCore}), "default remote bundles")
		t3ClickCheck(t, tt, inferyard.DefaultBundleOSOps, func() bool {
			return slices.Equal(sr.remoteSelectedBundleIDs(), []string{inferyard.DefaultBundleCore, inferyard.DefaultBundleOSOps})
		})
		click(t, tt, tr("dashboard.candidate.start"))
		drainNodeUpdates(t, u, "remote start", func() bool { return !sr.busy && *capPtr != nil })
		t3Assert(t, slices.Equal((*capPtr).Bundles, []string{inferyard.DefaultBundleCore, inferyard.DefaultBundleOSOps}), "bundles = %v", (*capPtr).Bundles)
		polySnap := testNodeAssetsJSON(`D:\InferYard\workspace\models`, []inferyard.ScannedModel{{Name: "Qwen3-32B-Q4_K_M", Format: "gguf", Architecture: ptr("qwen35moe"), Available: true, SizeBytes: ptr(int64(12 << 30)), ContextLength: ptr(int64(32768)), Path: `D:\InferYard\workspace\models\Qwen3-32B-Q4_K_M.gguf`}}, []inferyard.ScannedEngine{{Path: `D:\InferYard\workspace\engines\polystrata\polystrata.exe`, Family: "polystrata", Version: "1.0", Distribution: "1.0-cuda", InstallMode: "binary", Managed: ptr(true)}})
		for _, tc := range []struct {
			ctx       int64
			reasoning string
			wantReuse string
		}{{4096, core.ReasoningModeOn, ""}, {4096, core.ReasoningModeOff, "svc-poly"}, {8192, core.ReasoningModeOn, "svc-poly"}} {
			s2, u2, gotPtr := mkRemote()
			s2.settings.Effective.ReasoningMode, s2.nodes.snapshots[1].AssetsSnapshot.Snapshot = tc.reasoning, polySnap
			s2.openRemoteNewBenchmark()
			engName := s2.activeRegistry().Engines[0].Name
			s2.nodes.snapshots[1].Services = []core.EngineState{{ServiceID: "svc-poly", State: "running", ModelName: "Qwen3-32B-Q4_K_M", EngineName: engName, Family: "polystrata", ContextSize: tc.ctx, Port: 48857}}
			s2.model, s2.engine, s2.selectedBundles = "Qwen3-32B-Q4_K_M", engName, map[string]bool{inferyard.DefaultBundleCore: false, inferyard.DefaultBundlePelican: false, inferyard.DefaultBundleOSOps: true}
			click(t, t3Render(t, s2.view, 1280, 1200), tr("dashboard.candidate.start"))
			drainNodeUpdates(t, u2, "remote poly start", func() bool { return !s2.busy && *gotPtr != nil })
			t3Assert(t, (*gotPtr).ReuseServiceID == tc.wantReuse, "ctx=%d %s reuse=%q", tc.ctx, tc.reasoning, (*gotPtr).ReuseServiceID)
		}
	})
}

func TestShareCardRenderingDialogAndInteractionsHeadless(t *testing.T) {
	runs := t3SampleBatchRuns()
	t.Run("redaction_missing_metrics_and_compare_card", func(t *testing.T) {
		run := runs[0]
		run.Dashboard.Throughput, run.Dashboard.SampledPeakRSSBytes, run.Dashboard.Latency.P50 = nil, nil, nil
		spec := buildSingleRunShareCard(l10n.LanguageZhHans, run, "")
		joined := strings.Join([]string{spec.Kicker, spec.Title, spec.Subtitle, spec.Hardware, spec.BundleLabel, spec.SuggestedFilename}, " ")
		t3Assert(t, !strings.Contains(joined, "secret-user") && !strings.Contains(joined, "/Users/") && spec.Entries[0].DecodeTPS == nil && spec.Entries[0].OutputTPS == nil && spec.Entries[0].PeakMemGiB == nil, "single spec: %q", joined)
		opts := shareCardOptions{Template: shareTemplateSingle, Ratio: shareRatioLandscape, ThemeMode: core.ThemeLight, Accent: core.AccentCobalt, HideHardware: true, Locale: l10n.LanguageZhHans}
		t3Assert(t, !strings.Contains(shareCardHardwareText(spec, opts), "M5 Pro"), "HideHardware leaked")
		pngBytes, img, err := renderShareCardPNG(spec, opts)
		t3Assert(t, err == nil && len(pngBytes) > 0 && img.Bounds().Dx() == shareCardCanvasWidth(shareRatioLandscape)*int(shareCardRenderScale), "render: %v", err)
		m := &core.ReportCompareMetrics{Passed: ptr(int64(103)), Valid: ptr(int64(120)), Rate: ptr(103.0 / 120), DecodeTokensPerSecond: ptr(64.0)}
		cspec := buildCompareShareCard(l10n.LanguageZhHans, &core.ReportComparison{
			LeftRef: "remote:node-secret-host/report-1", RightRef: "local-report-2", LeftBackend: "cuda", RightBackend: "metal",
			Runs:  []core.ReportCompareRun{{LeftModel: "/Users/alice/private/Qwen4-35B-A3B.gguf", RightModel: `C:\Users\bob\models\Qwen4-35B-A3B.gguf`, SpeedMetric: "decode", Left: m, Right: m}},
			Cases: []core.ReportCompareCase{{CaseID: "c1", Left: &core.ReportRequest{CategoryLabel: "math", State: "completed", Quality: ptr("pass")}, Right: &core.ReportRequest{CategoryLabel: "math", State: "failed"}}, {CaseID: "c2", Left: &core.ReportRequest{CategoryLabel: "math", State: "failed"}, Right: &core.ReportRequest{CategoryLabel: "math", State: "completed", Quality: ptr("pass")}}},
		})
		allText := strings.Join([]string{cspec.Title, cspec.Subtitle, cspec.Hardware, cspec.SuggestedFilename, cspec.Entries[0].Name, cspec.Entries[0].Subtitle, cspec.Entries[1].Name, cspec.Entries[1].Subtitle}, " ")
		t3Assert(t, !slices.ContainsFunc([]string{"secret-host", "alice", "bob", "/Users/", `C:\Users`}, func(b string) bool { return strings.Contains(allText, b) }), "compare leaked: %q", allText)
		t3Assert(t, cspec.Hardware == "" && cspec.Entries[0].Name != cspec.Entries[1].Name && len(cspec.Entries[0].Categories) == 1 && cspec.Entries[0].Categories[0].Passed == 1 && cspec.Entries[0].Categories[0].Total == 2 && len(cspec.Entries[1].Categories) == 1 && cspec.Entries[1].Categories[0].Passed == 1 && cspec.Entries[1].Categories[0].Total == 2, "compare entries = %+v", cspec.Entries)

		abSpec := buildAgentBenchShareCard(l10n.LanguageZhHans, &agentTask{
			model: "Qwen4-35B.gguf", engine: "unknown", selectionEngine: "llama-cpp", agentID: "dima", context: 204800, startedAt: "2026-12-25T01:00:00Z",
			result: &agentRes{
				Metrics: &agentbench.CommunityAgentMetrics{
					ColdPrefillTPS: ptr(1200.0), ColdTTFTS: ptr(32.5), WarmTTFTP50MS: ptr(210.0), CacheHitRate: ptr(0.92), DecodeTPSMedian: ptr(49.9),
					DecodeCurve: []agentbench.DecodeCurvePoint{{Bucket: "128k", DecodeTPSMedian: ptr(51.2)}, {Bucket: "160k", DecodeTPSMedian: ptr(49.9)}},
				},
				Verification: &agentbench.VerificationResult{PassedCount: 5, TotalCount: 5},
			},
		}, "Apple M4 Max 64GB")
		t3Assert(t, abSpec.BundleLabel == l10n.T(l10n.LanguageZhHans, "common.agent_interaction") && strings.Contains(abSpec.Subtitle, "llama.cpp") && !strings.Contains(abSpec.Subtitle, "unknown") && abSpec.Agent != nil && len(abSpec.Entries) == 0 && len(abSpec.Agent.DecodeCurve) == 2 && abSpec.Agent.DecodeCurve[0].Bucket == "128K" && abSpec.Agent.DecodeCurve[1].Bucket == "160K", "agent share card spec = %+v", abSpec)
		abPNG, _, abErr := renderShareCardPNG(abSpec, opts)
		t3Assert(t, abErr == nil && len(abPNG) > 0, "render agent share card: %v", abErr)
	})
	t.Run("dialog_controls_export_two_step_esc_and_stale_retry", func(t *testing.T) {
		sink, s := &t3ShareCardSink{}, readyState("reports")
		s.shareCardSink, s.openedReport = sink, &reportViewState{reference: "batch-1", index: &core.ReportIndex{Runs: runs}}
		s.openShareCard(buildBatchReportShareCard(l10n.CurrentLocale(), runs, 0, "Apple M4 Max 64GB"))
		st := s.shareCard
		t3Assert(t, st != nil && st.open && st.canExport() && len(st.pngBytes) > 0 && st.preview != nil, "share card not ready")
		tt := t3Render(t, s.shareCardDialog, 1280, 900)
		for _, tc := range [][2]string{{tr("common.theme.light"), core.ThemeLight}, {tr("common.theme.dark"), core.ThemeDark}, {tr("share_card.theme.follow"), core.ThemeSystem}} {
			t3ClickCheck(t, tt, tc[0], func() bool { return st.opts.ThemeMode == tc[1] && st.canExport() })
		}
		t3ClickCheck(t, tt, tr("share_card.field.hide_hardware"), func() bool { return st.opts.HideHardware && st.canExport() })
		t3ClickCheck(t, tt, tr("share_card.field.hide_hardware"), func() bool { return !st.opts.HideHardware })
		rlClickSettle(t, tt, tr("share_card.template.leaderboard"))
		rankMetrics := shareCardRankMetrics(st.spec.Entries)
		t3ClickCheck(t, tt, tr("common.metric.score"), func() bool { return st.opts.RankByScore })
		t3ClickCheck(t, tt, tr(shareCardMetricKey(rankMetrics[0])), func() bool { return !st.opts.RankByScore })
		t3ClickCheck(t, tt, tr("share_card.template.pareto"), func() bool { return st.opts.Template == shareTemplatePareto })
		rlClickSettle(t, tt, tr("share_card.ratio.portrait"))
		t3Assert(t, st.opts.Ratio == shareRatioPortrait && st.imgW == shareCardCanvasWidth(shareRatioPortrait)*int(shareCardRenderScale), "portrait width = %d", st.imgW)
		rlClickSettle(t, tt, tr("share_card.dialog.copy"))
		rlClickSettle(t, tt, tr("share_card.dialog.save"))
		t3Assert(t, len(sink.copied) == 1 && len(sink.saved) == 1 && strings.HasSuffix(sink.saved[0], ".png") && (len(s.pendingToasts) > 0 || s.activeToastID != ""), "export sink/toast")
		t3ClickCheck(t, tt, tr("share_card.dialog.zoom"), func() bool { return st.zoomed && st.open })
		requireTexts(t, tt, tr("share_card.dialog.edit"))
		t3KeyCheck(t, tt, 0, ui.KeyEscape, func() bool { return !st.zoomed && st.open })
		t3KeyCheck(t, tt, 0, ui.KeyEscape, func() bool { return !st.open })
		sink.copied, sink.saved = nil, nil
		s.openShareCard(buildSingleRunShareCard(l10n.CurrentLocale(), runs[0], ""))
		st, updates := s.shareCard, make(chan func(), 1)
		s.updateWindow, st.opts.ThemeMode = func(cb func()) { updates <- cb }, core.ThemeDark
		s.triggerShareCardRender()
		s.copyShareCardImage()
		s.saveShareCardImage()
		t3Assert(t, !st.canExport() && len(sink.copied) == 0 && len(sink.saved) == 0, "exported stale image")
		(<-updates)()
		t3Assert(t, st.canExport(), "new preview not ready")
		s.updateWindow = nil
		entries := st.spec.Entries
		st.spec.Entries = nil
		s.triggerShareCardRender()
		t3Notify(s, tt)
		t3Assert(t, !st.canExport() && st.preview == nil && requireRole(t, tt, ui.RoleButton, tr("share_card.dialog.copy")).Disabled, "failed render exposed old PNG")
		st.spec.Entries = entries
		t3ClickCheck(t, tt, tr("common.retry"), func() bool { return st.canExport() && st.renderErr == "" })
	})
	t.Run("header_zoom_button_triggers_view_refresh", func(t *testing.T) {
		s := readyState("reports")
		s.openShareCard(buildSingleRunShareCard(l10n.CurrentLocale(), runs[0], "Apple M4 Max 64GB"))
		t3Assert(t, s.shareCard != nil && s.shareCard.canExport(), "share card not ready")
		tt := renderThemed(s.view, 1280, 900)
		t.Cleanup(tt.Close)
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("share_card.dialog.zoom"))
		t3Assert(t, s.shareCard.zoomed, "header zoom click did not toggle zoomed")
		requireTexts(t, tt, tr("share_card.dialog.edit"))
		overlayClickSettle(t, tt, tr("share_card.dialog.edit"))
		t3Assert(t, !s.shareCard.zoomed, "header edit click did not unzoom")
		requireTexts(t, tt, tr("share_card.dialog.zoom"))
	})
}
