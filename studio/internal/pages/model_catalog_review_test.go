package pages

import (
	"encoding/json"
	"testing"
)

func TestModelCatalogRemoteEmptySnapshotDoesNotCacheLocalHost(t *testing.T) {
	s := readyState("overview")
	// Empty remote snapshot must not return synthetic or local-host recommendations.
	if got := s.modelCatalogSnapshotFor("node-win-5090", nil); len(got.Families) != 0 {
		t.Fatalf("expected empty snapshot for remote node without device JSON, got %d families", len(got.Families))
	}
	// Once real remote hardware snapshot arrives, evaluation runs for that hardware.
	winHW := json.RawMessage(`{"hardware":{"platform":"Windows","architecture":"amd64","memory_total_bytes":68719476736,"gpu":{"devices":[{"vendor":"NVIDIA","name":"RTX 5090","memory_total_bytes":34359738368}]}}}`)
	got := s.modelCatalogSnapshotFor("node-win-5090", winHW)
	if len(got.Families) == 0 || got.Hardware.Platform != "Windows" || got.Hardware.Backend != "cuda" {
		t.Fatalf("expected Windows CUDA snapshot after real device JSON arrived, got platform=%q backend=%q families=%d",
			got.Hardware.Platform, got.Hardware.Backend, len(got.Families))
	}
}
