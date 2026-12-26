package core

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/adapters"
)

func TestEstimateRunTimingAndCaseElapsed(t *testing.T) {
	base := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	startedTask := base.Format(time.RFC3339Nano)
	c1Start := base.Add(1 * time.Second).Format(time.RFC3339Nano)
	c2Start := base.Add(5 * time.Second).Format(time.RFC3339Nano)
	c3Start := base.Add(11 * time.Second).Format(time.RFC3339Nano)

	task := RunTask{TaskId: "t-1", State: "running", StartedAt: &startedTask}
	prog := &RunProgress{
		Phase:         ptr("formal"),
		Done:          2,
		Total:         ptr(int64(5)),
		CurrentCaseId: ptr("case-3"),
		Cases: []CaseProgress{
			{CaseId: "case-1", State: "completed", StartedAt: &c1Start, DurationMs: ptr(4000.0)},
			{CaseId: "case-2", State: "completed", StartedAt: &c2Start, DurationMs: ptr(6000.0)},
			{CaseId: "case-3", State: "running", StartedAt: &c3Start},
			{CaseId: "case-4", State: "pending"},
			{CaseId: "case-5", State: "pending"},
		},
	}

	// At t+13s: case-3 has run 2s; avg is 5s; remaining = (5-2)s + 2*5s = 13s.
	est := EstimateRunTiming(task, prog, base.Add(13*time.Second))
	if est.ElapsedMS != 13000 || est.CompletedTimedCases != 2 || est.RemainingCases != 3 {
		t.Fatalf("unexpected basic timing: %+v", est)
	}
	if est.CurrentCaseElapsedMS == nil || *est.CurrentCaseElapsedMS != 2000 {
		t.Fatalf("expected current case elapsed 2000ms, got %+v", est.CurrentCaseElapsedMS)
	}
	if est.AverageCaseMS == nil || *est.AverageCaseMS != 5000 {
		t.Fatalf("expected average 5000ms, got %+v", est.AverageCaseMS)
	}
	if est.EstimatedRemainingMS == nil || *est.EstimatedRemainingMS != 13000 {
		t.Fatalf("expected ETA 13000ms, got %+v", est.EstimatedRemainingMS)
	}

	// When active case is stuck past average (e.g. 25s elapsed > 5s avg), remaining never goes negative:
	// 0ms for active case + 2*5000ms = 10000ms.
	stuck := EstimateRunTiming(task, prog, base.Add(36*time.Second))
	if stuck.CurrentCaseElapsedMS == nil || *stuck.CurrentCaseElapsedMS != 25000 {
		t.Fatalf("expected stuck elapsed 25000ms, got %+v", stuck.CurrentCaseElapsedMS)
	}
	if stuck.EstimatedRemainingMS == nil || *stuck.EstimatedRemainingMS != 10000 {
		t.Fatalf("expected non-negative ETA 10000ms when case exceeds avg, got %+v", stuck.EstimatedRemainingMS)
	}

	// Before any case finishes, ETA must remain nil (honest).
	earlyProg := &RunProgress{
		Phase:         ptr("formal"),
		Done:          0,
		Total:         ptr(int64(5)),
		CurrentCaseId: ptr("case-1"),
		Cases:         []CaseProgress{{CaseId: "case-1", State: "running", StartedAt: &c1Start}},
	}
	early := EstimateRunTiming(task, earlyProg, base.Add(4*time.Second))
	if early.EstimatedRemainingMS != nil || early.AverageCaseMS != nil || early.CurrentCaseElapsedMS == nil || *early.CurrentCaseElapsedMS != 3000 {
		t.Fatalf("expected nil ETA before first completion, got %+v", early)
	}

	// Terminal task returns nil ETA and frozen duration.
	finishedTask := base.Add(20 * time.Second).Format(time.RFC3339Nano)
	doneTask := RunTask{TaskId: "t-1", State: "done", StartedAt: &startedTask, FinishedAt: &finishedTask}
	doneEst := EstimateRunTiming(doneTask, prog, base.Add(50*time.Second))
	if doneEst.ElapsedMS != 20000 || doneEst.EstimatedRemainingMS != nil || doneEst.CurrentCaseElapsedMS != nil {
		t.Fatalf("unexpected terminal timing: %+v", doneEst)
	}
}

func TestSkipCaseRealAdapterAndController(t *testing.T) {
	var callNum atomic.Int32
	stuckStarted := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := callNum.Add(1)
		if n == 1 {
			select {
			case stuckStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cmpl-2",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "42"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 2},
		})
	}))
	defer srv.Close()

	ctrl := newCaseSkipController()
	factory := ctrl.adapterFactory()
	adapter, err := factory(map[string]any{
		"engine":   map[string]any{"adapter": adapters.PrismAdapterID},
		"endpoint": map[string]any{"url": srv.URL},
	}, adapters.Options{Origin: srv.URL})
	if err != nil {
		t.Fatalf("adapterFactory: %v", err)
	}
	defer func() { _ = adapter.Close() }()

	ws := initTestWorkspace(t)
	svc := newTestService(t, ws)
	case1Start := now()
	entry := &runEntry{
		Task: RunTask{TaskId: "task-skip-1", Kind: "run", State: "running", StartedAt: &case1Start},
		Progress: &RunProgress{
			Phase:         ptr("formal"),
			Done:          0,
			Total:         ptr(int64(2)),
			CurrentCaseId: ptr("case-stuck"),
			Cases: []CaseProgress{
				{CaseId: "case-stuck", State: "running", StartedAt: &case1Start},
				{CaseId: "case-fast", State: "pending"},
			},
		},
		skipper: ctrl,
	}
	svc.withLock(func() { svc.runs = append(svc.runs, entry) })

	// Simulate synchronous request_started event emitted before Generate.
	ctrl.onLiveEvent("trial_event", map[string]any{
		"row": map[string]any{
			"event_type": "request_started",
			"phase":      "formal",
			"data":       map[string]any{"case_id": "case-stuck"},
		},
	})

	// RunDetail should report CanSkipCurrentCase=true and live ElapsedMs.
	detail, apiErr := svc.RunDetail("task-skip-1")
	if apiErr != nil || detail.Progress == nil || !detail.Progress.CanSkipCurrentCase || detail.Progress.Cases[0].ElapsedMs == nil {
		t.Fatalf("expected CanSkipCurrentCase=true and live elapsed, got detail=%+v err=%+v", detail, apiErr)
	}

	// Wrong caseID must be rejected without interrupting the active request.
	if _, err := svc.SkipCase("task-skip-1", "other-case"); err == nil || err.Code != "conflict" {
		t.Fatalf("expected conflict for mismatched caseID, got %+v", err)
	}

	trialCtx, trialCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer trialCancel()
	genDone := make(chan struct {
		term map[string]any
		err  error
	}, 1)
	go func() {
		term, gErr := adapter.Generate(trialCtx, map[string]any{
			"model":    "test-model",
			"messages": []map[string]any{{"role": "user", "content": "hang"}},
			"stream":   false,
		}, 30*time.Second, nil, nil)
		genDone <- struct {
			term map[string]any
			err  error
		}{term, gErr}
	}()

	select {
	case <-stuckStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stuck request to hit server")
	}

	if _, err := svc.SkipCase("task-skip-1", "case-stuck"); err != nil {
		t.Fatalf("SkipCase failed: %+v", err)
	}

	res1 := <-genDone
	if res1.err != nil {
		t.Fatalf("skipped case must not return fatal trial error, got %v", res1.err)
	}
	if res1.term["execution_state"] != "failed" || res1.term["error_category"] != CaseSkipErrorCategory {
		t.Fatalf("expected failed/user_skipped terminal map, got %+v", res1.term)
	}
	if trialCtx.Err() != nil {
		t.Fatalf("parent trial context must stay alive after SkipCase, got %v", trialCtx.Err())
	}

	// Subsequent case on the same trial context must complete normally.
	ctrl.onLiveEvent("trial_event", map[string]any{
		"row": map[string]any{"event_type": "request_finished", "phase": "formal", "data": map[string]any{}},
	})
	ctrl.onLiveEvent("trial_event", map[string]any{
		"row": map[string]any{"event_type": "request_started", "phase": "formal", "data": map[string]any{"case_id": "case-fast"}},
	})
	term2, err2 := adapter.Generate(trialCtx, map[string]any{
		"model":    "test-model",
		"messages": []map[string]any{{"role": "user", "content": "fast"}},
		"stream":   false,
	}, 5*time.Second, nil, nil)
	if err2 != nil || term2["execution_state"] != "completed" || term2["content"] != "42" {
		t.Fatalf("expected second case to complete normally, got term=%+v err=%v", term2, err2)
	}
}

func TestSkipCaseRejectsUnsupportedStatesAndNonFormalPhases(t *testing.T) {
	ws := initTestWorkspace(t)
	svc := newTestService(t, ws)
	ctrl := newCaseSkipController()
	ctrl.setAdapterSkipSupport(false)
	svc.withLock(func() {
		svc.runs = append(svc.runs,
			&runEntry{Task: RunTask{TaskId: "queued-1", State: "starting", Queued: true}},
			&runEntry{Task: RunTask{TaskId: "done-1", State: "done"}},
			&runEntry{Task: RunTask{TaskId: "native-1", State: "running"}, skipper: ctrl},
		)
	})
	if _, err := svc.SkipCase("missing", ""); err == nil || err.Code != "not_found" {
		t.Fatalf("expected not_found, got %+v", err)
	}
	if _, err := svc.SkipCase("queued-1", ""); err == nil || err.Code != "conflict" {
		t.Fatalf("expected conflict for queued task, got %+v", err)
	}
	if _, err := svc.SkipCase("done-1", ""); err == nil || err.Code != "conflict" {
		t.Fatalf("expected conflict for done task, got %+v", err)
	}
	if _, err := svc.SkipCase("native-1", ""); err == nil || err.Code != "conflict" || err.Details["reason"] != "case_skip_unsupported" {
		t.Fatalf("expected case_skip_unsupported for native adapter, got %+v", err)
	}

	// Warmup phase must reject SkipCase.
	ctrl.setAdapterSkipSupport(true)
	ctrl.onLiveEvent("trial_event", map[string]any{
		"row": map[string]any{"event_type": "request_started", "phase": "warmup", "data": map[string]any{"case_id": ""}},
	})
	if _, err := svc.SkipCase("native-1", ""); err == nil || err.Details["reason"] != "case_not_active" {
		t.Fatalf("expected case_not_active during warmup, got %+v", err)
	}
}
