package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/platforms"
	"inferyard/studio/internal/inferyard"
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

func TestDiscoverExcludesAttachedLocalGateway(t *testing.T) {
	svc, _ := newGatewayTestService(t)
	gw := startTestLocalGateway(t, svc)
	gwPort := gw.Port()
	extPort := gwPort + 1
	if extPort > 65535 {
		extPort = gwPort - 1
	}

	makeExec := func(services []map[string]any) *platforms.ServiceDiscoveryExecution {
		return &platforms.ServiceDiscoveryExecution{
			ExitCode:     0,
			Status:       "discovered",
			Completeness: "complete",
			Limitations:  []string{},
			Details: map[string]any{
				"services":            services,
				"model_requests_sent": 0,
			},
		}
	}

	t.Run("only_gateway_endpoints_excluded", func(t *testing.T) {
		restore := SetTestDiscoverServices(func(context.Context) (*platforms.ServiceDiscoveryExecution, error) {
			return makeExec([]map[string]any{
				{
					"pid":                 1001,
					"process_name":        "inferyard-studio",
					"process_start_ticks": 12345,
					"endpoints": []map[string]any{
						{
							"url":                fmt.Sprintf("http://127.0.0.1:%d", gwPort),
							"health":             "2xx",
							"models":             []string{LocalGatewayCurrentModel},
							"reason":             nil,
							"ambiguous_listener": false,
						},
						{
							"url":                fmt.Sprintf("http://[::1]:%d", gwPort),
							"health":             "2xx",
							"models":             []string{LocalGatewayCurrentModel},
							"reason":             nil,
							"ambiguous_listener": false,
						},
					},
				},
			}), nil
		})
		defer restore()

		res, apiErr := svc.Discover(context.Background())
		if apiErr != nil {
			t.Fatalf("unexpected Discover error: %+v", apiErr)
		}
		if len(res.Services) != 0 {
			t.Fatalf("expected 0 external services when only Studio gateway is discovered, got %+v", res.Services)
		}
	})

	t.Run("preserves_unrelated_external_service", func(t *testing.T) {
		extURL := fmt.Sprintf("http://127.0.0.1:%d", extPort)
		restore := SetTestDiscoverServices(func(context.Context) (*platforms.ServiceDiscoveryExecution, error) {
			return makeExec([]map[string]any{
				{
					"pid":                 1001,
					"process_name":        "inferyard-studio",
					"process_start_ticks": 12345,
					"endpoints": []map[string]any{
						{
							"url":                fmt.Sprintf("http://127.0.0.1:%d", gwPort),
							"health":             "2xx",
							"models":             []string{LocalGatewayCurrentModel},
							"reason":             nil,
							"ambiguous_listener": false,
						},
					},
				},
				{
					"pid":                 2002,
					"process_name":        "ollama",
					"process_start_ticks": 54321,
					"endpoints": []map[string]any{
						{
							"url":                extURL,
							"health":             "2xx",
							"models":             []string{"qwen3:8b"},
							"reason":             nil,
							"ambiguous_listener": false,
						},
					},
				},
			}), nil
		})
		defer restore()

		res, apiErr := svc.Discover(context.Background())
		if apiErr != nil {
			t.Fatalf("unexpected Discover error: %+v", apiErr)
		}
		if len(res.Services) != 1 || res.Services[0].ProcessName != "ollama" || len(res.Services[0].Endpoints) != 1 || res.Services[0].Endpoints[0].URL != extURL {
			t.Fatalf("expected only external ollama service on %s, got %+v", extURL, res.Services)
		}
	})

	t.Run("localhost_and_wildcard_loopback_aliases_excluded", func(t *testing.T) {
		extURL := fmt.Sprintf("http://localhost:%d", extPort)
		filtered := svc.filterSelfLocalGatewayDiscoveredServices([]inferyard.DiscoveredService{
			{
				PID:               1001,
				ProcessName:       "inferyard-studio",
				ProcessStartTicks: 12345,
				Endpoints: []inferyard.DiscoveredEndpoint{
					{URL: fmt.Sprintf("http://localhost:%d", gwPort)},
					{URL: fmt.Sprintf("http://127.0.0.1:%d", gwPort)},
					{URL: fmt.Sprintf("http://[::1]:%d", gwPort)},
					{URL: fmt.Sprintf("http://0.0.0.0:%d", gwPort)},
				},
			},
			{
				PID:               2002,
				ProcessName:       "llama-server",
				ProcessStartTicks: 54321,
				Endpoints: []inferyard.DiscoveredEndpoint{
					{URL: fmt.Sprintf("http://localhost:%d", gwPort)},
					{URL: extURL},
				},
			},
		})
		if len(filtered) != 1 || filtered[0].ProcessName != "llama-server" || len(filtered[0].Endpoints) != 1 || filtered[0].Endpoints[0].URL != extURL {
			t.Fatalf("expected localhost/loopback aliases on gateway port %d dropped and %s kept, got %+v", gwPort, extURL, filtered)
		}
	})
}

func TestLocalGatewayRecordErrorAndClearOnAttach(t *testing.T) {
	svc, _ := newGatewayTestService(t)
	wake, unsub, seq := svc.Bus.Subscribe()
	defer unsub()

	bindErr := errors.New("listen local gateway: ports 11435-11445 unavailable")
	svc.RecordLocalGatewayError(bindErr)

	select {
	case <-wake:
		events, _, _ := svc.Bus.After(seq)
		if !slices.ContainsFunc(events, func(e Event) bool { return e.Type == "gateway.state" }) {
			t.Fatalf("expected gateway.state event after RecordLocalGatewayError, got %+v", events)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for gateway.state event")
	}

	st := svc.GatewayStatus()
	if st.Running || st.Port != 0 || st.BaseURL != "" || st.Error != bindErr.Error() {
		t.Fatalf("expected failed GatewayStatus with empty endpoint and error, got %+v", st)
	}

	gw := startTestLocalGateway(t, svc)
	st = svc.GatewayStatus()
	if !st.Running || st.Port != gw.Port() || st.BaseURL != gw.BaseURL() || st.Error != "" {
		t.Fatalf("expected attaching running gateway to clear recorded error, got %+v", st)
	}
}
