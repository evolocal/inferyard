package pages

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func TestFeedbackRecentErrorComparesTimestampsByInstant(t *testing.T) {
	t.Run("pickNewerFeedbackError", func(t *testing.T) {
		a := recentFeedbackError{headline: "frac-z"}
		b := recentFeedbackError{headline: "base-z"}
		got, ok := pickNewerFeedbackError(a, "2026-12-20T12:00:00.5Z", true, b, "2026-12-20T12:00:00Z", true)
		if !ok || got.headline != "frac-z" {
			t.Fatalf("expected .5Z to beat Z, got ok=%v headline=%q", ok, got.headline)
		}
		older := recentFeedbackError{headline: "offset-older"}
		newer := recentFeedbackError{headline: "utc-newer"}
		got, ok = pickNewerFeedbackError(older, "2026-12-20T14:00:00+02:00", true, newer, "2026-12-20T12:30:00Z", true)
		if !ok || got.headline != "utc-newer" {
			t.Fatalf("expected 12:30Z to beat 14:00+02:00 (12:00Z), got ok=%v headline=%q", ok, got.headline)
		}
	})

	t.Run("local_and_remote_lists", func(t *testing.T) {
		t0 := "2026-12-20T12:00:00Z"
		tFrac := "2026-12-20T12:00:00.5Z"
		tOffsetOlder := "2026-12-20T14:00:00+02:00"
		errBase := &core.ApiError{Code: "base"}
		errFrac := &core.ApiError{Code: "frac"}
		errOffset := &core.ApiError{Code: "offset"}

		s := readyState("overview")
		s.downloads = []core.DownloadTask{
			{TaskId: "d-base", State: "failed", StartedAt: t0, Error: errBase},
			{TaskId: "d-offset", State: "failed", StartedAt: tOffsetOlder, Error: errOffset},
			{TaskId: "d-frac", State: "failed", StartedAt: tFrac, Error: errFrac},
		}
		if got, _, ok := s.latestLocalDownloadErrorWithTime(); !ok || got.err.Code != "frac" {
			t.Fatalf("local download: got ok=%v err=%+v, want frac", ok, got.err)
		}

		s.tasks = []core.RunTask{
			{TaskId: "r-base", State: "failed", StartedAt: &t0, Error: errBase},
			{TaskId: "r-offset", State: "failed", StartedAt: &tOffsetOlder, Error: errOffset},
			{TaskId: "r-frac", State: "failed", StartedAt: &tFrac, Error: errFrac},
		}
		if got, _, ok := s.latestLocalRunErrorWithTime(""); !ok || got.err.Code != "frac" {
			t.Fatalf("local run: got ok=%v err=%+v, want frac", ok, got.err)
		}

		node := core.NodeSnapshot{
			Record: core.NodeRecord{NodeID: "node-a"},
			Downloads: []core.RemoteDownloadTask{
				{TaskID: "rd-base", Title: "model-base", State: "failed", StartedAt: t0, Error: errBase},
				{TaskID: "rd-offset", Title: "model-offset", State: "failed", StartedAt: tOffsetOlder, Error: errOffset},
				{TaskID: "rd-frac", Title: "model-frac", State: "failed", StartedAt: tFrac, Error: errFrac},
			},
			Jobs: []core.RemoteNodeJob{
				{Task: core.RunTask{TaskId: "rj-base", State: "failed", StartedAt: &t0, Error: errBase}},
				{Task: core.RunTask{TaskId: "rj-offset", State: "failed", StartedAt: &tOffsetOlder, Error: errOffset}},
				{Task: core.RunTask{TaskId: "rj-frac", State: "failed", StartedAt: &tFrac, Error: errFrac}},
			},
		}
		if got, _, ok := s.latestRemoteDownloadErrorWithTime(node, "node-a"); !ok || got.err.Code != "frac" {
			t.Fatalf("remote download: got ok=%v err=%+v, want frac", ok, got.err)
		}
		if got, _, ok := s.latestRemoteJobErrorWithTime(node, "node-a"); !ok || got.err.Code != "frac" {
			t.Fatalf("remote job: got ok=%v err=%+v, want frac", ok, got.err)
		}
	})
}

func TestReactiveNotifyAsyncOffThreadNilContextAndMutex(t *testing.T) {
	s := readyState("overview")
	var synced atomic.Int32
	var dummy int
	hub := &windowSignalHub{
		rev: ui.NewSignal(uint64(0)),
		entries: map[any]*boundSignalEntry{
			&dummy: {sync: func() { synced.Add(1) }},
		},
	}
	s.attachWindowHub(hub)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 64 {
				s.notifyAsync()
				_ = hub.deferIfPressHeld()
				if hub.beginAsyncFrame() {
					_ = hub.consumeAsyncFrame()
				}
				hub.clearAsyncFramePending()
			}
		}()
	}
	wg.Wait()

	if synced.Load() != 0 {
		t.Fatalf("expected notifyAsync with nil context not to call hub.syncAll off the UI thread, got %d calls", synced.Load())
	}
	if hub.rev.Peek() != 0 {
		t.Fatalf("expected notifyAsync with nil context not to bump hub.rev off the UI thread, got %d", hub.rev.Peek())
	}
}

func TestSpeedSyncTasksPreservesPartialResult(t *testing.T) {
	s := readyState("benchmarks")
	w := s.ensureSpeedWorkspace()
	res := &inferyard.ContextSpeedResult{ReadState: "readable"}
	samples := []speedSample{{reason: "partial"}}
	summary := &speedSample{}
	w.current = &speedTask{
		id:      "cs-1",
		stage:   speedPartial,
		result:  res,
		samples: samples,
		summary: summary,
	}

	s.syncSpeedTasks([]core.RunTask{
		{
			TaskId: "cs-1",
			Kind:   "context_speed",
			State:  "done",
			ContextSpeed: &core.ContextSpeedTask{
				Model:   "m",
				Engine:  "e",
				Context: 65536,
				Stage:   "done",
			},
		},
	})

	if w.current == nil {
		t.Fatal("expected w.current populated")
	}
	if w.current.result != res || len(w.current.samples) != 1 || w.current.summary != summary {
		t.Fatalf("expected syncSpeedTasks to preserve result/samples/summary, got %+v", w.current)
	}
	if w.current.stage != speedPartial {
		t.Fatalf("expected syncSpeedTasks to preserve speedPartial stage, got %v", w.current.stage)
	}

	other := &speedTask{id: "cs-2", stage: speedDone}
	preserveSpeedResult(w.current, other)
	if other.stage != speedDone {
		t.Fatalf("did not expect speedPartial to leak across different task IDs, got %v", other.stage)
	}
}

func TestRemoteStandalonePreparingPreservedWhenLocalLaunchOrStopFinishes(t *testing.T) {
	const model = "qwen-7b"
	t.Run("local_launch_error_after_switching_to_remote", func(t *testing.T) {
		s, updates := newRemoteTargetTestState()
		svc, err := core.New(t.Context(), core.Options{SettingsPath: filepath.Join(t.TempDir(), "settings.json")})
		if err != nil {
			t.Fatalf("core.New: %v", err)
		}
		s.service = svc
		s.nodes.activeID = core.LocalNodeID
		s.resetTargetTransientSelections()
		s.launchLocalStandaloneRequestOnPage("models", core.StandaloneStartRequest{Model: model, Engine: "llama"})

		// Wait until the background launch posts its UI update, then switch to node-b before applying it.
		var apply func()
		select {
		case apply = <-updates:
		case <-t.Context().Done():
			t.Fatal("context cancelled waiting for local launch UI callback")
		}
		s.nodes.activeID = "node-b"
		s.resetTargetTransientSelections()
		s.standalone.setPreparingForNode("node-b", model, true, "node-b")
		existingErr := &core.ApiError{Code: "node_b_error"}
		s.failure, s.failurePage = existingErr, "services"

		apply()
		if !s.standalone.isPreparing(model) || !s.standalone.isPreparingForNode("node-b", model) {
			t.Fatal("local launch completion cleared node-b preparing state")
		}
		if s.standalone.isPreparingForNode(core.LocalNodeID, model) {
			t.Fatal("expected local preparing state cleared after completion")
		}
		if s.failure != existingErr || s.failurePage != "services" {
			t.Fatalf("local launch completion overwrote node-b failure: got (%+v, %q)", s.failure, s.failurePage)
		}
	})

	t.Run("local_stop_error_after_switching_to_remote", func(t *testing.T) {
		s, updates := newRemoteTargetTestState()
		svc, err := core.New(t.Context(), core.Options{SettingsPath: filepath.Join(t.TempDir(), "settings.json")})
		if err != nil {
			t.Fatalf("core.New: %v", err)
		}
		s.service = svc
		s.nodes.activeID = core.LocalNodeID
		s.resetTargetTransientSelections()
		s.standalone.setPreparingForNode(core.LocalNodeID, model, true, core.LocalNodeID)
		// "__primary__" makes StopManagedServiceAndWait return invalid_request deterministically.
		s.stopManagedServiceOnPageThen("models", "__primary__", nil)

		var apply func()
		select {
		case apply = <-updates:
		case <-t.Context().Done():
			t.Fatal("context cancelled waiting for local stop UI callback")
		}
		s.nodes.activeID = "node-b"
		s.resetTargetTransientSelections()
		s.standalone.setPreparingForNode("node-b", model, true, "node-b")

		apply()
		if !s.standalone.isPreparing(model) || !s.standalone.isPreparingForNode("node-b", model) {
			t.Fatal("local stop error cleared node-b preparing state")
		}
		if s.standalone.isPreparingForNode(core.LocalNodeID, model) {
			t.Fatal("expected local preparing state cleared after stop error")
		}
	})
}
