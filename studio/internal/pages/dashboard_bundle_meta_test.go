package pages

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestBenchmarkETAReasoningModeAndShortBundleHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	small := core.ModelAsset{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(640 << 20)), ContextLength: ptr(int64(32768)), Path: "/models/small.gguf"}
	mid := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/mid.gguf"}
	large := core.ModelAsset{Name: "Llama-3.3-70B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(42 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/large.gguf"}

	t.Run("small_model_reasoning_off_visual_bundle_under_one_minute", func(t *testing.T) {
		off := benchmarkETAProfile{Model: &small, ReasoningMode: core.ReasoningModeOff}
		gotMeta := benchmarkBundleMetaTextFor(inferyard.DefaultBundlePelican, off)
		if want := trf("dashboard.bundle.meta_single_under_min", "questions", 1); gotMeta != want {
			t.Fatalf("pelican meta = %q, want %q", gotMeta, want)
		}
		if gotMeta == trf("dashboard.bundle.meta_single_eta", "questions", 1, "min", 1, "max", 2) {
			t.Fatalf("pelican meta must not show the 1-2 minute range: %q", gotMeta)
		}
		if got, want := benchmarkSelectionCostSummaryFor([]string{inferyard.DefaultBundlePelican}, off), trf("dashboard.cost.selected_summary_one_under_min", "questions", 1); got != want {
			t.Fatalf("single selection summary = %q, want %q", got, want)
		}

		customPath := filepath.Join(t.TempDir(), "short-visual.json")
		rawCustom, _ := json.Marshal(map[string]any{"bundle_id": "short-visual", "cases": []map[string]any{{"case_id": "v-1", "category": "svg"}}})
		writeTestFile(t, customPath, rawCustom)
		if got, want := benchmarkSelectionCostSummaryFor([]string{inferyard.DefaultBundlePelican, customPath}, off), trf("dashboard.cost.selected_summary_under_min", "suites", 2, "questions", 2); got != want {
			t.Fatalf("multi selection summary = %q, want %q", got, want)
		}
	})

	t.Run("reasoning_mode_scales_estimate_by_bundle_kind", func(t *testing.T) {
		on := benchmarkETAProfile{Model: &mid, ReasoningMode: core.ReasoningModeOn}
		off := benchmarkETAProfile{Model: &mid, ReasoningMode: core.ReasoningModeOff}
		empty := benchmarkETAProfile{Model: &mid}
		for _, bundle := range []string{inferyard.DefaultBundlePelican, inferyard.DefaultBundleOSOps, inferyard.DefaultBundleCore} {
			_, onLow, onHigh, okOn := benchmarkBundleSecondsFor(bundle, on)
			_, offLow, offHigh, okOff := benchmarkBundleSecondsFor(bundle, off)
			_, emptyLow, emptyHigh, okEmpty := benchmarkBundleSecondsFor(bundle, empty)
			if !okOn || !okOff || !okEmpty {
				t.Fatalf("bundle %q should resolve as known", bundle)
			}
			if !(offLow < onLow && offHigh < onHigh) {
				t.Fatalf("bundle %q reasoning off should be faster: off=%.2f-%.2f on=%.2f-%.2f", bundle, offLow, offHigh, onLow, onHigh)
			}
			if emptyLow != onLow || emptyHigh != onHigh {
				t.Fatalf("bundle %q empty reasoning mode must match on: empty=%.2f-%.2f on=%.2f-%.2f", bundle, emptyLow, emptyHigh, onLow, onHigh)
			}
		}
		_, pelicanOnLow, pelicanOnHigh, _ := benchmarkBundleSecondsFor(inferyard.DefaultBundlePelican, on)
		_, pelicanOffLow, pelicanOffHigh, _ := benchmarkBundleSecondsFor(inferyard.DefaultBundlePelican, off)
		if ratio := pelicanOffHigh / pelicanOnHigh; ratio < 0.3 || ratio > 0.4 {
			t.Fatalf("visual reasoning-off ratio = %.3f, want ~0.35 (low %.2f/%.2f high %.2f/%.2f)", ratio, pelicanOffLow, pelicanOnLow, pelicanOffHigh, pelicanOnHigh)
		}
	})

	t.Run("view_state_profile_carries_reasoning_mode", func(t *testing.T) {
		s := newRegistryState("benchmarks", []core.EngineAsset{t3LlamaEng}, []core.ModelAsset{small})
		s.model = small.Name
		s.reasoningMode = core.ReasoningModeOff
		if got := s.benchmarkETAProfile().ReasoningMode; got != core.ReasoningModeOff {
			t.Fatalf("profile reasoning mode = %q, want %q", got, core.ReasoningModeOff)
		}
		s.reasoningMode = core.ReasoningModeOn
		if got := s.benchmarkETAProfile().ReasoningMode; got != core.ReasoningModeOn {
			t.Fatalf("profile reasoning mode = %q, want %q", got, core.ReasoningModeOn)
		}
	})

	t.Run("measured_tps_and_large_model_keep_minute_ranges", func(t *testing.T) {
		largeOn := benchmarkETAProfile{Model: &large, ReasoningMode: core.ReasoningModeOn}
		_, minLarge, maxLarge, okLarge := benchmarkBundleMetaFor(inferyard.DefaultBundleCore, largeOn)
		if !okLarge || maxLarge <= 1 {
			t.Fatalf("large model core meta = %d-%d ok=%v, want minute range", minLarge, maxLarge, okLarge)
		}
		if got, want := benchmarkBundleMetaTextFor(inferyard.DefaultBundleCore, largeOn), trf("dashboard.bundle.meta_count_eta", "questions", 120, "min", minLarge, "max", maxLarge); got != want {
			t.Fatalf("large model meta text = %q, want %q", got, want)
		}

		fast := benchmarkETAProfile{Model: &large, MeasuredTPS: 80.0, ReasoningMode: core.ReasoningModeOn}
		_, minFast, maxFast, okFast := benchmarkBundleMetaFor(inferyard.DefaultBundleCore, fast)
		if !okFast || !(minFast < minLarge && maxFast < maxLarge) {
			t.Fatalf("measured TPS should shorten ETA: fast=%d-%d large=%d-%d", minFast, maxFast, minLarge, maxLarge)
		}
		if got, want := benchmarkBundleMetaTextFor(inferyard.DefaultBundleCore, fast), trf("dashboard.bundle.meta_count_eta", "questions", 120, "min", minFast, "max", maxFast); got != want {
			t.Fatalf("measured TPS meta text = %q, want %q", got, want)
		}
		if got, want := benchmarkSelectionCostSummaryFor([]string{inferyard.DefaultBundleCore}, largeOn), trf("dashboard.cost.selected_summary_one", "questions", 120, "min", minLarge, "max", maxLarge); got != want {
			t.Fatalf("large model selection summary = %q, want %q", got, want)
		}
	})

	t.Run("mixed_bundle_selection_estimates", func(t *testing.T) {
		profile := benchmarkETAProfile{Model: &mid, ReasoningMode: core.ReasoningModeOn}
		qCore, minCore, maxCore, okCore := benchmarkBundleMetaFor(inferyard.DefaultBundleCore, profile)
		qOS, minOS, maxOS, okOS := benchmarkBundleMetaFor(inferyard.DefaultBundleOSOps, profile)
		if !okCore || !okOS {
			t.Fatalf("expected known meta for core and os-ops")
		}
		got := benchmarkSelectionCostSummaryFor([]string{inferyard.DefaultBundleCore, inferyard.DefaultBundleOSOps}, profile)
		want := trf("dashboard.cost.selected_summary", "suites", 2, "questions", qCore+qOS, "min", minCore+minOS, "max", maxCore+maxOS)
		if got != want {
			t.Fatalf("mixed selection summary = %q, want %q", got, want)
		}
		gotMixed := benchmarkSelectionCostSummaryFor([]string{inferyard.DefaultBundleCore, "ext:unregistered-suite"}, profile)
		wantMixed := trf("dashboard.cost.selected_summary_mixed", "suites", 2, "questions", qCore, "min", minCore)
		if gotMixed != wantMixed {
			t.Fatalf("mixed external selection summary = %q, want %q", gotMixed, wantMixed)
		}
	})

	t.Run("dashboard_cost_bar_shows_under_min_and_eta_hint_headless", func(t *testing.T) {
		s := newRegistryState("benchmarks", []core.EngineAsset{t3LlamaEng}, []core.ModelAsset{small})
		s.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Darwin","apple_silicon":true,"cpu_model":"Apple M5 Pro","memory_total_bytes":68719476736,"memory_available_bytes":33285996544,"gpu":{"devices":[{"name":"Apple M5 Pro","metal_supported":true}]}}}`)
		s.ready.Workspace.Initialized = true
		s.engine, s.model, s.benchFlowOpen, s.task.stage = t3LlamaEng.Name, small.Name, true, "prepare_candidate"
		s.reasoningMode = core.ReasoningModeOff
		s.agentBench = &agentBenchWorkspace{context: inferyard.DefaultAgentInteractionTier, agentID: "dima"}
		s.progress = &inferyard.WorkspaceProgress{
			NextAction:      "prepare_candidate",
			DevicePreflight: inferyard.ProgressPreflight{Status: "ok", Path: ptr("/ws/device.json")},
			Bundles:         []inferyard.BundleProgress{{Bundle: inferyard.DefaultBundlePelican, Phase: "candidate_missing"}},
		}
		s.selectedBundles = map[string]bool{inferyard.DefaultBundlePelican: true}

		tt := t3Render(t, s.dashboardView, 1440, 1200)
		requireTexts(t, tt,
			trf("dashboard.bundle.meta_single_under_min", "questions", 1),
			trf("dashboard.cost.selected_summary_one_under_min", "questions", 1),
			tr("dashboard.cost.eta_hint"),
		)
		requireNoTexts(t, tt, trf("dashboard.bundle.meta_single_eta", "questions", 1, "min", 1, "max", 2))

		s.reasoningMode = core.ReasoningModeOn
		t3Notify(s, tt)
		requireTexts(t, tt, tr("dashboard.cost.eta_hint"))
	})
}
