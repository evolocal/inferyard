package platforms

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type mockDiscoveryCluster struct {
	procs      []listenerProcess
	owners     map[int]map[int]struct{}
	wantByPID  map[int64]mockExpectedEndpoint
	healthReqs atomic.Int64
	modelsReqs atomic.Int64
	cleanup    func()
}

type mockExpectedEndpoint struct {
	url        string
	model      string
	maxContext int64
}

func startMockDiscoveryCluster(tb testing.TB, count int, delay time.Duration) *mockDiscoveryCluster {
	tb.Helper()
	cluster := &mockDiscoveryCluster{
		procs:     make([]listenerProcess, 0, count),
		owners:    make(map[int]map[int]struct{}, count),
		wantByPID: make(map[int64]mockExpectedEndpoint, count),
	}
	servers := make([]*httptest.Server, 0, count)
	for i := range count {
		idx := i
		maxCtx := int64(8192 + idx*256)
		modelID := fmt.Sprintf("bench-model-%02d", idx)
		healthBody := []byte(fmt.Sprintf(`{"loaded":true,"max_context":%d}`, maxCtx))
		modelsBody := []byte(fmt.Sprintf(`{"data":[{"id":%q}]}`, modelID))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-r.Context().Done():
					timer.Stop()
					return
				}
			}
			switch r.URL.Path {
			case "/health":
				cluster.healthReqs.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(healthBody)
			case "/v1/models":
				cluster.modelsReqs.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(modelsBody)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		servers = append(servers, srv)
		port := srv.Listener.Addr().(*net.TCPAddr).Port
		pid := 2000 + count - idx
		cluster.procs = append(cluster.procs, listenerProcess{
			PID:               pid,
			ProcessName:       fmt.Sprintf("worker-%02d", idx),
			ProcessStartTicks: int64(10000 + pid),
			Listeners:         []listenerEndpoint{{Host: "127.0.0.1", Port: port}},
		})
		cluster.owners[port] = map[int]struct{}{pid: {}}
		cluster.wantByPID[int64(pid)] = mockExpectedEndpoint{
			url:        fmt.Sprintf("http://127.0.0.1:%d", port),
			model:      modelID,
			maxContext: maxCtx,
		}
	}
	cluster.cleanup = func() {
		for _, srv := range servers {
			srv.Close()
		}
	}
	return cluster
}

func validateMockClusterServices(tb testing.TB, services []DiscoveredService, wantByPID map[int64]mockExpectedEndpoint) {
	tb.Helper()
	if len(services) != len(wantByPID) {
		tb.Fatalf("len(services) = %d, want %d", len(services), len(wantByPID))
	}
	var prevPID int64
	for i, svc := range services {
		if i > 0 && svc.PID <= prevPID {
			tb.Fatalf("services not sorted ascending by PID at %d: prev=%d cur=%d", i, prevPID, svc.PID)
		}
		prevPID = svc.PID
		want, ok := wantByPID[svc.PID]
		if !ok {
			tb.Fatalf("unexpected service PID %d", svc.PID)
		}
		if len(svc.Endpoints) != 1 {
			tb.Fatalf("pid %d len(endpoints) = %d, want 1", svc.PID, len(svc.Endpoints))
		}
		ep := svc.Endpoints[0]
		if ep.URL != want.url || ep.Health == nil || *ep.Health != "2xx" || ep.Reason != nil || ep.AmbiguousListener ||
			ep.Loaded == nil || !*ep.Loaded || ep.MaxContext == nil || *ep.MaxContext != want.maxContext ||
			len(ep.Models) != 1 || ep.Models[0] != want.model {
			tb.Fatalf("pid %d endpoint mismatch: got=%+v want=%+v", svc.PID, ep, want)
		}
	}
}

func TestProbeProcessesOrderDeduplicationAndAmbiguous(t *testing.T) {
	cluster := startMockDiscoveryCluster(t, 8, 2*time.Millisecond)
	defer cluster.cleanup()

	sharedPort := cluster.procs[0].Listeners[0].Port
	dupPID := 9999
	procs := append([]listenerProcess(nil), cluster.procs...)
	procs = append(procs, listenerProcess{
		PID:               dupPID,
		ProcessName:       "shared-listener",
		ProcessStartTicks: 19999,
		Listeners:         []listenerEndpoint{{Host: "127.0.0.1", Port: sharedPort}},
	})
	owners := make(map[int]map[int]struct{}, len(cluster.owners))
	for port, pids := range cluster.owners {
		cp := make(map[int]struct{}, len(pids)+1)
		for pid := range pids {
			cp[pid] = struct{}{}
		}
		owners[port] = cp
	}
	owners[sharedPort][dupPID] = struct{}{}

	services, err := probeProcesses(context.Background(), procs, owners, newDiscoveryHTTPClient)
	if err != nil {
		t.Fatalf("probeProcesses failed: %v", err)
	}
	if len(services) != 9 {
		t.Fatalf("len(services) = %d, want 9", len(services))
	}
	if cluster.healthReqs.Load() != 8 || cluster.modelsReqs.Load() != 8 {
		t.Fatalf("expected 8 unique probes each, got health=%d models=%d", cluster.healthReqs.Load(), cluster.modelsReqs.Load())
	}
	var prevPID int64
	for i, svc := range services {
		if i > 0 && svc.PID <= prevPID {
			t.Fatalf("services not sorted by PID at %d: prev=%d cur=%d", i, prevPID, svc.PID)
		}
		prevPID = svc.PID
		if len(svc.Endpoints) != 1 {
			t.Fatalf("pid %d len(endpoints) = %d, want 1", svc.PID, len(svc.Endpoints))
		}
		ep := svc.Endpoints[0]
		wantAmbiguous := ep.URL == fmt.Sprintf("http://127.0.0.1:%d", sharedPort)
		if ep.AmbiguousListener != wantAmbiguous {
			t.Fatalf("pid %d ambiguous=%v, want %v", svc.PID, ep.AmbiguousListener, wantAmbiguous)
		}
	}
}

func TestProbeProcessesCancellationAndPartialReasons(t *testing.T) {
	t.Run("precanceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		procs := []listenerProcess{{PID: 10, ProcessName: "svc", ProcessStartTicks: 100, Listeners: []listenerEndpoint{{Host: "127.0.0.1", Port: 1}}}}
		if _, err := probeProcesses(ctx, procs, map[int]map[int]struct{}{1: {10: {}}}, newDiscoveryHTTPClient); !errors.Is(err, context.Canceled) {
			t.Fatalf("probeProcesses(precanceled) = %v, want context.Canceled", err)
		}
	})

	t.Run("cancel_in_flight", func(t *testing.T) {
		cluster := startMockDiscoveryCluster(t, 4, 400*time.Millisecond)
		defer cluster.cleanup()
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := probeProcesses(ctx, cluster.procs, cluster.owners, newDiscoveryHTTPClient)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("probeProcesses(timeout) = %v, want context.DeadlineExceeded", err)
		}
		if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
			t.Fatalf("cancellation took too long: %v", elapsed)
		}
	})

	t.Run("reason_precedence", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/health":
				w.WriteHeader(http.StatusServiceUnavailable)
			case "/v1/models":
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))
		defer srv.Close()
		port := srv.Listener.Addr().(*net.TCPAddr).Port
		procs := []listenerProcess{{PID: 42, ProcessName: "err-svc", ProcessStartTicks: 420, Listeners: []listenerEndpoint{{Host: "127.0.0.1", Port: port}}}}
		services, err := probeProcesses(context.Background(), procs, map[int]map[int]struct{}{port: {42: {}}}, newDiscoveryHTTPClient)
		if err != nil {
			t.Fatalf("probeProcesses: %v", err)
		}
		ep := services[0].Endpoints[0]
		if ep.Health == nil || *ep.Health != "5xx" || ep.Models != nil || ep.Reason == nil || *ep.Reason != "models_http_5xx" {
			t.Fatalf("unexpected error endpoint: %+v", ep)
		}
	})
}

func TestProbeEndpointConcurrentDualPath(t *testing.T) {
	healthArrived := make(chan struct{})
	modelsArrived := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			close(healthArrived)
			select {
			case <-modelsArrived:
			case <-time.After(300 * time.Millisecond):
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"loaded":true,"max_context":4096}`))
		case "/v1/models":
			close(modelsArrived)
			select {
			case <-healthArrived:
			case <-time.After(300 * time.Millisecond):
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"dual-path-model"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, cleanup := newDiscoveryHTTPClient()
	defer cleanup()
	ep, err := probeEndpoint(context.Background(), client, srv.URL, false)
	if err != nil {
		t.Fatalf("probeEndpoint failed: %v", err)
	}
	if ep.Health == nil || *ep.Health != "2xx" || ep.Reason != nil || len(ep.Models) != 1 || ep.Models[0] != "dual-path-model" || ep.MaxContext == nil || *ep.MaxContext != 4096 {
		t.Fatalf("unexpected concurrent dual-path endpoint: %+v", ep)
	}
}

func BenchmarkProbeProcessesMultiEndpoint(b *testing.B) {
	const endpointCount = 16
	cluster := startMockDiscoveryCluster(b, endpointCount, 5*time.Millisecond)
	defer cluster.cleanup()

	client, closeClient := newDiscoveryHTTPClient()
	if closeClient != nil {
		defer closeClient()
	}
	clientFactory := func() (*http.Client, func()) { return client, nil }
	ctx := context.Background()

	warmup, err := probeProcesses(ctx, cluster.procs, cluster.owners, clientFactory)
	if err != nil {
		b.Fatalf("warmup probeProcesses failed: %v", err)
	}
	validateMockClusterServices(b, warmup, cluster.wantByPID)

	baseHealth := cluster.healthReqs.Load()
	baseModels := cluster.modelsReqs.Load()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		services, err := probeProcesses(ctx, cluster.procs, cluster.owners, clientFactory)
		if err != nil {
			b.Fatalf("probeProcesses failed: %v", err)
		}
		validateMockClusterServices(b, services, cluster.wantByPID)
	}
	b.StopTimer()

	gotHealth := cluster.healthReqs.Load() - baseHealth
	gotModels := cluster.modelsReqs.Load() - baseModels
	wantReqs := int64(b.N) * endpointCount
	if gotHealth != wantReqs || gotModels != wantReqs {
		b.Fatalf("request count mismatch: health=%d models=%d want=%d", gotHealth, gotModels, wantReqs)
	}
}
