package pages

import (
	"testing"

	"inferyard/studio/internal/core"
)

func TestNodeSwitchClearsPendingTaskSelectionAndProtectsRemoteRefresh(t *testing.T) {
	localEng := core.EngineAsset{Name: "llama-cpp · local", Family: "llama-cpp", Path: "/local/engines/llama/installation.json"}
	localModel := core.ModelAsset{Name: "Local-Model.gguf", Format: "gguf", Path: "/local/models/local.gguf", Available: true}
	remoteEng := core.EngineAsset{Name: "mlx-lm · remote", Family: "mlx-lm", Path: "/remote/engines/mlx/installation.json"}
	remoteModel := core.ModelAsset{Name: "Remote-Model-MLX", Format: "directory", Path: "/remote/models/remote", Available: true}
	localTask := core.DownloadTask{
		TaskId: "dl-local-gguf", Kind: "model", State: "done", DisplayName: "Local Model",
		OutName: localModel.Name, OutDir: "/local/models", FileName: ptr(localModel.Name),
	}

	s := newRegistryState("chat", []core.EngineAsset{localEng}, nil)
	s.nodes.snapshots = []core.NodeSnapshot{{
		Record: core.NodeRecord{NodeID: "node-a", DisplayName: "Node A", Platform: "darwin/arm64"},
		Online: true,
	}}
	s.openLocalBenchmarkForTask(localTask, taskSelectionKindModel)
	if s.pendingTaskSelection == nil || !s.skipAutoModelAdopt {
		t.Fatalf("expected pending task selection queued before node switch, pending=%+v skip=%v", s.pendingTaskSelection, s.skipAutoModelAdopt)
	}

	// Switching to a remote node clears pending local task selection and auto-adopt suppression.
	s.nodes.activeID = "node-a"
	s.resetTargetTransientSelections()
	if s.pendingTaskSelection != nil || s.skipAutoModelAdopt {
		t.Fatalf("expected node switch to clear pendingTaskSelection and skipAutoModelAdopt, pending=%+v skip=%v", s.pendingTaskSelection, s.skipAutoModelAdopt)
	}

	// Local registry refreshes while viewing a remote node must not overwrite remote engine/model selection.
	s.engine, s.model = remoteEng.Name, remoteModel.Name
	s.applyRefreshRegistry(refreshBatch{
		registry: core.Registry{Engines: []core.EngineAsset{localEng}, Models: []core.ModelAsset{localModel}},
	})
	if s.engine != remoteEng.Name || s.model != remoteModel.Name {
		t.Fatalf("local refresh mutated remote selection: got (%q, %q), want (%q, %q)", s.engine, s.model, remoteEng.Name, remoteModel.Name)
	}
	if len(s.registry.Models) != 1 || s.registry.Models[0].Name != localModel.Name {
		t.Fatalf("expected local registry cache updated, got %+v", s.registry.Models)
	}

	// Defense in depth: even if a pending task selection exists while remoteView() is true, it must not mutate selection.
	s.pendingTaskSelection = &pendingTaskBenchmarkSelection{
		task: localTask, kind: taskSelectionKindModel, initialEngine: s.engine, initialModel: s.model,
	}
	if s.applyPendingTaskBenchmarkSelection(s.engine, s.model, "", "") {
		t.Fatal("expected applyPendingTaskBenchmarkSelection to return false while remoteView is true")
	}
	s.applyRefreshRegistry(refreshBatch{
		registry: core.Registry{Engines: []core.EngineAsset{localEng}, Models: []core.ModelAsset{localModel}},
	})
	if s.engine != remoteEng.Name || s.model != remoteModel.Name {
		t.Fatalf("pending selection mutated remote selection: got (%q, %q), want (%q, %q)", s.engine, s.model, remoteEng.Name, remoteModel.Name)
	}
}
