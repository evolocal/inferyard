package pages

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/modelguard"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func urlEvalRescueInspectFixture() inferyard.ModelInspectResult {
	const rev = "abcdef0123456789abcdef0123456789abcdef01"
	pinnedBig := "https://huggingface.co/unsloth/Qwen3-32B-GGUF/blob/" + rev + "/Qwen3-32B-Q8_0.gguf"
	pinnedSmall := "https://huggingface.co/unsloth/Qwen3-32B-GGUF/blob/" + rev + "/Qwen3-32B-Q4_K_M.gguf"
	return inferyard.ModelInspectResult{
		Definition:         provisioning.ModelInspectDefinition,
		Platform:           "huggingface",
		Repository:         "unsloth/Qwen3-32B-GGUF",
		Revision:           rev,
		Kind:               "repo",
		SourceURL:          "https://huggingface.co/unsloth/Qwen3-32B-GGUF",
		PinnedURL:          pinnedBig,
		Filename:           "Qwen3-32B-Q8_0.gguf",
		RecommendedVariant: "q8",
		Security:           modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true},
		Engine:             inferyard.ModelInspectEngine{Family: "llama-cpp", Version: "b9000"},
		Suites:             inferyard.ModelInspectSuites{Default: "zh-core", Selected: []string{"zh-core"}, Available: []string{"zh-core", "zh-smoke"}},
		Variants: []inferyard.ModelInspectVariant{
			{
				ID:                    "q8",
				Label:                 "Q8_0",
				Kind:                  "gguf",
				Filename:              "Qwen3-32B-Q8_0.gguf",
				Path:                  "Qwen3-32B-Q8_0.gguf",
				PinnedURL:             pinnedBig,
				DownloadURL:           pinnedBig,
				Bytes:                 34 << 30,
				EstimatedWeightsBytes: 34 << 30,
				EstimatedKVBytes:      2 << 30,
				EstimatedMemBytes:     36 << 30,
				AssumedContextSize:    8192,
				Fit:                   "wont_fit",
				DiskOK:                true,
				Recommended:           true,
				EngineFamily:          "llama-cpp",
			},
			{
				ID:                    "q4",
				Label:                 "Q4_K_M",
				Kind:                  "gguf",
				Filename:              "Qwen3-32B-Q4_K_M.gguf",
				Path:                  "Qwen3-32B-Q4_K_M.gguf",
				PinnedURL:             pinnedSmall,
				DownloadURL:           pinnedSmall,
				Bytes:                 4 << 30,
				EstimatedWeightsBytes: 4 << 30,
				EstimatedKVBytes:      1 << 30,
				EstimatedMemBytes:     5 << 30,
				AssumedContextSize:    8192,
				Fit:                   "optimal",
				DiskOK:                true,
				EngineFamily:          "llama-cpp",
			},
		},
	}
}

func TestURLEvalMemoryRescueAndOverrideHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	t.Cleanup(core.SetTestInspectDevice(func(context.Context, platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error) {
		return &platforms.DeviceCheckExecution{ExitCode: 0, Status: "inspected", Completeness: "complete", Limitations: []string{}, Details: map[string]any{
			"kind": platforms.PreflightKind, "models": []any{}, "recommendation": map[string]any{}, "platform_capabilities": map[string]any{},
			"hardware": map[string]any{"os": "darwin", "arch": "arm64", "cpu_model": "Apple M4", "logical_cpus": 10, "apple_silicon": true, "memory_total_bytes": int64(16) << 30, "memory_available_bytes": int64(14) << 30},
		}}, nil
	}))
	t.Cleanup(core.SetTestLocalDiskFreeBytes(func(string) *int64 { return ptr(int64(500) << 30) }))

	t.Run("wont_fit_blocks_primary_keeps_download_only_and_supports_switch_or_override", func(t *testing.T) {
		var mu sync.Mutex
		var starts []core.URLEvalRequest
		fixture := urlEvalRescueInspectFixture()
		urlEvalStub(t, func(string, string, []string) (inferyard.ModelInspectResult, *core.ApiError) {
			return fixture, nil
		}, func(req core.URLEvalRequest) (core.URLEvalResult, *core.ApiError) {
			mu.Lock()
			starts = append(starts, req)
			mu.Unlock()
			return core.URLEvalResult{NodeID: core.LocalNodeID, Mode: req.Mode, Suites: req.Suites, DownloadTask: core.DownloadTask{TaskId: "rescue-" + req.Mode, Kind: "model", State: "downloading"}}, nil
		})
		s := urlEvalTestState(t, "models")
		s.markModelsTabManual(modelsTabInstalled)
		updates, tt := t2BindRefresh(s, nil), urlEvalRenderShell(s, 1440, 960)
		defer tt.Close()

		overlayClickSettle(t, tt, tr("downloads.url_eval.entry.run"))
		replaceTextBoxInput(t, tt, tr("downloads.models.custom_url_label"), "https://hf.co/unsloth/Qwen3-32B-GGUF", true)
		overlayClickSettle(t, tt, tr("downloads.url_eval.preflight_action"))
		drainNodeUpdates(t, updates, "wont_fit inspect", func() bool {
			tt.Frame()
			return s.ensureDownloadsUI().urlEval.inspect != nil
		})
		settleFrames(tt)

		kvSummary := trf("downloads.url_eval.hw_fit_memory_kv", "memory", catalogHumanSize(36<<30), "context", "8K")
		switchVarLbl := trf("downloads.url_eval.rescue.switch_variant", "variant", "Q4_K_M")
		requireTexts(t, tt, kvSummary, tr("downloads.url_eval.rescue.title"), switchVarLbl)

		dlBtn := requireRole(t, tt, ui.RoleButton, tr("downloads.url_eval.action.download_only"))
		runBtn := requireRole(t, tt, ui.RoleButton, tr("downloads.url_eval.action.one_click_run"))
		t2Assert(t, !dlBtn.Disabled, "download_only must remain enabled when memory exceeds budget")
		t2Assert(t, runBtn.Disabled, "one_click_run must be disabled when memory exceeds budget without override")

		overlayClickSettle(t, tt, switchVarLbl)
		settleFrames(tt)
		t2Assert(t, s.ensureDownloadsUI().urlEval.variantID == "q4", "variant must switch to q4, got %q", s.ensureDownloadsUI().urlEval.variantID)
		t2Assert(t, !requireRole(t, tt, ui.RoleButton, tr("downloads.url_eval.action.one_click_run")).Disabled, "one_click_run must unlock after switching to fitting variant")

		s.ensureDownloadsUI().urlEval.variantID = "q8"
		s.notify()
		settleFrames(tt)
		t2Assert(t, requireRole(t, tt, ui.RoleButton, tr("downloads.url_eval.action.one_click_run")).Disabled, "switching back to wont_fit variant must re-block primary")

		clickMatchedRole(t, tt, ui.RoleCheckBox, tr("downloads.url_eval.rescue.force_override"), false)
		settleFrames(tt)
		t2Assert(t, s.ensureDownloadsUI().urlEval.allowMemoryOverride, "checkbox must enable allowMemoryOverride")
		t2Assert(t, !requireRole(t, tt, ui.RoleButton, tr("downloads.url_eval.action.one_click_run")).Disabled, "checkbox override must unlock one_click_run")

		overlayClickSettle(t, tt, tr("downloads.url_eval.mode_tab.eval"))
		settleFrames(tt)
		t2Assert(t, !s.ensureDownloadsUI().urlEval.allowMemoryOverride, "changing mode must reset allowMemoryOverride")
		t2Assert(t, requireRole(t, tt, ui.RoleButton, tr("downloads.url_eval.action.one_click_eval")).Disabled, "eval button must be disabled after mode switch reset")

		clickMatchedRole(t, tt, ui.RoleCheckBox, tr("downloads.url_eval.rescue.force_override"), false)
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("downloads.url_eval.action.one_click_eval"))
		drainNodeUpdates(t, updates, "force override eval", func() bool {
			tt.Frame()
			mu.Lock()
			defer mu.Unlock()
			return len(starts) == 1
		})
		mu.Lock()
		got := starts[0]
		mu.Unlock()
		t2Assert(t, got.ForceMemoryOverride && got.Variant == "q8" && got.Mode == "eval", "expected ForceMemoryOverride=true req, got %+v", got)
	})

	t.Run("switch_node_action_switches_active_node_and_reinspects", func(t *testing.T) {
		var mu sync.Mutex
		var inspectedNodes []string
		fixture := urlEvalRescueInspectFixture()
		urlEvalStub(t, func(string, string, []string) (inferyard.ModelInspectResult, *core.ApiError) {
			return fixture, nil
		}, func(req core.URLEvalRequest) (core.URLEvalResult, *core.ApiError) {
			return core.URLEvalResult{}, nil
		})
		prevInspect := urlEvalInspect
		t.Cleanup(func() { urlEvalInspect = prevInspect })
		urlEvalInspect = func(_ context.Context, _ *core.Service, nodeID, _, _ string, _ []string) (inferyard.ModelInspectResult, *core.ApiError) {
			mu.Lock()
			inspectedNodes = append(inspectedNodes, core.CanonicalNodeID(nodeID))
			mu.Unlock()
			return fixture, nil
		}

		s := urlEvalTestState(t, "models")
		s.markModelsTabManual(modelsTabInstalled)
		s.nodes.activeID = core.LocalNodeID
		s.nodes.setActiveNodeFn = func(string) *core.ApiError { return nil }
		s.nodes.snapshots = []core.NodeSnapshot{
			{
				Record:         core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: "Local-16G"},
				Online:         true,
				DeviceSnapshot: core.DeviceResponse{Snapshot: json.RawMessage(c2Snap16G14Free)},
			},
			{
				Record:         core.NodeRecord{NodeID: "gpu-big", DisplayName: "Big-H100"},
				Online:         true,
				DeviceSnapshot: core.DeviceResponse{Snapshot: testNodeDeviceJSON("linux", "amd64", "EPYC", 256, "NVIDIA H100", 80, 1)},
			},
		}
		updates, tt := t2BindRefresh(s, nil), urlEvalRenderShell(s, 1440, 960)
		defer tt.Close()

		overlayClickSettle(t, tt, tr("downloads.url_eval.entry.run"))
		replaceTextBoxInput(t, tt, tr("downloads.models.custom_url_label"), "https://hf.co/unsloth/Qwen3-32B-GGUF", true)
		overlayClickSettle(t, tt, tr("downloads.url_eval.preflight_action"))
		drainNodeUpdates(t, updates, "initial local inspect", func() bool {
			tt.Frame()
			return s.ensureDownloadsUI().urlEval.inspect != nil
		})
		settleFrames(tt)

		switchNodeLbl := trf("downloads.url_eval.rescue.switch_node", "node", "Big-H100")
		requireRole(t, tt, ui.RoleButton, switchNodeLbl)
		overlayClickSettle(t, tt, switchNodeLbl)
		drainNodeUpdates(t, updates, "remote reinspect after node switch", func() bool {
			tt.Frame()
			mu.Lock()
			defer mu.Unlock()
			return s.activeNodeID() == "gpu-big" && slices.Contains(inspectedNodes, "gpu-big")
		})
		t2Assert(t, s.activeNodeID() == "gpu-big", "active node must switch to gpu-big, got %q", s.activeNodeID())
	})
}

func TestURLEvalJobStatusEventsAndActionsHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	eng := core.EngineAsset{Name: "llama.cpp · b9000", Family: "llama-cpp", Backend: "metal", Version: "b9000", Path: "/engines/llama"}
	mod := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5) << 30), Path: "/models/Qwen3-8B-Q4_K_M.gguf"}
	s := newLOCA24TestState("models", []core.EngineAsset{eng}, []core.ModelAsset{mod}, c2Snap16G14Free)
	s.markModelsTabManual(modelsTabInstalled)

	makeEvent := func(job core.URLEvalJob) core.Event {
		raw, err := json.Marshal(map[string]any{"node_id": job.NodeID, "task_id": job.TaskID, "stage": job.Stage, "job": job})
		t2Assert(t, err == nil, "marshal url_eval.state: %v", err)
		return core.Event{Type: "url_eval.state", Data: raw}
	}

	autoJob := core.URLEvalJob{
		TaskID:              "job-auto",
		NodeID:              core.LocalNodeID,
		Mode:                "run",
		Stage:               "starting_service",
		Model:               mod.Name,
		Engine:              eng.Name,
		ContextSize:         4096,
		AutoAdjustedContext: 4096,
		UpdatedAt:           "2026-12-30T07:00:01Z",
	}
	s.ingestCoreEvents([]core.Event{makeEvent(autoJob)})
	wantToast := l10n.TRf("downloads.url_eval.toast.auto_adjusted_context", "context", "4K")
	t2Assert(t, len(s.pendingToasts) == 1 && s.pendingToasts[0].Title == wantToast, "expected single auto-adjust toast %q, got %+v", wantToast, s.pendingToasts)

	autoJobDone := autoJob
	autoJobDone.Stage = "done"
	autoJobDone.UpdatedAt = "2026-12-30T07:00:05Z"
	s.ingestCoreEvents([]core.Event{makeEvent(autoJobDone)})
	t2Assert(t, len(s.pendingToasts) == 1, "auto-adjust toast must be deduped across starting_service -> done, got %d", len(s.pendingToasts))

	failJob := core.URLEvalJob{
		TaskID:    "job-fail",
		NodeID:    core.LocalNodeID,
		Mode:      "run",
		Stage:     "failed",
		Model:     mod.Name,
		Engine:    eng.Name,
		Error:     &core.ApiError{Code: "insufficient_memory", Message: "Not enough memory for launch"},
		UpdatedAt: "2026-12-30T07:01:00Z",
	}
	s.ingestCoreEvents([]core.Event{makeEvent(failJob)})

	tt := urlEvalRenderShell(s, 1440, 960)
	defer tt.Close()

	requireTexts(t, tt,
		tr("downloads.url_eval.status.heading"),
		tr("downloads.url_eval.stage.done_run"),
		trf("downloads.url_eval.badge.auto_adjusted_context", "context", "4K"),
		tr("downloads.url_eval.stage.failed"),
		tr("downloads.url_eval.action.adjust_params_start"),
	)

	overlayClickSettle(t, tt, tr("downloads.url_eval.action.adjust_params_start"))
	settleFrames(tt)
	t2Assert(t, s.serviceParams.open && s.serviceParams.model == mod.Name, "clicking adjust params must open service params drawer for %q, got open=%v model=%q", mod.Name, s.serviceParams.open, s.serviceParams.model)
	s.serviceParams.open = false
	s.notify()
	settleFrames(tt)

	s.dismissURLEvalJob("job-fail")
	s.notify()
	settleFrames(tt)
	allText := strings.Join(tt.Texts(), "\n")
	t2Assert(t, !strings.Contains(allText, tr("downloads.url_eval.stage.failed")), "dismissed failed URL eval job must disappear from models view")
}
