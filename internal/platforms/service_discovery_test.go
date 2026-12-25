package platforms

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"runtime"
	"testing"

	"inferyard/internal/clientconnect"
)

func TestServiceDiscoveryProbingExclusionAndTypedResult(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"loaded":true,"max_context":8192}`))
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen-4b"},{"id":"qwen-4b"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	addr := srv.Listener.Addr().(*net.TCPAddr)

	execRes, err := discoverServicesWith(context.Background(),
		func(context.Context) ([]listenerProcess, map[string]struct{}, error) {
			return []listenerProcess{
				{PID: 100, ProcessName: "llama-server", ProcessStartTicks: 9001, Listeners: []listenerEndpoint{{Host: "127.0.0.1", Port: addr.Port}}},
				{PID: 101, ProcessName: "magpie-helper", ProcessStartTicks: 9002, Listeners: []listenerEndpoint{{Host: "127.0.0.1", Port: addr.Port}}},
			}, map[string]struct{}{}, nil
		},
		func() (*http.Client, func()) { return srv.Client(), nil },
	)
	if err != nil || execRes.ExitCode != 0 || execRes.Status != "discovered" {
		t.Fatalf("discoverServicesWith: exec=%+v err=%v", execRes, err)
	}
	typed, err := execRes.TypedResult()
	if err != nil || len(typed.Services) != 1 || typed.Services[0].ProcessName != "llama-server" {
		t.Fatalf("TypedResult: %+v err=%v", typed, err)
	}
	ep := typed.Services[0].Endpoints[0]
	if ep.Health == nil || *ep.Health != "2xx" || len(ep.Models) != 1 || ep.Models[0] != "qwen-4b" || !ep.AmbiguousListener || ep.Loaded == nil || !*ep.Loaded || ep.MaxContext == nil || *ep.MaxContext != 8192 {
		t.Fatalf("unexpected probed endpoint: %+v", ep)
	}
	// Details-only fallback in TypedResult also validates.
	stub := &ServiceDiscoveryExecution{ExitCode: 0, Status: "discovered", Completeness: "complete", Limitations: []string{}, Details: execRes.Details}
	if _, err := stub.TypedResult(); err != nil {
		t.Fatalf("TypedResult(Details fallback): %v", err)
	}
	if !isExcludedLocalService("Magpie", "") || !isExcludedLocalService("svc", "/Applications/Magpie.app/Contents/MacOS/svc") || isExcludedLocalService("llama-server", "/usr/bin/llama-server") {
		t.Fatal("isExcludedLocalService check failed")
	}
	// Linux /proc/net/tcp parsing.
	socks := map[string]listenerEndpoint{}
	lims := map[string]struct{}{}
	parseLinuxTCPTable([]byte("sl local_address rem_address st tx_queue tr tm->when retrnsmt uid timeout inode\n0: 0100007F:1F90 00000000:0000 0A 00:00 00:00 00 1000 0 12345\n"), false, socks, lims)
	if ep, ok := socks["12345"]; !ok || ep.Host != "127.0.0.1" || ep.Port != 8080 {
		t.Fatalf("parseLinuxTCPTable: %+v lims=%+v", socks, lims)
	}
}

func TestTCPSocketProbeLoopback(t *testing.T) {
	if !IsLoopbackAddr(netip.MustParseAddr("::ffff:127.0.0.1")) || IsLoopbackAddr(netip.MustParseAddr("192.168.1.1")) {
		t.Fatal("IsLoopbackAddr failed")
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		return
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	srvConn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer srvConn.Close()

	socks, err := ListProcessTreeTCPSockets([]int{os.Getpid()})
	if err != nil {
		t.Fatalf("ListProcessTreeTCPSockets: %v", err)
	}
	sawListen, sawEstab := false, false
	for _, s := range socks {
		if s.State == TCPSocketListen && s.LocalPort == port {
			sawListen = true
		}
		if s.State == TCPSocketEstablished && (s.LocalPort == port || s.RemotePort == port) {
			sawEstab = true
		}
	}
	if !sawListen || !sawEstab {
		t.Fatalf("expected LISTEN and ESTABLISHED on port %d, got listen=%v estab=%v", port, sawListen, sawEstab)
	}
}

type testExcludeConnector struct {
	meta clientconnect.ClientMeta
}

func (c testExcludeConnector) Meta() clientconnect.ClientMeta { return c.meta }
func (c testExcludeConnector) Detect(context.Context, clientconnect.GatewayInfo) clientconnect.ClientStatus {
	return clientconnect.ClientStatus{ClientID: c.meta.ID}
}
func (c testExcludeConnector) Apply(context.Context, clientconnect.GatewayInfo) (clientconnect.ApplyResult, error) {
	return clientconnect.ApplyResult{}, nil
}

func TestServiceDiscoveryDynamicExternalClientExclusions(t *testing.T) {
	t.Cleanup(func() { clientconnect.SetExternalConnectors(nil) })

	if isExcludedLocalService("custom-chat-helper", "/Applications/CustomChat.app/Contents/MacOS/helper") {
		t.Fatal("unexpected pre-registration exclusion")
	}
	errs := clientconnect.SetExternalConnectors([]clientconnect.Connector{
		testExcludeConnector{meta: clientconnect.ClientMeta{
			ID:                 "custom-chat",
			DisplayName:        "Custom Chat",
			WireAPI:            clientconnect.WireAPIChatCompletions,
			External:           true,
			ProcessExcludes:    []string{"custom-chat"},
			ExecutableExcludes: []string{"CustomChat.app"},
		}},
	})
	if len(errs) != 0 {
		t.Fatalf("SetExternalConnectors: %v", errs)
	}
	if !isExcludedLocalService("custom-chat-helper", "") ||
		!isExcludedLocalService("worker", "/Applications/CustomChat.app/Contents/MacOS/worker") ||
		!isExcludedLocalService("magpie", "") ||
		isExcludedLocalService("llama-server", "/usr/bin/llama-server") {
		t.Fatal("dynamic clientconnect exclusion check failed")
	}
}
