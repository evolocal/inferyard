package pages

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestRecentEngineMissingAndFailureBannerHeadless(t *testing.T) {
	const (
		engName       = "llama.cpp · Metal"
		missingEngine = "RemovedEngine · Metal"
		modelName     = "Qwen3-8B-Q4_K_M.gguf"
	)
	newState := func(t *testing.T) *viewState {
		t.Helper()
		s := newRegistryState("services", []core.EngineAsset{{Name: engName, Family: "llama-cpp", Path: "/engines/llama-server"}}, []core.ModelAsset{{Name: modelName, Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), Path: "/models/qwen.gguf", ContextLength: ptr(int64(32768))}})
		s.ctx, s.serveSupported = t.Context(), true
		return s
	}
	t.Run("recent_record_missing_engine_opens_drawer_with_notice", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s := newState(t)
		s.recentServices = []core.ServicePreset{{NodeID: core.LocalNodeID, Model: modelName, Engine: missingEngine, ContextSize: 8192, LastStartedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}}
		tt := t1Render(t, s.view, 1240, 1400)
		requireTexts(t, tt, tr("services.section.recent"), tr("services.recent.badge.engine_missing"), "Qwen3-8B-Q4_K_M")
		clickMatchedRole(t, tt, ui.RoleButton, tr("common.start")+" · "+modelName, false)
		settleFrames(tt)
		if !s.serviceParams.open || s.serviceParams.mode != serviceParamsModePreset || s.serviceParams.model != modelName || s.serviceParams.engine != engName || s.serviceParams.engineNotice != missingEngine {
			t.Fatalf("missing engine should open preset drawer with preselected engine and notice: %+v", s.serviceParams)
		}
		if s.failure != nil {
			t.Fatalf("missing engine click must not trigger launch error: %+v", s.failure)
		}
		requireTexts(t, tt, tr("services.params.title.preset"), trf("services.recent.engine_missing.drawer_notice", "engine", missingEngine, "current", engName))
	})
	t.Run("missing_error_annotates_target_and_success_clears_old_banner", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s := newState(t)
		s.recentServices = []core.ServicePreset{{NodeID: core.LocalNodeID, Model: modelName, Engine: missingEngine, ContextSize: 8192, LastStartedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}}
		missingReq := core.StandaloneStartRequest{Model: modelName, Engine: missingEngine, ContextSize: 8192}
		s.recordStandaloneStartError("services", core.LocalNodeID, missingReq, core.Err("not_found"))
		if s.failure == nil || s.failure.Code != "not_found" || s.failurePage != "services" || s.standalone.bannerRepairTarget == (standaloneRepairTarget{}) {
			t.Fatalf("expected missing target failure state, got failure=%+v page=%q target=%+v", s.failure, s.failurePage, s.standalone.bannerRepairTarget)
		}
		for _, want := range []string{modelName, missingEngine, tr("services.recent.source.record")} {
			if !strings.Contains(s.failure.Message, want) {
				t.Fatalf("annotated failure message %q missing %q", s.failure.Message, want)
			}
		}
		tt := t1Render(t, s.view, 1240, 1200)
		requireTexts(t, tt, tr("err.not_found"), s.failure.Message, tr("services.recent.engine_missing.action.reselect"))
		overlayClickSettle(t, tt, tr("services.recent.engine_missing.action.reselect"))
		if !s.serviceParams.open || s.serviceParams.engineNotice != missingEngine || s.serviceParams.model != modelName {
			t.Fatalf("recovery action must open drawer with missing engine notice: %+v", s.serviceParams)
		}
		requireTexts(t, tt, trf("services.recent.engine_missing.drawer_notice", "engine", missingEngine, "current", engName))

		reqOK := core.StandaloneStartRequest{Model: modelName, Engine: engName, ContextSize: 8192}
		s.failure, s.failurePage, s.standalone.bannerRepairTarget = core.Err("not_found"), "services", standaloneRepairTarget{core.LocalNodeID, modelName, missingEngine}
		s.markStandalonePreparing(core.LocalNodeID, reqOK)
		if s.failure != nil || s.failurePage != "" {
			t.Fatalf("new local launch start must clear old page failure banner: failure=%+v page=%q", s.failure, s.failurePage)
		}
		s.nodes.activeID, s.nodes.snapshots = "node-r", []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "node-r"}, Online: true}}
		s.failure, s.failurePage, s.standalone.bannerRepairTarget = core.Err("not_found"), "services", standaloneRepairTarget{"node-r", modelName, missingEngine}
		s.launchStandaloneOnPage("services", "", reqOK)
		if s.failure == nil || s.failurePage != "services" {
			t.Fatalf("local restart continuation while viewing remote node must preserve remote failure: failure=%+v page=%q", s.failure, s.failurePage)
		}
		s.nodes.activeID = core.LocalNodeID
		s.recordStandaloneStartError("services", core.LocalNodeID, reqOK, core.Err("not_found"))
		if s.failure == nil {
			t.Fatal("expected failure before successful local launch")
		}
		s.finishStandaloneLaunchSuccess("services", reqOK, core.EngineState{ServiceID: "svc-ok", State: "running", ModelName: modelName, EngineName: engName})
		if s.failure != nil || s.failurePage != "" || s.standalone.bannerRepairTarget != (standaloneRepairTarget{}) {
			t.Fatalf("successful local launch must clear old failure banner: failure=%+v page=%q target=%+v", s.failure, s.failurePage, s.standalone.bannerRepairTarget)
		}

		s.failure, s.failurePage, s.standalone.bannerRepairTarget = core.Err("not_found"), "services", standaloneRepairTarget{"node-r", modelName, missingEngine}
		s.nodes.activeID, s.nodes.snapshots = "node-r", []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "node-r"}, Online: true}}
		s.nodes.startTargetServiceFn = func(context.Context, string, core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
			return core.EngineState{ServiceID: "svc-r", State: "running"}, nil
		}
		wait := withWindowUpdates(s, 4)
		s.launchRemoteStandaloneRequestOnPage("services", "node-r", reqOK)
		wait(t, 1)
		if s.failure != nil || s.failurePage != "" || s.standalone.bannerRepairTarget != (standaloneRepairTarget{}) {
			t.Fatalf("successful remote launch must clear old failure banner: failure=%+v page=%q target=%+v", s.failure, s.failurePage, s.standalone.bannerRepairTarget)
		}
	})
}
