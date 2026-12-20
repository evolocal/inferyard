package pages

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
)

func TestW4EPressHoldHelpersRaceFree(t *testing.T) {
	hub := &windowSignalHub{rev: ui.NewSignal(uint64(0))}
	hub.beginRootPressHold()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 64 {
				hub.beginElementPress()
				_ = hub.isPressHeld()
				_ = hub.deferIfPressHeld()
				hub.endElementPress()
			}
		}()
	}
	wg.Wait()
	if !hub.isPressHeld() {
		t.Fatal("expected root press hold still active")
	}
	hub.scheduleEndRootPressHold(nil)
	if hub.isPressHeld() || hub.rev.Peek() != 1 {
		t.Fatalf("expected root release to clear pressHeld and flush pendingAsync once, held=%v rev=%d", hub.isPressHeld(), hub.rev.Peek())
	}
	hub.clearPressHold()
}

func TestW4EVisibleRemoteDownloadsComparesRFC3339Instants(t *testing.T) {
	tasks := []core.RemoteDownloadTask{
		{TaskID: "older-offset", Kind: "model", Title: "m", SourceURL: "https://example/m", State: "failed", StartedAt: "2026-12-20T14:00:00+02:00"},
		{TaskID: "newer-utc", Kind: "model", Title: "m", SourceURL: "https://example/m", State: "failed", StartedAt: "2026-12-20T12:30:00Z"},
	}
	visible := visibleRemoteDownloads(tasks, map[string]string{})
	if len(visible) != 1 || visible[0].TaskID != "newer-utc" {
		t.Fatalf("expected newer-utc to win over 14:00+02:00 (12:00Z), got %+v", visible)
	}
}

func TestW4EStrataDownloadRetryActiveAndWorkspaceCheck(t *testing.T) {
	s := readyState("engines")
	s.settings.Effective.WorkspaceRoot = ptr(t.TempDir())
	s.downloads = []core.DownloadTask{
		{TaskId: "strata-active", Kind: core.ManagedStrataInstallMode, State: "downloading"},
	}
	polyFailed := core.DownloadTask{TaskId: "poly-fail", Kind: "polystrata", State: "failed"}
	if !s.downloadRetryActive(polyFailed) {
		t.Fatal("active strata install must block polystrata retry")
	}
	relStrata := core.DownloadTask{TaskId: "s-rel", Kind: core.ManagedStrataInstallMode, OutDir: "relative/path"}
	if s.downloadTaskInCurrentWorkspace(relStrata) {
		t.Fatal("relative strata OutDir must fail workspace containment check")
	}
}

func TestW4EModelDownloadStopsWhenEngineFails(t *testing.T) {
	s := readyState("models")
	updates := makeUpdatesChan(s)
	modelCalls := 0
	s.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
		createEngineDownload: func(_, _ string) (core.DownloadTask, *core.ApiError) {
			return core.DownloadTask{}, core.Err("disk_full")
		},
		createModelDownload: func(_ context.Context, _ core.CreateDownloadRequest, _ string) (core.DownloadTask, *core.ApiError) {
			modelCalls++
			return core.DownloadTask{TaskId: "m-1"}, nil
		},
	}
	plan := modelDownloadPlan{
		Kind:  modelDownloadInstallEngine,
		Build: core.EnginePlatformBuild{AcquireMode: core.EngineAcquireDirect},
	}
	intent := modelDownloadIntent{SourceURL: "https://example.com/model.gguf"}
	s.executeLocalModelDownload(intent, plan, true)
	drainWindowBusy(t, s, updates)
	if modelCalls != 0 {
		t.Fatalf("expected model download skipped when engine download fails, got %d calls", modelCalls)
	}
	if s.failure == nil || s.failure.Code != "disk_full" {
		t.Fatalf("expected disk_full error surfaced, got %+v", s.failure)
	}
}

func TestW4ECompletionRoutingDoesNotOverwriteActiveRunSelection(t *testing.T) {
	s := readyState("benchmarks")
	s.engine, s.model = "active-eng", "active-model"
	s.tasks = []core.RunTask{{TaskId: "r-1", State: "running"}}
	s.pendingTaskSelection = &pendingTaskBenchmarkSelection{
		task:          core.DownloadTask{TaskId: "dl-1", Kind: "model"},
		kind:          taskSelectionKindModel,
		initialEngine: "active-eng",
		initialModel:  "active-model",
	}
	if s.applyPendingTaskBenchmarkSelection("active-eng", "active-model", "", "") {
		t.Fatal("pending task selection must not apply while a run is active")
	}
	s.openLocalBenchmarkForTask(core.DownloadTask{TaskId: "dl-1", Kind: "model"}, taskSelectionKindModel)
	if s.engine != "active-eng" || s.model != "active-model" {
		t.Fatalf("active run selection overwritten: engine=%q model=%q", s.engine, s.model)
	}
}

func TestW4ERemoteViewDoesNotSuppressLocalNotifications(t *testing.T) {
	s, _ := newRemoteTargetTestState()
	s.nodes.activeID = "node-a"
	s.selected = "engines"
	s.engine = "llama-cpp"
	s.ingestCoreEvent(core.Event{
		Type: "engine.check",
		Data: json.RawMessage(`{"engine":"llama-cpp","eligibility":{"state":"ineligible","reason":"missing_dep"}}`),
	})
	if len(s.notifications().items) == 0 {
		t.Fatal("expected local engine.check notification not suppressed while viewing remote engines page")
	}
	s.ingestDownloadStateEvent(core.DownloadTask{TaskId: "dl-e", Kind: "engine", State: "failed", DisplayName: "llama"})
	if len(s.notifications().items) < 2 {
		t.Fatal("expected local download.state notification not suppressed while viewing remote engines page")
	}
}

func TestW4EStaleRefreshDoesNotOverwriteNewerDownloadGen(t *testing.T) {
	s := readyState("models")
	staleSnap := []core.DownloadTask{{TaskId: "dl-1", State: "downloading"}}
	freshSnap := []core.DownloadTask{{TaskId: "dl-1", State: "done"}}
	gen := s.downloadEventGen.Load()
	s.downloadEventGen.Add(1)
	s.downloads = freshSnap
	s.applyRefreshCoreAndDetail(refreshBatch{downloadGen: gen, downloads: staleSnap})
	if len(s.downloads) != 1 || s.downloads[0].State != "done" {
		t.Fatalf("stale refresh overwrote newer download state: %+v", s.downloads)
	}
}

func TestW4EOpenSpeedAndStartSpeedGuards(t *testing.T) {
	s := readyState("benchmarks")
	svc, err := core.New(t.Context(), core.Options{SettingsPath: filepath.Join(t.TempDir(), "settings.json")})
	if err != nil {
		t.Fatalf("core.New: %v", err)
	}
	s.service = svc
	s.openSpeed("missing")
	if s.selected != "benchmarks" {
		t.Fatalf("openSpeed(missing) should not navigate away, selected=%q", s.selected)
	}
	s.ensureSpeedWorkspace().history = []*speedTask{{id: "sp-1"}}
	s.service = nil
	s.openSpeed("sp-1")
	if s.selected != "benchmarks" {
		t.Fatalf("openSpeed with nil service should not navigate away, selected=%q", s.selected)
	}

	sRemote, updates := newRemoteTargetTestState()
	sRemote.nodes.activeID = "node-a"
	sRemote.startSpeed()
	select {
	case <-updates:
		t.Fatal("startSpeed must return early in remoteView")
	default:
	}
}
