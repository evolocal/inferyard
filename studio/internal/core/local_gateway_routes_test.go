package core

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
)

func TestLocalGatewayCurrentSelectionDisambiguationAndRemoteTunnels(t *testing.T) {
	svc, hub := newGatewayTestService(t)
	gw := startTestLocalGateway(t, svc)

	// Two local services (one named "current" to verify reserved ID protection, and one newer).
	setTestLocalServices(svc,
		EngineState{
			ServiceID: "svc-old", State: "running", EngineName: "llama.cpp",
			ModelName: "Qwen3-8B", ServedModel: "qwen3-8b", Port: 18081,
			Endpoint: "http://127.0.0.1:18081", StartedAt: "2026-05-01T08:00:00Z",
		},
		EngineState{
			ServiceID: "svc-new", State: "running", EngineName: "mlx-lm",
			ModelName: "Qwen3-8B", ServedModel: "qwen3-8b", Port: 18082,
			Endpoint: "http://127.0.0.1:18082", StartedAt: "2026-05-01T09:00:00Z",
		},
		EngineState{
			ServiceID: "svc-reserved", State: "running", EngineName: "vllm",
			ModelName: "Current", ServedModel: "Current", Port: 18083,
			Endpoint: "http://127.0.0.1:18083", StartedAt: "2026-05-01T07:00:00Z",
		},
	)

	// Add an online remote node with one running service + valid loopback tunnel,
	// plus an invalid non-loopback tunnel and a stopped remote service that must be ignored.
	svc.nodes.mu.Lock()
	svc.nodes.records["node-a"] = NodeRecord{NodeID: "node-a", DisplayName: "Mac Studio"}
	svc.nodes.runtimes["node-a"] = &RemoteNodeRuntime{
		NodeID: "node-a",
		Online: true,
		Services: []EngineState{
			{ServiceID: "rsvc-1", State: "running", EngineName: "mlx-lm", ModelName: "Qwen3-8B", ServedModel: "qwen3-8b"},
			{ServiceID: "rsvc-stopped", State: "stopped", EngineName: "mlx-lm", ModelName: "Stopped", ServedModel: "stopped-model"},
		},
	}
	svc.nodes.records["node-offline"] = NodeRecord{NodeID: "node-offline", DisplayName: "Offline Box"}
	svc.nodes.runtimes["node-offline"] = &RemoteNodeRuntime{
		NodeID: "node-offline",
		Online: false,
		Services: []EngineState{
			{ServiceID: "rsvc-off", State: "running", ServedModel: "offline-model"},
		},
	}
	svc.nodes.mu.Unlock()

	hub.mu.Lock()
	hub.tunnels = []remote.TunnelInfo{
		{TunnelID: "t1", NodeID: "node-a", ServiceID: "rsvc-1", LocalPort: 18001, LocalURL: "http://127.0.0.1:18001/v1"},
		{TunnelID: "t2", NodeID: "node-a", ServiceID: "rsvc-stopped", LocalPort: 18002, LocalURL: "http://127.0.0.1:18002/v1"},
		{TunnelID: "t3", NodeID: "node-offline", ServiceID: "rsvc-off", LocalPort: 18003, LocalURL: "http://127.0.0.1:18003/v1"},
		{TunnelID: "t4", NodeID: "node-a", ServiceID: "rsvc-1", LocalPort: 18004, LocalURL: "http://192.168.1.50:18004/v1"},
	}
	hub.mu.Unlock()

	routes := svc.GatewayRoutes()
	if len(routes) != 4 {
		t.Fatalf("expected 4 active routes (3 local + 1 valid remote), got %d: %+v", len(routes), routes)
	}

	var modelIDs []string
	var currentRoute GatewayRoute
	for _, r := range routes {
		if strings.EqualFold(r.ModelID, LocalGatewayCurrentModel) {
			t.Fatalf("concrete route must never take reserved model ID %q: %+v", LocalGatewayCurrentModel, r)
		}
		modelIDs = append(modelIDs, r.ModelID)
		if r.IsCurrent {
			currentRoute = r
		}
	}
	if currentRoute.TargetKey != GatewayTargetKeyLocal("svc-new", 18082) {
		t.Fatalf("expected newest local service as default current, got %+v", currentRoute)
	}
	for _, wantID := range []string{"qwen3-8b (llama.cpp)", "qwen3-8b (mlx-lm)", "qwen3-8b (Mac Studio)", "model-current"} {
		if !slices.Contains(modelIDs, wantID) {
			t.Fatalf("expected disambiguated model ID %q in %v", wantID, modelIDs)
		}
	}

	// Pin current to remote tunnel and verify gateway.state bus event is published.
	wake, unsub, seq := svc.Bus.Subscribe()
	defer unsub()
	remoteTarget := GatewayTargetKeyTunnel("node-a", "rsvc-1")
	if !svc.SetCurrentGatewayTarget(remoteTarget) {
		t.Fatalf("expected SetCurrentGatewayTarget(%q) to succeed", remoteTarget)
	}
	select {
	case <-wake:
		events, _, _ := svc.Bus.Since(seq)
		if !slices.ContainsFunc(events, func(e Event) bool { return e.Type == "gateway.state" }) {
			t.Fatalf("expected gateway.state event, got %+v", events)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for gateway.state event")
	}

	resolved, ok := svc.ResolveGatewayRoute(LocalGatewayCurrentModel)
	if !ok || resolved.TargetKey != remoteTarget {
		t.Fatalf("expected current to resolve to pinned remote target %q, got %+v (ok=%v)", remoteTarget, resolved, ok)
	}
	if svc.SetCurrentGatewayTarget("local:nonexistent") {
		t.Fatal("expected SetCurrentGatewayTarget for unknown target to return false")
	}

	// Clearing manual preference restores newest local service; stopping all local falls back to remote.
	if !svc.SetCurrentGatewayTarget("") {
		t.Fatal("expected clearing current preference to succeed")
	}
	resolved, ok = svc.ResolveGatewayRoute(LocalGatewayCurrentModel)
	if !ok || resolved.TargetKey != GatewayTargetKeyLocal("svc-new", 18082) {
		t.Fatalf("expected auto current restored to svc-new, got %+v", resolved)
	}
	setTestLocalServices(svc)
	resolved, ok = svc.ResolveGatewayRoute(LocalGatewayCurrentModel)
	if !ok || resolved.TargetKey != remoteTarget {
		t.Fatalf("expected remote fallback when no local services run, got %+v", resolved)
	}

	// Verify /v1/models lists current first followed by the remaining remote model.
	resp, err := http.Get(gw.BaseURL() + "/models")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Data []gatewayModelObject `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&list)
	_ = resp.Body.Close()
	if len(list.Data) != 2 || list.Data[0].ID != LocalGatewayCurrentModel || list.Data[1].ID != "qwen3-8b" {
		t.Fatalf("unexpected /v1/models list: %+v", list.Data)
	}
}
