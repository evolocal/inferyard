package pages

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/modelguard"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func urlEvalTestInspect(sec modelguard.Report) inferyard.ModelInspectResult {
	const rev = "0123456789abcdef0123456789abcdef01234567"
	pinned := "https://huggingface.co/unsloth/Qwen3-8B-GGUF/blob/" + rev + "/Qwen3-8B-Q4_K_M.gguf"
	variant := func(id, label, file string, bytes, mem int64, fit string, rec bool) inferyard.ModelInspectVariant {
		return inferyard.ModelInspectVariant{ID: id, Label: label, Kind: "gguf", Filename: file, Path: file, PinnedURL: pinned, DownloadURL: pinned, Bytes: bytes, EstimatedMemBytes: mem, Fit: fit, DiskOK: true, Recommended: rec, EngineFamily: "llama-cpp"}
	}
	return inferyard.ModelInspectResult{
		Definition: provisioning.ModelInspectDefinition, Platform: "huggingface", Repository: "unsloth/Qwen3-8B-GGUF", Revision: rev, Kind: "repo",
		SourceURL: "https://huggingface.co/unsloth/Qwen3-8B-GGUF", PinnedURL: pinned, Filename: "Qwen3-8B-Q4_K_M.gguf", RecommendedVariant: "q4", Security: sec,
		Engine: inferyard.ModelInspectEngine{Family: "llama-cpp", Version: "b9000"},
		Suites: inferyard.ModelInspectSuites{Default: "zh-core", Selected: []string{"zh-core"}, Available: []string{"zh-core", "zh-smoke", "zh-os-ops", "zh-svg-pelican"}},
		Variants: []inferyard.ModelInspectVariant{
			variant("q4", "Q4_K_M", "Qwen3-8B-Q4_K_M.gguf", 5<<30, 7<<30, "optimal", true),
			variant("q8", "Q8_0", "Qwen3-8B-Q8_0.gguf", 9<<30, 12<<30, "fits", false),
			variant("q2", "Q2_K", "Qwen3-8B-Q2_K.gguf", 3<<30, 4<<30, "tight", false),
		},
	}
}

func urlEvalTestVariantLabel(v inferyard.ModelInspectVariant) string {
	return v.Label + " · " + catalogHumanSize(v.Bytes) + " · " + tr("downloads.url_eval.fit."+v.Fit)
}

func urlEvalTestState(t *testing.T, page string) *viewState {
	t.Helper()
	svc, _ := newTestService(t, core.UserSettings{})
	s := newRegistryState(page, []core.EngineAsset{{Name: "llama.cpp · b9000", Family: "llama-cpp", Backend: "metal", Version: "b9000"}}, nil)
	s.ctx, s.service, s.settings, s.device.Snapshot = t.Context(), svc, svc.Settings(), json.RawMessage(t2SmallAppleSiliconSnapshot)
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	return s
}

func urlEvalRenderShell(s *viewState, w, h float32) *ui.Tester {
	var view func()
	s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
	tt := ui.NewTesterWith(view, w, h, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	settleFrames(tt)
	return tt
}

func urlEvalStub(t *testing.T, inspectFn func(string, string, []string) (inferyard.ModelInspectResult, *core.ApiError), startFn func(core.URLEvalRequest) (core.URLEvalResult, *core.ApiError)) {
	t.Helper()
	prevInspect, prevStart := urlEvalInspect, urlEvalStart
	t.Cleanup(func() { urlEvalInspect, urlEvalStart = prevInspect, prevStart })
	urlEvalInspect = func(_ context.Context, _ *core.Service, _ string, rawURL, tokenEnv string, suites []string) (inferyard.ModelInspectResult, *core.ApiError) {
		return inspectFn(rawURL, tokenEnv, suites)
	}
	urlEvalStart = func(_ context.Context, _ *core.Service, req core.URLEvalRequest) (core.URLEvalResult, *core.ApiError) {
		return startFn(req)
	}
}

func urlEvalScrollTop(tt *ui.Tester, s *viewState) {
	s.pageScroll().ScrollTo(0, 0, ui.Animation{})
	settleFrames(tt)
}

func TestURLEvalUnifiedPanelHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	t.Cleanup(core.SetTestInspectDevice(func(context.Context, platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error) {
		return &platforms.DeviceCheckExecution{ExitCode: 0, Status: "inspected", Completeness: "complete", Limitations: []string{}, Details: map[string]any{
			"kind": platforms.PreflightKind, "models": []any{}, "recommendation": map[string]any{}, "platform_capabilities": map[string]any{},
			"hardware": map[string]any{"os": "darwin", "arch": "arm64", "cpu_model": "Apple M4 Max", "logical_cpus": 16, "apple_silicon": true, "memory_total_bytes": int64(64) << 30, "memory_available_bytes": int64(56) << 30},
		}}, nil
	}))
	t.Cleanup(core.SetTestHostAvailableMemoryBytes(func() (int64, bool) { return int64(56) << 30, true }))
	t.Cleanup(core.SetTestLocalDiskFreeBytes(func(string) *int64 { return ptr(int64(500) << 30) }))

	t.Run("models_header_separates_one_click_run_and_one_click_eval_drawers", func(t *testing.T) {
		var mu sync.Mutex
		var inspectCalls int
		var starts []core.URLEvalRequest
		urlEvalStub(t, func(string, string, []string) (inferyard.ModelInspectResult, *core.ApiError) {
			mu.Lock()
			inspectCalls++
			mu.Unlock()
			return urlEvalTestInspect(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}), nil
		}, func(req core.URLEvalRequest) (core.URLEvalResult, *core.ApiError) {
			mu.Lock()
			starts = append(starts, req)
			mu.Unlock()
			return core.URLEvalResult{NodeID: core.LocalNodeID, Mode: req.Mode, Suites: req.Suites, DownloadTask: core.DownloadTask{TaskId: "drawer-" + req.Mode, Kind: "model", State: "downloading"}}, nil
		})
		s := urlEvalTestState(t, "models")
		s.markModelsTabManual(modelsTabInstalled)
		updates, tt := t2BindRefresh(s, nil), urlEvalRenderShell(s, 1440, 900)
		defer tt.Close()

		requireRole(t, tt, ui.RoleButton, tr("downloads.url_eval.entry.run"))
		requireNoRole(t, tt, ui.RoleButton, tr("downloads.url_eval.entry.eval"))
		overlayClickSettle(t, tt, tr("downloads.url_eval.entry.run"))
		t2Assert(t, s.ensureDownloadsUI().urlEvalDrawer.open && s.ensureDownloadsUI().urlEvalDrawer.mode == urlEvalIntentRun, "run drawer state")
		requireTexts(t, tt, tr("downloads.url_eval.drawer.subtitle_run"), tr("downloads.url_eval.action.one_click_run"))
		requireNoRole(t, tt, ui.RoleButton, tr("downloads.url_eval.action.one_click_eval"))

		replaceTextBoxInput(t, tt, tr("downloads.models.custom_url_label"), "https://hf.co/unsloth/Qwen3-8B-GGUF", true)
		overlayClickSettle(t, tt, tr("downloads.url_eval.preflight_action"))
		drainNodeUpdates(t, updates, "drawer run inspect", func() bool {
			tt.Frame()
			return s.ensureDownloadsUI().urlEval.inspect != nil
		})
		settleFrames(tt)
		requireTexts(t, tt, tr("downloads.url_eval.security.pass"))
		requireNoTexts(t, tt, tr("downloads.url_eval.suites_label"))

		overlayClickSettle(t, tt, tr("downloads.url_eval.action.one_click_run"))
		drainNodeUpdates(t, updates, "drawer one-click run", func() bool {
			tt.Frame()
			mu.Lock()
			defer mu.Unlock()
			return len(starts) == 1 && !s.ensureDownloadsUI().urlEval.starting
		})
		settleFrames(tt)

		overlayClickSettle(t, tt, tr("downloads.url_eval.mode_tab.eval"))
		settleFrames(tt)
		t2Assert(t, s.ensureDownloadsUI().urlEvalDrawer.mode == urlEvalIntentEval, "switched to eval mode")
		requireTexts(t, tt, tr("downloads.url_eval.suites_label"), tr("downloads.url_eval.action.one_click_eval"))
		requireNoRole(t, tt, ui.RoleButton, tr("downloads.url_eval.action.one_click_run"))
		overlayClickSettle(t, tt, "zh-smoke")
		overlayClickSettle(t, tt, tr("downloads.url_eval.action.one_click_eval"))
		drainNodeUpdates(t, updates, "drawer one-click eval", func() bool {
			tt.Frame()
			mu.Lock()
			defer mu.Unlock()
			return len(starts) == 2
		})

		mu.Lock()
		gotInspects, runReq, evalReq := inspectCalls, starts[0], starts[1]
		mu.Unlock()
		t2Assert(t, gotInspects == 1, "switching drawer mode must reuse preflight, got %d inspect calls", gotInspects)
		t2Assert(t, runReq.Mode == "run" && runReq.SourceURL == "https://hf.co/unsloth/Qwen3-8B-GGUF", "run req = %+v", runReq)
		t2Assert(t, evalReq.Mode == "eval" && slices.Equal(evalReq.Suites, []string{"zh-core", "zh-smoke"}), "eval req = %+v", evalReq)
	})

	t.Run("benchmarks_header_entry_opens_eval_drawer", func(t *testing.T) {
		var mu sync.Mutex
		var inspectCalls int
		var seenURL string
		var starts []core.URLEvalRequest
		urlEvalStub(t, func(rawURL, _ string, _ []string) (inferyard.ModelInspectResult, *core.ApiError) {
			mu.Lock()
			inspectCalls++
			seenURL = rawURL
			mu.Unlock()
			return urlEvalTestInspect(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}), nil
		}, func(req core.URLEvalRequest) (core.URLEvalResult, *core.ApiError) {
			mu.Lock()
			starts = append(starts, req)
			mu.Unlock()
			return core.URLEvalResult{NodeID: core.LocalNodeID, Mode: req.Mode, Suites: req.Suites, DownloadTask: core.DownloadTask{TaskId: "bench-url-eval", Kind: "model", State: "downloading"}}, nil
		})
		s := urlEvalTestState(t, "benchmarks")
		updates, tt := t2BindRefresh(s, nil), urlEvalRenderShell(s, 1440, 900)
		defer tt.Close()
		requireNoTexts(t, tt, tr("benchmarks.url_eval.fold"))
		requireRole(t, tt, ui.RoleButton, tr("downloads.url_eval.entry.eval"))
		requireNoRole(t, tt, ui.RoleButton, tr("downloads.url_eval.entry.run"))
		overlayClickSettle(t, tt, tr("downloads.url_eval.entry.eval"))
		settleFrames(tt)
		replaceTextBoxInput(t, tt, tr("downloads.models.custom_url_label"), "https://www.modelscope.cn/unsloth/Qwen3-8B-GGUF", true)
		overlayClickSettle(t, tt, tr("downloads.url_eval.preflight_action"))
		drainNodeUpdates(t, updates, "benchmark drawer inspect", func() bool {
			tt.Frame()
			return s.ensureDownloadsUI().urlEval.inspect != nil
		})
		settleFrames(tt)
		requireTexts(t, tt, tr("downloads.url_eval.security.pass"), tr("downloads.url_eval.suites_label"))
		overlayClickSettle(t, tt, tr("downloads.url_eval.action.one_click_eval"))
		drainNodeUpdates(t, updates, "benchmark drawer eval start", func() bool {
			tt.Frame()
			mu.Lock()
			defer mu.Unlock()
			return len(starts) == 1
		})
		mu.Lock()
		req, calls, gotURL := starts[0], inspectCalls, seenURL
		mu.Unlock()
		t2Assert(t, calls == 1 && gotURL == "https://www.modelscope.cn/unsloth/Qwen3-8B-GGUF" && req.Mode == "eval" && slices.Equal(req.Suites, []string{"zh-core"}), "bench start req = %+v calls=%d url=%q", req, calls, gotURL)
	})

	t.Run("models_inline_fold_preflight_variants_suites_and_eval_start", func(t *testing.T) {
		var mu sync.Mutex
		var inspectSuites [][]string
		var starts []core.URLEvalRequest
		urlEvalStub(t, func(_, _ string, suites []string) (inferyard.ModelInspectResult, *core.ApiError) {
			mu.Lock()
			inspectSuites = append(inspectSuites, slices.Clone(suites))
			mu.Unlock()
			return urlEvalTestInspect(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}), nil
		}, func(req core.URLEvalRequest) (core.URLEvalResult, *core.ApiError) {
			mu.Lock()
			starts = append(starts, req)
			mu.Unlock()
			return core.URLEvalResult{NodeID: core.LocalNodeID, Mode: req.Mode, Suites: req.Suites, DownloadTask: core.DownloadTask{TaskId: "url-eval-task", Kind: "model", State: "downloading"}}, nil
		})
		s := urlEvalTestState(t, "models")
		s.markModelsTabManual(modelsTabDownloadable)
		updates, tt := t2BindRefresh(s, nil), renderThemed(s.view, 1280, 2600)
		defer tt.Close()
		urlEvalScrollTop(tt, s)
		overlayClickSettle(t, tt, tr("downloads.models.custom_url_fold"))
		urlEvalScrollTop(tt, s)
		replaceTextBoxInput(t, tt, tr("downloads.models.custom_url_label"), "https://hf.co/unsloth/Qwen3-8B-GGUF", true)
		overlayClickSettle(t, tt, tr("downloads.models.resolve_url"))
		drainNodeUpdates(t, updates, "inspect repo url", func() bool {
			tt.Frame()
			return s.ensureDownloadsUI().urlEval.inspect != nil
		})
		settleFrames(tt)
		urlEvalScrollTop(tt, s)
		requireTexts(t, tt, tr("downloads.url_eval.security.pass"))
		panel := &s.ensureDownloadsUI().urlEval
		t2Assert(t, slices.Equal(panel.suites(), []string{"zh-core"}), "default suites = %v", panel.suites())
		t2Assert(t, panel.variantID == "q4", "default variant = %q", panel.variantID)
		fixture := urlEvalTestInspect(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true})
		t2PickSelect(t, tt, tr("downloads.url_eval.variant_label"), urlEvalTestVariantLabel(fixture.Variants[1]))
		t2Assert(t, panel.variantID == "q8", "picked variant = %q", panel.variantID)
		overlayClickSettle(t, tt, "zh-smoke")
		t2Assert(t, slices.Equal(panel.suites(), []string{"zh-core", "zh-smoke"}), "multi suites = %v", panel.suites())
		overlayClickSettle(t, tt, "zh-smoke")
		t2Assert(t, slices.Equal(panel.suites(), []string{"zh-core"}), "restored suites = %v", panel.suites())
		urlEvalScrollTop(tt, s)
		overlayClickSettle(t, tt, tr("downloads.url_eval.action.one_click_eval"))
		drainNodeUpdates(t, updates, "start url eval", func() bool {
			tt.Frame()
			mu.Lock()
			defer mu.Unlock()
			return len(starts) == 1
		})
		mu.Lock()
		req, calls := starts[0], slices.Clone(inspectSuites)
		mu.Unlock()
		t2Assert(t, len(calls) >= 1 && slices.Equal(calls[0], []string{"zh-core"}), "inspect suites = %v", calls)
		t2Assert(t, req.SourceURL == "https://hf.co/unsloth/Qwen3-8B-GGUF" && req.Mode == "eval" && req.Variant == "q8" && req.NodeID == "" && !req.AllowUnsafeModel && slices.Equal(req.Suites, []string{"zh-core"}), "start request = %+v", req)
	})

	t.Run("confirmed_advisory_blocks_and_disables_actions", func(t *testing.T) {
		finding := modelguard.Finding{Code: "advisory_blocked_repo", Severity: modelguard.VerdictBlock, AdvisoryID: "ADV-9001", Title: "known poisoned repo"}
		rep := modelguard.Report{Verdict: modelguard.VerdictBlock, CanOverride: false, Findings: []modelguard.Finding{finding}}
		urlEvalStub(t, func(string, string, []string) (inferyard.ModelInspectResult, *core.ApiError) {
			return urlEvalTestInspect(rep), nil
		}, func(core.URLEvalRequest) (core.URLEvalResult, *core.ApiError) {
			t.Errorf("StartURLEval must not be called for a confirmed advisory")
			return core.URLEvalResult{}, nil
		})
		s := urlEvalTestState(t, "models")
		s.markModelsTabManual(modelsTabDownloadable)
		updates, tt := t2BindRefresh(s, nil), renderThemed(s.view, 1280, 2600)
		defer tt.Close()
		urlEvalScrollTop(tt, s)
		overlayClickSettle(t, tt, tr("downloads.models.custom_url_fold"))
		urlEvalScrollTop(tt, s)
		replaceTextBoxInput(t, tt, tr("downloads.models.custom_url_label"), "https://hf.co/unsloth/Qwen3-8B-GGUF", true)
		overlayClickSettle(t, tt, tr("downloads.models.resolve_url"))
		drainNodeUpdates(t, updates, "inspect blocked repo", func() bool {
			tt.Frame()
			return s.ensureDownloadsUI().urlEval.inspect != nil
		})
		settleFrames(tt)
		urlEvalScrollTop(tt, s)
		requireTexts(t, tt, tr("downloads.url_eval.security.block_locked"), securityFindingSummaryText(finding), tr("downloads.url_eval.security.override_locked"))
		requireNoTexts(t, tt, tr("downloads.url_eval.suites_label"))
		requireNoRole(t, tt, ui.RoleButton, tr("downloads.models.download_custom_label"))
		for _, key := range []string{"downloads.url_eval.action.download_only", "downloads.url_eval.action.one_click_eval"} {
			t2Assert(t, requireRole(t, tt, ui.RoleButton, tr(key)).Disabled, "%s must be disabled for confirmed advisory", key)
		}
	})

	t.Run("heuristic_block_requires_explicit_override_checkbox", func(t *testing.T) {
		finding := modelguard.Finding{Code: "chat_template_injection", Severity: modelguard.VerdictBlock, Title: "heuristic block"}
		rep := modelguard.Report{Verdict: modelguard.VerdictBlock, CanOverride: true, Findings: []modelguard.Finding{finding}}
		var mu sync.Mutex
		var starts []core.URLEvalRequest
		urlEvalStub(t, func(string, string, []string) (inferyard.ModelInspectResult, *core.ApiError) {
			return urlEvalTestInspect(rep), nil
		}, func(req core.URLEvalRequest) (core.URLEvalResult, *core.ApiError) {
			mu.Lock()
			starts = append(starts, req)
			mu.Unlock()
			return core.URLEvalResult{Mode: req.Mode, Suites: req.Suites, DownloadTask: core.DownloadTask{TaskId: "unsafe-url-eval", Kind: "model", State: "downloading"}}, nil
		})
		s := urlEvalTestState(t, "models")
		s.markModelsTabManual(modelsTabDownloadable)
		updates, tt := t2BindRefresh(s, nil), renderThemed(s.view, 1280, 2600)
		defer tt.Close()
		urlEvalScrollTop(tt, s)
		overlayClickSettle(t, tt, tr("downloads.models.custom_url_fold"))
		urlEvalScrollTop(tt, s)
		replaceTextBoxInput(t, tt, tr("downloads.models.custom_url_label"), "https://hf.co/unsloth/Qwen3-8B-GGUF", true)
		overlayClickSettle(t, tt, tr("downloads.models.resolve_url"))
		drainNodeUpdates(t, updates, "inspect heuristic block", func() bool {
			tt.Frame()
			return s.ensureDownloadsUI().urlEval.inspect != nil
		})
		settleFrames(tt)
		urlEvalScrollTop(tt, s)
		requireTexts(t, tt, tr("downloads.url_eval.security.block_override"), tr("downloads.url_eval.security.override_allowed"))
		evalBtn := func() ui.AccessInfo {
			return requireRole(t, tt, ui.RoleButton, tr("downloads.url_eval.action.one_click_eval"))
		}
		t2Assert(t, evalBtn().Disabled, "override must be required before heuristic block")
		clickMatchedRole(t, tt, ui.RoleCheckBox, tr("downloads.url_eval.security.override_checkbox"), false)
		settleFrames(tt)
		urlEvalScrollTop(tt, s)
		t2Assert(t, !evalBtn().Disabled, "override checkbox must enable eval action")
		overlayClickSettle(t, tt, tr("downloads.url_eval.action.one_click_eval"))
		drainNodeUpdates(t, updates, "override eval start", func() bool {
			tt.Frame()
			mu.Lock()
			defer mu.Unlock()
			return len(starts) == 1
		})
		mu.Lock()
		req := starts[0]
		mu.Unlock()
		t2Assert(t, req.AllowUnsafeModel && req.Mode == "eval", "override request = %+v", req)
	})

	t.Run("remote_node_header_entry_dispatches_with_node_id", func(t *testing.T) {
		var mu sync.Mutex
		var starts []core.URLEvalRequest
		urlEvalStub(t, func(string, string, []string) (inferyard.ModelInspectResult, *core.ApiError) {
			return urlEvalTestInspect(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}), nil
		}, func(req core.URLEvalRequest) (core.URLEvalResult, *core.ApiError) {
			mu.Lock()
			starts = append(starts, req)
			mu.Unlock()
			return core.URLEvalResult{NodeID: req.NodeID, Mode: req.Mode, Suites: req.Suites, DownloadTask: core.DownloadTask{TaskId: "remote-url-eval", Kind: "model", State: "downloading"}}, nil
		})
		svc, _ := newTestService(t, core.UserSettings{})
		s := remoteFormTestState("models", true)
		s.ctx, s.service, s.settings, s.modelsTab = t.Context(), svc, svc.Settings(), modelsTabInstalled
		node := &s.nodes.snapshots[0]
		node.DeviceSnapshot.Snapshot, node.AssetsSnapshot.Parsed = testNodeDeviceJSON("linux", "amd64", "Ryzen", 64, "NVIDIA GeForce RTX 4090", 24, 1), &inferyard.AssetScan{}
		updates, tt := t2BindRefresh(s, nil), urlEvalRenderShell(s, 1440, 900)
		defer tt.Close()
		overlayClickSettle(t, tt, tr("downloads.url_eval.entry.run"))
		settleFrames(tt)
		replaceTextBoxInput(t, tt, tr("downloads.models.custom_url_label"), "https://hf.co/unsloth/Qwen3-8B-GGUF", true)
		overlayClickSettle(t, tt, tr("downloads.url_eval.preflight_action"))
		drainNodeUpdates(t, updates, "remote drawer inspect", func() bool {
			tt.Frame()
			return s.nodes.remoteURLEval.panel.inspect != nil
		})
		settleFrames(tt)
		requireTexts(t, tt, tr("downloads.url_eval.security.pass"))
		requireNoTexts(t, tt, tr("downloads.url_eval.suites_label"))
		overlayClickSettle(t, tt, tr("downloads.url_eval.action.one_click_run"))
		drainNodeUpdates(t, updates, "remote drawer run start", func() bool {
			tt.Frame()
			mu.Lock()
			defer mu.Unlock()
			return len(starts) == 1
		})
		mu.Lock()
		req := starts[0]
		mu.Unlock()
		t2Assert(t, req.NodeID == "node-a" && req.Mode == "run" && req.SourceURL == "https://hf.co/unsloth/Qwen3-8B-GGUF", "remote start req = %+v", req)
	})
}
