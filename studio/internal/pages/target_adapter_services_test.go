package pages

import (
	"context"
	"testing"
	"time"

	"inferyard/studio/internal/core"
)

func drainUpdates(t *testing.T, ch <-chan func(), count int) {
	t.Helper()
	for range count {
		select {
		case fn := <-ch:
			fn()
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for UI update callback")
		}
	}
}

func newRemoteTargetTestState() (*viewState, chan func()) {
	s := readyState("models")
	s.ctx = context.Background()
	s.nodes.snapshots = []core.NodeSnapshot{
		{Record: core.NodeRecord{NodeID: "node-a", DisplayName: "Node A"}, Online: true},
		{Record: core.NodeRecord{NodeID: "node-b", DisplayName: "Node B"}, Online: true},
	}
	updates := make(chan func(), 16)
	s.updateWindow = func(fn func()) { updates <- fn }
	return s, updates
}

func TestRemoteStandalonePreparingIsolatedAcrossNodes(t *testing.T) {
	s, updates := newRemoteTargetTestState()
	const model = "qwen-7b"
	releaseA, releaseB := make(chan struct{}), make(chan struct{})
	s.nodes.startTargetServiceFn = func(_ context.Context, nodeID string, req core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
		if nodeID == "node-a" {
			<-releaseA
			return core.EngineState{}, &core.ApiError{Code: "start_failed_a"}
		}
		<-releaseB
		return core.EngineState{ServiceID: "svc-b", State: "running", Model: req.Model, EngineName: req.Engine}, nil
	}

	s.nodes.activeID = "node-a"
	s.resetTargetTransientSelections()
	s.launchRemoteStandaloneRequestOnPage("models", "node-a", core.StandaloneStartRequest{Model: model, Engine: "llama"})
	if !s.standalone.isPreparing(model) || !s.standalone.isPreparingForNode("node-a", model) {
		t.Fatalf("expected %q preparing on node-a", model)
	}

	s.nodes.activeID = "node-b"
	s.resetTargetTransientSelections()
	if s.standalone.isPreparing(model) {
		t.Fatalf("expected node-a preparing %q not to block node-b", model)
	}
	if !s.standalone.isPreparingForNode("node-a", model) {
		t.Fatalf("expected node-a preparing state preserved in background")
	}

	s.launchRemoteStandaloneRequestOnPage("models", "node-b", core.StandaloneStartRequest{Model: model, Engine: "llama"})
	if !s.standalone.isPreparing(model) || !s.standalone.isPreparingForNode("node-b", model) {
		t.Fatalf("expected %q preparing on node-b", model)
	}

	close(releaseA)
	drainUpdates(t, updates, 1)
	if !s.standalone.isPreparing(model) || !s.standalone.isPreparingForNode("node-b", model) {
		t.Fatalf("stale node-a completion cleared node-b preparing state")
	}
	if s.standalone.isPreparingForNode("node-a", model) {
		t.Fatalf("expected node-a preparing state cleared after completion")
	}
	if s.failure != nil || s.failurePage != "" || s.standalone.lastErrors[model] != nil {
		t.Fatalf("stale node-a error leaked into node-b: failure=%+v page=%q errs=%+v", s.failure, s.failurePage, s.standalone.lastErrors)
	}

	close(releaseB)
	drainUpdates(t, updates, 1)
	if s.standalone.isPreparing(model) || s.standalone.isPreparingForNode("node-b", model) {
		t.Fatalf("expected node-b preparing state cleared after completion")
	}
}

func TestStopRemoteServiceOnPageThenIsolatesErrorAndKeepsNodePinnedContinuation(t *testing.T) {
	t.Run("stale_error_does_not_wipe_other_node_or_overwrite_failure", func(t *testing.T) {
		s, updates := newRemoteTargetTestState()
		const model = "qwen-7b"
		releaseStop := make(chan struct{})
		s.nodes.stopTargetServiceFn = func(_ context.Context, _, _ string) (core.EngineState, *core.ApiError) {
			<-releaseStop
			return core.EngineState{}, &core.ApiError{Code: "stop_failed_a"}
		}

		s.nodes.activeID = "node-a"
		s.resetTargetTransientSelections()
		s.standalone.setPreparingForNode("node-a", model, true, "node-a")
		afterCalled := false
		s.stopRemoteServiceOnPageThen("models", "node-a", "svc-a", func() { afterCalled = true })

		s.nodes.activeID = "node-b"
		s.resetTargetTransientSelections()
		s.standalone.setPreparingForNode("node-b", model, true, "node-b")
		existingErr := &core.ApiError{Code: "node_b_error"}
		s.failure, s.failurePage = existingErr, "services"

		close(releaseStop)
		drainUpdates(t, updates, 1)
		if !s.standalone.isPreparing(model) || !s.standalone.isPreparingForNode("node-b", model) {
			t.Fatalf("stale node-a stop error wiped node-b preparing state")
		}
		if s.standalone.isPreparingForNode("node-a", model) {
			t.Fatalf("expected node-a preparing state cleared on stop error")
		}
		if s.failure != existingErr || s.failurePage != "services" {
			t.Fatalf("stale node-a stop error overwrote node-b failure: got (%+v, %q)", s.failure, s.failurePage)
		}
		if afterCalled {
			t.Fatal("failed node-a stop must not invoke after()")
		}
	})

	t.Run("stale_success_continues_node_pinned_restart_without_polluting_active_node", func(t *testing.T) {
		s, updates := newRemoteTargetTestState()
		const model = "qwen-7b"
		releaseStop := make(chan struct{})
		var startedNode string
		s.nodes.stopTargetServiceFn = func(_ context.Context, _, _ string) (core.EngineState, *core.ApiError) {
			<-releaseStop
			return core.EngineState{State: "stopped"}, nil
		}
		s.nodes.startTargetServiceFn = func(_ context.Context, nodeID string, _ core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
			startedNode = nodeID
			return core.EngineState{}, &core.ApiError{Code: "start_failed_a"}
		}

		s.nodes.activeID = "node-a"
		s.resetTargetTransientSelections()
		s.standalone.setPreparingForNode("node-a", model, true, "node-a")
		req := core.StandaloneStartRequest{Model: model, Engine: "llama"}
		s.stopRemoteServiceOnPageThen("models", "node-a", "svc-a", func() {
			s.launchRemoteStandaloneRequestOnPage("models", "node-a", req)
		})

		s.nodes.activeID = "node-b"
		s.resetTargetTransientSelections()
		s.standalone.setPreparingForNode("node-b", model, true, "node-b")
		existingErr := &core.ApiError{Code: "node_b_error"}
		s.failure, s.failurePage = existingErr, "services"

		close(releaseStop)
		drainUpdates(t, updates, 2)
		if startedNode != "node-a" {
			t.Fatalf("expected restart continuation on node-a, got %q", startedNode)
		}
		if !s.standalone.isPreparing(model) || !s.standalone.isPreparingForNode("node-b", model) {
			t.Fatalf("node-a restart continuation wiped node-b preparing state")
		}
		if s.standalone.isPreparingForNode("node-a", model) {
			t.Fatalf("expected node-a preparing state cleared after start completion")
		}
		if s.failure != existingErr || s.failurePage != "services" {
			t.Fatalf("node-a restart continuation overwrote node-b failure: got (%+v, %q)", s.failure, s.failurePage)
		}
	})
}
