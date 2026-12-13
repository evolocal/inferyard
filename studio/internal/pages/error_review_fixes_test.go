package pages

import (
	"context"
	"path/filepath"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestRestartRunningServiceBindsFailurePageToOriginAcrossStopAndStart(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	req := core.StandaloneStartRequest{Model: "Qwen3-8B-Q4_K_M.gguf", Engine: "llama-cpp", ContextSize: 8192}

	t.Run("local stop failure", func(t *testing.T) {
		ws := filepath.Join(t.TempDir(), "ws")
		writeTestFile(t, filepath.Join(ws, "engine-owners", "svc-stop-fail.json"), []byte("{corrupt"))
		svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &ws})
		s := readyState("services")
		s.ctx, s.service = context.Background(), svc
		s.managedServices = []core.EngineState{runningStandaloneSvc("svc-stop-fail", "Qwen3-8B-Q4_K_M.gguf", "llama-cpp", "", 0, 0)}
		drain := withWindowUpdates(s, 4)

		s.launchOrRestartService(req, "svc-stop-fail")
		s.selected = "reports"
		drain(t, 1)
		if s.failure == nil || s.failurePage != "services" {
			t.Fatalf("got failure=%+v failurePage=%q, want services", s.failure, s.failurePage)
		}
	})

	t.Run("local stop succeeds then start fails", func(t *testing.T) {
		svc, _ := newTestService(t, core.UserSettings{})
		s := readyState("services")
		s.ctx, s.service = context.Background(), svc
		s.managedServices = []core.EngineState{runningStandaloneSvc("svc-restart-start-fail", "Qwen3-8B-Q4_K_M.gguf", "llama-cpp", "", 0, 0)}
		drain := withWindowUpdates(s, 4)

		s.launchOrRestartService(req, "")
		s.selected = "reports"
		drain(t, 2)
		if s.failure == nil || s.failurePage != "services" {
			t.Fatalf("got failure=%+v failurePage=%q, want services", s.failure, s.failurePage)
		}
	})

	t.Run("remote restart stop and start failures", func(t *testing.T) {
		for _, failAtStop := range []bool{true, false} {
			s := readyState("services")
			s.ctx, s.nodes.activeID = context.Background(), "node-1"
			s.nodes.snapshots = []core.NodeSnapshot{{
				Record:   core.NodeRecord{NodeID: "node-1", DisplayName: "Remote"},
				Online:   true,
				Services: []core.EngineState{runningStandaloneSvc("remote-svc-1", "Qwen3-8B-Q4_K_M.gguf", "llama-cpp", "", 0, 0)},
			}}
			drain := withWindowUpdates(s, 4)
			s.nodes.stopTargetServiceFn = func(context.Context, string, string) (core.EngineState, *core.ApiError) {
				if failAtStop {
					return core.EngineState{}, core.Err("service_stop_timeout")
				}
				return core.EngineState{State: "stopped"}, nil
			}
			s.nodes.startTargetServiceFn = func(context.Context, string, core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
				return core.EngineState{}, core.Err("engine_start_failed")
			}

			s.launchOrRestartService(req, "")
			s.selected = "reports"
			steps := 2
			if failAtStop {
				steps = 1
			}
			drain(t, steps)
			if s.failure == nil || s.failurePage != "services" {
				t.Fatalf("remote failAtStop=%v: got failure=%+v failurePage=%q, want services", failAtStop, s.failure, s.failurePage)
			}
		}
	})

	t.Run("remote restart keeps original target node across node switch", func(t *testing.T) {
		s := readyState("services")
		s.ctx, s.nodes.activeID = context.Background(), "node-a"
		s.nodes.snapshots = []core.NodeSnapshot{
			{
				Record:   core.NodeRecord{NodeID: "node-a", DisplayName: "Node A"},
				Online:   true,
				Services: []core.EngineState{runningStandaloneSvc("svc-a", "Qwen3-8B-Q4_K_M.gguf", "llama-cpp", "", 0, 0)},
			},
			{
				Record: core.NodeRecord{NodeID: "node-b", DisplayName: "Node B"},
				Online: true,
			},
		}
		drain := withWindowUpdates(s, 4)
		stopGate := make(chan struct{})
		var stoppedNode, startedNode string
		s.nodes.stopTargetServiceFn = func(_ context.Context, nodeID, _ string) (core.EngineState, *core.ApiError) {
			stoppedNode = nodeID
			<-stopGate
			return core.EngineState{State: "stopped"}, nil
		}
		s.nodes.startTargetServiceFn = func(_ context.Context, nodeID string, _ core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
			startedNode = nodeID
			return core.EngineState{ServiceID: "svc-a-2", State: "running"}, nil
		}

		s.launchOrRestartService(req, "svc-a")
		s.nodes.activeID = "node-b"
		close(stopGate)
		drain(t, 2)
		if stoppedNode != "node-a" || startedNode != "node-a" {
			t.Fatalf("expected restart stop/start on node-a, got stop=%q start=%q", stoppedNode, startedNode)
		}
	})
}
