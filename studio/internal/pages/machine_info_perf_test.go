package pages

import (
	"context"
	"encoding/json"
	"testing"

	"inferyard/studio/internal/core"
)

func TestMachineInfoDeviceUpdatedImmediateIngest(t *testing.T) {
	ws := buildPerfWorkspace(t)
	svc, cleanup := ws.newService(t)
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := ws.newViewState(ctx, svc, "overview")
	s.nodes.snapshots = []core.NodeSnapshot{{
		Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: core.LocalNodeID},
		Online: true,
	}}
	s.device.Refreshing = true

	captured := "2026-12-16T09:00:00Z"
	snap := json.RawMessage(`{"kind":"device_preflight.v1","hardware":{"platform":"Darwin","cpu_model":"Apple M4","memory_total_bytes":34359738368,"memory_available_bytes":25769803776}}`)
	data, err := json.Marshal(map[string]any{
		"snapshot":    snap,
		"captured_at": captured,
		"error":       nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	s.ingestCoreEvents([]core.Event{{Type: "device.updated", Data: data}})

	if s.device.Refreshing {
		t.Fatal("expected s.device.Refreshing = false after device.updated")
	}
	if string(s.device.Snapshot) != string(snap) {
		t.Fatalf("unexpected s.device.Snapshot: %s", s.device.Snapshot)
	}
	if s.device.CapturedAt == nil || *s.device.CapturedAt != captured {
		t.Fatalf("unexpected s.device.CapturedAt: %v", s.device.CapturedAt)
	}
	if len(s.nodes.snapshots[0].DeviceSnapshot.Snapshot) == 0 || s.nodes.snapshots[0].Refreshing {
		t.Fatalf("expected local node snapshot synced immediately, got %+v", s.nodes.snapshots[0])
	}
}
