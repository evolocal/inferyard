package pages

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestSweepLauncherBuildsAxesPlanAndBase(t *testing.T) {
	s := sweepLauncherState()
	l := s.sweepState()
	l.values[core.RunParamKVCacheType] = map[string]bool{"f16": true, "q8_0": true}
	l.values[core.RunParamFlashAttn] = map[string]bool{"off": true}
	if axes := s.sweepAxes(); len(axes) != 2 || axes[0].Field != core.RunParamFlashAttn || axes[1].Field != core.RunParamKVCacheType || !slices.Equal(axes[1].Values, []string{"f16", "q8_0"}) {
		t.Fatalf("axes %+v", axes)
	}
	s.refreshSweepPlan()
	if l.planErr != nil || l.plan == nil || len(l.plan.Items) != 2 || sweepPendingCount(l.plan) != 1 {
		t.Fatalf("plan %+v err %v", l.plan, l.planErr)
	}
	if l.plan.Items[1].Reason != core.SweepExcludeInvalidCombo {
		t.Fatalf("q8_0 with FA off not excluded: %+v", l.plan.Items[1])
	}
	l.presetChoice, l.tier = "daily", serviceParamsTierMemory
	if base := s.sweepBaseRequest(); base.PresetName != "daily" || strings.Join(base.ExtraArgs, " ") != "-fa on -ctk q8_0 -ctv q8_0 --keep" || base.ContextSize != 32768 {
		t.Fatalf("tier base %+v", base)
	}
	l.tier = ""
	if base := s.sweepBaseRequest(); base.PresetName != "daily" || strings.Join(base.ExtraArgs, " ") != "-ctk f16 --keep" {
		t.Fatalf("named preset base %+v", base)
	}
	s.ready.CLI.Status = "missing"
	if s.sweepStartBlockReason() == "" {
		t.Fatal("start allowed without environment")
	}
}

func TestSweepLauncherRendersAndBlocksUnsupportedEngine(t *testing.T) {
	s := sweepLauncherState()
	s.sweepState().values[core.SweepAxisContextSize] = map[string]bool{"8192": true, "16384": true}
	tt := testUI(func(c *ui.Context) { s.sweepSelection(c) }, 1280, 1200)
	tt.Frame()
	if s.sweepState().plan == nil || len(s.sweepState().plan.Items) != 2 {
		t.Fatalf("render did not plan: %+v", s.sweepState().plan)
	}
	s.engine = "PolyStrata"
	tt.Frame()
	if axes := s.sweepAxes(); len(axes) != 0 {
		t.Fatalf("unsupported engine produced axes %+v", axes)
	}
	if opts := sweepAxisOptions(core.SweepAxisContextSize, core.ModelAsset{ContextLength: ptr(int64(16384))}, true); len(opts) == 0 || opts[len(opts)-1].value != "16384" {
		t.Fatalf("context options not clamped: %+v", opts)
	}
}

func TestSweepLauncherFixesPresetSwitchTierContextAndManualBase(t *testing.T) {
	s := sweepLauncherState()
	s.registry.Models = append(s.registry.Models, core.ModelAsset{
		Name: "other.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(4 << 30)), ContextLength: ptr(int64(131072)), Path: "/models/other.gguf",
	})
	s.recentServices = append(s.recentServices,
		core.ServicePreset{Model: "other.gguf", Engine: "llama.cpp", ContextSize: 32768, ExtraArgs: []string{"-np", "4"}},
		core.ServicePreset{PresetName: "huge", Model: "other.gguf", Engine: "llama.cpp", ContextSize: 131072},
	)
	l := s.sweepState()
	l.presetChoice, s.model = "daily", "other.gguf"
	base := s.sweepBaseRequest()
	if l.presetChoice != "" || base.ContextSize != 32768 {
		t.Fatalf("expected fallback to default preset ctx 32768, got choice=%q ctx=%d", l.presetChoice, base.ContextSize)
	}
	if _, fixed, ok := sweepFixedSlotInfo("llama-cpp", base); !ok || fixed != "-np 4" {
		t.Fatalf("expected fixed -np 4, got %q ok=%v", fixed, ok)
	}
	l.presetChoice, l.tier = "huge", serviceParamsTierMemory
	if got := s.sweepBaseRequest().ContextSize; got != 32768 {
		t.Fatalf("memory tier ctx = %d, want 32768", got)
	}
	l.presetChoice, l.tier = "", ""
	l.baseContext, l.baseExtraArgs = "6144", "--batch-size 128"
	l.values[core.RunParamFlashAttn] = map[string]bool{"on": true}
	s.refreshSweepPlan()
	if l.plan == nil || len(l.plan.Items) != 1 || l.plan.Items[0].Request.ContextSize != 6144 || !slices.Contains(l.plan.Items[0].Request.ExtraArgs, "--batch-size") {
		t.Fatalf("manual base not applied: %+v", l.plan)
	}
	if _, fixed, ok := sweepFixedSlotInfo("vllm", core.StandaloneStartRequest{ExtraArgs: []string{"--max-num-seqs", "8"}}); !ok || fixed != "--max-num-seqs 8" {
		t.Fatalf("expected vllm fixed --max-num-seqs 8, got %q", fixed)
	}
}

func TestSweepLauncherOptionsValidationCacheAndETA(t *testing.T) {
	if smallOpts := sweepAxisOptions(core.SweepAxisContextSize, core.ModelAsset{ContextLength: ptr(int64(2048))}, true); len(smallOpts) != 2 || smallOpts[0].value != "1024" || smallOpts[1].value != "2048" {
		t.Fatalf("small context options: %+v", smallOpts)
	}
	optVals := func(field core.RunParamField) []string {
		var out []string
		for _, o := range sweepAxisOptions(field, core.ModelAsset{}, false) {
			out = append(out, o.value)
		}
		return out
	}
	gpuVals := optVals(core.RunParamGPULayers)
	if !slices.Contains(gpuVals, "16") || !slices.Contains(gpuVals, "32") {
		t.Fatalf("missing partial gpu layers: %v", gpuVals)
	}
	dtypes := optVals(core.RunParamKVCacheDtype)
	for _, want := range []string{"auto", "fp8", "fp8_e4m3", "fp8_e5m2"} {
		if !slices.Contains(dtypes, want) {
			t.Fatalf("missing vllm kv dtype %q in %v", want, dtypes)
		}
	}
	if est, avail := formatSweepMemoryPair(8.04, 8.01); est != "8.04" || avail != "8.01" {
		t.Fatalf("formatSweepMemoryPair(8.04, 8.01) = %q, %q", est, avail)
	}
	for _, bad := range []string{"-1", "0", "NaN", "Inf", "-Inf", "abc"} {
		if _, ok := parseSweepSpeedFloor(bad); ok {
			t.Fatalf("speed floor %q accepted", bad)
		}
	}
	if v, ok := parseSweepSpeedFloor("25.5"); !ok || v != 25.5 {
		t.Fatalf("valid speed floor rejected: %v %v", v, ok)
	}

	s := sweepLauncherState()
	s.recentServices[0].Threads = ptr(8)
	l := s.sweepState()
	l.presetChoice, l.tier = "daily", serviceParamsTierMemory
	l.values[core.RunParamFlashAttn] = map[string]bool{"on": true}
	req1 := core.SweepPlanRequest{Base: s.sweepBaseRequest(), Axes: s.sweepAxes()}
	req2 := core.SweepPlanRequest{Base: s.sweepBaseRequest(), Axes: s.sweepAxes()}
	k1, k2 := s.sweepPlanCacheKey(req1), s.sweepPlanCacheKey(req2)
	if k1 != k2 {
		t.Fatalf("cache key unstable across pointer allocations:\n%s\n%s", k1, k2)
	}
	s.device.Snapshot = json.RawMessage(`{"gpu":{"vram_free_gb":12}}`)
	if s.sweepPlanCacheKey(req2) == k2 {
		t.Fatal("cache key ignored hardware snapshot update")
	}

	s.refreshSweepPlan()
	s.checks.Engines["llama.cpp"] = core.EngineEligibility{State: core.EngineCheckChecking}
	if s.sweepStartBlockReason() == "" {
		t.Fatal("checking engine allowed sweep start")
	}
	s.checks.Engines["llama.cpp"] = core.EngineEligibility{State: core.EngineCheckEligible}
	if reason := s.sweepStartBlockReason(); reason != "" {
		t.Fatalf("eligible engine blocked: %q", reason)
	}
	testUI(func(c *ui.Context) { s.workflowView(c) }, 1280, 1200).Frame()

	t0 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	t1 := time.Date(2026, 11, 30, 10, 2, 0, 0, time.UTC).Format(time.RFC3339Nano)
	s.history.StandaloneRuns = []core.RunSummary{{
		Status: "complete", ModelName: ptr("tiny"), ModelPath: ptr("/models/tiny.gguf"),
		Engine: ptr("local_openai_v1"), EngineFamily: ptr("llama-cpp"), Bundle: ptr(core.SweepBundle),
		StartedAt: &t0, FinishedAt: &t1,
	}}
	if eta, ok := s.sweepEstimatedDuration(3); !ok || eta != 6*time.Minute {
		t.Fatalf("eta = %v ok=%v, want 6m", eta, ok)
	}

	s.nodes.snapshots = []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "node-remote-1"}, Online: true}}
	s.nodes.activeID, s.speed.sweep = "node-remote-1", true
	testUI(func(c *ui.Context) { s.speedTypeSwitch(c) }, 800, 200).Frame()
	if !s.speed.sweep || s.sweepNodeBlockReason() != "" {
		t.Fatalf("online remote node lost Best Config: sweep=%v reason=%q", s.speed.sweep, s.sweepNodeBlockReason())
	}
	s.nodes.snapshots[0].Online = false
	if s.sweepNodeBlockReason() == "" {
		t.Fatal("offline remote node accepted a batch")
	}
}

func TestSweepLauncherValidationAndEdgeCases(t *testing.T) {
	s := sweepLauncherState()
	l := s.sweepState()
	for _, bad := range []string{"--model /models/B", "-m /models/B", "--host 0.0.0.0", "-H 0.0.0.0", "--max_model_len 32768"} {
		l.baseExtraArgs = bad
		if s.sweepStartBlockReason() == "" {
			t.Fatalf("forbidden extra args %q not blocked", bad)
		}
	}
	l.baseExtraArgs, l.baseContext = "", "abc"
	l.values[core.RunParamFlashAttn] = map[string]bool{"on": true}
	s.refreshSweepPlan()
	if l.plan != nil || l.planKey != "" {
		t.Fatalf("invalid input polluted cache: plan=%+v key=%q", l.plan, l.planKey)
	}
	l.baseContext = ""
	s.refreshSweepPlan()
	if l.plan == nil || sweepPendingCount(l.plan) != 1 || s.sweepStartBlockReason() != "" {
		t.Fatalf("clearing invalid baseContext did not recover plan: plan=%+v reason=%q", l.plan, s.sweepStartBlockReason())
	}

	req := core.SweepPlanRequest{Base: s.sweepBaseRequest(), Axes: s.sweepAxes()}
	s.managedServices = []core.EngineState{{ServiceID: "svc-a", State: "running", StartedAt: "2026-11-30T10:00:00Z", EstimatedMemoryGB: 4}}
	kOld := s.sweepPlanCacheKey(req)
	s.managedServices[0].StartedAt = "2026-11-30T10:05:00Z"
	if s.sweepPlanCacheKey(req) == kOld {
		t.Fatal("restarted service with new StartedAt did not invalidate preview cache")
	}
	s.managedServices = nil

	l.baseExtraArgs = "-fa off --batch-size 128"
	s.applySweepTier(serviceParamsTierMemory)
	if got := strings.Join(s.sweepBaseRequest().ExtraArgs, " "); got != "-fa on -ctk q8_0 -ctv q8_0 --batch-size 128" {
		t.Fatalf("tier did not strip manual -fa off: %q", got)
	}
	s.applySweepTier(serviceParamsTierThroughput)
	l.baseExtraArgs = "-np 2"
	afterEdit := s.sweepBaseRequest()
	if _, fixed, ok := sweepFixedSlotInfo("llama-cpp", afterEdit); !ok || fixed != "-np 2" {
		t.Fatalf("manual -np 2 after throughput tier lost: fixed=%q extra=%v", fixed, afterEdit.ExtraArgs)
	}
	if got := strings.Join(afterEdit.ExtraArgs, " "); strings.Contains(got, "-np 4") || !strings.Contains(got, "-np 2") {
		t.Fatalf("throughput tier overrode subsequent -np 2 edit: %q", got)
	}
	l.tier, l.baseExtraArgs = "", ""

	l.values = map[core.RunParamField]map[string]bool{core.RunParamGPULayers: {"24": true}}
	l.customValues[core.RunParamThreads], l.customValues[core.RunParamGPULayers] = "1, 2", "24, 48"
	if axes, errMsg := s.sweepAxesAndError(); errMsg != "" || len(axes) != 2 || !slices.Equal(axes[0].Values, []string{"24", "48"}) || !slices.Equal(axes[1].Values, []string{"1", "2"}) {
		t.Fatalf("custom numeric axes: %+v err=%q", axes, errMsg)
	}
	l.customValues[core.RunParamThreads] = "1, abc"
	if _, badErr := s.sweepAxesAndError(); badErr == "" {
		t.Fatal("invalid custom axis token was silently accepted")
	}
	l.customValues = map[core.RunParamField]string{}

	for _, tc := range []struct {
		raw  string
		want []string
	}{
		{`--mmproj "C:\Models\Vision Kit\mmproj.gguf"`, []string{"--mmproj", `C:\Models\Vision Kit\mmproj.gguf`}},
		{`--mmproj "\\nas\share\Vision Kit\mmproj.gguf"`, []string{"--mmproj", `\\nas\share\Vision Kit\mmproj.gguf`}},
		{`--dir "C:\Models\\"`, []string{"--dir", `C:\Models\`}},
		{`--models-dir \\nas\share\ --threads 4`, []string{"--models-dir", `\\nas\share\`, "--threads", "4"}},
	} {
		toks, ok := splitExtraArgs(tc.raw)
		if !ok || !slices.Equal(toks, tc.want) {
			t.Fatalf("splitExtraArgs(%q): ok=%v toks=%#v want=%#v", tc.raw, ok, toks, tc.want)
		}
		if toks2, ok2 := splitExtraArgs(joinExtraArgs(toks)); !ok2 || !slices.Equal(toks2, tc.want) {
			t.Fatalf("round-trip(%q): ok=%v toks=%#v want=%#v", tc.raw, ok2, toks2, tc.want)
		}
	}
	if got := formatShellCommand([]string{"llama-server", "--alias", `A\B`}, false); got != `llama-server --alias 'A\B'` {
		t.Fatalf("POSIX shell preview lost backslash quoting: %q", got)
	}
	l.baseExtraArgs = `"-np " 2`
	s.applySweepTier(serviceParamsTierThroughput)
	if _, fixed, ok := sweepFixedSlotInfo("llama-cpp", s.sweepBaseRequest()); !ok || fixed != "-np 4" {
		t.Fatalf("padded -np 2 survived throughput tier switch: fixed=%q extra=%v", fixed, s.sweepBaseRequest().ExtraArgs)
	}
	l.tier, l.baseExtraArgs = "", ""
	if hasForbiddenExtraPrimaryFlagsForTarget("-C 0xff", false) || !hasForbiddenExtraPrimaryFlagsForTarget("-C 0xff", true) {
		t.Fatal("remote/local -C extra flag validation mismatch")
	}
	l.customValues[core.RunParamThreads], l.baseExtraArgs = "4", "-C 0xff"
	s.refreshSweepPlan()
	if reason := s.sweepStartBlockReason(); reason != "" {
		t.Fatalf("-C 0xff falsely blocked: %q", reason)
	}
	l.baseExtraArgs, l.customValues = "", map[core.RunParamField]string{}
	if core.ValidSweepValue(core.RunParamGPUMemoryUtil, "0x1p-1") {
		t.Fatal("hex float 0x1p-1 accepted")
	}

	t0 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	t1 := time.Date(2026, 11, 30, 10, 2, 0, 0, time.UTC).Format(time.RFC3339Nano)
	s.history.StandaloneRuns = []core.RunSummary{{
		Status: "complete", ModelName: ptr("tiny.gguf"), ModelPath: ptr("/models/old/tiny.gguf"),
		EngineFamily: ptr("llama-cpp"), Bundle: ptr(core.SweepBundle), StartedAt: &t0, FinishedAt: &t1,
	}}
	if eta, ok := s.sweepEstimatedDuration(3); ok {
		t.Fatalf("different ModelPath matched ETA by ModelName: %v", eta)
	}

	l.baseExtraArgs = `"-np " 4`
	if _, fixed, ok := sweepFixedSlotInfo("llama-cpp", s.sweepBaseRequest()); !ok || fixed != "-np 4" {
		t.Fatalf("padded -np not shown as fixed slot: %q ok=%v", fixed, ok)
	}
	l.baseExtraArgs, l.values[core.RunParamFlashAttn] = "", map[string]bool{"on": true}
	s.refreshSweepPlan()
	s.checks.Engines["llama.cpp"] = core.EngineEligibility{State: core.EngineCheckChecking}
	if reason := s.sweepStartBlockReason(); reason == "" || strings.Contains(reason, "speed.block.") {
		t.Fatalf("checking engine returned raw key or empty: %q", reason)
	}
	s.checks.Engines["llama.cpp"] = core.EngineEligibility{State: core.EngineCheckEligible}
	s.managedServices = []core.EngineState{{ServiceID: "svc-orphan", State: "orphaned"}}
	if reason := s.sweepStartBlockReason(); reason == "" || strings.Contains(reason, "speed benchmark") || strings.Contains(reason, "sweep.block.") {
		t.Fatalf("orphaned service block text wrong: %q", reason)
	}
}

func TestSweepComboLauncherPlansPairsAndPerFamilyRound2(t *testing.T) {
	s := sweepLauncherBaseState()
	s.checks.Engines["vLLM"] = core.EngineEligibility{State: core.EngineCheckEligible}
	s.registry.Models = append(s.registry.Models, core.ModelAsset{Name: "qwen-hf", Format: "directory", Available: true})
	l := s.sweepState()
	if l.mode != sweepModeCombo {
		t.Fatalf("best-config tab should open on combo mode, got %q", l.mode)
	}
	tt := testUI(func(c *ui.Context) { s.sweepModeSwitch(c) }, 1280, 1400)
	tt.Frame()
	if s.sweepComboBlockReason() == "" {
		t.Fatal("start allowed with nothing picked")
	}
	cl := &l.combo
	cl.engines["llama.cpp"], cl.engines["vLLM"] = true, true
	cl.models["tiny.gguf"], cl.models["qwen-hf"] = true, true
	llama, _ := cl.familyState("llama-cpp")
	llama[core.RunParamFlashAttn] = map[string]bool{"on": true, "off": true}
	vllm, _ := cl.familyState("vllm")
	vllm[core.RunParamGPUMemoryUtil] = map[string]bool{"0.85": true, "0.90": true, "0.95": true}
	tt.Frame()
	if cl.plan == nil || len(cl.plan.Items) != 4 {
		t.Fatalf("plan %+v err %v", cl.plan, cl.planErr)
	}
	pending := 0
	for _, it := range cl.plan.Items {
		if it.Status == core.SweepItemPending {
			pending++
		} else if it.Reason != core.SweepExcludeIncompatible {
			t.Fatalf("unexpected exclusion %+v", it)
		}
	}
	if pending != 2 || cl.plan.Round2Max != 5 {
		t.Fatalf("pending %d round2 max %d", pending, cl.plan.Round2Max)
	}
	if req, _, _, reason := s.sweepComboRequest(); reason != "" || len(req.Round2Axes) != 2 || req.Round2Axes[0].Family != "llama-cpp" || req.Round2Axes[1].Family != "vllm" {
		t.Fatalf("request %+v reason %q", req, reason)
	}
	if reason := s.sweepComboBlockReason(); reason != "" {
		t.Fatalf("valid combo blocked: %s", reason)
	}
	cl.promoteK = "0"
	if s.sweepComboBlockReason() == "" {
		t.Fatal("K=0 accepted")
	}
	s.reasoningMode = core.ReasoningModeOff
	tt.Frame()
	requireTexts(t, tt, l10n.TR("sweep.combo.measure_only"))
	requireNoTexts(t, tt, l10n.TR("sweep.combo.promote_k"))
	if req, _, _, reason := s.sweepComboRequest(); reason != "" || len(req.Round2Axes) != 0 || cl.plan == nil || cl.plan.Round2Max != 0 {
		t.Fatalf("thinking off must still run the selected pairs without promotion: %+v %q", req, reason)
	}
	s.reasoningMode, cl.promoteK = core.ReasoningModeOn, ""
	tt.Frame()
	if cl.plan == nil || cl.plan.Round2Max != 5 {
		t.Fatal("turning thinking back on lost the configured round 2 axes")
	}
}

func TestSweepComboResultShowsTunedValuesAndRankedRound1(t *testing.T) {
	done := func(idx, round int, passed int64, output float64, decode *float64) core.SweepItem {
		return core.SweepItem{
			SweepPlanItem: core.SweepPlanItem{Index: idx, Family: "llama-cpp", Status: core.SweepItemDone,
				Request: core.StandaloneStartRequest{Model: "m", Engine: "e", ContextSize: 4096}},
			Round: round,
			Metrics: &core.ReportCompareMetrics{
				Passed: &passed, OutputTokensPerSecond: &output, DecodeTokensPerSecond: decode, PeakMemoryBytes: ptr(float64(1 << 30)),
			},
		}
	}
	rec := core.SweepRecord{
		Mode: core.SweepModeCombo, ReasoningMode: core.ReasoningModeOn, SpeedFloorTPS: 20, Combo: &core.SweepCombo{PromotedAt: "x"},
		Items: []core.SweepItem{done(0, 1, 90, 10, nil), done(1, 1, 100, 30, nil), done(2, 1, 95, 40, nil)},
	}
	tuned := rec.Items[1]
	tuned.Index, tuned.Round, tuned.Request.Threads = 3, 2, ptr(4)
	tuned.Values = map[core.RunParamField]string{core.RunParamThreads: "4"}
	if got := sweepItemParamSummary(rec, tuned); !strings.Contains(got, sweepAxisLabel(core.RunParamThreads)+": 4") {
		t.Fatalf("tuned value missing: %q", got)
	}
	order := sweepRound1Order(rec, rec.Items)
	if order[0].Index != 1 || order[1].Index != 2 || order[2].Index != 0 {
		t.Fatalf("round 1 not in ranking order: %d %d %d", order[0].Index, order[1].Index, order[2].Index)
	}

	a, b := done(0, 1, 110, 6, ptr(32.0)), done(1, 1, 90, 25, ptr(40.0))
	promotedRec := core.SweepRecord{
		ReasoningMode: core.ReasoningModeOn, SpeedFloorTPS: 20, Items: []core.SweepItem{a, b, done(2, 2, 108, 7, nil)},
		Combo: &core.SweepCombo{Promoted: []int{0}, PromotedAt: "t", PromotedSpeedMetric: core.SweepSpeedDecode},
	}
	if got := sweepRound1Order(promotedRec, []core.SweepItem{b, a}); got[0].Index != 0 {
		t.Fatalf("round 1 must keep the promoted item first: %v", []int{got[0].Index, got[1].Index})
	}
}
