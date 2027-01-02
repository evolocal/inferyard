package pages

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestOverviewDownloadVisibilityActiveAndFailedHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	total := int64(4 << 30)
	s := readyState("overview")
	s.downloads = []core.DownloadTask{
		{TaskId: "m-act", Kind: "model", DisplayName: "Qwen3-8B-Q4.gguf", OutName: "Qwen3-8B-Q4.gguf", State: "downloading", Stage: "downloading", DownloadedBytes: 1 << 30, TotalBytes: &total, BytesPerSecond: ptr(float64(20 << 20))},
		{TaskId: "e-fail", Kind: "engine", DisplayName: "llama.cpp · b13722", OutName: "llama.cpp", State: "failed", Error: &core.ApiError{Code: "network_timeout", Message: "timed out"}},
		{TaskId: "m-done", Kind: "model", DisplayName: "AlreadyDone.gguf", OutName: "AlreadyDone.gguf", State: "done", DownloadedBytes: total, TotalBytes: &total},
	}

	for _, w := range []int{1440, 880} {
		tt := renderThemed(s.reactiveSection(s.overviewView), w, 1200)
		settleFrames(tt)
		requireTexts(t, tt, tr("downloads.section.tasks"), "Qwen3-8B-Q4.gguf", "llama.cpp · b13722", tr("common.action.cancel_download"))
		requireNoTexts(t, tt, "AlreadyDone.gguf")
		tt.Close()
	}
}

func TestModelsDownloadCombinedDiskPreflightBlocksBeforeEngineQueue(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := readyState("models")
	s.ctx = t.Context()
	updates := make(chan func(), 8)
	s.updateWindow = func(fn func()) { updates <- fn }
	freeBytes := int64(10 * catalog.GiB)
	s.registry.DiskFreeBytes = &freeBytes

	var engineCalls, modelCalls atomic.Int32
	s.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
		createEngineDownload: func(_, _ string) (core.DownloadTask, *core.ApiError) {
			engineCalls.Add(1)
			return core.DownloadTask{TaskId: "e-1"}, nil
		},
		createModelDownload: func(_ context.Context, _ core.CreateDownloadRequest, _ string) (core.DownloadTask, *core.ApiError) {
			modelCalls.Add(1)
			return core.DownloadTask{TaskId: "m-1"}, nil
		},
	}

	plan := modelDownloadPlan{
		Kind:   modelDownloadInstallEngine,
		Family: core.EngineFamilyCatalog{ID: "llama-cpp", Name: "llama.cpp"},
		Build: core.EnginePlatformBuild{
			ID:          "llama-macos",
			AcquireMode: core.EngineAcquireDirect,
			Artifacts:   []core.EngineArtifact{{URL: "https://example.com/llama.tar.gz", Bytes: 500 << 20}},
		},
	}
	intent := modelDownloadIntent{
		Title:          "Large-20GB-Model.gguf",
		SourceURL:      "https://huggingface.co/example/large/resolve/0123456789abcdef0123456789abcdef01234567/Large-20GB-Model.gguf",
		EstimatedBytes: 20 * catalog.GiB,
	}

	s.executeModelDownloadPlan(intent, plan, true)
	for s.busy {
		select {
		case fn := <-updates:
			fn()
		case <-time.After(2 * time.Second):
			t.Fatal("timed out draining executeModelDownloadPlan")
		}
	}

	if engineCalls.Load() != 0 {
		t.Fatalf("expected 0 engine download tasks created when combined disk is insufficient, got %d", engineCalls.Load())
	}
	if modelCalls.Load() != 0 {
		t.Fatalf("expected 0 model download tasks created, got %d", modelCalls.Load())
	}
	if s.failure == nil || s.failure.Code != "insufficient_disk_space" {
		t.Fatalf("expected insufficient_disk_space failure, got %+v", s.failure)
	}
	reqBytes, okR := detailInt64(s.failure.Details, "required_bytes")
	availBytes, okA := detailInt64(s.failure.Details, "available_bytes")
	if !okR || reqBytes <= int64(20*catalog.GiB) || !okA || availBytes != freeBytes {
		t.Fatalf("unexpected disk error details: req=(%d,%v) avail=(%d,%v) details=%+v", reqBytes, okR, availBytes, okA, s.failure.Details)
	}
}

func TestErrorBannerInsufficientDiskSpaceFormatting(t *testing.T) {
	err := &core.ApiError{
		Code: "insufficient_disk_space",
		Details: map[string]any{
			"required_bytes":  int64(24 * catalog.GiB),
			"available_bytes": int64(10 * catalog.GiB),
		},
	}

	for _, loc := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		restore := l10n.SetTestLocale(loc)
		hl, extra, _, _ := resolveErrorBannerParts(err)
		wantHL := l10n.T(loc, "err.insufficient_disk_space")
		polyHL := l10n.T(loc, "err.polystrata.disk_insufficient")
		if hl != wantHL || hl == polyHL {
			restore()
			t.Fatalf("loc=%s headline=%q want=%q (must not equal polystrata %q)", loc, hl, wantHL, polyHL)
		}
		joined := strings.Join(extra, "\n")
		if !strings.Contains(joined, "24.00 GiB") || !strings.Contains(joined, "10.00 GiB") {
			restore()
			t.Fatalf("loc=%s expected formatted GiB details in extraLines, got %v", loc, extra)
		}
		restore()
	}
}

func TestWave2ZeroModelDeadEndsFixedHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))

	t.Run("chat_empty_zero_models_routes_to_models_recommended", func(t *testing.T) {
		s := readyState("chat")
		s.ctx = t.Context()
		s.registry.Models = nil
		s.modelsTab = modelsTabInstalled
		tt := renderThemed(s.reactiveSection(func() { s.renderChatEmptyReady(nil) }), 960, 640)
		defer tt.Close()
		settleFrames(tt)
		click(t, tt, tr("chat.empty.action_browse"))
		settleFrames(tt)
		if s.selected != "models" || s.modelsTab != modelsTabRecommended {
			t.Fatalf("expected models Recommended tab, got selected=%q modelsTab=%d", s.selected, s.modelsTab)
		}
	})

	t.Run("clients_detail_zero_models_and_disabled_tooltip", func(t *testing.T) {
		s := readyState("services")
		s.ctx = t.Context()
		s.serveSupported = false
		s.serveProbing = false
		s.registry.Models = nil
		s.clients.detailOpen = true
		s.clients.detailID = "codex"
		gw := core.GatewayStatus{Running: true}
		codex := core.ClientStatus{
			ClientID: "codex", DisplayName: "Codex", Kind: clientconnect.ClientKindCLI,
			Installed: true, CanConfigure: true, CanLaunch: true, Phase: clientconnect.PhaseNoModel,
		}
		tt := renderThemed(s.reactiveSection(func() {
			s.renderClientPrimaryCTA(codex, gw)
		}), 640, 200)
		settleFrames(tt)
		btn := requireRole(t, tt, ui.RoleButton, tr("chat.empty.action_browse"))
		if btn.Disabled {
			t.Fatalf("expected browse recommended models CTA to be enabled when 0 models installed")
		}
		click(t, tt, tr("chat.empty.action_browse"))
		settleFrames(tt)
		tt.Close()
		if s.selected != "models" || s.modelsTab != modelsTabRecommended || s.clients.detailOpen {
			t.Fatalf("expected models Recommended tab and closed drawer, got selected=%q tab=%d open=%v", s.selected, s.modelsTab, s.clients.detailOpen)
		}

		s.selected = "services"
		s.clients.detailOpen = true
		s.registry.Models = nil
		magpie := magpieTestClientStatus(magpieImportedStatus(), nil)
		ttMag := renderThemed(s.reactiveSection(func() {
			s.renderClientPrimaryCTA(magpie, gw)
		}), 640, 200)
		settleFrames(ttMag)
		magBtn := requireRole(t, ttMag, ui.RoleButton, tr("chat.empty.action_browse"))
		if magBtn.Disabled {
			t.Fatalf("expected magpieNoModel browse recommended CTA enabled when 0 models installed")
		}
		click(t, ttMag, tr("chat.empty.action_browse"))
		settleFrames(ttMag)
		ttMag.Close()
		if s.selected != "models" || s.modelsTab != modelsTabRecommended || s.clients.detailOpen {
			t.Fatalf("expected magpieNoModel CTA to route to models Recommended tab, got selected=%q tab=%d open=%v", s.selected, s.modelsTab, s.clients.detailOpen)
		}

		s.selected = "services"
		s.registry.Models = []core.ModelAsset{{Name: "Qwen3-8B.gguf", Format: "gguf", Available: true}}
		tt2 := renderThemed(s.reactiveSection(func() {
			s.renderClientPrimaryCTA(codex, gw)
		}), 640, 200)
		defer tt2.Close()
		settleFrames(tt2)
		startBtn := requireRole(t, tt2, ui.RoleButton, tr("common.action.start_model"))
		if !startBtn.Disabled {
			t.Fatal("expected Start Model button disabled when serveSupported=false")
		}
	})

	t.Run("dashboard_no_engines_button_uses_install_engine_label", func(t *testing.T) {
		s := readyState("benchmarks")
		s.ctx = t.Context()
		s.registry.Engines = nil
		s.checks.Supported = true
		s.progress = &inferyard.WorkspaceProgress{NextAction: "prepare_candidate"}
		tt := renderThemed(s.reactiveSection(s.candidateFields), 1080, 800)
		defer tt.Close()
		settleFrames(tt)
		requireTexts(t, tt, tr("library.hw.go_engines"))
		requireNoTexts(t, tt, tr("common.action.go_overview"))
		click(t, tt, tr("library.hw.go_engines"))
		settleFrames(tt)
		if s.selected != "engines" {
			t.Fatalf("expected engines page, got %q", s.selected)
		}
	})
}
